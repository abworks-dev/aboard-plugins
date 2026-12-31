#!/usr/bin/env python3
"""Offline External Plugin Forge: gap-spec validator, 4-bus Go scaffolder, and local builder."""

from __future__ import annotations

import base64
from datetime import datetime, timezone
import hashlib
import io
import json
import math
import os
from pathlib import Path
import re
import shutil
import stat
import tempfile
from typing import Any
import unicodedata
from zipfile import ZipFile

from tools import darwin_adhoc
from tools import inspect_plugin_permissions
from tools import plugin_ctl as ctl

GAP_SPEC_SCHEMA_VERSION = "aboard.plugin-gap-spec/1"
MAX_GAP_SPEC_BYTES = 64 * 1024  # 64 KiB
ALLOWED_BUSES = ("tool", "daemon", "webhook", "ui")

ALLOWED_GAP_SPEC_KEYS = frozenset(
    {
        # Canonical nested PluginGapSpecV1 keys (Host plugin_gap_spec.go & Workbench plugin-gap-spec.ts)
        "schemaVersion",
        "exportedAt",
        "sourceBlueprint",
        "identity",
        "module",
        "buses",
        "permissions",
        "suggestedBindingScope",
        "acceptanceChecklist",
        # Flat / author-shorthand keys (backward-compatible)
        "suggestedId",
        "publisher",
        "version",
        "title",
        "summary",
        "license",
        "source",
        "category",
        "tags",
        "actions",
        "declarativeDataScope",
        "declaredTopics",
        "requiredSecretKeys",
        "daemon",
        "connectorDaemon",
        "webhook",
        "ui",
        "uiApp",
        "maxFrameBytes",
        "gapSummary",
        "missingCapabilities",
    }
)

SAFE_SCOPE_ID_RE = re.compile(r"^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$")
SAFE_TABLE_SCOPE_RE = re.compile(
    r"^(?:[a-z0-9][a-z0-9._-]{0,63}:[a-z][a-z0-9_-]{0,63}|[a-zA-Z0-9][a-zA-Z0-9._-]{0,63})$"
)
SAFE_HEADER_RE = re.compile(r"^[A-Za-z0-9-]{1,64}$")
SAFE_CHANNEL_RE = re.compile(r"^[a-z0-9][a-z0-9_-]{0,31}$")
SCHEMA_FIELD_NAME_RE = re.compile(r"^[A-Za-z][A-Za-z0-9_-]{0,63}$")
DRIVE_PREFIX_RE = re.compile(r"^[A-Za-z]:")

SECRET_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("Bearer token", re.compile(r"(?i)\bBearer\s+")),
    ("API secret key (sk-)", re.compile(r"(?<![A-Za-z0-9_-])sk-[A-Za-z0-9_-]{3,}")),
    ("GitHub token (gh*_)", re.compile(r"\bgh[opsu]_[A-Za-z0-9]{4,}")),
    ("GitHub PAT", re.compile(r"\bgithub_pat_[A-Za-z0-9_]{4,}")),
    ("AWS access key", re.compile(r"\bAKIA[0-9A-Z]{16}\b")),
    ("Slack token", re.compile(r"\bxox[baprs]-[A-Za-z0-9-]{4,}")),
    ("Aboard token", re.compile(r"\babp_[A-Za-z0-9_-]{4,}")),
    ("JWT token", re.compile(r"\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b")),
    ("Private key block", re.compile(r"PRIVATE\s+KEY")),
    ("Host web session header", re.compile(r"(?i)X-Aboard-(?:Web-Session|CSRF)")),
    ("Host continuation token", re.compile(r"(?i)aboard\.web-continuation")),
    ("Database credential URI", re.compile(r"(?i)(?:postgres(?:ql)?|mysql|redis|mongodb(?:\+srv)?)://[^\s\"']+")),
)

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
SCHEMA_MAX_STRING_LENGTH = 65536
SCHEMA_MAX_DEPTH = 8
SCHEMA_MAX_NODES = 256
SCHEMA_MAX_ARRAY_ITEMS = 1024
SCHEMA_MAX_FIELDS = 64
MAX_SAFE_INTEGER = (1 << 53) - 1


def _is_strict_int(val: Any) -> bool:
    return isinstance(val, int) and not isinstance(val, bool)


def _is_strict_number(val: Any) -> bool:
    return isinstance(val, (int, float)) and not isinstance(val, bool)


def _has_control_or_format_char(text: str) -> bool:
    for ch in text:
        if unicodedata.category(ch) in ("Cc", "Cf"):
            return True
    return False


def _validate_text(value: Any, field: str, max_len: int) -> str:
    ctl.require(isinstance(value, str), f"{field} must be a string")
    trimmed = value.strip()
    ctl.require(
        1 <= len(trimmed) <= max_len and trimmed == value and not _has_control_or_format_char(value),
        f"{field} must be non-empty trimmed text (<= {max_len} chars) without control characters",
    )
    return value


def _check_no_path_traversal(value: str, field: str, *, allow_slash: bool = False) -> None:
    ctl.require("\x00" not in value and "\\" not in value, f"{field} contains forbidden path separator or NUL byte")
    ctl.require(".." not in value, f"{field} contains forbidden path traversal sequence '..'")
    ctl.require(not value.startswith("/"), f"{field} must not be an absolute path")
    ctl.require(DRIVE_PREFIX_RE.match(value) is None, f"{field} must not contain a drive prefix")
    ctl.require("file://" not in value.lower(), f"{field} must not reference a local file URI")
    if not allow_slash:
        ctl.require("/" not in value, f"{field} must not contain '/'")


def _scan_secrets_in_text(text: str, location: str) -> None:
    for label, pattern in SECRET_PATTERNS:
        if pattern.search(text) is not None:
            raise ctl.GuardError(f"{location} contains forbidden secret pattern ({label})")


def _scan_secrets_recursive(value: Any, path: str) -> None:
    if isinstance(value, str):
        _scan_secrets_in_text(value, path)
    elif isinstance(value, list):
        for idx, item in enumerate(value):
            _scan_secrets_recursive(item, f"{path}[{idx}]")
    elif isinstance(value, dict):
        for k, v in value.items():
            if isinstance(k, str):
                _scan_secrets_in_text(k, f"{path}.{k}")
            _scan_secrets_recursive(v, f"{path}.{k}")


