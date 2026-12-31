#!/usr/bin/env python3
"""Unified engineering, compliance guard, reproducible builder, and market generator for aboard-plugins."""

from __future__ import annotations

import argparse
from datetime import date, datetime, timezone
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path, PurePosixPath
import platform as py_platform
import re
import shutil
import stat
import subprocess
import sys
import tempfile
from urllib.parse import unquote
from zipfile import ZipFile

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from tools import darwin_adhoc  # noqa: E402
from tools.probes import knowledge_matrix  # noqa: E402

OFFICIAL_SOURCE_PREFIX = "github.com/abworks-dev/aboard-plugins/"
PLATFORMS = ("windows-amd64", "linux-amd64", "linux-arm64", "darwin-arm64", "darwin-amd64")
ALLOWED_PLATFORM_SDKS = ("v2.4.0", "v2.5.0", "v2.6.0", "v2.6.1", "v2.7.0", "v2.8.0", "v2.9.0", "v2.10.0", "v2.11.0", "v2.12.0")
ALLOWED_KNOWLEDGE_SDKS = ("v1.0.1", "v1.1.0")
ALLOWED_CONNECTOR_SDKS = ("v1.0.0", "v1.1.0")
ALLOWED_WORKFLOW_PROVIDER_SDKS = ("v1.0.0", "v1.1.0")
ALLOWED_KNOWLEDGE_PROVIDER_SDKS = ("v1.0.0",)
ALLOWED_CATEGORIES = {
    "workflow-integration": {"aboard.tool/2", "aboard.workflow-provider/1"},
    "knowledge-capability": {
        "aboard.knowledge-runtime/1",
        "aboard.knowledge-provider/1",
        "aboard.workflow-provider/1",
    },
    "agent-runtime": {"aboard.agent-runtime/1"},
    "notification-channel": {"aboard.notification-channel/1"},
    "workspace-builder": {"aboard.workspace-builder/1"},
    "connector": {
        "aboard.connector-daemon/1",
        "aboard.connector-webhook/1",
        "aboard.tool/2",
    },
    "business": {"aboard.tool/2"},
}
NOTIFICATION_CHANNEL_CONTRACT = "aboard.notification-channel/1"
WORKSPACE_BUILDER_CONTRACT = "aboard.workspace-builder/1"
WORKFLOW_PROVIDER_CONTRACT = "aboard.workflow-provider/1"
KNOWLEDGE_PROVIDER_CONTRACT = "aboard.knowledge-provider/1"
CONNECTOR_DAEMON_CONTRACT = "aboard.connector-daemon/1"
CONNECTOR_WEBHOOK_CONTRACT = "aboard.connector-webhook/1"
CONNECTOR_TOPIC_ALLOWED_PREFIXES = ("connector.message.", "plugin.custom.")
CONNECTOR_TOPIC_SEGMENT_RE = re.compile(r"^[a-z0-9][a-z0-9_-]{0,31}$")
CONNECTOR_SECRET_KEY_RE = re.compile(r"^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$")
ALLOWED_DOMAIN_SCOPES = {"console", "workspace", "both"}
ALL_ALLOWED_CONTRACTS = frozenset().union(*ALLOWED_CATEGORIES.values())
ALLOWED_PACK_ROLES = {"recommended", "optional"}
MAX_PACKS = 16
MAX_PACKS_PER_PLUGIN = 8
MAX_SLOTS_PER_PACK = 16
MAX_PLUGINS_PER_SLOT_LIST = 16
ALLOWED_SPDX = {"Apache-2.0", "MIT", "BSD-3-Clause"}
ID_PATTERN = re.compile(r"^[a-z][a-z0-9]*(?:[.-][a-z][a-z0-9]*)*$")
SEMVER_PATTERN = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$")
CHANGELOG_CANDIDATE_PATTERN = re.compile(r"^##\s+\[")
CHANGELOG_HEADING_PATTERN = re.compile(r"^##\s+\[([^\]]+)\]\s*-\s*([0-9]{4}-[0-9]{2}-[0-9]{2})\s*$")
TAG_PATTERN = re.compile(r"^[a-z0-9][a-z0-9-]{0,62}$")
RELEASE_TAG_PATTERN = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
DIGEST_PATTERN = re.compile(r"^[0-9a-f]{64}$")
BUILD_FLAGS = ("-mod=readonly", "-trimpath", "-buildvcs=false")
DANGEROUS_HTML_TAG_RE = re.compile(
    r"<\s*(?:script|iframe|object|embed|svg|img|style|form|meta|link|base)\b",
    re.IGNORECASE,
)
INLINE_EVENT_HANDLER_RE = re.compile(r"\bon[a-z]{2,24}\s*=", re.IGNORECASE)
DANGEROUS_URI_RE = re.compile(r"(?:javascript|vbscript)\s*:|data\s*:\s*text/html", re.IGNORECASE)
UI_APP_MAX_BYTES = 262144
UI_APP_FORBIDDEN_TAG_RE = re.compile(r"<\s*(?:base|meta|iframe|object|embed)\b", re.IGNORECASE)
UI_APP_SENSITIVE_RE = re.compile(
    r"\bBearer\s+[A-Za-z0-9._~+/-]+=*|X-Aboard-(?:Web-Session|CSRF)|aboard\.web-continuation|document\.cookie|localStorage",
    re.IGNORECASE,
)
REMOTE_MD_IMAGE_RE = re.compile(r"!\[[^\]]*\]\(\s*(?:https?:|//)", re.IGNORECASE)
INSECURE_HTTP_LINK_RE = re.compile(r"\]\(\s*http://", re.IGNORECASE)
MD_LINK_RE = re.compile(r"(?<!!)\[[^\]]+\]\(\s*([^)\s]+)(?:\s+\"[^\"]*\")?\s*\)")
LICENSE_FILENAME_RE = re.compile(r"^(?:LICENSE|LICENCE|COPYING|UNLICENSE|COPYRIGHT)(?:[._-].*)?$", re.IGNORECASE)
NOTICE_FILENAME_RE = re.compile(r"^NOTICE(?:[._-].*)?$", re.IGNORECASE)
PERMISSIVE_LICENSE_CATEGORIES = {"permissive"}
ALLOWED_UPSTREAM_WATCH_SCHEDULES = {"daily", "weekly", "manual"}
ALLOWED_UPSTREAM_WATCH_KEYS = {
    "sourceUrl",
    "upstreamLicense",
    "pinnedVersion",
    "schedule",
    "watchEnabled",
    "apiSpecRef",
    "lastCheckedAt",
    "notes",
}
MANAGED_RUNTIME_SCHEMA_VERSION = "aboard.managed-runtime/1"
MANAGED_RUNTIME_ID_RE = re.compile(r"^[a-z][a-z0-9-]{1,63}$")
MANAGED_RUNTIME_SAFE_REL_RE = re.compile(r"^[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*$")
MANAGED_RUNTIME_ENV_NAME_RE = re.compile(r"^[A-Z][A-Z0-9_]{1,63}$")
MANAGED_RUNTIME_HEADER_RE = re.compile(r"^[A-Za-z][A-Za-z0-9-]{0,63}$")
MANAGED_RUNTIME_HEALTH_PATH_RE = re.compile(r"^/[A-Za-z0-9._/?=&-]{0,127}$")
MANAGED_RUNTIME_ARCHIVE_KINDS = {"raw_binary", "zip", "tar.gz"}
MANAGED_RUNTIME_PROTOCOLS = {"http", "rpc"}
SKILL_DOC_REL = "skills/aboard-plugin-author/SKILL.md"
SKILL_MANAGED_BEGIN = "<!-- BEGIN:ABOARD_PLUGIN_AUTHOR_MANAGED -->"
SKILL_MANAGED_END = "<!-- END:ABOARD_PLUGIN_AUTHOR_MANAGED -->"
CUSTOM_MARKET_MAX_ITEMS = 256
CUSTOM_MARKET_MAX_PLATFORMS = 5


class GuardError(RuntimeError):
    """Raised when any static, reproducible-build, or drift guard fails."""


def require(condition: bool, message: str) -> None:
    if not condition:
        raise GuardError(message)


def parse_changelog(changelog_text: str, current_version: str, rel: str) -> list[dict]:
    entries: list[dict] = []
    seen_versions: set[str] = set()
    current: dict | None = None
    for line_no, raw_line in enumerate(changelog_text.splitlines(), start=1):
        line = raw_line.strip()
        # A broken release header must not attach its notes to the previous release.
        if CHANGELOG_CANDIDATE_PATTERN.match(line):
            heading = CHANGELOG_HEADING_PATTERN.fullmatch(line)
            if heading is None:
                raise GuardError(f"{rel}: invalid CHANGELOG heading on line {line_no}, expected '## [x.y.z] - YYYY-MM-DD'")
            ver, release_date = heading.group(1).strip(), heading.group(2)
            require(SEMVER_PATTERN.fullmatch(ver) is not None, f"{rel}: invalid CHANGELOG version heading {ver!r} on line {line_no}")
            try:
                date.fromisoformat(release_date)
            except ValueError as exc:
                raise GuardError(f"{rel}: invalid CHANGELOG release date {release_date!r} on line {line_no}") from exc
            require(ver not in seen_versions, f"{rel}: duplicate CHANGELOG version {ver!r}")
            seen_versions.add(ver)
            require(len(entries) < 16, f"{rel}: CHANGELOG exceeds maximum 16 version entries")
            current = {"version": ver, "date": release_date, "notes": []}
            entries.append(current)
            continue
        if current is None:
            continue
        if line.startswith(("- ", "* ")):
            note = line[2:].strip()
            require(
                1 <= len(note) <= 512 and len(note.encode("utf-8")) <= 2048,
                f"{rel}: CHANGELOG note for {current['version']} must be 1..512 chars / <=2048 UTF-8 bytes",
            )
            require(len(current["notes"]) < 8, f"{rel}: CHANGELOG version {current['version']} exceeds 8 notes")
            current["notes"].append(note)
    require(len(entries) >= 1, f"{rel}: CHANGELOG.md must contain at least one '## [x.y.z] - YYYY-MM-DD' release entry")
    require(
        entries[0]["version"] == current_version,
        f"{rel}: top CHANGELOG.md release [{entries[0]['version']}] must match manifest version [{current_version}]",
    )
    return entries


def sha256_bytes(data: bytes) -> str:
    return sha256(data).hexdigest()


def read_json(path: Path) -> dict | list:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except Exception as exc:
        raise GuardError(f"invalid JSON in {path}: {exc}") from exc


def format_json(value: dict | list) -> str:
    return json.dumps(value, ensure_ascii=False, indent=2) + "\n"


def check_regular_file(path: Path, repo_root: Path) -> None:
    require(path.exists(), f"missing required file: {path.relative_to(repo_root).as_posix()}")
    info = path.lstat()
    is_reparse = bool(getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))
    require(stat.S_ISREG(info.st_mode) and not is_reparse, f"non-regular or linked file forbidden: {path}")


def discover_plugins(repo_root: Path = REPO_ROOT) -> list[Path]:
    plugins_dir = repo_root / "plugins"
    require(plugins_dir.is_dir(), "missing plugins/ directory")
    found: list[Path] = []
    for domain_dir in sorted(plugins_dir.iterdir()):
        if not domain_dir.is_dir() or domain_dir.name.startswith("."):
            continue
        for slug_dir in sorted(domain_dir.iterdir()):
            if slug_dir.is_dir() and not slug_dir.name.startswith("."):
                found.append(slug_dir)
    require(len(found) > 0, "no plugin directories found under plugins/<domain>/<slug>")
    return found


def load_sdk_locks(repo_root: Path = REPO_ROOT) -> dict[str, dict]:
    lock_path = repo_root / "sdk/sdk-locks.json"
    check_regular_file(lock_path, repo_root)
    doc = read_json(lock_path)
    require(isinstance(doc, dict) and doc.get("version") == 1 and isinstance(doc.get("sdks"), dict), "invalid sdk-locks.json")
    sdks: dict[str, dict] = {}
    for key, item in doc["sdks"].items():
        require(
            isinstance(item, dict)
            and set(item.keys()) == {"module", "version", "archive", "sha256", "size"}
            and DIGEST_PATTERN.fullmatch(str(item["sha256"])),
            f"invalid SDK lock entry: {key}",
        )
        archive_path = repo_root / item["archive"]
        check_regular_file(archive_path, repo_root)
        raw = archive_path.read_bytes()
        require(len(raw) == item["size"], f"SDK size mismatch for {key}: got {len(raw)}, expected {item['size']}")
        require(sha256_bytes(raw) == item["sha256"], f"SDK SHA-256 mismatch for {key}: {item['archive']}")
        sdks[key] = {**item, "bytes": raw, "path": archive_path}
    require("platform" in sdks, "sdk-locks.json must lock the 'platform' SDK")
    return sdks


def validate_repo_independence(repo_root: Path = REPO_ROOT) -> dict[str, dict]:
    """Guard 1: Ensure zero sibling-repo links, local replaces, or private Host imports, and verify SDK locks."""
    sdks = load_sdk_locks(repo_root)
    scan_roots = [repo_root / "plugins", repo_root / "templates", repo_root / "packs"]
    forbidden_tokens = (
        "../aboard-host",
        "..\\aboard-host",
        "../aboard-workbench",
        "..\\aboard-workbench",
        "github.com/abworks-dev/aboard-host/internal/",
    )
    for base in scan_roots:
        if not base.exists():
            continue
        for item in sorted(base.rglob("*")):
            info = item.lstat()
            is_reparse = bool(getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))
            require(not stat.S_ISLNK(info.st_mode) and not is_reparse, f"symlink/reparse point forbidden: {item}")
            if not item.is_file():
                continue
            if item.suffix in (".go", ".mod", ".sum", ".json", ".md", ".py"):
                content = item.read_text(encoding="utf-8")
                for token in forbidden_tokens:
                    require(token not in content, f"forbidden host/sibling reference {token!r} in {item.relative_to(repo_root)}")
            if item.name == "go.mod":
                for line in item.read_text(encoding="utf-8").splitlines():
                    stripped = line.strip()
                    require(
                        not stripped.startswith(("replace ", "replace(", "exclude ", "exclude(", "toolchain ")),
                        f"go.mod override directive forbidden in {item.relative_to(repo_root)}: {stripped}",
                    )
    return sdks


def _validate_connector_topic_pattern(pattern: object, rel: str) -> None:
    require(
        isinstance(pattern, str) and 1 <= len(pattern) <= 96,
        f"{rel}: connectorDaemon.declaredTopics entry must be a string of 1..96 chars",
    )
    matched_prefix = ""
    for prefix in CONNECTOR_TOPIC_ALLOWED_PREFIXES:
        if pattern.startswith(prefix):
            matched_prefix = prefix
            break
    require(
        bool(matched_prefix),
        f"{rel}: connectorDaemon topic pattern {pattern!r} must stay under connector.message.* or plugin.custom.*",
    )
    rest = pattern[len(matched_prefix):]
    if rest == "*":
        return
    require(
        bool(rest) and "*" not in rest,
        f"{rel}: invalid connectorDaemon topic wildcard in {pattern!r}",
    )
    segments = rest.split(".")
    require(len(segments) <= 3, f"{rel}: connectorDaemon topic {pattern!r} exceeds 3 subtopic segments")
    for seg in segments:
        require(
            CONNECTOR_TOPIC_SEGMENT_RE.fullmatch(seg) is not None,
            f"{rel}: invalid connectorDaemon topic segment {seg!r} in {pattern!r}",
        )


def _validate_connector_daemon_manifest(manifest: dict, has_daemon_domain: bool, rel: str) -> None:
    if not has_daemon_domain:
        require(
            "connectorDaemon" not in manifest,
            f"{rel}: manifest.connectorDaemon is forbidden without an aboard.connector-daemon/1 domain",
        )
        return
    require(
        isinstance(manifest.get("connectorDaemon"), dict),
        f"{rel}: manifest declares aboard.connector-daemon/1 and must provide a connectorDaemon object",
    )
    cd = manifest["connectorDaemon"]
    allowed_cd_keys = {
        "heartbeatIntervalMs",
        "maxEventBytes",
        "maxEventsPerMinute",
        "declaredTopics",
        "requiredSecretKeys",
        "supportsActionDispatch",
    }
    require(
        set(cd.keys()) <= allowed_cd_keys,
        f"{rel}: unknown manifest.connectorDaemon keys: {sorted(set(cd.keys()) - allowed_cd_keys)}",
    )
    if "heartbeatIntervalMs" in cd:
        hb = cd["heartbeatIntervalMs"]
        require(
            isinstance(hb, int) and not isinstance(hb, bool) and 5000 <= hb <= 60000,
            f"{rel}: manifest.connectorDaemon.heartbeatIntervalMs must be an integer in [5000, 60000]",
        )
    if "maxEventBytes" in cd:
        meb = cd["maxEventBytes"]
        require(
            isinstance(meb, int) and not isinstance(meb, bool) and 4096 <= meb <= 32768,
            f"{rel}: manifest.connectorDaemon.maxEventBytes must be an integer in [4096, 32768]",
        )
    if "maxEventsPerMinute" in cd:
        mepm = cd["maxEventsPerMinute"]
        require(
            isinstance(mepm, int) and not isinstance(mepm, bool) and 1 <= mepm <= 300,
            f"{rel}: manifest.connectorDaemon.maxEventsPerMinute must be an integer in [1, 300]",
        )
    topics = cd.get("declaredTopics")
    require(
        isinstance(topics, list) and 1 <= len(topics) <= 16 and len(set(topics)) == len(topics),
        f"{rel}: manifest.connectorDaemon.declaredTopics must contain 1..16 unique topic patterns",
    )
    for topic in topics:
        _validate_connector_topic_pattern(topic, rel)
    if "requiredSecretKeys" in cd:
        keys = cd["requiredSecretKeys"]
        require(
            isinstance(keys, list) and len(keys) <= 8 and len(set(keys)) == len(keys),
            f"{rel}: manifest.connectorDaemon.requiredSecretKeys must contain 0..8 unique key names",
        )
        for key in keys:
            require(
                isinstance(key, str) and CONNECTOR_SECRET_KEY_RE.fullmatch(key) is not None,
                f"{rel}: invalid manifest.connectorDaemon.requiredSecretKeys entry {key!r}",
            )
    if "supportsActionDispatch" in cd:
        require(
            isinstance(cd["supportsActionDispatch"], bool),
            f"{rel}: manifest.connectorDaemon.supportsActionDispatch must be a boolean",
        )


def validate_plugin_sdk_locks(records: list[dict], sdks: dict[str, dict]) -> None:
    """Verify every SDK declared in plugin build.sdks is locked in sdk/sdk-locks.json and connector plugins pin the locked connector SDK."""
    for rec in records:
        rel = rec["rel"]
        req_sdks = rec["build"].get("sdks", [])
        for key in req_sdks:
            require(
                key in sdks,
                f"{rel}: build.sdks references unlocked SDK key {key!r} (available: {sorted(sdks)})",
            )
        uses_connector_domain = any(
            c in (CONNECTOR_DAEMON_CONTRACT, CONNECTOR_WEBHOOK_CONTRACT) for c in rec["contracts"]
        )
        if uses_connector_domain or "connector" in req_sdks:
            require("connector" in req_sdks, f"{rel}: connector plugin must declare 'connector' in build.sdks")
            require("connector" in sdks, f"{rel}: sdk/sdk-locks.json must lock the 'connector' SDK")
            conn_sdk = sdks["connector"]
            require(
                conn_sdk["version"] in ALLOWED_CONNECTOR_SDKS,
                f"{rel}: locked connector SDK version {conn_sdk['version']!r} not in {list(ALLOWED_CONNECTOR_SDKS)}",
            )
            gomod_text = (rec["dir"] / "go.mod").read_text(encoding="utf-8")
            allowed_reqs = [f"{conn_sdk['module']} {v}" for v in ALLOWED_CONNECTOR_SDKS]
            require(
                any(req in gomod_text for req in allowed_reqs),
                f"{rel}/go.mod must pin locked connector SDK {conn_sdk['module']} ({'/'.join(ALLOWED_CONNECTOR_SDKS)})",
            )
        uses_workflow_provider = WORKFLOW_PROVIDER_CONTRACT in rec["contracts"]
        if uses_workflow_provider or "workflow-provider" in req_sdks:
            require(
                "workflow-provider" in req_sdks,
                f"{rel}: workflow provider plugin must declare 'workflow-provider' in build.sdks",
            )
            require(
                "workflow-provider" in sdks,
                f"{rel}: sdk/sdk-locks.json must lock the 'workflow-provider' SDK",
            )
            wp_sdk = sdks["workflow-provider"]
            require(
                wp_sdk["version"] in ALLOWED_WORKFLOW_PROVIDER_SDKS,
                f"{rel}: locked workflow-provider SDK version {wp_sdk['version']!r} not in {list(ALLOWED_WORKFLOW_PROVIDER_SDKS)}",
            )
            gomod_text = (rec["dir"] / "go.mod").read_text(encoding="utf-8")
            allowed_wp_reqs = [f"{wp_sdk['module']} {v}" for v in ALLOWED_WORKFLOW_PROVIDER_SDKS]
            require(
                any(req in gomod_text for req in allowed_wp_reqs),
                f"{rel}/go.mod must pin locked workflow-provider SDK {wp_sdk['module']} ({'/'.join(ALLOWED_WORKFLOW_PROVIDER_SDKS)})",
            )
        uses_knowledge_provider = KNOWLEDGE_PROVIDER_CONTRACT in rec["contracts"]
        if uses_knowledge_provider or "knowledge-provider" in req_sdks:
            require(
                "knowledge-provider" in req_sdks,
                f"{rel}: knowledge provider plugin must declare 'knowledge-provider' in build.sdks",
            )
            require(
                "knowledge-provider" in sdks,
                f"{rel}: sdk/sdk-locks.json must lock the 'knowledge-provider' SDK",
            )
            kp_sdk = sdks["knowledge-provider"]
            require(
                kp_sdk["version"] in ALLOWED_KNOWLEDGE_PROVIDER_SDKS,
                f"{rel}: locked knowledge-provider SDK version {kp_sdk['version']!r} not in {list(ALLOWED_KNOWLEDGE_PROVIDER_SDKS)}",
            )
            gomod_text = (rec["dir"] / "go.mod").read_text(encoding="utf-8")
            allowed_kp_reqs = [f"{kp_sdk['module']} {v}" for v in ALLOWED_KNOWLEDGE_PROVIDER_SDKS]
            require(
                any(req in gomod_text for req in allowed_kp_reqs),
                f"{rel}/go.mod must pin locked knowledge-provider SDK {kp_sdk['module']} ({'/'.join(ALLOWED_KNOWLEDGE_PROVIDER_SDKS)})",
            )


