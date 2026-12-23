<div align="center">

  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/logo-light.svg">
    <img alt="Tektifin logo" src="docs/assets/logo-light.svg" width="92">
  </picture>

  <h1>Tektifin</h1>

  <p>
    <strong>Ultra-lightweight, zero-transcode Jellyfin 10.10-compatible direct-play media server in pure Go.</strong><br>
    Single ~15 MB static binary · ~15–20 MiB RAM · Zero FFmpeg · Embedded Web Cinema UI &amp; <code>/admin</code> console
  </p>

  <p>
    <a href="https://github.com/andreisugu/tektifin/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/andreisugu/tektifin/ci.yml?branch=main&style=flat-square&label=CI" alt="CI"></a>
    <a href="https://github.com/andreisugu/tektifin/releases/latest"><img src="https://img.shields.io/github/v/release/andreisugu/tektifin?style=flat-square&label=Release" alt="Release"></a>
    <img src="https://img.shields.io/badge/RAM-~15%20MiB-2ea44f?style=flat-square" alt="~15 MiB RAM">
    <img src="https://img.shields.io/badge/Go-1.26%2B-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.26+">
    <a href="LICENSE"><img src="https://img.shields.io/github/license/andreisugu/tektifin?style=flat-square" alt="License: AGPL-3.0"></a>
    <a href="https://discord.gg/hMpK3QpXKn"><img src="https://img.shields.io/badge/Discord-Join-5865F2?style=flat-square&logo=discord&logoColor=white" alt="Discord"></a>
  </p>

  <p>
    <a href="#why-tektifin">Why</a> ·
    <a href="#screenshots">Screenshots</a> ·
    <a href="#quick-start">Quick Start</a> ·
    <a href="docs/CONFIGURATION.md">Configuration</a> ·
    <a href="docs/DEPLOYMENT.md">Deployment</a>
  </p>

  <img alt="Tektifin web UI home view — featured hero and recently added movie rail" src="docs/assets/hero-dark.png" width="880">

</div>

---

## Why Tektifin?

Modern phones, laptops, TV boxes, and native Jellyfin apps (**Fladder**, **Findroid**, **Streamyfin**, **Infuse**, **Swiftfin**, **Kodi**) already decode H.264, HEVC, AV1, HDR10, and Dolby Vision on client hardware. Running a multi-hundred-megabyte .NET + FFmpeg stack on a 1 GB VPS, Raspberry Pi, or low-power home box just to serve Direct Play files is unnecessary overhead.

**Tektifin** speaks the **Jellyfin 10.10 REST + RFC 6455 WebSocket** protocol from a single pure-Go static binary (`CGO_ENABLED=0`, three direct dependencies) with an embedded zero-build web cinema UI and `/admin` control panel:

| Metric | Measured (v1.10.0) |
|---|---|
| Static binary (`linux/amd64`, stripped) | **15.2 MB** (15,184,034 bytes; includes embedded Web UI + `/admin` + SQLite engine) |
| Steady RAM | **~15–20 MiB RSS** (runs comfortably inside `MemoryMax=128M`) |
| Cold start to HTTP `200` | **< 1.0 s** |
| Idle CPU | **~0%** (no background transcoding, no image-resizing workers) |
| Jellyfin 10.10.7 API parity | **233 / 362** operations ([route-level audit](docs/jellyfin-api-versus.md)) |

| | Typical Jellyfin stack | Tektifin |
| --- | --- | --- |
| **Memory** | 1–2 GB+ (.NET runtime + FFmpeg + database) | **~15–20 MiB RSS** |
| **Startup** | 10–60 s | **< 1.0 s** |
| **Transcoding** | Server-side FFmpeg pipelines | **None** — clients decode (Direct Play) |
| **Runtime** | .NET + FFmpeg + separate database | **One static Go binary**, three modules |

> [!NOTE]
> Tektifin is **Direct Play only** — it never transcodes. The server probes container headers, serves bytes (zero-copy `sendfile` on local disk), and speaks the Jellyfin API; every decode happens on the client.

