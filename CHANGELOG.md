# Changelog

All notable changes to Tektifin are documented in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [1.10.0] - 2026-12-22

### Added
- **Self-Hoster Distribution (GHCR Multi-Arch, Distroless Healthcheck & Windows Builds):**
  - Added `tekt healthcheck` (`-url`, `-timeout`, `TEKTIFIN_HEALTHCHECK_URL`) for native distroless container `HEALTHCHECK` without `curl`/`wget`.
  - Updated `Dockerfile` with OCI metadata labels, multi-arch `TARGETOS`/`TARGETARCH` support, and native `HEALTHCHECK`.
  - Updated `.github/workflows/release.yml` and `ci.yml` to publish `windows/amd64` + `windows/arm64` `.zip` archives and multi-arch `ghcr.io/andreisugu/tektifin` (`linux/amd64`, `linux/arm64`) images on every release tag.
  - Upgraded `deploy/compose.example.yml` and added `deploy/.env.example` for one-command `docker compose up -d` with non-root UID/GID mapping and native healthchecks.
- **1-Minute First-Run Web Onboarding & Full `TEKTIFIN_*` Env-Var Parity:**
  - Added `ApplyEnvOverrides` covering all core `TEKTIFIN_*` configuration strings, booleans, integers, and comma-separated CIDR/origin lists.
  - Added `GET /api/setup/status`, atomic mutex-guarded `POST /api/setup/admin` (permanently disabled once any user exists), and zero-overhead `internal/web/static/setup.js` onboarding card.
- **Trusted-Proxy Forward-Auth & Pure-Go RFC 6238 TOTP 2FA:**
  - Added opt-in `forward_auth_header` (`GET/POST /api/auth/forward`) strictly restricted to peers in `trusted_proxies` for Authentik/Authelia/Pocket ID integration.
  - Added pure-stdlib RFC 6238 TOTP 2FA (`internal/auth`, SQLite `EnsureTOTPSchema`, `/api/totp/{status,setup,verify,disable}`, replay-protected login verification, and `tekt user totp-reset <username>` CLI recovery).
- **Pure-Stdlib Prometheus `/metrics` & Outbound HMAC Webhooks / Apprise Bridge:**
  - Added opt-in `metrics_enabled` (`GET /metrics`, gated to loopback / `admin_allowed_cidrs` / `X-Tektifin-Token`) emitting Prometheus 0.0.4 text exposition with zero external dependencies and zero background goroutines.
  - Added `internal/notify` supporting HMAC-SHA256-signed webhooks (`X-Tektifin-Signature-256`) and self-hosted Apprise API bridges (`apprise_url` / `apprise_tags`).
- **Mobile PWA Polish & Admin Diagnostics API:**
  - Added `/web/manifest.json`, vector `/web/icon.svg`, mobile web-app meta tags, and dynamic runtime `?v=<version>` asset cache-busting.
  - Added `GET /admin/api/diagnostics` reporting SQLite DB/WAL size, `PRAGMA quick_check`, storage backend, live memory/goroutines, `GOMEMLIMIT`/`GOGC`, uptime, and version with zero external network calls.

## [1.9.0] - 2026-12-21

