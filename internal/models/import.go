package models

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/johannesheinz/skra/internal/db"
	"github.com/johannesheinz/skra/internal/ids"
	"github.com/johannesheinz/skra/internal/vcardio"
)

// ErrImportUploadNotFound is returned when a staged upload token is unknown.
var ErrImportUploadNotFound = errors.New("models: import upload not found")

// ImportUpload is a staged upload awaiting confirmation.
// CreatedBook records that the target book was created for this import, so the
// still-empty book can be removed if the upload is cancelled or goes stale.
type ImportUpload struct {
	BookID      int64
	UserID      int64
	Format      string
	CreatedBook bool
	Bytes       []byte
}

// CreateImportUpload stages an uploaded file and returns its token.
func CreateImportUpload(ctx context.Context, d *db.DB, bookID, userID int64, format string, data []byte, createdBook bool) (string, error) {
	token, err := ids.Random(18)
	if err != nil {
		return "", err
	}
	if _, err := d.ExecWrite(ctx,
		`INSERT INTO import_uploads (token, book_id, user_id, format, created_book, bytes) VALUES (?, ?, ?, ?, ?, ?)`,
		token, bookID, userID, format, createdBook, data); err != nil {
		return "", fmt.Errorf("models: create import upload: %w", err)
	}
	return token, nil
}

// GetImportUpload loads a staged upload by token.
func GetImportUpload(ctx context.Context, d *db.DB, token string) (ImportUpload, error) {
	var u ImportUpload
	err := d.QueryRowContext(ctx,
		`SELECT book_id, user_id, format, created_book, bytes FROM import_uploads WHERE token = ?`, token).
		Scan(&u.BookID, &u.UserID, &u.Format, &u.CreatedBook, &u.Bytes)
	if errors.Is(err, sql.ErrNoRows) {
		return ImportUpload{}, ErrImportUploadNotFound
	}
	if err != nil {
		return ImportUpload{}, fmt.Errorf("models: get import upload: %w", err)
	}
	return u, nil
}