def _decode_strict_gap_json(raw: bytes, label: str) -> dict[str, Any]:
    ctl.require(0 < len(raw) <= MAX_GAP_SPEC_BYTES, f"{label}: gap spec must be between 1 and {MAX_GAP_SPEC_BYTES} bytes")
    ctl.require(not raw.startswith(b"\xef\xbb\xbf"), f"{label}: UTF-8 BOM is forbidden")
    ctl.require(b"\x00" not in raw, f"{label}: NUL byte is forbidden")
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise ctl.GuardError(f"{label}: invalid UTF-8 encoding") from exc

    _scan_secrets_in_text(text, label)

    def _reject_constant(token: str) -> Any:
        raise ctl.GuardError(f"{label}: non-standard JSON constant {token!r} forbidden")

    def _strict_pairs(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
        obj: dict[str, Any] = {}
        seen_folded: set[str] = set()
        for k, v in pairs:
            folded = k.casefold()
            if k in obj or folded in seen_folded:
                raise ctl.GuardError(f"{label}: duplicate or case-colliding JSON key {k!r}")
            seen_folded.add(folded)
            obj[k] = v
        return obj

    try:
        parsed = json.loads(text, object_pairs_hook=_strict_pairs, parse_constant=_reject_constant)
    except ctl.GuardError:
        raise
    except Exception as exc:
        raise ctl.GuardError(f"{label}: invalid JSON syntax: {exc}") from exc

    ctl.require(isinstance(parsed, dict), f"{label}: root must be a JSON object")
    _scan_secrets_recursive(parsed, label)
    return parsed


def _validate_numeric_bounds(minimum: Any, maximum: Any, *, integer_only: bool, ctx: str) -> None:
    def _check(val: Any, name: str) -> float:
        ctl.require(_is_strict_number(val), f"{ctx}: {name} must be a finite number")
        fval = float(val)
        ctl.require(not (math.isnan(fval) or math.isinf(fval)), f"{ctx}: {name} must be finite")
        if integer_only:
            ctl.require(
                math.trunc(fval) == fval and -MAX_SAFE_INTEGER <= fval <= MAX_SAFE_INTEGER,
                f"{ctx}: integer {name} must be a safe integer",
            )
        return fval

    min_f = _check(minimum, "minimum") if minimum is not None else None
    max_f = _check(maximum, "maximum") if maximum is not None else None
    if min_f is not None and max_f is not None:
        ctl.require(min_f <= max_f, f"{ctx}: minimum exceeds maximum")


def _validate_schema_property(prop: Any, depth: int, nodes: list[int], ctx: str) -> None:
    ctl.require(depth <= SCHEMA_MAX_DEPTH, f"{ctx}: schema exceeds max depth {SCHEMA_MAX_DEPTH}")
    nodes[0] += 1
    ctl.require(nodes[0] <= SCHEMA_MAX_NODES, f"{ctx}: schema exceeds max node budget {SCHEMA_MAX_NODES}")
    ctl.require(isinstance(prop, dict), f"{ctx}: schema property must be an object")
    ctl.require("enum" not in prop, f"{ctx}: 'enum' is forbidden in closed sdk.Schema")
    unknown = set(prop.keys()) - ALLOWED_PROPERTY_KEYS
    ctl.require(not unknown, f"{ctx}: unsupported schema property keys {sorted(unknown)}")

    ptype = prop.get("type")
    if ptype == "string":
        ctl.require(set(prop.keys()) == {"type", "maxLength"}, f"{ctx}: string property must declare exact keys type and maxLength")
        ml = prop.get("maxLength")
        ctl.require(_is_strict_int(ml) and 1 <= ml <= SCHEMA_MAX_STRING_LENGTH, f"{ctx}: invalid string maxLength")
    elif ptype == "boolean":
        ctl.require(set(prop.keys()) == {"type"}, f"{ctx}: boolean property must declare only type")
    elif ptype in ("integer", "number"):
        ctl.require(set(prop.keys()) <= {"type", "minimum", "maximum"}, f"{ctx}: {ptype} property has unsupported keys")
        _validate_numeric_bounds(prop.get("minimum"), prop.get("maximum"), integer_only=(ptype == "integer"), ctx=ctx)
    elif ptype == "array":
        ctl.require(set(prop.keys()) == {"type", "items", "maxItems"}, f"{ctx}: array property must declare type, items, and maxItems")
        mi = prop.get("maxItems")
        ctl.require(_is_strict_int(mi) and 1 <= mi <= SCHEMA_MAX_ARRAY_ITEMS, f"{ctx}: invalid array maxItems")
        _validate_schema_property(prop["items"], depth + 1, nodes, f"{ctx}.items")
    elif ptype == "object":
        ctl.require(set(prop.keys()) == ALLOWED_SCHEMA_KEYS, f"{ctx}: nested object schema must declare type, properties, required, additionalProperties")
        ctl.require(prop.get("additionalProperties") is False, f"{ctx}: nested object schema requires additionalProperties=false")
        _validate_object_members(prop["properties"], prop["required"], depth, nodes, ctx)
    else:
        raise ctl.GuardError(f"{ctx}: unsupported schema property type {ptype!r}")


def _validate_object_members(properties: Any, required: Any, depth: int, nodes: list[int], ctx: str) -> None:
    ctl.require(isinstance(properties, dict) and isinstance(required, list), f"{ctx}: object schema requires properties and required")
    ctl.require(len(properties) <= SCHEMA_MAX_FIELDS and len(required) <= len(properties), f"{ctx}: schema field count out of bounds")
    seen_folded: set[str] = set()
    for name, prop in properties.items():
        ctl.require(isinstance(name, str) and SCHEMA_FIELD_NAME_RE.fullmatch(name) is not None, f"{ctx}: invalid schema property name {name!r}")
        folded = name.lower()
        ctl.require(folded not in seen_folded, f"{ctx}: case-colliding schema property {name!r}")
        seen_folded.add(folded)
        _validate_schema_property(prop, depth + 1, nodes, f"{ctx}.{name}")
    seen_req: set[str] = set()
    for name in required:
        ctl.require(isinstance(name, str) and name in properties and name not in seen_req, f"{ctx}: invalid required field {name!r}")
        seen_req.add(name)


def validate_closed_schema(schema: Any, ctx: str) -> dict[str, Any]:
    ctl.require(isinstance(schema, dict), f"{ctx}: schema must be a JSON object")
    unknown = set(schema.keys()) - ALLOWED_SCHEMA_KEYS
    ctl.require(not unknown, f"{ctx}: unknown root schema keys {sorted(unknown)}")
    ctl.require(
        schema.get("type") == "object"
        and "properties" in schema
        and "required" in schema
        and schema.get("additionalProperties") is False,
        f"{ctx}: root schema must be closed object with properties, required, and additionalProperties=false",
    )
    nodes = [1]
    _validate_object_members(schema["properties"], schema["required"], 0, nodes, ctx)
    return schema


def _validate_topic_pattern(topic: Any, ctx: str) -> str:
    ctl._validate_connector_topic_pattern(topic, ctx)
    return str(topic)


def _validate_secret_keys(keys: Any, ctx: str) -> list[str]:
    ctl.require(isinstance(keys, list) and len(keys) <= 8, f"{ctx}: requiredSecretKeys must be a list of 0..8 items")
    seen: set[str] = set()
    out: list[str] = []
    for item in keys:
        ctl.require(
            isinstance(item, str) and ctl.CONNECTOR_SECRET_KEY_RE.fullmatch(item) is not None,
            f"{ctx}: invalid requiredSecretKeys entry {item!r}",
        )
        _check_no_path_traversal(item, f"{ctx}.requiredSecretKeys")
        _scan_secrets_in_text(item, f"{ctx}.requiredSecretKeys")
        ctl.require(item not in seen, f"{ctx}: duplicate requiredSecretKeys entry {item!r}")
        seen.add(item)
        out.append(item)
    return out


def _validate_buses_list(buses: Any, ctx: str) -> list[str]:
    ctl.require(isinstance(buses, list) and len(buses) >= 1, f"{ctx}: buses must be a non-empty list")
    out: list[str] = []
    seen: set[str] = set()
    for item in buses:
        ctl.require(isinstance(item, str) and item in ALLOWED_BUSES, f"{ctx}: unsupported bus {item!r}; allowed: {list(ALLOWED_BUSES)}")
        if item not in seen:
            seen.add(item)
            out.append(item)
    return out


def parse_buses_arg(raw: str | list[str] | tuple[str, ...] | None) -> list[str] | None:
    if raw is None:
        return None
    if isinstance(raw, str):
        parts = [p.strip().lower() for p in raw.split(",") if p.strip()]
    else:
        parts = [str(p).strip().lower() for p in raw if str(p).strip()]
    return _validate_buses_list(parts, "--buses")


def _schema_from_input_fields(input_fields: Any, ctx: str) -> dict[str, Any]:
    ctl.require(
        isinstance(input_fields, list) and 1 <= len(input_fields) <= SCHEMA_MAX_FIELDS,
        f"{ctx}: inputFields must contain 1..{SCHEMA_MAX_FIELDS} field names",
    )
    props: dict[str, Any] = {}
    req: list[str] = []
    seen_folded: set[str] = set()
    for field in input_fields:
        ctl.require(
            isinstance(field, str) and SCHEMA_FIELD_NAME_RE.fullmatch(field) is not None,
            f"{ctx}: invalid inputFields entry {field!r}",
        )
        folded = field.lower()
        ctl.require(folded not in seen_folded, f"{ctx}: duplicate or case-colliding inputFields entry {field!r}")
        seen_folded.add(folded)
        if folded == "limit":
            props[field] = {"type": "integer", "minimum": 1, "maximum": 100}
        elif folded == "expectedversion":
            props[field] = {"type": "integer", "minimum": 1}
        elif folded in ("message", "params", "body", "content", "payload"):
            props[field] = {"type": "string", "maxLength": 4096}
        else:
            props[field] = {"type": "string", "maxLength": 1024}
        req.append(field)
    return {
        "type": "object",
        "properties": props,
        "required": req,
        "additionalProperties": False,
    }


def _validate_actions_list(raw_actions: Any, ctx: str) -> list[dict[str, Any]]:
    ctl.require(isinstance(raw_actions, list) and 1 <= len(raw_actions) <= 32, f"{ctx}: actions must contain 1..32 entries")
    seen_aids: set[str] = set()
    validated_actions: list[dict[str, Any]] = []
    for idx, act in enumerate(raw_actions):
        actx = f"{ctx}[{idx}]"
        ctl.require(isinstance(act, dict), f"{actx}: action must be an object")
        unknown_act = set(act.keys()) - {"id", "label", "scope", "description", "inputFields", "input", "output"}
        ctl.require(not unknown_act, f"{actx}: unknown action keys {sorted(unknown_act)}")
        aid = _validate_text(act.get("id"), f"{actx}.id", 96)
        _check_no_path_traversal(aid, f"{actx}.id")
        ctl.require(ctl.ID_PATTERN.fullmatch(aid) is not None, f"{actx}: invalid action id {aid!r}")
        ctl.require(aid not in seen_aids, f"{actx}: duplicate action id {aid!r}")
        seen_aids.add(aid)
        alabel = _validate_text(act.get("label"), f"{actx}.label", 160)
        ascope = act.get("scope", "workspace")
        ctl.require(ascope in ctl.ALLOWED_DOMAIN_SCOPES, f"{actx}: invalid action scope {ascope!r}")
        if "description" in act:
            _validate_text(act["description"], f"{actx}.description", 512)
        if "input" in act:
            in_schema = validate_closed_schema(act["input"], f"{actx}.input")
        elif "inputFields" in act and act["inputFields"]:
            in_schema = _schema_from_input_fields(act["inputFields"], f"{actx}.inputFields")
        else:
            in_schema = _default_action_input_schema()
        out_schema = (
            validate_closed_schema(act["output"], f"{actx}.output")
            if "output" in act
            else _default_action_output_schema()
        )
        validated_actions.append(
            {
                "id": aid,
                "label": alabel,
                "scope": ascope,
                "input": in_schema,
                "output": out_schema,
            }
        )
    return validated_actions


def _validate_declarative_data_scope(
    ds: Any,
    perm_decl: dict[str, bool] | None,
    ctx: str,
) -> dict[str, Any]:
    ctl.require(isinstance(ds, dict), f"{ctx}: declarativeDataScope must be an object")
    unknown_ds = set(ds.keys()) - {"allowedApps", "allowedTables", "allowRead", "allowWriteCas", "allowMediaRead"}
    ctl.require(not unknown_ds, f"{ctx}: unknown declarativeDataScope keys {sorted(unknown_ds)}")
    out: dict[str, Any] = {}
    if "allowedApps" in ds:
        ctl.require(isinstance(ds["allowedApps"], list) and len(ds["allowedApps"]) <= 32, f"{ctx}: invalid declarativeDataScope.allowedApps")
        allowed_apps: list[str] = []
        for app_id in ds["allowedApps"]:
            ctl.require(isinstance(app_id, str) and SAFE_SCOPE_ID_RE.fullmatch(app_id) is not None, f"{ctx}: invalid app id {app_id!r}")
            _check_no_path_traversal(app_id, f"{ctx}.allowedApps")
            allowed_apps.append(app_id)
        out["allowedApps"] = allowed_apps
    if "allowedTables" in ds:
        ctl.require(isinstance(ds["allowedTables"], list) and len(ds["allowedTables"]) <= 64, f"{ctx}: invalid declarativeDataScope.allowedTables")
        allowed_tables: list[str] = []
        for table_id in ds["allowedTables"]:
            ctl.require(
                isinstance(table_id, str)
                and SAFE_TABLE_SCOPE_RE.fullmatch(table_id) is not None
                and ".." not in table_id
                and "\\" not in table_id
                and "/" not in table_id
                and "\x00" not in table_id,
                f"{ctx}: invalid table id {table_id!r}",
            )
            allowed_tables.append(table_id)
        out["allowedTables"] = allowed_tables
    for bkey, pkey in (("allowRead", "read"), ("allowWriteCas", "writeCas"), ("allowMediaRead", "mediaRead")):
        if bkey in ds:
            ctl.require(isinstance(ds[bkey], bool), f"{ctx}: declarativeDataScope.{bkey} must be boolean")
            out[bkey] = ds[bkey]
            if ds[bkey] is True:
                ctl.require(
                    perm_decl is not None and perm_decl.get(pkey) is True,
                    f"{ctx}: declarativeDataScope.{bkey}=true exceeds declared permissions.declarativeData.{pkey}",
                )
    return out


def validate_gap_spec(doc: dict[str, Any], label: str = "gap-spec.json") -> dict[str, Any]:
    """Strictly validate an aboard.plugin-gap-spec/1 object (canonical nested or flat shorthand) and return normalized data."""
    ctl.require(isinstance(doc, dict), f"{label}: root must be a JSON object")
    _scan_secrets_recursive(doc, label)

    unknown_top = set(doc.keys()) - ALLOWED_GAP_SPEC_KEYS
    ctl.require(not unknown_top, f"{label}: unknown top-level keys {sorted(unknown_top)}")
    ctl.require(
        doc.get("schemaVersion") == GAP_SPEC_SCHEMA_VERSION,
        f"{label}: schemaVersion must equal {GAP_SPEC_SCHEMA_VERSION!r}",
    )

    if "exportedAt" in doc:
        _validate_text(doc["exportedAt"], f"{label}.exportedAt", 64)

    if "sourceBlueprint" in doc:
        sb = doc["sourceBlueprint"]
        ctl.require(isinstance(sb, dict), f"{label}: sourceBlueprint must be an object")
        unknown_sb = set(sb.keys()) - {"suggestedName", "originMode", "inventoryDigest", "generatedAt", "goalSummary"}
        ctl.require(not unknown_sb, f"{label}: unknown sourceBlueprint keys {sorted(unknown_sb)}")
        if "suggestedName" in sb:
            _validate_text(sb["suggestedName"], f"{label}.sourceBlueprint.suggestedName", 160)
        for sbf, sblim in (("originMode", 64), ("inventoryDigest", 128), ("generatedAt", 64), ("goalSummary", 1024)):
            if sbf in sb and sb[sbf] != "":
                _validate_text(sb[sbf], f"{label}.sourceBlueprint.{sbf}", sblim)

    module_doc: dict[str, Any] = {}
    if "module" in doc:
        mod = doc["module"]
        ctl.require(isinstance(mod, dict), f"{label}: module must be an object")
        unknown_mod = set(mod.keys()) - {
            "moduleId",
            "name",
            "resourceKind",
            "capabilityId",
            "strategy",
            "groundingStatus",
            "deliveryTier",
            "sourceModule",
            "rationale",
            "gapNote",
        }
        ctl.require(not unknown_mod, f"{label}: unknown module keys {sorted(unknown_mod)}")
        if "moduleId" in mod:
            mid = _validate_text(mod["moduleId"], f"{label}.module.moduleId", 64)
            _check_no_path_traversal(mid, f"{label}.module.moduleId")
        for mf, mlim in (
            ("name", 160),
            ("resourceKind", 64),
            ("capabilityId", 64),
            ("strategy", 64),
            ("groundingStatus", 64),
            ("deliveryTier", 64),
            ("sourceModule", 128),
            ("rationale", 512),
            ("gapNote", 512),
        ):
            if mf in mod and mod[mf] != "":
                _validate_text(mod[mf], f"{label}.module.{mf}", mlim)
        module_doc = mod

    identity_doc: dict[str, Any] | None = None
    if "identity" in doc:
        ident = doc["identity"]
        ctl.require(isinstance(ident, dict), f"{label}: identity must be an object")
        unknown_id = set(ident.keys()) - {"suggestedId", "publisher", "version", "license", "displayName", "summary", "source"}
        ctl.require(not unknown_id, f"{label}: unknown identity keys {sorted(unknown_id)}")
        identity_doc = ident

    raw_publisher = identity_doc.get("publisher") if identity_doc is not None else doc.get("publisher")
    raw_suggested_id = identity_doc.get("suggestedId") if identity_doc is not None else doc.get("suggestedId")
    raw_version = (
        identity_doc.get("version", "0.1.0") if identity_doc is not None else doc.get("version", "0.1.0")
    )
    raw_license = (
        identity_doc.get("license", "Apache-2.0") if identity_doc is not None else doc.get("license", "Apache-2.0")
    )
    raw_title = (
        identity_doc.get("displayName") if identity_doc is not None else doc.get("title")
    )
    if identity_doc is not None:
        raw_summary = (
            identity_doc.get("summary")
            or module_doc.get("gapNote")
            or module_doc.get("rationale")
            or raw_title
        )
    else:
        raw_summary = doc.get("summary")

    publisher = _validate_text(raw_publisher, f"{label}.publisher", 48)
    _check_no_path_traversal(publisher, f"{label}.publisher")
    ctl.require(ctl.ID_PATTERN.fullmatch(publisher) is not None, f"{label}: invalid publisher id {publisher!r}")
    ctl.require(
        publisher.lower() != "aboard" and not publisher.lower().startswith("aboard."),
        f"{label}: official publisher namespace 'aboard' is forbidden for external plugins",
    )

    suggested_id = _validate_text(raw_suggested_id, f"{label}.suggestedId", 96)
    _check_no_path_traversal(suggested_id, f"{label}.suggestedId")
    ctl.require(ctl.ID_PATTERN.fullmatch(suggested_id) is not None, f"{label}: invalid suggestedId {suggested_id!r}")
    ctl.require(
        suggested_id.lower() != "aboard" and not suggested_id.lower().startswith("aboard."),
        f"{label}: official plugin namespace 'aboard.*' is forbidden for external plugins",
    )
    ctl.require(
        suggested_id.startswith(publisher + "."),
        f"{label}: suggestedId {suggested_id!r} must begin with publisher prefix {publisher + '.'!r}",
    )

    slug_suffix = suggested_id[len(publisher) + 1 :]
    slug_token = re.sub(r"[^a-z0-9_-]", "-", slug_suffix.replace(".", "-")).strip("-")[:32] or "plugin"
    if not slug_token[0].isalnum():
        slug_token = "p" + slug_token[:31]

    version = raw_version
    ctl.require(isinstance(version, str) and ctl.SEMVER_PATTERN.fullmatch(version) is not None, f"{label}: invalid version {version!r}")

    title = _validate_text(raw_title, f"{label}.title", 160)
    _check_no_path_traversal(title, f"{label}.title", allow_slash=True)
    summary = _validate_text(raw_summary, f"{label}.summary", 1024)

    license_id = raw_license
    ctl.require(
        isinstance(license_id, str) and license_id in ctl.ALLOWED_SPDX,
        f"{label}: license {license_id!r} must be one of {sorted(ctl.ALLOWED_SPDX)}",
    )

    default_source = f"github.com/{publisher}/aboard-plugin-{slug_token}"
    raw_source = (
        identity_doc.get("source", default_source) if identity_doc is not None else doc.get("source", default_source)
    )
    source = _validate_text(raw_source, f"{label}.source", 256)
    _check_no_path_traversal(source, f"{label}.source", allow_slash=True)

    max_frame_bytes = doc.get("maxFrameBytes", 2097152)
    ctl.require(
        _is_strict_int(max_frame_bytes) and 4096 <= max_frame_bytes <= (32 << 20),
        f"{label}: maxFrameBytes must be an integer in [4096, 33554432]",
    )

    # Permissions (supports both storage: ["kv","files"] and storageKv/storageFiles booleans)
    raw_perms = doc.get("permissions") or {}
    ctl.require(isinstance(raw_perms, dict), f"{label}: permissions must be an object")
    unknown_perms = set(raw_perms.keys()) - {"network", "storage", "storageKv", "storageFiles", "declarativeData"}
    ctl.require(not unknown_perms, f"{label}: unknown permissions keys {sorted(unknown_perms)}")

    perm_network = raw_perms.get("network", False)
    ctl.require(isinstance(perm_network, bool), f"{label}: permissions.network must be boolean")

    perm_storage: list[str] = []
    if "storage" in raw_perms:
        st = raw_perms["storage"]
        ctl.require(
            isinstance(st, list) and len(set(st)) == len(st) and all(x in ("kv", "files") for x in st),
            f"{label}: permissions.storage must contain unique values from ['kv', 'files']",
        )
        perm_storage.extend(st)
    if "storageKv" in raw_perms:
        ctl.require(isinstance(raw_perms["storageKv"], bool), f"{label}: permissions.storageKv must be boolean")
        if raw_perms["storageKv"] and "kv" not in perm_storage:
            perm_storage.append("kv")
    if "storageFiles" in raw_perms:
        ctl.require(isinstance(raw_perms["storageFiles"], bool), f"{label}: permissions.storageFiles must be boolean")
        if raw_perms["storageFiles"] and "files" not in perm_storage:
            perm_storage.append("files")

    perm_decl: dict[str, bool] | None = None
    if "declarativeData" in raw_perms and raw_perms["declarativeData"] is not None:
        dd = raw_perms["declarativeData"]
        ctl.require(
            isinstance(dd, dict) and set(dd.keys()) <= {"read", "writeCas", "mediaRead"},
            f"{label}: invalid permissions.declarativeData",
        )
        for k, v in dd.items():
            ctl.require(isinstance(v, bool), f"{label}: permissions.declarativeData.{k} must be boolean")
        ctl.require(
            any(dd.get(k) is True for k in ("read", "writeCas", "mediaRead")),
            f"{label}: permissions.declarativeData must enable at least one of read, writeCas, mediaRead",
        )
        perm_decl = {
            "read": bool(dd.get("read", False)),
            "writeCas": bool(dd.get("writeCas", False)),
            "mediaRead": bool(dd.get("mediaRead", False)),
        }

    # Suggested binding scope / declarativeDataScope
    binding_purpose: str | None = None
    decl_scope: dict[str, Any] | None = None
    if "suggestedBindingScope" in doc:
        sbs = doc["suggestedBindingScope"]
        ctl.require(isinstance(sbs, dict), f"{label}: suggestedBindingScope must be an object")
        unknown_sbs = set(sbs.keys()) - {"purpose", "declarativeDataScope"}
        ctl.require(not unknown_sbs, f"{label}: unknown suggestedBindingScope keys {sorted(unknown_sbs)}")
        if "purpose" in sbs and sbs["purpose"] != "":
            binding_purpose = _validate_text(sbs["purpose"], f"{label}.suggestedBindingScope.purpose", 128)
            _check_no_path_traversal(binding_purpose, f"{label}.suggestedBindingScope.purpose")
        if "declarativeDataScope" in sbs and sbs["declarativeDataScope"] is not None:
            decl_scope = _validate_declarative_data_scope(
                sbs["declarativeDataScope"], perm_decl, f"{label}.suggestedBindingScope"
            )
    if "declarativeDataScope" in doc and doc["declarativeDataScope"] is not None:
        decl_scope = _validate_declarative_data_scope(doc["declarativeDataScope"], perm_decl, label)

    # Buses: accept canonical nested PluginGapBuses dict OR flat list shorthand
    nested_tool: dict[str, Any] | None = None
    nested_daemon: dict[str, Any] | None = None
    nested_webhook: dict[str, Any] | None = None
    nested_ui: dict[str, Any] | None = None

    raw_buses = doc.get("buses")
    if isinstance(raw_buses, dict):
        unknown_bus_keys = set(raw_buses.keys()) - {"tool", "connectorDaemon", "connectorWebhook", "uiApp"}
        ctl.require(not unknown_bus_keys, f"{label}: unknown buses keys {sorted(unknown_bus_keys)}")
        spec_buses: list[str] = []

        if "tool" in raw_buses and raw_buses["tool"] is not None:
            tbus = raw_buses["tool"]
            ctl.require(isinstance(tbus, dict), f"{label}: buses.tool must be an object")
            unknown_tb = set(tbus.keys()) - {"enabled", "contract", "actions"}
            ctl.require(not unknown_tb, f"{label}: unknown buses.tool keys {sorted(unknown_tb)}")
            ctl.require(isinstance(tbus.get("enabled"), bool), f"{label}: buses.tool.enabled must be boolean")
            if "contract" in tbus:
                ctl.require(tbus["contract"] == "aboard.tool/2", f"{label}: buses.tool.contract must equal 'aboard.tool/2'")
            if tbus["enabled"]:
                spec_buses.append("tool")
                nested_tool = tbus

        if "connectorDaemon" in raw_buses and raw_buses["connectorDaemon"] is not None:
            dbus = raw_buses["connectorDaemon"]
            ctl.require(isinstance(dbus, dict), f"{label}: buses.connectorDaemon must be an object")
            unknown_db = set(dbus.keys()) - {
                "enabled",
                "contract",
                "declaredTopics",
                "requiredSecretKeys",
                "supportsActionDispatch",
                "heartbeatIntervalMs",
                "maxEventBytes",
                "maxEventsPerMinute",
            }
            ctl.require(not unknown_db, f"{label}: unknown buses.connectorDaemon keys {sorted(unknown_db)}")
            ctl.require(isinstance(dbus.get("enabled"), bool), f"{label}: buses.connectorDaemon.enabled must be boolean")
            if "contract" in dbus:
                ctl.require(
                    dbus["contract"] == ctl.CONNECTOR_DAEMON_CONTRACT,
                    f"{label}: buses.connectorDaemon.contract must equal {ctl.CONNECTOR_DAEMON_CONTRACT!r}",
                )
            if dbus["enabled"]:
                spec_buses.append("daemon")
                nested_daemon = dbus

        if "connectorWebhook" in raw_buses and raw_buses["connectorWebhook"] is not None:
            wbus = raw_buses["connectorWebhook"]
            ctl.require(isinstance(wbus, dict), f"{label}: buses.connectorWebhook must be an object")
            unknown_wb = set(wbus.keys()) - {
                "enabled",
                "contract",
                "declaredTopics",
                "allowedHeaders",
                "signatureHeader",
                "eventTopic",
                "channel",
            }
            ctl.require(not unknown_wb, f"{label}: unknown buses.connectorWebhook keys {sorted(unknown_wb)}")
            ctl.require(isinstance(wbus.get("enabled"), bool), f"{label}: buses.connectorWebhook.enabled must be boolean")
            if "contract" in wbus:
                ctl.require(
                    wbus["contract"] == ctl.CONNECTOR_WEBHOOK_CONTRACT,
                    f"{label}: buses.connectorWebhook.contract must equal {ctl.CONNECTOR_WEBHOOK_CONTRACT!r}",
                )
            if wbus["enabled"]:
                spec_buses.append("webhook")
                nested_webhook = wbus

        if "uiApp" in raw_buses and raw_buses["uiApp"] is not None:
            ubus = raw_buses["uiApp"]
            ctl.require(isinstance(ubus, dict), f"{label}: buses.uiApp must be an object")
            unknown_ub = set(ubus.keys()) - {
                "enabled",
                "title",
                "entryPath",
                "eventTopics",
                "allowedActions",
                "allowForms",
                "maxBytes",
                "navGroup",
                "icon",
            }
            ctl.require(not unknown_ub, f"{label}: unknown buses.uiApp keys {sorted(unknown_ub)}")
            ctl.require(isinstance(ubus.get("enabled"), bool), f"{label}: buses.uiApp.enabled must be boolean")
            if "entryPath" in ubus:
                ctl.require(ubus["entryPath"] == "ui/index.html", f"{label}: buses.uiApp.entryPath must equal 'ui/index.html'")
            if ubus["enabled"]:
                spec_buses.append("ui")
                nested_ui = ubus

        ctl.require(len(spec_buses) >= 1, f"{label}: buses must enable at least one bus")
    elif raw_buses is not None:
        spec_buses = _validate_buses_list(raw_buses, f"{label}.buses")
    else:
        spec_buses = ["tool"]

    # Tags
    if "tags" in doc:
        raw_tags = doc["tags"]
        ctl.require(
            isinstance(raw_tags, list) and 1 <= len(raw_tags) <= 16 and len(set(raw_tags)) == len(raw_tags),
            f"{label}: tags must contain 1..16 unique items",
        )
        tags: list[str] = []
        for tag in raw_tags:
            ctl.require(isinstance(tag, str) and ctl.TAG_PATTERN.fullmatch(tag) is not None, f"{label}: invalid tag {tag!r}")
            tags.append(tag)
    else:
        base_tag = re.sub(r"[^a-z0-9-]", "-", slug_token.lower()).strip("-")[:62] or "plugin"
        if not base_tag[0].isalnum():
            base_tag = "p" + base_tag[:61]
        tags = [base_tag, "external"]

    # Daemon topics & secret keys
    daemon_raw = nested_daemon if nested_daemon is not None else (doc.get("daemon") or doc.get("connectorDaemon") or {})
    ctl.require(isinstance(daemon_raw, dict), f"{label}: daemon/connectorDaemon must be an object")
    if nested_daemon is None:
        unknown_daemon = set(daemon_raw.keys()) - {
            "heartbeatIntervalMs",
            "maxEventBytes",
            "maxEventsPerMinute",
            "declaredTopics",
            "requiredSecretKeys",
            "supportsActionDispatch",
        }
        ctl.require(not unknown_daemon, f"{label}: unknown daemon keys {sorted(unknown_daemon)}")

    declared_topics: list[str] = []
    for source_topics in (doc.get("declaredTopics"), daemon_raw.get("declaredTopics")):
        if source_topics is not None:
            ctl.require(isinstance(source_topics, list) and 1 <= len(source_topics) <= 16, f"{label}: declaredTopics must contain 1..16 items")
            for topic in source_topics:
                t = _validate_topic_pattern(topic, label)
                if t not in declared_topics:
                    declared_topics.append(t)
    ctl.require(len(declared_topics) <= 16, f"{label}: merged declaredTopics exceeds 16 entries")
    if nested_daemon is not None:
        ctl.require(len(declared_topics) >= 1, f"{label}: buses.connectorDaemon.declaredTopics must contain at least 1 topic")

    required_secret_keys: list[str] = []
    for source_keys in (doc.get("requiredSecretKeys"), daemon_raw.get("requiredSecretKeys")):
        if source_keys is not None:
            validated_keys = _validate_secret_keys(source_keys, label)
            for sk in validated_keys:
                if sk not in required_secret_keys:
                    required_secret_keys.append(sk)
    ctl.require(len(required_secret_keys) <= 8, f"{label}: merged requiredSecretKeys exceeds 8 entries")

    hb_ms = daemon_raw.get("heartbeatIntervalMs", 15000)
    ctl.require(_is_strict_int(hb_ms) and 5000 <= hb_ms <= 60000, f"{label}: heartbeatIntervalMs must be in [5000, 60000]")
    max_ev_bytes = daemon_raw.get("maxEventBytes", 16384)
    ctl.require(_is_strict_int(max_ev_bytes) and 4096 <= max_ev_bytes <= 32768, f"{label}: maxEventBytes must be in [4096, 32768]")
    max_ev_pm = daemon_raw.get("maxEventsPerMinute", 60)
    ctl.require(_is_strict_int(max_ev_pm) and 1 <= max_ev_pm <= 300, f"{label}: maxEventsPerMinute must be in [1, 300]")
    supports_dispatch = daemon_raw.get("supportsActionDispatch", True)
    ctl.require(isinstance(supports_dispatch, bool), f"{label}: supportsActionDispatch must be boolean")

    # Webhook config
    webhook_raw = nested_webhook if nested_webhook is not None else (doc.get("webhook") or {})
    ctl.require(isinstance(webhook_raw, dict), f"{label}: webhook must be an object")
    if nested_webhook is None:
        unknown_wh = set(webhook_raw.keys()) - {"signatureHeader", "eventTopic", "channel"}
        ctl.require(not unknown_wh, f"{label}: unknown webhook keys {sorted(unknown_wh)}")

    wh_allowed_headers: list[str] = []
    if "allowedHeaders" in webhook_raw and webhook_raw["allowedHeaders"] is not None:
        raw_hdrs = webhook_raw["allowedHeaders"]
        ctl.require(isinstance(raw_hdrs, list) and len(raw_hdrs) <= 24, f"{label}: webhook.allowedHeaders must contain <= 24 headers")
        for hdr in raw_hdrs:
            ctl.require(isinstance(hdr, str) and SAFE_HEADER_RE.fullmatch(hdr) is not None, f"{label}: invalid webhook header {hdr!r}")
            wh_allowed_headers.append(hdr)

    default_wh_header = wh_allowed_headers[0] if wh_allowed_headers else "X-Webhook-Signature"
    wh_header = webhook_raw.get("signatureHeader", default_wh_header)
    ctl.require(isinstance(wh_header, str) and SAFE_HEADER_RE.fullmatch(wh_header) is not None, f"{label}: invalid webhook.signatureHeader")
    wh_channel = webhook_raw.get("channel", slug_token)
    ctl.require(isinstance(wh_channel, str) and SAFE_CHANNEL_RE.fullmatch(wh_channel) is not None, f"{label}: invalid webhook.channel")

    wh_declared_topics: list[str] = []
    if "declaredTopics" in webhook_raw and webhook_raw["declaredTopics"] is not None:
        raw_wt = webhook_raw["declaredTopics"]
        ctl.require(isinstance(raw_wt, list) and 1 <= len(raw_wt) <= 16, f"{label}: connectorWebhook.declaredTopics must contain 1..16 items")
        for topic in raw_wt:
            t = _validate_topic_pattern(topic, f"{label}.connectorWebhook.declaredTopics")
            if t not in wh_declared_topics:
                wh_declared_topics.append(t)

    wh_topic: str | None = None
    if "eventTopic" in webhook_raw:
        wh_topic = _validate_topic_pattern(webhook_raw["eventTopic"], f"{label}.webhook.eventTopic")
        ctl.require("*" not in wh_topic, f"{label}: webhook.eventTopic must be a concrete topic without '*'")
    elif wh_declared_topics:
        wh_topic = _concrete_topic_from_patterns(wh_declared_topics, slug_token)
    if nested_webhook is not None:
        ctl.require(
            len(wh_declared_topics) >= 1 or wh_topic is not None,
            f"{label}: buses.connectorWebhook.declaredTopics must contain at least 1 topic",
        )

    # UI config
    ui_raw = nested_ui if nested_ui is not None else (doc.get("ui") or doc.get("uiApp") or {})
    ctl.require(isinstance(ui_raw, dict), f"{label}: ui/uiApp must be an object")
    if nested_ui is None:
        unknown_ui = set(ui_raw.keys()) - {"title", "allowedActions", "allowForms", "maxBytes", "navGroup", "icon", "eventTopics"}
        ctl.require(not unknown_ui, f"{label}: unknown ui keys {sorted(unknown_ui)}")
    ui_title = _validate_text(ui_raw.get("title", title), f"{label}.ui.title", 160)
    ui_max_bytes = ui_raw.get("maxBytes", 65536)
    ctl.require(_is_strict_int(ui_max_bytes) and 1 <= ui_max_bytes <= ctl.UI_APP_MAX_BYTES, f"{label}: invalid ui.maxBytes")
    ui_allow_forms = ui_raw.get("allowForms", True)
    ctl.require(isinstance(ui_allow_forms, bool), f"{label}: ui.allowForms must be boolean")
    ui_nav_group = _validate_text(ui_raw.get("navGroup", "应用扩展"), f"{label}.ui.navGroup", 64)
    ui_icon = _validate_text(ui_raw.get("icon", "layers"), f"{label}.ui.icon", 32)
    ui_event_topics: list[str] = []
    if "eventTopics" in ui_raw and ui_raw["eventTopics"] is not None:
        raw_uet = ui_raw["eventTopics"]
        ctl.require(isinstance(raw_uet, list) and len(raw_uet) <= 16, f"{label}: uiApp.eventTopics must contain <= 16 topics")
        for topic in raw_uet:
            t = _validate_topic_pattern(topic, f"{label}.uiApp.eventTopics")
            if t not in ui_event_topics:
                ui_event_topics.append(t)
    ui_allowed_actions: list[str] | None = None
    if "allowedActions" in ui_raw:
        raw_aa = ui_raw["allowedActions"]
        ctl.require(isinstance(raw_aa, list) and len(raw_aa) <= 32 and len(set(raw_aa)) == len(raw_aa), f"{label}: invalid ui.allowedActions")
        for aid in raw_aa:
            ctl.require(isinstance(aid, str) and ctl.ID_PATTERN.fullmatch(aid) is not None, f"{label}: invalid ui allowedAction {aid!r}")
        ui_allowed_actions = list(raw_aa)

    # Actions (from nested buses.tool.actions or flat top-level actions)
    validated_actions: list[dict[str, Any]] = []
    if nested_tool is not None and "actions" in nested_tool:
        validated_actions = _validate_actions_list(nested_tool["actions"], f"{label}.buses.tool.actions")
    elif "actions" in doc:
        validated_actions = _validate_actions_list(doc["actions"], f"{label}.actions")

    if "category" in doc:
        category = str(doc["category"])
        ctl.require(category in ctl.ALLOWED_CATEGORIES, f"{label}: invalid category {category!r}")
    else:
        category = ""

    if "gapSummary" in doc:
        _validate_text(doc["gapSummary"], f"{label}.gapSummary", 2048)
    if "missingCapabilities" in doc:
        mc = doc["missingCapabilities"]
        ctl.require(isinstance(mc, list) and len(mc) <= 32, f"{label}: missingCapabilities must be a list of <= 32 items")
        for idx, item in enumerate(mc):
            _validate_text(item, f"{label}.missingCapabilities[{idx}]", 256)
    if "acceptanceChecklist" in doc:
        ac = doc["acceptanceChecklist"]
        ctl.require(isinstance(ac, list) and len(ac) <= 32, f"{label}: acceptanceChecklist must be a list of <= 32 items")
        for idx, item in enumerate(ac):
            _validate_text(item, f"{label}.acceptanceChecklist[{idx}]", 512)

    return {
        "schemaVersion": GAP_SPEC_SCHEMA_VERSION,
        "suggestedId": suggested_id,
        "publisher": publisher,
        "slugToken": slug_token,
        "version": version,
        "title": title,
        "summary": summary,
        "license": license_id,
        "source": source,
        "category": category,
        "tags": tags,
        "buses": spec_buses,
        "maxFrameBytes": max_frame_bytes,
        "permissions": {
            "network": perm_network,
            "storage": perm_storage,
            "declarativeData": perm_decl,
        },
        "bindingPurpose": binding_purpose,
        "declarativeDataScope": decl_scope,
        "actions": validated_actions,
        "daemon": {
            "heartbeatIntervalMs": hb_ms,
            "maxEventBytes": max_ev_bytes,
            "maxEventsPerMinute": max_ev_pm,
            "declaredTopics": declared_topics,
            "requiredSecretKeys": required_secret_keys,
            "supportsActionDispatch": supports_dispatch,
        },
        "webhook": {
            "signatureHeader": wh_header,
            "eventTopic": wh_topic,
            "channel": wh_channel,
        },
        "ui": {
            "title": ui_title,
            "allowedActions": ui_allowed_actions,
            "allowForms": ui_allow_forms,
            "maxBytes": ui_max_bytes,
            "navGroup": ui_nav_group,
            "icon": ui_icon,
            "eventTopics": ui_event_topics,
        },
    }


def validate_gap_spec_file(gap_spec_path: Path) -> dict[str, Any]:
    path = Path(gap_spec_path)
    ctl.require(path.exists(), f"missing gap spec file: {path}")
    info = path.lstat()
    is_reparse = bool(getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))
    ctl.require(stat.S_ISREG(info.st_mode) and not is_reparse, f"gap spec must be a regular file: {path}")
    raw = path.read_bytes()
    doc = _decode_strict_gap_json(raw, path.name)
    return validate_gap_spec(doc, label=path.name)


