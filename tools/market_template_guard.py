#!/usr/bin/env python3
"""Zero-drift sync, static security guard, and offline E2E verifier for templates/market-template/."""

from __future__ import annotations

import json
from pathlib import Path
import re
import shutil
import stat
import sys
import tempfile
from typing import Any

from tools import plugin_ctl as ctl

TEMPLATE_REL = "templates/market-template"

SYNCED_FILES = (
    ("LICENSE", "LICENSE"),
    ("tools/inspect_plugin_permissions.py", "tools/inspect_plugin_permissions.py"),
    ("tools/upstream_watch.py", "tools/upstream_watch.py"),
    ("tools/ai_triage_guard.py", "tools/ai_triage_guard.py"),
    ("tools/ledgersign/go.mod", "tools/ledgersign/go.mod"),
    ("tools/ledgersign/main.go", "tools/ledgersign/main.go"),
)

REQUIRED_TEMPLATE_FILES = (
    ".github/workflows/workshop-build.yml",
    ".github/workflows/pr-security-gate.yml",
    ".github/workflows/ai-issue-triage.yml",
    ".github/workflows/upstream-watch.yml",
    ".github/workflows/release-custom-market.yml",
    "plugins/example/hello-tool/manifest.json",
    "plugins/example/hello-tool/plugin.meta.json",
    "plugins/example/hello-tool/go.mod",
    "plugins/example/hello-tool/go.sum",
    "plugins/example/hello-tool/main.go",
    "plugins/example/hello-tool/main_test.go",
    "plugins/example/hello-tool/vectors.json",
    "plugins/example/hello-tool/README.md",
    "plugins/example/hello-tool/CHANGELOG.md",
    "specs/README.md",
    "specs/example-spec.ir.json",
    "sdk/sdk-locks.json",
    "tools/custom_market_ctl.py",
    "tools/inspect_plugin_permissions.py",
    "tools/upstream_watch.py",
    "tools/ai_triage_guard.py",
    "tools/ledgersign/go.mod",
    "tools/ledgersign/main.go",
    "tools/sync-manifest.json",
    "market.json",
    "public-key.json",
    "LICENSE",
    "README.md",
)

FORBIDDEN_UNTRUSTED_PATTERNS = (
    (re.compile(r"ABOARD_CUSTOM_MARKET_SIGNING_KEY|ABOARD_RELEASE_SIGNING_KEY|SIGNING_KEY", re.IGNORECASE), "signing key reference forbidden in untrusted workflow"),
    (re.compile(r"\bpull_request_target\b"), "pull_request_target trigger forbidden"),
    (re.compile(r"\bgh\s+pr\s+merge\b|\bauto-merge\b", re.IGNORECASE), "auto-merge forbidden in untrusted workflow"),
    (re.compile(r"\bcustom-market-release\b|\brelease-signing\b"), "protected release environment forbidden in untrusted workflow"),
    (re.compile(r"\$\{\{\s*github\.event\.(?:issue|comment|pull_request)\.(?:title|body)\s*\}\}"), "direct shell interpolation of untrusted issue/PR text forbidden"),
)


def _load_yaml_doc(path: Path) -> dict[str, Any]:
    raw = path.read_text(encoding="utf-8")
    try:
        import yaml  # type: ignore[import-untyped]
    except ImportError as exc:  # pragma: no cover
        raise ctl.GuardError("PyYAML is required to parse market-template workflow YAML files") from exc
    try:
        doc = yaml.safe_load(raw)
    except Exception as exc:
        raise ctl.GuardError(f"invalid YAML syntax in {path.name}: {exc}") from exc
    ctl.require(isinstance(doc, dict), f"{path.name}: workflow root must be a YAML mapping")
    return doc


def _workflow_triggers(doc: dict[str, Any]) -> dict[str, Any]:
    # PyYAML 1.1 loads bare `on:` as boolean True.
    triggers = doc.get("on")
    if triggers is None and True in doc:
        triggers = doc[True]
    if isinstance(triggers, str):
        return {triggers: {}}
    if isinstance(triggers, list):
        return {str(k): {} for k in triggers}
    ctl.require(isinstance(triggers, dict), "workflow must declare a valid 'on' trigger block")
    return {str(k): v for k, v in triggers.items()}


