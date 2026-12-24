#!/usr/bin/env python3
"""Unified engineering, compliance guard, reproducible builder, and market generator for aboard-plugins."""

from __future__ import annotations

import argparse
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
from zipfile import ZipFile

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from tools.probes import knowledge_matrix, workflow_runtime  # noqa: E402

OFFICIAL_SOURCE_PREFIX = "github.com/abworks-dev/aboard-plugins/"
PLATFORMS = ("windows-amd64", "linux-amd64")
ALLOWED_CATEGORIES = {
    "workflow-engine": {"aboard.workflow-runtime/1", "aboard.workflow-studio/1"},
    "knowledge-capability": {"aboard.knowledge-runtime/1"},
    "agent-runtime": {"aboard.agent-runtime/1"},
    "business": {"aboard.tool/2"},
}
ALLOWED_SPDX = {"Apache-2.0", "MIT", "BSD-3-Clause"}
ID_PATTERN = re.compile(r"^[a-z][a-z0-9]*(?:[.-][a-z][a-z0-9]*)*$")
SEMVER_PATTERN = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$")
TAG_PATTERN = re.compile(r"^[a-z0-9][a-z0-9-]{0,62}$")
RELEASE_TAG_PATTERN = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
DIGEST_PATTERN = re.compile(r"^[0-9a-f]{64}$")
BUILD_FLAGS = ("-mod=readonly", "-trimpath", "-buildvcs=false")


class GuardError(RuntimeError):
    """Raised when any static, reproducible-build, or drift guard fails."""


def require(condition: bool, message: str) -> None:
    if not condition:
        raise GuardError(message)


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
    scan_roots = [repo_root / "plugins", repo_root / "templates"]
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
    check_regular_file(license_path, repo_root)
    check_regular_file(notice_path, repo_root)
    require("Apache License" in license_path.read_text(encoding="utf-8"), "root LICENSE must contain Apache-2.0 text")
    notice_text = notice_path.read_text(encoding="utf-8")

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

        allowed_manifest_keys = {"format", "id", "version", "publisher", "source", "license", "actions", "domains", "dependencies"}
        require(
            set(manifest.keys()) <= allowed_manifest_keys,
            f"{rel}/manifest.json must omit hardcoded platform/workerSha256 and unknown keys: {set(manifest.keys()) - allowed_manifest_keys}",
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
            require(isinstance(dom, dict) and set(dom.keys()) == {"id", "label", "contract"}, f"{rel}: invalid domain entry")
            require(ID_PATTERN.fullmatch(dom["id"]), f"{rel}: invalid domain id {dom['id']!r}")
            require(dom["contract"] in ALLOWED_CATEGORIES[category], f"{rel}: domain contract {dom['contract']!r} incompatible with category {category!r}")
            domain_ids.append(dom["id"])
            if dom["contract"] not in contracts:
                contracts.append(dom["contract"])
        if actions and "aboard.tool/2" not in contracts:
            contracts.append("aboard.tool/2")

        title = str(meta.get("title", "")).strip()
        summary = str(meta.get("summary", "")).strip()
        require(1 <= len(title) <= 512 and 1 <= len(summary) <= 4096, f"{rel}: missing or oversized title/summary")
        tags = meta.get("tags", [])
        require(isinstance(tags, list) and 1 <= len(tags) <= 16 and len(set(tags)) == len(tags), f"{rel}: invalid tags list")
        for tag in tags:
            require(isinstance(tag, str) and TAG_PATTERN.fullmatch(tag), f"{rel}: invalid tag {tag!r}")
        platforms = meta.get("platforms", [])
        require(
            isinstance(platforms, list) and 1 <= len(platforms) <= 2 and len(set(platforms)) == len(platforms) and all(p in PLATFORMS for p in platforms),
            f"{rel}: invalid platforms {platforms!r}",
        )
        compat = meta.get("compatibility", {})
        require(
            isinstance(compat, dict) and compat.get("pluginFormat") == "aboard.plugin.v2" and compat.get("platformSdk") == "v2.4.0",
            f"{rel}: compatibility must target aboard.plugin.v2 and platformSdk v2.4.0",
        )
        build_cfg = meta.get("build", {})
        require(isinstance(build_cfg, dict) and isinstance(build_cfg.get("entry"), str) and isinstance(build_cfg.get("sdks"), list), f"{rel}: missing build config")
        if build_cfg.get("thirdPartyProxy"):
            require(pid in notice_text, f"{rel}: plugin with third-party dependencies must be attributed in root NOTICE ({pid})")

        changelog_text = (pdir / "CHANGELOG.md").read_text(encoding="utf-8")
        require(f"[{version}]" in changelog_text, f"{rel}: CHANGELOG.md must document current version [{version}]")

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
                "manifest": manifest,
                "meta": meta,
                "build": build_cfg,
            }
        )
    records.sort(key=lambda r: r["id"])
    return records