def _detect_host_platform() -> str:
    sys_name = py_platform.system().lower()
    machine = py_platform.machine().lower()
    if sys_name.startswith("win"):
        goos = "windows"
    elif sys_name == "darwin":
        goos = "darwin"
    elif sys_name == "linux":
        goos = "linux"
    else:
        raise GuardError(f"unsupported host OS {sys_name!r}; pass --platform explicitly")
    if machine in ("amd64", "x86_64", "x64"):
        goarch = "amd64"
    elif machine in ("arm64", "aarch64"):
        goarch = "arm64"
    else:
        raise GuardError(f"unsupported host architecture {machine!r}; pass --platform explicitly")
    plat = f"{goos}-{goarch}"
    require(plat in PLATFORMS, f"unsupported host platform {plat!r}")
    return plat


def _validate_upstream_watch(meta: dict, rel: str) -> dict | None:
    if "upstreamWatch" not in meta:
        return None
    uw = meta["upstreamWatch"]
    require(isinstance(uw, dict), f"{rel}: plugin.meta.json upstreamWatch must be an object")
    unknown = set(uw.keys()) - ALLOWED_UPSTREAM_WATCH_KEYS
    require(not unknown, f"{rel}: unknown plugin.meta.json upstreamWatch keys: {sorted(unknown)}")
    for req_key in ("sourceUrl", "upstreamLicense", "pinnedVersion", "schedule"):
        val = uw.get(req_key)
        require(isinstance(val, str) and bool(val.strip()), f"{rel}: upstreamWatch.{req_key} must be a non-empty string")
    source_url = uw["sourceUrl"].strip()
    require(
        source_url.startswith("https://") and len(source_url) <= 2048 and not any(ch.isspace() for ch in source_url),
        f"{rel}: upstreamWatch.sourceUrl must be a valid https:// URL without whitespace",
    )
    upstream_lic = uw["upstreamLicense"].strip()
    require(1 <= len(upstream_lic) <= 160, f"{rel}: upstreamWatch.upstreamLicense must be 1..160 chars")
    pinned_ver = uw["pinnedVersion"].strip()
    require(1 <= len(pinned_ver) <= 128, f"{rel}: upstreamWatch.pinnedVersion must be 1..128 chars")
    schedule = uw["schedule"].strip()
    require(
        schedule in ALLOWED_UPSTREAM_WATCH_SCHEDULES,
        f"{rel}: upstreamWatch.schedule {schedule!r} must be one of {sorted(ALLOWED_UPSTREAM_WATCH_SCHEDULES)}",
    )
    if "watchEnabled" in uw:
        require(isinstance(uw["watchEnabled"], bool), f"{rel}: upstreamWatch.watchEnabled must be a boolean")
    if "apiSpecRef" in uw:
        api_ref = uw["apiSpecRef"]
        require(isinstance(api_ref, str) and 1 <= len(api_ref.strip()) <= 256, f"{rel}: upstreamWatch.apiSpecRef must be 1..256 chars")
    if "lastCheckedAt" in uw:
        checked = uw["lastCheckedAt"]
        require(isinstance(checked, str) and 1 <= len(checked.strip()) <= 64, f"{rel}: upstreamWatch.lastCheckedAt must be a non-empty string")
    if "notes" in uw:
        notes = uw["notes"]
        require(isinstance(notes, str) and 1 <= len(notes.strip()) <= 512, f"{rel}: upstreamWatch.notes must be 1..512 chars")
    return uw


def _check_safe_rel_path(val: object, ctx: str) -> str:
    require(isinstance(val, str) and 1 <= len(val) <= 256, f"{ctx}: must be 1..256 char relative path")
    require(MANAGED_RUNTIME_SAFE_REL_RE.fullmatch(val) is not None and ".." not in val.split("/"), f"{ctx}: unsafe relative path {val!r}")
    return val


def _validate_managed_runtime(meta: dict, rel: str) -> dict | None:
    """Validate optional plugin.meta.json#managedRuntime 1:1 against Host contracts/managed-runtime-v1.json."""
    if "managedRuntime" not in meta:
        return None
    mr = meta["managedRuntime"]
    require(isinstance(mr, dict), f"{rel}: plugin.meta.json managedRuntime must be an object")
    required_top = {
        "schemaVersion",
        "runtimeId",
        "displayName",
        "upstreamLicense",
        "pinnedArtifacts",
        "isolationProfile",
        "loopbackBinding",
        "healthProbe",
        "backupSpec",
    }
    allowed_top = required_top | {"upstreamVersion"}
    require(set(mr.keys()) >= required_top and set(mr.keys()) <= allowed_top, f"{rel}: invalid managedRuntime keys {sorted(mr.keys())}")
    require(mr["schemaVersion"] == MANAGED_RUNTIME_SCHEMA_VERSION, f"{rel}: managedRuntime.schemaVersion must be {MANAGED_RUNTIME_SCHEMA_VERSION!r}")
    require(isinstance(mr["runtimeId"], str) and MANAGED_RUNTIME_ID_RE.fullmatch(mr["runtimeId"]) is not None, f"{rel}: invalid managedRuntime.runtimeId")
    require(isinstance(mr["displayName"], str) and 1 <= len(mr["displayName"].strip()) <= 128, f"{rel}: invalid managedRuntime.displayName")
    require(isinstance(mr["upstreamLicense"], str) and 1 <= len(mr["upstreamLicense"].strip()) <= 128, f"{rel}: invalid managedRuntime.upstreamLicense")
    if "upstreamVersion" in mr:
        require(isinstance(mr["upstreamVersion"], str) and 1 <= len(mr["upstreamVersion"].strip()) <= 64, f"{rel}: invalid managedRuntime.upstreamVersion")

    # pinnedArtifacts
    arts = mr["pinnedArtifacts"]
    require(isinstance(arts, list) and 1 <= len(arts) <= 5, f"{rel}: managedRuntime.pinnedArtifacts must contain 1..5 entries")
    seen_plats: set[str] = set()
    req_art_keys = {"platform", "url", "sha256", "size", "executableRelPath", "archiveKind"}
    for idx, art in enumerate(arts):
        actx = f"{rel}: managedRuntime.pinnedArtifacts[{idx}]"
        require(isinstance(art, dict) and set(art.keys()) == req_art_keys, f"{actx}: keys must equal {sorted(req_art_keys)}")
        plat = art["platform"]
        require(isinstance(plat, str) and plat in PLATFORMS and plat not in seen_plats, f"{actx}: invalid or duplicate platform {plat!r}")
        seen_plats.add(plat)
        url_val = art["url"]
        require(
            isinstance(url_val, str) and url_val.startswith("https://") and 10 <= len(url_val) <= 512 and not any(ch.isspace() for ch in url_val),
            f"{actx}: url must be valid https:// URL",
        )
        require(isinstance(art["sha256"], str) and DIGEST_PATTERN.fullmatch(art["sha256"]) is not None, f"{actx}: invalid sha256")
        sz = art["size"]
        require(isinstance(sz, int) and not isinstance(sz, bool) and 1 <= sz <= 536870912, f"{actx}: size must be int in [1, 536870912]")
        _check_safe_rel_path(art["executableRelPath"], f"{actx}.executableRelPath")
        require(art["archiveKind"] in MANAGED_RUNTIME_ARCHIVE_KINDS, f"{actx}: invalid archiveKind {art['archiveKind']!r}")

    # isolationProfile
    iso = mr["isolationProfile"]
    req_iso = {"maxMemoryMiB", "maxDiskMiB", "privateDirMode", "stripEnvironment", "allowOutboundNetwork"}
    allowed_iso = req_iso | {"argsTemplate", "envTemplate"}
    require(isinstance(iso, dict) and set(iso.keys()) >= req_iso and set(iso.keys()) <= allowed_iso, f"{rel}: invalid managedRuntime.isolationProfile keys")
    require(isinstance(iso["maxMemoryMiB"], int) and not isinstance(iso["maxMemoryMiB"], bool) and 32 <= iso["maxMemoryMiB"] <= 16384, f"{rel}: maxMemoryMiB out of [32, 16384]")
    require(isinstance(iso["maxDiskMiB"], int) and not isinstance(iso["maxDiskMiB"], bool) and 16 <= iso["maxDiskMiB"] <= 102400, f"{rel}: maxDiskMiB out of [16, 102400]")
    require(iso["privateDirMode"] == "0700", f"{rel}: managedRuntime.isolationProfile.privateDirMode must be '0700'")
    require(iso["stripEnvironment"] is True, f"{rel}: managedRuntime.isolationProfile.stripEnvironment must be true")
    require(isinstance(iso["allowOutboundNetwork"], bool), f"{rel}: managedRuntime.isolationProfile.allowOutboundNetwork must be boolean")
    if "argsTemplate" in iso:
        args_t = iso["argsTemplate"]
        require(isinstance(args_t, list) and len(args_t) <= 32 and all(isinstance(a, str) and 1 <= len(a) <= 256 for a in args_t), f"{rel}: invalid argsTemplate")
    if "envTemplate" in iso:
        env_t = iso["envTemplate"]
        require(isinstance(env_t, dict) and len(env_t) <= 16, f"{rel}: invalid envTemplate")
        for ek, ev in env_t.items():
            require(isinstance(ek, str) and MANAGED_RUNTIME_ENV_NAME_RE.fullmatch(ek) is not None and isinstance(ev, str) and 1 <= len(ev) <= 256, f"{rel}: invalid envTemplate entry {ek!r}")

    # loopbackBinding
    lb = mr["loopbackBinding"]
    req_lb = {"bindHost", "tokenHeader", "protocol"}
    allowed_lb = req_lb | {"hostEnvVar", "portEnvVar", "tokenEnvVar"}
    require(isinstance(lb, dict) and set(lb.keys()) >= req_lb and set(lb.keys()) <= allowed_lb, f"{rel}: invalid managedRuntime.loopbackBinding keys")
    require(lb["bindHost"] == "127.0.0.1", f"{rel}: managedRuntime.loopbackBinding.bindHost must be '127.0.0.1'")
    require(isinstance(lb["tokenHeader"], str) and MANAGED_RUNTIME_HEADER_RE.fullmatch(lb["tokenHeader"]) is not None, f"{rel}: invalid loopbackBinding.tokenHeader")
    require(lb["protocol"] in MANAGED_RUNTIME_PROTOCOLS, f"{rel}: invalid loopbackBinding.protocol")
    for ek in ("hostEnvVar", "portEnvVar", "tokenEnvVar"):
        if ek in lb:
            require(isinstance(lb[ek], str) and MANAGED_RUNTIME_ENV_NAME_RE.fullmatch(lb[ek]) is not None, f"{rel}: invalid loopbackBinding.{ek}")

    # healthProbe
    hp = mr["healthProbe"]
    req_hp = {"path", "timeoutMs", "intervalMs"}
    allowed_hp = req_hp | {"startupTimeoutMs"}
    require(isinstance(hp, dict) and set(hp.keys()) >= req_hp and set(hp.keys()) <= allowed_hp, f"{rel}: invalid managedRuntime.healthProbe keys")
    require(isinstance(hp["path"], str) and MANAGED_RUNTIME_HEALTH_PATH_RE.fullmatch(hp["path"]) is not None, f"{rel}: invalid healthProbe.path")
    require(isinstance(hp["timeoutMs"], int) and not isinstance(hp["timeoutMs"], bool) and 200 <= hp["timeoutMs"] <= 30000, f"{rel}: invalid healthProbe.timeoutMs")
    require(isinstance(hp["intervalMs"], int) and not isinstance(hp["intervalMs"], bool) and 500 <= hp["intervalMs"] <= 300000, f"{rel}: invalid healthProbe.intervalMs")
    if "startupTimeoutMs" in hp:
        require(isinstance(hp["startupTimeoutMs"], int) and not isinstance(hp["startupTimeoutMs"], bool) and 500 <= hp["startupTimeoutMs"] <= 60000, f"{rel}: invalid healthProbe.startupTimeoutMs")

    # backupSpec
    bs = mr["backupSpec"]
    req_bs = {"includeSubpaths", "stopBeforeBackup"}
    allowed_bs = req_bs | {"maxBackupMiB"}
    require(isinstance(bs, dict) and set(bs.keys()) >= req_bs and set(bs.keys()) <= allowed_bs, f"{rel}: invalid managedRuntime.backupSpec keys")
    subpaths = bs["includeSubpaths"]
    require(isinstance(subpaths, list) and 1 <= len(subpaths) <= 16 and len(set(subpaths)) == len(subpaths), f"{rel}: invalid backupSpec.includeSubpaths")
    for idx, sp in enumerate(subpaths):
        _check_safe_rel_path(sp, f"{rel}: managedRuntime.backupSpec.includeSubpaths[{idx}]")
    require(bs["stopBeforeBackup"] is True, f"{rel}: managedRuntime.backupSpec.stopBeforeBackup must be true")
    if "maxBackupMiB" in bs:
        require(isinstance(bs["maxBackupMiB"], int) and not isinstance(bs["maxBackupMiB"], bool) and 1 <= bs["maxBackupMiB"] <= 10240, f"{rel}: invalid backupSpec.maxBackupMiB")
    return mr


def render_managed_skill_matrix(sdks: dict[str, dict]) -> str:
    """Render deterministic managed SDK & contract tables for skills/aboard-plugin-author/SKILL.md."""
    plat_sdk = sdks["platform"]
    sdk_rows = [
        "| SDK Key | Module | Locked Version | Archive SHA-256 (前 16 位) |",
        "| --- | --- | --- | --- |",
    ]
    for key in sorted(sdks.keys()):
        item = sdks[key]
        sdk_rows.append(
            f"| `{key}` | `{item['module']}` | `{item['version']}` | `{item['sha256'][:16]}...` |"
        )

    def _sdk_ref(key: str, fallback: str) -> str:
        if key in sdks:
            mod_short = sdks[key]["module"].removeprefix("github.com/abworks-dev/aboard-host/")
            return f"`{mod_short}@{sdks[key]['version']}`"
        return f"`{fallback}`"

    contract_rows = [
        "| 能力域 (`domains[].id`) | 契约 (`domains[].contract`) | 对应公开 SDK |",
        "| --- | --- | --- |",
        f"| `knowledge.{{source,index,retrieval,embedding,chunker,rerank}}` | `aboard.knowledge-runtime/1` | {_sdk_ref('knowledge', 'pluginsdk/knowledge')} |",
        f"| `knowledge.provider` | `aboard.knowledge-provider/1` | {_sdk_ref('knowledge-provider', 'pluginsdk/knowledgeprovider')} + {_sdk_ref('platform', 'pluginsdk/v2')} |",
        f"| `workflow.provider` | `aboard.workflow-provider/1` | {_sdk_ref('workflow-provider', 'pluginsdk/workflowprovider')} + {_sdk_ref('platform', 'pluginsdk/v2')} |",
        f"| `agent.runtime` | `aboard.agent-runtime/1` | {_sdk_ref('agent', 'pluginsdk/agent')} |",
        f"| `notification.channel`（须声明 `scope`：`console` / `workspace` / `both`） | `aboard.notification-channel/1` | {_sdk_ref('notification', 'pluginsdk/notification')} |",
        f"| `workspace.builder`（仅 `console`） | `aboard.workspace-builder/1` | {_sdk_ref('builder', 'pluginsdk/builder')} |",
        f"| `connector.daemon` / `connector.webhook` | `aboard.connector-daemon/1` / `aboard.connector-webhook/1` | {_sdk_ref('connector', 'pluginsdk/connector (按锁接收)')} + {_sdk_ref('platform', 'pluginsdk/v2')} |",
        f"| 自定义动作 (`actions[]`，涵盖 `business`、`workflow-integration` 与工具类 `knowledge-capability`) | `aboard.tool/2` | {_sdk_ref('platform', 'pluginsdk/v2')} |",
    ]
    return "\n".join(
        [
            SKILL_MANAGED_BEGIN,
            f"<!-- Generated by tools/plugin_ctl.py sync-skill; platform={plat_sdk['version']} sha256={plat_sdk['sha256']} -->",
            "",
            f"当前锁定平台 SDK：`{plat_sdk['module']}@{plat_sdk['version']}`（SHA-256：`{plat_sdk['sha256']}`）。",
            "",
            "### 已锁定 SDK 清单 (`sdk/sdk-locks.json`)",
            "",
            *sdk_rows,
            "",
            "### 标准能力域与契约矩阵",
            "",
            *contract_rows,
            "",
            SKILL_MANAGED_END,
        ]
    )


def render_skill_doc(sdks: dict[str, dict]) -> str:
    """Render the complete single-source-of-truth skills/aboard-plugin-author/SKILL.md document."""
    plat_ver = sdks["platform"]["version"]
    managed_block = render_managed_skill_matrix(sdks)
    return (
        "---\n"
        "name: aboard-plugin-author\n"
        "description: Author, package, diff, and verify standalone Aboard v2 plugins (aboard.plugin.v2) using locked public pluginsdk archives without touching private Host or Workbench internals.\n"
        "---\n\n"
        "# Aboard v2 插件作者指南 (`aboard.plugin.v2`)\n\n"
        "在开发、改造或维护任何 Aboard 插件时遵循以下工程规范（本文档受 `python -B tools/plugin_ctl.py sync-skill` 与 `check --verify-skill` 零漂移守卫保护）：\n\n"
        "## 1. 架构与安全铁律\n\n"
        "1. **只依赖公开锁定 SDK**：严禁引用 `aboard-host` 或 `aboard-workbench` 的内部包（`internal/...`）、本地路径 `replace` 或符号链接。所有协议与打包工具均来自 `sdk/sdk-locks.json` 中按 SHA-256 锁定的公开导出归档，当前默认平台锁为 `"
        + plat_ver
        + "`。\n"
        "2. **官方五平台受控进程边界**：插件编译为无 CGO（`CGO_ENABLED=0`）静态原生可执行文件，离线复现构建固定 `GOPROXY=off -mod=readonly -trimpath -buildvcs=false`：\n"
        "   - `windows-amd64`（可执行文件名 `worker.exe`）\n"
        "   - `linux-amd64`、`linux-arm64`（可执行文件名 `worker`）\n"
        "   - `darwin-arm64`（Apple Silicon，可执行文件名 `worker`）\n"
        "   - `darwin-amd64`（Intel macOS，可执行文件名 `worker`）\n"
        "   插件仅通过 `stdin` / `stdout` 与 Host 交换有界协议帧。严禁往 `stdout` 打印调试日志，严禁直连宿主 SQLite 数据库或自行决定工作区授权。\n"
        "3. **双文件职责分离**：\n"
        "   - `manifest.json`：声明运行态身份与安全边界（`format: \"aboard.plugin.v2\"`、`id`、`publisher`、`version`、`source`、SPDX `license`、`actions` 或 `domains`，以及可选 `maxFrameBytes`、`permissions`、`connectorDaemon`、`uiApp`）。省略空 `actions`，严禁硬编码 `platform`、`workerSha256` 或 `uiAppSha256`，统一交由 `aboard-sdk pack -platform <target>` 注入。\n"
        "   - `plugin.meta.json`：声明市场展示信息与构建配置（`title`、`summary`、`category`、`tags`、`platforms`、`build`、`compatibility`，以及可选 `upstreamWatch` 上游基线追踪配置；新交付的 `compatibility.platformSdk` 应与当前锁定版本 `"
        + plat_ver
        + "` 对齐）。\n"
        "4. **Clean-Room 许可证合规**：官方仓库插件源码与静态链接依赖须为宽松开源许可（Apache-2.0 / MIT / BSD-3-Clause）。对接 GPL/AGPL/SSPL/闭源外部系统时，仅通过公开 HTTP/API 协议适配，严禁复制或静态链接强传染许可证代码。\n\n"
        "## 2. `pluginsdk/v2` 扩展能力声明\n\n"
        "1. **嵌套结构化 Schema**：`actions[].input` 与 `actions[].output` 支持嵌套 `object`、`array`（须声明 `maxItems` 与 `items`）、`number`、`integer`、`string`（`maxLength`）、`boolean`；所有对象 Schema 必须闭合（`\"additionalProperties\": false`）。\n"
        "2. **协议帧容量 `maxFrameBytes`**：可选整数，合法范围为 `4096` 至 `33554432`（最高 `32 MiB`）。\n"
        "3. **最小权限声明 `permissions`**：显式声明运行期所需托管能力：\n"
        "   ```json\n"
        "   \"permissions\": {\n"
        "     \"storage\": [\"kv\", \"files\"],\n"
        "     \"network\": false,\n"
        "     \"declarativeData\": {\n"
        "       \"read\": true,\n"
        "       \"writeCas\": false,\n"
        "       \"mediaRead\": false\n"
        "     }\n"
        "   }\n"
        "   ```\n"
        "   - `storage`：仅允许 `\"kv\"` 与 `\"files\"`。\n"
        "   - `network`：布尔值，默认为 `false`；连接外部工作流/知识库服务时按需声明 `true`，并必须通过 SDK `egress` 守卫防御 SSRF 与凭据回显。\n"
        "   - `declarativeData`：声明式应用数据托管权限（`read` / `writeCas` / `mediaRead`），仅空间可用插件可声明，且须与空间最小绑定范围配合。\n"
        "4. **隔离式前端微应用面板 `uiApp`**：可选纯离线 HTML 看板（入口固定 `ui/index.html`，硬上限 `262144` 字节 / `256 KiB`，零外部 CDN，禁用 `<base>`/`<meta>`/`<iframe>`/`<object>`/`<embed>` 及敏感凭据/宿主存储引用）。\n"
        "5. **外部提供方契约（Priority A）**：\n"
        "   - `aboard.workflow-provider/1`：实现 `Describe`、`ValidateConnection`、`TestConnection`、`ListFlows`、`GetFlow`、`InvokeFlow`（及按需 `GetRun`/`CancelRun`），使用 `pluginsdk/workflowprovider` 与离线 `testkit` 合规套件。\n"
        "   - `aboard.knowledge-provider/1`：实现 `Describe`、`ValidateConnection`、`TestConnection`、`ListDatasets`、`GetDataset`、`ListDocuments`、`GetDocument`、`ListChunks`、`Retrieve`，强制 `egress` SSRF 防护、Route-A 密钥零回显及非 `host_verified` 引用信任等级声明。\n"
        "   - `aboard.connector-daemon/1` / `aboard.connector-webhook/1`：常驻后台连接器与入站验签 Webhook，须声明 `connectorDaemon` 限流与主题白名单（`connector.message.*` / `plugin.custom.*`）。\n"
        "6. **原生本地知识槽扩展（Priority C，`aboard.knowledge-runtime/1`）**：\n"
        "   - `knowledge.chunker`（`operation: \"chunk\"`）：基于 Host 提供的规范源文本执行确定性切片，返回精确 UTF-8 字节边界 `(startByte, endByte, headingPath, parentChunkId)`，严禁篡改源文本。\n"
        "   - `knowledge.rerank`（`operation: \"rerank\"`）：对 Host 提供的候选集执行离线词项/BM25+短语或经 `egress` 守卫保护的外部 Rerank 网关重排，仅返回唯一且不越界的 `(candidateIndex, score, rationale)`，严禁改写候选正文与来源坐标。\n"
        "   - 非分块派生索引（`format`: `wiki-v1` / `graph-v1` / `tree-v1`）：在 `PluginIndexArtifact.derivedProjection` 输出层级大纲、节点与交叉引用及 `host_verified` 字节锚点，并可配套纯离线只读 `uiApp` 阅读视图。\n\n"
        "## 3. 锁定 SDK 与标准能力域契约\n\n"
        + managed_block
        + "\n\n"
        "> 注：旧 `workflow.engine`（`pluginsdk/workflow`）与 `workflow.studio`（`pluginsdk/studio`）插件域已退役，工作流编排与执行内核内置于 Host `workflow/2`；外部工作流引擎接入请使用 `aboard.workflow-provider/1`，外部知识库接入请使用 `aboard.knowledge-provider/1`，一般动作工具请使用 `aboard.tool/2`。\n\n"
        "## 4. 插件工坊脚手架、权限差异与自定义市场工具链\n\n"
        "- 起步模板：参考 [起步说明](../../templates/plugin-starter/README.md) 与 `python -B tools/plugin_ctl.py test-template`。\n"
        "- 从 `PluginSpecIR/1` 生成 Clean-Room 脚手架（支持 `aboard.tool/2`、`aboard.workflow-provider/1`、`aboard.knowledge-provider/1`）：\n"
        "  ```bash\n"
        "  python -B tools/plugin_ctl.py scaffold --spec plugin-spec.ir.json --out ./work/my-plugin\n"
        "  ```\n"
        "- 单平台快速离线开发构建 + `testkit` 测试 + 权限披露报告（可附 `--base` 输出权限与 Schema 差异）：\n"
        "  ```bash\n"
        "  python -B tools/plugin_ctl.py dev-build --dir ./work/my-plugin --out ./dist/dev\n"
        "  ```\n"
        "- 权限升级与 Schema 兼容性对比（支持 `json`、`markdown`、`contract-v1` 输出）：\n"
        "  ```bash\n"
        "  python -B tools/inspect_plugin_permissions.py --diff base.zip head.zip --schema-compat --format markdown\n"
        "  ```\n"
        "- 自定义市场（`third-party-verified`）独立 Ed25519 签名与离线验签（与 Host `ABOARD-CUSTOM-MARKET/v1` 字节级兼容）：\n"
        "  ```bash\n"
        "  go -C tools/ledgersign run -mod=readonly . sign -domain custom-market -market market.json -private-key-file key.json -out market.json.sig\n"
        "  python -B tools/plugin_ctl.py verify-custom-market --market market.json --sig market.json.sig --pub-key <base64-ed25519-pub>\n"
        "  ```\n\n"
        "## 5. 官方仓库维护者守卫命令\n\n"
        "- 静态合规、SDK 锁、技能文档同步与零漂移守卫：`python -B tools/plugin_ctl.py check --verify-skill`（完整账本覆盖门禁追加 `--require-ledger`）\n"
        "- 同步技能文档受管区块：`python -B tools/plugin_ctl.py sync-skill`\n"
        "- 离线验证官方账本 Ed25519 签名：`python -B tools/plugin_ctl.py verify-ledger`\n"
        "- 依赖许可证审计与 SPDX SBOM：`python -B tools/plugin_ctl.py audit-licenses`\n"
        "- 五平台双缓存复建与探针：`python -B tools/plugin_ctl.py build --plugin <domain/slug> --out .data/logs/build-check`\n"
        "- 仓内模拟独立目录验证起步模板：`python -B tools/plugin_ctl.py test-template`\n"
        "- 自动汇聚更新 `market.json`：`python -B tools/plugin_ctl.py sync-market`\n"
    )


