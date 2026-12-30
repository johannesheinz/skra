package models

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/johannesheinz/skra/internal/db"
	"github.com/johannesheinz/skra/internal/ids"
)

// ErrAddressBookNotFound is returned when an address book lookup matches no row.
var ErrAddressBookNotFound = errors.New("models: address book not found")

// AddressBook is a collection of contacts owned by a user.
type AddressBook struct {
	ID          int64
	PublicID    string
	Name        string
	Description string
	OwnerID     int64
	// ColorIndex is the chosen palette bucket, or -1 for the legacy
	// derive-from-id behaviour.
	ColorIndex int
}

// BookColorCount is the size of the book-colour palette; it must match the number
// of .book-color-N rules in the stylesheet. The colour is taken from the book's
// sequential id (not a hash of public_id), so distinct books created in
// sequence never share a colour up to this many books.
const BookColorCount = 12

// Color returns the book's colour-palette bucket for the per-book visual cue.
// An explicitly chosen colour wins; otherwise the sequential id keeps old books
// stable and gives new ones distinct colours.
func (b AddressBook) Color() int {
	if b.ColorIndex >= 0 && b.ColorIndex < BookColorCount {
		return b.ColorIndex
	}
	return int(b.ID % BookColorCount)
}

// bookColorOrder is the palette sorted by hue (red → orange → gold → lime →
// green → cyan → blue → purple → magenta → pink), with the two neutral tones
// last. The values are the .book-color-N buckets from the stylesheet.
var bookColorOrder = []int{3, 1, 5, 9, 2, 6, 0, 4, 10, 7, 8, 11}

// BookColorIndices returns the palette values for the colour picker, in display order.
func BookColorIndices() []int {
	return append([]int(nil), bookColorOrder...)
}

// AddressBookListItem is an address book plus its contact count, for listings.
// Manage reports whether the viewing user may manage the book (admin, owner, or
// a manager grant), so the overview can offer edit/share/delete per row.
type AddressBookListItem struct {
	AddressBook
	ContactCount int
	Manage       bool
	// Access is the viewer's role on the book: "owner", "manager", "viewer", or
	// "admin" (an admin who is neither owner nor member).
	Access string
}

// CreateAddressBook creates a book and grants its owner a manager membership in one transaction, so the owner can immediately manage it via the normal RBAC path.
// The name must be non-empty.
func CreateAddressBook(ctx context.Context, d *db.DB, ownerID int64, name, description string, color ...int) (AddressBook, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return AddressBook{}, fmt.Errorf("models: address book name must not be empty")
	}
	colorIndex := -1
	if len(color) > 0 {
		if color[0] < 0 || color[0] >= BookColorCount {
			return AddressBook{}, fmt.Errorf("models: invalid address book colour %d", color[0])
		}
		colorIndex = color[0]
	}
	publicID, err := ids.NewPublicID()
	if err != nil {
		return AddressBook{}, err
	}

	var id int64
	err = d.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO address_books (public_id, name, description, owner_id, color) VALUES (?, ?, ?, ?, ?)`,
			publicID, name, nullString(description), ownerID, colorIndex)
		if err != nil {
			return fmt.Errorf("insert address book: %w", err)
		}
		id, err = res.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO address_book_members (address_book_id, user_id, access_level, granted_by)
			 VALUES (?, ?, ?, ?)`,
			id, ownerID, AccessManager, ownerID); err != nil {
			return fmt.Errorf("insert owner grant: %w", err)
		}
		return nil
	})
	if err != nil {
		return AddressBook{}, fmt.Errorf("models: create address book: %w", err)
	}

	return AddressBook{ID: id, PublicID: publicID, Name: name, Description: description, OwnerID: ownerID, ColorIndex: colorIndex}, nil
}

// GetAddressBookByPublicID resolves a book by its public id.
func GetAddressBookByPublicID(ctx context.Context, d *db.DB, publicID string) (AddressBook, error) {
	var b AddressBook
	var description sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT id, public_id, name, description, owner_id, color FROM address_books WHERE public_id = ?`,
		publicID).Scan(&b.ID, &b.PublicID, &b.Name, &description, &b.OwnerID, &b.ColorIndex)
	if errors.Is(err, sql.ErrNoRows) {
		return AddressBook{}, ErrAddressBookNotFound
	}
	if err != nil {
		return AddressBook{}, fmt.Errorf("models: get address book: %w", err)
	}
	b.Description = description.String
	return b, nil
}

// GetAddressBookByID resolves a book by its internal id.
func GetAddressBookByID(ctx context.Context, d *db.DB, id int64) (AddressBook, error) {
	var b AddressBook
	var description sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT id, public_id, name, description, owner_id, color FROM address_books WHERE id = ?`,
		id).Scan(&b.ID, &b.PublicID, &b.Name, &description, &b.OwnerID, &b.ColorIndex)
	if errors.Is(err, sql.ErrNoRows) {
		return AddressBook{}, ErrAddressBookNotFound
	}
	if err != nil {
		return AddressBook{}, fmt.Errorf("models: get address book by id: %w", err)
	}
	b.Description = description.String
	return b, nil
}