def generate_market_doc(records: list[dict]) -> dict:
    return {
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
                "platforms": r["platforms"],
            }
            for r in records
        ],
    }


def validate_market_and_release_ledger(records: list[dict], repo_root: Path = REPO_ROOT, *, require_ledger: bool = False) -> None:
    """Guard 4: Verify market.json zero-drift and release/plugins.json integrity."""
    market_path = repo_root / "market.json"
    check_regular_file(market_path, repo_root)
    expected = format_json(generate_market_doc(records))
    actual = market_path.read_text(encoding="utf-8").replace("\r\n", "\n")
    require(
        actual == expected,
        "market.json differs from plugin descriptors; run `python -B tools/plugin_ctl.py sync-market`",
    )

    ledger_path = repo_root / "release/plugins.json"
    if not ledger_path.exists():
        require(not require_ledger, "missing release/plugins.json")
        return
    check_regular_file(ledger_path, repo_root)
    ledger = read_json(ledger_path)
    require(isinstance(ledger, dict) and ledger.get("version") == 1 and isinstance(ledger.get("packages"), list), "invalid release/plugins.json")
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
    if require_ledger:
        for r in records:
            for plat in r["platforms"]:
                require((r["id"], r["version"], plat) in by_key, f"missing release ledger entry for {r['id']}@{r['version']} ({plat})")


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
        if rel.endswith((".go", ".mod", ".sum")) or rel == "manifest.json":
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
        packed_sha = run_cmd(
            [cli, "pack", "-manifest", src_dir / "manifest.json", "-worker", worker_path, "-platform", platform, "-out", archive_path],
            pwork,
            offline_env,
        ).strip()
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
        with ZipFile(BytesIO(archive_bytes)) as zf:
            require(zf.namelist() == ["manifest.json", worker_name], f"{archive_name}: unexpected ZIP layout {zf.namelist()}")
            require(zf.read(worker_name) == worker_bytes, f"{archive_name}: packaged worker bytes differ")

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
    if slug == "workflow/eino-engine":
        workflow_runtime.check(isolated_worker, archive_sha)
    elif slug == "workflow/studio":
        minimal_env = {k: os.environ[k] for k in ("SystemRoot", "WINDIR") if k in os.environ}
        minimal_env.update({"HOME": str(clean_home), "USERPROFILE": str(clean_home), "TEMP": str(clean_home), "TMP": str(clean_home)})
        manifest_out = json.loads(run_cmd([isolated_worker, "--manifest"], probe_dir, minimal_env))
        require(
            manifest_out.get("package", {}).get("packageId") == "aboard.workflow.studio"
            and manifest_out.get("package", {}).get("version") == record["version"],
            "Studio --manifest handshake mismatch",
        )
        test_env = dict(offline_env, ABOARD_STUDIO_TEST_WORKER=str(isolated_worker), HOME=str(clean_home), USERPROFILE=str(clean_home))
        run_cmd([go_bin, "test", "-mod=readonly", "-count=1", f"-ldflags={ldflags}", "./..."], src_dir, test_env)
    elif slug == "agent/eino-adk":
        test_env = dict(offline_env, ABOARD_EINO_WORKER=str(isolated_worker), HOME=str(clean_home), USERPROFILE=str(clean_home))
        run_cmd([go_bin, "test", "-mod=readonly", "-count=1", "./..."], src_dir, test_env)
        require(list(clean_home.iterdir()) == [], "agent/eino-adk worker wrote unexpected files to HOME")


def cmd_check(args: argparse.Namespace) -> int:
    validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
    validate_market_and_release_ledger(records, REPO_ROOT, require_ledger=args.require_ledger)
    print(f"All static, license, independence, and zero-drift guards passed ({len(records)} official plugins).")
    return 0


def cmd_sync_market(_args: argparse.Namespace) -> int:
    validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
    market_path = REPO_ROOT / "market.json"
    market_path.write_text(format_json(generate_market_doc(records)), encoding="utf-8", newline="\n")
    print(f"Generated market.json v2 ({len(records)} plugins, SHA-256 {sha256_bytes(market_path.read_bytes())}).")
    return 0