def validate_skill_sync(sdks: dict[str, dict], repo_root: Path = REPO_ROOT) -> None:
    """Verify skills/aboard-plugin-author/SKILL.md matches the locked SDK & contract matrix."""
    skill_path = repo_root / SKILL_DOC_REL
    check_regular_file(skill_path, repo_root)
    actual = skill_path.read_text(encoding="utf-8")
    expected_block = render_managed_skill_matrix(sdks)
    require(
        SKILL_MANAGED_BEGIN in actual and SKILL_MANAGED_END in actual,
        f"{SKILL_DOC_REL}: missing managed markers ({SKILL_MANAGED_BEGIN} .. {SKILL_MANAGED_END}); run `python -B tools/plugin_ctl.py sync-skill`",
    )
    start_idx = actual.index(SKILL_MANAGED_BEGIN)
    end_idx = actual.index(SKILL_MANAGED_END) + len(SKILL_MANAGED_END)
    current_block = actual[start_idx:end_idx]
    require(
        current_block == expected_block,
        f"{SKILL_DOC_REL}: managed SDK/contract block drifted from sdk/sdk-locks.json; run `python -B tools/plugin_ctl.py sync-skill`",
    )


def validate_custom_market_document(raw_catalog: bytes) -> dict:
    """Offline structural & anti-spoofing validator matching Host custommarket/fetch.go wireCustomMarketDoc."""
    require(0 < len(raw_catalog) <= (2 << 20), "custom market.json size must be in (0, 2 MiB]")
    require(not raw_catalog.startswith(b"\xef\xbb\xbf") and b"\x00" not in raw_catalog, "custom market.json must be clean UTF-8 without BOM/NUL")
    try:
        doc = json.loads(raw_catalog.decode("utf-8"))
    except Exception as exc:
        raise GuardError(f"invalid custom market JSON: {exc}") from exc
    require(isinstance(doc, dict), "custom market.json root must be a JSON object")
    allowed_doc_keys = {"version", "kind", "signature", "items"}
    unknown_doc = set(doc.keys()) - allowed_doc_keys
    require(not unknown_doc, f"custom market.json contains unknown root keys forbidden by Host: {sorted(unknown_doc)}")
    require(doc.get("version") == 2 and doc.get("kind") in ("", "plugins", None), "custom market.json must declare version=2 and kind='plugins'")
    items = doc.get("items")
    require(isinstance(items, list) and 1 <= len(items) <= CUSTOM_MARKET_MAX_ITEMS, f"custom market.json items must contain 1..{CUSTOM_MARKET_MAX_ITEMS} entries")

    allowed_item_keys = {
        "id",
        "title",
        "version",
        "format",
        "category",
        "tags",
        "domains",
        "contracts",
        "summary",
        "license",
        "homepage",
        "updatedAt",
        "platforms",
        "archives",
    }
    allowed_archive_keys = {"url", "sha256", "size"}

    seen_ids: set[str] = set()
    for idx, item in enumerate(items):
        ctx = f"custom market items[{idx}]"
        require(isinstance(item, dict), f"{ctx}: item must be an object")
        unknown_item = set(item.keys()) - allowed_item_keys
        require(not unknown_item, f"{ctx}: unknown wireCustomMarketItem keys forbidden by Host: {sorted(unknown_item)}")
        pid = str(item.get("id", "")).strip()
        version = str(item.get("version", "")).strip()
        title = str(item.get("title", "")).strip()
        lic = str(item.get("license", "")).strip()
        require(ID_PATTERN.fullmatch(pid) is not None and len(pid) <= 96, f"{ctx}: invalid plugin id {pid!r}")
        require(not pid.startswith("aboard."), f"{ctx}: custom market plugin id cannot spoof reserved official namespace 'aboard.*': {pid!r}")
        require(pid not in seen_ids, f"{ctx}: duplicate plugin id {pid!r}")
        seen_ids.add(pid)
        require(SEMVER_PATTERN.fullmatch(version) is not None, f"{ctx}: invalid semver {version!r}")
        require(1 <= len(title) <= 512, f"{ctx}: title must be 1..512 chars")
        require(1 <= len(lic) <= 256, f"{ctx}: license must be 1..256 chars")
        require(item.get("format", "aboard.plugin.v2") == "aboard.plugin.v2", f"{ctx}: format must be 'aboard.plugin.v2'")

        archives = item.get("archives")
        require(
            isinstance(archives, dict) and 1 <= len(archives) <= CUSTOM_MARKET_MAX_PLATFORMS,
            f"{ctx}: archives map must contain 1..{CUSTOM_MARKET_MAX_PLATFORMS} platform entries",
        )
        for plat_name, arch in archives.items():
            require(plat_name in PLATFORMS, f"{ctx}: unsupported archive platform {plat_name!r}")
            require(isinstance(arch, dict), f"{ctx}: archive {plat_name!r} entry must be an object")
            unknown_arch = set(arch.keys()) - allowed_archive_keys
            require(not unknown_arch, f"{ctx}: unknown archive keys for {plat_name!r}: {sorted(unknown_arch)}")
            dl_url = str(arch.get("url", "")).strip()
            require(dl_url.startswith("https://"), f"{ctx}: archive {plat_name!r} download URL must use https://")
            digest = str(arch.get("sha256", "")).strip()
            require(DIGEST_PATTERN.fullmatch(digest) is not None, f"{ctx}: archive {plat_name!r} sha256 must be 64-char lowercase hex")
            if "size" in arch:
                sz = arch["size"]
                require(isinstance(sz, int) and not isinstance(sz, bool) and 0 <= sz <= (64 << 20), f"{ctx}: invalid archive size for {plat_name!r}")

        raw_platforms = item.get("platforms")
        if raw_platforms is not None:
            require(
                isinstance(raw_platforms, list)
                and 1 <= len(raw_platforms) <= CUSTOM_MARKET_MAX_PLATFORMS
                and len(set(raw_platforms)) == len(raw_platforms)
                and all(isinstance(p, str) and p in PLATFORMS and p in archives for p in raw_platforms),
                f"{ctx}: platforms must be a list of 1..{CUSTOM_MARKET_MAX_PLATFORMS} unique supported platforms present in archives",
            )
    return doc


def load_and_validate_plugins(repo_root: Path = REPO_ROOT) -> list[dict]:
    """Guards 2 & 3: Validate plugin identities, capability contracts, metadata schemas, and SPDX licenses."""
    license_path = repo_root / "LICENSE"
    notice_path = repo_root / "NOTICE"
    third_party_path = repo_root / "THIRD_PARTY_NOTICES.txt"
    trademarks_path = repo_root / "TRADEMARKS.md"
    check_regular_file(license_path, repo_root)
    check_regular_file(notice_path, repo_root)
    check_regular_file(third_party_path, repo_root)
    check_regular_file(trademarks_path, repo_root)
    require("Apache License" in license_path.read_text(encoding="utf-8"), "root LICENSE must contain Apache-2.0 text")
    notice_text = notice_path.read_text(encoding="utf-8")
    third_party_text = third_party_path.read_text(encoding="utf-8")
    require(len(trademarks_path.read_text(encoding="utf-8").strip()) > 0, "root TRADEMARKS.md must not be empty")

    seen_ids: set[str] = set()
    records: list[dict] = []
    for pdir in discover_plugins(repo_root):
        rel = pdir.relative_to(repo_root).as_posix()
        parts = rel.split("/")
        require(len(parts) == 3 and parts[0] == "plugins", f"plugin must follow plugins/<domain>/<slug>: {rel}")
        for required_name in ("manifest.json", "plugin.meta.json", "README.md", "CHANGELOG.md", "go.mod"):
            check_regular_file(pdir / required_name, repo_root)

        manifest = read_json(pdir / "manifest.json")
        meta = read_json(pdir / "plugin.meta.json")
        require(isinstance(manifest, dict) and isinstance(meta, dict), f"manifest/meta must be objects in {rel}")

        allowed_manifest_keys = {
            "format",
            "id",
            "version",
            "publisher",
            "source",
            "license",
            "actions",
            "domains",
            "dependencies",
            "maxFrameBytes",
            "permissions",
            "connectorDaemon",
            "uiApp",
        }
        require(
            set(manifest.keys()) <= allowed_manifest_keys,
            f"{rel}/manifest.json must omit hardcoded platform/workerSha256/uiAppSha256 and unknown keys: {set(manifest.keys()) - allowed_manifest_keys}",
        )
        require(manifest.get("format") == "aboard.plugin.v2", f"{rel}: format must be aboard.plugin.v2")
        pid = str(manifest.get("id", ""))
        version = str(manifest.get("version", ""))
        publisher = str(manifest.get("publisher", ""))
        require(ID_PATTERN.fullmatch(pid) and len(pid) <= 96, f"{rel}: invalid plugin id {pid!r}")
        require(not pid.startswith("aboard.examples."), f"{rel}: synthetic example namespace forbidden in official plugins: {pid}")
        require(pid not in seen_ids, f"duplicate plugin id: {pid}")
        seen_ids.add(pid)
        require(publisher == "aboard" and pid.startswith("aboard."), f"{rel}: official plugin must use publisher 'aboard'")
        require(SEMVER_PATTERN.fullmatch(version), f"{rel}: invalid semver {version!r}")
        require(manifest.get("source") == OFFICIAL_SOURCE_PREFIX + rel, f"{rel}: manifest.source must equal {OFFICIAL_SOURCE_PREFIX + rel}")
        lic = str(manifest.get("license", ""))
        require(lic in ALLOWED_SPDX, f"{rel}: license {lic!r} must be an approved SPDX identifier ({sorted(ALLOWED_SPDX)})")

        if "actions" in manifest:
            require(isinstance(manifest["actions"], list) and len(manifest["actions"]) >= 1, f"{rel}: omit empty 'actions' array in domain-only manifest.json")
        domains = manifest.get("domains", [])
        actions = manifest.get("actions", [])
        require(len(domains) + len(actions) >= 1, f"{rel}: manifest must declare at least one action or domain")

        category = str(meta.get("category", ""))
        require(category in ALLOWED_CATEGORIES, f"{rel}: invalid category {category!r}")
        contracts: list[str] = []
        domain_ids: list[str] = []
        for dom in domains:
            require(isinstance(dom, dict), f"{rel}: invalid domain entry")
            dom_contract = dom.get("contract")
            if dom_contract == NOTIFICATION_CHANNEL_CONTRACT:
                require(
                    set(dom.keys()) == {"id", "label", "contract", "scope"},
                    f"{rel}: notification channel domain entry must declare exactly id, label, contract, and scope",
                )
                require(
                    dom.get("scope") in ALLOWED_DOMAIN_SCOPES,
                    f"{rel}: invalid notification channel domain scope {dom.get('scope')!r}",
                )
            elif dom_contract == WORKSPACE_BUILDER_CONTRACT:
                require(
                    set(dom.keys()) == {"id", "label", "contract", "scope"},
                    f"{rel}: workspace builder domain entry must declare exactly id, label, contract, and scope",
                )
                require(
                    dom.get("scope") == "console",
                    f"{rel}: invalid workspace builder domain scope {dom.get('scope')!r} (v1 requires 'console')",
                )
            else:
                require(set(dom.keys()) == {"id", "label", "contract"}, f"{rel}: invalid domain entry")
            require(ID_PATTERN.fullmatch(dom["id"]), f"{rel}: invalid domain id {dom['id']!r}")
            require(dom["contract"] in ALLOWED_CATEGORIES[category], f"{rel}: domain contract {dom['contract']!r} incompatible with category {category!r}")
            domain_ids.append(dom["id"])
            if dom["contract"] not in contracts:
                contracts.append(dom["contract"])
        if actions and "aboard.tool/2" not in contracts:
            contracts.append("aboard.tool/2")

        has_connector_daemon = any(d.get("contract") == CONNECTOR_DAEMON_CONTRACT for d in domains)
        _validate_connector_daemon_manifest(manifest, has_connector_daemon, rel)

        if "maxFrameBytes" in manifest:
            mfb = manifest["maxFrameBytes"]
            require(
                isinstance(mfb, int) and not isinstance(mfb, bool) and 4096 <= mfb <= (32 << 20),
                f"{rel}: manifest.maxFrameBytes must be an integer in [4096, 33554432]",
            )

        if "permissions" in manifest:
            perms = manifest["permissions"]
            require(
                isinstance(perms, dict) and set(perms.keys()) <= {"storage", "network", "declarativeData"},
                f"{rel}: invalid manifest.permissions",
            )
            if "storage" in perms:
                st = perms["storage"]
                require(
                    isinstance(st, list) and len(set(st)) == len(st) and all(x in ("kv", "files") for x in st),
                    f"{rel}: manifest.permissions.storage must contain unique values from ['kv', 'files']",
                )
            if "network" in perms:
                require(isinstance(perms["network"], bool), f"{rel}: manifest.permissions.network must be a boolean")
            if "declarativeData" in perms:
                dd = perms["declarativeData"]
                require(
                    isinstance(dd, dict) and set(dd.keys()) <= {"read", "writeCas", "mediaRead"},
                    f"{rel}: invalid manifest.permissions.declarativeData",
                )
                for flag_key, flag_val in dd.items():
                    require(
                        isinstance(flag_val, bool),
                        f"{rel}: manifest.permissions.declarativeData.{flag_key} must be a boolean",
                    )
                require(
                    any(dd.get(k) is True for k in ("read", "writeCas", "mediaRead")),
                    f"{rel}: manifest.permissions.declarativeData must enable at least one capability (read/writeCas/mediaRead)",
                )
                has_workspace_cap = any(
                    isinstance(a, dict) and a.get("scope") in ("workspace", "both") for a in actions
                ) or any(
                    (
                        d.get("contract") == NOTIFICATION_CHANNEL_CONTRACT
                        and d.get("scope") in ("workspace", "both")
                    )
                    or (d.get("contract") not in (NOTIFICATION_CHANNEL_CONTRACT, WORKSPACE_BUILDER_CONTRACT))
                    for d in domains
                )
                require(
                    has_workspace_cap,
                    f"{rel}: console-only plugin cannot declare manifest.permissions.declarativeData",
                )

        if "uiApp" in manifest:
            ui = manifest["uiApp"]
            require(
                isinstance(ui, dict)
                and set(ui.keys()) >= {"title", "entry", "allowedActions"}
                and set(ui.keys()) <= {"title", "entry", "allowedActions", "maxBytes", "allowForms"},
                f"{rel}: invalid manifest.uiApp keys",
            )
            ui_title = ui["title"]
            require(
                isinstance(ui_title, str) and 1 <= len(ui_title.strip()) <= 160 and ui_title == ui_title.strip(),
                f"{rel}: invalid manifest.uiApp.title",
            )
            require(ui["entry"] == "ui/index.html", f"{rel}: manifest.uiApp.entry must be 'ui/index.html'")
            ui_max = ui.get("maxBytes", UI_APP_MAX_BYTES)
            require(
                isinstance(ui_max, int) and not isinstance(ui_max, bool) and 1 <= ui_max <= UI_APP_MAX_BYTES,
                f"{rel}: manifest.uiApp.maxBytes must be in [1, {UI_APP_MAX_BYTES}]",
            )
            if "allowForms" in ui:
                require(isinstance(ui["allowForms"], bool), f"{rel}: manifest.uiApp.allowForms must be boolean")
            declared_action_ids = {a["id"] for a in actions if isinstance(a, dict) and isinstance(a.get("id"), str)}
            allowed_ui_actions = ui["allowedActions"]
            require(
                isinstance(allowed_ui_actions, list)
                and 0 <= len(allowed_ui_actions) <= 32
                and len(set(allowed_ui_actions)) == len(allowed_ui_actions)
                and all(isinstance(a, str) and a in declared_action_ids for a in allowed_ui_actions),
                f"{rel}: manifest.uiApp.allowedActions must reference declared actions",
            )
            ui_path = pdir / ui["entry"]
            check_regular_file(ui_path, repo_root)
            ui_bytes = ui_path.read_bytes()
            require(0 < len(ui_bytes) <= ui_max, f"{rel}: {ui['entry']} size {len(ui_bytes)} exceeds limit {ui_max}")
            try:
                ui_text = ui_bytes.decode("utf-8")
            except UnicodeDecodeError as exc:
                raise GuardError(f"{rel}: {ui['entry']} must be valid UTF-8") from exc
            require("\x00" not in ui_text, f"{rel}: {ui['entry']} must not contain NUL bytes")
            require(UI_APP_FORBIDDEN_TAG_RE.search(ui_text) is None, f"{rel}: {ui['entry']} contains forbidden tag (base/meta/iframe/object/embed)")
            require(UI_APP_SENSITIVE_RE.search(ui_text) is None, f"{rel}: {ui['entry']} contains forbidden sensitive credential pattern")

        title = str(meta.get("title", "")).strip()
        summary = str(meta.get("summary", "")).strip()
        require(1 <= len(title) <= 512 and 1 <= len(summary) <= 4096, f"{rel}: missing or oversized title/summary")
        tags = meta.get("tags", [])
        require(isinstance(tags, list) and 1 <= len(tags) <= 16 and len(set(tags)) == len(tags), f"{rel}: invalid tags list")
        for tag in tags:
            require(isinstance(tag, str) and TAG_PATTERN.fullmatch(tag), f"{rel}: invalid tag {tag!r}")
        platforms = meta.get("platforms", [])
        require(
            isinstance(platforms, list)
            and 1 <= len(platforms) <= len(PLATFORMS)
            and all(isinstance(p, str) and p in PLATFORMS for p in platforms)
            and len(set(platforms)) == len(platforms),
            f"{rel}: invalid platforms {platforms!r}",
        )
        compat = meta.get("compatibility", {})
        require(
            isinstance(compat, dict) and compat.get("pluginFormat") == "aboard.plugin.v2" and compat.get("platformSdk") in ALLOWED_PLATFORM_SDKS,
            f"{rel}: compatibility must target aboard.plugin.v2 and supported platformSdk {list(ALLOWED_PLATFORM_SDKS)}",
        )
        build_cfg = meta.get("build", {})
        require(
            isinstance(build_cfg, dict)
            and isinstance(build_cfg.get("entry"), str)
            and isinstance(build_cfg.get("sdks"), list)
            and all(isinstance(k, str) and bool(k.strip()) for k in build_cfg["sdks"])
            and len(set(build_cfg["sdks"])) == len(build_cfg["sdks"]),
            f"{rel}: missing or invalid build config",
        )
        if build_cfg.get("thirdPartyProxy"):
            require(pid in notice_text, f"{rel}: plugin with third-party dependencies must be attributed in root NOTICE ({pid})")
            require(
                pid in third_party_text,
                f"{rel}: plugin with third-party dependencies must be attributed in root THIRD_PARTY_NOTICES.txt ({pid})",
            )

        _validate_upstream_watch(meta, rel)
        _validate_managed_runtime(meta, rel)

        changelog_text = (pdir / "CHANGELOG.md").read_text(encoding="utf-8")
        versions = parse_changelog(changelog_text, version, rel)

        records.append(
            {
                "slug": rel.removeprefix("plugins/"),
                "rel": rel,
                "dir": pdir,
                "id": pid,
                "version": version,
                "license": lic,
                "title": title,
                "summary": summary,
                "category": category,
                "tags": tags,
                "domains": domain_ids,
                "contracts": contracts,
                "platforms": platforms,
                "readme": f"{rel}/README.md",
                "changelog": f"{rel}/CHANGELOG.md",
                "updatedAt": versions[0]["date"],
                "compatibility": {
                    "pluginFormat": compat["pluginFormat"],
                    "platformSdk": compat["platformSdk"],
                },
                "versions": versions,
                "manifest": manifest,
                "meta": meta,
                "build": build_cfg,
            }
        )
    records.sort(key=lambda r: r["id"])
    return records


