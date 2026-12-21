#!/usr/bin/env python3
"""Rootful-Podman harness for Jellyfin 10.10.7 golden capture and live diffing.

Subcommands:
  capture  start official Jellyfin 10.10.7 in rootful Podman, run the Tier 1
           golden scenarios, normalize volatile values, and write
           internal/jellyfin/testdata/jellyfin-10.10.7/golden/tier1.json
  diff     start official Jellyfin and local Tektifin on loopback, replay the
           golden scenarios live against both, verify anti-goal/resource/cleanup
           gates, and write a JSON differential report

The harness never uses Docker. It invokes `podman` directly when run as root
(for example via `sudo -S -p '' python3 ...`) and `sudo podman` otherwise.
"""

from __future__ import annotations

import argparse
import atexit
import base64
import hashlib
import json
import os
import re
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.error
import zlib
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
SCENARIO_VERSION = "tier1-scenarios-v14"
REDACTION_VERSION = "tier1-redaction-v1"

ADMIN_USER = "admin"
ADMIN_PASSWORD = "tier1-test-password"
VIEWER_USER = "viewer"
VIEWER_PASSWORD = "tier1-viewer-password"
CLIENT_AUTH = 'MediaBrowser Client="Tier1Capture", Device="Capture", DeviceId="tier1-capture", Version="1.0"'
DEFAULT_AUTH_PROVIDER = "Jellyfin.Server.Implementations.Users.DefaultAuthenticationProvider"
DEFAULT_RESET_PROVIDER = "Jellyfin.Server.Implementations.Users.DefaultPasswordResetProvider"
MEDIA_LIBRARY = "Movies"
MEDIA_TITLE = "Fixture"
MEDIA_YEAR = 2024
MEDIA_RATING = "PG-13"
MEDIA_GENRES = ["Action", "Drama"]
MEDIA_TAGS = ["fixture"]
MEDIA_OVERVIEW = "Synthetic parity fixture."
TV_LIBRARY = "TV"
TV_SERIES = ("Probe Show 1", "Probe Show 2")
TV_RUNTIME_SECONDS = 310
TV_FUTURE_AIR_DATE = "2099-01-01"
# Deliberately nonexistent provider IDs keep the NFO fixture offline and
# deterministic while exercising presence filters in both polarities.
MOVIE_PROVIDER_IDS = {"Imdb": "tt99999990", "Tmdb": "999999900"}
TV_PROVIDER_IDS = (
    {"Imdb": "tt99999991", "Tmdb": "999999001", "Tvdb": "999999101"},
    {"Imdb": "tt99999992", "Tmdb": "999999002", "Tvdb": "999999102"},
)
# Official 10.10.7 rating probe (digest-pinned Q1-Q4): the first fixture series
# carries a direct TV-14 rating from its tvshow.nfo <mpaa>, applied by the same
# plain library refresh that scans the rest of the fixture. Its unrated season
# and episodes INHERIT the rating for standalone hasParentalRating while
# hasOfficialRating stays direct-only. The second series stays unrated so both
# filter polarities return discriminating non-empty results.
TV_RATED_SERIES = TV_SERIES[0]
TV_SERIES_RATING = "TV-14"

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


def fixture_png_base64(rgb: tuple[int, int, int]) -> str:
    """Build a tiny valid RGB PNG without an image-library dependency."""
    def chunk(kind: bytes, payload: bytes) -> bytes:
        crc = zlib.crc32(kind + payload) & 0xFFFFFFFF
        return struct.pack(">I", len(payload)) + kind + payload + struct.pack(">I", crc)

    header = struct.pack(">IIBBBBB", 1, 1, 8, 2, 0, 0, 0)
    pixels = b"\x00" + bytes(rgb)
    encoded = (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", header)
        + chunk(b"IDAT", zlib.compress(pixels))
        + chunk(b"IEND", b"")
    )
    return base64.b64encode(encoded).decode("ascii")


def generate_media_fixture(media_root: Path) -> None:
    """Generate disposable movie/TV media; ffmpeg is test setup only, never runtime."""
    movie_dir = media_root / MEDIA_LIBRARY / f"{MEDIA_TITLE} ({MEDIA_YEAR})"
    movie_dir.mkdir(parents=True, exist_ok=True)
    movie = movie_dir / f"{MEDIA_TITLE} ({MEDIA_YEAR}).mp4"
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        raise HarnessError("ffmpeg is required only to generate the disposable capture movie")
    env = {key: value for key, value in os.environ.items() if key != "LD_LIBRARY_PATH"}
    proc = subprocess.run([
        ffmpeg, "-hide_banner", "-loglevel", "error",
        "-f", "lavfi", "-i", "color=c=blue:s=64x64:r=5:d=1",
        "-frames:v", "5", "-c:v", "libx264", "-preset", "ultrafast",
        "-pix_fmt", "yuv420p", "-an", "-movflags", "+faststart", "-y", str(movie),
    ], env=env, text=True, capture_output=True, timeout=60)
    if proc.returncode != 0:
        raise HarnessError(f"failed to generate disposable capture movie: {proc.stderr.strip()}")
    nfo = f"""<?xml version=\"1.0\" encoding=\"utf-8\"?>
<movie><title>{MEDIA_TITLE}</title><originaltitle>{MEDIA_TITLE}</originaltitle><plot>{MEDIA_OVERVIEW}</plot><year>{MEDIA_YEAR}</year><genre>{MEDIA_GENRES[0]}</genre><genre>{MEDIA_GENRES[1]}</genre><mpaa>{MEDIA_RATING}</mpaa><tag>{MEDIA_TAGS[0]}</tag><imdbid>{MOVIE_PROVIDER_IDS['Imdb']}</imdbid><tmdbid>{MOVIE_PROVIDER_IDS['Tmdb']}</tmdbid><uniqueid type="imdb" default="true">{MOVIE_PROVIDER_IDS['Imdb']}</uniqueid><uniqueid type="tmdb">{MOVIE_PROVIDER_IDS['Tmdb']}</uniqueid></movie>
"""
    (movie_dir / "movie.nfo").write_text(nfo)
    (movie_dir / f"{MEDIA_TITLE} ({MEDIA_YEAR}).nfo").write_text(nfo)
    # Empty sibling paths at media_root (not nested inside Movies, which Jellyfin
    # forbids) used only by the P2-1 disposable-library scenario.
    for directory in ("P2Extra", "P2ExtraTwo"):
        (media_root / directory).mkdir(parents=True, exist_ok=True)
    generate_tv_fixture(media_root)


def generate_tv_fixture(media_root: Path) -> None:
    """Generate two three-episode series with long-enough media for Resume."""
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        raise HarnessError("ffmpeg is required only to generate the disposable capture TV media")
    env = {key: value for key, value in os.environ.items() if key != "LD_LIBRARY_PATH"}
    long_video = media_root / "tv-long.mp4"
    proc = subprocess.run([
        ffmpeg, "-hide_banner", "-loglevel", "error",
        "-f", "lavfi", "-i", f"color=c=blue:s=64x64:r=1:d={TV_RUNTIME_SECONDS}",
        "-frames:v", str(TV_RUNTIME_SECONDS), "-c:v", "libx264", "-preset", "ultrafast",
        "-pix_fmt", "yuv420p", "-an", "-movflags", "+faststart", "-y", str(long_video),
    ], env=env, text=True, capture_output=True, timeout=120)
    if proc.returncode != 0:
        raise HarnessError(f"failed to generate disposable capture TV media: {proc.stderr.strip()}")
    try:
        for series_index, series_name in enumerate(TV_SERIES, start=1):
            series_dir = media_root / TV_LIBRARY / f"{series_name} ({MEDIA_YEAR})"
            season_dir = series_dir / "Season 01"
            season_dir.mkdir(parents=True, exist_ok=True)
            provider_ids = TV_PROVIDER_IDS[series_index - 1]
            mpaa = f"<mpaa>{TV_SERIES_RATING}</mpaa>" if series_name == TV_RATED_SERIES else ""
            (series_dir / "tvshow.nfo").write_text(
                '<?xml version="1.0" encoding="utf-8"?>\n'
                f"<tvshow><title>{series_name}</title><plot>Disposable parity series.</plot>"
                f"<year>{MEDIA_YEAR}</year><status>Continuing</status>"
                f"<imdbid>{provider_ids['Imdb']}</imdbid><tmdbid>{provider_ids['Tmdb']}</tmdbid><tvdbid>{provider_ids['Tvdb']}</tvdbid>"
                f"<uniqueid type=\"imdb\" default=\"true\">{provider_ids['Imdb']}</uniqueid>"
                f"<uniqueid type=\"tmdb\">{provider_ids['Tmdb']}</uniqueid><uniqueid type=\"tvdb\">{provider_ids['Tvdb']}</uniqueid>"
                f"{mpaa}</tvshow>\n"
            )
            for episode, aired in ((1, "2024-01-01"), (2, "2024-01-08"), (3, TV_FUTURE_AIR_DATE)):
                stem = f"{series_name} - S01E{episode:02d}"
                shutil.copyfile(long_video, season_dir / f"{stem}.mp4")
                (season_dir / f"{stem}.nfo").write_text(
                    '<?xml version="1.0" encoding="utf-8"?>\n'
                    "<episodedetails>"
                    f"<title>P{series_index}E{episode}</title>"
                    f"<season>1</season><episode>{episode}</episode><aired>{aired}</aired>"
                    "<plot>Disposable parity episode.</plot>"
                    "</episodedetails>\n"
                )
    finally:
        long_video.unlink(missing_ok=True)


def ensure_official_media_library(base_url: str) -> None:
    """Create and verify the same movie/TV libraries used by Tektifin replay."""
    status, _, body = http_request(
        base_url,
        "POST",
        "/Users/AuthenticateByName",
        headers={"Authorization": CLIENT_AUTH, "Content-Type": "application/json"},
        body=json.dumps({"Username": ADMIN_USER, "Pw": ADMIN_PASSWORD}).encode(),
    )
    if status != 200:
        raise HarnessError(f"media setup admin login = {status}: {body[:200]!r}")
    token = json.loads(body)["AccessToken"]
    headers = {"X-Emby-Token": token, "Content-Type": "application/json"}
    path = (
        f"/Library/VirtualFolders?name={MEDIA_LIBRARY}&collectionType=movies"
        f"&paths=%2Fmedia%2F{MEDIA_LIBRARY}&refreshLibrary=false"
    )
    options = {
        "LibraryOptions": {
            "PathInfos": [{"Path": f"/media/{MEDIA_LIBRARY}"}],
            "EnableInternetProviders": False,
            "MetadataSavers": ["NfoSaver"],
        }
    }
    status, _, body = http_request(base_url, "POST", path, headers=headers, body=json.dumps(options).encode())
    if status != 204:
        raise HarnessError(f"media setup virtual folder = {status}: {body[:300]!r}")
    status, _, body = http_request(base_url, "POST", "/Library/Refresh", headers=headers)
    if status != 204:
        raise HarnessError(f"media setup refresh = {status}: {body[:300]!r}")

    deadline = time.monotonic() + 90
    item: dict[str, Any] | None = None
    while time.monotonic() < deadline:
        status, _, body = http_request(
            base_url,
            "GET",
            "/Items?Recursive=true&IncludeItemTypes=Movie",
            headers={"X-Emby-Token": token},
        )
        data = json.loads(body) if body else {}
        if data.get("TotalRecordCount", 0) == 1:
            item = data["Items"][0]
            break
        time.sleep(1)
    if item is None:
        raise HarnessError("official media scan did not produce exactly one movie")

    item.update({
        "Name": MEDIA_TITLE,
        "ProductionYear": MEDIA_YEAR,
        "OfficialRating": MEDIA_RATING,
        "Genres": MEDIA_GENRES,
        "Tags": MEDIA_TAGS,
        "Overview": MEDIA_OVERVIEW,
    })
    editable = {
        key: item[key]
        for key in ("Id", "Name", "ProductionYear", "OfficialRating", "Genres", "Tags", "Overview")
    }
    # Preserve only the deliberately nonexistent NFO IDs. This keeps the
    # fixture offline and deterministic while exercising provider-presence filters.
    editable["ProviderIds"] = dict(MOVIE_PROVIDER_IDS)
    update_status, _, update_body = http_request(
        base_url,
        "POST",
        f"/Items/{item['Id']}",
        headers=headers,
        body=json.dumps(editable).encode(),
    )
    # 10.10.7 can return 400 after applying editable fields. The verified read
    # below, not that setup response, is the authority for the fixture state.
    if update_status not in (200, 204, 400):
        raise HarnessError(f"media metadata update = {update_status}: {update_body[:300]!r}")
    status, _, body = http_request(base_url, "GET", f"/Items/{item['Id']}", headers={"X-Emby-Token": token})
    if status != 200:
        raise HarnessError(f"media metadata verification = {status}: {body[:300]!r}")
    stored = json.loads(body)
    expected = {
        "Name": MEDIA_TITLE,
        "ProductionYear": MEDIA_YEAR,
        "OfficialRating": MEDIA_RATING,
        "Genres": MEDIA_GENRES,
        "Tags": MEDIA_TAGS,
        "Overview": MEDIA_OVERVIEW,
        "ProviderIds": MOVIE_PROVIDER_IDS,
    }
    actual = {key: stored.get(key) for key in expected}
    if actual != expected:
        raise HarnessError(f"media metadata did not persist: update={update_status}, actual={actual!r}")

    tv_path = (
        f"/Library/VirtualFolders?name={TV_LIBRARY}&collectionType=tvshows"
        f"&paths=%2Fmedia%2F{TV_LIBRARY}&refreshLibrary=false"
    )
    tv_options = {
        "LibraryOptions": {
            "PathInfos": [{"Path": f"/media/{TV_LIBRARY}"}],
            "EnableInternetProviders": False,
            "MetadataSavers": ["NfoSaver"],
        }
    }
    status, _, body = http_request(base_url, "POST", tv_path, headers=headers, body=json.dumps(tv_options).encode())
    if status != 204:
        raise HarnessError(f"TV setup virtual folder = {status}: {body[:300]!r}")
    status, _, body = http_request(base_url, "POST", "/Library/Refresh", headers=headers)
    if status != 204:
        raise HarnessError(f"TV setup refresh = {status}: {body[:300]!r}")

    deadline = time.monotonic() + 120
    episodes: list[dict[str, Any]] = []
    while time.monotonic() < deadline:
        status, _, body = http_request(
            base_url,
            "GET",
            "/Items?Recursive=true&IncludeItemTypes=Episode",
            headers={"X-Emby-Token": token},
        )
        data = json.loads(body) if body else {}
        if data.get("TotalRecordCount", 0) == 6:
            episodes = data.get("Items") or []
            break
        time.sleep(1)
    if len(episodes) != 6:
        raise HarnessError("official TV scan did not produce exactly six episodes")
    for episode in episodes:
        if episode.get("RunTimeTicks", 0) <= 300 * 10_000_000:
            raise HarnessError(f"TV fixture runtime is too short for Resume: {episode.get('RunTimeTicks')!r}")
    status, _, body = http_request(
        base_url,
        "GET",
        "/Items?Recursive=true&IncludeItemTypes=Series&Fields=ProviderIds",
        headers={"X-Emby-Token": token},
    )
    series = json.loads(body) if body else {}
    actual_provider_ids = [item.get("ProviderIds") for item in series.get("Items", [])]
    if status != 200 or actual_provider_ids != list(TV_PROVIDER_IDS):
        raise HarnessError(f"TV provider IDs did not persist exactly: status={status}, actual={actual_provider_ids!r}")
    # The rated fixture series must carry its direct rating from tvshow.nfo
    # <mpaa> (probe Q1: series DTOs emit their own OfficialRating and Fields is
    # a no-op for it) while the unrated series omits the key entirely, so both
    # hasParentalRating polarities discriminate in the captured steps.
    actual_ratings = [item.get("OfficialRating") for item in series.get("Items", [])]
    if actual_ratings != [TV_SERIES_RATING, None]:
        raise HarnessError(f"TV series ratings did not persist exactly: status={status}, actual={actual_ratings!r}")
    status, _, body = http_request(base_url, "GET", "/Shows/Upcoming", headers={"X-Emby-Token": token})
    upcoming = json.loads(body) if body else {}
    if status != 200 or upcoming.get("TotalRecordCount", 0) != 2:
        raise HarnessError(f"official TV scan did not produce two upcoming episodes: status={status}, body={body[:300]!r}")


class JellyfinContainer:
    def __init__(self, image: str, *, memory: str = "1g") -> None:
        self.image = image
        self.memory = memory
        self.tmpdir: str | None = None
        self.name: str | None = None
        self.base_url: str | None = None
        self.digest: str | None = None
        self.pinned_ref: str | None = None
        self.cleanup: dict[str, Any] = {
            "containerRemoved": None,
            "tempDirRemoved": None,
            "errors": [],
        }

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
        generate_media_fixture(media_dir)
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
            ensure_official_media_library(self.base_url)
        except Exception:
            self.__exit__(None, None, None)
            raise
        return self

    def __exit__(self, _exc_type: Any, _exc: Any, _tb: Any) -> None:
        errors: list[str] = []
        if self.name:
            name = self.name
            proc = run_podman(["rm", "-f", name], check=False, timeout=60)
            listing = run_podman(["ps", "-a", "--format", "{{.Names}}"], check=False, timeout=30)
            names = set(listing.stdout.split()) if listing.returncode == 0 else set()
            removed = proc.returncode == 0 and listing.returncode == 0 and name not in names
            if not removed:
                errors.append(f"official container {name} still present after rm -f")
            _CONTAINERS.discard(name)
            self.name = None
            self.cleanup["containerRemoved"] = removed
        if self.tmpdir:
            tmpdir = self.tmpdir
            shutil.rmtree(tmpdir, ignore_errors=True)
            removed_tmp = not Path(tmpdir).exists()
            if not removed_tmp:
                errors.append(f"official temp dir {tmpdir} still present")
            self.tmpdir = None
            self.cleanup["tempDirRemoved"] = removed_tmp
        self.cleanup["errors"] = errors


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


def normalize_response(status: int, headers: dict[str, str], body: bytes, path: str = "") -> dict[str, Any]:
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
    # Jellyfin fills BitrateTest with random bytes. Preserve its exact size and
    # binary contract without making the golden fixture depend on random content.
    if status == 200 and path.split("?", 1)[0] == "/Playback/BitrateTest" and content_type == "application/octet-stream":
        return {
            "status": status,
            "contentType": content_type,
            "bodyKind": "binary",
            "body": {"sha256": "<bitrate-test>", "size": len(body)},
        }
    if content_type and content_type.startswith("image/"):
        return {
            "status": status,
            "contentType": content_type,
            "bodyKind": "binary",
            "body": {"sha256": hashlib.sha256(body).hexdigest(), "size": len(body)},
        }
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
        if variable == "p21_movies_path":
            parent = str(Path(str(value)).parent)
            if parent in ("", "."):
                variables["p21_extra_one"] = "P2Extra"
                variables["p21_extra_two"] = "P2ExtraTwo"
            else:
                variables["p21_extra_one"] = parent.rstrip("/") + "/P2Extra"
                variables["p21_extra_two"] = parent.rstrip("/") + "/P2ExtraTwo"
    for variable, item_name in step.get("captureItems", {}).items():
        if isinstance(parsed, list):
            items = parsed
        elif isinstance(parsed, dict):
            items = parsed.get("Items")
        else:
            items = None
        matches = [item for item in items or [] if isinstance(item, dict) and item.get("Name") == item_name]
        identifier = matches[0].get("Id") if len(matches) == 1 else None
        if not isinstance(identifier, (str, int, float)) and len(matches) == 1:
            identifier = matches[0].get("ItemId")
        if len(matches) != 1 or not isinstance(identifier, (str, int, float)):
            raise HarnessError(f"step {step['id']} expected one item named {item_name!r} for {variable} (status={status}, matches={len(matches)}, body={response_body[:400]!r})")
        variables[variable] = str(identifier)
    return status, resp_headers, response_body, parsed


