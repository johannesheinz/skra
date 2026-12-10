# Skrá — Architecture

> **Origin note.** This began as the baseline plan written during the initialization phase — it fixed the decisions Skrá was first built against, and it remains the reference for the data model, security model, and rationale.
> It is **not** a live status report: some designs and implementations have changed since, and the app has grown beyond the original scope.
> For what the app does today see [`features.md`](features.md), for running it see [`operations.md`](operations.md), and for coding conventions see [`development.md`](development.md).
> The non-negotiable constraints at the end remain the standing invariants and should still hold.

A self-hosted application for storing, managing, and sharing/presenting contacts.

---

## Guiding spirit

The decisions in this document all serve a small set of principles that still hold:

- **Self-hosted and self-contained.** One static, CGO-free Go binary plus one SQLite file — photos included.
  Assets are embedded and served locally; no CDNs, no external services, no background daemons.
  It should be trivial to run and trivial to move.
- **Single instance, multi-user — not multi-tenant SaaS.** A global admin/user role plus per–address-book grants (viewer/manager).
  People without accounts get in through share links.
- **Easy to share, easy to customize.** Books and individual contacts can be shared publicly or behind a PIN gate; each user customizes their own experience (theme, locale, list preferences).
- **Security first.** argon2id, server-side sessions, CSRF, a self-only Content-Security-Policy, unguessable public IDs, no personal data in URLs or logs, formula-injection-safe CSV.
- **Easy to operate.** Single-command run, environment-only config with no silent defaults, consistent `VACUUM INTO` backups, liveness/readiness endpoints, a non-root distroless image.
- **Internationalization and accessibility as first-class concerns.** Locale-aware text, number, date, and address formatting; accessible names, keyboard focus management, and a high-contrast mode — verified by CI.
- **A best-practices mindset overall.** Modern Go, tests and linters in CI, and supply-chain hygiene (SHA-pinned actions, vulnerability scanning, automated dependency updates).

## Build history

The app was built in roughly this order.
It has since grown beyond the original scope; this is the sequence, not a live status report.

1. **Skeleton** — static CGO-free binary; SQLite with the mandated pragmas and an embedded migration runner; chi router with structured logging, graceful shutdown, and a health check; `skra serve`.
2. **Data & auth** — argon2id password hashing with lazy rehash; server-side sessions; CSRF on the auth forms;
   the RBAC resolver with 404-not-403 semantics; a contact-photo endpoint with strong ETag and conditional GET; `skra create-admin` bootstrap.
3. **Contacts** — the self-hosted, embedded asset foundation with a self-only CSP; address-book CRUD with per-book authorization;
   contact list, detail, and CRUD via the hybrid write path (structured columns plus a regenerated `vcard_raw`); the photo ingest pipeline (orient, strip metadata, downscale, re-encode).
4. **Presentation & export** — a permission-gated contact directory; vCard export (whole book or single contact, with embedded photos) and CSV export with formula-injection sanitization.
5. **Public sharing** — share links for a book or contact in three modes, manager-only to create, with an HMAC-signed gate and failure throttling for the short-link mode; public `/s/{token}` serving that reuses the directory presentation.
6. **User management** — admin account management, per-book membership management for managers, and self-service password change.
7. **Import** — one vCard (.vcf) flow: choose an existing writable book or create a new one, upload, dry-run preview with configurable de-duplication, then a transactional commit; per-card failures are isolated and a per-row exclude overrides the duplicate action.
8. **Backups & ops** — `skra backup` writing a consistent `VACUUM INTO` snapshot; an automatic startup snapshot before applying pending migrations; a `/readyz` DB-readiness endpoint.
9. **Beyond the baseline** — multi-value contact fields that round-trip through `vcard_raw`; category tags and gender; related-contact links; selectable address-book colours; per-user theming (light/dark/system); a fully localized interface with locale-aware formatting;
   an accessibility pass with an automatic and opt-in high-contrast mode and a CI invariant test; responsive and print stylesheets; an upcoming-birthdays dashboard; and a security/hardening pass.

---

