package web

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/johannesheinz/skra/internal/models"
	"github.com/johannesheinz/skra/internal/testutil"
)

func TestBookCategoryFilter(t *testing.T) {
	d := testutil.NewDB(t)
	router := testRouter(t, d)
	ctx := context.Background()
	owner := seedUser(t, d, "owner", "pw", models.RoleUser)
	book, _ := models.CreateAddressBook(ctx, d, owner.ID, "Book", "")
	session := sessionCookieFor(t, d, owner.ID)

	for _, contact := range []struct {
		name string
		cats []string
	}{
		{"Ann Alpha", []string{"Work", "Friends"}},
		{"Ben Beta", []string{"Friends"}},
		{"Cid Gamma", []string{"Work"}},
	} {
		if _, err := models.CreateContact(ctx, d, book.ID, models.ContactInput{
			FullName: contact.name, Categories: contact.cats,
		}); err != nil {
			t.Fatalf("create %q: %v", contact.name, err)
		}
	}

	page, _, _ := authedGet(t, router, session, "/books/"+book.PublicID)
	body := page.Body.String()
	if !strings.Contains(body, `class="filter-chip"`) || !strings.Contains(body, `name="category"`) {
		t.Fatal("book page has no category chips")
	}
	if !strings.Contains(body, `<span>Friends</span>`) || !strings.Contains(body, `<span>Work</span>`) {
		t.Error("category chips missing")
	}
	if strings.Index(body, `<span>Friends</span>`) > strings.Index(body, `<span>Work</span>`) {
		t.Error("category chips are not alphabetical")
	}

	onlyWork, _, _ := authedGet(t, router, session, "/books/"+book.PublicID+"?"+url.Values{"category": {"Work"}}.Encode())
	workBody := onlyWork.Body.String()
	if !strings.Contains(workBody, "Ann Alpha") || !strings.Contains(workBody, "Cid Gamma") {
		t.Error("Work filter should include both Work contacts")
	}
	if strings.Contains(workBody, "Ben Beta") {
		t.Error("Work filter should exclude the Friends-only contact")
	}
	if !strings.Contains(workBody, `value="Work" checked`) {
		t.Error("selected category chip is not checked")
	}

	either, _, _ := authedGet(t, router, session, "/books/"+book.PublicID+"?"+url.Values{"category": {"Work", "Friends"}}.Encode())
	eitherBody := either.Body.String()
	for _, name := range []string{"Ann Alpha", "Ben Beta", "Cid Gamma"} {
		if !strings.Contains(eitherBody, name) {
			t.Errorf("OR filter should include %q", name)
		}
	}
}