def p11_full_config(*, cast_receiver: str = "6F511C87", subtitle_mode: str = "Always") -> dict[str, Any]:
    return {
        "AudioLanguagePreference": "jpn",
        "PlayDefaultAudioTrack": False,
        "SubtitleLanguagePreference": "spa",
        "DisplayMissingEpisodes": True,
        "GroupedFolders": ["00000000000000000000000000000001"],
        "SubtitleMode": subtitle_mode,
        "DisplayCollectionsView": True,
        "EnableLocalPassword": True,
        "OrderedViews": ["00000000000000000000000000000002"],
        "LatestItemsExcludes": ["00000000000000000000000000000003"],
        "MyMediaExcludes": ["00000000000000000000000000000004"],
        "HidePlayedInLatest": True,
        "RememberAudioSelections": False,
        "RememberSubtitleSelections": False,
        "EnableNextEpisodeAutoPlay": False,
        "CastReceiverId": cast_receiver,
    }


def p11_full_policy() -> dict[str, Any]:
    return {
        "IsAdministrator": False,
        "IsHidden": False,
        "EnableCollectionManagement": True,
        "EnableSubtitleManagement": True,
        "EnableLyricManagement": True,
        "IsDisabled": False,
        "MaxParentalRating": 7,
        "BlockedTags": ["blocked-tag"],
        "AllowedTags": ["allowed-tag"],
        "EnableUserPreferenceAccess": True,
        "AccessSchedules": [{"DayOfWeek": "Everyday", "StartHour": 8, "EndHour": 20}],
        "BlockUnratedItems": ["Movie"],
        "EnableRemoteControlOfOtherUsers": True,
        "EnableSharedDeviceControl": False,
        "EnableRemoteAccess": True,
        "EnableLiveTvManagement": False,
        "EnableLiveTvAccess": False,
        "EnableMediaPlayback": True,
        "EnableAudioPlaybackTranscoding": False,
        "EnableVideoPlaybackTranscoding": False,
        "EnablePlaybackRemuxing": False,
        "ForceRemoteSourceTranscoding": True,
        "EnableContentDeletion": True,
        "EnableContentDeletionFromFolders": ["folder-delete"],
        "EnableContentDownloading": False,
        "EnableSyncTranscoding": False,
        "EnableMediaConversion": False,
        "EnabledDevices": ["device-allowed"],
        "EnableAllDevices": False,
        "EnabledChannels": ["00000000000000000000000000000012"],
        "EnableAllChannels": False,
        "EnabledFolders": ["00000000000000000000000000000011"],
        "EnableAllFolders": False,
        "InvalidLoginAttemptCount": 2,
        "LoginAttemptsBeforeLockout": 5,
        "MaxActiveSessions": 3,
        "EnablePublicSharing": False,
        "BlockedMediaFolders": ["00000000000000000000000000000013"],
        "BlockedChannels": ["00000000000000000000000000000014"],
        "RemoteClientBitrateLimit": 1234,
        "AuthenticationProviderId": DEFAULT_AUTH_PROVIDER,
        "PasswordResetProviderId": DEFAULT_RESET_PROVIDER,
        "SyncPlayAccess": "JoinGroups",
    }


def p11_policy_providers() -> dict[str, str]:
    return {
        "AuthenticationProviderId": DEFAULT_AUTH_PROVIDER,
        "PasswordResetProviderId": DEFAULT_RESET_PROVIDER,
    }


def p1_step(step_id: str, description: str, method: str, path: str, token: str | None = "{{admin_token}}", **extra: Any) -> dict[str, Any]:
    step: dict[str, Any] = {
        "id": step_id,
        "description": description,
        "method": method,
        "path": path,
    }
    if token:
        step["headers"] = {"X-Emby-Token": token}
    if isinstance(extra.get("valueChecks"), dict):
        extra["valueChecks"] = [extra["valueChecks"]]
    step.update(extra)
    return step


def p1_media_auth_steps() -> list[dict[str, Any]]:
    return [
        p1_step(
            "auth-admin",
            "Authenticate the admin for the P1 media workflow",
            "POST",
            "/Users/AuthenticateByName",
            token=None,
            headers={"Authorization": CLIENT_AUTH},
            body={"type": "json", "value": {"Username": ADMIN_USER, "Pw": ADMIN_PASSWORD}},
            capture={"admin_token": "AccessToken", "admin_id": "User.Id", "session_id": "SessionInfo.Id"},
            shapeDepth=1,
            valueChecks=[{"path": "User.Name", "equals": ADMIN_USER}],
        ),
        p1_step(
            "movie-list",
            "Capture the deterministic one-movie library fixture",
            "GET",
            "/Items?Recursive=true&IncludeItemTypes=Movie",
            capture={"movie_id": "Items.0.Id"},
            shapeDepth=1,
            valueChecks=[{"path": "TotalRecordCount", "equals": 1}],
        ),
    ]


def p1_image_body(rgb: tuple[int, int, int]) -> dict[str, Any]:
    # Jellyfin 10.10.7 base64-decodes this stream despite the OpenAPI binary
    # schema. Raw ASCII base64 is therefore the authoritative wire payload.
    return {"type": "raw", "value": fixture_png_base64(rgb), "contentType": "image/png"}


def p13_scenario() -> dict[str, Any]:
    steps = p1_media_auth_steps()
    steps.extend([
        p1_step("p13-intros-empty", "GET /Items/{itemId}/Intros without intro media", "GET", "/Items/{{movie_id}}/Intros", shapeDepth=1, valueChecks=[{"path": "Items", "equals": []}, {"path": "TotalRecordCount", "equals": 0}]),
        p1_step("p13-rating-true", "POST Rating with likes=true maps to Rating 10", "POST", "/UserItems/{{movie_id}}/Rating?likes=true", shapeDepth=1, valueChecks=[{"path": "Likes", "equals": True}, {"path": "Rating", "equals": 10}]),
        p1_step("p13-rating-false", "POST Rating with likes=false maps to Rating 1", "POST", "/UserItems/{{movie_id}}/Rating?likes=false", shapeDepth=1, valueChecks=[{"path": "Likes", "equals": False}, {"path": "Rating", "equals": 1}]),
        p1_step("p13-rating-invalid", "Invalid likes returns the official validation ProblemDetails", "POST", "/UserItems/{{movie_id}}/Rating?likes=notabool", shapeDepth=2, valueChecks=[{"path": "status", "equals": 400}]),
        p1_step("p13-rating-missing-clears", "Omitted likes clears Likes and Rating", "POST", "/UserItems/{{movie_id}}/Rating", shapeDepth=1, valueChecks=[{"path": "PlayCount", "equals": 0}]),
        p1_step("p13-rating-delete", "DELETE Rating returns cleared UserItemDataDto", "DELETE", "/UserItems/{{movie_id}}/Rating", shapeDepth=1, valueChecks=[{"path": "PlayCount", "equals": 0}]),
        p1_step("p13-playing-start", "POST /PlayingItems/{itemId} starts direct play", "POST", "/PlayingItems/{{movie_id}}?playSessionId=tier1-play&positionTicks=0&playMethod=DirectPlay&canSeek=true&mediaSourceId={{movie_id}}", shapeDepth=1),
        p1_step("p13-playing-progress", "POST PlayingItems Progress updates playstate", "POST", "/PlayingItems/{{movie_id}}/Progress?playSessionId=tier1-play&positionTicks=1000000&isPaused=false&isMuted=true&canSeek=false&playMethod=DirectPlay", shapeDepth=1),
        p1_step("p13-playing-stop", "DELETE PlayingItems stops at 90 percent", "DELETE", "/PlayingItems/{{movie_id}}?playSessionId=tier1-play&positionTicks=9000000&playMethod=DirectPlay", shapeDepth=1),
        p1_step("p13-userdata-stopped", "GET UserData verifies played state and one play", "GET", "/UserItems/{{movie_id}}/UserData", shapeDepth=1, valueChecks=[{"path": "PlayCount", "equals": 1}, {"path": "Played", "equals": True}, {"path": "PlaybackPositionTicks", "equals": 0}]),
        p1_step("p13-playing-repeated-stop", "Repeated identical stop remains a 204", "DELETE", "/PlayingItems/{{movie_id}}?playSessionId=tier1-play&positionTicks=9000000&playMethod=DirectPlay", shapeDepth=1),
        p1_step("p13-userdata-repeated-stop", "Repeated stop does not increment play count", "GET", "/UserItems/{{movie_id}}/UserData", shapeDepth=1, valueChecks=[{"path": "PlayCount", "equals": 1}, {"path": "Played", "equals": True}, {"path": "PlaybackPositionTicks", "equals": 0}]),
    ])
    return {
        "id": "p13_playstate_rating_intros",
        "description": "P1-3 official playstate, likes/rating, repeated-stop and empty-intros behavior.",
        "steps": steps,
    }


def p14_scenario() -> dict[str, Any]:
    steps = p1_media_auth_steps()
    steps.extend([
        p1_step("p14-auth-providers", "GET /Auth/Providers", "GET", "/Auth/Providers", shapeDepth=1, valueChecks=[{"path": "0.Name", "equals": "Default"}]),
        p1_step("p14-reset-providers", "GET /Auth/PasswordResetProviders", "GET", "/Auth/PasswordResetProviders", shapeDepth=1, valueChecks=[{"path": "0.Name", "equals": "Default Password Reset Provider"}]),
        p1_step("p14-system-endpoint", "GET /System/Endpoint", "GET", "/System/Endpoint", shapeDepth=1),
        p1_step("p14-utc-time", "GET /GetUtcTime", "GET", "/GetUtcTime", shapeDepth=1),
        p1_step(
            "p14-create-device-user",
            "Create an isolated user for session and device checks",
            "POST",
            "/Users/New",
            body={"type": "json", "value": {"Name": "p14device", "Password": "tier1-p14-password"}},
            capture={"p14_user_id": "Id"},
            shapeDepth=1,
            valueChecks=[{"path": "Name", "equals": "p14device"}],
        ),
        p1_step(
            "p14-device-auth",
            "Authenticate the isolated device session",
            "POST",
            "/Users/AuthenticateByName",
            token=None,
            headers={"Authorization": 'MediaBrowser Client="Tier1Capture", Device="P14Device", DeviceId="p14-device", Version="1.0"'},
            body={"type": "json", "value": {"Username": "p14device", "Pw": "tier1-p14-password"}},
            capture={"p14_token": "AccessToken", "p14_session_id": "SessionInfo.Id"},
            shapeDepth=1,
            valueChecks=[{"path": "User.Name", "equals": "p14device"}],
        ),
        p1_step("p14-sessions-initial", "GET Sessions filtered to the isolated device", "GET", "/Sessions?deviceId=p14-device", token="{{p14_token}}", shapeDepth=1, valueChecks=[{"path": "0.DeviceId", "equals": "p14-device"}]),
        p1_step(
            "p14-capabilities-full",
            "POST full capabilities with official GeneralCommandType values",
            "POST",
            "/Sessions/Capabilities/Full?id={{p14_session_id}}",
            token="{{p14_token}}",
            body={"type": "json", "value": {"PlayableMediaTypes": ["Video"], "SupportedCommands": ["PlayState", "Play"], "SupportsMediaControl": True, "SupportsPersistentIdentifier": True}},
            shapeDepth=1,
        ),
        p1_step("p14-sessions-full-result", "Sessions reflects full capabilities", "GET", "/Sessions?deviceId=p14-device", token="{{p14_token}}", shapeDepth=1, valueChecks=[{"path": "0.Capabilities.SupportedCommands", "equals": ["PlayState", "Play"]}, {"path": "0.Capabilities.PlayableMediaTypes", "equals": ["Video"]}]),
        p1_step("p14-capabilities-repeated", "POST capabilities with repeated command query keys", "POST", "/Sessions/Capabilities?id={{p14_session_id}}&playableMediaTypes=Video&supportedCommands=PlayState&supportedCommands=DisplayMessage&supportsMediaControl=true&supportsPersistentIdentifier=true", token="{{p14_token}}", shapeDepth=1),
        p1_step("p14-sessions-repeated-result", "Sessions preserves repeated query commands", "GET", "/Sessions?deviceId=p14-device", token="{{p14_token}}", shapeDepth=1, valueChecks=[{"path": "0.Capabilities.SupportedCommands", "equals": ["PlayState", "DisplayMessage"]}]),
        p1_step(
            "p14-capabilities-invalid",
            "Full capabilities rejects a non-enum command",
            "POST",
            "/Sessions/Capabilities/Full?id={{p14_session_id}}",
            token="{{p14_token}}",
            body={"type": "json", "value": {"PlayableMediaTypes": ["Video"], "SupportedCommands": ["PlayPause"], "SupportsMediaControl": True, "SupportsPersistentIdentifier": True}},
            shapeDepth=2,
            valueChecks=[{"path": "status", "equals": 400}],
        ),
        p1_step("p14-viewing", "POST Sessions Viewing for the current session and movie", "POST", "/Sessions/Viewing?sessionId={{p14_session_id}}&itemId={{movie_id}}", token="{{p14_token}}", shapeDepth=1),
        p1_step("p14-sessions-viewing-result", "Sessions reflects NowViewingItem", "GET", "/Sessions?deviceId=p14-device", token="{{p14_token}}", shapeDepth=1, valueChecks=[{"path": "0.NowViewingItem.Type", "equals": "Movie"}]),
        p1_step("p14-devices-nonadmin-denied", "Non-admin Devices access returns an empty 403", "GET", "/Devices", token="{{p14_token}}", shapeDepth=1),
        p1_step("p14-devices-list", "Admin GET Devices ignores userId and returns all devices", "GET", "/Devices?userId={{p14_user_id}}", shapeDepth=2),
        p1_step("p14-device-info", "Admin GET Devices Info by device ID", "GET", "/Devices/Info?id=p14-device", shapeDepth=1, valueChecks=[{"path": "Id", "equals": "p14-device"}]),
        p1_step("p14-device-options-missing", "Admin GET Devices Options before a row exists returns ProblemDetails", "GET", "/Devices/Options?id=p14-device", shapeDepth=1, valueChecks=[{"path": "status", "equals": 404}]),
        p1_step("p14-device-options-set", "Admin POST Devices Options custom name", "POST", "/Devices/Options?id=p14-device", body={"type": "json", "value": {"Id": 0, "DeviceId": "p14-device", "CustomName": "Probe Device"}}, shapeDepth=1),
        p1_step("p14-device-options-get", "Admin GET Devices Options returns the persisted name", "GET", "/Devices/Options?id=p14-device", shapeDepth=1, valueChecks=[{"path": "DeviceId", "equals": "p14-device"}, {"path": "CustomName", "equals": "Probe Device"}, {"path": "Id", "equals": 1}]),
        p1_step("p14-tasks-list", "GET ScheduledTasks exposes real tasks only", "GET", "/ScheduledTasks", shapeDepth=1),
        p1_step("p14-task-get", "GET the official RefreshLibrary task ID", "GET", "/ScheduledTasks/7738148ffcd07979c7ceb148e06b3aed", shapeDepth=1, valueChecks=[{"path": "Key", "equals": "RefreshLibrary"}, {"path": "Name", "equals": "Scan Media Library"}]),
        p1_step("p14-task-triggers", "POST RefreshLibrary interval trigger", "POST", "/ScheduledTasks/7738148ffcd07979c7ceb148e06b3aed/Triggers", body={"type": "json", "value": [{"Type": "IntervalTrigger", "IntervalTicks": 864000000000}]}, shapeDepth=1),
        p1_step("p14-task-triggers-result", "GET task verifies the persisted trigger", "GET", "/ScheduledTasks/7738148ffcd07979c7ceb148e06b3aed", shapeDepth=2, valueChecks=[{"path": "Triggers.0.IntervalTicks", "equals": 864000000000}]),
        p1_step("p14-task-start", "POST starts the real library scan task", "POST", "/ScheduledTasks/Running/7738148ffcd07979c7ceb148e06b3aed", shapeDepth=1),
        p1_step("p14-task-stop", "DELETE cancels the real library scan task", "DELETE", "/ScheduledTasks/Running/7738148ffcd07979c7ceb148e06b3aed", shapeDepth=1),
    ])
    return {
        "id": "p14_sessions_devices_tasks",
        "description": "P1-4 official providers, capabilities, viewing, devices, scan tasks and system telemetry.",
        "steps": steps,
    }


def p15_scenario() -> dict[str, Any]:
    red = (255, 0, 0)
    blue = (0, 0, 255)
    green = (0, 255, 0)
    steps = p1_media_auth_steps()
    steps.extend([
        p1_step("p15-primary-clear-initial", "DELETE Primary index zero establishes a deterministic empty slot", "DELETE", "/Items/{{movie_id}}/Images/Primary/0", shapeDepth=1),
        p1_step("p15-primary-initial-missing", "Primary index zero starts absent", "GET", "/Items/{{movie_id}}/Images/Primary/0", shapeDepth=1, valueChecks=[{"path": "$", "equals": "Fixture does not have an image of type Primary"}]),
        p1_step("p15-primary-upload-zero", "POST base64 Primary index zero", "POST", "/Items/{{movie_id}}/Images/Primary/0", body=p1_image_body(red), shapeDepth=1),
        p1_step("p15-primary-get-zero", "GET Primary returns the exact uploaded bytes", "GET", "/Items/{{movie_id}}/Images/Primary/0", shapeDepth=1),
        p1_step("p15-primary-upload-nonzero", "POST Primary nonzero replaces the single index-zero slot", "POST", "/Items/{{movie_id}}/Images/Primary/1", body=p1_image_body(blue), shapeDepth=1),
        p1_step("p15-primary-get-replaced", "GET Primary index zero returns the replacement bytes", "GET", "/Items/{{movie_id}}/Images/Primary/0", shapeDepth=1),
        p1_step("p15-primary-get-nonzero-missing", "GET Primary nonzero remains absent", "GET", "/Items/{{movie_id}}/Images/Primary/1", shapeDepth=1, valueChecks=[{"path": "$", "equals": "Fixture does not have an image of type Primary"}]),
        p1_step("p15-primary-delete-nonzero", "DELETE Primary nonzero is a no-op", "DELETE", "/Items/{{movie_id}}/Images/Primary/1", shapeDepth=1),
        p1_step("p15-primary-get-after-noop", "Primary index zero survives nonzero delete", "GET", "/Items/{{movie_id}}/Images/Primary/0", shapeDepth=1),
        p1_step("p15-backdrop-upload-zero", "POST Backdrop index zero", "POST", "/Items/{{movie_id}}/Images/Backdrop/0", body=p1_image_body(red), shapeDepth=1),
        p1_step("p15-backdrop-upload-one", "POST Backdrop index one", "POST", "/Items/{{movie_id}}/Images/Backdrop/1", body=p1_image_body(blue), shapeDepth=1),
        p1_step("p15-backdrop-upload-two", "POST Backdrop index two", "POST", "/Items/{{movie_id}}/Images/Backdrop/2", body=p1_image_body(green), shapeDepth=1),
        p1_step("p15-backdrop-get-zero", "GET Backdrop index zero bytes", "GET", "/Items/{{movie_id}}/Images/Backdrop/0", shapeDepth=1),
        p1_step("p15-backdrop-get-one", "GET Backdrop index one bytes", "GET", "/Items/{{movie_id}}/Images/Backdrop/1", shapeDepth=1),
        p1_step("p15-backdrop-get-two", "GET Backdrop index two bytes", "GET", "/Items/{{movie_id}}/Images/Backdrop/2", shapeDepth=1),
        p1_step("p15-backdrop-reorder", "POST Backdrop reorder one to two", "POST", "/Items/{{movie_id}}/Images/Backdrop/1/Index?newIndex=2", shapeDepth=1),
        p1_step("p15-backdrop-get-one-reordered", "GET reordered Backdrop index one", "GET", "/Items/{{movie_id}}/Images/Backdrop/1", shapeDepth=1),
        p1_step("p15-backdrop-get-two-reordered", "GET reordered Backdrop index two", "GET", "/Items/{{movie_id}}/Images/Backdrop/2", shapeDepth=1),
        p1_step("p15-backdrop-delete-one", "DELETE Backdrop index one compacts later indexes", "DELETE", "/Items/{{movie_id}}/Images/Backdrop/1", shapeDepth=1),
        p1_step("p15-backdrop-get-one-deleted", "GET compacted Backdrop index one", "GET", "/Items/{{movie_id}}/Images/Backdrop/1", shapeDepth=1),
        p1_step("p15-backdrop-get-two-deleted", "GET removed Backdrop index two is absent", "GET", "/Items/{{movie_id}}/Images/Backdrop/2", shapeDepth=1, valueChecks=[{"path": "$", "equals": "Fixture does not have an image of type Backdrop"}]),
        p1_step("p15-primary-reorder-rejected", "POST Primary reorder returns the official 400 text error", "POST", "/Items/{{movie_id}}/Images/Primary/1/Index?newIndex=2", shapeDepth=1),
        p1_step("p15-user-image-post", "POST /UserImage with base64 PNG", "POST", "/UserImage?userId={{admin_id}}", body=p1_image_body(red), shapeDepth=1),
        p1_step("p15-user-image-get", "GET /UserImage returns exact avatar bytes", "GET", "/UserImage?userId={{admin_id}}", shapeDepth=1),
        p1_step("p15-user-image-delete", "DELETE /UserImage", "DELETE", "/UserImage?userId={{admin_id}}", shapeDepth=1),
        p1_step("p15-user-image-deleted", "GET deleted /UserImage returns ProblemDetails", "GET", "/UserImage?userId={{admin_id}}", shapeDepth=1, valueChecks=[{"path": "status", "equals": 404}]),
    ])
    return {
        "id": "p15_indexed_images",
        "description": "P1-5 official single-slot Primary, indexed Backdrop reorder/delete and UserImage wire behavior.",
        "steps": steps,
    }