### Added
- **Complete Jellyfin 10.10.7 Frugal Roadmap Parity (`233 / 362` implemented — Phases 1–4 100% Complete, 0 scheduled open operations):** Verified across **17 scenarios / 521 live differential steps** against unmodified official `jellyfin/jellyfin:10.10.7` (`0` unexpected differences, `0` fixture drift, zero new Go dependencies, ~11 MiB steady RSS).
- **Phase 2 — Library, Admin & Media Completeness (`54` ops):**
  - `P2-1` Library structure mutations (`POST/DELETE /Library/VirtualFolders`, `LibraryOptions`, `Name`, `Paths` add/remove/update) with atomic YAML persistence and path safety.
  - `P2-2` Item deletes (`DELETE /Items`, `DELETE /Items/{id}`), Movies/Series Added/Updated scan webhooks, `AvailableOptions`, `PhysicalPaths`, `CriticReviews`, `Years`, and `Trailers`.
  - `P2-3` `MetadataEditor`, `ContentType`, SSRF-hardened `RemoteImages` (IPv4-mapped IPv6, CGNAT, DNS-rebinding dial guard, redirect validation, 4 MiB cap), and BoxSet/Person/Trailer remote search.
  - `P2-4` `MergeVersions`, `AdditionalParts`, `AlternateSources`, `ThemeMedia`/`ThemeVideos`, sidecar subtitle upload/delete/provider + pure-Go tick trimming (zero FFmpeg), `Branding/Css` & `Splashscreen`, and Genre/Person/Studio entity images.
  - `P2-5` Path-safe `/System/Logs*`, bounded 256-entry in-memory `ActivityLog`, disk-capped `/ClientLog/Document` (512 KiB / 16 files), and zero-allocation `/Playback/BitrateTest`.
- **Phase 3 — Remote Control & Long-Tail Compatibility (`13` ops):**
  - `P3-1` Session remote-control commands (`/Sessions/{id}/Command*`, `Message`, `Playing*`, `System/{command}`, `User/{userId}` add/remove, `Viewing`) with bounded 30s-TTL queues and live `/socket` pushes (zero background goroutines).
  - `P3-2/3/4` Path-safe `/FallbackFont/Fonts*` (`fallback_font_dir`), static zero-network `/Tmdb/ClientConfiguration`, and sidecar `/Videos/{videoId}/{mediaSourceId}/Attachments/{index}`.
- **Phase 4 — SyncPlay Watch-Parties (`21` ops):**
  - Full `/SyncPlay/*` group lifecycle, playback sync (`Ready`, `Buffering`, `Ping`, `Pause`, `Unpause`, `Stop`, `Seek`), and playlist queue management (`SetNewQueue`, `Queue`, `NextItem`, `PreviousItem`, `SetPlaylistItem`, `MovePlaylistItem`, `RemoveFromPlaylist`, `SetRepeatMode`, `SetShuffleMode`, `SetIgnoreWait`) over existing `/socket` WebSockets with bounded in-memory rooms (32 rooms / 32 users / 256 queue items) and lazy 30m eviction (zero background goroutines, ~0% idle CPU).

## [1.8.0] - 2026-12-21

### Added
- **Phase 1 Jellyfin 10.10.7 Core Client Parity (100% Complete):** Full Tier 0 OpenAPI inventory, Tier 1 golden wire fixtures (captured from official Jellyfin 10.10.7), and opt-in Tier 2 Podman differential harness across user policies/passwords (`P1-1`), playlist sharing & collections (`P1-2`), playstate/ratings/intros (`P1-3`), sessions/devices/tasks/telemetry (`P1-4`), indexed images & `UserImage` CRUD (`P1-5`), filters/grouping/API keys (`P1-6`), and browse/playback/DTO/ACL/tri-state filter parity (`P1-7`).
- **Public Internet & Cloudflare Tunnel (`cloudflared`) Hardening:** Added `CF-Connecting-IP` + right-to-left untrusted `X-Forwarded-For` real-IP resolution, `admin_allowed_cidrs` IP allowlisting for `/admin` & `/admin/api/*`, `/internal/rescan` full forwarding-header rejection, bounded per-IP rate limiting on QuickConnect & password-reset endpoints (`disable_quick_connect` option), `/socket` CSWSH `Origin` validation, `Cache-Control: no-store` on authenticated APIs, `/health` endpoint, zero-allocation security headers/CSP/HSTS middleware, stdlib semaphore `max_concurrent_connections` listener cap, and optional native TLS 1.2+ (`tls_cert_file` / `tls_key_file`).
- **Deployment Templates & Hardening Guide:** Added `deploy/cloudflared-config.example.yml`, `deploy/Caddyfile.example`, and `deploy/nginx-public.example.conf`, and expanded `deploy/config.example.yml`, `SECURITY.md`, and `README.md`.

