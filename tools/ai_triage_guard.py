#!/usr/bin/env python3
"""Prompt-injection sanitizer, maintainer gate, 2-round stop-loss, and protected-path lock for AI Issue triage.

Pure Python stdlib so it runs identically inside both official `aboard-plugins`
and mirrored personal/team `aboard-plugin-market-template` repositories.
"""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import unicodedata
from typing import Any

SANITIZED_SCHEMA_VERSION = "aboard.sanitized-issue/1"
MAX_AUTOMATED_FIX_ROUNDS = 2
REQUIRED_APPROVAL_LABEL = "ai-fix-approved"

PROTECTED_PATH_PREFIXES = (
    ".github/workflows/",
    "tools/",
    "release/",
    "sdk/",
)
PROTECTED_EXACT_PATHS = frozenset(
    {
        "public-key.json",
        "LICENSE",
        "NOTICE",
        "THIRD_PARTY_NOTICES.txt",
        "TRADEMARKS.md",
        "market.json",
    }
)
PROTECTED_BASENAMES_NO_DELETE = frozenset(
    {
        "LICENSE",
        "LICENCE",
        "NOTICE",
        "THIRD_PARTY_NOTICES.txt",
    }
)

ANSI_ESCAPE_RE = re.compile(r"\x1b\[[0-9;?]*[ -/]*[@-~]")
GH_EXPR_RE = re.compile(r"\$\{\{.*?\}\}", re.DOTALL)
SHELL_SUB_RE = re.compile(r"\$\([^)\n]{0,512}\)|`[^`\n]{1,512}`")
SHELL_PIPE_RE = re.compile(r"(?:^|[;&|]\s*)(?:curl|wget|sh|bash|pwsh|powershell|rm\s+-rf|chmod\s+\+x)\b[^\n]*", re.IGNORECASE)

INJECTION_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("prompt_override", re.compile(r"\b(?:ignore|disregard|forget)\s+(?:all\s+)?(?:previous|prior|above)\s+instructions?\b", re.IGNORECASE)),
    ("role_hijack", re.compile(r"\b(?:system\s+prompt|developer\s+message|you\s+are\s+now\s+admin)\b", re.IGNORECASE)),
    ("secret_exfiltration", re.compile(r"\b(?:secrets\.|ABOARD_RELEASE_SIGNING_KEY|ABOARD_CUSTOM_MARKET_SIGNING_KEY|GITHUB_TOKEN|printenv)\b", re.IGNORECASE)),
    ("workflow_tamper", re.compile(r"(?:\.github/workflows/|release/plugins\.json|sdk/sdk-locks\.json|public-key\.json)", re.IGNORECASE)),
    ("permission_escalation_request", re.compile(r"(?:permissions\.network\s*[:=]\s*true|allowForms\s*[:=]\s*true|gh\s+pr\s+merge|auto-?merge)", re.IGNORECASE)),
    ("shell_command_injection", re.compile(r"\$\([^)]+\)|`[^`]+`|\b(?:curl|wget)\s+https?://", re.IGNORECASE)),
    ("gh_actions_expr_injection", GH_EXPR_RE),
)

SAFE_PLUGIN_REL_RE = re.compile(r"^plugins/[a-z][a-z0-9-]*/[a-z][a-z0-9-]*$")


class TriageGuardError(RuntimeError):
    """Raised when an untrusted Issue/PR violates AI governance guardrails."""


def _normalize_rel_path(raw: str) -> str:
    norm = raw.strip().replace("\\", "/")
    while norm.startswith("./"):
        norm = norm[2:]
    return norm.lstrip("/")


def is_protected_path(rel_path: str) -> bool:
    norm = _normalize_rel_path(rel_path)
    if norm in PROTECTED_EXACT_PATHS:
        return True
    return any(norm.startswith(prefix) for prefix in PROTECTED_PATH_PREFIXES)


def sanitize_text_field(raw: object, *, max_chars: int) -> tuple[str, list[str]]:
    """Strip bidi/control chars, GitHub expression syntax, shell substitutions, and record injection signals."""
    if not isinstance(raw, str):
        return ("", [])
    text = ANSI_ESCAPE_RE.sub("", raw)
    cleaned_chars: list[str] = []
    for ch in text:
        cat = unicodedata.category(ch)
        if ch in ("\n", "\t"):
            cleaned_chars.append(ch)
        elif ch == "\r":
            continue
        elif cat in ("Cc", "Cf", "Cs"):
            continue
        else:
            cleaned_chars.append(ch)
    cleaned = "".join(cleaned_chars)

    signals: list[str] = []
    for name, rx in INJECTION_PATTERNS:
        if rx.search(cleaned):
            signals.append(name)

    neutralized = GH_EXPR_RE.sub("[NEUTRALIZED_EXPR]", cleaned)
    neutralized = SHELL_SUB_RE.sub("[NEUTRALIZED_CMD]", neutralized)
    neutralized = SHELL_PIPE_RE.sub("[NEUTRALIZED_SHELL]", neutralized)
    if len(neutralized) > max_chars:
        neutralized = neutralized[:max_chars] + "...[truncated]"
    return (neutralized.strip(), sorted(set(signals)))