## 1. Overview

**Skrá** (Old Norse / Icelandic for "register, list, record") is a contacts application inspired by Forgejo:
a **single Go binary** that serves both the backend and the server-rendered frontend, storing **all data in one SQLite file** (photos included).
It targets a **single instance with many users** — not multi-tenant SaaS — and runs on a plain Linux host behind a reverse proxy.

Fixed top-level decisions:

| Aspect | Decision |
|---|---|
| Name | Display: **Skrá**. ASCII everywhere in code/config/URLs/binary: **`skra`** |
| Language | **Go**, compiled to a single static binary |
| HTTP/router | `net/http` with **chi** |
| Frontend | Server-rendered `html/template` + **htmx**, assets embedded via `embed.FS` |
| Database | **SQLite**, single file, accessed via **`modernc.org/sqlite`** (pure Go, CGO-free) |
| Photos | Stored as **BLOBs inside SQLite** (single source of truth), in a dedicated table |
| Deployment | **Single instance, multi-user** (Forgejo-style); behind a TLS-terminating reverse proxy |
| Auth | Local accounts, **argon2id** hashing, server-side sessions, CSRF |
| Access control | Global role (`admin`/`user`) + **per–address-book grants** (`viewer`/`manager`) |
| External IDs | Random, unguessable `public_id` per externally referenced row |
| CardDAV | **Deferred** to a later phase; schema is pre-shaped to make it cheap to add |
| Font | **Space Grotesk** (Medium / 500) — assumed available |
| Logo assets | `skra-lockup.svg`, `skra-icon.svg`, `skra-favicon.svg`, `skra-wordmark.svg` — assumed available |

Build the static binary with:

```sh
CGO_ENABLED=0 go build -o skra .
```

---

## 2. Technology stack

- **Go** + **chi** router.
- **`modernc.org/sqlite`** — pure-Go SQLite driver; this is the load-bearing choice that keeps the binary static and cross-compilable.
  Do not switch to a CGO driver.
- **`html/template` + htmx**, CSS (Tailwind compiled at build time or plain CSS).
  All templates, CSS, JS, and the font files embedded via `embed.FS`.
- **`log/slog`** for structured logging (JSON in production).
- **argon2id** for password hashing.
- Embedded SQL migrations run by a startup migration runner.
- Suggested libraries: `emersion/go-vcard` for vCard parsing; a standard image library for the ingest pipeline.

---

## 3. Data storage

One SQLite file is the only data source, including photo binaries.

### Connection pragmas (apply on every open)

```sql
PRAGMA journal_mode = WAL;      -- concurrent reads with a single writer
PRAGMA busy_timeout = 5000;     -- wait rather than error on brief locks
PRAGMA foreign_keys = ON;       -- enforce FKs (off by default in SQLite)
PRAGMA synchronous = NORMAL;    -- safe and fast under WAL
```

`auto_vacuum` must be set **on the brand-new empty database, before any schema is created** (it cannot be changed later without a full `VACUUM`):

```sql
PRAGMA auto_vacuum = INCREMENTAL;
```

Reclaim freed pages (e.g. after photo deletes) periodically with `PRAGMA incremental_vacuum;`.

### Writer discipline

SQLite is single-writer.
Serialize writes (a single write connection or a write mutex) and rely on WAL + `busy_timeout` to avoid `database is locked`.
Write volume for a contacts app is low, so this is sufficient; it does, however, mean the app is single-node and does not scale horizontally.
If the product ever pivots to true multi-tenant SaaS at scale, that is the point to reconsider PostgreSQL.

---

## 4. Database schema

Consolidated initial schema (`internal/db/migrations/0001_init.sql`).
Integer `id` columns are internal and never exposed; `public_id` columns are what appear in URLs and API responses.

