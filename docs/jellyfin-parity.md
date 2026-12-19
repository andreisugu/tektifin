# Tektifin — Frugal Jellyfin 10.10 Parity Master List

> **Historical milestone log — not a route-level API audit (reconciled 2026-12-18).** This file preserves the P0–P4 capability checklist and the "44 of 46 items" tally for `tekt 1.6.2`. That tally counts checklist items, not Jellyfin operations: several rows are satisfied by partial or stub routes (for example ThemeMedia/ThemeVideos, image variants, and user-policy subsets), and it does not enumerate missing OpenAPI operations. The authoritative, generated route-by-route comparison against Jellyfin 10.10.7 is [jellyfin-api-versus.md](jellyfin-api-versus.md) (**111 implemented / 12 partial / 11 stub / 228 missing** across 362 operations); the phased plan and authentic real-test strategy are in [jellyfin-api-roadmap.md](jellyfin-api-roadmap.md).

> **Design North Star:** Maximum wire-protocol and feature compatibility with real Jellyfin 10.10 clients (**Fladder, Findroid, Streamyfin, Infuse, Swiftfin, Jellyfin Android TV, Kodi `jellyfin-kodi`, Jellyfin Web, Seerr/Sonarr/Radarr**) while staying strictly **zero-transcode**, **zero-bloat (`CGO_ENABLED=0`)**, **~0% idle CPU**, and well inside **`MemoryMax=128M` (`GOMEMLIMIT=48MiB`)**.

Last audited against `main` (`tekt 1.6.2`). **Batch 1 + Batch 2 + Batch 3 + P4-5 + v1.6.1/v1.6.2 security & reliability hardening are complete: 44 of 46 items are done.** Batch 1 covers P0-1…P0-7, P1-1…P1-14, P2-1…P2-4, P3-11 and P4-1. Batch 2 covers P1-15, P2-5…P2-7, P3-1…P3-4, P4-2, P4-3 and P4-4, and adds the two live-benchmark latency fixes: `temp_store(MEMORY)` on both SQLite pools (40-row temp B-trees behind `/Items?IncludeItemTypes=Series,Movie` and `/Suggestions` no longer hit disk temp files, ~80 ms saved per list request on block storage) and an async `LookupSession` activity writer (the 60s `last_seen_at` + `last_activity_at` stamps commit in one background transaction instead of two inline commits, removing the ~75 ms `/Sessions` tail spike). Batch 3 covers P1-16, P3-5, P3-6, P3-7 and P3-9. P4-5 lands the public-release privacy scrub plus a repeatable `make check-privacy` gate. Only two rows are not `[x]`: P3-8 is deferred as a frugal anti-goal (`[~]`), and P3-10 (optional Music/Books) remains.

---

## Summary Matrix

| Tier | Theme | Items | Est. RAM Impact | Est. CPU Impact |
|---|---|---:|---|---|
| **P0** | Broken Routes, Wire-Protocol Bugs & Auth Guards | 7 | ~0 B | ~0% |
| **P1** | High-Impact Jellyfin 10.10 API & Client Parity | 16 | < 1 MiB | Negligible |
| **P2** | SQLite Frugality, Indexing & Zero-N+1 Latency | 7 | **Negative** (less peak RAM) | **Negative** (5–15× less CPU) |
| **P3** | Real-Time WebSocket, Scanner, Storage & Feature Parity | 11 | < 2 MiB | Negligible |
| **P4** | Security Hardening & Public Release Hygiene | 5 | < 128 KiB | Negligible |
| **Out of Scope** | Deliberate Anti-Goals (Transcoding, Live TV, .NET Plugins) | 4 | — | — |

---

## P0 — Broken Routes, Wire-Protocol Bugs & Missing Auth Guards