def _default_action_input_schema() -> dict[str, Any]:
    return {
        "type": "object",
        "properties": {
            "input": {"type": "string", "maxLength": 1024},
        },
        "required": ["input"],
        "additionalProperties": False,
    }


def _default_action_output_schema() -> dict[str, Any]:
    return {
        "type": "object",
        "properties": {
            "status": {"type": "string", "maxLength": 64},
            "summary": {"type": "string", "maxLength": 512},
        },
        "required": ["status", "summary"],
        "additionalProperties": False,
    }


def _synthesize_default_actions(spec: dict[str, Any]) -> list[dict[str, Any]]:
    prefix = spec["slugToken"]
    decl = spec["permissions"]["declarativeData"]
    actions: list[dict[str, Any]] = []
    if decl and decl.get("read"):
        actions.append(
            {
                "id": f"{prefix}.list-records",
                "label": "查询关联数据记录",
                "scope": "workspace",
                "input": {
                    "type": "object",
                    "properties": {
                        "appId": {"type": "string", "maxLength": 64},
                        "table": {"type": "string", "maxLength": 64},
                        "query": {"type": "string", "maxLength": 256},
                        "limit": {"type": "integer", "minimum": 1, "maximum": 100},
                    },
                    "required": ["appId", "table"],
                    "additionalProperties": False,
                },
                "output": {
                    "type": "object",
                    "properties": {
                        "revision": {"type": "string", "maxLength": 128},
                        "total": {"type": "integer", "minimum": 0},
                        "status": {"type": "string", "maxLength": 64},
                    },
                    "required": ["revision", "total", "status"],
                    "additionalProperties": False,
                },
            }
        )
    if decl and decl.get("writeCas"):
        actions.append(
            {
                "id": f"{prefix}.update-record",
                "label": "按乐观锁版本更新记录",
                "scope": "workspace",
                "input": {
                    "type": "object",
                    "properties": {
                        "appId": {"type": "string", "maxLength": 64},
                        "table": {"type": "string", "maxLength": 64},
                        "key": {"type": "string", "maxLength": 128},
                        "expectedVersion": {"type": "integer", "minimum": 1},
                        "status": {"type": "string", "maxLength": 64},
                    },
                    "required": ["appId", "table", "key", "expectedVersion", "status"],
                    "additionalProperties": False,
                },
                "output": {
                    "type": "object",
                    "properties": {
                        "key": {"type": "string", "maxLength": 128},
                        "version": {"type": "integer", "minimum": 1},
                        "revision": {"type": "string", "maxLength": 128},
                        "status": {"type": "string", "maxLength": 64},
                    },
                    "required": ["key", "version", "revision", "status"],
                    "additionalProperties": False,
                },
            }
        )
    if decl and decl.get("mediaRead"):
        actions.append(
            {
                "id": f"{prefix}.inspect-media",
                "label": "读取关联记录附件摘要",
                "scope": "workspace",
                "input": {
                    "type": "object",
                    "properties": {
                        "appId": {"type": "string", "maxLength": 64},
                        "table": {"type": "string", "maxLength": 64},
                        "recordKey": {"type": "string", "maxLength": 128},
                        "fieldId": {"type": "string", "maxLength": 64},
                        "mediaId": {"type": "string", "maxLength": 128},
                    },
                    "required": ["appId", "table", "recordKey", "fieldId", "mediaId"],
                    "additionalProperties": False,
                },
                "output": {
                    "type": "object",
                    "properties": {
                        "mediaId": {"type": "string", "maxLength": 128},
                        "filename": {"type": "string", "maxLength": 256},
                        "bytesRead": {"type": "integer", "minimum": 0},
                    },
                    "required": ["mediaId", "filename", "bytesRead"],
                    "additionalProperties": False,
                },
            }
        )
    if not actions:
        actions.append(
            {
                "id": f"{prefix}.status",
                "label": "检查插件就绪状态",
                "scope": "workspace",
                "input": _default_action_input_schema(),
                "output": _default_action_output_schema(),
            }
        )
    return actions