def p16_scenario() -> dict[str, Any]:
    steps = p1_media_auth_steps()
    steps.extend([
        p1_step("p16-filters2", "GET /Items/Filters2 for the NFO metadata fixture", "GET", "/Items/Filters2?userId={{admin_id}}&includeItemTypes=Movie&recursive=true", shapeDepth=2),
        p1_step("p16-grouping-options", "GET /UserViews/GroupingOptions returns library views", "GET", "/UserViews/GroupingOptions", shapeDepth=2, valueChecks=[{"path": "0.Name", "equals": "Movies"}]),
        p1_step("p16-grouping-options-alias", "GET user GroupingOptions alias returns the same library view", "GET", "/Users/{{admin_id}}/GroupingOptions", shapeDepth=2, valueChecks=[{"path": "0.Name", "equals": "Movies"}]),
        p1_step("p16-api-key-create", "POST /Auth/Keys creates an API key", "POST", "/Auth/Keys?app=Tier1Key", body={"type": "json", "value": {}}, shapeDepth=1),
        p1_step("p16-api-key-list", "GET /Auth/Keys lists the created key", "GET", "/Auth/Keys", capture={"api_key_id": "Items.0.Id"}, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 1}]),
        p1_step("p16-api-key-revoke", "DELETE /Auth/Keys/{key} with the listed ID", "DELETE", "/Auth/Keys/{{api_key_id}}", shapeDepth=1),
        p1_step("p16-api-key-list-after-revoke", "GET /Auth/Keys after revoke", "GET", "/Auth/Keys", shapeDepth=2),
    ])
    return {
        "id": "p16_filters_views_keys",
        "description": "P1-6 official Filters2, library grouping views and API-key lifecycle with documented safe-secret divergences.",
        "steps": steps,
    }


