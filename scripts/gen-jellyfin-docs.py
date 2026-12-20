#!/usr/bin/env python3
"""Regenerate and verify the data-driven Jellyfin 10.10.7 audit/roadmap docs.

Sources (all checked in under internal/jellyfin/testdata/jellyfin-10.10.7):
  contract.json   compact OpenAPI projection
  coverage.json   362-operation status/notes table
  dto_gaps.json   DTO JSON field-set snapshot
  golden/*.json   Tier 1 capture + explicit divergence allowlist

Usage:
  python3 scripts/gen-jellyfin-docs.py           # rewrite generated blocks
  python3 scripts/gen-jellyfin-docs.py --check   # fail if docs drift from data
"""

from __future__ import annotations

import argparse
import collections
import json
import re
import sys
from pathlib import Path
from typing import Any, Callable

ROOT = Path(__file__).resolve().parents[1]
DATA_DIR = ROOT / "internal/jellyfin/testdata/jellyfin-10.10.7"
VERSUS_PATH = ROOT / "docs/jellyfin-api-versus.md"
ROADMAP_PATH = ROOT / "docs/jellyfin-api-roadmap.md"
SPEC_SHA256 = "ac915696049d5c5466444b1c00c1906f7d02a54f90e6a7ba117fa7bc99332664"
BUCKET_ORDER = ["P1", "P2", "P3", "P4", "ANTI", "DEFER"]
BUCKET_LABELS = {
    "P1": "Phase 1 — Core client parity",
    "P2": "Phase 2 — Library/admin completeness",
    "P3": "Phase 3 — Remote control & long-tail",
    "P4": "Phase 4 — SyncPlay",
    "ANTI": "Anti-goal",
    "DEFER": "Deferred music/books",
}
BUCKET_SHORT = {
    "P1": "Phase 1",
    "P2": "Phase 2",
    "P3": "Phase 3",
    "P4": "Phase 4",
    "ANTI": "Anti-goal",
    "DEFER": "Deferred music/books",
}
NUMBER_WORDS = {
    0: "zero", 1: "one", 2: "two", 3: "three", 4: "four", 5: "five",
    6: "six", 7: "seven", 8: "eight", 9: "nine", 10: "ten",
}


def esc(value: Any) -> str:
    return str(value).replace("|", "\\|").replace("\n", "<br>")


def md_table(headers: list[str], rows: list[list[Any]]) -> str:
    out = ["| " + " | ".join(headers) + " |", "|" + "|".join(["---"] * len(headers)) + "|"]
    for row in rows:
        out.append("| " + " | ".join(esc(cell) for cell in row) + " |")
    return "\n".join(out)


def load_json(path: Path) -> Any:
    return json.loads(path.read_text())


def op_key(op: dict[str, Any]) -> tuple[str, str]:
    return op["method"], op["path"]


def contract_label(op: dict[str, Any]) -> str:
    parts: list[str] = []
    query = op.get("query") or []
    if query:
        parts.append(f"Q{len(query)}")
    body = op.get("body")
    if body:
        media_types = body.get("mediaTypes") or []
        if "application/json" in media_types:
            parts.append("B:" + body.get("schema", "inline"))
        else:
            parts.append("B:" + "/".join(media_types))
    return " · ".join(parts) if parts else "—"


def classify_bucket(row: dict[str, Any]) -> str:
    """Deterministic roadmap disposition for one non-implemented operation."""
    method, path, tag = row["method"], row["path"], row["tag"]
    if tag == "SyncPlay":
        return "P4"
    if tag in {"InstantMix", "Lyrics", "Artists", "MusicGenres"}:
        return "DEFER"
    if path in {
        "/Albums/{itemId}/Similar", "/Artists/{itemId}/Similar",
        "/Items/RemoteSearch/Book", "/Items/RemoteSearch/MusicAlbum",
        "/Items/RemoteSearch/MusicArtist", "/Items/RemoteSearch/MusicVideo",
    }:
        return "DEFER"
    if (path.startswith("/Artists/") or path.startswith("/MusicGenres/")) and "/Images/" in path:
        return "DEFER"
    if tag in {"LiveTv", "Plugins", "Package", "Channels", "DynamicHls", "HlsSegment",
               "Startup", "Environment", "Dashboard", "Configuration"}:
        return "ANTI"
    if path in {"/LiveStreams/Open", "/LiveStreams/Close", "/Audio/{itemId}/universal",
                "/System/Restart", "/System/Shutdown", "/System/WakeOnLanInfo"}:
        return "ANTI"
    if path.endswith("/subtitles.m3u8") or "/{tag}/{format}/{maxWidth}/" in path:
        return "ANTI"
    if tag == "Session":
        return "P3" if path.startswith("/Sessions/{sessionId}/") else "P1"
    if tag == "Subtitle":
        return "P3" if path.startswith("/FallbackFont/") else "P2"
    if tag == "Image":
        if path.startswith("/Branding/Splashscreen"):
            return "P2"
        if path.startswith("/UserImage") or path.startswith("/Items/{itemId}/Images/"):
            return "P1"
        return "P2"
    if tag == "MediaInfo":
        return "P2"
    if tag == "System":
        return "P2" if path.startswith("/System/Logs") else "P1"
    if tag in {"Tmdb", "VideoAttachments"}:
        return "P3"
    if tag in {"Playlists", "Collection", "User", "UserLibrary", "Playstate", "Devices",
               "ScheduledTasks", "Filter", "UserViews", "TimeSync", "ApiKey"}:
        return "P1"
    if tag == "Branding":
        return "P2"
    if tag in {"Library", "LibraryStructure", "ItemLookup", "ItemUpdate", "RemoteImage",
               "Videos", "Years", "ActivityLog", "ClientLog", "Trailers"}:
        return "P2"
    raise ValueError(f"no roadmap bucket for {method} {path} [{tag}]")