def update_release_ledger(built: list[dict], release_tag: str, *, replace_unreleased: bool) -> None:
    require(RELEASE_TAG_PATTERN.fullmatch(release_tag), f"invalid release tag: {release_tag!r}")
    ledger_path = REPO_ROOT / "release/plugins.json"
    existing_map: dict[tuple[str, str, str], dict] = {}
    if ledger_path.exists():
        doc = read_json(ledger_path)
        if isinstance(doc, dict) and isinstance(doc.get("packages"), list):
            for entry in doc["packages"]:
                existing_map[(entry["id"], entry["version"], entry["platform"])] = entry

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
    ledger_path.parent.mkdir(parents=True, exist_ok=True)
    ledger_path.write_text(format_json({"version": 1, "packages": ordered}), encoding="utf-8", newline="\n")


def cmd_build(args: argparse.Namespace) -> int:
    sdks = validate_repo_independence(REPO_ROOT)
    records = load_and_validate_plugins(REPO_ROOT)
    validate_market_and_release_ledger(records, REPO_ROOT, require_ledger=False)

    if args.all:
        selected = records
    else:
        by_slug = {r["slug"]: r for r in records}
        by_id = {r["id"]: r for r in records}
        selected = []
        for token in args.plugin:
            rec = by_slug.get(token) or by_id.get(token)
            require(rec is not None, f"unknown plugin {token!r}; valid slugs: {sorted(by_slug)}")
            if rec not in selected:
                selected.append(rec)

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
        (staged_out / "build-manifest.json").write_text(
            format_json({"goVersion": go_ver, "hostPlatform": host_platform, "packages": all_built}),
            encoding="utf-8",
            newline="\n",
        )
        shutil.move(str(staged_out), str(out_dir))

    if args.record_release_tag:
        update_release_ledger(all_built, args.record_release_tag, replace_unreleased=args.replace_unreleased)
        print(f"Recorded {len(all_built)} packages in release/plugins.json under tag {args.record_release_tag!r}.")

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
            worker = root / ("worker.exe" if goos == "windows" else "worker")
            run_cmd([go_bin, "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", worker, "."], project, dict(env, GOOS=goos, GOARCH=goarch))
            out_zip = root / f"acme.text-metrics-1.0.0-{platform}.zip"
            pin = run_cmd([cli, "pack", "-manifest", project / "manifest.json", "-worker", worker, "-platform", platform, "-out", out_zip], project, env).strip()
            run_cmd([cli, "validate", "-package", out_zip, "-sha256", pin], project, env)
            run_cmd([cli, "test", "-package", out_zip, "-sha256", pin, "-vectors", project / "vectors.json"], project, env)
            print(f"[OK] Starter template {platform} packed & vector-tested: sha256={pin} (host={host_platform})")
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    p_check = sub.add_parser("check", help="Run static independence, capability, license, and zero-drift guards")
    p_check.add_argument("--require-ledger", action="store_true", help="Require release/plugins.json to cover all plugin platforms")
    p_check.set_defaults(func=cmd_check)

    p_sync = sub.add_parser("sync-market", help="Regenerate market.json v2 from plugins/<domain>/<slug>")
    p_sync.set_defaults(func=cmd_sync_market)

    p_build = sub.add_parser("build", help="Dual-cache offline reproducible build and live worker probes")
    target = p_build.add_mutually_exclusive_group(required=True)
    target.add_argument("--all", action="store_true", help="Build all official plugins")
    target.add_argument("--plugin", action="append", help="Plugin slug (e.g. workflow/eino-engine) or ID")
    p_build.add_argument("--platform", choices=("all", *PLATFORMS), default="all")
    p_build.add_argument("--go", default="go", help="Go 1.27.x executable")
    p_build.add_argument("--module-proxy", type=Path, help="Offline Go module download cache directory")
    p_build.add_argument("--fetch-public", action="store_true", help="Allow go mod download from proxy.golang.org before offline build (CI)")
    p_build.add_argument("--skip-probes", action="store_true", help="Skip live worker runtime probes")
    p_build.add_argument("--out", type=Path, required=True, help="Fresh output directory for verified ZIPs and SHA256SUMS")
    p_build.add_argument("--record-release-tag", help="Record built archive digests in release/plugins.json under this release tag")
    p_build.add_argument("--replace-unreleased", action="store_true", help="Allow updating existing pre-tag entries in release/plugins.json")
    p_build.set_defaults(func=cmd_build)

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