### Changed
- Parallelized the `internal/jellyfin` test suite for faster CI runs with the Go race detector.

## [1.7.2] - 2026-12-14

### Changed
- Bumped `modernc.org/sqlite` `v1.33.1` → `v1.64.0`, `golang.org/x/crypto` `v0.26.0` → `v0.61.0`, and transitive `modernc.org/libc`, `modernc.org/mathutil`, `modernc.org/memory`, `modernc.org/strutil`, `modernc.org/gc/v3`, `golang.org/x/sys`, `github.com/dustin/go-humanize`, `github.com/mattn/go-isatty`, and `github.com/ncruces/go-strftime`.
- Raised the minimum Go toolchain to **Go 1.26** (required by `modernc.org/sqlite v1.64.0`), updating the `go` directive, CI/release workflows, Dockerfile builder image, and contributor docs accordingly.

## [1.7.1] - 2026-12-13

### Added
- **Targeted Single-File & Folder Scanning (`Scanner.ScanPaths` / `TriggerPathsAsync`):** Rescan a single episode file, season folder, series folder, movie folder, loose movie file, or single library without listing unrelated shows or movies. Automatically handles adds, updates, multi-version siblings, and scoped deletions while preserving unmounted/empty-root `user_data` safety.
- **Daemon-Aware CLI (`tekt scan -path ...`):** Added repeatable `-path` (and positional path) targeting plus `-json`, `-async`, `-offline`, and `-url` flags. Automatically talks to a running `tekt serve` daemon over loopback (`POST /internal/rescan`) so connected `/socket` WebSocket clients refresh live, falling back cleanly to offline SQLite scanning when the daemon isn't running.
- **Targeted Webhooks & Live Cache Invalidation:** Upgraded `POST /internal/rescan` and `POST /admin/api/scan` to accept targeted `path` query params or JSON bodies (`paths`, `wait`, `force_meta`, `force_reprobe`, capped at 64 paths / 256 KiB with `413` on oversize), upgraded `POST /Library/Media/Updated` to honor `Updates[].Path` with graceful fallback, and wired `Scanner.SetChangeFunc` to broadcast concrete `ItemsAdded`/`ItemsUpdated`/`ItemsRemoved` WebSocket IDs and invalidate cached Trickplay entries.

### Fixed
- Distinguished genuine `fs.ErrNotExist` from OS `stat` errors (`EACCES`/`EIO`/`ESTALE`) in `LocalFS.ListDir` and guarded empty targeted listings against unmounted/empty library roots before pruning.
- Routed show-root sidecars (`theme.mp3`, `poster.jpg`, `tvshow.nfo`) to single-series rescans instead of Season 1.
- Guarded scanner callback/root setters under `Scanner.mu` and ensured failed SQLite deletes are not reported as removals.

## [1.7.0] - 2026-12-13