def load_inputs() -> dict[str, Any]:
    contract = load_json(DATA_DIR / "contract.json")
    coverage = load_json(DATA_DIR / "coverage.json")
    dto_gaps = load_json(DATA_DIR / "dto_gaps.json")
    golden = load_json(DATA_DIR / "golden/tier1.json")
    allowlist = load_json(DATA_DIR / "golden/allowlist.json")
    manifest = load_json(DATA_DIR / "manifest.json")
    if contract["spec"]["sha256"] != SPEC_SHA256 or coverage["spec"]["sha256"] != SPEC_SHA256:
        raise SystemExit("contract/coverage spec SHA-256 mismatch")
    if dto_gaps.get("specSha256") != SPEC_SHA256:
        raise SystemExit("dto_gaps spec SHA-256 mismatch")
    if manifest.get("spec", {}).get("sha256") != SPEC_SHA256:
        raise SystemExit("manifest spec SHA-256 mismatch")
    if golden["provenance"]["specSha256"] != SPEC_SHA256:
        raise SystemExit("Tier 1 fixture spec SHA-256 mismatch")
    contract_ops = {op_key(op): op for op in contract["operations"]}
    coverage_ops = {op_key(op): op for op in coverage["operations"]}
    if len(contract_ops) != len(contract["operations"]) or len(coverage_ops) != len(coverage["operations"]):
        raise SystemExit("duplicate operation in contract/coverage")
    if set(contract_ops) != set(coverage_ops):
        raise SystemExit("coverage operation set does not match contract inventory")
    if len(coverage["operations"]) != 362:
        raise SystemExit(f"coverage has {len(coverage['operations'])} operations, want 362")
    for key, cop in coverage_ops.items():
        if cop["operationId"] != contract_ops[key]["operationId"] or cop["tag"] != contract_ops[key]["tag"]:
            raise SystemExit(f"coverage metadata mismatch for {key}")
    return {
        "contract": contract,
        "coverage": coverage,
        "coverage_ops": coverage_ops,
        "contract_ops": contract_ops,
        "dto_gaps": dto_gaps,
        "golden": golden,
        "allowlist": allowlist,
        "manifest": manifest,
    }


