"""Intel ad hoc signing regression tests. All binaries are ephemeral Go fixtures."""
from pathlib import Path
import os
import shutil
import tempfile
import unittest
from unittest.mock import patch

from tools import darwin_adhoc
from tools import plugin_ctl as ctl
from tools import release_candidate as rc


class AdHocTests(unittest.TestCase):
    def test_rejects_unreviewed_go_sources_and_versions(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaisesRegex(ValueError, "reviewed go1.27.5"):
                darwin_adhoc.overlay_source(root, "go1.27.4")
            file = root / "src/cmd/link/internal/ld/lib.go"
            file.parent.mkdir(parents=True)
            file.write_bytes(darwin_adhoc.CONDITION)
            with self.assertRaisesRegex(ValueError, "unreviewed Go linker source"):
                darwin_adhoc.overlay_source(root, darwin_adhoc.GO_VERSION)

    def test_wrapper_refuses_wrong_platform_or_changed_executable(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, GOOS="darwin", GOARCH="arm64", CGO_ENABLED="0"):
            linker = Path(tmp) / "link"
            linker.write_bytes(b"modified")
            with self.assertRaisesRegex(ValueError, "unexpected target"):
                darwin_adhoc.tool_exec(tmp, str(linker), "bad", str(linker))
            os.environ["GOARCH"] = "amd64"
            with self.assertRaisesRegex(ValueError, "changed after build"):
                darwin_adhoc.tool_exec(tmp, str(linker), "bad", str(linker))

    def test_go_adhoc_checks_all_pages_and_rejects_tampering(self):
        go = shutil.which("go")
        self.assertIsNotNone(go)
        with tempfile.TemporaryDirectory(prefix="intel-mac-") as root:
            work = Path(root)
            cache = work / "cache"
            fixture = work / "main.go"
            fixture.write_text('package main\nfunc main() { println("fixture") }\n', encoding="ascii")
            env = ctl.isolated_go_env(cache, goos="darwin", goarch="amd64")
            worker = work / "worker"
            cmd = [go, "build", *ctl.BUILD_FLAGS, "-ldflags=-s -w -buildid=", "-o", worker, fixture]
            # Unmodified Go 1.27.5 skips signing only the Intel target.
            ctl.run_cmd(cmd, work, env)
            pkg = {"archive": "worker.zip", "platform": "darwin-amd64", "workerSha256": "0" * 64}
            self.assertEqual(rc.macos_check(worker.read_bytes(), pkg)["issue"], "missing_code_signature")
            cmd.insert(2, ctl.intel_linker(go, cache))
            ctl.run_cmd(cmd, work, env)
            raw = worker.read_bytes()
            result = rc.macos_check(raw, pkg)
            self.assertNotIn("issue", result)
            end = result["signatureSlot"]["offset"]
            self.assertEqual(result["codePagesVerified"], (end + 4095) // 4096)
            for offset, issue in ((4096, "code_page_mismatch"), (end - 1, "code_page_mismatch"),
                                  (len(raw) - 1, "code_page_mismatch"), (end, "invalid_adhoc_superblob"),
                                  (end + 20, "invalid_code_directory")):
                with self.subTest(offset=offset):
                    broken = bytearray(raw)
                    broken[offset] ^= 1
                    self.assertEqual(rc.macos_check(bytes(broken), pkg)["issue"], issue)
