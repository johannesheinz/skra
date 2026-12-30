package web

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/johannesheinz/skra/internal/auth"
	"github.com/johannesheinz/skra/internal/models"
	"github.com/johannesheinz/skra/internal/testutil"
	"github.com/johannesheinz/skra/internal/vcardio"
)

const importVCF = "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Jane Doe\r\nEMAIL:jane@acme.test\r\nTEL:+49 721 123\r\nBDAY:1990-04-01\r\nUID:uid-jane\r\nCATEGORIES:Member\r\nEND:VCARD\r\n" +
	"BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Bob Roe\r\nEMAIL:bob@roe.test\r\nEND:VCARD\r\n"

func uploadImport(t *testing.T, router http.Handler, session, csrf *http.Cookie, token, target, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField(auth.CSRFFormField, token)
	_ = mw.WriteField("book", target)
	_ = mw.WriteField("name", name)
	fw, _ := mw.CreateFormFile("file", "contacts.vcf")
	_, _ = fw.Write([]byte(body))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/import", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(session)
	req.AddCookie(csrf)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// stageImport uploads the file and follows the redirect to the preview page,
// returning the preview URL, body, and a fresh CSRF token/cookie for the commit.
func stageImport(t *testing.T, router http.Handler, session, csrf *http.Cookie, token, target, name, body string) (string, string, string, *http.Cookie) {
	t.Helper()
	rec := uploadImport(t, router, session, csrf, token, target, name, body)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("upload = %d, want 303; body:\n%s", rec.Code, rec.Body.String())
	}
	previewURL := rec.Header().Get("Location")
	if !strings.HasPrefix(previewURL, "/import/") {
		t.Fatalf("redirect location = %q, want /import/{token}", previewURL)
	}
	preview, token2, csrf2 := authedGet(t, router, session, previewURL)
	if preview.Code != http.StatusOK {
		t.Fatalf("preview = %d, want 200", preview.Code)
	}
	return previewURL, preview.Body.String(), token2, csrf2
}

