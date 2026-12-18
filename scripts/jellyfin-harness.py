#!/usr/bin/env python3
"""Rootful-Podman harness for Jellyfin 10.10.7 golden capture and live diffing.

Subcommands:
  capture  start official Jellyfin 10.10.7 in rootful Podman, run the Tier 1
           golden scenarios, normalize volatile values, and write
           internal/jellyfin/testdata/jellyfin-10.10.7/golden/tier1.json
  diff     (added in the Tier 2 slice) run the live differential harness

The harness never uses Docker. It invokes `podman` directly when run as root
(for example via `sudo -S -p '' python3 ...`) and `sudo podman` otherwise.
"""

from __future__ import annotations

import argparse
import atexit
import hashlib
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

REPO_ROOT = Path(__file__).resolve().parents[1]
FIXTURE_DIR = REPO_ROOT / "internal/jellyfin/testdata/jellyfin-10.10.7"
MANIFEST_PATH = FIXTURE_DIR / "manifest.json"
GOLDEN_PATH = FIXTURE_DIR / "golden/tier1.json"

SPEC_VERSION = "10.10.7"
SPEC_SHA256 = "ac915696049d5c5466444b1c00c1906f7d02a54f90e6a7ba117fa7bc99332664"
DEFAULT_IMAGE = "docker.io/jellyfin/jellyfin:10.10.7"
SCENARIO_VERSION = "tier1-scenarios-v1"
REDACTION_VERSION = "tier1-redaction-v1"

ADMIN_USER = "admin"
ADMIN_PASSWORD = "tier1-test-password"
VIEWER_USER = "viewer"
VIEWER_PASSWORD = "tier1-viewer-password"
CLIENT_AUTH = 'MediaBrowser Client="Tier1Capture", Device="Capture", DeviceId="tier1-capture", Version="1.0"'

_HEX_ID = re.compile(r"^[0-9a-fA-F]{32}$|^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")
_ISO_TIME = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$")
_TEMPLATE = re.compile(r"\{\{([A-Za-z0-9_]+)\}\}")
_ID_KEYS = {"ServerId", "Id", "UserId", "ItemId"}
_SECRET_KEYS = {"AccessToken", "Secret", "Token", "Pw", "Password", "Code"}

_CONTAINERS: set[str] = set()


class HarnessError(RuntimeError):
    pass


def _podman_prefix() -> list[str]:
    if os.geteuid() == 0:
        return ["podman"]
    return ["sudo", "podman"]


def run_podman(args: list[str], *, check: bool = True, timeout: int = 120) -> subprocess.CompletedProcess[str]:
    cmd = _podman_prefix() + args
    proc = subprocess.run(cmd, text=True, capture_output=True, timeout=timeout)
    if check and proc.returncode != 0:
        raise HarnessError(f"podman {' '.join(args)} failed ({proc.returncode}): {proc.stderr.strip()}")
    return proc


def cleanup_containers() -> None:
    for name in list(_CONTAINERS):
        proc = run_podman(["rm", "-f", name], check=False, timeout=60)
        if proc.returncode == 0:
            _CONTAINERS.discard(name)


atexit.register(cleanup_containers)


def _signal_handler(signum: int, _frame: Any) -> None:
    raise KeyboardInterrupt(f"received signal {signum}")


signal.signal(signal.SIGINT, _signal_handler)
signal.signal(signal.SIGTERM, _signal_handler)


def free_loopback_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


