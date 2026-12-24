"""Run two disposable Windows SAG Wiki instances against synthetic documents."""

import argparse
from contextlib import contextmanager, ExitStack
import ctypes
from ctypes import wintypes
from hashlib import file_digest, sha256
import json
import os
from pathlib import Path
import socket
import subprocess
from tempfile import TemporaryDirectory
from time import monotonic, sleep

from adapter import Passage, SagClient, SagError, Scope, Snapshot


LOCK = json.loads((Path(__file__).resolve().parent / "upstream.lock.json").read_bytes())


def check(condition: bool, message: str) -> None:
    if not condition:
        raise RuntimeError(message)


def wait_for(predicate, description: str, seconds: float = 15):
    deadline = monotonic() + seconds
    while monotonic() < deadline:
        if result := predicate():
            return result
        sleep(0.15)
    raise RuntimeError(f"timed out waiting for {description}")


def free_port() -> int:
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def listeners(port: int) -> set[tuple[str, int]]:
    netstat = Path(os.environ["SystemRoot"]) / "System32/netstat.exe"
    result = subprocess.run([netstat, "-ano", "-p", "tcp"], capture_output=True,
                            check=True, timeout=5, creationflags=subprocess.CREATE_NO_WINDOW)
    entries = set()
    # Windows' netstat emits OEM code-page bytes even when Python's locale is UTF-8.
    for line in result.stdout.decode("oem", errors="replace").splitlines():
        fields = line.split()
        if (len(fields) == 5 and fields[0] == "TCP" and fields[2] == "0.0.0.0:0"
                and fields[1].endswith(f":{port}")):
            entries.add((fields[1], int(fields[4])))
    return entries


def listener_pid(port: int) -> int | None:
    entries = listeners(port)
    if not entries:
        return None
    check(len(entries) == 1, "multiple listeners on the fixture port")
    endpoint, pid = entries.pop()
    check(endpoint == f"127.0.0.1:{port}", "SAG bound outside Windows loopback")
    return pid


@contextmanager
def process_wait_handle(pid: int):
    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel.OpenProcess.argtypes = [wintypes.DWORD, wintypes.BOOL, wintypes.DWORD]
    kernel.OpenProcess.restype = wintypes.HANDLE
    kernel.WaitForSingleObject.argtypes = [wintypes.HANDLE, wintypes.DWORD]
    kernel.WaitForSingleObject.restype = wintypes.DWORD
    kernel.CloseHandle.argtypes = [wintypes.HANDLE]
    handle = kernel.OpenProcess(0x00100000, False, pid)  # SYNCHRONIZE
    if not handle:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        yield lambda: kernel.WaitForSingleObject(handle, 0) == 0
    finally:
        kernel.CloseHandle(handle)


class Fixture:
    def __init__(self, executable: Path, base: Path, name: str, marker: str):
        self.directory = base / name
        self.root = self.directory / "documents"
        self.root.mkdir(parents=True)
        scratch = self.directory / "scratch"
        scratch.mkdir()
        self.state = self.directory / "state"
        self.executable = executable
        self.port = free_port()
        # Windows known-folder discovery needs the real profile context. Do not
        # inherit arbitrary variables (which may include credentials). SAG's
        # state override and process-local TEMP keep every generated file here.
        allowed = {"SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "COMSPEC", "PATHEXT", "PATH",
                   "PROGRAMDATA", "PROGRAMFILES", "PROGRAMFILES(X86)", "PUBLIC", "ALLUSERSPROFILE",
                   "USERNAME", "USERDOMAIN", "USERDOMAIN_ROAMINGPROFILE", "USERPROFILE", "HOME",
                   "APPDATA", "LOCALAPPDATA", "HOMEDRIVE", "HOMEPATH", "SESSIONNAME",
                   "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE", "COMPUTERNAME", "OS"}
        self.env = {key: value for key, value in os.environ.items() if key.upper() in allowed}
        self.env.update({"TEMP": str(scratch), "TMP": str(scratch)})
        self.env["SAG_DATA_DIR"] = str(self.state)
        content = f"# Fixture guide\n\n{marker} dossier identifies zone {name}.\n"
        document = self.root / "guide.md"
        # Exercise the Windows line-ending form on a real native index/query.
        data = content.replace("\n", "\r\n").encode("utf-8")
        self.original = data
        document.write_bytes(data)
        self.scope = Scope(self.root, {document.name: Snapshot(name, "fixture-v1", sha256(data).hexdigest())})

    def cli(self, *args: str, required: bool = True) -> str:
        result = subprocess.run([self.executable, *args], cwd=self.directory, env=self.env,
                                capture_output=True, encoding="utf-8", timeout=15,
                                creationflags=subprocess.CREATE_NO_WINDOW)
        if result.returncode != 0 and required:
            raise RuntimeError(f"SAG fixture command {args[:2]} failed ({result.returncode})")
        return result.stdout

    @contextmanager
    def running(self):
        with ExitStack() as processes:
            stopped = None
            try:
                self.cli("api", "start", "--host", "127.0.0.1", "--port", str(self.port))
                pid = wait_for(lambda: listener_pid(self.port), "SAG loopback listener")
                stopped = processes.enter_context(process_wait_handle(pid))
                service = json.loads(self.cli("service", "status"))
                check(service["pid"] == pid and Path(service["executable"]) == self.executable
                      and Path(service["data_directory"]) == self.state,
                      "SAG status does not identify the fixture's listener, executable and data directory")
                api = json.loads(self.cli("api", "status", "--json"))
                check(api["enabled"] is True and api["running"] is True and api["host"] == "127.0.0.1"
                      and api["port"] == self.port and api["autostart"] is False
                      and api["lan_urls"] == [] and api["mcp_lan_urls"] == [],
                      "SAG API did not retain the private loopback configuration")
                # Scope creation needs an indexed/registered directory. Observe status
                # on an independent fresh directory before giving the fixture any roots.
                self.cli("add", str(self.root), "--types", "md,txt", "--timeout", "12", "--json")
                config = json.loads(self.cli("api", "key", "create", "--name", "test-scope",
                                             "--path", str(self.root), "--json"))
                client = SagClient(self.port, config["key"])
                yield client, pid, config["id"]
            finally:
                try:
                    self.cli("api", "stop", required=False)
                except subprocess.TimeoutExpired:
                    pass
                finally:
                    self.cli("service", "stop")
                if stopped:
                    wait_for(stopped, "fixture service process exit")
                wait_for(lambda: not listeners(self.port), "fixture loopback port closure")


