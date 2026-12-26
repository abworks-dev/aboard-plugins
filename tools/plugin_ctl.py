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

from tools.probes import knowledge_matrix  # noqa: E402

OFFICIAL_SOURCE_PREFIX = "github.com/abworks-dev/aboard-plugins/"
PLATFORMS = ("windows-amd64", "linux-amd64", "darwin-arm64", "darwin-amd64")
ALLOWED_PLATFORM_SDKS = ("v2.4.0", "v2.5.0")
ALLOWED_CATEGORIES = {
    "workflow-integration": {"aboard.tool/2"},
    "knowledge-capability": {"aboard.knowledge-runtime/1"},
    "agent-runtime": {"aboard.agent-runtime/1"},
    "notification-channel": {"aboard.notification-channel/1"},
    "business": {"aboard.tool/2"},
}
NOTIFICATION_CHANNEL_CONTRACT = "aboard.notification-channel/1"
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
            else:
                require(set(dom.keys()) == {"id", "label", "contract"}, f"{rel}: invalid domain entry")
            require(ID_PATTERN.fullmatch(dom["id"]), f"{rel}: invalid domain id {dom['id']!r}")
            require(dom["contract"] in ALLOWED_CATEGORIES[category], f"{rel}: domain contract {dom['contract']!r} incompatible with category {category!r}")
            domain_ids.append(dom["id"])
            if dom["contract"] not in contracts:
                contracts.append(dom["contract"])
        if actions and "aboard.tool/2" not in contracts:
            contracts.append("aboard.tool/2")

        if "maxFrameBytes" in manifest:
            mfb = manifest["maxFrameBytes"]
            require(
                isinstance(mfb, int) and not isinstance(mfb, bool) and 4096 <= mfb <= (32 << 20),
                f"{rel}: manifest.maxFrameBytes must be an integer in [4096, 33554432]",
            )

        if "permissions" in manifest:
            perms = manifest["permissions"]
            require(isinstance(perms, dict) and set(perms.keys()) <= {"storage", "network"}, f"{rel}: invalid manifest.permissions")
            if "storage" in perms:
                st = perms["storage"]
                require(
                    isinstance(st, list) and len(set(st)) == len(st) and all(x in ("kv", "files") for x in st),
                    f"{rel}: manifest.permissions.storage must contain unique values from ['kv', 'files']",
                )
            if "network" in perms:
                require(isinstance(perms["network"], bool), f"{rel}: manifest.permissions.network must be a boolean")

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
                and 1 <= len(allowed_ui_actions) <= 32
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
        require(isinstance(build_cfg, dict) and isinstance(build_cfg.get("entry"), str) and isinstance(build_cfg.get("sdks"), list), f"{rel}: missing build config")
        if build_cfg.get("thirdPartyProxy"):
            require(pid in notice_text, f"{rel}: plugin with third-party dependencies must be attributed in root NOTICE ({pid})")
            require(
                pid in third_party_text,
                f"{rel}: plugin with third-party dependencies must be attributed in root THIRD_PARTY_NOTICES.txt ({pid})",
            )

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