def _sample_value_for_property(name: str, prop: dict[str, Any]) -> Any:
    ptype = prop["type"]
    if ptype == "string":
        ml = int(prop["maxLength"])
        low = name.lower()
        if "appid" in low:
            base = "demo-app"
        elif "table" in low:
            base = "items"
        elif "recordkey" in low or low == "key":
            base = "rec-001"
        elif "fieldid" in low:
            base = "attachment"
        elif "mediaid" in low:
            base = "media-001"
        elif "revision" in low:
            base = "rev-1"
        elif "status" in low:
            base = "ok"
        elif "filename" in low:
            base = "sample.txt"
        elif "mime" in low:
            base = "text/plain"
        elif "query" in low:
            base = "scheduled"
        else:
            base = f"sample-{name}"
        return base[:ml] or "x"
    if ptype == "boolean":
        return True
    if ptype == "integer":
        lo = prop.get("minimum")
        hi = prop.get("maximum")
        val = 1
        if lo is not None and val < int(lo):
            val = int(lo)
        if hi is not None and val > int(hi):
            val = int(hi)
        return val
    if ptype == "number":
        lo = prop.get("minimum")
        hi = prop.get("maximum")
        val = 1.0
        if lo is not None and val < float(lo):
            val = float(lo)
        if hi is not None and val > float(hi):
            val = float(hi)
        return val
    if ptype == "array":
        return [_sample_value_for_property(name, prop["items"])]
    if ptype == "object":
        return _sample_object_for_schema(prop)
    raise ctl.GuardError(f"unsupported schema property type: {ptype!r}")


def _sample_object_for_schema(schema: dict[str, Any]) -> dict[str, Any]:
    out: dict[str, Any] = {}
    props = schema["properties"]
    required = set(schema["required"])
    for key in sorted(props.keys()):
        if key in required or len(required) == 0:
            out[key] = _sample_value_for_property(key, props[key])
    return out


def _compute_dirhash1(entries: dict[str, bytes]) -> str:
    total = hashlib.sha256()
    for path, content in sorted(entries.items()):
        total.update(f"{hashlib.sha256(content).hexdigest()}  {path}\n".encode("utf-8"))
    return "h1:" + base64.b64encode(total.digest()).decode("ascii")


def compute_sdk_go_sum_lines(sdk_lock: dict[str, Any]) -> list[str]:
    module = sdk_lock["module"]
    version = sdk_lock["version"]
    with ZipFile(io.BytesIO(sdk_lock["bytes"])) as archive:
        entries = {name: archive.read(name) for name in archive.namelist()}
    mod_bytes = entries[f"{module}@{version}/go.mod"]
    return [
        f"{module} {version} {_compute_dirhash1(entries)}",
        f"{module} {version}/go.mod {_compute_dirhash1({'go.mod': mod_bytes})}",
    ]


def _concrete_topic_from_patterns(patterns: list[str], slug_token: str) -> str:
    for pat in patterns:
        if "*" not in pat:
            return pat
    if patterns:
        first = patterns[0]
        if first.endswith("*"):
            return first[:-1] + slug_token
    return f"connector.message.{slug_token}"


def _go_string_literal(value: str) -> str:
    return json.dumps(value, ensure_ascii=False)


def _render_go_mod(module_path: str, sdks: dict[str, dict[str, Any]], sdk_keys: list[str]) -> str:
    reqs = sorted((sdks[k]["module"], sdks[k]["version"]) for k in sdk_keys)
    if len(reqs) == 1:
        mod, ver = reqs[0]
        req_block = f"require {mod} {ver}\n"
    else:
        lines = "\n".join(f"\t{mod} {ver}" for mod, ver in reqs)
        req_block = f"require (\n{lines}\n)\n"
    return f"module {module_path}\n\ngo 1.27.2\n\n{req_block}"


def _render_go_sum(sdks: dict[str, dict[str, Any]], sdk_keys: list[str]) -> str:
    lines: list[str] = []
    for key in sdk_keys:
        lines.extend(compute_sdk_go_sum_lines(sdks[key]))
    lines.sort()
    return "\n".join(lines) + "\n"


