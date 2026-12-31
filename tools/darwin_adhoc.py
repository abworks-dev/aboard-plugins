"""Build-local Go linker for Intel macOS, and independent Mach-O ad hoc checks.

Go's standard linker already emits a deterministic ad hoc CodeDirectory for
Darwin arm64. Go 1.27.5 has no public flag to enable it for Darwin amd64.
Use the same implementation through a reviewed one-condition source overlay.
Never edit GOROOT, sign an existing worker, call a signing service or use keys.
"""
from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import struct
import subprocess
import sys

GO_VERSION = "go1.27.5"
PINS = {
    "cmd/link/internal/ld/lib.go": "110a8e17890d6cb91864a6415060ce159e614e35e8bc2c50e53d3c746cc542fe",
    "cmd/link/internal/ld/macho.go": "665c2270cec3df9bc9b77931d7e87e50ad5726da147e8df651cead6230c1ef17",
    "cmd/internal/codesign/codesign.go": "06f13ce1e11cdaea759f70585d24f004cf6287cc6de8f3bf7944e3ce51d1c0f5",
}
OVERLAY_SHA256 = "37d6e25ef1e18c268ce2d823842e59accee11731888983024b6eac69fd133175"
CONDITION = b"func (ctxt *Link) NeedCodeSign() bool {\n\treturn ctxt.IsDarwin() && ctxt.IsARM64()\n}"


def overlay_source(root: Path, version: str) -> bytes:
    if version != GO_VERSION:
        raise ValueError(f"Darwin Intel requires the reviewed {GO_VERSION} linker")
    for name, expected in PINS.items():
        path = root / "src" / name
        raw = path.read_bytes()
        if hashlib.sha256(raw).hexdigest() != expected:
            raise ValueError(f"unreviewed Go linker source: {name}")
        if name.endswith("/lib.go"):
            source = raw
    if source.count(CONDITION) != 1:
        raise ValueError("unexpected Darwin signing condition")
    edited = source.replace(CONDITION, CONDITION.replace(b"ctxt.IsARM64()", b"(ctxt.IsARM64() || ctxt.IsAMD64())"))
    if hashlib.sha256(edited).hexdigest() != OVERLAY_SHA256:
        raise ValueError("unreviewed Darwin linker overlay")
    return edited


def build_linker(go: str, work: Path, env: dict, run) -> str:
    """Use an independent Go cache and link executable for each build round."""
    work.mkdir()
    info = json.loads(run([go, "env", "-json", "GOVERSION", "GOROOT", "GOTOOLDIR"], work, env))
    root = Path(info["GOROOT"])
    overlay = work / "overlay.json"
    lib = work / "lib.go"
    lib.write_bytes(overlay_source(root, info["GOVERSION"]))
    original = root / "src/cmd/link/internal/ld/lib.go"
    overlay.write_text(json.dumps({"Replace": {str(original): str(lib)}}), encoding="ascii")
    linker = work / ("link.exe" if os.name == "nt" else "link")
    run([go, "build", "-trimpath", "-buildvcs=false", "-overlay", overlay, "-o", linker, "cmd/link"], work, env)
    if lib.read_bytes() != overlay_source(root, info["GOVERSION"]):
        raise ValueError("linker inputs changed during the build")
    digest = hashlib.sha256(linker.read_bytes()).hexdigest()
    print(f"Intel macOS ad hoc linker: {GO_VERSION} overlay={OVERLAY_SHA256} tool={digest}", flush=True)
    args = [sys.executable, "-I", "-B", "-S", str(Path(__file__).resolve()), info["GOTOOLDIR"], str(linker), digest]
    if any('"' in part or '\n' in part or '\r' in part for part in args):
        raise ValueError("invalid Go tool path")
    return "-toolexec=" + " ".join('"' + part + '"' for part in args)


def tool_exec(tool_dir: str, linker: str, digest: str, tool: str, *args: str) -> int:
    # Go -toolexec passes an absolute compiler, assembler or linker path.
    if (os.getenv("GOOS"), os.getenv("GOARCH"), os.getenv("CGO_ENABLED")) != ("darwin", "amd64", "0"):
        raise ValueError("unexpected target for the Intel Darwin linker")
    if Path(tool).resolve().parent != Path(tool_dir).resolve():
        raise ValueError("unexpected Go tool directory")
    if Path(tool).stem == "link":
        if hashlib.sha256(Path(linker).read_bytes()).hexdigest() != digest:
            raise ValueError("private Go linker changed after build")
        tool = linker
    return subprocess.call([tool, *args])