Tektifin is one part of a frugal pure-Go suite: pair it with [Stainich](https://github.com/andreisugu/stainich) for photos and [Flintarr](https://github.com/andreisugu/flintarr) for download automation, and the whole media stack still fits in under ~60 MiB of RAM.

## Screenshots

| Home & library (embedded Web Cinema UI) | `/admin` Control Panel |
| :---: | :---: |
| ![Tektifin home view](docs/assets/hero-dark.png) | ![Tektifin admin console](docs/assets/admin-dark.png) |

> [!TIP]
> Both screenshots were captured from a real Tektifin v1.10.0 instance running a synthetic demo library of public-domain and Creative-Commons titles with locally generated artwork — zero copyrighted or personal data.

## Quick Start

### Option 1: Docker Compose (~60 seconds)

```bash
mkdir -p config data
cp deploy/config.example.yml config/config.yml
cp deploy/compose.example.yml compose.yml
cp deploy/.env.example .env          # set TEKTIFIN_MEDIA_DIR, TEKTIFIN_PORT, UID/GID
# edit config/config.yml: listen_addr 0.0.0.0:8096, data_dir /data, media_dir /media
docker compose up -d
docker compose logs -f tektifin
curl -fsS http://localhost:8096/health    # → Healthy
```

The template pulls `ghcr.io/andreisugu/tektifin:latest` (multi-arch, non-root distroless, native `tekt healthcheck`, `mem_limit: 128m`) and mounts your media read-only at `/media`. Open **http://localhost:8096** — the one-minute web onboarding creates your admin account, then point any Jellyfin 10.10 client at the server.

### Option 2: Prebuilt static binary (Linux / macOS / Windows)

Download the archive for your platform from [Releases](https://github.com/andreisugu/tektifin/releases/latest) — `linux_amd64`, `linux_arm64`, `darwin_amd64`, `darwin_arm64` `.tar.gz` builds, Windows `.zip` builds, plus `SHA256SUMS.txt`:

```bash
VERSION=v1.10.0
curl -fLO "https://github.com/andreisugu/tektifin/releases/download/${VERSION}/tekt_${VERSION}_linux_amd64.tar.gz"
curl -fLO "https://github.com/andreisugu/tektifin/releases/download/${VERSION}/SHA256SUMS.txt"
sha256sum --ignore-missing -c SHA256SUMS.txt
tar -xzf "tekt_${VERSION}_linux_amd64.tar.gz"
sudo install -m 0755 tekt /usr/local/bin/tekt
```

Create a minimal `config.yml`:

```yaml
server_name: Tektifin
listen_addr: 127.0.0.1:8096
public_url: http://localhost:8096
data_dir: ./data
media_dir: /path/to/your/media
libraries:
  - { name: Movies, collection_type: movies, prefix: Movies, is_anime: false }
  - { name: Shows, collection_type: tvshows, prefix: Shows, is_anime: false }
```

```bash
tekt serve -config config.yml
# open http://localhost:8096 — the web onboarding creates your admin
# or create one offline: printf '%s\n' 'your-password' | tekt user add -config config.yml -admin admin
```

> [!WARNING]
> The default `listen_addr` is loopback (`127.0.0.1:8096`). For LAN or public access, front Tektifin with a TLS reverse proxy or tunnel and follow the hardening checklist in [SECURITY.md](SECURITY.md) and [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md).

> [!TIP]
> Building from source? See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md#build-from-source) (Go 1.26+, `make build`) and [CONTRIBUTING.md](CONTRIBUTING.md). Every configuration key, env var, CLI flag, and the media folder layout live in [docs/CONFIGURATION.md](docs/CONFIGURATION.md).

### First-run onboarding

On a fresh install the web UI shows a setup card instead of the login form: `GET /api/setup/status` reports `{"needs_setup": true}`, and `POST /api/setup/admin` (`{"username", "password", "server_name"}`) creates the first admin — then permanently closes itself with `403`. Prefer the CLI? `tekt user add -admin <name>` (password via stdin) does the same offline. Full details: [docs/CONFIGURATION.md](docs/CONFIGURATION.md#first-run-web-onboarding).

### Targeted rescans & automation

```bash
# rescan one newly imported episode (sub-second, no traversal of other libraries)
tekt scan -config config.yml -path "Shows/Example Show/Season 01/Example Show S01E02.mkv" -json

# or ping the loopback webhook from Sonarr / Radarr / custom scripts
curl -sS -X POST "http://127.0.0.1:8096/internal/rescan" \
  -H "Content-Type: application/json" \
  -d '{"paths":["Movies/Example Movie (2017)"],"wait":true}'
```

## Features

### Jellyfin 10.10 API & client parity

- **Core & browse:** authentication (including Quick Connect), libraries/views, resume, NextUp, latest, upcoming, similar, recommendations, search hints, multi-value filters, genres, studios, persons, ancestors, and localization tables.
- **Realtime `/socket` WebSocket hub** — pure-stdlib RFC 6455 (`ForceKeepAlive`, `SessionsStart`, `UserDataChanged`, `LibraryChanged`) so native clients stay in sync without polling.
- **Collections, playlists & extras** — BoxSets, user playlists, multi-version movies/episodes (`MediaSources`), local trailers/featurettes, theme songs, and pre-generated `.trickplay` tiles.
- **Automation & ecosystem** — static API keys (masked SHA-256 IDs) and `Imdb`/`Tvdb`/`Tmdb`/`AniList`/`MyAnimeList` `ProviderIds` for Seerr, Sonarr, and Radarr, plus the loopback/token-gated `POST /internal/rescan` webhook.
- **SyncPlay & remote control** — watch-party rooms (`/SyncPlay/*`) with playback sync over `/socket`, plus session remote-control commands (`/Sessions/{id}/Command*`) with bounded queues.

### Embedded Web Cinema UI & `/admin` console

- **Web app (`/`)** — zero-build installable mobile PWA embedded in the binary: one-minute first-run onboarding, command palette, instant search, library filters, cast & crew rails, collections, playlists, Quick Connect device approval, and account preferences.
- **Cinema player** — direct `<video>` playback with automatic fallback, browser-side MKV → fMP4 MSE remuxer, optional self-hosted WASM AC3/E-AC3 audio and JASSUB (`libass`) styled ASS/SSA subtitles, skip intro/outro, chapter markers, Up Next autoplay, and one-click mpv/VLC/IINA/`.m3u` external launchers.
- **Control panel (`/admin`)** — live telemetry and active streams, `/admin/api/diagnostics` (DB/WAL size, `PRAGMA quick_check`, storage backend, memory/goroutines, uptime), manual and forced rescans, user CRUD with per-library permissions and parental-rating caps, device session revocation, watch-state JSON export/import, API keys, settings, and compressed DB backups.

### Storage, probing & metadata

- **Dual storage, zero-hairpin streaming** — local `media_dir` with zero-copy `sendfile` (full HTTP Range, `If-Range`, `HEAD`), or WebDAV with short-lived HMAC-SHA256-signed `302` edge redirects ([`scripts/stream-auth.lua`](scripts/stream-auth.lua)), automatic home-LAN redirect detection (`lan_cidrs`), and a zero-buffer Range proxy fallback for browser clients.
- **Pure-Go container probing** — reads only MKV/WebM (EBML) and MP4/M4V (ISO BMFF) headers (~256 KiB) for video/audio/subtitle streams, HDR10/HLG/Dolby Vision, bit depth, frame rate, and chapters. Zero FFprobe, zero FFmpeg.
- **Keyless metadata + local sidecars** — AniList (anime), TVMaze (shows), IMDb suggestions (movies), optional TMDB v3 key, Kodi/Jellyfin `.nfo` files, and local `poster`/`backdrop`/`logo`/`seasonXX-poster`/`-thumb` artwork with disk caching, strong `ETag`/`304`, and BlurHash placeholders.
- **Subtitles** — external `.srt`/`.vtt`/`.ass`/`.ssa` sidecars with on-the-fly pure-Go SRT → WebVTT conversion, plus keyless OpenSubtitles v3 search and save-beside-media downloads.

### Self-hosting, observability & security

- **One-command distribution** — multi-arch `ghcr.io/andreisugu/tektifin` distroless images with native `tekt healthcheck`, `deploy/compose.example.yml` + `deploy/.env.example`, full `TEKTIFIN_*` environment-variable parity, and static Linux/macOS/Windows release binaries.
- **SSO & 2FA** — opt-in trusted-proxy forward-auth (`forward_auth_header`) for Authentik/Authelia/Pocket ID, and pure-Go RFC 6238 TOTP 2FA (`/api/totp/*`, `tekt user totp-reset`).
- **Observability & notifications** — opt-in pure-stdlib Prometheus `GET /metrics`, HMAC-SHA256-signed outbound webhooks, a self-hosted Apprise API bridge, and Discord new-media embeds.
- **Security & data-safety defaults** — per-user bcrypt accounts, isolated watch progress/favorites/playlists, library ACLs and parental-rating caps on every route, bounded per-IP login rate limiting, configurable `trusted_proxies` and `cors_allowed_origins`, constant-time token verification, strict SSRF/redirect/path-traversal guards, 90-day stale-session pruning, and scanner prune protection that never cascade-deletes on transient storage errors.

## Client Compatibility

| Client | Platform | Notes |
| --- | --- | --- |
| **Built-in Web UI** | Desktop & mobile browsers | Direct `<video>`, MKV MSE remux, WASM AC3/libass, `/admin` |
| **Fladder** | Windows, macOS, Linux, iOS, Android | Direct Play, Quick Connect, filters, `/socket`, trickplay |
| **Findroid** | Android | Direct Play, NextUp, downloads, skip intro, trickplay |
| **Streamyfin** | iOS, Android | Direct Play, media segments, subtitles, trickplay |
| **Infuse** | iOS, iPadOS, tvOS, macOS | Direct Play, `UserData` sync, HDR/Dolby Vision tags |
| **Swiftfin** | iOS, tvOS | Direct Play, Quick Connect, genres/persons/studios |
| **Kodi (`jellyfin-kodi`)** | Multi-platform | Direct Play, `/socket` sync, multi-value filters |
| **Seerr / Sonarr / Radarr** | Server integrations | Static API keys, `ProviderIds`, `/internal/rescan` webhook |

## Explicit Non-Goals

To preserve the single-binary, ~15 MiB RAM, ~0% idle CPU contract, Tektifin intentionally does **not** implement:

1. **Server-side FFmpeg transcoding or HLS re-encoding** (Direct Play / client-side decoding only).
2. **Server-side on-the-fly image resizing in RAM** (pre-sized local/CDN artwork served straight from disk).
3. **Live TV / HDHomeRun / IPTV tuners or DVR recording.**
4. **A dynamic .NET server plugin runtime.**

Every feature must fit inside `MemoryMax=128M` (`GOMEMLIMIT=48MiB`) and leave ~0% idle CPU — see [CONTRIBUTING.md](CONTRIBUTING.md) for the full design constraints.

## Architecture

```mermaid
flowchart LR
    Clients["Native Clients (Fladder, Findroid, Infuse, Swiftfin, Kodi)<br/>& Embedded Web UI / Admin"]
    Proxy["Nginx / Caddy / Tunnel (TLS, /socket WS, Range pass-through)"]
    Tekt["tekt (pure-Go static binary)<br/>Jellyfin 10.10 REST + RFC 6455 WS<br/>pure-Go MKV/MP4 prober + scanner"]
    DB[("SQLite WAL<br/>(1 writer + read-only pool)<br/>+ disk image cache")]
    Local["Local disk (media_dir)<br/>zero-copy sendfile"]
    Edge["WebDAV share + optional<br/>HMAC-SHA256 signed edge (302)"]

    Clients <--> Proxy
    Proxy <--> Tekt
    Tekt <--> DB
    Tekt -. "local mode" .-> Local
    Tekt -. "WebDAV / proxy mode" .-> Edge
    Clients -. "302 direct signed stream" .-> Edge
```

All state lives in one SQLite WAL database inside `data_dir` (plus a disk artwork cache); media bytes stream straight from local disk via `sendfile` or from the WebDAV edge via signed redirects, so the Go process never buffers video in RAM. Proxies only terminate TLS, upgrade `/socket`, and pass Range headers through.

## Documentation

| Doc | Contents |
| --- | --- |
| [docs/CONFIGURATION.md](docs/CONFIGURATION.md) | Full `config.yml` + `secrets.yml` reference, all `TEKTIFIN_*` environment variables, CLI reference, first-run onboarding, media folder layout |
| [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) | Source builds, Docker Compose, systemd + backup timer, Nginx/Caddy/Cloudflare Tunnel hardening, forward-auth SSO, TOTP, `/metrics`, webhooks & Apprise, signed edge streaming |
| [docs/jellyfin-api-versus.md](docs/jellyfin-api-versus.md) | Data-driven route-level audit vs. official Jellyfin 10.10.7 (**233 implemented / 1 partial / 5 stub / 123 missing** of 362 operations) |
| [docs/jellyfin-api-roadmap.md](docs/jellyfin-api-roadmap.md) · [docs/jellyfin-parity.md](docs/jellyfin-parity.md) | Phased roadmap & test strategy · historical parity checklist |
| [`deploy/`](deploy/) · [`scripts/stream-auth.lua`](scripts/stream-auth.lua) | Ready-to-copy Compose/systemd/Nginx/Caddy/cloudflared templates · lighttpd edge signature validator |
| [CHANGELOG.md](CHANGELOG.md) · [CONTRIBUTING.md](CONTRIBUTING.md) · [SECURITY.md](SECURITY.md) | Release history · contributor rules · vulnerability reporting & operator hardening checklist |

## OS Support

| Platform | Architectures | Package |
| --- | --- | --- |
| Linux | `amd64`, `arm64` | `.tar.gz` |
| macOS | `amd64`, `arm64` | `.tar.gz` |
| Windows | `amd64`, `arm64` | `.zip` |
| Docker | `linux/amd64`, `linux/arm64` | `ghcr.io/andreisugu/tektifin` |

## Part of the Ultra-Lightweight Pure-Go Suite

Built for low-RAM VPSes, Raspberry Pis, routers, and NAS boxes — run the entire media, automation, and photo stack in under ~60 MiB of RAM total:

| Project | Replaces | Typical RAM | Backend |
| :--- | :--- | :--- | :--- |
| **[Tektifin](https://github.com/andreisugu/tektifin)** | Jellyfin (Direct Play) | ~15 MiB | Local FS / WebDAV + SQLite |
| **[Stainich](https://github.com/andreisugu/stainich)** | Immich (Photos &amp; Videos) | ~15–35 MiB | Local FS / WebDAV + SQLite |
| **[Flintarr](https://github.com/andreisugu/flintarr)** | Sonarr + Prowlarr + Seerr | ~12 MiB | FlexGet + Transmission + WebDAV |

## Community & License

Setup questions, bug reports, and feature requests are welcome in [GitHub Discussions](https://github.com/andreisugu/tektifin/discussions) and on Discord: **[discord.gg/hMpK3QpXKn](https://discord.gg/hMpK3QpXKn)**.

Report suspected vulnerabilities privately via [GitHub Security Advisories](https://github.com/andreisugu/tektifin/security/advisories) — see [SECURITY.md](SECURITY.md) for what to include.

Tektifin is released under the [GNU Affero General Public License v3.0 (AGPL-3.0)](LICENSE). Modifying Tektifin and exposing it as a network service obliges you, under section 13, to offer users access to your modified source.
