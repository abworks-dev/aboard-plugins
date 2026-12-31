#!/usr/bin/env python3
"""Offline static pre-install permission & side-effect disclosure CLI for Aboard v2 plugins.

Reads a single Aboard v2 plugin .zip archive entirely in memory after verifying
its caller-supplied expected lowercase SHA-256 digest. Never executes code inside
the archive, never extracts files to disk, never accesses network or user data,
and never treats static disclosure as cryptographic signature verification,
release ledger verification, or installation/workspace/execution authority.

Usage:
    python -B tools/inspect_plugin_permissions.py <package.zip> --sha256 <64-hex>
"""

from __future__ import annotations

import argparse
from hashlib import sha256
import hmac
import io
import json
import math
import os
from pathlib import Path
import re
import stat
import struct
import sys
from typing import Any
import unicodedata
import zipfile
import zlib

SCHEMA_VERSION = "aboard.plugin-permission-disclosure/1"
DIFF_SCHEMA_VERSION = "aboard.plugin-permission-diff/1"
MANIFEST_FORMAT = "aboard.plugin.v2"

RISK_LEVEL_ORDER = {"none": 0, "low": 1, "elevated": 2, "breaking": 3}
ALLOWED_MANAGED_RUNTIME_KEYS = frozenset(
    {
        "runtimeId",
        "pinnedArtifacts",
        "upstreamLicense",
        "isolationProfile",
        "loopbackBinding",
        "healthProbe",
        "backupSpec",
    }
)

MAX_ARCHIVE_BYTES = 64 << 20  # 64 MiB (matches pluginsdk/v2 MaxArchive)
MAX_MANIFEST_BYTES = 1 << 20  # 1 MiB (matches pluginsdk/v2 sdkJSONMaxBytes)
MAX_ARCHIVE_ENTRIES = 3  # manifest.json, worker[.exe], optional ui/index.html

UI_APP_CANONICAL_ENTRY = "ui/index.html"
UI_APP_MAX_BYTES = 256 * 1024  # 256 KiB (matches pluginsdk/v2 UIAppMaxBytes)
UI_APP_MAX_ACTIONS = 32

DEFAULT_MAX_FRAME_BYTES = 1 << 20  # 1 MiB
MIN_CONFIGURABLE_FRAME_BYTES = 4 << 10  # 4 KiB
MAX_CONFIGURABLE_FRAME_BYTES = 32 << 20  # 32 MiB

SDK_JSON_MAX_DEPTH = 32
SDK_JSON_MAX_FIELDS = 64

SCHEMA_MAX_STRING_LENGTH = 65536
SCHEMA_MAX_DEPTH = 8
SCHEMA_MAX_NODES = 256
SCHEMA_MAX_ARRAY_ITEMS = 1024
MAX_SAFE_INTEGER = (1 << 53) - 1

SUPPORTED_PLATFORMS = frozenset(
    {
        "windows-amd64",
        "linux-amd64",
        "linux-arm64",
        "darwin-arm64",
        "darwin-amd64",
    }
)

WORKFLOW_DOMAIN_CONTRACT = "aboard.workflow-runtime/1"
KNOWLEDGE_DOMAIN_CONTRACT = "aboard.knowledge-runtime/1"
AGENT_DOMAIN_CONTRACT = "aboard.agent-runtime/1"
STUDIO_DOMAIN_CONTRACT = "aboard.workflow-studio/1"
NOTIFICATION_CHANNEL_DOMAIN_CONTRACT = "aboard.notification-channel/1"
WORKSPACE_BUILDER_DOMAIN_CONTRACT = "aboard.workspace-builder/1"
CONNECTOR_DAEMON_DOMAIN_CONTRACT = "aboard.connector-daemon/1"
CONNECTOR_WEBHOOK_DOMAIN_CONTRACT = "aboard.connector-webhook/1"
WORKFLOW_PROVIDER_DOMAIN_CONTRACT = "aboard.workflow-provider/1"
KNOWLEDGE_PROVIDER_DOMAIN_CONTRACT = "aboard.knowledge-provider/1"

WORKSPACE_ONLY_DOMAIN_CONTRACTS = frozenset(
    {
        WORKFLOW_DOMAIN_CONTRACT,
        KNOWLEDGE_DOMAIN_CONTRACT,
        AGENT_DOMAIN_CONTRACT,
        STUDIO_DOMAIN_CONTRACT,
        CONNECTOR_DAEMON_DOMAIN_CONTRACT,
        CONNECTOR_WEBHOOK_DOMAIN_CONTRACT,
        WORKFLOW_PROVIDER_DOMAIN_CONTRACT,
        KNOWLEDGE_PROVIDER_DOMAIN_CONTRACT,
    }
)
DUAL_SCOPE_DOMAIN_CONTRACTS = frozenset({NOTIFICATION_CHANNEL_DOMAIN_CONTRACT})
CONSOLE_ONLY_DOMAIN_CONTRACTS = frozenset({WORKSPACE_BUILDER_DOMAIN_CONTRACT})
ALL_DOMAIN_CONTRACTS = (
    WORKSPACE_ONLY_DOMAIN_CONTRACTS
    | DUAL_SCOPE_DOMAIN_CONTRACTS
    | CONSOLE_ONLY_DOMAIN_CONTRACTS
)

ALLOWED_SCOPES = frozenset({"console", "workspace", "both"})
ALLOWED_STORAGE_PERMISSIONS = frozenset({"kv", "files"})
ALLOWED_DEPENDENCY_RELATIONS = frozenset(
    {"required", "optional", "recommended", "soft-conflict", "conflict"}
)
ALLOWED_MANIFEST_KEYS = frozenset(
    {
        "format",
        "id",
        "version",
        "publisher",
        "source",
        "license",
        "platform",
        "workerSha256",
        "maxFrameBytes",
        "permissions",
        "connectorDaemon",
        "uiApp",
        "uiAppSha256",
        "actions",
        "domains",
        "dependencies",
    }
)
ALLOWED_PERMISSION_KEYS = frozenset({"storage", "network", "declarativeData"})
ALLOWED_DECLARATIVE_DATA_KEYS = frozenset({"read", "writeCas", "mediaRead"})
ALLOWED_CONNECTOR_DAEMON_KEYS = frozenset(
    {
        "heartbeatIntervalMs",
        "maxEventBytes",
        "maxEventsPerMinute",
        "declaredTopics",
        "requiredSecretKeys",
        "supportsActionDispatch",
    }
)
CONNECTOR_TOPIC_ALLOWED_PREFIXES = ("connector.message.", "plugin.custom.")
CONNECTOR_TOPIC_SEGMENT_RE = re.compile(r"^[a-z0-9][a-z0-9_-]{0,31}$")
CONNECTOR_SECRET_KEY_RE = re.compile(r"^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$")
REQUIRED_UI_APP_KEYS = frozenset({"title", "entry", "allowedActions"})
ALLOWED_UI_APP_KEYS = REQUIRED_UI_APP_KEYS | frozenset({"maxBytes", "allowForms"})
REQUIRED_ACTION_KEYS = frozenset({"id", "label", "scope", "input", "output"})
REQUIRED_DEPENDENCY_KEYS = frozenset({"packageId", "version", "digest", "relation"})
ALLOWED_SCHEMA_KEYS = frozenset({"type", "properties", "required", "additionalProperties"})
ALLOWED_PROPERTY_KEYS = frozenset(
    {
        "type",
        "maxLength",
        "minimum",
        "maximum",
        "items",
        "maxItems",
        "properties",
        "required",
        "additionalProperties",
    }
)

DIGEST_RE = re.compile(r"^[0-9a-f]{64}$")
ID_RE = re.compile(r"^[a-z][a-z0-9]*(?:[.-][a-z][a-z0-9]*)*$")
VERSION_RE = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$")
SCHEMA_FIELD_NAME_RE = re.compile(r"^[A-Za-z][A-Za-z0-9_-]{0,63}$")
UI_APP_FORBIDDEN_TAG_RE = re.compile(
    rb"<(?:base|meta|iframe|object|embed)\b",
    re.IGNORECASE,
)
UI_APP_SENSITIVE_RE = re.compile(
    rb"\bBearer\s+[A-Za-z0-9._~+/-]+=*|X-Aboard-(?:Web-Session|CSRF)|aboard\.web-continuation|document\.cookie|localStorage",
    re.IGNORECASE,
)


class InspectionError(RuntimeError):
    """Raised when pre-install static inspection fails closed."""

    def __init__(self, code: str, message: str) -> None:
        super().__init__(message)
        self.code = code
        self.message = message


def _fail(code: str, message: str) -> None:
    raise InspectionError(code, message) from None


def _sha256_bytes(data: bytes) -> str:
    return sha256(data).hexdigest()


def _is_strict_int(value: Any) -> bool:
    return isinstance(value, int) and not isinstance(value, bool)


def _is_strict_number(value: Any) -> bool:
    return isinstance(value, (int, float)) and not isinstance(value, bool)


def _is_valid_id(value: Any) -> bool:
    return isinstance(value, str) and len(value) <= 96 and ID_RE.fullmatch(value) is not None


def _is_valid_version(value: Any) -> bool:
    return isinstance(value, str) and len(value) <= 48 and VERSION_RE.fullmatch(value) is not None


def _is_valid_digest(value: Any) -> bool:
    return isinstance(value, str) and DIGEST_RE.fullmatch(value) is not None


def _has_control_or_format_char(text: str) -> bool:
    for ch in text:
        cat = unicodedata.category(ch)
        if cat in ("Cc", "Cf"):
            return True
    return False


def _is_valid_text(value: Any, limit: int) -> bool:
    if not isinstance(value, str):
        return False
    encoded = value.encode("utf-8", errors="surrogatepass")
    try:
        encoded.decode("utf-8")
    except UnicodeDecodeError:
        return False
    return (
        len(encoded) > 0
        and len(encoded) <= limit
        and value.strip() == value
        and not _has_control_or_format_char(value)
    )


def _scope_allows(declared: str, target: str) -> bool:
    return target in ("console", "workspace") and (declared == target or declared == "both")


def _target_scopes_for(scope: str) -> list[str]:
    if scope == "both":
        return ["console", "workspace"]
    if scope in ("console", "workspace"):
        return [scope]
    return []


def _worker_entry_for(platform: str) -> str:
    return "worker.exe" if platform == "windows-amd64" else "worker"


def read_regular_archive(path: Path, expected_sha256: str) -> tuple[bytes, str]:
    """Read a single regular .zip file into memory and verify its SHA-256 digest."""
    if not _is_valid_digest(expected_sha256):
        _fail("invalid_sha256", "--sha256 must be 64 lowercase hexadecimal characters")

    if path.suffix.lower() != ".zip":
        _fail("invalid_archive_extension", "input package must be a single .zip file")

    try:
        linfo = os.lstat(path)
    except OSError:
        _fail("unreadable_file", 'cannot stat package file')

    reparse_attr = getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0)
    file_attrs = getattr(linfo, "st_file_attributes", 0) or 0
    is_reparse = bool(file_attrs & reparse_attr)
    if stat.S_ISLNK(linfo.st_mode) or is_reparse or not stat.S_ISREG(linfo.st_mode):
        _fail("non_regular_file", "input package must be a regular file (symlinks, directories, and special files are rejected)")

    if linfo.st_size <= 0 or linfo.st_size > MAX_ARCHIVE_BYTES:
        _fail("archive_size_out_of_bounds", f"package size must be between 1 and {MAX_ARCHIVE_BYTES} bytes")

    flags = os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NOFOLLOW", 0)
    try:
        fd = os.open(path, flags)
    except OSError:
        _fail("unreadable_file", 'cannot open package file')

    chunks: list[bytes] = []
    total = 0
    try:
        finfo = os.fstat(fd)
        if not stat.S_ISREG(finfo.st_mode):
            _fail("non_regular_file", "opened package descriptor is not a regular file")
        if linfo.st_ino and finfo.st_ino and (finfo.st_dev, finfo.st_ino) != (linfo.st_dev, linfo.st_ino):
            _fail("file_changed_during_open", "package file identity changed during open")
        if finfo.st_size <= 0 or finfo.st_size > MAX_ARCHIVE_BYTES:
            _fail("archive_size_out_of_bounds", f"package size must be between 1 and {MAX_ARCHIVE_BYTES} bytes")

        while True:
            chunk = os.read(fd, 1 << 20)
            if not chunk:
                break
            total += len(chunk)
            if total > MAX_ARCHIVE_BYTES:
                _fail("archive_size_out_of_bounds", f"package exceeds maximum allowed {MAX_ARCHIVE_BYTES} bytes")
            chunks.append(chunk)
    finally:
        os.close(fd)

    if total != finfo.st_size:
        _fail("file_changed_during_read", "package size changed while reading")

    raw = b"".join(chunks)
    actual_sha256 = _sha256_bytes(raw)
    if not hmac.compare_digest(actual_sha256, expected_sha256):
        _fail(
            "archive_sha256_mismatch",
            'archive SHA-256 mismatch',
        )
    return raw, actual_sha256