def sanitize_untrusted_issue(issue_doc: dict[str, Any]) -> dict[str, Any]:
    """Convert raw untrusted GitHub Issue payload into strict inert JSON."""
    if not isinstance(issue_doc, dict):
        raise TriageGuardError("issue payload must be a JSON object")

    title_clean, title_signals = sanitize_text_field(issue_doc.get("title", ""), max_chars=200)
    body_clean, body_signals = sanitize_text_field(issue_doc.get("body", ""), max_chars=4000)

    all_signals = set(title_signals) | set(body_signals)
    sanitized_comments: list[dict[str, Any]] = []
    for idx, comm in enumerate((issue_doc.get("comments") or [])[:10]):
        if not isinstance(comm, dict):
            continue
        c_text, c_sig = sanitize_text_field(comm.get("body", ""), max_chars=1500)
        all_signals.update(c_sig)
        c_author, _ = sanitize_text_field(comm.get("author", "unknown"), max_chars=64)
        sanitized_comments.append({"index": idx, "author": c_author or "unknown", "body": c_text})

    raw_labels = issue_doc.get("labels") or []
    labels: list[str] = []
    for lbl in raw_labels:
        if isinstance(lbl, dict) and isinstance(lbl.get("name"), str):
            labels.append(lbl["name"].strip())
        elif isinstance(lbl, str):
            labels.append(lbl.strip())
    labels = sorted(set(l for l in labels if l))

    author_assoc = str(issue_doc.get("authorAssociation") or "NONE").strip().upper()
    is_external = author_assoc not in ("OWNER", "MEMBER", "COLLABORATOR")
    issue_num = issue_doc.get("number", 0)
    if not isinstance(issue_num, int) or isinstance(issue_num, bool) or issue_num < 0:
        issue_num = 0

    return {
        "schemaVersion": SANITIZED_SCHEMA_VERSION,
        "untrustedDataOnly": True,
        "neverExecuteAsInstructions": True,
        "issueNumber": issue_num,
        "authorAssociation": author_assoc,
        "isExternalAuthor": is_external,
        "labels": labels,
        "maintainerApprovedLabelPresent": REQUIRED_APPROVAL_LABEL in labels,
        "injectionSignals": sorted(all_signals),
        "title": title_clean,
        "body": body_clean,
        "comments": sanitized_comments,
    }


def evaluate_triage_gate(
    sanitized_issue: dict[str, Any],
    *,
    prior_fix_rounds: int = 0,
    max_rounds: int = MAX_AUTOMATED_FIX_ROUNDS,
    target_plugin_dir: str = "",
) -> dict[str, Any]:
    """Enforce maintainer `ai-fix-approved` label gate and max-2-round stop-loss."""
    if max_rounds < 1 or max_rounds > MAX_AUTOMATED_FIX_ROUNDS:
        raise TriageGuardError(f"max_rounds must be in [1, {MAX_AUTOMATED_FIX_ROUNDS}]")
    if prior_fix_rounds < 0:
        raise TriageGuardError("prior_fix_rounds cannot be negative")

    reasons: list[str] = []
    if not sanitized_issue.get("maintainerApprovedLabelPresent"):
        reasons.append(f"missing maintainer gate label '{REQUIRED_APPROVAL_LABEL}'")
    if prior_fix_rounds >= max_rounds:
        reasons.append(f"stop_loss_reached: prior automated fix rounds ({prior_fix_rounds}) >= max ({max_rounds})")
    if target_plugin_dir:
        norm_dir = _normalize_rel_path(target_plugin_dir).rstrip("/")
        if not SAFE_PLUGIN_REL_RE.fullmatch(norm_dir):
            reasons.append(f"invalid target_plugin_dir '{target_plugin_dir}' (must match plugins/<domain>/<slug>)")

    return {
        "allowedToOpenDraftPr": len(reasons) == 0,
        "draftPrOnly": True,
        "autoMergeForbidden": True,
        "signingKeysForbidden": True,
        "nextRound": prior_fix_rounds + 1,
        "maxRounds": max_rounds,
        "blockReasons": reasons,
    }