def _page_issue(data: bytes, slot: dict, segments: dict) -> str | None:
    offset, size = slot["offset"], slot["size"]
    if size < 20 + 94 or offset + size != len(data):
        return "invalid_adhoc_superblob"
    if struct.unpack_from(">5I", data, offset) != (0xfade0cc0, size, 1, 0, 20):
        return "invalid_adhoc_superblob"
    text = segments.get(b"__TEXT")
    linkedit = segments.get(b"__LINKEDIT")
    if not text or text[0] != 0 or not text[1] or not linkedit or not (text[1] <= linkedit[0] <= offset) or sum(linkedit) != len(data):
        return "invalid_macho_segments"
    # Exact Go 1.27.5 profile: one ad hoc CodeDirectory, no special slots,
    # SHA-256 hashes for every 4 KiB page, signing the entire prefix.
    pages = (offset + 4095) // 4096
    start = offset + 20
    expected = (0xfade0c02, size - 20, 0x20400, 0x20002, 94, 88, 0, pages, offset,
                32, 2, 0, 12, 0, 0, 0, 0, 0, text[0], text[1], 1)
    if (struct.unpack_from(">9I4B4I4Q", data, start) != expected or
            data[start + 88:start + 94] != b"a.out\x00" or size != 20 + 94 + pages * 32):
        return "invalid_code_directory"
    for i in range(pages):
        page = data[i * 4096:min((i + 1) * 4096, offset)]
        pos = start + 94 + i * 32
        if hashlib.sha256(page).digest() != data[pos:pos + 32]:
            return "code_page_mismatch"
    return None


def macos_check(worker: bytes, pkg: dict) -> dict:
    """Check a thin 64-bit Mach-O executable and all Go ad hoc CodeDirectory pages."""
    row = {k: pkg[k] for k in ("archive", "platform", "workerSha256")}
    row.update(architecture=None, signatureSlot=None)
    if len(worker) < 32:
        return dict(row, issue="invalid_macho_header")
    magic, cpu, _, filetype, count, size, _, _ = struct.unpack_from("<8I", worker)
    if magic != 0xfeedfacf or filetype != 2:
        return dict(row, issue="invalid_macho_header")
    row["architecture"] = {0x1000007: "amd64", 0x100000c: "arm64"}.get(cpu)
    if row["architecture"] != pkg["platform"].removeprefix("darwin-"):
        return dict(row, issue="architecture_mismatch")
    segments = {}
    pos, end = 32, 32 + size
    if end > len(worker) or count > size // 8 or count > 65535:
        return dict(row, issue="malformed_load_commands")
    for _ in range(count):
        if end - pos < 8:
            return dict(row, issue="malformed_load_commands")
        command, length = struct.unpack_from("<II", worker, pos)
        if length < 8 or length % 8 or length > end - pos:
            return dict(row, issue="malformed_load_commands")
        if command == 0x19:  # LC_SEGMENT_64
            if length < 72:
                return dict(row, issue="malformed_load_commands")
            label = worker[pos + 8:pos + 24].rstrip(b"\x00")
            if label in (b"__TEXT", b"__LINKEDIT"):
                if label in segments:
                    return dict(row, issue="invalid_macho_segments")
                segments[label] = struct.unpack_from("<QQ", worker, pos + 40)
        if command == 0x1d:  # LC_CODE_SIGNATURE / linkedit_data_command
            if length != 16:
                return dict(row, issue="malformed_load_commands")
            if row["signatureSlot"] is not None:
                return dict(row, issue="duplicate_code_signature")
            offset, length_in_file = struct.unpack_from("<II", worker, pos + 8)
            row["signatureSlot"] = {"offset": offset, "size": length_in_file}
            if offset < end or not length_in_file or offset + length_in_file > len(worker):
                return dict(row, issue="invalid_code_signature_range")
        pos += length
    if pos != end:
        return dict(row, issue="malformed_load_commands")
    if row["signatureSlot"] is None:
        return dict(row, issue="missing_code_signature")
    issue = _page_issue(worker, row["signatureSlot"], segments)
    if issue:
        return dict(row, issue=issue)
    row["codePagesVerified"] = (row["signatureSlot"]["offset"] + 4095) // 4096
    return row


if __name__ == "__main__":
    raise SystemExit(tool_exec(*sys.argv[1:]))