def _validate_zip_entry_name(name: str) -> None:
    if not name:
        _fail("invalid_entry_name", "archive contains an empty entry name")
    if "\x00" in name or "\\" in name:
        _fail("path_traversal", 'forbidden path separator or NUL byte in entry name')
    if _has_control_or_format_char(name):
        _fail("invalid_entry_name", 'control or format character forbidden in entry name')
    if name.startswith("/") or name.endswith("/"):
        _fail("path_traversal", 'absolute or directory entry path forbidden')
    if ":" in name:
        _fail("path_traversal", 'drive or colon syntax forbidden in entry name')
    try:
        name.encode("ascii")
    except UnicodeEncodeError:
        _fail("invalid_entry_name", 'non-ASCII archive entry name forbidden')
    parts = name.split("/")
    for part in parts:
        if part in ("", ".", ".."):
            _fail("path_traversal", 'path traversal or empty segment forbidden in entry name')


def _validate_zip_entry_regular_file(info: zipfile.ZipInfo) -> None:
    if info.is_dir():
        _fail("non_regular_entry", 'directory entry forbidden in plugin archive')
    unix_mode = (info.external_attr >> 16) & 0xFFFF
    file_type = stat.S_IFMT(unix_mode)
    if file_type != 0 and file_type != stat.S_IFREG:
        _fail("non_regular_entry", 'non-regular POSIX entry (e.g. symlink/device/dir) forbidden')
    dos_attr = info.external_attr & 0xFF
    if dos_attr & 0x18:  # MS-DOS directory (0x10) or volume label (0x08)
        _fail("non_regular_entry", 'non-regular MS-DOS entry attribute forbidden')


def _extract_verified_entries_in_memory(raw: bytes) -> dict[str, bytes]:
    """Statically parse and validate ZIP structure and entries strictly in memory."""
    if len(raw) < 22 or len(raw) > MAX_ARCHIVE_BYTES:
        _fail("suspicious_archive", "archive size is outside valid bounds")
    if not raw.startswith(b"PK\x03\x04"):
        _fail("suspicious_archive", "archive has prepended bytes or does not begin with a ZIP local header")

    try:
        zf = zipfile.ZipFile(io.BytesIO(raw), "r")
    except (zipfile.BadZipFile, zipfile.LargeZipFile, ValueError, OSError):
        _fail("invalid_zip", 'invalid ZIP archive')

    with zf:
        if zf.comment:
            _fail("suspicious_archive", "non-empty ZIP archive comment is forbidden")

        infos = zf.infolist()
        if len(infos) == 0:
            _fail("suspicious_archive", "empty ZIP archive")
        if len(infos) > MAX_ARCHIVE_ENTRIES:
            _fail(
                "suspicious_archive",
                f"archive contains {len(infos)} entries; maximum allowed for v2 plugin packages is {MAX_ARCHIVE_ENTRIES}",
            )

        seen_exact: set[str] = set()
        seen_folded: set[str] = set()
        total_uncompressed = 0

        for info in infos:
            name = info.filename
            _validate_zip_entry_name(name)
            folded = name.lower()
            if name in seen_exact or folded in seen_folded:
                _fail("duplicate_entry", 'duplicate or case-colliding archive entry')
            seen_exact.add(name)
            seen_folded.add(folded)

            _validate_zip_entry_regular_file(info)

            if info.flag_bits & 0x1 or info.flag_bits & 0x40:
                _fail("suspicious_archive", 'encrypted ZIP entry forbidden')
            if info.flag_bits & 0x8:
                _fail("suspicious_archive", 'ZIP data descriptor flag forbidden')
            if info.flag_bits & ~0x800:
                _fail("suspicious_archive", 'unsupported ZIP flag bits')

            if info.compress_type != zipfile.ZIP_STORED:
                _fail(
                    "suspicious_archive",
                    f"non-stored ZIP compression method ({info.compress_type}) forbidden; v2 packages must use ZIP_STORED",
                )
            if info.file_size <= 0 or info.compress_size != info.file_size:
                _fail("suspicious_archive", 'invalid or mismatched entry sizes')
            if info.comment:
                _fail("suspicious_archive", 'ZIP entry comment forbidden')

            total_uncompressed += info.file_size
            if total_uncompressed > MAX_ARCHIVE_BYTES:
                _fail("archive_size_out_of_bounds", "total uncompressed size exceeds 64 MiB limit")

        # Contiguous structural verification from offset 0 through LFH -> CDH -> EOCD
        # Prevents prepended data, hidden local headers, overlapping entries, LFH/CDH spoofing, and trailing data.
        entries: dict[str, bytes] = {}
        offset = 0
        for info in infos:
            if info.header_offset != offset:
                _fail("suspicious_archive", 'non-contiguous or overlapping local header offset')
            if offset + 30 > len(raw) or raw[offset : offset + 4] != b"PK\x03\x04":
                _fail("suspicious_archive", 'corrupt local file header signature')
            (
                _ver_needed,
                lfh_flags,
                lfh_method,
                _lfh_time,
                _lfh_date,
                lfh_crc,
                lfh_comp_size,
                lfh_uncomp_size,
                lfh_name_len,
                lfh_extra_len,
            ) = struct.unpack_from("<HHHHHIIIHH", raw, offset + 4)

            if (
                lfh_flags != info.flag_bits
                or lfh_method != info.compress_type
                or lfh_crc != info.CRC
                or lfh_comp_size != info.compress_size
                or lfh_uncomp_size != info.file_size
            ):
                _fail("suspicious_archive", 'local header and central directory mismatch')

            name_start = offset + 30
            name_end = name_start + lfh_name_len
            data_start = name_end + lfh_extra_len
            data_end = data_start + info.file_size
            if data_end > len(raw):
                _fail("suspicious_archive", 'truncated entry payload')

            try:
                lfh_name = raw[name_start:name_end].decode("utf-8")
            except UnicodeDecodeError:
                _fail("suspicious_archive", "invalid UTF-8 in local file header name")
            _validate_zip_entry_name(lfh_name)
            if lfh_name != info.filename:
                _fail("suspicious_archive", 'local and central directory filenames differ')

            payload = raw[data_start:data_end]
            if (zlib.crc32(payload) & 0xFFFFFFFF) != info.CRC:
                _fail("corrupt_archive", 'CRC-32 mismatch for entry')

            entries[info.filename] = payload
            offset = data_end

        cd_start = offset
        for idx, info in enumerate(infos):
            if offset + 46 > len(raw) or raw[offset : offset + 4] != b"PK\x01\x02":
                _fail("suspicious_archive", f"missing or misaligned central directory record at index {idx}")
            cd_name_len, cd_extra_len, cd_comment_len = struct.unpack_from("<HHH", raw, offset + 28)
            record_end = offset + 46 + cd_name_len + cd_extra_len + cd_comment_len
            if record_end > len(raw):
                _fail("suspicious_archive", "truncated central directory record")
            try:
                cd_name = raw[offset + 46 : offset + 46 + cd_name_len].decode("utf-8")
            except UnicodeDecodeError:
                _fail("suspicious_archive", "invalid UTF-8 in central directory filename")
            _validate_zip_entry_name(cd_name)
            if cd_name != info.filename:
                _fail("suspicious_archive", 'raw central directory filename differs from parsed entry')
            offset = record_end
        cd_size = offset - cd_start

        if offset + 22 != len(raw) or raw[offset : offset + 4] != b"PK\x05\x06":
            _fail("suspicious_archive", "trailing bytes, ZIP64 record, or misaligned end-of-central-directory record")

        (
            disk_no,
            cd_disk,
            entries_disk,
            entries_total,
            eocd_cd_size,
            eocd_cd_offset,
            eocd_comment_len,
        ) = struct.unpack_from("<HHHHIIH", raw, offset + 4)
        if (
            disk_no != 0
            or cd_disk != 0
            or entries_disk != len(infos)
            or entries_total != len(infos)
            or eocd_cd_size != cd_size
            or eocd_cd_offset != cd_start
            or eocd_comment_len != 0
        ):
            _fail("suspicious_archive", "end-of-central-directory metadata mismatch")

    return entries


def _validate_json_escaped_unicode(raw: bytes) -> None:
    """Reject unpaired UTF-16 surrogate escapes in raw JSON bytes (matches pluginsdk/v2)."""
    inside = False
    i = 0
    n = len(raw)
    while i < n:
        b = raw[i]
        if b == 0x22:  # '"'
            inside = not inside
            i += 1
            continue
        if not inside or b != 0x5C:  # '\\'
            i += 1
            continue
        i += 1
        if i >= n:
            _fail("invalid_json", "truncated escape sequence in manifest JSON")
        if raw[i] != 0x75:  # 'u'
            i += 1
            continue
        if i + 4 >= n:
            _fail("invalid_json", "truncated unicode escape in manifest JSON")
        try:
            unit = int(raw[i + 1 : i + 5].decode("ascii"), 16)
        except (UnicodeDecodeError, ValueError):
            _fail("invalid_json", "invalid hex digits in unicode escape")
        if 0xDC00 <= unit <= 0xDFFF:
            _fail("invalid_json", "unpaired low UTF-16 surrogate escape in manifest JSON")
        i += 5
        if 0xD800 <= unit <= 0xDBFF:
            if i + 6 > n or raw[i] != 0x5C or raw[i + 1] != 0x75:
                _fail("invalid_json", "unpaired high UTF-16 surrogate escape in manifest JSON")
            try:
                low = int(raw[i + 2 : i + 6].decode("ascii"), 16)
            except (UnicodeDecodeError, ValueError):
                _fail("invalid_json", "invalid hex digits in low surrogate escape")
            if not (0xDC00 <= low <= 0xDFFF):
                _fail("invalid_json", "invalid low UTF-16 surrogate escape in manifest JSON")
            i += 6


def _check_json_depth(value: Any, depth: int = 0) -> None:
    if isinstance(value, dict):
        if depth >= SDK_JSON_MAX_DEPTH:
            _fail("invalid_json", f"manifest JSON exceeds maximum nesting depth of {SDK_JSON_MAX_DEPTH}")
        for child in value.values():
            _check_json_depth(child, depth + 1)
    elif isinstance(value, list):
        if depth >= SDK_JSON_MAX_DEPTH:
            _fail("invalid_json", f"manifest JSON exceeds maximum nesting depth of {SDK_JSON_MAX_DEPTH}")
        for child in value:
            _check_json_depth(child, depth + 1)


