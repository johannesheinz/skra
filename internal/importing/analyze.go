package importing

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Spec selects which keys identify a duplicate. UID and email are the safe
// defaults; phone and name+birthday are progressively weaker matches.
// Email matching always folds Gmail dots and +tags.
type Spec struct {
	ByUID          bool
	ByEmail        bool
	ByPhone        bool
	ByNameBirthday bool
}

// DefaultSpec is the historical behaviour: exact UID, then lowercased email.
func DefaultSpec() Spec {
	return Spec{ByUID: true, ByEmail: true}
}

// Candidate is an existing contact reduced to the keys used for matching.
type Candidate struct {
	ID       int64
	PublicID string
	UID      string
	Name     string
	Birthday string
	Emails   []string
	Phones   []string
}

// Classified is a record plus what it matched.
// ExistingID is set for a stored contact; 0 means a match with an earlier
// record in the same batch (or no duplicate at all).
type Classified struct {
	Record          Record
	Duplicate       bool
	MatchKey        string // uid, email, phone, name_birthday
	MatchedName     string // stored contact or earlier record in this file
	MatchedPublicID string // set only for a stored contact
	ExistingID      int64  // stored contact id; 0 means an earlier record in the batch
	Batch           bool   // matched an earlier record in this upload
}

// Summary counts the outcome of an import analysis.
type Summary struct {
	New       int
	Duplicate int
	Matches   map[string]int
}

type recordKeys struct {
	uid      string
	emails   []string
	phones   []string
	nameBday string
}

// Analyze classifies records against stored candidates and earlier records in
// the same batch, using the selected keys in strength order.
func Analyze(records []Record, existing []Candidate, spec Spec) ([]Classified, Summary) {
	byUID := make(map[string]int)
	byEmail := make(map[string]int)
	byPhone := make(map[string]int)
	byNameBday := make(map[string]int)

	addCandidate := func(index int, candidate Candidate) {
		if spec.ByUID && candidate.UID != "" {
			putFirst(byUID, candidate.UID, index)
		}
		if spec.ByEmail {
			for _, email := range candidate.Emails {
				if key := normalizeEmail(email); key != "" {
					putFirst(byEmail, key, index)
				}
			}
		}
		if spec.ByPhone {
			for _, phone := range candidate.Phones {
				if key := normalizePhone(phone); key != "" {
					putFirst(byPhone, key, index)
				}
			}
		}
		if spec.ByNameBirthday {
			if key := normalizeNameBirthday(candidate.Name, candidate.Birthday); key != "" {
				putFirst(byNameBday, key, index)
			}
		}
	}
	for i, candidate := range existing {
		addCandidate(i, candidate)
	}

	// Keys of records already seen in this batch, pointing at the batch index.
	batchUID := make(map[string]int)
	batchEmail := make(map[string]int)
	batchPhone := make(map[string]int)
	batchNameBday := make(map[string]int)

	lookup := func(key, table string) (found bool, existingID int64, batch bool, name, publicID string) {
		switch table {
		case "uid":
			if idx, ok := byUID[key]; ok {
				c := existing[idx]
				return true, c.ID, false, c.Name, c.PublicID
			}
			if idx, ok := batchUID[key]; ok {
				return true, 0, true, records[idx].FullName, ""
			}
		case "email":
			if idx, ok := byEmail[key]; ok {
				c := existing[idx]
				return true, c.ID, false, c.Name, c.PublicID
			}
			if idx, ok := batchEmail[key]; ok {
				return true, 0, true, records[idx].FullName, ""
			}
		case "phone":
			if idx, ok := byPhone[key]; ok {
				c := existing[idx]
				return true, c.ID, false, c.Name, c.PublicID
			}
			if idx, ok := batchPhone[key]; ok {
				return true, 0, true, records[idx].FullName, ""
			}
		case "name_birthday":
			if idx, ok := byNameBday[key]; ok {
				c := existing[idx]
				return true, c.ID, false, c.Name, c.PublicID
			}
			if idx, ok := batchNameBday[key]; ok {
				return true, 0, true, records[idx].FullName, ""
			}
		}
		return false, 0, false, "", ""
	}

	out := make([]Classified, 0, len(records))
	summary := Summary{Matches: make(map[string]int)}
	for i, record := range records {
		keys := keysFor(record, spec)

		matchKey := ""
		existingID := int64(0)
		fromBatch := false
		matchedName := ""
		matchedPublicID := ""
		match := func(key, table, label string) {
			if matchKey != "" || key == "" {
				return
			}
			if found, id, batch, name, publicID := lookup(key, table); found {
				matchKey, existingID, fromBatch = label, id, batch
				matchedName, matchedPublicID = name, publicID
			}
		}

		if spec.ByUID {
			match(keys.uid, "uid", "uid")
		}
		if spec.ByEmail {
			for _, email := range keys.emails {
				match(email, "email", "email")
			}
		}
		if spec.ByPhone {
			for _, phone := range keys.phones {
				match(phone, "phone", "phone")
			}
		}
		if spec.ByNameBirthday {
			match(keys.nameBday, "name_birthday", "name_birthday")
		}

		classified := Classified{Record: record, MatchKey: matchKey, MatchedName: matchedName, MatchedPublicID: matchedPublicID, ExistingID: existingID, Batch: fromBatch}
		if matchKey != "" {
			classified.Duplicate = true
			summary.Duplicate++
			summary.Matches[matchKey]++
		} else {
			summary.New++
		}
		out = append(out, classified)

		// Later records in this batch may match this one. Keep the first
		// occurrence of each key so a chain (A, B, C on the same email) always
		// points at the original A, not at the previous duplicate B.
		if spec.ByUID && keys.uid != "" {
			putFirst(batchUID, keys.uid, i)
		}
		if spec.ByEmail {
			for _, email := range keys.emails {
				putFirst(batchEmail, email, i)
			}
		}
		if spec.ByPhone {
			for _, phone := range keys.phones {
				putFirst(batchPhone, phone, i)
			}
		}
		if spec.ByNameBirthday && keys.nameBday != "" {
			putFirst(batchNameBday, keys.nameBday, i)
		}
	}
	return out, summary
}

