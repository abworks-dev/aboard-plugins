#!/usr/bin/env python3
"""Standalone CLI helper for Aboard personal/team custom plugin market repositories.

Runs inside a mirrored `aboard-plugin-market-template` GitHub repository with zero
dependency on official `aboard-plugins` repository internals.
"""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
from hashlib import sha256
import json
import os
from pathlib import Path
import platform as py_platform
import re
import shutil
import stat
import subprocess
import sys
import tempfile
from urllib.parse import urlparse
from zipfile import ZipFile

REPO_ROOT = Path(__file__).resolve().parents[1]
PLATFORMS = ("windows-amd64", "linux-amd64", "linux-arm64", "darwin-arm64", "darwin-amd64")
ID_PATTERN = re.compile(r"^[a-z][a-z0-9]*(?:[.-][a-z][a-z0-9]*)*$")
SEMVER_PATTERN = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$")
DIGEST_PATTERN = re.compile(r"^[0-9a-f]{64}$")
BUILD_FLAGS = ("-mod=readonly", "-trimpath", "-buildvcs=false")

PROTECTED_PATH_PREFIXES = (".github/workflows/", "tools/", "sdk/")
PROTECTED_EXACT_PATHS = {"public-key.json", "LICENSE"}
BLOCKED_LICENSE_TOKENS = (
    "gnu general public license",
    "gnu affero general public license",
    "gnu lesser general public license",
    "server side public license",
    "business source license",
    "commons clause",
)


class MarketError(RuntimeError):
    """Raised when a custom market security or build guard fails."""


def require(cond: bool, msg: str) -> None:
    if not cond:
        raise MarketError(msg)


def sha256_bytes(data: bytes) -> str:
    return sha256(data).hexdigest()


def format_json(obj: object) -> str:
    return json.dumps(obj, ensure_ascii=False, indent=2) + "\n"


def read_json(path: Path) -> object:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except Exception as exc:
        raise MarketError(f"invalid JSON in {path}: {exc}") from exc


def run_cmd(cmd: list[str | Path], cwd: Path, env: dict[str, str], timeout: int = 300) -> str:
    res = subprocess.run(
        [str(x) for x in cmd],
        cwd=str(cwd),
        env=env,
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    if res.returncode != 0:
        raise MarketError(
            f"command failed ({res.returncode}): {' '.join(str(x) for x in cmd)}\n"
            f"stdout:\n{res.stdout}\nstderr:\n{res.stderr}"
        )
    return res.stdout


def isolated_go_env(cache_root: Path, *, goproxy: str = "off") -> dict[str, str]:
    gopath = cache_root / "gopath"
    gocache = cache_root / "gocache"
    gomodcache = cache_root / "gomodcache"
    tmp = cache_root / "tmp"
    for d in (gopath, gocache, gomodcache, tmp):
        d.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ)
    env.update(
        {
            "CGO_ENABLED": "0",
            "GOPATH": str(gopath),
            "GOCACHE": str(gocache),
            "GOMODCACHE": str(gomodcache),
            "GOPROXY": goproxy,
            "GOSUMDB": "off",
            "GOTOOLCHAIN": "local",
            "GOTELEMETRY": "off",
            "TEMP": str(tmp),
            "TMP": str(tmp),
        }
    )
    return env


def is_protected_path(rel_path: str) -> bool:
    norm = rel_path.strip().replace("\\", "/")
    while norm.startswith("./"):
        norm = norm[2:]
    norm = norm.lstrip("/")
    if norm in PROTECTED_EXACT_PATHS:
        return True
    return any(norm.startswith(prefix) for prefix in PROTECTED_PATH_PREFIXES)


def check_protected_paths(paths: list[str]) -> list[str]:
    violations = sorted({p.strip().replace("\\", "/") for p in paths if p.strip() and is_protected_path(p)})
    if violations:
        raise MarketError(
            "protected path write lock violated; PR/automation cannot modify: " + ", ".join(violations)
        )
    return violations


def discover_custom_plugins(repo_root: Path = REPO_ROOT) -> list[Path]:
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