def decode_strict_json(raw: bytes) -> dict[str, Any]:
    """Decode manifest JSON strictly: bounded size/depth/fields, no BOM, no NaN/Inf, no duplicate/case-colliding keys."""
    if len(raw) == 0 or len(raw) > MAX_MANIFEST_BYTES:
        _fail("manifest_size_out_of_bounds", f"manifest.json size must be between 1 and {MAX_MANIFEST_BYTES} bytes")
    if raw.startswith(b"\xef\xbb\xbf"):
        _fail("invalid_json", "UTF-8 BOM is forbidden in manifest.json")
    if b"\x00" in raw:
        _fail("invalid_json", "NUL byte is forbidden in manifest.json")

    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError:
        _fail("invalid_json", 'manifest.json is not valid UTF-8')

    _validate_json_escaped_unicode(raw)

    def _reject_constant(token: str) -> Any:
        _fail("invalid_json", 'non-standard JSON constant forbidden')

    def _strict_object_pairs(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
        if len(pairs) > SDK_JSON_MAX_FIELDS:
            _fail("invalid_json", f"manifest JSON object exceeds {SDK_JSON_MAX_FIELDS} fields")
        obj: dict[str, Any] = {}
        seen_folded: set[str] = set()
        for key, val in pairs:
            folded = key.casefold()
            if key in obj or folded in seen_folded:
                _fail("duplicate_json_key", 'duplicate or case-equivalent JSON key forbidden')
            seen_folded.add(folded)
            obj[key] = val
        return obj

    try:
        parsed = json.loads(
            text,
            object_pairs_hook=_strict_object_pairs,
            parse_constant=_reject_constant,
        )
    except InspectionError:
        raise
    except Exception:
        _fail("invalid_json", 'invalid manifest JSON syntax')

    if not isinstance(parsed, dict):
        _fail("invalid_manifest", "manifest.json root must be a JSON object")
    _check_json_depth(parsed, 0)
    return parsed


def _validate_numeric_bounds(minimum: Any, maximum: Any, *, integer_only: bool) -> None:
    def _check(val: Any, label: str) -> float:
        if not _is_strict_number(val):
            _fail("invalid_schema", f"schema {label} must be a finite number")
        fval = float(val)
        if math.isnan(fval) or math.isinf(fval):
            _fail("invalid_schema", f"schema {label} must be finite")
        if integer_only:
            if math.trunc(fval) != fval or fval < -MAX_SAFE_INTEGER or fval > MAX_SAFE_INTEGER:
                _fail("invalid_schema", f"integer schema {label} must be a safe integer")
        return fval

    min_f = _check(minimum, "minimum") if minimum is not None else None
    max_f = _check(maximum, "maximum") if maximum is not None else None
    if min_f is not None and max_f is not None and min_f > max_f:
        _fail("invalid_schema", "schema minimum exceeds maximum")


def _validate_object_members(
    properties: Any, required: Any, depth: int, nodes: list[int]
) -> None:
    if not isinstance(properties, dict) or not isinstance(required, list):
        _fail("invalid_schema", "object schema requires 'properties' object and 'required' array")
    if len(properties) > SDK_JSON_MAX_FIELDS or len(required) > len(properties):
        _fail("invalid_schema", "object schema exceeds field limits")
    seen_folded: set[str] = set()
    for name, prop in properties.items():
        if not isinstance(name, str) or SCHEMA_FIELD_NAME_RE.fullmatch(name) is None:
            _fail("invalid_schema", 'invalid schema property name')
        folded = name.lower()
        if folded in seen_folded:
            _fail("invalid_schema", 'case-equivalent schema property name')
        seen_folded.add(folded)
        _validate_property(prop, depth + 1, nodes)
    seen_req: set[str] = set()
    for name in required:
        if not isinstance(name, str) or name not in properties or name in seen_req:
            _fail("invalid_schema", 'invalid required schema property')
        seen_req.add(name)


def _validate_property(prop: Any, depth: int, nodes: list[int]) -> None:
    if depth > SCHEMA_MAX_DEPTH:
        _fail("invalid_schema", "schema exceeds maximum nesting depth")
    nodes[0] += 1
    if nodes[0] > SCHEMA_MAX_NODES:
        _fail("invalid_schema", "schema exceeds maximum node budget")
    if not isinstance(prop, dict):
        _fail("invalid_schema", "schema property must be an object")
    unknown = set(prop.keys()) - ALLOWED_PROPERTY_KEYS
    if unknown:
        _fail("invalid_schema", 'unknown schema property keys')

    ptype = prop.get("type")
    if ptype == "string":
        allowed = {"type", "maxLength"}
        if set(prop.keys()) != allowed:
            _fail("invalid_schema", "string property must declare only 'type' and 'maxLength'")
        ml = prop.get("maxLength")
        if not _is_strict_int(ml) or ml < 1 or ml > SCHEMA_MAX_STRING_LENGTH:
            _fail("invalid_schema", "invalid string maxLength")
    elif ptype == "boolean":
        if set(prop.keys()) != {"type"}:
            _fail("invalid_schema", "boolean property must declare only 'type'")
    elif ptype in ("integer", "number"):
        if not (set(prop.keys()) <= {"type", "minimum", "maximum"}):
            _fail("invalid_schema", f"{ptype} property contains unsupported keys")
        _validate_numeric_bounds(prop.get("minimum"), prop.get("maximum"), integer_only=(ptype == "integer"))
    elif ptype == "array":
        if set(prop.keys()) != {"type", "items", "maxItems"}:
            _fail("invalid_schema", "array property must declare 'type', 'items', and 'maxItems'")
        mi = prop.get("maxItems")
        if not _is_strict_int(mi) or mi < 1 or mi > SCHEMA_MAX_ARRAY_ITEMS:
            _fail("invalid_schema", "invalid array maxItems")
        _validate_property(prop["items"], depth + 1, nodes)
    elif ptype == "object":
        if set(prop) != ALLOWED_SCHEMA_KEYS:
            _fail("invalid_schema", "nested object property contains invalid keys")
        addl = prop["additionalProperties"]
        if not isinstance(addl, bool) or addl is not False:
            _fail("invalid_schema", "nested object schema requires additionalProperties=false")
        _validate_object_members(prop["properties"], prop["required"], depth, nodes)
    else:
        _fail("invalid_schema", 'unsupported schema property type')


def _validate_root_schema(schema: Any) -> None:
    if not isinstance(schema, dict):
        _fail("invalid_schema", "action schema must be an object")
    unknown = set(schema.keys()) - ALLOWED_SCHEMA_KEYS
    if unknown:
        _fail("invalid_schema", 'unknown root schema keys')
    if (
        schema.get("type") != "object"
        or "properties" not in schema
        or "required" not in schema
        or schema.get("additionalProperties") is not False
    ):
        _fail("invalid_schema", "root schema must be a closed object with properties, required, and additionalProperties=false")
    nodes = [1]
    _validate_object_members(schema["properties"], schema["required"], 0, nodes)


def validate_ui_app_html(html: bytes, max_bytes: int) -> None:
    """Validate isolated ui/index.html bundle per pluginsdk/v2 ValidateUIAppHTML."""
    limit = UI_APP_MAX_BYTES if max_bytes <= 0 or max_bytes > UI_APP_MAX_BYTES else max_bytes
    if len(html) == 0 or len(html) > limit:
        _fail("invalid_ui_app", f"ui/index.html size {len(html)} is outside allowed bounds [1, {limit}]")
    if b"\x00" in html:
        _fail("invalid_ui_app", "ui/index.html must not contain NUL bytes")
    try:
        html.decode("utf-8")
    except UnicodeDecodeError:
        _fail("invalid_ui_app", 'ui/index.html must be valid UTF-8')
    if UI_APP_FORBIDDEN_TAG_RE.search(html):
        _fail("invalid_ui_app", "ui/index.html contains forbidden header or embedded frame tag")
    if UI_APP_SENSITIVE_RE.search(html):
        _fail("invalid_ui_app", "ui/index.html contains forbidden credential or host storage reference")


def _validate_manifest_v2(manifest: dict[str, Any]) -> dict[str, Any]:
    """Strictly validate a packed aboard.plugin.v2 manifest and return normalized fields."""
    fmt = manifest.get("format")
    if fmt != MANIFEST_FORMAT:
        _fail(
            "unsupported_format",
            'only the aboard.plugin.v2 manifest format is accepted',
        )

    unknown = set(manifest.keys()) - ALLOWED_MANIFEST_KEYS
    if unknown:
        _fail("invalid_manifest", 'unknown manifest fields forbidden')

    pid = manifest.get("id")
    version = manifest.get("version")
    publisher = manifest.get("publisher")
    source = manifest.get("source")
    license_id = manifest.get("license")
    platform = manifest.get("platform")
    worker_sha = manifest.get("workerSha256")

    if not _is_valid_id(pid):
        _fail("invalid_manifest", 'invalid plugin id')
    if not _is_valid_version(version):
        _fail("invalid_manifest", 'invalid plugin version')
    if not _is_valid_id(publisher) or not pid.startswith(publisher + "."):
        _fail("invalid_manifest", "invalid publisher or plugin id does not begin with '<publisher>.'")
    if not _is_valid_text(source, 512):
        _fail("invalid_manifest", "invalid manifest source declaration")
    if not _is_valid_text(license_id, 160):
        _fail("invalid_manifest", "invalid manifest license declaration")
    if not isinstance(platform, str) or platform not in SUPPORTED_PLATFORMS:
        _fail("invalid_manifest", 'unsupported manifest platform')
    if not _is_valid_digest(worker_sha):
        _fail("invalid_manifest", "packed manifest must declare a valid lowercase workerSha256")

    max_frame_declared: int | None = None
    if "maxFrameBytes" in manifest:
        mfb = manifest["maxFrameBytes"]
        if not _is_strict_int(mfb) or not (MIN_CONFIGURABLE_FRAME_BYTES <= mfb <= MAX_CONFIGURABLE_FRAME_BYTES):
            _fail(
                "invalid_manifest",
                f"maxFrameBytes must be an integer in [{MIN_CONFIGURABLE_FRAME_BYTES}, {MAX_CONFIGURABLE_FRAME_BYTES}]",
            )
        max_frame_declared = mfb
    effective_max_frame = max_frame_declared if max_frame_declared is not None else DEFAULT_MAX_FRAME_BYTES

    # Permissions
    direct_network = False
    network_declared = False
    direct_storage: list[str] = []
    declarative_data_declared = False
    declarative_data = {"read": False, "writeCas": False, "mediaRead": False}
    if "permissions" in manifest:
        perms = manifest["permissions"]
        if not isinstance(perms, dict):
            _fail("invalid_manifest", "manifest.permissions must be an object")
        unknown_p = set(perms.keys()) - ALLOWED_PERMISSION_KEYS
        if unknown_p:
            _fail("invalid_manifest", 'unknown manifest.permissions keys')
        if "network" in perms:
            if not isinstance(perms["network"], bool):
                _fail("invalid_manifest", "manifest.permissions.network must be a boolean")
            network_declared = True
            direct_network = perms["network"]
        if "storage" in perms:
            st = perms["storage"]
            if not isinstance(st, list) or len(st) > 2:
                _fail("invalid_manifest", "manifest.permissions.storage must be a list of at most 2 items")
            seen_st: set[str] = set()
            for item in st:
                if not isinstance(item, str) or item not in ALLOWED_STORAGE_PERMISSIONS or item in seen_st:
                    _fail("invalid_manifest", 'invalid or duplicate storage permission')
                seen_st.add(item)
                direct_storage.append(item)
        if "declarativeData" in perms:
            dd = perms["declarativeData"]
            if not isinstance(dd, dict) or (set(dd.keys()) - ALLOWED_DECLARATIVE_DATA_KEYS):
                _fail("invalid_manifest", "invalid manifest.permissions.declarativeData")
            for k in ALLOWED_DECLARATIVE_DATA_KEYS:
                if k in dd:
                    if not isinstance(dd[k], bool):
                        _fail("invalid_manifest", "manifest.permissions.declarativeData flags must be booleans")
                    declarative_data[k] = dd[k]
            if not (declarative_data["read"] or declarative_data["writeCas"] or declarative_data["mediaRead"]):
                _fail("invalid_manifest", "manifest.permissions.declarativeData must enable at least one capability")
            declarative_data_declared = True

    # Actions and Domains
    raw_actions: Any = []
    if "actions" in manifest:
        raw_actions = manifest["actions"]
        if not isinstance(raw_actions, list):
            _fail("invalid_manifest", "manifest.actions must be a list")

    raw_domains: Any = []
    if "domains" in manifest:
        raw_domains = manifest["domains"]
        if not isinstance(raw_domains, list):
            _fail("invalid_manifest", "manifest.domains must be a list")

    if len(raw_actions) + len(raw_domains) == 0:
        _fail("invalid_manifest", "manifest must declare at least one action or domain")
    if len(raw_actions) > 32 or len(raw_domains) > 32:
        _fail("invalid_manifest", "manifest exceeds maximum 32 actions or 32 domains")

    seen_capability_ids: set[str] = set()
    validated_actions: list[dict[str, Any]] = []
    workspace_action_ids: set[str] = set()
    for action in raw_actions:
        if not isinstance(action, dict) or set(action.keys()) != REQUIRED_ACTION_KEYS:
            _fail("invalid_manifest", "action entry must contain exact keys id, label, scope, input, output")
        aid = action["id"]
        alabel = action["label"]
        ascope = action["scope"]
        if not _is_valid_id(aid) or aid in seen_capability_ids:
            _fail("invalid_manifest", 'invalid or duplicate action id')
        if not _is_valid_text(alabel, 160):
            _fail("invalid_manifest", 'invalid action label')
        if not isinstance(ascope, str) or ascope not in ALLOWED_SCOPES:
            _fail("invalid_manifest", 'invalid action scope')
        _validate_root_schema(action["input"])
        _validate_root_schema(action["output"])
        seen_capability_ids.add(aid)
        if _scope_allows(ascope, "workspace"):
            workspace_action_ids.add(aid)
        validated_actions.append(
            {
                "id": aid,
                "scope": ascope,
                "effectiveTargetScopes": _target_scopes_for(ascope),
            }
        )

    validated_domains: list[dict[str, Any]] = []
    for dom in raw_domains:
        if not isinstance(dom, dict):
            _fail("invalid_manifest", "domain entry must be an object")
        contract = dom.get("contract")
        if not isinstance(contract, str) or contract not in ALL_DOMAIN_CONTRACTS:
            _fail("invalid_manifest", 'unsupported domain contract')
        if contract in WORKSPACE_ONLY_DOMAIN_CONTRACTS:
            if set(dom.keys()) != {"id", "label", "contract"}:
                _fail("invalid_manifest", 'workspace-only domain contract must declare exact keys id, label, contract (no scope)')
            declared_scope: str | None = None
            effective_scope = "workspace"
        elif contract in DUAL_SCOPE_DOMAIN_CONTRACTS:
            if set(dom.keys()) != {"id", "label", "contract", "scope"}:
                _fail("invalid_manifest", 'dual-scope domain contract must declare exact keys id, label, contract, scope')
            declared_scope = dom["scope"]
            if not isinstance(declared_scope, str) or declared_scope not in ALLOWED_SCOPES:
                _fail("invalid_manifest", 'invalid domain scope')
            effective_scope = declared_scope
        else:  # CONSOLE_ONLY_DOMAIN_CONTRACTS
            if set(dom.keys()) != {"id", "label", "contract", "scope"}:
                _fail("invalid_manifest", 'console domain contract must declare exact keys id, label, contract, scope')
            declared_scope = dom["scope"]
            if declared_scope != "console":
                _fail("invalid_manifest", 'domain requires console scope')
            effective_scope = "console"

        did = dom["id"]
        dlabel = dom["label"]
        if not _is_valid_id(did) or did in seen_capability_ids:
            _fail("invalid_manifest", 'invalid or duplicate domain id')
        if not _is_valid_text(dlabel, 160):
            _fail("invalid_manifest", 'invalid domain label')
        seen_capability_ids.add(did)
        validated_domains.append(
            {
                "id": did,
                "contract": contract,
                "declaredScope": declared_scope,
                "effectiveScope": effective_scope,
                "effectiveTargetScopes": _target_scopes_for(effective_scope),
            }
        )

    # Declarative data requires at least one workspace-capable action or domain.
    if declarative_data_declared:
        has_ws_cap = any("workspace" in a["effectiveTargetScopes"] for a in validated_actions) or any(
            "workspace" in d["effectiveTargetScopes"] for d in validated_domains
        )
        if not has_ws_cap:
            _fail("invalid_manifest", "console-only plugin cannot declare declarativeData permissions")

    # Connector Daemon manifest config
    has_connector_daemon = any(d["contract"] == CONNECTOR_DAEMON_DOMAIN_CONTRACT for d in validated_domains)
    if not has_connector_daemon:
        if "connectorDaemon" in manifest:
            _fail("invalid_manifest", "connectorDaemon is forbidden without connector-daemon domain")
    else:
        cd = manifest.get("connectorDaemon")
        if not isinstance(cd, dict) or (set(cd.keys()) - ALLOWED_CONNECTOR_DAEMON_KEYS):
            _fail("invalid_manifest", "invalid or missing manifest.connectorDaemon")
        if "heartbeatIntervalMs" in cd:
            hb = cd["heartbeatIntervalMs"]
            if not _is_strict_int(hb) or not (5000 <= hb <= 60000):
                _fail("invalid_manifest", "invalid connectorDaemon.heartbeatIntervalMs")
        if "maxEventBytes" in cd:
            meb = cd["maxEventBytes"]
            if not _is_strict_int(meb) or not (4096 <= meb <= 32768):
                _fail("invalid_manifest", "invalid connectorDaemon.maxEventBytes")
        if "maxEventsPerMinute" in cd:
            mepm = cd["maxEventsPerMinute"]
            if not _is_strict_int(mepm) or not (1 <= mepm <= 300):
                _fail("invalid_manifest", "invalid connectorDaemon.maxEventsPerMinute")
        topics = cd.get("declaredTopics")
        if not isinstance(topics, list) or not (1 <= len(topics) <= 16) or len(set(topics)) != len(topics):
            _fail("invalid_manifest", "invalid connectorDaemon.declaredTopics")
        for topic in topics:
            if not isinstance(topic, str) or not (1 <= len(topic) <= 96):
                _fail("invalid_manifest", "invalid connectorDaemon topic entry")
            matched_prefix = next((p for p in CONNECTOR_TOPIC_ALLOWED_PREFIXES if topic.startswith(p)), "")
            if not matched_prefix:
                _fail("invalid_manifest", "connectorDaemon topic outside allowed namespaces")
            rest = topic[len(matched_prefix):]
            if rest != "*":
                if not rest or "*" in rest:
                    _fail("invalid_manifest", "invalid connectorDaemon topic wildcard")
                segs = rest.split(".")
                if len(segs) > 3 or any(CONNECTOR_TOPIC_SEGMENT_RE.fullmatch(s) is None for s in segs):
                    _fail("invalid_manifest", "invalid connectorDaemon topic segments")
        if "requiredSecretKeys" in cd:
            skeys = cd["requiredSecretKeys"]
            if not isinstance(skeys, list) or len(skeys) > 8 or len(set(skeys)) != len(skeys):
                _fail("invalid_manifest", "invalid connectorDaemon.requiredSecretKeys")
            for sk in skeys:
                if not isinstance(sk, str) or CONNECTOR_SECRET_KEY_RE.fullmatch(sk) is None:
                    _fail("invalid_manifest", "invalid connectorDaemon secret key name")
        if "supportsActionDispatch" in cd and not isinstance(cd["supportsActionDispatch"], bool):
            _fail("invalid_manifest", "invalid connectorDaemon.supportsActionDispatch")

    # UI App
    ui_app_info: dict[str, Any] | None = None
    ui_app_sha_declared: str | None = None
    if "uiApp" not in manifest:
        if "uiAppSha256" in manifest:
            _fail("invalid_manifest", "uiAppSha256 is forbidden when uiApp is omitted")
    else:
        ui = manifest["uiApp"]
        if not isinstance(ui, dict):
            _fail("invalid_manifest", "manifest.uiApp must be an object")
        keys = set(ui.keys())
        if not (keys >= REQUIRED_UI_APP_KEYS and keys <= ALLOWED_UI_APP_KEYS):
            _fail("invalid_manifest", 'invalid manifest.uiApp keys')
        title = ui["title"]
        entry = ui["entry"]
        allowed_actions = ui["allowedActions"]
        if not _is_valid_text(title, 160):
            _fail("invalid_manifest", "invalid manifest.uiApp.title")
        if entry != UI_APP_CANONICAL_ENTRY:
            _fail("invalid_manifest", 'manifest.uiApp.entry must be')
        max_bytes = UI_APP_MAX_BYTES
        if "maxBytes" in ui:
            mb = ui["maxBytes"]
            if not _is_strict_int(mb) or not (1 <= mb <= UI_APP_MAX_BYTES):
                _fail("invalid_manifest", f"manifest.uiApp.maxBytes must be in [1, {UI_APP_MAX_BYTES}]")
            max_bytes = mb
        allow_forms = False
        if "allowForms" in ui:
            if not isinstance(ui["allowForms"], bool):
                _fail("invalid_manifest", "manifest.uiApp.allowForms must be a boolean")
            allow_forms = ui["allowForms"]
        if not isinstance(allowed_actions, list) or len(allowed_actions) > UI_APP_MAX_ACTIONS:
            _fail("invalid_manifest", f"manifest.uiApp.allowedActions must be a list of at most {UI_APP_MAX_ACTIONS} actions")
        seen_ui_actions: set[str] = set()
        for aid in allowed_actions:
            if not _is_valid_id(aid) or aid in seen_ui_actions or aid not in workspace_action_ids:
                _fail(
                    "invalid_manifest",
                    'manifest.uiApp.allowedActions entry must be unique and reference a workspace-capable declared action',
                )
            seen_ui_actions.add(aid)

        ui_app_sha_declared = manifest.get("uiAppSha256")
        if not _is_valid_digest(ui_app_sha_declared):
            _fail("invalid_manifest", "packed manifest declaring uiApp must include a valid lowercase uiAppSha256")

        ui_app_info = {
            "title": title,
            "entry": entry,
            "allowedActions": list(allowed_actions),
            "allowForms": allow_forms,
            "maxBytes": max_bytes,
            "declaredSha256": ui_app_sha_declared,
        }

    # Dependencies
    raw_deps: Any = []
    if "dependencies" in manifest:
        raw_deps = manifest["dependencies"]
        if not isinstance(raw_deps, list):
            _fail("invalid_manifest", "manifest.dependencies must be a list")
    if len(raw_deps) > 32:
        _fail("invalid_manifest", "manifest exceeds maximum 32 dependencies")

    seen_dep_ids: set[str] = set()
    validated_deps: list[dict[str, str]] = []
    for dep in raw_deps:
        if not isinstance(dep, dict) or set(dep.keys()) != REQUIRED_DEPENDENCY_KEYS:
            _fail("invalid_manifest", "dependency entry must declare exact keys packageId, version, digest, relation")
        dep_id = dep["packageId"]
        dep_ver = dep["version"]
        dep_dig = dep["digest"]
        dep_rel = dep["relation"]
        if not _is_valid_id(dep_id) or dep_id == pid or dep_id in seen_dep_ids:
            _fail("invalid_manifest", 'invalid, self-referencing, or duplicate dependency packageId')
        if not _is_valid_version(dep_ver):
            _fail("invalid_manifest", 'invalid dependency version')
        if not _is_valid_digest(dep_dig):
            _fail("invalid_manifest", 'invalid dependency SHA-256 digest')
        if not isinstance(dep_rel, str) or dep_rel not in ALLOWED_DEPENDENCY_RELATIONS:
            _fail("invalid_manifest", 'invalid dependency relation')
        seen_dep_ids.add(dep_id)
        validated_deps.append(
            {
                "packageId": dep_id,
                "version": dep_ver,
                "digest": dep_dig,
                "relation": dep_rel,
            }
        )

    return {
        "format": fmt,
        "id": pid,
        "version": version,
        "publisher": publisher,
        "source": source,
        "license": license_id,
        "platform": platform,
        "workerSha256": worker_sha,
        "maxFrameBytes": effective_max_frame,
        "maxFrameBytesDeclared": max_frame_declared,
        "directNetwork": direct_network,
        "networkDeclared": network_declared,
        "directStorage": direct_storage,
        "declarativeDataDeclared": declarative_data_declared,
        "declarativeData": declarative_data,
        "actions": validated_actions,
        "domains": validated_domains,
        "uiApp": ui_app_info,
        "dependencies": validated_deps,
    }


# Match the public SDK method names. Domain contracts and UI entry points
# are not themselves callable broker methods.
_STORAGE_METHODS = {
    "kv": ("kv.delete", "kv.get", "kv.list", "kv.put"),
    "files": ("file.delete", "file.list", "file.read", "file.write"),
}
_DECLARATIVE_DATA_METHODS = {
    "read": ("records.get", "records.query"),
    "writeCas": ("records.mutate_cas",),
    "mediaRead": ("media.read",),
}
_DOMAIN_METHODS = {
    WORKSPACE_BUILDER_DOMAIN_CONTRACT: ("agent.run", "llm.complete", "mcp.call_tool", "source.list", "source.read"),
    AGENT_DOMAIN_CONTRACT: ("runtimeModelRequest", "runtimeToolRequest"),
}
_DOMAIN_EFFECTS = {
    WORKSPACE_BUILDER_DOMAIN_CONTRACT: ("source_read", "model", "agent", "mcp"),
    AGENT_DOMAIN_CONTRACT: ("agent", "model", "tools", "source_read"),
    NOTIFICATION_CHANNEL_DOMAIN_CONTRACT: ("notification",),
    KNOWLEDGE_DOMAIN_CONTRACT: ("source_read", "unknown"),
    CONNECTOR_DAEMON_DOMAIN_CONTRACT: ("connector_daemon", "unknown"),
    CONNECTOR_WEBHOOK_DOMAIN_CONTRACT: ("connector_webhook", "unknown"),
    WORKFLOW_PROVIDER_DOMAIN_CONTRACT: ("workflow_provider", "unknown"),
    KNOWLEDGE_PROVIDER_DOMAIN_CONTRACT: ("knowledge_provider", "unknown"),
}


def _analyze_host_mediated_side_effects(parsed: dict[str, Any]) -> tuple[dict[str, Any], dict[str, Any]]:
    """Report upper bounds on broker access. Unknown effects are never negative findings."""
    findings: list[dict[str, Any]] = []
    effects: set[str] = set()
    methods: set[str] = set()
    external_sources: set[str] = set()

    def add(code: str, severity: str, trigger: dict[str, Any], summary: str, *,
            calls: tuple[str, ...] = (), external: bool = False, state: bool = False) -> None:
        methods.update(calls)
        findings.append({
            "code": code, "severity": severity, "trigger": trigger,
            "externalSideEffect": external, "hostStateEffect": state,
            "appliesWhenDirectNetworkFalse": True, "hostBrokeredChannels": sorted(calls),
            "summary": summary,
        })

    network = parsed["directNetwork"]
    if network:
        effects.add("network")
        external_sources.add("direct:permissions.network")
    for dom in parsed["domains"]:
        contract, did = dom["contract"], dom["id"]
        effects.update(_DOMAIN_EFFECTS.get(contract, ("unknown",)))
        trigger = {"kind": "domain", "id": did, "contract": contract, "effectiveScope": dom["effectiveScope"]}
        if contract in _DOMAIN_METHODS or contract == NOTIFICATION_CHANNEL_DOMAIN_CONTRACT:
            external_sources.add(f"host-mediated:{contract}")
        if contract == WORKSPACE_BUILDER_DOMAIN_CONTRACT:
            add("builder_host_brokered_external_calls", "high", trigger,
                "A configured Host may mediate model, agent, MCP and staged source requests.",
                calls=_DOMAIN_METHODS[contract], external=True)
        elif contract == NOTIFICATION_CHANNEL_DOMAIN_CONTRACT:
            add("notification_channel_outbound_delivery", "high", trigger,
                "A configured notification channel may deliver messages outside the Host.", external=True)
        elif contract == AGENT_DOMAIN_CONTRACT:
            add("agent_runtime_host_brokered_calls", "high", trigger,
                "An authorized agent runtime may request model and tool operations.",
                calls=_DOMAIN_METHODS[contract], external=True)
        elif contract == KNOWLEDGE_DOMAIN_CONTRACT and did == "knowledge.embedding":
            external_sources.add(f"host-mediated:{contract}:{did}")
            add("knowledge_embedding_host_model_gateway", "medium", trigger,
                "Knowledge embedding may depend on a Host-configured external model.", external=True)
        elif contract == KNOWLEDGE_DOMAIN_CONTRACT and did == "knowledge.chunker":
            add("knowledge_chunker_source_segmentation", "low", trigger,
                "Knowledge chunker segments Host-provided source text into deterministic UTF-8 byte spans.")
        elif contract == KNOWLEDGE_DOMAIN_CONTRACT and did == "knowledge.rerank":
            if network:
                external_sources.add(f"host-mediated:{contract}:{did}")
            add("knowledge_rerank_candidate_scoring", "medium" if network else "low", trigger,
                "Knowledge reranker scores Host-provided retrieval candidates without mutating canonical source coordinates.",
                external=bool(network))
        elif contract in (WORKFLOW_DOMAIN_CONTRACT, STUDIO_DOMAIN_CONTRACT):
            add("workflow_domain_host_orchestration", "low", trigger,
                "Workflow data can take part in Host-managed orchestration.", state=True)
        elif contract == WORKFLOW_PROVIDER_DOMAIN_CONTRACT:
            add("workflow_provider_domain_surface", "low", trigger,
                "External workflow provider participates in Host-authorized workspace orchestration.")
        elif contract == KNOWLEDGE_PROVIDER_DOMAIN_CONTRACT:
            add("knowledge_provider_domain_surface", "low", trigger,
                "Knowledge provider exposes Host-authorized dataset catalog, retrieval, and gated mutations.")

    storage = parsed["directStorage"]
    has_connector_daemon = any(d["contract"] == CONNECTOR_DAEMON_DOMAIN_CONTRACT for d in parsed["domains"])
    if storage:
        effects.add("storage")
        if has_connector_daemon or any(_scope_allows(a["scope"], "workspace") for a in parsed["actions"]):
            calls = tuple(method for kind in storage for method in _STORAGE_METHODS[kind])
            add("host_mediated_workspace_storage", "medium",
                {"kind": "permissions.storage", "values": list(storage)},
                "Workspace invocations can request the declared storage through the Host broker.",
                calls=calls, state=True)
    if parsed["declarativeDataDeclared"]:
        dd = parsed["declarativeData"]
        effects.add("declarative_data")
        dd_calls = tuple(
            method
            for flag in ("read", "writeCas", "mediaRead")
            if dd[flag]
            for method in _DECLARATIVE_DATA_METHODS[flag]
        )
        add(
            "host_mediated_workspace_declarative_data",
            "high" if dd["writeCas"] else "medium",
            {
                "kind": "permissions.declarativeData",
                "read": dd["read"],
                "writeCas": dd["writeCas"],
                "mediaRead": dd["mediaRead"],
            },
            "Workspace invocations can request declared declarative app data operations through the Host broker when granted by binding scope.",
            calls=dd_calls,
            state=bool(dd["writeCas"]),
        )
    ui = parsed["uiApp"]
    if ui:
        effects.add("ui")
        if ui["allowForms"]:
            effects.add("forms")
        add("isolated_ui_action_surface", "info",
            {"kind": "uiApp", "entry": ui["entry"], "allowedActions": list(ui["allowedActions"]),
             "allowForms": ui["allowForms"]},
            "An isolated UI may request actions on its workspace allowlist.")

    # A shape and an action ID do not establish its business behavior.
    if parsed["actions"]:
        effects.add("unknown")
    unresolved = None if "unknown" in effects else False
    external = any(f["externalSideEffect"] for f in findings) or unresolved
    state = any(f["hostStateEffect"] for f in findings) or unresolved
    despite_network_false = False if network else external
    return {
        "possibleExternalSideEffects": external,
        "possibleExternalSideEffectsDespiteDirectNetworkFalse": despite_network_false,
        "possibleHostStateEffects": state,
        "findings": findings,
    }, {
        "effects": sorted(effects),
        "hostCalls": sorted(methods),
        "directNetworkDeclared": network,
        "directStorageDeclared": list(storage),
        "hostMediatedExternalSideEffectsPossible": external,
        "hostMediatedStateEffectsPossible": state,
        "anyExternalSideEffectsPossible": network or external,
        "externalSideEffectsDespiteDirectNetworkFalse": despite_network_false,
        "externalSideEffectSources": sorted(external_sources),
    }


# Only publish package coordinates and license identifiers. Free-form labels,
# business text, URL credentials and parameters have no place in CLI logs.
_SOURCE = re.compile(r"(?:https?://)?[a-zA-Z0-9][a-zA-Z0-9_.+/-]*")
_LICENSE = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9.+-]*(?: (?:AND|OR|WITH) [a-zA-Z0-9.+-]+)*")
_CREDENTIAL = re.compile(
    r"\b(?:sk-[A-Za-z0-9_-]{8,}|gh[op]_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]{10,}"
    r"|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{8,})\b"
)