def _render_template_sdk_locks(sdks: dict[str, dict]) -> dict[str, Any]:
    out_sdks: dict[str, dict[str, Any]] = {}
    for key, item in sdks.items():
        out_sdks[key] = {
            "module": item["module"],
            "version": item["version"],
            "archive": item["archive"],
            "sha256": item["sha256"],
            "size": item["size"],
        }
    return {
        "version": 1,
        "sourceRepo": "github.com/abworks-dev/aboard-plugins",
        "sdks": out_sdks,
    }


def sync_market_template(repo_root: Path = ctl.REPO_ROOT) -> dict[str, Any]:
    """Deterministically sync shared files & SDK locks into templates/market-template/."""
    sdks = ctl.load_sdk_locks(repo_root)
    tpl_root = repo_root / TEMPLATE_REL
    ctl.require(tpl_root.is_dir(), f"missing template directory {TEMPLATE_REL}")

    manifest_files: dict[str, str] = {}
    for src_rel, dst_rel in SYNCED_FILES:
        src_path = repo_root / src_rel
        dst_path = tpl_root / dst_rel
        ctl.check_regular_file(src_path, repo_root)
        raw = src_path.read_bytes()
        dst_path.parent.mkdir(parents=True, exist_ok=True)
        dst_path.write_bytes(raw)
        manifest_files[dst_rel] = ctl.sha256_bytes(raw)

    sdk_doc = _render_template_sdk_locks(sdks)
    sdk_bytes = ctl.format_json(sdk_doc).encode("utf-8")
    sdk_dst = tpl_root / "sdk/sdk-locks.json"
    sdk_dst.parent.mkdir(parents=True, exist_ok=True)
    sdk_dst.write_bytes(sdk_bytes)
    manifest_files["sdk/sdk-locks.json"] = ctl.sha256_bytes(sdk_bytes)

    sync_manifest = {
        "schemaVersion": "aboard.market-template-sync/1",
        "platformSdk": sdks["platform"]["version"],
        "syncedFiles": manifest_files,
    }
    sync_path = tpl_root / "tools/sync-manifest.json"
    sync_path.parent.mkdir(parents=True, exist_ok=True)
    sync_path.write_text(ctl.format_json(sync_manifest), encoding="utf-8", newline="\n")
    return sync_manifest


