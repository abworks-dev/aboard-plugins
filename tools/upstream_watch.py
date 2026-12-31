#!/usr/bin/env python3
"""Deterministic Upstream Watch scanner for Aboard official and custom plugin repos.

Scans plugins/<domain>/<slug>/plugin.meta.json#upstreamWatch, compares pinned
upstream version & license baselines against an observed snapshot (offline JSON
for deterministic CI/tests), classifies drift severity, and emits tracking
Issue / draft upgrade PR payloads. Never auto-merges or touches signing keys.
"""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import json
from pathlib import Path
import re
import sys
from typing import Any

SCHEMA_VERSION = "aboard.upstream-watch-report/1"
SEMVER_RE = re.compile(r"^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:[-+].*)?$")

RESTRICTIVE_LICENSE_TOKENS = (
    "gpl",
    "agpl",
    "lgpl",
    "sspl",
    "bsl",
    "sustainable-use",
    "commons-clause",
    "proprietary",
)


class UpstreamWatchError(RuntimeError):
    """Raised on malformed upstream watch configuration or snapshot input."""


def _parse_semver(ver: str) -> tuple[int, int, int] | None:
    m = SEMVER_RE.fullmatch(ver.strip())
    if m is None:
        return None
    return (int(m.group(1)), int(m.group(2)), int(m.group(3)))


def _is_restrictive_license(lic: str) -> bool:
    low = lic.strip().lower()
    return any(tok in low for tok in RESTRICTIVE_LICENSE_TOKENS)


def discover_watched_plugins(repo_root: Path) -> list[dict[str, Any]]:
    plugins_dir = repo_root / "plugins"
    if not plugins_dir.is_dir():
        return []
    entries: list[dict[str, Any]] = []
    for domain_dir in sorted(plugins_dir.iterdir()):
        if not domain_dir.is_dir() or domain_dir.name.startswith("."):
            continue
        for slug_dir in sorted(domain_dir.iterdir()):
            if not slug_dir.is_dir() or slug_dir.name.startswith("."):
                continue
            meta_path = slug_dir / "plugin.meta.json"
            manifest_path = slug_dir / "manifest.json"
            if not meta_path.is_file() or not manifest_path.is_file():
                continue
            meta = json.loads(meta_path.read_text(encoding="utf-8"))
            manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
            uw = meta.get("upstreamWatch")
            if not isinstance(uw, dict):
                continue
            if uw.get("watchEnabled") is False:
                continue
            entries.append(
                {
                    "pluginId": str(manifest.get("id", "")).strip(),
                    "pluginVersion": str(manifest.get("version", "")).strip(),
                    "pluginLicense": str(manifest.get("license", "")).strip(),
                    "relDir": slug_dir.relative_to(repo_root).as_posix(),
                    "sourceUrl": str(uw.get("sourceUrl", "")).strip(),
                    "upstreamLicense": str(uw.get("upstreamLicense", "")).strip(),
                    "pinnedVersion": str(uw.get("pinnedVersion", "")).strip(),
                    "schedule": str(uw.get("schedule", "weekly")).strip(),
                    "apiSpecRef": str(uw.get("apiSpecRef", "")).strip(),
                }
            )
    entries.sort(key=lambda e: e["pluginId"])
    return entries