def p17_scenario() -> dict[str, Any]:
    """P1-7 client paging, targeting, body, and playback wire behavior."""
    viewer = "{{p17_viewer_token}}"

    def json_body(value: Any) -> dict[str, Any]:
        return {"type": "json", "value": value}

    def raw_body(value: str) -> dict[str, Any]:
        return {"type": "raw", "value": value}

    steps = p1_media_auth_steps()
    steps.extend([
        p1_step("p17-create-viewer", "Create the P1-7 viewer", "POST", "/Users/New", body=json_body({"Name": "p17viewer", "Password": "p17-viewer-password"}), capture={"p17_viewer_id": "Id"}, shapeDepth=1, valueChecks=[{"path": "Name", "equals": "p17viewer"}]),
        p1_step("p17-auth-viewer", "Authenticate the P1-7 viewer", "POST", "/Users/AuthenticateByName", token=None, headers={"Authorization": CLIENT_AUTH}, body=json_body({"Username": "p17viewer", "Pw": "p17-viewer-password"}), capture={"p17_viewer_token": "AccessToken", "p17_viewer_session_id": "SessionInfo.Id"}, shapeDepth=1, valueChecks=[{"path": "User.Name", "equals": "p17viewer"}]),
        p1_step("p17-episode-list", "Capture six TV episodes by their stable fixture names", "GET", "/Items?Recursive=true&IncludeItemTypes=Episode&SortBy=SortName&SortOrder=Ascending", captureItems={
            "p17_p1e1_id": "P1E1", "p17_p1e2_id": "P1E2", "p17_p1e3_id": "P1E3",
            "p17_p2e1_id": "P2E1", "p17_p2e2_id": "P2E2", "p17_p2e3_id": "P2E3",
        }, shapeDepth=1, valueChecks={"path": "TotalRecordCount", "equals": 6}),

        p1_step("p17-nextup-mark-p1", "Mark P1E1 played for the viewer", "POST", "/UserItems/{{p17_p1e1_id}}/UserData", token=viewer, body=json_body({"Played": True}), shapeDepth=1, valueChecks=[{"path": "Played", "equals": True}]),
        p1_step("p17-nextup-mark-p2", "Mark P2E1 played for the viewer", "POST", "/UserItems/{{p17_p2e1_id}}/UserData", token=viewer, body=json_body({"Played": True}), shapeDepth=1, valueChecks=[{"path": "Played", "equals": True}]),
        p1_step("p17-nextup-default", "NextUp returns one next episode per series in tie sort order", "GET", "/Shows/NextUp", token=viewer, capture={"p17_p1_series_id": "Items.0.SeriesId", "p17_p2_series_id": "Items.1.SeriesId"}, shapeDepth=2, valueChecks=[
            {"path": "TotalRecordCount", "equals": 2}, {"path": "StartIndex", "equals": 0},
            {"path": "Items.0.Name", "equals": "P1E2"}, {"path": "Items.1.Name", "equals": "P2E2"},
        ]),
        p1_step("p17-nextup-first", "NextUp first page keeps the independent total", "GET", "/Shows/NextUp?limit=1&startIndex=0", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P1E2"}]),
        p1_step("p17-nextup-second", "NextUp second page advances the offset", "GET", "/Shows/NextUp?limit=1&startIndex=1", token=viewer, shapeDepth=2, valueChecks=[
            {"path": "TotalRecordCount", "equals": 2}, {"path": "StartIndex", "equals": 1}, {"path": "Items.0.Name", "equals": "P2E2"},
        ]),
        p1_step("p17-nextup-deep", "NextUp deep empty page keeps the total", "GET", "/Shows/NextUp?limit=1&startIndex=999", token=viewer, shapeDepth=2, valueChecks=[
            {"path": "TotalRecordCount", "equals": 2}, {"path": "StartIndex", "equals": 999}, {"path": "Items", "equals": []},
        ]),
        p1_step("p17-nextup-zero", "NextUp zero limit is empty with a total", "GET", "/Shows/NextUp?limit=0", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items", "equals": []}]),
        p1_step("p17-nextup-negative", "NextUp negative limit is empty with a total", "GET", "/Shows/NextUp?limit=-1", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items", "equals": []}]),
        p1_step("p17-nextup-negative-start", "NextUp negative start uses offset zero and echoes", "GET", "/Shows/NextUp?startIndex=-1", token=viewer, shapeDepth=2, valueChecks=[{"path": "StartIndex", "equals": -1}, {"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P1E2"}, {"path": "Items.1.Name", "equals": "P2E2"}]),
        p1_step("p17-nextup-count-disabled", "NextUp disabled count is zero rather than page length", "GET", "/Shows/NextUp?limit=1&startIndex=0&enableTotalRecordCount=false", token=viewer, shapeDepth=2, valueChecks=[
            {"path": "TotalRecordCount", "equals": 0}, {"path": "Items.0.Name", "equals": "P1E2"},
        ]),
        p1_step("p17-nextup-invalid-limit", "NextUp rejects a nonnumeric limit", "GET", "/Shows/NextUp?limit=abc", token=viewer, shapeDepth=2, valueChecks=[
            {"path": "status", "equals": 400}, {"path": "errors.limit.0", "equals": "The value 'abc' is not valid."},
        ]),
        p1_step("p17-nextup-omission", "NextUp omits UserData and image fields", "GET", "/Shows/NextUp?enableUserData=false&enableImages=false", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P1E2"}, {"path": "Items.1.Name", "equals": "P2E2"}]),
        p1_step("p17-nextup-admin-target", "Admin NextUp targets the viewer", "GET", "/Shows/NextUp?userId={{p17_viewer_id}}", shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P1E2"}, {"path": "Items.1.Name", "equals": "P2E2"}]),
        p1_step("p17-nextup-series-target", "Series-filtered NextUp applies the target user ACL", "GET", "/Shows/NextUp?seriesId={{p17_p1_series_id}}&userId={{p17_viewer_id}}", shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 1}, {"path": "Items.0.Name", "equals": "P1E2"}]),
        p1_step("p17-nextup-cross-user", "Viewer cannot target admin NextUp", "GET", "/Shows/NextUp?userId={{admin_id}}", token=viewer, shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),
        p1_step("p17-nextup-alias-404", "Users Shows NextUp alias is not official", "GET", "/Users/{{p17_viewer_id}}/Shows/NextUp", shapeDepth=1),

        p1_step("p17-resume-seed-p1", "Seed P1E2 resume with an explicit older date", "POST", "/UserItems/{{p17_p1e2_id}}/UserData", token=viewer, body=json_body({"PlaybackPositionTicks": 200000000, "Played": False, "LastPlayedDate": "2024-02-01T00:00:00Z"}), shapeDepth=1, valueChecks={"path": "PlaybackPositionTicks", "equals": 200000000}),
        p1_step("p17-resume-seed-p2", "Seed P2E2 resume with an explicit newer date", "POST", "/UserItems/{{p17_p2e2_id}}/UserData", token=viewer, body=json_body({"PlaybackPositionTicks": 200000000, "Played": False, "LastPlayedDate": "2024-02-02T00:00:00Z"}), shapeDepth=1, valueChecks={"path": "PlaybackPositionTicks", "equals": 200000000}),
        p1_step("p17-resume-default", "Resume returns both partial episodes in recency order", "GET", "/UserItems/Resume", token=viewer, shapeDepth=2, valueChecks=[
            {"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P2E2"}, {"path": "Items.1.Name", "equals": "P1E2"},
        ]),
        p1_step("p17-resume-first", "Resume first page keeps the independent total", "GET", "/UserItems/Resume?limit=1&startIndex=0", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P2E2"}]),
        p1_step("p17-resume-second", "Resume second page advances the offset", "GET", "/UserItems/Resume?limit=1&startIndex=1", token=viewer, shapeDepth=2, valueChecks=[
            {"path": "TotalRecordCount", "equals": 2}, {"path": "StartIndex", "equals": 1}, {"path": "Items.0.Name", "equals": "P1E2"},
        ]),
        p1_step("p17-resume-deep", "Resume deep empty page keeps the total", "GET", "/UserItems/Resume?limit=1&startIndex=999", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items", "equals": []}]),
        p1_step("p17-resume-zero", "Resume zero limit is empty with a total", "GET", "/UserItems/Resume?limit=0", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items", "equals": []}]),
        p1_step("p17-resume-negative", "Resume negative limit is empty with a total", "GET", "/UserItems/Resume?limit=-1", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items", "equals": []}]),
        p1_step("p17-resume-count-disabled", "Resume disabled count is page length", "GET", "/UserItems/Resume?limit=1&startIndex=0&enableTotalRecordCount=false", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 1}, {"path": "Items.0.Name", "equals": "P2E2"}]),
        p1_step("p17-resume-admin-alias", "Admin Resume path alias targets the viewer", "GET", "/Users/{{p17_viewer_id}}/Items/Resume", shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P2E2"}, {"path": "Items.1.Name", "equals": "P1E2"}]),
        p1_step("p17-resume-cross-user", "Viewer cannot target admin Resume", "GET", "/UserItems/Resume?userId={{admin_id}}", token=viewer, shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),
        p1_step("p17-resume-omission", "Resume omits UserData and image fields", "GET", "/UserItems/Resume?limit=1&enableUserData=false&enableImages=false", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P2E2"}]),

        p1_step("p17-upcoming-default", "Upcoming returns both future local NFO episodes", "GET", "/Shows/Upcoming", token=viewer, shapeDepth=2, valueChecks=[
            {"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P1E3"}, {"path": "Items.1.Name", "equals": "P2E3"},
        ]),
        p1_step("p17-upcoming-first", "Upcoming first page uses page-length total", "GET", "/Shows/Upcoming?limit=1&startIndex=0", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 1}, {"path": "Items.0.Name", "equals": "P1E3"}]),
        p1_step("p17-upcoming-second", "Upcoming second page advances the offset", "GET", "/Shows/Upcoming?limit=1&startIndex=1", token=viewer, shapeDepth=2, valueChecks=[
            {"path": "TotalRecordCount", "equals": 1}, {"path": "StartIndex", "equals": 1}, {"path": "Items.0.Name", "equals": "P2E3"},
        ]),
        p1_step("p17-upcoming-deep", "Upcoming deep page has zero page-length total", "GET", "/Shows/Upcoming?limit=1&startIndex=999", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []}]),
        p1_step("p17-upcoming-zero", "Upcoming zero limit is empty", "GET", "/Shows/Upcoming?limit=0", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []}]),
        p1_step("p17-upcoming-negative", "Upcoming negative limit uses the default", "GET", "/Shows/Upcoming?limit=-1", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P1E3"}, {"path": "Items.1.Name", "equals": "P2E3"}]),
        p1_step("p17-upcoming-negative-start", "Upcoming negative start echoes", "GET", "/Shows/Upcoming?startIndex=-1", token=viewer, shapeDepth=2, valueChecks=[{"path": "StartIndex", "equals": -1}, {"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P1E3"}, {"path": "Items.1.Name", "equals": "P2E3"}]),
        p1_step("p17-upcoming-count-disabled", "Upcoming disabled count is page length", "GET", "/Shows/Upcoming?limit=1&startIndex=0&enableTotalRecordCount=false", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 1}, {"path": "Items.0.Name", "equals": "P1E3"}]),
        p1_step("p17-upcoming-admin-target", "Admin Upcoming targets the viewer", "GET", "/Shows/Upcoming?userId={{p17_viewer_id}}", shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "P1E3"}, {"path": "Items.1.Name", "equals": "P2E3"}]),
        p1_step("p17-upcoming-cross-user", "Viewer cannot target admin Upcoming", "GET", "/Shows/Upcoming?userId={{admin_id}}", token=viewer, shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),
        p1_step("p17-upcoming-omission", "Upcoming omits UserData and image fields", "GET", "/Shows/Upcoming?limit=1&enableUserData=false&enableImages=false", token=viewer, shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 1}, {"path": "Items.0.Name", "equals": "P1E3"}]),

        p1_step("p17-latest-favorite", "Set the viewer movie favorite for Latest targeting", "POST", "/UserItems/{{movie_id}}/UserData", token=viewer, body=json_body({"IsFavorite": True}), shapeDepth=1, valueChecks={"path": "IsFavorite", "equals": True}),
        p1_step("p17-latest-admin-target", "Admin Latest returns the target user data", "GET", "/Items/Latest?includeItemTypes=Movie&userId={{p17_viewer_id}}", shapeDepth=1, valueChecks=[
            {"path": "0.Name", "equals": MEDIA_TITLE}, {"path": "0.UserData.IsFavorite", "equals": True},
        ]),
        p1_step("p17-latest-path-alias", "Latest path alias targets the viewer", "GET", "/Users/{{p17_viewer_id}}/Items/Latest?includeItemTypes=Movie", shapeDepth=1, valueChecks={"path": "0.UserData.IsFavorite", "equals": True}),
        p1_step("p17-latest-zero", "Latest zero limit returns a bare empty array", "GET", "/Items/Latest?includeItemTypes=Movie&limit=0", token=viewer, shapeDepth=1, valueChecks={"path": "$", "equals": []}),
        p1_step("p17-latest-negative", "Latest negative limit uses the default", "GET", "/Items/Latest?includeItemTypes=Movie&limit=-1", token=viewer, shapeDepth=1, valueChecks={"path": "0.Name", "equals": MEDIA_TITLE}),
        p1_step("p17-latest-start-ignored", "Latest ignores startIndex", "GET", "/Items/Latest?includeItemTypes=Movie&startIndex=999", token=viewer, shapeDepth=1, valueChecks={"path": "0.Name", "equals": MEDIA_TITLE}),
        p1_step("p17-latest-invalid", "Latest rejects a nonnumeric limit", "GET", "/Items/Latest?limit=abc", token=viewer, shapeDepth=2, valueChecks={"path": "status", "equals": 400}),
        p1_step("p17-latest-cross-user", "Viewer cannot target admin Latest", "GET", "/Items/Latest?userId={{admin_id}}", token=viewer, shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),
        p1_step("p17-latest-omission", "Latest omits UserData and image fields", "GET", "/Items/Latest?includeItemTypes=Movie&enableUserData=false&enableImages=false", token=viewer, shapeDepth=1, valueChecks={"path": "0.Name", "equals": MEDIA_TITLE}),

        p1_step("p17-views-default", "UserViews returns the accumulated library and virtual views", "GET", "/UserViews", captureItems={"p17_movies_view_id": MEDIA_LIBRARY, "p17_tv_view_id": TV_LIBRARY}, valueChecks=[{"path": "TotalRecordCount", "equals": 4}, {"path": "Items.0.Name", "equals": "Collections"}, {"path": "Items.1.Name", "equals": "Movies"}, {"path": "Items.2.Name", "equals": "Playlists"}, {"path": "Items.3.Name", "equals": "TV"}], shapeDepth=2),
        p1_step("p17-views-limit-ignored", "UserViews ignores limit", "GET", "/UserViews?limit=0", valueChecks=[{"path": "TotalRecordCount", "equals": 4}, {"path": "Items.0.Name", "equals": "Collections"}, {"path": "Items.1.Name", "equals": "Movies"}, {"path": "Items.2.Name", "equals": "Playlists"}, {"path": "Items.3.Name", "equals": "TV"}], shapeDepth=2),
        p1_step("p17-views-preset-ignored", "UserViews ignores invalid presetViews", "GET", "/UserViews?presetViews=abc", valueChecks=[{"path": "TotalRecordCount", "equals": 4}, {"path": "Items.0.Name", "equals": "Collections"}, {"path": "Items.1.Name", "equals": "Movies"}, {"path": "Items.2.Name", "equals": "Playlists"}, {"path": "Items.3.Name", "equals": "TV"}], shapeDepth=2),
        p1_step("p17-views-path-alias", "Users Views alias works", "GET", "/Users/{{admin_id}}/Views", valueChecks=[{"path": "TotalRecordCount", "equals": 4}, {"path": "Items.0.Name", "equals": "Collections"}, {"path": "Items.1.Name", "equals": "Movies"}, {"path": "Items.2.Name", "equals": "Playlists"}, {"path": "Items.3.Name", "equals": "TV"}], shapeDepth=2),
        p1_step("p17-views-alias-404", "Users UserViews alias is not official", "GET", "/Users/{{admin_id}}/UserViews", shapeDepth=1),
        p1_step("p17-views-cross-user", "Viewer cannot target admin Views", "GET", "/UserViews?userId={{admin_id}}", token=viewer, shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),
        p1_step("p17-users-viewer-list", "Non-admin Users returns the full safe array", "GET", "/Users", token=viewer, shapeDepth=1),
        p1_step("p17-users-invalid-hidden", "Users rejects an invalid isHidden boolean", "GET", "/Users?isHidden=abc", shapeDepth=2, valueChecks={"path": "errors.isHidden.0", "equals": "The value 'abc' is not valid."}),

        p1_step("p17-restrict-viewer", "Restrict the viewer to the Movies view", "POST", "/Users/{{p17_viewer_id}}/Policy", body=json_body({
            "EnabledFolders": ["{{p17_movies_view_id}}"], "EnableAllFolders": False,
            "AuthenticationProviderId": DEFAULT_AUTH_PROVIDER, "PasswordResetProviderId": DEFAULT_RESET_PROVIDER,
        }), shapeDepth=1),
        p1_step("p17-views-target-scope", "Admin Views applies the target library scope", "GET", "/UserViews?userId={{p17_viewer_id}}", valueChecks=[{"path": "TotalRecordCount", "equals": 2}, {"path": "Items.0.Name", "equals": "Movies"}, {"path": "Items.1.Name", "equals": "Playlists"}], shapeDepth=2),
        p1_step("p17-nextup-target-scope", "Admin NextUp applies the target library scope", "GET", "/Shows/NextUp?userId={{p17_viewer_id}}", shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []}]),
        p1_step("p17-upcoming-target-scope", "Admin Upcoming applies the target library scope", "GET", "/Shows/Upcoming?userId={{p17_viewer_id}}", shapeDepth=2, valueChecks=[{"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []}]),

        p1_step("p17-userdata-empty-object", "UserData empty object is a no-op", "POST", "/UserItems/{{movie_id}}/UserData", token=viewer, body=json_body({}), shapeDepth=1, valueChecks={"path": "IsFavorite", "equals": True}),
        p1_step("p17-userdata-empty-body", "UserData rejects an empty body", "POST", "/UserItems/{{movie_id}}/UserData", token=viewer, body=raw_body(""), shapeDepth=2),
        p1_step("p17-userdata-malformed", "UserData rejects malformed JSON", "POST", "/UserItems/{{movie_id}}/UserData", token=viewer, body=raw_body('{"Played":'), shapeDepth=2),
        p1_step("p17-userdata-admin-target", "Admin UserData reads the viewer target", "GET", "/UserItems/{{movie_id}}/UserData?userId={{p17_viewer_id}}", shapeDepth=1, valueChecks={"path": "IsFavorite", "equals": True}),
        p1_step("p17-userdata-cross-user", "Viewer cannot target admin UserData", "GET", "/UserItems/{{movie_id}}/UserData?userId={{admin_id}}", token=viewer, shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),
        p1_step("p17-userdata-unknown-target", "Unknown UserData target is a 404 ProblemDetails", "GET", "/UserItems/{{movie_id}}/UserData?userId=ffffffffffffffffffffffffffffffff", shapeDepth=2, valueChecks={"path": "title", "equals": "Not Found"}),
        p1_step("p17-userdata-likes", "UserData Likes persists the coupled rating", "POST", "/UserItems/{{movie_id}}/UserData", token=viewer, body=json_body({"Likes": True}), shapeDepth=1, valueChecks={"path": "Rating", "equals": 10}),
        p1_step("p17-userdata-rating-invalid", "Out-of-range rating is rejected", "POST", "/UserItems/{{movie_id}}/UserData", token=viewer, body=json_body({"Rating": 99}), shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),
        p1_step("p17-userdata-rating-preserved", "Rejected rating preserves the prior value", "GET", "/UserItems/{{movie_id}}/UserData", token=viewer, shapeDepth=1, valueChecks={"path": "Rating", "equals": 10}),

        p1_step("p17-playbackinfo-empty", "PlaybackInfo accepts an empty body and stamps direct-play source fields", "POST", "/Items/{{movie_id}}/PlaybackInfo", token=viewer, body=raw_body(""), shapeDepth=1, valueChecks=[
            {"path": "MediaSources.0.HasSegments", "equals": False},
            {"path": "MediaSources.0.UseMostCompatibleTranscodingProfile", "equals": False},
            {"path": "MediaSources.0.RequiredHttpHeaders", "equals": {}},
        ]),
        p1_step("p17-playbackinfo-null", "PlaybackInfo accepts literal null", "POST", "/Items/{{movie_id}}/PlaybackInfo", token=viewer, body=raw_body("null"), shapeDepth=1),
        p1_step("p17-playbackinfo-malformed", "PlaybackInfo rejects malformed JSON", "POST", "/Items/{{movie_id}}/PlaybackInfo", token=viewer, body=raw_body('{"MediaSourceId":'), shapeDepth=2),
        p1_step("p17-playbackinfo-body-user-acl", "PlaybackInfo enforces body UserId ACL without a query target", "POST", "/Items/{{movie_id}}/PlaybackInfo", token=viewer, body=json_body({"UserId": "{{admin_id}}"}), shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),
        p1_step("p17-playbackinfo-body-target-scope", "PlaybackInfo body target applies the target library scope", "POST", "/Items/{{p17_p1e2_id}}/PlaybackInfo", body=json_body({"UserId": "{{p17_viewer_id}}"}), shapeDepth=2, valueChecks=[{"path": "title", "equals": "Not Found"}, {"path": "status", "equals": 404}]),
        p1_step("p17-playbackinfo-query-overrides-body", "PlaybackInfo query target overrides an unknown body UserId", "POST", "/Items/{{p17_p1e2_id}}/PlaybackInfo?userId={{admin_id}}", body=json_body({"UserId": "ffffffffffffffffffffffffffffffff"}), shapeDepth=1, valueChecks={"path": "MediaSources.0.RunTimeTicks", "equals": 3100000000}),
        p1_step("p17-playbackinfo-get-target-scope", "PlaybackInfo GET target applies the target library scope", "GET", "/Items/{{p17_p1e2_id}}/PlaybackInfo?userId={{p17_viewer_id}}", shapeDepth=2, valueChecks=[{"path": "title", "equals": "Not Found"}, {"path": "status", "equals": 404}]),
        p1_step("p17-playbackinfo-self-target-scope", "PlaybackInfo self target returns the inaccessible-item ProblemDetails", "POST", "/Items/{{p17_p1e2_id}}/PlaybackInfo", token=viewer, body=raw_body(""), shapeDepth=2, valueChecks=[{"path": "title", "equals": "Not Found"}, {"path": "status", "equals": 404}]),
        p1_step("p17-playbackinfo-unknown-item", "PlaybackInfo returns ProblemDetails for an unknown item", "POST", "/Items/ffffffffffffffffffffffffffffffff/PlaybackInfo", body=raw_body(""), shapeDepth=2, valueChecks=[{"path": "title", "equals": "Not Found"}, {"path": "status", "equals": 404}]),
        p1_step("p17-playbackinfo-query-cross-user", "PlaybackInfo enforces query target ACL", "POST", "/Items/{{movie_id}}/PlaybackInfo?userId={{admin_id}}", token=viewer, body=raw_body(""), shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),

        p1_step("p17-playing-start", "Sessions Playing starts direct play", "POST", "/Sessions/Playing", token=viewer, body=json_body({
            "ItemId": "{{movie_id}}", "MediaSourceId": "{{movie_id}}", "SessionId": "{{p17_viewer_session_id}}",
            "PositionTicks": 0, "CanSeek": True, "PlayMethod": "DirectPlay", "NowPlayingQueue": [],
        }), shapeDepth=1),
        p1_step("p17-playing-malformed", "Sessions Playing rejects malformed JSON", "POST", "/Sessions/Playing/Progress", token=viewer, body=raw_body('{"PositionTicks":'), shapeDepth=2),
        p1_step("p17-playing-empty-object", "Sessions Playing empty object clears playback", "POST", "/Sessions/Playing/Progress", token=viewer, body=json_body({}), shapeDepth=1),
        p1_step("p17-playing-session-idle", "Sessions reflects the empty-object idle projection", "GET", "/Sessions", token=viewer, shapeDepth=2),
        p1_step("p17-playing-bad-queue", "Sessions Playing rejects bare-string queue entries", "POST", "/Sessions/Playing", token=viewer, body=json_body({"ItemId": "{{movie_id}}", "NowPlayingQueue": ["{{movie_id}}"]}), shapeDepth=2),

        p1_step("p17-item-update-empty", "Item update rejects an empty body", "POST", "/Items/{{movie_id}}", body=raw_body(""), shapeDepth=2),
        p1_step("p17-item-update-malformed", "Item update rejects malformed JSON", "POST", "/Items/{{movie_id}}", body=raw_body('{"Name":'), shapeDepth=2),
        p1_step("p17-item-update-empty-object", "Item update safely rejects an empty object", "POST", "/Items/{{movie_id}}", body=json_body({}), shapeDepth=1, valueChecks={"path": "$", "equals": "Error processing request."}),
    ])

    steps.extend([
        p1_step("p17-presence-movie-absent", "Movie presence filters are absent by default", "GET", "/Items?Recursive=true&IncludeItemTypes=Movie", shapeDepth=1, valueChecks={"path": "TotalRecordCount", "equals": 1}),
        p1_step("p17-presence-series-absent", "Series presence filters are absent by default", "GET", "/Items?Recursive=true&IncludeItemTypes=Series", shapeDepth=1, valueChecks={"path": "TotalRecordCount", "equals": 2}),
    ])
    # HasOfficialRating is direct-only presence (probe Q2b): the rated fixture
    # series matches true, the unrated one matches false.
    presence_cases = (
        ("HasOverview", "Movie", 1, 0), ("HasOverview", "Series", 2, 0),
        ("HasOfficialRating", "Movie", 1, 0), ("HasOfficialRating", "Series", 1, 1),
        ("HasImdbId", "Movie", 1, 0), ("HasImdbId", "Series", 2, 0),
        ("HasTmdbId", "Movie", 1, 0), ("HasTmdbId", "Series", 2, 0),
        ("HasTvdbId", "Movie", 0, 1), ("HasTvdbId", "Series", 2, 0),
    )
    for param, kind, true_total, false_total in presence_cases:
        for raw_value, expected_total in (("true", true_total), ("false", false_total)):
            checks = [{"path": "TotalRecordCount", "equals": expected_total}]
            if expected_total == 0:
                checks.append({"path": "Items", "equals": []})
            steps.append(p1_step(
                f"p17-presence-{param.lower()}-{kind.lower()}-{raw_value}",
                f"{kind} {param}={raw_value} applies the official presence polarity",
                "GET", f"/Items?Recursive=true&IncludeItemTypes={kind}&{param}={raw_value}",
                shapeDepth=1, valueChecks=checks,
            ))
    for param, _kind, _true_total, _false_total in presence_cases[::2]:
        field = param[0].lower() + param[1:]
        steps.append(p1_step(
            f"p17-presence-{param.lower()}-invalid",
            f"{param} rejects a non-boolean value",
            "GET", f"/Items?Recursive=true&IncludeItemTypes=Movie&{param}=garbage",
            shapeDepth=2, valueChecks=[
                {"path": "status", "equals": 400},
                {"path": f"errors.{field}.0", "equals": "The value 'garbage' is not valid."},
            ],
        ))

    # Official 10.10.7 rating probe (digest-pinned Q1-Q4) on the rated fixture
    # series (tvshow.nfo <mpaa>TV-14</mpaa>, unrated season/episodes):
    # standalone hasParentalRating is INHERITED presence — the rated series and
    # its unrated children match true, the unrated series and its children
    # match false; hasOfficialRating is DIRECT-only — no child ever matches
    # true; a post-filter activator param (hasSubtitles here) switches
    # hasParentalRating to DIRECT presence, excluding the unrated children;
    # isPlayed is NOT an activator for Episode queries, so inherited semantics
    # survive it. Multi-item name pins sort by IndexNumber because official's
    # unsorted order is query-plan dependent (probe q2b returned reversed
    # groups); single-item results pin names without a sort.
    parental_cases = (
        ("series-true", "Series", "hasParentalRating=true", 1,
         [{"path": "Items.0.Name", "equals": "Probe Show 1"}]),
        ("series-false", "Series", "hasParentalRating=false", 1,
         [{"path": "Items.0.Name", "equals": "Probe Show 2"}]),
        ("season-true", "Season", "hasParentalRating=true", 1,
         [{"path": "Items.0.SeriesName", "equals": "Probe Show 1"}]),
        ("season-false", "Season", "hasParentalRating=false", 1,
         [{"path": "Items.0.SeriesName", "equals": "Probe Show 2"}]),
        ("episode-true", "Episode", "hasParentalRating=true&SortBy=IndexNumber&SortOrder=Ascending", 3,
         [{"path": "Items.0.Name", "equals": "P1E1"}, {"path": "Items.1.Name", "equals": "P1E2"},
          {"path": "Items.2.Name", "equals": "P1E3"}]),
        ("episode-false", "Episode", "hasParentalRating=false&SortBy=IndexNumber&SortOrder=Ascending", 3,
         [{"path": "Items.0.Name", "equals": "P2E1"}, {"path": "Items.1.Name", "equals": "P2E2"},
          {"path": "Items.2.Name", "equals": "P2E3"}]),
        ("officialrating-episode-true", "Episode", "hasOfficialRating=true", 0, None),
        ("officialrating-episode-false", "Episode", "hasOfficialRating=false", 6, None),
        ("composition-episode-true", "Episode", "hasParentalRating=true&hasSubtitles=false", 0, None),
        ("composition-episode-false", "Episode", "hasParentalRating=false&hasSubtitles=false", 6, None),
        ("isplayed-nuance-episode-true", "Episode",
         "hasParentalRating=true&isPlayed=false&SortBy=IndexNumber&SortOrder=Ascending", 3,
         [{"path": "Items.0.Name", "equals": "P1E1"}, {"path": "Items.1.Name", "equals": "P1E2"},
          {"path": "Items.2.Name", "equals": "P1E3"}]),
    )
    for suffix, kind, query, expected_total, name_checks in parental_cases:
        checks = [{"path": "TotalRecordCount", "equals": expected_total}]
        if expected_total == 0:
            checks.append({"path": "Items", "equals": []})
        if name_checks:
            checks.extend(name_checks)
        steps.append(p1_step(
            f"p17-parental-{suffix}",
            f"{kind} {query} applies the official rating-presence semantics",
            "GET", f"/Items?Recursive=true&IncludeItemTypes={kind}&{query}",
            shapeDepth=1, valueChecks=checks,
        ))
    steps.append(p1_step(
        "p17-parental-invalid",
        "hasParentalRating rejects a non-boolean value",
        "GET", "/Items?hasParentalRating=garbage",
        shapeDepth=2, valueChecks=[
            {"path": "status", "equals": 400},
            {"path": "errors.hasParentalRating.0", "equals": "The value 'garbage' is not valid."},
        ],
    ))

    steps.extend([
        p1_step("p17-deny-all-policy", "Explicit empty EnabledFolders with EnableAllFolders=false denies every library", "POST", "/Users/{{p17_viewer_id}}/Policy", body=json_body({
            "EnabledFolders": [], "EnableAllFolders": False,
            "AuthenticationProviderId": DEFAULT_AUTH_PROVIDER, "PasswordResetProviderId": DEFAULT_RESET_PROVIDER,
        }), shapeDepth=1),
        p1_step("p17-deny-all-items", "Deny-all movie Items returns an empty QueryResult", "GET", "/Items?Recursive=true&includeItemTypes=Movie", token=viewer, shapeDepth=1, valueChecks=[
            {"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []},
        ]),
        p1_step("p17-deny-all-latest", "Deny-all Latest returns a bare empty array", "GET", "/Items/Latest?includeItemTypes=Movie", token=viewer, shapeDepth=1, valueChecks={"path": "$", "equals": []}),
        p1_step("p17-deny-all-resume", "Deny-all Resume returns an empty QueryResult", "GET", "/UserItems/Resume", token=viewer, shapeDepth=1, valueChecks=[
            {"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []},
        ]),
        p1_step("p17-deny-all-nextup", "Deny-all NextUp returns an empty QueryResult", "GET", "/Shows/NextUp", token=viewer, shapeDepth=1, valueChecks=[
            {"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []},
        ]),
        p1_step("p17-deny-all-upcoming", "Deny-all Upcoming returns an empty QueryResult", "GET", "/Shows/Upcoming", token=viewer, shapeDepth=1, valueChecks=[
            {"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []},
        ]),
        p1_step("p17-deny-all-filters2", "Deny-all Filters2 returns no facets for the target user", "GET", "/Items/Filters2?userId={{p17_viewer_id}}&includeItemTypes=Movie&recursive=true", shapeDepth=1, valueChecks=[
            {"path": "Genres", "equals": []}, {"path": "Tags", "equals": []},
        ]),
        p1_step("p17-deny-all-genres", "Deny-all Genres returns no facets for the target user", "GET", "/Genres?userId={{p17_viewer_id}}", shapeDepth=1, valueChecks=[
            {"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []},
        ]),
        p1_step("p17-deny-all-persons", "Deny-all Persons returns no facets for the target user", "GET", "/Persons?userId={{p17_viewer_id}}", shapeDepth=1, valueChecks=[
            {"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []},
        ]),
        p1_step("p17-deny-all-studios", "Deny-all Studios returns no facets for the target user", "GET", "/Studios?userId={{p17_viewer_id}}", shapeDepth=1, valueChecks=[
            {"path": "TotalRecordCount", "equals": 0}, {"path": "Items", "equals": []},
        ]),
        p1_step("p17-deny-all-search-hints", "Deny-all Search Hints returns no matches for the target user", "GET", "/Search/Hints?searchTerm=Fixture&userId={{p17_viewer_id}}", shapeDepth=1, valueChecks=[
            {"path": "TotalRecordCount", "equals": 0}, {"path": "SearchHints", "equals": []},
        ]),
        p1_step("p17-deny-all-recommendations", "Deny-all Movies Recommendations returns a bare empty array", "GET", "/Movies/Recommendations", token=viewer, shapeDepth=1, valueChecks={"path": "$", "equals": []}),
    ])

    boolean_cases = (
        ("isHd", "Movie", 0, 1), ("isHd", "Series", 0, 0), ("isHd", "Episode", 0, 6),
        ("is4K", "Movie", 0, 1), ("is4K", "Series", 0, 0), ("is4K", "Episode", 0, 6),
        ("hasSubtitles", "Movie", 0, 1), ("hasSubtitles", "Series", 0, 0),
        ("hasSubtitles", "Season", 0, 0), ("hasSubtitles", "Episode", 0, 6),
        ("isFavorite", "Movie", 0, 1), ("isFavorite", "Series", 0, 2),
        ("isPlayed", "Movie", 1, 0), ("isPlayed", "Series", 0, 2),
    )
    for field, kind, true_total, false_total in boolean_cases:
        for raw_value, expected_total in (("true", true_total), ("false", false_total)):
            checks = [{"path": "TotalRecordCount", "equals": expected_total}]
            if expected_total == 0:
                checks.append({"path": "Items", "equals": []})
            steps.append(p1_step(
                f"p17-boolean-{field.lower()}-{kind.lower()}-{raw_value}",
                f"{kind} {field}={raw_value} applies the official boolean polarity",
                "GET", f"/Items?Recursive=true&IncludeItemTypes={kind}&{field}={raw_value}",
                shapeDepth=1, valueChecks=checks,
            ))
    for field in ("isHd", "is4K", "hasSubtitles", "isFavorite", "isPlayed"):
        steps.append(p1_step(
            f"p17-boolean-{field.lower()}-invalid",
            f"{field} rejects a non-boolean value",
            "GET", f"/Items?Recursive=true&IncludeItemTypes=Movie&{field}=garbage",
            shapeDepth=2, valueChecks=[
                {"path": "status", "equals": 400},
                {"path": f"errors.{field}.0", "equals": "The value 'garbage' is not valid."},
            ],
        ))

    steps.extend([
        p1_step("p17-boolean-favorite-movie", "Set the admin movie favorite for polarity coverage", "POST", "/UserItems/{{movie_id}}/UserData", body=json_body({"IsFavorite": True}), shapeDepth=1, valueChecks={"path": "IsFavorite", "equals": True}),
        p1_step("p17-boolean-favorite-series", "Set the admin series favorite for polarity coverage", "POST", "/UserItems/{{p17_p1_series_id}}/UserData", body=json_body({"IsFavorite": True}), shapeDepth=1, valueChecks={"path": "IsFavorite", "equals": True}),
    ])
    favorite_results = (
        ("base-true", "/Items?Recursive=true&IncludeItemTypes=Movie,Series&isFavorite=true", 2, None),
        ("base-false", "/Items?Recursive=true&IncludeItemTypes=Movie,Series&isFavorite=false", 1, "Probe Show 2"),
        ("movie-true", "/Items?Recursive=true&IncludeItemTypes=Movie&isFavorite=true", 1, "Fixture"),
        ("movie-false", "/Items?Recursive=true&IncludeItemTypes=Movie&isFavorite=false", 0, None),
        ("series-true", "/Items?Recursive=true&IncludeItemTypes=Series&isFavorite=true", 1, "Probe Show 1"),
        ("series-false", "/Items?Recursive=true&IncludeItemTypes=Series&isFavorite=false", 1, "Probe Show 2"),
    )
    for label, path, expected_total, expected_name in favorite_results:
        checks = [{"path": "TotalRecordCount", "equals": expected_total}]
        if expected_total == 0:
            checks.append({"path": "Items", "equals": []})
        if expected_name is not None:
            checks.append({"path": "Items.0.Name", "equals": expected_name})
        steps.append(p1_step(
            f"p17-boolean-favorite-after-{label}",
            "Favorite-present filtering includes missing user data only in the false polarity",
            "GET", path, shapeDepth=1, valueChecks=checks,
        ))

    steps.extend([
        p1_step("p17-boolean-played-p1e1", "Mark admin P1E1 played for series aggregate coverage", "POST", "/UserItems/{{p17_p1e1_id}}/UserData", body=json_body({"Played": True}), shapeDepth=1, valueChecks={"path": "Played", "equals": True}),
        p1_step("p17-boolean-played-p1e2", "Mark admin P1E2 played for series aggregate coverage", "POST", "/UserItems/{{p17_p1e2_id}}/UserData", body=json_body({"Played": True}), shapeDepth=1, valueChecks={"path": "Played", "equals": True}),
        p1_step("p17-boolean-played-p1e3", "Mark admin P1E3 played for series aggregate coverage", "POST", "/UserItems/{{p17_p1e3_id}}/UserData", body=json_body({"Played": True}), shapeDepth=1, valueChecks={"path": "Played", "equals": True}),
    ])
    played_results = (
        ("series-true", "/Items?Recursive=true&IncludeItemTypes=Series&isPlayed=true", 1, "Probe Show 1"),
        ("series-false", "/Items?Recursive=true&IncludeItemTypes=Series&isPlayed=false", 1, "Probe Show 2"),
        ("mixed-true", "/Items?Recursive=true&IncludeItemTypes=Movie,Series&isPlayed=true", 1, "Fixture"),
        ("mixed-false", "/Items?Recursive=true&IncludeItemTypes=Movie,Series&isPlayed=false", 2, None),
    )
    for label, path, expected_total, expected_name in played_results:
        checks = [{"path": "TotalRecordCount", "equals": expected_total}]
        if expected_name is not None:
            checks.append({"path": "Items.0.Name", "equals": expected_name})
        steps.append(p1_step(
            f"p17-boolean-played-after-{label}",
            "Played filtering distinguishes Series-only aggregate and mixed-kind own-row semantics",
            "GET", path, shapeDepth=1, valueChecks=checks,
        ))
    return {
        "id": "p17_client_flow",
        "description": "P1-7 official client paging, target ACL, deny-all library scope, DTO omission, presence and boolean filters, UserData, PlaybackInfo, Sessions and item-body behavior.",
        "steps": steps,
    }


def p2_json_body(value: Any) -> dict[str, Any]:
    return {"type": "json", "value": value}


def p2_raw_body(value: str, content_type: str = "application/json") -> dict[str, Any]:
    return {"type": "raw", "value": value, "contentType": content_type}


def p2_auth_steps(prefix: str) -> list[dict[str, Any]]:
    """Start a P2 scenario with admin and an isolated non-admin identity."""
    name = f"{prefix}viewer"
    password = f"{prefix}-viewer-password"
    steps = p1_media_auth_steps()
    steps.extend([
        p1_step(
            f"{prefix}-create-viewer",
            f"Create the {prefix} non-admin user",
            "POST",
            "/Users/New",
            body=p2_json_body({"Name": name, "Password": password}),
            capture={f"{prefix}_viewer_id": "Id"},
            shapeDepth=1,
        ),
        p1_step(
            f"{prefix}-auth-viewer",
            f"Authenticate the {prefix} non-admin user",
            "POST",
            "/Users/AuthenticateByName",
            token=None,
            headers={"Authorization": CLIENT_AUTH},
            body=p2_json_body({"Username": name, "Pw": password}),
            capture={f"{prefix}_viewer_token": "AccessToken"},
            shapeDepth=1,
        ),
    ])
    return steps


def p21_scenario() -> dict[str, Any]:
    """P2-1 virtual-folder, options, rename, and media-path lifecycle."""
    steps = p2_auth_steps("p21")
    steps.extend([
        p1_step("p21-virtual-folders-initial", "GET /Library/VirtualFolders before the disposable library", "GET", "/Library/VirtualFolders", shapeDepth=0),
        p1_step(
            "p21-physical-paths",
            "Capture a server-local absolute path for subsequent path mutations",
            "GET",
            "/Library/PhysicalPaths",
            capture={"p21_movies_path": "0"},
            shapeDepth=0,
        ),
        p1_step(
            "p21-add-library",
            "POST /Library/VirtualFolders creates a disposable library",
            "POST",
            "/Library/VirtualFolders?name=P2Harness&collectionType=movies&paths={{p21_extra_one}}&refreshLibrary=true",
            body=p2_json_body({"LibraryOptions": {"PathInfos": [{"Path": "{{p21_extra_one}}"}]}}),
            shapeDepth=1,
        ),
        p1_step(
            "p21-capture-library",
            "Capture the disposable virtual folder ItemId by name",
            "GET",
            "/Library/VirtualFolders",
            captureItems={"p21_library_id": "P2Harness"},
            shapeDepth=0,
        ),
        p1_step(
            "p21-update-options",
            "POST /Library/VirtualFolders/LibraryOptions updates the disposable library",
            "POST",
            "/Library/VirtualFolders/LibraryOptions",
            body=p2_json_body({"Id": "{{p21_library_id}}", "LibraryOptions": {"PathInfos": [{"Path": "{{p21_extra_one}}"}]}}),
            shapeDepth=1,
        ),
        p1_step(
            "p21-rename",
            "POST /Library/VirtualFolders/Name renames the disposable library",
            "POST",
            "/Library/VirtualFolders/Name?name=P2Harness&newName=P2HarnessRenamed&refreshLibrary=false",
            shapeDepth=1,
        ),
        p1_step(
            "p21-add-path",
            "POST /Library/VirtualFolders/Paths adds a second existing path",
            "POST",
            "/Library/VirtualFolders/Paths?refreshLibrary=false",
            body=p2_json_body({"Name": "P2HarnessRenamed", "PathInfo": {"Path": "{{p21_extra_two}}"}}),
            shapeDepth=1,
        ),
        p1_step(
            "p21-update-path",
            "POST /Library/VirtualFolders/Paths/Update updates the media path",
            "POST",
            "/Library/VirtualFolders/Paths/Update",
            body=p2_json_body({"Name": "P2HarnessRenamed", "PathInfo": {"Path": "{{p21_extra_two}}"}}),
            shapeDepth=1,
        ),
        p1_step(
            "p21-remove-first-path",
            "DELETE /Library/VirtualFolders/Paths removes the first path",
            "DELETE",
            "/Library/VirtualFolders/Paths?name=P2HarnessRenamed&path={{p21_extra_one}}&refreshLibrary=false",
            shapeDepth=1,
        ),
        p1_step(
            "p21-remove-second-path",
            "DELETE /Library/VirtualFolders/Paths removes the second path",
            "DELETE",
            "/Library/VirtualFolders/Paths?name=P2HarnessRenamed&path={{p21_extra_two}}&refreshLibrary=false",
            shapeDepth=1,
        ),
        p1_step(
            "p21-delete-library",
            "DELETE /Library/VirtualFolders removes the disposable library",
            "DELETE",
            "/Library/VirtualFolders?name=P2HarnessRenamed&refreshLibrary=false",
            shapeDepth=1,
        ),
        p1_step("p21-virtual-folders-restored", "GET /Library/VirtualFolders after cleanup", "GET", "/Library/VirtualFolders", shapeDepth=0),
        p1_step(
            "p21-options-malformed",
            "Negative: malformed LibraryOptions JSON returns a validation response",
            "POST",
            "/Library/VirtualFolders/LibraryOptions",
            body=p2_raw_body('{"Id":'),
            shapeDepth=2,
        ),
    ])
    return {
        "id": "p21_library_structure",
        "description": "P2-1 official virtual-folder add/options/rename/path update/path remove/delete lifecycle and malformed-body handling.",
        "steps": steps,
    }


def p22_scenario() -> dict[str, Any]:
    """P2-2 library options, physical paths, reviews, years, and trailers."""
    steps = p2_auth_steps("p22")
    viewer = "{{p22_viewer_token}}"
    steps.extend([
        p1_step("p22-available-options", "GET /Libraries/AvailableOptions for movies", "GET", "/Libraries/AvailableOptions?libraryContentType=movies&isNewLibrary=true", shapeDepth=1),
        p1_step("p22-available-options-viewer-denied", "Negative: non-admin AvailableOptions is forbidden", "GET", "/Libraries/AvailableOptions", token=viewer, shapeDepth=1),
        p1_step("p22-physical-paths", "GET /Library/PhysicalPaths", "GET", "/Library/PhysicalPaths", shapeDepth=0),
        p1_step("p22-physical-paths-viewer-denied", "Negative: non-admin PhysicalPaths is forbidden", "GET", "/Library/PhysicalPaths", token=viewer, shapeDepth=1),
        p1_step("p22-critic-reviews", "GET /Items/{id}/CriticReviews for the fixture movie", "GET", "/Items/{{movie_id}}/CriticReviews", shapeDepth=1),
        p1_step("p22-critic-reviews-missing", "Negative: reviews for an unknown item", "GET", "/Items/ffffffffffffffffffffffffffffffff/CriticReviews", shapeDepth=2),
        p1_step("p22-years", "GET /Years with a bounded page", "GET", "/Years?limit=1", shapeDepth=0),
        p1_step("p22-year", "GET /Years/2024 for the fixture year", "GET", "/Years/2024", shapeDepth=1),
        p1_step("p22-year-missing", "Negative: unknown year", "GET", "/Years/1999", shapeDepth=2),
        p1_step("p22-year-invalid", "Negative: malformed year", "GET", "/Years/not-a-year", shapeDepth=2),
        p1_step("p22-trailers", "GET /Trailers with trailer-only filtering", "GET", "/Trailers?includeItemTypes=Trailer&recursive=true", shapeDepth=1),
        p1_step("p22-similar-trailers", "GET /Trailers/{id}/Similar for the fixture movie", "GET", "/Trailers/{{movie_id}}/Similar", shapeDepth=1),
        p1_step("p22-similar-missing", "Negative: similar trailers for an unknown item", "GET", "/Trailers/ffffffffffffffffffffffffffffffff/Similar", shapeDepth=2),
        p1_step("p22-trailers-invalid", "Negative: malformed trailer limit", "GET", "/Trailers?limit=nope", shapeDepth=2),
    ])
    return {
        "id": "p22_library_options_items",
        "description": "P2-2 official library options, physical paths, critic reviews, years, trailers, similar trailers, ACL and validation negatives.",
        "steps": steps,
    }


def p23_scenario() -> dict[str, Any]:
    """P2-3 metadata editor, content type, and remote image providers."""
    steps = p2_auth_steps("p23")
    viewer = "{{p23_viewer_token}}"
    steps.extend([
        p1_step("p23-metadata-editor", "GET /Items/{id}/MetadataEditor for the fixture movie", "GET", "/Items/{{movie_id}}/MetadataEditor", shapeDepth=1),
        p1_step("p23-metadata-editor-viewer-denied", "Negative: non-admin MetadataEditor is forbidden", "GET", "/Items/{{movie_id}}/MetadataEditor", token=viewer, shapeDepth=1),
        p1_step("p23-metadata-editor-missing", "Negative: MetadataEditor for an unknown item", "GET", "/Items/ffffffffffffffffffffffffffffffff/MetadataEditor", shapeDepth=2),
        p1_step("p23-content-type-write", "POST /Items/{id}/ContentType preserves the fixture content type", "POST", "/Items/{{movie_id}}/ContentType?contentType=movies", shapeDepth=1),
        p1_step("p23-content-type-missing", "Negative: ContentType without a value", "POST", "/Items/{{movie_id}}/ContentType", shapeDepth=1),
        p1_step("p23-remote-providers", "GET /Items/{id}/RemoteImages/Providers", "GET", "/Items/{{movie_id}}/RemoteImages/Providers", shapeDepth=0),
        p1_step("p23-remote-providers-viewer-denied", "Negative: non-admin remote image providers are forbidden", "GET", "/Items/{{movie_id}}/RemoteImages/Providers", token=viewer, shapeDepth=1),
        p1_step("p23-remote-providers-missing", "Negative: remote image providers for an unknown item", "GET", "/Items/ffffffffffffffffffffffffffffffff/RemoteImages/Providers", shapeDepth=2),
    ])
    return {
        "id": "p23_metadata_remote",
        "description": "P2-3 official metadata editor, content-type write, remote image providers, ACL and missing-item negatives.",
        "steps": steps,
    }


def p24_scenario() -> dict[str, Any]:
    """P2-4 theme media, theme videos, CSS, and splashscreen lifecycle."""
    steps = p2_auth_steps("p24")
    viewer = "{{p24_viewer_token}}"
    steps.extend([
        p1_step("p24-theme-media", "GET /Items/{id}/ThemeMedia with deterministic sorting", "GET", "/Items/{{movie_id}}/ThemeMedia?inheritFromParent=false&sortBy=Name&sortOrder=Ascending", shapeDepth=1),
        p1_step("p24-theme-videos", "GET /Items/{id}/ThemeVideos with deterministic sorting", "GET", "/Items/{{movie_id}}/ThemeVideos?inheritFromParent=false&sortBy=Name&sortOrder=Ascending", shapeDepth=1),
        p1_step("p24-theme-videos-missing", "Negative: ThemeVideos for an unknown item", "GET", "/Items/ffffffffffffffffffffffffffffffff/ThemeVideos", shapeDepth=2),
        p1_step("p24-branding-css", "GET /Branding/Css anonymously", "GET", "/Branding/Css", token=None, shapeDepth=1),
        p1_step("p24-branding-css-alias", "GET /Branding/Css.css anonymously", "GET", "/Branding/Css.css", token=None, shapeDepth=1),
        p1_step("p24-splash-initial", "GET /Branding/Splashscreen before a custom image exists", "GET", "/Branding/Splashscreen", token=None, shapeDepth=1),
        p1_step(
            "p24-splash-invalid",
            "Negative: splashscreen upload rejects a non-image content type",
            "POST",
            "/Branding/Splashscreen",
            body=p2_raw_body("not an image", "text/plain"),
            shapeDepth=1,
        ),
        p1_step(
            "p24-splash-viewer-denied",
            "Negative: non-admin splashscreen upload is forbidden",
            "POST",
            "/Branding/Splashscreen",
            token=viewer,
            body=p1_image_body((0, 0, 255)),
            shapeDepth=1,
        ),
        p1_step(
            "p24-splash-upload",
            "POST /Branding/Splashscreen with the official base64 PNG payload",
            "POST",
            "/Branding/Splashscreen",
            body=p1_image_body((255, 0, 0)),
            shapeDepth=1,
        ),
        p1_step("p24-splash-get", "GET /Branding/Splashscreen after upload as admin", "GET", "/Branding/Splashscreen", shapeDepth=0),
        p1_step("p24-splash-delete", "DELETE /Branding/Splashscreen removes the custom image", "DELETE", "/Branding/Splashscreen", shapeDepth=1),
        p1_step("p24-splash-deleted", "GET /Branding/Splashscreen after deletion", "GET", "/Branding/Splashscreen", token=None, shapeDepth=1),
    ])
    return {
        "id": "p24_themes_branding",
        "description": "P2-4 official theme media/videos, branding CSS, splashscreen upload/read/delete, and negative flows.",
        "steps": steps,
    }


def p25_scenario() -> dict[str, Any]:
    """P2-5 server logs, activity entries, and bitrate test bytes."""
    steps = p2_auth_steps("p25")
    viewer = "{{p25_viewer_token}}"
    steps.extend([
        p1_step("p25-logs", "GET /System/Logs as admin", "GET", "/System/Logs", shapeDepth=0),
        p1_step("p25-logs-viewer-denied", "Negative: non-admin System Logs is forbidden", "GET", "/System/Logs", token=viewer, shapeDepth=1),
        p1_step("p25-log-file-missing", "Negative: missing log file", "GET", "/System/Logs/Log?name=missing.log", shapeDepth=1),
        p1_step("p25-activity", "GET /System/ActivityLog/Entries with a bounded page", "GET", "/System/ActivityLog/Entries?limit=1", shapeDepth=0),
        p1_step("p25-activity-viewer-denied", "Negative: non-admin activity entries are forbidden", "GET", "/System/ActivityLog/Entries", token=viewer, shapeDepth=1),
        p1_step("p25-activity-invalid", "Negative: malformed activity limit", "GET", "/System/ActivityLog/Entries?limit=nope", shapeDepth=2),
        p1_step("p25-bitrate", "GET /Playback/BitrateTest with an exact small size", "GET", "/Playback/BitrateTest?size=32", token=viewer, shapeDepth=0),
        p1_step("p25-bitrate-invalid", "Negative: zero bitrate size", "GET", "/Playback/BitrateTest?size=0", token=viewer, shapeDepth=1),
        p1_step("p25-bitrate-anonymous", "Negative: anonymous bitrate test is unauthorized", "GET", "/Playback/BitrateTest?size=1", token=None, shapeDepth=1),
    ])
    return {
        "id": "p25_diagnostics",
        "description": "P2-5 official server logs, log-file negative, activity entries, bitrate bytes, ACL and validation negatives.",
        "steps": steps,
    }


def p3_scenario() -> dict[str, Any]:
    """P3-1..P3-4 session remote control, fallback fonts, TMDB config, and attachments."""
    steps = p2_auth_steps("p3")
    viewer = "{{p3_viewer_token}}"
    steps.extend([
        p1_step("p3-sessions-list", "Capture admin session id from /Sessions", "GET", "/Sessions", capture={"p3_session_id": "0.Id"}, shapeDepth=0),
        p1_step("p3-viewer-id", "Capture viewer user id", "GET", "/Users/Me", token=viewer, capture={"p3_viewer_id": "Id"}, shapeDepth=0),
        p1_step("p3-movie-id", "Capture fixture movie id", "GET", "/Items?IncludeItemTypes=Movie&Recursive=true", capture={"p3_movie_id": "Items.0.Id"}, shapeDepth=0),
        p1_step(
            "p3-general-command-full",
            "POST /Sessions/{sessionId}/Command sends a general command",
            "POST",
            "/Sessions/{{p3_session_id}}/Command",
            body=p2_json_body({"Name": "GoHome", "Arguments": {}}),
            shapeDepth=1,
        ),
        p1_step(
            "p3-general-command-short",
            "POST /Sessions/{sessionId}/Command/{command} sends a short command",
            "POST",
            "/Sessions/{{p3_session_id}}/Command/GoHome",
            shapeDepth=1,
        ),
        p1_step(
            "p3-message",
            "POST /Sessions/{sessionId}/Message sends a message",
            "POST",
            "/Sessions/{{p3_session_id}}/Message",
            body=p2_json_body({"Header": "Test", "Text": "Hello", "TimeoutMs": 5000}),
            shapeDepth=1,
        ),
        p1_step(
            "p3-playstate-pause",
            "POST /Sessions/{sessionId}/Playing/Pause sends playstate command",
            "POST",
            "/Sessions/{{p3_session_id}}/Playing/Pause",
            shapeDepth=1,
        ),
        p1_step(
            "p3-add-user",
            "POST /Sessions/{sessionId}/User/{userId} adds additional user",
            "POST",
            "/Sessions/{{p3_session_id}}/User/{{p3_viewer_id}}",
            shapeDepth=1,
        ),
        p1_step(
            "p3-remove-user",
            "DELETE /Sessions/{sessionId}/User/{userId} removes additional user",
            "DELETE",
            "/Sessions/{{p3_session_id}}/User/{{p3_viewer_id}}",
            shapeDepth=1,
        ),
        p1_step(
            "p3-viewing",
            "POST /Sessions/{sessionId}/Viewing displays content",
            "POST",
            "/Sessions/{{p3_session_id}}/Viewing?itemType=Movie&itemId={{p3_movie_id}}&itemName=Fixture",
            shapeDepth=1,
        ),
        p1_step("p3-fonts-list", "GET /FallbackFont/Fonts returns font list", "GET", "/FallbackFont/Fonts", shapeDepth=0),
        p1_step("p3-font-missing", "Negative: missing fallback font returns 404", "GET", "/FallbackFont/Fonts/missing.ttf", shapeDepth=1),
        p1_step("p3-tmdb-config", "GET /Tmdb/ClientConfiguration returns TMDB image config", "GET", "/Tmdb/ClientConfiguration", shapeDepth=1),
        p1_step(
            "p3-attachment-missing",
            "Negative: absent video attachment returns 404",
            "GET",
            "/Videos/{{p3_movie_id}}/{{p3_movie_id}}/Attachments/0",
            shapeDepth=1,
        ),
    ])
    return {
        "id": "p3_remote_longtail",
        "description": "P3-1..P3-4 official session remote control, fallback fonts, TMDB config, and attachment flows.",
        "steps": steps,
    }


def p4_syncplay_scenario() -> dict[str, Any]:
    """P4-1 SyncPlay group lifecycle, playback sync, and queue operations."""
    steps = p2_auth_steps("p4")
    viewer = "{{p4_viewer_token}}"
    steps.extend([
        p1_step("p4-movie-id", "Capture fixture movie id", "GET", "/Items?IncludeItemTypes=Movie&Recursive=true", capture={"p4_movie_id": "Items.0.Id"}, shapeDepth=0),
        p1_step("p4-list-empty", "GET /SyncPlay/List before creating groups", "GET", "/SyncPlay/List", shapeDepth=0),
        p1_step(
            "p4-new-group",
            "POST /SyncPlay/New creates a SyncPlay group",
            "POST",
            "/SyncPlay/New",
            body=p2_json_body({"GroupName": "P4WatchParty"}),
            shapeDepth=1,
        ),
        p1_step(
            "p4-list-active",
            "GET /SyncPlay/List shows active group",
            "GET",
            "/SyncPlay/List",
            capture={"p4_group_id": "0.GroupId"},
            shapeDepth=0,
        ),
        p1_step(
            "p4-join-viewer",
            "POST /SyncPlay/Join joins viewer to group",
            "POST",
            "/SyncPlay/Join",
            token=viewer,
            body=p2_json_body({"GroupId": "{{p4_group_id}}"}),
            shapeDepth=1,
        ),
        p1_step(
            "p4-set-new-queue",
            "POST /SyncPlay/SetNewQueue sets group play queue",
            "POST",
            "/SyncPlay/SetNewQueue",
            body=p2_json_body({"PlayingQueue": ["{{p4_movie_id}}"], "PlayingItemPosition": 0, "StartPositionTicks": 0}),
            shapeDepth=1,
        ),
        p1_step(
            "p4-ping",
            "POST /SyncPlay/Ping updates client ping",
            "POST",
            "/SyncPlay/Ping",
            body=p2_json_body({"Ping": 25}),
            shapeDepth=1,
        ),
        p1_step("p4-pause", "POST /SyncPlay/Pause pauses group", "POST", "/SyncPlay/Pause", shapeDepth=1),
        p1_step("p4-unpause", "POST /SyncPlay/Unpause unpauses group", "POST", "/SyncPlay/Unpause", shapeDepth=1),
        p1_step(
            "p4-seek",
            "POST /SyncPlay/Seek seeks group",
            "POST",
            "/SyncPlay/Seek",
            body=p2_json_body({"PositionTicks": 10000000}),
            shapeDepth=1,
        ),
        p1_step(
            "p4-set-repeat",
            "POST /SyncPlay/SetRepeatMode sets repeat mode",
            "POST",
            "/SyncPlay/SetRepeatMode",
            body=p2_json_body({"Mode": "RepeatAll"}),
            shapeDepth=1,
        ),
        p1_step(
            "p4-set-shuffle",
            "POST /SyncPlay/SetShuffleMode sets shuffle mode",
            "POST",
            "/SyncPlay/SetShuffleMode",
            body=p2_json_body({"Mode": "Shuffle"}),
            shapeDepth=1,
        ),
        p1_step(
            "p4-set-ignore-wait",
            "POST /SyncPlay/SetIgnoreWait sets ignore wait",
            "POST",
            "/SyncPlay/SetIgnoreWait",
            body=p2_json_body({"IgnoreWait": True}),
            shapeDepth=1,
        ),
        p1_step("p4-stop", "POST /SyncPlay/Stop stops group playback", "POST", "/SyncPlay/Stop", shapeDepth=1),
        p1_step("p4-leave-viewer", "POST /SyncPlay/Leave viewer leaves group", "POST", "/SyncPlay/Leave", token=viewer, shapeDepth=1),
        p1_step("p4-leave-admin", "POST /SyncPlay/Leave admin leaves group", "POST", "/SyncPlay/Leave", shapeDepth=1),
        p1_step("p4-list-after-leave", "GET /SyncPlay/List after all leave", "GET", "/SyncPlay/List", shapeDepth=0),
    ])
    return {
        "id": "p4_syncplay",
        "description": "P4-1 official SyncPlay group lifecycle, queue, playback sync, and cleanup.",
        "steps": steps,
    }


def tier1_scenarios() -> list[dict[str, Any]]:
    """Authoritative golden scenarios for public, admin, media, and client flows."""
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
        {
            "id": "user_policy_flow",
            "description": "P1-1 user creation, configuration, policy, password and forgot-password flows with admin/viewer/self ACL checks.",
            "steps": [
                {
                    "id": "p11-auth-admin",
                    "description": "Admin login for user policy workflow",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": ADMIN_USER, "Pw": ADMIN_PASSWORD}},
                    "capture": {"admin_token": "AccessToken", "admin_id": "User.Id"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "User.Name", "equals": ADMIN_USER}],
                },
                {
                    "id": "p11-auth-viewer",
                    "description": "Viewer login for user policy workflow",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": VIEWER_USER, "Pw": VIEWER_PASSWORD}},
                    "capture": {"viewer_token": "AccessToken"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "User.Name", "equals": VIEWER_USER}],
                },
                {
                    "id": "p11-create-passwordless",
                    "description": "Admin creates a user with omitted Password",
                    "method": "POST",
                    "path": "/Users/New",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"Name": "passwordless"}},
                    "capture": {"passwordless_id": "Id"},
                    "shapeDepth": 2,
                    "valueChecks": [
                        {"path": "Name", "equals": "passwordless"},
                        {"path": "HasPassword", "equals": False},
                        {"path": "HasConfiguredPassword", "equals": False},
                        {"path": "Configuration.HidePlayedInLatest", "equals": True},
                        {"path": "Configuration.SubtitleLanguagePreference", "equals": ""},
                        {"path": "Configuration.CastReceiverId", "equals": "F007D354"},
                        {"path": "Policy.IsHidden", "equals": True},
                        {"path": "Policy.IsDisabled", "equals": False},
                        {"path": "Policy.SyncPlayAccess", "equals": "CreateAndJoinGroups"},
                    ],
                },
                {
                    "id": "p11-create-short-password",
                    "description": "Admin creates a user with a two-character password",
                    "method": "POST",
                    "path": "/Users/New",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"Name": "shortuser", "Password": "ab"}},
                    "capture": {"short_id": "Id"},
                    "shapeDepth": 2,
                    "valueChecks": [
                        {"path": "Name", "equals": "shortuser"},
                        {"path": "HasPassword", "equals": True},
                        {"path": "HasConfiguredPassword", "equals": True},
                    ],
                },
                {
                    "id": "p11-create-forbidden-role",
                    "description": "Negative: non-admin POST /Users/New",
                    "method": "POST",
                    "path": "/Users/New",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {"type": "json", "value": {"Name": "blocked-user"}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-config-admin",
                    "description": "Admin updates another user's full UserConfiguration via query userId",
                    "method": "POST",
                    "path": "/Users/Configuration?userId={{passwordless_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": p11_full_config()},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-config-roundtrip",
                    "description": "Admin reads back the full persisted UserConfiguration",
                    "method": "GET",
                    "path": "/Users/{{passwordless_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 2,
                    "valueChecks": [
                        {"path": "Configuration.AudioLanguagePreference", "equals": "jpn"},
                        {"path": "Configuration.PlayDefaultAudioTrack", "equals": False},
                        {"path": "Configuration.SubtitleLanguagePreference", "equals": "spa"},
                        {"path": "Configuration.DisplayMissingEpisodes", "equals": True},
                        {"path": "Configuration.SubtitleMode", "equals": "Always"},
                        {"path": "Configuration.DisplayCollectionsView", "equals": True},
                        {"path": "Configuration.EnableLocalPassword", "equals": True},
                        {"path": "Configuration.HidePlayedInLatest", "equals": True},
                        {"path": "Configuration.RememberAudioSelections", "equals": False},
                        {"path": "Configuration.RememberSubtitleSelections", "equals": False},
                        {"path": "Configuration.EnableNextEpisodeAutoPlay", "equals": False},
                        {"path": "Configuration.CastReceiverId", "equals": "6F511C87"},
                    ],
                },
                {
                    "id": "p11-config-self",
                    "description": "Viewer updates their own UserConfiguration",
                    "method": "POST",
                    "path": "/Users/Configuration",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {"type": "json", "value": {"SubtitleMode": "OnlyForced"}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-config-cross-user",
                    "description": "Negative: viewer updates another user's configuration",
                    "method": "POST",
                    "path": "/Users/Configuration?userId={{passwordless_id}}",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {"type": "json", "value": {"SubtitleMode": "Smart"}},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "User configuration update not allowed"}],
                },
                {
                    "id": "p11-legacy-update-admin",
                    "description": "Admin updates Name and Configuration via legacy POST /Users",
                    "method": "POST",
                    "path": "/Users?userId={{passwordless_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {
                        "type": "json",
                        "value": {
                            "Name": "passwordless-renamed",
                            "Configuration": p11_full_config(cast_receiver="F007D354", subtitle_mode="Smart"),
                            "Policy": p11_policy_providers(),
                        },
                    },
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-legacy-roundtrip",
                    "description": "Admin reads back the renamed user and legacy Configuration update",
                    "method": "GET",
                    "path": "/Users/{{passwordless_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 2,
                    "valueChecks": [
                        {"path": "Name", "equals": "passwordless-renamed"},
                        {"path": "Configuration.SubtitleMode", "equals": "Smart"},
                        {"path": "Configuration.CastReceiverId", "equals": "F007D354"},
                    ],
                },
                {
                    "id": "p11-legacy-self",
                    "description": "Viewer updates own legacy UserDto with Configuration",
                    "method": "POST",
                    "path": "/Users",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {
                        "type": "json",
                        "value": {
                            "Name": VIEWER_USER,
                            "Configuration": {"SubtitleMode": "Smart"},
                            "Policy": p11_policy_providers(),
                        },
                    },
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-legacy-forbidden",
                    "description": "Negative: viewer updates another user via legacy POST /Users",
                    "method": "POST",
                    "path": "/Users?userId={{passwordless_id}}",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {
                        "type": "json",
                        "value": {
                            "Name": "blocked",
                            "Configuration": {},
                            "Policy": p11_policy_providers(),
                        },
                    },
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "User update not allowed."}],
                },
                {
                    "id": "p11-policy-full-update",
                    "description": "Admin persists the full 43-field UserPolicy",
                    "method": "POST",
                    "path": "/Users/{{passwordless_id}}/Policy",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": p11_full_policy()},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-policy-roundtrip",
                    "description": "Admin reads back the full persisted UserPolicy",
                    "method": "GET",
                    "path": "/Users/{{passwordless_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 2,
                    "valueChecks": [
                        {"path": "Policy.IsAdministrator", "equals": False},
                        {"path": "Policy.IsHidden", "equals": False},
                        {"path": "Policy.IsDisabled", "equals": False},
                        {"path": "Policy.EnableCollectionManagement", "equals": True},
                        {"path": "Policy.EnableSubtitleManagement", "equals": True},
                        {"path": "Policy.MaxParentalRating", "equals": 7},
                        {"path": "Policy.BlockedTags.0", "equals": "blocked-tag"},
                        {"path": "Policy.AllowedTags.0", "equals": "allowed-tag"},
                        {"path": "Policy.EnableUserPreferenceAccess", "equals": True},
                        {"path": "Policy.AccessSchedules.0.DayOfWeek", "equals": "Everyday"},
                        {"path": "Policy.AccessSchedules.0.StartHour", "equals": 8},
                        {"path": "Policy.AccessSchedules.0.EndHour", "equals": 20},
                        {"path": "Policy.BlockUnratedItems.0", "equals": "Movie"},
                        {"path": "Policy.EnableRemoteControlOfOtherUsers", "equals": True},
                        {"path": "Policy.EnableSharedDeviceControl", "equals": False},
                        {"path": "Policy.EnableRemoteAccess", "equals": True},
                        {"path": "Policy.EnableMediaPlayback", "equals": True},
                        {"path": "Policy.EnableVideoPlaybackTranscoding", "equals": False},
                        {"path": "Policy.ForceRemoteSourceTranscoding", "equals": True},
                        {"path": "Policy.EnableContentDeletion", "equals": True},
                        {"path": "Policy.EnableContentDownloading", "equals": False},
                        {"path": "Policy.EnabledDevices.0", "equals": "device-allowed"},
                        {"path": "Policy.EnableAllDevices", "equals": False},
                        {"path": "Policy.EnableAllFolders", "equals": False},
                        {"path": "Policy.InvalidLoginAttemptCount", "equals": 2},
                        {"path": "Policy.LoginAttemptsBeforeLockout", "equals": 5},
                        {"path": "Policy.MaxActiveSessions", "equals": 3},
                        {"path": "Policy.EnablePublicSharing", "equals": False},
                        {"path": "Policy.RemoteClientBitrateLimit", "equals": 1234},
                        {"path": "Policy.SyncPlayAccess", "equals": "JoinGroups"},
                    ],
                },
                {
                    "id": "p11-policy-demote-last-admin",
                    "description": "Negative: demoting the only administrator",
                    "method": "POST",
                    "path": "/Users/{{admin_id}}/Policy",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {
                        "type": "json",
                        "value": {
                            "IsAdministrator": False,
                            "IsHidden": True,
                            **p11_policy_providers(),
                        },
                    },
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "There must be at least one user in the system with administrative access."}],
                },
                {
                    "id": "p11-policy-disable-admin",
                    "description": "Negative: disabling an administrator",
                    "method": "POST",
                    "path": "/Users/{{admin_id}}/Policy",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {
                        "type": "json",
                        "value": {
                            "IsAdministrator": True,
                            "IsDisabled": True,
                            **p11_policy_providers(),
                        },
                    },
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "Administrators cannot be disabled."}],
                },
                {
                    "id": "p11-policy-forbidden-role",
                    "description": "Negative: non-admin POST /Users/{id}/Policy",
                    "method": "POST",
                    "path": "/Users/{{passwordless_id}}/Policy",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {"type": "json", "value": {"IsAdministrator": True, **p11_policy_providers()}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-password-admin-other",
                    "description": "Admin changes another user's password without CurrentPw",
                    "method": "POST",
                    "path": "/Users/Password?userId={{passwordless_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"NewPw": "renamedpass"}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-password-wrong-current",
                    "description": "Negative: viewer changes password with wrong CurrentPw",
                    "method": "POST",
                    "path": "/Users/Password",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {"type": "json", "value": {"CurrentPw": "wrong-password", "NewPw": "ab"}},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "Invalid user or password entered."}],
                },
                {
                    "id": "p11-password-forbidden-cross",
                    "description": "Negative: viewer changes another user's password",
                    "method": "POST",
                    "path": "/Users/Password?userId={{passwordless_id}}",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {"type": "json", "value": {"NewPw": "hijack"}},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "User is not allowed to update the password."}],
                },
                {
                    "id": "p11-password-self-short",
                    "description": "Viewer changes own password to a two-character value",
                    "method": "POST",
                    "path": "/Users/Password",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {"type": "json", "value": {"CurrentPw": VIEWER_PASSWORD, "NewPw": "ab"}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-auth-viewer-short",
                    "description": "Viewer logs in with the short rotated password",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": VIEWER_USER, "Pw": "ab"}},
                    "capture": {"viewer_token": "AccessToken"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "User.Name", "equals": VIEWER_USER}],
                },
                {
                    "id": "p11-password-reset-flag",
                    "description": "Admin clears shortuser password with ResetPassword",
                    "method": "POST",
                    "path": "/Users/Password?userId={{short_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"ResetPassword": True}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-auth-short-passwordless",
                    "description": "shortuser authenticates with empty password after reset",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": "shortuser", "Pw": ""}},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "User.Name", "equals": "shortuser"}],
                },
                {
                    "id": "p11-forgot-password-existing",
                    "description": "Local forgot-password request for an existing user returns PinCode",
                    "method": "POST",
                    "path": "/Users/ForgotPassword",
                    "body": {"type": "json", "value": {"EnteredUsername": "passwordless-renamed"}},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Action", "equals": "PinCode"}],
                },
                {
                    "id": "p11-forgot-password-unknown",
                    "description": "Forgot-password request for an unknown user returns InNetworkRequired",
                    "method": "POST",
                    "path": "/Users/ForgotPassword",
                    "body": {"type": "json", "value": {"EnteredUsername": "ghost"}},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Action", "equals": "InNetworkRequired"}],
                },
                {
                    "id": "p11-forgot-password-missing",
                    "description": "Negative: forgot-password missing EnteredUsername",
                    "method": "POST",
                    "path": "/Users/ForgotPassword",
                    "body": {"type": "json", "value": {}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-pin-invalid",
                    "description": "Negative: unmatched forgot-password PIN",
                    "method": "POST",
                    "path": "/Users/ForgotPassword/Pin",
                    "body": {"type": "json", "value": {"Pin": "00-00-00-00"}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p11-pin-missing",
                    "description": "Negative: forgot-password PIN missing Pin",
                    "method": "POST",
                    "path": "/Users/ForgotPassword/Pin",
                    "body": {"type": "json", "value": {}},
                    "shapeDepth": 1,
                },
            ],
        },
        {
            "id": "playlist_collection_flow",
            "description": "P1-2 playlist sharing/visibility/ACL, owner-only share mutations, collection lock/policy and item no-op flows.",
            "steps": [
                {
                    "id": "p12-auth-admin",
                    "description": "Admin login for playlist and collection workflow",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": ADMIN_USER, "Pw": ADMIN_PASSWORD}},
                    "capture": {"admin_token": "AccessToken", "admin_id": "User.Id"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "User.Name", "equals": ADMIN_USER}],
                },
                {
                    "id": "p12-create-editor",
                    "description": "Admin creates dedicated playlist editor user",
                    "method": "POST",
                    "path": "/Users/New",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"Name": "pleditor", "Password": "tier1-editor-password"}},
                    "capture": {"editor_id": "Id"},
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "Name", "equals": "pleditor"},
                        {"path": "HasPassword", "equals": True},
                    ],
                },
                {
                    "id": "p12-create-viewer",
                    "description": "Admin creates dedicated read-only playlist viewer user",
                    "method": "POST",
                    "path": "/Users/New",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"Name": "plviewer", "Password": "tier1-viewer-password"}},
                    "capture": {"viewer_id": "Id"},
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "Name", "equals": "plviewer"},
                        {"path": "HasPassword", "equals": True},
                    ],
                },
                {
                    "id": "p12-create-outsider",
                    "description": "Admin creates dedicated outsider user",
                    "method": "POST",
                    "path": "/Users/New",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"Name": "ploutsider", "Password": "tier1-outsider-password"}},
                    "capture": {"outsider_id": "Id"},
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "Name", "equals": "ploutsider"},
                        {"path": "HasPassword", "equals": True},
                    ],
                },
                {
                    "id": "p12-auth-editor",
                    "description": "Editor logs in for playlist workflow",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": "pleditor", "Pw": "tier1-editor-password"}},
                    "capture": {"editor_token": "AccessToken"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "User.Name", "equals": "pleditor"}],
                },
                {
                    "id": "p12-auth-viewer",
                    "description": "Viewer logs in for playlist workflow",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": "plviewer", "Pw": "tier1-viewer-password"}},
                    "capture": {"viewer_token": "AccessToken"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "User.Name", "equals": "plviewer"}],
                },
                {
                    "id": "p12-auth-outsider",
                    "description": "Outsider logs in for playlist workflow",
                    "method": "POST",
                    "path": "/Users/AuthenticateByName",
                    "headers": {"Authorization": CLIENT_AUTH},
                    "body": {"type": "json", "value": {"Username": "ploutsider", "Pw": "tier1-outsider-password"}},
                    "capture": {"outsider_token": "AccessToken"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "User.Name", "equals": "ploutsider"}],
                },
                {
                    "id": "p12-playlist-create-private",
                    "description": "Owner creates a private playlist shared with editor and read-only viewer",
                    "method": "POST",
                    "path": "/Playlists",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {
                        "type": "json",
                        "value": {
                            "Name": "P12 Shared List",
                            "Ids": [],
                            "Users": [
                                {"UserId": "{{editor_id}}", "CanEdit": True},
                                {"UserId": "{{viewer_id}}", "CanEdit": False},
                            ],
                            "IsPublic": False,
                            "MediaType": "Video",
                        },
                    },
                    "capture": {"playlist_id": "Id"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-get-owner",
                    "description": "Owner reads private playlist DTO",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 2,
                    "valueChecks": [
                        {"path": "OpenAccess", "equals": False},
                        {"path": "Shares.0.CanEdit", "equals": True},
                        {"path": "Shares.1.CanEdit", "equals": False},
                        {"path": "ItemIds", "equals": []},
                    ],
                },
                {
                    "id": "p12-playlist-get-editor",
                    "description": "CanEdit share reads private playlist DTO",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 2,
                    "valueChecks": [{"path": "OpenAccess", "equals": False}],
                },
                {
                    "id": "p12-playlist-get-viewer",
                    "description": "Read-only share reads private playlist DTO",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 2,
                    "valueChecks": [{"path": "OpenAccess", "equals": False}],
                },
                {
                    "id": "p12-playlist-get-outsider-private",
                    "description": "Negative: unshared outsider cannot see private playlist",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "Playlist not found"}],
                },
                {
                    "id": "p12-playlist-get-missing",
                    "description": "Negative: missing playlist returns Playlist not found",
                    "method": "GET",
                    "path": "/Playlists/00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "Playlist not found"}],
                },
                {
                    "id": "p12-playlist-get-malformed",
                    "description": "Negative: malformed playlist GUID returns validation ProblemDetails",
                    "method": "GET",
                    "path": "/Playlists/not-a-guid",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "status", "equals": 400}],
                },
                {
                    "id": "p12-playlist-items-owner",
                    "description": "Owner lists empty playlist items",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Items",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "Items", "equals": []},
                        {"path": "TotalRecordCount", "equals": 0},
                    ],
                },
                {
                    "id": "p12-playlist-items-editor",
                    "description": "Editor lists empty playlist items",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Items",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Items", "equals": []}],
                },
                {
                    "id": "p12-playlist-items-viewer",
                    "description": "Viewer lists empty playlist items",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Items",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Items", "equals": []}],
                },
                {
                    "id": "p12-playlist-items-outsider-private",
                    "description": "Negative: outsider cannot list private playlist items",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Items",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "Playlist not found"}],
                },
                {
                    "id": "p12-playlist-items-malformed",
                    "description": "Negative: malformed playlist GUID on items returns validation ProblemDetails",
                    "method": "GET",
                    "path": "/Playlists/not-a-guid/Items",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "status", "equals": 400}],
                },
                {
                    "id": "p12-playlist-users-owner",
                    "description": "Owner lists playlist shares",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "0.CanEdit", "equals": True},
                        {"path": "1.CanEdit", "equals": False},
                    ],
                },
                {
                    "id": "p12-playlist-users-editor",
                    "description": "Negative: shared editor cannot list playlist shares",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-users-viewer",
                    "description": "Negative: shared viewer cannot list playlist shares",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-users-outsider-private",
                    "description": "Negative: outsider cannot list private playlist shares",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "Playlist not found"}],
                },
                {
                    "id": "p12-playlist-user-owner-branch",
                    "description": "Owner GET share returns owner's own CanEdit permission",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "CanEdit", "equals": True}],
                },
                {
                    "id": "p12-playlist-user-editor-lookup-viewer",
                    "description": "CanEdit share reads another user's permission",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "CanEdit", "equals": False}],
                },
                {
                    "id": "p12-playlist-user-viewer-self",
                    "description": "Read-only share reads own permission",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "CanEdit", "equals": False}],
                },
                {
                    "id": "p12-playlist-user-viewer-other",
                    "description": "Negative: read-only share cannot read another user's permission",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users/{{editor_id}}",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-user-editor-lookup-owner",
                    "description": "Negative: owner is not listed as a share",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users/{{admin_id}}",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "User permissions not found"}],
                },
                {
                    "id": "p12-playlist-update-viewer-forbidden",
                    "description": "Negative: read-only share cannot update playlist",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "body": {"type": "json", "value": {"Name": "Viewer Rename"}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-update-editor-allowed",
                    "description": "CanEdit share updates playlist name",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "body": {"type": "json", "value": {"Name": "Editor Rename"}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-update-owner-empty-object",
                    "description": "Owner update with empty object is a no-op",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-update-malformed",
                    "description": "Negative: malformed update body returns validation ProblemDetails",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "raw", "value": '{"Name":'},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "status", "equals": 400}],
                },
                {
                    "id": "p12-playlist-make-public",
                    "description": "Owner makes playlist public",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"IsPublic": True}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-outsider-public-get",
                    "description": "Outsider views public playlist DTO",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 2,
                    "valueChecks": [
                        {"path": "OpenAccess", "equals": True},
                        {"path": "ItemIds", "equals": []},
                    ],
                },
                {
                    "id": "p12-playlist-outsider-public-items",
                    "description": "Outsider lists public playlist items",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Items",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "Items", "equals": []}],
                },
                {
                    "id": "p12-playlist-outsider-public-users",
                    "description": "Negative: outsider still cannot list users of a public playlist",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-add-outsider-share",
                    "description": "Owner adds read-only outsider share on public playlist",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}/Users/{{outsider_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"CanEdit": False}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-add-share-nonowner",
                    "description": "Negative: non-owner share add is forbidden",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "body": {"type": "json", "value": {"CanEdit": True}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-update-viewer-share",
                    "description": "Owner promotes existing viewer share to CanEdit",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {"type": "json", "value": {"CanEdit": True}},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-editor-lookup-viewer-promoted",
                    "description": "Editor sees promoted viewer CanEdit permission",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "CanEdit", "equals": True}],
                },
                {
                    "id": "p12-playlist-users-after-add",
                    "description": "Owner lists three shares after add/update",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-delete-share-readonly",
                    "description": "Negative: read-only outsider cannot delete a share",
                    "method": "DELETE",
                    "path": "/Playlists/{{playlist_id}}/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-delete-share-editor",
                    "description": "CanEdit editor delete is a no-op 204",
                    "method": "DELETE",
                    "path": "/Playlists/{{playlist_id}}/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-delete-share-owner",
                    "description": "Owner delete is a no-op 204 and share persists",
                    "method": "DELETE",
                    "path": "/Playlists/{{playlist_id}}/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-users-after-delete-noop",
                    "description": "Shares remain after no-op delete",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Users",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-delete-missing-share",
                    "description": "Negative: deleting owner non-share returns User permissions not found",
                    "method": "DELETE",
                    "path": "/Playlists/{{playlist_id}}/Users/{{admin_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "User permissions not found"}],
                },
                {
                    "id": "p12-playlist-delete-share-missing-playlist",
                    "description": "Negative: deleting share on missing playlist returns Playlist not found",
                    "method": "DELETE",
                    "path": "/Playlists/00000000000000000000000000000000/Users/{{viewer_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "$", "equals": "Playlist not found"}],
                },
                {
                    "id": "p12-playlist-item-add-unknown-editor",
                    "description": "Editor adding Guid.Empty item id returns 400 text/plain",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}/Items?ids=00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-item-add-missing-nonzero-editor",
                    "description": "Editor adding unknown non-empty item id to playlist is 204 no-op",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}/Items?ids=ffffffffffffffffffffffffffffffff",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-item-add-outsider-forbidden",
                    "description": "Negative: read-only share cannot add playlist items",
                    "method": "POST",
                    "path": "/Playlists/{{playlist_id}}/Items?ids=00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-item-delete-outsider-forbidden",
                    "description": "Negative: read-only share cannot remove playlist items",
                    "method": "DELETE",
                    "path": "/Playlists/{{playlist_id}}/Items?entryIds=00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-item-delete-unknown-editor",
                    "description": "Editor removes unknown entry id from playlist as no-op",
                    "method": "DELETE",
                    "path": "/Playlists/{{playlist_id}}/Items?entryIds=00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{editor_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-playlist-after-unknown-item-add",
                    "description": "Playlist ItemIds stays empty after unknown item add",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 2,
                    "valueChecks": [
                        {"path": "OpenAccess", "equals": True},
                        {"path": "ItemIds", "equals": []},
                    ],
                },
                {
                    "id": "p12-playlist-items-after-unknown-add",
                    "description": "Playlist item listing stays empty after unknown item add",
                    "method": "GET",
                    "path": "/Playlists/{{playlist_id}}/Items",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [
                        {"path": "Items", "equals": []},
                        {"path": "TotalRecordCount", "equals": 0},
                    ],
                },
                {
                    "id": "p12-collection-viewer-denied",
                    "description": "Negative: non-manager cannot create collection",
                    "method": "POST",
                    "path": "/Collections?name=DeniedSet",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-create-locked",
                    "description": "Admin creates locked collection",
                    "method": "POST",
                    "path": "/Collections?name=Tier1+Set&isLocked=true",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "capture": {"collection_id": "Id"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-create-duplicate",
                    "description": "Duplicate collection name returns creation result",
                    "method": "POST",
                    "path": "/Collections?name=Tier1+Set&isLocked=true",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-invalid-locked",
                    "description": "Negative: invalid isLocked returns validation ProblemDetails",
                    "method": "POST",
                    "path": "/Collections?name=BadLock&isLocked=yes",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "status", "equals": 400}],
                },
                {
                    "id": "p12-collection-invalid-parent",
                    "description": "Negative: invalid parentId returns validation ProblemDetails",
                    "method": "POST",
                    "path": "/Collections?name=BadParent&parentId=not-a-guid",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                    "valueChecks": [{"path": "status", "equals": 400}],
                },
                {
                    "id": "p12-collection-invalid-ids",
                    "description": "Negative: malformed collection item GUID returns 500 text/plain",
                    "method": "POST",
                    "path": "/Collections?name=BadIds&ids=not-a-guid",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-unknown-item-id",
                    "description": "Negative: unknown collection item GUID returns 400 text/plain",
                    "method": "POST",
                    "path": "/Collections?name=UnknownItem&ids=00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-missing-name",
                    "description": "Negative: collection without name returns 500 text/plain",
                    "method": "POST",
                    "path": "/Collections",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-viewer-items-denied",
                    "description": "Negative: non-manager cannot add collection items",
                    "method": "POST",
                    "path": "/Collections/{{collection_id}}/Items",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-add-missing-ids",
                    "description": "Admin add with missing ids is a 204 no-op",
                    "method": "POST",
                    "path": "/Collections/{{collection_id}}/Items",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-delete-missing-ids",
                    "description": "Admin delete with missing ids is a 204 no-op",
                    "method": "DELETE",
                    "path": "/Collections/{{collection_id}}/Items",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-delete-unknown-id",
                    "description": "Admin delete of Guid.Empty item id returns 400 text/plain",
                    "method": "DELETE",
                    "path": "/Collections/{{collection_id}}/Items?ids=00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-delete-missing-nonzero-id",
                    "description": "Admin delete of unknown non-empty item id is 204 no-op",
                    "method": "DELETE",
                    "path": "/Collections/{{collection_id}}/Items?ids=ffffffffffffffffffffffffffffffff",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-add-unknown-id",
                    "description": "Negative: admin add of unknown item id returns 400 text/plain",
                    "method": "POST",
                    "path": "/Collections/{{collection_id}}/Items?ids=00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-add-unknown-collection",
                    "description": "Negative: unknown collection with missing ids returns 400 text/plain",
                    "method": "POST",
                    "path": "/Collections/ffffffffffffffffffffffffffffffff/Items",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-policy-enable-collections-viewer",
                    "description": "Admin grants viewer EnableCollectionManagement policy",
                    "method": "POST",
                    "path": "/Users/{{viewer_id}}/Policy",
                    "headers": {"X-Emby-Token": "{{admin_token}}"},
                    "body": {
                        "type": "json",
                        "value": {
                            "EnableCollectionManagement": True,
                            "AuthenticationProviderId": DEFAULT_AUTH_PROVIDER,
                            "PasswordResetProviderId": DEFAULT_RESET_PROVIDER,
                        },
                    },
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-viewer-create",
                    "description": "Viewer with collection policy creates collection",
                    "method": "POST",
                    "path": "/Collections?name=Viewer+Set",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "capture": {"viewer_collection_id": "Id"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-viewer-add-missing-ids",
                    "description": "Manager viewer add with missing ids is a 204 no-op",
                    "method": "POST",
                    "path": "/Collections/{{viewer_collection_id}}/Items",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-outsider-add-denied",
                    "description": "Negative: outsider without policy cannot add collection items",
                    "method": "POST",
                    "path": "/Collections/{{viewer_collection_id}}/Items?ids=00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-outsider-delete-denied",
                    "description": "Negative: outsider without policy cannot delete collection items",
                    "method": "DELETE",
                    "path": "/Collections/{{viewer_collection_id}}/Items?ids=00000000000000000000000000000000",
                    "headers": {"X-Emby-Token": "{{outsider_token}}"},
                    "shapeDepth": 1,
                },
                {
                    "id": "p12-collection-viewer-delete-missing-ids",
                    "description": "Manager viewer delete with missing ids is a 204 no-op",
                    "method": "DELETE",
                    "path": "/Collections/{{viewer_collection_id}}/Items",
                    "headers": {"X-Emby-Token": "{{viewer_token}}"},
                    "shapeDepth": 1,
                },
            ],
        },
        p15_scenario(),
        p13_scenario(),
        p14_scenario(),
        p16_scenario(),
        p17_scenario(),
        p22_scenario(),
        p23_scenario(),
        p24_scenario(),
        p25_scenario(),
        p3_scenario(),
        p4_syncplay_scenario(),
        # Keep the disposable library lifecycle last so it cannot affect other P2 reads.
        p21_scenario(),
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
                response = normalize_response(status, headers, body, step.get("path", ""))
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


