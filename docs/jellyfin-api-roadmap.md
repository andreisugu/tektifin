# Tektifin Jellyfin 10.10.7 API Roadmap & Authentic Test Strategy

> **Snapshot:** 2026-12-18 · **Code baseline:** `Tektifin` repository at commit `4ec74ca` · **Target contract:** Jellyfin 10.10.7
>
> **Companion audit:** [jellyfin-api-versus.md](jellyfin-api-versus.md) · **Historical checklist:** [jellyfin-parity.md](jellyfin-parity.md)

## 1. Planning baseline

<!-- BEGIN GENERATED:roadmap-baseline -->
The audit finds **233 implemented / 1 partial / 5 stub / 123 missing** across 362 official OpenAPI operations (**239 touched, 66.0%**). Of the **129 open operations** (partial + stub + missing), this roadmap schedules **0** across Phases 1–4, records **101** as explicit anti-goals, and leaves **28** in the existing deferred optional Music/Books module.

| Bucket | Open operations | Missing | Partial | Stub |
|---|---|---|---|---|
| Phase 1 — Core client parity | 0 | 0 | 0 | 0 |
| Phase 2 — Library/admin completeness | 0 | 0 | 0 | 0 |
| Phase 3 — Remote control & long-tail | 0 | 0 | 0 | 0 |
| Phase 4 — SyncPlay | 0 | 0 | 0 | 0 |
| Anti-goal | 101 | 96 | 1 | 4 |
| Deferred music/books | 28 | 27 | 0 | 1 |
<!-- END GENERATED:roadmap-baseline -->

**Non-negotiables for every phase**

1. **Frugality contract:** zero transcoding/FFmpeg; `CGO_ENABLED=0`; one static Go binary; no new direct Go modules without explicit approval; `~0%` idle CPU; steady RSS comfortably below `MemoryMax=128M` (`GOMEMLIMIT=48MiB`).
2. **Rootful Podman only:** any official-Jellyfin fixture/differential container runs with `sudo podman`; never Docker.
3. **Truthful status:** an operation moves to `implemented` only when Tier 1 golden checks (and Tier 2 differential for changed behavior) pass and its note documents remaining optional differences. Docs are regenerated from the contract inventory, not hand-edited counts.
4. **No hidden scope creep:** anti-goals stay out unless the product contract changes; deferred Music/Books requires an explicit promotion decision.
5. **Privacy and safety:** fixtures use tiny synthetic/public-domain media and normalized IDs; never commit real tokens, personal hosts, private IPs, or copyrighted media.

## 2. Real-Test Strategy

### 2.1 Evidence hierarchy

Only two kinds of expectations are authoritative:

1. **Official contract artifacts:** the pinned Jellyfin 10.10.7 OpenAPI document (`sha256 ac915696...32664`) and Jellyfin 10.10.7 controller/middleware source.
2. **Actual wire behavior of unmodified Jellyfin 10.10.7** running from a pinned official container image, captured and checked in as normalized golden fixtures.

No expected JSON is hand-written from memory. Existing `httptest` unit tests remain useful for fast regression feedback, but they are *not* counted as cross-server parity evidence.

### 2.2 Tier 0 — Checked-in contract inventory (offline, stdlib Go)

**Purpose:** catch route/DTO drift in normal CI without network or containers.

- Generate a compact JSON inventory from the pinned spec: spec hash, method/path/tag/operationId, query param names/requiredness, request body media type/schema, response schema names, and component-schema property/type/required sets. Target ≤500 KiB; do not check in the full 1.7 MiB raw spec just for tests if a compact projection suffices (retain the hash + provenance manifest).
- Add stdlib Go tests (`net/http`, `encoding/json`, `testing` only) that:
  - assert the full route/method status table in this audit matches the checked-in inventory and status overrides;
  - inspect DTO struct JSON tags/types against schema property sets for every type claimed as matching, with an explicit allowlist for intentional direct-play/anti-goal omissions;
  - reject duplicate/ambiguous route patterns and fail if a shadowed official operation has no documented note;
  - run with no network, no filesystem outside `testdata`, and no third-party modules.
- Runs in normal CI (`go test ./...` and `-race -short`). Runtime cost: milliseconds; runtime binary cost: **0 bytes**.

### 2.3 Tier 1 — Real 10.10.7 golden wire fixtures (offline replay)

**Purpose:** verify status/header/JSON key/type parity against authentic Jellyfin responses in normal CI.

**Capture procedure (maintainer, opt-in, rootful Podman):**

