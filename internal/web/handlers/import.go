package handlers

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/johannesheinz/skra/internal/auth"
	"github.com/johannesheinz/skra/internal/i18n"
	"github.com/johannesheinz/skra/internal/ids"
	"github.com/johannesheinz/skra/internal/images"
	"github.com/johannesheinz/skra/internal/importing"
	"github.com/johannesheinz/skra/internal/models"
	"github.com/johannesheinz/skra/internal/rbac"
	"github.com/johannesheinz/skra/internal/vcardio"
	"github.com/johannesheinz/skra/internal/web/templates"
)

const (
	importActionSkip      = "skip"
	importActionCreateNew = "create_new"
	importActionUpdate    = "update"
	importNewBookTarget   = "new"
)

type importRow struct {
	Index           int
	Name            string
	Emails          []string
	Phones          []string
	BirthdayISO     string
	Match           string
	MatchedName     string
	MatchedPublicID string
	Batch           bool
	Duplicate       bool
}

// ImportForm renders the unified import form (GET /import).
// The target may preselect a writable book via ?book=<publicID>.
func (h *Handlers) ImportForm(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	selected := strings.TrimSpace(r.URL.Query().Get("book"))
	data, err := h.importFormData(r.Context(), user, selected, "", "")
	if err != nil {
		h.Logger.Error("build import form failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	h.render(w, r, http.StatusOK, "import_form.html", data)
}

// ImportUpload stages an upload and redirects to its preview (POST /import).
// The form chooses an existing writable book or creates a new one; both paths
// go through the same preview, duplicate analysis and commit.
func (h *Handlers) ImportUpload(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if err := models.DeleteStaleImportUploads(r.Context(), h.DB); err != nil {
		h.Logger.Error("prune stale import uploads", "err", err)
	}
	if err := h.parseImportUpload(w, r); err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	if err := auth.VerifyCSRF(r); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	target := strings.TrimSpace(r.PostFormValue("book"))
	name := strings.TrimSpace(r.PostFormValue("name"))

	var book models.AddressBook
	created := false
	if target == "" || target == importNewBookTarget {
		if name == "" {
			h.renderImportFormError(w, r, user, importNewBookTarget, name, h.tr(r).T("msg.enter_book_name"))
			return
		}
		var err error
		book, err = models.CreateAddressBook(r.Context(), h.DB, user.ID, name, "")
		if err != nil {
			h.renderImportFormError(w, r, user, importNewBookTarget, name, h.tr(r).T("msg.book_create_failed"))
			return
		}
		created = true
	} else {
		var err error
		book, err = models.GetAddressBookByPublicID(r.Context(), h.DB, target)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		allowed, err := rbac.Can(r.Context(), h.DB, user, book.ID, rbac.Write)
		if err != nil {
			h.Logger.Error("authorize import target failed", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if !allowed.Allow {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		h.abandonCreatedBook(r.Context(), created, book.ID)
		h.renderImportFormError(w, r, user, target, name, h.tr(r).T("msg.choose_vcf"))
		return
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	if err != nil {
		h.abandonCreatedBook(r.Context(), created, book.ID)
		h.Logger.Error("read import upload failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	records, _ := importing.ParseVCards(data)
	if len(records) == 0 {
		h.abandonCreatedBook(r.Context(), created, book.ID)
		h.renderImportFormError(w, r, user, target, name, h.tr(r).T("msg.no_contacts_found"))
		return
	}

	token, err := models.CreateImportUpload(r.Context(), h.DB, book.ID, user.ID, "vcard", data, created)
	if err != nil {
		h.abandonCreatedBook(r.Context(), created, book.ID)
		h.Logger.Error("stage import failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/import/"+token, http.StatusSeeOther)
}

// ImportPreview is the dry-run page for a staged upload (GET /import/{token}).
func (h *Handlers) ImportPreview(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	upload, book, ok := h.authorizeImportUpload(w, r, user)
	if !ok {
		return
	}

	spec := dedupeSpecFromValues(r.URL.Query())
	records, malformed := importing.ParseVCards(upload.Bytes)
	candidates, err := models.DedupCandidates(r.Context(), h.DB, book.ID)
	if err != nil {
		h.Logger.Error("dedup candidates failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	classified, summary := importing.Analyze(records, candidates, spec)

	rows := make([]importRow, 0, len(classified))
	for i, c := range classified {
		emails := c.Record.Emails
		if len(emails) == 0 && c.Record.Email != "" {
			emails = []string{c.Record.Email}
		}
		phones := c.Record.Phones
		if len(phones) == 0 && c.Record.Phone != "" {
			phones = []string{c.Record.Phone}
		}
		birthday := models.NormalizeBirthday(c.Record.Birthday)
		if strings.HasPrefix(birthday, "0000-") {
			birthday = "--" + strings.TrimPrefix(birthday, "0000-")
		}
		if birthday == "" {
			birthday = strings.TrimSpace(c.Record.Birthday)
		}
		rows = append(rows, importRow{
			Index: i, Name: c.Record.FullName, Emails: emails, Phones: phones, BirthdayISO: birthday,
			Match: c.MatchKey, MatchedName: c.MatchedName, MatchedPublicID: c.MatchedPublicID,
			Batch: c.Batch, Duplicate: c.Duplicate,
		})
	}

	token := chi.URLParam(r, "token")
	data := map[string]any{
		"Book":       book,
		"PreviewURL": "/import/" + token,
		"CommitURL":  "/import/" + token + "/commit",
		"CancelURL":  "/import/" + token + "/cancel",
		"Spec":       spec,
		"New":        summary.New,
		"Duplicate":  summary.Duplicate,
		"Matches":    summary.Matches,
		"Malformed":  malformed,
		"Total":      len(records),
		"Rows":       rows,
	}
	// The criteria form swaps just the result/commit region as the selection
	// changes; the fragment needs its own CSRF token.
	if r.Header.Get("HX-Request") != "" {
		token, err := auth.IssueCSRF(w, h.CookieSecure)
		if err != nil {
			h.Logger.Error("issue csrf failed", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		data["CSRFToken"] = token
		if err := templates.RenderFragment(w, i18n.FromContext(r.Context()).Code, "import_preview_body", data); err != nil {
			h.Logger.Error("render import preview fragment failed", "err", err)
		}
		return
	}
	h.render(w, r, http.StatusOK, "import_preview.html", data)
}

// ImportCommit applies a staged import (POST /import/{token}/commit).
func (h *Handlers) ImportCommit(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if !h.checkForm(w, r) {
		return
	}
	action := r.PostFormValue("action")
	// Reject an unknown/absent action rather than silently defaulting to skip, which would quietly change which contacts get inserted.
	if action != importActionSkip && action != importActionCreateNew && action != importActionUpdate {
		http.Error(w, "invalid import action", http.StatusBadRequest)
		return
	}

	upload, book, ok := h.authorizeImportUpload(w, r, user)
	if !ok {
		return
	}
	token := chi.URLParam(r, "token")

	spec := dedupeSpecFromValues(r.PostForm)
	records, _ := importing.ParseVCards(upload.Bytes)
	candidates, err := models.DedupCandidates(r.Context(), h.DB, book.ID)
	if err != nil {
		h.Logger.Error("dedup candidates failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	classified, _ := importing.Analyze(records, candidates, spec)

	usedUIDs := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		if candidate.UID != "" {
			usedUIDs[candidate.UID] = true
		}
	}

	excluded := make(map[int]bool)
	for _, raw := range r.PostForm["exclude"] {
		if n, err := strconv.Atoi(raw); err == nil {
			excluded[n] = true
		}
	}
	creates := make([]importing.Record, 0, len(classified))
	var updates []models.PreparedUpdate
	skipped := 0
	for i, c := range classified {
		if excluded[i] {
			// Explicitly kept as a separate new contact despite the duplicate action.
			creates = append(creates, c.Record)
			continue
		}
		if !c.Duplicate || action == importActionCreateNew {
			creates = append(creates, c.Record)
			continue
		}
		switch action {
		case importActionSkip:
			skipped++
		case importActionUpdate:
			if c.ExistingID == 0 {
				// Matched an earlier record in the same file, not a stored contact.
				creates = append(creates, c.Record)
				continue
			}
			up, err := h.prepareMerge(r, c)
			if err != nil {
				h.Logger.Error("prepare merge failed", "err", err)
				http.Error(w, "internal server error", http.StatusInternalServerError)
				return
			}
			updates = append(updates, up)
		}
	}
	prepared, err := h.buildPreparedImports(creates, usedUIDs)
	if err != nil {
		h.Logger.Error("prepare import failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	inserted, updated, err := models.ApplyImport(r.Context(), h.DB, book.ID, prepared, updates)
	if err != nil {
		h.Logger.Error("import contacts failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := models.DeleteImportUpload(r.Context(), h.DB, token); err != nil {
		h.Logger.Error("delete committed import upload", "token-len", len(token), "err", err)
	}

	h.render(w, r, http.StatusOK, "import_result.html", map[string]any{
		"Book":     book,
		"Inserted": inserted,
		"Updated":  updated,
		"Skipped":  skipped,
	})
}

// prepareMerge folds one matched record into its stored contact, unioning the
// multi-value fields and keeping the stored photo when there is one.
func (h *Handlers) prepareMerge(r *http.Request, c importing.Classified) (models.PreparedUpdate, error) {
	raw, uid, hasPhoto, existing, err := models.GetContactMergeSource(r.Context(), h.DB, c.ExistingID)
	if err != nil {
		return models.PreparedUpdate{}, err
	}
	incoming, err := vcardio.Parse(c.Record.CanonicalRaw)
	if err != nil {
		return models.PreparedUpdate{}, err
	}
	merged := vcardio.MergeDetails(existing, incoming)
	vcardRaw, err := vcardio.EncodeMerged(raw, merged, uid)
	if err != nil {
		return models.PreparedUpdate{}, err
	}
	var jpeg []byte
	if !hasPhoto && len(c.Record.PhotoData) > 0 {
		if processed, err := images.Process(c.Record.PhotoData); err == nil {
			jpeg = processed
		}
	}
	return models.PreparedUpdate{
		ContactID: c.ExistingID, UID: uid, VCardRaw: vcardRaw, Details: merged, PhotoJPEG: jpeg,
	}, nil
}

// dedupeSpecFromValues reads the selected match keys. Without the explicit
// criteria marker (the initial preview load) the safe UID+email default applies,
// so clearing every checkbox still means "match nothing".
func dedupeSpecFromValues(values url.Values) importing.Spec {
	if !values.Has("criteria") {
		return importing.DefaultSpec()
	}
	spec := importing.Spec{}
	for _, key := range values["key"] {
		switch key {
		case "uid":
			spec.ByUID = true
		case "email":
			spec.ByEmail = true
		case "phone":
			spec.ByPhone = true
		case "name_birthday":
			spec.ByNameBirthday = true
		}
	}
	return spec
}

// ImportCancel discards a staged upload (POST /import/{token}/cancel).
// If the import created the book, the still-empty book is removed again.
func (h *Handlers) ImportCancel(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if !h.checkForm(w, r) {
		return
	}
	upload, book, ok := h.authorizeImportUpload(w, r, user)
	if !ok {
		return
	}
	token := chi.URLParam(r, "token")
	if err := models.DeleteImportUpload(r.Context(), h.DB, token); err != nil {
		h.Logger.Error("delete cancelled import upload", "token-len", len(token), "err", err)
	}
	redirect := "/books/" + book.PublicID
	if upload.CreatedBook {
		removed, err := models.DeleteEmptyAddressBook(r.Context(), h.DB, book.ID)
		if err != nil {
			h.Logger.Error("delete empty import book failed", "err", err)
		}
		if removed {
			redirect = "/books"
		}
	}
	http.Redirect(w, r, redirect, http.StatusSeeOther)
}

func (h *Handlers) parseImportUpload(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(maxUploadMemory); err != nil {
		return fmt.Errorf("upload too large or malformed")
	}
	return nil
}

func (h *Handlers) importFormData(ctx context.Context, user models.User, selected, name, errMsg string) (map[string]any, error) {
	books, err := models.ListAddressBooks(ctx, h.DB, user)
	if err != nil {
		return nil, err
	}
	writable := make([]models.AddressBookListItem, 0, len(books))
	for _, book := range books {
		if book.Manage {
			writable = append(writable, book)
		}
	}
	if selected == "" {
		selected = importNewBookTarget
	}
	return map[string]any{
		"Books":        writable,
		"SelectedBook": selected,
		"Name":         name,
		"Error":        errMsg,
	}, nil
}

func (h *Handlers) renderImportFormError(w http.ResponseWriter, r *http.Request, user models.User, selected, name, msg string) {
	data, err := h.importFormData(r.Context(), user, selected, name, msg)
	if err != nil {
		h.Logger.Error("build import form failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	h.render(w, r, http.StatusUnprocessableEntity, "import_form.html", data)
}

func (h *Handlers) abandonCreatedBook(ctx context.Context, created bool, bookID int64) {
	if !created {
		return
	}
	if _, err := models.DeleteEmptyAddressBook(ctx, h.DB, bookID); err != nil {
		h.Logger.Error("delete abandoned import book failed", "err", err)
	}
}

// authorizeImportUpload loads the staged upload and its book, requiring write
// access. Unknown tokens and books the user cannot manage are both 404.
func (h *Handlers) authorizeImportUpload(w http.ResponseWriter, r *http.Request, user models.User) (models.ImportUpload, models.AddressBook, bool) {
	token := chi.URLParam(r, "token")
	upload, err := models.GetImportUpload(r.Context(), h.DB, token)
	if err != nil {
		http.NotFound(w, r)
		return models.ImportUpload{}, models.AddressBook{}, false
	}
	book, err := models.GetAddressBookByID(r.Context(), h.DB, upload.BookID)
	if err != nil {
		http.NotFound(w, r)
		return models.ImportUpload{}, models.AddressBook{}, false
	}
	allowed, err := rbac.Can(r.Context(), h.DB, user, book.ID, rbac.Write)
	if err != nil {
		h.Logger.Error("authorize import upload failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return models.ImportUpload{}, models.AddressBook{}, false
	}
	if !allowed.Allow {
		http.NotFound(w, r)
		return models.ImportUpload{}, models.AddressBook{}, false
	}
	return upload, book, true
}

// buildPreparedImports converts parsed records into insertable rows, minting a fresh uid (and preserving the rest of the card) whenever a record has no uid or collides with one already used, and normalizing any embedded photo.
// usedUIDs is seeded with the uids already present in the target book and is mutated as uids are consumed.
func (h *Handlers) buildPreparedImports(records []importing.Record, usedUIDs map[string]bool) ([]models.PreparedImport, error) {
	prepared := make([]models.PreparedImport, 0, len(records))
	for _, rec := range records {
		uid, raw := rec.UID, rec.CanonicalRaw
		if uid == "" || usedUIDs[uid] {
			minted, err := ids.Random(16)
			if err != nil {
				return nil, err
			}
			uid = minted
			rebased, err := vcardio.WithUID(rec.CanonicalRaw, uid)
			if err != nil {
				return nil, fmt.Errorf("re-mint import uid: %w", err)
			}
			raw = rebased
		}
		usedUIDs[uid] = true

		var jpeg []byte
		if len(rec.PhotoData) > 0 {
			if processed, err := images.Process(rec.PhotoData); err == nil {
				jpeg = processed
			}
		}
		prepared = append(prepared, models.PreparedImport{
			FullName: rec.FullName, Org: rec.Org, Email: rec.Email, Phone: rec.Phone,
			Birthday: rec.Birthday, VCardRaw: raw, UID: uid, PhotoJPEG: jpeg,
		})
	}
	return prepared, nil
}