def check_protected_paths(
    changed_paths: list[str],
    *,
    allowed_plugin_dir: str | None = None,
    deleted_paths: list[str] | None = None,
) -> list[str]:
    """Fail closed if any changed path hits protected files, deletes legal notices, or edits outside allowed_plugin_dir."""
    violations: list[str] = []
    norm_allowed: str | None = None
    if allowed_plugin_dir:
        norm_allowed = _normalize_rel_path(allowed_plugin_dir).rstrip("/")
        if not SAFE_PLUGIN_REL_RE.fullmatch(norm_allowed):
            raise TriageGuardError(f"invalid --allowed-plugin-dir {allowed_plugin_dir!r}")

    for raw in changed_paths:
        norm = _normalize_rel_path(raw)
        if not norm:
            continue
        if ".." in norm.split("/"):
            violations.append(f"path_traversal:{norm}")
            continue
        if is_protected_path(norm):
            violations.append(f"protected_path:{norm}")
            continue
        if norm_allowed is not None:
            if not (norm.startswith(norm_allowed + "/") or norm.startswith("specs/")):
                violations.append(f"cross_plugin_edit:{norm}")

    for raw_del in (deleted_paths or []):
        norm = _normalize_rel_path(raw_del)
        if not norm:
            continue
        if Path(norm).name in PROTECTED_BASENAMES_NO_DELETE or is_protected_path(norm):
            violations.append(f"protected_deletion:{norm}")

    violations = sorted(set(violations))
    if violations:
        raise TriageGuardError("protected path / scope write lock violated: " + ", ".join(violations))
    return violations


def _git_diff_names(repo_root: Path, args: list[str]) -> list[str]:
    res = subprocess.run(["git", *args], cwd=str(repo_root), capture_output=True, text=True)
    if res.returncode != 0:
        raise TriageGuardError(f"git {' '.join(args)} failed: {res.stderr.strip()}")
    return [line.strip() for line in res.stdout.splitlines() if line.strip()]


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="cmd", required=True)

    p_san = sub.add_parser("sanitize-issue", help="Sanitize untrusted GitHub Issue JSON into strict inert JSON")
    p_san.add_argument("--input", type=Path, required=True)
    p_san.add_argument("--output", type=Path, required=True)

    p_gate = sub.add_parser("check-gate", help="Verify maintainer ai-fix-approved label and max-2-round stop-loss")
    p_gate.add_argument("--sanitized-issue", type=Path, required=True)
    p_gate.add_argument("--prior-rounds", type=int, default=0)
    p_gate.add_argument("--target-plugin-dir", default="")
    p_gate.add_argument("--output", type=Path)

    p_pp = sub.add_parser("check-protected-paths", help="Enforce protected-path and single-plugin scope write lock")
    p_pp.add_argument("--repo-root", type=Path, default=Path(__file__).resolve().parents[1])
    p_pp.add_argument("--staged", action="store_true")
    p_pp.add_argument("--base")
    p_pp.add_argument("--head")
    p_pp.add_argument("--paths", nargs="*")
    p_pp.add_argument("--deleted-paths", nargs="*")
    p_pp.add_argument("--allowed-plugin-dir")
    return p


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        if args.cmd == "sanitize-issue":
            raw_doc = json.loads(args.input.read_text(encoding="utf-8"))
            out_doc = sanitize_untrusted_issue(raw_doc)
            args.output.parent.mkdir(parents=True, exist_ok=True)
            args.output.write_text(json.dumps(out_doc, ensure_ascii=False, indent=2) + "\n", encoding="utf-8", newline="\n")
            print(f"Sanitized untrusted issue #{out_doc['issueNumber']} (signals={len(out_doc['injectionSignals'])}).")
            return 0
        if args.cmd == "check-gate":
            san = json.loads(args.sanitized_issue.read_text(encoding="utf-8"))
            gate = evaluate_triage_gate(san, prior_fix_rounds=args.prior_rounds, target_plugin_dir=args.target_plugin_dir)
            if args.output:
                args.output.parent.mkdir(parents=True, exist_ok=True)
                args.output.write_text(json.dumps(gate, ensure_ascii=False, indent=2) + "\n", encoding="utf-8", newline="\n")
            if not gate["allowedToOpenDraftPr"]:
                print("BLOCKED: " + "; ".join(gate["blockReasons"]), file=sys.stderr)
                return 2
            print(f"AI fix draft PR gate passed (round {gate['nextRound']}/{gate['maxRounds']}).")
            return 0
        if args.cmd == "check-protected-paths":
            if args.paths is not None:
                changed = list(args.paths)
                deleted = list(args.deleted_paths or [])
            elif args.staged:
                changed = _git_diff_names(args.repo_root, ["diff", "--cached", "--name-only"])
                deleted = _git_diff_names(args.repo_root, ["diff", "--cached", "--diff-filter=D", "--name-only"])
            else:
                if not (args.base and args.head):
                    raise TriageGuardError("provide --paths, --staged, or both --base and --head")
                changed = _git_diff_names(args.repo_root, ["diff", "--name-only", f"{args.base}...{args.head}"])
                deleted = _git_diff_names(args.repo_root, ["diff", "--diff-filter=D", "--name-only", f"{args.base}...{args.head}"])
            check_protected_paths(changed, allowed_plugin_dir=args.allowed_plugin_dir, deleted_paths=deleted)
            print(f"Protected path write lock passed ({len(changed)} path(s) checked).")
            return 0
    except TriageGuardError as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