def validate_market_template_workflows(tpl_root: Path) -> None:
    """Enforce strict two-tier CI signing-key isolation and anti-spoof invariants across all 3 workflows."""
    wf_dir = tpl_root / ".github/workflows"
    ctl.require(wf_dir.is_dir(), "market-template missing .github/workflows/")

    # 1. Untrusted build workflow: workshop-build.yml
    wb_path = wf_dir / "workshop-build.yml"
    wb_raw = wb_path.read_text(encoding="utf-8")
    wb_doc = _load_yaml_doc(wb_path)
    wb_triggers = _workflow_triggers(wb_doc)
    ctl.require(set(wb_triggers.keys()) == {"workflow_dispatch"}, f"workshop-build.yml must trigger ONLY on workflow_dispatch; got {sorted(wb_triggers)}")
    for rx, reason in FORBIDDEN_UNTRUSTED_PATTERNS:
        ctl.require(rx.search(wb_raw) is None, f"workshop-build.yml security violation: {reason}")
    wb_perms = wb_doc.get("permissions") or {}
    ctl.require("id-token" not in wb_perms and "attestations" not in wb_perms, "workshop-build.yml must not request signing/attestation permissions")
    ctl.require("validate-spec" in wb_raw and "permission-diff" in wb_raw and "gh pr create" in wb_raw, "workshop-build.yml missing required validate-spec / permission-diff / gh pr create steps")
    ctl.require("check-protected-paths" in wb_raw, "workshop-build.yml must verify protected paths before committing")
    for job in (wb_doc.get("jobs") or {}).values():
        ctl.require("environment" not in (job or {}), "workshop-build.yml jobs must not bind any protected signing environment")

    # 2. Untrusted PR security gate: pr-security-gate.yml
    pr_path = wf_dir / "pr-security-gate.yml"
    pr_raw = pr_path.read_text(encoding="utf-8")
    pr_doc = _load_yaml_doc(pr_path)
    pr_triggers = _workflow_triggers(pr_doc)
    ctl.require(set(pr_triggers.keys()) == {"pull_request"}, f"pr-security-gate.yml must trigger ONLY on pull_request; got {sorted(pr_triggers)}")
    for rx, reason in FORBIDDEN_UNTRUSTED_PATTERNS:
        ctl.require(rx.search(pr_raw) is None, f"pr-security-gate.yml security violation: {reason}")
    pr_perms = pr_doc.get("permissions") or {}
    ctl.require("id-token" not in pr_perms and "attestations" not in pr_perms, "pr-security-gate.yml must not request signing/attestation permissions")
    for required_tok in ("check-protected-paths", "check-plugins", "build-plugins", "audit-plugin", "permission-diff", "govulncheck"):
        ctl.require(required_tok in pr_raw, f"pr-security-gate.yml missing required security gate token {required_tok!r}")
    for job in (pr_doc.get("jobs") or {}).values():
        ctl.require("environment" not in (job or {}), "pr-security-gate.yml jobs must not bind any protected signing environment")

    # 3. Untrusted AI issue triage workflow: ai-issue-triage.yml
    triage_path = wf_dir / "ai-issue-triage.yml"
    triage_raw = triage_path.read_text(encoding="utf-8")
    triage_doc = _load_yaml_doc(triage_path)
    triage_triggers = _workflow_triggers(triage_doc)
    ctl.require(set(triage_triggers.keys()) == {"issues"}, f"ai-issue-triage.yml must trigger ONLY on issues; got {sorted(triage_triggers)}")
    for rx, reason in FORBIDDEN_UNTRUSTED_PATTERNS:
        ctl.require(rx.search(triage_raw) is None, f"ai-issue-triage.yml security violation: {reason}")
    triage_perms = triage_doc.get("permissions") or {}
    ctl.require("id-token" not in triage_perms and "attestations" not in triage_perms, "ai-issue-triage.yml must not request signing/attestation permissions")
    for required_tok in ("ai_triage_guard.py sanitize-issue", "ai-fix-approved", "check-gate", "check-protected-paths", "GITHUB_EVENT_PATH"):
        ctl.require(required_tok in triage_raw, f"ai-issue-triage.yml missing required guard token {required_tok!r}")
    for job in (triage_doc.get("jobs") or {}).values():
        ctl.require("environment" not in (job or {}), "ai-issue-triage.yml jobs must not bind any protected signing environment")

    # 4. Untrusted upstream watch workflow: upstream-watch.yml
    uw_path = wf_dir / "upstream-watch.yml"
    uw_raw = uw_path.read_text(encoding="utf-8")
    uw_doc = _load_yaml_doc(uw_path)
    uw_triggers = _workflow_triggers(uw_doc)
    ctl.require(set(uw_triggers.keys()) == {"schedule", "workflow_dispatch"}, f"upstream-watch.yml must trigger ONLY on schedule + workflow_dispatch; got {sorted(uw_triggers)}")
    for rx, reason in FORBIDDEN_UNTRUSTED_PATTERNS:
        ctl.require(rx.search(uw_raw) is None, f"upstream-watch.yml security violation: {reason}")
    uw_perms = uw_doc.get("permissions") or {}
    ctl.require("id-token" not in uw_perms and "attestations" not in uw_perms, "upstream-watch.yml must not request signing/attestation permissions")
    ctl.require("upstream_watch.py" in uw_raw, "upstream-watch.yml must invoke tools/upstream_watch.py")
    for job in (uw_doc.get("jobs") or {}).values():
        ctl.require("environment" not in (job or {}), "upstream-watch.yml jobs must not bind any protected signing environment")

    # 5. Protected signing release workflow: release-custom-market.yml
    rel_path = wf_dir / "release-custom-market.yml"
    rel_raw = rel_path.read_text(encoding="utf-8")
    rel_doc = _load_yaml_doc(rel_path)
    rel_triggers = _workflow_triggers(rel_doc)
    ctl.require(
        set(rel_triggers.keys()) <= {"push", "workflow_dispatch"} and "push" in rel_triggers,
        f"release-custom-market.yml must trigger ONLY on push (main) / workflow_dispatch; got {sorted(rel_triggers)}",
    )
    push_cfg = rel_triggers.get("push") or {}
    ctl.require(push_cfg.get("branches") == ["main"], "release-custom-market.yml push trigger must be restricted strictly to branches: [main]")
    ctl.require("pull_request_target" not in rel_raw and "pull_request" not in rel_triggers, "release-custom-market.yml must never trigger on pull_request(_target)")
    ctl.require(re.search(r"\bgh\s+pr\s+merge\b", rel_raw) is None, "release-custom-market.yml must not auto-merge PRs")

    rel_perms = rel_doc.get("permissions") or {}
    ctl.require(
        rel_perms.get("contents") == "write" and rel_perms.get("id-token") == "write" and rel_perms.get("attestations") == "write",
        "release-custom-market.yml must declare contents/id-token/attestations write permissions for SLSA L3 & release",
    )
    jobs = rel_doc.get("jobs") or {}
    ctl.require(len(jobs) == 1, "release-custom-market.yml must have exactly 1 protected release job")
    rel_job = next(iter(jobs.values()))
    ctl.require(
        rel_job.get("environment") == "custom-market-release",
        f"release-custom-market.yml job must require environment: custom-market-release; got {rel_job.get('environment')!r}",
    )
    steps = rel_job.get("steps") or []
    ctl.require(
        any(isinstance(s, dict) and s.get("if") == "always()" and "custom-market.ed25519.key" in str(s.get("run", "")) for s in steps),
        "release-custom-market.yml must include an `if: always()` temporary signing key cleanup step",
    )
    for required_tok in (
        "secrets.ABOARD_CUSTOM_MARKET_SIGNING_KEY",
        "set +x",
        "umask 077",
        "trap ",
        "-domain custom-market",
        "verify-market",
        "actions/attest-build-provenance@v2",
        "gh release create",
    ):
        ctl.require(required_tok in rel_raw, f"release-custom-market.yml missing required security/signing step token {required_tok!r}")