| ID | Status | Area | Finding & Exact Code Location | Clients Benefited | Cost | Batch |
|---|---|---|---|---|---|---|
| **P0-1** | [x] | UserData Route | `internal/jellyfin/handlers.go:435` matches `len(lowSegs) == 4 && lowSegs[0] == "useritems" && lowSegs[3] == "userdata"`, which is dead code for standard Jellyfin 10.10 `GET/POST /UserItems/{itemId}/UserData` (3 segments) and `GET /Users/{userId}/Items/{itemId}/UserData` (5 segments). Fix route matching and add `POST /UserItems/{itemId}/UserData` bulk update support. | Infuse, Kodi, Trakt sync, Fladder, Findroid | 0 B | **Batch 1** |
| **P0-2** | [x] | Subtitle URL & WebVTT | `internal/jellyfin/handlers.go:352` requires `len(lowSegs) >= 6`, dropping 5-segment `/Videos/{id}/{sourceId}/Subtitles/{idx}/Stream.{ext}` requests to 404. Also `internal/jellyfin/playback.go:233` serves raw `.srt` bytes even when `.vtt` is requested, breaking WebVTT cue parsing (`,` vs `.`, missing `WEBVTT` header). Add 5-segment route + pure-Go streaming SRT→VTT conversion. | Safari, Chrome, Streamyfin, Swiftfin, Findroid, Infuse, Jellyfin Web | ~8 KiB/req | **Batch 1** |
| **P0-3** | [x] | `GenreIds` Query Filter | `internal/jellyfin/handlers.go:997-1045` resolves `personIds` and `studioIds` but completely ignores `genreIds`/`GenreIds`. Tapping any genre card in native apps returns the full unfiltered library! Add `store.FindGenreByID` and wire `genreIds`. | Fladder, Findroid, Swiftfin, Jellyfin Web, Android TV | 0 B | **Batch 1** |
| **P0-4** | [x] | `Smart` Subtitle Mode | `internal/jellyfin/dto.go:884-921` (`pickPreferredStreams`) fails to compare the selected audio track language against `u.AudioLang` in `Smart` mode, turning on full subtitles even when audio matches the user's native language. Implement true Jellyfin Smart logic (including ISO 639-1/639-2 aliases). | All clients & Web UI | 0 B | **Batch 1** |
| **P0-5** | [x] | Missing Library ACL Checks | `handlePlaybackProgress` (`handlers.go:1218`), `handlePlaybackInfo` (`playback.go:18`), `handleSubtitleStream` (`playback.go:210`), `handleShowSeasons` (`handlers.go:1134`), and `handleShowEpisodes` (`handlers.go:1156`) omit `u.CanAccessLibrary(...)` checks. Enforce consistently. | Multi-user / kid accounts | 0 B | **Batch 1** |
| **P0-6** | [x] | `BoxSetCount` Hardcoded 0 | `GET /Items/Counts` (`handlers.go:235`) hardcodes `"BoxSetCount": 0` instead of querying `collections` count. Populate real count in `store.GetCounts()`. | Dashboards, Seerr, Kodi, Fladder | 0 B | **Batch 1** |
| **P0-7** | [x] | `GET /Persons/{id}` Bug | `handleGetPerson` (`handlers.go:1409`) blindly uses the URL segment as `Name` and re-hashes it; passing a 32-hex Person ID renders the hex string as the actor's name. Resolve via `store.FindPersonByID` first. | Fladder, Findroid, Swiftfin | 0 B | **Batch 1** |

---

## P1 — High-Impact Jellyfin 10.10 API & Client Parity

