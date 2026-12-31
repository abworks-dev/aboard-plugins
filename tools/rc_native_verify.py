"""Verify the manually selected RC against native builds. No signing or publication."""
from __future__ import annotations

import argparse
import io
import json
import os
from pathlib import Path
import platform
import secrets
import struct
import subprocess
import sys
import tempfile
import zipfile

if __package__:
    from . import plugin_ctl as ctl, release_candidate as rc
else:
    import plugin_ctl as ctl
    import release_candidate as rc


SOURCE = "windows-amd64"
TARGETS = (SOURCE, "linux-arm64", "darwin-arm64", "darwin-amd64")
APPROVED = "8ae768fc9636ce268871599ddf5b38bfa15470f83bd48600a96564a4d6463374"
GO_VERSION = "go1.27.5"

# The standard build probes the Eino runtime, five notification adapters and
# the seven-package knowledge matrix on GOHOSTOS/GOHOSTARCH. These eight
# packages need separate checks against workers extracted from the frozen ZIPs.
HELLO_ONLY = {
    "aboard.knowledge.connector.external": ("external.knowledge.convert-dsl", b"external knowledge connector worker failed\n"),
    "aboard.workflow.adapter.n8n": ("n8n.workflow.inspect", b"n8n workflow adapter worker failed\n"),
    "aboard.workflow.converter.dsl": ("dsl.convert-workflow", b"workflow dsl converter worker failed\n"),
}
KNOWLEDGE = {
    "aboard.knowledge.embedding.gateway": (
        "embed_worker_test.go", "TestEndToEndPreparePackAndScoreQuery", 'strings.Repeat("1", 64)',
        ["prepare-batches", "prepare-batches", "pack-embeddings", "score-query"]),
}


def hello_only(worker: Path, action: str, eof_message: bytes, manifest: dict, env: dict) -> None:
    """Send exactly one SDK v2 hello. EOF deliberately replaces the invoke packet."""
    ctl.require(sum(item["id"] == action for item in manifest["actions"]) == 1, "unknown handshake action")
    call = {"operationId": secrets.token_hex(16), "generation": secrets.token_hex(16), "actionId": action}
    hello = dict(protocol="aboard.tool/2", kind="hello", direction="host", sequence=1, call=call)
    if manifest.get("maxFrameBytes", 1 << 20) != 1 << 20:
        hello["maxFrameBytes"] = manifest["maxFrameBytes"]
    raw = json.dumps(hello, separators=(",", ":")).encode()
    result = subprocess.run([str(worker)], cwd=worker.parent, env=env, input=struct.pack(">I", len(raw)) + raw,
                            capture_output=True, timeout=30)
    data = result.stdout
    ctl.require(result.returncode == 1 and result.stderr == eof_message and 4 < len(data) <= 1028 and
                struct.unpack(">I", data[:4])[0] == len(data) - 4, f"{action}: unexpected handshake framing or exit")
    ready = dict(hello, direction="plugin", kind="ready", sequence=2)
    ctl.require(json.loads(data[4:]) == ready, "ready did not match the original hello")


# Only the scratch copy of each existing Go test uses this transport. Keep the
# fixture's synthetic vectors, source ACLs, determinism and citation assertions.
TRANSPORT = """package main
import ("bytes"; "context"; "encoding/json"; "errors"; "fmt"; "os"; "os/exec"; "time"; SDK_IMPORT)
func rcExchange(parent context.Context, frame REQUEST) (out RESPONSE, err error) {
    ctx, cancel := context.WithTimeout(parent, 20*time.Second)
    defer cancel()
    if frame.PackageDigest != os.Getenv("ABOARD_RC_PIN") { return out, errors.New("unexpected pin") }
    raw, err := json.Marshal(frame)
    if err != nil { return out, err }
    cmd := exec.CommandContext(ctx, os.Getenv("ABOARD_RC_WORKER"))
    cmd.Env = []string{"SystemRoot="+os.Getenv("SystemRoot"), "GOMAXPROCS=2", "HOME="+os.Getenv("HOME")}
    cmd.Stdin = bytes.NewReader(append(raw, 10))
    var diagnostics bytes.Buffer
    cmd.Stderr = &diagnostics
    b, err := cmd.Output()
    if err != nil || diagnostics.Len() != 0 || len(b) == 0 || b[len(b)-1] != 10 || bytes.Count(b, []byte{10}) != 1 {
        return out, errors.New("unclean worker process")
    }
    if json.Unmarshal(b, &out) != nil || out.Version != frame.Version || out.Operation != frame.Operation ||
        out.Generation != frame.Generation || out.PackageDigest != frame.PackageDigest ||
        out.ConfigurationDigest != frame.ConfigurationDigest || out.Status != "ok" {
        return out, errors.New("response does not match request")
    }
    fmt.Println("rc-worker:", frame.Operation)
    return out, nil
}
"""