def validate_market_template(repo_root: Path = ctl.REPO_ROOT) -> dict[str, Any]:
    """Run all static, workflow-isolation, anti-spoof, and zero-drift guards on templates/market-template/."""
    from tools import workshop_scaffold

    sdks = ctl.load_sdk_locks(repo_root)
    tpl_root = repo_root / TEMPLATE_REL
    ctl.require(tpl_root.is_dir(), f"missing {TEMPLATE_REL}")

    for item in tpl_root.rglob("*"):
        info = item.lstat()
        is_reparse = bool(getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))
        ctl.require(not stat.S_ISLNK(info.st_mode) and not is_reparse, f"symlink/reparse point forbidden in {TEMPLATE_REL}: {item}")

    for rel in REQUIRED_TEMPLATE_FILES:
        ctl.check_regular_file(tpl_root / rel, repo_root)

    # 1. Workflows security isolation
    validate_market_template_workflows(tpl_root)

    # 2. Zero-drift synced files
    sync_doc = ctl.read_json(tpl_root / "tools/sync-manifest.json")
    ctl.require(
        isinstance(sync_doc, dict)
        and sync_doc.get("schemaVersion") == "aboard.market-template-sync/1"
        and sync_doc.get("platformSdk") == sdks["platform"]["version"],
        "templates/market-template/tools/sync-manifest.json drifted; run `python -B tools/plugin_ctl.py sync-market-template`",
    )
    synced_map = sync_doc.get("syncedFiles") or {}
    for src_rel, dst_rel in SYNCED_FILES:
        expected_bytes = (repo_root / src_rel).read_bytes()
        actual_bytes = (tpl_root / dst_rel).read_bytes()
        ctl.require(
            actual_bytes == expected_bytes and synced_map.get(dst_rel) == ctl.sha256_bytes(expected_bytes),
            f"{TEMPLATE_REL}/{dst_rel} drifted from {src_rel}; run `python -B tools/plugin_ctl.py sync-market-template`",
        )
    expected_sdk_bytes = ctl.format_json(_render_template_sdk_locks(sdks)).encode("utf-8")
    actual_sdk_bytes = (tpl_root / "sdk/sdk-locks.json").read_bytes()
    ctl.require(
        actual_sdk_bytes == expected_sdk_bytes and synced_map.get("sdk/sdk-locks.json") == ctl.sha256_bytes(expected_sdk_bytes),
        f"{TEMPLATE_REL}/sdk/sdk-locks.json drifted from sdk/sdk-locks.json; run `python -B tools/plugin_ctl.py sync-market-template`",
    )

    # 3. Validate template market.json, public-key.json, example-spec.ir.json, and hello-tool plugin
    market_raw = (tpl_root / "market.json").read_bytes()
    market_doc = ctl.validate_custom_market_document(market_raw)
    ctl.require(len(market_doc["items"]) >= 1, "market-template market.json must declare at least 1 starter item")
    first_item = market_doc["items"][0]
    ctl.require(
        set(first_item["platforms"]) == set(ctl.PLATFORMS) and set(first_item["archives"].keys()) == set(ctl.PLATFORMS),
        "market-template market.json must list all 5 platforms incl. linux-arm64 in both platforms[] and archives{}",
    )

    pub_doc = ctl.read_json(tpl_root / "public-key.json")
    ctl.require(
        isinstance(pub_doc, dict)
        and set(pub_doc.keys()) == {"version", "keys"}
        and pub_doc.get("version") == 1
        and isinstance(pub_doc.get("keys"), list)
        and len(pub_doc["keys"]) >= 1
        and "privateKey" not in json.dumps(pub_doc),
        "market-template public-key.json must match strict ledgersign rootKeysFile schema ({version: 1, keys: [...]}) with zero privateKey material",
    )
    allowed_key_fields = {"keyId", "algorithm", "publicKey", "status", "createdAt"}
    for key_entry in pub_doc["keys"]:
        ctl.require(
            isinstance(key_entry, dict)
            and set(key_entry.keys()) == allowed_key_fields
            and key_entry.get("algorithm") == "ed25519",
            f"market-template public-key.json key entry must match strict rootKeyRecord schema {sorted(allowed_key_fields)}",
        )

    spec_info = workshop_scaffold.load_and_validate_plugin_spec(tpl_root / "specs/example-spec.ir.json")
    ctl.require(not spec_info["id"].startswith("aboard."), "market-template example-spec.ir.json cannot use reserved aboard.* namespace")

    hello_manifest = ctl.read_json(tpl_root / "plugins/example/hello-tool/manifest.json")
    ctl.require(
        isinstance(hello_manifest, dict)
        and hello_manifest.get("id") == "example.hello.tool"
        and hello_manifest.get("publisher") == "example",
        "market-template hello-tool manifest must use non-official example.hello.tool identity",
    )

    return {
        "templateRoot": str(tpl_root),
        "workflowsVerified": 5,
        "syncedFiles": len(synced_map),
        "platformSdk": sdks["platform"]["version"],
    }