func TestImportFlow(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	owner := seedUser(t, d, "owner", "pw", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	session := sessionCookieFor(t, d, owner.ID)

	_, token, csrf := authedGet(t, router, session, "/import?book="+book.PublicID)
	previewURL, body, commitToken, commitCSRF := stageImport(t, router, session, csrf, token, book.PublicID, "", importVCF)
	if !strings.Contains(body, "data-summary-new>2</strong> of <strong>2</strong> new") || !strings.Contains(body, "Jane Doe") || !strings.Contains(body, "1990-04-01") {
		t.Fatalf("preview missing expected content:\n%s", body)
	}

	commit := authedPostForm(router, session, commitCSRF, previewURL+"/commit", url.Values{
		auth.CSRFFormField: {commitToken}, "action": {"skip"},
	})
	if commit.Code != http.StatusOK || !strings.Contains(commit.Body.String(), "Imported 2 contacts") {
		t.Fatalf("commit = %d, body:\n%s", commit.Code, commit.Body.String())
	}

	contacts, total, _ := models.ListContacts(ctx, d, book.ID, "", "", false, 50, 0)
	if total != 2 || len(contacts) != 2 {
		t.Errorf("after import total=%d, want 2", total)
	}
	categories, _ := models.ListCategories(ctx, d, book.ID)
	if len(categories) != 1 || categories[0] != "Member" {
		t.Errorf("imported categories = %v, want [Member]", categories)
	}
}

func TestImportNewBookAllowedForNonAdmin(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	user := seedUser(t, d, "alice", "pw", models.RoleUser)
	session := sessionCookieFor(t, d, user.ID)

	page, token, csrf := authedGet(t, router, session, "/books")
	if !strings.Contains(page.Body.String(), `href="/import"`) {
		t.Error("user should see the import action on the overview")
	}
	if form := get(router, "/import", session); form.Code != http.StatusOK {
		t.Errorf("import page = %d, want 200", form.Code)
	}

	previewURL, _, commitToken, commitCSRF := stageImport(t, router, session, csrf, token, "new", "Alice's Import", importVCF)
	commit := authedPostForm(router, session, commitCSRF, previewURL+"/commit", url.Values{
		auth.CSRFFormField: {commitToken}, "action": {"skip"},
	})
	if commit.Code != http.StatusOK || !strings.Contains(commit.Body.String(), "Imported 2 contacts") {
		t.Fatalf("commit = %d, body:\n%s", commit.Code, commit.Body.String())
	}

	books, _ := models.ListAddressBooks(ctx, d, user)
	found := false
	for i := range books {
		if books[i].Name == "Alice's Import" {
			found = true
		}
	}
	if !found {
		t.Errorf("imported book not created for non-admin; have %+v", books)
	}
}

func TestImportSkipsDuplicates(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	owner := seedUser(t, d, "owner", "pw", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	// Pre-existing contact with the same UID as Jane in the file.
	if _, err := d.ExecWrite(ctx,
		`INSERT INTO contacts (public_id, address_book_id, full_name, vcard_raw, uid, etag)
		 VALUES ('pid', ?, 'Existing Jane', 'BEGIN:VCARD', 'uid-jane', 'e')`, book.ID); err != nil {
		t.Fatalf("seed: %v", err)
	}
	session := sessionCookieFor(t, d, owner.ID)

	_, token, csrf := authedGet(t, router, session, "/import?book="+book.PublicID)
	previewURL, body, commitToken, commitCSRF := stageImport(t, router, session, csrf, token, book.PublicID, "", importVCF)
	if !strings.Contains(body, "data-summary-new>1</strong> of <strong>2</strong> new") || !strings.Contains(body, "data-summary-duplicate>1</strong>") || !strings.Contains(body, "Existing Jane") {
		t.Errorf("preview should show 1 new / 1 duplicate:\n%s", body)
	}
	commit := authedPostForm(router, session, commitCSRF, previewURL+"/commit", url.Values{
		auth.CSRFFormField: {commitToken}, "action": {"skip"},
	})
	if !strings.Contains(commit.Body.String(), "Imported 1 contact") {
		t.Errorf("expected 1 imported, got:\n%s", commit.Body.String())
	}
}

func TestImportExcludeRowImportsAsNew(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	owner := seedUser(t, d, "owner", "pw", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	if _, err := d.ExecWrite(ctx,
		`INSERT INTO contacts (public_id, address_book_id, full_name, vcard_raw, uid, etag)
		 VALUES ('pid', ?, 'Existing Jane', 'BEGIN:VCARD', 'uid-jane', 'e')`, book.ID); err != nil {
		t.Fatalf("seed: %v", err)
	}
	session := sessionCookieFor(t, d, owner.ID)

	_, token, csrf := authedGet(t, router, session, "/import?book="+book.PublicID)
	previewURL, body, commitToken, commitCSRF := stageImport(t, router, session, csrf, token, book.PublicID, "", importVCF)
	if !strings.Contains(body, `name="exclude" value="0"`) {
		t.Fatalf("duplicate row has no exclude checkbox:\n%s", body)
	}

	commit := authedPostForm(router, session, commitCSRF, previewURL+"/commit", url.Values{
		auth.CSRFFormField: {commitToken}, "action": {"skip"}, "criteria": {"1"},
		"key": {"uid", "email"}, "exclude": {"0"},
	})
	if commit.Code != http.StatusOK || !strings.Contains(commit.Body.String(), "Imported 2 contacts") {
		t.Fatalf("commit = %d, body:\n%s", commit.Code, commit.Body.String())
	}
	if _, total, _ := models.ListContacts(ctx, d, book.ID, "", "", false, 50, 0); total != 3 {
		t.Errorf("after excluded duplicate total=%d, want 3 (stored + new Jane + Bob)", total)
	}
}

func TestImportRequiresManager(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	owner := seedUser(t, d, "owner", "pw", models.RoleUser)
	viewer := seedUser(t, d, "viewer", "pw", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	if _, err := d.ExecWrite(ctx,
		`INSERT INTO address_book_members (address_book_id, user_id, access_level) VALUES (?, ?, ?)`,
		book.ID, viewer.ID, models.AccessViewer); err != nil {
		t.Fatalf("grant: %v", err)
	}
	session := sessionCookieFor(t, d, viewer.ID)

	// The book is not offered as a target, and posting it directly is refused.
	form, token, csrf := authedGet(t, router, session, "/import")
	if strings.Contains(form.Body.String(), book.PublicID) {
		t.Error("viewer should not be offered a read-only book as an import target")
	}
	rec := uploadImport(t, router, session, csrf, token, book.PublicID, "", importVCF)
	if rec.Code != http.StatusForbidden {
		t.Errorf("viewer upload = %d, want 403", rec.Code)
	}
}

func TestImportCancelRemovesEmptyBook(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	owner := seedUser(t, d, "owner", "pw", models.RoleUser)
	session := sessionCookieFor(t, d, owner.ID)

	_, token, csrf := authedGet(t, router, session, "/import")
	previewURL, _, commitToken, commitCSRF := stageImport(t, router, session, csrf, token, "new", "Cancelled Import", importVCF)
	cancel := authedPostForm(router, session, commitCSRF, previewURL+"/cancel", url.Values{
		auth.CSRFFormField: {commitToken},
	})
	if cancel.Code != http.StatusSeeOther {
		t.Fatalf("cancel = %d, want 303", cancel.Code)
	}
	books, _ := models.ListAddressBooks(ctx, d, owner)
	for i := range books {
		if books[i].Name == "Cancelled Import" {
			t.Error("cancelled import left its empty book behind")
		}
	}
}

func TestImportUpdateExistingMerges(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	owner := seedUser(t, d, "owner", "pw", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	existing, err := models.CreateContact(ctx, d, book.ID, models.ContactInput{
		GivenName: "Jane", FamilyName: "Doe", PrimaryEmail: "jane@acme.test",
		Phones:     []vcardio.Typed{{Type: "home", Value: "0721 111"}},
		Addresses:  []vcardio.Address{{Type: "home", Street: "1 Main", City: "Town", PostalCode: "11111"}},
		Categories: []string{"Member"},
	})
	if err != nil {
		t.Fatalf("seed contact: %v", err)
	}
	session := sessionCookieFor(t, d, owner.ID)

	vcf := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:other-uid\r\nFN:Jane Doe\r\nN:Doe;Jane;;;\r\n" +
		"EMAIL:jane@acme.test\r\nTEL;TYPE=cell:+49 172 222\r\n" +
		"ADR;TYPE=home:;;2 Side;Town;;12345;Germany\r\nCATEGORIES:Friends\r\nEND:VCARD\r\n"

	_, token, csrf := authedGet(t, router, session, "/import?book="+book.PublicID)
	previewURL, body, commitToken, commitCSRF := stageImport(t, router, session, csrf, token, book.PublicID, "", vcf)
	if !strings.Contains(body, "data-summary-duplicate>1</strong>") || !strings.Contains(body, "<strong>jane@acme.test</strong>") {
		t.Fatalf("preview should show a duplicate:\n%s", body)
	}

	commit := authedPostForm(router, session, commitCSRF, previewURL+"/commit", url.Values{
		auth.CSRFFormField: {commitToken}, "action": {"update"}, "criteria": {"1"},
		"key": {"uid", "email"},
	})
	if commit.Code != http.StatusOK || !strings.Contains(commit.Body.String(), "updated 1 contact") {
		t.Fatalf("update commit = %d, body:\n%s", commit.Code, commit.Body.String())
	}

	if _, total, _ := models.ListContacts(ctx, d, book.ID, "", "", false, 50, 0); total != 1 {
		t.Fatalf("after merge total=%d, want 1", total)
	}
	contact, details, err := models.GetContactDetails(ctx, d, existing.PublicID)
	if err != nil {
		t.Fatalf("GetContactDetails: %v", err)
	}
	if contact.UID != existing.UID {
		t.Errorf("uid changed: %q -> %q", existing.UID, contact.UID)
	}
	if len(details.Phones) != 2 {
		t.Errorf("phones = %+v, want 2 unioned", details.Phones)
	}
	if len(details.Addresses) != 2 {
		t.Errorf("addresses = %+v, want 2 unioned", details.Addresses)
	}
	if len(details.Categories) != 2 {
		t.Errorf("categories = %+v, want Member + Friends", details.Categories)
	}
}

func TestImportPreviewFragmentOnHX(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	owner := seedUser(t, d, "owner", "pw", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	session := sessionCookieFor(t, d, owner.ID)

	_, token, csrf := authedGet(t, router, session, "/import?book="+book.PublicID)
	previewURL, _, _, _ := stageImport(t, router, session, csrf, token, book.PublicID, "", importVCF)

	req := httptest.NewRequest(http.MethodGet, previewURL+"?criteria=1&key=phone", nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(session)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("fragment = %d, want 200", rec.Code)
	}
	if strings.Contains(body, "<!doctype html>") {
		t.Error("HX response should be a fragment, not a full page")
	}
	for _, want := range []string{"import-summary", `name="csrf_token"`, `name="key" value="phone"`} {
		if !strings.Contains(body, want) {
			t.Errorf("fragment missing %q:\n%s", want, body)
		}
	}
}

func TestImportRejectsUnknownAction(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	owner := seedUser(t, d, "owner", "pw", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	session := sessionCookieFor(t, d, owner.ID)

	_, token, csrf := authedGet(t, router, session, "/import?book="+book.PublicID)
	previewURL, _, commitToken, commitCSRF := stageImport(t, router, session, csrf, token, book.PublicID, "", importVCF)

	// An unknown action is rejected (no silent default to skip).
	rec := authedPostForm(router, session, commitCSRF, previewURL+"/commit", url.Values{
		auth.CSRFFormField: {commitToken}, "action": {"bogus"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown action = %d, want 400", rec.Code)
	}
	if _, total, _ := models.ListContacts(ctx, d, book.ID, "", "", false, 50, 0); total != 0 {
		t.Errorf("contacts imported despite invalid action: %d", total)
	}
}
