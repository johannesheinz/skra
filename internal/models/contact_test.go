package models_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/johannesheinz/skra/internal/db"
	"github.com/johannesheinz/skra/internal/models"
	"github.com/johannesheinz/skra/internal/testutil"
)

func TestCreateContactHybridWritePath(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "owner", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")

	c, err := models.CreateContact(ctx, d, book.ID, models.ContactInput{
		FullName: "Jane Doe", Org: "Acme", PrimaryEmail: "jane@acme.test", PrimaryPhone: "+123",
	})
	if err != nil {
		t.Fatalf("CreateContact: %v", err)
	}
	if c.PublicID == "" || c.UID == "" || c.ETag == "" {
		t.Error("contact missing generated public_id/uid/etag")
	}

	// vcard_raw must have been written and contain the structured values.
	var vcardRaw string
	if err := d.QueryRowContext(ctx, "SELECT vcard_raw FROM contacts WHERE id = ?", c.ID).Scan(&vcardRaw); err != nil {
		t.Fatalf("read vcard_raw: %v", err)
	}
	for _, want := range []string{"BEGIN:VCARD", "VERSION:4.0", "Jane Doe", "jane@acme.test", "END:VCARD"} {
		if !strings.Contains(vcardRaw, want) {
			t.Errorf("vcard_raw missing %q:\n%s", want, vcardRaw)
		}
	}
}

func TestCreateContactRejectsEmptyName(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "o", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	if _, err := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: "  "}); err == nil {
		t.Error("expected error for empty full name")
	}
}

func TestUpdateContactBumpsETagPreservesUID(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "o", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	c, _ := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: "Jane"})

	if err := models.UpdateContact(ctx, d, c, models.ContactInput{FullName: "Jane Smith", Org: "NewCo"}); err != nil {
		t.Fatalf("UpdateContact: %v", err)
	}
	updated, err := models.GetContactByPublicID(ctx, d, c.PublicID)
	if err != nil {
		t.Fatalf("GetContactByPublicID: %v", err)
	}
	if updated.FullName != "Jane Smith" || updated.Org != "NewCo" {
		t.Errorf("update did not persist: %+v", updated)
	}
	if updated.UID != c.UID {
		t.Errorf("uid changed: %q -> %q", c.UID, updated.UID)
	}
	if updated.ETag == c.ETag {
		t.Error("etag was not bumped on update")
	}
}

func TestUpdateContactPreservesUnmodeledProperties(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "o", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	c, _ := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: "Jane"})

	// Simulate an imported card carrying properties Skrá does not model.
	existing := strings.Join([]string{
		"BEGIN:VCARD", "VERSION:4.0", "UID:" + c.UID, "FN:Jane", "N:;Jane;;;",
		"CATEGORIES:Member", "RELATED;TYPE=spouse;VALUE=text:John", "X-EXTRA:keep",
		"END:VCARD", "",
	}, "\r\n")
	if _, err := d.ExecWrite(ctx, `UPDATE contacts SET vcard_raw = ? WHERE id = ?`, existing, c.ID); err != nil {
		t.Fatalf("seed vcard_raw: %v", err)
	}

	if err := models.UpdateContact(ctx, d, c, models.ContactInput{
		GivenName: "Jane", FamilyName: "Doe", Gender: "F", Categories: []string{"Member"},
	}); err != nil {
		t.Fatalf("UpdateContact: %v", err)
	}
	var raw string
	if err := d.QueryRowContext(ctx, `SELECT vcard_raw FROM contacts WHERE id = ?`, c.ID).Scan(&raw); err != nil {
		t.Fatalf("read vcard_raw: %v", err)
	}
	for _, want := range []string{"CATEGORIES:Member", "RELATED", "X-EXTRA:keep", "GENDER:F", "Jane Doe"} {
		if !strings.Contains(raw, want) {
			t.Errorf("updated card missing %q:\n%s", want, raw)
		}
	}
}