1. Pin the official image by digest after pulling `jellyfin/jellyfin:10.10.7` with `sudo podman`; record image digest, spec SHA-256, fixture catalog hash, capture command, capture timestamp, and redaction rule version in a manifest.
2. Seed a deterministic fixture library with tiny synthetic/generated MP4/WebM/MKV/audio/subtitle sidecars and two users (admin + capped viewer). Generate media only in the capture workspace; never commit media binaries.
3. Run the capture script that creates fresh server state per workflow, authenticates, executes read and write operations in dependency order, and records for each request:
   - method, path template, normalized query/body (credentials stripped), expected actor role;
   - response status, `Content-Type`, relevant headers (`ETag`, `Cache-Control`, `Location`, `Retry-After` when stable), and either a JSON body with key-presence/types preserved or a binary body's SHA-256/size/container signature;
   - for negative scenarios: missing token, insufficient role, nonexistent item/user, invalid body, and wrong method.
4. Normalize volatile values with a documented reversible redactor: stable mapping for item/user/library IDs, fixed server ID, normalized timestamps, stripped session tokens/secrets; preserve **key absence vs `null` vs value type**. Reject unknown volatile fields rather than silently deleting them.
5. Check fixtures into `internal/jellyfin/testdata/jellyfin-10.10.7/` as compact JSON/NDJSON plus `MANIFEST.json`; hard cap checked-in fixtures at **2 MiB** total. Only capture the minimal representative scenario per operation (not unbounded full library dumps).

**Replay tests:**

- Run Tektifin in-process (`httptest.Server` or handler + temp SQLite/media fixture) with the captured request and compare:
  - status code (exact; allowlisted anti-goal/known partial differences are explicit reason codes);
  - `Content-Type` and stable headers;
  - recursive JSON key set, required keys, and value categories/types (object/array/string/number/boolean/null); array elements validated via representative schema or explicit compact shape summary;
  - 204 operations must have empty bodies; error cases must match documented official middleware response/status behavior.
- Golden tests must pass offline in CI. Store a failure diff that names the exact missing/extra path (for example `Items[].MediaStreams[].ColorTransfer`), never a huge opaque snapshot diff.

### 2.4 Tier 2 — Opt-in live differential harness (rootful Podman)

**Purpose:** catch behavior that static/golden fixtures cannot (state transitions, scanners, redirects, concurrency), and validate new captures.

- **Never runs in default CI.** Gate behind `JELLYFIN_DIFF=1` and a `make test-differential` target on a host with rootful Podman; document prerequisites.
- Run official Jellyfin using **rootful Podman only** (`sudo podman run --rm ...`), pinned by digest, bound to loopback ephemeral ports, with isolated config/cache/media volumes and a bounded memory limit for the test container. Run Tektifin from the local build against an independent temp data dir. Wait for `/System/Info/Public` health, with a timeout and guaranteed `trap` cleanup (`podman rm -f`).
- Seed both servers with equivalent tiny fixture libraries. Do **not** compare server-specific IDs directly; map them through per-server catalog tables.
- Scenario groups (fresh state per write scenario):
  1. Auth/public/system info: anonymous routes, token headers/query, API-key role, missing token, viewer vs admin.
  2. Browse/search: `/Items` filters/sorts/paging, `Filters`/`Filters2`, Search Hints, Genres/Persons/Studios, Latest/Resume, NextUp/Upcoming.
  3. Playback state: `/PlaybackInfo` overrides, Progress/Start/Stop, Sessions, Ratings/UserData, Quick Connect flow.
  4. Collections/Playlists writes: create, update, add/remove/move, users/shares, ACL checks.
  5. Admin: users/policy/configuration/password, devices/options, scheduled tasks, virtual folders/structure, API keys.
  6. Images/themes/extras/subtitles: ETag/304/Range/HEAD, image index/reorder, sidecar subtitle VTT conversion, theme results, downloads.
  7. Anti-goal guards: direct-play stream honors Range/HEAD and ignores transcode parameters; HLS/transcode routes do not spawn FFmpeg/processes; memory remains capped.
- Comparator canonicalizes only allowlisted volatile fields and explicitly listed accepted differences (reason codes such as `ANTI_TRANSCODE_QUERY`, `VOLATILE_ID`, `VERSION_HEADER`). Any unexpected status, body key/type, redirect, or mutation drift fails with a compact diff report.
- Capture mode of this harness feeds Tier 1 (normalized, reviewed fixtures). Live harness never commits raw captures directly.
- Resource proof in the same run: run Tektifin under a cgroup scope with `MemoryMax=128M`/`GOMEMLIMIT=48MiB` (or systemd-run equivalent), sample steady RSS and `memory.peak`, measure idle CPU over 5 minutes, and assert no FFmpeg/transcoder process is spawned. Record results in the release note; failures block the phase gate.