def compute_model(data: dict[str, Any]) -> dict[str, Any]:
    contract = data["contract"]
    coverage_ops = data["coverage_ops"]
    contract_ops = data["contract_ops"]
    operations = data["coverage"]["operations"]
    statuses = collections.Counter(op["status"] for op in operations)
    impl, part, stub, miss = (statuses[k] for k in ("implemented", "partial", "stub", "missing"))
    touched = impl + part + stub
    open_ops = part + stub + miss

    tag_stats: dict[str, collections.Counter] = collections.defaultdict(collections.Counter)
    for op in operations:
        tag_stats[op["tag"]][op["status"]] += 1

    method_rows = []
    for method in ("GET", "POST", "DELETE"):
        counts = collections.Counter(op["status"] for op in operations if op["method"] == method)
        total = sum(counts.values())
        method_rows.append([method, total, counts["implemented"], counts["partial"],
                            counts["stub"], counts["missing"], f"{counts['implemented']/total:.1%}"])

    tag_rows = []
    for tag, counts in sorted(tag_stats.items(), key=lambda kv: (-sum(kv[1].values()), kv[0])):
        total = sum(counts.values())
        tag_rows.append([tag, total, counts["implemented"], counts["partial"],
                         counts["stub"], counts["missing"], f"{counts['implemented']/total:.1%}"])

    # Query/body statistics and overloaded query table.
    query_ops = query_params = q_touched_ops = q_touched_params = 0
    body_ops = body_touched = 0
    body_touched_statuses = collections.Counter()
    q_rank = []
    for op in operations:
        cop = contract_ops[op_key(op)]
        query = cop.get("query") or []
        if query:
            query_ops += 1
            query_params += len(query)
            if op["status"] != "missing":
                q_touched_ops += 1
                q_touched_params += len(query)
            q_rank.append((len(query), op))
        if cop.get("body"):
            body_ops += 1
            if op["status"] != "missing":
                body_touched += 1
                body_touched_statuses[op["status"]] += 1
    q_rank.sort(key=lambda item: (-item[0], item[1]["method"], item[1]["path"]))
    top_query_rows = []
    for count, op in q_rank[:20]:
        top_query_rows.append([f"`{op['method']} {op['path']}`", count, op["status"], op["note"] or "—"])
    top20_params = sum(item[0] for item in q_rank[:20])
    top20_share = top20_params / query_params if query_params else 0.0

    partial_rows = [[op["method"], "`" + op["path"] + "`", op["tag"], op["note"]]
                    for op in operations if op["status"] == "partial"]
    stub_rows = [[op["method"], "`" + op["path"] + "`", op["tag"], op["note"]]
                 for op in operations if op["status"] == "stub"]
    missing_reason_rows = [[op["method"], "`" + op["path"] + "`", op["note"]]
                           for op in operations if op["status"] == "missing" and op["note"]]

    # Appendix A per tag.
    appendix_blocks = []
    for tag in sorted(tag_stats):
        counts = tag_stats[tag]
        total = sum(counts.values())
        tag_ops = sorted([op for op in operations if op["tag"] == tag],
                         key=lambda op: (op["path"], op["method"]))
        rows = []
        for op in tag_ops:
            cop = contract_ops[op_key(op)]
            rows.append([op["method"], "`" + op["path"] + "`", op["status"],
                         contract_label(cop), op["note"] or "—"])
        appendix_blocks.append(
            f"### {tag} — {total} operations ({counts['implemented']} implemented, "
            f"{counts['partial']} partial, {counts['stub']} stub, {counts['missing']} missing)\n\n"
            + md_table(["Method", "Path", "Status", "Contract", "Gap / evidence"], rows)
        )
    appendix_a = (
        f"## Appendix A: Complete 10.10.7 OpenAPI scorecard ({len(operations)} operations)\n\n"
        "Status legend: **implemented** / **partial** / **stub** / **missing**. "
        "Contract column: `Qn` = number of official query parameters; `B:schema` = official JSON "
        "request body schema; `image/*` or other content type shown when not JSON.\n\n"
        + "\n\n".join(appendix_blocks)
    )

    # Roadmap classification.
    open_rows = [op for op in operations if op["status"] != "implemented"]
    bucket_ops: dict[str, list[dict[str, Any]]] = {b: [] for b in BUCKET_ORDER}
    for op in open_rows:
        bucket_ops[classify_bucket(op)].append(op)
    if sum(len(v) for v in bucket_ops.values()) != len(open_rows):
        raise SystemExit("roadmap classification lost an open operation")
    phase_counts = {b: collections.Counter(op["status"] for op in bucket_ops[b]) for b in BUCKET_ORDER}
    phase_summary_rows = []
    for bucket in BUCKET_ORDER:
        counts = phase_counts[bucket]
        phase_summary_rows.append([BUCKET_LABELS[bucket], sum(counts.values()),
                                   counts["missing"], counts["partial"], counts["stub"]])

    anti_families: list[tuple[str, Callable[[dict[str, Any]], bool], Callable[[list[dict[str, Any]]], str], str]] = [
        (
            "Live TV / tuners / DVR / live streams",
            lambda op: op["tag"] == "LiveTv" or op["path"] in {"/LiveStreams/Open", "/LiveStreams/Close"},
            lambda ops: _anti_live_desc(ops),
            "Background tuner discovery/muxing/recording, external tvheadend/HDHomeRun/IPTV I/O and FFmpeg; outside direct-play VOD and would add long-running network/CPU/disk activity. Accepted behavior: `/LiveTv/Info` returns disabled, `/LiveTv/Channels` empty QueryResult.",
        ),
        (
            "Transcoding / HLS / adaptive audio",
            lambda op: op["tag"] in {"DynamicHls", "HlsSegment", "UniversalAudio"} or op["path"].endswith("/subtitles.m3u8"),
            lambda ops: _anti_transcode_desc(ops),
            "FFmpeg transcoding/remuxing, segment generation, bitrate ladders and HLS subtitle playlists violate zero-FFmpeg, ~0% idle CPU and 128 MiB memory cap. Accepted behavior: direct-play only; `/Videos/ActiveEncodings` is a no-op 204.",
        ),
        (
            "On-the-fly image resizing",
            lambda op: "/{tag}/{format}/{maxWidth}/" in op["path"],
            lambda ops: "Long image transform route `/Items/{itemId}/Images/{imageType}/{imageIndex}/{tag}/{format}/{maxWidth}/{maxHeight}/{percentPlayed}/{unplayedCount}`",
            "Server-side image decode/resize/cache CPU + RAM spikes; serve original bytes with ETag/304, let clients scale. Route currently returns original bytes (partial) and stays accepted.",
        ),
        (
            "Plugins, packages, channels, dashboard UI",
            lambda op: op["tag"] in {"Plugins", "Package", "Channels", "Dashboard"},
            lambda ops: _tag_sum_desc(ops, ["Plugins", "Package", "Channels", "Dashboard"]),
            ".NET plugin execution, dynamic package installation, channel plugin fetches and web configuration pages break single static Go binary and introduce unbounded code/I/O. Accepted behavior: `/Plugins` returns `[]`; plugin management remains absent.",
        ),
        (
            "Startup wizard, filesystem browser, remote config API",
            lambda op: op["tag"] in {"Startup", "Environment", "Configuration"},
            lambda ops: _tag_sum_desc(ops, ["Startup", "Environment", "Configuration"]),
            "Tektifin deployment is declarative `config.yml` plus `tekt` CLI; remote filesystem enumeration and arbitrary server configuration writes widen attack surface and add no direct-play client value (nor a maintenance burden worth carrying).",
        ),
        (
            "Process lifecycle / Wake-on-LAN",
            lambda op: op["path"] in {"/System/Restart", "/System/Shutdown", "/System/WakeOnLanInfo"},
            lambda ops: "`/System/Restart`, `/System/Shutdown`, `/System/WakeOnLanInfo`",
            "Service lifecycle belongs to systemd/rootful Podman; Wake-on-LAN needs privileged network control.",
        ),
    ]
    anti_rows = []
    anti_seen: set[tuple[str, str]] = set()
    for label, matcher, desc_fn, rationale in anti_families:
        matched = [op for op in bucket_ops["ANTI"] if matcher(op)]
        if not matched:
            raise SystemExit(f"anti-goal family has no operations: {label}")
        for op in matched:
            key = op_key(op)
            if key in anti_seen:
                raise SystemExit(f"operation assigned to multiple anti-goal families: {key}")
            anti_seen.add(key)
        anti_rows.append([label, desc_fn(matched), len(matched), rationale])
    if anti_seen != {op_key(op) for op in bucket_ops["ANTI"]}:
        raise SystemExit("anti-goal families do not cover every ANTI bucket operation")

    def defer_match_surface1(op: dict[str, Any]) -> bool:
        return (op["tag"] in {"Artists", "MusicGenres"} or
                (op["path"].startswith("/Artists/") and "/Images/" in op["path"]))

    defer_surfaces = [
        ("Artists/MusicGenres", defer_match_surface1,
         "`/Artists`, `/Artists/AlbumArtists`, `/Artists/{name}`, `/MusicGenres/{genreName}`, and genre images; `/MusicGenres` stays empty stub"),
        ("InstantMix", lambda op: op["tag"] == "InstantMix",
         "album/artist/item/musicgenre/playlist/song InstantMix routes"),
        ("Lyrics", lambda op: op["tag"] == "Lyrics",
         "local lyrics get/upload/delete, remote search/download/provider"),
    ]
    defer_rows = []
    defer_seen: set[tuple[str, str]] = set()
    for label, matcher, examples in defer_surfaces:
        matched = [op for op in bucket_ops["DEFER"] if matcher(op)]
        if not matched:
            raise SystemExit(f"deferred surface empty: {label}")
        for op in matched:
            defer_seen.add(op_key(op))
        defer_rows.append([label, _open_count_text(matched), examples])
    remainder = [op for op in bucket_ops["DEFER"] if op_key(op) not in defer_seen]
    if not remainder:
        raise SystemExit("deferred remainder surface is empty")
    defer_rows.append([
        "Music/Book remote search + images/similar",
        _open_count_text(remainder),
        "`/Items/RemoteSearch/Book`, MusicAlbum/MusicArtist/MusicVideo; album/artist Similar; artist/musicgenre images",
    ])

    ledger_rows = []
    for tag in sorted(tag_stats):
        counts = tag_stats[tag]
        open_ops_tag = [op for op in open_rows if op["tag"] == tag]
        bucket_counts = collections.Counter(classify_bucket(op) for op in open_ops_tag)
        if not open_ops_tag:
            disposition = "complete / no route gaps"
        else:
            disposition = ", ".join(
                f"{BUCKET_SHORT[b]} {bucket_counts[b]}" for b in BUCKET_ORDER if bucket_counts[b]
            )
        ledger_rows.append([tag, sum(counts.values()), counts["implemented"],
                            counts["partial"] + counts["stub"] + counts["missing"], disposition])

    dto_by_schema = {entry["schema"]: entry for entry in data["dto_gaps"]["comparisons"]}
    dto_rows = []
    for entry in data["dto_gaps"]["comparisons"]:
        name = entry["goType"] if entry["goType"] == entry["schema"] else f"{entry['goType']} → {entry['schema']}"
        gaps = []
        if entry["missing"]:
            gaps.append("missing: " + ", ".join(entry["missing"]))
        if entry["extra"]:
            gaps.append("extra: " + ", ".join(entry["extra"]))
        if entry["requiredMissing"]:
            gaps.append("required missing: " + ", ".join(entry["requiredMissing"]))
        dto_rows.append([
            name,
            f"{entry['oursFields']} / {entry['officialFields']}",
            f"{len(entry['missing'])} / {len(entry['extra'])}",
            "; ".join(gaps) or "matches",
        ])
    dto_lookup = {
        name: f"{entry['oursFields']} / {entry['officialFields']}"
        for name, entry in dto_by_schema.items()
    }
    for entry in data["dto_gaps"]["comparisons"]:
        dto_lookup.setdefault(entry["goType"], f"{entry['oursFields']} / {entry['officialFields']}")

    # Query top stream range.
    stream_paths = [
        "/Videos/{itemId}/stream", "/Videos/{itemId}/stream.{container}",
        "/Audio/{itemId}/stream", "/Audio/{itemId}/stream.{container}",
    ]
    stream_counts = [len(contract_ops[("GET", p)].get("query") or []) for p in stream_paths]

    return {
        "impl": impl, "part": part, "stub": stub, "miss": miss, "touched": touched,
        "open": open_ops, "contract_paths": len(contract["paths"]) if "paths" in contract else len({op["path"] for op in contract["operations"]}),
        "contract_ops": len(contract["operations"]), "schemas": len(contract["schemas"]),
        "tags": tag_stats, "method_rows": method_rows, "tag_rows": tag_rows,
        "query_ops": query_ops, "query_params": query_params,
        "q_touched_ops": q_touched_ops, "q_touched_params": q_touched_params,
        "q_missing_ops": query_ops - q_touched_ops, "q_missing_params": query_params - q_touched_params,
        "body_ops": body_ops, "body_touched": body_touched,
        "body_touched_statuses": body_touched_statuses,
        "top_query_rows": top_query_rows, "top20_params": top20_params, "top20_share": top20_share,
        "partial_rows": partial_rows, "stub_rows": stub_rows,
        "missing_reason_rows": missing_reason_rows, "missing_reasons": len(missing_reason_rows),
        "appendix_a": appendix_a,
        "open_rows": open_rows, "bucket_ops": bucket_ops, "phase_counts": phase_counts,
        "phase_summary_rows": phase_summary_rows, "anti_rows": anti_rows, "defer_rows": defer_rows,
        "ledger_rows": ledger_rows, "dto_rows": dto_rows, "dto_lookup": dto_lookup,
        "stream_min": min(stream_counts), "stream_max": max(stream_counts),
        "impl_notes": sum(1 for op in operations if op["status"] == "implemented" and op["note"]),
        "impl_clean": impl - sum(1 for op in operations if op["status"] == "implemented" and op["note"]),
        "tier1_steps": sum(len(scenario["steps"]) for scenario in data["golden"]["scenarios"]),
        "tier1_scenarios": len(data["golden"]["scenarios"]),
        "tier1_p17_steps": sum(
            len(scenario["steps"]) for scenario in data["golden"]["scenarios"]
            if scenario["id"] == "p17_client_flow"
        ),
        "allowlist_count": len(data["allowlist"]["divergences"]),
    }