def generate_market_doc(records: list[dict], packs: list[dict] | None = None) -> dict:
    doc: dict = {
        "version": 2,
        "kind": "plugins",
        "items": [
            {
                "id": r["id"],
                "title": r["title"],
                "version": r["version"],
                "format": "aboard.plugin.v2",
                "category": r["category"],
                "tags": r["tags"],
                "domains": r["domains"],
                "contracts": r["contracts"],
                "summary": r["summary"],
                "license": r["license"],
                "path": r["rel"],
                "readme": r["readme"],
                "changelog": r["changelog"],
                "updatedAt": r["updatedAt"],
                "compatibility": r["compatibility"],
                "platforms": r["platforms"],
                "versions": r["versions"],
            }
            for r in records
        ],
    }
    if packs:
        doc["packs"] = [
            {
                "id": p["id"],
                "title": p["title"],
                "summary": p["summary"],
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


def stage_sdk_proxy(proxy_dir: Path, sdks: dict[str, dict], keys: list[str]) -> None:
    for key in keys:
        require(key in sdks, f"unknown SDK key {key!r}")
        item = sdks[key]
        module = item["module"]
        version = item["version"]
        data = item["bytes"]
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
        run_cmd(
            [go_bin, "build", *BUILD_FLAGS, f"-ldflags={ldflags}", "-o", worker_path, record["build"]["entry"]],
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
    validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
    packs = load_and_validate_packs(records, REPO_ROOT)
    readme_count = validate_readme_hygiene(REPO_ROOT)
    validate_market_and_release_ledger(
        records,
        REPO_ROOT,
        packs=packs,
        require_ledger=args.require_ledger,
        verify_signature=not args.skip_signature,
        go_bin=args.go,
    )
    print(
        f"All static, license, independence, README hygiene ({readme_count} docs), pack ({len(packs)} packs), "
        f"signature, and zero-drift guards passed ({len(records)} official plugins)."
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


def update_release_ledger(built: list[dict], release_tag: str, *, replace_unreleased: bool) -> None:
    require(RELEASE_TAG_PATTERN.fullmatch(release_tag), f"invalid release tag: {release_tag!r}")
    ledger_path = REPO_ROOT / "release/plugins.json"
    existing_map: dict[tuple[str, str, str], dict] = {}
    existing_yanked: list | None = None
    if ledger_path.exists():
        doc = read_json(ledger_path)
        if isinstance(doc, dict) and isinstance(doc.get("packages"), list):
            for entry in doc["packages"]:
                existing_map[(entry["id"], entry["version"], entry["platform"])] = entry
        if isinstance(doc, dict) and isinstance(doc.get("yanked"), list):
            existing_yanked = doc["yanked"]

    for pkg in built:
        key = (pkg["id"], pkg["version"], pkg["platform"])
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

    ordered = [existing_map[k] for k in sorted(existing_map.keys())]
    ledger_doc: dict = {"version": 1, "packages": ordered}
    if existing_yanked:
        ledger_doc["yanked"] = existing_yanked
    ledger_path.parent.mkdir(parents=True, exist_ok=True)
    ledger_path.write_text(format_json(ledger_doc), encoding="utf-8", newline="\n")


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


def verify_built_against_ledger(built: list[dict], release_tag: str, repo_root: Path = REPO_ROOT) -> None:
    """Verify every built archive matches the signed release/plugins.json entry for release_tag."""
    ledger_path = repo_root / "release/plugins.json"
    check_regular_file(ledger_path, repo_root)
    doc = read_json(ledger_path)
    require(isinstance(doc, dict) and isinstance(doc.get("packages"), list), "invalid release/plugins.json")
    by_key = {(e["id"], e["version"], e["platform"]): e for e in doc["packages"]}
    require(len(built) > 0, "no archives built to verify against release/plugins.json")
    for pkg in built:
        key = (pkg["id"], pkg["version"], pkg["platform"])
        entry = by_key.get(key)
        require(entry is not None, f"built archive {key} is missing from release/plugins.json")
        require(
            entry["releaseTag"] == release_tag
            and entry["archive"] == pkg["archive"]
            and entry["sha256"] == pkg["sha256"]
            and entry["size"] == pkg["size"]
            and entry["workerSha256"] == pkg["workerSha256"],
            f"built archive {key} differs from signed release/plugins.json entry for tag {release_tag!r}",
        )


def cmd_build(args: argparse.Namespace) -> int:
    sdks = validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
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
        for rec in selected:
            plats = [p for p in req_platforms if p in rec["platforms"]]
            if not plats:
                continue
            print(f"==> Building & dual-cache verifying {rec['id']}@{rec['version']} ({', '.join(plats)})", flush=True)
            round1 = build_plugin_round(
                go_bin, cli, rec, sdks, third_party_uri, plats, host_platform, root / f"{rec['id']}-r1", cache_r1, run_probes=not args.skip_probes
            )
            round2 = build_plugin_round(
                go_bin, cli, rec, sdks, third_party_uri, plats, host_platform, root / f"{rec['id']}-r2", cache_r2, run_probes=False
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
        update_release_ledger(all_built, args.record_release_tag, replace_unreleased=args.replace_unreleased)
        print(f"Recorded {len(all_built)} packages in release/plugins.json under tag {args.record_release_tag!r}.")

    if args.verify_ledger_tag:
        verify_built_against_ledger(all_built, args.verify_ledger_tag, REPO_ROOT)
        print(f"Verified all {len(all_built)} built archive(s) match release/plugins.json for tag {args.verify_ledger_tag!r}.")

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


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    p_check = sub.add_parser("check", help="Run static independence, capability, license, signature, and zero-drift guards")
    p_check.add_argument("--require-ledger", action="store_true", help="Require release/plugins.json and valid Ed25519 signature to cover all plugin platforms")
    p_check.add_argument("--skip-signature", action="store_true", help="Skip Ed25519 signature verification (for offline unit tests only)")
    p_check.add_argument("--go", default="go", help="Go 1.27.x executable for signature verification")
    p_check.set_defaults(func=cmd_check)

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
    p_build.add_argument("--verify-ledger-tag", help="Verify all built archive digests and sizes match release/plugins.json for this release tag")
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