def discover_pack_files(repo_root: Path = REPO_ROOT) -> list[Path]:
    packs_dir = repo_root / "packs"
    if not packs_dir.exists():
        return []
    require(packs_dir.is_dir(), "packs must be a directory")
    found: list[Path] = []
    for entry in sorted(packs_dir.iterdir()):
        info = entry.lstat()
        is_reparse = bool(getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))
        require(not stat.S_ISLNK(info.st_mode) and not is_reparse, f"symlink/reparse point forbidden in packs/: {entry}")
        require(not entry.is_dir(), f"nested directory forbidden in packs/: {entry.relative_to(repo_root).as_posix()}")
        if entry.name.endswith(".pack.json"):
            check_regular_file(entry, repo_root)
            found.append(entry)
        elif entry.suffix == ".json":
            raise GuardError(f"pack descriptor under packs/ must end with '.pack.json': {entry.relative_to(repo_root).as_posix()}")
    return found


def load_and_validate_packs(records: list[dict], repo_root: Path = REPO_ROOT) -> list[dict]:
    """Validate pure-manifest declarative plugin packs under packs/*.pack.json."""
    pack_files = discover_pack_files(repo_root)
    if not pack_files:
        return []

    plugins_by_id = {r["id"]: r for r in records}
    plugin_domain_pairs = {
        r["id"]: {(d["id"], d["contract"]) for d in r["manifest"].get("domains", [])}
        for r in records
    }
    allowed_pack_keys = {"id", "title", "summary", "category", "tags", "slots"}
    required_slot_keys = {"id", "label", "domain", "contract", "role", "multi", "defaultPlugins"}
    allowed_slot_keys = required_slot_keys | {"optionalPlugins"}

    seen_pack_ids: set[str] = set()
    pack_membership_counts: dict[str, int] = {}
    packs: list[dict] = []

    for pack_path in pack_files:
        rel = pack_path.relative_to(repo_root).as_posix()
        doc = read_json(pack_path)
        require(isinstance(doc, dict), f"{rel}: pack descriptor must be a JSON object")
        require(
            set(doc.keys()) == allowed_pack_keys,
            f"{rel}: pack descriptor keys must equal {sorted(allowed_pack_keys)}, got {sorted(doc.keys())}",
        )

        pack_id = doc["id"]
        require(
            isinstance(pack_id, str) and ID_PATTERN.fullmatch(pack_id) is not None and len(pack_id) <= 96,
            f"{rel}: invalid pack id {pack_id!r}",
        )
        require(
            pack_id.startswith("aboard.pack."),
            f"{rel}: official pack id must start with 'aboard.pack.': {pack_id!r}",
        )
        require(pack_id not in plugins_by_id, f"{rel}: pack id collides with plugin id: {pack_id!r}")
        require(pack_id not in seen_pack_ids, f"{rel}: duplicate pack id: {pack_id!r}")
        seen_pack_ids.add(pack_id)

        title = doc["title"]
        summary = doc["summary"]
        require(
            isinstance(title, str) and 1 <= len(title.strip()) <= 512 and title == title.strip(),
            f"{rel}: missing, padded, or oversized pack title",
        )
        require(
            isinstance(summary, str) and 1 <= len(summary.strip()) <= 2048 and summary == summary.strip(),
            f"{rel}: missing, padded, or oversized pack summary",
        )

        category = doc["category"]
        require(
            isinstance(category, str) and category in ALLOWED_CATEGORIES and len(category) <= 64,
            f"{rel}: invalid pack category {category!r}",
        )

        tags = doc["tags"]
        require(
            isinstance(tags, list) and 1 <= len(tags) <= 16 and len(set(tags)) == len(tags),
            f"{rel}: invalid pack tags list",
        )
        for tag in tags:
            require(isinstance(tag, str) and TAG_PATTERN.fullmatch(tag) is not None, f"{rel}: invalid pack tag {tag!r}")

        raw_slots = doc["slots"]
        require(
            isinstance(raw_slots, list) and 1 <= len(raw_slots) <= MAX_SLOTS_PER_PACK,
            f"{rel}: pack slots must contain 1..{MAX_SLOTS_PER_PACK} entries",
        )

        seen_slot_ids: set[str] = set()
        seen_pack_plugins: set[str] = set()
        validated_slots: list[dict] = []

        for slot in raw_slots:
            require(isinstance(slot, dict), f"{rel}: pack slot entry must be a JSON object")
            require(
                set(slot.keys()) >= required_slot_keys and set(slot.keys()) <= allowed_slot_keys,
                f"{rel}: invalid pack slot keys {sorted(slot.keys())}",
            )

            slot_id = slot["id"]
            require(
                isinstance(slot_id, str) and ID_PATTERN.fullmatch(slot_id) is not None and len(slot_id) <= 64,
                f"{rel}: invalid slot id {slot_id!r}",
            )
            require(slot_id not in seen_slot_ids, f"{rel}: duplicate slot id {slot_id!r} in pack {pack_id!r}")
            seen_slot_ids.add(slot_id)

            label = slot["label"]
            require(
                isinstance(label, str) and 1 <= len(label.strip()) <= 128 and label == label.strip(),
                f"{rel}: invalid label for slot {slot_id!r}",
            )

            domain = slot["domain"]
            require(
                isinstance(domain, str) and ID_PATTERN.fullmatch(domain) is not None and len(domain) <= 96,
                f"{rel}: invalid domain {domain!r} in slot {slot_id!r}",
            )

            contract = slot["contract"]
            require(
                isinstance(contract, str) and contract in ALL_ALLOWED_CONTRACTS,
                f"{rel}: invalid contract {contract!r} in slot {slot_id!r}",
            )

            role = slot["role"]
            require(
                isinstance(role, str) and role in ALLOWED_PACK_ROLES,
                f"{rel}: invalid role {role!r} in slot {slot_id!r}; expected one of {sorted(ALLOWED_PACK_ROLES)}",
            )

            multi = slot["multi"]
            require(isinstance(multi, bool), f"{rel}: slot {slot_id!r} field 'multi' must be a boolean")

            default_plugins = slot["defaultPlugins"]
            require(
                isinstance(default_plugins, list) and 1 <= len(default_plugins) <= MAX_PLUGINS_PER_SLOT_LIST,
                f"{rel}: slot {slot_id!r} defaultPlugins must contain 1..{MAX_PLUGINS_PER_SLOT_LIST} plugin IDs",
            )
            if not multi:
                require(
                    len(default_plugins) == 1,
                    f"{rel}: non-multi slot {slot_id!r} must declare exactly 1 defaultPlugin",
                )

            optional_plugins: list[str] = []
            if "optionalPlugins" in slot:
                opt = slot["optionalPlugins"]
                require(
                    isinstance(opt, list) and 1 <= len(opt) <= MAX_PLUGINS_PER_SLOT_LIST,
                    f"{rel}: slot {slot_id!r} must omit empty optionalPlugins or provide 1..{MAX_PLUGINS_PER_SLOT_LIST} plugin IDs",
                )
                optional_plugins = opt

            seen_slot_plugins: set[str] = set()
            for field_name, pid_list in (("defaultPlugins", default_plugins), ("optionalPlugins", optional_plugins)):
                for pid in pid_list:
                    require(
                        isinstance(pid, str) and ID_PATTERN.fullmatch(pid) is not None,
                        f"{rel}: slot {slot_id!r} {field_name} contains invalid plugin id {pid!r}",
                    )
                    require(
                        pid not in seen_slot_plugins,
                        f"{rel}: duplicate plugin id {pid!r} in slot {slot_id!r} defaultPlugins/optionalPlugins",
                    )
                    seen_slot_plugins.add(pid)
                    require(
                        pid not in seen_pack_plugins,
                        f"{rel}: duplicate plugin id {pid!r} across slots in pack {pack_id!r}",
                    )
                    seen_pack_plugins.add(pid)
                    require(
                        pid in plugins_by_id,
                        f"{rel}: slot {slot_id!r} references unknown plugin id {pid!r}",
                    )
                    pairs = plugin_domain_pairs[pid]
                    require(
                        (domain, contract) in pairs,
                        f"{rel}: slot {slot_id!r} requires ({domain!r}, {contract!r}) but plugin {pid!r} declares {sorted(pairs)}",
                    )

            slot_entry: dict = {
                "id": slot_id,
                "label": label,
                "domain": domain,
                "contract": contract,
                "role": role,
                "multi": multi,
                "defaultPlugins": list(default_plugins),
            }
            if optional_plugins:
                slot_entry["optionalPlugins"] = list(optional_plugins)
            validated_slots.append(slot_entry)

        for pid in seen_pack_plugins:
            pack_membership_counts[pid] = pack_membership_counts.get(pid, 0) + 1
            require(
                pack_membership_counts[pid] <= MAX_PACKS_PER_PLUGIN,
                f"plugin {pid!r} belongs to too many packs ({pack_membership_counts[pid]} > {MAX_PACKS_PER_PLUGIN})",
            )

        packs.append(
            {
                "id": pack_id,
                "title": title,
                "summary": summary,
                "category": category,
                "tags": list(tags),
                "slots": validated_slots,
            }
        )

    require(len(packs) <= MAX_PACKS, f"too many plugin packs ({len(packs)} > {MAX_PACKS})")
    packs.sort(key=lambda p: p["id"])
    return packs


def _market_display(text: str) -> str:
    """Update the presentation only, retaining the original release notes and protocol fields."""
    return (text.replace("业务工作台页面定义", "应用页面定义")
            .replace("业务工作台核算引擎", "应用核算引擎")
            .replace("业务页面", "应用").replace("业务应用", "应用")
            .replace("工作区业务工具", "空间工具").replace("工作区", "空间"))


def generate_market_doc(records: list[dict], packs: list[dict] | None = None) -> dict:
    doc: dict = {
        "version": 2,
        "kind": "plugins",
        "items": [
            {
                "id": r["id"],
                "title": _market_display(r["title"]),
                "version": r["version"],
                "format": "aboard.plugin.v2",
                "category": r["category"],
                "tags": r["tags"],
                "domains": r["domains"],
                "contracts": r["contracts"],
                "summary": _market_display(r["summary"]),
                "license": r["license"],
                "path": r["rel"],
                "readme": r["readme"],
                "changelog": r["changelog"],
                "updatedAt": r["updatedAt"],
                "compatibility": r["compatibility"],
                "platforms": r["platforms"],
                "versions": [{**version, "notes": [_market_display(note) for note in version["notes"]]}
                             for version in r["versions"]],
            }
            for r in records
        ],
    }
    if packs:
        doc["packs"] = [
            {
                "id": p["id"],
                "title": p["title"],
                "summary": _market_display(p["summary"]),
                "category": p["category"],
                "tags": p["tags"],
                "slots": [
                    (
                        {
                            "id": s["id"],
                            "label": s["label"],
                            "domain": s["domain"],
                            "contract": s["contract"],
                            "role": s["role"],
                            "multi": s["multi"],
                            "defaultPlugins": s["defaultPlugins"],
                            "optionalPlugins": s["optionalPlugins"],
                        }
                        if s.get("optionalPlugins")
                        else {
                            "id": s["id"],
                            "label": s["label"],
                            "domain": s["domain"],
                            "contract": s["contract"],
                            "role": s["role"],
                            "multi": s["multi"],
                            "defaultPlugins": s["defaultPlugins"],
                        }
                    )
                    for s in p["slots"]
                ],
            }
            for p in packs
        ]
    return doc


def verify_release_ledger_signature(
    repo_root: Path = REPO_ROOT,
    *,
    go_bin: str = "go",
    min_sequence: int = 1,
    ledgersign_dir: Path | None = None,
) -> dict:
    """Verify release/plugins.json against release/plugins.json.sig and release/root-keys.json using tools/ledgersign."""
    ledger_path = repo_root / "release/plugins.json"
    sig_path = repo_root / "release/plugins.json.sig"
    keys_path = repo_root / "release/root-keys.json"
    check_regular_file(ledger_path, repo_root)
    check_regular_file(sig_path, repo_root)
    check_regular_file(keys_path, repo_root)

    tool_dir = (ledgersign_dir or (REPO_ROOT / "tools/ledgersign")).resolve()
    require((tool_dir / "go.mod").is_file(), f"missing tools/ledgersign module at {tool_dir}")
    resolved_go = shutil.which(go_bin)
    require(resolved_go is not None, f"Go executable not found for ledger signature verification: {go_bin}")

    with tempfile.TemporaryDirectory(prefix=".ledgersign-verify-") as tmp:
        env = isolated_go_env(Path(tmp), goproxy="off")
        out = run_cmd(
            [
                resolved_go,
                "run",
                "-mod=readonly",
                ".",
                "verify",
                "-ledger",
                ledger_path.resolve(),
                "-sig",
                sig_path.resolve(),
                "-keys",
                keys_path.resolve(),
                "-min-sequence",
                str(min_sequence),
            ],
            tool_dir,
            env,
        )
    require(out.startswith("verified "), f"unexpected tools/ledgersign verify output: {out!r}")
    sig_doc = read_json(sig_path)
    require(isinstance(sig_doc, dict), "invalid release/plugins.json.sig")
    return sig_doc


def load_and_validate_release_ledger(
    repo_root: Path = REPO_ROOT,
) -> tuple[dict[tuple[str, str, str], dict], set[tuple[str, str]], str]:
    """Read and strictly validate release/plugins.json, returning (packages_by_key, yanked_set, ledger_sha256)."""
    ledger_path = repo_root / "release/plugins.json"
    check_regular_file(ledger_path, repo_root)
    raw = ledger_path.read_bytes()
    ledger_sha = sha256_bytes(raw)
    try:
        ledger = json.loads(raw.decode("utf-8"))
    except Exception as exc:
        raise GuardError(f"invalid JSON in {ledger_path}: {exc}") from exc
    require(
        isinstance(ledger, dict)
        and ledger.get("version") == 1
        and isinstance(ledger.get("packages"), list)
        and set(ledger.keys()) <= {"version", "packages", "yanked"},
        "invalid release/plugins.json",
    )
    seen_keys: set[tuple[str, str, str]] = set()
    by_key: dict[tuple[str, str, str], dict] = {}
    for entry in ledger["packages"]:
        require(
            isinstance(entry, dict)
            and set(entry.keys()) == {"id", "version", "platform", "releaseTag", "archive", "sha256", "size", "workerSha256"},
            f"invalid release ledger entry: {entry}",
        )
        key = (entry["id"], entry["version"], entry["platform"])
        require(key not in seen_keys, f"duplicate release ledger entry: {key}")
        seen_keys.add(key)
        require(entry["platform"] in PLATFORMS, f"invalid platform in ledger: {entry['platform']}")
        require(RELEASE_TAG_PATTERN.fullmatch(entry["releaseTag"]), f"invalid releaseTag: {entry['releaseTag']}")
        require(entry["archive"] == f"{entry['id']}-{entry['version']}-{entry['platform']}.zip", f"unexpected archive name: {entry['archive']}")
        require(DIGEST_PATTERN.fullmatch(entry["sha256"]) and DIGEST_PATTERN.fullmatch(entry["workerSha256"]), f"invalid digest in ledger: {key}")
        require(isinstance(entry["size"], int) and 0 < entry["size"] <= (64 << 20), f"invalid size in ledger: {key}")
        by_key[key] = entry

    yanked_set: set[tuple[str, str]] = set()
    if "yanked" in ledger:
        require(isinstance(ledger["yanked"], list), "release/plugins.json 'yanked' must be a list")
        for yank in ledger["yanked"]:
            require(
                isinstance(yank, dict)
                and set(yank.keys()) >= {"id", "version", "reason"}
                and set(yank.keys()) <= {"id", "version", "reason", "replacementVersion"},
                f"invalid yanked entry in release/plugins.json: {yank}",
            )
            yid = str(yank["id"])
            yver = str(yank["version"])
            yreason = str(yank["reason"]).strip()
            require(ID_PATTERN.fullmatch(yid) is not None, f"invalid yanked plugin id: {yid!r}")
            require(SEMVER_PATTERN.fullmatch(yver) is not None, f"invalid yanked version: {yver!r}")
            require(1 <= len(yreason) <= 512, f"invalid yanked reason for {yid}@{yver}")
            if "replacementVersion" in yank:
                rep = str(yank["replacementVersion"])
                require(SEMVER_PATTERN.fullmatch(rep) is not None and rep != yver, f"invalid yanked replacementVersion: {rep!r}")
            ykey = (yid, yver)
            require(ykey not in yanked_set, f"duplicate yanked entry: {yid}@{yver}")
            yanked_set.add(ykey)

    return by_key, yanked_set, ledger_sha


def validate_market_and_release_ledger(
    records: list[dict],
    repo_root: Path = REPO_ROOT,
    *,
    packs: list[dict] | None = None,
    require_ledger: bool = False,
    verify_signature: bool = True,
    go_bin: str = "go",
) -> None:
    """Guard 4: Verify market.json zero-drift (items + packs) and release/plugins.json integrity + Ed25519 signature."""
    if packs is None:
        packs = load_and_validate_packs(records, repo_root)
    market_path = repo_root / "market.json"
    check_regular_file(market_path, repo_root)
    expected = format_json(generate_market_doc(records, packs))
    actual = market_path.read_text(encoding="utf-8").replace("\r\n", "\n")
    require(
        actual == expected,
        "market.json differs from plugin/pack descriptors; run `python -B tools/plugin_ctl.py sync-market`",
    )

    ledger_path = repo_root / "release/plugins.json"
    if not ledger_path.exists():
        require(not require_ledger, "missing release/plugins.json")
        return
    by_key, yanked_set, _ledger_sha = load_and_validate_release_ledger(repo_root)

    if require_ledger:
        for r in records:
            require((r["id"], r["version"]) not in yanked_set, f"active plugin version in market.json is yanked in release/plugins.json: {r['id']}@{r['version']}")
            for plat in r["platforms"]:
                require((r["id"], r["version"], plat) in by_key, f"missing release ledger entry for {r['id']}@{r['version']} ({plat})")
        if verify_signature:
            verify_release_ledger_signature(repo_root, go_bin=go_bin)
    elif verify_signature and (repo_root / "release/plugins.json.sig").exists():
        verify_release_ledger_signature(repo_root, go_bin=go_bin)


def resolve_pack_plugins(pack: dict, *, include_optional: bool = False) -> tuple[list[dict], list[dict]]:
    """Resolve ordered plugin selections and selected slot descriptors for a pack."""
    selected_slots: list[dict] = []
    selections: list[dict] = []
    seen: set[str] = set()
    for slot in pack["slots"]:
        if slot["role"] == "optional" and not include_optional:
            continue
        slot_plugins: list[str] = []
        for pid in slot["defaultPlugins"]:
            slot_plugins.append(pid)
            if pid not in seen:
                seen.add(pid)
                selections.append(
                    {
                        "id": pid,
                        "slotId": slot["id"],
                        "slotRole": slot["role"],
                        "selection": "default",
                        "domain": slot["domain"],
                        "contract": slot["contract"],
                    }
                )
        if include_optional:
            for pid in slot.get("optionalPlugins", []):
                slot_plugins.append(pid)
                if pid not in seen:
                    seen.add(pid)
                    selections.append(
                        {
                            "id": pid,
                            "slotId": slot["id"],
                            "slotRole": slot["role"],
                            "selection": "optional",
                            "domain": slot["domain"],
                            "contract": slot["contract"],
                        }
                    )
        selected_slots.append(
            {
                "id": slot["id"],
                "label": slot["label"],
                "domain": slot["domain"],
                "contract": slot["contract"],
                "role": slot["role"],
                "multi": slot["multi"],
                "plugins": slot_plugins,
            }
        )
    require(len(selections) > 0, f"pack {pack['id']!r} resolved to zero plugins (include_optional={include_optional})")
    return selected_slots, selections


def export_offline_pack(
    pack_id: str,
    platform: str,
    archives_dir: Path,
    out_dir: Path,
    *,
    include_optional: bool = False,
    repo_root: Path = REPO_ROOT,
) -> dict:
    """Verify local plugin ZIPs against release/plugins.json and export a self-contained offline pack directory (zero network)."""
    require(platform in PLATFORMS, f"unsupported platform {platform!r}; expected one of {list(PLATFORMS)}")
    archives_root = archives_dir.resolve()
    require(archives_root.is_dir(), f"--archives-dir is not a directory: {archives_root}")
    target_out = out_dir.resolve()
    require(not target_out.exists(), f"output directory already exists (use a fresh path): {target_out}")

    records = load_and_validate_plugins(repo_root)
    packs = load_and_validate_packs(records, repo_root)
    packs_by_id = {p["id"]: p for p in packs}
    pack = packs_by_id.get(pack_id)
    require(pack is not None, f"unknown pack id {pack_id!r}; available packs: {sorted(packs_by_id)}")

    by_key, yanked_set, ledger_sha = load_and_validate_release_ledger(repo_root)
    plugins_by_id = {r["id"]: r for r in records}
    selected_slots, selections = resolve_pack_plugins(pack, include_optional=include_optional)
    actual_filenames = {entry.name for entry in archives_root.iterdir()}

    verified_packages: list[dict] = []
    verified_blobs: dict[str, bytes] = {}
    for sel in selections:
        rec = plugins_by_id[sel["id"]]
        require(
            platform in rec["platforms"],
            f"plugin {rec['id']}@{rec['version']} does not support platform {platform!r}",
        )
        require(
            (rec["id"], rec["version"]) not in yanked_set,
            f"refusing to export yanked plugin version: {rec['id']}@{rec['version']}",
        )
        key = (rec["id"], rec["version"], platform)
        entry = by_key.get(key)
        require(
            entry is not None,
            f"missing release/plugins.json entry for {rec['id']}@{rec['version']} ({platform})",
        )
        archive_name = entry["archive"]
        require(
            archive_name in actual_filenames,
            f"missing required archive in {archives_root}: {archive_name}",
        )
        archive_path = archives_root / archive_name
        info = archive_path.lstat()
        is_reparse = bool(getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))
        require(
            stat.S_ISREG(info.st_mode) and not is_reparse,
            f"non-regular or linked archive forbidden: {archive_path}",
        )
        raw = archive_path.read_bytes()
        require(
            len(raw) == entry["size"],
            f"archive size mismatch for {archive_name}: got {len(raw)}, expected {entry['size']}",
        )
        actual_sha = sha256_bytes(raw)
        require(
            actual_sha == entry["sha256"],
            f"archive SHA-256 mismatch for {archive_name}: got {actual_sha}, expected {entry['sha256']}",
        )
        verified_blobs[archive_name] = raw
        verified_packages.append(
            {
                "id": rec["id"],
                "version": rec["version"],
                "platform": platform,
                "slotId": sel["slotId"],
                "slotRole": sel["slotRole"],
                "selection": sel["selection"],
                "domain": sel["domain"],
                "contract": sel["contract"],
                "releaseTag": entry["releaseTag"],
                "archive": archive_name,
                "sha256": entry["sha256"],
                "size": entry["size"],
                "workerSha256": entry["workerSha256"],
            }
        )

    manifest_doc = {
        "format": "aboard.offline-pack.v1",
        "packId": pack["id"],
        "title": pack["title"],
        "summary": pack["summary"],
        "category": pack["category"],
        "platform": platform,
        "includeOptional": include_optional,
        "ledgerSha256": ledger_sha,
        "packageCount": len(verified_packages),
        "totalSize": sum(p["size"] for p in verified_packages),
        "slots": selected_slots,
        "packages": verified_packages,
    }
    sha_items = sorted(verified_packages, key=lambda x: x["archive"])
    sha_lines = "".join(f"{item['sha256']}  {item['archive']}\n" for item in sha_items)

    target_out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=".plugin-ctl-export-", dir=target_out.parent) as tmp:
        staged = Path(tmp) / "staged"
        staged.mkdir()
        for archive_name, raw in verified_blobs.items():
            (staged / archive_name).write_bytes(raw)
        (staged / "SHA256SUMS").write_text(sha_lines, encoding="ascii", newline="\n")
        (staged / "pack-manifest.json").write_text(format_json(manifest_doc), encoding="utf-8", newline="\n")
        for legal_name in ("LICENSE", "NOTICE", "THIRD_PARTY_NOTICES.txt"):
            legal_src = repo_root / legal_name
            if legal_src.is_file():
                (staged / legal_name).write_bytes(legal_src.read_bytes())
        shutil.move(str(staged), str(target_out))

    return manifest_doc