def http_request(
    base_url: str,
    method: str,
    path: str,
    *,
    headers: dict[str, str] | None = None,
    body: bytes | None = None,
    timeout: float = 30.0,
) -> tuple[int, dict[str, str], bytes]:
    req = urllib.request.Request(base_url + path, data=body, headers=dict(headers or {}), method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as response:
            return response.status, {k.lower(): v for k, v in response.headers.items()}, response.read()
    except urllib.error.HTTPError as exc:
        return exc.code, {k.lower(): v for k, v in exc.headers.items()}, exc.read()


def media_type(content_type: str | None) -> str | None:
    if not content_type:
        return None
    value = content_type.split(";", 1)[0].strip().lower()
    return value or None


def ensure_rootful_podman() -> None:
    proc = run_podman(["info", "--format", "{{.Host.Security.Rootless}}"], check=False, timeout=30)
    if proc.returncode != 0:
        raise HarnessError("rootful Podman is unavailable; run `sudo podman info` on the test host")
    if proc.stdout.strip().lower() != "false":
        raise HarnessError("Podman reports rootless mode; this harness requires rootful Podman via sudo podman")


def inspect_image(image: str) -> tuple[str, str]:
    proc = run_podman(["image", "inspect", image, "--format", "{{.Digest}}"], check=False, timeout=30)
    if proc.returncode != 0:
        raise HarnessError(f"image {image!r} not available locally; pull it with rootful Podman first")
    digest = proc.stdout.strip()
    if not digest.startswith("sha256:"):
        raise HarnessError(f"unexpected image digest for {image!r}: {digest!r}")
    repo = image.split("@", 1)[0]
    if ":" in repo.rsplit("/", 1)[-1]:
        repo = repo.rsplit(":", 1)[0]
    return digest, f"{repo}@{digest}"


def wait_for_jellyfin(base_url: str, container: str, timeout: float = 90.0) -> dict[str, Any]:
    deadline = time.monotonic() + timeout
    last_error = "no response"
    while time.monotonic() < deadline:
        try:
            status, _headers, body = http_request(base_url, "GET", "/System/Info/Public", timeout=3.0)
            if status == 200:
                data = json.loads(body)
                if data.get("Version") == SPEC_VERSION:
                    return data
                last_error = f"unexpected version {data.get('Version')!r}"
        except Exception as exc:  # noqa: BLE001 - polling reports the last connection error
            last_error = str(exc)
        time.sleep(0.5)
    logs = run_podman(["logs", "--tail", "80", container], check=False, timeout=15).stderr
    raise HarnessError(f"official Jellyfin did not become ready: {last_error}\n{logs.strip()}")


def complete_startup(base_url: str) -> None:
    # Jellyfin initializes its default first user lazily; probe both wizard GETs
    # before updating them so POST /Startup/User does not race first-run DB setup.
    for path in ("/Startup/Configuration", "/Startup/User"):
        status, _headers, body = http_request(base_url, "GET", path)
        if status != 200:
            raise HarnessError(f"startup probe GET {path} = {status}: {body[:200]!r}")
    steps = [
        ("POST", "/Startup/Configuration", {"UICulture": "en-US", "MetadataCountryCode": "US", "PreferredMetadataLanguage": "en"}),
        ("POST", "/Startup/User", {"Name": ADMIN_USER, "Password": ADMIN_PASSWORD}),
        ("POST", "/Startup/RemoteAccess", {"EnableRemoteAccess": True, "EnableAutomaticPortMapping": False}),
        ("POST", "/Startup/Complete", None),
    ]
    for method, path, payload in steps:
        headers: dict[str, str] = {}
        body = None
        if payload is not None:
            headers["Content-Type"] = "application/json"
            body = json.dumps(payload).encode()
        status, _resp_headers, response_body = http_request(base_url, method, path, headers=headers, body=body)
        if status != 204:
            raise HarnessError(f"startup step {method} {path} = {status}: {response_body[:200]!r}")
    status, _headers, body = http_request(base_url, "GET", "/System/Info/Public")
    if status != 200 or not json.loads(body).get("StartupWizardCompleted"):
        raise HarnessError("official Jellyfin startup wizard did not complete")
    status, _headers, body = http_request(
        base_url,
        "POST",
        "/Users/AuthenticateByName",
        headers={"Content-Type": "application/json", "Authorization": CLIENT_AUTH},
        body=json.dumps({"Username": ADMIN_USER, "Pw": ADMIN_PASSWORD}).encode(),
    )
    if status != 200:
        raise HarnessError(f"official Jellyfin admin login failed after wizard: {status} {body[:200]!r}")


class JellyfinContainer:
    def __init__(self, image: str, *, memory: str = "1g") -> None:
        self.image = image
        self.memory = memory
        self.tmpdir: str | None = None
        self.name: str | None = None
        self.base_url: str | None = None
        self.digest: str | None = None
        self.pinned_ref: str | None = None

    def __enter__(self) -> "JellyfinContainer":
        ensure_rootful_podman()
        self.digest, self.pinned_ref = inspect_image(self.image)
        port = free_loopback_port()
        self.tmpdir = tempfile.mkdtemp(prefix="tektifin-jellyfin-tier1-")
        config_dir = Path(self.tmpdir) / "config"
        cache_dir = Path(self.tmpdir) / "cache"
        media_dir = Path(self.tmpdir) / "media"
        for directory in (config_dir, cache_dir, media_dir):
            directory.mkdir(parents=True, exist_ok=True)
        self.name = f"tektifin-jf-{os.getpid()}-{port}"
        run_podman([
            "run", "--rm", "-d",
            "--name", self.name,
            f"--memory={self.memory}",
            "--publish", f"127.0.0.1:{port}:8096",
            "--volume", f"{config_dir}:/config:Z",
            "--volume", f"{cache_dir}:/cache:Z",
            "--volume", f"{media_dir}:/media:ro,Z",
            self.pinned_ref,
        ])
        _CONTAINERS.add(self.name)
        self.base_url = f"http://127.0.0.1:{port}"
        try:
            wait_for_jellyfin(self.base_url, self.name)
            complete_startup(self.base_url)
        except Exception:
            self.__exit__(None, None, None)
            raise
        return self

    def __exit__(self, _exc_type: Any, _exc: Any, _tb: Any) -> None:
        if self.name:
            run_podman(["rm", "-f", self.name], check=False, timeout=60)
            _CONTAINERS.discard(self.name)
            self.name = None
        if self.tmpdir:
            shutil.rmtree(self.tmpdir, ignore_errors=True)
            self.tmpdir = None


def substitute(value: Any, variables: dict[str, str]) -> Any:
    if isinstance(value, str):
        def replace(match: re.Match[str]) -> str:
            name = match.group(1)
            if name not in variables:
                raise HarnessError(f"unbound fixture variable {{{{{name}}}}}")
            return variables[name]
        return _TEMPLATE.sub(replace, value)
    if isinstance(value, list):
        return [substitute(item, variables) for item in value]
    if isinstance(value, dict):
        return {key: substitute(item, variables) for key, item in value.items()}
    return value


def json_path_get(value: Any, path: str) -> Any:
    if path in ("", "$"):
        return value
    current = value
    for part in path.split("."):
        if isinstance(current, list):
            current = current[int(part)]
        elif isinstance(current, dict):
            if part not in current:
                raise KeyError(part)
            current = current[part]
        else:
            raise KeyError(part)
    return current


def redact_json(value: Any, key: str | None = None) -> Any:
    if isinstance(value, dict):
        return {k: redact_json(v, k) for k, v in value.items()}
    if isinstance(value, list):
        return [redact_json(v) for v in value]
    if isinstance(value, str):
        if key in _SECRET_KEYS:
            return "<redacted>"
        if key in _ID_KEYS and _HEX_ID.match(value):
            return "<redacted-id>"
        if _ISO_TIME.match(value):
            return "2000-01-01T00:00:00.0000000Z"
        if key == "ServerName":
            return "jellyfin-tier1"
        if key == "LocalAddress":
            return "http://127.0.0.1:8096"
        if key == "RemoteEndPoint":
            return "127.0.0.1"
    return value


def normalize_response(status: int, headers: dict[str, str], body: bytes) -> dict[str, Any]:
    content_type = media_type(headers.get("content-type"))
    if not body:
        return {"status": status, "contentType": content_type, "bodyKind": "empty", "body": None}
    if content_type in ("application/json", "application/problem+json") or (content_type or "").endswith("+json"):
        try:
            parsed = json.loads(body)
            return {
                "status": status,
                "contentType": content_type,
                "bodyKind": "json",
                "body": redact_json(parsed),
            }
        except json.JSONDecodeError:
            pass
    return {
        "status": status,
        "contentType": content_type,
        "bodyKind": "text",
        "body": body.decode("utf-8", "replace"),
    }


def execute_fixture_request(
    base_url: str,
    step: dict[str, Any],
    variables: dict[str, str],
) -> tuple[int, dict[str, str], bytes, Any]:
    method = step["method"]
    path = substitute(step["path"], variables)
    headers = {k: substitute(v, variables) for k, v in step.get("headers", {}).items()}
    body_spec = step.get("body")
    raw_body: bytes | None = None
    if body_spec is not None:
        if body_spec["type"] == "json":
            headers.setdefault("Content-Type", "application/json")
            raw_body = json.dumps(substitute(body_spec["value"], variables)).encode()
        elif body_spec["type"] == "raw":
            headers.setdefault("Content-Type", body_spec.get("contentType", "application/json"))
            raw_body = substitute(body_spec["value"], variables).encode()
        else:
            raise HarnessError(f"unsupported fixture body type in {step['id']}: {body_spec['type']!r}")
    status, resp_headers, response_body = http_request(base_url, method, path, headers=headers, body=raw_body)
    parsed: Any = None
    resp_media_type = media_type(resp_headers.get("content-type"))
    if response_body and (resp_media_type in ("application/json", "application/problem+json") or (resp_media_type or "").endswith("+json")):
        try:
            parsed = json.loads(response_body)
        except json.JSONDecodeError:
            parsed = None
    for variable, capture_path in step.get("capture", {}).items():
        if parsed is None:
            raise HarnessError(f"step {step['id']} could not capture {capture_path!r}: response is not JSON")
        try:
            value = json_path_get(parsed, capture_path)
        except (KeyError, IndexError, ValueError) as exc:
            raise HarnessError(f"step {step['id']} missing capture path {capture_path!r}") from exc
        if not isinstance(value, (str, int, float)):
            raise HarnessError(f"step {step['id']} capture {capture_path!r} is not scalar: {type(value).__name__}")
        variables[variable] = str(value)
    return status, resp_headers, response_body, parsed


def tier1_scenarios() -> list[dict[str, Any]]:
    """Authoritative first golden set: public/auth/system/QuickConnect/errors."""
    return [
        {
            "id": "public_surface",
            "description": "Anonymous discovery, branding, ping and public Quick Connect probes.",
            "steps": [
                {
                    "id": "system-info-public",
                    "description": "GET /System/Info/Public",
                    "method": "GET",
                    "path": "/System/Info/Public",
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "Version", "equals": SPEC_VERSION},
                        {"path": "ProductName", "equals": "Jellyfin Server"},
                        {"path": "StartupWizardCompleted", "equals": True},
                    ],
                },
                {
                    "id": "system-ping-get",
                    "description": "GET /System/Ping",
                    "method": "GET",
                    "path": "/System/Ping",
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "Jellyfin Server"}],
                },
                {
                    "id": "system-ping-post",
                    "description": "POST /System/Ping",
                    "method": "POST",
                    "path": "/System/Ping",
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "Jellyfin Server"}],
                },
                {
                    "id": "branding-configuration",
                    "description": "GET /Branding/Configuration",
                    "method": "GET",
                    "path": "/Branding/Configuration",
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "SplashscreenEnabled", "equals": False}],
                },
                {
                    "id": "branding-css",
                    "description": "GET /Branding/Css with default branding",
                    "method": "GET",
                    "path": "/Branding/Css",
                    "shapeDepth": 1,
                },
                {
                    "id": "branding-css-css",
                    "description": "GET /Branding/Css.css with default branding",
                    "method": "GET",
                    "path": "/Branding/Css.css",
                    "shapeDepth": 1,
                },
                {
                    "id": "quickconnect-enabled",
                    "description": "GET /QuickConnect/Enabled",
                    "method": "GET",
                    "path": "/QuickConnect/Enabled",
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": True}],
                },
                {
                    "id": "users-public",
                    "description": "GET /Users/Public on a fresh server with hidden admin",
                    "method": "GET",
                    "path": "/Users/Public",
                    "shapeDepth": 1,
                },
                {
                    "id": "quickconnect-connect-unknown",
                    "description": "Negative: GET /QuickConnect/Connect with an unknown secret",
                    "method": "GET",
                    "path": "/QuickConnect/Connect?secret=unknown-secret",
                    "shapeDepth": 1,
                },
                {
                    "id": "quickconnect-connect-missing",
                    "description": "Negative: GET /QuickConnect/Connect without required secret",
                    "method": "GET",
                    "path": "/QuickConnect/Connect",
                    "shapeDepth": 1,
                },
            ],
        },
        {
            "id": "auth_and_errors",
            "description": "User creation/authentication, system probes and negative auth/error responses.",
            "steps": [
                {
                    "id": "auth-admin",
                    "description": "Authenticate admin by name",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": ADMIN_USER, "Pw": ADMIN_PASSWORD}},
                    "capture": {"admin_token": "AccessToken"},
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "User.Name", "equals": ADMIN_USER},
                        {"path": "User.Policy.IsAdministrator", "equals": True},
                    ],
                },
                {
                    "id": "create-viewer",
                    "description": "Admin creates viewer via POST /Users/New",
                    "method": "POST",
                    "path": "/Users/New",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"Name": VIEWER_USER, "Password": VIEWER_PASSWORD}},
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "Name", "equals": VIEWER_USER},
                        {"path": "HasPassword", "equals": True},
                        {"path": "Policy.IsAdministrator", "equals": False},
                    ],
                },
                {
                    "id": "auth-viewer",
                    "description": "Authenticate viewer by name",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": VIEWER_USER, "Pw": VIEWER_PASSWORD}},
                    "capture": {"viewer_token": "AccessToken"},
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "User.Name", "equals": VIEWER_USER},
                        {"path": "User.Policy.IsAdministrator", "equals": False},
                    ],
                },
                {
                    "id": "viewer-create-forbidden",
                    "description": "Negative: non-admin POST /Users/New",
                    "method": "POST",
                    "path": "/Users/New",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {"type": "json", "value": {"Name": "blocked", "Password": "blockedpass"}},
                    "shapeDepth": 1,
                },
                {
                    "id": "admin-me",
                    "description": "GET /Users/Me as admin",
                    "method": "GET",
                    "path": "/Users/Me",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Name", "equals": ADMIN_USER}],
                },
                {
                    "id": "viewer-me",
                    "description": "GET /Users/Me as viewer",
                    "method": "GET",
                    "path": "/Users/Me",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Name", "equals": VIEWER_USER}],
                },
                {
                    "id": "admin-system-info",
                    "description": "GET /System/Info as admin",
                    "method": "GET",
                    "path": "/System/Info",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Version", "equals": SPEC_VERSION}],
                },
                {
                    "id": "admin-system-endpoint",
                    "description": "GET /System/Endpoint as admin",
                    "method": "GET",
                    "path": "/System/Endpoint",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "admin-users-list",
                    "description": "GET /Users as admin after viewer creation",
                    "method": "GET",
                    "path": "/Users",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "no-token-me",
                    "description": "Negative: GET /Users/Me without a token",
                    "method": "GET",
                    "path": "/Users/Me",
                    "shapeDepth": 1,
                },
                {
                    "id": "invalid-token-me",
                    "description": "Negative: GET /Users/Me with an invalid token",
                    "method": "GET",
                    "path": "/Users/Me",
                    "headers": {"X-Emby-Token": "invalid-token"},
                    "shapeDepth": 1,
                },
                {
                    "id": "wrong-password",
                    "description": "Negative: authenticate with wrong password",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": ADMIN_USER, "Pw": "wrong-password"}},
                    "shapeDepth": 1,
                },
                {
                    "id": "malformed-json",
                    "description": "Negative: malformed authenticate JSON body",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "raw", "value": '{"Username":'},
                    "shapeDepth": 1,
                },
                {
                    "id": "unknown-route-admin",
                    "description": "Negative: unknown route with admin token",
                    "method": "GET",
                    "path": "/NotARealJellyfinRoute",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "nonexistent-user-admin",
                    "description": "Negative: GET /Users/{missing} as admin",
                    "method": "GET",
                    "path": "/Users/00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
            ],
        },
        {
            "id": "quickconnect_flow",
            "description": "Complete public Quick Connect initiate/connect/authorize/exchange flow.",
            "steps": [
                {
                    "id": "qc-auth-admin",
                    "description": "Admin login before authorizing Quick Connect",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": ADMIN_USER, "Pw": ADMIN_PASSWORD}},
                    "capture": {"admin_token": "AccessToken"},
                    "shapeDepth": 1,
                },
                {
                    "id": "qc-initiate",
                    "description": "POST /QuickConnect/Initiate",
                    "method": "POST",
                    "path": "/QuickConnect/Initiate",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "capture": {"qc_secret": "Secret", "qc_code": "Code"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Authenticated", "equals": False}],
                },
                {
                    "id": "qc-connect-pending",
                    "description": "GET /QuickConnect/Connect before approval",
                    "method": "GET",
                    "path": "/QuickConnect/Connect?secret={{qc_secret}}",
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Authenticated", "equals": False}],
                },
                {
                    "id": "qc-authorize",
                    "description": "POST /QuickConnect/Authorize with admin token",
                    "method": "POST",
                    "path": "/QuickConnect/Authorize?code={{qc_code}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": True}],
                },
                {
                    "id": "qc-connect-approved",
                    "description": "GET /QuickConnect/Connect after approval",
                    "method": "GET",
                    "path": "/QuickConnect/Connect?secret={{qc_secret}}",
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Authenticated", "equals": True}],
                },
                {
                    "id": "qc-exchange",
                    "description": "POST /Users/AuthenticateWithQuickConnect",
                    "method": "POST",
                    "path": "/Users/AuthenticateWithQuickConnect",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Secret": "{{qc_secret}}"}},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "User.Name", "equals": ADMIN_USER}],
                },
            ],
        },
    ]


