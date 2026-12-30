package importing

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

const twoCards = "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Jane Doe\r\nORG:Acme\r\nEMAIL:jane@acme.test\r\nTEL:+123\r\nUID:uid-jane\r\nEND:VCARD\r\n" +
	"BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Bob Roe\r\nEMAIL:bob@roe.test\r\nEND:VCARD\r\n"

func TestParseVCardsMultiple(t *testing.T) {
	recs, malformed := ParseVCards([]byte(twoCards))
	if malformed != 0 {
		t.Fatalf("malformed = %d, want 0", malformed)
	}
	if len(recs) != 2 {
		t.Fatalf("records = %d, want 2", len(recs))
	}
	if recs[0].FullName != "Jane Doe" || recs[0].Org != "Acme" || recs[0].Email != "jane@acme.test" || recs[0].UID != "uid-jane" {
		t.Errorf("record 0 = %+v", recs[0])
	}
	if !strings.Contains(recs[0].CanonicalRaw, "VERSION:4.0") {
		t.Error("canonical raw should be normalized to v4")
	}
	// Bob has no UID → one is generated.
	if recs[1].UID == "" {
		t.Error("missing UID should be generated")
	}
}

func TestParseVCardsIsolatesMalformed(t *testing.T) {
	input := "garbage line\r\n" + twoCards +
		"BEGIN:VCARD\r\nVERSION:3.0\r\nEND:VCARD\r\n" // no FN/N → malformed
	recs, malformed := ParseVCards([]byte(input))
	if len(recs) != 2 {
		t.Errorf("records = %d, want 2 (good cards kept)", len(recs))
	}
	if malformed != 1 {
		t.Errorf("malformed = %d, want 1", malformed)
	}
}

func TestParseVCardsRejectsCardThatCannotBeReadBack(t *testing.T) {
	for _, line := range []string{"..END:foo", "...END:foo", "....END:foo", ".x.END:foo", ". END:foo"} {
		input := twoCards + "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Broken Card\r\nCATEGORIES:Work\r\n" + line + "\r\nEND:VCARD\r\n"
		recs, malformed := ParseVCards([]byte(input))
		if len(recs) != 2 || malformed != 1 {
			t.Errorf("%q: got %d records, %d malformed; want 2 and 1", line, len(recs), malformed)
		}
	}
}

func TestParseVCardsKeepsCardWithBrokenNoteFolding(t *testing.T) {
	input := "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Jane Doe\r\nNOTE:Met her\r\nin Oslo. Then: see www.example.com: bye\r\nEND:VCARD\r\n"
	recs, malformed := ParseVCards([]byte(input))
	if len(recs) != 1 || malformed != 0 {
		t.Errorf("got %d records, %d malformed; want 1 and 0", len(recs), malformed)
	}
}

func TestParseVCardsStripsBOMAndPhoto(t *testing.T) {
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xD9}
	b64 := base64.StdEncoding.EncodeToString(jpeg)
	card := "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Pic Person\r\nPHOTO:data:image/jpeg;base64," + b64 + "\r\nUID:p1\r\nEND:VCARD\r\n"
	input := append([]byte{0xEF, 0xBB, 0xBF}, []byte(card)...)

	recs, malformed := ParseVCards(input)
	if malformed != 0 || len(recs) != 1 {
		t.Fatalf("got %d records, %d malformed", len(recs), malformed)
	}
	if !bytes.Equal(recs[0].PhotoData, jpeg) {
		t.Errorf("photo not extracted: %v", recs[0].PhotoData)
	}
	if strings.Contains(recs[0].CanonicalRaw, "PHOTO") {
		t.Error("PHOTO should be stripped from canonical raw")
	}
}

func TestAnalyzeDedupDefaultKeys(t *testing.T) {
	recs := []Record{
		{FullName: "A", UID: "u1", Email: "a@x.test"},
		{FullName: "B", UID: "u2", Email: "b@x.test"}, // new
		{FullName: "A2", UID: "u1"},                   // dup by UID (stored)
		{FullName: "C", Email: "b@x.test"},            // dup by email (intra-batch)
	}
	existing := []Candidate{{ID: 7, UID: "u1", Name: "A", Emails: []string{"a@x.test"}}}

	classified, summary := Analyze(recs, existing, DefaultSpec())
	if summary.New != 1 || summary.Duplicate != 3 {
		t.Errorf("summary = %+v, want New 1 Duplicate 3", summary)
	}
	if classified[1].Duplicate {
		t.Error("record B should be new")
	}
	if !classified[0].Duplicate || classified[0].ExistingID != 7 || classified[0].MatchKey != "uid" {
		t.Errorf("record 0 = %+v, want stored UID match", classified[0])
	}
	if !classified[2].Duplicate || classified[2].ExistingID != 7 {
		t.Errorf("record 2 = %+v, want stored UID match", classified[2])
	}
	if !classified[3].Duplicate || classified[3].ExistingID != 0 || !classified[3].Batch {
		t.Errorf("record 3 = %+v, want intra-batch email match", classified[3])
	}
}