def run_cmd(argv: list[str | Path], cwd: Path, env: dict[str, str], *, timeout: int = 300) -> str:
    res = subprocess.run(
        [str(a) for a in argv],
        cwd=str(cwd),
        env=env,
        stdin=subprocess.DEVNULL,
        capture_output=True,
        timeout=timeout,
    )
    if res.returncode != 0:
        out = res.stdout.decode("utf-8", errors="replace")
        err = res.stderr.decode("utf-8", errors="replace")
        raise GuardError(f"command failed ({res.returncode}): {' '.join(map(str, argv))}\nstdout:\n{out}\nstderr:\n{err}")
    return res.stdout.decode("utf-8", errors="replace")


def _write_proxy_module_version(proxy_dir: Path, module: str, version: str, data: bytes) -> None:
    dest = proxy_dir / module / "@v"
    dest.mkdir(parents=True, exist_ok=True)
    (dest / f"{version}.zip").write_bytes(data)
    with ZipFile(BytesIO(data)) as zf:
        (dest / f"{version}.mod").write_bytes(zf.read(f"{module}@{version}/go.mod"))
    (dest / f"{version}.info").write_text(
        json.dumps({"Version": version, "Time": "1980-01-01T00:00:00Z"}) + "\n",
        encoding="utf-8",
        newline="\n",
    )


def stage_sdk_proxy(proxy_dir: Path, sdks: dict[str, dict], keys: list[str]) -> None:
    for key in keys:
        require(key in sdks, f"unknown SDK key {key!r}")
        item = sdks[key]
        module = item["module"]
        version = item["version"]
        _write_proxy_module_version(proxy_dir, module, version, item["bytes"])
        if key == "platform" and isinstance(item.get("path"), Path):
            sdk_dir = item["path"].parent
            for ver in ALLOWED_PLATFORM_SDKS:
                if ver == version:
                    continue
                retained = sdk_dir / f"pluginsdk-{ver}.zip"
                if retained.is_file():
                    _write_proxy_module_version(proxy_dir, module, ver, retained.read_bytes())
        elif key == "knowledge" and isinstance(item.get("path"), Path):
            sdk_dir = item["path"].parent
            for ver in ALLOWED_KNOWLEDGE_SDKS:
                if ver == version:
                    continue
                retained = sdk_dir / f"pluginsdk-knowledge-{ver}.zip"
                if retained.is_file():
                    _write_proxy_module_version(proxy_dir, module, ver, retained.read_bytes())


def extract_sdk_tree(dest: Path, sdk_item: dict) -> None:
    prefix = f"{sdk_item['module']}@{sdk_item['version']}/"
    dest.mkdir(parents=True, exist_ok=True)
    with ZipFile(BytesIO(sdk_item["bytes"])) as zf:
        for entry in zf.infolist():
            require(entry.filename.startswith(prefix) and not entry.is_dir(), f"unexpected SDK entry: {entry.filename}")
            rel = entry.filename.removeprefix(prefix)
            parts = PurePosixPath(rel).parts
            require(
                parts and "/".join(parts) == rel and not any(p in (".", "..") or ":" in p or "\\" in p for p in parts),
                f"unsafe SDK path: {rel}",
            )
            target = dest / rel
            target.parent.mkdir(parents=True, exist_ok=True)
            with target.open("xb") as fh:
                fh.write(zf.read(entry))


def isolated_go_env(work: Path, goproxy: str = "off", *, goos: str = "", goarch: str = "") -> dict[str, str]:
    tmp = work / "gotmp"
    home = work / "home"
    tmp.mkdir(parents=True, exist_ok=True)
    home.mkdir(parents=True, exist_ok=True)
    env = dict(
        os.environ,
        GOENV="off",
        GOWORK="off",
        GOFLAGS="",
        GOTOOLCHAIN="local",
        GOTELEMETRY="off",
        GOPATH=str(work / "gopath"),
        GOMODCACHE=str(work / "gomodcache"),
        GOCACHE=str(work / "gocache"),
        GOTMPDIR=str(tmp),
        TMPDIR=str(tmp),
        TEMP=str(tmp),
        TMP=str(tmp),
        HOME=str(home),
        USERPROFILE=str(home),
        GOPROXY=goproxy,
        GOSUMDB="off",
        GONOPROXY="none",
        GONOSUMDB="none",
        GOPRIVATE="",
        GOVCS="*:off",
        GOEXPERIMENT="",
        GODEBUG="",
        GOAMD64="v1",
        CGO_ENABLED="0",
    )
    if goos:
        env["GOOS"] = goos
    else:
        env.pop("GOOS", None)
    if goarch:
        env["GOARCH"] = goarch
    else:
        env.pop("GOARCH", None)
    return env


def resolve_module_proxy(go_bin: str, explicit: Path | None, fetch_public: bool) -> str | None:
    if explicit is not None:
        resolved = explicit.resolve()
        require(resolved.is_dir(), f"--module-proxy is not a directory: {resolved}")
        return resolved.as_uri()
    env_proxy = os.environ.get("ABOARD_MODULE_PROXY")
    if env_proxy:
        resolved = Path(env_proxy).resolve()
        require(resolved.is_dir(), f"ABOARD_MODULE_PROXY is not a directory: {resolved}")
        return resolved.as_uri()
    if fetch_public:
        return "https://proxy.golang.org"
    res = subprocess.run([go_bin, "env", "GOMODCACHE"], capture_output=True, text=True, check=True)
    dl = Path(res.stdout.strip()) / "cache/download"
    if dl.is_dir():
        return dl.as_uri()
    return None


def build_aboard_sdk_cli(go_bin: str, work: Path, platform_sdk: dict) -> tuple[Path, str, str]:
    sdk_src = work / "platform-sdk-src"
    extract_sdk_tree(sdk_src, platform_sdk)
    env = isolated_go_env(work / "cli-env", goproxy="off")
    go_ver = run_cmd([go_bin, "env", "GOVERSION"], sdk_src, env).strip()
    require(go_ver.startswith("go1.27"), f"expected Go 1.27.x toolchain, got {go_ver}")
    host_parts = run_cmd([go_bin, "env", "GOHOSTOS", "GOHOSTARCH"], sdk_src, env).strip().splitlines()
    host_platform = f"{host_parts[0]}-{host_parts[1]}"
    require(host_platform in PLATFORMS, f"unsupported build host platform: {host_platform}")
    cli = work / ("aboard-sdk.exe" if os.name == "nt" else "aboard-sdk")
    run_cmd([go_bin, "build", *BUILD_FLAGS, "-ldflags=-s -w -buildid=", "-o", cli, "./cmd/aboard-sdk"], sdk_src, env)
    return cli, go_ver, host_platform


def copy_plugin_sources(plugin_dir: Path, dest: Path) -> tuple[dict[str, bytes], str]:
    dest.mkdir(parents=True, exist_ok=True)
    sources: dict[str, bytes] = {}
    hasher = sha256()
    for path in sorted(plugin_dir.rglob("*")):
        if not path.is_file():
            continue
        rel = path.relative_to(plugin_dir).as_posix()
        if rel.startswith("."):
            continue
        raw = path.read_bytes().replace(b"\r\n", b"\n")
        target = dest / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(raw)
        sources[rel] = raw
        if rel.endswith((".go", ".mod", ".sum")) or rel in ("manifest.json", "ui/index.html"):
            hasher.update(rel.encode("utf-8") + b"\x00" + sha256(raw).digest())
    return sources, hasher.hexdigest()


def intel_linker(go_bin: str, cache_root: Path) -> str:
    try:
        return darwin_adhoc.build_linker(go_bin, cache_root / "intel-linker", isolated_go_env(cache_root), run_cmd)
    except (OSError, ValueError) as exc:
        raise GuardError(f"cannot prepare the reviewed Intel Darwin linker: {exc}") from exc


def build_plugin_round(
    go_bin: str,
    cli: Path,
    record: dict,
    sdks: dict[str, dict],
    third_party_uri: str | None,
    platforms: list[str],
    host_platform: str,
    work: Path,
    cache_root: Path,
    *,
    run_probes: bool,
    intel_tool: str | None = None,
) -> dict[str, dict]:
    src_dir = work / "src"
    sources, source_pin = copy_plugin_sources(record["dir"], src_dir)
    sdk_proxy = work / "sdk-proxy"
    stage_sdk_proxy(sdk_proxy, sdks, record["build"]["sdks"])

    proxies = [sdk_proxy.as_uri()]
    if record["build"].get("thirdPartyProxy"):
        require(
            third_party_uri is not None,
            f"{record['slug']} requires offline Go module cache or --fetch-public / --module-proxy",
        )
        proxies.append(third_party_uri)

    dl_env = isolated_go_env(cache_root, goproxy=",".join(proxies))
    run_cmd([go_bin, "mod", "download"], src_dir, dl_env)
    run_cmd([go_bin, "mod", "verify"], src_dir, dl_env)
    for rel, raw in sources.items():
        require((src_dir / rel).read_bytes() == raw, f"dependency resolution mutated pinned file {rel} in {record['slug']}")

    offline_env = isolated_go_env(cache_root, goproxy="off")
    ldflags = "-s -w -buildid="
    if record["build"].get("ldflagsSourceDigest"):
        ldflags += f" -X {record['build']['ldflagsSourceDigest']}={source_pin}"

    run_cmd([go_bin, "vet", "-mod=readonly", "./..."], src_dir, offline_env)
    if run_probes:
        run_cmd([go_bin, "test", "-mod=readonly", "-count=1", f"-ldflags={ldflags}", "./..."], src_dir, offline_env)

    outputs: dict[str, dict] = {}
    for platform in platforms:
        goos, goarch = platform.split("-")
        pwork = work / f"out-{platform}"
        pwork.mkdir(parents=True, exist_ok=True)
        worker_name = "worker.exe" if goos == "windows" else "worker"
        worker_path = pwork / worker_name
        target_env = dict(offline_env, GOOS=goos, GOARCH=goarch)
        extra = []
        if platform == "darwin-amd64":
            require(bool(intel_tool), "Darwin Intel requires the isolated ad hoc linker")
            extra.append(intel_tool)
        run_cmd(
            [go_bin, "build", *BUILD_FLAGS, *extra, f"-ldflags={ldflags}", "-o", worker_path, record["build"]["entry"]],
            src_dir,
            target_env,
        )
        archive_name = f"{record['id']}-{record['version']}-{platform}.zip"
        archive_path = pwork / archive_name
        pack_cmd: list[str | Path] = [
            cli,
            "pack",
            "-manifest",
            src_dir / "manifest.json",
            "-worker",
            worker_path,
            "-platform",
            platform,
            "-out",
            archive_path,
        ]
        ui_app = record["manifest"].get("uiApp")
        ui_entry: str | None = None
        ui_bytes: bytes | None = None
        if isinstance(ui_app, dict) and isinstance(ui_app.get("entry"), str):
            ui_entry = ui_app["entry"]
            ui_path = src_dir / ui_entry
            ui_bytes = ui_path.read_bytes()
            pack_cmd.extend(["-ui", ui_path])
        packed_sha = run_cmd(pack_cmd, pwork, offline_env).strip()
        archive_bytes = archive_path.read_bytes()
        archive_sha = sha256_bytes(archive_bytes)
        worker_bytes = worker_path.read_bytes()
        worker_sha = sha256_bytes(worker_bytes)
        if goos == "darwin":
            check = darwin_adhoc.macos_check(worker_bytes, {
                "platform": platform, "archive": archive_name, "workerSha256": worker_sha,
            })
            require("issue" not in check, f"{archive_name}: macOS ad hoc check: {check.get('issue')}")
        require(packed_sha == archive_sha, f"{archive_name}: pack reported {packed_sha}, actual {archive_sha}")
        run_cmd([cli, "validate", "-package", archive_path, "-sha256", archive_sha], pwork, offline_env)
        inspected = json.loads(run_cmd([cli, "inspect", "-package", archive_path, "-sha256", archive_sha], pwork, offline_env))
        require(
            inspected.get("archiveSha256") == archive_sha
            and inspected.get("manifest", {}).get("workerSha256") == worker_sha
            and inspected.get("manifest", {}).get("platform") == platform,
            f"{archive_name}: inspect output mismatch",
        )
        expected_entries = ["manifest.json", worker_name] + ([ui_entry] if ui_entry is not None else [])
        with ZipFile(BytesIO(archive_bytes)) as zf:
            require(zf.namelist() == expected_entries, f"{archive_name}: unexpected ZIP layout {zf.namelist()}")
            require(zf.read(worker_name) == worker_bytes, f"{archive_name}: packaged worker bytes differ")
            if ui_entry is not None and ui_bytes is not None:
                require(zf.read(ui_entry) == ui_bytes, f"{archive_name}: packaged uiApp bytes differ")
                require(
                    inspected.get("manifest", {}).get("uiAppSha256") == sha256_bytes(ui_bytes),
                    f"{archive_name}: inspect uiAppSha256 mismatch",
                )

        if run_probes and platform == host_platform:
            probe_native_worker(go_bin, record, src_dir, offline_env, ldflags, worker_path, archive_sha, pwork / "probe")

        outputs[platform] = {
            "id": record["id"],
            "version": record["version"],
            "platform": platform,
            "archive": archive_name,
            "bytes": archive_bytes,
            "sha256": archive_sha,
            "size": len(archive_bytes),
            "workerSha256": worker_sha,
        }
    return outputs


def _run_go_tests_with_isolated_home(
    go_bin: str,
    src_dir: Path,
    offline_env: dict[str, str],
    clean_home: Path,
    probe_dir: Path,
    extra_env: dict[str, str],
    ldflags: str = "",
) -> None:
    """Compile Go tests under offline_env, then execute binaries with HOME pointed at clean_home.

    Running `go test` directly with HOME=clean_home fails on macOS because Go 1.23+ writes
    telemetry metadata to $HOME/Library/Application Support/go/telemetry regardless of GOTELEMETRY.
    """
    listed = run_cmd(
        [
            go_bin,
            "list",
            "-mod=readonly",
            "-f",
            "{{if or .TestGoFiles .XTestGoFiles}}{{.Dir}}\t{{.ImportPath}}{{end}}",
            "./...",
        ],
        src_dir,
        offline_env,
    )
    pkgs = [line.split("\t", 1) for line in listed.splitlines() if "\t" in line]
    require(bool(pkgs), f"no Go test packages found under {src_dir}")
    test_env = dict(
        offline_env,
        **extra_env,
        HOME=str(clean_home),
        USERPROFILE=str(clean_home),
        APPDATA=str(clean_home),
        LOCALAPPDATA=str(clean_home),
        XDG_CONFIG_HOME=str(clean_home),
    )
    ext = ".exe" if os.name == "nt" else ""
    for idx, (pkg_dir, import_path) in enumerate(pkgs):
        test_bin = probe_dir / f"probe-{idx}.test{ext}"
        compile_cmd = [go_bin, "test", "-c", "-mod=readonly"]
        if ldflags:
            compile_cmd.append(f"-ldflags={ldflags}")
        compile_cmd.extend(["-o", str(test_bin), import_path])
        run_cmd(compile_cmd, src_dir, offline_env)
        run_cmd([str(test_bin)], Path(pkg_dir), test_env)


def probe_native_worker(
    go_bin: str,
    record: dict,
    src_dir: Path,
    offline_env: dict[str, str],
    ldflags: str,
    worker_path: Path,
    archive_sha: str,
    probe_dir: Path,
) -> None:
    probe_dir.mkdir(parents=True, exist_ok=True)
    isolated_worker = probe_dir / worker_path.name
    isolated_worker.write_bytes(worker_path.read_bytes())
    if os.name != "nt":
        isolated_worker.chmod(0o755)
    clean_home = probe_dir / "empty-home"
    clean_home.mkdir()

    slug = record["slug"]
    if slug == "agent/eino-adk":
        _run_go_tests_with_isolated_home(
            go_bin,
            src_dir,
            offline_env,
            clean_home,
            probe_dir,
            {"ABOARD_EINO_WORKER": str(isolated_worker)},
        )
        leaked = sorted(p.name for p in clean_home.iterdir())
        require(not leaked, f"agent/eino-adk worker wrote unexpected files to HOME: {leaked}")
    elif slug.startswith("notification/"):
        minimal_env = {k: os.environ[k] for k in ("SystemRoot", "WINDIR") if k in os.environ}
        minimal_env.update({"HOME": str(clean_home), "USERPROFILE": str(clean_home), "TEMP": str(clean_home), "TMP": str(clean_home)})
        bad_arg = subprocess.run(
            [str(isolated_worker), "--unexpected-arg"],
            cwd=str(probe_dir),
            env=minimal_env,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            timeout=30,
        )
        require(bad_arg.returncode != 0, f"{slug} worker must fail closed on unexpected CLI arguments")
        _run_go_tests_with_isolated_home(
            go_bin,
            src_dir,
            offline_env,
            clean_home,
            probe_dir,
            {"ABOARD_NOTIFICATION_TEST_WORKER": str(isolated_worker)},
            ldflags=ldflags,
        )
        leaked = sorted(p.name for p in clean_home.iterdir())
        require(not leaked, f"{slug} worker wrote unexpected files to HOME: {leaked}")
    elif slug.startswith("builder/"):
        minimal_env = {k: os.environ[k] for k in ("SystemRoot", "WINDIR") if k in os.environ}
        minimal_env.update({"HOME": str(clean_home), "USERPROFILE": str(clean_home), "TEMP": str(clean_home), "TMP": str(clean_home)})
        bad_arg = subprocess.run(
            [str(isolated_worker), "--unexpected-arg"],
            cwd=str(probe_dir),
            env=minimal_env,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            timeout=30,
        )
        require(bad_arg.returncode != 0, f"{slug} worker must fail closed on unexpected CLI arguments")
        _run_go_tests_with_isolated_home(
            go_bin,
            src_dir,
            offline_env,
            clean_home,
            probe_dir,
            {"ABOARD_BUILDER_TEST_WORKER": str(isolated_worker)},
            ldflags=ldflags,
        )
        leaked = sorted(p.name for p in clean_home.iterdir())
        require(not leaked, f"{slug} worker wrote unexpected files to HOME: {leaked}")
    elif slug.startswith("connector/"):
        minimal_env = {k: os.environ[k] for k in ("SystemRoot", "WINDIR") if k in os.environ}
        minimal_env.update({"HOME": str(clean_home), "USERPROFILE": str(clean_home), "TEMP": str(clean_home), "TMP": str(clean_home)})
        bad_arg = subprocess.run(
            [str(isolated_worker), "--unexpected-arg"],
            cwd=str(probe_dir),
            env=minimal_env,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            timeout=30,
        )
        require(bad_arg.returncode != 0, f"{slug} worker must fail closed on unexpected CLI arguments")
        _run_go_tests_with_isolated_home(
            go_bin,
            src_dir,
            offline_env,
            clean_home,
            probe_dir,
            {"ABOARD_CONNECTOR_TEST_WORKER": str(isolated_worker)},
            ldflags=ldflags,
        )
        leaked = sorted(p.name for p in clean_home.iterdir())
        require(not leaked, f"{slug} worker wrote unexpected files to HOME: {leaked}")


def _strip_markdown_code(text: str) -> str:
    """Remove fenced code blocks and inline code spans before scanning prose HTML/links."""
    out_lines: list[str] = []
    in_fence = False
    fence_char = ""
    fence_len = 0
    for line in text.replace("\r\n", "\n").splitlines():
        stripped = line.lstrip()
        fence_match = re.match(r"^(`{3,}|~{3,})", stripped)
        if fence_match:
            marker = fence_match.group(1)
            if not in_fence:
                in_fence = True
                fence_char = marker[0]
                fence_len = len(marker)
                out_lines.append("")
                continue
            if marker[0] == fence_char and len(marker) >= fence_len and stripped[len(marker):].strip() == "":
                in_fence = False
                fence_char = ""
                fence_len = 0
                out_lines.append("")
                continue
        if in_fence:
            out_lines.append("")
        else:
            out_lines.append(re.sub(r"`[^`\n]+`", "", line))
    return "\n".join(out_lines)


def validate_readme_hygiene(repo_root: Path = REPO_ROOT) -> int:
    """Guard 6: Reject dangerous HTML, remote tracking pixels, insecure http:// links, and broken relative links."""
    targets: list[Path] = []
    for pdir in discover_plugins(repo_root):
        for name in ("README.md", "CHANGELOG.md"):
            candidate = pdir / name
            if candidate.exists():
                targets.append(candidate)
    templates_dir = repo_root / "templates"
    if templates_dir.is_dir():
        for tpl in sorted(templates_dir.iterdir()):
            readme = tpl / "README.md"
            if tpl.is_dir() and readme.exists():
                targets.append(readme)

    root_resolved = repo_root.resolve()
    for md_path in targets:
        rel = md_path.relative_to(repo_root).as_posix()
        raw = md_path.read_text(encoding="utf-8")
        cleaned = _strip_markdown_code(raw)
        require(DANGEROUS_HTML_TAG_RE.search(cleaned) is None, f"{rel}: forbidden raw HTML tag detected")
        require(INLINE_EVENT_HANDLER_RE.search(cleaned) is None, f"{rel}: forbidden inline HTML event handler detected")
        require(DANGEROUS_URI_RE.search(cleaned) is None, f"{rel}: forbidden javascript:/data:text/html URI detected")
        require(REMOTE_MD_IMAGE_RE.search(cleaned) is None, f"{rel}: remote markdown image/tracking pixel forbidden")
        require(INSECURE_HTTP_LINK_RE.search(cleaned) is None, f"{rel}: insecure http:// link forbidden (use https://)")
        for match in MD_LINK_RE.finditer(cleaned):
            href = match.group(1).strip()
            if href.startswith(("https://", "mailto:", "#")):
                continue
            target_part = unquote(href.split("#", 1)[0].split("?", 1)[0])
            if not target_part:
                continue
            resolved = (md_path.parent / target_part).resolve()
            try:
                resolved.relative_to(root_resolved)
            except ValueError as exc:
                raise GuardError(f"{rel}: relative link escapes repository root: {href!r}") from exc
            require(resolved.exists(), f"{rel}: broken relative link target {href!r}")
    return len(targets)