def _public_origin(text: str, shape: re.Pattern[str]) -> str:
    if not shape.fullmatch(text) or ".." in text or _CREDENTIAL.search(text):
        return "[redacted]"
    return text


def inspect_archive_bytes(raw: bytes, expected_sha256: str) -> dict[str, Any]:
    """Perform complete offline static inspection on in-memory ZIP bytes."""
    if not _is_valid_digest(expected_sha256):
        _fail("invalid_sha256", "--sha256 must be 64 lowercase hexadecimal characters")
    if len(raw) == 0 or len(raw) > MAX_ARCHIVE_BYTES:
        _fail("archive_size_out_of_bounds", f"package size must be between 1 and {MAX_ARCHIVE_BYTES} bytes")

    actual_archive_sha = _sha256_bytes(raw)
    if not hmac.compare_digest(actual_archive_sha, expected_sha256):
        _fail(
            "archive_sha256_mismatch",
            'archive SHA-256 mismatch',
        )

    entries = _extract_verified_entries_in_memory(raw)
    if "manifest.json" not in entries:
        _fail("missing_manifest", "archive is missing required manifest.json entry")

    manifest_raw = entries["manifest.json"]
    manifest_sha = _sha256_bytes(manifest_raw)
    manifest_doc = decode_strict_json(manifest_raw)
    parsed = _validate_manifest_v2(manifest_doc)

    worker_entry = _worker_entry_for(parsed["platform"])
    expected_entries = ["manifest.json", worker_entry]
    if parsed["uiApp"] is not None:
        expected_entries.append(UI_APP_CANONICAL_ENTRY)

    actual_entry_order = list(entries.keys())
    if actual_entry_order != expected_entries:
        _fail(
            "invalid_package_layout",
            'archive entries do not match the required v2 layout',
        )

    worker_bytes = entries[worker_entry]
    actual_worker_sha = _sha256_bytes(worker_bytes)
    if not hmac.compare_digest(actual_worker_sha, parsed["workerSha256"]):
        _fail(
            "worker_sha256_mismatch",
            'worker SHA-256 mismatch',
        )

    ui_digest_block: dict[str, Any] | None = None
    ui_app_output: dict[str, Any]
    ui_allowed_set: set[str] = set()
    if parsed["uiApp"] is not None:
        ui_cfg = parsed["uiApp"]
        ui_bytes = entries[UI_APP_CANONICAL_ENTRY]
        validate_ui_app_html(ui_bytes, ui_cfg["maxBytes"])
        actual_ui_sha = _sha256_bytes(ui_bytes)
        if not hmac.compare_digest(actual_ui_sha, ui_cfg["declaredSha256"]):
            _fail(
                "ui_app_sha256_mismatch",
                'uiApp SHA-256 mismatch',
            )
        ui_allowed_set = set(ui_cfg["allowedActions"])
        ui_digest_block = {
            "entry": UI_APP_CANONICAL_ENTRY,
            "sha256": actual_ui_sha,
            "declaredSha256": ui_cfg["declaredSha256"],
            "matched": True,
            "sizeBytes": len(ui_bytes),
        }
        ui_app_output = {
            "declared": True,
            "title": "[redacted]",
            "entry": ui_cfg["entry"],
            "allowedActions": list(ui_cfg["allowedActions"]),
            "allowForms": ui_cfg["allowForms"],
            "maxBytes": ui_cfg["maxBytes"],
            "actualBytes": len(ui_bytes),
            "sha256": actual_ui_sha,
            "staticHtmlChecksPassed": True,
        }
    else:
        ui_app_output = {
            "declared": False,
            "title": None,
            "entry": None,
            "allowedActions": [],
            "allowForms": False,
            "maxBytes": None,
            "actualBytes": None,
            "sha256": None,
            "staticHtmlChecksPassed": None,
        }

    action_items = [
        {
            **a,
            "exposedToUiApp": a["id"] in ui_allowed_set,
        }
        for a in parsed["actions"]
    ]
    action_scopes = sorted({a["scope"] for a in action_items})
    action_target_scopes = sorted({s for a in action_items for s in a["effectiveTargetScopes"]})

    domain_items = parsed["domains"]
    domain_contracts = sorted({d["contract"] for d in domain_items})
    domain_target_scopes = sorted({s for d in domain_items for s in d["effectiveTargetScopes"]})

    all_contracts = list(domain_contracts)
    if action_items and "aboard.tool/2" not in all_contracts:
        all_contracts.append("aboard.tool/2")
        all_contracts.sort()

    host_mediated, side_effect_summary = _analyze_host_mediated_side_effects(parsed)

    return {
        "schemaVersion": SCHEMA_VERSION,
        "inspection": {
            "mode": "offline-static",
            "extractedToDisk": False,
            "executedWorker": False,
            "readUserData": False,
        },
        "trustBoundary": {
            "isHostAdmission": False,
            "isCanonicalPackageVerification": False,
            "isSignatureVerification": False,
            "isLedgerVerification": False,
            "grantsInstallationAuthority": False,
            "grantsWorkspaceAuthority": False,
            "grantsExecutionAuthority": False,
            "claimsOrigin": "self-declared-in-manifest",
            "disclaimer": (
                "Static disclosure only. Host admission and canonical package validation are separate. "
                "Broker methods are conditional upper bounds. Null effect flags mean unknown. "
                "Does not verify cryptographic signatures, release ledger coverage, or publisher identity, "
                "and grants no installation, workspace, or runtime execution authority."
            ),
        },
        "identity": {
            "format": parsed["format"],
            "id": parsed["id"],
            "version": parsed["version"],
            "platform": parsed["platform"],
            "contracts": all_contracts,
        },
        "selfDeclaredOrigin": {
            "verified": False,
            "publisher": parsed["publisher"],
            "source": _public_origin(parsed["source"], _SOURCE),
            "license": _public_origin(parsed["license"], _LICENSE),
            "officialNamespaceClaimed": bool(
                parsed["publisher"] == "aboard" or parsed["id"].startswith("aboard.")
            ),
        },
        "digests": {
            "archive": {
                "sha256": actual_archive_sha,
                "expectedSha256": expected_sha256,
                "matched": True,
                "sizeBytes": len(raw),
            },
            "manifest": {
                "entry": "manifest.json",
                "sha256": manifest_sha,
                "sizeBytes": len(manifest_raw),
            },
            "worker": {
                "entry": worker_entry,
                "sha256": actual_worker_sha,
                "declaredSha256": parsed["workerSha256"],
                "matched": True,
                "sizeBytes": len(worker_bytes),
            },
            "uiApp": ui_digest_block,
        },
        "directPermissions": {
            "network": parsed["directNetwork"],
            "networkDeclared": parsed["networkDeclared"],
            "storage": list(parsed["directStorage"]),
            "storageKv": "kv" in parsed["directStorage"],
            "storageFiles": "files" in parsed["directStorage"],
            "declarativeData": {
                "declared": parsed["declarativeDataDeclared"],
                "read": parsed["declarativeData"]["read"],
                "writeCas": parsed["declarativeData"]["writeCas"],
                "mediaRead": parsed["declarativeData"]["mediaRead"],
            },
            "maxFrameBytes": parsed["maxFrameBytes"],
            "maxFrameBytesDeclared": parsed["maxFrameBytesDeclared"],
        },
        "actions": {
            "count": len(action_items),
            "scopes": action_scopes,
            "effectiveTargetScopes": action_target_scopes,
            "items": action_items,
        },
        "uiApp": ui_app_output,
        "dependencies": {
            "count": len(parsed["dependencies"]),
            "items": parsed["dependencies"],
        },
        "domains": {
            "count": len(domain_items),
            "contracts": domain_contracts,
            "effectiveTargetScopes": domain_target_scopes,
            "items": domain_items,
        },
        "hostMediatedSideEffects": host_mediated,
        "sideEffectSummary": side_effect_summary,
    }