func TestContactCategoriesFilterAndBackfill(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "o", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")

	mustCreate := func(name string, categories []string) models.Contact {
		t.Helper()
		c, err := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: name, Categories: categories})
		if err != nil {
			t.Fatalf("create %q: %v", name, err)
		}
		return c
	}
	a := mustCreate("Ann Alpha", []string{"Work", "Friends"})
	mustCreate("Ben Beta", []string{"Friends"})
	mustCreate("Cid Gamma", []string{"Work"})
	mustCreate("Dee Delta", nil)

	categories, err := models.ListCategories(ctx, d, book.ID)
	if err != nil {
		t.Fatalf("ListCategories: %v", err)
	}
	if strings.Join(categories, ",") != "Friends,Work" {
		t.Errorf("categories = %v, want [Friends Work]", categories)
	}

	count := func(cats ...string) int {
		t.Helper()
		_, total, err := models.ListContactsFiltered(ctx, d, book.ID, "", "", false, cats, 50, 0)
		if err != nil {
			t.Fatalf("ListContactsFiltered(%v): %v", cats, err)
		}
		return total
	}
	if got := count("Work"); got != 2 {
		t.Errorf("Work = %d, want 2", got)
	}
	if got := count("Work", "Friends"); got != 3 {
		t.Errorf("Work or Friends = %d, want 3", got)
	}
	if got := count("Missing"); got != 0 {
		t.Errorf("Missing = %d, want 0", got)
	}

	// Updating replaces the tag rows.
	if err := models.UpdateContact(ctx, d, a, models.ContactInput{FullName: "Ann Alpha", Categories: []string{"Hiking"}}); err != nil {
		t.Fatalf("UpdateContact: %v", err)
	}
	if got := count("Friends"); got != 1 {
		t.Errorf("Friends after update = %d, want 1", got)
	}
	if got := count("Hiking"); got != 1 {
		t.Errorf("Hiking after update = %d, want 1", got)
	}

	// A card that predates contact_categories is backfilled from vcard_raw.
	raw := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:legacy\r\nFN:Legacy Card\r\nCATEGORIES:Legacy\r\nEND:VCARD\r\n"
	if _, err := d.ExecWrite(ctx,
		`INSERT INTO contacts (public_id, address_book_id, full_name, vcard_raw, uid, etag)
		 VALUES ('legacy-pid', ?, 'Legacy Card', ?, 'legacy', 'e')`, book.ID, raw); err != nil {
		t.Fatalf("seed legacy: %v", err)
	}
	if n, _, err := models.BackfillContactCategories(ctx, d); err != nil || n != 1 {
		t.Fatalf("BackfillContactCategories = %d, %v; want 1", n, err)
	}
	if got := count("Legacy"); got != 1 {
		t.Errorf("Legacy = %d, want 1", got)
	}
}

func TestBackfillsReportUnreadableVCards(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "o", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	broken, _ := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: "Broken"})
	healthy, _ := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: "Healthy", Categories: []string{"Work"}})

	const unreadableVCard = "BEGIN:VCARD\r\nVERSION:4.0\r\n.END:foo\r\nCATEGORIES:Work\r\nFN:Broken\r\nEND:VCARD\r\n"
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`UPDATE contacts SET vcard_raw = ? WHERE id = ?`, []any{unreadableVCard, broken.ID}},
		{`UPDATE contacts SET birthday = NULL, family_name = NULL`, nil},
		{`DELETE FROM contact_categories`, nil},
	} {
		if _, err := d.ExecWrite(ctx, stmt.query, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}

	for name, tc := range map[string]struct {
		run         func(context.Context, *db.DB) (int, []int64, error)
		wantUpdated int
	}{
		"birthdays":  {models.BackfillBirthdays, 2},
		"sort keys":  {models.BackfillSortKeys, 2},
		"categories": {models.BackfillContactCategories, 1},
	} {
		updated, unreadable, err := tc.run(ctx, d)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if updated != tc.wantUpdated || len(unreadable) != 1 || unreadable[0] != broken.ID {
			t.Errorf("%s = %d updated, unreadable %v; want %d, [%d]", name, updated, unreadable, tc.wantUpdated, broken.ID)
		}
	}
	if _, total, err := models.ListContactsFiltered(ctx, d, book.ID, "", "", false, []string{"Work"}, 50, 0); err != nil || total != 1 {
		t.Errorf("Work = %d, %v; want only contact %d", total, err, healthy.ID)
	}
}

