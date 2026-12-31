"""Security invariant, zero-drift, and standalone offline E2E tests for templates/market-template/."""

from __future__ import annotations

import json
from pathlib import Path
import shutil
import sys
import tempfile
import unittest

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from tools import market_template_guard as mtg  # noqa: E402
from tools import plugin_ctl as ctl  # noqa: E402


class MarketTemplateGuardTests(unittest.TestCase):
    def _clone_repo_slice_for_negative_test(self, dst: Path) -> Path:
        shutil.copytree(REPO_ROOT / "templates/market-template", dst / "templates/market-template")
        (dst / "sdk").mkdir(parents=True, exist_ok=True)
        shutil.copy2(REPO_ROOT / "sdk/sdk-locks.json", dst / "sdk/sdk-locks.json")
        # Copy SDK archive files referenced by sdk-locks.json so load_sdk_locks verifies digests cleanly.
        lock_doc = json.loads((REPO_ROOT / "sdk/sdk-locks.json").read_text(encoding="utf-8"))
        for entry in lock_doc["sdks"].values():
            src_arc = REPO_ROOT / entry["archive"]
            dst_arc = dst / entry["archive"]
            dst_arc.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src_arc, dst_arc)
        for src_rel, _ in mtg.SYNCED_FILES:
            src_p = REPO_ROOT / src_rel
            dst_p = dst / src_rel
            dst_p.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src_p, dst_p)
        return dst

    def test_market_template_static_and_workflow_security_guards_pass(self) -> None:
        info = mtg.validate_market_template(REPO_ROOT)
        self.assertEqual(info["workflowsVerified"], 5)
        self.assertGreaterEqual(info["syncedFiles"], 7)

    def test_workflow_security_invariants_fail_closed_on_violations(self) -> None:
        logs_dir = REPO_ROOT / ".data/logs"
        logs_dir.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix=".test-mt-neg-", dir=logs_dir) as tmp:
            base = Path(tmp)

            # 1. Injecting signing key reference into untrusted workshop-build.yml must fail.
            r1 = self._clone_repo_slice_for_negative_test(base / "case-signing-key")
            wb = r1 / "templates/market-template/.github/workflows/workshop-build.yml"
            wb.write_text(wb.read_text(encoding="utf-8") + "\n# secrets.ABOARD_CUSTOM_MARKET_SIGNING_KEY\n", encoding="utf-8")
            with self.assertRaisesRegex(ctl.GuardError, "signing key reference forbidden"):
                mtg.validate_market_template(r1)

            # 2. Replacing pull_request with pull_request_target in pr-security-gate.yml must fail.
            r2 = self._clone_repo_slice_for_negative_test(base / "case-pr-target")
            pr = r2 / "templates/market-template/.github/workflows/pr-security-gate.yml"
            pr.write_text(pr.read_text(encoding="utf-8").replace("pull_request:", "pull_request_target:"), encoding="utf-8")
            with self.assertRaisesRegex(ctl.GuardError, "pull_request"):
                mtg.validate_market_template(r2)

            # 3. Adding gh pr merge (auto-merge) into workshop-build.yml must fail.
            r3 = self._clone_repo_slice_for_negative_test(base / "case-automerge")
            wb3 = r3 / "templates/market-template/.github/workflows/workshop-build.yml"
            wb3.write_text(wb3.read_text(encoding="utf-8") + "\n          gh pr merge --auto\n", encoding="utf-8")
            with self.assertRaisesRegex(ctl.GuardError, "auto-merge forbidden"):
                mtg.validate_market_template(r3)

            # 4. Removing protected environment from release-custom-market.yml must fail.
            r4 = self._clone_repo_slice_for_negative_test(base / "case-no-env")
            rel4 = r4 / "templates/market-template/.github/workflows/release-custom-market.yml"
            rel4.write_text(rel4.read_text(encoding="utf-8").replace("environment: custom-market-release", "environment: open-dev"), encoding="utf-8")
            with self.assertRaisesRegex(ctl.GuardError, "custom-market-release"):
                mtg.validate_market_template(r4)

            # 5. Injecting reserved aboard.* plugin ID into template market.json must fail.
            r5 = self._clone_repo_slice_for_negative_test(base / "case-aboard-spoof")
            m5 = r5 / "templates/market-template/market.json"
            doc5 = json.loads(m5.read_text(encoding="utf-8"))
            doc5["items"][0]["id"] = "aboard.spoofed.hello"
            m5.write_text(ctl.format_json(doc5), encoding="utf-8")
            with self.assertRaisesRegex(ctl.GuardError, "reserved official namespace"):
                mtg.validate_market_template(r5)

            # 5b. Injecting unknown Host-rejected key ('publisher') into template market.json must fail.
            r5b = self._clone_repo_slice_for_negative_test(base / "case-unknown-item-key")
            m5b = r5b / "templates/market-template/market.json"
            doc5b = json.loads(m5b.read_text(encoding="utf-8"))
            doc5b["items"][0]["publisher"] = "example"
            m5b.write_text(ctl.format_json(doc5b), encoding="utf-8")
            with self.assertRaisesRegex(ctl.GuardError, "unknown wireCustomMarketItem keys"):
                mtg.validate_market_template(r5b)

            # 6. Drift in synced ledgersign/main.go must fail zero-drift check.
            r6 = self._clone_repo_slice_for_negative_test(base / "case-drift")
            ls6 = r6 / "templates/market-template/tools/ledgersign/main.go"
            ls6.write_text(ls6.read_text(encoding="utf-8") + "\n// drifted\n", encoding="utf-8")
            with self.assertRaisesRegex(ctl.GuardError, "drifted from"):
                mtg.validate_market_template(r6)

            # 7. Leaking privateKey field or unknown root field into public-key.json must fail.
            r7 = self._clone_repo_slice_for_negative_test(base / "case-priv-leak")
            pk7 = r7 / "templates/market-template/public-key.json"
            doc7 = json.loads(pk7.read_text(encoding="utf-8"))
            doc7["keys"][0]["privateKey"] = "NEVER_ALLOW_THIS"
            pk7.write_text(ctl.format_json(doc7), encoding="utf-8")
            with self.assertRaisesRegex(ctl.GuardError, "privateKey"):
                mtg.validate_market_template(r7)

            r7b = self._clone_repo_slice_for_negative_test(base / "case-pubkey-unknown-field")
            pk7b = r7b / "templates/market-template/public-key.json"
            doc7b = json.loads(pk7b.read_text(encoding="utf-8"))
            doc7b["domain"] = "ABOARD-CUSTOM-MARKET/v1"
            pk7b.write_text(ctl.format_json(doc7b), encoding="utf-8")
            with self.assertRaisesRegex(ctl.GuardError, "rootKeysFile"):
                mtg.validate_market_template(r7b)

    def test_market_template_standalone_5_platform_build_sign_verify_and_spec_scaffold(self) -> None:
        go_bin = shutil.which("go")
        self.assertIsNotNone(go_bin, "Go executable required for standalone market template E2E test")
        info = mtg.test_market_template_e2e(REPO_ROOT, go_bin=go_bin)
        self.assertTrue(info["ephemeralVerifyPassed"])
        self.assertEqual(set(info["builtPlatforms"]), set(ctl.PLATFORMS))
        self.assertEqual(info["scaffoldedSpecId"], "example.workshop.echo")


if __name__ == "__main__":
    unittest.main()