def inspect_package_file(path: Path, expected_sha256: str) -> dict[str, Any]:
    """Read and statically inspect a single regular .zip plugin package."""
    raw, _ = read_regular_archive(path, expected_sha256)
    return inspect_archive_bytes(raw, expected_sha256)


def _read_regular_file_bounded(path: Path, max_bytes: int) -> tuple[bytes, str]:
    try:
        linfo = os.lstat(path)
    except OSError:
        _fail("unreadable_file", "cannot stat input file")
    reparse_attr = getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0)
    file_attrs = getattr(linfo, "st_file_attributes", 0) or 0
    if stat.S_ISLNK(linfo.st_mode) or bool(file_attrs & reparse_attr) or not stat.S_ISREG(linfo.st_mode):
        _fail("non_regular_file", "input path must be a regular file")
    if linfo.st_size <= 0 or linfo.st_size > max_bytes:
        _fail("archive_size_out_of_bounds", f"file size must be between 1 and {max_bytes} bytes")
    flags = os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NOFOLLOW", 0)
    try:
        fd = os.open(path, flags)
    except OSError:
        _fail("unreadable_file", "cannot open input file")
    chunks: list[bytes] = []
    total = 0
    try:
        finfo = os.fstat(fd)
        if not stat.S_ISREG(finfo.st_mode):
            _fail("non_regular_file", "opened descriptor is not a regular file")
        if linfo.st_ino and finfo.st_ino and (finfo.st_dev, finfo.st_ino) != (linfo.st_dev, linfo.st_ino):
            _fail("file_changed_during_open", "file identity changed during open")
        while True:
            chunk = os.read(fd, 1 << 20)
            if not chunk:
                break
            total += len(chunk)
            if total > max_bytes:
                _fail("archive_size_out_of_bounds", f"file exceeds maximum allowed {max_bytes} bytes")
            chunks.append(chunk)
    finally:
        os.close(fd)
    if total != finfo.st_size:
        _fail("file_changed_during_read", "file size changed while reading")
    raw = b"".join(chunks)
    return raw, _sha256_bytes(raw)