def validate_official_governance_workflows(repo_root: Path = ctl.REPO_ROOT) -> dict[str, Any]:
    """Verify official aboard-plugins .github/workflows/ enforce Phase 3 signing isolation and PR security gates."""
    wf_dir = repo_root / ".github/workflows"
    ctl.require(wf_dir.is_dir(), "missing official .github/workflows/")

    # 1. Official ai-issue-triage.yml (untrusted)
    triage_path = wf_dir / "ai-issue-triage.yml"
    ctl.check_regular_file(triage_path, repo_root)
    triage_raw = triage_path.read_text(encoding="utf-8")
    triage_doc = _load_yaml_doc(triage_path)
    ctl.require(set(_workflow_triggers(triage_doc).keys()) == {"issues"}, "official ai-issue-triage.yml must trigger ONLY on issues")
    for rx, reason in FORBIDDEN_UNTRUSTED_PATTERNS:
        ctl.require(rx.search(triage_raw) is None, f"official ai-issue-triage.yml security violation: {reason}")
    for req_tok in ("ai_triage_guard.py sanitize-issue", "ai-fix-approved", "check-gate", "check-protected-paths", "GITHUB_EVENT_PATH"):
        ctl.require(req_tok in triage_raw, f"official ai-issue-triage.yml missing {req_tok!r}")
    for job in (triage_doc.get("jobs") or {}).values():
        ctl.require("environment" not in (job or {}), "official ai-issue-triage.yml must not bind protected environment")

    # 2. Official upstream-watch.yml (untrusted)
    uw_path = wf_dir / "upstream-watch.yml"
    ctl.check_regular_file(uw_path, repo_root)
    uw_raw = uw_path.read_text(encoding="utf-8")
    uw_doc = _load_yaml_doc(uw_path)
    ctl.require(set(_workflow_triggers(uw_doc).keys()) == {"schedule", "workflow_dispatch"}, "official upstream-watch.yml must trigger ONLY on schedule + workflow_dispatch")
    for rx, reason in FORBIDDEN_UNTRUSTED_PATTERNS:
        ctl.require(rx.search(uw_raw) is None, f"official upstream-watch.yml security violation: {reason}")
    ctl.require("upstream_watch.py" in uw_raw, "official upstream-watch.yml must invoke tools/upstream_watch.py")
    for job in (uw_doc.get("jobs") or {}).values():
        ctl.require("environment" not in (job or {}), "official upstream-watch.yml must not bind protected environment")

    # 3. Official check.yml (untrusted PR gate)
    check_path = wf_dir / "check.yml"
    ctl.check_regular_file(check_path, repo_root)
    check_raw = check_path.read_text(encoding="utf-8")
    _load_yaml_doc(check_path)
    for rx, reason in FORBIDDEN_UNTRUSTED_PATTERNS:
        ctl.require(rx.search(check_raw) is None, f"official check.yml security violation: {reason}")
    for req_tok in (
        "check --verify-skill",
        "check-market-template",
        "check-upstream-watch",
        "ai_triage_guard.py check-protected-paths",
        "inspect_plugin_permissions.py",
        "--schema-compat",
    ):
        ctl.require(req_tok in check_raw, f"official check.yml missing required governance check {req_tok!r}")

    # 4. Official sign-and-release.yml (protected signing zone)
    sign_path = wf_dir / "sign-and-release.yml"
    ctl.check_regular_file(sign_path, repo_root)
    sign_raw = sign_path.read_text(encoding="utf-8")
    sign_doc = _load_yaml_doc(sign_path)
    ctl.require(set(_workflow_triggers(sign_doc).keys()) == {"workflow_dispatch"}, "official sign-and-release.yml must trigger ONLY on workflow_dispatch")
    ctl.require("pull_request_target" not in sign_raw, "official sign-and-release.yml must never use pull_request_target")
    sign_jobs = sign_doc.get("jobs") or {}
    sign_job = sign_jobs.get("build-sign-and-release") or {}
    ctl.require(
        sign_job.get("environment") == "release-signing",
        f"official sign-and-release.yml must require environment: release-signing; got {sign_job.get('environment')!r}",
    )

    return {"officialWorkflowsVerified": 4}