### Added
- **Obsidian Liquid Glass & Dynamic Ambient Web UI (`v1.7.0`):** Zero-build-step, zero-CDN embedded frontend redesign featuring detached floating liquid-glass navigation pills (desktop topbar + mobile dock), feathered horizontal rail masks, full-bleed Hero-to-rail dissolve, corner-play artwork cards with per-card hover glow, widescreen frosted caption cards, and Login studio ambient orbs.
- **Zero-Network Dynamic Artwork Ambient Lighting:** Added `FinBlurHash.extractColor(hash)` to extract cinema-balanced dominant RGB tones directly from embedded BlurHash strings (`--ambient-rgb` and `--card-rgb`) with zero image fetches or CORS overhead.
- **ClearLogo Artwork:** Automatic `/Items/{id}/Images/Logo` rendering on Hero slides and Item Detail headers with graceful fallback to typographic titles.
- **Live `/socket` WebSocket Sync:** Connected the Web UI to Tektifin's RFC 6455 `/socket` hub (`ForceKeepAlive`/`KeepAlive`, live emerald sync indicator, debounced `UserDataChanged` & `LibraryChanged` refreshes, exponential backoff).
- **Trailers, Extras, Theme Songs & Discover:** Surfaced `/LocalTrailers` on Hero & Detail, `/SpecialFeatures` rails, opt-in `/ThemeSongs` ambient audio toggle (`/Audio/{id}/stream`) with animated equalizer bars, and a `Discover` (`/Suggestions`) Home rail.
- **Cinema Player Liquid-Glass Dock & Trickplay Scrubbing:** Redesigned the player HUD around a detached floating liquid-glass dock (`.fp-dock`) with pre-generated `.trickplay` sprite-sheet hover/drag scrub previews.
- **Library & Playlist Power Tools:** Added sticky frosted Library filter toolbar, persistent `Compact` / `Cozy` / `Wide` grid density toggle, one-click removable active filter chips, season progress dots, multi-version episode source selectors, and Playlist rename + ordered Up/Down/Remove queue management.
- **Admin Console Alignment:** Harmonized `/admin` with the Obsidian Liquid Glass header, translucent frosted cards, and pill controls.

## [1.6.2] - 2026-12-13

