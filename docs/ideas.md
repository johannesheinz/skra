# Skrá — Ideas & Backlog

Candidate changes that are not yet built.
These are options with recommendations, not commitments.
For what already ships, see [`features.md`](features.md).

---

## 1. Contacts in multiple address books

### Current model

A contact belongs to exactly one book: `contacts.address_book_id` is a single FK, with `UNIQUE(address_book_id, uid)`.
A contact cannot appear in two books.

Two ways to lift this, in increasing order of effort and correctness.

### Option A — Operational only (no schema change): move & duplicate

Add manager/admin actions without touching the data model.

**Move** — reassign a contact to a different book:
- Change `address_book_id` to the target book.
- Requires `manager` on **both** source and target books (or `admin`).
- The contact leaves the source book entirely (this is a move, not sharing).

**Duplicate / copy** — place a copy in another book:
- Create a new `contacts` row: new `id`, new `public_id`, **new `uid`** (uid must be unique per book and is a CardDAV resource id), copying `full_name`/`org`/`vcard_raw`/etc., and copying the photo bytes into a new `contact_photos` row.
- Requires read on the source and `manager` on the target.

Properties and trade-offs:
- Simple, fully reversible, no migration, lowest risk.
- But duplicates are **independent copies** — edits to one do not propagate; there is no single source of truth.
- **Photo bytes are duplicated** (the baseline keys `contact_photos` one-to-one by `contact_id`), increasing DB size.
- "In multiple books" is only approximated.

Use Option A if cross-filing is occasional and divergence is acceptable.

### Option B — Data-model change (recommended for true shared contacts): many-to-many

Make membership a relationship.
A contact has a **home/owner book** (for permissions and lifecycle) and may additionally appear in other books via a join table.
This is the hybrid M:N model, which is cleaner than a pure free-floating M:N because every contact still has a clear owner for authorization and deletion.

**Schema changes:**

```sql
-- Join table: which books a contact appears in.
CREATE TABLE contact_books (
    contact_id      INTEGER NOT NULL REFERENCES contacts(id)       ON DELETE CASCADE,
    address_book_id INTEGER NOT NULL REFERENCES address_books(id)  ON DELETE CASCADE,
    added_by        INTEGER REFERENCES users(id),
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (contact_id, address_book_id)
);
CREATE INDEX idx_contact_books_book ON contact_books(address_book_id);

-- contacts.address_book_id is renamed to owner_book_id (the contact's home).
-- The old UNIQUE(address_book_id, uid) is replaced by a global UNIQUE(uid):
--   a contact appears at most once per book (the join PK guarantees this),
--   and each contact has exactly one uid, so per-collection uid uniqueness holds.
```

**Migration (SQLite specifics):** adding the join table and `INSERT INTO contact_books SELECT id, address_book_id, NULL, datetime('now') FROM contacts;` is straightforward.
Renaming `address_book_id`→`owner_book_id` and changing the UNIQUE constraint requires the standard SQLite **table-rebuild** pattern (create new `contacts` table with the new shape, copy rows, drop old, rename)
inside a transaction with `PRAGMA foreign_keys=OFF` during the rebuild.
`modernc.org/sqlite` bundles a recent SQLite, so `RENAME COLUMN`/`DROP COLUMN` exist, but a UNIQUE change still needs the rebuild. **Snapshot the DB before running it** (the pre-migration backup covers this).

**Authorization changes (`can()` must be updated):**

```
can_read(user, contact):
    if admin: ALLOW
    return any( grant(user, b) in {viewer, manager}
                for b in contact_books[contact] )

can_write(user, contact):           # edit fields / photo / vcard
    if admin: ALLOW
    return grant(user, contact.owner_book_id) == manager

remove_from_book(user, contact, book):   # detach one membership
    requires grant(user, book) == manager

delete_contact(user, contact):           # remove entirely
    requires admin OR grant(user, contact.owner_book_id) == manager
```

Read access becomes the **union** over the contact's book memberships; write/edit is anchored to the **owner book** (one clear authority for edits avoids ambiguity).