| ID | Status | Endpoint / Behavior | Current State vs. Jellyfin 10.10 | Clients Benefited | Cost | Batch |
|---|---|---|---|---|---|---|
| **P1-1** | [x] | Pooled Gzip JSON Middleware | No response compression on `/Items`, `/Episodes`, `/Genres`, `/Persons`, `/Studios`. Add `sync.Pool`-backed gzip middleware (`BestSpeed`, min 512 B, skips streams/images/WS) for 5–10× smaller Tailscale/WAN payloads. | All mobile/WAN/Web clients | ~64 KiB pool | **Batch 1** |
| **P1-2** | [x] | `GET /Sessions` `NowPlayingItem` & `PlayState` | `handleSessions` (`handlers.go:685`) omits `NowPlayingItem` and `PlayState` (`PositionTicks`, `IsPaused`, `PlayMethod`, `CanSeek`, `MediaSourceId`) and skips caller's own active stream. Populate full DTOs. | Jellyfin dashboards, Streamyfin, Seerr, Tautulli-style monitors | 0 B | **Batch 1** |
| **P1-3** | [x] | `POST /Sessions/Playing/Ping` & `DELETE /Videos/ActiveEncodings` | Both return 404; clients call them during active playback and on stop even for DirectPlay. Return `204 No Content` and refresh active session timestamp on Ping. | Jellyfin Web, Fladder, Findroid, Swiftfin | 0 B | **Batch 1** |
| **P1-4** | [x] | `GET/POST/DELETE /Items/{id}/Images` | Only `GET /Items/{id}/Images/{type}` exists. Add `GET /Items/{id}/Images` (`ImageInfo[]` inventory) and admin `POST`/`DELETE /Items/{id}/Images/{type}` (custom poster/backdrop/logo upload with base64/raw detection + BlurHash). | Fladder, Findroid, Jellyfin Web, Kodi | Disk only | **Batch 1** |
| **P1-5** | [x] | Image `ETag`, `If-None-Match` (304) & `HEAD` | `handleItemImage` serves bytes without `ETag` matching; add strong `"<tag>"` ETag + `304 Not Modified` + clean `HEAD` handling (while keeping zero-RAM static serving, no server-side resize). | All clients | 0 B | **Batch 1** |
| **P1-6** | [x] | `GET /Items/{id}/ExternalIdInfos` | Returns 404. Emit clickable IMDb / TMDB / TVDB / AniList / MyAnimeList URL templates from `ProviderIds`. | Fladder, Findroid, Streamyfin, Jellyfin Web | 0 B | **Batch 1** |
| **P1-7** | [x] | `GET /Genres/{name}` & `GET /Studios/{name}` | Return 404 when clients tap a genre or studio chip and fetch the entity DTO. Return matching `Genre`/`Studio` `BaseItemDto`. | Fladder, Findroid, Swiftfin | 0 B | **Batch 1** |
| **P1-8** | [x] | `GET /Users/{uid}/Suggestions` & `GET /Items/Suggestions` | Return 404. Serve frugal unplayed/random suggestions respecting library ACLs, `type`, and parental ratings. | Fladder, Findroid, Streamyfin Home | 0 B | **Batch 1** |
| **P1-9** | [x] | `GET /Items/Root` & `GET /Users/{uid}/Items/Root` | Return 404. Return virtual `AggregateFolder` root DTO. | Kodi, Infuse, Swiftfin | 0 B | **Batch 1** |
| **P1-10** | [x] | `GET /Plugins`, `/ScheduledTasks`, `/System/Info/Storage` | Return 404 on client/dashboard startup probes. Serve `[]`, virtual library-scan task status, and lightweight storage path metadata. | Jellyfin Web, Fladder, Findroid, Seerr | 0 B | **Batch 1** |
| **P1-11** | [x] | `/Localization/{Cultures,Countries,ParentalRatings,Options}` | Currently return `[]`. Return compact static ISO-639/ISO-3166/MPAA/TV-rating tables so language & parental pickers work natively. | Fladder, Findroid, Swiftfin | ~8 KiB static | **Batch 1** |
| **P1-12** | [x] | `QueryItems` Multi-Value Filters & Exclusions | Split `,` and `|` in `Genres`, `Tags`, `Studios`, `OfficialRatings`; add `ExcludeItemTypes`, `ExcludeItemIds`, `EnableTotalRecordCount=false` (skip `COUNT(*)`), and `SortBy=DateLastContentAdded`, `OfficialRating`, `CriticRating`. | Kodi, Infuse, Fladder, Findroid, Swiftfin | 0 B | **Batch 1** |
| **P1-13** | [x] | `PlaybackInfo` Request Overrides | Honor `MediaSourceId`, `AudioStreamIndex`, `SubtitleStreamIndex` from POST body or query string in `handlePlaybackInfo`. | Jellyfin Web, Streamyfin, Findroid | 0 B | **Batch 1** |
| **P1-14** | [x] | Playlist Rename & Reorder | Add `POST /Playlists/{id}` (rename/overview) and `POST /Playlists/{id}/Items/{itemId}/Move/{newIndex}` (reorder items). | Jellyfin Web, Fladder, Findroid | 0 B | **Batch 1** |
| **P1-15** | [x] | `GET /Shows/{id}/NextUp` & `UserConfiguration.DisplayCollectionsView` | Verify/alias `Shows/{id}/NextUp`, reflect `DisplayCollectionsView: true` when collections exist, and return `GET /System/Ping` `POST` as well as `GET` (Jellyfin supports both). | Findroid, Infuse, Fladder | 0 B | **Batch 2** |
| **P1-16** | [x] | `POST /Users/{uid}/Policy` & Admin User CRUD over Jellyfin API | Support native Jellyfin `/Users/New`, `DELETE /Users/{uid}`, `POST /Users/{uid}/Policy` so native admin clients can manage users without leaving the app. | Jellyfin Web, Fladder Admin | 0 B | **Batch 3** |