def _render_main_go(
    spec: dict[str, Any],
    manifest: dict[str, Any],
    buses: list[str],
    concrete_topic: str,
) -> str:
    has_tool = "tool" in buses
    has_daemon = "daemon" in buses
    has_webhook = "webhook" in buses
    has_connector = has_daemon or has_webhook
    decl = spec["permissions"]["declarativeData"]
    has_decl = decl is not None
    actions = manifest.get("actions", [])
    decl_read = bool(decl and decl.get("read"))
    decl_write = bool(decl and decl.get("writeCas"))
    decl_media = bool(decl and decl.get("mediaRead"))
    max_frame = int(manifest.get("maxFrameBytes", 2097152))

    # Pre-compute action output templates as embedded JSON so any custom closed
    # output schema always produces schema-valid responses while merging live
    # HostCall values when declarative data fields are present.
    action_templates: dict[str, dict[str, Any]] = {}
    action_output_schemas: dict[str, dict[str, Any]] = {}
    for act in actions:
        action_templates[act["id"]] = _sample_object_for_schema(act["output"])
        action_output_schemas[act["id"]] = act["output"]

    imports: list[str] = ["context", "encoding/json", "fmt", "os"]
    if has_webhook:
        imports.extend(["crypto/hmac", "crypto/sha256", "encoding/hex"])
    if has_tool and has_connector:
        imports.append("io")
    if has_tool or has_webhook:
        imports.append("strings")
    if has_daemon:
        imports.extend(["sync", "sync/atomic"])
    if has_daemon or has_webhook:
        imports.append("time")

    stdlib_imports = sorted(set(imports))
    ext_imports: list[str] = []
    if has_connector:
        ext_imports.append("github.com/abworks-dev/aboard-host/pluginsdk/connector")
    if has_tool:
        ext_imports.append('sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"')

    import_lines = "\n".join(f'\t"{imp}"' for imp in stdlib_imports)
    if ext_imports:
        ext_lines = "\n".join(
            f"\t{imp}" if " " in imp else f'\t"{imp}"' for imp in ext_imports
        )
        import_block = f"import (\n{import_lines}\n\n{ext_lines}\n)"
    else:
        import_block = f"import (\n{import_lines}\n)"

    parts: list[str] = [
        "package main\n",
        import_block + "\n",
        f"const (\n"
        f"\tpluginID            = {_go_string_literal(spec['suggestedId'])}\n"
        f"\tpluginVersion       = {_go_string_literal(spec['version'])}\n"
        f"\tdefaultMaxFrameSize = {max_frame}\n"
        f")\n",
    ]

    if has_connector:
        parts.append(
            "func main() {\n"
            "\tif len(os.Args) > 1 {\n"
            '\t\tfmt.Fprintln(os.Stderr, "unexpected CLI arguments")\n'
            "\t\tos.Exit(2)\n"
            "\t}\n"
            "\tif err := connector.ServeDispatch(context.Background(), os.Stdin, os.Stdout, buildDispatchConfig()); err != nil {\n"
            '\t\tfmt.Fprintln(os.Stderr, "plugin worker failed")\n'
            "\t\tos.Exit(1)\n"
            "\t}\n"
            "}\n\n"
            "func buildDispatchConfig() connector.DispatchConfig {\n"
            "\tcfg := connector.DispatchConfig{}\n"
            + (
                "\tcfg.Tools = func(ctx context.Context, r io.Reader, w io.Writer) error {\n"
                "\t\treturn sdk.ServeWithOptions(ctx, r, w, buildHandlers(), sdk.ServeOptions{MaxFrameBytes: defaultMaxFrameSize})\n"
                "\t}\n"
                if has_tool
                else ""
            )
            + ("\tcfg.Daemon = newPluginDaemon()\n" if has_daemon else "")
            + ("\tcfg.Webhook = handleWebhook\n" if has_webhook else "")
            + "\treturn cfg\n"
            "}\n"
        )
    else:
        parts.append(
            "func main() {\n"
            "\tif len(os.Args) > 1 {\n"
            '\t\tfmt.Fprintln(os.Stderr, "unexpected CLI arguments")\n'
            "\t\tos.Exit(2)\n"
            "\t}\n"
            "\tif err := sdk.ServeWithOptions(context.Background(), os.Stdin, os.Stdout, buildHandlers(), sdk.ServeOptions{\n"
            "\t\tMaxFrameBytes: defaultMaxFrameSize,\n"
            "\t}); err != nil {\n"
            '\t\tfmt.Fprintln(os.Stderr, "plugin worker failed")\n'
            "\t\tos.Exit(1)\n"
            "\t}\n"
            "}\n"
        )

    if has_tool:
        templates_json = json.dumps(action_templates, ensure_ascii=False, sort_keys=True)
        schemas_json = json.dumps(action_output_schemas, ensure_ascii=False, sort_keys=True)
        action_cases = "\n".join(
            f'\t\t{_go_string_literal(act["id"])}: makeActionHandler({_go_string_literal(act["id"])}),'
            for act in actions
        )
        parts.append(
            f"const (\n"
            f"\tactionOutputTemplatesJSON = {_go_string_literal(templates_json)}\n"
            f"\tactionOutputSchemasJSON   = {_go_string_literal(schemas_json)}\n"
            f")\n\n"
            "func buildHandlers() map[string]sdk.Handler {\n"
            "\treturn map[string]sdk.Handler{\n"
            f"{action_cases}\n"
            "\t}\n"
            "}\n"
        )

        # Declarative data helpers using sdk.StorageFromContext(ctx)
        if has_decl:
            parts.append(
                "\nfunc queryDeclarativeRecords(ctx context.Context, params sdk.RecordsQueryParams) (sdk.RecordsQueryResult, error) {\n"
                "\tstorage := sdk.StorageFromContext(ctx)\n"
                "\tif storage == nil {\n"
                '\t\treturn sdk.RecordsQueryResult{}, sdk.NewToolError(sdk.CodeStorageUnavailable, "host storage unavailable")\n'
                "\t}\n"
                "\treturn storage.QueryRecords(ctx, params)\n"
                "}\n\n"
                "func getDeclarativeRecord(ctx context.Context, params sdk.RecordsGetParams) (sdk.RecordsGetResult, error) {\n"
                "\tstorage := sdk.StorageFromContext(ctx)\n"
                "\tif storage == nil {\n"
                '\t\treturn sdk.RecordsGetResult{}, sdk.NewToolError(sdk.CodeStorageUnavailable, "host storage unavailable")\n'
                "\t}\n"
                "\treturn storage.GetRecord(ctx, params)\n"
                "}\n\n"
                "func mutateDeclarativeRecordCAS(ctx context.Context, params sdk.RecordsMutateCASParams) (sdk.RecordsMutateCASResult, error) {\n"
                "\tstorage := sdk.StorageFromContext(ctx)\n"
                "\tif storage == nil {\n"
                '\t\treturn sdk.RecordsMutateCASResult{}, sdk.NewToolError(sdk.CodeStorageUnavailable, "host storage unavailable")\n'
                "\t}\n"
                "\treturn storage.MutateRecordCAS(ctx, params)\n"
                "}\n\n"
                "func readDeclarativeMedia(ctx context.Context, params sdk.MediaReadParams) (sdk.MediaReadResult, error) {\n"
                "\tstorage := sdk.StorageFromContext(ctx)\n"
                "\tif storage == nil {\n"
                '\t\treturn sdk.MediaReadResult{}, sdk.NewToolError(sdk.CodeStorageUnavailable, "host storage unavailable")\n'
                "\t}\n"
                "\treturn storage.ReadMedia(ctx, params)\n"
                "}\n"
            )

        parts.append(
            "\nfunc stringField(m map[string]any, key string) string {\n"
            "\tv, ok := m[key]\n"
            "\tif !ok || v == nil {\n"
            '\t\treturn ""\n'
            "\t}\n"
            "\ts, ok := v.(string)\n"
            "\tif !ok {\n"
            '\t\treturn ""\n'
            "\t}\n"
            "\treturn strings.TrimSpace(s)\n"
            "}\n\n"
            "func int64Field(m map[string]any, key string) (int64, bool) {\n"
            "\tv, ok := m[key]\n"
            "\tif !ok || v == nil {\n"
            "\t\treturn 0, false\n"
            "\t}\n"
            "\tswitch n := v.(type) {\n"
            "\tcase float64:\n"
            "\t\treturn int64(n), true\n"
            "\tcase int64:\n"
            "\t\treturn n, true\n"
            "\tcase int:\n"
            "\t\treturn int64(n), true\n"
            "\tdefault:\n"
            "\t\treturn 0, false\n"
            "\t}\n"
            "}\n\n"
            "func applyTypedOverrides(actionID string, base map[string]any, overrides map[string]any) map[string]any {\n"
            "\tvar schemas map[string]struct {\n"
            "\t\tProperties map[string]struct {\n"
            '\t\t\tType      string `json:"type"`\n'
            '\t\t\tMaxLength int    `json:"maxLength"`\n'
            '\t\t} `json:"properties"`\n'
            "\t}\n"
            "\tif err := json.Unmarshal([]byte(actionOutputSchemasJSON), &schemas); err != nil {\n"
            "\t\treturn base\n"
            "\t}\n"
            "\tsc := schemas[actionID]\n"
            "\tfor k, v := range overrides {\n"
            "\t\tprop, ok := sc.Properties[k]\n"
            "\t\tif !ok {\n"
            "\t\t\tcontinue\n"
            "\t\t}\n"
            "\t\tswitch prop.Type {\n"
            '\t\tcase "string":\n'
            "\t\t\tif s, ok := v.(string); ok {\n"
            "\t\t\t\tif prop.MaxLength > 0 && len(s) > prop.MaxLength {\n"
            "\t\t\t\t\ts = s[:prop.MaxLength]\n"
            "\t\t\t\t}\n"
            "\t\t\t\tbase[k] = s\n"
            "\t\t\t}\n"
            '\t\tcase "integer":\n'
            "\t\t\tswitch n := v.(type) {\n"
            "\t\t\tcase int:\n"
            "\t\t\t\tbase[k] = n\n"
            "\t\t\tcase int64:\n"
            "\t\t\t\tbase[k] = n\n"
            "\t\t\t}\n"
            '\t\tcase "boolean":\n'
            "\t\t\tif b, ok := v.(bool); ok {\n"
            "\t\t\t\tbase[k] = b\n"
            "\t\t\t}\n"
            "\t\t}\n"
            "\t}\n"
            "\treturn base\n"
            "}\n\n"
            "func makeActionHandler(actionID string) sdk.Handler {\n"
            "\treturn func(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {\n"
            "\t\tvar req map[string]any\n"
            "\t\tif err := sdk.DecodeStrict(input, &req); err != nil || req == nil {\n"
            '\t\t\treturn nil, sdk.NewToolError(sdk.CodeInvalidInput, "expected JSON object input")\n'
            "\t\t}\n"
            "\t\tvar templates map[string]map[string]any\n"
            "\t\tif err := json.Unmarshal([]byte(actionOutputTemplatesJSON), &templates); err != nil {\n"
            '\t\t\treturn nil, sdk.NewToolError(sdk.CodeInvalidInput, "internal template decode error")\n'
            "\t\t}\n"
            "\t\tout := templates[actionID]\n"
            "\t\tif out == nil {\n"
            "\t\t\tout = map[string]any{}\n"
            "\t\t}\n"
            "\t\toverrides := map[string]any{}\n"
        )

        if has_decl:
            parts.append(
                '\t\tappID := stringField(req, "appId")\n'
                '\t\ttable := stringField(req, "table")\n'
                "\t\tif appID != \"\" && table != \"\" {\n"
            )
            if decl_media:
                parts.append(
                    '\t\t\trecordKey := stringField(req, "recordKey")\n'
                    '\t\t\tfieldID := stringField(req, "fieldId")\n'
                    '\t\t\tmediaID := stringField(req, "mediaId")\n'
                    '\t\t\tif recordKey != "" && fieldID != "" && mediaID != "" {\n'
                    "\t\t\t\tmRes, err := readDeclarativeMedia(ctx, sdk.MediaReadParams{\n"
                    "\t\t\t\t\tAppID:          appID,\n"
                    "\t\t\t\t\tTable:          table,\n"
                    "\t\t\t\t\tRecordKey:      recordKey,\n"
                    "\t\t\t\t\tFieldID:        fieldID,\n"
                    "\t\t\t\t\tMediaID:        mediaID,\n"
                    "\t\t\t\t\tMaxBytes:       sdk.DeclarativeMediaDefaultBytes,\n"
                    "\t\t\t\t\tIncludeContent: true,\n"
                    "\t\t\t\t})\n"
                    "\t\t\t\tif err != nil {\n"
                    "\t\t\t\t\treturn nil, err\n"
                    "\t\t\t\t}\n"
                    '\t\t\t\toverrides["mediaId"] = mRes.MediaID\n'
                    '\t\t\t\toverrides["filename"] = mRes.Filename\n'
                    '\t\t\t\toverrides["mimeType"] = mRes.MimeType\n'
                    '\t\t\t\toverrides["bytesRead"] = mRes.BytesRead\n'
                    '\t\t\t\toverrides["eof"] = mRes.EOF\n'
                    '\t\t\t\toverrides["status"] = "ok"\n'
                    "\t\t\t\treturn json.Marshal(applyTypedOverrides(actionID, out, overrides))\n"
                    "\t\t\t}\n"
                )
            if decl_write:
                parts.append(
                    '\t\t\trecKey := stringField(req, "key")\n'
                    '\t\t\tif expVer, hasVer := int64Field(req, "expectedVersion"); hasVer && recKey != "" {\n'
                    "\t\t\t\tcells := map[string]string{}\n"
                    "\t\t\t\tfor k, v := range req {\n"
                    '\t\t\t\t\tif k == "appId" || k == "table" || k == "key" || k == "expectedVersion" || k == "operationId" {\n'
                    "\t\t\t\t\t\tcontinue\n"
                    "\t\t\t\t\t}\n"
                    "\t\t\t\t\tif sv, ok := v.(string); ok {\n"
                    "\t\t\t\t\t\tcells[k] = sv\n"
                    "\t\t\t\t\t}\n"
                    "\t\t\t\t}\n"
                    "\t\t\t\twRes, err := mutateDeclarativeRecordCAS(ctx, sdk.RecordsMutateCASParams{\n"
                    "\t\t\t\t\tAppID:           appID,\n"
                    "\t\t\t\t\tTable:           table,\n"
                    "\t\t\t\t\tAction:          sdk.RecordMutateActionPatch,\n"
                    "\t\t\t\t\tKey:             recKey,\n"
                    "\t\t\t\t\tExpectedVersion: &expVer,\n"
                    "\t\t\t\t\tCells:           cells,\n"
                    '\t\t\t\t\tOperationID:     stringField(req, "operationId"),\n'
                    "\t\t\t\t})\n"
                    "\t\t\t\tif err != nil {\n"
                    "\t\t\t\t\treturn nil, err\n"
                    "\t\t\t\t}\n"
                    '\t\t\t\toverrides["key"] = wRes.Key\n'
                    '\t\t\t\toverrides["version"] = wRes.Version\n'
                    '\t\t\t\toverrides["revision"] = wRes.Revision\n'
                    '\t\t\t\toverrides["updated"] = true\n'
                    '\t\t\t\toverrides["status"] = "updated"\n'
                    "\t\t\t\treturn json.Marshal(applyTypedOverrides(actionID, out, overrides))\n"
                    "\t\t\t}\n"
                )
            if decl_read:
                parts.append(
                    '\t\t\tif getKey := stringField(req, "key"); getKey != "" {\n'
                    "\t\t\t\tgRes, err := getDeclarativeRecord(ctx, sdk.RecordsGetParams{\n"
                    "\t\t\t\t\tAppID: appID,\n"
                    "\t\t\t\t\tTable: table,\n"
                    "\t\t\t\t\tKey:   getKey,\n"
                    "\t\t\t\t})\n"
                    "\t\t\t\tif err != nil {\n"
                    "\t\t\t\t\treturn nil, err\n"
                    "\t\t\t\t}\n"
                    '\t\t\t\toverrides["found"] = gRes.Found\n'
                    '\t\t\t\toverrides["revision"] = gRes.Revision\n'
                    "\t\t\t\tif gRes.Record != nil {\n"
                    '\t\t\t\t\toverrides["key"] = gRes.Record.Key\n'
                    '\t\t\t\t\toverrides["version"] = gRes.Record.Version\n'
                    "\t\t\t\t}\n"
                    '\t\t\t\toverrides["status"] = "ok"\n'
                    "\t\t\t\treturn json.Marshal(applyTypedOverrides(actionID, out, overrides))\n"
                    "\t\t\t}\n"
                    "\t\t\tlimit := sdk.DeclarativeQueryDefaultLimit\n"
                    '\t\t\tif l, ok := int64Field(req, "limit"); ok && l > 0 && l <= sdk.DeclarativeQueryMaxLimit {\n'
                    "\t\t\t\tlimit = int(l)\n"
                    "\t\t\t}\n"
                    "\t\t\tqRes, err := queryDeclarativeRecords(ctx, sdk.RecordsQueryParams{\n"
                    "\t\t\t\tAppID: appID,\n"
                    "\t\t\t\tTable: table,\n"
                    '\t\t\t\tQuery: stringField(req, "query"),\n'
                    "\t\t\t\tLimit: limit,\n"
                    "\t\t\t})\n"
                    "\t\t\tif err != nil {\n"
                    "\t\t\t\treturn nil, err\n"
                    "\t\t\t}\n"
                    '\t\t\toverrides["revision"] = qRes.Revision\n'
                    '\t\t\toverrides["total"] = qRes.Total\n'
                    '\t\t\toverrides["synced"] = len(qRes.Rows)\n'
                    '\t\t\toverrides["count"] = len(qRes.Rows)\n'
                    '\t\t\toverrides["status"] = "ok"\n'
                    "\t\t\treturn json.Marshal(applyTypedOverrides(actionID, out, overrides))\n"
                )
            parts.append("\t\t}\n")

        parts.append(
            '\t\toverrides["status"] = "ok"\n'
            "\t\treturn json.Marshal(applyTypedOverrides(actionID, out, overrides))\n"
            "\t}\n"
            "}\n"
        )

    if has_daemon:
        parts.append(
            f"\nconst daemonDefaultTopic = {_go_string_literal(concrete_topic)}\n"
            f"const daemonChannelName  = {_go_string_literal(spec['webhook']['channel'])}\n\n"
            "type pluginDaemon struct {\n"
            "\tmu       sync.Mutex\n"
            "\tactive   bool\n"
            "\toutbox   chan connector.ConnectorEvent\n"
            "\teventSeq atomic.Uint64\n"
            "}\n\n"
            "func newPluginDaemon() *pluginDaemon {\n"
            "\treturn &pluginDaemon{\n"
            "\t\toutbox: make(chan connector.ConnectorEvent, 16),\n"
            "\t}\n"
            "}\n\n"
            "func (d *pluginDaemon) Run(ctx context.Context, start connector.DaemonStartRequest, session *connector.DaemonSession) error {\n"
            "\tif err := session.MarkStarted(ctx, connector.DaemonStartedResult{\n"
            '\t\tCapabilities: []string{"heartbeat", "event_emit", "action_dispatch"},\n'
            '\t\tSummary:      fmt.Sprintf("%s daemon ready for workspace %s", pluginID, start.WorkspaceID),\n'
            "\t}); err != nil {\n"
            "\t\treturn err\n"
            "\t}\n"
            "\td.mu.Lock()\n"
            "\td.active = true\n"
            "\td.mu.Unlock()\n"
            "\tdefer func() {\n"
            "\t\td.mu.Lock()\n"
            "\t\td.active = false\n"
            "\t\td.mu.Unlock()\n"
            "\t}()\n"
            "\tfor {\n"
            "\t\tselect {\n"
            "\t\tcase <-ctx.Done():\n"
            "\t\t\treturn nil\n"
            "\t\tcase ev := <-d.outbox:\n"
            "\t\t\tif _, err := session.EmitEvent(ctx, ev); err != nil && ctx.Err() != nil {\n"
            "\t\t\t\treturn nil\n"
            "\t\t\t}\n"
            "\t\t}\n"
            "\t}\n"
            "}\n\n"
            "func (d *pluginDaemon) HealthStatus(_ context.Context) (string, string, int, int) {\n"
            '\treturn "ok", fmt.Sprintf("%s v%s healthy", pluginID, pluginVersion), len(d.outbox), 0\n'
            "}\n\n"
            "func (d *pluginDaemon) DispatchAction(_ context.Context, req connector.ActionDispatchRequest) (json.RawMessage, error) {\n"
            "\tswitch req.ActionID {\n"
            '\tcase "ping":\n'
            '\t\treturn json.Marshal(map[string]any{"ok": true, "pluginId": pluginID, "version": pluginVersion})\n'
            '\tcase "emit_event":\n'
            "\t\td.mu.Lock()\n"
            "\t\tactive := d.active\n"
            "\t\td.mu.Unlock()\n"
            "\t\tif !active {\n"
            '\t\t\treturn nil, connector.NewError(connector.CodePluginError, "daemon session not active")\n'
            "\t\t}\n"
            "\t\tpayload := req.Payload\n"
            "\t\tif len(payload) == 0 {\n"
            '\t\t\tpayload = json.RawMessage(`{"source":"daemon"}`)\n'
            "\t\t}\n"
            "\t\tscrubbed, err := connector.ScrubJSON(payload)\n"
            "\t\tif err != nil {\n"
            '\t\t\treturn nil, connector.NewError(connector.CodeSecretRejected, "event payload rejected")\n'
            "\t\t}\n"
            "\t\tseq := d.eventSeq.Add(1)\n"
            '\t\tevID := fmt.Sprintf("evt-%s-%d", daemonChannelName, seq)\n'
            "\t\tev := connector.ConnectorEvent{\n"
            "\t\t\tEventID:    evID,\n"
            "\t\t\tTopic:      daemonDefaultTopic,\n"
            "\t\t\tChannel:    daemonChannelName,\n"
            "\t\t\tOccurredAt: time.Now().UTC().Format(time.RFC3339),\n"
            "\t\t\tPayload:    scrubbed,\n"
            "\t\t}\n"
            "\t\tselect {\n"
            "\t\tcase d.outbox <- ev:\n"
            '\t\t\treturn json.Marshal(map[string]any{"eventId": evID, "queued": true})\n'
            "\t\tdefault:\n"
            '\t\t\treturn nil, connector.NewError(connector.CodeRateLimited, "daemon event outbox full")\n'
            "\t\t}\n"
            "\tdefault:\n"
            '\t\treturn nil, connector.NewError(connector.CodeUnsupportedAction, "unsupported daemon action")\n'
            "\t}\n"
            "}\n"
        )

    if has_webhook:
        wh_topic = spec["webhook"]["eventTopic"] or concrete_topic
        parts.append(
            f"\nconst (\n"
            f"\twebhookSignatureHeader = {_go_string_literal(spec['webhook']['signatureHeader'])}\n"
            f"\twebhookEventTopic      = {_go_string_literal(wh_topic)}\n"
            f"\twebhookChannelName     = {_go_string_literal(spec['webhook']['channel'])}\n"
            f")\n\n"
            "func lookupHeaderFold(headers map[string]string, target string) string {\n"
            "\tfor k, v := range headers {\n"
            "\t\tif strings.EqualFold(k, target) {\n"
            "\t\t\treturn strings.TrimSpace(v)\n"
            "\t\t}\n"
            "\t}\n"
            '\treturn ""\n'
            "}\n\n"
            "func verifyHMACSHA256(secret string, body []byte, provided string) bool {\n"
            "\tif secret == \"\" || provided == \"\" {\n"
            "\t\treturn false\n"
            "\t}\n"
            '\ttrimmed := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(provided)), "sha256=")\n'
            "\tgotBytes, err := hex.DecodeString(trimmed)\n"
            "\tif err != nil || len(gotBytes) != sha256.Size {\n"
            "\t\treturn false\n"
            "\t}\n"
            "\tmac := hmac.New(sha256.New, []byte(secret))\n"
            "\t_, _ = mac.Write(body)\n"
            "\treturn hmac.Equal(gotBytes, mac.Sum(nil))\n"
            "}\n\n"
            "func handleWebhook(_ context.Context, req connector.WebhookVerifyRequest) (connector.WebhookVerifyResult, error) {\n"
            '\tif req.Method == "GET" {\n'
            '\t\tif challenge := strings.TrimSpace(req.Query["challenge"]); challenge != "" {\n'
            "\t\t\treturn connector.WebhookVerifyResult{\n"
            "\t\t\t\tVerified:  true,\n"
            "\t\t\t\tTimestamp: req.ReceivedAt,\n"
            "\t\t\t\tChallengeResponse: &connector.WebhookChallengeResponse{\n"
            "\t\t\t\t\tStatusCode:  200,\n"
            "\t\t\t\t\tContentType: connector.ChallengeContentTypeText,\n"
            "\t\t\t\t\tBody:        challenge,\n"
            "\t\t\t\t},\n"
            "\t\t\t}, nil\n"
            "\t\t}\n"
            "\t\treturn connector.WebhookVerifyResult{Verified: false}, nil\n"
            "\t}\n"
            "\trawBody, err := req.RawBody()\n"
            "\tif err != nil || len(rawBody) == 0 {\n"
            "\t\treturn connector.WebhookVerifyResult{Verified: false}, nil\n"
            "\t}\n"
            "\tsigHeader := lookupHeaderFold(req.Headers, webhookSignatureHeader)\n"
            "\tif !verifyHMACSHA256(req.Secret, rawBody, sigHeader) {\n"
            "\t\treturn connector.WebhookVerifyResult{Verified: false}, nil\n"
            "\t}\n"
            "\tvar bodyObj map[string]any\n"
            "\tif err := json.Unmarshal(rawBody, &bodyObj); err != nil || bodyObj == nil {\n"
            "\t\treturn connector.WebhookVerifyResult{Verified: false}, nil\n"
            "\t}\n"
            "\tscrubbed, err := connector.ScrubJSON(rawBody)\n"
            "\tif err != nil {\n"
            '\t\treturn connector.WebhookVerifyResult{}, connector.NewError(connector.CodeSecretRejected, "webhook payload contains sensitive data")\n'
            "\t}\n"
            "\tbodySum := sha256.Sum256(rawBody)\n"
            '\tdedup := "wh-" + hex.EncodeToString(bodySum[:8])\n'
            "\toccurredAt := req.ReceivedAt\n"
            "\tif occurredAt == \"\" {\n"
            "\t\toccurredAt = time.Now().UTC().Format(time.RFC3339)\n"
            "\t}\n"
            "\treturn connector.WebhookVerifyResult{\n"
            "\t\tVerified:  true,\n"
            "\t\tDedupKey:  dedup,\n"
            "\t\tTimestamp: occurredAt,\n"
            "\t\tEvents: []connector.ConnectorEvent{\n"
            "\t\t\t{\n"
            "\t\t\t\tEventID:    dedup,\n"
            "\t\t\t\tTopic:      webhookEventTopic,\n"
            "\t\t\t\tChannel:    webhookChannelName,\n"
            "\t\t\t\tOccurredAt: occurredAt,\n"
            "\t\t\t\tPayload:    scrubbed,\n"
            "\t\t\t},\n"
            "\t\t},\n"
            "\t}, nil\n"
            "}\n"
        )

    return "\n".join(parts)


