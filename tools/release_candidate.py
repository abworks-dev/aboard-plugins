"""Offline, unsigned *source* candidate. Never record, sign or publish anything.

    python -B tools/release_candidate.py prepare --dir .data/logs/rc-1
    python -B tools/release_candidate.py verify --dir .data/logs/rc-1

prepare runs one build round using local dependencies. It does not replace CI's
two-cache comparison or native integration tests. verify returns 0 only for
complete, unaltered, signed coverage with no macOS structural blockers.
Missing signed entries still take precedence (exit 1). Invalid inputs, bytes or
other verification failures return 2. pre-sign checks only the selected batch
against the proposed ledger before signing. No mode verifies Apple trust.
"""
from __future__ import annotations

import argparse
import io
import json
import os
import shutil
import sys
import tempfile
import zipfile
from pathlib import Path

if __package__:
    from . import plugin_ctl as ctl
else:
    import plugin_ctl as ctl

from tools.darwin_adhoc import macos_check

FIELDS = {"id", "version", "platform", "archive", "size", "sha256", "workerSha256"}


def inputs():
    locks = ctl.validate_repo_independence()
    records = ctl.load_and_validate_plugins()
    ctl.validate_market_and_release_ledger(records, verify_signature=False)
    signed = ctl.verify_release_ledger_signature()
    ledger, yanked, digest = ctl.load_and_validate_release_ledger()
    ctl.require(signed.get("payloadSha256") == digest, "release ledger changed after verification")
    return locks, records, ledger, yanked, digest


def check_package(directory: Path, pkg: dict, record: dict) -> dict | None:
    name = f"{pkg['id']}-{pkg['version']}-{pkg['platform']}.zip"
    ctl.require(name == pkg["archive"] and Path(name).name == name, "unexpected candidate archive name")
    path = directory / name
    ctl.check_regular_file(path, directory)
    ctl.require(type(pkg["size"]) is int and 0 < path.stat().st_size == pkg["size"] <= 64 << 20,
                f"size mismatch: {name}")
    raw = path.read_bytes()
    ctl.require(len(raw) == pkg["size"], f"archive changed during inspection: {name}")
    ctl.require(ctl.sha256_bytes(raw) == pkg["sha256"], f"archive digest mismatch: {name}")
    worker = "worker.exe" if pkg["platform"] == "windows-amd64" else "worker"
    ui = record["manifest"].get("uiApp", {}).get("entry")
    with zipfile.ZipFile(io.BytesIO(raw)) as archive:
        expected = ["manifest.json", worker] + ([ui] if ui else [])
        ctl.require(archive.namelist() == expected and sum(x.file_size for x in archive.infolist()) <= 64 << 20,
                    f"invalid ZIP layout: {name}")
        manifest = json.loads(archive.read("manifest.json"))
        ctl.require(isinstance(manifest, dict) and all(manifest.get(k) == pkg[k] for k in ("id", "version", "platform")),
                    f"manifest identity mismatch: {name}")
        worker_bytes = archive.read(worker)
        ctl.require(manifest.get("workerSha256") == pkg["workerSha256"] == ctl.sha256_bytes(worker_bytes),
                    f"worker digest mismatch: {name}")
        if ui:
            ctl.require(manifest.get("uiAppSha256") == ctl.sha256_bytes(archive.read(ui)), f"UI digest mismatch: {name}")
        # An unsigned ZIP can be accompanied by a freshly regenerated index.
        # Check declarations against the source, including actions and permissions.
        expected_manifest = dict(record["manifest"])
        expected_manifest.update((k, pkg[k]) for k in ("id", "version", "platform", "workerSha256"))
        if ui:
            expected_manifest["uiAppSha256"] = manifest["uiAppSha256"]
        permissions = expected_manifest.get("permissions", {})
        if permissions.get("network") is False:
            expected_manifest["permissions"] = {k: v for k, v in permissions.items() if k != "network"}
        ctl.require(json.dumps(manifest, sort_keys=True) == json.dumps(expected_manifest, sort_keys=True),
                    f"source declaration mismatch: {name}")
        if pkg["platform"].startswith("darwin-"):
            return macos_check(worker_bytes, pkg)
    return None


def check_directory(directory: Path, records: list[dict], ledger: dict, yanked: set, *, proposed=False) -> dict:
    """Inspect bytes rather than trusting filenames or a build report."""
    path = directory / "build-manifest.json"
    ctl.check_regular_file(path, directory)
    index = path.read_bytes()
    report = json.loads(index)
    ctl.require(isinstance(report, dict) and isinstance(report.get("packages"), list), "invalid build-manifest.json")
    expected = {(p["id"], p["version"], plat): p for p in records for plat in p["platforms"]}
    ctl.require(bool(expected), "empty market")
    seen = set()
    files = set()
    missing = []
    checks = []
    for pkg in report["packages"]:
        ctl.require(isinstance(pkg, dict) and set(pkg) == FIELDS and
                    all(isinstance(pkg[k], str) for k in FIELDS - {"size"}), "invalid package row")
        key = pkg["id"], pkg["version"], pkg["platform"]
        ctl.require(key in expected and key not in seen, f"unexpected or duplicate identity: {key}")
        seen.add(key)
        ctl.require(key[:2] not in yanked, f"yanked candidate: {key}")
        check = check_package(directory, pkg, expected[key])
        if check is not None:
            checks.append(check)
        files.add(pkg["archive"])
        previous = ledger.get(key)
        if previous is None:
            missing.append(key)
        else:
            ctl.require(all(previous[k] == pkg[k] for k in FIELDS), f"immutable release mismatch: {key}")
    ctl.require(seen == set(expected), f"missing {len(expected) - len(seen)} active package(s)")
    ctl.require(files == {p.name for p in directory.iterdir() if p.suffix.lower() == ".zip"}, "unexpected ZIP in candidate")
    status = {"expected": len(expected), "verifiedArchives": len(files), "goVersion": report.get("goVersion"),
              "manifestSha256": ctl.sha256_bytes(index), "macOSChecks": checks, "macOSSignatureTrust": "not_checked",
              "hostCompatibilityBlockers": [row for row in checks if "issue" in row]}
    if proposed:
        return dict(status, proposedMatches=len(files) - len(missing), missingProposed=sorted(missing))
    return dict(status, signedMatches=len(files) - len(missing), unsigned=sorted(missing),
                signedCoverageComplete=not missing)


