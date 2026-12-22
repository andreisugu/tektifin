<div align="center">

# Tektifin

**Ultra-lightweight, zero-transcode Jellyfin 10.10-compatible direct-play media server in pure Go.**

[![CI](https://github.com/andreisugu/tektifin/actions/workflows/ci.yml/badge.svg)](https://github.com/andreisugu/tektifin/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/andreisugu/tektifin?sort=semver)](https://github.com/andreisugu/tektifin/releases)
[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![CGO](https://img.shields.io/badge/CGO-disabled-2ea44f)](Makefile)
[![Jellyfin API](https://img.shields.io/badge/Jellyfin_API-10.10-00A4DC)](docs/jellyfin-api-versus.md)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL_v3-blue.svg)](LICENSE)
[![Discord](https://img.shields.io/badge/Discord-Join_the_community-5865F2?logo=discord&logoColor=white)](https://discord.gg/hMpK3QpXKn)

Single ~12.8 MB static binary (`tekt`) · ~15 MiB steady RAM · Zero FFmpeg · Embedded Web Cinema UI & `/admin` console

</div>

---

## Why Tektifin?

Modern phones, laptops, TV boxes, and native Jellyfin apps (**Fladder**, **Findroid**, **Streamyfin**, **Infuse**, **Swiftfin**, **Kodi**) already decode H.264, HEVC, AV1, HDR10, and Dolby Vision directly on client hardware. Running a multi-hundred-megabyte .NET + FFmpeg stack on a 1 GB VPS, Raspberry Pi, or low-power home box just to serve Direct Play files is unnecessary overhead.

**Tektifin** speaks the **Jellyfin 10.10 REST + RFC 6455 WebSocket** protocol from a single pure-Go static binary (`CGO_ENABLED=0`) with **3 direct dependencies** (`modernc.org/sqlite`, `golang.org/x/crypto`, `gopkg.in/yaml.v3`):

| Metric | Measured (`tekt 1.6.2`) |
|---|---|
| Static binary size (`linux/amd64`, stripped) | **12.8 MB** (includes embedded Web UI + `/admin` + SQLite engine) |
| Steady RAM (1,167-item production catalog) | **~14–29 MiB RSS** (runs comfortably inside `MemoryMax=128M`) |
| Cold / warm startup to HTTP `200` | **< 1.0 s** (`~700–998 ms` on a 1 vCPU VM) |
| Catalog query latency (2,500-item stress benchmark) | **1–13 ms** (WAL read-only pool + indexed facet tables) |
| Idle CPU | **~0%** (no background transcoding, no image resizing workers) |

---

## Features

### Jellyfin 10.10 API & Client Parity
- **Core & Browse:** Authentication (`AuthenticateByName`, Quick Connect), Libraries/Views (`OrderedViews`, `MyMediaExcludes`), Resume, HideFromResume, NextUp (`/Shows/NextUp` & `/Shows/{id}/NextUp`), Latest, Upcoming calendar, Similar, Recommendations, Suggestions, Search Hints, Multi-value Filters (`,`, `|`, exclusions), Genres, Studios, Persons, Ancestors, ExternalIdInfos, Localization tables.
- **Realtime WebSocket (`/socket`):** Pure-stdlib RFC 6455 hub (`ForceKeepAlive`, `KeepAlive`, `SessionsStart`, `UserDataChanged`, `LibraryChanged`) so native clients stay in sync without polling loops or `501` reconnect spam.
- **Collections, Playlists & Extras:** Native BoxSets, user Playlists (create, rename, reorder, delete), multi-version Movies and Episodes (`MediaSources`), local Trailers/Extras/Featurettes (`/LocalTrailers`, `/SpecialFeatures`), Theme Songs (`/ThemeMedia`, `/Audio/{id}/stream`), and pre-generated `.trickplay` tile serving.
- **Automation & Ecosystem:** Static API keys (masked SHA-256 IDs after creation) and `Imdb` / `Tvdb` / `Tmdb` / `AniList` / `MyAnimeList` `ProviderIds` for **Seerr / Jellyseerr**, **Sonarr**, and **Radarr**, plus loopback/token-gated `POST /internal/rescan`.
- **API surface audit & roadmap:** See [docs/jellyfin-api-versus.md](docs/jellyfin-api-versus.md) for a data-driven comparison against the official Jellyfin 10.10.7 OpenAPI/controller surface (**233 implemented / 1 partial / 5 stub / 123 missing** of 362 operations), and [docs/jellyfin-api-roadmap.md](docs/jellyfin-api-roadmap.md) for the phased roadmap and authentic Tier 0/1/2 test strategy. The older [docs/jellyfin-parity.md](docs/jellyfin-parity.md) is retained as a historical checklist (**44 / 46** items for `tekt 1.6.2`, not a route-level audit).

### Embedded Web Cinema UI & `/admin` Console
- **Web App (`/`):** Zero-build SPA & installable **Mobile PWA** (`/web/manifest.json`) embedded in the binary — 1-minute first-run admin onboarding (`/api/setup/*`), command palette, instant search, library filters, cast & crew rails, collections, playlists, Quick Connect device approval, account preferences, and responsive desktop/mobile layouts.
- **Cinema Player:** Direct `<video>` playback with automatic fallback, browser-side **MKV -> fMP4 MSE** remuxer worker, optional self-hosted WASM **AC3/E-AC3** audio & **libass (`JASSUB`)** styled ASS/SSA subtitles, SRT/VTT/ASS timing & sizing controls, embedded/AniSkip **Skip Intro/Outro**, chapter markers, Up Next autoplay, and one-click **mpv / VLC / IINA / `.m3u`** external launchers.
- **Control Panel (`/admin`):** Live telemetry & active streams, `/admin/api/diagnostics` (DB/WAL size, `PRAGMA quick_check`, storage backend, live memory/goroutines), manual/forced rescans, user CRUD & password resets, per-user library permissions & parental rating caps, device session revocation, Quick Connect approval, watch-state JSON export/import, collections, API keys, settings, and compressed DB backups.

### Self-Hosting, Observability & Integrations
- **One-Command Docker & Cross-Platform Binaries:** Prebuilt multi-arch `ghcr.io/andreisugu/tektifin` (`linux/amd64`, `linux/arm64`) non-root distroless images with native `tekt healthcheck`, `deploy/compose.example.yml` + `deploy/.env.example`, full `TEKTIFIN_*` environment-variable parity, and static `linux`/`darwin`/`windows` release binaries.
- **SSO & 2FA:** Opt-in trusted-proxy Forward-Auth (`forward_auth_header` for Authentik/Authelia/Pocket ID) and pure-Go RFC 6238 **TOTP 2FA** (`/api/totp/*` + `tekt user totp-reset`).
- **Observability & Notifications:** Opt-in pure-stdlib Prometheus `GET /metrics` (gated to loopback / `admin_allowed_cidrs` / `X-Tektifin-Token`), HMAC-SHA256 outbound webhooks, and self-hosted **Apprise API** bridge (`apprise_url` / `apprise_tags`) alongside Discord webhooks.

### Dual Storage & Zero-Hairpin Streaming
1. **Local Filesystem (`media_dir`):** Direct zero-copy `sendfile` streaming with full HTTP Range, `If-Range`, and `HEAD` support via `http.ServeContent`.
2. **WebDAV + Signed Edge `302 Found`:** Probing over WebDAV with optional short-lived read-only **HMAC-SHA256** redirect URLs ([scripts/stream-auth.lua](scripts/stream-auth.lua) for `lighttpd`), automatic home-LAN redirect detection (`lan_cidrs`), and zero-buffer HTTP Range Proxy fallback for browser CORS clients.

### Pure-Go Container Probing & Keyless Metadata
- **Zero-FFprobe Probing:** Reads only container headers (~256 KiB via HTTP Range or local `ReadAt`) for **MKV/WebM** (EBML) and **MP4/M4V** (ISO BMFF) — extracting video/audio/subtitle streams, **HDR10 / HLG / Dolby Vision**, bit depth, frame rate, chapters, and Intro/Outro segments.
- **Subtitles:** External `.srt`, `.vtt`, `.ass`/`.ssa` sidecars (on-the-fly pure-Go SRT -> WebVTT conversion when `.vtt` is requested), plus keyless **OpenSubtitles v3** search & save-beside-media download.
- **Keyless Metadata + Local Sidecars:** AniList GraphQL (anime), TVMaze (shows), IMDb Suggestions (movies), optional TMDB v3 API key, Kodi/Jellyfin `.nfo` (`tvshow.nfo`, movie & episode `.nfo`) and local `poster`/`backdrop`/`logo`/`seasonXX-poster`/`-thumb` artwork with disk caching, strong `ETag`/`304`, and BlurHash placeholders.
- **Extras:** AniSkip intro/outro lookup, AniList episode scrobbling, and Discord new-media webhook notifications.

### Security & Data-Safety Defaults
- Per-user bcrypt accounts, isolated watch progress/favorites/playlists, library ACLs, and propagated Series -> Season/Episode parental rating caps across every item, stream, and recommendation route.
- Bounded per-IP login rate limiter (`429 Too Many Requests` + `Retry-After`), configurable `trusted_proxies` and `cors_allowed_origins`, constant-time internal webhook token verification, strict SSRF/redirect/path-traversal guards, and 90-day stale-session pruning.
- **Scanner prune protection:** Transient storage/WebDAV folder errors and empty-root mount responses never cascade-delete existing library rows or users' watch history.

---

## Explicit Non-Goals

To preserve the single-binary, ~15 MiB RAM, ~0% idle CPU contract, Tektifin intentionally does **not** implement:
1. **Server-side FFmpeg transcoding or HLS re-encoding** (Direct Play / client-side decoding only).
2. **Server-side on-the-fly image resizing in RAM** (pre-sized CDN/local artwork served straight from disk).
3. **Live TV / HDHomeRun / IPTV tuners or DVR recording.**
4. **Dynamic .NET server plugin runtime.**

---

## Architecture

```mermaid
flowchart LR
    Clients["Native Clients (Fladder, Findroid, Infuse, Swiftfin, Kodi)<br/>& Embedded Web UI / Admin"]
    Proxy["Nginx / Reverse Proxy (TLS, /socket WS, Range pass-through)"]
    Tekt["tekt (Pure-Go Static Binary)<br/>Jellyfin 10.10 REST + RFC 6455 WS<br/>Pure-Go MKV/MP4 Prober + Scanner"]
    DB[("SQLite WAL<br/>(1 writer + 4 RO readers)<br/>+ Disk Image Cache")]
    Local["Local Disk (media_dir)<br/>Zero-copy sendfile"]
    Edge["WebDAV Share + Optional<br/>HMAC-SHA256 Edge (302 Found)"]

    Clients <--> Proxy
    Proxy <--> Tekt
    Tekt <--> DB
    Tekt -. "Local mode" .-> Local
    Tekt -. "WebDAV / Proxy mode" .-> Edge
    Clients -. "302 Direct Signed Stream" .-> Edge
```

---

## Quick Start

### Option 1: Local Media Directory (Fastest — 60 seconds)

Requires **Go 1.26+** (or download a static binary from [Releases](https://github.com/andreisugu/tektifin/releases)).

```bash
git clone https://github.com/andreisugu/tektifin.git
cd tektifin
make build
```

Create a minimal `config.yml`:

```yaml
server_name: Tektifin
listen_addr: 0.0.0.0:8096
public_url: http://localhost:8096
data_dir: ./data
media_dir: /path/to/your/media
scan_interval_minutes: 30

libraries:
  - name: Movies
    collection_type: movies
    prefix: Movies
    is_anime: false
  - name: Shows
    collection_type: tvshows
    prefix: Shows
    is_anime: false
  - name: Anime
    collection_type: tvshows
    prefix: Anime
    is_anime: true
```

Create your admin account, scan once, and start the server:

```bash
printf '%s\n' 'changeme' | ./tekt user add -config config.yml -admin admin
./tekt scan  -config config.yml
./tekt serve -config config.yml
```

Open `http://localhost:8096` for the Web UI, `http://localhost:8096/admin` for the Control Panel, or point any Jellyfin 10.10 client at `http://localhost:8096`.

### Option 2: Docker Compose

Create a config directory and copy the example files:

```bash
mkdir -p config data
cp deploy/config.example.yml config/config.yml
cp deploy/compose.example.yml compose.yml
```

Edit `config/config.yml` to set `listen_addr: 0.0.0.0:8096`, `media_dir: /media`, and `data_dir: /data`, adjust the media bind mount in `compose.yml`, then run:

```bash
docker compose build
docker compose run --rm -i tektifin user add -config /config/config.yml -admin admin <<< 'changeme'
docker compose up -d
```

### Option 3: Production Linux (`systemd` + Nginx + Optional Signed Edge)

Ready-to-use deployment templates live under [`deploy/`](deploy/):
- [`deploy/config.example.yml`](deploy/config.example.yml) — server & library config (supports both `media_dir` and WebDAV)
- [`deploy/secrets.example.yml`](deploy/secrets.example.yml) — `0600`-protected credentials (WebDAV, optional TMDB key, Discord webhook, `internal_token`)
- [`deploy/tektifin.service`](deploy/tektifin.service) — hardened `systemd` unit (`GOMEMLIMIT=48MiB`, `GOGC=25`, `MemoryMax=128M`)
- [`deploy/tektifin-backup.service`](deploy/tektifin-backup.service) & [`deploy/tektifin-backup.timer`](deploy/tektifin-backup.timer) — daily compressed SQLite backup timer
- [`deploy/nginx-tektifin.conf`](deploy/nginx-tektifin.conf) — reverse proxy with `/socket` WebSocket upgrade, unbuffered Range streaming, and `/internal/rescan` blocked externally
- [`scripts/stream-auth.lua`](scripts/stream-auth.lua) — optional `lighttpd` mod_magnet HMAC-SHA256 read-only edge streamer

### Public Internet & Cloudflare Tunnel (`cloudflared`)

For direct public WWW, choose **one** TLS termination path:

- **Native TLS:** set `tls_cert_file` and `tls_key_file` (or `TEKTIFIN_TLS_CERT_FILE` / `TEKTIFIN_TLS_KEY_FILE`) for TLS 1.2+ without Nginx, Caddy, or `cloudflared`.
- **Caddy:** use [`deploy/Caddyfile.example`](deploy/Caddyfile.example) for automatic Let's Encrypt HTTPS and unbuffered proxying.
- **Nginx:** use [`deploy/nginx-public.example.conf`](deploy/nginx-public.example.conf) for TLS 1.2/1.3, HTTP/2, redirects, rate limits, and Range streaming.
- **Cloudflare Tunnel:** use [`deploy/cloudflared-config.example.yml`](deploy/cloudflared-config.example.yml) with a loopback `listen_addr: 127.0.0.1:8096` backend.

The five-point public hardening checklist is:

1. Set `hide_public_users: true`, an HTTPS `public_url`, and restrict `/admin` with `admin_allowed_cidrs` and/or a proxy-level block; always block `/internal/rescan`.
2. Set `trusted_proxies` to the actual proxy only, and configure `cors_allowed_origins` deliberately (empty retains native-client `*`; explicit origins also check `/socket` Origins).
3. Retain native security headers, HSTS, login/QuickConnect/password-reset rate limits, `max_concurrent_connections`, and bounded `MaxHeaderBytes`.
4. Use native TLS, Caddy, Nginx, or `cloudflared` for TLS termination; do not mix an HTTP upstream with a native-TLS listener.
5. Set `disable_quick_connect: true` when unused. Behind `cloudflared` without a public HTTPS media edge, use `default_stream_mode: proxy`; a `redirect`/`stream_base_url` edge must itself be publicly reachable over HTTPS.

See [`SECURITY.md`](SECURITY.md) for the full operator checklist and [`deploy/config.example.yml`](deploy/config.example.yml) for all keys.

---

## Configuration Reference

### `config.yml`

| Key | Default | Description |
|---|---|---|
| `server_name` | `Tektifin` | Display name advertised to Jellyfin clients |
| `listen_addr` | `127.0.0.1:8096` | HTTP listen address; keep loopback behind a proxy or tunnel |
| `public_url` | `http://127.0.0.1:8096` | Public base URL advertised in `/System/Info/Public`; use `https://media.example.com` for public deployment |
| `data_dir` | `/var/lib/tektifin` | Directory for `tektifin.db` (SQLite WAL) and `images/` cache |
| `media_dir` | `""` | **Local filesystem root.** When set, switches storage from WebDAV to zero-copy local FS |
| `secrets_path` | `/etc/tektifin/secrets.yml` | Path to `0600` YAML file for credentials & optional API keys |
| `stream_secret_path` | `/etc/tektifin/stream.secret` | Path to raw HMAC-SHA256 secret (>=16 chars) for edge `302` signing |
| `stream_base_url` | `""` | External base URL for HMAC-signed `302` media redirects; must be public HTTPS when used for redirects |
| `lan_stream_base_url` | `""` | Optional LAN base URL used when client IP matches `lan_cidrs` |
| `stream_ttl_seconds` | `21600` | Signed redirect URL lifetime in seconds (6 hours) |
| `default_stream_mode` | `auto` | `auto`, `redirect`, or `proxy`; `proxy` gives HTTP 206 Range streaming behind `cloudflared` when no public HTTPS media edge exists |
| `scan_interval_minutes` | `30` | Periodic incremental scan interval (`0` disables periodic scans) |
| `hide_public_users` | `false` | Return `[]` on `/Users/Public` so usernames aren't shown on login screens; set `true` for public WWW |
| `trusted_proxies` | `["127.0.0.1/32", "::1/128"]` | Proxy CIDRs allowed to supply `CF-Connecting-IP`, `X-Real-IP`, right-to-left untrusted `X-Forwarded-For`, and `X-Forwarded-Proto` |
| `lan_cidrs` | `["192.168.0.0/16"]` | Client subnets treated as home LAN for `lan_stream_base_url` |
| `cors_allowed_origins` | `[]` (`*`) | Optional browser CORS origin allowlist; empty keeps `*` for native clients and explicit origins also restrict `/socket` WebSocket `Origin` against CSWSH |
| `admin_allowed_cidrs` | `[]` | Optional CIDRs/IPs allowed to access `/admin` and `/admin/api/*`; empty keeps `/admin` open to authenticated admins from any IP |
| `disable_quick_connect` | `false` | Set `true` to disable `/QuickConnect/*` entirely on public servers when TV sign-in codes are unused |
| `tls_cert_file` / `tls_key_file` | `""` | Optional native TLS 1.2+ certificate and private key; env overrides `TEKTIFIN_TLS_CERT_FILE` / `TEKTIFIN_TLS_KEY_FILE` |
| `hsts_max_age_seconds` | `31536000` | Emits `Strict-Transport-Security: max-age=31536000` on HTTPS or trusted-proxy `X-Forwarded-Proto: https`; `0` disables |
| `max_concurrent_connections` | `512` | Bounded stdlib connection cap for low-RAM hosts; `-1` disables |
| `libraries` | Movies/Shows/Anime | List of `{name, collection_type: movies\|tvshows, prefix, is_anime}` |

### `secrets.yml` & Environment Overrides

Secrets stay out of `config.yml` in a `0600` file (see [`deploy/secrets.example.yml`](deploy/secrets.example.yml)) or via environment variables:

| `secrets.yml` key | Environment variable | Purpose |
|---|---|---|
| `webdav_url` | `TEKTIFIN_WEBDAV_URL` | WebDAV media root URL (ignored when `media_dir` is set) |
| `webdav_user` | `TEKTIFIN_WEBDAV_USER` | WebDAV Basic Auth username |
| `webdav_pass` | `TEKTIFIN_WEBDAV_PASS` | WebDAV Basic Auth password |
| `tmdb_api_key` | `TEKTIFIN_TMDB_API_KEY` | Optional TMDB v3 API key (enriches backdrops, cast, metadata) |
| `discord_webhook` | — | Optional Discord webhook URL for newly added media notifications |
| `internal_token` | — | Optional shared secret (`X-Tektifin-Token`) for `POST /internal/rescan` |
| *(file: `stream_secret_path`)* | `TEKTIFIN_STREAM_SECRET` | HMAC-SHA256 secret matching `scripts/stream-auth.lua` |
| *(config: `media_dir`)* | `TEKTIFIN_MEDIA_DIR` | Override local filesystem media root via env |

---

## CLI Reference

```bash
tekt serve  [-config /etc/tektifin/config.yml]
tekt scan   [-config /etc/tektifin/config.yml] [-path <file|dir>]... [-json] [-async] [-offline] [-force-meta] [-reprobe] [-url <base>] [path...]
tekt user add    [-config ...] [-admin] [-stream auto|redirect|proxy] <username>
tekt user passwd [-config ...] <username>
tekt user list   [-config ...]
tekt user delete [-config ...] <username>
tekt apikey add  [-config ...] [-user <admin>] <label>
tekt backup      [-config ...] [-nas=true|false] [-out /path/tektifin.db.gz]
tekt version
```

### Targeted Scanning & Media Manager Integration

`tekt scan` automatically routes to a running `tekt serve` daemon over loopback (`POST /internal/rescan`) so connected WebSocket clients refresh immediately, and falls back to offline SQLite scanning if the daemon isn't running:

```bash
# Scan a single newly imported episode (sub-second, zero traversal of other shows/seasons)
tekt scan -config /etc/tektifin/config.yml -path "Shows/Example Show/Season 01/Example Show S01E02.mkv" -json

# Scan a movie folder (or absolute path under media_dir)
tekt scan -config /etc/tektifin/config.yml "Movies/Blade Runner 2049 (2017)"

# Or call the local webhook directly from Sonarr / Radarr / custom scripts
curl -sS -X POST "http://127.0.0.1:8096/internal/rescan" \
  -H "Content-Type: application/json" \
  -d '{"paths":["Movies/Blade Runner 2049 (2017)"],"wait":true}'
```

Jellyfin's `POST /Library/Media/Updated` webhook also resolves `Updates[].Path` into targeted scans automatically (falling back to a full incremental scan if a container-mapped path doesn't match a configured library prefix).

> **Note:** `tekt user add` and `tekt user passwd` read the password from `stdin` so secrets never appear in shell history or process listings:
> ```bash
> printf '%s\n' 'your-password' | sudo -u tektifin tekt user add -admin admin
> ```

---

## Media Folder Layout

Tektifin follows standard Jellyfin / Kodi naming conventions inside each configured library `prefix`:

```text
<media_root>/
├── Movies/
│   └── Blade Runner 2049 (2017)/
│       ├── Blade Runner 2049 (2017) 2160p HDR10.mkv     # Multi-version grouping
│       ├── Blade Runner 2049 (2017) 1080p.mkv           # Selectable in MediaSources
│       ├── Blade Runner 2049 (2017) 2160p HDR10.en.srt  # Sidecar subtitle
│       ├── Blade Runner 2049 (2017) 2160p HDR10.trickplay/
│       │   └── 320 - 10x10/0.jpg                        # Pre-generated trickplay tiles
│       ├── movie.nfo                                    # Optional local NFO
│       ├── poster.jpg / backdrop.jpg / logo.png         # Optional local art
│       ├── theme.mp3                                    # Optional theme song
│       ├── Trailers/official-trailer.mkv                # Local trailers
│       └── Featurettes/making-of.mkv                    # Local special features
├── Shows/
│   └── Example Show/
│       ├── tvshow.nfo / poster.jpg / backdrop.jpg / season01-poster.jpg
│       ├── Specials/                                    # Mapped to Season 0
│       └── Season 01/
│           ├── Example Show S01E01.mkv
│           ├── Example Show S01E01.nfo                  # Optional episode NFO
│           ├── Example Show S01E01-thumb.jpg            # Optional episode still
│           └── Example Show S01E01.eng.forced.srt
└── Anime/
    └── Frieren (2023)/                                  # is_anime: true prefers AniList + AniSkip
        └── Season 01/
            └── Frieren - S01E01.mkv
```

---

## Client Compatibility

| Client | Platform | Notes |
|---|---|---|
| **Built-in Web UI** | Desktop & Mobile browsers | Direct `<video>`, MKV MSE remuxer, WASM AC3/libass, `/admin` |
| **Fladder** | Windows, macOS, Linux, iOS, Android | Direct Play, Quick Connect, Filters, `/socket`, Trickplay |
| **Findroid** | Android | Direct Play, NextUp, Downloads, Skip Intro, Trickplay |
| **Streamyfin** | iOS, Android | Direct Play, MediaSegments, Subtitles, Trickplay |
| **Infuse** | iOS, iPadOS, tvOS, macOS | Direct Play, `UserData` sync, HDR/Dolby Vision tags |
| **Swiftfin** | iOS, tvOS | Direct Play, Quick Connect, Genres/Persons/Studios |
| **Kodi (`jellyfin-kodi`)** | Multi-platform | Direct Play, `/socket` sync, multi-value filters |
| **Seerr / Sonarr / Radarr** | Server integrations | Static API keys, `ProviderIds`, `/internal/rescan` webhook |

---

## Development & Testing

```bash
make fmt            # Format Go code (gofmt -s)
make vet            # Run go vet ./...
make test           # Run full unit + integration + E2E test suite
CGO_ENABLED=1 go test -race -short ./...   # Race detector across all packages
make check-privacy  # Verify zero private IPs/hostnames/keys in tracked files
make build          # Build static CGO_ENABLED=0 ./tekt binary
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for architecture guidelines and PR expectations, [SECURITY.md](SECURITY.md) for reporting vulnerabilities, and [CHANGELOG.md](CHANGELOG.md) for release history.

## Community

Setup questions, bug reports, and feature requests are welcome on Discord:
**[discord.gg/hMpK3QpXKn](https://discord.gg/hMpK3QpXKn)**

## License

Tektifin is released under the [GNU Affero General Public License v3.0 (AGPL-3.0)](LICENSE).
