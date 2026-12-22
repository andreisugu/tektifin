# Configuration Reference

Everything non-secret lives in `config.yml`; credentials live in a `0600` `secrets.yml` (or in environment variables). Every `TEKTIFIN_*` environment variable overrides the YAML value when set. See [DEPLOYMENT.md](DEPLOYMENT.md) for install, proxy, and hardening guides, and [SECURITY.md](../SECURITY.md) for the operator checklist.

## `config.yml`

| Key | Default | Description |
|---|---|---|
| `server_name` | `Tektifin` | Display name advertised to Jellyfin clients via `/System/Info` |
| `listen_addr` | `127.0.0.1:8096` | HTTP listen address; keep loopback behind a proxy or tunnel |
| `public_url` | `http://127.0.0.1:8096` | Public base URL advertised in `/System/Info/Public`; use `https://media.example.com` on public deployments |
| `data_dir` | `/var/lib/tektifin` | Holds `tektifin.db` (SQLite WAL) and the `images/` artwork cache |
| `media_dir` | `""` | Local filesystem media root; when set, storage switches from WebDAV to zero-copy local `sendfile` |
| `fallback_font_dir` | `""` | Directory of subtitle fallback fonts served by `/FallbackFont/Fonts`; empty disables |
| `secrets_path` | `/etc/tektifin/secrets.yml` | Path to the `0600` secrets file |
| `stream_secret_path` | `/etc/tektifin/stream.secret` | Raw HMAC-SHA256 secret (≥16 chars) for signed edge `302` redirects |
| `stream_base_url` | `""` | Public base URL of the signed media edge; must itself be HTTPS-reachable when used for redirects |
| `lan_stream_base_url` | `""` | LAN base URL used when the client IP matches `lan_cidrs` |
| `stream_ttl_seconds` | `21600` | Signed redirect URL lifetime in seconds (6 h) |
| `default_stream_mode` | `auto` | `auto`, `redirect`, or `proxy`; `proxy` gives HTTP 206 Range streaming behind a tunnel when no public HTTPS media edge exists |
| `scan_interval_minutes` | `30` | Periodic incremental scan interval; `0` disables periodic scans |
| `hide_public_users` | `false` | Return `[]` from `/Users/Public` so usernames stay hidden on login screens; set `true` publicly |
| `trusted_proxies` | `["127.0.0.1/32", "::1/128"]` | Proxy CIDRs allowed to supply `CF-Connecting-IP`, `X-Real-IP`, right-to-left untrusted `X-Forwarded-For`, and `X-Forwarded-Proto` |
| `lan_cidrs` | `["192.168.0.0/16"]` | Client subnets treated as home LAN for `lan_stream_base_url` |
| `cors_allowed_origins` | `[]` (keeps `*`) | Browser CORS allowlist; empty keeps `*` for native clients; explicit origins also restrict the `/socket` WebSocket `Origin` check against CSWSH |
| `admin_allowed_cidrs` | `[]` | CIDRs allowed to reach `/admin` and `/admin/api/*`; empty keeps `/admin` open to authenticated admins from any IP |
| `disable_quick_connect` | `false` | `true` disables `/QuickConnect/*` entirely (recommended on public servers that don't use TV sign-in codes) |
| `tls_cert_file` / `tls_key_file` | `""` | Native TLS 1.2+ certificate/key pair; must be set together or both empty |
| `hsts_max_age_seconds` | `31536000` | `Strict-Transport-Security` max-age emitted on HTTPS or trusted-proxy `X-Forwarded-Proto: https`; `0` disables |
| `max_concurrent_connections` | `512` | Stdlib connection cap for low-RAM hosts (`0` → 512, `< 0` disables) |
| `forward_auth_header` | `""` | Trusted-proxy SSO header (e.g. `Remote-User`, `X-Authentik-Username`); honored only when the direct peer is in `trusted_proxies` |
| `metrics_enabled` | `false` | Exposes pure-stdlib Prometheus text metrics at `GET /metrics` |
| `webhooks` | `[]` | Outbound HMAC-signed webhooks: list of `{url, secret, events}` |
| `apprise_url` / `apprise_tags` | `""` | Self-hosted Apprise API bridge endpoint and optional notification tags |
| `libraries` | Anime / Shows / Movies | List of `{name, collection_type: movies\|tvshows, prefix, is_anime}` mapping library names to media-root subfolders |

A fully commented example lives at [`deploy/config.example.yml`](../deploy/config.example.yml).

## `secrets.yml` (mode `0600`)

| Key | Env override | Purpose |
|---|---|---|
| `webdav_url` | `TEKTIFIN_WEBDAV_URL` | WebDAV media root URL (ignored when `media_dir` is set) |
| `webdav_user` | `TEKTIFIN_WEBDAV_USER` | WebDAV Basic Auth username |
| `webdav_pass` | `TEKTIFIN_WEBDAV_PASS` | WebDAV Basic Auth password |
| `tmdb_api_key` | `TEKTIFIN_TMDB_API_KEY` | Optional TMDB v3 API key (richer backdrops, cast, metadata) |
| `discord_webhook` | `TEKTIFIN_DISCORD_WEBHOOK` | Discord webhook URL for newly added media notifications |
| `internal_token` | `TEKTIFIN_INTERNAL_TOKEN` | Shared secret accepted as `X-Tektifin-Token` on `POST /internal/rescan` and `GET /metrics` |
| `stream.secret` (raw file at `stream_secret_path`) | `TEKTIFIN_STREAM_SECRET` | HMAC-SHA256 secret matching [`scripts/stream-auth.lua`](../scripts/stream-auth.lua) |

See [`deploy/secrets.example.yml`](../deploy/secrets.example.yml). Legacy `FINLITE_*` variable names still work for the WebDAV, TMDB, and stream-secret overrides so existing units keep running after the rename.

## Environment variables

Overrides apply after `config.yml` (and `secrets.yml`) are loaded: a set, non-empty variable wins; an unset or empty one leaves the YAML value untouched. Malformed ints/bools are logged and ignored rather than breaking boot. Booleans accept `1/0`, `true/false`, `yes/no`, `on/off`; list variables are comma-separated; string values are trimmed and URL values get trailing slashes stripped.

| Variable | Type | Overrides |
|---|---|---|
| `TEKTIFIN_SERVER_NAME` | string | `server_name` |
| `TEKTIFIN_LISTEN_ADDR` | string | `listen_addr` |
| `TEKTIFIN_PUBLIC_URL` | string | `public_url` |
| `TEKTIFIN_DATA_DIR` | string | `data_dir` |
| `TEKTIFIN_MEDIA_DIR` | string | `media_dir` |
| `TEKTIFIN_FALLBACK_FONT_DIR` | string | `fallback_font_dir` |
| `TEKTIFIN_DEFAULT_STREAM_MODE` | string | `default_stream_mode` |
| `TEKTIFIN_STREAM_BASE_URL` | string | `stream_base_url` |
| `TEKTIFIN_LAN_STREAM_BASE_URL` | string | `lan_stream_base_url` |
| `TEKTIFIN_TLS_CERT_FILE` | string | `tls_cert_file` |
| `TEKTIFIN_TLS_KEY_FILE` | string | `tls_key_file` |
| `TEKTIFIN_FORWARD_AUTH_HEADER` | string | `forward_auth_header` |
| `TEKTIFIN_APPRISE_URL` | string | `apprise_url` |
| `TEKTIFIN_APPRISE_TAGS` | string | `apprise_tags` |
| `TEKTIFIN_WEBDAV_URL` | string | `secrets.webdav_url` |
| `TEKTIFIN_WEBDAV_USER` | string | `secrets.webdav_user` |
| `TEKTIFIN_WEBDAV_PASS` | string | `secrets.webdav_pass` |
| `TEKTIFIN_TMDB_API_KEY` | string | `secrets.tmdb_api_key` |
| `TEKTIFIN_DISCORD_WEBHOOK` | string | `secrets.discord_webhook` |
| `TEKTIFIN_INTERNAL_TOKEN` | string | `secrets.internal_token` |
| `TEKTIFIN_STREAM_SECRET` | string | stream HMAC secret (file at `stream_secret_path`) |
| `TEKTIFIN_HIDE_PUBLIC_USERS` | bool | `hide_public_users` |
| `TEKTIFIN_DISABLE_QUICK_CONNECT` | bool | `disable_quick_connect` |
| `TEKTIFIN_METRICS_ENABLED` | bool | `metrics_enabled` |
| `TEKTIFIN_SCAN_INTERVAL_MINUTES` | int | `scan_interval_minutes` |
| `TEKTIFIN_STREAM_TTL_SECONDS` | int | `stream_ttl_seconds` |
| `TEKTIFIN_MAX_CONCURRENT_CONNECTIONS` | int | `max_concurrent_connections` |
| `TEKTIFIN_HSTS_MAX_AGE_SECONDS` | int | `hsts_max_age_seconds` |
| `TEKTIFIN_TRUSTED_PROXIES` | list | `trusted_proxies` |
| `TEKTIFIN_LAN_CIDRS` | list | `lan_cidrs` |
| `TEKTIFIN_CORS_ALLOWED_ORIGINS` | list | `cors_allowed_origins` |
| `TEKTIFIN_ADMIN_ALLOWED_CIDRS` | list | `admin_allowed_cidrs` |
| `TEKTIFIN_HEALTHCHECK_URL` | string | `tekt healthcheck` default probe URL (default `http://127.0.0.1:8096/health`); CLI-only, no YAML key |

## CLI reference

```bash
tekt serve       [-config /etc/tektifin/config.yml]
tekt scan        [-config ...] [-path <file|dir>]... [-json] [-async] [-offline] [-force-meta] [-reprobe] [-url <base>] [paths...]
tekt user add    [-config ...] [-admin] [-stream auto|redirect|proxy] <username>
tekt user passwd [-config ...] <username>
tekt user list   [-config ...]
tekt user delete [-config ...] <username>
tekt user totp-reset [-config ...] <username>
tekt apikey add  [-config ...] [-user <admin>] <label>
tekt backup      [-config ...] [-nas=true|false] [-out /path/tektifin.db.gz]
tekt healthcheck [-url http://127.0.0.1:8096/health] [-timeout 3s]
tekt version
```

- **`user add` / `user passwd` read the password from stdin** (minimum 4 characters) so secrets never appear in shell history or process listings:
  ```bash
  printf '%s\n' 'your-password' | sudo -u tektifin tekt user add -config /etc/tektifin/config.yml -admin admin
  ```
- **`scan`** without `-offline` hands the scan to a running daemon over loopback (`POST /internal/rescan`, sending `X-Tektifin-Token` when `internal_token` is set) so connected `/socket` WebSocket clients refresh live; it falls back to a direct offline SQLite scan when no daemon answers. `-url` pins the daemon base URL (a failure there is fatal rather than silently scanning a local copy). `-path` (repeatable) and positional arguments target single files or folders; `-json` prints a machine-readable report; `-async` returns after the daemon queues the scan; `-force-meta` forces a metadata/artwork refresh and `-reprobe` forces container header re-probing.
- **`backup`** writes a gzipped SQLite snapshot: `-out <path>` saves it locally, and `-nas` (default `true`) uploads it to `MediaServerData/Backups/tektifin.db.gz` on the WebDAV share.
- **`apikey add`** prints a static API key for Seerr/Sonarr/Radarr-style integrations (the stored ID is a masked SHA-256 after creation).
- **`healthcheck`** exits `0` only when the probe URL answers HTTP 200 (redirects are not followed, body capped at 4 KiB) — this is what the Docker `HEALTHCHECK` and Compose `healthcheck` use.
- **`user totp-reset`** disables RFC 6238 TOTP 2FA for a locked-out user.

## First-run web onboarding

On a fresh install (empty user table) the web UI shows a one-minute setup card instead of the login form:

- `GET /api/setup/status` → `{"needs_setup": true|false}` — unauthenticated, `Cache-Control: no-store`, reveals nothing but the boolean.
- `POST /api/setup/admin` with `{"username": "...", "password": "...", "server_name": "..."}` creates the first admin (password 8–72 characters, username 1–64 printable characters without whitespace) and answers `201`. Once any user exists it permanently refuses further calls with `403 {"error": "setup already completed"}`. `admin_allowed_cidrs` is enforced on this endpoint too, and creation is mutex-serialized so two concurrent requests cannot both create admins.

Prefer the CLI? `tekt user add -admin <name>` (password via stdin) does the same thing offline.

## Media folder layout

Standard Jellyfin/Kodi naming inside each configured library `prefix`. Recognized sidecars: `poster.{jpg,jpeg,png}`, `backdrop.{jpg,jpeg,png}`, `fanart.{jpg,png}`, `logo.png`, `seasonXX-poster.jpg`, `<episode>-thumb.jpg`, `movie.nfo`, `tvshow.nfo`, episode `.nfo`, `.trickplay/` tile sheets, `Trailers/`, `Featurettes/`, and `theme.mp3`.

```text
<media_root>/
├── Movies/
│   └── Example Movie (2017)/
│       ├── Example Movie (2017) 2160p HDR10.mkv     # multi-version grouping → MediaSources
│       ├── Example Movie (2017) 1080p.mkv
│       ├── Example Movie (2017) 2160p HDR10.en.srt  # sidecar subtitle
│       ├── poster.jpg / backdrop.jpg / logo.png     # local artwork
│       ├── movie.nfo                                # optional local metadata
│       ├── theme.mp3                                # optional theme song
│       └── Trailers/official-trailer.mkv            # local trailers & featurettes
├── Shows/
│   └── Example Show/
│       ├── tvshow.nfo / poster.jpg / backdrop.jpg / season01-poster.jpg
│       ├── Specials/                                # mapped to Season 0
│       └── Season 01/
│           ├── Example Show S01E01.mkv
│           ├── Example Show S01E01.nfo              # optional episode metadata
│           ├── Example Show S01E01-thumb.jpg        # optional episode still
│           └── Example Show S01E01.eng.forced.srt
└── Anime/                                           # is_anime: true → AniList + AniSkip preferred
    └── Example Anime (2023)/
        └── Season 01/
            └── Example Anime - S01E01.mkv
```

The scanner groups multi-version files by title, parses `SxxExx` episode patterns, probes only container headers (~256 KiB via local `ReadAt` or HTTP Range), and never cascade-deletes library rows on transient storage errors or empty-root mount responses.