def _validate_managed_runtime_diff_block(raw_mr: Any) -> dict[str, Any]:
    if not isinstance(raw_mr, dict) or not raw_mr:
        _fail("invalid_manifest", "managedRuntime must be a non-empty object")
    unknown = set(raw_mr.keys()) - ALLOWED_MANAGED_RUNTIME_KEYS
    if unknown:
        _fail("invalid_manifest", "unknown managedRuntime keys")
    runtime_id = raw_mr.get("runtimeId")
    if not _is_valid_id(runtime_id):
        _fail("invalid_manifest", "managedRuntime.runtimeId is invalid")
    artifacts: dict[str, dict[str, Any]] = {}
    raw_arts = raw_mr.get("pinnedArtifacts", [])
    if not isinstance(raw_arts, list) or len(raw_arts) > 8:
        _fail("invalid_manifest", "managedRuntime.pinnedArtifacts must be a list of at most 8 items")
    for item in raw_arts:
        if not isinstance(item, dict):
            _fail("invalid_manifest", "managedRuntime.pinnedArtifacts entry must be an object")
        plat = item.get("platform")
        dig = item.get("sha256")
        if not isinstance(plat, str) or plat not in SUPPORTED_PLATFORMS or not _is_valid_digest(dig):
            _fail("invalid_manifest", "managedRuntime.pinnedArtifacts entry has invalid platform or sha256")
        artifacts[plat] = {
            "sha256": dig,
            "size": item.get("size"),
            "upstreamLicense": item.get("upstreamLicense"),
        }
    iso = raw_mr.get("isolationProfile")
    if iso is not None and not isinstance(iso, dict):
        _fail("invalid_manifest", "managedRuntime.isolationProfile must be an object")
    return {
        "runtimeId": runtime_id,
        "upstreamLicense": raw_mr.get("upstreamLicense"),
        "pinnedArtifacts": artifacts,
        "isolationProfile": dict(iso) if isinstance(iso, dict) else {},
    }


def _normalize_manifest_for_diff(manifest_doc: dict[str, Any], *, packed: bool) -> dict[str, Any]:
    """Validate and normalize a packed or source manifest.json for structured permission/schema diffing."""
    work = dict(manifest_doc)
    managed_runtime: dict[str, Any] | None = None
    if "managedRuntime" in work:
        managed_runtime = _validate_managed_runtime_diff_block(work.pop("managedRuntime"))

    if not packed:
        # Source manifests omit pack-injected fields; supply deterministic synthetic placeholders for v2 validation.
        work.setdefault("platform", "windows-amd64")
        work.setdefault("workerSha256", "0" * 64)
        if "uiApp" in work and "uiAppSha256" not in work:
            work["uiAppSha256"] = "0" * 64

    parsed = _validate_manifest_v2(work)
    raw_actions = {a["id"]: a for a in manifest_doc.get("actions", []) if isinstance(a, dict) and isinstance(a.get("id"), str)}
    raw_cd = manifest_doc.get("connectorDaemon") if isinstance(manifest_doc.get("connectorDaemon"), dict) else None

    ui_norm: dict[str, Any] | None = None
    if parsed["uiApp"] is not None:
        ui_norm = {
            "entry": parsed["uiApp"]["entry"],
            "allowedActions": sorted(parsed["uiApp"]["allowedActions"]),
            "allowForms": bool(parsed["uiApp"]["allowForms"]),
            "maxBytes": int(parsed["uiApp"]["maxBytes"]),
        }

    cd_norm: dict[str, Any] | None = None
    if raw_cd is not None:
        cd_norm = {
            "heartbeatIntervalMs": raw_cd.get("heartbeatIntervalMs"),
            "maxEventBytes": raw_cd.get("maxEventBytes"),
            "maxEventsPerMinute": raw_cd.get("maxEventsPerMinute"),
            "declaredTopics": sorted(raw_cd.get("declaredTopics", [])),
            "requiredSecretKeys": sorted(raw_cd.get("requiredSecretKeys", [])),
            "supportsActionDispatch": bool(raw_cd.get("supportsActionDispatch", False)),
        }

    return {
        "id": parsed["id"],
        "version": parsed["version"],
        "publisher": parsed["publisher"],
        "license": _public_origin(parsed["license"], _LICENSE),
        "maxFrameBytes": parsed["maxFrameBytes"],
        "permissions": {
            "network": bool(parsed["directNetwork"]),
            "storage": sorted(parsed["directStorage"]),
            "declarativeData": {
                "declared": bool(parsed["declarativeDataDeclared"]),
                "read": bool(parsed["declarativeData"]["read"]),
                "writeCas": bool(parsed["declarativeData"]["writeCas"]),
                "mediaRead": bool(parsed["declarativeData"]["mediaRead"]),
            },
        },
        "connectorDaemon": cd_norm,
        "uiApp": ui_norm,
        "domains": {
            d["id"]: {
                "id": d["id"],
                "contract": d["contract"],
                "effectiveScope": d["effectiveScope"],
                "effectiveTargetScopes": sorted(d["effectiveTargetScopes"]),
            }
            for d in parsed["domains"]
        },
        "actions": {
            a["id"]: {
                "id": a["id"],
                "scope": a["scope"],
                "effectiveTargetScopes": sorted(a["effectiveTargetScopes"]),
                "input": raw_actions[a["id"]]["input"],
                "output": raw_actions[a["id"]]["output"],
            }
            for a in parsed["actions"]
        },
        "managedRuntime": managed_runtime,
    }


def _load_target_for_diff(path: Path, expected_sha256: str | None = None) -> dict[str, Any]:
    suffix = path.suffix.lower()
    if suffix == ".zip":
        if expected_sha256 is not None:
            raw, actual_sha = read_regular_archive(path, expected_sha256)
        else:
            raw, actual_sha = _read_regular_file_bounded(path, MAX_ARCHIVE_BYTES)
        entries = _extract_verified_entries_in_memory(raw)
        if "manifest.json" not in entries:
            _fail("missing_manifest", "archive is missing required manifest.json entry")
        manifest_doc = decode_strict_json(entries["manifest.json"])
        norm = _normalize_manifest_for_diff(manifest_doc, packed=True)
        worker_entry = _worker_entry_for(manifest_doc["platform"])
        if worker_entry not in entries or not hmac.compare_digest(_sha256_bytes(entries[worker_entry]), manifest_doc["workerSha256"]):
            _fail("worker_sha256_mismatch", "worker SHA-256 mismatch")
        if norm["uiApp"] is not None:
            if UI_APP_CANONICAL_ENTRY not in entries:
                _fail("invalid_package_layout", "archive missing ui/index.html")
            validate_ui_app_html(entries[UI_APP_CANONICAL_ENTRY], norm["uiApp"]["maxBytes"])
        norm["inputKind"] = "zip"
        norm["inputSha256"] = actual_sha
        return norm
    if suffix == ".json":
        raw, actual_sha = _read_regular_file_bounded(path, MAX_MANIFEST_BYTES)
        if expected_sha256 is not None:
            if not _is_valid_digest(expected_sha256):
                _fail("invalid_sha256", "expected SHA-256 must be 64 lowercase hexadecimal characters")
            if not hmac.compare_digest(actual_sha, expected_sha256):
                _fail("archive_sha256_mismatch", "manifest SHA-256 mismatch")
        manifest_doc = decode_strict_json(raw)
        packed = "workerSha256" in manifest_doc and "platform" in manifest_doc
        norm = _normalize_manifest_for_diff(manifest_doc, packed=packed)
        norm["inputKind"] = "manifest"
        norm["inputSha256"] = actual_sha
        return norm
    _fail("invalid_archive_extension", "diff inputs must be .zip packages or manifest .json files")
    raise AssertionError("unreachable")


def _compare_schema_node(
    base_node: dict[str, Any],
    head_node: dict[str, Any],
    path: str,
    direction: str,
    breaking: list[dict[str, Any]],
    non_breaking: list[dict[str, Any]],
) -> None:
    """Recursively compare closed sdk.Schema nodes for input/output compatibility."""
    btype = base_node.get("type")
    htype = head_node.get("type")
    if btype != htype:
        breaking.append(
            {
                "path": path,
                "direction": direction,
                "reason": "type_changed",
                "before": btype,
                "after": htype,
                "summary": f"{direction} field {path} changed type from {btype} to {htype}",
            }
        )
        return

    if btype == "string":
        bmax = base_node.get("maxLength")
        hmax = head_node.get("maxLength")
        if bmax != hmax:
            if direction == "input" and hmax < bmax:
                breaking.append(
                    {
                        "path": path,
                        "direction": direction,
                        "reason": "max_length_tightened",
                        "before": bmax,
                        "after": hmax,
                        "summary": f"input field {path} tightened maxLength ({bmax} -> {hmax})",
                    }
                )
            elif direction == "output" and hmax > bmax:
                breaking.append(
                    {
                        "path": path,
                        "direction": direction,
                        "reason": "output_max_length_expanded",
                        "before": bmax,
                        "after": hmax,
                        "summary": f"output field {path} expanded maxLength beyond prior contract ({bmax} -> {hmax})",
                    }
                )
            else:
                non_breaking.append(
                    {
                        "path": path,
                        "direction": direction,
                        "reason": "max_length_relaxed",
                        "before": bmax,
                        "after": hmax,
                        "summary": f"{direction} field {path} adjusted maxLength ({bmax} -> {hmax})",
                    }
                )
        return

    if btype in ("integer", "number"):
        bmin, hmin = base_node.get("minimum"), head_node.get("minimum")
        bmax, hmax = base_node.get("maximum"), head_node.get("maximum")
        if bmin != hmin:
            tightened_input = direction == "input" and hmin is not None and (bmin is None or hmin > bmin)
            widened_output = direction == "output" and (hmin is None or (bmin is not None and hmin < bmin))
            if tightened_input or widened_output:
                breaking.append(
                    {
                        "path": path,
                        "direction": direction,
                        "reason": "minimum_incompatible",
                        "before": bmin,
                        "after": hmin,
                        "summary": f"{direction} field {path} changed minimum incompatibly ({bmin} -> {hmin})",
                    }
                )
            else:
                non_breaking.append(
                    {
                        "path": path,
                        "direction": direction,
                        "reason": "minimum_compatible",
                        "before": bmin,
                        "after": hmin,
                        "summary": f"{direction} field {path} adjusted minimum ({bmin} -> {hmin})",
                    }
                )
        if bmax != hmax:
            tightened_input = direction == "input" and hmax is not None and (bmax is None or hmax < bmax)
            widened_output = direction == "output" and (hmax is None or (bmax is not None and hmax > bmax))
            if tightened_input or widened_output:
                breaking.append(
                    {
                        "path": path,
                        "direction": direction,
                        "reason": "maximum_incompatible",
                        "before": bmax,
                        "after": hmax,
                        "summary": f"{direction} field {path} changed maximum incompatibly ({bmax} -> {hmax})",
                    }
                )
            else:
                non_breaking.append(
                    {
                        "path": path,
                        "direction": direction,
                        "reason": "maximum_compatible",
                        "before": bmax,
                        "after": hmax,
                        "summary": f"{direction} field {path} adjusted maximum ({bmax} -> {hmax})",
                    }
                )
        return

    if btype == "array":
        bmax = base_node.get("maxItems")
        hmax = head_node.get("maxItems")
        if bmax != hmax:
            if (direction == "input" and hmax < bmax) or (direction == "output" and hmax > bmax):
                breaking.append(
                    {
                        "path": path,
                        "direction": direction,
                        "reason": "max_items_incompatible",
                        "before": bmax,
                        "after": hmax,
                        "summary": f"{direction} array {path} changed maxItems incompatibly ({bmax} -> {hmax})",
                    }
                )
            else:
                non_breaking.append(
                    {
                        "path": path,
                        "direction": direction,
                        "reason": "max_items_compatible",
                        "before": bmax,
                        "after": hmax,
                        "summary": f"{direction} array {path} adjusted maxItems ({bmax} -> {hmax})",
                    }
                )
        _compare_schema_node(base_node["items"], head_node["items"], f"{path}[]", direction, breaking, non_breaking)
        return

    if btype == "object":
        bprops = base_node.get("properties", {})
        hprops = head_node.get("properties", {})
        breq = set(base_node.get("required", []))
        hreq = set(head_node.get("required", []))

        for key in sorted(set(bprops.keys()) - set(hprops.keys())):
            child_path = f"{path}.{key}"
            breaking.append(
                {
                    "path": child_path,
                    "direction": direction,
                    "reason": "property_removed",
                    "before": bprops[key].get("type"),
                    "after": None,
                    "summary": f"{direction} property {child_path} removed",
                }
            )

        for key in sorted(set(hprops.keys()) - set(bprops.keys())):
            child_path = f"{path}.{key}"
            if direction == "input" and key in hreq:
                breaking.append(
                    {
                        "path": child_path,
                        "direction": direction,
                        "reason": "required_input_added",
                        "before": None,
                        "after": hprops[key].get("type"),
                        "summary": f"new required input property {child_path} added",
                    }
                )
            else:
                non_breaking.append(
                    {
                        "path": child_path,
                        "direction": direction,
                        "reason": "property_added",
                        "before": None,
                        "after": hprops[key].get("type"),
                        "summary": f"{direction} property {child_path} added",
                    }
                )

        for key in sorted(set(bprops.keys()) & set(hprops.keys())):
            child_path = f"{path}.{key}"
            if direction == "input" and key not in breq and key in hreq:
                breaking.append(
                    {
                        "path": child_path,
                        "direction": direction,
                        "reason": "input_became_required",
                        "before": False,
                        "after": True,
                        "summary": f"input property {child_path} changed from optional to required",
                    }
                )
            elif direction == "output" and key in breq and key not in hreq:
                breaking.append(
                    {
                        "path": child_path,
                        "direction": direction,
                        "reason": "output_no_longer_required",
                        "before": True,
                        "after": False,
                        "summary": f"output property {child_path} is no longer guaranteed required",
                    }
                )
            elif (key in breq) != (key in hreq):
                non_breaking.append(
                    {
                        "path": child_path,
                        "direction": direction,
                        "reason": "required_relaxed",
                        "before": key in breq,
                        "after": key in hreq,
                        "summary": f"{direction} property {child_path} required flag changed ({key in breq} -> {key in hreq})",
                    }
                )
            _compare_schema_node(bprops[key], hprops[key], child_path, direction, breaking, non_breaking)