### 2.5 Test tiers at a glance

| Tier | Network | Dependencies | Runs where | Primary assertions |
|---|---|---|---|---|
| Tier 0 | none | Go stdlib + compact checked-in JSON | normal CI | route/method inventory, DTO tags/types, route-collision notes, documented status |
| Tier 1 | none | Go stdlib + checked-in normalized fixtures | normal CI | real 10.10.7 status/header/body key-type parity, negative auth/error cases |
| Tier 2 | loopback to two local servers | rootful Podman + pinned Jellyfin image | opt-in/manual/lab | stateful differential behavior, mutation workflows, anti-goal process/memory proof |

## 3. Phased roadmap

Each phase ends with: updated Tier 0 inventory, new Tier 1 captures for every changed operation, green `gofmt`/`go vet`/`make check-privacy`/`go test`/`go test -race -short`/cross-build, live RSS/CPU measurement, updated `jellyfin-api-versus.md` scoreboard, and a human-authored commit (no AI/tool attribution trailers).

### Phase 0 — Evidence, harness, and wire foundations (0 runtime cost)

| ID | Work | Acceptance criteria | Budget |
|---|---|---|---|
| **P0-1** | Check in compact 10.10.7 contract inventory + manifest (spec hash, image digest later, fixture hashes) and generator script; add Tier 0 tests tying route statuses/notes to the inventory | Fresh clone runs Tier 0 offline; status table and docs regenerate/verify; no network/module additions | 0 runtime; test data ≤500 KiB |
| **P0-2** | Build Tier 1 fixture schema/replay test scaffolding; capture first golden set for public/auth/system/info/QuickConnect/error cases using rootful Podman; record redaction manifest | Fixtures carry provenance; tests verify status/content-type/key sets; negative auth/error cases assert official 401/403/404/plain-text error semantics where applicable | 0 runtime; fixtures ≤2 MiB total |
| **P0-3** | Implement centralized wire error/response policy matching 10.10.7 exception mapping and production `text/plain` error body; add middleware-level auth test matrix (public routes, missing token, API key admin-role semantics, remote-access permission, parental schedule when present) | Tier 1 negative matrix passes; success responses unchanged where tests assert them; no new runtime dependency | <32 KiB code/RAM; no background work |
| **P0-4** | Implement opt-in Tier 2 differential harness skeleton (rootful Podman runner, loopback ports, cleanup trap, ID redaction map, allowlist reason codes, report artifact) | `JELLYFIN_DIFF=1 make test-differential` runs on a host with rootful Podman; default CI stays offline; cleanup verified; anti-goal process check works | Test-host only; Tektifin under test stays within phase caps |
| **P0-5** | Regenerate versus/roadmap docs from the compact inventory and add a doc consistency test/CI check | Docs cannot drift from checked-in status/inventory; historical parity banner links authoritative docs | 0 runtime |

### Phase 1 — Core client parity (0 scheduled open operations)

**Goal:** the Phase 1 route-flow target is met: **145 / 362 implemented** and zero open P1 route operations. P1-1 through P1-6 are complete; P1-7 remains cross-cutting query/DTO/body work on routes that are already implemented.

The P1-1 through P1-6 rows below retain their original scope and acceptance criteria as a completion record. Their earlier live Tier 2 differential passed 215 steps (200 exact matches, 15 documented divergences, zero unexpected differences). The current fixture expands to 10 scenarios/307 steps, including 92 P1-7 client cases. Its final-source live differential passed all 307 steps (257 exact matches, 50 documented divergences, zero unexpected differences/drift/stale entries), with 22,596 KiB peak RSS, no transcoder descendants, and successful cleanup.

