package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/johannesheinz/skra/internal/auth"
	"github.com/johannesheinz/skra/internal/i18n"
	"github.com/johannesheinz/skra/internal/models"
	"github.com/johannesheinz/skra/internal/rbac"
	"github.com/johannesheinz/skra/internal/web/templates"
)

// BooksList shows the address books visible to the current user (GET /books).
func (h *Handlers) BooksList(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if h.renderSearchFragment(w, r, user) {
		return
	}
	books, err := models.ListAddressBooks(r.Context(), h.DB, user)
	if err != nil {
		h.Logger.Error("list address books failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	data := map[string]any{"Books": books}
	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		sd, err := h.searchData(r, user, q)
		if err != nil {
			h.Logger.Error("books search failed", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		for k, v := range sd {
			data[k] = v
		}
	}
	h.render(w, r, http.StatusOK, "books_list.html", data)
}

// BookNew renders the create form (GET /books/new).
func (h *Handlers) BookNew(w http.ResponseWriter, r *http.Request) {
	// Cancel returns to where creation was started (the dashboard or the overview); default to the overview.
	ret := safeReturnOr(r.URL.Query().Get("return"), "/books")
	h.render(w, r, http.StatusOK, "book_form.html", map[string]any{
		"HeadingKey": "book_form.new",
		"FormAction": "/books",
		"CancelURL":  ret,
		"ShowColor":  true,
		"BookColor":  0,
		"BookColors": models.BookColorIndices(),
	})
}

// BookCreate creates a book owned by the current user (POST /books).
func (h *Handlers) BookCreate(w http.ResponseWriter, r *http.Request) {
	if !h.checkForm(w, r) {
		return
	}
	user, _ := auth.UserFromContext(r.Context())
	name := r.PostFormValue("name")
	description := r.PostFormValue("description")
	color, colorOK := parseBookColor(r)
	if !colorOK {
		h.render(w, r, http.StatusUnprocessableEntity, "book_form.html", map[string]any{
			"HeadingKey":  "book_form.new",
			"FormAction":  "/books",
			"CancelURL":   safeReturnOr(r.PostFormValue("return"), "/books"),
			"Name":        name,
			"Description": description,
			"Error":       h.tr(r).T("msg.invalid_color"),
			"ShowColor":   true,
			"BookColor":   0,
			"BookColors":  models.BookColorIndices(),
		})
		return
	}

	book, err := models.CreateAddressBook(r.Context(), h.DB, user.ID, name, description, color)
	if err != nil {
		h.render(w, r, http.StatusUnprocessableEntity, "book_form.html", map[string]any{
			"HeadingKey":  "book_form.new",
			"FormAction":  "/books",
			"CancelURL":   safeReturnOr(r.PostFormValue("return"), "/books"),
			"Name":        name,
			"Description": description,
			"Error":       h.tr(r).T("msg.name_required"),
			"ShowColor":   true,
			"BookColor":   color,
			"BookColors":  models.BookColorIndices(),
		})
		return
	}
	// On success go forward to the new (empty) book so contacts can be added.
	http.Redirect(w, r, "/books/"+book.PublicID, http.StatusSeeOther)
}

// BookShow renders a book's detail with its contacts (GET /books/{publicID}), supporting a search query (?q=) and pagination (?page=).
func (h *Handlers) BookShow(w http.ResponseWriter, r *http.Request) {
	book, user, ok := h.authorizeBook(w, r, rbac.Read)
	if !ok {
		return
	}
	canManage, err := rbac.Can(r.Context(), h.DB, user, book.ID, rbac.Write)
	if err != nil {
		h.Logger.Error("authorize book manage failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	prefs, err := models.GetPreferences(r.Context(), h.DB, user.ID)
	if err != nil {
		h.Logger.Error("get preferences failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	sort := prefs.List.SortKey()
	desc := prefs.List.Desc
	limit, showAll := prefs.List.PageLimit()
	// The size the selector should show as chosen: the "all" sentinel, or the effective limit (so the default 0 shows as its real value, e.g. 25).
	selectedSize := limit
	if showAll {
		selectedSize = -1
	}

	query := r.URL.Query().Get("q")
	selectedCategories := r.URL.Query()["category"]
	page := parsePage(r.URL.Query().Get("page"))
	offset := (page - 1) * limit
	if showAll {
		page, offset = 1, 0
	}
	contacts, total, err := models.ListContactsFiltered(r.Context(), h.DB, book.ID, query, sort, desc, selectedCategories, limit, offset)
	if err != nil {
		h.Logger.Error("list contacts failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	availableCategories, err := models.ListCategories(r.Context(), h.DB, book.ID)
	if err != nil {
		h.Logger.Error("list categories failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	selectedCategorySet := make(map[string]bool, len(selectedCategories))
	for _, category := range selectedCategories {
		selectedCategorySet[category] = true
	}

	cards := buildContactCards(contacts,
		func(pid string) string { return "/contacts/" + pid },
		func(pid string) string { return "/contacts/" + pid + "/photo" })

	data := map[string]any{
		"Book":         book,
		"CanManage":    canManage.Allow,
		"Cards":        cards,
		"Query":        query,
		"Total":        total,
		"Page":         page,
		"Sort":         sort,
		"Desc":         desc,
		"SelectedSize": selectedSize,
		"ShowAll":      showAll,
		"SortOptions":  models.AllowedSorts,
		"PageSizes":    models.AllowedPageSizes,
		// Where the list-prefs form returns to: this book with its current search and category filter, reset to page 1 (page offsets change when size/sort change).
		"ListPrefsReturn":    bookContactsURL(book.PublicID, query, selectedCategories, 1),
		"Categories":         availableCategories,
		"SelectedCategories": selectedCategorySet,
	}
	if len(selectedCategories) > 0 {
		data["ClearURL"] = bookContactsURL(book.PublicID, query, nil, 1)
	}
	if !showAll {
		totalPages := (total + limit - 1) / limit
		data["TotalPages"] = totalPages
		if page > 1 {
			data["PrevURL"] = bookContactsURL(book.PublicID, query, selectedCategories, page-1)
		}
		if page < totalPages {
			data["NextURL"] = bookContactsURL(book.PublicID, query, selectedCategories, page+1)
		}
	}
	// Live search swaps just the results region; the search box lives outside it
	// and keeps focus. The list-prefs form inside needs a fresh CSRF token, which
	// the full-page render would otherwise inject.
	if r.Header.Get("HX-Request") != "" {
		token, err := auth.IssueCSRF(w, h.CookieSecure)
		if err != nil {
			h.Logger.Error("issue csrf failed", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		data["CSRFToken"] = token
		if err := templates.RenderFragment(w, i18n.FromContext(r.Context()).Code, "book_results", data); err != nil {
			h.Logger.Error("render book results fragment failed", "err", err)
		}
		return
	}
	h.render(w, r, http.StatusOK, "book_show.html", data)
}

// BookEdit renders the edit form (GET /books/{publicID}/edit).
func (h *Handlers) BookEdit(w http.ResponseWriter, r *http.Request) {
	book, _, ok := h.authorizeBook(w, r, rbac.Write)
	if !ok {
		return
	}
	// Return to wherever the edit was opened from (the overview or the book's own
	// page); default to the book so a bare link still behaves sensibly.
	ret := safeReturnOr(r.URL.Query().Get("return"), "/books/"+book.PublicID)
	h.render(w, r, http.StatusOK, "book_form.html", map[string]any{
		"HeadingKey":  "book_form.edit",
		"FormAction":  "/books/" + book.PublicID + "/edit",
		"CancelURL":   ret,
		"Name":        book.Name,
		"Description": book.Description,
		"ShowColor":   true,
		"BookColor":   book.Color(),
		"BookColors":  models.BookColorIndices(),
	})
}

// BookUpdate applies an edit (POST /books/{publicID}/edit).
func (h *Handlers) BookUpdate(w http.ResponseWriter, r *http.Request) {
	book, _, ok := h.authorizeBook(w, r, rbac.Write)
	if !ok {
		return
	}
	if !h.checkForm(w, r) {
		return
	}
	name := r.PostFormValue("name")
	description := r.PostFormValue("description")
	ret := safeReturnOr(r.PostFormValue("return"), "/books/"+book.PublicID)
	color, colorOK := parseBookColor(r)
	if !colorOK {
		h.render(w, r, http.StatusUnprocessableEntity, "book_form.html", map[string]any{
			"HeadingKey":  "book_form.edit",
			"FormAction":  "/books/" + book.PublicID + "/edit",
			"CancelURL":   ret,
			"Name":        name,
			"Description": description,
			"Error":       h.tr(r).T("msg.invalid_color"),
			"ShowColor":   true,
			"BookColor":   book.Color(),
			"BookColors":  models.BookColorIndices(),
		})
		return
	}

	if err := models.UpdateAddressBook(r.Context(), h.DB, book.ID, name, description, color); err != nil {
		h.render(w, r, http.StatusUnprocessableEntity, "book_form.html", map[string]any{
			"HeadingKey":  "book_form.edit",
			"FormAction":  "/books/" + book.PublicID + "/edit",
			"CancelURL":   ret,
			"Name":        name,
			"Description": description,
			"Error":       h.tr(r).T("msg.name_required"),
			"ShowColor":   true,
			"BookColor":   color,
			"BookColors":  models.BookColorIndices(),
		})
		return
	}
	http.Redirect(w, r, ret, http.StatusSeeOther)
}

// BookDelete removes a book and its contents (POST /books/{publicID}/delete).
func (h *Handlers) BookDelete(w http.ResponseWriter, r *http.Request) {
	book, _, ok := h.authorizeBook(w, r, rbac.Write)
	if !ok {
		return
	}
	if !h.checkForm(w, r) {
		return
	}
	if err := models.DeleteAddressBook(r.Context(), h.DB, book.ID); err != nil {
		h.Logger.Error("delete address book failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/books", http.StatusSeeOther)
}

// parseBookColor reads the palette index from the form; a missing value means
// the first colour, an out-of-range value is rejected.
func parseBookColor(r *http.Request) (int, bool) {
	raw := strings.TrimSpace(r.PostFormValue("color"))
	if raw == "" {
		return 0, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n >= models.BookColorCount {
		return 0, false
	}
	return n, true
}

// authorizeBook resolves the {publicID} book and enforces action.
// It writes the appropriate response (404 when the book is not visible to the user, 403 when visible but the action is not permitted) and returns ok=false in those cases.
func (h *Handlers) authorizeBook(w http.ResponseWriter, r *http.Request, action rbac.Action) (models.AddressBook, models.User, bool) {
	user, _ := auth.UserFromContext(r.Context())
	publicID := chi.URLParam(r, "publicID")

	book, err := models.GetAddressBookByPublicID(r.Context(), h.DB, publicID)
	if err != nil {
		if !errors.Is(err, models.ErrAddressBookNotFound) {
			h.Logger.Error("get address book failed", "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return models.AddressBook{}, models.User{}, false
		}
		http.NotFound(w, r)
		return models.AddressBook{}, models.User{}, false
	}

	decision, err := rbac.Can(r.Context(), h.DB, user, book.ID, action)
	if err != nil {
		h.Logger.Error("authorize book failed", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return models.AddressBook{}, models.User{}, false
	}
	if !decision.Visible {
		http.NotFound(w, r)
		return models.AddressBook{}, models.User{}, false
	}
	if !decision.Allow {
		http.Error(w, "forbidden", http.StatusForbidden)
		return models.AddressBook{}, models.User{}, false
	}
	return book, user, true
}

// checkForm parses the form and verifies the CSRF token, writing an error response and returning false on failure.
func (h *Handlers) checkForm(w http.ResponseWriter, r *http.Request) bool {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	if err := auth.VerifyCSRF(r); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	return true
}