def classify_license_text(text: str) -> tuple[str, str]:
    """Classify a Go module's license text into (spdx_id, category). Fails closed on restrictive/unknown licenses."""
    norm = re.sub(r"\s+", " ", text).strip()
    low = norm.lower()
    if not low:
        return ("UNKNOWN", "unknown")

    # 1. Restrictive / copyleft / source-available licenses (blocked in Apache-2.0 official plugins).
    if "gnu affero general public license" in low:
        return ("AGPL-3.0-only", "restrictive")
    if "gnu general public license" in low and (
        "everyone is permitted to copy and distribute verbatim copies" in low
        or "terms and conditions for copying, distribution and modification" in low
        or "version 3, 29 june 2007" in low
        or "version 2, june 1991" in low
    ):
        return ("GPL-3.0-only" if "version 3" in low else "GPL-2.0-only", "restrictive")
    if ("gnu lesser general public license" in low or "gnu library general public license" in low) and (
        "everyone is permitted to copy and distribute verbatim copies" in low
        or "version 3, 29 june 2007" in low
        or "version 2.1, february 1999" in low
    ):
        return ("LGPL-3.0-only" if "version 3" in low else "LGPL-2.1-only", "restrictive")
    if "server side public license" in low:
        return ("SSPL-1.0", "restrictive")
    if "business source license" in low:
        return ("BSL-1.1", "restrictive")
    if "commons clause" in low:
        return ("Commons-Clause", "restrictive")
    if "european union public licence" in low or "european union public license" in low:
        return ("EUPL-1.2", "restrictive")
    if "creative commons attribution-noncommercial" in low:
        return ("CC-BY-NC", "restrictive")
    if "creative commons attribution-sharealike" in low:
        return ("CC-BY-SA", "restrictive")
    if "mozilla public license" in low and "version 2.0" in low:
        return ("MPL-2.0", "weak-copyleft")
    if "eclipse public license" in low:
        return ("EPL-2.0", "weak-copyleft")
    if "common development and distribution license" in low:
        return ("CDDL-1.0", "weak-copyleft")

    # 2. Permissive licenses (including dual Apache-2.0 + MIT such as gopkg.in/yaml.v3).
    has_apache2 = "apache license" in low and (
        "version 2.0" in low
        or "apache.org/licenses/license-2.0" in low
    )
    has_mit = (
        "permission is hereby granted, free of charge" in low
        and "without restriction" in low
        and "the software is provided \"as is\"" in low
    ) or (
        "the mit license" in low
        and "permission is hereby granted, free of charge" in low
    )
    if has_apache2 and has_mit:
        return ("Apache-2.0 AND MIT", "permissive")
    if has_apache2:
        return ("Apache-2.0", "permissive")
    if has_mit:
        return ("MIT", "permissive")
    if "redistribution and use in source and binary forms" in low:
        if "neither the name of" in low or "names of its contributors" in low:
            return ("BSD-3-Clause", "permissive")
        if "redistributions in binary form must reproduce" in low:
            return ("BSD-2-Clause", "permissive")
    if "permission to use, copy, modify, and/or distribute this software for any purpose with or without fee" in low:
        return ("ISC", "permissive")
    if "this is free and unencumbered software released into the public domain" in low:
        return ("Unlicense", "permissive")
    if "permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted" in low:
        return ("0BSD", "permissive")
    return ("UNKNOWN", "unknown")


def inspect_module_license_dir(mod_dir: Path) -> tuple[str, str, list[str], bool]:
    """Inspect a downloaded Go module root directory for LICENSE/COPYING and NOTICE files."""
    license_files: list[Path] = []
    has_notice = False
    for child in sorted(mod_dir.iterdir()):
        if not child.is_file():
            continue
        if LICENSE_FILENAME_RE.fullmatch(child.name):
            license_files.append(child)
        elif NOTICE_FILENAME_RE.fullmatch(child.name):
            has_notice = True
    require(len(license_files) > 0, f"no LICENSE/COPYING file found in module directory {mod_dir}")
    combined = "\n\n".join(lf.read_text(encoding="utf-8", errors="replace") for lf in license_files)
    spdx_id, category = classify_license_text(combined)
    return spdx_id, category, [lf.name for lf in license_files], has_notice


def _decode_json_stream(text: str) -> list[dict]:
    dec = json.JSONDecoder()
    idx = 0
    items: list[dict] = []
    length = len(text)
    while idx < length:
        while idx < length and text[idx].isspace():
            idx += 1
        if idx >= length:
            break
        obj, end = dec.raw_decode(text, idx)
        if isinstance(obj, dict):
            items.append(obj)
        idx = end
    return items


def _spdx_safe_id(value: str) -> str:
    return re.sub(r"[^A-Za-z0-9.-]", "-", value)


def generate_spdx_sbom(records: list[dict], modules_by_plugin: dict[str, list[dict]], module_inventory: dict[tuple[str, str], dict]) -> dict:
    """Emit an SPDX 2.3 JSON SBOM for all official plugins and statically linked third-party Go modules."""
    packages: list[dict] = []
    relationships: list[dict] = []

    for rec in records:
        spdx_id = f"SPDXRef-Plugin-{_spdx_safe_id(rec['id'])}"
        packages.append(
            {
                "SPDXID": spdx_id,
                "name": rec["id"],
                "versionInfo": rec["version"],
                "downloadLocation": f"https://github.com/abworks-dev/aboard-plugins/tree/main/{rec['rel']}",
                "filesAnalyzed": False,
                "licenseConcluded": rec["license"],
                "licenseDeclared": rec["license"],
                "supplier": "Organization: ABWorks Contributors",
                "externalRefs": [
                    {
                        "referenceCategory": "PACKAGE-MANAGER",
                        "referenceType": "purl",
                        "referenceLocator": f"pkg:golang/github.com/abworks-dev/aboard-plugins/{rec['rel']}@v{rec['version']}",
                    }
                ],
            }
        )
        relationships.append(
            {
                "spdxElementId": "SPDXRef-DOCUMENT",
                "relationshipType": "DESCRIBES",
                "relatedSpdxElement": spdx_id,
            }
        )

    for (mod_path, mod_ver), info in sorted(module_inventory.items()):
        mod_spdx_id = f"SPDXRef-GoMod-{_spdx_safe_id(mod_path)}-{_spdx_safe_id(mod_ver)}"
        packages.append(
            {
                "SPDXID": mod_spdx_id,
                "name": mod_path,
                "versionInfo": mod_ver,
                "downloadLocation": f"https://proxy.golang.org/{mod_path}/@v/{mod_ver}.zip",
                "filesAnalyzed": False,
                "licenseConcluded": info["spdx"],
                "licenseDeclared": info["spdx"],
                "externalRefs": [
                    {
                        "referenceCategory": "PACKAGE-MANAGER",
                        "referenceType": "purl",
                        "referenceLocator": f"pkg:golang/{mod_path}@{mod_ver}",
                    }
                ],
            }
        )

    for rec in records:
        plugin_spdx = f"SPDXRef-Plugin-{_spdx_safe_id(rec['id'])}"
        for mod in sorted(modules_by_plugin.get(rec["id"], []), key=lambda m: (m["path"], m["version"])):
            mod_spdx = f"SPDXRef-GoMod-{_spdx_safe_id(mod['path'])}-{_spdx_safe_id(mod['version'])}"
            relationships.append(
                {
                    "spdxElementId": plugin_spdx,
                    "relationshipType": "DEPENDS_ON",
                    "relatedSpdxElement": mod_spdx,
                }
            )

    return {
        "spdxVersion": "SPDX-2.3",
        "dataLicense": "CC0-1.0",
        "SPDXID": "SPDXRef-DOCUMENT",
        "name": "aboard-plugins-official-sbom",
        "documentNamespace": "https://github.com/abworks-dev/aboard-plugins/spdx/official-plugins",
        "creationInfo": {
            "created": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            "creators": ["Tool: aboard-plugins-plugin_ctl"],
        },
        "packages": packages,
        "relationships": relationships,
    }


def audit_plugin_licenses(
    records: list[dict],
    sdks: dict[str, dict],
    repo_root: Path = REPO_ROOT,
    *,
    go_bin: str = "go",
    module_proxy: Path | None = None,
    fetch_public: bool = False,
    sbom_out: Path | None = None,
) -> dict[tuple[str, str], dict]:
    """Guard 7: Block copyleft/restrictive Go deps (restrictivedep), verify NOTICE/THIRD_PARTY_NOTICES, and optionally emit SPDX 2.3 SBOM."""
    resolved_go = shutil.which(go_bin)
    require(resolved_go is not None, f"Go executable not found: {go_bin}")
    third_party_uri = resolve_module_proxy(resolved_go, module_proxy, fetch_public)
    notice_text = (repo_root / "NOTICE").read_text(encoding="utf-8")
    third_party_text = (repo_root / "THIRD_PARTY_NOTICES.txt").read_text(encoding="utf-8")

    module_inventory: dict[tuple[str, str], dict] = {}
    modules_by_plugin: dict[str, list[dict]] = {}

    with tempfile.TemporaryDirectory(prefix=".plugin-ctl-license-audit-") as tmp:
        root = Path(tmp)
        shared_cache = root / "shared-go-cache"
        for rec in records:
            src_dir = root / f"src-{rec['id']}"
            copy_plugin_sources(rec["dir"], src_dir)
            sdk_proxy = root / f"sdk-{rec['id']}"
            stage_sdk_proxy(sdk_proxy, sdks, rec["build"]["sdks"])

            proxies = [sdk_proxy.as_uri()]
            if rec["build"].get("thirdPartyProxy"):
                require(
                    third_party_uri is not None,
                    f"{rec['slug']} requires offline Go module cache or --fetch-public / --module-proxy for license audit",
                )
                proxies.append(third_party_uri)

            dl_env = isolated_go_env(shared_cache, goproxy=",".join(proxies))
            run_cmd([resolved_go, "mod", "download"], src_dir, dl_env)
            offline_env = isolated_go_env(shared_cache, goproxy="off")

            # Collect every module actually compiled into the plugin binary AND every direct/indirect module listed in go.mod.
            deps_out = run_cmd(
                [resolved_go, "list", "-mod=readonly", "-deps", "-f", "{{if .Module}}{{.Module.Path}}\t{{.Module.Version}}\t{{.Module.Dir}}{{end}}", rec["build"]["entry"]],
                src_dir,
                offline_env,
            )
            compiled_mods: dict[tuple[str, str], str] = {}
            for line in deps_out.splitlines():
                parts = line.strip().split("\t")
                if len(parts) == 3 and parts[0] and parts[1] and parts[2]:
                    compiled_mods[(parts[0], parts[1])] = parts[2]

            gomod_json = json.loads(run_cmd([resolved_go, "mod", "edit", "-json"], src_dir, offline_env))
            req_paths = [
                str(req["Path"])
                for req in (gomod_json.get("Require") or [])
                if isinstance(req, dict) and req.get("Path") and not str(req["Path"]).startswith("github.com/abworks-dev/")
            ]
            if req_paths:
                all_mod_out = run_cmd([resolved_go, "list", "-mod=readonly", "-m", "-json", *req_paths], src_dir, offline_env)
                for mod_obj in _decode_json_stream(all_mod_out):
                    if mod_obj.get("Main"):
                        continue
                    mpath = str(mod_obj.get("Path", ""))
                    mver = str(mod_obj.get("Version", ""))
                    mdir = str(mod_obj.get("Dir", ""))
                    require(bool(mpath and mver and mdir), f"missing extracted module directory for {mpath}@{mver} in {rec['slug']}")
                    compiled_mods.setdefault((mpath, mver), mdir)

            plugin_third_party: list[dict] = []
            for (mpath, mver), mdir_str in sorted(compiled_mods.items()):
                if mpath.startswith("github.com/abworks-dev/"):
                    continue
                key = (mpath, mver)
                if key not in module_inventory:
                    spdx_id, category, files, has_notice = inspect_module_license_dir(Path(mdir_str))
                    require(
                        category in PERMISSIVE_LICENSE_CATEGORIES,
                        f"restrictive/non-permissive dependency license blocked in Apache-2.0 plugin {rec['id']}: "
                        f"{mpath}@{mver} detected as {spdx_id} ({category}) from {files}",
                    )
                    require(
                        f"{mpath} @ {mver}" in third_party_text or mpath in third_party_text,
                        f"third-party module missing from THIRD_PARTY_NOTICES.txt: {mpath} @ {mver} (license {spdx_id})",
                    )
                    if has_notice and "Apache-2.0" in spdx_id:
                        require(
                            mpath in notice_text,
                            f"Apache-2.0 module carrying upstream NOTICE must be preserved in root NOTICE: {mpath}@{mver}",
                        )
                    module_inventory[key] = {
                        "path": mpath,
                        "version": mver,
                        "spdx": spdx_id,
                        "category": category,
                        "licenseFiles": files,
                        "hasNotice": has_notice,
                    }
                plugin_third_party.append(module_inventory[key])
            modules_by_plugin[rec["id"]] = plugin_third_party

    if sbom_out is not None:
        sbom_doc = generate_spdx_sbom(records, modules_by_plugin, module_inventory)
        sbom_out.parent.mkdir(parents=True, exist_ok=True)
        sbom_out.write_text(format_json(sbom_doc), encoding="utf-8", newline="\n")

    return module_inventory


def cmd_check(args: argparse.Namespace) -> int:
    sdks = validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
    validate_plugin_sdk_locks(records, sdks)
    packs = load_and_validate_packs(records, REPO_ROOT)
    readme_count = validate_readme_hygiene(REPO_ROOT)
    if getattr(args, "verify_skill", False):
        validate_skill_sync(sdks, REPO_ROOT)
    validate_market_and_release_ledger(
        records,
        REPO_ROOT,
        packs=packs,
        require_ledger=args.require_ledger,
        verify_signature=not args.skip_signature,
        go_bin=args.go,
    )
    skill_note = ", skill-sync" if getattr(args, "verify_skill", False) else ""
    print(
        f"All static, license, independence, README hygiene ({readme_count} docs), pack ({len(packs)} packs), "
        f"signature{skill_note}, and zero-drift guards passed ({len(records)} official plugins)."
    )
    return 0


def cmd_sync_skill(_args: argparse.Namespace) -> int:
    sdks = load_sdk_locks(REPO_ROOT)
    skill_path = REPO_ROOT / SKILL_DOC_REL
    skill_path.parent.mkdir(parents=True, exist_ok=True)
    rendered = render_skill_doc(sdks)
    skill_path.write_text(rendered, encoding="utf-8", newline="\n")
    validate_skill_sync(sdks, REPO_ROOT)
    print(
        f"Synced {SKILL_DOC_REL} to locked SDKs (platform={sdks['platform']['version']}, "
        f"totalSdks={len(sdks)}, sha256={sha256_bytes(skill_path.read_bytes())})."
    )
    return 0


def verify_custom_market_signature(
    market_path: Path,
    sig_path: Path,
    *,
    pub_key_b64: str | None = None,
    keys_path: Path | None = None,
    go_bin: str = "go",
    ledgersign_dir: Path | None = None,
) -> dict:
    """Validate custom market.json schema + verify detached ABOARD-CUSTOM-MARKET/v1 Ed25519 signature."""
    mpath = Path(market_path).resolve()
    spath = Path(sig_path).resolve()
    require(mpath.is_file(), f"custom market file not found: {mpath}")
    require(spath.is_file(), f"custom market signature file not found: {spath}")
    require(bool(pub_key_b64) != (keys_path is not None), "provide exactly one of --pub-key or --keys")

    raw_catalog = mpath.read_bytes()
    doc = validate_custom_market_document(raw_catalog)

    tool_dir = (ledgersign_dir or (REPO_ROOT / "tools/ledgersign")).resolve()
    require((tool_dir / "go.mod").is_file(), f"missing tools/ledgersign module at {tool_dir}")
    resolved_go = shutil.which(go_bin)
    require(resolved_go is not None, f"Go executable not found: {go_bin}")

    cmd: list[str | Path] = [
        resolved_go,
        "run",
        "-mod=readonly",
        ".",
        "verify",
        "-domain",
        "custom-market",
        "-market",
        mpath,
        "-sig",
        spath,
    ]
    if pub_key_b64:
        cmd.extend(["-pub-key", pub_key_b64.strip()])
    else:
        kpath = Path(keys_path).resolve()  # type: ignore[arg-type]
        require(kpath.is_file(), f"public keys file not found: {kpath}")
        cmd.extend(["-keys", kpath])

    with tempfile.TemporaryDirectory(prefix=".ledgersign-custom-market-") as tmp:
        env = isolated_go_env(Path(tmp), goproxy="off")
        out = run_cmd(cmd, tool_dir, env).strip()

    require(out.startswith(("verified-custom-market ", "verified custom-market ")), f"unexpected custom-market verify output: {out!r}")
    return {
        "verified": True,
        "itemCount": len(doc["items"]),
        "payloadSha256": sha256_bytes(raw_catalog),
        "verifierOutput": out,
    }


def cmd_verify_custom_market(args: argparse.Namespace) -> int:
    info = verify_custom_market_signature(
        args.market,
        args.sig,
        pub_key_b64=args.pub_key,
        keys_path=args.keys,
        go_bin=args.go,
    )
    print(
        f"Verified custom market ({info['itemCount']} plugin(s), payloadSha256={info['payloadSha256']}): "
        f"{info['verifierOutput']}"
    )
    return 0


def cmd_audit_licenses(args: argparse.Namespace) -> int:
    sdks = validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
    inventory = audit_plugin_licenses(
        records,
        sdks,
        REPO_ROOT,
        go_bin=args.go,
        module_proxy=args.module_proxy,
        fetch_public=args.fetch_public,
        sbom_out=args.sbom_out,
    )
    print(f"License & NOTICE audit passed: {len(inventory)} third-party Go modules verified permissive (0 restrictive/copyleft).")
    for (mpath, mver), info in sorted(inventory.items()):
        notice_tag = " [NOTICE verified]" if info["hasNotice"] else ""
        print(f"  [OK] {mpath} @ {mver} -> {info['spdx']}{notice_tag}")
    if args.sbom_out:
        print(f"Wrote SPDX 2.3 SBOM -> {args.sbom_out}")
    return 0


def cmd_audit_vuln(args: argparse.Namespace) -> int:
    sdks = validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
    selected = _select_plugins(records, all_plugins=args.all or not args.plugin, tokens=args.plugin or [])
    resolved_go = shutil.which(args.go)
    require(resolved_go is not None, f"Go executable not found: {args.go}")
    govuln_bin = shutil.which(args.govulncheck)
    require(
        govuln_bin is not None,
        f"govulncheck executable not found ({args.govulncheck!r}); install via `go install golang.org/x/vuln/cmd/govulncheck@latest`",
    )
    third_party_uri = resolve_module_proxy(resolved_go, args.module_proxy, args.fetch_public)

    reports: list[dict] = []
    with tempfile.TemporaryDirectory(prefix=".plugin-ctl-vuln-audit-") as tmp:
        root = Path(tmp)
        shared_cache = root / "shared-go-cache"
        for rec in selected:
            src_dir = root / f"src-{rec['id']}"
            copy_plugin_sources(rec["dir"], src_dir)
            sdk_proxy = root / f"sdk-{rec['id']}"
            stage_sdk_proxy(sdk_proxy, sdks, rec["build"]["sdks"])

            proxies = [sdk_proxy.as_uri()]
            if rec["build"].get("thirdPartyProxy"):
                require(
                    third_party_uri is not None,
                    f"{rec['slug']} requires offline Go module cache or --fetch-public / --module-proxy for govulncheck",
                )
                proxies.append(third_party_uri)

            dl_env = isolated_go_env(shared_cache, goproxy=",".join(proxies))
            run_cmd([resolved_go, "mod", "download"], src_dir, dl_env)
            offline_env = isolated_go_env(shared_cache, goproxy="off")

            cmd: list[str | Path] = [govuln_bin, "-mode=source"]
            if args.vuln_db:
                cmd.extend(["-db", args.vuln_db])
            cmd.append("./...")
            print(f"==> Running govulncheck on {rec['id']}@{rec['version']}", flush=True)
            out = run_cmd(cmd, src_dir, offline_env, timeout=300)
            reports.append({"id": rec["id"], "version": rec["version"], "output": out.strip()})
            print(f"    [OK] {rec['id']}@{rec['version']}: 0 reachable vulnerabilities.", flush=True)

    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(format_json({"audited": reports}), encoding="utf-8", newline="\n")
    print(f"govulncheck passed across {len(selected)} official plugin(s).")
    return 0


def _select_plugins(records: list[dict], *, all_plugins: bool, tokens: list[str]) -> list[dict]:
    if all_plugins:
        return records
    by_slug = {r["slug"]: r for r in records}
    by_id = {r["id"]: r for r in records}
    selected: list[dict] = []
    for token in tokens:
        rec = by_slug.get(token) or by_id.get(token)
        require(rec is not None, f"unknown plugin {token!r}; valid slugs: {sorted(by_slug)}")
        if rec not in selected:
            selected.append(rec)
    require(len(selected) > 0, "no plugins selected")
    return selected


def cmd_verify_ledger(args: argparse.Namespace) -> int:
    info = verify_release_ledger_signature(REPO_ROOT, go_bin=args.go, min_sequence=args.min_sequence)
    print(
        f"Verified release/plugins.json signature: keyId={info['keyId']} sequence={info['sequence']} "
        f"signedAt={info['signedAt']} payloadSha256={info['payloadSha256']}"
    )
    return 0


