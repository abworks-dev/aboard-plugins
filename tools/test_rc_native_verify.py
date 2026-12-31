"""Offline tests with synthetic manifests. No native signing service is called."""
import io
import json
import os
import struct
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import zipfile

from tools import plugin_ctl as ctl
from tools import rc_native_verify as verify


class ProbePolicy(unittest.TestCase):
    def test_both_native_workflow_paths_require_extra_probes(self):
        text = (ctl.REPO_ROOT / ".github/workflows/rc-native.yml").read_text(encoding="utf8")
        builds = [line for line in text.splitlines() if "tools/plugin_ctl.py build" in line]
        checks = [line for line in text.splitlines() if "tools/rc_native_verify.py" in line and "--dir " in line]
        self.assertEqual(len(builds), 2)
        self.assertEqual(len(checks), 2)
        self.assertTrue(all("--skip-probes" not in line and "--all" in line for line in builds))
        self.assertTrue(all("--probe-extra" in line for line in checks))
        self.assertNotIn("--record-release", text)
        self.assertNotIn("contents: write", text)

    def test_hello_is_the_only_packet_and_ready_must_match_its_call(self):
        def response(args, *, input, **kwargs):
            self.assertEqual(struct.unpack(">I", input[:4])[0], len(input) - 4)
            packet = json.loads(input[4:])
            self.assertEqual(set(packet), {"kind", "protocol", "direction", "sequence", "call", "maxFrameBytes"})
            self.assertEqual((packet["kind"], packet["direction"], packet["sequence"]), ("hello", "host", 1))
            self.assertEqual(packet["call"]["actionId"], "briefing.list")
            self.assertEqual(packet["maxFrameBytes"], 4 << 20)
            ready = dict(packet, kind="ready", direction="plugin", sequence=2)
            if mode == "wrong call":
                ready["call"]["operationId"] = "mismatch"
            data = json.dumps(ready).encode()
            result = struct.pack(">I", len(data)) + data
            if mode == "trailing":
                result += result
            stderr = b"unexpected" if mode == "wrong stderr" else eof_message
            return subprocess.CompletedProcess(args, 0 if mode == "wrong exit" else 1, result, stderr)

        manifest = {"actions": [{"id": "briefing.list"}], "maxFrameBytes": 4 << 20}
        eof_message = b"research-briefing worker failed\n"
        with patch.object(subprocess, "run", side_effect=response) as run:
            mode = "ok"
            verify.hello_only(Path("worker"), "briefing.list", eof_message, manifest, {})
            for mode in ("wrong call", "trailing", "wrong exit", "wrong stderr"):
                with self.subTest(mode=mode), self.assertRaises(ctl.GuardError):
                    verify.hello_only(Path("worker"), "briefing.list", eof_message, manifest, {})
            self.assertEqual(run.call_count, 5)
            with self.assertRaises(ctl.GuardError):
                verify.hello_only(Path("worker"), "absent", eof_message, manifest, {})
            self.assertEqual(run.call_count, 5)

    def test_extra_probes_cannot_silently_skip_a_missing_worker(self):
        with self.assertRaisesRegex(ctl.GuardError, "probe coverage"):
            verify.probe_extra(Path("."), "linux-arm64", [], [])

    def test_knowledge_driver_requires_exact_successful_frame_sequence(self):
        for text in ("PASS\n", "rc-worker: index\n--- SKIP: TestCheck\nPASS\n",
                     "rc-worker: retrieval\n--- PASS: TestCheck (0.00s)\nPASS\n",
                     "rc-worker: index\nrc-worker: index\n--- PASS: TestCheck (0.00s)\nPASS\n"):
            with self.assertRaises(ctl.GuardError):
                verify.check_frames(text, "TestCheck", ["index"])
        verify.check_frames("rc-worker: index\n--- PASS: TestCheck (0.00s)\nPASS\n", "TestCheck", ["index"])