func TestContactPublicIDsByUIDStaysInBook(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "o", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	other, _ := models.CreateAddressBook(ctx, d, owner.ID, "Other", "")
	target, _ := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: "Target"})
	elsewhere, _ := models.CreateContact(ctx, d, other.ID, models.ContactInput{FullName: "Elsewhere"})

	got, err := models.ContactPublicIDsByUID(ctx, d, book.ID, []string{target.UID, elsewhere.UID, "", "missing"})
	if err != nil {
		t.Fatalf("ContactPublicIDsByUID: %v", err)
	}
	if got[target.UID] != target.PublicID {
		t.Errorf("target = %q, want %q", got[target.UID], target.PublicID)
	}
	if _, ok := got[elsewhere.UID]; ok {
		t.Error("resolved a contact from another book")
	}
	if len(got) != 1 {
		t.Errorf("resolved %d uids, want 1", len(got))
	}
}

func TestDeleteContact(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "o", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	c, _ := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: "Jane"})

	if err := models.DeleteContact(ctx, d, c.ID); err != nil {
		t.Fatalf("DeleteContact: %v", err)
	}
	if _, err := models.GetContactByPublicID(ctx, d, c.PublicID); !errors.Is(err, models.ErrContactNotFound) {
		t.Errorf("after delete err = %v, want ErrContactNotFound", err)
	}
}

func TestListContactsSearchAndPagination(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "o", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")

	names := []string{"Alice Anderson", "Bob Brown", "Carol Clark", "Alice Archer"}
	for _, n := range names {
		if _, err := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: n}); err != nil {
			t.Fatalf("seed %q: %v", n, err)
		}
	}

	// Search.
	results, total, err := models.ListContacts(ctx, d, book.ID, "alice", "", false, 10, 0)
	if err != nil {
		t.Fatalf("ListContacts search: %v", err)
	}
	if total != 2 || len(results) != 2 {
		t.Errorf("search 'alice' total=%d len=%d, want 2/2", total, len(results))
	}

	// Pagination: page size 2 over 4 contacts.
	page1, total, err := models.ListContacts(ctx, d, book.ID, "", "", false, 2, 0)
	if err != nil {
		t.Fatalf("ListContacts page1: %v", err)
	}
	if total != 4 || len(page1) != 2 {
		t.Errorf("page1 total=%d len=%d, want 4/2", total, len(page1))
	}
	page2, _, _ := models.ListContacts(ctx, d, book.ID, "", "", false, 2, 2)
	if len(page2) != 2 {
		t.Errorf("page2 len=%d, want 2", len(page2))
	}
	if page1[0].PublicID == page2[0].PublicID {
		t.Error("pages overlap; ordering/offset wrong")
	}
}

func TestGetContactExport(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "o", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	c, _ := models.CreateContact(ctx, d, book.ID, models.ContactInput{FullName: "Jane Roe", Org: "Acme"})

	got, err := models.GetContactExport(ctx, d, c.ID)
	if err != nil {
		t.Fatalf("GetContactExport: %v", err)
	}
	if got.ID != c.ID || got.FullName != "Jane Roe" || got.Org != "Acme" || got.VCardRaw == "" {
		t.Errorf("export = %+v", got)
	}
	if _, err := models.GetContactExport(ctx, d, 999999); !errors.Is(err, models.ErrContactNotFound) {
		t.Errorf("missing contact err = %v, want ErrContactNotFound", err)
	}
}

func TestDashboardColorsUseStoredBookColor(t *testing.T) {
	d := testutil.NewDB(t)
	ctx := context.Background()
	owner, _ := models.CreateUser(ctx, d, "owner", "o@example.com", "h", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Coloured", "", 9)
	if _, err := models.CreateContact(ctx, d, book.ID, models.ContactInput{
		FullName: "Zoe Zulu", Birthday: "1990-12-25",
	}); err != nil {
		t.Fatalf("create contact: %v", err)
	}

	recent, err := models.RecentContactsForUser(ctx, d, owner, 8)
	if err != nil || len(recent) != 1 {
		t.Fatalf("recent = %d, %v; want 1", len(recent), err)
	}
	if recent[0].BookColor != 9 {
		t.Errorf("recent BookColor = %d, want 9", recent[0].BookColor)
	}

	birthdays, err := models.UpcomingBirthdaysForUser(ctx, d, owner, 5)
	if err != nil || len(birthdays) != 1 {
		t.Fatalf("birthdays = %d, %v; want 1", len(birthdays), err)
	}
	if birthdays[0].BookColor != 9 {
		t.Errorf("birthday BookColor = %d, want 9", birthdays[0].BookColor)
	}
}
