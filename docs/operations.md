# Skrá — Operations

How to run Skrá in production.
It binds internally behind a reverse proxy that terminates TLS; the app owns authorization, the CSP, cookie flags, and per-share throttling.
See [`architecture.md`](architecture.md) for why the trust model is split this way.

## Configuration and reverse proxy

All configuration comes from `SKRA_*` environment variables; there are no defaults, so a missing or malformed value is a startup error.

| Env var | Example | Purpose |
|---|---|---|
| `SKRA_LISTEN` | `127.0.0.1:3000` | Bind to localhost so only the proxy reaches it |
| `SKRA_EXTERNAL_URL` | `https://contacts.example.com` | Public origin — builds absolute share links |
| `SKRA_COOKIE_SECURE` | `true` | Force the `Secure` cookie flag |
| `SKRA_SESSION_KEY` | (random, ≥32 chars) | Signs share-gate cookies; keep secret, and stable (changing it only makes visitors re-enter share PINs) |
| `SKRA_DB_PATH` | `/var/lib/skra/skra.db` | SQLite file location |

Rules that matter:

- Share links and the `Secure` cookie flag derive from `SKRA_EXTERNAL_URL` / `SKRA_COOKIE_SECURE`, **not** the internal HTTP connection — the app sees plain HTTP behind the proxy, so naive code would set non-`Secure` cookies on an HTTPS site.
- Division of responsibility — Proxy: TLS, coarse rate limiting, HSTS.
  App: authorization, CSP, `Referrer-Policy`, per-share throttling, secure-cookie flags.
- For a public share link the secret token is in the URL path, so the proxy's access log records it.
  Configure the proxy to omit path/query logging for `/s/*`, keep short log retention, and rely on expiry and revocation.

## Health and readiness

- `GET /healthz` — liveness; always 200 while the process is up.
  Point your process supervisor / uptime monitor here.
- `GET /readyz` — readiness; runs a cheap `SELECT 1` and returns 200 when the database is reachable, 503 otherwise.
  Use it for load-balancer readiness gating.

## Backups

The single SQLite file (BLOBs included) is the entire dataset. **Never `cp` a live WAL database.**

- **On-demand snapshot:** `skra backup --out /path/to/skra-YYYYMMDD.db` — a consistent, compacted copy via `VACUUM INTO`, safe on a live database.
  Refuses to overwrite an existing file.
  Needs only `SKRA_DB_PATH`.
- **Automatic pre-migration snapshot:** on startup, when an existing database has migrations to apply, Skrá writes `‹db›.pre-migrate-‹unixtime›.bak` beside it before applying them, so a regretted migration is always recoverable.

The binary does not do the following — operate these around it:

- **Rotation** (GFS: hourly→24h, daily→30d, weekly→1y): drive `skra backup` from cron / systemd timers with timestamped names and prune old files.
- **Encrypt at rest** before a backup leaves the host (it contains PII).
- **3-2-1 offsite** to S3-compatible storage or another host.
- **Verify:** periodic `PRAGMA integrity_check` on a copy plus real restore tests.
- **Low RPO / point-in-time:** add a Litestream sidecar streaming the WAL to object storage, alongside periodic snapshots.

## systemd

```ini
# /etc/systemd/system/skra.service
[Unit]
Description=Skra
After=network.target
OnFailure=notify-failure@%n.service

[Service]
Type=simple
User=skra
Group=skra
WorkingDirectory=/opt/skra
ExecStart=/opt/skra/skra serve
EnvironmentFile=/etc/skra/skra.env
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=/var/lib/skra

[Install]
WantedBy=multi-user.target
```

> `ProtectSystem=strict` makes the filesystem read-only — the SQLite data directory (and the backup destination, if a unit writes there) **must** appear in `ReadWritePaths` or writes fail.
> `notify-failure@.service` is a unit you provide; drop the `OnFailure` line if you have none.

## Logging

Skrá writes JSON lines (`log/slog`) to stdout; there is no log file, and the log level is fixed.
Fatal startup errors, such as a missing variable, go to stderr as plain text.
It logs startup, shutdown, maintenance problems, and errors.
There is **no access log** — take request counts, status codes, and latency from the reverse proxy.
Contact data and share tokens are kept out of the log by design; contacts are identified by internal id.

Under systemd, journald collects the output and handles rotation: set `SystemMaxUse=500M` and `MaxRetentionSec=2week` in `/etc/systemd/journald.conf`, and read it with `journalctl -u skra`.
With Docker, use the logging driver's own rotation (e.g. `--log-opt max-size=10m --log-opt max-file=3`).

### Contacts with an unreadable vCard

At startup Skrá may log this warning:

```json
{"level":"WARN","msg":"backfill found contacts with an unreadable vcard","backfill":"contact categories","contact_ids":[6]}
```

The stored card of those contacts cannot be parsed.
The app still starts, but the detail and edit pages of these contacts return an error, and a book's vCard export stops early at such a contact if it has a photo.
Imports and edits refuse to store such a card, so only data written by an older build should be affected.
To see which contacts they are, query a snapshot rather than the live file:

```sh
skra backup --out /tmp/skra-check.db
sqlite3 /tmp/skra-check.db "SELECT id, full_name FROM contacts WHERE id IN (6)"
```

The snapshot contains personal data; delete it afterwards.

## Monitoring

- External uptime monitor on `/healthz` (Uptime Kuma, UptimeRobot, or healthchecks.io).
- **Backup dead-man's-switch:** the backup job pings a healthcheck URL on success; silence triggers an alert.
  This is the highest-value monitor — it catches the failure mode that loses data.
- There is no metrics endpoint; use the proxy's metrics for traffic.

Signals that matter most for this app:

- **Disk space (#1)** — SQLite + photo BLOBs grow; alert at ~80%.
- Backup freshness; DB/WAL size trend.
- 5xx rate and p99 latency, from the reverse proxy.
- Spikes in `POST /login` requests at the proxy (a brute-force signal; the app does not log failed attempts).
- CPU / memory (image processing spikes).

Alerting can be as light as monit, cron + mail, or healthchecks.io built-ins.