class ArchitectureTests(unittest.TestCase):
    def test_rejects_unapproved_input_before_tool_lookup(self):
        with patch.object(subprocess, "check_output") as run:
            with self.assertRaisesRegex(ctl.GuardError, "unapproved RC"):
                verify.host_check("linux-arm64", "0" * 64)
            run.assert_not_called()

    def test_host_architecture_go_and_runner_must_agree(self):
        go = dict(GOHOSTOS="linux", GOHOSTARCH="arm64", GOVERSION=verify.GO_VERSION)
        with patch.object(verify.platform, "system", return_value="Linux"), \
                patch.object(verify.platform, "machine", return_value="aarch64"), \
                patch.dict(os.environ, RUNNER_ARCH="ARM64"), \
                patch.object(subprocess, "check_output", return_value=json.dumps(go)) as run:
            verify.host_check("linux-arm64", verify.APPROVED)
            with self.assertRaisesRegex(ctl.GuardError, "unexpected system"):
                verify.host_check("darwin-arm64", verify.APPROVED)
            for key, wrong in (("GOHOSTOS", "darwin"), ("GOHOSTARCH", "amd64"), ("GOVERSION", "go1.27.4")):
                run.return_value = json.dumps({**go, key: wrong})
                with self.assertRaisesRegex(ctl.GuardError, "Go host"):
                    verify.host_check("linux-arm64", verify.APPROVED)
            with patch.dict(os.environ, RUNNER_ARCH="X64"), self.assertRaisesRegex(ctl.GuardError, "runner CPU"):
                verify.host_check("linux-arm64", verify.APPROVED)

    def test_rejects_translated_intel_and_mismatched_mac_hardware(self):
        with patch.object(verify.platform, "system", return_value="Darwin"), \
                patch.object(verify.platform, "machine", return_value="x86_64"), \
                patch.dict(os.environ, RUNNER_ARCH="X64"), patch.object(subprocess, "check_output") as run:
            run.side_effect = ["1"]
            with self.assertRaisesRegex(ctl.GuardError, "translated"):
                verify.host_check("darwin-amd64", verify.APPROVED)
            run.side_effect = ["0", "1"]
            with self.assertRaisesRegex(ctl.GuardError, "Mac hardware"):
                verify.host_check("darwin-amd64", verify.APPROVED)


class FrozenArchives(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name)
        self.frozen = self.directory / "frozen.json"
        self.index = self.directory / "build-manifest.json"
        self.worker = b"synthetic native runner fixture"
        self.manifest = dict(id="test.sample", version="1.0.0", platform="linux-arm64",
                             workerSha256=ctl.sha256_bytes(self.worker))
        self.archive = self.directory / "test.sample-1.0.0-linux-arm64.zip"
        buf = io.BytesIO()
        with zipfile.ZipFile(buf, "w") as z:
            z.writestr("manifest.json", json.dumps(self.manifest))
            z.writestr("worker", self.worker)
        raw = buf.getvalue()
        self.archive.write_bytes(raw)
        self.row = dict(self.manifest, archive=self.archive.name, size=len(raw), sha256=ctl.sha256_bytes(raw))
        self.native = dict(goVersion=verify.GO_VERSION, hostPlatform="linux-arm64", packages=[self.row])
        self.index.write_text(json.dumps(self.native), encoding="utf8")
        self.frozen.write_text(json.dumps(dict(self.native, hostPlatform=verify.SOURCE)), encoding="utf8")
        self.pin = ctl.sha256_bytes(self.frozen.read_bytes())
        rec = dict(id=self.row["id"], version=self.row["version"], platforms=["linux-arm64"], manifest={})
        for guard in (patch.object(verify, "APPROVED", self.pin),
                      patch.object(ctl, "load_and_validate_plugins", return_value=[rec]),
                      patch.object(ctl, "load_and_validate_release_ledger", return_value=({}, set(), ""))):
            guard.start()
            self.addCleanup(guard.stop)

    def check(self):
        return verify.verify("linux-arm64", self.directory, self.frozen, self.pin)

    def test_verified_native_zip_and_missing_target(self):
        self.assertEqual(self.check()["verifiedArchives"], 1)
        with self.assertRaisesRegex(ctl.GuardError, "no frozen rows"):
            verify.approved_rows(self.frozen, self.pin, "darwin-amd64")

    def test_reencoded_handoff_fails_even_with_unchanged_rows(self):
        self.frozen.write_bytes(self.frozen.read_bytes() + b"\n")
        with self.assertRaisesRegex(ctl.GuardError, "frozen manifest digest"):
            self.check()

    def test_refuses_wrong_host_missing_or_changed_rows(self):
        for changed in (dict(self.native, hostPlatform=verify.SOURCE), dict(self.native, packages=[]),
                        dict(self.native, packages=[self.row] * 2),
                        dict(self.native, packages=[dict(self.row, workerSha256="b" * 64)])):
            self.index.write_text(json.dumps(changed), encoding="utf8")
            with self.assertRaises(ctl.GuardError):
                self.check()

    def test_detects_changed_zip_with_unchanged_manifest(self):
        original = self.archive.read_bytes()
        self.archive.write_bytes(original[:-1] + bytes([original[-1] ^ 1]))
        with self.assertRaisesRegex(ctl.GuardError, "archive digest mismatch"):
            self.check()

    def test_system_verification_is_strict_and_failure_is_fatal(self):
        def refused(argv, *, check):
            self.assertEqual(argv[:-1], ["/usr/bin/codesign", "--verify", "--strict", "--verbose=2"])
            self.assertTrue(check)
            self.assertEqual(Path(argv[-1]).read_bytes(), self.worker)
            raise subprocess.CalledProcessError(1, argv)

        with patch.object(subprocess, "run", side_effect=refused), self.assertRaises(subprocess.CalledProcessError):
            verify.verify_system_signature(self.directory, self.row)