class TektifinServer:
    def __init__(self, binary: str, *, rss_limit_kib: int = 128 * 1024) -> None:
        self.binary = Path(binary).resolve()
        self.rss_limit_kib = rss_limit_kib
        self.tmpdir: str | None = None
        self.proc: subprocess.Popen[bytes] | None = None
        self.base_url: str | None = None
        self.log_path: Path | None = None
        self.max_rss_kib = 0
        self.cleanup: dict[str, Any] = {
            "tektifinStopped": None,
            "tempDirRemoved": None,
            "errors": [],
        }

    def __enter__(self) -> "TektifinServer":
        if not self.binary.is_file() or not os.access(self.binary, os.X_OK):
            raise HarnessError(f"Tektifin binary not executable: {self.binary}")
        self.tmpdir = tempfile.mkdtemp(prefix="tektifin-tier2-")
        root = Path(self.tmpdir)
        data_dir = root / "data"
        media_dir = root / "media"
        images_dir = data_dir / "images"
        for directory in (data_dir, media_dir, images_dir):
            directory.mkdir(parents=True, exist_ok=True)
        generate_media_fixture(media_dir)
        port = free_loopback_port()
        config_path = root / "config.yml"
        config = "\n".join([
            f"server_name: {json.dumps('Tektifin')}",
            f"listen_addr: {json.dumps(f'127.0.0.1:{port}')}",
            f"public_url: {json.dumps(f'http://127.0.0.1:{port}')}",
            f"data_dir: {json.dumps(str(data_dir))}",
            f"media_dir: {json.dumps(str(media_dir))}",
            f"secrets_path: {json.dumps(str(root / 'secrets.yml'))}",
            f"stream_secret_path: {json.dumps(str(root / 'stream.secret'))}",
            "scan_interval_minutes: 0",
            "libraries:",
            f"  - name: {MEDIA_LIBRARY}",
            "    collection_type: movies",
            f"    prefix: {MEDIA_LIBRARY}",
            f"  - name: {TV_LIBRARY}",
            "    collection_type: tvshows",
            f"    prefix: {TV_LIBRARY}",
            "",
        ])
        config_path.write_text(config)
        metadata_env = os.environ.copy()
        for key in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"):
            metadata_env[key] = "http://127.0.0.1:1"
        metadata_env["NO_PROXY"] = ""
        metadata_env["no_proxy"] = ""
        scan_proc = subprocess.run(
            [str(self.binary), "scan", "-config", str(config_path), "-offline"],
            text=True,
            capture_output=True,
            timeout=120,
            env=metadata_env,
        )
        if scan_proc.returncode != 0:
            self.stop()
            raise HarnessError(f"failed seeding Tektifin media: {scan_proc.stderr.strip()}")
        add_proc = subprocess.run(
            [str(self.binary), "user", "add", "-config", str(config_path), "-admin", ADMIN_USER],
            input=ADMIN_PASSWORD + "\n",
            text=True,
            capture_output=True,
            timeout=30,
        )
        if add_proc.returncode != 0:
            self.stop()
            raise HarnessError(f"failed seeding Tektifin admin: {add_proc.stderr.strip()}")
        self.log_path = root / "tektifin.log"
        log_file = self.log_path.open("wb")
        try:
            self.proc = subprocess.Popen(
                [str(self.binary), "serve", "-config", str(config_path)],
                stdout=log_file,
                stderr=subprocess.STDOUT,
                env=metadata_env,
            )
        finally:
            log_file.close()
        self.base_url = f"http://127.0.0.1:{port}"
        deadline = time.monotonic() + 30.0
        last_error = "no response"
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                exit_code = self.proc.returncode
                log_tail = self.log_path.read_text(errors="replace")[-1200:]
                self.stop()
                raise HarnessError(f"Tektifin exited during startup ({exit_code}): {log_tail}")
            try:
                status, _headers, body = http_request(self.base_url, "GET", "/System/Info/Public", timeout=2.0)
                if status == 200:
                    data = json.loads(body)
                    if data.get("Version") == SPEC_VERSION and data.get("StartupWizardCompleted"):
                        self.sample_rss_kib()
                        return self
                    last_error = f"unexpected public system info: {data.get('Version')!r}"
            except Exception as exc:  # noqa: BLE001 - polling reports the last error
                last_error = str(exc)
            time.sleep(0.2)
        log_tail = self.log_path.read_text(errors="replace")[-1200:] if self.log_path else ""
        self.stop()
        raise HarnessError(f"Tektifin did not become ready: {last_error}\n{log_tail}")

    def sample_rss_kib(self) -> int:
        if not self.proc:
            return self.max_rss_kib
        try:
            status_text = Path(f"/proc/{self.proc.pid}/status").read_text()
        except OSError:
            return self.max_rss_kib
        for line in status_text.splitlines():
            if line.startswith("VmRSS:"):
                try:
                    rss = int(line.split()[1])
                except (IndexError, ValueError):
                    return self.max_rss_kib
                if rss > self.max_rss_kib:
                    self.max_rss_kib = rss
                return rss
        return self.max_rss_kib

    def descendant_processes(self) -> list[dict[str, Any]]:
        if not self.proc:
            return []
        table: dict[int, dict[str, Any]] = {}
        for entry in Path("/proc").iterdir():
            if not entry.name.isdigit():
                continue
            pid = int(entry.name)
            try:
                status_text = (entry / "status").read_text()
                cmdline_raw = (entry / "cmdline").read_bytes()
            except OSError:
                continue
            name = ""
            ppid = 0
            for line in status_text.splitlines():
                if line.startswith("Name:"):
                    name = line.split(":", 1)[1].strip()
                elif line.startswith("PPid:"):
                    try:
                        ppid = int(line.split(":", 1)[1].strip())
                    except ValueError:
                        ppid = 0
            cmdline = " ".join(part for part in cmdline_raw.decode("utf-8", "replace").split("\0") if part)
            table[pid] = {"pid": pid, "ppid": ppid, "name": name, "cmdline": cmdline}
        children: dict[int, list[int]] = {}
        for pid, item in table.items():
            children.setdefault(item["ppid"], []).append(pid)
        out: list[dict[str, Any]] = []
        stack = list(children.get(self.proc.pid, []))
        seen: set[int] = set()
        while stack:
            pid = stack.pop()
            if pid in seen:
                continue
            seen.add(pid)
            if pid in table:
                out.append(table[pid])
                stack.extend(children.get(pid, []))
        return out

    def find_transcoder_descendants(self) -> list[dict[str, Any]]:
        forbidden = {"ffmpeg", "ffprobe", "avconv"}
        found: list[dict[str, Any]] = []
        for item in self.descendant_processes():
            name = str(item.get("name", "")).lower()
            cmd = str(item.get("cmdline", "")).lower()
            if name in forbidden or any(token in cmd.split() for token in forbidden):
                found.append(item)
        return found

    def stop(self) -> None:
        errors: list[str] = []
        if self.proc:
            if self.proc.poll() is None:
                self.proc.terminate()
                try:
                    self.proc.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    self.proc.kill()
                    try:
                        self.proc.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        errors.append("Tektifin process did not stop after SIGKILL")
            stopped = self.proc.poll() is not None
            if not stopped:
                errors.append("Tektifin process still running")
            self.cleanup["tektifinStopped"] = stopped
            self.proc = None
        if self.tmpdir:
            tmpdir = self.tmpdir
            shutil.rmtree(tmpdir, ignore_errors=True)
            removed = not Path(tmpdir).exists()
            if not removed:
                errors.append(f"Tektifin temp dir {tmpdir} still present")
            self.cleanup["tempDirRemoved"] = removed
            self.tmpdir = None
        self.cleanup["errors"] = errors

    def __exit__(self, _exc_type: Any, _exc: Any, _tb: Any) -> None:
        self.stop()