---

## P2 — SQLite Frugality, Indexing & Zero-N+1 Latency

| ID | Status | Area | Finding & Concrete Fix | Expected Impact | Batch |
|---|---|---|---|---|---|
| **P2-1** | [x] | Eliminate N+1 Hydration Storms | `store.hydrateItems` (`items.go:741`), `GetCollectionItems`, `GetPlaylistItems`, `LatestItems`, `ResumeItems`, `NextUpItems` issue up to **300–400 sequential SQL queries per 100-item page** on `MaxOpenConns(1)` (streams + parent names + child counts + user_data + unplayed episode rollups). Batch into 4–5 `IN (...)` / `GROUP BY` queries! | **5–15× faster** Home/Library/Episodes; near-zero lock contention | **Batch 1** |
| **P2-2** | [x] | Missing SQLite Composite Indexes | Add `idx_items_kind_updated(kind, updated_at DESC, created_at DESC)`, `idx_items_season_kind(season_id, kind)`, `idx_items_kind_sort(kind, sort_name)`, `idx_user_data_fav(user_id, is_favorite) WHERE is_favorite=1`, `idx_media_streams_type_item(stream_type, item_id)`. Pin with `EXPLAIN QUERY PLAN` tests! | Eliminates temp B-tree sorts & full scans | **Batch 1** |
| **P2-3** | [x] | SQL-Native `MaxParentalRating` Filtering | `QueryItems` (`items.go:673`) loads EVERY matching row into Go RAM when a kid account has `MaxParentalRating > 0`. Store indexed `parental_level INTEGER` on `items` (backfilled on migration, maintained on `UpsertItem`) so SQLite filters & paginates in O(limit) RAM! | Constant RAM for restricted profiles | **Batch 1** |
| **P2-4** | [x] | Streaming `SnapshotGzipBytes` | `collections_backup.go:353` calls `os.ReadFile(tmpPath)` then gzips into a `bytes.Buffer` (2× DB size in RAM). Stream via `io.Copy` from the `VACUUM INTO` temp file into gzip writer. | Halves peak backup RAM | **Batch 1** |
| **P2-5** | [x] | Separate WAL Reader Pool vs. Writer | `store.go` uses `SetMaxOpenConns(1)` for everything, blocking fast API reads behind background scanner writes. Evaluate a tiny WAL read-only pool (e.g., 1 writer + 2–4 read-only connections, `PRAGMA query_only=ON`) while staying <2 MiB extra SQLite page cache. | Zero UI stalls during library scans | **Batch 2** |
| **P2-6** | [x] | Normalized Tag/Genre/Studio/Person Lookup Tables | Currently `FindPersonByID`, `ListGenres`, `ListStudios`, `SimilarItems`, and `Genres`/`Person`/`Studio` filters scan & JSON-unmarshal every Series/Movie row. Lightweight indexed join tables (`item_genres`, `item_studios`, `item_people`, `item_tags`) maintained on `UpsertItem` make filters/similar/facets <2 ms even at 50k items. | O(log N) faceted browse & instant Similar/Person clicks | **Batch 2** |
| **P2-7** | [x] | Stop Redundant Local Artwork Re-Reads on Scan | `scanner.go:891-920` (`applyLocalFolderAssets`) re-downloads `poster.jpg`/`backdrop.jpg`/`logo.png` over WebDAV and recomputes BlurHash on EVERY periodic scan even when already cached! Skip unless `forceMetadata` or image tag is missing. | Cuts periodic rescan WebDAV traffic & CPU drastically | **Batch 2** |

---

## P3 — Real-Time WebSocket, Scanner, Storage & Feature Parity