def _open_count_text(ops: list[dict[str, Any]]) -> str:
    counts = collections.Counter(op["status"] for op in ops)
    parts = []
    for status in ("missing", "partial", "stub"):
        if counts[status]:
            parts.append(f"{counts[status]} {status}")
    return " + ".join(parts) if parts else "0"


def _tag_counts(ops: list[dict[str, Any]], tag: str) -> collections.Counter:
    return collections.Counter(op["status"] for op in ops if op["tag"] == tag)


def _anti_live_desc(ops: list[dict[str, Any]]) -> str:
    live = _tag_counts(ops, "LiveTv")
    streams = sum(1 for op in ops if op["path"] in {"/LiveStreams/Open", "/LiveStreams/Close"})
    return (f"LiveTv {sum(live.values())} ({live['missing']} missing + {live['stub']} stub) + "
            f"`/LiveStreams/Open`, `/LiveStreams/Close` {streams}")


def _anti_transcode_desc(ops: list[dict[str, Any]]) -> str:
    dyn = _tag_counts(ops, "DynamicHls")
    hls = _tag_counts(ops, "HlsSegment")
    universal = sum(1 for op in ops if op["tag"] == "UniversalAudio")
    subtitles = sum(1 for op in ops if op["path"].endswith("/subtitles.m3u8"))
    return (f"DynamicHls {sum(dyn.values())} + HlsSegment {sum(hls.values())} "
            f"({hls['missing']} missing + {hls['stub']} stub) + `/Audio/{{itemId}}/universal` {universal} "
            f"+ subtitle `subtitles.m3u8` {subtitles}")