def tier2_load_allowlist() -> dict[str, dict[str, Any]]:
    path = GOLDEN_PATH.parent / "allowlist.json"
    if not path.exists():
        raise HarnessError(f"missing Tier 1 allowlist: {path.relative_to(REPO_ROOT)}")
    data = json.loads(path.read_text())
    if data.get("schemaVersion") != 1:
        raise HarnessError("unsupported allowlist schemaVersion")
    out: dict[str, dict[str, Any]] = {}
    for item in data.get("divergences", []):
        step = item.get("step")
        reason = item.get("reason")
        if not step or not reason:
            raise HarnessError("allowlist entry missing step/reason")
        if step in out:
            raise HarnessError(f"duplicate allowlist entry {step}")
        out[step] = item
    return out


def tier2_json_kind(value: Any) -> str:
    if value is None:
        return "null"
    if isinstance(value, bool):
        return "boolean"
    if isinstance(value, (int, float)):
        return "number"
    if isinstance(value, str):
        return "string"
    if isinstance(value, list):
        return "array"
    if isinstance(value, dict):
        return "object"
    return type(value).__name__


def tier2_display_path(path: str) -> str:
    return "$" + path


def tier2_join_key(path: str, key: str) -> str:
    return key if path == "" else f"{path}.{key}"


