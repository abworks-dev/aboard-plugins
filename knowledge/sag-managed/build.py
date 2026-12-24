"""Assemble an independent Windows managed SAG candidate from pinned npm bytes."""

import argparse
from base64 import b64encode
from hashlib import file_digest, sha256
import json
from pathlib import Path
from tarfile import open as open_tar
from urllib.request import urlopen
from zipfile import ZIP_STORED, ZipFile, ZipInfo


HERE = Path(__file__).resolve().parent
LOCK_PATH = HERE / "upstream.lock.json"
LOCK = json.loads(LOCK_PATH.read_bytes())
ARCHIVE_NAME = "sag-wiki-managed-candidate-1.0.5-windows-amd64.zip"


def verified_native(archive: Path) -> bytes:
    lock = LOCK["npm"]
    if sha256((HERE / "LICENSE.upstream.txt").read_bytes().replace(b"\r\n", b"\n")).hexdigest() != LOCK["license"]["sha256"]:
        raise ValueError("SAG upstream license does not match the pinned source")
    with archive.open("rb") as stream:
        if archive.stat().st_size != lock["size"] or file_digest(stream, "sha256").hexdigest() != lock["sha256"]:
            raise ValueError("SAG npm archive size or SHA-256 does not match the lock")
        stream.seek(0)
        integrity = "sha512-" + b64encode(file_digest(stream, "sha512").digest()).decode("ascii")
        if integrity != lock["integrity"]:
            raise ValueError("SAG npm archive does not match the registry integrity")
        stream.seek(0)
        with open_tar(fileobj=stream, mode="r:gz") as package:
            metadata = json.loads(_member(package, "package/package.json", None, 32768))
            if metadata.get("name") != lock["name"] or metadata.get("version") != LOCK["version"]:
                raise ValueError("SAG npm package identity does not match the lock")
            native = LOCK["windows-amd64"]
            executable = _member(package, native["member"], native["size"], native["size"])
    if (not executable.startswith(b"MZ") or sha256(executable).hexdigest() != native["sha256"]
            or native["embeddedBuildId"].encode("ascii") not in executable):
        raise ValueError("SAG Windows executable does not match the lock")
    return executable


def _member(package, name: str, exact_size: int | None, max_bytes: int) -> bytes:
    members = [member for member in package.getmembers() if member.name == name]
    if (len(members) != 1 or not members[0].isfile() or not 0 < members[0].size <= max_bytes
            or exact_size is not None and members[0].size != exact_size):
        raise ValueError(f"invalid member in SAG npm archive {name}")
    stream = package.extractfile(members[0])
    with stream:
        return stream.read()


def build(archive: Path, output: Path) -> Path:
    native = verified_native(archive)
    output.mkdir(parents=True, exist_ok=False)
    target = output / ARCHIVE_NAME
    with ZipFile(target, mode="x", compression=ZIP_STORED) as package:
        package.writestr(ZipInfo("sag.exe"), native)
        for name in ("LICENSE.upstream.txt", "adapter.py", LOCK_PATH.name):
            package.writestr(ZipInfo(name), (HERE / name).read_bytes().replace(b"\r\n", b"\n"))
    with target.open("rb") as stream:
        digest = file_digest(stream, "sha256").hexdigest()
    target.with_suffix(".zip.sha256").write_text(f"{digest}  {target.name}\n", encoding="ascii", newline="\n")
    print(f"{target.name} sha256:{digest}")
    return target


def download(archive: Path) -> None:
    remaining = LOCK["npm"]["size"]
    with urlopen(LOCK["npm"]["url"], timeout=30) as response, archive.open("xb") as output:
        while chunk := response.read(min(remaining + 1, 1024 * 1024)):
            remaining -= len(chunk)
            if remaining < 0:
                raise ValueError("SAG npm download exceeds the locked archive size")
            output.write(chunk)
    if remaining != 0:
        raise ValueError("SAG npm download did not match the locked archive size")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", required=True, type=Path)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--fetch", action="store_true", help="download the pinned public archive to a new file")
    args = parser.parse_args()
    if args.fetch:
        download(args.archive)
    build(args.archive, args.out)