def prepare(directory: Path, locks: dict, records: list[dict]) -> None:
    go = shutil.which("go")
    ctl.require(go is not None, "Go 1.27.x is required")
    proxy = ctl.resolve_module_proxy(go, None, False)
    ctl.require(proxy is None or proxy.startswith("file:"), "only a local Go proxy is permitted")
    directory.mkdir(parents=True, exist_ok=False)
    built = []
    with tempfile.TemporaryDirectory(dir=directory, prefix="build-") as tmp:
        work = Path(tmp)
        cli, ver, native = ctl.build_aboard_sdk_cli(go, work / "cli", locks["platform"])
        intel = ctl.intel_linker(go, work / "cache") if any("darwin-amd64" in r["platforms"] for r in records) else None
        for i, rec in enumerate(records):
            batch = ctl.build_plugin_round(go, cli, rec, locks, proxy, rec["platforms"], native,
                                           work / str(i), work / "cache", run_probes=False, intel_tool=intel)
            for output in batch.values():
                pkg = output.copy()
                data = pkg.pop("bytes")
                with (directory / pkg["archive"]).open("xb") as out:
                    out.write(data)
                built.append(pkg)
            print(f"verified {len(built)} candidate archives", file=sys.stderr, flush=True)
    built.sort(key=lambda p: (p["id"], p["version"], p["platform"]))
    with (directory / "build-manifest.json").open("x", encoding="utf-8", newline="\n") as out:
        out.write(ctl.format_json({"goVersion": ver, "hostPlatform": native, "packages": built}))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("prepare", "verify", "pre-sign"))
    parser.add_argument("--dir", required=True, type=Path)
    parser.add_argument("--plugins-json", help="Exact plugin selection for the proposed batch (pre-sign only)")
    args = parser.parse_args(argv)
    try:
        directory = args.dir.resolve()
        logs = (ctl.REPO_ROOT / ".data/logs").resolve()
        local = logs.is_relative_to(ctl.REPO_ROOT) and directory.is_relative_to(logs) and directory != logs
        if args.mode == "pre-sign":
            ctl.require(local or directory == ctl.REPO_ROOT / "delivery/release", "unexpected pre-sign directory")
            selected = json.loads(args.plugins_json or "null")
            ctl.require(isinstance(selected, list) and selected and all(isinstance(k, str) for k in selected),
                        "pre-sign requires --plugins-json with the exact build selection")
            records = ctl._select_plugins(ctl.load_and_validate_plugins(), all_plugins=False, tokens=selected)
            # CI has already checked the previous signed ledger. The new temporary ledger
            # is still unsigned and cannot constitute evidence of signed release coverage.
            proposed, yanked, digest = ctl.load_and_validate_release_ledger()
            status = check_directory(directory, records, proposed, yanked, proposed=True)
            status.update(mode=args.mode, proposedLedgerSha256=digest, scope="proposed batch and Mach-O ad hoc page checks only")
            print(ctl.format_json(status), end="")
            return 2 if status["hostCompatibilityBlockers"] or status["missingProposed"] else 0
        ctl.require(args.plugins_json is None, "--plugins-json is only valid for pre-sign")
        ctl.require(local, "use a fresh candidate directory below .data/logs")
        locks, records, ledger, yanked, digest = inputs()
        if args.mode == "prepare":
            prepare(directory, locks, records)
        status = check_directory(directory, records, ledger, yanked)
        status["mode"] = args.mode
        status["scope"] = "archive bytes, Mach-O ad hoc pages and signed ledger coverage only; not release approval"
        status["ledgerSha256"] = digest
        status["sdkSha256"] = {k: v["sha256"] for k, v in locks.items()}
        print(ctl.format_json(status), end="")
        if args.mode == "verify" and not status["signedCoverageComplete"]:
            return 1
        if args.mode == "verify" and status["hostCompatibilityBlockers"]:
            return 2
        return 0
    except (ValueError, OSError, ctl.GuardError, zipfile.BadZipFile) as exc:
        print(f"candidate check failed: {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    os.environ.update(GOMAXPROCS="4", GOMEMLIMIT="1GiB", GOWORK="off", GOENV="off", GOTOOLCHAIN="local",
                      GOPROXY="off", GOVCS="*:off", GOTELEMETRY="off")
    raise SystemExit(main())