def classify_drift(entry: dict[str, Any], observed: dict[str, Any] | None) -> dict[str, Any]:
    """Compare one watched plugin baseline against an observed upstream snapshot record."""
    pinned_ver = entry["pinnedVersion"]
    pinned_lic = entry["upstreamLicense"]
    if observed is None:
        return {
            **entry,
            "observedVersion": pinned_ver,
            "observedLicense": pinned_lic,
            "driftStatus": "up_to_date",
            "breakingApiChanges": [],
            "licenseEscalated": False,
            "requiresHumanReview": False,
            "draftUpgradePr": None,
            "trackingIssue": None,
        }

    obs_ver = str(observed.get("latestVersion") or pinned_ver).strip()
    obs_lic = str(observed.get("upstreamLicense") or pinned_lic).strip()
    breaking_changes = [str(x).strip() for x in (observed.get("breakingApiChanges") or []) if str(x).strip()]
    release_notes = str(observed.get("releaseSummary") or "").strip()[:1024]

    license_changed = bool(obs_lic and pinned_lic and obs_lic.lower() != pinned_lic.lower())
    license_escalated = license_changed and _is_restrictive_license(obs_lic)

    drift_status = "up_to_date"
    if license_changed:
        drift_status = "license_changed"
    elif breaking_changes:
        drift_status = "major_or_breaking"
    elif obs_ver != pinned_ver:
        p_sv = _parse_semver(pinned_ver)
        o_sv = _parse_semver(obs_ver)
        if p_sv is not None and o_sv is not None:
            if o_sv[0] > p_sv[0]:
                drift_status = "major_or_breaking"
            elif o_sv != p_sv:
                drift_status = "minor_drift"
        else:
            drift_status = "minor_drift"

    requires_human = drift_status != "up_to_date"
    pid = entry["pluginId"]
    safe_branch_token = re.sub(r"[^a-z0-9-]+", "-", f"{pid}-{obs_ver}".lower()).strip("-")[:64]
    draft_pr: dict[str, Any] | None = None
    tracking_issue: dict[str, Any] | None = None

    if requires_human:
        issue_title = f"[Upstream Watch] {pid}: {drift_status} ({pinned_ver} -> {obs_ver})"
        issue_lines = [
            f"### Upstream Baseline Drift Detected for `{pid}`",
            "",
            f"- **Plugin Path**: `{entry['relDir']}`",
            f"- **Upstream Repo**: {entry['sourceUrl']}",
            f"- **Drift Status**: `{drift_status}`",
            f"- **Pinned -> Observed Version**: `{pinned_ver}` -> `{obs_ver}`",
            f"- **Pinned -> Observed Upstream License**: `{pinned_lic}` -> `{obs_lic}`",
            "- **Automation Policy**: Draft PR / Issue only. Human maintainer review & merge required; signing keys are never accessible in watch workflows.",
        ]
        if breaking_changes:
            issue_lines.append("")
            issue_lines.append("#### Observed Breaking API Changes")
            for bc in breaking_changes:
                issue_lines.append(f"- {bc}")
        if release_notes:
            issue_lines.append("")
            issue_lines.append(f"#### Release Notes Summary\n{release_notes}")
        tracking_issue = {
            "title": issue_title,
            "labels": ["upstream-watch", f"drift:{drift_status}"],
            "body": "\n".join(issue_lines) + "\n",
        }
        draft_pr = {
            "draft": True,
            "autoMerge": False,
            "branchName": f"upstream-watch/{safe_branch_token}",
            "title": f"chore(upstream): track {pid} {pinned_ver} -> {obs_ver} ({drift_status})",
            "allowedWritePaths": [entry["relDir"]],
            "body": (
                f"Automated draft upgrade tracking PR for `{pid}`.\n\n"
                f"- Drift status: `{drift_status}`\n"
                f"- Pinned baseline: `{pinned_ver}` (`{pinned_lic}`)\n"
                f"- Observed upstream: `{obs_ver}` (`{obs_lic}`)\n"
                f"- **Human Maintainer Gate**: Review clean-room license compliance, `testkit`, and Permission Diff before merging.\n"
            ),
        }

    return {
        **entry,
        "observedVersion": obs_ver,
        "observedLicense": obs_lic,
        "driftStatus": drift_status,
        "breakingApiChanges": breaking_changes,
        "licenseEscalated": license_escalated,
        "requiresHumanReview": requires_human,
        "draftUpgradePr": draft_pr,
        "trackingIssue": tracking_issue,
    }