| ID | Scope (original route ops) | Work and acceptance criteria | Frugality budget |
|---|---|---|---|
| **P1-1** | Users & policy (7): `POST /Users/Configuration` partial, `/Users/New` partial, `/Users/Password` partial, `/Users/{userId}/Policy` partial; `POST /Users`, `/Users/ForgotPassword`, `/Users/ForgotPassword/Pin` missing | Honor `userId` query semantics for `/Users/Password` and role rules; accept optional empty password on create; accept full `UpdateUserPassword`/`UserConfiguration`/`UserPolicy` fields, persisting policy/configuration without enabling transcode; implement legacy `POST /Users` and forgot-password/PIN flows matching official provider-disabled/status behavior; Tier 1 cases for admin/viewer/self and invalid role | +≤0.25 MiB steady; bounded rows; no background worker unless resets require bounded expiry (reuse session prune pattern); 0% idle |
| **P1-2** | Playlists & collections (8): `POST /Playlists`, `POST /Playlists/{playlistId}` partial; `GET /Playlists/{playlistId}`, 4 playlist-user endpoints, `POST /Collections` partial | Implement full `CreatePlaylistDto`/`UpdatePlaylistDto` fields (`Name`, `Ids`, `UserId`, `MediaType`, `Users`, `IsPublic`), `PlaylistDto` (`OpenAccess`, `Shares`, `ItemIds`), playlist user get/add/update/remove with owner/admin ACL, collection `parentId`/`isLocked` and `CollectionManagement` policy behavior, replace 204/shape mismatches per official; golden tests for user shares and ACL denial | +≤0.25 MiB steady; indexed joins/queries only; no per-playlist goroutines |
| **P1-3** | Playstate, ratings & intros (6): 3 `/PlayingItems/{itemId}` aliases missing; 2 `/UserItems/{itemId}/Rating` missing; `/Items/{itemId}/Intros` stub | Route all playing-item aliases through existing progress pipeline (idempotent 204, no duplicate watch history/scrobble/UserDataChanged), implement rating responses (`POST/DELETE` return `UserItemDataDto` like official), implement local Intro rows via existing segment/extras query rather than empty stub; Tier 1 matcher tests | +≤0.1 MiB; no extra timers |
| **P1-4** | Sessions, devices, tasks & system telemetry (16): `/Sessions/Capabilities` + `/Full` stubs; `POST /Sessions/Viewing`, `/Auth/Providers`, `/Auth/PasswordResetProviders`, `/Devices` partial + `/Devices/Info`/`Options` 3, `/ScheduledTasks` partial + 4 missing, `/System/Endpoint` partial, `/GetUtcTime` missing | Parse and store bounded capability fields per session, reflect in `SessionInfoDto.Capabilities`/`SupportedCommands`/`PlayableMediaTypes`; report viewing state; expose provider lists from configured providers (empty/disabled when absent); complete `DeviceInfoDto` fields + per-device options persistence and query filters; full `TaskInfo` fields from real library scan task and implement get/start/stop/triggers; compute `/System/Endpoint` from trusted-proxy client IP and LAN CIDRs; return UTC time; 204/JSON golden checks | +≤0.75 MiB steady (cap capability payload ≤4 KiB/session, bounded device options); task actions reuse scanner, no polling; idle 0% |
| **P1-5** | Images & user images (7): `/Items/{itemId}/Images/{imageType}/{imageIndex}` GET/POST/DELETE partial; `POST .../Index` missing; official `/UserImage` GET/POST/DELETE missing | Store/read/delete indexed image variants per item (`imageType` + `imageIndex`) with bounded disk files, implement reorder endpoint; route official `/UserImage` to same avatar store as legacy `/Users/{userId}/Images/*`; keep legacy aliases working; preserve ETag/304/Range; image transform route remains anti-goal | Disk-only image files (+bounded metadata); ≤4 MiB upload cap, no decode/resize RAM; +≤0.15 MiB jobs |
| **P1-6** | Filter, views & API keys (5): `/Items/Filters2` partial, `/UserViews/GroupingOptions` missing, `/Auth/Keys` GET/POST + `/Auth/Keys/{key}` DELETE missing | Add `QueryFilters` response (`Genres NameGuidPair[]`, `Tags string[]`) and full filtering params; expose real grouping options; implement API key list/create/revoke with admin auth and safe secret handling consistent with existing admin console (show secret only on create); golden tests for self/admin | +≤0.25 MiB; secrets/token rows bounded/existing sessions table; no new crypto deps (use existing stdlib) |
| **P1-7** | Query/DTO/body sweep on implemented routes | Expand `BaseItemDto` to 153 official keys and `MediaStream`/`MediaSourceInfo`/`SessionInfoDto`/`PlayerStateInfo`/`UserPolicy`/`UserConfiguration`/`UserDto` keys to schema sets, populating known values and null/zero placeholders for inert transcode fields; complete query handling for `/Items` (all non-anti-goal params), `/Search/Hints`, `/Genres`, `/Persons`, `/Studios`, `/Items/Latest`, `/UserItems/Resume`, `/UserViews`, `/Users`, `/Shows/NextUp`/Episodes/Seasons/Upcoming, theme routes; add `userId` target semantics where allowed; align missed body subsets for `/Items/{id}`, `/PlaybackInfo`, `/Sessions/Playing*`, `/UserItems/{id}/UserData`; verify with Tier 1 schema tests | +≤0.75 MiB steady; SQL query plans/indexes verified for new filters; no N+1; response payload gzip already bounded; stay under hard 128M |

