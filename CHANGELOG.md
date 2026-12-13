# Changelog

All notable changes to Tektifin are documented in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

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