def validate_value_checks(step: dict[str, Any], normalized_body: Any) -> None:
    for check in step.get("valueChecks", []):
        try:
            actual = json_path_get(normalized_body, check["path"])
        except (KeyError, IndexError, ValueError) as exc:
            raise HarnessError(f"capture sanity check missing path {check['path']!r} in {step['id']}") from exc
        if actual != check["equals"]:
            raise HarnessError(f"capture sanity check failed for {step['id']} {check['path']}: {actual!r} != {check['equals']!r}")


def capture_fixture(image: str) -> Path:
    scenarios = tier1_scenarios()
    captured_scenarios: list[dict[str, Any]] = []
    with JellyfinContainer(image) as container:
        assert container.base_url and container.digest and container.pinned_ref
        for scenario in scenarios:
            variables: dict[str, str] = {}
            steps_out: list[dict[str, Any]] = []
            for step in scenario["steps"]:
                status, headers, body, _parsed = execute_fixture_request(container.base_url, step, variables)
                response = normalize_response(status, headers, body)
                validate_value_checks(step, response["body"])
                step_out = dict(step)
                step_out["response"] = response
                steps_out.append(step_out)
            captured_scenarios.append({
                "id": scenario["id"],
                "description": scenario["description"],
                "steps": steps_out,
            })
        fixture = {
            "schemaVersion": 1,
            "provenance": {
                "specVersion": SPEC_VERSION,
                "specSha256": SPEC_SHA256,
                "image": image,
                "imageDigest": container.digest,
                "pinnedImageRef": container.pinned_ref,
                "engine": "podman-rootful",
                "harness": "scripts/jellyfin-harness.py",
                "scenarioVersion": SCENARIO_VERSION,
                "capturedAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                "redaction": {
                    "rulesVersion": REDACTION_VERSION,
                    "rules": [
                        "tokens, secrets, passwords and Quick Connect codes are replaced with <redacted>",
                        "32-hex and dashed UUID values for ServerId/Id/UserId/ItemId become <redacted-id>",
                        "ISO-8601 UTC timestamps become 2000-01-01T00:00:00.0000000Z",
                        "ServerName, LocalAddress and RemoteEndPoint are replaced with fixed loopback placeholders",
                        "fixture credentials are synthetic test-only values",
                    ],
                },
            },
            "credentials": {
                "admin": {"username": ADMIN_USER, "password": ADMIN_PASSWORD, "synthetic": True},
                "viewer": {"username": VIEWER_USER, "password": VIEWER_PASSWORD, "synthetic": True},
            },
            "scenarios": captured_scenarios,
        }
    GOLDEN_PATH.parent.mkdir(parents=True, exist_ok=True)
    rendered = (json.dumps(fixture, indent=1, ensure_ascii=False) + "\n").encode()
    if len(rendered) > 2 * 1024 * 1024:
        raise HarnessError(f"Tier 1 fixture exceeds 2 MiB budget: {len(rendered)} bytes")
    GOLDEN_PATH.write_bytes(rendered)
    manifest = json.loads(MANIFEST_PATH.read_text())
    manifest["fixtureImageDigest"] = fixture["provenance"]["imageDigest"]
    fixture_hashes = []
    for rel_name, path in (
        ("golden/tier1.json", GOLDEN_PATH),
        ("golden/allowlist.json", GOLDEN_PATH.parent / "allowlist.json"),
    ):
        if path.exists():
            digest = hashlib.sha256(path.read_bytes()).hexdigest()
            fixture_hashes.append(f"{rel_name}:sha256:{digest}")
    manifest["fixtureHashes"] = fixture_hashes
    MANIFEST_PATH.write_text(json.dumps(manifest, indent=1, ensure_ascii=False) + "\n")
    _chown_outputs([GOLDEN_PATH.parent, GOLDEN_PATH, MANIFEST_PATH])
    return GOLDEN_PATH


def _chown_outputs(paths: list[Path]) -> None:
    if os.geteuid() != 0:
        return
    uid_raw, gid_raw = os.environ.get("SUDO_UID"), os.environ.get("SUDO_GID")
    if not (uid_raw and gid_raw):
        return
    try:
        uid, gid = int(uid_raw), int(gid_raw)
    except ValueError:
        return
    for path in paths:
        if path.exists():
            os.chown(path, uid, gid)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["capture"], help="harness operation to run")
    parser.add_argument("--image", default=DEFAULT_IMAGE, help="official Jellyfin image reference (default: %(default)s)")
    args = parser.parse_args()
    try:
        if args.command == "capture":
            path = capture_fixture(args.image)
            print(f"captured Tier 1 golden fixture: {path.relative_to(REPO_ROOT)} ({path.stat().st_size} bytes)")
            return 0
    except HarnessError as exc:
        print(f"harness error: {exc}", file=sys.stderr)
        return 1
    except KeyboardInterrupt as exc:
        print(f"harness interrupted: {exc}", file=sys.stderr)
        return 130
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