| ID | Status | Feature | Current State vs. Frugal Design | Clients Benefited | Cost | Batch |
|---|---|---|---|---|---|---|
| **P3-1** | [x] | Minimal RFC 6455 WebSocket (`/socket`) | Currently returns `501 Not Implemented` (`handlers.go:126`), causing reconnect error spam in native apps. Implement a pure-stdlib (~180 LOC, zero deps) RFC 6455 WebSocket hub supporting `KeepAlive`/`ForceKeepAlive`, `SessionsStart`, and pushing `UserDataChanged` / `LibraryChanged` events! | Jellyfin Web, Fladder, Findroid, Swiftfin, Kodi | ~4 KiB/conn | **Batch 2** |
| **P3-2** | [x] | Dual Storage Backend (`local` FS + `webdav`) | `internal/storage/webdav.go` is WebDAV-only. Extract clean `storage.Backend` interface with both `webdav` and zero-dep `local` filesystem backends (`http.ServeContent` zero-copy `sendfile` for local files!). | Self-hosters on NAS/VPS/desktop without WebDAV | 0 B | **Batch 2** |
| **P3-3** | [x] | Series `updated_at` / `DateLastMediaAdded` Bump | Adding new episodes to an existing Series doesn't bump the Series `updated_at`, so newly aired episodes don't surface at the front of `Latest` or `DateLastContentAdded`. Bump Series `updated_at` on new episode ingest + remove the `Limit: 500` episode metadata cap in `scanner.go:507`. | All clients (especially ongoing shows & long anime) | 0 B | **Batch 2** |
| **P3-4** | [x] | Richer Local Sidecars & NFO Parity | Parse movie `<mpaa>`, `<tag>`, `<actor>`, `<director>` in `.nfo` (`fetcher.go:parseNFO`); discover `seasonXX-poster.jpg` / `season-specials-poster.jpg`, episode `<stem>-thumb.jpg`, and episode `<stem>.nfo` sidecars with zero external API calls. | Kodi/Arr-stack users, offline libraries | 0 B | **Batch 2** |
| **P3-5** | [x] | Multi-Version Episodes | Currently only Movies group multiple video files into `MediaVersion`s. Group duplicate SxxExx files in the same season folder (e.g., 4K HDR + 1080p SDR) as selectable `MediaSources` on a single Episode item. | 4K/multi-release TV & Anime libraries | 0 B | **Batch 3** |
| **P3-6** | [x] | Local Trailers, Extras & Theme Songs | Discover `Trailers/`, `Extras/`, `Featurettes/`, `*-trailer.mkv`, and `theme.mp3` during scan (zero CPU encoding) and serve real items on `/LocalTrailers`, `/SpecialFeatures`, and `/ThemeMedia`. | Fladder, Findroid, Jellyfin Web, Kodi | 0 B | **Batch 3** |
| **P3-7** | [x] | Pre-Generated Trickplay / BIF Scrubbing Tiles | Serve existing Jellyfin 10.10 `/Videos/{id}/Trickplay/{width}/{index}.jpg` tile sheets or `.bif` files if present beside media on disk (NEVER generate with ffmpeg on server). Populate `Trickplay` metadata map on `BaseItemDto`. | Jellyfin Web, Fladder, Findroid, Streamyfin | 0 B | **Batch 3** |
| **P3-8** | [~] | Embedded Text Subtitle Extraction (On-Demand) | Today only external sidecar subtitles (`.srt`/`.vtt`/`.ass`) are served by `/Subtitles/{idx}/Stream.{ext}`. For MKV/WebM embedded UTF-8/ASS text tracks, consider optional frugal pure-Go track extraction with disk cache (never burning in or running ffmpeg!) so browser/HLS-less players can render embedded MKV subs without WASM demuxer. **Deferred (frugal anti-goal):** full-file server-side MKV demuxing would stream gigabytes over WebDAV to extract a ~50 KB subtitle track, while external sidecars + SRT→WebVTT conversion + keyless OpenSubtitles download + native/WASM players already deliver subtitles at ~0 I/O. | Safari/iOS Web, Streamyfin, Findroid | Small disk cache | **Deferred** |
| **P3-9** | [x] | MP4 HDR / Dolby Vision / Chapters Probing | `internal/probe/mp4.go` hardcodes `VideoRange = "SDR"` and doesn't parse MP4 `colr`/`dvcC`/`chpl` atoms. Parse `colr` transfer characteristics (PQ/HLG -> HDR10/HLG), `dvcC`/`dvvC` (Dolby Vision), and Nero/QuickTime chapter tracks with zero extra Range RTTs. | Infuse, Swiftfin, Apple TV, Fladder, Web UI badges | 0 B | **Batch 3** |
| **P3-10** | [ ] | Audio/Music & Books (Optional Future) | Not implemented (`ArtistCount/AlbumCount/SongCount/BookCount = 0`). Keep deferred unless explicitly requested so binary/schema stays razor-lean. | — | Low | **Backlog** |
| **P3-11** | [x] | Binary Version Alignment (`1.4.0`) | Bump default `version` in `cmd/tekt/main.go:25` (and build ldflags) from `1.3.5` to `1.4.0` so `tekt version` and journal logs match the v1.4.0 frontend assets. | Ops / Admin | 0 B | **Batch 1** |