def _tag_sum_desc(ops: list[dict[str, Any]], tags: list[str]) -> str:
    parts = []
    for tag in tags:
        count = sum(1 for op in ops if op["tag"] == tag)
        parts.append(f"{tag} {count}")
    return " + ".join(parts)


def versus_executive_summary(m: dict[str, Any]) -> str:
    template = """Tektifin implements a frugal, direct-play subset of Jellyfin's HTTP API. This audit compares **every operation in the official Jellyfin 10.10.7 OpenAPI document** against the dispatch and handler code in `internal/jellyfin/` (plus the controller-only wire surface and DTO/body shapes).

| Status | Operations | Share of 362 | Meaning |
|---|---:|---:|---|
| **implemented** | @@IMPL@@ | @@IMPLPCT@@ | Method + path dispatched; primary flow works within direct-play scope. Query/DTO/body omissions are recorded in notes. |
| **partial** | @@PART@@ | @@PARTPCT@@ | Route is dispatched, but a material operation, shape, or request-semantics gap exists. |
| **stub** | @@STUB@@ | @@STUBPCT@@ | Fixed empty/no-op response without real backing behavior. |
| **missing** | @@MISS@@ | @@MISSPCT@@ | Operation is absent, or a wrong branch/path collision intercepts it without implementing the operation. |
| **Touched (implemented + partial + stub)** | **@@TOUCHED@@** | **@@TOUCHEDPCT@@** | Anything that responds on the official operation's route/method. |

**Headline findings**

- The OpenAPI surface is **309 paths and 362 standard operations** (201 GET, 129 POST, 32 DELETE; 20 HEAD operations excluded). The real core controller surface has **396 non-HEAD route-method pairs**: **35 controller-only routes** plus **1 spec-only operation** (`GET /Tmdb/ClientConfiguration` from the bundled TMDb provider controller) relative to the spec.
- **@@IMPL@@ operations are implemented cleanly enough to count as `implemented`**, but **@@IMPLNOTES@@ of those carry notes** for query, DTO, body, direct-play, or pre-generated-only limitations. The headline percentage is therefore a **route-flow score, not a full I/O contract score**.
- The biggest wire-shape debt is schema breadth: `BaseItemDto` covers **@@BID@@** official fields, `MediaStream` **@@MS@@**, `MediaSourceInfo` **@@MSI@@**, `SessionInfoDto` **@@SID@@**, and `UserPolicy` **@@UP@@**.
- Query-parameter debt is concentrated in a few high-fanout operations: `GET /Items` has **86** official query params, and the top 20 operations account for @@TOP20PARAMS@@ of the @@QPARAMS@@ query params (@@TOP20SHARE@@), while the four direct-play stream routes expose **@@STREAMMIN@@–@@STREAMMAX@@** each. The stream handlers intentionally accept direct-play only.
- **@@PART@@ partial** and **@@STUB@@ stub** operations remain in library/item lifecycle, image transforms, themes, subtitles, branding, and explicit discovery/no-op surfaces. **@@MISSREASONS@@** missing operations have an exact collision/shadowing explanation rather than a plain 404.
- **@@ANTI@@ open operations are explicit frugality/product anti-goals** (Live TV, transcoding/HLS, plugin/package runtime, web startup wizard/filesystem browser/remote config, server-side image resizing, process lifecycle), and **@@DEFER@@** belong to the deferred optional Music/Books module. The roadmap accounts for all **@@OPEN@@ non-implemented operations** (`@@PART@@ partial + @@STUB@@ stub + @@MISS@@ missing`)."""
    replacements = {
        "@@IMPL@@": m["impl"], "@@PART@@": m["part"], "@@STUB@@": m["stub"], "@@MISS@@": m["miss"],
        "@@TOUCHED@@": m["touched"],
        "@@IMPLPCT@@": f"{m['impl']/362:.1%}",
        "@@PARTPCT@@": f"{m['part']/362:.1%}",
        "@@STUBPCT@@": f"{m['stub']/362:.1%}",
        "@@MISSPCT@@": f"{m['miss']/362:.1%}",
        "@@TOUCHEDPCT@@": f"{m['touched']/362:.1%}",
        "@@IMPLNOTES@@": m["impl_notes"],
        "@@BID@@": m["dto_lookup"].get("BaseItemDto", "0 / 0"),
        "@@MS@@": m["dto_lookup"].get("MediaStream", "0 / 0"),
        "@@MSI@@": m["dto_lookup"].get("MediaSourceInfo", "0 / 0"),
        "@@SID@@": m["dto_lookup"].get("SessionInfoDto", "0 / 0"),
        "@@UP@@": m["dto_lookup"].get("UserPolicy", "0 / 0"),
        "@@TOP20PARAMS@@": m["top20_params"],
        "@@QPARAMS@@": f"{m['query_params']:,}",
        "@@TOP20SHARE@@": f"{m['top20_share']:.1%}",
        "@@STREAMMIN@@": m["stream_min"], "@@STREAMMAX@@": m["stream_max"],
        "@@MISSREASONS@@": m["missing_reasons"],
        "@@ANTI@@": len(m["bucket_ops"]["ANTI"]),
        "@@DEFER@@": len(m["bucket_ops"]["DEFER"]),
        "@@OPEN@@": m["open"],
    }
    for key, value in replacements.items():
        template = template.replace(key, str(value))
    return template