def check_frames(text: str, test: str, operations: list[str]) -> None:
    lines = text.splitlines()
    observed = [line.removeprefix("rc-worker: ") for line in lines if line.startswith("rc-worker: ")]
    ctl.require(observed == operations and "PASS" in lines and "--- SKIP:" not in text and
                any(line.startswith(f"--- PASS: {test} (") for line in lines), f"incomplete worker probe: {test}")


def stage_knowledge_fixture(source: Path, row: dict, record: dict) -> tuple[str, list[str]]:
    """Redirect exactly the selected fixture calls, never the plugin under test."""
    filename, test, placeholder, operations = KNOWLEDGE[row["id"]]
    ctl.copy_plugin_sources(record["dir"], source)
    path = source / filename
    text = path.read_text(encoding="utf8")
    start = text.index("func " + test + "(")
    end = text.index("\nfunc ", start + 1)
    gateway = filename == "embed_worker_test.go"
    call = ":= " + ("handleGateway" if gateway else "handle") + "(context.Background(),"
    # Retrieval runs the same call for two formats. Refuse fixture drift rather
    # than silently falling back to a test of only the in-process handler.
    ctl.require(text[:start].count(placeholder) == 1 and text[start:end].count(call) == (4 if gateway else 1),
                f"review synthetic fixture before probing {test}")
    body = text[start:end].replace(call, ":= rcExchange(context.Background(),")
    body = body.replace('"text-embedding-3-small"', '"synthetic-local"')
    path.write_text(text[:start].replace(placeholder, json.dumps(row["sha256"])) + body + text[end:], encoding="utf8")
    prefix = "Gateway" if gateway else "knowledge.Plugin"
    sdk = "" if gateway else 'knowledge "github.com/abworks-dev/aboard-host/pluginsdk/knowledge"'
    helper = TRANSPORT.replace("SDK_IMPORT", sdk).replace("REQUEST", prefix + "Request").replace("RESPONSE", prefix + "Result")
    with (source / "rc_transport_test.go").open("x", encoding="utf8") as file:
        file.write(helper)
    return test, operations


def knowledge_probe(work: Path, worker: Path, row: dict, record: dict, proxy: Path, cache: Path, env: dict) -> list[str]:
    source = work / "source"
    test, operations = stage_knowledge_fixture(source, row, record)
    driver = work / ("driver.exe" if os.name == "nt" else "driver")
    offline = ctl.isolated_go_env(cache, goproxy=proxy.as_uri())
    before = [(source / n).read_bytes() for n in ("go.mod", "go.sum")]
    ctl.run_cmd(["go", "mod", "download"], source, offline)
    offline["GOPROXY"] = "off"
    ctl.run_cmd(["go", "mod", "verify"], source, offline)
    ctl.require(before == [(source / n).read_bytes() for n in ("go.mod", "go.sum")], "probe changed locked inputs")
    ctl.run_cmd(["go", "test", "-c", "-trimpath", "-mod=readonly", "-o", driver, "."], source, offline)
    child = dict(env, ABOARD_RC_WORKER=str(worker), ABOARD_RC_PIN=row["sha256"])
    run = subprocess.run([str(driver), "-test.v", "-test.count=1", "-test.timeout=100s", f"-test.run=^{test}$"],
                         cwd=work, env=child, stdin=subprocess.DEVNULL, capture_output=True, timeout=110)
    ctl.require(run.returncode == 0 and not run.stderr, f"packaged worker failed: {test}")
    check_frames(run.stdout.decode("utf8"), test, operations)
    return operations


