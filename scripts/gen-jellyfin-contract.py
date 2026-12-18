#!/usr/bin/env python3
"""Generate the compact Tier 0 Jellyfin 10.10.7 contract inventory.

Usage:
    python3 scripts/gen-jellyfin-contract.py --spec /path/to/spec.json
    python3 scripts/gen-jellyfin-contract.py --spec /path/to/spec.json --check

The source OpenAPI document is intentionally not checked in. The official
10.10.7 snapshot is pinned by SHA-256 below; --check verifies that the checked-in
contract and manifest are exactly reproducible from that document.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import sys
from pathlib import Path
from typing import Any

EXPECTED_SPEC_SHA256 = "ac915696049d5c5466444b1c00c1906f7d02a54f90e6a7ba117fa7bc99332664"
EXPECTED_SPEC_VERSION = "10.10.7"
EXPECTED_OPENAPI = "3.0.1"
SPEC_METHOD_ORDER = ("get", "post", "put", "delete", "patch")


def schema_type(prop: dict[str, Any]) -> str:
    """Render a compact, stable type label for one schema property."""
    if not prop:
        return "?"
    nullable = "?" if prop.get("nullable") else ""
    if "$ref" in prop:
        return nullable + prop["$ref"].rsplit("/", 1)[-1]
    if "allOf" in prop:
        parts = [schema_type(part) for part in prop["allOf"]]
        return nullable + "|".join(parts) if parts else nullable + "allOf"
    if "oneOf" in prop:
        parts = [schema_type(part) for part in prop["oneOf"]]
        return nullable + "oneOf(" + ",".join(parts) + ")"
    prop_type = prop.get("type")
    if prop_type == "array":
        return nullable + "array<" + schema_type(prop.get("items", {})) + ">"
    if prop_type == "object":
        additional = prop.get("additionalProperties")
        if isinstance(additional, dict) and additional:
            return nullable + "map<" + schema_type(additional) + ">"
        return nullable + "object"
    if prop_type:
        return nullable + prop_type
    if "properties" in prop:
        return nullable + "object"
    return "?"


def schema_name(schema: dict[str, Any] | None) -> str:
    """Return the reference/primitive name used in operation schemas."""
    if not schema:
        return "inline"
    if "$ref" in schema:
        return schema["$ref"].rsplit("/", 1)[-1]
    if "allOf" in schema and schema["allOf"]:
        for part in schema["allOf"]:
            if "$ref" in part:
                return part["$ref"].rsplit("/", 1)[-1]
        return "|".join(schema_type(part) for part in schema["allOf"])
    if schema.get("type") == "array":
        return "array<" + schema_name(schema.get("items", {})) + ">"
    if schema.get("type") == "string" and schema.get("format") == "binary":
        return "binary"
    if schema.get("type"):
        return str(schema["type"])
    if "oneOf" in schema:
        return "oneOf(" + ",".join(schema_name(part) for part in schema["oneOf"]) + ")"
    return "inline"


def one_or_joined(names: set[str]) -> str:
    ordered = sorted(names)
    return ordered[0] if len(ordered) == 1 else "|".join(ordered)


def build_contract(spec: dict[str, Any], spec_bytes: bytes, source_name: str) -> tuple[dict[str, Any], dict[str, Any]]:
    info = spec.get("info", {})
    if info.get("version") != EXPECTED_SPEC_VERSION or info.get("x-jellyfin-version") != EXPECTED_SPEC_VERSION:
        raise SystemExit(f"unexpected Jellyfin version in spec: {info.get('version')!r}")
    if spec.get("openapi") != EXPECTED_OPENAPI:
        raise SystemExit(f"unexpected OpenAPI version in spec: {spec.get('openapi')!r}")
    digest = hashlib.sha256(spec_bytes).hexdigest()
    if digest != EXPECTED_SPEC_SHA256:
        raise SystemExit(f"spec SHA-256 mismatch: got {digest}, want {EXPECTED_SPEC_SHA256}")

    spec_meta = {
        "openapi": spec["openapi"],
        "version": info["version"],
        "jellyfinVersion": info["x-jellyfin-version"],
        "sourceFile": source_name,
        "sha256": digest,
    }

    operations: list[dict[str, Any]] = []
    head_operations: list[dict[str, Any]] = []
    path_items = spec.get("paths", {})
    for path in sorted(path_items):
        path_item = path_items[path]
        path_params = path_item.get("parameters", []) if isinstance(path_item, dict) else []
        for method in SPEC_METHOD_ORDER:
            op = path_item.get(method) if isinstance(path_item, dict) else None
            if not op:
                continue
            entry: dict[str, Any] = {
                "method": method.upper(),
                "path": path,
                "operationId": op.get("operationId", ""),
                "tag": (op.get("tags") or ["?"])[0],
            }
            params = list(path_params) + list(op.get("parameters", []))
            query = [p["name"] for p in params if p.get("in") == "query"]
            required_query = [p["name"] for p in params if p.get("in") == "query" and p.get("required")]
            if query:
                entry["query"] = query
            if required_query:
                entry["requiredQuery"] = required_query
            if "requestBody" in op:
                content = op["requestBody"].get("content", {})
                schemas = {schema_name(v.get("schema", {})) for v in content.values()}
                entry["body"] = {
                    "mediaTypes": sorted(content),
                    "schema": one_or_joined(schemas),
                }
            response_schemas: dict[str, str] = {}
            for code, response in sorted(op.get("responses", {}).items()):
                content = response.get("content", {})
                if content:
                    schemas = {schema_name(v.get("schema", {})) for v in content.values()}
                    response_schemas[code] = one_or_joined(schemas)
            if response_schemas:
                entry["responseSchemas"] = response_schemas
            operations.append(entry)
        head = path_item.get("head") if isinstance(path_item, dict) else None
        if head:
            head_operations.append({
                "method": "HEAD",
                "path": path,
                "operationId": head.get("operationId", ""),
                "tag": (head.get("tags") or ["?"])[0],
            })

    schemas: dict[str, Any] = {}
    for name, schema in sorted(spec.get("components", {}).get("schemas", {}).items()):
        entry: dict[str, Any] = {}
        required = schema.get("required")
        if required:
            entry["required"] = sorted(required)
        props = schema.get("properties", {})
        if props:
            entry["properties"] = {key: schema_type(value) for key, value in sorted(props.items())}
        schemas[name] = entry

    contract = {
        "spec": spec_meta,
        "operations": operations,
        "headOperations": head_operations,
        "schemas": schemas,
    }

    methods: dict[str, int] = {}
    for op in operations:
        methods[op["method"]] = methods.get(op["method"], 0) + 1
    counts = {
        "paths": len(path_items),
        "operations": len(operations),
        "methods": dict(sorted(methods.items())),
        "headOperations": len(head_operations),
        "tags": len({op["tag"] for op in operations}),
        "schemas": len(schemas),
        "queryOperations": sum(1 for op in operations if op.get("query")),
        "queryParameters": sum(len(op.get("query", [])) for op in operations),
        "requestBodyOperations": sum(1 for op in operations if op.get("body")),
    }
    contract_bytes = (json.dumps(contract, indent=1, ensure_ascii=False) + "\n").encode()
    manifest = {
        "spec": spec_meta,
        "generator": "scripts/gen-jellyfin-contract.py",
        "contractFile": "contract.json",
        "contractSha256": hashlib.sha256(contract_bytes).hexdigest(),
        "counts": counts,
        "fixtureImageDigest": None,
        "fixtureHashes": [],
    }
    return contract, manifest


def write_or_check(path: Path, payload: dict[str, Any], check: bool) -> bool:
    rendered = (json.dumps(payload, indent=1, ensure_ascii=False) + "\n").encode()
    if check:
        try:
            current = path.read_bytes()
        except FileNotFoundError:
            print(f"missing {path}", file=sys.stderr)
            return False
        if current != rendered:
            print(f"stale {path}", file=sys.stderr)
            return False
        return True
    path.write_bytes(rendered)
    return True


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--spec", required=True, type=Path, help="path to the official 10.10.7 OpenAPI JSON snapshot")
    parser.add_argument(
        "--out-dir",
        type=Path,
        default=Path(__file__).resolve().parents[1] / "internal/jellyfin/testdata/jellyfin-10.10.7",
        help="output directory (defaults to internal/jellyfin/testdata/jellyfin-10.10.7)",
    )
    parser.add_argument("--check", action="store_true", help="verify checked-in files instead of writing")
    args = parser.parse_args()

    spec_bytes = args.spec.read_bytes()
    spec = json.loads(spec_bytes)
    contract, manifest = build_contract(spec, spec_bytes, args.spec.name)
    existing_manifest = args.out_dir / "manifest.json"
    if existing_manifest.exists():
        try:
            existing = json.loads(existing_manifest.read_bytes())
            manifest["fixtureImageDigest"] = existing.get("fixtureImageDigest")
            manifest["fixtureHashes"] = existing.get("fixtureHashes", [])
        except (json.JSONDecodeError, OSError):
            pass
    args.out_dir.mkdir(parents=True, exist_ok=True)
    ok_contract = write_or_check(args.out_dir / "contract.json", contract, args.check)
    ok_manifest = write_or_check(args.out_dir / "manifest.json", manifest, args.check)
    if args.check and not (ok_contract and ok_manifest):
        return 1
    counts = manifest["counts"]
    print(
        "contract OK:",
        f"{counts['operations']} operations / {counts['paths']} paths / {counts['schemas']} schemas",
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
