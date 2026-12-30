package importing

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/johannesheinz/skra/internal/vcardio"
)

func legacyCard(version string, lines ...string) []byte {
	return []byte("BEGIN:VCARD\r\nVERSION:" + version + "\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VCARD\r\n")
}

func parseOne(t *testing.T, data []byte) (Record, vcardio.Details) {
	t.Helper()
	recs, malformed := ParseVCards(data)
	if len(recs) != 1 || malformed != 0 {
		t.Fatalf("got %d records, %d malformed; want 1 and 0", len(recs), malformed)
	}
	if !utf8.ValidString(recs[0].CanonicalRaw) {
		t.Errorf("canonical card is not valid UTF-8: %q", recs[0].CanonicalRaw)
	}
	for _, leftover := range []string{"QUOTED-PRINTABLE", "CHARSET"} {
		if strings.Contains(recs[0].CanonicalRaw, leftover) {
			t.Errorf("canonical card still declares %s: %q", leftover, recs[0].CanonicalRaw)
		}
	}
	details, err := vcardio.Parse(recs[0].CanonicalRaw)
	if err != nil {
		t.Fatalf("parse canonical card: %v", err)
	}
	return recs[0], details
}

func TestParseVCardsDecodesNames(t *testing.T) {
	const want = "Jörg Müller"
	for name, line := range map[string]string{
		"quoted-printable UTF-8":                      "FN;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:J=C3=B6rg M=C3=BCller",
		"lower-case hex and parameters":               "FN;charset=utf-8;encoding=quoted-printable:J=c3=b6rg M=c3=bcller",
		"bare encoding parameter":                     "FN;CHARSET=UTF-8;QUOTED-PRINTABLE:J=C3=B6rg M=C3=BCller",
		"quoted-printable Latin-1":                    "FN;CHARSET=ISO-8859-1;ENCODING=QUOTED-PRINTABLE:J=F6rg M=FCller",
		"quoted-printable without charset":            "FN;ENCODING=QUOTED-PRINTABLE:J=C3=B6rg M=C3=BCller",
		"quoted-printable, no charset, 8-bit Latin-1": "FN;ENCODING=QUOTED-PRINTABLE:J=F6rg M=FCller",
		"soft line break":                             "FN;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:J=C3=B6rg M=C3=\r\n=BCller",
		"soft line break before a space":              "FN;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:J=C3=B6rg=\r\n M=C3=BCller",
		"raw Latin-1":                                 "FN:J\xf6rg M\xfcller",
		"raw declared Latin-1":                        "FN;CHARSET=ISO-8859-1:J\xf6rg M\xfcller",
		"raw UTF-8":                                   "FN:Jörg Müller",
		"UTF-8 folded inside a character":             "FN:J\xc3\r\n \xb6rg Müller",
	} {
		t.Run(name, func(t *testing.T) {
			rec, _ := parseOne(t, legacyCard("2.1", line))
			if rec.FullName != want {
				t.Errorf("name = %q, want %q", rec.FullName, want)
			}
		})
	}
}

func TestParseVCardsDecodesEachLineByItsOwnEncoding(t *testing.T) {
	_, details := parseOne(t, legacyCard("2.1", "FN:Jörg", "ORG:M\xfcller GmbH", "TITLE;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:Gesch=C3=A4ftsf=C3=BChrer"))
	if details.FormattedName != "Jörg" || details.Org != "Müller GmbH" || details.Title != "Geschäftsführer" {
		t.Errorf("details = %+v", details)
	}
}

func TestParseVCardsKeepsLineBreaksOfQuotedPrintableNotes(t *testing.T) {
	_, details := parseOne(t, legacyCard("2.1", "FN:Jane Doe", "NOTE;ENCODING=QUOTED-PRINTABLE:first=0D=0Asecond=0D=0AEND:VCARD=0D=0Athird"))
	if want := "first\nsecond\nEND:VCARD\nthird"; details.Note != want {
		t.Errorf("note = %q, want %q", details.Note, want)
	}
}

func TestParseVCardsKeepsStrayEqualsSigns(t *testing.T) {
	_, details := parseOne(t, legacyCard("2.1", "FN:Jane Doe", "URL;ENCODING=QUOTED-PRINTABLE:https://x.test/?page=zz&id=3D7", "NOTE;ENCODING=QUOTED-PRINTABLE:ends here="))
	if len(details.URLs) != 1 || details.URLs[0] != "https://x.test/?page=zz&id=7" {
		t.Errorf("urls = %q", details.URLs)
	}
	if details.Note != "ends here" {
		t.Errorf("note = %q", details.Note)
	}
}

func TestParseVCardsKeepsValuesAfterBareTypes(t *testing.T) {
	_, details := parseOne(t, legacyCard("2.1", "FN:Jane Doe", "TEL;CELL:+49 721 1", "TEL;WORK;VOICE:+49 721 2", "EMAIL;INTERNET:jane@acme.test", "ADR;HOME:;;Kaiserstr. 1;Karlsruhe;;76133;Germany"))
	if len(details.Phones) != 2 || details.Phones[0].Value != "+49 721 1" || details.Phones[1].Value != "+49 721 2" {
		t.Errorf("phones = %+v", details.Phones)
	}
	if !strings.EqualFold(details.Phones[0].Type, "cell") || !strings.EqualFold(details.Phones[1].Type, "work") {
		t.Errorf("phone types = %+v", details.Phones)
	}
	if details.PrimaryEmail() != "jane@acme.test" {
		t.Errorf("emails = %+v", details.Emails)
	}
	if len(details.Addresses) != 1 || details.Addresses[0].City != "Karlsruhe" {
		t.Errorf("addresses = %+v", details.Addresses)
	}
}

func TestParseVCardsReadsLegacyPhoto(t *testing.T) {
	jpeg := bytes.Repeat([]byte{0xFF, 0xD8, 0xFF, 0xD9}, 30)
	b64 := base64.StdEncoding.EncodeToString(jpeg)
	rec, _ := parseOne(t, legacyCard("2.1", "FN:Jane Doe", "PHOTO;JPEG;BASE64:"+b64[:76], " "+b64[76:], ""))
	if !bytes.Equal(rec.PhotoData, jpeg) {
		t.Errorf("photo not extracted: %d bytes, want %d", len(rec.PhotoData), len(jpeg))
	}
}

func TestParseVCardsRejectsUndecodableText(t *testing.T) {
	for name, line := range map[string]string{
		"unknown charset":         "FN;CHARSET=X-NOPE:Jane",
		"bytes outside charset":   "FN;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:J=F6rg",
		"raw bytes outside UTF-8": "FN;CHARSET=UTF-8:J\xf6rg",
	} {
		recs, malformed := ParseVCards(append(legacyCard("2.1", line), twoCards...))
		if len(recs) != 2 || malformed != 1 {
			t.Errorf("%s: got %d records, %d malformed; want 2 and 1", name, len(recs), malformed)
		}
	}
}

func TestParseVCardsKeepsIndentedTextAfterBlankLineSeparate(t *testing.T) {
	rec, _ := parseOne(t, legacyCard("3.0", "FN:Jane Doe", "", "  stray text"))
	if rec.FullName != "Jane Doe" {
		t.Errorf("name = %q, want Jane Doe", rec.FullName)
	}
}