### Phase 2 — Library/admin/media completeness (0 scheduled open operations)

**Goal:** close remaining core library management, metadata/images, subtitles, diagnostics, years/trailers and topology routes. Target after phase: **≥199 / 362 implemented**.

| ID | Scope (open ops) | Work and acceptance criteria | Frugality budget |
|---|---|---|---|
| **P2-1** | Library structure (7): `POST/DELETE /Library/VirtualFolders`, LibraryOptions, Name, Paths add/remove/update | Replace method-insensitive collisions with real admin mutations validated against configured paths; persistence is atomic (config/DB as authoritative source), scanner picks up changes without delete-on-error regression; Tier 1 covers 204/403 and round-trip; no arbitrary filesystem browsing | +≤0.5 MiB; writes config atomically; scanner reuse; no watcher goroutine |
| **P2-2** | Library events/options + items lifecycle (13): `/Items` DELETE missing; `/Items/{id}` DELETE partial; the 4 `/Library/Movies/{Added,Updated}` and `/Library/Series/{Added,Updated}` webhook routes; `/Libraries/AvailableOptions`, `/Library/PhysicalPaths`, `/Items/{id}/CriticReviews`, `/Years`, `/Years/{year}`, `/Trailers`, `/Trailers/{id}/Similar` | Route scanner webhooks safely (admin/auth, event broadcast, path resolution), implement media item delete with clear admin/ACL and file safety, library option/physical path read models from config, critic reviews/trailers/years queries using existing normalized facets; tests for ACL and no orphaned items | +≤0.25 MiB; SQL/index-backed; webhook work reuses existing scan queue, no new daemon |
| **P2-3** | Metadata editor, remote images & remote-search extras (8): `MetadataEditor`, `ContentType`, RemoteImages 3 (`Get`, `/Download`, `/Providers`), RemoteSearch BoxSet/Person/Trailer 3 | Implement schemas and admin-safe remote image provider listing/download into existing image cache with SSRF/size guards; metadata editor info; content type updates; remote search via existing metadata fetcher with provider fallbacks; Tier 1 schema/response checks | +≤0.25 MiB steady; image download capped/streamed (no unbounded buffer); request timeouts reuse existing fetcher |
| **P2-4** | Video/version + themes/subtitles/artwork (21): `MergeVersions`, `AdditionalParts`, `DeleteAlternateSources`; `ThemeMedia` partial, `ThemeVideos` stub; `Subtitle` upload/delete/provider 3 missing + stream trimming/query 2 partial; `Branding/Css` + `Css.css` stubs; `Branding/Splashscreen` 3; entity images Genres/Persons/Studios 6 | Scan/query theme videos into real ThemeMedia results incl. `OwnerId` and query sorting; implement sidecar subtitle upload/delete and pure-Go start/end trimming without ffmpeg/embedded extraction; serve/configure CSS with official-compatible 204 when empty and splashscreen CRUD with size caps; expose entity images from existing image cache; merge/alternate source operations update SQLite safely; golden tests | +≤0.5 MiB steady; disk for theme/splash assets only; subtitle trimming streamed/bounded; no transcoding |
| **P2-5** | Diagnostics & bitrate test (5): System Logs 2, ActivityLog, ClientLog, Playback/BitrateTest | Serve capped, path-safe log/activity views to admins, accept bounded client logs, return fixed-size bitrate test bytes; no log retention explosion; tests for path traversal/size limits | +≤0.1 MiB; fixed response sizes, existing filesystem caps |
| **P2-6** | Cross-cutting polish (0 additional route gaps) | Ensure all P2 routes are method-aware (no collisions), ETags/304/Range/content-type parity, add golden coverage for 204/empty responses, update notes to remove stale "stub/partial" flags | no new jobs; disk-only assets |

### Phase 3 — Remote control & long-tail compatibility (0 scheduled open operations)

**Goal:** support Jellyfin remote-control and niche compatibility routes without adding heavy runtime. Target after phase: **≥212 / 362 implemented**.