def _render_main_test_go(
    spec: dict[str, Any],
    manifest: dict[str, Any],
    buses: list[str],
    platform: str,
) -> str:
    has_tool = "tool" in buses
    has_daemon = "daemon" in buses
    has_webhook = "webhook" in buses
    has_connector = has_daemon or has_webhook
    decl = spec["permissions"]["declarativeData"]
    has_decl = decl is not None
    actions = manifest.get("actions", [])

    imports: list[str] = ["os", "testing"]
    if (has_tool and actions) or has_daemon or has_webhook:
        imports.append("context")
    if (has_tool and actions) or has_daemon:
        imports.append("encoding/json")
    if has_tool and actions:
        imports.extend(["errors", "io"])
    if has_webhook:
        imports.extend(["crypto/hmac", "crypto/sha256", "encoding/hex"])
    if has_daemon or has_webhook:
        imports.append("strings")
    if has_daemon:
        imports.append("time")

    stdlib_imports = sorted(set(imports))
    ext_imports: list[str] = ['sdk "github.com/abworks-dev/aboard-host/pluginsdk/v2"']
    if (has_tool and actions and has_connector) or has_daemon:
        ext_imports.append('"github.com/abworks-dev/aboard-host/pluginsdk/connector"')
    if has_connector:
        ext_imports.append('"github.com/abworks-dev/aboard-host/pluginsdk/connector/testkit"')

    import_lines = "\n".join(f'\t"{imp}"' for imp in stdlib_imports)
    ext_lines = "\n".join(f"\t{imp}" for imp in ext_imports)

    parts: list[str] = [
        "package main\n",
        f"import (\n{import_lines}\n\n{ext_lines}\n)\n",
        "func loadTestManifest(t *testing.T) sdk.Manifest {\n"
        "\tt.Helper()\n"
        '\traw, err := os.ReadFile("manifest.json")\n'
        "\tif err != nil {\n"
        "\t\tt.Fatal(err)\n"
        "\t}\n"
        "\tvar m sdk.Manifest\n"
        "\tif err := sdk.DecodeStrict(raw, &m); err != nil {\n"
        "\t\tt.Fatalf(\"decode manifest.json: %v\", err)\n"
        "\t}\n"
        f"\tm.Platform = {_go_string_literal(platform)}\n"
        "\tif err := m.Validate(); err != nil {\n"
        '\t\tt.Fatalf("manifest.Validate() failed: %v", err)\n'
        "\t}\n"
        "\treturn m\n"
        "}\n\n"
        "func TestManifestValidation(t *testing.T) {\n"
        "\t_ = loadTestManifest(t)\n"
        "}\n",
    ]

    if has_tool and actions:
        first_action = actions[0]
        first_input = json.dumps(_sample_object_for_schema(first_action["input"]), ensure_ascii=False)
        parts.append(
            "\nfunc TestVectorsAndToolInvocation(t *testing.T) {\n"
            "\tm := loadTestManifest(t)\n"
            '\trawVectors, err := os.ReadFile("vectors.json")\n'
            "\tif err != nil {\n"
            "\t\tt.Fatal(err)\n"
            "\t}\n"
            "\tvar vectors []sdk.TestVector\n"
            "\tif err := sdk.DecodeStrict(rawVectors, &vectors); err != nil {\n"
            "\t\tt.Fatalf(\"decode vectors.json: %v\", err)\n"
            "\t}\n"
            "\tfor i, v := range vectors {\n"
            "\t\tif err := sdk.TestExchange(context.Background(), m, v, nil); err != nil {\n"
            '\t\t\tt.Fatalf("vector %d failed: %v", i+1, err)\n'
            "\t\t}\n"
            "\t}\n\n"
            "\tctx := context.Background()\n"
            "\trequests, send := io.Pipe()\n"
            "\treceive, responses := io.Pipe()\n"
            "\tdone := make(chan error, 1)\n"
            "\tgo func() {\n"
            + (
                "\t\terr := connector.ServeDispatch(ctx, requests, responses, buildDispatchConfig())\n"
                if has_connector
                else "\t\terr := sdk.ServeWithOptions(ctx, requests, responses, buildHandlers(), sdk.ServeOptions{MaxFrameBytes: defaultMaxFrameSize})\n"
            )
            + "\t\t_ = requests.CloseWithError(err)\n"
            "\t\t_ = responses.CloseWithError(err)\n"
            "\t\tdone <- err\n"
            "\t}()\n\n"
            "\tgot, err := sdk.ExchangeWithOptions(\n"
            "\t\tctx, receive, send, m.Actions[0],\n"
            '\t\t"0123456789abcdef0123456789abcdef",\n'
            f"\t\tjson.RawMessage({_go_string_literal(first_input)}),\n"
            "\t\tsdk.ExchangeOptions{\n"
            "\t\t\tMaxFrameBytes: m.EffectiveMaxFrameBytes(),\n"
            "\t\t\tHostCall: func(_ context.Context, req sdk.HostCallRequest) (json.RawMessage, error) {\n"
            "\t\t\t\tswitch req.Method {\n"
            "\t\t\t\tcase sdk.MethodRecordsQuery:\n"
            "\t\t\t\t\treturn json.Marshal(sdk.RecordsQueryResult{\n"
            '\t\t\t\t\t\tAppID: "demo-app", Table: "items", Revision: "rev-1", Total: 1,\n'
            '\t\t\t\t\t\tRows: []sdk.DeclarativeRecord{{Key: "rec-001", Version: 1, Cells: map[string]string{"status": "ok"}}},\n'
            "\t\t\t\t\t})\n"
            "\t\t\t\tcase sdk.MethodRecordsGet:\n"
            "\t\t\t\t\treturn json.Marshal(sdk.RecordsGetResult{\n"
            '\t\t\t\t\t\tFound: true, AppID: "demo-app", Table: "items", Revision: "rev-1",\n'
            '\t\t\t\t\t\tRecord: &sdk.DeclarativeRecord{Key: "rec-001", Version: 1, Cells: map[string]string{"status": "ok"}},\n'
            "\t\t\t\t\t})\n"
            "\t\t\t\tcase sdk.MethodRecordsMutateCAS:\n"
            "\t\t\t\t\treturn json.Marshal(sdk.RecordsMutateCASResult{\n"
            '\t\t\t\t\t\tAppID: "demo-app", Table: "items", Key: "rec-001", Version: 2, Revision: "rev-2",\n'
            '\t\t\t\t\t\tOperationID: "op-1", Cells: map[string]string{"status": "updated"},\n'
            "\t\t\t\t\t})\n"
            "\t\t\t\tcase sdk.MethodMediaRead:\n"
            "\t\t\t\t\treturn json.Marshal(sdk.MediaReadResult{\n"
            '\t\t\t\t\t\tMediaID: "media-001", Filename: "sample.txt", MimeType: "text/plain",\n'
            '\t\t\t\t\t\tSizeBytes: 5, SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",\n'
            "\t\t\t\t\t\tBytesRead: 5, EOF: true,\n"
            "\t\t\t\t\t})\n"
            "\t\t\t\tdefault:\n"
            '\t\t\t\t\treturn nil, sdk.NewToolError(sdk.CodePermissionDenied, "unexpected host method")\n'
            "\t\t\t\t}\n"
            "\t\t\t},\n"
            "\t\t},\n"
            "\t)\n"
            "\t_ = send.CloseWithError(err)\n"
            "\t_ = receive.CloseWithError(err)\n"
            "\tif serveErr := <-done; serveErr != nil {\n"
            '\t\tt.Fatalf("serve failed: %v", serveErr)\n'
            "\t}\n"
            "\tif err != nil {\n"
            '\t\tt.Fatalf("ExchangeWithOptions failed: %v", err)\n'
            "\t}\n"
            "\tif len(got) == 0 {\n"
            '\t\tt.Fatal("empty tool response")\n'
            "\t}\n"
            "}\n"
        )

        if has_decl:
            parts.append(
                "\nfunc TestDeclarativeDataCASConflictHandling(t *testing.T) {\n"
                "\tcasAction := sdk.Action{\n"
                '\t\tID:    "internal.cas-check",\n'
                '\t\tLabel: "CAS Conflict Check",\n'
                "\t\tScope: sdk.ScopeWorkspace,\n"
                "\t\tInput: sdk.Schema{\n"
                '\t\t\tType: "object",\n'
                "\t\t\tProperties: map[string]sdk.Property{\n"
                '\t\t\t\t"expectedVersion": {Type: "integer"},\n'
                "\t\t\t},\n"
                '\t\t\tRequired: []string{"expectedVersion"},\n'
                "\t\t},\n"
                "\t\tOutput: sdk.Schema{\n"
                '\t\t\tType: "object",\n'
                "\t\t\tProperties: map[string]sdk.Property{\n"
                '\t\t\t\t"version": {Type: "integer"},\n'
                "\t\t\t},\n"
                '\t\t\tRequired: []string{"version"},\n'
                "\t\t},\n"
                "\t}\n"
                "\ttestHandlers := map[string]sdk.Handler{\n"
                '\t\t"internal.cas-check": func(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {\n'
                "\t\t\tvar req struct {\n"
                '\t\t\t\tExpectedVersion int64 `json:"expectedVersion"`\n'
                "\t\t\t}\n"
                "\t\t\tif err := sdk.DecodeStrict(input, &req); err != nil {\n"
                "\t\t\t\treturn nil, err\n"
                "\t\t\t}\n"
                "\t\t\tres, err := mutateDeclarativeRecordCAS(ctx, sdk.RecordsMutateCASParams{\n"
                '\t\t\t\tAppID: "demo-app", Table: "items", Action: sdk.RecordMutateActionPatch,\n'
                '\t\t\t\tKey: "rec-001", ExpectedVersion: &req.ExpectedVersion,\n'
                '\t\t\t\tCells: map[string]string{"status": "published"},\n'
                "\t\t\t})\n"
                "\t\t\tif err != nil {\n"
                "\t\t\t\treturn nil, err\n"
                "\t\t\t}\n"
                '\t\t\treturn json.Marshal(map[string]int64{"version": res.Version})\n'
                "\t\t},\n"
                "\t}\n"
                "\trunCAS := func(expected int64) (json.RawMessage, error) {\n"
                "\t\tctx := context.Background()\n"
                "\t\trequests, send := io.Pipe()\n"
                "\t\treceive, responses := io.Pipe()\n"
                "\t\tdone := make(chan error, 1)\n"
                "\t\tgo func() {\n"
                "\t\t\terr := sdk.ServeWithOptions(ctx, requests, responses, testHandlers, sdk.ServeOptions{MaxFrameBytes: defaultMaxFrameSize})\n"
                "\t\t\t_ = requests.CloseWithError(err)\n"
                "\t\t\t_ = responses.CloseWithError(err)\n"
                "\t\t\tdone <- err\n"
                "\t\t}()\n"
                '\t\tpayload, _ := json.Marshal(map[string]int64{"expectedVersion": expected})\n'
                "\t\tgot, err := sdk.ExchangeWithOptions(ctx, receive, send, casAction, \"abcdef0123456789abcdef0123456789\", payload, sdk.ExchangeOptions{\n"
                "\t\t\tMaxFrameBytes: defaultMaxFrameSize,\n"
                "\t\t\tHostCall: func(_ context.Context, req sdk.HostCallRequest) (json.RawMessage, error) {\n"
                "\t\t\t\tvar p sdk.RecordsMutateCASParams\n"
                "\t\t\t\tif err := sdk.DecodeStrict(req.Params, &p); err != nil {\n"
                "\t\t\t\t\treturn nil, err\n"
                "\t\t\t\t}\n"
                "\t\t\t\tif p.ExpectedVersion == nil || *p.ExpectedVersion != 2 {\n"
                '\t\t\t\t\treturn nil, sdk.NewToolError(sdk.CodeConflict, "stale expectedVersion")\n'
                "\t\t\t\t}\n"
                "\t\t\t\treturn json.Marshal(sdk.RecordsMutateCASResult{\n"
                '\t\t\t\t\tAppID: p.AppID, Table: p.Table, Key: p.Key, Version: 3, Revision: "rev-3", OperationID: "op-cas",\n'
                "\t\t\t\t})\n"
                "\t\t\t},\n"
                "\t\t})\n"
                "\t\t_ = send.CloseWithError(err)\n"
                "\t\t_ = receive.CloseWithError(err)\n"
                "\t\t<-done\n"
                "\t\treturn got, err\n"
                "\t}\n"
                "\tif _, err := runCAS(1); err == nil {\n"
                '\t\tt.Fatal("expected CAS conflict error for stale expectedVersion=1")\n'
                "\t} else {\n"
                "\t\tvar te *sdk.ToolError\n"
                "\t\tif !errors.As(err, &te) || te.Code != sdk.CodeConflict {\n"
                '\t\t\tt.Fatalf("expected ToolError CONFLICT, got %v", err)\n'
                "\t\t}\n"
                "\t}\n"
                "\tgot, err := runCAS(2)\n"
                "\tif err != nil {\n"
                '\t\tt.Fatalf("expected CAS update success for expectedVersion=2, got %v", err)\n'
                "\t}\n"
                "\tvar out struct {\n"
                '\t\tVersion int64 `json:"version"`\n'
                "\t}\n"
                "\tif err := sdk.DecodeStrict(got, &out); err != nil || out.Version != 3 {\n"
                '\t\tt.Fatalf("unexpected CAS response: %s", string(got))\n'
                "\t}\n"
                "}\n"
            )
        else:
            # Ensure errors package is used even without decl
            parts.append(
                "\nfunc TestInvalidToolInputRejected(t *testing.T) {\n"
                "\tm := loadTestManifest(t)\n"
                "\th := buildHandlers()[m.Actions[0].ID]\n"
                '\t_, err := h(context.Background(), json.RawMessage(`"not-an-object"`))\n'
                "\tvar te *sdk.ToolError\n"
                "\tif !errors.As(err, &te) || te.Code != sdk.CodeInvalidInput {\n"
                '\t\tt.Fatalf("expected INVALID_INPUT, got %v", err)\n'
                "\t}\n"
                "}\n"
            )

    if has_daemon:
        parts.append(
            "\nfunc TestDaemonDispatchHeartbeatAndScrubbedEvent(t *testing.T) {\n"
            "\tctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)\n"
            "\tdefer cancel()\n"
            "\tevCh := make(chan connector.ConnectorEvent, 4)\n"
            "\tstartReq := testkit.SampleStartRequest(pluginID, \"daemon-local-1\")\n"
            "\th, err := testkit.StartDispatchDaemonHarness(ctx, buildDispatchConfig(), startReq, connector.DaemonHostCallbacks{\n"
            "\t\tOnEvent: func(_ context.Context, ev connector.ConnectorEvent) (bool, string) {\n"
            "\t\t\tevCh <- ev\n"
            '\t\t\treturn true, ""\n'
            "\t\t},\n"
            "\t})\n"
            "\tif err != nil {\n"
            '\t\tt.Fatalf("StartDispatchDaemonHarness: %v", err)\n'
            "\t}\n"
            "\tack, err := h.Client.Heartbeat(ctx)\n"
            "\tif err != nil || ack.Status != \"ok\" {\n"
            '\t\tt.Fatalf("Heartbeat failed: ack=%+v err=%v", ack, err)\n'
            "\t}\n"
            "\tres, err := h.Client.DispatchAction(ctx, connector.ActionDispatchRequest{\n"
            '\t\tRequestID: "req-emit-1",\n'
            '\t\tActionID:  "emit_event",\n'
            '\t\tPayload:   json.RawMessage(`{"text":"hello","api_key":"sk-live-must-be-scrubbed"}`),\n'
            "\t})\n"
            "\tif err != nil || !res.OK {\n"
            '\t\tt.Fatalf("DispatchAction emit_event failed: res=%+v err=%v", res, err)\n'
            "\t}\n"
            "\tselect {\n"
            "\tcase ev := <-evCh:\n"
            "\t\tif ev.Topic != daemonDefaultTopic {\n"
            '\t\t\tt.Fatalf("unexpected daemon event topic: %+v", ev)\n'
            "\t\t}\n"
            '\t\tif strings.Contains(string(ev.Payload), "sk-live-must-be-scrubbed") {\n'
            '\t\t\tt.Fatalf("daemon event leaked secret: %s", string(ev.Payload))\n'
            "\t\t}\n"
            "\tcase <-ctx.Done():\n"
            '\t\tt.Fatal("timed out waiting for daemon emitted event")\n'
            "\t}\n"
            "\tif err := h.Close(ctx); err != nil {\n"
            '\t\tt.Fatalf("daemon Close: %v", err)\n'
            "\t}\n"
            "}\n"
        )

    if has_webhook:
        parts.append(
            "\nfunc TestWebhookHMACVerificationAndRejection(t *testing.T) {\n"
            "\tctx := context.Background()\n"
            '\tsecret := "test-webhook-signing-secret"\n'
            '\tbody := []byte(`{"event":"post.published","postId":"p-42","api_key":"sk-live-secret-strip"}`)\n'
            "\tmac := hmac.New(sha256.New, []byte(secret))\n"
            "\t_, _ = mac.Write(body)\n"
            '\tvalidSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))\n\n'
            "\tvalidReq := testkit.SampleWebhookRequest(\n"
            '\t\t"hook-local-1", "POST",\n'
            "\t\tmap[string]string{webhookSignatureHeader: validSig},\n"
            "\t\tnil, body, secret,\n"
            "\t)\n"
            "\tres, err := testkit.RunDispatchWebhookHarness(ctx, buildDispatchConfig(), validReq)\n"
            "\tif err != nil || !res.Verified || len(res.Events) != 1 {\n"
            '\t\tt.Fatalf("valid webhook failed: res=%+v err=%v", res, err)\n'
            "\t}\n"
            '\tif res.Events[0].Topic != webhookEventTopic || strings.Contains(string(res.Events[0].Payload), "sk-live-secret-strip") {\n'
            '\t\tt.Fatalf("unexpected webhook event: %+v", res.Events[0])\n'
            "\t}\n\n"
            "\tbadReq := testkit.SampleWebhookRequest(\n"
            '\t\t"hook-local-1", "POST",\n'
            '\t\tmap[string]string{webhookSignatureHeader: "sha256=" + strings.Repeat("0", 64)},\n'
            "\t\tnil, body, secret,\n"
            "\t)\n"
            "\tbadRes, err := testkit.RunDispatchWebhookHarness(ctx, buildDispatchConfig(), badReq)\n"
            "\tif err != nil || badRes.Verified || len(badRes.Events) != 0 {\n"
            '\t\tt.Fatalf("invalid webhook signature should be rejected: res=%+v err=%v", badRes, err)\n'
            "\t}\n\n"
            "\tchalReq := testkit.SampleWebhookRequest(\n"
            '\t\t"hook-local-1", "GET", nil, map[string]string{"challenge": "ping-ok"}, nil, secret,\n'
            "\t)\n"
            "\tchalRes, err := testkit.RunDispatchWebhookHarness(ctx, buildDispatchConfig(), chalReq)\n"
            '\tif err != nil || !chalRes.Verified || chalRes.ChallengeResponse == nil || chalRes.ChallengeResponse.Body != "ping-ok" {\n'
            '\t\tt.Fatalf("webhook challenge failed: res=%+v err=%v", chalRes, err)\n'
            "\t}\n"
            "}\n"
        )

    return "\n".join(parts)