def validate_custom_plugins(repo_root: Path = REPO_ROOT) -> list[dict]:
    records: list[dict] = []
    seen_ids: set[str] = set()
    for pdir in discover_custom_plugins(repo_root):
        rel = pdir.relative_to(repo_root).as_posix()
        for item in pdir.rglob("*"):
            info = item.lstat()
            is_reparse = bool(getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))
            require(not stat.S_ISLNK(info.st_mode) and not is_reparse, f"{rel}: symlink forbidden: {item}")
        for req_name in ("manifest.json", "plugin.meta.json", "go.mod", "go.sum", "README.md", "CHANGELOG.md"):
            require((pdir / req_name).is_file(), f"{rel}: missing required file {req_name}")
        gomod_text = (pdir / "go.mod").read_text(encoding="utf-8")
        for line in gomod_text.splitlines():
            s = line.strip()
            require(
                not s.startswith(("replace ", "replace(", "exclude ", "exclude(", "toolchain ")),
                f"{rel}/go.mod: forbidden directive: {s}",
            )
            require(("github.com/abworks-dev/aboard-host/" + "internal/") not in s, f"{rel}/go.mod: forbidden host internal import")
        manifest = read_json(pdir / "manifest.json")
        meta = read_json(pdir / "plugin.meta.json")
        require(isinstance(manifest, dict) and isinstance(meta, dict), f"{rel}: invalid manifest/meta JSON")
        require(manifest.get("format") == "aboard.plugin.v2", f"{rel}: format must be aboard.plugin.v2")
        pid = str(manifest.get("id", "")).strip()
        pub = str(manifest.get("publisher", "")).strip()
        ver = str(manifest.get("version", "")).strip()
        require(ID_PATTERN.fullmatch(pid) is not None and len(pid) <= 96, f"{rel}: invalid plugin id {pid!r}")
        require(not pid.startswith("aboard."), f"{rel}: custom market plugin cannot spoof reserved namespace 'aboard.*': {pid!r}")
        require(pub != "aboard", f"{rel}: custom market publisher cannot spoof reserved 'aboard'")
        require(ID_PATTERN.fullmatch(pub) is not None and pid.startswith(pub + "."), f"{rel}: id {pid!r} must start with '{pub}.'")
        require(SEMVER_PATTERN.fullmatch(ver) is not None, f"{rel}: invalid semver {ver!r}")
        require(pid not in seen_ids, f"duplicate plugin id: {pid}")
        seen_ids.add(pid)
        for forbidden_key in ("platform", "workerSha256", "uiAppSha256"):
            require(forbidden_key not in manifest, f"{rel}/manifest.json must omit {forbidden_key!r}")
        platforms = meta.get("platforms", [])
        require(
            isinstance(platforms, list) and 1 <= len(platforms) <= 5 and all(p in PLATFORMS for p in platforms),
            f"{rel}: invalid platforms {platforms!r}",
        )
        build_cfg = meta.get("build", {})
        require(isinstance(build_cfg, dict) and isinstance(build_cfg.get("sdks"), list), f"{rel}: invalid build config")
        contracts: list[str] = []
        for dom in manifest.get("domains", []):
            if isinstance(dom, dict) and isinstance(dom.get("contract"), str) and dom["contract"] not in contracts:
                contracts.append(dom["contract"])
        if manifest.get("actions") and "aboard.tool/2" not in contracts:
            contracts.append("aboard.tool/2")
        records.append(
            {
                "dir": pdir,
                "rel": rel,
                "id": pid,
                "publisher": pub,
                "version": ver,
                "manifest": manifest,
                "meta": meta,
                "contracts": contracts,
                "platforms": platforms,
                "build": build_cfg,
            }
        )
    records.sort(key=lambda r: r["id"])
    return records