def cmd_sign_ledger(args: argparse.Namespace) -> int:
    ledger_path = REPO_ROOT / "release/plugins.json"
    sig_path = REPO_ROOT / "release/plugins.json.sig"
    keys_path = REPO_ROOT / "release/root-keys.json"
    check_regular_file(ledger_path, REPO_ROOT)
    check_regular_file(keys_path, REPO_ROOT)

    seq = args.sequence
    if seq is None:
        if sig_path.exists():
            prev = read_json(sig_path)
            require(isinstance(prev, dict) and isinstance(prev.get("sequence"), int) and prev["sequence"] >= 1, "invalid existing release/plugins.json.sig")
            cur_sha = sha256_bytes(ledger_path.read_bytes())
            if prev.get("payloadSha256") == cur_sha and not args.force:
                print(
                    f"release/plugins.json.sig already signs current payload (sequence={prev['sequence']}, payloadSha256={cur_sha}); "
                    f"pass --force to re-sign with sequence {prev['sequence'] + 1}."
                )
                return 0
            seq = prev["sequence"] + 1
        else:
            seq = 1
    require(seq >= 1, "--sequence must be >= 1")

    resolved_go = shutil.which(args.go)
    require(resolved_go is not None, f"Go executable not found: {args.go}")
    tool_dir = (REPO_ROOT / "tools/ledgersign").resolve()
    sign_cmd: list[str | Path] = [
        resolved_go,
        "run",
        "-mod=readonly",
        ".",
        "sign",
        "-key-id",
        args.key_id,
        "-sequence",
        str(seq),
        "-ledger",
        ledger_path.resolve(),
        "-out",
        sig_path.resolve(),
    ]
    if args.key_file:
        sign_cmd.extend(["-private-key-file", str(args.key_file.resolve())])
    else:
        sign_cmd.extend(["-private-key-env", args.key_env])

    with tempfile.TemporaryDirectory(prefix=".ledgersign-sign-") as tmp:
        env = isolated_go_env(Path(tmp), goproxy="off")
        if not args.key_file:
            require(bool(os.environ.get(args.key_env, "").strip()), f"signing key environment variable {args.key_env} is empty")
            env[args.key_env] = os.environ[args.key_env]
        run_cmd(sign_cmd, tool_dir, env)

    info = verify_release_ledger_signature(REPO_ROOT, go_bin=args.go, min_sequence=seq)
    print(
        f"Signed & verified release/plugins.json -> release/plugins.json.sig "
        f"(keyId={info['keyId']}, sequence={info['sequence']}, payloadSha256={info['payloadSha256']})."
    )
    return 0


def cmd_sync_market(_args: argparse.Namespace) -> int:
    validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
    packs = load_and_validate_packs(records, REPO_ROOT)
    market_path = REPO_ROOT / "market.json"
    market_path.write_text(format_json(generate_market_doc(records, packs)), encoding="utf-8", newline="\n")
    print(
        f"Generated market.json v2 ({len(records)} plugins, {len(packs)} packs, "
        f"SHA-256 {sha256_bytes(market_path.read_bytes())})."
    )
    return 0


def cmd_export_offline_pack(args: argparse.Namespace) -> int:
    manifest = export_offline_pack(
        args.pack,
        args.platform,
        args.archives_dir,
        args.out,
        include_optional=args.include_optional,
        repo_root=REPO_ROOT,
    )
    print(
        f"Exported offline pack {manifest['packId']} ({manifest['platform']}, "
        f"includeOptional={manifest['includeOptional']}): {manifest['packageCount']} verified archive(s), "
        f"{manifest['totalSize']} bytes -> {args.out.resolve()}"
    )
    return 0


def update_release_ledger(
    built: list[dict],
    release_tag: str,
    *,
    replace_unreleased: bool = False,
    append_missing_only: bool = False,
    repo_root: Path = REPO_ROOT,
) -> list[dict]:
    require(RELEASE_TAG_PATTERN.fullmatch(release_tag), f"invalid release tag: {release_tag!r}")
    require(
        not (replace_unreleased and append_missing_only),
        "--replace-unreleased and --record-missing-only are mutually exclusive",
    )
    ledger_path = repo_root / "release/plugins.json"
    existing_map: dict[tuple[str, str, str], dict] = {}
    existing_yanked: list | None = None
    if ledger_path.exists():
        doc = read_json(ledger_path)
        if isinstance(doc, dict) and isinstance(doc.get("packages"), list):
            for entry in doc["packages"]:
                existing_map[(entry["id"], entry["version"], entry["platform"])] = entry
        if isinstance(doc, dict) and isinstance(doc.get("yanked"), list):
            existing_yanked = doc["yanked"]

    recorded: list[dict] = []
    for pkg in built:
        key = (pkg["id"], pkg["version"], pkg["platform"])
        if append_missing_only and key in existing_map:
            continue
        new_entry = {
            "id": pkg["id"],
            "version": pkg["version"],
            "platform": pkg["platform"],
            "releaseTag": release_tag,
            "archive": pkg["archive"],
            "sha256": pkg["sha256"],
            "size": pkg["size"],
            "workerSha256": pkg["workerSha256"],
        }
        if key in existing_map and existing_map[key] != new_entry and not replace_unreleased:
            raise GuardError(
                f"immutable release ledger violation: {key} is already recorded as {existing_map[key]['sha256']} "
                f"under tag {existing_map[key]['releaseTag']}; bump plugin semver instead of mutating a published version"
            )
        existing_map[key] = new_entry
        recorded.append(new_entry)

    ordered = [existing_map[k] for k in sorted(existing_map.keys())]
    ledger_doc: dict = {"version": 1, "packages": ordered}
    if existing_yanked:
        ledger_doc["yanked"] = existing_yanked
    ledger_path.parent.mkdir(parents=True, exist_ok=True)
    ledger_path.write_text(format_json(ledger_doc), encoding="utf-8", newline="\n")
    return recorded


GLOBAL_CI_PREFIXES = ("sdk/", "tools/", ".github/workflows/", "templates/")
GLOBAL_CI_FILES = {"LICENSE", "NOTICE", "THIRD_PARTY_NOTICES.txt", "TRADEMARKS.md", "release/root-keys.json"}
BUNDLE_TAG_RE = re.compile(r"^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$")
PLUGIN_RELEASE_TAG_RE = re.compile(
    r"^(aboard\.[a-z][a-z0-9]*(?:[.-][a-z][a-z0-9]*)*)-v((?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*))$"
)


def classify_changed_paths(changed_paths: list[str], records: list[dict], *, expand_knowledge_matrix: bool = True) -> dict:
    """Determine minimal incremental CI build scope from git-changed paths."""
    known_slugs = {r["slug"] for r in records}
    knowledge_slugs = sorted(r["slug"] for r in records if r["slug"].startswith("knowledge/"))
    normalized = [p.strip().replace("\\", "/") for p in changed_paths if p.strip()]

    global_hit = False
    changed_slugs: set[str] = set()
    for path in normalized:
        if path in GLOBAL_CI_FILES or any(path.startswith(prefix) for prefix in GLOBAL_CI_PREFIXES):
            global_hit = True
            break
        parts = path.split("/")
        if len(parts) >= 3 and parts[0] == "plugins":
            slug = f"{parts[1]}/{parts[2]}"
            if slug in known_slugs:
                changed_slugs.add(slug)

    if global_hit:
        all_slugs = sorted(known_slugs)
        return {
            "mode": "all",
            "changedFiles": normalized,
            "plugins": all_slugs,
            "buildPlugins": all_slugs,
        }
    if changed_slugs:
        build_set = set(changed_slugs)
        if expand_knowledge_matrix and any(s.startswith("knowledge/") for s in changed_slugs):
            build_set.update(knowledge_slugs)
        return {
            "mode": "subset",
            "changedFiles": normalized,
            "plugins": sorted(changed_slugs),
            "buildPlugins": sorted(build_set),
        }
    return {
        "mode": "none",
        "changedFiles": normalized,
        "plugins": [],
        "buildPlugins": [],
    }


def resolve_release_tag_scope(tag: str, records: list[dict], packs: list[dict] | None = None) -> dict:
    """Resolve a Git release tag (bundle vX.Y.Z, pack aboard.pack.<id>-vX.Y.Z, or single-plugin <id>-vX.Y.Z) into build targets."""
    if BUNDLE_TAG_RE.fullmatch(tag):
        return {
            "releaseTag": tag,
            "mode": "all",
            "buildPlugins": [r["slug"] for r in records],
        }
    m = PLUGIN_RELEASE_TAG_RE.fullmatch(tag)
    require(
        m is not None,
        f"unsupported release tag {tag!r}; expected bundle tag 'vX.Y.Z', pack tag 'aboard.pack.<id>-vX.Y.Z', or single-plugin tag 'aboard.<id>-vX.Y.Z'",
    )
    pid, semver = m.group(1), m.group(2)
    by_id = {r["id"]: r for r in records}
    rec = by_id.get(pid)
    if rec is not None:
        require(
            rec["version"] == semver,
            f"release tag {tag!r} version {semver!r} does not match {rec['rel']}/manifest.json version {rec['version']!r}",
        )
        return {
            "releaseTag": tag,
            "mode": "subset",
            "buildPlugins": [rec["slug"]],
        }
    if pid.startswith("aboard.pack."):
        if packs is None:
            packs = load_and_validate_packs(records, REPO_ROOT)
        pack_by_id = {p["id"]: p for p in packs}
        pack = pack_by_id.get(pid)
        require(pack is not None, f"release tag {tag!r} references unknown official pack id {pid!r}")
        _, selections = resolve_pack_plugins(pack, include_optional=True)
        slugs = sorted({by_id[sel["id"]]["slug"] for sel in selections})
        return {
            "releaseTag": tag,
            "mode": "subset",
            "buildPlugins": slugs,
        }
    raise GuardError(f"release tag {tag!r} references unknown official plugin id {pid!r}")


def _write_github_output(output_path: Path, kv: dict[str, str]) -> None:
    lines = [f"{k}={v}\n" for k, v in kv.items()]
    with output_path.open("a", encoding="utf-8", newline="\n") as fh:
        fh.writelines(lines)


def cmd_changed_plugins(args: argparse.Namespace) -> int:
    records = load_and_validate_plugins(REPO_ROOT)
    changed_paths: list[str]
    fallback_all = False
    if args.paths is not None:
        changed_paths = list(args.paths)
    else:
        git_bin = shutil.which("git")
        require(git_bin is not None, "git executable not found for changed-plugins detection")
        res = subprocess.run(
            [git_bin, "diff", "--name-only", f"{args.base}...{args.head}"],
            cwd=str(REPO_ROOT),
            capture_output=True,
            text=True,
        )
        if res.returncode != 0:
            res = subprocess.run(
                [git_bin, "diff", "--name-only", args.base, args.head],
                cwd=str(REPO_ROOT),
                capture_output=True,
                text=True,
            )
        if res.returncode != 0:
            fallback_all = True
            changed_paths = []
        else:
            changed_paths = [line.strip() for line in res.stdout.splitlines() if line.strip()]

    if fallback_all:
        all_slugs = sorted(r["slug"] for r in records)
        result = {
            "mode": "all",
            "changedFiles": [],
            "plugins": all_slugs,
            "buildPlugins": all_slugs,
            "fallback": True,
        }
    else:
        result = classify_changed_paths(changed_paths, records, expand_knowledge_matrix=not args.no_expand_knowledge)

    if args.github_output:
        _write_github_output(
            args.github_output,
            {
                "mode": result["mode"],
                "plugins_json": json.dumps(result["buildPlugins"], separators=(",", ":")),
                "changed_count": str(len(result["changedFiles"])),
            },
        )
    print(format_json(result), end="")
    return 0


def cmd_resolve_release_tag(args: argparse.Namespace) -> int:
    records = load_and_validate_plugins(REPO_ROOT)
    packs = load_and_validate_packs(records, REPO_ROOT)
    scope = resolve_release_tag_scope(args.tag, records, packs=packs)
    if args.github_output:
        _write_github_output(
            args.github_output,
            {
                "release_tag": scope["releaseTag"],
                "mode": scope["mode"],
                "plugins_json": json.dumps(scope["buildPlugins"], separators=(",", ":")),
            },
        )
    print(format_json(scope), end="")
    return 0


def verify_built_against_ledger(
    built: list[dict],
    release_tag: str,
    repo_root: Path = REPO_ROOT,
    *,
    allow_prior_tags: bool = False,
) -> list[dict]:
    """Verify built archives match signed release/plugins.json entries for release_tag, returning matched entries."""
    ledger_path = repo_root / "release/plugins.json"
    check_regular_file(ledger_path, repo_root)
    doc = read_json(ledger_path)
    require(isinstance(doc, dict) and isinstance(doc.get("packages"), list), "invalid release/plugins.json")
    by_key = {(e["id"], e["version"], e["platform"]): e for e in doc["packages"]}
    require(len(built) > 0, "no archives built to verify against release/plugins.json")
    matched: list[dict] = []
    for pkg in built:
        key = (pkg["id"], pkg["version"], pkg["platform"])
        entry = by_key.get(key)
        require(entry is not None, f"built archive {key} is missing from release/plugins.json")
        if allow_prior_tags and entry["releaseTag"] != release_tag:
            continue
        require(
            entry["releaseTag"] == release_tag
            and entry["archive"] == pkg["archive"]
            and entry["sha256"] == pkg["sha256"]
            and entry["size"] == pkg["size"]
            and entry["workerSha256"] == pkg["workerSha256"],
            f"built archive {key} differs from signed release/plugins.json entry for tag {release_tag!r}",
        )
        matched.append(pkg)
    require(len(matched) > 0, f"no built archives matched releaseTag {release_tag!r} in release/plugins.json")
    return matched


def cmd_build(args: argparse.Namespace) -> int:
    sdks = validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
    validate_plugin_sdk_locks(records, sdks)
    packs = load_and_validate_packs(records, REPO_ROOT)
    validate_market_and_release_ledger(records, REPO_ROOT, packs=packs, require_ledger=False)

    if args.all:
        selected = records
    elif args.plugins_json is not None:
        try:
            tokens = json.loads(args.plugins_json)
        except Exception as exc:
            raise GuardError(f"invalid --plugins-json value: {exc}") from exc
        require(isinstance(tokens, list) and all(isinstance(t, str) for t in tokens), "--plugins-json must be a JSON string array")
        selected = _select_plugins(records, all_plugins=False, tokens=tokens)
    else:
        selected = _select_plugins(records, all_plugins=False, tokens=args.plugin or [])

    req_platforms = list(PLATFORMS) if args.platform == "all" else [args.platform]
    go_bin = shutil.which(args.go)
    require(go_bin is not None, f"Go executable not found: {args.go}")
    out_dir = args.out.resolve()
    require(not out_dir.exists(), f"output directory already exists (use a fresh path): {out_dir}")
    out_dir.parent.mkdir(parents=True, exist_ok=True)

    third_party_uri = resolve_module_proxy(go_bin, args.module_proxy, args.fetch_public)

    all_built: list[dict] = []
    with tempfile.TemporaryDirectory(prefix=".plugin-ctl-build-", dir=out_dir.parent) as tmp:
        root = Path(tmp)
        cli, go_ver, host_platform = build_aboard_sdk_cli(go_bin, root / "sdk-cli", sdks["platform"])
        print(f"Built aboard-sdk CLI with {go_ver} on {host_platform} (platform SDK {sdks['platform']['sha256'][:12]}...)", flush=True)

        staged_out = root / "staged-out"
        staged_out.mkdir()

        cache_r1 = root / "isolated-cache-round1"
        cache_r2 = root / "isolated-cache-round2"
        needs_intel = "darwin-amd64" in req_platforms and any("darwin-amd64" in rec["platforms"] for rec in selected)
        intel_r1 = intel_linker(go_bin, cache_r1) if needs_intel else None
        intel_r2 = intel_linker(go_bin, cache_r2) if needs_intel else None
        for rec in selected:
            plats = [p for p in req_platforms if p in rec["platforms"]]
            if not plats:
                continue
            print(f"==> Building & dual-cache verifying {rec['id']}@{rec['version']} ({', '.join(plats)})", flush=True)
            round1 = build_plugin_round(
                go_bin, cli, rec, sdks, third_party_uri, plats, host_platform, root / f"{rec['id']}-r1", cache_r1,
                run_probes=not args.skip_probes, intel_tool=intel_r1
            )
            round2 = build_plugin_round(
                go_bin, cli, rec, sdks, third_party_uri, plats, host_platform, root / f"{rec['id']}-r2", cache_r2,
                run_probes=False, intel_tool=intel_r2
            )
            for p in plats:
                a, b = round1[p], round2[p]
                require(
                    a["bytes"] == b["bytes"] and a["sha256"] == b["sha256"] and a["workerSha256"] == b["workerSha256"],
                    f"non-reproducible build detected for {rec['id']} ({p}): {a['sha256']} != {b['sha256']}",
                )
                (staged_out / a["archive"]).write_bytes(a["bytes"])
                all_built.append({k: v for k, v in a.items() if k != "bytes"})
                print(f"    [OK] {a['archive']} ({a['size']} bytes) sha256={a['sha256']}", flush=True)

        # If all 7 Knowledge plugins were built for host_platform, run the 7-package cross-plugin matrix probe!
        knowledge_roles = {
            "aboard.knowledge.source.srt": "srt",
            "aboard.knowledge.source.vtt": "vtt",
            "aboard.knowledge.source.txt": "txt",
            "aboard.knowledge.source.xlsx": "xlsx",
            "aboard.knowledge.source.pdf": "pdf",
            "aboard.knowledge.index.attachment": "index",
            "aboard.knowledge.retrieval.terms": "retrieval",
        }
        if not args.skip_probes:
            host_archives = {
                knowledge_roles[item["id"]]: staged_out / item["archive"]
                for item in all_built
                if item["id"] in knowledge_roles and item["platform"] == host_platform
            }
            if len(host_archives) == 7:
                print(f"==> Running 7-package Knowledge Source -> Index -> Retrieval matrix probe ({host_platform})", flush=True)
                matrix_scratch = root / "knowledge-matrix"
                matrix_scratch.mkdir()
                knowledge_matrix.run_matrix(host_archives, host_platform, matrix_scratch)
                print("    [OK] 7-package Knowledge cross-plugin matrix probe passed.", flush=True)

        all_built.sort(key=lambda x: x["archive"])
        sha_lines = "".join(f"{item['sha256']}  {item['archive']}\n" for item in all_built)
        (staged_out / "SHA256SUMS").write_text(sha_lines, encoding="ascii", newline="\n")
        for legal_name in ("LICENSE", "NOTICE", "THIRD_PARTY_NOTICES.txt"):
            (staged_out / legal_name).write_bytes((REPO_ROOT / legal_name).read_bytes())
        (staged_out / "build-manifest.json").write_text(
            format_json({"goVersion": go_ver, "hostPlatform": host_platform, "packages": all_built}),
            encoding="utf-8",
            newline="\n",
        )
        shutil.move(str(staged_out), str(out_dir))

    if args.record_release_tag:
        recorded = update_release_ledger(
            all_built,
            args.record_release_tag,
            replace_unreleased=args.replace_unreleased,
            append_missing_only=args.record_missing_only,
        )
        if args.record_missing_only:
            print(
                f"Recorded {len(recorded)} missing package(s) in release/plugins.json under tag {args.record_release_tag!r} "
                f"(preserved {len(all_built) - len(recorded)} existing immutable entry/entries)."
            )
        else:
            print(f"Recorded {len(all_built)} packages in release/plugins.json under tag {args.record_release_tag!r}.")

    if args.verify_ledger_tag:
        matched = verify_built_against_ledger(
            all_built,
            args.verify_ledger_tag,
            REPO_ROOT,
            allow_prior_tags=args.allow_prior_tags,
        )
        print(
            f"Verified {len(matched)} built archive(s) match release/plugins.json for tag {args.verify_ledger_tag!r} "
            f"(total built={len(all_built)})."
        )

    print(f"Completed reproducible build of {len(all_built)} archive(s) -> {out_dir}")
    return 0


def cmd_test_template(args: argparse.Namespace) -> int:
    sdks = validate_repo_independence(REPO_ROOT)
    starter = REPO_ROOT / "templates/plugin-starter"
    for name in ("manifest.json", "plugin.meta.json", "go.mod", "main.go", "main_test.go", "vectors.json", "README.md"):
        check_regular_file(starter / name, REPO_ROOT)
    go_bin = shutil.which(args.go)
    require(go_bin is not None, f"Go executable not found: {args.go}")

    logs_dir = REPO_ROOT / ".data/logs"
    logs_dir.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=".starter-verify-", dir=logs_dir) as tmp:
        root = Path(tmp)
        cli, _, host_platform = build_aboard_sdk_cli(go_bin, root / "cli", sdks["platform"])
        project = root / "detached-author"
        copy_plugin_sources(starter, project)
        sdk_proxy = root / "sdk-proxy"
        stage_sdk_proxy(sdk_proxy, sdks, ["platform"])

        dl_env = isolated_go_env(root, goproxy=sdk_proxy.as_uri())
        run_cmd([go_bin, "mod", "download", f"{sdks['platform']['module']}@{sdks['platform']['version']}"], project, dl_env)
        env = isolated_go_env(root, goproxy="off")
        run_cmd([go_bin, "vet", "./..."], project, env)
        run_cmd([go_bin, "test", "-count=1", "./..."], project, env)

        for platform in PLATFORMS:
            goos, goarch = platform.split("-")
            pwork = root / f"starter-{platform}"
            pwork.mkdir(parents=True, exist_ok=True)
            worker = pwork / ("worker.exe" if goos == "windows" else "worker")
            run_cmd([go_bin, "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", worker, "."], project, dict(env, GOOS=goos, GOARCH=goarch))
            out_zip = pwork / f"acme.text-metrics-1.0.0-{platform}.zip"
            pin = run_cmd([cli, "pack", "-manifest", project / "manifest.json", "-worker", worker, "-platform", platform, "-out", out_zip], project, env).strip()
            run_cmd([cli, "validate", "-package", out_zip, "-sha256", pin], project, env)
            run_cmd([cli, "test", "-package", out_zip, "-sha256", pin, "-vectors", project / "vectors.json"], project, env)
            print(f"[OK] Starter template {platform} packed & vector-tested: sha256={pin} (host={host_platform})")
    return 0


def cmd_sync_market_template(_args: argparse.Namespace) -> int:
    from tools import market_template_guard

    manifest = market_template_guard.sync_market_template(REPO_ROOT)
    print(
        f"Synced {market_template_guard.TEMPLATE_REL} "
        f"(platformSdk={manifest['platformSdk']}, syncedFiles={len(manifest['syncedFiles'])})."
    )
    return 0


def cmd_check_market_template(_args: argparse.Namespace) -> int:
    from tools import market_template_guard

    info = market_template_guard.validate_market_template(REPO_ROOT)
    print(
        f"Market template security, workflow-isolation, anti-spoof, and zero-drift guards passed "
        f"(workflows={info['workflowsVerified']}, syncedFiles={info['syncedFiles']}, platformSdk={info['platformSdk']})."
    )
    return 0