func TestAnalyzeSelectableKeys(t *testing.T) {
	existing := []Candidate{{
		ID: 1, UID: "keep", Name: "Jörg Müller", Birthday: "1990-01-01",
		Emails: []string{"j.doe+news@gmail.com"}, Phones: []string{"0721-123456"},
	}}
	recs := []Record{{
		FullName: "Jorg Muller", Birthday: "1985-01-01",
		Emails: []string{"JDoe@googlemail.com"}, Phones: []string{" 0721\t123456 "},
	}}

	// Email matching always folds Gmail dots and +tags, and googlemail=gmail.
	classifiedEmail, summaryEmail := Analyze(recs, existing, Spec{ByEmail: true})
	if summaryEmail.Duplicate != 1 || classifiedEmail[0].MatchKey != "email" {
		t.Errorf("gmail folding did not match: %+v %+v", summaryEmail, classifiedEmail[0])
	}
	if _, summary := Analyze(recs, existing, DefaultSpec()); summary.Duplicate != 1 {
		t.Errorf("default keys did not fold gmail: %+v", summary)
	}
	// Phone formatting.
	if _, summary := Analyze(recs, existing, Spec{ByPhone: true}); summary.Duplicate != 1 {
		t.Errorf("phone did not match: %+v", summary)
	}
	// Name + birthday, diacritic-folded and year-insensitive.
	classified, summary := Analyze(recs, existing, Spec{ByNameBirthday: true})
	if summary.Duplicate != 1 || classified[0].MatchKey != "name_birthday" {
		t.Errorf("name+birthday did not match: %+v %+v", summary, classified[0])
	}
	differentDay := []Record{{FullName: "Jorg Muller", Birthday: "1985-02-01"}}
	if _, summary := Analyze(differentDay, existing, Spec{ByNameBirthday: true}); summary.Duplicate != 0 {
		t.Errorf("different month/day matched: %+v", summary)
	}
	yearless := []Record{{FullName: "Jorg Muller", Birthday: "--01-01"}}
	if _, summary := Analyze(yearless, existing, Spec{ByNameBirthday: true}); summary.Duplicate != 1 {
		t.Errorf("yearless birthday did not match: %+v", summary)
	}
	// No keys selected: nothing matches.
	if _, summary := Analyze(recs, existing, Spec{}); summary.Duplicate != 0 {
		t.Errorf("empty spec matched: %+v", summary)
	}

	// Folding is Gmail-specific: dots/+tags on other domains stay significant.
	other := []Record{{FullName: "X", Emails: []string{"j.doe+tag@example.com"}}}
	otherExisting := []Candidate{{ID: 2, Emails: []string{"jdoe@example.com"}}}
	if _, summary := Analyze(other, otherExisting, Spec{ByEmail: true}); summary.Duplicate != 0 {
		t.Errorf("non-gmail address was folded unexpectedly: %+v", summary)
	}
}

func TestAnalyzeChainReferencesFirstMatch(t *testing.T) {
	recs := []Record{
		{FullName: "First", Emails: []string{"same@x.test"}},
		{FullName: "Second", Emails: []string{"same@x.test"}},
		{FullName: "Third", Emails: []string{"same@x.test"}},
	}
	classified, summary := Analyze(recs, nil, Spec{ByEmail: true})
	if summary.Duplicate != 2 {
		t.Fatalf("duplicates = %d, want 2", summary.Duplicate)
	}
	for i := 1; i < 3; i++ {
		if classified[i].MatchedName != "First" {
			t.Errorf("record %d matched %q, want First", i, classified[i].MatchedName)
		}
		if !classified[i].Batch {
			t.Errorf("record %d should be an in-file match", i)
		}
	}
}