def validate_plugin_spec_file(spec_path: Path, repo_root: Path = REPO_ROOT) -> dict:
    resolved = spec_path.resolve()
    specs_root = (repo_root / "specs").resolve()
    try:
        rel_spec = resolved.relative_to(specs_root)
    except ValueError as exc:
        raise MarketError(f"spec_path must remain strictly under specs/: {spec_path}") from exc
    require(resolved.is_file(), f"spec file not found: {spec_path}")
    doc = read_json(resolved)
    require(isinstance(doc, dict), "PluginSpecIR/1 root must be a JSON object")
    require(doc.get("schemaVersion") == "plugin-spec/1", "schemaVersion must be 'plugin-spec/1'")
    ident = doc.get("pluginIdentity")
    require(isinstance(ident, dict), "pluginIdentity object is required")
    pid = str(ident.get("id", "")).strip()
    pub = str(ident.get("publisher", "")).strip()
    ver = str(ident.get("version", "")).strip()
    require(ID_PATTERN.fullmatch(pid) is not None and len(pid) <= 96, f"invalid pluginIdentity.id {pid!r}")
    require(not pid.startswith("aboard."), f"custom market spec cannot spoof reserved namespace 'aboard.*': {pid!r}")
    require(pub != "aboard" and ID_PATTERN.fullmatch(pub) is not None and pid.startswith(pub + "."), f"invalid publisher {pub!r} for {pid!r}")
    require(SEMVER_PATTERN.fullmatch(ver) is not None, f"invalid version {ver!r}")
    comp = doc.get("compliance")
    require(isinstance(comp, dict) and comp.get("upstreamCodeCopied") is False, "compliance.upstreamCodeCopied must be false")
    sec = doc.get("securityEnvelope")
    require(isinstance(sec, dict), "securityEnvelope object is required")
    mr = sec.get("managedRuntime")
    if mr is not None:
        require(isinstance(mr, dict) and mr.get("loopbackOnly") is True, "securityEnvelope.managedRuntime.loopbackOnly must be true")
    slug = re.sub(r"[^a-z0-9-]+", "-", pid.split(".")[-1].lower()).strip("-") or "plugin"
    return {
        "specPath": f"specs/{rel_spec.as_posix()}",
        "id": pid,
        "publisher": pub,
        "version": ver,
        "displayName": str(ident.get("displayName") or pid).strip(),
        "pluginDir": f"plugins/{pub}/{slug}",
    }


def load_sdk_locks(repo_root: Path = REPO_ROOT) -> dict[str, dict]:
    lock_path = repo_root / "sdk/sdk-locks.json"
    require(lock_path.is_file(), f"missing {lock_path}")
    doc = read_json(lock_path)
    require(isinstance(doc, dict) and doc.get("version") == 1 and isinstance(doc.get("sdks"), dict), "invalid sdk/sdk-locks.json")
    sdks: dict[str, dict] = {}
    for key, entry in doc["sdks"].items():
        require(isinstance(entry, dict) and DIGEST_PATTERN.fullmatch(str(entry.get("sha256", ""))) is not None, f"invalid SDK lock {key}")
        sdks[key] = dict(entry)
    require("platform" in sdks, "sdk/sdk-locks.json must lock 'platform'")
    return sdks


def resolve_sdk_archive(key: str, entry: dict, *, repo_root: Path, sdk_cache: Path | None) -> bytes:
    candidates: list[Path] = []
    if sdk_cache is not None:
        candidates.append(sdk_cache / Path(entry["archive"]).name)
        candidates.append(sdk_cache / entry["archive"])
    candidates.append(repo_root / entry["archive"])
    for cand in candidates:
        if cand.is_file():
            raw = cand.read_bytes()
            require(len(raw) == int(entry["size"]), f"SDK {key} size mismatch: {len(raw)} != {entry['size']}")
            require(sha256_bytes(raw) == entry["sha256"], f"SDK {key} SHA-256 mismatch")
            return raw
    raise MarketError(f"locked SDK archive for {key!r} ({entry['archive']}) not found in --sdk-cache or repo sdk/")


def stage_sdk_proxy(proxy_dir: Path, sdks: dict[str, dict], keys: list[str], *, repo_root: Path, sdk_cache: Path | None) -> None:
    for key in sorted(set(keys)):
        entry = sdks[key]
        raw_zip = resolve_sdk_archive(key, entry, repo_root=repo_root, sdk_cache=sdk_cache)
        mod = entry["module"]
        ver = entry["version"]
        vdir = proxy_dir / mod / "@v"
        vdir.mkdir(parents=True, exist_ok=True)
        (vdir / f"{ver}.zip").write_bytes(raw_zip)
        with ZipFile(vdir / f"{ver}.zip") as zf:
            mod_name = f"{mod}@{ver}/go.mod"
            require(mod_name in zf.namelist(), f"SDK archive {key} missing {mod_name}")
            (vdir / f"{ver}.mod").write_bytes(zf.read(mod_name))
        (vdir / f"{ver}.info").write_text(format_json({"Version": ver, "Time": "2026-01-01T00:00:00Z"}), encoding="utf-8")
        (vdir / "list").write_text(f"{ver}\n", encoding="utf-8")


