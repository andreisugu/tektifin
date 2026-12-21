# Tektifin vs Jellyfin 10.10.7 — API Surface Audit

> **Snapshot:** 2026-12-18 · **Code baseline:** `Tektifin` repository at commit `4ec74ca` (working tree unmodified before these docs) · **Contract baseline:** Jellyfin **10.10.7**, matching `ServerVersion = "10.10.7"` in `internal/jellyfin/dto.go`.
>
> **Companion documents:** [Phased roadmap & real-test strategy](jellyfin-api-roadmap.md) · [Historical parity checklist](jellyfin-parity.md) (kept as a milestone log, not a route-level audit).

## 1. Executive summary

<!-- BEGIN GENERATED:versus-executive-summary -->
Tektifin implements a frugal, direct-play subset of Jellyfin's HTTP API. This audit compares **every operation in the official Jellyfin 10.10.7 OpenAPI document** against the dispatch and handler code in `internal/jellyfin/` (plus the controller-only wire surface and DTO/body shapes).

| Status | Operations | Share of 362 | Meaning |
|---|---:|---:|---|
| **implemented** | 233 | 64.4% | Method + path dispatched; primary flow works within direct-play scope. Query/DTO/body omissions are recorded in notes. |
| **partial** | 1 | 0.3% | Route is dispatched, but a material operation, shape, or request-semantics gap exists. |
| **stub** | 5 | 1.4% | Fixed empty/no-op response without real backing behavior. |
| **missing** | 123 | 34.0% | Operation is absent, or a wrong branch/path collision intercepts it without implementing the operation. |
| **Touched (implemented + partial + stub)** | **239** | **66.0%** | Anything that responds on the official operation's route/method. |

**Headline findings**

- The OpenAPI surface is **309 paths and 362 standard operations** (201 GET, 129 POST, 32 DELETE; 20 HEAD operations excluded). The real core controller surface has **396 non-HEAD route-method pairs**: **35 controller-only routes** plus **1 spec-only operation** (`GET /Tmdb/ClientConfiguration` from the bundled TMDb provider controller) relative to the spec.
- **233 operations are implemented cleanly enough to count as `implemented`**, but **201 of those carry notes** for query, DTO, body, direct-play, or pre-generated-only limitations. The headline percentage is therefore a **route-flow score, not a full I/O contract score**.
- The biggest wire-shape debt is schema breadth: `BaseItemDto` covers **56 / 153** official fields, `MediaStream` **34 / 63**, `MediaSourceInfo` **33 / 45**, `SessionInfoDto` **29 / 29**, and `UserPolicy` **43 / 43**.
- Query-parameter debt is concentrated in a few high-fanout operations: `GET /Items` has **86** official query params, and the top 20 operations account for 895 of the 1,665 query params (53.8%), while the four direct-play stream routes expose **48–51** each. The stream handlers intentionally accept direct-play only.
- **1 partial** and **5 stub** operations remain in library/item lifecycle, image transforms, themes, subtitles, branding, and explicit discovery/no-op surfaces. **1** missing operations have an exact collision/shadowing explanation rather than a plain 404.
- **101 open operations are explicit frugality/product anti-goals** (Live TV, transcoding/HLS, plugin/package runtime, web startup wizard/filesystem browser/remote config, server-side image resizing, process lifecycle), and **28** belong to the deferred optional Music/Books module. The roadmap accounts for all **129 non-implemented operations** (`1 partial + 5 stub + 123 missing`).
<!-- END GENERATED:versus-executive-summary -->

## 2. Baseline, provenance, and method

### 2.1 Official artifacts

| Artifact | Identity | SHA-256 | Used for |
|---|---|---|---|
| Official Jellyfin 10.10.7 OpenAPI (`spec-20250515174440.json`) | OpenAPI 3.0.1; `info.version = 10.10.7`; `x-jellyfin-version = 10.10.7`; 309 paths; 362 operations; 340 component schemas; 60 operation tags | `ac915696049d5c5466444b1c00c1906f7d02a54f90e6a7ba117fa7bc99332664` | Authoritative 362-operation scoreboard and DTO/query/body counts |
| Jellyfin 10.10.7 controller sources (60 `Jellyfin.Api` controller files + bundled TMDb provider controller) | 396 non-HEAD core controller route-method pairs (215 GET, 143 POST, 38 DELETE) | n/a (source tree) | Real wire aliases, route-only behavior, auth policy attributes |
| Upstream 10.10.7 middleware/auth sources (`ExceptionMiddleware`, `CustomAuthenticationHandler`, `DefaultAuthorizationHandler`, `Startup`, `BaseUrlRedirectionMiddleware`) | Source excerpts inspected in the audit workspace | n/a | Error mapping, auth flow, public-route policy |
| Adjacent Jellyfin 12.4.0 OpenAPI (`openapi.json`) | OpenAPI 3.0.4; 294 paths; 346 operations; 357 schemas | `02a6064916b7e08f1f1d8d7ffc1fb1c7623df0e378729fcd7fd353766868036e` | Forward-looking delta note only, never counted in the 10.10.7 score |

**10.10.7 → 12.4.0 delta note (not part of the score):** 12.4.0 adds 8 operations (`GET /Backup`, `POST /Backup/Create`, `GET /Backup/Manifest`, `POST /Backup/Restore`, `GET /Items/{itemId}/Collections`, `GET /SyncPlay/{id}`, `POST /System/Configuration/Branding`, `GET /System/Info/Storage`) and removes 24 (mostly legacy HLS/audio, Live TV grouping/recording helpers, and other moved/removed routes). Tektifin's `/System/Info/Storage` is already a forward-compatible custom route; that does not change the 10.10.7 count.

### 2.2 Three surfaces, kept separate

