// Package vcardio converts between a contact's canonical vcard_raw and a rich, editable Details struct (multiple emails/phones/addresses, name components, and assorted scalar fields).
// It is the single place that knows the vCard representation, so the rest of the app works with Details.
package vcardio

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/emersion/go-vcard"
)

// Typed is a value with an optional type label (e.g. home/work/mobile).
type Typed struct {
	Type  string
	Value string
}

// Relation is a named family or social relation carried by vCard RELATED.
type Relation struct {
	Type string // spouse, child, parent, sibling, friend, …
	Name string
	UID  string // target contact UID, carried in the private X-SKRA-RELATED property
	URL  string // presentation only; set by callers, never serialized
}

// Address is a postal address with an optional type label.
type Address struct {
	Type       string
	Street     string
	City       string
	PostalCode string
	Country    string
}

// Empty reports whether the address has no content.
func (a Address) Empty() bool {
	return a.Street == "" && a.City == "" && a.PostalCode == "" && a.Country == ""
}

// SingleLine renders the address as one comma-separated line of its non-empty components, suitable as a free-text geocoding query for a map link.
func (a Address) SingleLine() string {
	parts := make([]string, 0, 4)
	for _, p := range []string{a.Street, a.City, a.PostalCode, a.Country} {
		if s := strings.TrimSpace(p); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", ")
}

// Details is the rich, editable view of a contact.
type Details struct {
	GivenName     string
	FamilyName    string
	FormattedName string // explicit display name; used when name components are absent
	Org           string
	Title         string
	Birthday      string
	Gender        string // vCard GENDER value: M, F, O, N or U
	Note          string
	Emails        []Typed
	Phones        []Typed
	Addresses     []Address
	URLs          []string
	Categories    []string
	Relations     []Relation
}

// CategoriesText renders the categories as one editable comma-separated line.
func (d Details) CategoriesText() string {
	return strings.Join(d.Categories, ", ")
}

// DisplayName is the contact's listing name: the given/family combination when present, otherwise the formatted name carried from FN.
func (d Details) DisplayName() string {
	if n := strings.TrimSpace(d.GivenName + " " + d.FamilyName); n != "" {
		return n
	}
	return strings.TrimSpace(d.FormattedName)
}

// PrimaryEmail returns the first email value, or "".
func (d Details) PrimaryEmail() string {
	if len(d.Emails) > 0 {
		return d.Emails[0].Value
	}
	return ""
}

// PrimaryPhone returns the first phone value, or "".
func (d Details) PrimaryPhone() string {
	if len(d.Phones) > 0 {
		return d.Phones[0].Value
	}
	return ""
}

// ownedFields are the properties Skrá models in Details.
// Merging an edit replaces exactly these and leaves every other property (CATEGORIES, RELATED, X-…, …) untouched.
// fieldSKRARelated carries the target contact UID beside a standard RELATED
// property (same TYPE, same order), so Skrá can link relations without putting
// a non-standard value into the portable RELATED field.
const fieldSKRARelated = "X-SKRA-RELATED"

var ownedFields = []string{
	vcard.FieldName, vcard.FieldFormattedName, vcard.FieldOrganization,
	vcard.FieldTitle, vcard.FieldBirthday, vcard.FieldGender, vcard.FieldNote,
	vcard.FieldEmail, vcard.FieldTelephone, vcard.FieldAddress, vcard.FieldURL,
	vcard.FieldCategories,
	// RELATED is deliberately not owned yet: relations are displayed but not
	// editable, so a merge keeps the imported property untouched.
}

// Encode renders Details as a canonical vCard 4.0 string with the given uid.
// PHOTO is intentionally not included; photos are stored separately.
func Encode(d Details, uid string) (string, error) {
	return encodeCard(vcard.Card{}, d, uid)
}

// MergeDetails folds an incoming record into an existing one for an
// "update existing" import: scalars keep the stored value unless blank, and
// multi-value fields are unioned (existing first) without duplicates.
func MergeDetails(existing, incoming Details) Details {
	merged := existing
	fill := func(dst *string, src string) {
		if strings.TrimSpace(*dst) == "" {
			*dst = src
		}
	}
	fill(&merged.GivenName, incoming.GivenName)
	fill(&merged.FamilyName, incoming.FamilyName)
	fill(&merged.FormattedName, incoming.FormattedName)
	fill(&merged.Org, incoming.Org)
	fill(&merged.Title, incoming.Title)
	fill(&merged.Birthday, incoming.Birthday)
	fill(&merged.Gender, incoming.Gender)
	fill(&merged.Note, incoming.Note)

	merged.Emails = mergeTyped(existing.Emails, incoming.Emails, func(t Typed) string {
		return strings.ToLower(strings.TrimSpace(t.Value))
	})
	merged.Phones = mergeTyped(existing.Phones, incoming.Phones, func(t Typed) string {
		var b strings.Builder
		for _, r := range t.Value {
			if r >= '0' && r <= '9' {
				b.WriteRune(r)
			}
		}
		return b.String()
	})
	merged.Addresses = mergeAddresses(existing.Addresses, incoming.Addresses)
	merged.URLs = mergeStrings(existing.URLs, incoming.URLs, strings.TrimSpace)
	merged.Categories = mergeStrings(existing.Categories, incoming.Categories, strings.TrimSpace)
	merged.Relations = mergeRelations(existing.Relations, incoming.Relations)
	return merged
}