**Deletion semantics:** distinguish two actions — *remove from this book* (delete the `contact_books` row) versus *delete the contact* (remove all memberships + the row + its photo).
Rule: a contact must belong to ≥1 book; removing it from its last book deletes the contact (or reassigns to an owner's "unfiled" book if you add one).

**Benefits that fall out of B:**
- One contact = one `vcard_raw` and **one photo blob** — no duplication, true single source of truth (resolves Option A's photo bloat).
- Import de-duplication can now **link** an existing contact into another book instead of copying it.

**CardDAV implications (still deferred, but design now):**
- CardDAV already permits the same vCard `UID` to appear in multiple collections, so the M:N model maps cleanly:
  each book is a collection; a shared contact appears as a resource in each book it belongs to, with the same `uid` and the same per-contact `etag`.
- Sync tokens are per-collection, so editing a shared contact bumps sync state in every book it belongs to — correct, just more bookkeeping.
  Keeping `etag` per-contact (not per-membership) is the right choice.

**Trade-offs:**
- Correct shared-contact semantics, no duplication, better import behavior.
- Higher effort and risk: touches the schema (rebuild migration), the `can()` resolver, deletion flows, list queries (join via `contact_books`), and the future CardDAV mapping.

### Recommendation

- If the requirement is genuinely "the same contact lives in several books and edits should stay in sync," choose **Option B** — and do it **before** there is much production data,
  since the rebuild migration is cheaper on a small database and the duplication habits of Option A are awkward to reconcile later.
- If cross-filing is rare and copies-that-diverge are acceptable, **Option A** ships immediately with near-zero risk and can be added now; you can still migrate to B later.
- Avoid a half-measure where Option A duplicates are manually kept in sync — that is the worst of both.

---

## 2. Full-text contact search (SQLite FTS5)

Search today is a simple `LIKE` filter over the structured columns (`full_name`, `org`, `primary_email`, `primary_phone`), backed by the existing indexes.
That is adequate for small books and exact substring matching, but it does not rank results, does not tokenize, and `LIKE '%term%'` cannot use an index (full scan per query).

When search quality or volume warrants it, add an **FTS5 virtual table** as an external-content index over `contacts`:

- Create `contacts_fts USING fts5(full_name, org, primary_email, primary_phone, content='contacts', content_rowid='id')`.
  External-content mode stores only the index, not a copy of the data — the contact row stays the single source of truth.
- Keep it in sync with `AFTER INSERT/UPDATE/DELETE` triggers on `contacts` (the standard FTS5 external-content trigger pattern).
- Query with `MATCH` and order by `bm25(contacts_fts)`; support prefix queries (`term*`) for type-ahead.
- `modernc.org/sqlite` bundles FTS5, so no build changes are needed.

Effort/risk: low–medium.
It is additive (new virtual table + triggers in a migration, swap the search query), needs no schema change to `contacts`, and can be introduced whenever the simple search becomes a limitation.
Consider adding it together with the multiple-address-books change so the search join accounts for `contact_books` membership.

---

## 3. Contact de-duplication

Import already de-duplicates at ingest time (by UID, email, phone, or name + birthday, as selected), but duplicates still accumulate from manual entry and from imports run with the “import as new” action.
A maintenance feature would find and merge existing duplicates within a book (and, once contacts can span books, across the books a user manages).

Shape:

- **Detection:** group candidates by strong keys first (exact email, exact normalized phone, exact `UID`), then optionally surface weaker matches (case/diacritic-normalized full name, or name + organization).
  Present candidate groups for review rather than auto-merging.
- **Merge UI:** for a chosen group, pick the surviving contact and combine fields — union the emails/phones/addresses/URLs, keep one photo, preserve the longest/most-complete `NOTE` —
  then rewrite the survivor's `vcard_raw` + denormalized columns, bump its `etag`, move or revoke the losers' share links, and delete the losers.
- **Safety:** dry-run preview of what merges into what; everything in one transaction; never merge across address books the user cannot manage.

This pairs naturally with the multi-value contact fields (a merge needs the full model to union correctly) and with the multiple-address-books change (cross-book de-duplication becomes "link the same contact into multiple books" rather than copy).
Effort/risk: medium — detection heuristics plus a careful merge transaction; no schema change for the within-book case.

---

## 4. CSV import

vCard import ships; CSV is the natural follow-up.
The staging/preview/commit pipeline is already format-agnostic — `import_uploads.format` exists, and `Analyze`/`ImportContacts` work on normalized records — so CSV only needs a parser that yields the same records.

Shape:

- **Header detection:** recognize the common exporters by their header signature — Google Contacts (`Name`, `Given Name`, `E-mail 1 - Value`, …), Outlook (`First Name`, `Last Name`, `E-mail Address`, …), and a generic fallback.
  Map known headers to the rich `vcardio.Details` fields (multiple emails/phones become multiple typed values).
- **Column mapping:** for an unrecognized header row, present a mapping step (each CSV column → a Skrá field or "ignore") before the preview.
  The mapping is part of the staged upload so the commit re-applies it.
- **Encoding:** handle UTF-8 + BOM, and Latin-1; detect the delimiter (comma/semicolon/tab).
- **Injection safety:** values are read as literal text; the export sanitizer (leading `= + - @`) already protects round-trips.
- **De-duplication:** reuse the existing configurable key spec (UID / email / phone / name + birthday) and the skip / import-as-new / update-existing actions.

Effort/risk: medium — the parser and header maps plus a mapping UI; no schema change (the staging table and commit path already exist).

---

## 5. Accessibility auditing in CI (axe / Lighthouse)

The accessibility work is guarded by a dependency-free Go invariant test (`internal/web/a11y_test.go`) that runs in the normal `go test` pass — it checks the structural affordances (labels, `alt`, accessible names, one `<h1>`, `lang`, `<title>`).
What a static parse cannot judge is the *computed* ARIA tree, colour-contrast ratios, and performance — the things a real browser-based audit (axe-core, Lighthouse) measures.

Adding such an audit to CI is deliberately **deferred** because it conflicts with the local-first / no-npm principle ([`development.md`](development.md)):
axe/Lighthouse/pa11y are Node tools requiring a headless Chrome and an npm dependency tree in CI.

If adopted later, keep it isolated from the build:

- A **separate** GitHub Actions job (never the release build) that: builds the `skra` binary, seeds a demo DB, starts the server, and runs **pa11y-ci** (bundles axe-core + HTML_CodeSniffer) or **Lighthouse CI** against a fixed URL list.
- Authenticated pages need a login step first — pa11y `actions` (type credentials, submit) or a pre-seeded session cookie.
- Treat it as an explicit, documented exception to the no-npm rule, and consider running it on a schedule rather than every push to limit the Node surface.
- Value: catches contrast regressions, ARIA/role mistakes, and performance budgets the Go check can't.

---

## 6. Secondary hardening (carried over from the 1.0 code review)

A five-part code review of 1.0 found **no confirmed critical/remotely-exploitable vulnerability**;
its nine High-severity findings were remediated and shipped as **1.1.0**
(image pixel cap, background maintenance ticker, streamed exports, real CI coverage + golangci-lint + govulncheck,
tests for the privileged/public paths, full server timeouts + body cap, bounded connection pool, rejected unknown import action, and share-link cleanup on delete).
These lower-severity items were deferred and are worth scheduling:

- **Login rate limiting / lockout** — `/login` has no throttle, so online brute force is possible and every attempt runs the expensive argon2 hash (a CPU-DoS lever).
  Add per-username throttling and temporary lockout (`internal/web/handlers/auth.go`); per-IP throttling additionally needs the app to trust a proxy-supplied client IP (`X-Forwarded-For` from configured trusted proxies), which it does not do today.
- **Bootstrap-admin password strength** — `skra create-admin` accepts any length while every in-app path enforces ≥8 characters; apply the same minimum (`main.go`, `createAdmin`).
- **Defined-type enums (anemic models)** — roles, access levels, and share modes are bare strings validated procedurally, so an invalid value like `User{Role:"root"}` is representable.
  Consider named types with validating constructors.
- **Repository/service seam** — `models` is free functions over a concrete `*db.DB`, so handlers can't be tested against fakes and a transaction can't span multiple model calls.
  This is the main friction against the multiple-address-books change.
- **Text timestamps** — `ShareLink.Usable` parses a hardcoded time layout; a stored value with different precision would silently brick the link (`internal/models/share_link.go`).
  Store/compare timestamps as a consistent type.
- **Duplicated helpers/constants** — two `nullString`/`nullableString` variants with divergent trim semantics, and duplicated time-format constants across `auth` and `models` that would break session/expiry logic if they desynced.
  Consolidate.
- **Index on `share_links(scope, target_id)`** — the shares-management lookup full-scans the table; negligible today, cheap to add when it grows.
- **Operational observability** — no container `HEALTHCHECK`, no `/metrics`, a fixed log level, and no access log (`/healthz` + `/readyz` already exist).
  Add as operational maturity grows.

---

## 7. Trusted reverse proxy (forwarded client IP)

The app runs behind a TLS-terminating reverse proxy but does not currently consume `X-Forwarded-*` headers: it takes its external identity only from `SKRA_EXTERNAL_URL` / `SKRA_COOKIE_SECURE` and never trusts forwarded client data.
That is safe, but it means the real client IP is not available to the app — a prerequisite for per-IP features such as login rate limiting (item 6).

Shape:

- Add a `SKRA_TRUSTED_PROXIES` config value (a list of CIDRs) and honor `X-Forwarded-Proto` / `-Host` / `-For` **only** when the immediate peer is in that list; ignore the headers otherwise so a direct client cannot spoof them.
- Resolve the client IP from the rightmost untrusted hop in `X-Forwarded-For`, and expose it to handlers (login throttle) and the access log.
- Keep absolute URLs and the `Secure` cookie flag deriving from `SKRA_EXTERNAL_URL` / `SKRA_COOKIE_SECURE`; forwarded headers inform request-scoped data (client IP, scheme), not the app's configured identity.

When implemented, move the operator-facing documentation back to where it was drafted:

- **`operations.md`** — restore the config-table row and the rule:
  - `| SKRA_TRUSTED_PROXIES | 127.0.0.1/32,10.0.0.0/8 | Only honor X-Forwarded-* from these sources |`
  - Honor `X-Forwarded-Proto` / `-Host` / `-For` only from `SKRA_TRUSTED_PROXIES`.
- **`architecture.md`** (Configuration & reverse proxy) — restore the rule:
  - Honor `X-Forwarded-Proto` / `-Host` / `-For` **only** from `SKRA_TRUSTED_PROXIES`.

Effort/risk: low–medium — config parsing plus a small trusted-peer middleware; pairs naturally with the login rate-limiting item.

---

## 8. Editing relations (two-way, no new table)

Relations already live in the canonical card as standard `RELATED;TYPE=…;VALUE=text:Name` plus the private `X-SKRA-RELATED;TYPE=…:<target-uid>` companion.
The detail view resolves the UID inside the same book and renders a link; the edit form does not manage relations yet.
This keeps the whole feature in `vcard_raw` — no join table — which is enough at this scale (a backlink query means parsing cards, not an index).

### What exists today, and what does not

Implemented: vCard import writes both properties (text for portability, UID for linking); the contact detail page parses them, resolves the UID within the same book, and links the matched contact; free-standing names render as text; an edit preserves both properties because `RELATED` and `X-SKRA-RELATED` are not owned by `EncodeMerged` yet.
Imported relations are therefore one-way and read-only — the source file is trusted as-is.

Not implemented: the Relations fieldset, the contact picker, custom type labels, inverse/symmetric propagation, removal of the back-relation, and cleanup on contact delete/merge/UID change.
`Details.Relation` currently carries `Type`, `Name`, `UID`, and a presentation-only `URL`; it has no `Label`.

### Representation

- Standard property: `RELATED;TYPE=spouse|child|parent|sibling|friend|…;VALUE=text:Name`.
- Link companion: `X-SKRA-RELATED;TYPE=<same type>:<target-uid>`, paired with the standard property by **type and order**.
- Custom type: keep the standard property portable with `TYPE=contact`, the user's label in `X-SKRA-LABEL=<label>`, and optionally `X-SKRA-REVERSE-LABEL=<label>` when the reverse side should use a different name (e.g. “godparent” ↔ “godchild”).
  Other clients still see a valid `contact` relation and the person's name; only Skrá shows the custom label.
- Model: `Details.Relation{Type, Label, Name, UID}`; `URL` stays presentation-only and is never serialized.
- Registry: `RelationType{Key, Label, Inverse, Symmetric}`. Labels are localized in the UI; the raw type token stays stable in the card.
- Source of truth is `vcard_raw`; no table, no foreign keys. Resolving a relation means parsing the target card; a backlink view would have to scan the book (acceptable now, an index can be derived later without becoming canonical).

### Types

- Symmetric: `spouse`, `partner`, `sibling`, `friend`, `colleague`, `neighbor`, `kin`.
- Directional: `parent` ↔ `child`, `guardian` ↔ `ward`.
- **Other…**: free-text label (trimmed, length-capped) with an optional reverse label. Without a reverse label the relation is one-way; with one, the two-way edit uses it.
- Self-relations are rejected. Multiple relations of the same type are allowed (several children); duplicate `(type, UID)` (or `(type, normalized text name)` for free-text targets) are collapsed.
- Existing cards may contain type tokens outside the registry; display them with the raw token rather than dropping them.

### Form

- A Relations fieldset with repeatable rows, the same add/remove pattern as emails and phones.
- Each row: type select (registry + Other…), target mode **contact** / **free text**, and either:
  - a contact picker scoped to the current book — search by name/email, exclude the contact itself, show the resolved name, store the UID; or
  - a free-text name for people who are not contacts (one-way).
- When **Other…** is selected, show the label input and an optional reverse-label input.
- Empty state explains that relations can link to another contact or to a name only.
- Server-side validation with field-level messages; the form re-renders with the submitted rows on error.
- Keyboard and screen-reader friendly: each row has labelled controls, the remove button has an accessible name, and the picker exposes the selected contact.
- The picker should reuse the existing contact search/fragment rather than a second directory implementation.

### Save semantics (one transaction)

1. Load the current relations from this card and the desired set from the form; diff into added / removed / changed.
2. For an added relation with a target UID in the same book, write the forward relation on this card and the inverse/symmetric relation on the target card (A gets `child` of B, B gets `parent` of A; spouse/sibling/friend mirror themselves).
3. For a removed relation, remove it here and remove the matching back-relation on the target (only when it points back to this contact).
4. A changed relation removes the old pair and writes the new pair.
5. Free-text targets are one-way. Custom labels without a reverse label are one-way.
6. Re-read the target card inside the transaction before rewriting it, so unrelated concurrent edits are not lost; bump both ETags.
7. If the target card is not visible or not writable, reject the save with a clear validation message rather than silently writing one side.

When editing ships, `RELATED` and `X-SKRA-RELATED` must become owned fields in `EncodeMerged`; otherwise removing a relation from the form would leave the old property in the card.
Unknown `X-` properties must still survive.

### Permissions and books

- Require write access on this card and the target card. A picker only offers contacts in the same book.
- Cross-book targets fall back to a free-text relation until contacts can belong to multiple books.
- Do not leak a target the viewer cannot see: an unresolvable UID displays the stored text name, without a link.
- A public share shows names only; link resolution is for authenticated viewers.

### Import, export, merge and deletion

- Import keeps relations exactly as the file has them, one-way. If a file contains both directions they are already two rows; do not synthesize a second inverse on import.
  A post-import “link relations” maintenance action could add missing inverses where both people exist, but that should be explicit (it rewrites other cards).
- Export uses the canonical raw card, so `RELATED` + the private UID/label properties leave as stored. Third-party clients may edit one side only; a repair action can reconcile.
- A UID re-mint during import changes the card's UID; existing `X-SKRA-RELATED` references elsewhere still point at the old UID and become text-only. A future import could rewrite those references in the same batch or report them.
- Merging duplicate contacts must remap relations: the survivor absorbs the loser's relations, references to the loser are rewritten to the survivor, names are refreshed, and duplicates collapsed — on both sides.
- Deleting a contact rewrites relations that point at it to text-only (drop the UID) rather than leaving dangling links. This touches other cards in the same book and must be transactional.

### Display and behavior

- Group by type in a stable order, show the localized type label (or custom label), then the target: a link when the UID resolves, otherwise the stored name.
- Names resolve live for linked targets; the text snapshot inside `RELATED` can become stale after a rename and is refreshed on the next save.
- Free-text relations are visually distinct but not color-coded.
- Public shares show plain names; no relation link resolution.
- No relation search/filter in this iteration; a backlink list would need card scanning or a derived index.

### Open questions

- Should custom types without a reverse label be symmetric by default, or explicitly one-way? The proposal is one-way unless a reverse label is given.
- Should import automatically add missing inverses, or remain byte-faithful to the file and offer a separate reconcile action?
- When a target is not writable, should the UI allow a one-way save with a warning, or reject it? The proposal rejects to avoid half-links.
- How to present multiple relations of the same type with the same free-text name (dedupe silently or keep both)? Proposal: dedupe by normalized text.
- Whether a relation should carry a free-text note of its own; not in this iteration.

### Tests

- Registry inverse/symmetric mapping and unknown types.
- Parse/encode round-trip for standard text, UID companion, and custom labels; unknown `X-` preservation.
- Two-way add/remove in a transaction; failure on target permission rolls both sides back.
- Self-relation and duplicate rejection; multiple children allowed.
- Free-text one-way; custom reverse label.
- Delete rewrites references to text-only; merge remaps UIDs; UID re-mint leaves no false links.
- UI form rendering, picker scoping, error re-render, and public-share text-only display.

Effort/risk: medium — a small type registry, a picker, and a careful two-card transaction; no schema change and no new table.

---

## 9. De-duplication refinements

The import preview matches on any selected key (**OR**), checked strongest first: exact UID, email (always Gmail-folded), digits-only phone, and name + birthday month/day (year ignored).
Duplicates follow one global action (skip / import as new / update existing), with a per-row **Exclude** checkbox that keeps a single row as a new contact.
These are deliberate, working defaults; the following refinements are optional.

Shape:

- **Country-aware phone matching.** Today formatting and whitespace are ignored, but `0721 123` and `+49 721 123` still differ.
  Normalise phone numbers to E.164 before keying them.
  That needs a default region, because a national number cannot be resolved without one: add `SKRA_DEFAULT_REGION` (env-only, no silent fallback, consistent with the config policy), or derive it from the contact's address country / a book-level region.
  Keep the raw value for display; normalise only the comparison key.
- **Match-all mode.** Add a “all selected keys must match” option next to the current OR behaviour.
  Define it as: every selected key must match the *same* candidate (rather than each key matching some candidate), so a weak name + birthday key can be combined with a strong email/phone key to cut false positives.
  Persist the mode with the rest of the dedupe spec in the preview/commit request and document it in the info panel.
- **Per-row actions.** Replace the global action + Exclude pair with a per-duplicate action selector (skip / create new / update existing), keeping a bulk default for the rest.
  Records matching an earlier row **in the same file** still cannot “update existing” — there is no stored contact yet — so they remain skip/create only; the UI should say so.
  The commit already identifies rows by their stable parsed index, so the request can carry `action:<index>` values alongside the dedupe spec.

Effort/risk: low for per-row actions and match-all (request parsing + preview controls); medium for phone normalisation, because it introduces a region setting and must not silently guess. All are additive and keep the one-table, `vcard_raw`-backed model.

---

## 10. Legacy vCard encodings

Import reads UTF-8 (with or without a BOM) and does not convert anything else.
Two kinds of older files are therefore accepted but stored garbled:

- **Quoted-printable** (vCard 2.1): `FN;ENCODING=QUOTED-PRINTABLE:J=C3=B6rg` becomes a contact named `J=C3=B6rg`.
- **Latin-1 / Windows-1252:** the raw bytes are stored as they are, which is not valid UTF-8.

Shape:

- Decode quoted-printable values according to their `ENCODING` and `CHARSET` parameters, including soft line breaks, and drop both parameters from the stored 4.0 card.
- When a file is not valid UTF-8, decode it as Windows-1252 before parsing, and say so in the preview.
- Until then, at least reject or flag affected cards in the preview rather than importing them silently.

Effort/risk: low–medium — contained in `internal/importing`, no schema change.
