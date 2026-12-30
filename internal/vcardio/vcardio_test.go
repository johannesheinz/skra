package vcardio

import (
	"strings"
	"testing"
)

func TestEncodeParseRoundTrip(t *testing.T) {
	in := Details{
		GivenName:  "Jane",
		FamilyName: "Doe",
		Org:        "Acme",
		Title:      "Engineer",
		Birthday:   "1990-04-01",
		Gender:     "F",
		Note:       "met at conf",
		Emails:     []Typed{{Type: "work", Value: "jane@acme.test"}, {Type: "home", Value: "jane@home.test"}},
		Phones:     []Typed{{Type: "mobile", Value: "+1555"}},
		Addresses:  []Address{{Type: "home", Street: "1 Main", City: "Town", PostalCode: "12345", Country: "Land"}},
		URLs:       []string{"https://jane.test"},
		Categories: []string{"Member", "Friend"},
		Relations:  []Relation{{Type: "spouse", Name: "John Doe", UID: "target-uid"}},
	}
	raw, err := Encode(in, "uid-1")
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if !strings.Contains(raw, "VERSION:4.0") || !strings.Contains(raw, "UID:uid-1") {
		t.Errorf("missing version/uid:\n%s", raw)
	}

	out, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if out.GivenName != "Jane" || out.FamilyName != "Doe" {
		t.Errorf("name = %q %q", out.GivenName, out.FamilyName)
	}
	if out.DisplayName() != "Jane Doe" {
		t.Errorf("DisplayName = %q", out.DisplayName())
	}
	if out.Org != "Acme" || out.Title != "Engineer" || out.Birthday != "1990-04-01" || out.Gender != "F" || out.Note != "met at conf" {
		t.Errorf("scalars wrong: %+v", out)
	}
	if len(out.Emails) != 2 {
		t.Fatalf("emails = %d, want 2", len(out.Emails))
	}
	if out.PrimaryEmail() != "jane@acme.test" {
		t.Errorf("primary email = %q", out.PrimaryEmail())
	}
	// Type labels survive.
	if out.Emails[0].Type != "work" {
		t.Errorf("email[0] type = %q, want work", out.Emails[0].Type)
	}
	if len(out.Phones) != 1 || out.Phones[0].Value != "+1555" {
		t.Errorf("phones = %+v", out.Phones)
	}
	if len(out.Addresses) != 1 || out.Addresses[0].City != "Town" || out.Addresses[0].PostalCode != "12345" {
		t.Errorf("address = %+v", out.Addresses)
	}
	if got := out.Addresses[0].SingleLine(); got != "1 Main, Town, 12345, Land" {
		t.Errorf("SingleLine = %q", got)
	}
	if len(out.URLs) != 1 || out.URLs[0] != "https://jane.test" {
		t.Errorf("urls = %+v", out.URLs)
	}
	if len(out.Categories) != 2 || out.Categories[0] != "Member" || out.Categories[1] != "Friend" {
		t.Errorf("categories = %+v", out.Categories)
	}
	if len(out.Relations) != 1 || out.Relations[0].Type != "spouse" || out.Relations[0].Name != "John Doe" {
		t.Errorf("relations = %+v", out.Relations)
	}
	if out.Relations[0].UID != "target-uid" {
		t.Errorf("relation uid = %q, want target-uid", out.Relations[0].UID)
	}
	if !strings.Contains(raw, "X-SKRA-RELATED;TYPE=spouse:target-uid") {
		t.Errorf("raw missing private relation uid:\n%s", raw)
	}
}

func TestDisplayNameFallbackToFormatted(t *testing.T) {
	// A card with FN only (no N components) keeps the name on parse.
	raw, err := Encode(Details{FormattedName: "Acme Corp"}, "uid-2")
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	out, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if out.DisplayName() != "Acme Corp" {
		t.Errorf("DisplayName = %q, want Acme Corp", out.DisplayName())
	}
}

func TestEmptyAddressesAndBlankValuesOmitted(t *testing.T) {
	raw, err := Encode(Details{
		GivenName: "A",
		Emails:    []Typed{{Value: ""}, {Value: "a@x.test"}},
		Addresses: []Address{{}},
	}, "u")
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	out, _ := Parse(raw)
	if len(out.Emails) != 1 {
		t.Errorf("blank email not omitted: %+v", out.Emails)
	}
	if len(out.Addresses) != 0 {
		t.Errorf("empty address not omitted: %+v", out.Addresses)
	}
}