### Security
- Hardened remote subtitle downloads against domain-suffix SSRF (`evilstrem.io`), cross-host HTTP redirects (`CheckRedirect`), and `lang` path traversal (`SanitizeLang` + directory containment), and enforced item ACLs before token decoding.
- Validated image-cache IDs and kinds in `metadata.Fetcher` to reject `..`, `/`, and `\` traversal on public `/Items/{id}/Images/{type}` routes.
- Closed remaining parental-rating (`MaxParentalRating`) and library ACL gaps across `/Similar`, `/Movies/Recommendations`, `/Items/Resume`, `/Shows/NextUp`, `/Playlists/{id}/Items`, `/Shows/Upcoming`, `/Items/{id}/Ancestors`, `/Library/VirtualFolders`, `/PlayedItems`, and `/FavoriteItems`.
- Propagated Series `OfficialRating` edits from `POST /Items/{id}` to Seasons and Episodes.
- Switched `/internal/rescan` token comparison to constant-time compare, sanitized `Content-Disposition` export filenames, and blocked admin self-demotion on `PATCH /admin/api/users/{uid}`.

### Fixed
- **Scanner data-loss protection:** Transient `ListDir` errors on a show, season, movie, or extras folder now preserve existing SQLite rows (and cascaded watch progress), and empty-root storage responses refuse bulk library wipes.
- Switched `sanitizeRelPath` (and `scripts/stream-auth.lua`) from substring `..` matching to per-segment `..` checks so real media titles containing ellipses (`...`) probe, sign, and stream normally.
- Fixed Cinema Player (`player.js`) episode-to-episode switches leaking `progressTimer`/`bufferTimer`, `FinSubtitles`/JASSUB workers, and `fullscreenchange` listeners; fixed direct-video proxy fallback hanging if the fallback stream also fails.
- Added monotonic `loadSeq` guard in Web UI library filters (`app.js`) to prevent stale filter responses from overwriting newer selections.
- Added `/audio/` to the gzip skip list so `/Audio/{id}/stream` preserves zero-copy `sendfile` on `LocalFS`.
- Fixed `wsSessionsSnapshot` to render each session under its real owner user with live `NowPlayingItem`/`PlayState` attached.
- Added `nil` storage guard in `/admin/api/backup-nas`.

## [1.6.1] - 2026-12-13

### Fixed
- Fixed SQL placeholder binding order in `Store.SimilarItems` restoring `/Items/{id}/Similar` and `/Movies/Recommendations`.
- Propagated Series parental ratings to Seasons/Episodes (with migration backfill) and enforced `canAccessItem` across all item, stream, and subtitle endpoints.
- Bounded `ActiveSessionTracker` (256 entries with 180s stale eviction) and added 90-day stale login-session pruning (exempting API keys).
- Tracked detached background goroutines (`scrobble`, `refresh`, `remote-search`) on `Handler.Close()` for clean shutdown.
- Added a bounded 512-entry 10-minute positive+negative TTL cache for `.trickplay` directory lookups.
- Added a 16 MP `image.DecodeConfig` guard in `blurhash.EncodeBytes` to prevent decompression-bomb OOMs.
- Populated `PlaylistItemId` on playlist item DTOs, parsed `tvshow.nfo` `<rating>`, resolved `/Genres/{hex-id}`, and persisted config writes atomically before mutating in-memory state.
- Fixed Web UI password-change session retention on wrong current password, added `Smart` subtitle mode option, rendered `<60s` durations in seconds, surfaced movie taglines, and replaced inline `onclick` string interpolation in `/admin` with indexed handlers.

## [1.6.0] - 2026-12-13

### Added
- Pure-Go MP4 HDR10, HLG, Dolby Vision (`colr`/`dvcC`/`dvvC`), bit depth, frame rate, and Nero `chpl` chapters probing with zero extra Range RTTs.
- Multi-version Episode grouping (`MediaSources` per `SxxExx`).
- Local `Trailers/`, `Extras/`, `Featurettes/`, `*-trailer.*`, and `theme.*` discovery with `/LocalTrailers`, `/SpecialFeatures`, `/ThemeMedia`, and `/Audio/{id}/stream`.
- Pre-generated `.trickplay` tile sheet & `tiles.m3u8` serving (zero server-side generation).
- Native Jellyfin admin user CRUD (`POST /Users/New`, `DELETE /Users/{uid}`, `POST /Users/{uid}/Policy`).
- Public-release privacy scrub and automated `scripts/check-privacy.sh` (`make check-privacy`) gate.

## [1.5.0] - 2026-12-13

### Added
- Dual storage backend (`storage.Backend`) with zero-copy `LocalFS` (`media_dir`) alongside WebDAV.
- Pure-stdlib RFC 6455 `/socket` WebSocket hub (`ForceKeepAlive`, `KeepAlive`, `SessionsStart`, `UserDataChanged`, `LibraryChanged`).
- Separate SQLite WAL read-only connection pool, `temp_store(MEMORY)`, async coalesced session activity writer, and normalized indexed facet tables (`item_genres`, `item_studios`, `item_tags`, `item_people`).
- Configurable `trusted_proxies`, `lan_cidrs`, and `cors_allowed_origins`; masked SHA-256 API key IDs in `/admin/api/apikeys`.
- Richer local `.nfo` (`<mpaa>`, `<tag>`, `<actor>`, `<director>`, episode `.nfo`) and season/episode artwork sidecars without redundant rescans.
- `/Shows/{id}/NextUp` alias and dynamic `DisplayCollectionsView`.

## [1.4.0] - 2026-12-13

### Added
- Project renamed to **Tektifin** (`tekt` CLI, `github.com/andreisugu/tektifin`).
- Embedded Web UI, Cinema Player, and `/admin` Control Panel rewrite (*Obsidian Impact Glass*).
- Pooled gzip JSON compression, pure-Go SRT -> WebVTT conversion, 5/6/7-segment subtitle routes, ISO `Smart` subtitle matching, image upload/delete/inventory + strong `ETag`/`304`, `ExternalIdInfos`, `Suggestions`, `Items/Root`, `Plugins`, `ScheduledTasks`, `Localization/*`, multi-value filters/exclusions, playlist rename/reorder, bounded login rate limiting, batched hydration, 6 composite SQLite indexes, SQL-native `parental_level` filtering, and streaming gzip backups.