func mergeTyped(existing, incoming []Typed, key func(Typed) string) []Typed {
	out := make([]Typed, 0, len(existing)+len(incoming))
	seen := make(map[string]bool, len(existing)+len(incoming))
	for _, list := range [][]Typed{existing, incoming} {
		for _, item := range list {
			if strings.TrimSpace(item.Value) == "" {
				continue
			}
			k := key(item)
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, item)
		}
	}
	return out
}

func mergeAddresses(existing, incoming []Address) []Address {
	out := make([]Address, 0, len(existing)+len(incoming))
	seen := make(map[string]bool, len(existing)+len(incoming))
	for _, list := range [][]Address{existing, incoming} {
		for _, addr := range list {
			if addr.Empty() {
				continue
			}
			k := strings.ToLower(strings.Join([]string{addr.Street, addr.PostalCode, addr.City, addr.Country}, "|"))
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, addr)
		}
	}
	return out
}

func mergeStrings(existing, incoming []string, trim func(string) string) []string {
	out := make([]string, 0, len(existing)+len(incoming))
	seen := make(map[string]bool, len(existing)+len(incoming))
	for _, list := range [][]string{existing, incoming} {
		for _, item := range list {
			item = trim(item)
			if item == "" || seen[item] {
				continue
			}
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

func mergeRelations(existing, incoming []Relation) []Relation {
	out := make([]Relation, 0, len(existing)+len(incoming))
	seen := make(map[string]bool, len(existing)+len(incoming))
	for _, list := range [][]Relation{existing, incoming} {
		for _, rel := range list {
			key := rel.Type + "|" + rel.UID + "|" + strings.ToLower(strings.TrimSpace(rel.Name))
			if seen[key] || (rel.Name == "" && rel.UID == "") {
				continue
			}
			seen[key] = true
			out = append(out, rel)
		}
	}
	return out
}

// EncodeMerged applies Details to an existing canonical card, replacing only the
// properties Skrá models. Unmodeled properties (CATEGORIES, RELATED, X-…,
// additional values) survive an edit instead of being silently dropped.
func EncodeMerged(existingRaw string, d Details, uid string) (string, error) {
	card, err := vcard.NewDecoder(strings.NewReader(existingRaw)).Decode()
	if err != nil {
		return "", fmt.Errorf("vcardio: decode existing card: %w", err)
	}
	for _, field := range ownedFields {
		delete(card, field)
	}
	return encodeCard(card, d, uid)
}

// WithUID returns the card unchanged except for a new UID, used when an import
// must re-mint a colliding UID without losing the card's other properties.
func WithUID(raw, uid string) (string, error) {
	card, err := vcard.NewDecoder(strings.NewReader(raw)).Decode()
	if err != nil {
		return "", fmt.Errorf("vcardio: decode card: %w", err)
	}
	card.SetValue(vcard.FieldUID, uid)
	vcard.ToV4(card)
	return encodeToString(card)
}

func encodeCard(card vcard.Card, d Details, uid string) (string, error) {
	card.AddName(&vcard.Name{FamilyName: d.FamilyName, GivenName: d.GivenName})
	card.SetValue(vcard.FieldFormattedName, d.DisplayName())
	setIf(card, vcard.FieldOrganization, d.Org)
	setIf(card, vcard.FieldTitle, d.Title)
	setIf(card, vcard.FieldBirthday, d.Birthday)
	setIf(card, vcard.FieldGender, strings.ToUpper(strings.TrimSpace(d.Gender)))
	setIf(card, vcard.FieldNote, d.Note)

	for _, e := range d.Emails {
		if strings.TrimSpace(e.Value) != "" {
			card.Add(vcard.FieldEmail, typedField(e))
		}
	}
	for _, p := range d.Phones {
		if strings.TrimSpace(p.Value) != "" {
			card.Add(vcard.FieldTelephone, typedField(p))
		}
	}
	for _, a := range d.Addresses {
		if a.Empty() {
			continue
		}
		adr := &vcard.Address{
			StreetAddress: a.Street, Locality: a.City,
			PostalCode: a.PostalCode, Country: a.Country,
		}
		if a.Type != "" {
			adr.Field = &vcard.Field{Params: vcard.Params{vcard.ParamType: {a.Type}}}
		}
		card.AddAddress(adr)
	}
	for _, u := range d.URLs {
		if strings.TrimSpace(u) != "" {
			card.Add(vcard.FieldURL, &vcard.Field{Value: u})
		}
	}
	for _, c := range d.Categories {
		if c = strings.TrimSpace(c); c != "" {
			// One property per category avoids the comma-list escaping ambiguity.
			card.Add(vcard.FieldCategories, &vcard.Field{Value: c})
		}
	}
	for _, r := range d.Relations {
		if strings.TrimSpace(r.Name) == "" {
			continue
		}
		relType := strings.TrimSpace(r.Type)
		if relType == "" {
			relType = vcard.TypeContact
		}
		card.Add(vcard.FieldRelated, &vcard.Field{
			Value:  r.Name,
			Params: vcard.Params{vcard.ParamType: {relType}, vcard.ParamValue: {"text"}},
		})
		if uid := strings.TrimSpace(r.UID); uid != "" {
			card.Add(fieldSKRARelated, &vcard.Field{
				Value:  uid,
				Params: vcard.Params{vcard.ParamType: {relType}},
			})
		}
	}

	card.SetValue(vcard.FieldUID, uid)
	vcard.ToV4(card)
	return encodeToString(card)
}

func encodeToString(card vcard.Card) (string, error) {
	var buf bytes.Buffer
	if err := vcard.NewEncoder(&buf).Encode(card); err != nil {
		return "", err
	}
	raw := buf.String()
	if _, err := vcard.NewDecoder(strings.NewReader(raw)).Decode(); err != nil {
		return "", fmt.Errorf("vcardio: encoded card is unreadable: %w", err)
	}
	return raw, nil
}

// Parse reads a vCard string into Details.
// A card with name components absent but FN present keeps the display name in GivenName so editing preserves it.
func Parse(raw string) (Details, error) {
	card, err := vcard.NewDecoder(strings.NewReader(raw)).Decode()
	if err != nil {
		return Details{}, err
	}

	var d Details
	if n := card.Name(); n != nil {
		d.GivenName = n.GivenName
		d.FamilyName = n.FamilyName
	}
	d.FormattedName = card.PreferredValue(vcard.FieldFormattedName)
	if d.GivenName == "" && d.FamilyName == "" && d.FormattedName != "" {
		d.GivenName = d.FormattedName
	}
	d.Org = card.PreferredValue(vcard.FieldOrganization)
	d.Title = card.PreferredValue(vcard.FieldTitle)
	d.Birthday = card.PreferredValue(vcard.FieldBirthday)
	sex, _ := card.Gender()
	d.Gender = strings.ToUpper(strings.TrimSpace(string(sex)))
	d.Note = card.PreferredValue(vcard.FieldNote)

	for _, f := range card[vcard.FieldEmail] {
		d.Emails = append(d.Emails, Typed{Type: f.Params.Get(vcard.ParamType), Value: f.Value})
	}
	for _, f := range card[vcard.FieldTelephone] {
		d.Phones = append(d.Phones, Typed{Type: f.Params.Get(vcard.ParamType), Value: f.Value})
	}
	for _, a := range card.Addresses() {
		addr := Address{
			Street: a.StreetAddress, City: a.Locality,
			PostalCode: a.PostalCode, Country: a.Country,
		}
		if a.Field != nil {
			addr.Type = a.Params.Get(vcard.ParamType)
		}
		d.Addresses = append(d.Addresses, addr)
	}
	for _, f := range card[vcard.FieldURL] {
		d.URLs = append(d.URLs, f.Value)
	}

	// A single CATEGORIES property is the conventional comma-separated list;
	// multiple properties (what Encode writes) each carry one category.
	catFields := card[vcard.FieldCategories]
	seenCat := make(map[string]bool)
	addCat := func(raw string) {
		c := strings.TrimSpace(raw)
		if c != "" && !seenCat[c] {
			seenCat[c] = true
			d.Categories = append(d.Categories, c)
		}
	}
	if len(catFields) == 1 {
		for _, c := range strings.Split(catFields[0].Value, ",") {
			addCat(c)
		}
	} else {
		for _, f := range catFields {
			addCat(f.Value)
		}
	}

	uidRefs := card[fieldSKRARelated]
	usedRef := make([]bool, len(uidRefs))
	for _, f := range card[vcard.FieldRelated] {
		name := strings.TrimSpace(f.Value)
		if name == "" {
			continue
		}
		relType := strings.ToLower(strings.TrimSpace(f.Params.Get(vcard.ParamType)))
		if relType == "" {
			relType = vcard.TypeContact
		}
		rel := Relation{Type: relType, Name: name}
		// Pair with the first unused X-SKRA-RELATED of the same type.
		for i, ref := range uidRefs {
			if usedRef[i] || !strings.EqualFold(strings.TrimSpace(ref.Params.Get(vcard.ParamType)), relType) {
				continue
			}
			rel.UID = strings.TrimSpace(ref.Value)
			usedRef[i] = true
			break
		}
		d.Relations = append(d.Relations, rel)
	}
	return d, nil
}

func setIf(card vcard.Card, field, value string) {
	if strings.TrimSpace(value) != "" {
		card.SetValue(field, value)
	}
}

func typedField(t Typed) *vcard.Field {
	f := &vcard.Field{Value: t.Value}
	if t.Type != "" {
		f.Params = vcard.Params{vcard.ParamType: {t.Type}}
	}
	return f
}