def build_aboard_sdk_cli(go_bin: str, work_dir: Path, platform_sdk: dict, *, repo_root: Path, sdk_cache: Path | None) -> Path:
    raw_zip = resolve_sdk_archive("platform", platform_sdk, repo_root=repo_root, sdk_cache=sdk_cache)
    extract_dir = work_dir / "sdk-src"
    extract_dir.mkdir(parents=True, exist_ok=True)
    with ZipFile(Path(work_dir / "platform.zip") if False else __import__("io").BytesIO(raw_zip)) as zf:
        zf.extractall(extract_dir)
    mod_root = extract_dir / f"{platform_sdk['module']}@{platform_sdk['version']}"
    cli_name = "aboard-sdk.exe" if os.name == "nt" else "aboard-sdk"
    cli_path = work_dir / cli_name
    env = isolated_go_env(work_dir / "cli-cache", goproxy="off")
    run_cmd([go_bin, "build", *BUILD_FLAGS, "-ldflags=-s -w -buildid=", "-o", cli_path, "./cmd/aboard-sdk"], mod_root, env)
    return cli_path


def _copy_plugin_sources(src: Path, dst: Path) -> None:
    dst.mkdir(parents=True, exist_ok=True)
    for item in sorted(src.rglob("*")):
        if item.is_file():
            rel = item.relative_to(src)
            target = dst / rel
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(item.read_bytes())


def _build_single_round(
    go_bin: str,
    cli: Path,
    rec: dict,
    sdks: dict[str, dict],
    platforms: list[str],
    work: Path,
    cache_root: Path,
    *,
    repo_root: Path,
    sdk_cache: Path | None,
    run_tests: bool,
) -> dict[str, dict]:
    src_dir = work / "src"
    _copy_plugin_sources(rec["dir"], src_dir)
    sdk_keys = list(rec["build"].get("sdks", ["platform"]))
    if "platform" not in sdk_keys:
        sdk_keys.insert(0, "platform")
    proxy_dir = work / "sdk-proxy"
    stage_sdk_proxy(proxy_dir, sdks, sdk_keys, repo_root=repo_root, sdk_cache=sdk_cache)
    dl_env = isolated_go_env(cache_root, goproxy=proxy_dir.as_uri())
    run_cmd([go_bin, "mod", "download"], src_dir, dl_env)
    run_cmd([go_bin, "mod", "verify"], src_dir, dl_env)

    off_env = isolated_go_env(cache_root, goproxy="off")
    run_cmd([go_bin, "vet", "-mod=readonly", "./..."], src_dir, off_env)
    if run_tests:
        run_cmd([go_bin, "test", "-mod=readonly", "-count=1", "./..."], src_dir, off_env)

    outputs: dict[str, dict] = {}
    for plat in platforms:
        goos, goarch = plat.split("-")
        pwork = work / f"out-{plat}"
        pwork.mkdir(parents=True, exist_ok=True)
        worker_name = "worker.exe" if goos == "windows" else "worker"
        worker_path = pwork / worker_name
        run_cmd(
            [go_bin, "build", *BUILD_FLAGS, "-ldflags=-s -w -buildid=", "-o", worker_path, rec["build"].get("entry", ".")],
            src_dir,
            dict(off_env, GOOS=goos, GOARCH=goarch),
        )
        archive_name = f"{rec['id']}-{rec['version']}-{plat}.zip"
        archive_path = pwork / archive_name
        pack_cmd: list[str | Path] = [
            cli,
            "pack",
            "-manifest",
            src_dir / "manifest.json",
            "-worker",
            worker_path,
            "-platform",
            plat,
            "-out",
            archive_path,
        ]
        ui_app = rec["manifest"].get("uiApp")
        if isinstance(ui_app, dict) and isinstance(ui_app.get("entry"), str):
            pack_cmd.extend(["-ui", src_dir / ui_app["entry"]])
        packed_sha = run_cmd(pack_cmd, pwork, off_env).strip()
        archive_bytes = archive_path.read_bytes()
        archive_sha = sha256_bytes(archive_bytes)
        require(packed_sha == archive_sha, f"{archive_name}: pack digest mismatch")
        run_cmd([cli, "validate", "-package", archive_path, "-sha256", archive_sha], pwork, off_env)
        vectors_path = src_dir / "vectors.json"
        if run_tests and vectors_path.is_file() and rec["manifest"].get("actions"):
            run_cmd([cli, "test", "-package", archive_path, "-sha256", archive_sha, "-vectors", vectors_path], pwork, off_env)

        inspector = repo_root / "tools/inspect_plugin_permissions.py"
        if inspector.is_file():
            run_cmd([sys.executable, "-B", inspector, archive_path, "--sha256", archive_sha], pwork, off_env)

        outputs[plat] = {
            "id": rec["id"],
            "version": rec["version"],
            "platform": plat,
            "archive": archive_name,
            "bytes": archive_bytes,
            "sha256": archive_sha,
            "size": len(archive_bytes),
            "workerSha256": sha256_bytes(worker_path.read_bytes()),
        }
    return outputs