def _escape_html(text: str) -> str:
    return (
        text.replace("&", "&amp;")
        .replace("<", "&lt;")
        .replace(">", "&gt;")
        .replace('"', "&quot;")
    )


def _escape_json_for_script(obj: Any) -> str:
    return (
        json.dumps(obj, ensure_ascii=False, indent=2)
        .replace("<", "\\u003c")
        .replace(">", "\\u003e")
        .replace("&", "\\u0026")
    )


def _render_ui_index_html(
    spec: dict[str, Any],
    manifest: dict[str, Any],
    buses: list[str],
) -> str:
    ui_cfg = spec["ui"]
    ui_title = ui_cfg["title"]
    summary = spec["summary"]
    actions = manifest.get("actions", [])
    allowed_set = set(manifest.get("uiApp", {}).get("allowedActions", []))
    ui_actions = [
        {
            "id": a["id"],
            "label": a["label"],
            "sampleInput": _sample_object_for_schema(a["input"]),
        }
        for a in actions
        if a["id"] in allowed_set
    ]
    event_topics: list[str] = []
    for t in ui_cfg.get("eventTopics", []):
        if t not in event_topics:
            event_topics.append(t)
    if "daemon" in buses and "connectorDaemon" in manifest:
        for t in manifest["connectorDaemon"].get("declaredTopics", []):
            if t not in event_topics:
                event_topics.append(t)
    if "webhook" in buses:
        wh_t = spec["webhook"]["eventTopic"] or f"connector.message.{spec['slugToken']}"
        if wh_t not in event_topics:
            event_topics.append(wh_t)

    meta_obj = {
        "navigation": {
            "mountToSidebar": False,
            "navGroup": ui_cfg["navGroup"],
            "label": ui_title,
            "icon": ui_cfg["icon"],
            "order": 60,
        },
        "allowedEventTopics": event_topics,
    }
    actions_json = _escape_json_for_script(ui_actions)
    topics_json = _escape_json_for_script(event_topics)

    return f"""<script type="application/json" id="aboard-ui-app-meta">{_escape_json_for_script(meta_obj)}</script>
<style>
  :root {{
    --bg: #ffffff;
    --surface: #f7f8fa;
    --fg: #18181b;
    --muted: #52525b;
    --border: #e4e4e7;
    --accent: #2563eb;
    --accent-fg: #ffffff;
    --destructive: #dc2626;
    --radius: 8px;
    --font-sans: system-ui, -apple-system, "Segoe UI", sans-serif;
    --font-mono: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  }}
  [data-aboard-theme="dark"] {{
    --bg: #0f1115;
    --surface: #181b22;
    --fg: #f4f4f5;
    --muted: #a1a1aa;
    --border: #27272a;
    --accent: #3b82f6;
    --accent-fg: #ffffff;
    --destructive: #ef4444;
  }}
  * {{ box-sizing: border-box; }}
  html, body {{
    margin: 0;
    padding: 0;
    background: var(--bg);
    color: var(--fg);
    font-family: var(--font-sans);
    font-size: 13px;
    line-height: 1.5;
  }}
  .shell {{
    display: flex;
    flex-direction: column;
    gap: 12px;
    padding: 14px 16px 20px;
    min-height: 440px;
  }}
  .topbar {{
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding-right: 160px;
    padding-bottom: 10px;
    border-bottom: 1px solid var(--border);
  }}
  .topbar h1 {{
    margin: 0;
    font-size: 15px;
    font-weight: 600;
  }}
  .subtitle {{
    margin: 2px 0 0;
    color: var(--muted);
    font-size: 12px;
  }}
  .grid {{
    display: grid;
    grid-template-columns: minmax(220px, 280px) 1fr;
    gap: 12px;
    align-items: start;
  }}
  @media (max-width: 720px) {{
    .grid {{ grid-template-columns: 1fr; }}
  }}
  .panel {{
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    padding: 12px;
    display: flex;
    flex-direction: column;
    gap: 10px;
    min-width: 0;
  }}
  .panel h2 {{
    margin: 0;
    font-size: 13px;
    font-weight: 600;
  }}
  .action-list {{
    display: flex;
    flex-direction: column;
    gap: 6px;
  }}
  button {{
    appearance: none;
    border: 1px solid var(--border);
    background: var(--bg);
    color: var(--fg);
    border-radius: var(--radius);
    padding: 7px 10px;
    font-size: 12px;
    cursor: pointer;
    text-align: left;
  }}
  button:hover {{ border-color: var(--accent); }}
  button.primary {{
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-fg);
    text-align: center;
    font-weight: 600;
  }}
  button.selected {{
    border-color: var(--accent);
    box-shadow: inset 3px 0 0 var(--accent);
  }}
  textarea {{
    width: 100%;
    min-height: 120px;
    resize: vertical;
    padding: 8px 10px;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--bg);
    color: var(--fg);
    font-family: var(--font-mono);
    font-size: 12px;
  }}
  pre {{
    margin: 0;
    padding: 10px;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--bg);
    font-family: var(--font-mono);
    font-size: 12px;
    overflow-x: auto;
    white-space: pre-wrap;
    word-break: break-word;
  }}
  .status {{
    font-size: 12px;
    color: var(--muted);
  }}
  .status.error {{ color: var(--destructive); }}
  .event-list {{
    display: flex;
    flex-direction: column;
    gap: 6px;
    max-height: 180px;
    overflow-y: auto;
  }}
  .event-item {{
    padding: 7px 9px;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--bg);
    font-family: var(--font-mono);
    font-size: 11px;
  }}
</style>

<main class="shell" id="app-root">
  <header class="topbar">
    <div>
      <h1>{_escape_html(ui_title)}</h1>
      <p class="subtitle">{_escape_html(summary)}</p>
    </div>
  </header>

  <section class="grid">
    <section class="panel" aria-label="可用操作">
      <h2>可用操作</h2>
      <div class="action-list" id="action-list"></div>
    </section>

    <section class="panel" aria-label="执行与响应">
      <h2 id="selected-title">参数与执行</h2>
      <textarea id="payload-editor" aria-label="请求参数"></textarea>
      <div>
        <button type="button" class="primary" id="btn-run">执行操作</button>
      </div>
      <div class="status" id="status-line" role="status" aria-live="polite">就绪，请选择左侧操作并执行。</div>
      <pre id="result-box">{{}}</pre>
    </section>
  </section>

  <section class="panel" id="events-panel" aria-label="实时事件流" hidden>
    <h2>实时事件流</h2>
    <div class="event-list" id="event-list"></div>
  </section>
</main>

<script>
(function () {{
  var ACTIONS = {actions_json};
  var TOPICS = {topics_json};
  var bridge = window.aboardIsolatedApp || null;
  var ALLOWED_TOKENS = {{
    '--bg': true, '--surface': true, '--fg': true, '--muted': true,
    '--border': true, '--accent': true, '--accent-fg': true,
    '--destructive': true, '--radius': true, '--font-sans': true, '--font-mono': true
  }};

  var selectedIdx = ACTIONS.length > 0 ? 0 : -1;
  var actionListEl = document.getElementById('action-list');
  var selectedTitleEl = document.getElementById('selected-title');
  var payloadEditorEl = document.getElementById('payload-editor');
  var runBtnEl = document.getElementById('btn-run');
  var statusLineEl = document.getElementById('status-line');
  var resultBoxEl = document.getElementById('result-box');
  var eventsPanelEl = document.getElementById('events-panel');
  var eventListEl = document.getElementById('event-list');

  function applyTheme(theme, tokens) {{
    document.documentElement.setAttribute('data-aboard-theme', theme === 'dark' ? 'dark' : 'light');
    if (tokens && typeof tokens === 'object') {{
      var style = document.documentElement.style;
      Object.keys(tokens).forEach(function (k) {{
        if (ALLOWED_TOKENS[k] && typeof tokens[k] === 'string') {{
          style.setProperty(k, tokens[k]);
        }}
      }});
    }}
  }}

  function notifyResize() {{
    var h = Math.ceil(document.documentElement.scrollHeight || document.body.scrollHeight || 440);
    if (bridge && typeof bridge.resize === 'function') {{
      bridge.resize(Math.max(380, Math.min(2000, h + 12)));
    }}
  }}

  function renderActions() {{
    actionListEl.textContent = '';
    if (ACTIONS.length === 0) {{
      var empty = document.createElement('div');
      empty.className = 'status';
      empty.textContent = '当前扩展未配置可调用操作。';
      actionListEl.appendChild(empty);
      runBtnEl.disabled = true;
      return;
    }}
    ACTIONS.forEach(function (act, idx) {{
      var btn = document.createElement('button');
      btn.type = 'button';
      btn.className = idx === selectedIdx ? 'selected' : '';
      btn.textContent = act.label;
      btn.addEventListener('click', function () {{
        selectedIdx = idx;
        renderActions();
        syncEditor();
      }});
      actionListEl.appendChild(btn);
    }});
  }}

  function syncEditor() {{
    if (selectedIdx < 0 || !ACTIONS[selectedIdx]) return;
    var act = ACTIONS[selectedIdx];
    selectedTitleEl.textContent = act.label;
    payloadEditorEl.value = JSON.stringify(act.sampleInput, null, 2);
    notifyResize();
  }}

  runBtnEl.addEventListener('click', function () {{
    if (selectedIdx < 0 || !ACTIONS[selectedIdx]) return;
    var act = ACTIONS[selectedIdx];
    var parsed;
    try {{
      parsed = JSON.parse(payloadEditorEl.value || '{{}}');
    }} catch (_) {{
      statusLineEl.className = 'status error';
      statusLineEl.textContent = '参数格式无效，请输入合法 JSON 对象。';
      return;
    }}
    if (!bridge || typeof bridge.invoke !== 'function') {{
      statusLineEl.className = 'status error';
      statusLineEl.textContent = '当前处于离线预览环境，无法调用宿主操作通道。';
      return;
    }}
    statusLineEl.className = 'status';
    statusLineEl.textContent = '正在执行：' + act.label + '...';
    bridge.invoke(act.id, parsed).then(function (data) {{
      statusLineEl.className = 'status';
      statusLineEl.textContent = '执行成功：' + act.label;
      resultBoxEl.textContent = JSON.stringify(data || {{}}, null, 2);
      notifyResize();
    }}).catch(function (err) {{
      statusLineEl.className = 'status error';
      statusLineEl.textContent = '执行失败：' + (err && err.message ? err.message : '请求被拒绝');
      notifyResize();
    }});
  }});

  if (TOPICS.length > 0 && bridge && typeof bridge.onEvent === 'function') {{
    eventsPanelEl.hidden = false;
    TOPICS.forEach(function (topic) {{
      bridge.onEvent(topic, function (ev) {{
        var row = document.createElement('div');
        row.className = 'event-item';
        row.textContent = String(ev.topic || '') + ' · ' + String(ev.eventId || '') + ' · ' + JSON.stringify(ev.payload || {{}});
        eventListEl.insertBefore(row, eventListEl.firstChild);
        while (eventListEl.children.length > 20) {{
          eventListEl.removeChild(eventListEl.lastChild);
        }}
        notifyResize();
      }});
    }});
  }}

  if (bridge && bridge.session) {{
    applyTheme(bridge.session.theme || 'light');
  }}
  if (bridge && typeof bridge.onTheme === 'function') {{
    bridge.onTheme(applyTheme);
  }}
  if (typeof ResizeObserver === 'function') {{
    new ResizeObserver(notifyResize).observe(document.body);
  }}
  renderActions();
  syncEditor();
}})();
</script>
"""


def _render_readme(spec: dict[str, Any], buses: list[str], platform: str) -> str:
    bus_labels = {
        "tool": "工具动作调用",
        "daemon": "常驻后台连接服务",
        "webhook": "入站 Webhook 验签转发",
        "ui": "隔离微应用交互面板",
    }
    bus_lines = "\n".join(f"- {bus_labels[b]}" for b in buses)
    return (
        f"# {spec['title']}\n\n"
        f"{spec['summary']}\n\n"
        "## 基本信息\n\n"
        f"- 插件标识：`{spec['suggestedId']}`\n"
        f"- 当前版本：`{spec['version']}`\n"
        f"- 发布者：`{spec['publisher']}`\n"
        f"- 许可证：`{spec['license']}`\n\n"
        "## 已启用能力\n\n"
        f"{bus_lines}\n\n"
        "## 本地构建与签名\n\n"
        "在独立工作目录中完成离线构建、权限自检与本地签名：\n\n"
        "```powershell\n"
        f"python -B tools/plugin_ctl.py build-local --dir <plugin-dir> --platform {platform} --out <dist-dir>\n"
        "```\n\n"
        "## 权限绑定说明\n\n"
        "如需读写空间应用记录或附件，请在空间绑定阶段显式授予最小范围权限（参考 `binding-scope.example.json`）。\n"
    )


def _render_changelog(version: str) -> str:
    today = datetime.now(timezone.utc).strftime("%Y-%m-%d")
    return (
        "# 更新日志\n\n"
        f"## [{version}] - {today}\n\n"
        "- 初始化插件脚手架、能力清单、最小权限绑定示例与离线验证用例。\n"
    )