def test_market_template_e2e(repo_root: Path = ctl.REPO_ROOT, *, go_bin: str = "go") -> dict[str, Any]:
    """Full standalone temp-copy offline E2E verification of templates/market-template/."""
    from tools import plugin_scaffold, workshop_scaffold

    summary = validate_market_template(repo_root)
    resolved_go = shutil.which(go_bin)
    ctl.require(resolved_go is not None, f"Go executable not found: {go_bin}")

    logs_dir = repo_root / ".data/logs"
    logs_dir.mkdir(parents=True, exist_ok=True)

    with tempfile.TemporaryDirectory(prefix=".market-template-e2e-", dir=logs_dir) as tmp:
        work = Path(tmp)
        standalone = work / "cloned-market-repo"
        shutil.copytree(repo_root / TEMPLATE_REL, standalone)
        ctl_script = standalone / "tools/custom_market_ctl.py"
        sdk_dir = (repo_root / "sdk").resolve()
        env = dict(__import__("os").environ)

        # 1. Protected path lock (positive & negative) + anti-spoof plugin check
        ctl.run_cmd([sys.executable, "-B", ctl_script, "check-plugins"], standalone, env)
        ctl.run_cmd([sys.executable, "-B", ctl_script, "check-protected-paths", "--paths", "plugins/example/hello-tool/main.go", "specs/example-spec.ir.json"], standalone, env)
        for bad_path in (".github/workflows/release-custom-market.yml", "tools/custom_market_ctl.py", "sdk/sdk-locks.json", "public-key.json", "LICENSE"):
            res = __import__("subprocess").run(
                [sys.executable, "-B", str(ctl_script), "check-protected-paths", "--paths", bad_path],
                cwd=str(standalone),
                capture_output=True,
                text=True,
            )
            ctl.require(res.returncode != 0, f"check-protected-paths failed to reject protected path {bad_path!r}")

        # 2. Offline 5-platform build of plugins/example/hello-tool + generate 5-platform market.json
        dist_dir = work / "dist-5plat"
        gen_market = work / "generated-market.json"
        ctl.run_cmd(
            [
                sys.executable,
                "-B",
                ctl_script,
                "build-plugins",
                "--all",
                "--platforms",
                "all",
                "--out",
                dist_dir,
                "--sdk-cache",
                sdk_dir,
                "--release-base-url",
                "https://github.com/acme-team/aboard-plugin-market/releases/download/v1.0.0",
                "--write-market",
                gen_market,
                "--go",
                resolved_go,
            ],
            standalone,
            env,
            timeout=300,
        )
        gen_doc = ctl.validate_custom_market_document(gen_market.read_bytes())
        ctl.require(
            set(gen_doc["items"][0]["platforms"]) == set(ctl.PLATFORMS)
            and set(gen_doc["items"][0]["archives"].keys()) == set(ctl.PLATFORMS),
            "generated custom market must contain all 5 platforms in platforms[] and archives{}",
        )

        # 3. Ephemeral Ed25519 keygen + sign (-domain custom-market) with BOTH JSON keyfile AND raw base64 32-byte seed
        # (matching Host github_bootstrap.go sealed secret format) + verify against populated template public-key.json!
        priv_path = work / "ephemeral-priv.json"
        pub_path = work / "ephemeral-pub.json"
        sig_path = work / "generated-market.json.sig"
        raw_seed_path = work / "ephemeral-raw-seed.b64"
        raw_sig_path = work / "generated-market-raw-seed.sig"
        go_env = ctl.isolated_go_env(work / "ledgersign-cache", goproxy="off")
        ledgersign_dir = standalone / "tools/ledgersign"
        ctl.run_cmd(
            [resolved_go, "run", "-mod=readonly", ".", "keygen", "-key-id", "ephemeral-test-2026", "-out-private", priv_path, "-out-public", pub_path],
            ledgersign_dir,
            go_env,
        )
        priv_doc = json.loads(priv_path.read_text(encoding="utf-8"))
        pub_b64 = json.loads(pub_path.read_text(encoding="utf-8"))["keys"][0]["publicKey"]
        # Extract the 32-byte Ed25519 seed (first 32 bytes of 64-byte Go Ed25519 privateKey) and base64-encode it,
        # matching Host pluginworkshop/github_bootstrap.go exactly.
        import base64 as _b64
        raw_priv_bytes = _b64.b64decode(priv_doc["privateKey"])
        ctl.require(len(raw_priv_bytes) == 64, "expected 64-byte Ed25519 private key from keygen")
        raw_seed_path.write_text(_b64.b64encode(raw_priv_bytes[:32]).decode("ascii") + "\n", encoding="ascii")

        # Populate the actual template public-key.json in place (only replacing publicKey & status -> active)
        tpl_pub_path = standalone / "public-key.json"
        tpl_pub_doc = json.loads(tpl_pub_path.read_text(encoding="utf-8"))
        tpl_pub_doc["keys"][0]["publicKey"] = pub_b64
        tpl_pub_doc["keys"][0]["status"] = "active"
        tpl_pub_path.write_text(ctl.format_json(tpl_pub_doc), encoding="utf-8", newline="\n")

        # Sign via JSON keyfile AND via raw base64 32-byte seed file
        ctl.run_cmd(
            [resolved_go, "run", "-mod=readonly", ".", "sign", "-domain", "custom-market", "-market", gen_market, "-private-key-file", priv_path, "-out", sig_path],
            ledgersign_dir,
            go_env,
        )
        ctl.run_cmd(
            [resolved_go, "run", "-mod=readonly", ".", "sign", "-domain", "custom-market", "-market", gen_market, "-private-key-file", raw_seed_path, "-out", raw_sig_path],
            ledgersign_dir,
            go_env,
        )
        ctl.require(sig_path.read_bytes() == raw_sig_path.read_bytes(), "raw base64 32-byte seed signature must match JSON keyfile signature byte-for-byte")

        # Verify against the populated template public-key.json (strict rootKeysFile) AND --pub-key
        ctl.run_cmd(
            [sys.executable, "-B", ctl_script, "verify-market", "--market", gen_market, "--sig", raw_sig_path, "--keys", tpl_pub_path, "--go", resolved_go],
            standalone,
            env,
        )
        v_info = ctl.verify_custom_market_signature(gen_market, raw_sig_path, pub_key_b64=pub_b64, go_bin=resolved_go)
        ctl.require(v_info["verified"] is True, "plugin_ctl.verify_custom_market_signature failed on template market")

        # Negative: tampered market.json must fail signature verification
        tampered = work / "tampered-market.json"
        t_doc = json.loads(gen_market.read_text(encoding="utf-8"))
        t_doc["items"][0]["version"] = "1.0.1"
        tampered.write_text(ctl.format_json(t_doc), encoding="utf-8", newline="\n")
        try:
            ctl.verify_custom_market_signature(tampered, raw_sig_path, pub_key_b64=pub_b64, go_bin=resolved_go)
        except ctl.GuardError:
            pass
        else:
            raise ctl.GuardError("tampered custom market.json unexpectedly passed signature verification")

        # Negative: aboard.* spoofing must be rejected
        spoof_doc = json.loads(gen_market.read_text(encoding="utf-8"))
        spoof_doc["items"][0]["id"] = "aboard.spoofed.hello"
        try:
            ctl.validate_custom_market_document(ctl.format_json(spoof_doc).encode("utf-8"))
        except ctl.GuardError:
            pass
        else:
            raise ctl.GuardError("aboard.* spoofing unexpectedly passed custom market validation")

        # 4. Scaffold + offline build specs/example-spec.ir.json in temp dir
        scaf_dir = work / "scaffolded-example"
        scaf_dist = work / "scaffolded-dist"
        scaf_res = workshop_scaffold.scaffold_from_plugin_spec(standalone / "specs/example-spec.ir.json", scaf_dir, repo_root=repo_root)
        host_plat = ctl._detect_host_platform()
        dev_res = plugin_scaffold.build_local_plugin(scaf_dir, host_plat, scaf_dist, go_bin=resolved_go, repo_root=repo_root)
        ctl.require(dev_res["vectorTestPassed"] is True, "scaffolded example-spec.ir.json failed vector test")

        # 5. Permission diff report execution inside standalone template
        md_out = work / "perm-diff.md"
        c1_out = work / "perm-diff.contract-v1.json"
        ctl.run_cmd(
            [sys.executable, "-B", ctl_script, "permission-diff", "--all", "--markdown-out", md_out, "--contract-out", c1_out],
            standalone,
            env,
        )
        ctl.require(md_out.is_file() and c1_out.is_file(), "standalone permission-diff failed to emit outputs")

    return {
        **summary,
        "builtPlatforms": list(ctl.PLATFORMS),
        "scaffoldedSpecId": scaf_res["id"],
        "ephemeralVerifyPassed": True,
    }
