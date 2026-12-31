"""Offline release-candidate consistency tests. No signing or real workers."""
import io
import json
import struct
import tempfile
import unittest
import zipfile
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import patch

from tools import plugin_ctl as ctl
from tools import release_candidate as rc


class CandidateChecks(unittest.TestCase):
    def setUp(self):
        logs = ctl.REPO_ROOT / ".data/logs"
        logs.mkdir(parents=True, exist_ok=True)
        tmp = tempfile.TemporaryDirectory(dir=logs, prefix="rc-test-")
        self.addCleanup(tmp.cleanup)
        self.folder = Path(tmp.name)
        self.key = ("example.notes", "1.0.0", "windows-amd64")
        self.records = [{"id": self.key[0], "version": self.key[1], "platforms": [self.key[2]], "manifest": {}}]
        self.item = dict(zip(("id", "version", "platform"), self.key))
        self.item.update(archive="-".join(self.key) + ".zip", workerSha256=ctl.sha256_bytes(b"fixture"))
        self.write_zip()
        self.ledger = {self.key: {**self.item, "releaseTag": "v1.0.0"}}

    def write_zip(self, worker=b"fixture", **overrides):
        m = {k: self.item[k] for k in ("id", "version", "platform", "workerSha256")}
        payload = io.BytesIO()
        with zipfile.ZipFile(payload, "w") as z:
            z.writestr("manifest.json", json.dumps({**m, **overrides}))
            z.writestr("worker.exe" if self.item["platform"] == "windows-amd64" else "worker", worker)
        blob = payload.getvalue()
        (self.folder / self.item["archive"]).write_bytes(blob)
        self.item.update(size=len(blob), sha256=ctl.sha256_bytes(blob))
        self.write_rows([self.item])

    def write_rows(self, rows):
        (self.folder / "build-manifest.json").write_text(json.dumps({"packages": rows}), encoding="utf-8")

    def verify(self):
        return rc.check_directory(self.folder, self.records, self.ledger, set())

    def test_signed_bytes_and_unsigned_candidate_are_distinct(self):
        self.assertTrue(self.verify()["signedCoverageComplete"])
        self.ledger.clear()
        result = self.verify()
        self.assertEqual(result["verifiedArchives"], 1)
        self.assertEqual(result["signedMatches"], 0)
        self.assertEqual(result["unsigned"], [self.key])
        with patch.object(rc, "inputs", return_value=({}, self.records, {}, set(), "synthetic")), \
                redirect_stdout(io.StringIO()):
            self.assertEqual(rc.main(["verify", "--dir", str(self.folder)]), 1)

    def test_rejects_mismatch_even_if_build_report_matches_ledger(self):
        path = self.folder / self.item["archive"]
        data = path.read_bytes()
        path.write_bytes(data[:-1] + bytes([data[-1] ^ 1]))
        with self.assertRaisesRegex(ctl.GuardError, "archive digest mismatch"):
            self.verify()

    def test_rejects_bad_worker_and_wrong_manifest_after_index_is_recomputed(self):
        self.write_zip(worker=b"changed")
        with self.assertRaisesRegex(ctl.GuardError, "worker digest mismatch"):
            self.verify()
        self.write_zip(version="2.0.0")
        with self.assertRaisesRegex(ctl.GuardError, "manifest identity mismatch"):
            self.verify()

    def test_unsigned_rebuild_cannot_change_source_declarations(self):
        self.ledger.clear()
        self.records[0]["manifest"] = {"permissions": {"network": False}}
        # The Go packer omits a false network field.
        self.write_zip(permissions={})
        self.assertEqual(1, self.verify()["verifiedArchives"])
        for changed in ({"permissions": {"network": True}}, {"permissions": {}, "actions": ["other"]}):
            with self.subTest(changed=changed):
                self.write_zip(**changed)
                with self.assertRaisesRegex(ctl.GuardError, "source declaration mismatch"):
                    self.verify()

    def test_rejects_platform_missing_duplicate_or_extra_zip(self):
        self.write_rows([])
        with self.assertRaisesRegex(ctl.GuardError, "missing 1 active"):
            self.verify()
        self.write_rows([self.item, self.item])
        with self.assertRaisesRegex(ctl.GuardError, "duplicate"):
            self.verify()
        self.write_rows([self.item])
        (self.folder / "old.zip").write_bytes(b"stale")
        with self.assertRaisesRegex(ctl.GuardError, "unexpected ZIP"):
            self.verify()

    def test_does_not_accept_yanked_or_changed_signed_record(self):
        with self.assertRaisesRegex(ctl.GuardError, "yanked"):
            rc.check_directory(self.folder, self.records, self.ledger, {self.key[:2]})
        self.ledger[self.key]["sha256"] = "0" * 64
        with self.assertRaisesRegex(ctl.GuardError, "immutable release mismatch"):
            self.verify()

    def darwin_fixture(self, platform, worker):
        if self.key[2] == "windows-amd64":
            self.folder = self.folder / "darwin"
            self.folder.mkdir()
        self.key = (*self.key[:2], platform)
        self.records[0].update(platforms=[platform], slug="example/notes")
        self.item.update(platform=platform, archive="-".join(self.key) + ".zip",
                         workerSha256=ctl.sha256_bytes(worker))
        self.write_zip(worker)
        self.ledger = {self.key: dict(self.item)}

    def test_intel_slot_blocker_does_not_hide_missing_or_matching_ledger_rows(self):
        self.darwin_fixture("darwin-amd64", struct.pack("<8I", 0xfeedfacf, 0x1000007, 3, 2, 0, 0, 0, 0))
        args = ["--dir", str(self.folder)]
        for matched in (True, False):
            ledger = self.ledger if matched else {}
            out = io.StringIO()
            with patch.object(rc, "inputs", return_value=({}, self.records, ledger, set(), "test")), redirect_stdout(out):
                self.assertEqual(rc.main(["verify", *args]), 2 if matched else 1)
            report = json.loads(out.getvalue())
            self.assertEqual(report["signedMatches"], int(matched))
            self.assertEqual(report["signedCoverageComplete"], matched)
            self.assertEqual(report["hostCompatibilityBlockers"][0]["issue"], "missing_code_signature")
            self.assertEqual(report["macOSChecks"][0]["architecture"], "amd64")
        with patch.object(ctl, "load_and_validate_plugins", return_value=self.records), \
                patch.object(ctl, "load_and_validate_release_ledger", return_value=(self.ledger, set(), "proposed")), \
                redirect_stdout(io.StringIO()):
            self.assertEqual(rc.main(["pre-sign", *args, "--plugins-json", '["example/notes"]']), 2)

    def test_macho_slot_is_structure_only_and_malformed_offsets_are_rejected(self):
        # Header and load-command fixtures contain padding only. No signature or signing operation.
        def image(cpu=0x100000c, offset=48, size=8, command_size=16, count=1):
            header = struct.pack("<8I", 0xfeedfacf, cpu, 0, 2, count, 16 * count, 0, 0)
            return header + struct.pack("<4I", 0x1d, command_size, offset, size) * count + bytes(8)

        self.darwin_fixture("darwin-arm64", image())
        report = self.verify()
        self.assertEqual(report["hostCompatibilityBlockers"][0]["issue"], "invalid_adhoc_superblob")
        self.assertEqual(report["macOSChecks"][0]["signatureSlot"], {"offset": 48, "size": 8})
        self.assertEqual(report["macOSSignatureTrust"], "not_checked")
        for data, reason in [
            (image()[:30], "invalid_macho_header"), (image(cpu=0x1000007), "architecture_mismatch"),
            (image(command_size=0), "malformed_load_commands"), (image()[:44], "malformed_load_commands"),
            (image(offset=64, count=2), "duplicate_code_signature"),
            (image(offset=32), "invalid_code_signature_range"), (image(size=0), "invalid_code_signature_range"),
            (image(offset=0xffffffff), "invalid_code_signature_range"), (image(size=9), "invalid_code_signature_range"),
        ]:
            with self.subTest(reason=reason):
                self.darwin_fixture("darwin-arm64", data)
                self.assertEqual(self.verify()["hostCompatibilityBlockers"][0]["issue"], reason)

    def test_pre_sign_checks_exact_proposed_scope_without_claiming_signed_coverage(self):
        self.records[0]["slug"] = "example/notes"
        other = {**self.records[0], "id": "example.other", "slug": "example/other"}
        with patch.object(ctl, "load_and_validate_plugins", return_value=[*self.records, other]), \
                patch.object(ctl, "load_and_validate_release_ledger", return_value=(self.ledger, set(), "proposed")):
            args = ["pre-sign", "--dir", str(self.folder), "--plugins-json", '["example/notes"]']
            out = io.StringIO()
            with redirect_stdout(out):
                self.assertEqual(rc.main(args), 0)
            report = json.loads(out.getvalue())
            self.assertEqual(report["proposedMatches"], 1)
            self.assertNotIn("signedMatches", report)
            self.assertNotIn("signedCoverageComplete", report)
            with redirect_stdout(io.StringIO()):
                self.ledger.clear()
                self.assertEqual(rc.main(args), 2)