def expected_denial(action, status: int, description: str) -> None:
    try:
        action()
    except SagError as exc:
        check(f"HTTP {status}" in str(exc), f"{description} failed for a reason other than HTTP {status}")
    else:
        raise RuntimeError(f"{description} unexpectedly succeeded")


def run(executable: Path, evidence: Path) -> None:
    check(os.name == "nt", "this fixture uses the Windows amd64 candidate")
    with executable.open("rb") as stream:
        check(file_digest(stream, "sha256").hexdigest() == LOCK["windows-amd64"]["sha256"],
              "executable SHA-256 differs from the upstream asset lock")
    with TemporaryDirectory(prefix="sag-fixture-", dir=evidence) as managed_dir:
        observations = run_fixtures(executable, Path(managed_dir).resolve())
    print(json.dumps(observations, indent=2))


def run_fixtures(executable: Path, base: Path) -> dict:
    a = Fixture(executable, base, "amber", "Kestrelneedle")
    b = Fixture(executable, base, "violet", "Otterledger")
    check(a.cli("--version").strip() == f"sag {LOCK['version']}", "native CLI version differs from the lock")
    with a.running() as (client_a, pid_a, _), b.running() as (client_b, pid_b, key_b):
        check(a.port != b.port and pid_a != pid_b and a.state.is_dir() and b.state.is_dir(),
              "fixture instances do not have separate listener processes and state")
        results = [search_fixture(a, client_a, "Kestrelneedle", "Otterledger"),
                   search_fixture(b, client_b, "Otterledger", "Kestrelneedle")]
        expected_denial(lambda: client_a.search(b.scope, "Otterledger"), 403, "cross-instance directory")
        expected_denial(lambda: client_b.search(a.scope, "Kestrelneedle"), 403, "reverse cross-instance directory")
        b.cli("api", "key", "revoke", key_b)
        expected_denial(lambda: client_b.status(b.scope), 401, "revoked fixture health credential")
        expected_denial(lambda: client_b.search(b.scope, "Otterledger"), 401, "revoked fixture search credential")
        check(listener_pid(b.port) == pid_b, "revocation unexpectedly stopped the upstream API")
        check(client_a.status(a.scope).api_healthy, "revoking another instance changed this instance")
    return {"runtime": LOCK["version"], "archiveSha256": LOCK["npm"]["sha256"],
            "executableSha256": LOCK["windows-amd64"]["sha256"],
            "scopeDenial": 403, "revokedKeyDenial": 401, "distinctProcesses": True,
            "loopbackOnly": True, "portsClosed": True, "processesExited": True,
            "sourceUnmodified": True, "nativeMetadata": ".sagignore",
            "instances": [{"zone": "amber", "pid": pid_a, "port": a.port},
                          {"zone": "violet", "pid": pid_b, "port": b.port}],
            "passages": results}


def search_fixture(fixture: Fixture, client: SagClient, query: str, other: str) -> dict:
    def ready():
        status = client.status(fixture.scope)
        return status if status.api_healthy and status.index_ready else None

    status = wait_for(ready, "index readiness")
    name = fixture.directory.name
    response = client.search(fixture.scope, query)
    expected = Passage(name, "fixture-v1", "guide.md", 3, 3, f"{query} dossier identifies zone {name}.")
    check(expected in response.passages, "expected exact source passage was not returned")
    check(client.search(fixture.scope, other).passages == (), "another instance's marker was searchable")
    check((fixture.root / "guide.md").read_bytes() == fixture.original,
          "native indexing modified a staged source document")
    check((fixture.root / ".sagignore").is_file(),
          "expected native index metadata in the writable fixture copy")
    return {"zone": name, "file": expected.filename, "line": expected.start_line,
            "sourceSha256": fixture.scope.sources[expected.filename].sha256,
            "contentSha256": sha256(expected.content.encode("utf-8")).hexdigest(),
            "indexedFiles": status.indexed_files, "requestId": response.request_id}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--exe", type=Path, required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    run(args.exe.resolve(strict=True), args.evidence.resolve(strict=True))