def cmd_check_protected_paths(args: argparse.Namespace) -> int:
    if args.paths is not None:
        paths = list(args.paths)
    elif args.staged:
        out = run_cmd(["git", "diff", "--cached", "--name-only"], REPO_ROOT, dict(os.environ))
        paths = [l.strip() for l in out.splitlines() if l.strip()]
    else:
        require(bool(args.base and args.head), "provide --staged, --paths, or both --base and --head")
        out = run_cmd(["git", "diff", "--name-only", f"{args.base}...{args.head}"], REPO_ROOT, dict(os.environ))
        paths = [l.strip() for l in out.splitlines() if l.strip()]
    check_protected_paths(paths)
    print(f"Protected path write lock passed ({len(paths)} changed file(s) inspected).")
    return 0


def cmd_check_plugins(_args: argparse.Namespace) -> int:
    records = validate_custom_plugins(REPO_ROOT)
    print(f"Custom market plugin guard passed ({len(records)} plugin(s), zero aboard.* spoofing).")
    return 0


def cmd_validate_spec(args: argparse.Namespace) -> int:
    info = validate_plugin_spec_file(Path(args.spec), REPO_ROOT)
    branch = (args.branch_name or "").strip() or f"workshop/{info['id'].replace('.', '-')}-v{info['version']}"
    title = (args.pr_title or "").strip() or f"feat(plugin): {info['id']} v{info['version']}"
    if args.github_output:
        with Path(args.github_output).open("a", encoding="utf-8", newline="\n") as fh:
            fh.write(f"spec_path={info['specPath']}\n")
            fh.write(f"plugin_id={info['id']}\n")
            fh.write(f"plugin_dir={info['pluginDir']}\n")
            fh.write(f"branch_name={branch}\n")
            fh.write(f"pr_title={title}\n")
    print(format_json({**info, "branchName": branch, "prTitle": title}), end="")
    return 0