---

## P4 — Security Hardening & Public Release Hygiene

| ID | Status | Area | Finding & Concrete Fix | Cost | Batch |
|---|---|---|---|---|---|
| **P4-1** | [x] | Auth Brute-Force Rate Limiting | `POST /Users/AuthenticateByName` has no rate limiter; bcrypt cost 10 on a 1-vCPU VM is an easy CPU-exhaustion / credential-stuffing vector. Add bounded per-IP limiter (max 1024 entries in RAM, `429 Too Many Requests` + `Retry-After`). | < 64 KiB | **Batch 1** |
| **P4-2** | [x] | Configurable Trusted Proxies & LAN CIDRs | `playback.go:191` (`shouldUseLANRedirect`) unconditionally trusts `X-Real-IP`/`X-Forwarded-For` from any source and hardcodes a single home-LAN subnet. Add configurable `trusted_proxies` and `lan_cidrs` in `config.yml` (defaulting to loopback trusted proxy). | 0 B | **Batch 2** |
| **P4-3** | [x] | Configurable CORS Allowed Origins | `handlers.go:58` hardcodes `Access-Control-Allow-Origin: *`. Keep `*` default for native mobile/TV clients that require it, while allowing optional `cors_allowed_origins` restriction in `config.yml`. | 0 B | **Batch 2** |
| **P4-4** | [x] | Mask Raw API Keys in `/admin/api/apikeys` | `internal/admin/admin.go:245` returns raw `k.Token` in the JSON `id` field when listing API keys. Identify keys by a short non-secret ID or SHA256 hash prefix for revocation so tokens are only ever shown once at creation. | 0 B | **Batch 2** |
| **P4-5** | [x] | Privacy Scrub for Public Open-Source Release | Replaced hardcoded personal IPs/hostnames/router names/usernames in `config.go` defaults, `deploy/`, `docs/`, `scripts/` and tests with RFC 5737 / RFC 1918 placeholders (`DefaultLANCIDRs` widened to `192.168.0.0/16`, stream bases empty by default) while leaving live `/etc/tektifin/config.yml` untouched, and added `scripts/check-privacy.sh` + `make check-privacy` as a repeatable leak gate. | 0 B | **Batch 3** |

---

## Explicitly Out of Scope (Frugality Anti-Goals)

These Jellyfin features violate Tektifin's core **0% idle CPU / 128 MiB RAM / single static binary** contract and are intentionally excluded:

1. **Server-side FFmpeg Video/Audio Transcoding & HLS Re-encoding:** Direct Play / Direct Stream (plus browser client-side demuxing/libmpv/native clients) only.
2. **Server-side On-the-Fly Image Resizing / Transcoding in RAM:** Serve pre-sized CDN/local artwork directly from disk with BlurHash placeholders and strong `ETag` caching.
3. **Live TV / HDHomeRun / IPTV Tuner & DVR Recording:** Heavy background muxing/disk I/O outside direct-play VOD scope.
4. **Dynamic .NET / Server-Side Plugin Execution Runtime:** Keep key capabilities (AniSkip, OpenSubtitles, AniList scrobble, Quick Connect, Collections, Playlists) built directly into lean Go with zero plugin overhead.

---

## Execution Plan

- **Batch 1 (✅ Completed — Parallel Worktrees A + B landed sequentially on `main`):**
  - **Worktree A (`internal/store`):** P2-1, P2-2, P2-3, P2-4, P0-3 (store side), P0-6 (store side), P0-1 (store `UpdateUserData`), P1-12 (store filter/sort), P1-14 (store playlist rename/move) + `EXPLAIN QUERY PLAN` & query-count regression tests.
  - **Worktree B (`internal/jellyfin`):** P0-1 (routes), P0-2, P0-4, P0-5, P0-7, P1-1, P1-2, P1-3, P1-4, P1-5, P1-6, P1-7, P1-8, P1-9, P1-10, P1-11, P1-13, P4-1 + full handler tests.
  - **Landing (`main`):** Cherry-picked A + B (without `-x`), wired the A↔B glue (P0-1 `POST` UserData, P0-3 `genreIds`, P0-6 `BoxSetCount`, P1-12 query params, P1-14 playlist routes, P3-11 version `1.4.0`), marked every Batch 1 row `[x]`, and gated on gofmt/vet/test/`-race`/`tekt version`. Remaining: deploy & benchmark live on the remote host.