func TestEncodeMergedPreservesUnmodeledProperties(t *testing.T) {
	existing := strings.Join([]string{
		"BEGIN:VCARD",
		"VERSION:4.0",
		"UID:old-uid",
		"FN:Jane Doe",
		"N:Doe;Jane;;;",
		"EMAIL:old@example.test",
		"NOTE:old note",
		"CATEGORIES:Old",
		"RELATED;TYPE=spouse;VALUE=text:John Doe",
		"X-CUSTOM:keep-me",
		"END:VCARD",
		"",
	}, "\r\n")

	raw, err := EncodeMerged(existing, Details{
		GivenName: "Jane", FamilyName: "Doe",
		Emails:     []Typed{{Value: "new@example.test"}},
		Categories: []string{"Member", "Friend"},
	}, "new-uid")
	if err != nil {
		t.Fatalf("EncodeMerged: %v", err)
	}
	for _, want := range []string{"UID:new-uid", "new@example.test", "CATEGORIES:Member", "CATEGORIES:Friend", "RELATED", "John Doe", "X-CUSTOM:keep-me"} {
		if !strings.Contains(raw, want) {
			t.Errorf("merged card missing %q:\n%s", want, raw)
		}
	}
	for _, gone := range []string{"old@example.test", "old note", "CATEGORIES:Old"} {
		if strings.Contains(raw, gone) {
			t.Errorf("merged card still contains replaced value %q:\n%s", gone, raw)
		}
	}
}

func TestWithUIDPreservesCard(t *testing.T) {
	existing := strings.Join([]string{
		"BEGIN:VCARD", "VERSION:4.0", "UID:old", "FN:Jane Doe",
		"CATEGORIES:Member", "END:VCARD", "",
	}, "\r\n")
	raw, err := WithUID(existing, "new")
	if err != nil {
		t.Fatalf("WithUID: %v", err)
	}
	if !strings.Contains(raw, "UID:new") || !strings.Contains(raw, "CATEGORIES:Member") {
		t.Errorf("WithUID lost data:\n%s", raw)
	}
}

func TestMergeDetailsUnionsAndFillsBlanks(t *testing.T) {
	existing := Details{
		GivenName: "Jane", FamilyName: "Doe", Note: "old",
		Emails:     []Typed{{Type: "home", Value: "jane@home.test"}},
		Phones:     []Typed{{Type: "mobile", Value: "0721 123"}},
		Addresses:  []Address{{Type: "home", Street: "1 Main", City: "Town"}},
		Categories: []string{"Member"},
	}
	incoming := Details{
		GivenName: "Jane", FamilyName: "Doe", Org: "EFG", Note: "new",
		Emails:     []Typed{{Type: "work", Value: "JANE@home.test"}, {Value: "jane@work.test"}},
		Phones:     []Typed{{Value: "0721-123"}, {Value: "+49 172 9"}},
		Addresses:  []Address{{Street: "2 Side", City: "Town"}},
		Categories: []string{"Member", "Friends"},
	}
	got := MergeDetails(existing, incoming)
	if got.Org != "EFG" {
		t.Errorf("org = %q, want filled from incoming", got.Org)
	}
	if got.Note != "old" {
		t.Errorf("note = %q, want existing value kept", got.Note)
	}
	if len(got.Emails) != 2 {
		t.Errorf("emails = %+v, want 2 unioned", got.Emails)
	}
	if len(got.Phones) != 2 {
		t.Errorf("phones = %+v, want 2 unioned", got.Phones)
	}
	if len(got.Addresses) != 2 {
		t.Errorf("addresses = %+v, want 2 unioned", got.Addresses)
	}
	if len(got.Categories) != 2 {
		t.Errorf("categories = %+v, want 2 unioned", got.Categories)
	}
}

func TestEncodeMergedRefusesUnreadableResult(t *testing.T) {
	existing := "BEGIN:VCARD\r\nVERSION:4.0\r\n..END:foo\r\nFN:Jane\r\nEND:VCARD\r\n"
	if raw, err := EncodeMerged(existing, Details{FormattedName: "Jane"}, "uid-1"); err == nil {
		t.Errorf("EncodeMerged returned an unreadable card: %q", raw)
	}
}