def cmd_build_plugins(args: argparse.Namespace) -> int:
    records = validate_custom_plugins(REPO_ROOT)
    if args.plugin_dir:
        target_rel = Path(args.plugin_dir).as_posix().strip("./")
        selected = [r for r in records if r["rel"] == target_rel]
        require(len(selected) == 1, f"plugin directory not found in validated plugins: {target_rel}")
    else:
        selected = records
    req_platforms = list(PLATFORMS) if args.platforms == "all" else [p.strip() for p in args.platforms.split(",") if p.strip()]
    require(all(p in PLATFORMS for p in req_platforms) and len(req_platforms) >= 1, f"invalid platforms {req_platforms!r}")

    sdks = load_sdk_locks(REPO_ROOT)
    go_bin = shutil.which(args.go)
    require(go_bin is not None, f"Go executable not found: {args.go}")

    out_dir = Path(args.out).resolve()
    out_dir.mkdir(parents=True, exist_ok=True)
    sdk_cache = Path(args.sdk_cache).resolve() if args.sdk_cache else None

    built_packages: list[dict] = []
    market_items: list[dict] = []
    today = datetime.now(timezone.utc).strftime("%Y-%m-%d")

    with tempfile.TemporaryDirectory(prefix=".custom-market-build-", dir=out_dir.parent) as tmp:
        root = Path(tmp)
        cli = build_aboard_sdk_cli(go_bin, root / "sdk-cli", sdks["platform"], repo_root=REPO_ROOT, sdk_cache=sdk_cache)
        cache_r1 = root / "cache-r1"
        cache_r2 = root / "cache-r2"
        for rec in selected:
            plats = [p for p in req_platforms if p in rec["platforms"]]
            r1 = _build_single_round(go_bin, cli, rec, sdks, plats, root / f"{rec['id']}-r1", cache_r1, repo_root=REPO_ROOT, sdk_cache=sdk_cache, run_tests=True)
            if args.dual_cache:
                r2 = _build_single_round(go_bin, cli, rec, sdks, plats, root / f"{rec['id']}-r2", cache_r2, repo_root=REPO_ROOT, sdk_cache=sdk_cache, run_tests=False)
                for p in plats:
                    require(r1[p]["bytes"] == r2[p]["bytes"] and r1[p]["sha256"] == r2[p]["sha256"], f"non-reproducible build for {rec['id']} ({p})")
            archive_map: dict[str, dict] = {}
            for p in plats:
                pkg = r1[p]
                (out_dir / pkg["archive"]).write_bytes(pkg["bytes"])
                built_packages.append({k: v for k, v in pkg.items() if k != "bytes"})
                base_url = (args.release_base_url or "https://github.com/example-org/aboard-plugin-market-template/releases/download/v1.0.0").rstrip("/")
                require(base_url.startswith("https://"), "--release-base-url must use https://")
                archive_map[p] = {
                    "url": f"{base_url}/{pkg['archive']}",
                    "sha256": pkg["sha256"],
                    "size": pkg["size"],
                }
            item_doc: dict = {
                "id": rec["id"],
                "title": rec["meta"]["title"],
                "version": rec["version"],
                "format": "aboard.plugin.v2",
                "category": rec["meta"]["category"],
                "tags": rec["meta"]["tags"],
                "contracts": rec["contracts"],
                "summary": rec["meta"]["summary"],
                "license": rec["manifest"]["license"],
                "updatedAt": today,
                "platforms": list(plats),
                "archives": archive_map,
            }
            domains = [d["id"] for d in rec["manifest"].get("domains", []) if isinstance(d, dict) and isinstance(d.get("id"), str)]
            if domains:
                item_doc["domains"] = domains
            market_items.append(item_doc)

    built_packages.sort(key=lambda x: x["archive"])
    (out_dir / "SHA256SUMS").write_text("".join(f"{p['sha256']}  {p['archive']}\n" for p in built_packages), encoding="ascii", newline="\n")
    (out_dir / "build-manifest.json").write_text(format_json({"packages": built_packages}), encoding="utf-8", newline="\n")

    if args.write_market:
        market_doc = {"version": 2, "kind": "plugins", "items": market_items}
        Path(args.write_market).write_text(format_json(market_doc), encoding="utf-8", newline="\n")

    print(f"Built {len(built_packages)} custom market archive(s) -> {out_dir}")
    return 0


def cmd_audit_plugin(args: argparse.Namespace) -> int:
    records = validate_custom_plugins(REPO_ROOT)
    if args.plugin_dir:
        target_rel = Path(args.plugin_dir).as_posix().strip("./")
        selected = [r for r in records if r["rel"] == target_rel]
        require(len(selected) == 1, f"plugin directory not found: {target_rel}")
    else:
        selected = records
    audited = []
    for rec in selected:
        lic = str(rec["manifest"].get("license", ""))
        require(lic in ("Apache-2.0", "MIT", "BSD-3-Clause"), f"{rec['rel']}: non-permissive plugin license {lic!r}")
        for go_file in rec["dir"].rglob("*.go"):
            low = go_file.read_text(encoding="utf-8").lower()
            for tok in BLOCKED_LICENSE_TOKENS:
                require(tok not in low, f"{rec['rel']}/{go_file.name}: blocked copyleft/restrictive license header detected")
        audited.append({"id": rec["id"], "version": rec["version"], "license": lic, "status": "ok"})
    report = {"audited": audited, "govulncheck": args.govulncheck or "skipped"}
    if args.json_out:
        out_p = Path(args.json_out)
        out_p.parent.mkdir(parents=True, exist_ok=True)
        out_p.write_text(format_json(report), encoding="utf-8", newline="\n")
    print(f"License & clean-room audit passed for {len(audited)} custom plugin(s).")
    return 0