def tier2_compare_shape(expected: Any, actual: Any, depth: int, path: str, diff: dict[str, list[str]]) -> None:
    if depth <= 0:
        return
    if isinstance(expected, dict):
        if not isinstance(actual, dict):
            diff["kind"].append(f"{tier2_display_path(path)}: expected object, got {tier2_json_kind(actual)}")
            return
        for key in expected:
            if key not in actual:
                diff["missing"].append(tier2_join_key(path, key))
        for key in actual:
            if key not in expected:
                diff["extra"].append(tier2_join_key(path, key))
        for key, exp_val in expected.items():
            if key not in actual:
                continue
            act_val = actual[key]
            child_path = tier2_join_key(path, key)
            if depth > 1:
                tier2_compare_shape(exp_val, act_val, depth - 1, child_path, diff)
            elif tier2_json_kind(exp_val) != tier2_json_kind(act_val):
                diff["kind"].append(
                    f"{tier2_display_path(child_path)}: expected {tier2_json_kind(exp_val)}, got {tier2_json_kind(act_val)}"
                )
        return
    if isinstance(expected, list):
        if not isinstance(actual, list):
            diff["kind"].append(f"{tier2_display_path(path)}: expected array, got {tier2_json_kind(actual)}")
            return
        if len(expected) != len(actual):
            diff["length"].append(f"{tier2_display_path(path)}: expected {len(expected)} items, got {len(actual)}")
        for index in range(min(len(expected), len(actual))):
            tier2_compare_shape(expected[index], actual[index], depth, f"{path}[{index}]", diff)
        return
    if tier2_json_kind(expected) != tier2_json_kind(actual):
        diff["kind"].append(
            f"{tier2_display_path(path)}: expected {tier2_json_kind(expected)}, got {tier2_json_kind(actual)}"
        )