def scan_upstream_watch(
    repo_root: Path,
    *,
    snapshot_path: Path | None = None,
) -> dict[str, Any]:
    """Scan all watched plugins in repo_root and compare against optional offline snapshot JSON."""
    watched = discover_watched_plugins(repo_root)
    snapshot_by_plugin: dict[str, dict[str, Any]] = {}
    snapshot_by_url: dict[str, dict[str, Any]] = {}
    if snapshot_path is not None:
        if not snapshot_path.is_file():
            raise UpstreamWatchError(f"snapshot file not found: {snapshot_path}")
        raw_snap = json.loads(snapshot_path.read_text(encoding="utf-8"))
        if not isinstance(raw_snap, dict):
            raise UpstreamWatchError("upstream snapshot JSON must be an object")
        for item in raw_snap.get("upstreams") or []:
            if not isinstance(item, dict):
                continue
            if item.get("pluginId"):
                snapshot_by_plugin[str(item["pluginId"]).strip()] = item
            if item.get("sourceUrl"):
                snapshot_by_url[str(item["sourceUrl"]).strip()] = item

    results: list[dict[str, Any]] = []
    counts = {"up_to_date": 0, "minor_drift": 0, "major_or_breaking": 0, "license_changed": 0}
    for entry in watched:
        obs = snapshot_by_plugin.get(entry["pluginId"]) or snapshot_by_url.get(entry["sourceUrl"])
        evaluated = classify_drift(entry, obs)
        counts[evaluated["driftStatus"]] += 1
        results.append(evaluated)

    return {
        "schemaVersion": SCHEMA_VERSION,
        "generatedAt": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "autoMergeForbidden": True,
        "signingForbidden": True,
        "watchedCount": len(results),
        "driftCount": sum(v for k, v in counts.items() if k != "up_to_date"),
        "counts": counts,
        "items": results,
    }


def render_markdown_report(report: dict[str, Any]) -> str:
    lines = [
        "### Upstream Watch Report",
        "",
        f"- **Watched Plugins**: `{report['watchedCount']}`",
        f"- **Drifted Plugins**: `{report['driftCount']}` "
        f"(minor=`{report['counts']['minor_drift']}`, major/breaking=`{report['counts']['major_or_breaking']}`, license_changed=`{report['counts']['license_changed']}`)",
        "- **Governance**: Read-only scan + tracking Issue / draft PR only (zero auto-merge, zero signing keys).",
        "",
        "| Plugin ID | Pinned | Observed | Upstream License | Drift Status |",
        "| --- | --- | --- | --- | --- |",
    ]
    for item in report["items"]:
        lic_col = (
            f"`{item['upstreamLicense']}` -> `{item['observedLicense']}`"
            if item["upstreamLicense"] != item["observedLicense"]
            else f"`{item['upstreamLicense']}`"
        )
        lines.append(
            f"| `{item['pluginId']}` | `{item['pinnedVersion']}` | `{item['observedVersion']}` | {lic_col} | `{item['driftStatus']}` |"
        )
    return "\n".join(lines) + "\n"


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="cmd", required=True)
    p_scan = sub.add_parser("scan", help="Scan plugin.meta.json#upstreamWatch and emit drift report")
    p_scan.add_argument("--repo-root", type=Path, default=Path(__file__).resolve().parents[1])
    p_scan.add_argument("--snapshot-file", type=Path, help="Optional offline observed upstream snapshot JSON")
    p_scan.add_argument("--out-json", type=Path, help="Write structured JSON report to this path")
    p_scan.add_argument("--out-md", type=Path, help="Write Markdown summary report to this path")
    p_scan.add_argument("--fail-on-license-change", action="store_true", help="Exit 2 if any upstream license changed")
    return p


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        report = scan_upstream_watch(args.repo_root.resolve(), snapshot_path=args.snapshot_file)
    except UpstreamWatchError as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    if args.out_json:
        args.out_json.parent.mkdir(parents=True, exist_ok=True)
        args.out_json.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8", newline="\n")
    if args.out_md:
        args.out_md.parent.mkdir(parents=True, exist_ok=True)
        args.out_md.write_text(render_markdown_report(report), encoding="utf-8", newline="\n")
    print(
        f"Upstream Watch scanned {report['watchedCount']} watched plugin(s): "
        f"up_to_date={report['counts']['up_to_date']} minor={report['counts']['minor_drift']} "
        f"major_or_breaking={report['counts']['major_or_breaking']} license_changed={report['counts']['license_changed']}"
    )
    if args.fail_on_license_change and report["counts"]["license_changed"] > 0:
        print("ERROR: upstream license change detected; human legal/clean-room review required.", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