// UpdateAddressBook updates a book's name and description, and its colour when
// one is supplied, then bumps updated_at.
func UpdateAddressBook(ctx context.Context, d *db.DB, id int64, name, description string, color ...int) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("models: address book name must not be empty")
	}
	if len(color) > 0 {
		if color[0] < 0 || color[0] >= BookColorCount {
			return fmt.Errorf("models: invalid address book colour %d", color[0])
		}
		_, err := d.ExecWrite(ctx,
			`UPDATE address_books SET name = ?, description = ?, color = ?, updated_at = datetime('now') WHERE id = ?`,
			name, nullString(description), color[0], id)
		if err != nil {
			return fmt.Errorf("models: update address book: %w", err)
		}
		return nil
	}
	_, err := d.ExecWrite(ctx,
		`UPDATE address_books SET name = ?, description = ?, updated_at = datetime('now') WHERE id = ?`,
		name, nullString(description), id)
	if err != nil {
		return fmt.Errorf("models: update address book: %w", err)
	}
	return nil
}

// DeleteAddressBook removes a book; its contacts (and their photos) cascade.
func DeleteAddressBook(ctx context.Context, d *db.DB, id int64) error {
	// share_links.target_id is a polymorphic reference with no FK, so its rows must be purged explicitly, in the same transaction and before the book and its cascaded contacts are removed:
	// the book's own share links, and the share links of every contact in the book.
	err := d.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM share_links WHERE scope = 'book' AND target_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM share_links WHERE scope = 'contact' AND target_id IN (SELECT id FROM contacts WHERE address_book_id = ?)`, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM address_books WHERE id = ?`, id)
		return err
	})
	if err != nil {
		return fmt.Errorf("models: delete address book: %w", err)
	}
	return nil
}

// ListAddressBooks returns the books visible to a user: all books for an admin, otherwise books the user owns or holds a grant on, each with its contact count.
func ListAddressBooks(ctx context.Context, d *db.DB, user User) ([]AddressBookListItem, error) {
	const countExpr = `(SELECT COUNT(*) FROM contacts c WHERE c.address_book_id = ab.id)`
	var (
		rows *sql.Rows
		err  error
	)
	// The viewer's grant level on each book (NULL when they hold none), used to derive Manage and Access.
	levelExpr := `(SELECT access_level FROM address_book_members m4 WHERE m4.address_book_id = ab.id AND m4.user_id = ?)`
	if user.Role == RoleAdmin {
		rows, err = d.QueryContext(ctx,
			`SELECT ab.id, ab.public_id, ab.name, ab.description, ab.owner_id, ab.color, `+countExpr+`, `+levelExpr+`
			 FROM address_books ab ORDER BY ab.name COLLATE NOCASE`, user.ID)
	} else {
		rows, err = d.QueryContext(ctx,
			`SELECT ab.id, ab.public_id, ab.name, ab.description, ab.owner_id, ab.color, `+countExpr+`, `+levelExpr+`
			 FROM address_books ab
			 WHERE ab.owner_id = ?
			    OR EXISTS (SELECT 1 FROM address_book_members m WHERE m.address_book_id = ab.id AND m.user_id = ?)
			 ORDER BY ab.name COLLATE NOCASE`, user.ID, user.ID, user.ID)
	}
	if err != nil {
		return nil, fmt.Errorf("models: list address books: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var items []AddressBookListItem
	for rows.Next() {
		var it AddressBookListItem
		var description, myLevel sql.NullString
		if err := rows.Scan(&it.ID, &it.PublicID, &it.Name, &description, &it.OwnerID, &it.ColorIndex, &it.ContactCount, &myLevel); err != nil {
			return nil, fmt.Errorf("models: scan address book: %w", err)
		}
		it.Description = description.String
		switch {
		case it.OwnerID == user.ID:
			it.Access = "owner"
		case myLevel.Valid && myLevel.String != "":
			it.Access = myLevel.String
		case user.Role == RoleAdmin:
			it.Access = "admin"
		}
		it.Manage = it.Access == "owner" || it.Access == AccessManager || user.Role == RoleAdmin
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("models: iterate address books: %w", err)
	}
	return items, nil
}

// nullString stores empty descriptions as SQL NULL.
func nullString(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}