def tier2_body_equal(kind: str, official_body: Any, tekt_body: Any) -> bool:
    if kind == "empty":
        return True
    return official_body == tekt_body


def tier2_compare_live(
    key: str,
    official: dict[str, Any],
    tektifin: dict[str, Any],
    rule: dict[str, Any] | None,
    depth: int = 1,
) -> tuple[list[str], list[str], bool]:
    """Compare normalized live responses; return (unexpected differences, allowed notes, rule_used)."""
    unexpected: list[str] = []
    allowed: list[str] = []
    used = False
    allow_status = bool(rule and rule.get("allowStatus"))
    allow_ct = bool(rule and rule.get("allowContentType"))
    allow_body = bool(rule and rule.get("allowBody"))
    if official["status"] != tektifin["status"]:
        message = f"status: official={official['status']} tektifin={tektifin['status']}"
        if allow_status:
            used = True
            allowed.append(message)
        else:
            unexpected.append(message)
    if official["contentType"] != tektifin["contentType"]:
        message = f"content-type: official={official['contentType']!r} tektifin={tektifin['contentType']!r}"
        if allow_ct:
            used = True
            allowed.append(message)
        else:
            unexpected.append(message)
    if official["bodyKind"] != tektifin["bodyKind"]:
        message = f"body kind: official={official['bodyKind']} tektifin={tektifin['bodyKind']}"
        if allow_body:
            used = True
            allowed.append(message)
            return unexpected, allowed, used
        unexpected.append(message)
        return unexpected, allowed, used
    if allow_body:
        # Shape parity is still structural; volatile value differences do not
        # count as an observed divergence once the body kind/shape match.
        if official["bodyKind"] == "text":
            if official["body"] != tektifin["body"]:
                used = True
                allowed.append("text body differs (explicitly allowlisted)")
        elif official["bodyKind"] == "json":
            diff: dict[str, list[str]] = {"missing": [], "extra": [], "kind": [], "length": []}
            tier2_compare_shape(official["body"], tektifin["body"], depth, "", diff)
            if any(diff[category] for category in ("missing", "extra", "kind", "length")):
                used = True
                allowed.append("JSON body shape differs (explicitly allowlisted)")
        elif official["bodyKind"] == "binary" and official["body"] != tektifin["body"]:
            used = True
            allowed.append("binary hash/size differs (explicitly allowlisted)")
        return unexpected, allowed, used
    if official["bodyKind"] == "text":
        if official["body"] != tektifin["body"]:
            unexpected.append(f"text body: official={official['body']!r} tektifin={tektifin['body']!r}")
        return unexpected, allowed, used
    if official["bodyKind"] == "empty":
        return unexpected, allowed, used
    if official["bodyKind"] == "binary":
        if official["body"] != tektifin["body"]:
            unexpected.append(f"binary body: official={official['body']!r} tektifin={tektifin['body']!r}")
        return unexpected, allowed, used
    # Both JSON: compare structural shape at the configured depth.
    return tier2_compare_json_shapes(key, official["body"], tektifin["body"], rule, unexpected, allowed, used, depth)


def tier2_compare_json_shapes(
    key: str,
    expected: Any,
    actual: Any,
    rule: dict[str, Any] | None,
    unexpected: list[str],
    allowed: list[str],
    used: bool,
    depth: int = 1,
) -> tuple[list[str], list[str], bool]:
    diff: dict[str, list[str]] = {"missing": [], "extra": [], "kind": [], "length": []}
    tier2_compare_shape(expected, actual, depth, "", diff)
    allowed_missing = set(rule.get("allowMissingKeys", [])) if rule else set()
    allowed_extra = set(rule.get("allowExtraKeys", [])) if rule else set()
    for item in diff["missing"]:
        if item in allowed_missing:
            used = True
            allowed.append(f"missing key {item} (allowlisted)")
        else:
            unexpected.append(f"missing response key {item}")
    for item in diff["extra"]:
        if item in allowed_extra:
            used = True
            allowed.append(f"extra key {item} (allowlisted)")
        else:
            unexpected.append(f"extra response key {item}")
    for item in diff["kind"]:
        unexpected.append(f"type mismatch: {item}")
    for item in diff["length"]:
        unexpected.append(f"length mismatch: {item}")
    return unexpected, allowed, used


def tier2_fixture_drift(step: dict[str, Any], live_official: dict[str, Any]) -> list[str]:
    expected = step["response"]
    drifted: list[str] = []
    if live_official["status"] != expected["status"]:
        drifted.append(f"status fixture={expected['status']} live={live_official['status']}")
    if live_official["contentType"] != expected["contentType"]:
        drifted.append(f"contentType fixture={expected['contentType']!r} live={live_official['contentType']!r}")
    if live_official["bodyKind"] != expected["bodyKind"]:
        drifted.append(f"bodyKind fixture={expected['bodyKind']} live={live_official['bodyKind']}")
        return drifted
    if expected["bodyKind"] == "text" and live_official["body"] != expected["body"]:
        drifted.append("text body differs from stored fixture")
    if expected["bodyKind"] == "binary" and live_official["body"] != expected["body"]:
        drifted.append("binary hash/size differs from stored fixture")
    if expected["bodyKind"] == "json":
        diff: dict[str, list[str]] = {"missing": [], "extra": [], "kind": [], "length": []}
        depth = int(step.get("shapeDepth") or 1)
        tier2_compare_shape(expected["body"], live_official["body"], depth, "", diff)
        for category in ("missing", "extra", "kind", "length"):
            for item in diff[category]:
                drifted.append(f"{category}: {item}")
    return drifted


def tier2_run_scenarios(base_url: str, scenarios: list[dict[str, Any]], tektifin: TektifinServer | None = None) -> dict[str, dict[str, Any]]:
    results: dict[str, dict[str, Any]] = {}
    for scenario in scenarios:
        variables: dict[str, str] = {}
        for step in scenario["steps"]:
            key = f"{scenario['id']}/{step['id']}"
            status, headers, body, parsed = execute_fixture_request(base_url, step, variables)
            normalized = normalize_response(status, headers, body, step.get("path", ""))
            check_body = parsed if parsed is not None else normalized["body"]
            validate_value_checks(step, check_body)
            results[key] = normalized
            if tektifin is not None:
                tektifin.sample_rss_kib()
    return results


def tier2_run_diff(image: str, binary: str, report_arg: str | None) -> int:
    fixture = json.loads(GOLDEN_PATH.read_text())
    allowlist = tier2_load_allowlist()
    scenarios = fixture["scenarios"]
    fixture_digest = fixture["provenance"]["imageDigest"]
    report_path = Path(report_arg) if report_arg else Path(tempfile.gettempdir()) / "tektifin-jellyfin-diff-report.json"
    report: dict[str, Any] = {
        "schemaVersion": 1,
        "generatedAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "engine": "podman-rootful",
        "fixture": {
            "imageDigest": fixture_digest,
            "scenarioVersion": fixture["provenance"]["scenarioVersion"],
        },
        "steps": [],
        "usedAllowlist": [],
        "staleAllowlist": [],
        "fixtureDrift": [],
        "antiGoalCheck": {"checked": False, "transcoderProcesses": [], "passed": False},
        "resourceCheck": {"maxRssKiB": 0, "limitRssKiB": 128 * 1024, "passed": False},
        "cleanup": {"passed": False, "errors": []},
        "error": None,
        "passed": False,
    }
    jf: JellyfinContainer | None = None
    tekt: TektifinServer | None = None
    try:
        ensure_rootful_podman()
        digest, _pinned = inspect_image(image)
        if digest != fixture_digest:
            raise HarnessError(
                f"image digest {digest} does not match fixture provenance {fixture_digest}; recapture fixtures first"
            )
        jf = JellyfinContainer(image)
        jf.__enter__()
        report["servers"] = {
            "official": {"baseUrl": jf.base_url, "imageDigest": jf.digest, "version": SPEC_VERSION},
        }
        tekt = TektifinServer(binary)
        tekt.__enter__()
        report["servers"]["tektifin"] = {"baseUrl": tekt.base_url, "version": SPEC_VERSION}
        official_results = tier2_run_scenarios(jf.base_url, scenarios)
        tekt_results = tier2_run_scenarios(tekt.base_url, scenarios, tektifin=tekt)

        used_keys: set[str] = set()
        unexpected_steps = 0
        allowed_steps = 0
        matched_steps = 0
        for scenario in scenarios:
            for step in scenario["steps"]:
                key = f"{scenario['id']}/{step['id']}"
                official = official_results[key]
                tektifin_resp = tekt_results[key]
                rule = allowlist.get(key)
                depth = int(step.get("shapeDepth") or 1)
                unexpected, allowed, used = tier2_compare_live(key, official, tektifin_resp, rule, depth)
                drift = tier2_fixture_drift(step, official)
                if drift:
                    report["fixtureDrift"].append({"step": key, "differences": drift})
                if used:
                    used_keys.add(key)
                if unexpected:
                    unexpected_steps += 1
                    result = "unexpected-difference"
                elif used:
                    allowed_steps += 1
                    result = "allowed-divergence"
                else:
                    matched_steps += 1
                    result = "match"
                report["steps"].append({
                    "step": key,
                    "result": result,
                    "officialStatus": official["status"],
                    "tektifinStatus": tektifin_resp["status"],
                    "allowed": allowed,
                    "unexpected": unexpected,
                })

        transcoders = tekt.find_transcoder_descendants()
        report["antiGoalCheck"] = {
            "checked": True,
            "transcoderProcesses": transcoders,
            "passed": len(transcoders) == 0,
        }
        report["resourceCheck"] = {
            "maxRssKiB": tekt.max_rss_kib,
            "limitRssKiB": 128 * 1024,
            "passed": tekt.max_rss_kib <= 128 * 1024,
        }
        report["usedAllowlist"] = sorted(used_keys)
        report["staleAllowlist"] = sorted(set(allowlist) - used_keys)
        report["summary"] = {
            "scenarios": len(scenarios),
            "steps": len(report["steps"]),
            "matched": matched_steps,
            "allowedDivergenceSteps": allowed_steps,
            "unexpectedDifferenceSteps": unexpected_steps,
            "fixtureDriftSteps": len(report["fixtureDrift"]),
        }
        report["passed"] = (
            unexpected_steps == 0
            and not report["staleAllowlist"]
            and not report["fixtureDrift"]
            and report["antiGoalCheck"]["passed"]
            and report["resourceCheck"]["passed"]
        )
    except HarnessError as exc:
        report["error"] = str(exc)
    except Exception as exc:  # noqa: BLE001 - report every harness failure
        report["error"] = f"{type(exc).__name__}: {exc}"
    finally:
        if tekt is not None:
            tekt.stop()
        if jf is not None:
            jf.__exit__(None, None, None)

    cleanup_errors: list[str] = []
    jf_cleanup = jf.cleanup if jf else {}
    tekt_cleanup = tekt.cleanup if tekt else {}
    cleanup_errors.extend(jf_cleanup.get("errors", []))
    cleanup_errors.extend(tekt_cleanup.get("errors", []))
    cleanup_ok = (
        jf_cleanup.get("containerRemoved") is True
        and jf_cleanup.get("tempDirRemoved") is True
        and tekt_cleanup.get("tektifinStopped") is True
        and tekt_cleanup.get("tempDirRemoved") is True
        and not cleanup_errors
    )
    report["cleanup"] = {
        "officialContainerRemoved": jf_cleanup.get("containerRemoved") is True,
        "officialTempDirRemoved": jf_cleanup.get("tempDirRemoved") is True,
        "tektifinStopped": tekt_cleanup.get("tektifinStopped") is True,
        "tektifinTempDirRemoved": tekt_cleanup.get("tempDirRemoved") is True,
        "errors": cleanup_errors,
        "passed": cleanup_ok,
    }
    if not cleanup_ok:
        report["passed"] = False
    report_path.parent.mkdir(parents=True, exist_ok=True)
    report_rendered = json.dumps(report, indent=1, ensure_ascii=False) + "\n"
    fd, temp_report = tempfile.mkstemp(prefix=f".{report_path.name}.", dir=str(report_path.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(report_rendered)
        os.replace(temp_report, report_path)
    except Exception:
        try:
            os.unlink(temp_report)
        except OSError:
            pass
        raise
    _chown_outputs([report_path])
    summary = report.get("summary", {})
    print(
        "differential report:",
        report_path,
        f"| passed={report['passed']}",
        f"| steps={summary.get('steps', 0)}",
        f"| matched={summary.get('matched', 0)}",
        f"| allowed={summary.get('allowedDivergenceSteps', 0)}",
        f"| unexpected={summary.get('unexpectedDifferenceSteps', 0)}",
        f"| staleAllowlist={len(report['staleAllowlist'])}",
        f"| cleanup={cleanup_ok}",
    )
    if report.get("error"):
        print(f"harness error: {report['error']}", file=sys.stderr)
    return 0 if report["passed"] else 1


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
    parser.add_argument("command", choices=["capture", "diff"], help="harness operation to run")
    parser.add_argument("--image", default=DEFAULT_IMAGE, help="official Jellyfin image reference (default: %(default)s)")
    parser.add_argument("--binary", default=str(REPO_ROOT / "tekt"), help="Tektifin binary for diff mode (default: ./tekt)")
    parser.add_argument("--report", default=None, help="diff report output path (default: system temp dir)")
    args = parser.parse_args()
    try:
        if args.command == "capture":
            path = capture_fixture(args.image)
            print(f"captured Tier 1 golden fixture: {path.relative_to(REPO_ROOT)} ({path.stat().st_size} bytes)")
            return 0
        if args.command == "diff":
            return tier2_run_diff(args.image, args.binary, args.report)
    except HarnessError as exc:
        print(f"harness error: {exc}", file=sys.stderr)
        return 1
    except KeyboardInterrupt as exc:
        print(f"harness interrupted: {exc}", file=sys.stderr)
        return 130
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