def probe_extra(directory: Path, target: str, rows: list[dict], records: list[dict]) -> dict:
    native = [row for row in rows if row["platform"] == target]
    wanted = HELLO_ONLY.keys() | KNOWLEDGE.keys()
    ctl.require(len(native) == len({row["id"] for row in native}) == 21 and
                wanted.issubset({row["id"] for row in native}), "unexpected native probe coverage")
    by_id = {rec["id"]: rec for rec in records}
    sdks = ctl.validate_repo_independence()
    frames = {}
    handshakes = {}
    with tempfile.TemporaryDirectory(prefix="rc-worker-") as tmp:
        root = Path(tmp).resolve()
        proxy = root / "proxy"
        ctl.stage_sdk_proxy(proxy, sdks, ["knowledge"])
        for row in native:
            key = row["id"]
            if key not in wanted:
                continue
            archive = directory / row["archive"]
            ctl.check_regular_file(archive, directory)
            raw = archive.read_bytes()
            ctl.require(ctl.sha256_bytes(raw) == row["sha256"], "archive changed before runtime check")
            work = root / key
            home = work / "empty-home"
            home.mkdir(parents=True)
            worker = work / ("worker.exe" if target == SOURCE else "worker")
            with zipfile.ZipFile(io.BytesIO(raw)) as z:
                data = z.read(worker.name)
                manifest = json.loads(z.read("manifest.json"))
            ctl.require(ctl.sha256_bytes(data) == row["workerSha256"], "worker changed before runtime check")
            worker.write_bytes(data)
            worker.chmod(0o700)
            env = {k: os.environ[k] for k in ("SystemRoot", "WINDIR") if k in os.environ}
            env.update(HOME=str(home), USERPROFILE=str(home), APPDATA=str(home), LOCALAPPDATA=str(home),
                       TMPDIR=str(work), TEMP=str(work), TMP=str(work), GOMAXPROCS="2")
            if key in HELLO_ONLY:
                action, eof_message = HELLO_ONLY[key]
                hello_only(worker, action, eof_message, manifest, env)
                handshakes[key] = action
            else:
                frames[key] = knowledge_probe(work, worker, row, by_id[key], proxy, root / "go", env)
            ctl.require(not list(home.iterdir()) and ctl.sha256_bytes(worker.read_bytes()) == row["workerSha256"],
                        f"unexpected worker side effect: {key}")
    return {"syntheticFrames": frames, "helloOnlyNoInvoke": handshakes}


def host_check(target: str, digest: str) -> None:
    ctl.require(digest.lower() == APPROVED, "unapproved RC digest")
    os_name = platform.system().lower()
    machine = platform.machine().lower()
    cpu = {"aarch64": "arm64", "arm64": "arm64", "amd64": "amd64", "x86_64": "amd64"}.get(machine)
    ctl.require(target in TARGETS and f"{os_name}-{cpu}" == target, "unexpected system or CPU")
    if "RUNNER_ARCH" in os.environ:
        ctl.require(os.environ["RUNNER_ARCH"] == ("ARM64" if cpu == "arm64" else "X64"), "runner CPU mismatch")
    if os_name == "darwin":
        def sysctl(key: str) -> str:
            return subprocess.check_output(["/usr/sbin/sysctl", "-in", key], text=True).strip()

        ctl.require(sysctl("sysctl.proc_translated") in ("", "0"), "translated macOS process")
        hardware = sysctl("hw.optional.arm64")
        ctl.require(hardware == "1" if cpu == "arm64" else hardware in ("", "0"), "Mac hardware mismatch")
    env = dict(os.environ, GOENV="off", GOTOOLCHAIN="local", GOWORK="off", GOPROXY="off", GOTELEMETRY="off")
    info = json.loads(subprocess.check_output(
        ["go", "env", "-json", "GOHOSTOS", "GOHOSTARCH", "GOVERSION"], env=env,
    ))
    ctl.require(info["GOVERSION"] == GO_VERSION and f"{info['GOHOSTOS']}-{info['GOHOSTARCH']}" == target,
                "Go host or version mismatch")