def cmd_permission_diff(args: argparse.Namespace) -> int:
    inspector = REPO_ROOT / "tools/inspect_plugin_permissions.py"
    require(inspector.is_file(), f"missing {inspector}")
    records = validate_custom_plugins(REPO_ROOT)
    if args.plugin_dir:
        target_rel = Path(args.plugin_dir).as_posix().strip("./")
        selected = [r for r in records if r["rel"] == target_rel]
    else:
        selected = records

    md_sections: list[str] = ["## Custom Market Permission & Schema Diff Summary", ""]
    contracts: list[dict] = []
    with tempfile.TemporaryDirectory(prefix=".custom-diff-") as tmp:
        tmp_dir = Path(tmp)
        for rec in selected:
            head_manifest = rec["dir"] / "manifest.json"
            base_manifest = head_manifest
            if args.base_ref:
                res = subprocess.run(
                    ["git", "show", f"{args.base_ref}:{rec['rel']}/manifest.json"],
                    cwd=str(REPO_ROOT),
                    capture_output=True,
                    text=True,
                )
                if res.returncode == 0 and res.stdout.strip():
                    base_manifest = tmp_dir / f"{rec['id']}-base.json"
                    base_manifest.write_text(res.stdout, encoding="utf-8")
            md_out = run_cmd(
                [sys.executable, "-B", inspector, "--diff", base_manifest, head_manifest, "--schema-compat", "--format", "markdown"],
                REPO_ROOT,
                dict(os.environ),
            )
            c1_out = run_cmd(
                [sys.executable, "-B", inspector, "--diff", base_manifest, head_manifest, "--schema-compat", "--format", "contract-v1"],
                REPO_ROOT,
                dict(os.environ),
            )
            md_sections.append(md_out.strip())
            md_sections.append("")
            contracts.append(json.loads(c1_out))

    md_path = Path(args.markdown_out)
    md_path.parent.mkdir(parents=True, exist_ok=True)
    md_path.write_text("\n".join(md_sections).strip() + "\n", encoding="utf-8", newline="\n")
    c_path = Path(args.contract_out)
    c_path.parent.mkdir(parents=True, exist_ok=True)
    c_path.write_text(format_json({"reports": contracts}), encoding="utf-8", newline="\n")
    print(f"Wrote permission diff report for {len(contracts)} plugin(s) -> {md_path}")
    return 0