- **Batch 2 (Completed — Parallel Worktrees 2A + 2B + 2C landed sequentially on `main`):**
  - **Worktree 2A (`internal/store`):** P2-5 (read-only WAL reader pool, 4 conns), P2-6 (normalized `item_genres`/`item_studios`/`item_tags`/`item_people` join tables + one-time backfill), plus `store.TokenID` and `DeleteAPIKeyByID` for P4-4.
  - **Worktree 2B (`internal/jellyfin`):** P3-1 (pure-stdlib RFC 6455 `/socket` WebSocket hub with `UserDataChanged`, `LibraryChanged`, `Sessions` and keepalives), P1-15 (`/Shows/{id}/NextUp` + `DisplayCollectionsView`), plus `Handler.Close()` and `WSHub()` accessors.
  - **Worktree 2C (`internal/storage` + `internal/metadata`):** P3-2 (`storage.Backend` interface with `WebDAV` and `LocalFS` implementations), P2-7 (no redundant local artwork re-reads), P3-3 (Series `updated_at` bump on new episodes, >500-episode cap removed), P3-4 (`<mpaa>`/`<tag>`/`<actor>`/`<director>` NFO parsing and season/episode sidecars).
  - **Landing (`main`):** Cherry-picked 2A + 2B + 2C (without `-x`), wired the cross-package glue (`media_dir` → `storage.NewLocalFS`, `storage.Backend` through `jellyfin`/`admin`/`cmd/tekt`, `LibraryChanged` broadcasts on scan/`Media/Updated`/`RefreshItem`, `Handler.Close()` on shutdown), fixed the two live-benchmark hotspots, completed P4-2 (`trusted_proxies` + `lan_cidrs`), P4-3 (`cors_allowed_origins`) and P4-4 (masked API-key IDs + revoke-by-ID), marked every Batch 2 row `[x]`, bumped `VERSION := 1.5.0`, and gated on gofmt/vet/test/`-race`/`tekt version`. Remaining: deploy & benchmark live on the remote host.
- **Batch 3 (Completed — Parallel Worktrees 3A + 3B + 3C landed sequentially on `main`):**
  - **Worktree 3A (`internal/probe`):** P3-9 (MP4 `colr`/`dvcC`/`dvvC` HDR10/HLG/Dolby Vision classification, bit depth, frame rate, and Nero `udta/chpl` chapters -> `MediaSegment`s with zero extra Range RTTs).
  - **Worktree 3B (`internal/metadata`):** P3-5 (duplicate `SxxExx` files grouped into one Episode with selectable `MediaSources`), P3-6 (`Trailers/`, `Extras/`, `Featurettes/`, `*-trailer.*` and `theme.mp3` discovered for movies and shows, with `Specials/` still Season 0).
  - **Worktree 3C (`internal/jellyfin`):** P1-16 (native `/Users/New`, `DELETE /Users/{uid}`, `POST /Users/{uid}/Policy` admin CRUD), P3-6 routes (`/LocalTrailers`, `/SpecialFeatures`, `/ThemeMedia` + `/Audio/{id}/stream`), P3-7 (pre-generated trickplay advertised on `BaseItemDto.Trickplay` and served byte-exact from `/Videos/{id}/Trickplay/{width}/{index}.jpg`).
  - **Landing (`main`):** Cherry-picked 3A + 3B + 3C (without `-x`), wired the glue (`MediaStreams` hydration extended to `Trailer`/`Extra` so probed extras reach `/LocalTrailers` and `/SpecialFeatures`, Nginx `/socket` WebSocket upgrade block plus buffering-free `/Audio/.../stream`), added the `scanner -> handler` end-to-end test (`internal/jellyfin/batch3_e2e_test.go`), marked every Batch 3 row `[x]` except the deferred P3-8, and bumped `VERSION := 1.6.0`. Remaining: P3-10 (optional).
- **Batch 4 (P4-5 landed on `main`):** Scrubbed every personal host, subnet, router name and username from tracked files, pointed the shipped defaults at loopback/empty so the live `/etc/tektifin/config.yml` stays authoritative, added `scripts/check-privacy.sh` (`make check-privacy`) to fail any future commit that reintroduces a private identifier, and gated on gofmt/vet/test/`-race`/`node --check`/`tekt version`.