def versus_query_stats(m: dict[str, Any]) -> str:
    return (f"There are **{m['query_ops']}** query-bearing operations with **{m['query_params']:,}** total "
            f"query parameters in the 10.10.7 spec. Of the {m['touched']} touched operations, "
            f"**{m['q_touched_ops']} operations carry {m['q_touched_params']} query params**; the "
            f"**{m['q_missing_ops']} unimplemented operations carry {m['q_missing_params']:,} query params**. "
            "A touched operation may read only a subset of its official parameters, so these numbers "
            "describe exposure, not full support.")


def versus_body_stats(m: dict[str, Any]) -> str:
    counts = m["body_touched_statuses"]
    return (f"There are **{m['body_ops']} request-body-bearing operations**, all `POST`; **{m['body_touched']}** "
            f"of those are touched ({counts['implemented']} implemented, {counts['partial']} partial, "
            f"{counts['stub']} stub) and **{m['body_ops']-m['body_touched']}** are missing. "
            "The table below covers every touched body-bearing operation.")


def versus_interpretive_cautions(m: dict[str, Any]) -> str:
    template = """### 3.6 Interpretive cautions

- @@IMPLNOTES@@ of the @@IMPL@@ implemented operations have notes; only @@IMPLCLEAN@@ are clean of documented caveats. Expansion of DTO fields/query params can improve many of them without changing route count.
- Some operations are deliberately limited by the **zero-transcode anti-goal** (`/Videos/.../stream*`, `/Audio/.../stream*`, trickplay generation, direct-play only). They count as implemented because the route and direct-play flow work; their ignored transcode/resize/start-position parameters are called out in notes and in [§4.7](#47-streaming-subtitles-themes-and-images).
- The official code has controller-only routes that real clients do call (for example `/Users/{userId}/Items/{itemId}/UserData` and `/Users/{userId}/Items/{itemId}/Rating`). Tektifin's support for those aliases varies even where the OpenAPI path is present or absent; [Appendix B](#appendix-b-controller-only-routes-35) prevents the OpenAPI-only view from hiding that."""
    return template.replace("@@IMPLNOTES@@", str(m["impl_notes"])).replace(
        "@@IMPL@@", str(m["impl"])
    ).replace("@@IMPLCLEAN@@", str(m["impl_clean"]))


