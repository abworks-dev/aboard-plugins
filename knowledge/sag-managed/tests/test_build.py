from base64 import b64encode
from copy import deepcopy
from hashlib import sha256, sha512
from io import BytesIO
import json
from pathlib import Path
import sys
from tarfile import TarInfo, open as open_tar
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from zipfile import ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import build as builder


class BuildTests(unittest.TestCase):
    def setUp(self):
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.archive = self.root / "upstream.tgz"
        self.exe = b"MZ synthetic executable release-test\x00\xff"
        self.metadata = {"name": "@zleap-ai/sag", "version": "1.0.5"}
        self.make_archive(self.exe, self.metadata)
        self.lock = deepcopy(builder.LOCK)
        self.update_archive_lock()
        self.lock["windows-amd64"].update(size=len(self.exe), sha256=sha256(self.exe).hexdigest(),
                                          embeddedBuildId="release-test")
        self.patcher = patch.object(builder, "LOCK", self.lock)
        self.patcher.start()
        self.addCleanup(self.patcher.stop)

    def update_archive_lock(self):
        data = self.archive.read_bytes()
        self.lock["npm"]["size"] = len(data)
        self.lock["npm"]["sha256"] = sha256(data).hexdigest()
        self.lock["npm"]["integrity"] = "sha512-" + b64encode(sha512(data).digest()).decode()

    def make_archive(self, executable, metadata, member=None):
        member = member or self.lock_member()
        with open_tar(self.archive, "w:gz") as package:
            for name, data in (("package/package.json", json.dumps(metadata).encode()), (member, executable)):
                entry = TarInfo(name)
                entry.size = len(data)
                package.addfile(entry, BytesIO(data))

    @staticmethod
    def lock_member():
        return "package/native/win32-x64/sag.exe"

    def test_two_independent_offline_builds_are_byte_identical(self):
        first = builder.build(self.archive, self.root / "first")
        second = builder.build(self.archive, self.root / "second")
        self.assertEqual(first.read_bytes(), second.read_bytes())
        digest = sha256(first.read_bytes()).hexdigest()
        self.assertEqual(first.with_suffix(".zip.sha256").read_text(encoding="ascii"),
                         f"{digest}  {first.name}\n")
        self.assertEqual(first.with_suffix(".zip.sha256").read_bytes(), second.with_suffix(".zip.sha256").read_bytes())
        with ZipFile(first) as package:
            self.assertEqual(package.namelist(), ["sag.exe", "LICENSE.upstream.txt", "adapter.py", "upstream.lock.json"])
            self.assertEqual(package.read("sag.exe"), self.exe)
            self.assertIsNone(package.testzip())
            self.assertEqual(package.read("adapter.py"), (builder.HERE / "adapter.py").read_bytes().replace(b"\r\n", b"\n"))
        with self.assertRaises(FileExistsError):
            builder.build(self.archive, self.root / "first")

    def test_modified_upstream_archive_is_rejected(self):
        with self.archive.open("ab") as stream:
            stream.write(b"tamper")
        with self.assertRaisesRegex(ValueError, "archive size or SHA-256"):
            builder.build(self.archive, self.root / "out")
        self.assertFalse((self.root / "out").exists())

    def test_archive_with_wrong_executable_digest_is_rejected(self):
        bad = bytes([self.exe[0] ^ 1]) + self.exe[1:]
        self.assertEqual(len(bad), len(self.exe))
        self.make_archive(bad, self.metadata)
        self.update_archive_lock()
        with self.assertRaisesRegex(ValueError, "Windows executable"):
            builder.build(self.archive, self.root / "out")

    def test_archive_with_wrong_package_identity_is_rejected(self):
        self.make_archive(self.exe, {"name": "@zleap-ai/sag", "version": "1.0.6"})
        self.update_archive_lock()
        with self.assertRaisesRegex(ValueError, "package identity"):
            builder.build(self.archive, self.root / "out")

    def test_wrong_member_name_is_not_extracted(self):
        self.make_archive(self.exe, self.metadata, member="package/../../sag.exe")
        self.update_archive_lock()
        with self.assertRaisesRegex(ValueError, "invalid member"):
            builder.build(self.archive, self.root / "out")


if __name__ == "__main__":
    unittest.main()