// DeleteEmptyAddressBook removes a book only while it still has no contacts.
// Used when an import that created the book is cancelled.
func DeleteEmptyAddressBook(ctx context.Context, d *db.DB, bookID int64) (bool, error) {
	res, err := d.ExecWrite(ctx,
		`DELETE FROM address_books WHERE id = ? AND NOT EXISTS (SELECT 1 FROM contacts WHERE address_book_id = ?)`,
		bookID, bookID)
	if err != nil {
		return false, fmt.Errorf("models: delete empty address book: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("models: delete empty address book rows: %w", err)
	}
	return n > 0, nil
}

// DeleteImportUpload removes a staged upload (after commit or cancel).
func DeleteImportUpload(ctx context.Context, d *db.DB, token string) error {
	if _, err := d.ExecWrite(ctx, `DELETE FROM import_uploads WHERE token = ?`, token); err != nil {
		return fmt.Errorf("models: delete import upload: %w", err)
	}
	return nil
}

// DeleteStaleImportUploads purges staged uploads older than an hour, and the
// still-empty books that abandoned new-book imports created for them.
func DeleteStaleImportUploads(ctx context.Context, d *db.DB) error {
	if _, err := d.ExecWrite(ctx,
		`DELETE FROM address_books
		 WHERE id IN (SELECT book_id FROM import_uploads
		              WHERE created_book = 1 AND created_at <= datetime('now','-1 hour'))
		   AND NOT EXISTS (SELECT 1 FROM contacts WHERE address_book_id = address_books.id)`); err != nil {
		return fmt.Errorf("models: delete stale import books: %w", err)
	}
	if _, err := d.ExecWrite(ctx,
		`DELETE FROM import_uploads WHERE created_at <= datetime('now','-1 hour')`); err != nil {
		return fmt.Errorf("models: delete stale import uploads: %w", err)
	}
	return nil
}

// PreparedImport is a fully-resolved contact ready for bulk insertion: the uid and vcard_raw are final (the caller handles dedup and any uid minting).
type PreparedImport struct {
	FullName  string
	Org       string
	Email     string
	Phone     string
	Birthday  string // raw BDAY from the source card; normalized on insert
	VCardRaw  string
	UID       string
	PhotoJPEG []byte // optional, already normalized
}

// PreparedUpdate is an existing contact merged with an imported record.
// PhotoJPEG is set only when the stored contact has no photo yet.
type PreparedUpdate struct {
	ContactID int64
	UID       string
	VCardRaw  string
	Details   vcardio.Details
	PhotoJPEG []byte
}

// ImportContacts inserts a batch of contacts (and any photos) into a book in a single transaction, so the import is all-or-nothing.
// Returns the count.
func ImportContacts(ctx context.Context, d *db.DB, addressBookID int64, records []PreparedImport) (int, error) {
	inserted, _, err := ApplyImport(ctx, d, addressBookID, records, nil)
	return inserted, err
}

// ApplyImport creates and merges contacts in one transaction: the whole import
// either lands or nothing does.
func ApplyImport(ctx context.Context, d *db.DB, addressBookID int64, creates []PreparedImport, updates []PreparedUpdate) (inserted, updated int, err error) {
	if len(creates) == 0 && len(updates) == 0 {
		return 0, 0, nil
	}
	err = d.Write(ctx, func(tx *sql.Tx) error {
		for _, rec := range creates {
			if err := insertPreparedContact(ctx, tx, addressBookID, rec); err != nil {
				return err
			}
		}
		for _, up := range updates {
			if err := updatePreparedContact(ctx, tx, up); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("models: import contacts: %w", err)
	}
	return len(creates), len(updates), nil
}

func insertPreparedContact(ctx context.Context, tx *sql.Tx, addressBookID int64, rec PreparedImport) error {
	publicID, err := ids.NewPublicID()
	if err != nil {
		return err
	}
	etag, err := ids.Random(16)
	if err != nil {
		return err
	}
	hasPhoto := 0
	if len(rec.PhotoJPEG) > 0 {
		hasPhoto = 1
	}
	// Derive the denormalized sort keys and categories from the canonical card so imported contacts sort and filter correctly immediately (not only after a restart's backfill).
	var given, family, postal, country string
	var categories []string
	if details, err := vcardio.Parse(rec.VCardRaw); err == nil {
		given, family, postal, country = sortKeysFromDetails(details)
		categories = details.Categories
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO contacts
		   (public_id, address_book_id, full_name, org, primary_email, primary_phone, has_photo, vcard_raw, uid, etag,
		    birthday, given_name, family_name, postal_code, country)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		publicID, addressBookID, rec.FullName, nullString(rec.Org), nullString(rec.Email),
		nullString(rec.Phone), hasPhoto, rec.VCardRaw, rec.UID, etag,
		NormalizeBirthday(rec.Birthday), given, family, postal, country)
	if err != nil {
		return fmt.Errorf("insert contact: %w", err)
	}
	contactID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if hasPhoto == 1 {
		sum := sha256.Sum256(rec.PhotoJPEG)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO contact_photos (contact_id, mime_type, bytes, etag) VALUES (?, 'image/jpeg', ?, ?)`,
			contactID, rec.PhotoJPEG, hex.EncodeToString(sum[:])); err != nil {
			return fmt.Errorf("insert photo: %w", err)
		}
	}
	return insertContactCategories(ctx, tx, contactID, categories)
}

func updatePreparedContact(ctx context.Context, tx *sql.Tx, up PreparedUpdate) error {
	etag, err := ids.Random(16)
	if err != nil {
		return err
	}
	given, family, postal, country := sortKeysFromDetails(up.Details)
	name := up.Details.DisplayName()
	addPhoto := 0
	if len(up.PhotoJPEG) > 0 {
		addPhoto = 1
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE contacts
		    SET full_name = ?, org = ?, primary_email = ?, primary_phone = ?,
		        has_photo = CASE WHEN ? = 1 THEN 1 ELSE has_photo END,
		        vcard_raw = ?, etag = ?, birthday = ?,
		        given_name = ?, family_name = ?, postal_code = ?, country = ?,
		        updated_at = datetime('now')
		  WHERE id = ?`,
		name, nullString(up.Details.Org), nullString(up.Details.PrimaryEmail()), nullString(up.Details.PrimaryPhone()),
		addPhoto, up.VCardRaw, etag, NormalizeBirthday(up.Details.Birthday),
		given, family, postal, country, up.ContactID); err != nil {
		return fmt.Errorf("update contact: %w", err)
	}
	if addPhoto == 1 {
		sum := sha256.Sum256(up.PhotoJPEG)
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO contact_photos (contact_id, mime_type, bytes, etag) VALUES (?, 'image/jpeg', ?, ?)`,
			up.ContactID, up.PhotoJPEG, hex.EncodeToString(sum[:])); err != nil {
			return fmt.Errorf("insert merged photo: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM contact_categories WHERE contact_id = ?`, up.ContactID); err != nil {
		return fmt.Errorf("clear merged categories: %w", err)
	}
	return insertContactCategories(ctx, tx, up.ContactID, up.Details.Categories)
}