```sql
CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    public_id     TEXT NOT NULL UNIQUE,                 -- random >=128-bit base64url
    username      TEXT NOT NULL UNIQUE,
    email         TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,                        -- argon2id
    role          TEXT NOT NULL CHECK (role IN ('admin','user')),
    created_at    TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at    TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE address_books (
    id          INTEGER PRIMARY KEY,
    public_id   TEXT NOT NULL UNIQUE,
    name        TEXT NOT NULL,
    description TEXT,
    owner_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at  TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_address_books_owner ON address_books(owner_id);

CREATE TABLE contacts (
    id              INTEGER PRIMARY KEY,
    public_id       TEXT NOT NULL UNIQUE,
    address_book_id INTEGER NOT NULL REFERENCES address_books(id) ON DELETE CASCADE,
    full_name       TEXT NOT NULL,
    org             TEXT,
    primary_email   TEXT,
    primary_phone   TEXT,
    has_photo       INTEGER NOT NULL DEFAULT 0,   -- keeps list queries off the photo table
    vcard_raw       TEXT NOT NULL,                -- canonical fidelity + future CardDAV
    uid             TEXT NOT NULL,                -- stable resource id (CardDAV-ready)
    etag            TEXT NOT NULL,                -- bumps on every edit (CardDAV sync)
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at      TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE (address_book_id, uid)
);
CREATE INDEX idx_contacts_book ON contacts(address_book_id);
CREATE INDEX idx_contacts_name ON contacts(address_book_id, full_name);

-- Photos isolated so the hot contacts table stays lean.
CREATE TABLE contact_photos (
    contact_id INTEGER PRIMARY KEY REFERENCES contacts(id) ON DELETE CASCADE,
    mime_type  TEXT NOT NULL,
    bytes      BLOB NOT NULL,
    etag       TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- Per-book access grants.
CREATE TABLE address_book_members (
    address_book_id INTEGER NOT NULL REFERENCES address_books(id) ON DELETE CASCADE,
    user_id         INTEGER NOT NULL REFERENCES users(id)          ON DELETE CASCADE,
    access_level    TEXT NOT NULL CHECK (access_level IN ('viewer','manager')),
    granted_by      INTEGER REFERENCES users(id),
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (address_book_id, user_id)
);
CREATE INDEX idx_abm_user ON address_book_members(user_id);

-- Share links with three modes.
CREATE TABLE share_links (
    id           INTEGER PRIMARY KEY,
    token        TEXT NOT NULL UNIQUE,          -- path component
    mode         TEXT NOT NULL CHECK (mode IN ('authenticated','public_long','gated_short')),
    scope        TEXT NOT NULL CHECK (scope IN ('book','contact')),
    target_id    INTEGER NOT NULL,              -- internal id of book/contact
    secret_hash  TEXT,                          -- argon2id; REQUIRED when mode='gated_short'
    max_uses     INTEGER,
    use_count    INTEGER NOT NULL DEFAULT 0,
    failed_count INTEGER NOT NULL DEFAULT 0,    -- gate brute-force throttling
    expires_at   TEXT,
    revoked      INTEGER NOT NULL DEFAULT 0,
    created_by   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at   TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_share_links_token ON share_links(token);

CREATE TABLE sessions (
    id         TEXT PRIMARY KEY,               -- random session id
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_sessions_user ON sessions(user_id);
```

Later additive migrations used by the current import and UI:

- `import_uploads.created_book` (`0006`) — marks a book created for a staged import so cancel/stale cleanup can remove it while empty.
- `contact_categories` (`0007`) — denormalized category rows (`contact_id`, `category`) for filtering and the distinct tag list without parsing every card.
- `address_books.color` (`0008`) — the chosen palette index (`-1` keeps the legacy id-derived colour).

### Contact storage model (hybrid)

Each contact keeps **structured columns** (name, org, primary email/phone) for fast listing and search, **and** a canonical **`vcard_raw`** blob holding the full record (multiple emails/phones/addresses, vendor `X-` fields, etc.).
Edits merge the modeled fields into the existing `vcard_raw` (`EncodeMerged`) and update the structured columns + `etag`, so properties Skrá does not model (`CATEGORIES`, `RELATED`, `X-…`) survive an edit.
Category rows in `contact_categories` are kept in sync on create, edit, and import.
`uid`, `etag`, and `updated_at` exist from day one specifically so CardDAV can be added later without a migration.