| ID | Scope (13 ops) | Work and acceptance criteria | Frugality budget |
|---|---|---|---|
| **P3-1** | Session remote control (9): `/Sessions/{sessionId}/Command` (2), Message, Playing (2), System/{command}, User add/remove (2), Viewing | Implement bounded per-session command queue/state derived from existing active sessions and WebSocket hub; admin/owner rules; commands apply only direct-play-safe operations (pause/stop/seek metadata, no transcode); queue TTL ≤30s and max entries cap; golden tests for auth/404/204 | +≤0.3 MiB; lazy cleanup on request/WS disconnect (no polling loop); idle 0% |
| **P3-2** | Fallback fonts (2): `/FallbackFont/Fonts`, `/FallbackFont/Fonts/{name}` | Serve only from an explicitly configured local font directory with path-safe lookup and extensions; default empty list when unconfigured (no bundled font payload); content-type/range/304 tests | 0 disk by default; streamed file serving; +≤0.05 MiB |
| **P3-3** | `GET /Tmdb/ClientConfiguration` (1) | Return schema-matching static image configuration when enabled; no per-request outbound calls (cache static config); document optional TMDB key behavior; golden schema check | +≤0.05 MiB; no goroutine/timer |
| **P3-4** | `GET /Videos/{videoId}/{mediaSourceId}/Attachments/{index}` (1) | Serve pre-probed/pre-extracted attachment sidecars only, with index ACL/path safety; absent attachments return 404; no container re-demuxing or ffmpeg | streamed bytes; +≤0.05 MiB |

### Phase 4 — SyncPlay (0 scheduled open operations)

**Goal:** implement Jellyfin SyncPlay group state over existing `/socket` without persistence or transcoding. Target after phase: **≥233 / 362 implemented** (the ceiling inside the frugal scope before deferred/anti-goal surfaces).

| ID | Scope (21 ops) | Work and acceptance criteria | Frugality budget |
|---|---|---|---|
| **P4-1** | All `/SyncPlay/*` endpoints: groups list/new/join/leave, ready/buffering/ping, play/pause/unpause/stop/seek, next/previous/set playlist item/queue/remove/move, set new queue, repeat/shuffle, set ignore wait | Implement bounded in-memory room state machines with owner/member auth, queue ordering and playstate broadcasts over existing WebSocket hub; idle rooms evict after inactivity; deterministic Tier 1 capture replay + Tier 2 multi-client two-user scenario; no DB writes required unless promoted; explicit 404/403 behavior for unknown/expired groups | +≤1 MiB steady hard cap; max rooms/clients/queue entries documented and enforced; evict idle rooms; 0% idle CPU (event-driven only, no polling) |

<!-- BEGIN GENERATED:roadmap-deferred -->
## 4. Deferred optional Media module (28 open operations)

These are currently **out of product scope** (matching historical parity P3-10: Audio/Music & Books optional future). They are not required for the frugal direct-play Movies/TV target and stay missing/stub until promoted.

| Surface | Open operations | Examples |
|---|---|---|
| Artists/MusicGenres | 5 missing + 1 stub | `/Artists`, `/Artists/AlbumArtists`, `/Artists/{name}`, `/MusicGenres/{genreName}`, and genre images; `/MusicGenres` stays empty stub |
| InstantMix | 8 missing | album/artist/item/musicgenre/playlist/song InstantMix routes |
| Lyrics | 6 missing | local lyrics get/upload/delete, remote search/download/provider |
| Music/Book remote search + images/similar | 8 missing | `/Items/RemoteSearch/Book`, MusicAlbum/MusicArtist/MusicVideo; album/artist Similar; artist/musicgenre images |

**Promotion criteria:** explicit product decision to index music/books; SQLite schema/facet updates with live RSS ≤128M proof; scan I/O bounded; Tier 1 contract fixtures for the promoted slice. Do not partially implement mix/lyrics endpoints without library backing.
<!-- END GENERATED:roadmap-deferred -->

<!-- BEGIN GENERATED:roadmap-anti-goals -->
## 5. Explicit anti-goals (101 open operations)