1. **Official OpenAPI surface (scorecard):** 362 standard operations across 309 paths. `HEAD` operations (20 in the spec) are excluded from the status tally and noted separately where image/streaming `HEAD` works. There are no `PUT` or `PATCH` operations in 10.10.7.
2. **Real core controller surface:** 396 non-HEAD route-method pairs. 361 overlap the OpenAPI surface; **35 are controller-only** (listed in [Appendix B](#appendix-b-controller-only-routes-35)); one spec operation (`GET /Tmdb/ClientConfiguration`) lives in the bundled TMDb provider plugin controller rather than the core controller extraction. Controller-only routes are assessed in their own table and do not inflate the 362-operation score.
3. **Tektifin wire surface:** a single `http.Handler` dispatch switch in `internal/jellyfin/handlers.go` plus helper routes in `parity.go`/`playback.go`, route matching case-insensitively with trailing-slash trimming and `/jellyfin/` and `/emby/` prefix stripping. Non-Jellyfin routes such as `/healthz`, `/socket`, and custom aliases are listed in [Appendix C](#appendix-c-non-spec-and-extra-routes); embedded `/` Web UI and `/admin` console routes are outside this API audit.

### 2.3 Scoring rubric and limits

- **implemented** = the exact method + path shape is dispatched and the primary flow works. Optional query omissions, incomplete DTO field coverage, optional request-body subsets, and anti-goal transcoding query parameters are recorded as notes; they do **not** silently become partial.
- **partial** = a material operation/response-shape/request-semantics gap remains (for example ignoring `imageIndex`, returning legacy `QueryFiltersLegacy` for `Filters2`, omitting playlist sharing fields, or ignoring stream/subtitle trim parameters).
- **stub** = fixed empty/false/no-op response with no real backing behavior (`[]`, empty QueryResult, `IsEnabled=false`, empty CSS, no-op 204).
- **missing** = no conforming operation. If another branch intercepts the request (for example `POST /Library/VirtualFolders` hitting the GET list branch), the reason is recorded in the note.
- **Route status is not weighted by client popularity.** JSON key sets/types are compared structurally from DTO struct tags in `internal/jellyfin/` against OpenAPI component schemas. Nullability, enum values, etag/header behavior, and serializer omission rules require the real wire tests described in the roadmap; source/static evidence alone is explicitly not treated as a substitute.

## 3. Scorecard

### 3.1 By HTTP method

<!-- BEGIN GENERATED:versus-method-table -->
| Method | Operations | Implemented | Partial | Stub | Missing | Implemented % |
|---|---|---|---|---|---|---|
| GET | 201 | 114 | 1 | 4 | 82 | 56.7% |
| POST | 129 | 97 | 0 | 0 | 32 | 75.2% |
| DELETE | 32 | 22 | 0 | 1 | 9 | 68.8% |
<!-- END GENERATED:versus-method-table -->

### 3.2 By tag (all 60 official tags)

<!-- BEGIN GENERATED:versus-tag-table -->
| Tag | Total | Impl | Partial | Stub | Missing | Impl % |
|---|---|---|---|---|---|---|
| LiveTv | 41 | 0 | 0 | 2 | 39 | 0.0% |
| Library | 25 | 23 | 0 | 0 | 2 | 92.0% |
| Image | 24 | 20 | 1 | 0 | 3 | 83.3% |
| SyncPlay | 21 | 21 | 0 | 0 | 0 | 100.0% |
| Session | 16 | 16 | 0 | 0 | 0 | 100.0% |
| User | 14 | 14 | 0 | 0 | 0 | 100.0% |
| ItemLookup | 11 | 7 | 0 | 0 | 4 | 63.6% |
| Playlists | 11 | 11 | 0 | 0 | 0 | 100.0% |
| Subtitle | 10 | 9 | 0 | 0 | 1 | 90.0% |
| System | 10 | 7 | 0 | 0 | 3 | 70.0% |
| UserLibrary | 10 | 10 | 0 | 0 | 0 | 100.0% |
| Playstate | 9 | 9 | 0 | 0 | 0 | 100.0% |
| Plugins | 9 | 0 | 0 | 1 | 8 | 0.0% |
| InstantMix | 8 | 0 | 0 | 0 | 8 | 0.0% |
| LibraryStructure | 8 | 8 | 0 | 0 | 0 | 100.0% |
| DynamicHls | 7 | 0 | 0 | 0 | 7 | 0.0% |
| Startup | 7 | 0 | 0 | 0 | 7 | 0.0% |
| Environment | 6 | 0 | 0 | 0 | 6 | 0.0% |
| Lyrics | 6 | 0 | 0 | 0 | 6 | 0.0% |
| Package | 6 | 0 | 0 | 0 | 6 | 0.0% |
| Channels | 5 | 0 | 0 | 0 | 5 | 0.0% |
| Configuration | 5 | 0 | 0 | 0 | 5 | 0.0% |
| Devices | 5 | 5 | 0 | 0 | 0 | 100.0% |
| HlsSegment | 5 | 0 | 0 | 1 | 4 | 0.0% |
| MediaInfo | 5 | 3 | 0 | 0 | 2 | 60.0% |
| ScheduledTasks | 5 | 5 | 0 | 0 | 0 | 100.0% |
| Videos | 5 | 5 | 0 | 0 | 0 | 100.0% |
| Items | 4 | 4 | 0 | 0 | 0 | 100.0% |
| Localization | 4 | 4 | 0 | 0 | 0 | 100.0% |
| QuickConnect | 4 | 4 | 0 | 0 | 0 | 100.0% |
| TvShows | 4 | 4 | 0 | 0 | 0 | 100.0% |
| ApiKey | 3 | 3 | 0 | 0 | 0 | 100.0% |
| Artists | 3 | 0 | 0 | 0 | 3 | 0.0% |
| Branding | 3 | 3 | 0 | 0 | 0 | 100.0% |
| Collection | 3 | 3 | 0 | 0 | 0 | 100.0% |
| ItemUpdate | 3 | 3 | 0 | 0 | 0 | 100.0% |
| RemoteImage | 3 | 3 | 0 | 0 | 0 | 100.0% |
| Audio | 2 | 2 | 0 | 0 | 0 | 100.0% |
| Dashboard | 2 | 0 | 0 | 0 | 2 | 0.0% |
| DisplayPreferences | 2 | 2 | 0 | 0 | 0 | 100.0% |
| Filter | 2 | 2 | 0 | 0 | 0 | 100.0% |
| Genres | 2 | 2 | 0 | 0 | 0 | 100.0% |
| MusicGenres | 2 | 0 | 0 | 1 | 1 | 0.0% |
| Persons | 2 | 2 | 0 | 0 | 0 | 100.0% |
| Studios | 2 | 2 | 0 | 0 | 0 | 100.0% |
| Trickplay | 2 | 2 | 0 | 0 | 0 | 100.0% |
| UserViews | 2 | 2 | 0 | 0 | 0 | 100.0% |
| Years | 2 | 2 | 0 | 0 | 0 | 100.0% |
| ActivityLog | 1 | 1 | 0 | 0 | 0 | 100.0% |
| ClientLog | 1 | 1 | 0 | 0 | 0 | 100.0% |
| ItemRefresh | 1 | 1 | 0 | 0 | 0 | 100.0% |
| MediaSegments | 1 | 1 | 0 | 0 | 0 | 100.0% |
| Movies | 1 | 1 | 0 | 0 | 0 | 100.0% |
| Search | 1 | 1 | 0 | 0 | 0 | 100.0% |
| Suggestions | 1 | 1 | 0 | 0 | 0 | 100.0% |
| TimeSync | 1 | 1 | 0 | 0 | 0 | 100.0% |
| Tmdb | 1 | 1 | 0 | 0 | 0 | 100.0% |
| Trailers | 1 | 1 | 0 | 0 | 0 | 100.0% |
| UniversalAudio | 1 | 0 | 0 | 0 | 1 | 0.0% |
| VideoAttachments | 1 | 1 | 0 | 0 | 0 | 100.0% |
<!-- END GENERATED:versus-tag-table -->

<!-- BEGIN GENERATED:versus-partial-table -->
### 3.3 Partial operations (1)

| Method | Path | Tag | Material gap |
|---|---|---|---|
| GET | `/Items/{itemId}/Images/{imageType}/{imageIndex}/{tag}/{format}/{maxWidth}/{maxHeight}/{percentPlayed}/{unplayedCount}` | Image | returns original bytes; ignores imageIndex/tag/format/resize/percent |
<!-- END GENERATED:versus-partial-table -->

<!-- BEGIN GENERATED:versus-stub-table -->
### 3.4 Stub operations (5)

| Method | Path | Tag | Fixed/stub behavior |
|---|---|---|---|
| GET | `/LiveTv/Channels` | LiveTv | always empty QueryResult |
| GET | `/LiveTv/Info` | LiveTv | always IsEnabled=false |
| GET | `/MusicGenres` | MusicGenres | always empty QueryResult |
| GET | `/Plugins` | Plugins | always [] |
| DELETE | `/Videos/ActiveEncodings` | HlsSegment | no-op 204; ignores query/body |
<!-- END GENERATED:versus-stub-table -->

### 3.5 Missing operations whose route is shadowed or otherwise notable

<!-- BEGIN GENERATED:versus-missing-reason-table -->
| Method | Path | Why it is missing rather than a working method |
|---|---|---|
| GET | `/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/subtitles.m3u8` | 6-segment subtitle branch reaches text handler with m3u8 ext; no HLS playlist |
<!-- END GENERATED:versus-missing-reason-table -->

<!-- BEGIN GENERATED:versus-interpretive-cautions -->
### 3.6 Interpretive cautions

- 201 of the 233 implemented operations have notes; only 32 are clean of documented caveats. Expansion of DTO fields/query params can improve many of them without changing route count.
- Some operations are deliberately limited by the **zero-transcode anti-goal** (`/Videos/.../stream*`, `/Audio/.../stream*`, trickplay generation, direct-play only). They count as implemented because the route and direct-play flow work; their ignored transcode/resize/start-position parameters are called out in notes and in [§4.7](#47-streaming-subtitles-themes-and-images).
- The official code has controller-only routes that real clients do call (for example `/Users/{userId}/Items/{itemId}/UserData` and `/Users/{userId}/Items/{itemId}/Rating`). Tektifin's support for those aliases varies even where the OpenAPI path is present or absent; [Appendix B](#appendix-b-controller-only-routes-35) prevents the OpenAPI-only view from hiding that.
<!-- END GENERATED:versus-interpretive-cautions -->

## 4. Detailed comparison

### 4.1 Routing and method behavior

- **Case/trailing slash/prefix behavior:** Tektifin folds path case and trims trailing `/`; it strips `/jellyfin/` and `/emby/` prefixes before public/auth dispatch. This is a compatibility convenience, not an OpenAPI path shape.
- **Method-aware vs method-insensitive branches:** many Tektifin branches check only the lowercase trimmed path, not the method. Some are harmless (the official route is GET-only), but several directly collide with official non-GET operations:
  - `DELETE /Items` is swallowed by the `GET /Items` query branch and returns a 200 item query instead of deleting (`missing`).
  - `POST /Library/VirtualFolders` and `DELETE /Library/VirtualFolders` hit the folder-list branch and return a 200 folder list instead of mutating (`missing`).
  - `GET /Playlists/{playlistId}` has no branch beside `POST`, so it returns 404 (`missing`).
  - `POST /Items/{itemId}/Images/{imageType}/{imageIndex}/Index` is swallowed by the broad `len >= 4` admin upload branch and overwrites the type image instead of reordering (`missing`, shadowed).
  - `GET /Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/subtitles.m3u8` is matched by `isSubtitleRoute` (last segment contains `.`, `lowSegs[3] == "subtitles"`) and reaches the text-sidecar handler with extension `m3u8`; no HLS subtitle playlist is produced (`missing`).
- **Alias families:** official user-scoped legacy routes under `/Users/{userId}/Images/*`, `/Users/{userId}/Items/*`, `/Users/{userId}/FavoriteItems/*`, `/Users/{userId}/PlayedItems/*` are not uniformly equivalent to the OpenAPI paths. Tektifin routes some to the same handler and ignores the path `userId` (caller state only); user images always target `Primary`; ratings and playing-item aliases are absent. See [Appendix B](#appendix-b-controller-only-routes-35).

### 4.2 Public routes, authentication, and authorization

**Official behavior (10.10.7 source):**

- `CustomAuthenticationHandler` calls the auth service, returns `NoResult` when no token is present, treats an `AuthenticationException` as no result, and turns `SecurityException` into a failed authentication. A non-API-key administrator and **any API key** get the administrator role; ordinary users get the user role.
- Token extraction accepts `Authorization` / `X-Emby-Authorization` MediaBrowser parameters, `X-Emby-Token`, `X-MediaBrowser-Token`, and query `ApiKey` / `api_key` / `Token` / `token`.
- `DefaultAuthorizationHandler` allows API keys without restriction. For user tokens it enforces remote-access permission (before the admin shortcut), lets administrators bypass parental schedules, and checks parental schedules for non-admins when the requirement asks for `ValidateParentalSchedule`. Missing user IDs throw a resource-not-found error. Admin/elevated/collection-management are policy attributes on controllers rather than one blanket admin check.
- Anonymous routes include `/System/Info/Public`, `/System/Ping` (any method, JSON string `"Jellyfin Server"`), `/Branding/Configuration`, `/Branding/Css*`, `/QuickConnect/Enabled`, `/QuickConnect/Initiate` (GET/POST), `/QuickConnect/Connect` (GET), `/Users/Public`, `/Users/AuthenticateByName`, `/Users/AuthenticateWithQuickConnect`, `/Users/ForgotPassword` (POST), `/Users/ForgotPassword/Pin` (POST), anonymous item-image reads (GET/HEAD), and anonymous user-image reads (GET).

**Tektifin behavior (P0-3):**

- Public switch admits `/healthz`, `/System/Info/Public`, `/System/Ping` (any method), `/Branding/Configuration`, `/Branding/Css` and `/Branding/Css.css`, `/QuickConnect/Enabled`, `/QuickConnect/Initiate` (GET/POST), `/QuickConnect/Connect` (GET), `/Users/AuthenticateWithQuickConnect`, `/Users/Public`, `/Users/AuthenticateByName`, `/Users/ForgotPassword` (POST), `/Users/ForgotPassword/Pin` (POST), item image GET/HEAD, and user image GET.
- Every other request is resolved through `store.LookupSession(cm.Token)` after token extraction; missing/unknown token returns the empty ASP.NET-style `401` authentication challenge (no body/content-type) before dispatch. `ParseMediaBrowserAuth` recognizes the same header/query locations as official Jellyfin, including query `ApiKey`, `api_key`, `Token`, and `token`.
- **API keys:** sessions flagged `IsAPIKey` receive the Administrator role for that request and bypass remote-access and parental-schedule restrictions, matching `CustomAuthenticationHandler`/`DefaultAuthorizationHandler`; the linked store account remains non-admin when resolved directly.
- **Remote access and parental schedules:** `EnableRemoteAccess` (default true) and `AccessSchedules` are persisted on users (migrated columns). Login enforces remote-access permission and schedules (`SecurityException` -> 403 production body); token middleware rejects remote users without `EnableRemoteAccess` with the empty policy 403 and enforces non-admin schedules in local server time (inclusive start/end, `Sunday`..`Saturday`/`Everyday`/`Weekday`/`Weekend`). Admins bypass schedules after authentication, API keys bypass both, and `IgnoreParentalControl` routes (`GET /Users/{userId}`, `GET /System/Info`) skip schedule checks. `POST /Users/{userId}/Policy` persists the full 43-field `UserPolicy` (including `AccessSchedules` and policy extras); transcode capability flags are stored inertly and never enable FFmpeg.
- Authorization for other capabilities remains handler-local: admin checks (`u.IsAdmin`), ownership checks, and per-item library/parental-rating checks via `canAccessItem`. This is why several admin/collection semantics still differ (for example `/Collections` is hard admin-only rather than honoring `EnableCollectionManagement`).

### 4.3 Errors, status codes, and content types

Official `ExceptionMiddleware` catches unhandled exceptions and maps them as follows:

| Exception class | HTTP status |
|---|---:|
| `ArgumentException` | 400 |
| `AuthenticationException` | 401 |
| `SecurityException` | 403 |
| `DirectoryNotFoundException`, `FileNotFoundException`, `ResourceNotFoundException` | 404 |
| `MethodNotAllowedException` | 405 |
| anything else | 500 |

In production the official middleware writes `Content-Type: text/plain` and the fixed body `"Error processing request."` (development mode writes a normalized exception message). Success paths use 200 with JSON, 204 for many mutations, 302 for signed redirect/download flows, and 409/413 on specific endpoints.

Tektifin now routes every API error through `internal/jellyfin/wire.go`:

- `writeWireException` mirrors the exception-class mapping above (`ArgumentException` 400, `AuthenticationException` 401, `SecurityException` 403, not-found 404, `MethodNotAllowedException` 405, other 500), writing `Content-Type: text/plain` and the fixed body `"Error processing request."` without a trailing newline.
- Authentication challenges (missing/invalid token), authorization-policy denials, and unknown routes return empty `401`, `403`, and `404` responses with no content type, matching the ASP.NET middleware/policy paths verified by Tier 1 capture.
- Malformed JSON and missing required binding fields return RFC 9110 ProblemDetails JSON (`type`, `title`, `status`, `errors`, `traceId`); Quick Connect matches the controller's explicit JSON-string `"Unknown secret"` 404 and required-query/code validation.
- Extension statuses not produced by the .NET exception mapper (429 rate limit, 501/502/503) keep their status with the same production text body; `Retry-After` is preserved on 429. Validation field wording remains a simplified approximation of ASP.NET model-binding messages, and method-insensitive branches can still return 200 where official returns 204/400/404/405.

Tier 1 replay now passes the entire negative auth/error matrix with those nine divergence entries removed.

### 4.4 Query parameters

<!-- BEGIN GENERATED:versus-query-stats -->
There are **187** query-bearing operations with **1,665** total query parameters in the 10.10.7 spec. Of the 239 touched operations, **130 operations carry 967 query params**; the **57 unimplemented operations carry 698 query params**. A touched operation may read only a subset of its official parameters, so these numbers describe exposure, not full support.
<!-- END GENERATED:versus-query-stats -->

**Top 20 query surfaces:**

<!-- BEGIN GENERATED:versus-top-query-table -->
| Operation | Query params | Status | Audit note |
|---|---|---|---|
| `GET /Items` | 86 | implemented | accepts 32 of 86 query params; skips COUNT when EnableTotalRecordCount=false |
| `GET /Trailers` | 84 | implemented | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| `GET /Videos/{itemId}/hls1/{playlistId}/{segmentId}.{container}` | 53 | missing | — |
| `GET /Videos/{itemId}/live.m3u8` | 53 | missing | — |
| `GET /Videos/{itemId}/master.m3u8` | 53 | missing | — |
| `GET /Audio/{itemId}/hls1/{playlistId}/{segmentId}.{container}` | 51 | missing | — |
| `GET /Videos/{itemId}/main.m3u8` | 51 | missing | — |
| `GET /Videos/{itemId}/stream` | 51 | implemented | direct-play only; honors mediaSourceId; ignores transcoding/startTicks query params |
| `GET /Audio/{itemId}/master.m3u8` | 50 | missing | — |
| `GET /Videos/{itemId}/stream.{container}` | 50 | implemented | direct-play only; honors mediaSourceId; container suffix ignored; ignores transcoding query params |
| `GET /Audio/{itemId}/main.m3u8` | 49 | missing | — |
| `GET /Audio/{itemId}/stream` | 49 | implemented | direct-play only; honors mediaSourceId; ignores transcoding query params |
| `GET /Audio/{itemId}/stream.{container}` | 48 | implemented | direct-play only; honors mediaSourceId; container suffix ignored; ignores transcoding query params |
| `GET /Artists` | 32 | missing | — |
| `GET /Artists/AlbumArtists` | 32 | missing | — |
| `GET /LiveTv/Programs` | 27 | missing | — |
| `GET /LiveTv/Channels` | 21 | stub | always empty QueryResult |
| `GET /LiveTv/Recordings` | 19 | missing | — |
| `GET /Audio/{itemId}/universal` | 18 | missing | — |
| `GET /Genres` | 18 | implemented | QueryResult of synthetic Genre DTOs with effective-user library/parental scope and self/admin userId ACL (unknown 404, Guid.Empty 400); supports startIndex/limit/searchTerm/parentId/name filters/sortOrder/enableTotalRecordCount; sortBy is name-only, fields/item-type/favorite/image flags ignored; facet page cap 500 |
<!-- END GENERATED:versus-top-query-table -->

**Query-semantics patterns**

- **Caller-scoped aliases:** `/UserViews`, `/UserItems/Resume`, `/UserItems/{itemId}/UserData` (GET/POST), `/Items/Latest`, `/Items/Counts`, and `/Playlists/{playlistId}/Items` POST either ignore the official `userId` query or only honor `userId` in a separate controller-only `/Users/{userId}/...` path. `POST /Users/Configuration`, `POST /Users/Password`, and legacy `POST /Users` honor `userId` with admin/self ACLs as of P1-1.
- **Large browse/filter omissions:** `GET /Items` accepts 32 of 86 query params (including `includeItemTypes`, `excludeItemTypes`, `excludeItemIds`, `parentId`, `ids`, `person`, `personIds`, `genres`, `genreIds`, `studios`, `studioIds`, `tags`, `years`, `minCommunityRating`, `officialRatings`, `searchTerm`, `nameStartsWith*`, `nameLessThan`, `sortBy`, `sortOrder`, `startIndex`, `limit`, `recursive`, `isFavorite`, `isPlayed`, `is4K`, `isHD`, `hasSubtitles`, `filters`, `fields`, `enableTotalRecordCount`). P1-7 expanded Genres/Persons/Studios/SearchHints paging and name/person-type filters, but fields/image/user-data flags and several SearchHint media/include/boolean params remain unsupported; `Shows/NextUp` reads 4 of 15.
- **Paging/image/userdata params:** `/Playlists/{playlistId}/Items` ignores paging/fields/images/userId; `/Items/Latest` and `/UserItems/Resume` ignore fields/images/userdata/paging variants; `/UserViews` honors `includeHidden` but ignores `userId`, `includeExternalContent`, `presetViews`.
- **Filters/Filters2:** `GET /Items/Filters` returns the correct `QueryFiltersLegacy` shape but reads only `parentId` (ignoring `userId`, `includeItemTypes`, `mediaTypes`). `GET /Items/Filters2` reuses the same legacy shape instead of official `QueryFilters` (`Genres: NameGuidPair[]`, `Tags: string[]`), and ignores 9 other params.
- **Theme routes:** `ThemeMedia`, `ThemeSongs`, `ThemeVideos` ignore `userId`, `inheritFromParent`, `sortBy`, `sortOrder`.
- **Direct-play stream params:** the four stream routes expose 48–51 official query params (transcoding profile, bitrate, container, audio/subtitle indices, live stream, start ticks, etc.). Tektifin reads `mediaSourceId` for version selection and `mode`/`Static` for redirect vs proxy; it intentionally ignores transcoding/remux/startTicks parameters under the zero-transcode anti-goal.

### 4.5 Request bodies

<!-- BEGIN GENERATED:versus-body-stats -->
There are **78 request-body-bearing operations**, all `POST`; **57** of those are touched (57 implemented, 0 partial, 0 stub) and **21** are missing. The table below covers every touched body-bearing operation.
<!-- END GENERATED:versus-body-stats -->

| Operation | Official request schema | Tektifin request handling / gap |
|---|---|---|
| POST /DisplayPreferences/{displayPreferencesId} | DisplayPreferencesDto (14 fields) + query `userId`, `client` | Stores raw JSON body (≤64 KiB) keyed by user, query `client`, and prefs id; no field validation; ignores `userId`; 204. |
| POST /Items/RemoteSearch/Apply/{itemId} | RemoteSearchResult (12 fields) + query `replaceAllImages` | Accepts `Name`, `ProductionYear`, `Overview`, `ImageUrl`, `ProviderIds`; admin-only; background refresh; 204. |
| POST /Items/RemoteSearch/Movie | MovieInfoRemoteSearchQuery (4 fields) | Reads `SearchInfo.Name`, `SearchInfo.Year`, `ItemId`; ignores provider filters; returns 6-field `RemoteSearchCandidate` candidates. |
| POST /Items/RemoteSearch/Series | SeriesInfoRemoteSearchQuery (4 fields) | Same subset and 6-field result candidates as Movie. |
| POST /Items/{itemId} | BaseItemDto (153 fields) | Accepts 11 metadata fields (`Name`, `OriginalTitle`, `SortName`, `Overview`, `Taglines`, `ProductionYear`, `CommunityRating`, `OfficialRating`, `Genres`, `Tags`, `ProviderIds`); admin-only; 204. |
| POST /Items/{itemId}/Images/{imageType} | `image/*` binary | Admin upload; raw or base64 image ≤4 MiB; ignores `imageIndex` query; 204. |
| POST /Items/{itemId}/Images/{imageType}/{imageIndex} | `image/*` binary | Same upload handler; ignores path index and overwrites the type image; 204 (partial). |
| POST /Items/{itemId}/PlaybackInfo | PlaybackInfoDto (16 fields) + 14 query params | Honors only `MediaSourceId`, `AudioStreamIndex`, `SubtitleStreamIndex` (body or query); response omits `ErrorCode`. |
| POST /Library/Media/Updated | MediaUpdateInfoDto (`Updates`) | Admin-only; reads `Updates[].Path` (≤256 KiB), ignores `UpdateType`; targeted scan or full-scan fallback; 204. |
| POST /Playlists | CreatePlaylistDto (6 fields) + query `name`, `ids`, `userId`, `mediaType` | Accepts `Name`/`Ids` via query or JSON; ignores `UserId`, `MediaType`, `Users`, `IsPublic`; returns `{Id}`. |
| POST /Playlists/{playlistId} | UpdatePlaylistDto (4 fields) | Updates only `Name` and non-schema `Overview`; ignores `Ids`, `Users`, `IsPublic`; 204. |
| POST /Sessions/Capabilities/Full | ClientCapabilitiesDto (7 fields) + query `id` | No-op 204 stub; query and body ignored. |
| POST /Sessions/Playing | PlaybackStartInfo (21 fields) | Reads `ItemId`, `MediaSourceId`, `PositionTicks`, `IsPaused`, `AudioStreamIndex`, `SubtitleStreamIndex`; ignores the rest; 204. |
| POST /Sessions/Playing/Progress | PlaybackProgressInfo (21 fields) | Same 6-field subset; 204. |
| POST /Sessions/Playing/Stopped | PlaybackStopInfo (11 fields) | Same reducer; ignores `Failed`, `NextMediaType`, queue fields; 204. |
| POST /UserItems/{itemId}/UserData | UpdateUserItemDataDto (11 fields) + query `userId` | Writes caller state; ignores `userId` query; accepts `PlaybackPositionTicks`, `Played`, `IsFavorite`, `PlayCount`, `LastPlayedDate`; returns 9-field UserItemDataDto missing `Likes`/`Rating`. |
| POST /Users | UserDto (14 fields) + query `userId` | Legacy UpdateUser: renames `Name` and persists/merges the full 16-field `UserConfiguration`; admin/self/`EnableUserPreferenceAccess` ACL; accepts partial bodies leniently (official nested `UserPolicy` model validation requires provider IDs); 204. |
| POST /Users/AuthenticateByName | AuthenticateUserByName (`Username`, `Pw`) | Accepts `Username` and `Pw` (plus `Password` alias); per-IP rate limiter returns 429 + `Retry-After`; 200 AuthenticationResult. |
| POST /Users/AuthenticateWithQuickConnect | QuickConnectDto (`Secret` required) | Consumes one-time secret; 400 invalid, 401 unauthorized; 200 AuthenticationResult. |
| POST /Users/Configuration | UserConfiguration (16 fields) + query `userId` | Persists the full 16-field configuration including `CastReceiverId` (validated against `F007D354`/`6F511C87`); honors `userId` with admin/self/`EnableUserPreferenceAccess` ACL; omitted fields merge with current values; 204. |
| POST /Users/ForgotPassword | ForgotPasswordDto (`EnteredUsername` required) | Local existing user writes mode-0600 `passwordreset<id>.json` with 30-minute PIN and returns `PinCode`, `PinFile`, `PinExpirationDate`; unknown/remote returns `InNetworkRequired`; missing/blank field 400 ProblemDetails; 200 JSON. |
| POST /Users/ForgotPassword/Pin | ForgotPasswordPinDto (`Pin` required) | Hyphen-insensitive PIN match over reset files; stores submitted PIN (hyphens preserved) as password, deletes matched files, prunes expired files; unmatched 404 production text; 200 `PinRedeemResult`. |
| POST /Users/New | CreateUserByName (`Name` required, optional `Password`) | Admin-only elevation; accepts omitted, empty, and short passwords; 10.10.7 defaults (`IsHidden=true`, `HidePlayedInLatest=true`, `CastReceiverId=F007D354`); username regex validation; returns UserDto. |
| POST /Users/Password | UpdateUserPassword (4 fields) + query `userId` | Honors query `userId` and controller-only `/Users/{userId}/Password`; accepts `CurrentPw`/`NewPw`/`ResetPassword` and ignores `CurrentPassword` like official; admin changing another user skips current check; password change revokes other non-API-key sessions; `ResetPassword` clears non-admin password without revoking; 204. |
| POST /Users/{userId}/Policy | UserPolicy (43 fields; 2 required) | Persists all 43 fields plus schedules/extras (transcode flags inert); admin elevation only; last-admin/admin-disable/last-enabled guards return official 403 JSON strings; disabling revokes other non-API-key sessions; partial payloads merge leniently vs official required provider IDs; 204. |

**Cross-cutting body notes**

- JSON decoding is bounded per handler (`io.LimitReader`), usually 8–64 KiB; image uploads accept raw or base64 bytes up to 4 MiB (item images) or 2 MiB (user images). Official endpoints use full DTO binding and provider-specific validation.
- Malformed JSON returns `400` RFC 9110 ProblemDetails JSON via the centralized validation responder, but a few advisory endpoints (for example `/Library/Media/Updated`) tolerate empty/unparseable bodies and still return 204.
- `POST /Collections` has **no JSON body** in the 10.10.7 spec; it is query-driven (`name`, `ids`, `parentId`, `isLocked`). Tektifin additionally accepts a JSON fallback with `Name`, `Overview`, `Ids`. `Overview` is not an official field and `parentId`/`isLocked` are ignored.
- `POST /DisplayPreferences/{id}` stores the raw request bytes rather than validating `DisplayPreferencesDto`; that preserves round-trip custom prefs but accepts non-schema payloads.

### 4.6 Response schemas and DTOs

The primary DTO diff below is generated from `dto_gaps.json`, which compares JSON tags collected recursively from the Go structs (including embedded structs such as `SystemInfo`/`PublicSystemInfo`) plus related types against the 10.10.7 component schemas. `fields ours / official` counts distinct JSON keys.

<!-- BEGIN GENERATED:versus-dto-table -->
| Tektifin type → official schema | fields ours / official | missing / extra | Field-level gap |
|---|---|---|---|
| BaseItemDto | 56 / 153 | 97 / 0 | missing: AirDays, AirTime, AirsAfterSeasonNumber, AirsBeforeEpisodeNumber, AirsBeforeSeasonNumber, Album, AlbumArtist, AlbumArtists, AlbumCount, AlbumId, AlbumPrimaryImageTag, Altitude, Aperture, ArtistCount, ArtistItems, Artists, AspectRatio, Audio, CameraMake, CameraModel, ChannelId, ChannelName, ChannelNumber, ChannelPrimaryImageTag, ChannelType, CompletionPercentage, CriticRating, CumulativeRunTimeTicks, CurrentProgram, CustomRating, DateLastMediaAdded, DisplayOrder, DisplayPreferencesId, EnableMediaSourceDisplay, EndDate, EpisodeCount, EpisodeTitle, ExposureTime, ExternalUrls, FocalLength, ForcedSortName, HasLyrics, Height, ImageOrientation, IsHD, IsKids, IsLive, IsMovie, IsNews, IsPlaceHolder, IsPremiere, IsRepeat, IsSeries, IsSports, IsoSpeedRating, IsoType, Latitude, LocalTrailerCount, LockedFields, Longitude, MediaSourceCount, MovieCount, MusicVideoCount, NormalizationGain, Number, ParentArtImageTag, ParentArtItemId, ParentLogoImageTag, ParentLogoItemId, ParentPrimaryImageItemId, ParentPrimaryImageTag, ParentThumbImageTag, ParentThumbItemId, PartCount, PlayAccess, PreferredMetadataCountryCode, PreferredMetadataLanguage, PrimaryImageAspectRatio, ProductionLocations, ProgramCount, ProgramId, RemoteTrailers, ScreenshotImageTags, SeriesCount, SeriesStudio, SeriesThumbImageTag, SeriesTimerId, ShutterSpeed, Software, SongCount, SourceType, SpecialFeatureCount, StartDate, TimerId, TrailerCount, Video3DFormat, Width |
| UserDto | 14 / 14 | 0 / 0 | matches |
| UserConfiguration | 16 / 16 | 0 / 0 | matches |
| UserPolicy | 43 / 43 | 0 / 0 | matches |
| SessionInfoDto | 29 / 29 | 0 / 0 | matches |
| PlayerStateInfo | 12 / 12 | 0 / 0 | matches |
| AuthenticationResult | 4 / 4 | 0 / 0 | matches |
| PublicSystemInfo | 7 / 7 | 0 / 0 | matches |
| SystemInfo | 27 / 27 | 1 / 1 | missing: PackageName; extra: ServerType |
| UserItemDataDto | 11 / 11 | 0 / 0 | matches |
| MediaSourceInfo | 33 / 45 | 13 / 1 | missing: AnalyzeDurationMs, BufferMs, EncoderPath, EncoderProtocol, FallbackMaxStreamingBitrate, IsoType, LiveStreamId, OpenToken, Timestamp, TranscodingContainer, TranscodingSubProtocol, TranscodingUrl, Video3DFormat; extra: DirectStreamUrl |
| MediaStreamDto → MediaStream | 34 / 63 | 29 / 0 | missing: AspectRatio, BitRate, BlPresentFlag, CodecTag, CodecTimeBase, ColorPrimaries, ColorRange, ColorSpace, ColorTransfer, Comment, DvBlSignalCompatibilityId, DvLevel, DvProfile, DvVersionMajor, DvVersionMinor, ElPresentFlag, IsAnamorphic, Level, NalLengthSize, PacketLength, PixelFormat, Profile, RefFrames, ReferenceFrameRate, Rotation, RpuPresentFlag, Score, TimeBase, VideoDoViTitle |
| PlaybackInfoResponse | 3 / 3 | 0 / 0 | matches |
| MediaSegmentDto | 5 / 5 | 0 / 0 | matches |
| TrickplayInfo | 7 / 7 | 0 / 0 | matches |
| ChapterDto → ChapterInfo | 3 / 5 | 2 / 0 | missing: ImagePath, ImageTag |
| NameGuidPair | 2 / 2 | 0 / 0 | matches |
| SearchHintResult | 2 / 2 | 0 / 0 | matches |
| SearchHint | 13 / 29 | 17 / 1 | missing: Album, AlbumArtist, AlbumId, Artists, BackdropImageItemId, BackdropImageTag, ChannelId, ChannelName, EndDate, EpisodeCount, IsFolder, MatchedTerm, SongCount, StartDate, Status, ThumbImageItemId, ThumbImageTag; extra: SeriesId |
| RemoteSubtitleInfo | 6 / 16 | 10 / 0 | missing: AiTranslated, Author, Comment, CommunityRating, DateCreated, DownloadCount, Forced, FrameRate, HearingImpaired, MachineTranslated |
| ImageInfoDto → ImageInfo | 8 / 8 | 0 / 0 | matches |
| CultureDto | 5 / 5 | 0 / 0 | matches |
| CountryInfo | 4 / 4 | 0 / 0 | matches |
| ParentalRating | 2 / 2 | 0 / 0 | matches |
| LocalizationOption | 2 / 2 | 0 / 0 | matches |
| ExternalIdInfo | 4 / 4 | 0 / 0 | matches |
| QueryResult → BaseItemDtoQueryResult | 3 / 3 | 0 / 0 | matches |
| RemoteSearchCandidate → RemoteSearchResult | 6 / 12 | 6 / 0 | missing: AlbumArtist, Artists, IndexNumber, IndexNumberEnd, ParentIndexNumber, PremiereDate |
| PersonDto → BaseItemPerson | 4 / 6 | 2 / 0 | missing: ImageBlurHashes, PrimaryImageTag |
<!-- END GENERATED:versus-dto-table -->

**Additional map/DTO shape differences not generated by the struct diff:**

| Type / group | Shape | Gap |
|---|---|---|
| DisplayPreferencesDto | 14 fields in schema; default GET returns a 9-key map | Default response omits `ViewType`, `IndexBy`, `ScrollDirection`, `ShowBackdrop`, `ShowSidebar`; saved preferences are echoed as raw stored JSON. |
| VirtualFolderInfo | maps 4 / 8 fields | Missing `LibraryOptions`, `PrimaryImageItemId`, `RefreshProgress`, `RefreshStatus`. |
| DeviceInfoDto | maps 7 / 11 fields (from stored sessions) | Missing `CustomName`, `AccessToken`, `Capabilities`, `IconUrl`. |
| TaskInfo | maps 8 / 10 official fields + extra `IsEnabled` | Missing `CurrentProgressPercentage`, `LastExecutionResult`. |
| QuickConnectResult | initiate 8 / 8; connect 4 / 8 | Connect omits `DeviceId`, `DeviceName`, `AppName`, `AppVersion`. |
| QueryFilters (10.10 `Filters2`) | 0 / 2 shape mismatch | Ours returns the 4-field legacy shape (`Genres []string`, `Tags`, `OfficialRatings`, `Years`) instead of `Genres NameGuidPair[]` + `Tags`. |
| ThemeMediaResult / AllThemeMediaResult | songs are a 3-field QueryResult; ThemeMedia returns 3 top-level keys | ThemeMediaResult is missing `OwnerId`; ThemeMedia only populates songs; ThemeVideos returns an empty QueryResult; SoundtrackSongs is always empty. |
| RecommendationDto | 4 / 4 | Matches one `SimilarToRecentlyPlayed` category when history exists; otherwise `[]` (no other recommendation categories). |
| CollectionCreationResult / PlaylistCreationResult | 1 / 1 (`Id`) | Matches. |

Key implications for clients: `BaseItemDto` is missing media/browse metadata such as `Artists`/`AlbumArtists`, `MediaSourceCount`, `EpisodeCount`, `SeriesStudio`, `AspectRatio`, `Video3DFormat`, camera fields, and many boolean flags; `MediaStream` lacks color/HDR/Dolby Vision, bitrate/profile/level/pixel format and localized labels; `MediaSourceInfo` lacks transcoding/live fields but is intentionally direct-play-oriented; `UserConfiguration` (16/16), `UserPolicy` (43/43), and `UserDto` (14/14) field sets match the official schemas, although `ServerName`/`PrimaryImageAspectRatio` remain unset where captures omit them or no local aspect ratio exists. `SessionInfoDto` (29/29) and `PlayerStateInfo` (12/12) also match the field sets and the idle top-level Tier 1 shape; active queue/FullItems/repeat/volume/pause projection is implemented, while other-session endpoint mapping and transcoding state remain unpopulated or anti-goals.

### 4.7 Streaming, subtitles, themes, and images

- **Video/audio streaming is direct-play only.** `/Videos/{itemId}/stream`, `/Videos/{itemId}/stream.{container}`, `/Audio/{itemId}/stream`, and `/Audio/{itemId}/stream.{container}` honor `mediaSourceId` for multi-version selection and stream bytes via signed `302` redirect or Range-proxy backend; container suffix is ignored and all transcode/remux/start-tick parameters are ignored. This is the central frugal anti-goal, not a bug to close by adding ffmpeg.
- **Subtitles are external sidecars only.** The 6/7-segment subtitle templates and the custom 5-segment alias resolve external `MediaStream` sidecars; `.vtt` requests convert `.srt` on the fly to WebVTT; `startTicks` is accepted but not used for cue trimming and 8 official query params are ignored (partial). Embedded subtitle extraction and HLS subtitle playlists are anti-goals; `subtitles.m3u8` is missing and falls into the text handler (shadowed).
- **Trickplay is pre-generated only.** `tiles.m3u8` and `{index}.jpg` serve already-existing tile artifacts; no server-side tile generation. Playlist is valid VOD `#EXTM3U` with public cache control and sorted tiles.
- **Images:** item images serve original bytes with strong ETag/304/Range/HEAD semantics; `/Images/{type}/{index}` and the long resize route serve the type image/original bytes and ignore `imageIndex`, resize, format, quality, and percent parameters (partial; resize is an anti-goal). Admin upload accepts raw/base64 ≤4 MiB; delete drops the whole image type. `POST .../{imageIndex}/Index` is shadowed by upload. `/UserImage` (official path) is missing; the legacy `/Users/{userId}/Images/*` controllers exist but collapse all types to `Primary`.
- **Local extras and themes:** `/LocalTrailers` and `/SpecialFeatures` return bare `BaseItemDto[]` (Trailer limit 50, Extra limit 100) and respect item ACLs. `/Items/{id}/ThemeSongs` returns real ThemeSong rows but lacks `ThemeMediaResult.OwnerId`; `/Items/{id}/ThemeVideos` is a stub; `/Items/{id}/ThemeMedia` only fills `ThemeSongsResult`, returns empty `ThemeVideosResult` and `SoundtrackSongsResult`, and omits `OwnerId` (partial). `/Items/{id}/Intros` is an empty stub.
- **Downloads/File:** both routes share attachment handling with admin/ACL checks; redirect mode returns 302 unless `attachment=1`, otherwise proxies the stream.

### 4.8 Controller-only and non-spec routes

The official core controllers expose **35 routes that are not in the 10.10.7 OpenAPI document**. Tektifin supports 18, partially supports 6 (mostly user-image aliases), stubs 2, and is missing 9:

| Method | Controller-only path | Controller | Tektifin support | Evidence / gap |
|---|---|---|---|---|
| GET | `/QuickConnect/Initiate` | QuickConnectController | supported | GET alias; official spec only declares POST /QuickConnect/Initiate. |
| POST | `/System/MediaEncoder/Path` | ConfigurationController | missing | No encoder path configuration (zero-transcode anti-goal). |
| POST | `/Users/{userId}` | UserController | missing | No legacy update-user alias; spec uses POST /Users. |
| POST | `/Users/{userId}/Authenticate` | UserController | missing | Legacy per-user authenticate alias not dispatched. |
| POST | `/Users/{userId}/Configuration` | UserController | supported | Targets path UID with self/admin check; full 16-field UserConfiguration body with merge semantics. |
| POST | `/Users/{userId}/EasyPassword` | UserController | missing | No easy-password/PIN support. |
| DELETE | `/Users/{userId}/FavoriteItems/{itemId}` | UserLibraryController | supported | Removes favorite via caller state; ignores path `userId`. |
| POST | `/Users/{userId}/FavoriteItems/{itemId}` | UserLibraryController | supported | Sets favorite via caller state; ignores path `userId`. |
| GET | `/Users/{userId}/GroupingOptions` | UserViewsController | stub | Always returns `[]`. |
| DELETE | `/Users/{userId}/Images/{imageType}` | ImageController | partial | Targets self/admin; always deletes `Primary`, ignoring `imageType`. |
| GET | `/Users/{userId}/Images/{imageType}` | ImageController | partial | Public read; always serves `Primary`, ignoring `imageType`. |
| POST | `/Users/{userId}/Images/{imageType}` | ImageController | partial | Self/admin upload; always writes `Primary`, ignoring `imageType`. |
| GET | `/Users/{userId}/Images/{imageType}/{imageIndex}` | ImageController | partial | Always serves `Primary`; ignores type and index. |
| DELETE | `/Users/{userId}/Images/{imageType}/{index}` | ImageController | partial | Always deletes `Primary`; ignores type and index. |
| POST | `/Users/{userId}/Images/{imageType}/{index}` | ImageController | partial | Always writes `Primary`; ignores type and index. |
| GET | `/Users/{userId}/Items` | ItemsController | supported | Uses caller ACL/user data; ignores path `userId`. |
| GET | `/Users/{userId}/Items/Latest` | UserLibraryController | supported | Uses caller ACL/user data; ignores path `userId`. |
| GET | `/Users/{userId}/Items/Resume` | ItemsController | supported | Uses caller ACL/user data; ignores path `userId`. |
| GET | `/Users/{userId}/Items/Root` | UserLibraryController | supported | Returns the virtual root for the caller. |
| GET | `/Users/{userId}/Items/{itemId}` | UserLibraryController | supported | Uses caller via `handleGetItem`; ignores path `userId`. |
| GET | `/Users/{userId}/Items/{itemId}/Intros` | UserLibraryController | stub | Always returns an empty QueryResult. |
| GET | `/Users/{userId}/Items/{itemId}/LocalTrailers` | UserLibraryController | supported | Uses caller; Trailer rows only, limit 50. |
| DELETE | `/Users/{userId}/Items/{itemId}/Rating` | UserLibraryController | missing | Rating endpoints are absent. |
| POST | `/Users/{userId}/Items/{itemId}/Rating` | UserLibraryController | missing | Rating endpoints are absent. |
| GET | `/Users/{userId}/Items/{itemId}/SpecialFeatures` | UserLibraryController | supported | Uses caller; Extra rows only, limit 100. |
| GET | `/Users/{userId}/Items/{itemId}/UserData` | ItemsController | supported | Honors path `userId` with self-or-admin check; UserItemDataDto lacks `Likes`/`Rating`. |
| POST | `/Users/{userId}/Items/{itemId}/UserData` | ItemsController | supported | Honors path `userId` with self-or-admin check; accepts the 5-field partial update subset. |
| POST | `/Users/{userId}/Password` | UserController | supported | Targets path UID with self/admin check; admin skips current-password check; accepts `CurrentPw`/`NewPw`/`ResetPassword`, ignores `CurrentPassword`. |
| DELETE | `/Users/{userId}/PlayedItems/{itemId}` | PlaystateController | supported | Marks unplayed via caller state; ignores path `userId`. |
| POST | `/Users/{userId}/PlayedItems/{itemId}` | PlaystateController | supported | Marks played via caller state; ignores path `userId`. |
| DELETE | `/Users/{userId}/PlayingItems/{itemId}` | PlaystateController | missing | Legacy playing-items control aliases are absent. |
| POST | `/Users/{userId}/PlayingItems/{itemId}` | PlaystateController | missing | Legacy playing-items control aliases are absent. |
| POST | `/Users/{userId}/PlayingItems/{itemId}/Progress` | PlaystateController | missing | Legacy playing-items progress alias is absent. |
| GET | `/Users/{userId}/Suggestions` | SuggestionsController | supported | Uses caller; ignores path `userId`. |
| GET | `/Users/{userId}/Views` | UserViewsController | supported | Uses caller; ignores path `userId`. |

**Non-spec and extra routes in Tektifin:**

| Route pattern | Classification | Notes |
|---|---|---|
| GET `/healthz` | custom public | Tektifin-only liveness probe (`{"ok":true,"server":...}`), not Jellyfin. |
| GET `/socket` | real Jellyfin WebSocket, absent from OpenAPI | RFC 6455 hub (`KeepAlive`, `ForceKeepAlive`, `SessionsStart`, `UserDataChanged`, `LibraryChanged`), auth required, bounded clients. |
| GET `/System/Info/Storage` | forward-compatible | Custom 7-folder storage path map; becomes an official 12.4.0 route but is outside the 10.10.7 score. |
| GET `/Shows/{seriesId}/NextUp` | custom alias | Pins the series and delegates to `/Shows/NextUp`; not in the 10.10.7 spec or core controller route set. |
| GET `/UserItems/ItemUserData?itemId=` | custom legacy alias | Reads caller user data; not in 10.10.7 OpenAPI/controllers. |
| POST `/Users/{userId}/Items/{itemId}/HideFromResume` | custom extra | Dismiss-from-Continue-Watching toggle for the Web UI; unsupported by stock 10.10.7 routes. |
| GET `/Videos/{itemId}/DirectUrl` | custom extra | Web UI JSON with signed direct URL plus proxy fallback; not a Jellyfin API route. |
| GET `/Videos/{itemId}/Subtitles/{index}/Stream.{format}` | custom 5-segment alias | Non-standard subtitle route alias; official templates use 6 or 7 segments. |
| GET `/Users/{userId}/Items/{itemId}/ThemeMedia` | custom user-scoped aliases | Three non-spec user-scoped routes (`ThemeMedia`, `ThemeSongs`, `ThemeVideos`) delegate to the item theme handler. |
| GET `/Playlists` | extra method on spec path | Custom playlist list (QueryResult); official 10.10.7 only has POST `/Playlists`. |
| GET `/Collections` | extra method on spec path | Custom collection list (QueryResult); official 10.10.7 only has POST `/Collections`. |
| GET `/Collections/{collectionId}/Items` | extra method on spec path | Custom collection item list; official controller only has POST/DELETE on this path. |

### 4.9 Authentic Tier 1 capture findings (expanded 2026-12-19)

A golden capture from unmodified Jellyfin 10.10.7 in rootful Podman is checked in as `internal/jellyfin/testdata/jellyfin-10.10.7/golden/tier1.json` (image digest `sha256:3b38dae4c3ddd6ebc7378538fba4d3f314070ebefbdb3d688166b7c8658fb123`). The current capture replays 521 steps across 17 scenarios covering public endpoints, auth/users, system probes, Quick Connect, negative auth/error cases, P1-1 users/policy, P1-2 playlists/collections, the P1-3 through P1-6 playstate, image, session/device/task, filter/view, and API-key workflows, and 191 P1-7 client paging, targeting, Views, Upcoming, UserData, PlaybackInfo, and playback-body cases. The replay test and explicit divergence allowlist live in `internal/jellyfin/testdata/jellyfin-10.10.7/golden/allowlist.json`.

New wire-level findings from that capture (beyond the source/schema audit):

- **`GET /Users/Public` (closed by P1-1):** official Jellyfin hides the default `IsHidden` admin and returns `[]` after setup; Tektifin now defaults new users to `IsHidden=true` and filters hidden/remote-access/device-restricted users, so the `USERS_PUBLIC_ADMIN_VISIBLE` allowlist entry was removed.
- **`GET /Branding/Configuration`:** official omits null `LoginDisclaimer`/`CustomCss` and returns only `{"SplashscreenEnabled":false}`; Tektifin emits all three keys as empty strings. Recorded as `BRANDING_NULL_FIELDS_OMITTED`.
- **`GET /System/Info`:** official's actual response omits `ProductName`, `StartupWizardCompleted`, and has no `ServerType`; Tektifin embeds `PublicSystemInfo` (adding the former two) and adds `ServerType`. Recorded as `SYSTEM_INFO_WIRE_EXTRA_KEYS`.
- **Auth/error wire semantics (closed by P0-3):** official returns empty-body `401` for missing/invalid tokens, empty-body `403` for a non-admin calling `POST /Users/New` or `POST /Users/{userId}/Policy`, empty-body `404` for an unknown route, production `text/plain` `"Error processing request."` for `401` wrong password, `400` missing user, and `404` unmatched forgot-password PIN, JSON `"Unknown secret"` for an unknown Quick Connect secret, and RFC 9110 ProblemDetails JSON for malformed bodies / missing required query or body fields. Tektifin emits those exact status/body/content-type semantics through `internal/jellyfin/wire.go`; the nine error-related Tier 1 divergence entries were removed.
- **Quick Connect:** the full initiate → connect → authorize → connect → authenticate flow is captured; Tektifin's `/QuickConnect/Connect` returns 4 of 8 official fields (`DeviceId`, `DeviceName`, `AppName`, `AppVersion` missing), matching the audit.
- **P1-1 user semantics:** official `/Users/New` accepts omitted, empty, and short passwords and defaults new users to `IsHidden=true`, `HidePlayedInLatest=true`, empty subtitle preference, and `CastReceiverId=F007D354`. `/Users/Password` ignores the legacy `CurrentPassword` field, accepts a two-character `NewPw`, returns 403 JSON `"Invalid user or password entered."` for a wrong current password (including cross-user non-admin 403 `"User is not allowed to update the password."`), and skips current-password checks when an admin changes another user. `ResetPassword` clears a non-admin password to passwordless login. `/Users/ForgotPassword` returns `PinCode` + `PinFile` + `PinExpirationDate` for a local existing user (writes `/config/passwordreset<uuid>.json` with a 30-minute PIN) and `InNetworkRequired` for unknown users; invalid PIN returns 404 production text. `/Users/{userId}/Policy` persists all policy fields, returns 403 JSON strings `"There must be at least one user in the system with administrative access."` and `"Administrators cannot be disabled."`, and its `GetUserDto` action hardcodes `EnableLyricManagement=false` even when the permission was stored true (Tektifin persists and round-trips the supplied value, documented in the ledger note).
- **Legacy `POST /Users`:** official accepts a full `UserDto` and updates `Name` + `Configuration`; because nested `UserPolicy` carries required provider IDs, omitting `Policy` triggers model-validation ProblemDetails. Tektifin accepts the same full payload and also tolerates partial bodies as a lenient superset (documented in the ledger note).

- **P1-2 playlists/collections:** capture confirmed owner/share ACLs, collection policy enforcement, the official playlist share-removal 204 no-op, and the different Guid.Empty versus unknown-nonempty-ID behavior. Tektifin's private-playlist share-add remains a documented lenient superset of official's 500 response.
- **P1-3 playstate/ratings:** official maps `likes=true` to Rating 10 and `likes=false` to Rating 1, clears both when omitted, and does not increment play count on an identical repeated stop. Tektifin matches those cases; intros use local Intro segments rather than synthesizing separate media files.
- **P1-4 sessions/devices/tasks:** official accepts repeated capability query values and validates full-body command enums, returns default empty capabilities, separates identical device IDs by user, and ignores admin `userId` device filtering. The reset provider is `Default Password Reset Provider`; RefreshLibrary uses ID `7738148ffcd07979c7ceb148e06b3aed`. Tektifin intentionally exposes only its real scan task, not official's other 18 tasks. The idle SessionInfo projection now matches the captured PlayState defaults, empty user/queue collections, check-in, custom-name flag, and own RemoteEndPoint without the four former session allowlist entries.
- **P1-5 images:** the official upload stream is raw ASCII base64 despite the binary OpenAPI schema. Primary/Logo/Thumb behave as single slots, Backdrop supports indexed reorder/delete compaction, and UserImage preserves PNG bytes/content type. Missing-image and deleted-UserImage response shapes are captured.
- **P1-6 filters/views/keys:** official Filters2 genres match Tektifin's Action/Drama facets but returns no NFO tags where Tektifin returns its real `fixture` tag. Grouping options are accessible library views. Official API keys return 204 on create and list raw tokens with Id 0; Tektifin deliberately returns the secret only on create, never lists it, and uses a stable positive rowid for revoke.
- **P1-7 client flows:** official paging totals differ by endpoint (independent NextUp/Resume counts, page-length Upcoming counts), nonpositive limits are endpoint-specific, and target `userId` ACL applies to Latest/Resume/NextUp/Upcoming/Views/UserData. Tektifin now uses SQL paging, target-library scope, local NFO Upcoming hydration, and accumulated Collections/Playlists/library Views with explicit ordering and share ACLs.
- **PlaybackInfo targeting:** a query `userId` overrides the body; without one, body `UserId` is honored. Cross-user targeting returns production 403 text, while an inaccessible or unknown item returns the captured RFC 9110 404 `Not Found` ProblemDetails for both GET and POST.

The 50 allowlist entries comprise 11 earlier Branding/System/QuickConnect/real-task/scan-history/NFO-tag/safe-API-key divergences and 39 P1-7 exact-key BaseItemDto or ModelState projections. No P1-7 entry allows a whole body or status difference; any new unexpected drift fails Tier 1 replay.

## 5. Client-workflow read of the gaps

| Workflow | What works today | Highest-impact gaps |
|---|---|---|
| Native client sign-in/startup | Public info/ping, basic auth, Quick Connect, user creation/config/policy/password/reset flows, localization, default auth/reset providers, bounded session capabilities and idle/active SessionInfo projection | Remote-control commands; Quick Connect still returns 4/8 fields |
| Browse/search | `/Items`, Latest/Resume, Shows NextUp/Upcoming/Seasons/Episodes, Search Hints, Genres/Persons/Studios, Suggestions, Root/Ancestors/Similar, Filters2 facets and library grouping options | P1-7 BaseItemDto/query/body expansion, remaining userId-scoped query semantics, years/trailers/critics/reviews; official NFO-tag facet difference is documented |
| Playback state & sessions | Direct-play Range/HEAD, `/PlaybackInfo` overrides, playing-item start/progress/stop aliases, ratings, repeated-stop dedupe, active queue/FullItems/repeat/volume/pause projection, capabilities, NowViewingItem and complete SessionInfo/PlayerState field sets | Other-session endpoint mapping, remote-control commands, separate intro media files |
| Collections/Playlists | Create/get/update, item move/add/remove, owner/share ACLs, playlist user endpoints, collection lock/parent/policy behavior | Playlist paging/fields/images params and InstantMix remain deferred; private-playlist share-add is a documented lenient superset |
| Artwork | Original and indexed image bytes, ETag/304/Range, upload/delete, Backdrop reorder/compaction, single-slot Primary/Logo/Thumb, `/UserImage`, pre-generated trickplay | Entity/studio/person/genre images and splashscreen remain open; resize is intentionally anti-goal |
| Admin/ops | User admin, device list/info/options, real scan-task get/start/stop/triggers, system endpoint/UTC time, storage map, webhooks, session-backed `/Auth/Keys` | Official's additional built-in tasks, logs/activity, virtual-folder mutations, scan-history reconstruction, and safe-API-key wire differences remain documented |
| Rich media/co-op | Theme songs, local trailers/extras, AniSkip and local Intro segments | Separate intro files, theme-video completeness, subtitle upload/delete/trim, SyncPlay, deferred music/books, and Live TV/HLS/plugin anti-goals |

## 6. Verification and reproducibility

The route/DTO comparison is backed by the pinned official OpenAPI document (hash above), 10.10.7 controller/middleware source inspection, direct reads of the current `internal/jellyfin/` handlers/DTOs, and the authentic Tier 1 golden capture from unmodified Jellyfin 10.10.7 in rootful Podman (`testdata/jellyfin-10.10.7/golden/tier1.json`, provenance/hash in `manifest.json`). The Tier 0 inventory and Tier 1 replay tests run offline in CI; the opt-in Tier 2 live differential harness is defined in the [roadmap](jellyfin-api-roadmap.md#2-real-test-strategy). The earlier P1 integration differential passed all 215 steps: 200 exact matches, 15 explicitly allowed divergences, zero unexpected differences, zero fixture drift, and zero stale allowlist entries. Its Tektifin peak RSS was 21,992 KiB, with no transcoder descendants and successful process/container/temp-dir cleanup.

The final-source expanded P1-7 differential passed all 307 steps: 257 exact matches and 50 explicitly allowed divergences, with zero unexpected differences, zero fixture drift, and zero stale allowlist entries. Tektifin peak RSS was 22,596 KiB against the 131,072 KiB limit, with no transcoder descendants and successful process/container/temp-dir cleanup.

<!-- BEGIN GENERATED:versus-appendix-a -->
## Appendix A: Complete 10.10.7 OpenAPI scorecard (362 operations)

Status legend: **implemented** / **partial** / **stub** / **missing**. Contract column: `Qn` = number of official query parameters; `B:schema` = official JSON request body schema; `image/*` or other content type shown when not JSON.

### ActivityLog — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/System/ActivityLog/Entries` | implemented | Q4 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### ApiKey — 3 operations (3 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Auth/Keys` | implemented | — | admin-only list with stable positive SQLite rowid and joined user/app metadata; raw AccessToken is never listed (official raw-token/Id=0 divergence is allowlisted) |
| POST | `/Auth/Keys` | implemented | Q1 | admin-only bounded app/label validation; creates a session-backed API key and returns the raw secret once with stable rowid (official 204-empty divergence is allowlisted) |
| DELETE | `/Auth/Keys/{key}` | implemented | — | admin-only revoke by published stable positive rowid with TokenID/raw-token fallback; 204; official numeric-0 no-op/raw-token semantics divergence is allowlisted |

### Artists — 3 operations (0 implemented, 0 partial, 0 stub, 3 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Artists` | missing | Q32 | — |
| GET | `/Artists/AlbumArtists` | missing | Q32 | — |
| GET | `/Artists/{name}` | missing | Q1 | — |

### Audio — 2 operations (2 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Audio/{itemId}/stream` | implemented | Q49 | direct-play only; honors mediaSourceId; ignores transcoding query params |
| GET | `/Audio/{itemId}/stream.{container}` | implemented | Q48 | direct-play only; honors mediaSourceId; container suffix ignored; ignores transcoding query params |

### Branding — 3 operations (3 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Branding/Configuration` | implemented | — | — |
| GET | `/Branding/Css` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Branding/Css.css` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### Channels — 5 operations (0 implemented, 0 partial, 0 stub, 5 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Channels` | missing | Q6 | — |
| GET | `/Channels/Features` | missing | — | — |
| GET | `/Channels/Items/Latest` | missing | Q6 | — |
| GET | `/Channels/{channelId}/Features` | missing | — | — |
| GET | `/Channels/{channelId}/Items` | missing | Q8 | — |

### ClientLog — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/ClientLog/Document` | implemented | B:text/plain | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### Collection — 3 operations (3 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/Collections` | implemented | Q4 | official query Name/Ids/parentId/isLocked with admin/EnableCollectionManagement ACL; lenient JSON fallback; persists isLocked; parentId validated while collections still live under Collections; missing Name or malformed ids 500 text/plain, Guid.Empty/unknown item 400 text/plain; returns {Id} |
| DELETE | `/Collections/{collectionId}/Items` | implemented | Q1 | ids query with admin/EnableCollectionManagement ACL; missing ids or unknown non-empty item 204 no-op; Guid.Empty 400 text/plain; unknown collection 400 text/plain; unparseable ids ignored |
| POST | `/Collections/{collectionId}/Items` | implemented | Q1 | ids query with admin/EnableCollectionManagement ACL; missing ids is 204 no-op on existing collection; unknown collection, Guid.Empty or unknown item 400 text/plain; unparseable ids ignored |

### Configuration — 5 operations (0 implemented, 0 partial, 0 stub, 5 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/System/Configuration` | missing | — | — |
| POST | `/System/Configuration` | missing | B:ServerConfiguration | — |
| GET | `/System/Configuration/MetadataOptions/Default` | missing | — | — |
| GET | `/System/Configuration/{key}` | missing | — | — |
| POST | `/System/Configuration/{key}` | missing | B:inline | — |

### Dashboard — 2 operations (0 implemented, 0 partial, 0 stub, 2 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/web/ConfigurationPage` | missing | Q1 | — |
| GET | `/web/ConfigurationPages` | missing | Q1 | — |

### Devices — 5 operations (5 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| DELETE | `/Devices` | implemented | Q1 | — |
| GET | `/Devices` | implemented | Q1 | admin-only; ignores admin userId like official; groups sessions by (user,device), includes custom names/capabilities and never exposes AccessToken; non-admin 403 empty |
| GET | `/Devices/Info` | implemented | Q1 | admin-only lookup by device ID with user/device aggregation, custom name and capabilities; unknown ID 404; AccessToken never exposed |
| GET | `/Devices/Options` | implemented | Q1 | admin-only per-device options; missing row returns official ProblemDetails 404; returns numeric Id/DeviceId/CustomName |
| POST | `/Devices/Options` | implemented | Q1 · B:DeviceOptionsDto | admin-only bounded 16 KiB CustomName persistence for an existing device; 204; unknown device 404 |

### DisplayPreferences — 2 operations (2 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/DisplayPreferences/{displayPreferencesId}` | implemented | Q2 | default map omits ViewType/IndexBy/ScrollDirection/ShowBackdrop/ShowSidebar; saved prefs echoed raw |
| POST | `/DisplayPreferences/{displayPreferencesId}` | implemented | Q2 · B:DisplayPreferencesDto | stores raw JSON keyed by client query |

### DynamicHls — 7 operations (0 implemented, 0 partial, 0 stub, 7 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Audio/{itemId}/hls1/{playlistId}/{segmentId}.{container}` | missing | Q51 | — |
| GET | `/Audio/{itemId}/main.m3u8` | missing | Q49 | — |
| GET | `/Audio/{itemId}/master.m3u8` | missing | Q50 | — |
| GET | `/Videos/{itemId}/hls1/{playlistId}/{segmentId}.{container}` | missing | Q53 | — |
| GET | `/Videos/{itemId}/live.m3u8` | missing | Q53 | — |
| GET | `/Videos/{itemId}/main.m3u8` | missing | Q51 | — |
| GET | `/Videos/{itemId}/master.m3u8` | missing | Q53 | — |

### Environment — 6 operations (0 implemented, 0 partial, 0 stub, 6 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Environment/DefaultDirectoryBrowser` | missing | — | — |
| GET | `/Environment/DirectoryContents` | missing | Q3 | — |
| GET | `/Environment/Drives` | missing | — | — |
| GET | `/Environment/NetworkShares` | missing | — | — |
| GET | `/Environment/ParentPath` | missing | Q1 | — |
| POST | `/Environment/ValidatePath` | missing | B:ValidatePathDto | — |

### Filter — 2 operations (2 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Items/Filters` | implemented | Q4 | QueryFiltersLegacy shape; reads only parentId (ignores userId/includeItemTypes/mediaTypes) |
| GET | `/Items/Filters2` | implemented | Q10 | QueryFilters Genres NameGuidPair[]/Tags string[] with user/library/parentId/includeItemTypes scoping and indexed facet SQL; boolean params without local semantics ignored; official NFO Tags=[] versus local [fixture] divergence is allowlisted |

### Genres — 2 operations (2 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Genres` | implemented | Q18 | QueryResult of synthetic Genre DTOs with effective-user library/parental scope and self/admin userId ACL (unknown 404, Guid.Empty 400); supports startIndex/limit/searchTerm/parentId/name filters/sortOrder/enableTotalRecordCount; sortBy is name-only, fields/item-type/favorite/image flags ignored; facet page cap 500 |
| GET | `/Genres/{genreName}` | implemented | Q1 | — |

### HlsSegment — 5 operations (0 implemented, 0 partial, 1 stub, 4 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Audio/{itemId}/hls/{segmentId}/stream.aac` | missing | — | — |
| GET | `/Audio/{itemId}/hls/{segmentId}/stream.mp3` | missing | — | — |
| DELETE | `/Videos/ActiveEncodings` | stub | Q2 | no-op 204; ignores query/body |
| GET | `/Videos/{itemId}/hls/{playlistId}/stream.m3u8` | missing | — | — |
| GET | `/Videos/{itemId}/hls/{playlistId}/{segmentId}.{segmentContainer}` | missing | — | — |

### Image — 24 operations (20 implemented, 1 partial, 0 stub, 3 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Artists/{name}/Images/{imageType}/{imageIndex}` | missing | Q14 | — |
| DELETE | `/Branding/Splashscreen` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Branding/Splashscreen` | implemented | Q12 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Branding/Splashscreen` | implemented | B:image/* | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Genres/{name}/Images/{imageType}` | implemented | Q15 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Genres/{name}/Images/{imageType}/{imageIndex}` | implemented | Q14 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Items/{itemId}/Images` | implemented | — | ImageInfoDto omits Height/Width |
| DELETE | `/Items/{itemId}/Images/{imageType}` | implemented | Q1 | admin delete; drops whole image type; ignores imageIndex query |
| GET | `/Items/{itemId}/Images/{imageType}` | implemented | Q15 | serves original bytes; ignores imageIndex and resize/format/quality query params |
| POST | `/Items/{itemId}/Images/{imageType}` | implemented | B:image/* | admin upload; ignores imageIndex query |
| DELETE | `/Items/{itemId}/Images/{imageType}/{imageIndex}` | implemented | — | admin delete with official single-slot nonzero no-op and transactional Backdrop compaction; index 0 clears the legacy slot/files; 204 |
| GET | `/Items/{itemId}/Images/{imageType}/{imageIndex}` | implemented | Q14 | serves indexed original bytes with ETag/304/Range and detected JPEG/PNG type; Primary/Logo/Thumb use one slot and Backdrop is indexed; missing images use official JSON string/ProblemDetails shapes |
| POST | `/Items/{itemId}/Images/{imageType}/{imageIndex}` | implemented | B:image/* | admin raw/base64 upload capped at 4 MiB with bounded decode and disk metadata; Primary/Logo/Thumb nonzero maps to index 0 like official; Backdrop indexes preserved; legacy index 0 synchronized |
| POST | `/Items/{itemId}/Images/{imageType}/{imageIndex}/Index` | implemented | Q1 | admin Backdrop reorder with contiguous-index validation, transactional row shift and content-addressed files; Primary/Logo/Thumb reorder returns official 400 text; 204 on success |
| GET | `/Items/{itemId}/Images/{imageType}/{imageIndex}/{tag}/{format}/{maxWidth}/{maxHeight}/{percentPlayed}/{unplayedCount}` | partial | Q8 | returns original bytes; ignores imageIndex/tag/format/resize/percent |
| GET | `/MusicGenres/{name}/Images/{imageType}` | missing | Q15 | — |
| GET | `/MusicGenres/{name}/Images/{imageType}/{imageIndex}` | missing | Q14 | — |
| GET | `/Persons/{name}/Images/{imageType}` | implemented | Q15 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Persons/{name}/Images/{imageType}/{imageIndex}` | implemented | Q14 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Studios/{name}/Images/{imageType}` | implemented | Q15 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Studios/{name}/Images/{imageType}/{imageIndex}` | implemented | Q14 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| DELETE | `/UserImage` | implemented | Q1 | official /UserImage deletion from the shared user-image store; 204; subsequent GET returns ProblemDetails 404 |
| GET | `/UserImage` | implemented | Q16 | official /UserImage route serves the selected avatar bytes with detected content type and official ProblemDetails 404 when absent |
| POST | `/UserImage` | implemented | Q1 · B:image/* | official /UserImage raw/base64 avatar upload capped at 4 MiB; persists the same avatar store as legacy user-image routes; 204 |

### InstantMix — 8 operations (0 implemented, 0 partial, 0 stub, 8 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Albums/{itemId}/InstantMix` | missing | Q7 | — |
| GET | `/Artists/InstantMix` | missing | Q8 | — |
| GET | `/Artists/{itemId}/InstantMix` | missing | Q7 | — |
| GET | `/Items/{itemId}/InstantMix` | missing | Q7 | — |
| GET | `/MusicGenres/InstantMix` | missing | Q8 | — |
| GET | `/MusicGenres/{name}/InstantMix` | missing | Q7 | — |
| GET | `/Playlists/{itemId}/InstantMix` | missing | Q7 | — |
| GET | `/Songs/{itemId}/InstantMix` | missing | Q7 | — |

### ItemLookup — 11 operations (7 implemented, 0 partial, 0 stub, 4 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/Items/RemoteSearch/Apply/{itemId}` | implemented | Q1 · B:RemoteSearchResult | accepts Name/ProductionYear/Overview/ImageUrl/ProviderIds; background refresh; 204 |
| POST | `/Items/RemoteSearch/Book` | missing | B:BookInfoRemoteSearchQuery | — |
| POST | `/Items/RemoteSearch/BoxSet` | implemented | B:BoxSetInfoRemoteSearchQuery | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Items/RemoteSearch/Movie` | implemented | B:MovieInfoRemoteSearchQuery | returns 6-field RemoteSearchCandidate not 12-field RemoteSearchResult; reads SearchInfo.Name/Year and ItemId |
| POST | `/Items/RemoteSearch/MusicAlbum` | missing | B:AlbumInfoRemoteSearchQuery | — |
| POST | `/Items/RemoteSearch/MusicArtist` | missing | B:ArtistInfoRemoteSearchQuery | — |
| POST | `/Items/RemoteSearch/MusicVideo` | missing | B:MusicVideoInfoRemoteSearchQuery | — |
| POST | `/Items/RemoteSearch/Person` | implemented | B:PersonLookupInfoRemoteSearchQuery | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Items/RemoteSearch/Series` | implemented | B:SeriesInfoRemoteSearchQuery | returns 6-field RemoteSearchCandidate not 12-field RemoteSearchResult; reads SearchInfo.Name/Year and ItemId |
| POST | `/Items/RemoteSearch/Trailer` | implemented | B:TrailerInfoRemoteSearchQuery | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Items/{itemId}/ExternalIdInfos` | implemented | — | — |

### ItemRefresh — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/Items/{itemId}/Refresh` | implemented | Q5 | admin-only; background forced metadata+image refresh; ignores refresh mode query params |

### ItemUpdate — 3 operations (3 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/Items/{itemId}` | implemented | B:BaseItemDto | strict bounded metadata subset (Name/OriginalTitle/SortName/Overview/Taglines/ProductionYear/CommunityRating/OfficialRating/Genres/Tags/ProviderIds); empty/malformed/null/wrong types 400 ProblemDetails; {} returns safe 400 text without official subsequent-GET corruption; valid update 204 |
| POST | `/Items/{itemId}/ContentType` | implemented | Q1 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Items/{itemId}/MetadataEditor` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### Items — 4 operations (4 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Items` | implemented | Q86 | accepts 32 of 86 query params; skips COUNT when EnableTotalRecordCount=false |
| GET | `/UserItems/Resume` | implemented | Q15 | SQL startIndex/limit paging with independent totals; nonpositive limits return empty items while preserving total, negative start uses zero offset and echoes; disabled count is page length; self/admin userId path/query target ACL, strict Int32/booleans and DTO omissions; local positive cap 100 (official >100 and unknown-user shape PROBE-NEEDED) |
| GET | `/UserItems/{itemId}/UserData` | implemented | Q1 | reads caller state; ignores userId query; UserItemDataDto missing Likes/Rating |
| POST | `/UserItems/{itemId}/UserData` | implemented | Q1 · B:UpdateUserItemDataDto | writes caller state; ignores userId query; accepts PlaybackPositionTicks/Played/IsFavorite/PlayCount/LastPlayedDate; UserItemDataDto missing Likes/Rating |

### Library — 25 operations (23 implemented, 0 partial, 0 stub, 2 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Albums/{itemId}/Similar` | missing | Q4 | — |
| GET | `/Artists/{itemId}/Similar` | missing | Q4 | — |
| DELETE | `/Items` | implemented | Q1 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Items/Counts` | implemented | Q2 | ignores userId and isFavorite queries; Artist/Song/Album/MusicVideo/Trailer/Book/Program counts hard-coded 0 |
| DELETE | `/Items/{itemId}` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Items/{itemId}/Ancestors` | implemented | Q1 | — |
| GET | `/Items/{itemId}/CriticReviews` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Items/{itemId}/Download` | implemented | — | shared attachment download; redirect mode 302 unless attachment=1 |
| GET | `/Items/{itemId}/File` | implemented | — | shared attachment download; redirect mode 302 unless attachment=1 |
| GET | `/Items/{itemId}/Similar` | implemented | Q4 | reads limit only of 4 query params |
| GET | `/Items/{itemId}/ThemeMedia` | implemented | Q4 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Items/{itemId}/ThemeSongs` | implemented | Q4 | QueryResult lacks ThemeMediaResult.OwnerId; ignores userId/inheritFromParent/sortBy/sortOrder |
| GET | `/Items/{itemId}/ThemeVideos` | implemented | Q4 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Libraries/AvailableOptions` | implemented | Q2 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Library/Media/Updated` | implemented | B:MediaUpdateInfoDto | admin-only; reads Updates[].Path, ignores UpdateType; targeted scan or full-scan fallback; 204 |
| GET | `/Library/MediaFolders` | implemented | Q1 | — |
| POST | `/Library/Movies/Added` | implemented | Q2 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Library/Movies/Updated` | implemented | Q2 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Library/PhysicalPaths` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Library/Refresh` | implemented | — | admin+scanner guard for trigger; always 204 |
| POST | `/Library/Series/Added` | implemented | Q1 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Library/Series/Updated` | implemented | Q1 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Movies/{itemId}/Similar` | implemented | Q4 | reads limit only of 4 query params |
| GET | `/Shows/{itemId}/Similar` | implemented | Q4 | reads limit only of 4 query params |
| GET | `/Trailers/{itemId}/Similar` | implemented | Q4 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### LibraryStructure — 8 operations (8 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| DELETE | `/Library/VirtualFolders` | implemented | Q2 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Library/VirtualFolders` | implemented | — | VirtualFolderInfo maps 4/8 fields (missing LibraryOptions/PrimaryImageItemId/RefreshProgress/RefreshStatus) |
| POST | `/Library/VirtualFolders` | implemented | Q4 · B:AddVirtualFolderDto | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Library/VirtualFolders/LibraryOptions` | implemented | B:UpdateLibraryOptionsDto | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Library/VirtualFolders/Name` | implemented | Q3 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| DELETE | `/Library/VirtualFolders/Paths` | implemented | Q3 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Library/VirtualFolders/Paths` | implemented | Q1 · B:MediaPathDto | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Library/VirtualFolders/Paths/Update` | implemented | B:UpdateMediaPathRequestDto | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### LiveTv — 41 operations (0 implemented, 0 partial, 2 stub, 39 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/LiveTv/ChannelMappingOptions` | missing | Q1 | — |
| POST | `/LiveTv/ChannelMappings` | missing | B:SetChannelMappingDto | — |
| GET | `/LiveTv/Channels` | stub | Q21 | always empty QueryResult |
| GET | `/LiveTv/Channels/{channelId}` | missing | Q1 | — |
| GET | `/LiveTv/GuideInfo` | missing | — | — |
| GET | `/LiveTv/Info` | stub | — | always IsEnabled=false |
| DELETE | `/LiveTv/ListingProviders` | missing | Q1 | — |
| POST | `/LiveTv/ListingProviders` | missing | Q3 · B:ListingsProviderInfo | — |
| GET | `/LiveTv/ListingProviders/Default` | missing | — | — |
| GET | `/LiveTv/ListingProviders/Lineups` | missing | Q4 | — |
| GET | `/LiveTv/ListingProviders/SchedulesDirect/Countries` | missing | — | — |
| GET | `/LiveTv/LiveRecordings/{recordingId}/stream` | missing | — | — |
| GET | `/LiveTv/LiveStreamFiles/{streamId}/stream.{container}` | missing | — | — |
| GET | `/LiveTv/Programs` | missing | Q27 | — |
| POST | `/LiveTv/Programs` | missing | B:GetProgramsDto | — |
| GET | `/LiveTv/Programs/Recommended` | missing | Q16 | — |
| GET | `/LiveTv/Programs/{programId}` | missing | Q1 | — |
| GET | `/LiveTv/Recordings` | missing | Q19 | — |
| GET | `/LiveTv/Recordings/Folders` | missing | Q1 | — |
| GET | `/LiveTv/Recordings/Groups` | missing | Q1 | — |
| GET | `/LiveTv/Recordings/Groups/{groupId}` | missing | — | — |
| GET | `/LiveTv/Recordings/Series` | missing | Q14 | — |
| DELETE | `/LiveTv/Recordings/{recordingId}` | missing | — | — |
| GET | `/LiveTv/Recordings/{recordingId}` | missing | Q1 | — |
| GET | `/LiveTv/SeriesTimers` | missing | Q2 | — |
| POST | `/LiveTv/SeriesTimers` | missing | B:SeriesTimerInfoDto | — |
| DELETE | `/LiveTv/SeriesTimers/{timerId}` | missing | — | — |
| GET | `/LiveTv/SeriesTimers/{timerId}` | missing | — | — |
| POST | `/LiveTv/SeriesTimers/{timerId}` | missing | B:SeriesTimerInfoDto | — |
| GET | `/LiveTv/Timers` | missing | Q4 | — |
| POST | `/LiveTv/Timers` | missing | B:TimerInfoDto | — |
| GET | `/LiveTv/Timers/Defaults` | missing | Q1 | — |
| DELETE | `/LiveTv/Timers/{timerId}` | missing | — | — |
| GET | `/LiveTv/Timers/{timerId}` | missing | — | — |
| POST | `/LiveTv/Timers/{timerId}` | missing | B:TimerInfoDto | — |
| DELETE | `/LiveTv/TunerHosts` | missing | Q1 | — |
| POST | `/LiveTv/TunerHosts` | missing | B:TunerHostInfo | — |
| GET | `/LiveTv/TunerHosts/Types` | missing | — | — |
| GET | `/LiveTv/Tuners/Discover` | missing | Q1 | — |
| GET | `/LiveTv/Tuners/Discvover` | missing | Q1 | — |
| POST | `/LiveTv/Tuners/{tunerId}/Reset` | missing | — | — |

### Localization — 4 operations (4 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Localization/Countries` | implemented | — | — |
| GET | `/Localization/Cultures` | implemented | — | — |
| GET | `/Localization/Options` | implemented | — | static single LocalizationOption |
| GET | `/Localization/ParentalRatings` | implemented | — | — |

### Lyrics — 6 operations (0 implemented, 0 partial, 0 stub, 6 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| DELETE | `/Audio/{itemId}/Lyrics` | missing | — | — |
| GET | `/Audio/{itemId}/Lyrics` | missing | — | — |
| POST | `/Audio/{itemId}/Lyrics` | missing | Q1 · B:text/plain | — |
| GET | `/Audio/{itemId}/RemoteSearch/Lyrics` | missing | — | — |
| POST | `/Audio/{itemId}/RemoteSearch/Lyrics/{lyricId}` | missing | — | — |
| GET | `/Providers/Lyrics/{lyricId}` | missing | — | — |

### MediaInfo — 5 operations (3 implemented, 0 partial, 0 stub, 2 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Items/{itemId}/PlaybackInfo` | implemented | Q1 | optional ErrorCode; self/admin query userId target with target library/parental ACL; honors MediaSourceId/AudioStreamIndex/SubtitleStreamIndex query overrides |
| POST | `/Items/{itemId}/PlaybackInfo` | implemented | Q14 · B:PlaybackInfoDto | strict bounded PlaybackInfoDto decoding; empty/null 200, malformed/trailing/wrong types 400; body UserId ignored while query userId uses self/admin target ACL; honors source overrides and optional ErrorCode |
| POST | `/LiveStreams/Close` | missing | Q1 | — |
| POST | `/LiveStreams/Open` | missing | Q12 · B:OpenLiveStreamDto | — |
| GET | `/Playback/BitrateTest` | implemented | Q1 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### MediaSegments — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/MediaSegments/{itemId}` | implemented | Q1 | — |

### Movies — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Movies/Recommendations` | implemented | Q5 | reads parentId/limit only; one SimilarToRecentlyPlayed recommendation when history exists; otherwise [] |

### MusicGenres — 2 operations (0 implemented, 0 partial, 1 stub, 1 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/MusicGenres` | stub | Q18 | always empty QueryResult |
| GET | `/MusicGenres/{genreName}` | missing | Q1 | — |

### Package — 6 operations (0 implemented, 0 partial, 0 stub, 6 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Packages` | missing | — | — |
| POST | `/Packages/Installed/{name}` | missing | Q3 | — |
| DELETE | `/Packages/Installing/{packageId}` | missing | — | — |
| GET | `/Packages/{name}` | missing | Q1 | — |
| GET | `/Repositories` | missing | — | — |
| POST | `/Repositories` | missing | B:array<RepositoryInfo> | — |

### Persons — 2 operations (2 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Persons` | implemented | Q13 | QueryResult of synthetic Person DTOs with effective-user library/parental scope and self/admin userId ACL; supports searchTerm/limit/personTypes/excludePersonTypes/appearsInItemId plus non-official startIndex/sortOrder; sortBy ignored; fields/filters/favorite/userdata/image flags ignored; limit over 200 currently falls back to 50 |
| GET | `/Persons/{name}` | implemented | Q1 | — |

### Playlists — 11 operations (11 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/Playlists` | implemented | Q4 · B:CreatePlaylistDto | supports Name/Ids/UserId/MediaType/Users/IsPublic via query or JSON; JSON body-only defaults IsPublic true while query-only creates private; owner/admin ACL; lenient superset merges partial bodies; missing Name 400 ProblemDetails, neither body nor query Name 500 text/plain, unknown items 400 text/plain |
| GET | `/Playlists/{playlistId}` | implemented | — | PlaylistDto OpenAccess/Shares/ItemIds; visible to owner, shares, or OpenAccess; invisible private playlist 404 Playlist not found; malformed GUID 400 ProblemDetails |
| POST | `/Playlists/{playlistId}` | implemented | B:UpdatePlaylistDto | owner or CanEdit share ACL; updates Name/Ids/Users/IsPublic and ignores Overview like official; empty JSON object 204 no-op; malformed or empty body 400 ProblemDetails; invisible private playlist 404 Playlist not found |
| DELETE | `/Playlists/{playlistId}/Items` | implemented | Q1 | entryIds query with owner/CanEdit share ACL; unknown entries 204 no-op |
| GET | `/Playlists/{playlistId}/Items` | implemented | Q8 | adds PlaylistItemId; honors userId query; paging/fields/images ignored; invisible private playlists 404 Playlist not found |
| POST | `/Playlists/{playlistId}/Items` | implemented | Q2 | ids query with owner/CanEdit share ACL; Guid.Empty item id 400 text/plain, unknown non-empty items 204 no-op; honors userId query with admin restriction |
| POST | `/Playlists/{playlistId}/Items/{itemId}/Move/{newIndex}` | implemented | — | — |
| GET | `/Playlists/{playlistId}/Users` | implemented | — | owner-only list of PlaylistUserPermissions; shared/non-owner 403 empty; invisible private playlist 404 Playlist not found |
| DELETE | `/Playlists/{playlistId}/Users/{userId}` | implemented | — | validates visibility, editability, and target share; official 10.10.7 reference-equality bug makes it a 204 no-op leaving share intact; missing share 404 User permissions not found |
| GET | `/Playlists/{playlistId}/Users/{userId}` | implemented | — | owner branch returns caller owner permissions; CanEdit shares inspect any share; read-only shares only self; missing share 404 User permissions not found |
| POST | `/Playlists/{playlistId}/Users/{userId}` | implemented | B:UpdatePlaylistUserDto | owner-only share add/update honoring CanEdit (default false); Tektifin leniently allows owner-add on private playlists where official 10.10.7 returns 500 |

### Playstate — 9 operations (9 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| DELETE | `/PlayingItems/{itemId}` | implemented | Q5 | stop alias through the P1-7 lifecycle; applies official position thresholds, nil-position completion and Failed no-op; exact repeated stop is deduped so play count/history/scrobble/UserDataChanged are not duplicated; 204 |
| POST | `/PlayingItems/{itemId}` | implemented | Q7 | start alias through the P1-7 lifecycle; increments PlayCount and sets LastPlayedDate; maps playSessionId/mediaSourceId/positionTicks/playMethod/canSeek/isPaused/isMuted/stream-index query fields; 204 |
| POST | `/PlayingItems/{itemId}/Progress` | implemented | Q11 | progress alias through the P1-7 lifecycle; applies official 5/90/300 resume thresholds without incrementing PlayCount; maps position/pause/mute/seek/stream-index query fields; 204 |
| POST | `/Sessions/Playing` | implemented | B:PlaybackStartInfo | strict bounded PlaybackStartInfo decoding; start increments PlayCount and sets LastPlayedDate; projects active PlayState/queue state; empty/malformed bodies 400 and empty object returns idle 204 |
| POST | `/Sessions/Playing/Ping` | implemented | Q1 | — |
| POST | `/Sessions/Playing/Progress` | implemented | B:PlaybackProgressInfo | strict bounded PlaybackProgressInfo decoding; applies official resume thresholds; projects nullable PositionTicks and full PlayState; nonempty queues update queue/FullItems while empty queues preserve them; empty object returns idle 204 |
| POST | `/Sessions/Playing/Stopped` | implemented | B:PlaybackStopInfo | strict bounded PlaybackStopInfo decoding; handles Failed and negative positions, applies official stop thresholds, assigns non-nil queues while retaining FullItems, and dedupes exact repeated stops; 204 |
| DELETE | `/UserPlayedItems/{itemId}` | implemented | Q1 | — |
| POST | `/UserPlayedItems/{itemId}` | implemented | Q2 | — |

### Plugins — 9 operations (0 implemented, 0 partial, 1 stub, 8 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Plugins` | stub | — | always [] |
| DELETE | `/Plugins/{pluginId}` | missing | — | — |
| GET | `/Plugins/{pluginId}/Configuration` | missing | — | — |
| POST | `/Plugins/{pluginId}/Configuration` | missing | — | — |
| POST | `/Plugins/{pluginId}/Manifest` | missing | — | — |
| DELETE | `/Plugins/{pluginId}/{version}` | missing | — | — |
| POST | `/Plugins/{pluginId}/{version}/Disable` | missing | — | — |
| POST | `/Plugins/{pluginId}/{version}/Enable` | missing | — | — |
| GET | `/Plugins/{pluginId}/{version}/Image` | missing | — | — |

### QuickConnect — 4 operations (4 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/QuickConnect/Authorize` | implemented | Q2 | — |
| GET | `/QuickConnect/Connect` | implemented | Q1 | returns 4/8 QuickConnectResult fields (Authenticated, Secret, Code, DateAdded) |
| GET | `/QuickConnect/Enabled` | implemented | — | — |
| POST | `/QuickConnect/Initiate` | implemented | — | — |

### RemoteImage — 3 operations (3 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Items/{itemId}/RemoteImages` | implemented | Q5 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Items/{itemId}/RemoteImages/Download` | implemented | Q2 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Items/{itemId}/RemoteImages/Providers` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### ScheduledTasks — 5 operations (5 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/ScheduledTasks` | implemented | Q2 | real RefreshLibrary scan task only (official lists 19; no fabricated maintenance/transcode tasks); isHidden/isEnabled filters; TaskInfo state/triggers and in-process LastExecutionResult when available |
| DELETE | `/ScheduledTasks/Running/{taskId}` | implemented | — | admin-only official RefreshLibrary ID; cancels the active asynchronous scanner when supported and idle stop is idempotent 204; unknown task 404 |
| POST | `/ScheduledTasks/Running/{taskId}` | implemented | — | admin-only official RefreshLibrary ID; triggers the existing asynchronous library scanner; 204; unknown task 404 |
| GET | `/ScheduledTasks/{taskId}` | implemented | — | admin-only real RefreshLibrary task by stable official ID; state/triggers/description and in-process LastExecutionResult when available; unknown task 404 |
| POST | `/ScheduledTasks/{taskId}/Triggers` | implemented | B:array<TaskTriggerInfo> | admin-only bounded 16 KiB Interval/Daily/Weekly trigger validation and persistence for the real scan task; 204; unknown task 404 |

### Search — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Search/Hints` | implemented | Q18 | effective-user library/parental scope and self/admin userId ACL; supports searchTerm/startIndex/limit/includeItemTypes/excludeItemTypes/parentId/isMovie/isSeries; mediaTypes parsed but ignored; isNews/isKids/isSports and includePeople/Media/Genres/Studios/Artists unsupported; SearchHint maps 13/29 fields and adds SeriesId |

### Session — 16 operations (16 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Auth/PasswordResetProviders` | implemented | — | returns Default Password Reset Provider with the official provider ID; no outbound calls |
| GET | `/Auth/Providers` | implemented | — | returns the configured default authentication provider NameIdPair (Default and official provider ID); no outbound calls |
| GET | `/Sessions` | implemented | Q3 | SessionInfoDto 29/29 and PlayerStateInfo 12/12; idle top-level Tier 1 shape matches without a session allowlist; persists capabilities/viewing/custom name and own HTTP RemoteEndPoint; admin active streams included; active queue/FullItems/repeat/volume/pause projection is shared by HTTP/WebSocket; session query filters, other-session endpoint mapping and transcoding remain |
| POST | `/Sessions/Capabilities` | implemented | Q5 | persists bounded 4 KiB per-session PlayableMediaTypes/SupportedCommands/SupportsMediaControl/SupportsPersistentIdentifier from repeated/CSV query or JSON and reflects them in Sessions; cross-session id rejected; DeviceProfile/transcode not enabled |
| POST | `/Sessions/Capabilities/Full` | implemented | Q1 · B:ClientCapabilitiesDto | accepts full JSON capabilities with official GeneralCommandType enum validation and the 4 KiB store bound; reflects them in Sessions; cross-session id rejected; DeviceProfile/transcode not enabled |
| POST | `/Sessions/Logout` | implemented | — | — |
| POST | `/Sessions/Viewing` | implemented | Q2 | persists the current session NowViewingItem after item ACL and reflects it in Sessions/WebSocket snapshots; mismatched sessionId rejected; admin cross-session target not implemented |
| POST | `/Sessions/{sessionId}/Command` | implemented | B:GeneralCommand | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Sessions/{sessionId}/Command/{command}` | implemented | — | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Sessions/{sessionId}/Message` | implemented | B:MessageCommand | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Sessions/{sessionId}/Playing` | implemented | Q7 | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Sessions/{sessionId}/Playing/{command}` | implemented | Q2 | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Sessions/{sessionId}/System/{command}` | implemented | — | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| DELETE | `/Sessions/{sessionId}/User/{userId}` | implemented | — | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Sessions/{sessionId}/User/{userId}` | implemented | — | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Sessions/{sessionId}/Viewing` | implemented | Q3 | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |

### Startup — 7 operations (0 implemented, 0 partial, 0 stub, 7 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/Startup/Complete` | missing | — | — |
| GET | `/Startup/Configuration` | missing | — | — |
| POST | `/Startup/Configuration` | missing | B:StartupConfigurationDto | — |
| GET | `/Startup/FirstUser` | missing | — | — |
| POST | `/Startup/RemoteAccess` | missing | B:StartupRemoteAccessDto | — |
| GET | `/Startup/User` | missing | — | — |
| POST | `/Startup/User` | missing | B:StartupUserDto | — |

### Studios — 2 operations (2 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Studios` | implemented | Q17 | QueryResult of synthetic Studio DTOs with effective-user library/parental scope and self/admin userId ACL; supports startIndex/limit/searchTerm/parentId/name filters/enableTotalRecordCount plus non-official sortOrder; sortBy ignored; fields/item-type/favorite/userdata/image flags ignored; facet page cap 500 |
| GET | `/Studios/{name}` | implemented | Q1 | — |

### Subtitle — 10 operations (9 implemented, 0 partial, 0 stub, 1 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/FallbackFont/Fonts` | implemented | — | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/FallbackFont/Fonts/{name}` | implemented | — | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Items/{itemId}/RemoteSearch/Subtitles/{language}` | implemented | Q1 | returns 6/16 RemoteSubtitleInfo fields |
| POST | `/Items/{itemId}/RemoteSearch/Subtitles/{subtitleId}` | implemented | — | — |
| GET | `/Providers/Subtitles/Subtitles/{subtitleId}` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/Videos/{itemId}/Subtitles` | implemented | B:UploadSubtitleDto | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| DELETE | `/Videos/{itemId}/Subtitles/{index}` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Videos/{itemId}/{mediaSourceId}/Subtitles/{index}/subtitles.m3u8` | missing | Q1 | 6-segment subtitle branch reaches text handler with m3u8 ext; no HLS playlist |
| GET | `/Videos/{routeItemId}/{routeMediaSourceId}/Subtitles/{routeIndex}/Stream.{routeFormat}` | implemented | Q8 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Videos/{routeItemId}/{routeMediaSourceId}/Subtitles/{routeIndex}/{routeStartPositionTicks}/Stream.{routeFormat}` | implemented | Q8 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### Suggestions — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Items/Suggestions` | implemented | Q6 | reads limit/type subset of 6 query params |

### SyncPlay — 21 operations (21 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/SyncPlay/Buffering` | implemented | B:BufferRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/Join` | implemented | B:JoinGroupRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/Leave` | implemented | — | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/SyncPlay/List` | implemented | — | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/MovePlaylistItem` | implemented | B:MovePlaylistItemRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/New` | implemented | B:NewGroupRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/NextItem` | implemented | B:NextItemRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/Pause` | implemented | — | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/Ping` | implemented | B:PingRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/PreviousItem` | implemented | B:PreviousItemRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/Queue` | implemented | B:QueueRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/Ready` | implemented | B:ReadyRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/RemoveFromPlaylist` | implemented | B:RemoveFromPlaylistRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/Seek` | implemented | B:SeekRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/SetIgnoreWait` | implemented | B:IgnoreWaitRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/SetNewQueue` | implemented | B:PlayRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/SetPlaylistItem` | implemented | B:SetPlaylistItemRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/SetRepeatMode` | implemented | B:SetRepeatModeRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/SetShuffleMode` | implemented | B:SetShuffleModeRequestDto | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/Stop` | implemented | — | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |
| POST | `/SyncPlay/Unpause` | implemented | — | Phase 4 SyncPlay verified (unit/race + Tier 1/2 10.10.7 harness) |

### System — 10 operations (7 implemented, 0 partial, 0 stub, 3 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/System/Endpoint` | implemented | — | derives IsLocal/IsInNetwork from trusted-proxy client IP and configured LAN CIDRs instead of a static response |
| GET | `/System/Info` | implemented | — | missing PackageName; adds ServerType |
| GET | `/System/Info/Public` | implemented | — | — |
| GET | `/System/Logs` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/System/Logs/Log` | implemented | Q1 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/System/Ping` | implemented | — | — |
| POST | `/System/Ping` | implemented | — | — |
| POST | `/System/Restart` | missing | — | — |
| POST | `/System/Shutdown` | missing | — | — |
| GET | `/System/WakeOnLanInfo` | missing | — | — |

### TimeSync — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/GetUtcTime` | implemented | — | returns RequestReceptionTime/ResponseTransmissionTime as ISO-8601 UTC timestamps; no timer or goroutine |

### Tmdb — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Tmdb/ClientConfiguration` | implemented | — | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |

### Trailers — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Trailers` | implemented | Q84 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |

### Trickplay — 2 operations (2 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Videos/{itemId}/Trickplay/{width}/tiles.m3u8` | implemented | Q1 | serves pre-generated trickplay playlists only; never generates tiles |
| GET | `/Videos/{itemId}/Trickplay/{width}/{index}.jpg` | implemented | Q1 | serves pre-generated tiles only; never generates tiles |

### TvShows — 4 operations (4 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Shows/NextUp` | implemented | Q15 | self/admin userId target ACL; strict Int32/boolean parsing and UserData/image omission; set-based SQL startIndex/limit paging without the legacy 100-series window; independent eligible-candidate total survives empty/deep/nonpositive-limit pages while disabled count is 0; seriesId/parentId/enableResumable and pinned-series ACL preserved; nextUpDateCutoff (zero officially 400), disableFirstEpisode, enableRewatching, fields/imageTypeLimit/enableImageTypes, unknown-user shape, and no-remaining-episode total semantics PROBE-NEEDED |
| GET | `/Shows/Upcoming` | implemented | Q9 | SQL startIndex/limit paging with page-length totals enabled/disabled; zero limit empty, negative limit defaults 30, negative start uses zero offset and echoes; self/admin userId target ACL, strict Int32/booleans and DTO omissions; local positive cap 100 (official >100 and unknown-user shape PROBE-NEEDED) |
| GET | `/Shows/{seriesId}/Episodes` | implemented | Q14 | honors season/startIndex/limit/sortBy subset; BaseItemDto field omissions apply |
| GET | `/Shows/{seriesId}/Seasons` | implemented | Q9 | BaseItemDto field omissions apply; ignores image/userdata query params |

### UniversalAudio — 1 operations (0 implemented, 0 partial, 0 stub, 1 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Audio/{itemId}/universal` | missing | Q18 | — |

### User — 14 operations (14 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Users` | implemented | Q2 | bare safe UserDto array for every authenticated caller including non-admin; strict isHidden/isDisabled equality filters with invalid boolean 400 ProblemDetails; credentials excluded through toUserDto; no startIndex/limit QueryResult paging |
| POST | `/Users` | implemented | Q1 · B:UserDto | legacy UpdateUser renames Name and persists/merges full 16-field Configuration; admin/self/EnableUserPreferenceAccess ACL; lenient partial bodies accepted unlike official UserDto model validation |
| POST | `/Users/AuthenticateByName` | implemented | B:AuthenticateUserByName | accepts Username and Pw (plus Password alias); returns AuthenticationResult |
| POST | `/Users/AuthenticateWithQuickConnect` | implemented | B:QuickConnectDto | — |
| POST | `/Users/Configuration` | implemented | Q1 · B:UserConfiguration | full 16-field UserConfiguration persisted (incl CastReceiverId); query userId and admin/self/preference ACL; omitted fields merge with current values as a lenient superset; invalid CastReceiverId keeps prior valid receiver |
| POST | `/Users/ForgotPassword` | implemented | B:ForgotPasswordDto | local existing user writes mode-0600 passwordreset<id>.json with 30-minute PIN and returns PinCode; unknown/remote returns InNetworkRequired; default provider fallback matches official |
| POST | `/Users/ForgotPassword/Pin` | implemented | B:ForgotPasswordPinDto | redeems matching reset files (hyphen-insensitive PIN match), stores submitted PIN as password, deletes files; expired files pruned on redemption; unmatched returns 404 production text |
| GET | `/Users/Me` | implemented | — | — |
| POST | `/Users/New` | implemented | B:CreateUserByName | optional/empty/short passwords accepted; 10.10.7 defaults (IsHidden=true, HidePlayedInLatest=true, CastReceiverId=F007D354); admin elevation only; username regex validation |
| POST | `/Users/Password` | implemented | Q1 · B:UpdateUserPassword | honors userId query and legacy route; CurrentPw/NewPw/ResetPassword; ignores legacy CurrentPassword like official; admin changing another skips current check; password changes revoke other non-API-key sessions; ResetPassword clears non-admin password without revoking |
| GET | `/Users/Public` | implemented | — | — |
| DELETE | `/Users/{userId}` | implemented | — | — |
| GET | `/Users/{userId}` | implemented | — | — |
| POST | `/Users/{userId}/Policy` | implemented | B:UserPolicy | persists full 43-field UserPolicy incl extras/schedules (transcode flags inert); last-admin/admin-disable/last-enabled guards; disabling revokes other non-API-key sessions; partial payloads merge leniently vs official required provider IDs; EnableLyricManagement round-trips true while official 10.10.7 DTO hardcodes false |

### UserLibrary — 10 operations (10 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Items/Latest` | implemented | Q11 | bare array; startIndex is parsed but ignored; zero limit returns empty while negative/oversized values use the existing default 16; strict Int32/booleans; self/admin path/query userId target ACL with target UserData and library scope; DTO omissions and real store-error mapping; official deep >100 and unknown-user shapes PROBE-NEEDED |
| GET | `/Items/Root` | implemented | Q1 | — |
| GET | `/Items/{itemId}` | implemented | Q1 | detail mapping; BaseItemDto covers 55/153 official fields |
| GET | `/Items/{itemId}/Intros` | implemented | Q1 | returns local Item.Segments of type Intro as virtual BaseItemDto entries and an empty QueryResult when none; separate intro media files are not synthesized and non-empty official wire shape remains unprobed |
| GET | `/Items/{itemId}/LocalTrailers` | implemented | Q1 | bare BaseItemDto[]; Trailer rows only; limit 50 |
| GET | `/Items/{itemId}/SpecialFeatures` | implemented | Q1 | bare BaseItemDto[]; Extra rows only; limit 100 |
| DELETE | `/UserFavoriteItems/{itemId}` | implemented | Q1 | — |
| POST | `/UserFavoriteItems/{itemId}` | implemented | Q1 | — |
| DELETE | `/UserItems/{itemId}/Rating` | implemented | Q1 | self/admin userId ACL; clears Likes/Rating while preserving other user data; returns UserItemDataDto |
| POST | `/UserItems/{itemId}/Rating` | implemented | Q2 | self/admin userId ACL; likes=true maps to Likes=true/Rating=10, false to Likes=false/Rating=1, omitted clears both; invalid likes 400 ProblemDetails; returns UserItemDataDto |

### UserViews — 2 operations (2 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/UserViews` | implemented | Q4 | self/admin userId targeting with /Users/{userId}/Views alias and path precedence; non-admin cross-user 403 text/plain; applies target libraries/OrderedViews/MyMediaExcludes and includeHidden; ignores paging/includeExternalContent/presetViews including invalid presetViews; unknown-user shape PROBE-NEEDED; legacy /library/mediafolders stays caller-scoped |
| GET | `/UserViews/GroupingOptions` | implemented | Q1 | returns the target user accessible library root views as SpecialViewOptionDto Id/Name; self/admin ACL; controller alias shares the implementation |

### VideoAttachments — 1 operations (1 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Videos/{videoId}/{mediaSourceId}/Attachments/{index}` | implemented | — | Phase 3 verified (unit/race + Tier 1/2 10.10.7 harness) |

### Videos — 5 operations (5 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| POST | `/Videos/MergeVersions` | implemented | Q1 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Videos/{itemId}/AdditionalParts` | implemented | Q1 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| DELETE | `/Videos/{itemId}/AlternateSources` | implemented | — | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Videos/{itemId}/stream` | implemented | Q51 | direct-play only; honors mediaSourceId; ignores transcoding/startTicks query params |
| GET | `/Videos/{itemId}/stream.{container}` | implemented | Q50 | direct-play only; honors mediaSourceId; container suffix ignored; ignores transcoding query params |

### Years — 2 operations (2 implemented, 0 partial, 0 stub, 0 missing)

| Method | Path | Status | Contract | Gap / evidence |
|---|---|---|---|---|
| GET | `/Years` | implemented | Q15 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
| GET | `/Years/{year}` | implemented | Q1 | Phase 2 verified (unit/race + Tier 1/2 10.10.7 harness) |
<!-- END GENERATED:versus-appendix-a -->

## Appendix B: Controller-only routes (35)

Extracted from the 10.10.7 core controller attributes, excluding routes that match the OpenAPI method+path shape. Support counts: **18 supported, 6 partial, 2 stub, 9 missing**.

| Method | Controller-only path | Controller | Tektifin support | Evidence / gap |
|---|---|---|---|---|
| GET | `/QuickConnect/Initiate` | QuickConnectController | supported | GET alias; official spec only declares POST /QuickConnect/Initiate. |
| POST | `/System/MediaEncoder/Path` | ConfigurationController | missing | No encoder path configuration (zero-transcode anti-goal). |
| POST | `/Users/{userId}` | UserController | missing | No legacy update-user alias; spec uses POST /Users. |
| POST | `/Users/{userId}/Authenticate` | UserController | missing | Legacy per-user authenticate alias not dispatched. |
| POST | `/Users/{userId}/Configuration` | UserController | supported | Targets path UID with self/admin check; full 16-field UserConfiguration body with merge semantics. |
| POST | `/Users/{userId}/EasyPassword` | UserController | missing | No easy-password/PIN support. |
| DELETE | `/Users/{userId}/FavoriteItems/{itemId}` | UserLibraryController | supported | Removes favorite via caller state; ignores path `userId`. |
| POST | `/Users/{userId}/FavoriteItems/{itemId}` | UserLibraryController | supported | Sets favorite via caller state; ignores path `userId`. |
| GET | `/Users/{userId}/GroupingOptions` | UserViewsController | stub | Always returns `[]`. |
| DELETE | `/Users/{userId}/Images/{imageType}` | ImageController | partial | Targets self/admin; always deletes `Primary`, ignoring `imageType`. |
| GET | `/Users/{userId}/Images/{imageType}` | ImageController | partial | Public read; always serves `Primary`, ignoring `imageType`. |
| POST | `/Users/{userId}/Images/{imageType}` | ImageController | partial | Self/admin upload; always writes `Primary`, ignoring `imageType`. |
| GET | `/Users/{userId}/Images/{imageType}/{imageIndex}` | ImageController | partial | Always serves `Primary`; ignores type and index. |
| DELETE | `/Users/{userId}/Images/{imageType}/{index}` | ImageController | partial | Always deletes `Primary`; ignores type and index. |
| POST | `/Users/{userId}/Images/{imageType}/{index}` | ImageController | partial | Always writes `Primary`; ignores type and index. |
| GET | `/Users/{userId}/Items` | ItemsController | supported | Uses caller ACL/user data; ignores path `userId`. |
| GET | `/Users/{userId}/Items/Latest` | UserLibraryController | supported | Uses caller ACL/user data; ignores path `userId`. |
| GET | `/Users/{userId}/Items/Resume` | ItemsController | supported | Uses caller ACL/user data; ignores path `userId`. |
| GET | `/Users/{userId}/Items/Root` | UserLibraryController | supported | Returns the virtual root for the caller. |
| GET | `/Users/{userId}/Items/{itemId}` | UserLibraryController | supported | Uses caller via `handleGetItem`; ignores path `userId`. |
| GET | `/Users/{userId}/Items/{itemId}/Intros` | UserLibraryController | stub | Always returns an empty QueryResult. |
| GET | `/Users/{userId}/Items/{itemId}/LocalTrailers` | UserLibraryController | supported | Uses caller; Trailer rows only, limit 50. |
| DELETE | `/Users/{userId}/Items/{itemId}/Rating` | UserLibraryController | missing | Rating endpoints are absent. |
| POST | `/Users/{userId}/Items/{itemId}/Rating` | UserLibraryController | missing | Rating endpoints are absent. |
| GET | `/Users/{userId}/Items/{itemId}/SpecialFeatures` | UserLibraryController | supported | Uses caller; Extra rows only, limit 100. |
| GET | `/Users/{userId}/Items/{itemId}/UserData` | ItemsController | supported | Honors path `userId` with self-or-admin check; UserItemDataDto lacks `Likes`/`Rating`. |
| POST | `/Users/{userId}/Items/{itemId}/UserData` | ItemsController | supported | Honors path `userId` with self-or-admin check; accepts the 5-field partial update subset. |
| POST | `/Users/{userId}/Password` | UserController | supported | Targets path UID with self/admin check; admin skips current-password check; accepts `CurrentPw`/`NewPw`/`ResetPassword`, ignores `CurrentPassword`. |
| DELETE | `/Users/{userId}/PlayedItems/{itemId}` | PlaystateController | supported | Marks unplayed via caller state; ignores path `userId`. |
| POST | `/Users/{userId}/PlayedItems/{itemId}` | PlaystateController | supported | Marks played via caller state; ignores path `userId`. |
| DELETE | `/Users/{userId}/PlayingItems/{itemId}` | PlaystateController | missing | Legacy playing-items control aliases are absent. |
| POST | `/Users/{userId}/PlayingItems/{itemId}` | PlaystateController | missing | Legacy playing-items control aliases are absent. |
| POST | `/Users/{userId}/PlayingItems/{itemId}/Progress` | PlaystateController | missing | Legacy playing-items progress alias is absent. |
| GET | `/Users/{userId}/Suggestions` | SuggestionsController | supported | Uses caller; ignores path `userId`. |
| GET | `/Users/{userId}/Views` | UserViewsController | supported | Uses caller; ignores path `userId`. |

## Appendix C: Non-spec and extra routes

| Route pattern | Classification | Notes |
|---|---|---|
| GET `/healthz` | custom public | Tektifin-only liveness probe (`{"ok":true,"server":...}`), not Jellyfin. |
| GET `/socket` | real Jellyfin WebSocket, absent from OpenAPI | RFC 6455 hub (`KeepAlive`, `ForceKeepAlive`, `SessionsStart`, `UserDataChanged`, `LibraryChanged`), auth required, bounded clients. |
| GET `/System/Info/Storage` | forward-compatible | Custom 7-folder storage path map; becomes an official 12.4.0 route but is outside the 10.10.7 score. |
| GET `/Shows/{seriesId}/NextUp` | custom alias | Pins the series and delegates to `/Shows/NextUp`; not in the 10.10.7 spec or core controller route set. |
| GET `/UserItems/ItemUserData?itemId=` | custom legacy alias | Reads caller user data; not in 10.10.7 OpenAPI/controllers. |
| POST `/Users/{userId}/Items/{itemId}/HideFromResume` | custom extra | Dismiss-from-Continue-Watching toggle for the Web UI; unsupported by stock 10.10.7 routes. |
| GET `/Videos/{itemId}/DirectUrl` | custom extra | Web UI JSON with signed direct URL plus proxy fallback; not a Jellyfin API route. |
| GET `/Videos/{itemId}/Subtitles/{index}/Stream.{format}` | custom 5-segment alias | Non-standard subtitle route alias; official templates use 6 or 7 segments. |
| GET `/Users/{userId}/Items/{itemId}/ThemeMedia` | custom user-scoped aliases | Three non-spec user-scoped routes (`ThemeMedia`, `ThemeSongs`, `ThemeVideos`) delegate to the item theme handler. |
| GET `/Playlists` | extra method on spec path | Custom playlist list (QueryResult); official 10.10.7 only has POST `/Playlists`. |
| GET `/Collections` | extra method on spec path | Custom collection list (QueryResult); official 10.10.7 only has POST `/Collections`. |
| GET `/Collections/{collectionId}/Items` | extra method on spec path | Custom collection item list; official controller only has POST/DELETE on this path. |