---

## 5. User model & access control

### Roles and grants

- **Global role** (`users.role`): `admin` | `user`.
  - `admin` — superuser: manages users, and has implicit `manager` access to every address book.
  - `user` — normal account; all book access derives from grants.
- **Per-book grant** (`address_book_members.access_level`): `viewer` | `manager`.
  - `viewer` — read + download/export for that book.
  - `manager` — full CRUD on the book, plus manage its share links and its members.

This expresses the required scenario directly: a "manager" is a user holding `manager` grants on their books (e.g. ~10), while a limited user holds `viewer` grants on only the books they may see (e.g. 2) and sees nothing else.

### Enforcement

Route every access through one resolver:

```
can(user, book, action):
    if user.role == "admin": return ALLOW
    grant = address_book_members[user, book]
    if grant is None: return DENY_AS_NOT_FOUND     # see §6
    if action == read:  return grant in {viewer, manager}
    if action == write: return grant == manager
```

Contacts, photos, and exports inherit their book's permission — never check them in isolation.
Authorization is enforced **server-side on every route**, including photo and export endpoints (a photo is PII).
UI gating is not a substitute.

---

## 6. Identifiers & PII protection

- **Two-tier IDs:** internal integer `id` (never exposed) + random `public_id` (≥128-bit, base64url) used in all URLs, responses, templates, and error messages.
  Do not expose sequential IDs; do not use ULIDs externally (their ordering leaks counts/sequence).
- **No IDOR:** every external reference resolves `public_id → id` and runs `can(...)` before returning anything.
- **404, not 403, for resources the user may not know exist.** Returning 403 confirms existence.
  Use 403 only for an action denied *within* a book the user can already see.
- **Keep PII out of URLs** (reference by `public_id`, never name/email) so it never lands in proxy logs, history, or `Referer`.
- **Constant-time comparison** for tokens/secrets; lookups indexed so found-vs-not timing does not leak.
- **Scrub PII from logs**; never log contact records, emails, or share tokens.
- On any shareable page: `noindex`, `Referrer-Policy: no-referrer`, a restrictive CSP, and no third-party resource loads.

---

## 7. Sharing & presenting

Capabilities: public read-only links, a polished directory/presentation view, and export/download (vCard + CSV).

### Three share modes

| Mode | URL | Who may view | Protected by |
|---|---|---|---|
| `authenticated` | short token | logged-in users (optionally restricted to grants) | the user's session |
| `public_long` | **long** random token (≥160-bit) | anyone on the internet | the unguessable URL (capability URL) |
| `gated_short` | short slug | anyone who passes a gate | a required PIN/password (or OTP) |

Creation rules (enforced):
- `gated_short` **must** have `secret_hash` set — reject creation otherwise (a short slug without a secret is guessable).
- `public_long` token must be high-entropy (≥160-bit).
- All modes support `expires_at`, `max_uses`, and `revoked`.

Verification flow:
1. Look up by `token` (indexed; constant-time on the secret).
   Reject if revoked/expired/uses-exhausted.
2. `authenticated` → require a valid session (and matching grant if configured).
3. `public_long` → serve anonymously.
4. `gated_short` → show a gate; verify PIN/OTP (argon2id, constant-time); on success set a short-lived signed cookie scoped to that share.
   Throttle failed attempts via `failed_count` (proxy rate limiting is too coarse to stop slow per-link guessing).

Presentation view: a single shared template powers both the authenticated browse and the public share, with edit controls toggled by permission.

**Operational caveat:** for `public_long`, the secret token is in the URL path, so the reverse proxy's access log will record it.
Configure the proxy to omit path/query logging for share routes (`/s/*`), keep short log retention, and rely on expiry + revocation.

---

## 8. Import

### Formats

- **vCard (.vcf)** — current: versions 2.1 / 3.0 / 4.0; files may contain many concatenated cards.
- **CSV and LDIF** — planned, not implemented yet.

### Pipeline

There is one entry point, `/import`:

1. choose an existing book the user may manage, or name a new book;
2. upload the file; it is staged and the browser is redirected to a dry-run preview (`GET /import/{token}`);
3. adjust the duplicate spec, then commit or cancel; the commit is one transaction.

A new book is created at upload time and removed again if the import is cancelled or the staged upload goes stale (one hour).
Importing into an existing book requires write access (manager/owner; admins implicitly); creating a new book is open to any signed-in user, matching the normal “new address book” action.

The vCard parser yields one normalized record per card; the writer maps it to `vcard_raw` plus the denormalized columns and `contact_categories` rows.
Per-card failures are counted and never abort the batch. Embedded photos go through the image pipeline (§9).

### De-duplication and merge

The preview compares each incoming card with the book's stored contacts and with earlier cards in the same file.
Keys are selectable and **OR**-ed, checked strongest first:

- exact UID;
- email, always lowercased and Gmail-folded (dots and `+tags` removed; `googlemail.com` = `gmail.com`);
- phone, digits only (formatting and whitespace ignored);
- name + birthday, case/diacritic-folded and year-insensitive (month/day only).

Actions:

- **skip** duplicate rows;
- **import as new**, minting a fresh UID when it collides;
- **update existing**, merging the incoming card into the stored one: union emails/phones/addresses/categories, fill blank scalars, keep the stored UID and photo (use the incoming photo only when none exists), and bump the ETag.
  A UID re-mint re-encodes the original card so unmodeled properties survive.

A per-row **Exclude** checkbox keeps that one row as a new contact while the remaining duplicates follow the chosen action.
Matches with an earlier row in the same upload are identified as in-file matches; they have no stored contact to update.
The preview shows both the matched key and the matched contact/row name.

### Encoding and robustness

- Handle UTF-8 + BOM, Latin-1, and quoted-printable (vCard 2.1).
- Import targets a chosen address book; write access is enforced per book.
- One bad card never aborts the batch; the commit is all-or-nothing.

---

## 9. Images

Single source of truth: photo bytes live in `contact_photos` as BLOBs.

### Ingest normalization (always)

1. Decode and fix orientation from EXIF.
2. **Strip all metadata** (size reduction and removes GPS/PII).
3. Downscale to a cap (e.g. 512×512 avatar; optional 1024 master).
4. Re-encode at quality ~80.

This is what keeps BLOB storage small; never store originals.

### Format

Store a **single normalized JPEG master**.
JPEG serves directly to the browser *and* embeds directly into a vCard `PHOTO` on export — no transcoding anywhere, which is the most convenient path.
(If storage size later becomes a concern, a WebP master with JPEG-on-export is the fallback, since some clients reject WebP in vCard `PHOTO`.)

### Serving & export

- Serve bytes with correct `Content-Type`, a strong `ETag` (`contact_photos.etag`), and `Cache-Control`; honor `If-None-Match` → `304`.
- `contacts.has_photo` lets list/detail views avoid joining the photo table.
- Optional small thumbnail column for large list views.
- Export: embed the master as base64 in vCard `PHOTO`. **Do not double-store** — the bytes live once in `contact_photos`; the `PHOTO` line is synthesized on export.

### HEIC caveat

iPhone HEIC decoding generally needs libheif via CGO, which conflicts with the CGO-free binary.
Decide deliberately: either reject HEIC with a clear message, or shell out to an optional external converter if present.

---

## 10. CardDAV (deferred)

Not in the initial scope.
The schema is already shaped for it: stable `uid`, per-contact `etag`, `updated_at`, and canonical `vcard_raw`.
When added, each address book becomes a CardDAV collection and the implementation adds the WebDAV verbs (`PROPFIND`, `REPORT`, `GET`, `PUT`, `DELETE`) plus a sync-token over the existing data.
Native clients (Thunderbird, iOS/macOS Contacts, DAVx⁵) then sync directly.

---

## 11. Configuration & reverse proxy

The app runs behind a reverse proxy that terminates TLS and does coarse rate limiting and HSTS.
The app binds internally and is told its external identity through `SKRA_*` environment variables (listed in [`operations.md`](operations.md)).