| Anti-goal family | Operations | Count | Rationale and accepted behavior |
|---|---|---|---|
| Live TV / tuners / DVR / live streams | LiveTv 41 (39 missing + 2 stub) + `/LiveStreams/Open`, `/LiveStreams/Close` 2 | 43 | Background tuner discovery/muxing/recording, external tvheadend/HDHomeRun/IPTV I/O and FFmpeg; outside direct-play VOD and would add long-running network/CPU/disk activity. Accepted behavior: `/LiveTv/Info` returns disabled, `/LiveTv/Channels` empty QueryResult. |
| Transcoding / HLS / adaptive audio | DynamicHls 7 + HlsSegment 5 (4 missing + 1 stub) + `/Audio/{itemId}/universal` 1 + subtitle `subtitles.m3u8` 1 | 14 | FFmpeg transcoding/remuxing, segment generation, bitrate ladders and HLS subtitle playlists violate zero-FFmpeg, ~0% idle CPU and 128 MiB memory cap. Accepted behavior: direct-play only; `/Videos/ActiveEncodings` is a no-op 204. |
| On-the-fly image resizing | Long image transform route `/Items/{itemId}/Images/{imageType}/{imageIndex}/{tag}/{format}/{maxWidth}/{maxHeight}/{percentPlayed}/{unplayedCount}` | 1 | Server-side image decode/resize/cache CPU + RAM spikes; serve original bytes with ETag/304, let clients scale. Route currently returns original bytes (partial) and stays accepted. |
| Plugins, packages, channels, dashboard UI | Plugins 9 + Package 6 + Channels 5 + Dashboard 2 | 22 | .NET plugin execution, dynamic package installation, channel plugin fetches and web configuration pages break single static Go binary and introduce unbounded code/I/O. Accepted behavior: `/Plugins` returns `[]`; plugin management remains absent. |
| Startup wizard, filesystem browser, remote config API | Startup 7 + Environment 6 + Configuration 5 | 18 | Tektifin deployment is declarative `config.yml` plus `tekt` CLI; remote filesystem enumeration and arbitrary server configuration writes widen attack surface and add no direct-play client value (nor a maintenance burden worth carrying). |
| Process lifecycle / Wake-on-LAN | `/System/Restart`, `/System/Shutdown`, `/System/WakeOnLanInfo` | 3 | Service lifecycle belongs to systemd/rootful Podman; Wake-on-LAN needs privileged network control. |

These operations remain missing/stub/partial by design. For client compatibility, stubs that answer discovery probes stay `/LiveTv/Info` disabled, `/LiveTv/Channels` empty, `/Plugins` `[]`, and `/Videos/ActiveEncodings` a no-op 204. Session capabilities are separate P1 work: they store bounded client capability metadata only and never enable transcoding.
<!-- END GENERATED:roadmap-anti-goals -->

<!-- BEGIN GENERATED:roadmap-ledger -->
## 6. Full disposition ledger by official tag (all 60 tags, 362 operations)

Every operation is accounted for: implemented (233), Phase 1 (0), Phase 2 (0), Phase 3 (0), Phase 4 (0), anti-goal (101), or deferred Music/Books (28).

| Tag | Total | Implemented | Open | Disposition of open operations |
|---|---|---|---|---|
| ActivityLog | 1 | 1 | 0 | complete / no route gaps |
| ApiKey | 3 | 3 | 0 | complete / no route gaps |
| Artists | 3 | 0 | 3 | Deferred music/books 3 |
| Audio | 2 | 2 | 0 | complete / no route gaps |
| Branding | 3 | 3 | 0 | complete / no route gaps |
| Channels | 5 | 0 | 5 | Anti-goal 5 |
| ClientLog | 1 | 1 | 0 | complete / no route gaps |
| Collection | 3 | 3 | 0 | complete / no route gaps |
| Configuration | 5 | 0 | 5 | Anti-goal 5 |
| Dashboard | 2 | 0 | 2 | Anti-goal 2 |
| Devices | 5 | 5 | 0 | complete / no route gaps |
| DisplayPreferences | 2 | 2 | 0 | complete / no route gaps |
| DynamicHls | 7 | 0 | 7 | Anti-goal 7 |
| Environment | 6 | 0 | 6 | Anti-goal 6 |
| Filter | 2 | 2 | 0 | complete / no route gaps |
| Genres | 2 | 2 | 0 | complete / no route gaps |
| HlsSegment | 5 | 0 | 5 | Anti-goal 5 |
| Image | 24 | 20 | 4 | Anti-goal 1, Deferred music/books 3 |
| InstantMix | 8 | 0 | 8 | Deferred music/books 8 |
| ItemLookup | 11 | 7 | 4 | Deferred music/books 4 |
| ItemRefresh | 1 | 1 | 0 | complete / no route gaps |
| ItemUpdate | 3 | 3 | 0 | complete / no route gaps |
| Items | 4 | 4 | 0 | complete / no route gaps |
| Library | 25 | 23 | 2 | Deferred music/books 2 |
| LibraryStructure | 8 | 8 | 0 | complete / no route gaps |
| LiveTv | 41 | 0 | 41 | Anti-goal 41 |
| Localization | 4 | 4 | 0 | complete / no route gaps |
| Lyrics | 6 | 0 | 6 | Deferred music/books 6 |
| MediaInfo | 5 | 3 | 2 | Anti-goal 2 |
| MediaSegments | 1 | 1 | 0 | complete / no route gaps |
| Movies | 1 | 1 | 0 | complete / no route gaps |
| MusicGenres | 2 | 0 | 2 | Deferred music/books 2 |
| Package | 6 | 0 | 6 | Anti-goal 6 |
| Persons | 2 | 2 | 0 | complete / no route gaps |
| Playlists | 11 | 11 | 0 | complete / no route gaps |
| Playstate | 9 | 9 | 0 | complete / no route gaps |
| Plugins | 9 | 0 | 9 | Anti-goal 9 |
| QuickConnect | 4 | 4 | 0 | complete / no route gaps |
| RemoteImage | 3 | 3 | 0 | complete / no route gaps |
| ScheduledTasks | 5 | 5 | 0 | complete / no route gaps |
| Search | 1 | 1 | 0 | complete / no route gaps |
| Session | 16 | 16 | 0 | complete / no route gaps |
| Startup | 7 | 0 | 7 | Anti-goal 7 |
| Studios | 2 | 2 | 0 | complete / no route gaps |
| Subtitle | 10 | 9 | 1 | Anti-goal 1 |
| Suggestions | 1 | 1 | 0 | complete / no route gaps |
| SyncPlay | 21 | 21 | 0 | complete / no route gaps |
| System | 10 | 7 | 3 | Anti-goal 3 |
| TimeSync | 1 | 1 | 0 | complete / no route gaps |
| Tmdb | 1 | 1 | 0 | complete / no route gaps |
| Trailers | 1 | 1 | 0 | complete / no route gaps |
| Trickplay | 2 | 2 | 0 | complete / no route gaps |
| TvShows | 4 | 4 | 0 | complete / no route gaps |
| UniversalAudio | 1 | 0 | 1 | Anti-goal 1 |
| User | 14 | 14 | 0 | complete / no route gaps |
| UserLibrary | 10 | 10 | 0 | complete / no route gaps |
| UserViews | 2 | 2 | 0 | complete / no route gaps |
| VideoAttachments | 1 | 1 | 0 | complete / no route gaps |
| Videos | 5 | 5 | 0 | complete / no route gaps |
| Years | 2 | 2 | 0 | complete / no route gaps |
<!-- END GENERATED:roadmap-ledger -->