def approved_rows(path: Path, digest: str, target: str) -> list[dict]:
    ctl.check_regular_file(path, path.parent)
    raw = path.read_bytes()
    ctl.require(digest.lower() == APPROVED == ctl.sha256_bytes(raw), "frozen manifest digest mismatch")
    doc = json.loads(raw)
    ctl.require(doc["hostPlatform"] == SOURCE and doc["goVersion"] == GO_VERSION, "unexpected RC origin")
    rows = doc["packages"]
    selected = rows if target == SOURCE else [row for row in rows if row["platform"] == target]
    ctl.require(bool(selected), "no frozen rows for platform")
    return selected


def verify_system_signature(directory: Path, row: dict) -> None:
    # Verify the same bytes that passed the package, manifest and CodeDirectory checks.
    archive = directory / row["archive"]
    ctl.check_regular_file(archive, directory)
    raw = archive.read_bytes()
    ctl.require(ctl.sha256_bytes(raw) == row["sha256"], "archive changed before system verification")
    with zipfile.ZipFile(io.BytesIO(raw)) as z:
        data = z.read("worker")
    ctl.require(ctl.sha256_bytes(data) == row["workerSha256"], "worker changed before system verification")
    with tempfile.TemporaryDirectory(prefix="rc-check-", dir=directory) as tmp:
        worker = Path(tmp) / "worker"
        worker.write_bytes(data)
        worker.chmod(0o700)
        subprocess.run(["/usr/bin/codesign", "--verify", "--strict", "--verbose=2", str(worker)], check=True)


def verify(target: str, directory: Path, frozen: Path, digest: str, *, extra: bool = False) -> dict:
    expected = approved_rows(frozen, digest, target)
    manifest = directory / "build-manifest.json"
    ctl.check_regular_file(manifest, directory)
    raw = manifest.read_bytes()
    doc = json.loads(raw)
    ctl.require(doc.get("hostPlatform") == target and doc.get("goVersion") == GO_VERSION, "unexpected build origin")
    ctl.require(doc.get("packages") == expected, "native package list differs from frozen RC")
    if target == SOURCE:
        ctl.require(ctl.sha256_bytes(raw) == APPROVED, "handoff must be the original manifest bytes")
    records = ctl.load_and_validate_plugins()
    if target != SOURCE:
        records = [dict(rec, platforms=[target]) for rec in records if target in rec["platforms"]]
    ledger, yanked, _ = ctl.load_and_validate_release_ledger()
    result = rc.check_directory(directory, records, ledger, yanked)
    ctl.require(result["manifestSha256"] == ctl.sha256_bytes(raw), "native manifest changed")
    ctl.require(not result["hostCompatibilityBlockers"], "macOS structural verification failed")
    checked = 0
    if target.startswith("darwin-"):
        for row in expected:
            verify_system_signature(directory, row)
            checked += 1
    summary = {"host": target, "verifiedArchives": result["verifiedArchives"], "codesignChecks": checked,
               "frozenDigest": APPROVED, "nativeManifestDigest": result["manifestSha256"],
               "scope": "no release approval or notarization"}
    if extra:
        summary["additionalNativeProbes"] = probe_extra(directory, target, expected, records)
    return summary


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--target", choices=TARGETS, required=True)
    parser.add_argument("--sha256", required=True)
    parser.add_argument("--dir", type=Path)
    parser.add_argument("--frozen", type=Path)
    parser.add_argument("--probe-extra", action="store_true", help="Run three synthetic worker tests and five hello-only checks")
    args = parser.parse_args()
    try:
        host_check(args.target, args.sha256)
        if args.target == SOURCE:
            ctl.require(args.frozen is None, "handoff cannot use an external manifest")
        else:
            ctl.require(args.frozen is not None, "native job requires the frozen manifest")
            approved_rows(args.frozen, args.sha256, args.target)
        if args.dir is None:
            ctl.require(not args.probe_extra, "--probe-extra requires --dir")
            print("Native preflight passed:", args.target)
        else:
            frozen = args.frozen or args.dir / "build-manifest.json"
            print(json.dumps(verify(args.target, args.dir, frozen, args.sha256, extra=args.probe_extra), sort_keys=True))
        return 0
    except (ctl.GuardError, ValueError, KeyError, OSError, subprocess.SubprocessError, zipfile.BadZipFile) as exc:
        print(f"Native verification failed: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