func putFirst(m map[string]int, key string, index int) {
	if _, exists := m[key]; !exists {
		m[key] = index
	}
}

func keysFor(record Record, spec Spec) recordKeys {
	keys := recordKeys{uid: strings.TrimSpace(record.UID)}
	if spec.ByEmail {
		emails := record.Emails
		if len(emails) == 0 && record.Email != "" {
			emails = []string{record.Email}
		}
		for _, email := range emails {
			if key := normalizeEmail(email); key != "" {
				keys.emails = append(keys.emails, key)
			}
		}
	}
	if spec.ByPhone {
		phones := record.Phones
		if len(phones) == 0 && record.Phone != "" {
			phones = []string{record.Phone}
		}
		for _, phone := range phones {
			if key := normalizePhone(phone); key != "" {
				keys.phones = append(keys.phones, key)
			}
		}
	}
	if spec.ByNameBirthday {
		keys.nameBday = normalizeNameBirthday(record.FullName, record.Birthday)
	}
	return keys
}

// NormalizeEmail lowercases and trims; Gmail/Googlemail dots and +tags are
// always folded and both domains are treated as gmail.com.
func NormalizeEmail(value string) string {
	return normalizeEmail(value)
}

func normalizeEmail(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	at := strings.LastIndexByte(value, '@')
	if at < 0 {
		return value
	}
	local, domain := value[:at], value[at+1:]
	if domain == "gmail.com" || domain == "googlemail.com" {
		if plus := strings.IndexByte(local, '+'); plus >= 0 {
			local = local[:plus]
		}
		local = strings.ReplaceAll(local, ".", "")
		domain = "gmail.com"
	}
	return local + "@" + domain
}

// NormalizePhone reduces a number to its digits so formatting differences do
// not hide a match.
func NormalizePhone(value string) string {
	return normalizePhone(value)
}

func normalizePhone(value string) string {
	var b strings.Builder
	for _, r := range value {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// normalizeNameBirthday folds case and diacritics, collapses spaces, and pairs
// the name with the birthday's month and day. The year is deliberately ignored,
// so a stored 1990-01-01 matches an imported 1985-01-01.
func normalizeNameBirthday(name, birthday string) string {
	monthDay := birthdayMonthDay(birthday)
	if monthDay == "" {
		return ""
	}
	name = norm.NFD.String(name)
	var b strings.Builder
	for _, r := range name {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(r)
	}
	name = strings.ToLower(strings.Join(strings.Fields(b.String()), " "))
	if name == "" {
		return ""
	}
	return name + "|" + monthDay
}

// birthdayMonthDay extracts MM-DD from the common vCard birthday forms
// (YYYY-MM-DD, YYYYMMDD, --MM-DD, --MMDD, 0000-MM-DD). Anything unrecognised
// falls back to the trimmed text so two identical odd values still match.
func birthdayMonthDay(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(s, "--"); ok {
		digits := strings.ReplaceAll(rest, "-", "")
		if len(digits) >= 4 {
			return digits[0:2] + "-" + digits[2:4]
		}
		return strings.ToLower(s)
	}
	digits := strings.ReplaceAll(s, "-", "")
	if len(digits) >= 8 {
		return digits[4:6] + "-" + digits[6:8]
	}
	if len(digits) == 4 {
		return digits[0:2] + "-" + digits[2:4]
	}
	return strings.ToLower(s)
}