The security-relevant rules:
- All generated absolute URLs use `SKRA_EXTERNAL_URL`, never the internal `host:port`.
- **Drive the `Secure` cookie flag (and cookie domain) from `SKRA_EXTERNAL_URL`/`SKRA_COOKIE_SECURE`, not the internal HTTP connection.** The app sees plain HTTP internally; naive code would set non-`Secure` cookies on an HTTPS site.
- Division of responsibility — Proxy: TLS, coarse rate limiting, HSTS.
  App: authorization, CSP, `Referrer-Policy`, per-share throttling, secure-cookie flags, and the `/s/*` log-hygiene guidance.

---

## 12. Backups & operations

The SQLite file (with its BLOBs) is the entire dataset, so it must never be naively `cp`'d from a live WAL database.
The design principle is a consistent snapshot via `VACUUM INTO` (exposed as `skra backup`), an automatic snapshot before migrations, encryption before anything leaves the host, and offsite copies.

Running Skrá on a plain Linux host — the config and reverse-proxy setup, the `systemd` unit, log rotation, backups, and monitoring — is covered end to end in [`operations.md`](operations.md).

---

## 13. CLI

- `skra serve` — run the HTTP server.
- `skra backup --out <path>` — consistent `VACUUM INTO` snapshot.
- `skra create-admin` — first-run admin bootstrap (reads `SKRA_DB_PATH` and the `SKRA_ADMIN_*` credentials; refuses when users already exist).
- `skra version` — print the release version.

Import is a web flow (`/import`), not a CLI command.

---

## 14. Branding & assets

- Display name **Skrá**; ASCII `skra` for binary, repo, module path, config keys, URLs.
- UI/wordmark font: **Space Grotesk** (Medium / 500) — self-host the WOFF2 files (served by the binary) for UI text.
- Logo files (provided, monochrome, `currentColor`, theme-adaptive):
  - `skra-lockup.svg` — primary horizontal logo (icon + wordmark; wordmark is outlined, no font dependency).
  - `skra-icon.svg` — contact-card icon with a waving avatar (the wave is the wordmark's acute accent).
  - `skra-favicon.svg` — rounded square + waving figure only.
  - `skra-wordmark.svg` — outlined wordmark alone.
- For crisp 16px rendering, a solid-square favicon variant may be added later.

---

## 15. Suggested project layout

```
skra/
├── main.go
├── go.mod
├── Dockerfile
└── internal/
    ├── config/        # env loading; SKRA_* keys
    ├── db/
    │   ├── db.go      # open, pragmas, auto_vacuum on fresh DB, run migrations, write serialization
    │   └── migrations/0001_init.sql   # embedded
    ├── models/        # users, address books, contacts, photos, share links
    ├── auth/          # argon2id, sessions, login middleware, CSRF
    ├── rbac/          # can(user, book, action); role/grant middleware
    ├── importing/     # vCard parser, de-duplication spec/analysis
    ├── images/        # ingest pipeline (orient, strip, downscale, re-encode), serving
    ├── sharing/       # token generation, modes, gate
    └── web/
        ├── handlers/
        ├── templates/ # embedded html/template
        └── static/    # embedded CSS/JS/htmx + fonts
```

---

## 16. Non-negotiable constraints (do not regress)

1. CGO-free build (`modernc.org/sqlite`) — keep the single static binary.
2. SQLite is the only datastore; photos stay as BLOBs (single source of truth).
3. Authorization enforced server-side on every route via `can(...)`; 404-not-403 for unknown-to-user resources.
4. Only `public_id` is ever exposed externally.
5. `gated_short` share links require a secret; `public_long` tokens must be high-entropy.
6. Never log share tokens or PII; never put PII in URLs.
7. Secure-cookie flag and absolute URLs derive from `SKRA_EXTERNAL_URL`, not the internal connection.
8. Backups via `VACUUM INTO` (never naive copy); encrypt before offsite.
9. Preserve `vcard_raw`, `uid`, `etag`, `updated_at` — they are the CardDAV on-ramp.