def cmd_check_upstream_watch(args: argparse.Namespace) -> int:
    from tools import upstream_watch

    report = upstream_watch.scan_upstream_watch(REPO_ROOT, snapshot_path=args.snapshot_file)
    if args.out_json:
        args.out_json.parent.mkdir(parents=True, exist_ok=True)
        args.out_json.write_text(format_json(report), encoding="utf-8", newline="\n")
    if args.out_md:
        args.out_md.parent.mkdir(parents=True, exist_ok=True)
        args.out_md.write_text(upstream_watch.render_markdown_report(report), encoding="utf-8", newline="\n")
    print(
        f"Upstream Watch passed ({report['watchedCount']} watched plugin(s), "
        f"drift={report['driftCount']}, license_changed={report['counts']['license_changed']})."
    )
    if args.fail_on_license_change and report["counts"]["license_changed"] > 0:
        raise GuardError("upstream license change detected; human legal/clean-room review required")
    return 0


def cmd_test_market_template(args: argparse.Namespace) -> int:
    from tools import market_template_guard

    info = market_template_guard.test_market_template_e2e(REPO_ROOT, go_bin=args.go)
    print(
        f"Market template standalone 5-platform offline build, ephemeral Ed25519 sign/verify, "
        f"protected-path lock, and spec scaffold E2E passed "
        f"(platforms={len(info['builtPlatforms'])}, scaffoldedSpec={info['scaffoldedSpecId']})."
    )
    return 0


def cmd_scaffold(args: argparse.Namespace) -> int:
    if getattr(args, "spec", None) is not None:
        from tools import workshop_scaffold

        result = workshop_scaffold.scaffold_from_plugin_spec(
            args.spec,
            args.out,
            repo_root=REPO_ROOT,
        )
        print(
            f"Scaffolded PluginSpecIR/1 plugin {result['id']}@{result['version']} "
            f"(contract={result['contract']}, sdks={result['sdks']}) -> {result['outDir']}"
        )
        return 0

    from tools import plugin_scaffold

    buses = plugin_scaffold.parse_buses_arg(args.buses) if args.buses is not None else None
    result = plugin_scaffold.scaffold_from_gap(
        args.from_gap,
        args.out,
        buses=buses,
        platform=args.platform,
        repo_root=REPO_ROOT,
    )
    print(
        f"Scaffolded external plugin {result['id']}@{result['version']} "
        f"(buses={','.join(result['buses'])}, sdks={result['sdks']}) -> {result['outDir']}"
    )
    return 0


def cmd_dev_build(args: argparse.Namespace) -> int:
    from tools import inspect_plugin_permissions, plugin_scaffold

    target_platform = args.platform or _detect_host_platform()
    result = plugin_scaffold.build_local_plugin(
        args.dir,
        target_platform,
        args.out,
        go_bin=args.go,
        repo_root=REPO_ROOT,
    )
    out_dir = Path(args.out).resolve()
    disclosure_path = out_dir / "permission-disclosure.json"
    disclosure_path.write_text(format_json(result["permissionDisclosure"]), encoding="utf-8", newline="\n")

    diff_summary = ""
    if args.base is not None:
        diff_report = inspect_plugin_permissions.diff_plugin_permissions(
            args.base,
            Path(result["archivePath"]),
            head_sha256=result["sha256"],
            include_schema_compat=True,
        )
        diff_json_path = out_dir / "permission-diff.json"
        diff_md_path = out_dir / "permission-diff.md"
        diff_json_path.write_text(format_json(diff_report), encoding="utf-8", newline="\n")
        diff_md_path.write_text(inspect_plugin_permissions.format_diff_markdown(diff_report), encoding="utf-8", newline="\n")
        diff_summary = (
            f"\n  permissionDiff={diff_json_path} "
            f"(riskDelta={diff_report['riskDelta']}, escalated={diff_report['permissionEscalated']}, breaking={diff_report['breakingChange']})"
        )

    disclosure = result["permissionDisclosure"]
    direct = disclosure["directPermissions"]
    print(
        f"Dev-built plugin package {result['archive']} ({result['size']} bytes, platform={target_platform}) -> {result['archivePath']}\n"
        f"  archiveSha256={result['sha256']}\n"
        f"  workerSha256={result['workerSha256']}\n"
        f"  permissionDisclosure={disclosure_path} (network={direct['network']}, storage={direct['storage']})\n"
        f"  contracts={disclosure['identity']['contracts']}"
        f"{diff_summary}"
    )
    return 0


def cmd_build_local(args: argparse.Namespace) -> int:
    from tools import plugin_scaffold

    result = plugin_scaffold.build_local_plugin(
        args.dir,
        args.platform,
        args.out,
        go_bin=args.go,
        repo_root=REPO_ROOT,
    )
    disclosure = result["permissionDisclosure"]
    direct = disclosure["directPermissions"]
    dd = direct["declarativeData"]
    print(
        f"Built local plugin package {result['archive']} ({result['size']} bytes) -> {result['archivePath']}\n"
        f"  archiveSha256={result['sha256']}\n"
        f"  workerSha256={result['workerSha256']}\n"
        f"  vectorTestPassed={result['vectorTestPassed']}\n"
        f"  permissions: network={direct['network']} storage={direct['storage']} "
        f"declarativeData=(declared={dd['declared']}, read={dd['read']}, writeCas={dd['writeCas']}, mediaRead={dd['mediaRead']})\n"
        f"  contracts={disclosure['identity']['contracts']}"
    )
    return 0


def cmd_local_keygen(args: argparse.Namespace) -> int:
    resolved_go = shutil.which(args.go)
    require(resolved_go is not None, f"Go executable not found: {args.go}")
    tool_dir = (REPO_ROOT / "tools/ledgersign").resolve()
    require((tool_dir / "go.mod").is_file(), f"missing tools/ledgersign module at {tool_dir}")

    out_key = args.out_key.resolve()
    out_pub = args.out_pub.resolve()
    require(not out_key.exists(), f"private key output already exists (refusing to overwrite): {out_key}")

    with tempfile.TemporaryDirectory(prefix=".ledgersign-keygen-") as tmp:
        env = isolated_go_env(Path(tmp), goproxy="off")
        out = run_cmd(
            [
                resolved_go,
                "run",
                "-mod=readonly",
                ".",
                "keygen",
                "-key-id",
                args.key_id,
                "-out-private",
                out_key,
                "-out-public",
                out_pub,
            ],
            tool_dir,
            env,
        ).strip()

    if os.name != "nt":
        os.chmod(out_key, 0o600)

    print(
        f"{out}\n"
        f"  privateKey={out_key}\n"
        f"  publicKeys={out_pub}\n"
        f"WARNING: Keep {out_key} strictly outside Git repositories and never commit or share private keys."
    )
    return 0


def cmd_local_sign(args: argparse.Namespace) -> int:
    require(args.sequence >= 1, "--sequence must be >= 1")
    pkg_path = args.package.resolve()
    require(pkg_path.is_file(), f"package archive not found: {pkg_path}")
    out_path = args.out.resolve()

    resolved_go = shutil.which(args.go)
    require(resolved_go is not None, f"Go executable not found: {args.go}")
    tool_dir = (REPO_ROOT / "tools/ledgersign").resolve()
    require((tool_dir / "go.mod").is_file(), f"missing tools/ledgersign module at {tool_dir}")

    sign_cmd: list[str | Path] = [
        resolved_go,
        "run",
        "-mod=readonly",
        ".",
        "sign-package",
        "-package",
        pkg_path,
        "-out",
        out_path,
        "-sequence",
        str(args.sequence),
    ]
    if args.key_id:
        sign_cmd.extend(["-key-id", args.key_id])
    if args.not_before:
        sign_cmd.extend(["-not-before", args.not_before])
    if args.expires_at:
        sign_cmd.extend(["-expires-at", args.expires_at])
    elif args.ttl_hours > 0:
        sign_cmd.extend(["-ttl-hours", str(args.ttl_hours)])

    if args.key_file:
        key_file = args.key_file.resolve()
        require(key_file.is_file(), f"private key file not found: {key_file}")
        sign_cmd.extend(["-private-key-file", key_file])
    else:
        sign_cmd.extend(["-private-key-env", args.key_env])

    with tempfile.TemporaryDirectory(prefix=".ledgersign-pkg-sign-") as tmp:
        env = isolated_go_env(Path(tmp), goproxy="off")
        if not args.key_file:
            require(bool(os.environ.get(args.key_env, "").strip()), f"signing key environment variable {args.key_env} is empty")
            env[args.key_env] = os.environ[args.key_env]
        sign_out = run_cmd(sign_cmd, tool_dir, env).strip()

        verify_out = ""
        if args.pub_keys is not None:
            pub_keys = args.pub_keys.resolve()
            require(pub_keys.is_file(), f"public keys file not found: {pub_keys}")
            verify_out = run_cmd(
                [
                    resolved_go,
                    "run",
                    "-mod=readonly",
                    ".",
                    "verify-package",
                    "-package",
                    pkg_path,
                    "-sig",
                    out_path,
                    "-keys",
                    pub_keys,
                    "-min-sequence",
                    str(args.sequence),
                ],
                tool_dir,
                env,
            ).strip()

    print(f"{sign_out}\n  signatureFile={out_path}")
    if verify_out:
        print(f"Self-check passed: {verify_out}")
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    p_check = sub.add_parser("check", help="Run static independence, capability, license, signature, and zero-drift guards")
    p_check.add_argument("--require-ledger", action="store_true", help="Require release/plugins.json and valid Ed25519 signature to cover all plugin platforms")
    p_check.add_argument("--skip-signature", action="store_true", help="Skip Ed25519 signature verification (for offline unit tests only)")
    p_check.add_argument("--verify-skill", action="store_true", help="Verify skills/aboard-plugin-author/SKILL.md matches locked SDKs and active contracts")
    p_check.add_argument("--go", default="go", help="Go 1.27.x executable for signature verification")
    p_check.set_defaults(func=cmd_check)

    p_sync_skill = sub.add_parser("sync-skill", help="Sync skills/aboard-plugin-author/SKILL.md with sdk/sdk-locks.json and active contracts")
    p_sync_skill.set_defaults(func=cmd_sync_skill)

    p_vcm = sub.add_parser("verify-custom-market", help="Validate a third-party custom market.json and verify its detached ABOARD-CUSTOM-MARKET/v1 Ed25519 signature")
    p_vcm.add_argument("--market", type=Path, required=True, help="Path to custom market.json")
    p_vcm.add_argument("--sig", type=Path, required=True, help="Path to detached market.json.sig")
    vcm_key = p_vcm.add_mutually_exclusive_group(required=True)
    vcm_key.add_argument("--pub-key", help="Base64-encoded 32-byte Ed25519 public key")
    vcm_key.add_argument("--keys", type=Path, help="Path to Ed25519 public keys JSON file")
    p_vcm.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_vcm.set_defaults(func=cmd_verify_custom_market)

    p_verify_ledger = sub.add_parser("verify-ledger", help="Verify release/plugins.json detached Ed25519 signature against release/root-keys.json")
    p_verify_ledger.add_argument("--min-sequence", type=int, default=1, help="Minimum acceptable monotonic signature sequence number")
    p_verify_ledger.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_verify_ledger.set_defaults(func=cmd_verify_ledger)

    p_sign_ledger = sub.add_parser("sign-ledger", help="Sign release/plugins.json -> release/plugins.json.sig with Ed25519 root key")
    p_sign_ledger.add_argument("--key-id", default="aboard-plugins-root-2026-v1", help="Signing key ID registered in release/root-keys.json")
    key_src = p_sign_ledger.add_mutually_exclusive_group()
    key_src.add_argument("--key-file", type=Path, help="Path to base64-encoded Ed25519 private key file (outside Git)")
    key_src.add_argument("--key-env", default="ABOARD_RELEASE_SIGNING_KEY", help="Env var containing base64-encoded Ed25519 private key")
    p_sign_ledger.add_argument("--sequence", type=int, help="Explicit monotonic sequence number (default: auto-increment previous + 1)")
    p_sign_ledger.add_argument("--force", action="store_true", help="Re-sign even if payloadSha256 matches existing signature")
    p_sign_ledger.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_sign_ledger.set_defaults(func=cmd_sign_ledger)

    p_audit_lic = sub.add_parser("audit-licenses", help="Audit all third-party Go module licenses (block copyleft/restrictive), verify NOTICE/THIRD_PARTY_NOTICES, and optionally emit SPDX 2.3 SBOM")
    p_audit_lic.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_audit_lic.add_argument("--module-proxy", type=Path, help="Offline Go module download cache directory")
    p_audit_lic.add_argument("--fetch-public", action="store_true", help="Allow go mod download from proxy.golang.org (CI)")
    p_audit_lic.add_argument("--sbom-out", type=Path, help="Optional output path for SPDX 2.3 JSON SBOM")
    p_audit_lic.set_defaults(func=cmd_audit_licenses)

    p_audit_vuln = sub.add_parser("audit-vuln", help="Run govulncheck source vulnerability scan across official plugins")
    p_audit_vuln.add_argument("--all", action="store_true", help="Audit all official plugins (default if --plugin is omitted)")
    p_audit_vuln.add_argument("--plugin", action="append", help="Specific plugin slug or ID to audit")
    p_audit_vuln.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_audit_vuln.add_argument("--govulncheck", default="govulncheck", help="Path or command name for govulncheck")
    p_audit_vuln.add_argument("--module-proxy", type=Path, help="Offline Go module download cache directory")
    p_audit_vuln.add_argument("--fetch-public", action="store_true", help="Allow go mod download from proxy.golang.org (CI)")
    p_audit_vuln.add_argument("--vuln-db", help="Optional custom Go vulnerability database URL or file:// directory")
    p_audit_vuln.add_argument("--json-out", type=Path, help="Optional JSON report path")
    p_audit_vuln.set_defaults(func=cmd_audit_vuln)

    p_sync = sub.add_parser("sync-market", help="Regenerate market.json v2 from plugins/<domain>/<slug> and packs/*.pack.json")
    p_sync.set_defaults(func=cmd_sync_market)

    p_export = sub.add_parser(
        "export-offline-pack",
        help="Verify local plugin ZIPs against release/plugins.json and export a self-contained offline pack directory (zero network)",
    )
    p_export.add_argument("--pack", required=True, help="Official pack ID (e.g. aboard.pack.knowledge-local)")
    p_export.add_argument("--platform", choices=PLATFORMS, required=True, help="Target platform")
    p_export.add_argument("--archives-dir", type=Path, required=True, help="Directory containing locally cached/built plugin ZIP archives")
    p_export.add_argument("--out", type=Path, required=True, help="Fresh output directory for verified ZIPs, pack-manifest.json, and SHA256SUMS")
    p_export.add_argument("--include-optional", action="store_true", help="Include optional slots and optionalPlugins in the exported bundle")
    p_export.set_defaults(func=cmd_export_offline_pack)

    p_build = sub.add_parser("build", help="Dual-cache offline reproducible build and live worker probes")
    target = p_build.add_mutually_exclusive_group(required=True)
    target.add_argument("--all", action="store_true", help="Build all official plugins")
    target.add_argument("--plugin", action="append", help="Plugin slug (e.g. agent/eino-adk) or ID")
    target.add_argument("--plugins-json", help="JSON array of plugin slugs/IDs (for CI incremental matrix)")
    p_build.add_argument("--platform", choices=("all", *PLATFORMS), default="all")
    p_build.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_build.add_argument("--module-proxy", type=Path, help="Offline Go module download cache directory")
    p_build.add_argument("--fetch-public", action="store_true", help="Allow go mod download from proxy.golang.org before offline build (CI)")
    p_build.add_argument("--skip-probes", action="store_true", help="Skip live worker runtime probes")
    p_build.add_argument("--out", type=Path, required=True, help="Fresh output directory for verified ZIPs and SHA256SUMS")
    p_build.add_argument("--record-release-tag", help="Record built archive digests in release/plugins.json under this release tag")
    p_build.add_argument("--replace-unreleased", action="store_true", help="Allow updating existing pre-tag entries in release/plugins.json")
    p_build.add_argument(
        "--record-missing-only",
        action="store_true",
        help="Preserve all existing immutable entries in release/plugins.json and append only missing (id, version, platform) entries",
    )
    p_build.add_argument("--verify-ledger-tag", help="Verify all built archive digests and sizes match release/plugins.json for this release tag")
    p_build.add_argument(
        "--allow-prior-tags",
        action="store_true",
        help="When verifying a bundle tag, allow already-published entries belonging to earlier release tags while strictly verifying all entries for --verify-ledger-tag",
    )
    p_build.set_defaults(func=cmd_build)

    p_changed = sub.add_parser("changed-plugins", help="Compute incremental PR build scope from git diff paths")
    p_changed.add_argument("--base", default="HEAD~1", help="Base git ref/SHA")
    p_changed.add_argument("--head", default="HEAD", help="Head git ref/SHA")
    p_changed.add_argument("--paths", nargs="*", help="Explicit list of changed paths instead of running git diff")
    p_changed.add_argument("--no-expand-knowledge", action="store_true", help="Do not expand single knowledge plugin changes to the 7-plugin matrix")
    p_changed.add_argument("--github-output", type=Path, help="Append mode/plugins_json/changed_count to GITHUB_OUTPUT")
    p_changed.set_defaults(func=cmd_changed_plugins)

    p_rel_tag = sub.add_parser("resolve-release-tag", help="Parse a bundle (vX.Y.Z) or single-plugin (<id>-vX.Y.Z) release tag into build targets")
    p_rel_tag.add_argument("--tag", required=True, help="Git release tag")
    p_rel_tag.add_argument("--github-output", type=Path, help="Append release_tag/mode/plugins_json to GITHUB_OUTPUT")
    p_rel_tag.set_defaults(func=cmd_resolve_release_tag)

    p_tpl = sub.add_parser("test-template", help="Build and vector-test templates/plugin-starter in a detached directory")
    p_tpl.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_tpl.set_defaults(func=cmd_test_template)

    p_smt = sub.add_parser("sync-market-template", help="Sync shared tooling, LICENSE, and locked SDK digests into templates/market-template/")
    p_smt.set_defaults(func=cmd_sync_market_template)

    p_cmt = sub.add_parser("check-market-template", help="Verify templates/market-template/ workflow signing-key isolation, anti-spoof, and zero-drift guards")
    p_cmt.set_defaults(func=cmd_check_market_template)

    p_tmt = sub.add_parser("test-market-template", help="Run standalone temp-copy 5-platform build, ephemeral custom-market sign/verify, and example-spec scaffold E2E")
    p_tmt.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_tmt.set_defaults(func=cmd_test_market_template)

    p_uw = sub.add_parser("check-upstream-watch", help="Scan plugin.meta.json#upstreamWatch baselines against optional offline snapshot")
    p_uw.add_argument("--snapshot-file", type=Path, help="Optional offline observed upstream snapshot JSON")
    p_uw.add_argument("--out-json", type=Path, help="Optional JSON report path")
    p_uw.add_argument("--out-md", type=Path, help="Optional Markdown report path")
    p_uw.add_argument("--fail-on-license-change", action="store_true", help="Fail if any upstream license changed")
    p_uw.set_defaults(func=cmd_check_upstream_watch)

    p_scaffold = sub.add_parser("scaffold", help="Scaffold an offline Go plugin from --spec (PluginSpecIR/1) or --from-gap (aboard.plugin-gap-spec/1)")
    scaffold_src = p_scaffold.add_mutually_exclusive_group(required=True)
    scaffold_src.add_argument("--from-gap", type=Path, help="Path to aboard.plugin-gap-spec/1 JSON file")
    scaffold_src.add_argument("--spec", type=Path, help="Path to PluginSpecIR/1 JSON file")
    p_scaffold.add_argument("--out", type=Path, required=True, help="Output directory for generated plugin project")
    p_scaffold.add_argument("--buses", help="Comma-separated bus list override for --from-gap (tool,daemon,webhook,ui)")
    p_scaffold.add_argument("--platform", choices=PLATFORMS, default="windows-amd64", help="Default target platform")
    p_scaffold.set_defaults(func=cmd_scaffold)

    p_dev_build = sub.add_parser("dev-build", help="Fast single-platform offline build + unit/testkit run + permission disclosure report")
    p_dev_build.add_argument("--dir", type=Path, required=True, help="Standalone plugin source directory")
    p_dev_build.add_argument("--platform", choices=PLATFORMS, help="Target platform (default: current host platform)")
    p_dev_build.add_argument("--out", type=Path, required=True, help="Fresh output directory for ZIP, build-manifest.json, and permission-disclosure.json")
    p_dev_build.add_argument("--base", type=Path, help="Optional base ZIP or manifest.json to emit permission-diff.json and permission-diff.md")
    p_dev_build.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_dev_build.set_defaults(func=cmd_dev_build)

    p_build_local = sub.add_parser("build-local", help="Build, test, pack, validate, and inspect a standalone local plugin directory offline")
    p_build_local.add_argument("--dir", type=Path, required=True, help="Standalone plugin source directory")
    p_build_local.add_argument("--platform", choices=PLATFORMS, required=True, help="Target platform")
    p_build_local.add_argument("--out", type=Path, required=True, help="Output directory for built ZIP, SHA256SUMS, and build-manifest.json")
    p_build_local.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_build_local.set_defaults(func=cmd_build_local)

    p_lkeygen = sub.add_parser("local-keygen", help="Generate an Ed25519 local signing keypair via tools/ledgersign")
    p_lkeygen.add_argument("--key-id", required=True, help="Unique local signing key identifier")
    p_lkeygen.add_argument("--out-key", type=Path, required=True, help="Output path for private key JSON (keep outside Git)")
    p_lkeygen.add_argument("--out-pub", type=Path, required=True, help="Output path for public key JSON")
    p_lkeygen.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_lkeygen.set_defaults(func=cmd_local_keygen)

    p_lsign = sub.add_parser("local-sign", help="Sign a local plugin ZIP archive with Ed25519 via tools/ledgersign sign-package")
    p_lsign.add_argument("--package", type=Path, required=True, help="Path to packed plugin .zip archive")
    p_lsign.add_argument("--out", type=Path, required=True, help="Output path for package signature JSON")
    lkey_src = p_lsign.add_mutually_exclusive_group(required=True)
    lkey_src.add_argument("--key-file", type=Path, help="Path to Ed25519 private key JSON file")
    lkey_src.add_argument("--key-env", help="Environment variable containing Ed25519 private key JSON")
    p_lsign.add_argument("--sequence", type=int, default=1, help="Monotonic package signature sequence (>= 1, default: 1)")
    p_lsign.add_argument("--ttl-hours", type=int, default=720, help="Signature validity duration in hours (default: 720; ignored if --expires-at is set)")
    p_lsign.add_argument("--key-id", help="Optional keyId override")
    p_lsign.add_argument("--not-before", help="Optional RFC3339 notBefore timestamp")
    p_lsign.add_argument("--expires-at", help="Optional explicit RFC3339 expiresAt timestamp")
    p_lsign.add_argument("--pub-keys", type=Path, help="Optional public keys JSON for immediate verify-package self-check")
    p_lsign.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_lsign.set_defaults(func=cmd_local_sign)
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return args.func(args)
    except GuardError as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