def scaffold_from_gap(
    gap_spec_path: Path | str,
    out_dir: Path | str,
    *,
    buses: str | list[str] | tuple[str, ...] | None = None,
    platform: str = "windows-amd64",
    repo_root: Path = ctl.REPO_ROOT,
) -> dict[str, Any]:
    """Validate an aboard.plugin-gap-spec/1 file and scaffold a complete offline-compilable Go plugin."""
    ctl.require(platform in ctl.PLATFORMS, f"unsupported platform {platform!r}; expected one of {list(ctl.PLATFORMS)}")
    spec = validate_gap_spec_file(Path(gap_spec_path))
    selected_buses = parse_buses_arg(buses) if buses is not None else list(spec["buses"])
    ctl.require(bool(selected_buses), "at least one bus must be selected")

    has_tool = "tool" in selected_buses
    has_daemon = "daemon" in selected_buses
    has_webhook = "webhook" in selected_buses
    has_ui = "ui" in selected_buses
    has_connector = has_daemon or has_webhook

    target_dir = Path(out_dir).resolve()
    if target_dir.exists():
        ctl.require(target_dir.is_dir(), f"output path exists and is not a directory: {target_dir}")
        ctl.require(not any(target_dir.iterdir()), f"output directory is not empty: {target_dir}")

    sdks = ctl.load_sdk_locks(repo_root)
    ctl.require("platform" in sdks, "sdk-locks.json missing 'platform' SDK")
    sdk_keys = ["platform"]
    if has_connector:
        ctl.require("connector" in sdks, "sdk-locks.json missing 'connector' SDK")
        sdk_keys.append("connector")

    # Build actions
    actions: list[dict[str, Any]] = []
    if has_tool:
        actions = list(spec["actions"]) if spec["actions"] else _synthesize_default_actions(spec)

    # Build domains
    domains: list[dict[str, Any]] = []
    if has_daemon:
        domains.append(
            {
                "id": "connector.daemon",
                "label": f"{spec['title']} 后台连接服务",
                "contract": ctl.CONNECTOR_DAEMON_CONTRACT,
            }
        )
    if has_webhook:
        domains.append(
            {
                "id": "connector.webhook",
                "label": f"{spec['title']} Webhook 验签服务",
                "contract": ctl.CONNECTOR_WEBHOOK_CONTRACT,
            }
        )
    ctl.require(len(actions) + len(domains) >= 1, "manifest must declare at least one action or domain (enable tool, daemon, or webhook)")

    # Build permissions
    permissions: dict[str, Any] = {"network": bool(spec["permissions"]["network"])}
    if spec["permissions"]["storage"]:
        permissions["storage"] = list(spec["permissions"]["storage"])
    decl_perm = spec["permissions"]["declarativeData"]
    if decl_perm is not None:
        has_ws_cap = any(a["scope"] in ("workspace", "both") for a in actions) or len(domains) > 0
        ctl.require(has_ws_cap, "declarativeData permissions require at least one workspace-capable action or domain")
        permissions["declarativeData"] = {
            "read": bool(decl_perm["read"]),
            "writeCas": bool(decl_perm["writeCas"]),
            "mediaRead": bool(decl_perm["mediaRead"]),
        }

    # Build manifest.json
    manifest: dict[str, Any] = {
        "format": "aboard.plugin.v2",
        "id": spec["suggestedId"],
        "version": spec["version"],
        "publisher": spec["publisher"],
        "source": spec["source"],
        "license": spec["license"],
        "maxFrameBytes": spec["maxFrameBytes"],
        "permissions": permissions,
    }
    if actions:
        manifest["actions"] = actions
    if domains:
        manifest["domains"] = domains

    declared_topics = list(spec["daemon"]["declaredTopics"])
    if has_daemon and not declared_topics:
        declared_topics = [f"connector.message.{spec['slugToken']}"]
    concrete_topic = _concrete_topic_from_patterns(declared_topics, spec["slugToken"])

    if has_daemon:
        cd_block: dict[str, Any] = {
            "heartbeatIntervalMs": spec["daemon"]["heartbeatIntervalMs"],
            "maxEventBytes": spec["daemon"]["maxEventBytes"],
            "maxEventsPerMinute": spec["daemon"]["maxEventsPerMinute"],
            "declaredTopics": declared_topics,
            "supportsActionDispatch": spec["daemon"]["supportsActionDispatch"],
        }
        if spec["daemon"]["requiredSecretKeys"]:
            cd_block["requiredSecretKeys"] = list(spec["daemon"]["requiredSecretKeys"])
        manifest["connectorDaemon"] = cd_block

    if has_ui:
        ws_action_ids = [a["id"] for a in actions if a["scope"] in ("workspace", "both")]
        if spec["ui"]["allowedActions"] is not None:
            for aid in spec["ui"]["allowedActions"]:
                ctl.require(aid in ws_action_ids, f"ui.allowedActions references undeclared or non-workspace action {aid!r}")
            ui_allowed = list(spec["ui"]["allowedActions"])
        else:
            ui_allowed = ws_action_ids
        manifest["uiApp"] = {
            "title": spec["ui"]["title"],
            "entry": "ui/index.html",
            "allowedActions": ui_allowed,
            "maxBytes": spec["ui"]["maxBytes"],
            "allowForms": spec["ui"]["allowForms"],
        }

    # Build plugin.meta.json
    category = spec["category"] or ("connector" if has_connector else "business")
    if has_connector and category != "connector":
        category = "connector"
    compat: dict[str, str] = {
        "pluginFormat": "aboard.plugin.v2",
        "platformSdk": sdks["platform"]["version"],
    }
    if has_connector:
        compat["connectorSdk"] = sdks["connector"]["version"]

    meta: dict[str, Any] = {
        "title": spec["title"],
        "summary": spec["summary"],
        "category": category,
        "tags": list(spec["tags"]),
        "license": spec["license"],
        "platforms": list(ctl.PLATFORMS),
        "build": {
            "entry": ".",
            "sdks": list(sdk_keys),
            "thirdPartyProxy": False,
        },
        "compatibility": compat,
    }

    # Build binding-scope.example.json
    if spec["declarativeDataScope"] is not None:
        binding_scope_val = dict(spec["declarativeDataScope"])
    elif decl_perm is not None:
        binding_scope_val = {
            "allowedApps": [],
            "allowedTables": [],
            "allowRead": bool(decl_perm["read"]),
            "allowWriteCas": bool(decl_perm["writeCas"]),
            "allowMediaRead": bool(decl_perm["mediaRead"]),
        }
    else:
        binding_scope_val = {
            "allowedApps": [],
            "allowedTables": [],
            "allowRead": False,
            "allowWriteCas": False,
            "allowMediaRead": False,
        }
    binding_example: dict[str, Any] = {
        "packageId": spec["suggestedId"],
    }
    if spec.get("bindingPurpose"):
        binding_example["purpose"] = spec["bindingPurpose"]
    binding_example["declarativeDataScope"] = binding_scope_val

    module_path = f"example.com/{spec['publisher']}/{spec['slugToken']}"
    go_mod = _render_go_mod(module_path, sdks, sdk_keys)
    go_sum = _render_go_sum(sdks, sdk_keys)
    main_go = _render_main_go(spec, manifest, selected_buses, concrete_topic)
    main_test_go = _render_main_test_go(spec, manifest, selected_buses, platform)
    readme_md = _render_readme(spec, selected_buses, platform)
    changelog_md = _render_changelog(spec["version"])

    vectors: list[dict[str, Any]] = [
        {
            "action": a["id"],
            "input": _sample_object_for_schema(a["input"]),
            "output": _sample_object_for_schema(a["output"]),
        }
        for a in actions
    ]

    files_to_write: dict[str, str] = {
        "manifest.json": ctl.format_json(manifest),
        "plugin.meta.json": ctl.format_json(meta),
        "go.mod": go_mod,
        "go.sum": go_sum,
        "main.go": main_go,
        "main_test.go": main_test_go,
        "README.md": readme_md,
        "CHANGELOG.md": changelog_md,
        "binding-scope.example.json": ctl.format_json(binding_example),
    }
    if actions:
        files_to_write["vectors.json"] = ctl.format_json(vectors)
    if has_ui:
        files_to_write["ui/index.html"] = _render_ui_index_html(spec, manifest, selected_buses)

    target_dir.mkdir(parents=True, exist_ok=True)
    for rel, content in files_to_write.items():
        dest = target_dir / rel
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_text(content, encoding="utf-8", newline="\n")

    return {
        "outDir": str(target_dir),
        "id": spec["suggestedId"],
        "version": spec["version"],
        "publisher": spec["publisher"],
        "buses": selected_buses,
        "platform": platform,
        "sdks": {k: sdks[k]["version"] for k in sdk_keys},
        "files": sorted(files_to_write.keys()),
    }


def _check_standalone_plugin_hygiene(plugin_dir: Path) -> None:
    forbidden_tokens = (
        "../aboard-host",
        "..\\aboard-host",
        "../aboard-workbench",
        "..\\aboard-workbench",
        "github.com/abworks-dev/aboard-host/internal/",
    )
    for item in sorted(plugin_dir.rglob("*")):
        info = item.lstat()
        is_reparse = bool(getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))
        ctl.require(not stat.S_ISLNK(info.st_mode) and not is_reparse, f"symlink/reparse point forbidden: {item}")
        if not item.is_file():
            continue
        if item.suffix in (".go", ".mod", ".sum", ".json", ".md"):
            content = item.read_text(encoding="utf-8")
            for token in forbidden_tokens:
                ctl.require(token not in content, f"forbidden sibling/internal import {token!r} in {item.name}")
        if item.name == "go.mod":
            for line in item.read_text(encoding="utf-8").splitlines():
                stripped = line.strip()
                ctl.require(
                    not stripped.startswith(("replace ", "replace(", "exclude ", "exclude(", "toolchain ")),
                    f"go.mod override directive forbidden: {stripped}",
                )


def build_local_plugin(
    plugin_dir: Path | str,
    platform: str,
    out_dir: Path | str,
    *,
    go_bin: str = "go",
    repo_root: Path = ctl.REPO_ROOT,
) -> dict[str, Any]:
    """Build, test, pack, validate, vector-test, and statically inspect any standalone plugin directory offline."""
    ctl.require(platform in ctl.PLATFORMS, f"unsupported platform {platform!r}; expected one of {list(ctl.PLATFORMS)}")
    src_root = Path(plugin_dir).resolve()
    ctl.require(src_root.is_dir(), f"plugin directory does not exist: {src_root}")
    for required_name in ("manifest.json", "plugin.meta.json", "go.mod", "go.sum"):
        ctl.require((src_root / required_name).is_file(), f"missing required plugin file: {required_name}")
    _check_standalone_plugin_hygiene(src_root)

    manifest = ctl.read_json(src_root / "manifest.json")
    meta = ctl.read_json(src_root / "plugin.meta.json")
    ctl.require(isinstance(manifest, dict) and isinstance(meta, dict), "manifest.json and plugin.meta.json must be JSON objects")
    ctl.require(manifest.get("format") == "aboard.plugin.v2", "manifest.format must be 'aboard.plugin.v2'")
    pid = str(manifest.get("id", ""))
    version = str(manifest.get("version", ""))
    publisher = str(manifest.get("publisher", ""))
    ctl.require(ctl.ID_PATTERN.fullmatch(pid) is not None and len(pid) <= 96, f"invalid plugin id {pid!r}")
    ctl.require(ctl.ID_PATTERN.fullmatch(publisher) is not None and pid.startswith(publisher + "."), f"id {pid!r} must begin with '{publisher}.'")
    ctl.require(ctl.SEMVER_PATTERN.fullmatch(version) is not None, f"invalid plugin semver {version!r}")
    for forbidden_key in ("platform", "workerSha256", "uiAppSha256"):
        ctl.require(forbidden_key not in manifest, f"source manifest.json must omit {forbidden_key!r}")

    build_cfg = meta.get("build") or {}
    ctl.require(isinstance(build_cfg, dict), "plugin.meta.json build must be an object")
    ctl.require(not build_cfg.get("thirdPartyProxy", False), "build-local offline mode forbids thirdPartyProxy=true")
    entry_pkg = str(build_cfg.get("entry", "."))
    req_sdks = list(build_cfg.get("sdks", ["platform"]))
    if "platform" not in req_sdks:
        req_sdks.insert(0, "platform")
    domains = manifest.get("domains", [])
    if any(
        isinstance(d, dict) and d.get("contract") in (ctl.CONNECTOR_DAEMON_CONTRACT, ctl.CONNECTOR_WEBHOOK_CONTRACT)
        for d in domains
    ) and "connector" not in req_sdks:
        req_sdks.append("connector")

    sdks = ctl.load_sdk_locks(repo_root)
    for k in req_sdks:
        ctl.require(k in sdks, f"required SDK key {k!r} not found in sdk/sdk-locks.json")

    resolved_go = shutil.which(go_bin)
    ctl.require(resolved_go is not None, f"Go executable not found: {go_bin}")

    target_out = Path(out_dir).resolve()
    if target_out.exists():
        ctl.require(target_out.is_dir(), f"output path exists and is not a directory: {target_out}")
        ctl.require(not any(target_out.iterdir()), f"output directory already exists and is not empty: {target_out}")
    target_out.parent.mkdir(parents=True, exist_ok=True)

    with tempfile.TemporaryDirectory(prefix=".plugin-forge-build-", dir=target_out.parent) as tmp:
        work = Path(tmp)
        src_copy = work / "src"
        sources, _ = ctl.copy_plugin_sources(src_root, src_copy)

        sdk_proxy = work / "sdk-proxy"
        ctl.stage_sdk_proxy(sdk_proxy, sdks, req_sdks)

        cache_root = work / "go-cache"
        dl_env = ctl.isolated_go_env(cache_root, goproxy=sdk_proxy.as_uri())
        ctl.run_cmd([resolved_go, "mod", "download"], src_copy, dl_env)
        ctl.run_cmd([resolved_go, "mod", "verify"], src_copy, dl_env)
        for rel, raw in sources.items():
            ctl.require((src_copy / rel).read_bytes() == raw, f"dependency download mutated pinned file {rel}")

        offline_env = ctl.isolated_go_env(cache_root, goproxy="off")
        ctl.run_cmd([resolved_go, "vet", "-mod=readonly", "./..."], src_copy, offline_env)
        ctl.run_cmd([resolved_go, "test", "-mod=readonly", "-count=1", "./..."], src_copy, offline_env)

        cli, go_ver, host_platform = ctl.build_aboard_sdk_cli(resolved_go, work / "sdk-cli", sdks["platform"])

        goos, goarch = platform.split("-")
        worker_name = "worker.exe" if goos == "windows" else "worker"
        pwork = work / f"pack-{platform}"
        pwork.mkdir(parents=True, exist_ok=True)
        worker_path = pwork / worker_name

        extra_flags: list[str] = []
        if platform == "darwin-amd64":
            extra_flags.append(ctl.intel_linker(resolved_go, cache_root))

        target_env = dict(offline_env, GOOS=goos, GOARCH=goarch)
        ctl.run_cmd(
            [
                resolved_go,
                "build",
                *ctl.BUILD_FLAGS,
                *extra_flags,
                "-ldflags=-s -w -buildid=",
                "-o",
                worker_path,
                entry_pkg,
            ],
            src_copy,
            target_env,
        )

        archive_name = f"{pid}-{version}-{platform}.zip"
        archive_path = pwork / archive_name
        pack_cmd: list[str | Path] = [
            cli,
            "pack",
            "-manifest",
            src_copy / "manifest.json",
            "-worker",
            worker_path,
            "-platform",
            platform,
            "-out",
            archive_path,
        ]
        ui_app = manifest.get("uiApp")
        ui_bytes: bytes | None = None
        if isinstance(ui_app, dict) and isinstance(ui_app.get("entry"), str):
            ui_path = src_copy / ui_app["entry"]
            ctl.require(ui_path.is_file(), f"missing uiApp entry file: {ui_app['entry']}")
            ui_bytes = ui_path.read_bytes()
            pack_cmd.extend(["-ui", ui_path])

        packed_sha = ctl.run_cmd(pack_cmd, pwork, offline_env).strip()
        archive_bytes = archive_path.read_bytes()
        archive_sha = ctl.sha256_bytes(archive_bytes)
        worker_bytes = worker_path.read_bytes()
        worker_sha = ctl.sha256_bytes(worker_bytes)

        if goos == "darwin":
            check = darwin_adhoc.macos_check(
                worker_bytes,
                {"platform": platform, "archive": archive_name, "workerSha256": worker_sha},
            )
            ctl.require("issue" not in check, f"{archive_name}: macOS ad hoc check failed: {check.get('issue')}")

        ctl.require(packed_sha == archive_sha, f"{archive_name}: pack reported {packed_sha}, actual {archive_sha}")
        ctl.run_cmd([cli, "validate", "-package", archive_path, "-sha256", archive_sha], pwork, offline_env)
        inspected = json.loads(ctl.run_cmd([cli, "inspect", "-package", archive_path, "-sha256", archive_sha], pwork, offline_env))
        ctl.require(
            inspected.get("archiveSha256") == archive_sha
            and inspected.get("manifest", {}).get("workerSha256") == worker_sha
            and inspected.get("manifest", {}).get("platform") == platform,
            f"{archive_name}: aboard-sdk inspect output mismatch",
        )
        ui_sha: str | None = None
        if ui_bytes is not None:
            ui_sha = ctl.sha256_bytes(ui_bytes)
            ctl.require(
                inspected.get("manifest", {}).get("uiAppSha256") == ui_sha,
                f"{archive_name}: aboard-sdk inspect uiAppSha256 mismatch",
            )

        vector_tested = False
        vectors_path = src_copy / "vectors.json"
        if vectors_path.is_file() and manifest.get("actions"):
            ctl.run_cmd(
                [cli, "test", "-package", archive_path, "-sha256", archive_sha, "-vectors", vectors_path],
                pwork,
                offline_env,
            )
            vector_tested = True

        # Static pre-install permission disclosure via inspect_plugin_permissions.py
        try:
            disclosure = inspect_plugin_permissions.inspect_package_file(archive_path, archive_sha)
        except inspect_plugin_permissions.InspectionError as exc:
            raise ctl.GuardError(f"permission disclosure check failed ({exc.code}): {exc.message}") from exc

        pkg_record: dict[str, Any] = {
            "id": pid,
            "version": version,
            "platform": platform,
            "archive": archive_name,
            "sha256": archive_sha,
            "size": len(archive_bytes),
            "workerSha256": worker_sha,
        }
        if ui_sha is not None:
            pkg_record["uiAppSha256"] = ui_sha

        build_manifest = {
            "goVersion": go_ver,
            "hostPlatform": host_platform,
            "vectorTestPassed": vector_tested,
            "packages": [pkg_record],
            "permissionDisclosure": disclosure,
        }

        target_out.mkdir(parents=True, exist_ok=True)
        final_archive = target_out / archive_name
        final_archive.write_bytes(archive_bytes)
        (target_out / "SHA256SUMS").write_text(f"{archive_sha}  {archive_name}\n", encoding="ascii", newline="\n")
        build_manifest_path = target_out / "build-manifest.json"
        build_manifest_path.write_text(ctl.format_json(build_manifest), encoding="utf-8", newline="\n")

    return {
        "archive": archive_name,
        "archivePath": str(final_archive),
        "sha256": archive_sha,
        "size": len(archive_bytes),
        "workerSha256": worker_sha,
        "uiAppSha256": ui_sha,
        "vectorTestPassed": vector_tested,
        "buildManifestPath": str(build_manifest_path),
        "permissionDisclosure": disclosure,
    }