def roadmap_baseline(m: dict[str, Any]) -> str:
    scheduled = sum(len(m["bucket_ops"][b]) for b in ("P1", "P2", "P3", "P4"))
    paragraph = (
        f"The audit finds **{m['impl']} implemented / {m['part']} partial / {m['stub']} stub / "
        f"{m['miss']} missing** across {m['contract_ops']} official OpenAPI operations "
        f"(**{m['touched']} touched, {m['touched']/362:.1%}**). Of the **{m['open']} open operations** "
        f"(partial + stub + missing), this roadmap schedules **{scheduled}** across Phases 1–4, records "
        f"**{len(m['bucket_ops']['ANTI'])}** as explicit anti-goals, and leaves "
        f"**{len(m['bucket_ops']['DEFER'])}** in the existing deferred optional Music/Books module."
    )
    return paragraph + "\n\n" + md_table(
        ["Bucket", "Open operations", "Missing", "Partial", "Stub"], m["phase_summary_rows"])


def roadmap_deferred(m: dict[str, Any]) -> str:
    return f"""## 4. Deferred optional Media module ({len(m['bucket_ops']['DEFER'])} open operations)

These are currently **out of product scope** (matching historical parity P3-10: Audio/Music & Books optional future). They are not required for the frugal direct-play Movies/TV target and stay missing/stub until promoted.

""" + md_table(["Surface", "Open operations", "Examples"], m["defer_rows"]) + """

**Promotion criteria:** explicit product decision to index music/books; SQLite schema/facet updates with live RSS ≤128M proof; scan I/O bounded; Tier 1 contract fixtures for the promoted slice. Do not partially implement mix/lyrics endpoints without library backing."""


def roadmap_anti_goals(m: dict[str, Any]) -> str:
    return f"""## 5. Explicit anti-goals ({len(m['bucket_ops']['ANTI'])} open operations)

""" + md_table(["Anti-goal family", "Operations", "Count", "Rationale and accepted behavior"], m["anti_rows"]) + """

These operations remain missing/stub/partial by design. For client compatibility, stubs that answer discovery probes stay `/LiveTv/Info` disabled, `/LiveTv/Channels` empty, `/Plugins` `[]`, and `/Videos/ActiveEncodings` a no-op 204. Session capabilities are separate P1 work: they store bounded client capability metadata only and never enable transcoding."""


def roadmap_ledger(m: dict[str, Any]) -> str:
    p1, p2, p3, p4 = (len(m["bucket_ops"][b]) for b in ("P1", "P2", "P3", "P4"))
    return f"""## 6. Full disposition ledger by official tag (all {len(m['tags'])} tags, {m['contract_ops']} operations)

Every operation is accounted for: implemented ({m['impl']}), Phase 1 ({p1}), Phase 2 ({p2}), Phase 3 ({p3}), Phase 4 ({p4}), anti-goal ({len(m['bucket_ops']['ANTI'])}), or deferred Music/Books ({len(m['bucket_ops']['DEFER'])}).

""" + md_table(["Tag", "Total", "Implemented", "Open", "Disposition of open operations"], m["ledger_rows"])