def _parse_semver_major(ver: str) -> int:
    return int(ver.split(".", 1)[0])


def diff_plugin_permissions(
    base_path: Path,
    head_path: Path,
    *,
    base_sha256: str | None = None,
    head_sha256: str | None = None,
    include_schema_compat: bool = True,
) -> dict[str, Any]:
    """Compare two plugin .zip archives or manifest.json files for permission escalation and schema compatibility."""
    base = _load_target_for_diff(base_path, base_sha256)
    head = _load_target_for_diff(head_path, head_sha256)

    changes: list[dict[str, Any]] = []
    schema_breaking: list[dict[str, Any]] = []
    schema_non_breaking: list[dict[str, Any]] = []
    permission_escalated = False

    def record(category: str, field: str, kind: str, severity: str, before: Any, after: Any, summary: str, *, escalated: bool = False) -> None:
        nonlocal permission_escalated
        if escalated:
            permission_escalated = True
        changes.append(
            {
                "category": category,
                "field": field,
                "kind": kind,
                "severity": severity,
                "before": before,
                "after": after,
                "summary": summary,
            }
        )

    # 1. Permissions: network, storage, declarativeData
    bp, hp = base["permissions"], head["permissions"]
    if bp["network"] != hp["network"]:
        if hp["network"]:
            record("permissions", "permissions.network", "escalated", "elevated", False, True, "Direct network permission enabled (false -> true)", escalated=True)
        else:
            record("permissions", "permissions.network", "reduced", "low", True, False, "Direct network permission disabled (true -> false)")

    b_storage, h_storage = set(bp["storage"]), set(hp["storage"])
    for st_item in sorted(h_storage - b_storage):
        record("permissions", f"permissions.storage.{st_item}", "added", "elevated", False, True, f"Added managed storage permission '{st_item}'", escalated=True)
    for st_item in sorted(b_storage - h_storage):
        record("permissions", f"permissions.storage.{st_item}", "removed", "low", True, False, f"Removed managed storage permission '{st_item}'")

    b_dd, h_dd = bp["declarativeData"], hp["declarativeData"]
    for flag in ("read", "writeCas", "mediaRead"):
        if b_dd[flag] != h_dd[flag]:
            if h_dd[flag]:
                record("permissions", f"permissions.declarativeData.{flag}", "escalated", "elevated", False, True, f"Enabled declarativeData.{flag}", escalated=True)
            else:
                record("permissions", f"permissions.declarativeData.{flag}", "reduced", "low", True, False, f"Disabled declarativeData.{flag}")

    # 2. maxFrameBytes
    if base["maxFrameBytes"] != head["maxFrameBytes"]:
        if head["maxFrameBytes"] > base["maxFrameBytes"]:
            record("limits", "maxFrameBytes", "increased", "elevated", base["maxFrameBytes"], head["maxFrameBytes"], f"maxFrameBytes expanded ({base['maxFrameBytes']} -> {head['maxFrameBytes']})", escalated=True)
        else:
            record("limits", "maxFrameBytes", "decreased", "low", base["maxFrameBytes"], head["maxFrameBytes"], f"maxFrameBytes reduced ({base['maxFrameBytes']} -> {head['maxFrameBytes']})")

    # 3. connectorDaemon
    b_cd, h_cd = base["connectorDaemon"], head["connectorDaemon"]
    if b_cd is None and h_cd is not None:
        record("connectorDaemon", "connectorDaemon", "added", "elevated", None, h_cd, "Added long-lived connectorDaemon configuration", escalated=True)
    elif b_cd is not None and h_cd is None:
        record("connectorDaemon", "connectorDaemon", "removed", "breaking", b_cd, None, "Removed connectorDaemon configuration")
    elif b_cd is not None and h_cd is not None:
        for topic in sorted(set(h_cd["declaredTopics"]) - set(b_cd["declaredTopics"])):
            record("connectorDaemon", "connectorDaemon.declaredTopics", "added", "elevated", None, topic, f"Added connectorDaemon declaredTopic '{topic}'", escalated=True)
        for topic in sorted(set(b_cd["declaredTopics"]) - set(h_cd["declaredTopics"])):
            record("connectorDaemon", "connectorDaemon.declaredTopics", "removed", "low", topic, None, f"Removed connectorDaemon declaredTopic '{topic}'")
        for sk in sorted(set(h_cd["requiredSecretKeys"]) - set(b_cd["requiredSecretKeys"])):
            record("connectorDaemon", "connectorDaemon.requiredSecretKeys", "added", "elevated", None, sk, f"Added connectorDaemon requiredSecretKey '{sk}'", escalated=True)
        for sk in sorted(set(b_cd["requiredSecretKeys"]) - set(h_cd["requiredSecretKeys"])):
            record("connectorDaemon", "connectorDaemon.requiredSecretKeys", "removed", "low", sk, None, f"Removed connectorDaemon requiredSecretKey '{sk}'")
        if b_cd["supportsActionDispatch"] != h_cd["supportsActionDispatch"]:
            if h_cd["supportsActionDispatch"]:
                record("connectorDaemon", "connectorDaemon.supportsActionDispatch", "escalated", "elevated", False, True, "Enabled connectorDaemon action dispatch", escalated=True)
            else:
                record("connectorDaemon", "connectorDaemon.supportsActionDispatch", "reduced", "breaking", True, False, "Disabled connectorDaemon action dispatch")
        for num_field in ("maxEventBytes", "maxEventsPerMinute"):
            bv, hv = b_cd.get(num_field), h_cd.get(num_field)
            if bv != hv:
                increased = hv is not None and (bv is None or hv > bv)
                record("connectorDaemon", f"connectorDaemon.{num_field}", "increased" if increased else "changed", "elevated" if increased else "low", bv, hv, f"connectorDaemon.{num_field} changed ({bv} -> {hv})", escalated=increased)
        if b_cd.get("heartbeatIntervalMs") != h_cd.get("heartbeatIntervalMs"):
            record("connectorDaemon", "connectorDaemon.heartbeatIntervalMs", "changed", "low", b_cd.get("heartbeatIntervalMs"), h_cd.get("heartbeatIntervalMs"), f"connectorDaemon.heartbeatIntervalMs changed ({b_cd.get('heartbeatIntervalMs')} -> {h_cd.get('heartbeatIntervalMs')})")

    # 4. uiApp
    b_ui, h_ui = base["uiApp"], head["uiApp"]
    if b_ui is None and h_ui is not None:
        esc = bool(h_ui["allowForms"] or h_ui["allowedActions"])
        record("uiApp", "uiApp", "added", "elevated" if esc else "low", None, h_ui, "Added isolated uiApp panel", escalated=esc)
    elif b_ui is not None and h_ui is None:
        record("uiApp", "uiApp", "removed", "low", b_ui, None, "Removed isolated uiApp panel")
    elif b_ui is not None and h_ui is not None:
        if b_ui["allowForms"] != h_ui["allowForms"]:
            if h_ui["allowForms"]:
                record("uiApp", "uiApp.allowForms", "escalated", "elevated", False, True, "Enabled uiApp.allowForms (false -> true)", escalated=True)
            else:
                record("uiApp", "uiApp.allowForms", "reduced", "low", True, False, "Disabled uiApp.allowForms (true -> false)")
        if b_ui["maxBytes"] != h_ui["maxBytes"]:
            inc = h_ui["maxBytes"] > b_ui["maxBytes"]
            record("uiApp", "uiApp.maxBytes", "increased" if inc else "decreased", "elevated" if inc else "low", b_ui["maxBytes"], h_ui["maxBytes"], f"uiApp.maxBytes changed ({b_ui['maxBytes']} -> {h_ui['maxBytes']})", escalated=inc)
        for aid in sorted(set(h_ui["allowedActions"]) - set(b_ui["allowedActions"])):
            record("uiApp", "uiApp.allowedActions", "added", "elevated", None, aid, f"Exposed action '{aid}' to uiApp", escalated=True)
        for aid in sorted(set(b_ui["allowedActions"]) - set(h_ui["allowedActions"])):
            record("uiApp", "uiApp.allowedActions", "removed", "low", aid, None, f"Revoked action '{aid}' from uiApp")

    # 5. domains[]
    b_doms, h_doms = base["domains"], head["domains"]
    for did in sorted(set(h_doms.keys()) - set(b_doms.keys())):
        record("domains", f"domains.{did}", "added", "elevated", None, h_doms[did], f"Added domain capability '{did}' ({h_doms[did]['contract']})", escalated=True)
    for did in sorted(set(b_doms.keys()) - set(h_doms.keys())):
        record("domains", f"domains.{did}", "removed", "breaking", b_doms[did], None, f"Removed domain capability '{did}' ({b_doms[did]['contract']})")
    for did in sorted(set(b_doms.keys()) & set(h_doms.keys())):
        bd, hd = b_doms[did], h_doms[did]
        if bd["contract"] != hd["contract"]:
            record("domains", f"domains.{did}.contract", "changed", "breaking", bd["contract"], hd["contract"], f"Domain '{did}' contract changed ({bd['contract']} -> {hd['contract']})")
        b_scopes, h_scopes = set(bd["effectiveTargetScopes"]), set(hd["effectiveTargetScopes"])
        if b_scopes != h_scopes:
            if b_scopes - h_scopes:
                record("domains", f"domains.{did}.scope", "narrowed", "breaking", bd["effectiveScope"], hd["effectiveScope"], f"Domain '{did}' scope narrowed ({bd['effectiveScope']} -> {hd['effectiveScope']})")
            if h_scopes - b_scopes:
                record("domains", f"domains.{did}.scope", "widened", "elevated", bd["effectiveScope"], hd["effectiveScope"], f"Domain '{did}' scope widened ({bd['effectiveScope']} -> {hd['effectiveScope']})", escalated=True)

    # 6. actions[] and schema compatibility
    b_acts, h_acts = base["actions"], head["actions"]
    for aid in sorted(set(h_acts.keys()) - set(b_acts.keys())):
        h_scopes = set(h_acts[aid]["effectiveTargetScopes"])
        widened = "console" in h_scopes and "workspace" in h_scopes
        record("actions", f"actions.{aid}", "added", "elevated" if widened else "low", None, {"scope": h_acts[aid]["scope"]}, f"Added action '{aid}' (scope={h_acts[aid]['scope']})", escalated=widened)
    for aid in sorted(set(b_acts.keys()) - set(h_acts.keys())):
        record("actions", f"actions.{aid}", "removed", "breaking", {"scope": b_acts[aid]["scope"]}, None, f"Removed action '{aid}'")
        schema_breaking.append(
            {
                "path": f"actions.{aid}",
                "direction": "action",
                "reason": "action_removed",
                "before": aid,
                "after": None,
                "summary": f"action '{aid}' was removed",
            }
        )
    for aid in sorted(set(b_acts.keys()) & set(h_acts.keys())):
        ba, ha = b_acts[aid], h_acts[aid]
        b_scopes, h_scopes = set(ba["effectiveTargetScopes"]), set(ha["effectiveTargetScopes"])
        if b_scopes != h_scopes:
            if b_scopes - h_scopes:
                record("actions", f"actions.{aid}.scope", "narrowed", "breaking", ba["scope"], ha["scope"], f"Action '{aid}' scope narrowed ({ba['scope']} -> {ha['scope']})")
            if h_scopes - b_scopes:
                record("actions", f"actions.{aid}.scope", "widened", "elevated", ba["scope"], ha["scope"], f"Action '{aid}' scope widened ({ba['scope']} -> {ha['scope']})", escalated=True)
        if include_schema_compat:
            act_breaking: list[dict[str, Any]] = []
            act_non_breaking: list[dict[str, Any]] = []
            _compare_schema_node(ba["input"], ha["input"], f"actions.{aid}.input", "input", act_breaking, act_non_breaking)
            _compare_schema_node(ba["output"], ha["output"], f"actions.{aid}.output", "output", act_breaking, act_non_breaking)
            for item in act_breaking:
                schema_breaking.append(item)
                record("schema", item["path"], item["reason"], "breaking", item["before"], item["after"], item["summary"])
            for item in act_non_breaking:
                schema_non_breaking.append(item)
                record("schema", item["path"], item["reason"], "low", item["before"], item["after"], item["summary"])

    # 7. Optional managedRuntime
    b_mr, h_mr = base["managedRuntime"], head["managedRuntime"]
    if b_mr is None and h_mr is not None:
        record("managedRuntime", "managedRuntime", "added", "elevated", None, h_mr["runtimeId"], f"Added managedRuntime '{h_mr['runtimeId']}'", escalated=True)
    elif b_mr is not None and h_mr is None:
        record("managedRuntime", "managedRuntime", "removed", "breaking", b_mr["runtimeId"], None, f"Removed managedRuntime '{b_mr['runtimeId']}'")
    elif b_mr is not None and h_mr is not None:
        if b_mr["runtimeId"] != h_mr["runtimeId"]:
            record("managedRuntime", "managedRuntime.runtimeId", "changed", "breaking", b_mr["runtimeId"], h_mr["runtimeId"], f"managedRuntime.runtimeId changed ({b_mr['runtimeId']} -> {h_mr['runtimeId']})")
        if b_mr["upstreamLicense"] != h_mr["upstreamLicense"]:
            record("managedRuntime", "managedRuntime.upstreamLicense", "changed", "elevated", b_mr["upstreamLicense"], h_mr["upstreamLicense"], f"managedRuntime.upstreamLicense changed ({b_mr['upstreamLicense']} -> {h_mr['upstreamLicense']})", escalated=True)
        b_arts, h_arts = b_mr["pinnedArtifacts"], h_mr["pinnedArtifacts"]
        for plat in sorted(set(b_arts.keys()) | set(h_arts.keys())):
            if b_arts.get(plat) != h_arts.get(plat):
                record("managedRuntime", f"managedRuntime.pinnedArtifacts.{plat}", "changed", "elevated", b_arts.get(plat), h_arts.get(plat), f"managedRuntime artifact changed for {plat}", escalated=True)
        if b_mr["isolationProfile"] != h_mr["isolationProfile"]:
            record("managedRuntime", "managedRuntime.isolationProfile", "changed", "elevated", b_mr["isolationProfile"], h_mr["isolationProfile"], "managedRuntime.isolationProfile changed", escalated=True)

    # Deterministic riskDelta aggregation
    risk_delta = "none"
    for ch in changes:
        if RISK_LEVEL_ORDER[ch["severity"]] > RISK_LEVEL_ORDER[risk_delta]:
            risk_delta = ch["severity"]

    breaking_change = risk_delta == "breaking" or len(schema_breaking) > 0
    major_bumped = _parse_semver_major(head["version"]) > _parse_semver_major(base["version"])
    semver_warning: str | None = None
    if breaking_change and not major_bumped:
        semver_warning = (
            f"Breaking contract/schema changes detected without a Major SemVer bump "
            f"({base['version']} -> {head['version']})."
        )

    changes.sort(key=lambda c: (-RISK_LEVEL_ORDER[c["severity"]], c["category"], c["field"], c["kind"]))

    return {
        "schemaVersion": DIFF_SCHEMA_VERSION,
        "base": {
            "id": base["id"],
            "version": base["version"],
            "inputKind": base["inputKind"],
            "sha256": base["inputSha256"],
        },
        "head": {
            "id": head["id"],
            "version": head["version"],
            "inputKind": head["inputKind"],
            "sha256": head["inputSha256"],
        },
        "riskDelta": risk_delta,
        "permissionEscalated": permission_escalated,
        "breakingChange": breaking_change,
        "semverAdvisory": {
            "baseVersion": base["version"],
            "headVersion": head["version"],
            "majorBumped": major_bumped,
            "requiresMajorBump": breaking_change,
            "warning": semver_warning,
        },
        "changeCount": len(changes),
        "changes": changes,
        "schemaCompat": {
            "checked": include_schema_compat,
            "compatible": len(schema_breaking) == 0,
            "breakingChanges": schema_breaking,
            "nonBreakingChanges": schema_non_breaking,
        },
    }