def cmd_verify_market(args: argparse.Namespace) -> int:
    mpath = Path(args.market).resolve()
    spath = Path(args.sig).resolve()
    require(mpath.is_file() and spath.is_file(), "market.json and market.json.sig are required")
    doc = read_json(mpath)
    allowed_doc_keys = {"version", "kind", "signature", "items"}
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
    require(
        isinstance(doc, dict)
        and set(doc.keys()) <= allowed_doc_keys
        and doc.get("version") == 2
        and doc.get("kind") in ("", "plugins", None),
        "invalid custom market.json (unknown root keys or wrong version/kind)",
    )
    items = doc.get("items")
    require(isinstance(items, list) and len(items) >= 1, "custom market.json must contain >= 1 plugin item")
    for item in items:
        require(isinstance(item, dict), "custom market item must be an object")
        unknown_keys = set(item.keys()) - allowed_item_keys
        require(not unknown_keys, f"unknown wireCustomMarketItem keys forbidden by Host: {sorted(unknown_keys)}")
        pid = str(item.get("id", ""))
        require(not pid.startswith("aboard."), f"reserved namespace 'aboard.*' forbidden in custom market: {pid!r}")
        archives = item.get("archives")
        require(isinstance(archives, dict) and 1 <= len(archives) <= 5, f"invalid archives map for {pid!r}")
        for pname, pinfo in archives.items():
            require(pname in PLATFORMS and isinstance(pinfo, dict), f"invalid archive entry {pname!r}")
            require(set(pinfo.keys()) <= {"url", "sha256", "size"}, f"unknown archive keys for {pid} {pname}")
            require(str(pinfo.get("url", "")).startswith("https://"), f"non-HTTPS url for {pid} {pname}")
            require(DIGEST_PATTERN.fullmatch(str(pinfo.get("sha256", ""))) is not None, f"invalid sha256 for {pid} {pname}")
        plats = item.get("platforms")
        require(
            isinstance(plats, list)
            and 1 <= len(plats) <= 5
            and len(set(plats)) == len(plats)
            and all(p in archives for p in plats),
            f"invalid platforms array for {pid!r} (must be platform names matching archives keys)",
        )

    go_bin = shutil.which(args.go)
    require(go_bin is not None, f"Go executable not found: {args.go}")
    tool_dir = (REPO_ROOT / "tools/ledgersign").resolve()
    cmd: list[str | Path] = [
        go_bin,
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
    if args.pub_key:
        cmd.extend(["-pub-key", args.pub_key.strip()])
    else:
        cmd.extend(["-keys", Path(args.keys).resolve()])
    with tempfile.TemporaryDirectory(prefix=".verify-custom-market-") as tmp:
        out = run_cmd(cmd, tool_dir, isolated_go_env(Path(tmp), goproxy="off")).strip()
    require(out.startswith("verified-custom-market "), f"unexpected ledgersign output: {out!r}")
    print(f"Verified custom market ({len(items)} plugin(s)): {out}")
    return 0


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description=__doc__)
    sub = p.add_subparsers(dest="cmd", required=True)

    p_pp = sub.add_parser("check-protected-paths")
    p_pp.add_argument("--base")
    p_pp.add_argument("--head")
    p_pp.add_argument("--staged", action="store_true")
    p_pp.add_argument("--paths", nargs="*")
    p_pp.set_defaults(func=cmd_check_protected_paths)

    p_cp = sub.add_parser("check-plugins")
    p_cp.set_defaults(func=cmd_check_plugins)

    p_vs = sub.add_parser("validate-spec")
    p_vs.add_argument("--spec", required=True)
    p_vs.add_argument("--branch-name", default="")
    p_vs.add_argument("--pr-title", default="")
    p_vs.add_argument("--github-output")
    p_vs.set_defaults(func=cmd_validate_spec)

    p_bp = sub.add_parser("build-plugins")
    p_bp.add_argument("--all", action="store_true")
    p_bp.add_argument("--plugin-dir")
    p_bp.add_argument("--platforms", default="all")
    p_bp.add_argument("--dual-cache", action="store_true")
    p_bp.add_argument("--out", required=True)
    p_bp.add_argument("--sdk-cache")
    p_bp.add_argument("--fetch-locked-sdks", action="store_true")
    p_bp.add_argument("--release-base-url")
    p_bp.add_argument("--write-market")
    p_bp.add_argument("--go", default="go")
    p_bp.set_defaults(func=cmd_build_plugins)

    p_au = sub.add_parser("audit-plugin")
    p_au.add_argument("--all", action="store_true")
    p_au.add_argument("--plugin-dir")
    p_au.add_argument("--govulncheck", default="")
    p_au.add_argument("--json-out")
    p_au.set_defaults(func=cmd_audit_plugin)

    p_pd = sub.add_parser("permission-diff")
    p_pd.add_argument("--base-ref", default="")
    p_pd.add_argument("--all", action="store_true")
    p_pd.add_argument("--plugin-dir")
    p_pd.add_argument("--markdown-out", required=True)
    p_pd.add_argument("--contract-out", required=True)
    p_pd.set_defaults(func=cmd_permission_diff)

    p_vm = sub.add_parser("verify-market")
    p_vm.add_argument("--market", required=True)
    p_vm.add_argument("--sig", required=True)
    kg = p_vm.add_mutually_exclusive_group(required=True)
    kg.add_argument("--pub-key")
    kg.add_argument("--keys")
    p_vm.add_argument("--go", default="go")
    p_vm.set_defaults(func=cmd_verify_market)
    return p


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return args.func(args)
    except MarketError as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