def apply_blocks(text: str, blocks: dict[str, str], path: Path) -> str:
    for name, content in blocks.items():
        begin = f"<!-- BEGIN GENERATED:{name} -->"
        end = f"<!-- END GENERATED:{name} -->"
        pattern = re.compile(re.escape(begin) + r".*?" + re.escape(end), re.S)
        if not pattern.search(text):
            raise SystemExit(f"{path.name}: missing generated block markers for {name}")
        replacement = begin + "\n" + content.strip() + "\n" + end
        text = pattern.sub(lambda _match: replacement, text, count=1)
    return text


def apply_inline_rules(text: str, m: dict[str, Any], *, roadmap: bool) -> str:
    if roadmap:
        phase_titles = {
            "P1": "Core client parity",
            "P2": "Library/admin/media completeness",
            "P3": "Remote control & long-tail compatibility",
            "P4": "SyncPlay",
        }
        for bucket, title in phase_titles.items():
            count = len(m["bucket_ops"][bucket])
            pattern = re.compile(
                r"### Phase \d+ — " + re.escape(title) + r" \(\d+ scheduled open operations\)"
            )
            if not pattern.search(text):
                raise SystemExit(f"roadmap: missing phase heading for {bucket}")
            text = pattern.sub(f"### Phase {bucket[1]} — {title} ({count} scheduled open operations)", text, count=1)
    else:
        text = re.sub(r"It replays \d+ steps", f"It replays {m['tier1_steps']} steps", text)
        text = re.sub(
            r"The current (?:v\d+ )?capture replays \d+ steps(?: across \d+ scenarios)?",
            f"The current capture replays {m['tier1_steps']} steps across {m['tier1_scenarios']} scenarios",
            text,
        )
        text = re.sub(
            r"and \d+ P1-7 client",
            f"and {m['tier1_p17_steps']} P1-7 client",
            text,
        )
        text = re.sub(
            r"The remaining [a-z0-9]+ non-error (?:differences|allowlist entries)",
            f"The remaining {m['allowlist_count']} non-error allowlist entries",
            text,
        )
    return text


def render_versus(text: str, m: dict[str, Any]) -> str:
    blocks = {
        "versus-executive-summary": versus_executive_summary(m),
        "versus-method-table": md_table(
            ["Method", "Operations", "Implemented", "Partial", "Stub", "Missing", "Implemented %"],
            m["method_rows"]),
        "versus-tag-table": md_table(
            ["Tag", "Total", "Impl", "Partial", "Stub", "Missing", "Impl %"], m["tag_rows"]),
        "versus-partial-table": f"### 3.3 Partial operations ({m['part']})\n\n" + md_table(
            ["Method", "Path", "Tag", "Material gap"], m["partial_rows"]),
        "versus-stub-table": f"### 3.4 Stub operations ({m['stub']})\n\n" + md_table(
            ["Method", "Path", "Tag", "Fixed/stub behavior"], m["stub_rows"]),
        "versus-missing-reason-table": md_table(
            ["Method", "Path", "Why it is missing rather than a working method"], m["missing_reason_rows"]),
        "versus-interpretive-cautions": versus_interpretive_cautions(m),
        "versus-query-stats": versus_query_stats(m),
        "versus-top-query-table": md_table(
            ["Operation", "Query params", "Status", "Audit note"], m["top_query_rows"]),
        "versus-body-stats": versus_body_stats(m),
        "versus-dto-table": md_table(
            ["Tektifin type → official schema", "fields ours / official", "missing / extra", "Field-level gap"],
            m["dto_rows"]),
        "versus-appendix-a": m["appendix_a"],
    }
    text = apply_blocks(text, blocks, VERSUS_PATH)
    return apply_inline_rules(text, m, roadmap=False)


def render_roadmap(text: str, m: dict[str, Any]) -> str:
    blocks = {
        "roadmap-baseline": roadmap_baseline(m),
        "roadmap-deferred": roadmap_deferred(m),
        "roadmap-anti-goals": roadmap_anti_goals(m),
        "roadmap-ledger": roadmap_ledger(m),
    }
    text = apply_blocks(text, blocks, ROADMAP_PATH)
    return apply_inline_rules(text, m, roadmap=True)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="fail if docs differ instead of writing")
    args = parser.parse_args()
    data = load_inputs()
    model = compute_model(data)
    outputs = [
        (VERSUS_PATH, render_versus(VERSUS_PATH.read_text(), model)),
        (ROADMAP_PATH, render_roadmap(ROADMAP_PATH.read_text(), model)),
    ]
    stale = []
    for path, rendered in outputs:
        if args.check:
            if path.read_text() != rendered:
                stale.append(path)
        else:
            path.write_text(rendered)
    if args.check and stale:
        for path in stale:
            print(f"stale generated doc: {path.relative_to(ROOT)}", file=sys.stderr)
        return 1
    if args.check:
        print("Jellyfin docs are in sync with checked-in inventory")
    else:
        for path, _rendered in outputs:
            print(f"updated {path.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