## 7. Frugality and release gates

| Gate | Requirement | How proven |
|---|---|---|
| Build purity | `CGO_ENABLED=0` static single binary; no FFmpeg; direct deps stay at the existing 3 unless approved | `make`/CI cross-build, `go list -m all`, `ldd`/binary check, `go test ./...` and `-race -short` |
| Privacy | No personal hosts/IPs/tokens/fixture artifacts | `make check-privacy`; fixture manifest review |
| Memory | Steady RSS target ≤35 MiB after all phases (14–29 MiB baseline), hard cgroup cap 128 MiB, `GOMEMLIMIT=48MiB` | systemd/cgroup `memory.peak` + sampled RSS under workload; phase budgets cumulative ≤+6 MiB; fail gate if peak touches cap |
| CPU | ~0% idle CPU; no polling loops/background transcoders | 5-minute idle sample; process check for forbidden workers; code review of goroutines/timers |
| Disk | Bounded image/theme assets, atomic config writes, no test media committed | scripted size caps + fixture manifest (≤2 MiB checked-in JSON) |
| API truth | Status changes only with Tier 1 replay (and Tier 2 for stateful changes); docs regenerated | CI Tier 0/1 + doc checker; opt-in Tier 2 report attached to phase completion |
| Process | Rootful Podman only for official Jellyfin; human-only commit messages | `sudo podman` in harness scripts; git log/commit hook review (no AI/tool trailers) |

Each phase promotion also requires a short live resource proof (steady RSS, peak under `MemoryMax=128M`, idle CPU sample) and an updated scoreboard in [jellyfin-api-versus.md](jellyfin-api-versus.md). Infrastructure/network/port/container changes are out of scope for this documentation roadmap; if implementation later alters fleet topology, update the masterplan network/cheat-sheet docs under the fleet policy as a separate step.

## 8. Reconciliation with historical parity docs

`docs/jellyfin-parity.md` is the historical P0–P4 capability checklist last tallied for `tekt 1.6.2` ("44 of 46 items"). That tally measures checklist items, not Jellyfin operations: several items marked complete are satisfied by partial/stub routes (for example ThemeMedia/ThemeVideos, image variants, user policy subsets), and it does not enumerate the 204 missing OpenAPI operations. It is retained as history with a banner pointing here and to the versus audit; this roadmap and the versus audit are authoritative for route status, whereas the audit's status counts remain the single source of truth for progress.