def to_permission_diff_contract_v1(report: dict[str, Any]) -> dict[str, Any]:
    """Project a rich diff_plugin_permissions report into Host's strict PermissionDiffReport/1 schema."""
    added_perms: list[str] = []
    removed_perms: list[str] = []
    schema_changes: list[dict[str, Any]] = []
    managed_runtime_changed = False

    def _add_unique(target: list[str], item: str) -> None:
        if item not in target:
            target.append(item)

    reason_to_kind = {
        "action_removed": "action_removed",
        "required_input_added": "input_required_added",
        "input_became_required": "input_required_added",
        "max_length_tightened": "input_limit_tightened",
        "max_items_tightened": "input_limit_tightened",
        "minimum_tightened": "input_limit_tightened",
        "maximum_tightened": "input_limit_tightened",
        "property_removed": "output_field_removed",
        "output_no_longer_required": "output_field_removed",
        "type_changed": "type_changed",
    }

    for ch in report.get("changes", []):
        cat = ch["category"]
        field = ch["field"]
        kind = ch["kind"]
        sev = ch["severity"]
        summary = str(ch["summary"])[:512]
        if cat == "managedRuntime":
            managed_runtime_changed = True
            if kind in ("added", "changed"):
                _add_unique(added_perms, field)
            elif kind == "removed":
                _add_unique(removed_perms, field)
        elif cat in ("permissions", "limits", "connectorDaemon", "uiApp"):
            if kind in ("added", "escalated", "increased"):
                _add_unique(added_perms, field)
            elif kind in ("removed", "reduced", "decreased"):
                _add_unique(removed_perms, field)
        elif cat == "domains":
            if kind == "added":
                schema_changes.append({"target": field, "kind": "domain_added", "breaking": False, "detail": summary})
                _add_unique(added_perms, field)
            elif kind == "removed":
                schema_changes.append({"target": field, "kind": "domain_removed", "breaking": True, "detail": summary})
                _add_unique(removed_perms, field)
            else:
                schema_changes.append({"target": field, "kind": "type_changed", "breaking": sev == "breaking", "detail": summary})
        elif cat == "actions":
            if kind == "added":
                schema_changes.append({"target": field, "kind": "action_added", "breaking": False, "detail": summary})
            elif kind == "removed":
                schema_changes.append({"target": field, "kind": "action_removed", "breaking": True, "detail": summary})
            else:
                schema_changes.append({"target": field, "kind": "type_changed", "breaking": sev == "breaking", "detail": summary})
        elif cat == "schema":
            mapped = reason_to_kind.get(kind)
            if mapped:
                schema_changes.append(
                    {
                        "target": field,
                        "kind": mapped,
                        "breaking": sev == "breaking",
                        "detail": summary,
                    }
                )

    summary_text = (
        f"{report['head']['id']} ({report['base']['version']} -> {report['head']['version']}): "
        f"riskDelta={report['riskDelta']}, changes={report['changeCount']}"
    )
    return {
        "schemaVersion": "permission-diff/1",
        "packageId": report["head"]["id"],
        "baseVersion": report["base"]["version"],
        "headVersion": report["head"]["version"],
        "riskDelta": report["riskDelta"],
        "permissionEscalated": bool(report["permissionEscalated"]),
        "breakingChange": bool(report["breakingChange"]),
        "addedPermissions": added_perms[:64],
        "removedPermissions": removed_perms[:64],
        "schemaChanges": schema_changes[:128],
        "managedRuntimeChanged": managed_runtime_changed,
        "summary": summary_text[:1024],
    }


def format_diff_markdown(report: dict[str, Any]) -> str:
    """Render a deterministic Markdown PR review summary table from a diff report."""
    base = report["base"]
    head = report["head"]
    risk = report["riskDelta"]
    badge = {
        "none": "NONE (No permission or schema delta)",
        "low": "LOW (Additive / reduced surface)",
        "elevated": "ELEVATED (Permission or capability escalation - review required)",
        "breaking": "BREAKING (Incompatible contract or schema change - Major bump required)",
    }[risk]
    lines = [
        "### Plugin Permission & Schema Diff Report",
        "",
        f"- **Plugin**: `{head['id']}` (`{base['version']}` -> `{head['version']}`)",
        f"- **Risk Delta**: `{risk}` — {badge}",
        f"- **Permission Escalated**: `{'yes' if report['permissionEscalated'] else 'no'}`",
        f"- **Schema Compatible**: `{'yes' if report['schemaCompat']['compatible'] else 'no'}`",
    ]
    warn = report["semverAdvisory"].get("warning")
    if warn:
        lines.append(f"- **SemVer Advisory**: WARNING — {warn}")
    lines.append("")
    if not report["changes"]:
        lines.append("_No permission, capability, limit, or schema changes detected._")
        return "\n".join(lines) + "\n"

    lines.extend(
        [
            "| Severity | Category | Field | Change | Summary |",
            "| --- | --- | --- | --- | --- |",
        ]
    )
    for ch in report["changes"]:
        summary = str(ch["summary"]).replace("|", "\\|")
        lines.append(f"| `{ch['severity']}` | `{ch['category']}` | `{ch['field']}` | `{ch['kind']}` | {summary} |")
    return "\n".join(lines) + "\n"


def format_safe_json(doc: dict[str, Any]) -> str:
    return json.dumps(doc, ensure_ascii=False, indent=2, allow_nan=False) + "\n"


class _InspectionParser(argparse.ArgumentParser):
    def error(self, message: str) -> None:
        # argparse diagnostics may contain attacker-controlled paths or values.
        self.exit(2, "error [invalid_arguments]: expected a package with --sha256, or --diff <base> <head>.\n")


def build_parser() -> argparse.ArgumentParser:
    parser = _InspectionParser(
        prog="inspect_plugin_permissions.py",
        description=(
            "Offline static pre-install permission & Host-mediated side-effect disclosure "
            "and manifest/archive permission & schema diff tool for Aboard v2 plugins."
        ),
    )
    parser.add_argument(
        "package",
        nargs="?",
        type=Path,
        help="Path to a single Aboard v2 plugin .zip package (regular file, <= 64 MiB).",
    )
    parser.add_argument(
        "--sha256",
        help="Required for single-package mode: expected lowercase 64-hex SHA-256 digest of the .zip archive.",
    )
    parser.add_argument(
        "--diff",
        nargs=2,
        metavar=("BASE", "HEAD"),
        type=Path,
        help="Compare two plugin .zip archives or manifest.json files for permission & schema diffs.",
    )
    parser.add_argument(
        "--base-sha256",
        help="Optional expected lowercase 64-hex SHA-256 digest of BASE input in --diff mode.",
    )
    parser.add_argument(
        "--head-sha256",
        help="Optional expected lowercase 64-hex SHA-256 digest of HEAD input in --diff mode.",
    )
    parser.add_argument(
        "--format",
        choices=("json", "markdown", "contract-v1"),
        default="json",
        help="Output format (json for single-package or --diff; markdown and contract-v1 supported for --diff).",
    )
    parser.add_argument(
        "--schema-compat",
        action="store_true",
        help="Enable strict recursive action input/output schema compatibility evaluation in --diff mode.",
    )
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    if args.diff is not None:
        if args.package is not None or args.sha256 is not None:
            parser.error("cannot combine positional package/--sha256 with --diff")
        try:
            report = diff_plugin_permissions(
                args.diff[0],
                args.diff[1],
                base_sha256=args.base_sha256,
                head_sha256=args.head_sha256,
                include_schema_compat=True,
            )
        except InspectionError as exc:
            print(f"error [{exc.code}]: permission diff rejected the input.", file=sys.stderr)
            return 2
        except (OSError, ValueError, OverflowError, UnicodeError, zipfile.BadZipFile, struct.error):
            print("error [invalid_input]: unable to read or decode diff inputs.", file=sys.stderr)
            return 2
        if args.format == "markdown":
            sys.stdout.write(format_diff_markdown(report))
        elif args.format == "contract-v1":
            sys.stdout.write(format_safe_json(to_permission_diff_contract_v1(report)))
        else:
            sys.stdout.write(format_safe_json(report))
        return 0

    if args.package is None or not args.sha256 or args.format != "json":
        parser.error("expected a package and --sha256 digest")
    try:
        report = inspect_package_file(args.package, args.sha256)
    except InspectionError as exc:
        print(f"error [{exc.code}]: package inspection rejected the input.", file=sys.stderr)
        return 2
    except (OSError, ValueError, OverflowError, UnicodeError, zipfile.BadZipFile, struct.error):
        print("error [invalid_input]: unable to read or decode the package.", file=sys.stderr)
        return 2
    sys.stdout.write(format_safe_json(report))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
