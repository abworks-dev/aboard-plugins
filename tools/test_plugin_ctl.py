"""Unit tests for tools/plugin_ctl.py static guards, market generation, and immutable release ledger."""

import json
from pathlib import Path
import shutil
import tempfile
import unittest

import sys

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from tools import plugin_ctl  # noqa: E402


class PluginCtlGuardTests(unittest.TestCase):
    def _make_synthetic_repo(self, root: Path) -> None:
        (root / "LICENSE").write_text("Apache License\nVersion 2.0\n", encoding="utf-8")
        (root / "NOTICE").write_text("Aboard Official Capability Plugins\n", encoding="utf-8")
        sdk_dir = root / "sdk"
        sdk_dir.mkdir()
        fake_sdk = b"synthetic-platform-sdk-bytes"
        (sdk_dir / "pluginsdk-v2.4.0.zip").write_bytes(fake_sdk)
        (sdk_dir / "sdk-locks.json").write_text(
            plugin_ctl.format_json(
                {
                    "version": 1,
                    "sdks": {
                        "platform": {
                            "module": "github.com/abworks-dev/aboard-host/pluginsdk/v2",
                            "version": "v2.4.0",
                            "archive": "sdk/pluginsdk-v2.4.0.zip",
                            "sha256": plugin_ctl.sha256_bytes(fake_sdk),
                            "size": len(fake_sdk),
                        }
                    },
                }
            ),
            encoding="utf-8",
        )
        pdir = root / "plugins/knowledge/source-txt"
        pdir.mkdir(parents=True)
        (pdir / "go.mod").write_text("module github.com/abworks-dev/aboard-plugins/plugins/knowledge/source-txt\n\ngo 1.27.2\n", encoding="utf-8")
        (pdir / "README.md").write_text("# TXT Source\n", encoding="utf-8")
        (pdir / "CHANGELOG.md").write_text("# Changelog\n\n## [1.0.0] - 2026-12-25\n", encoding="utf-8")
        (pdir / "manifest.json").write_text(
            plugin_ctl.format_json(
                {
                    "format": "aboard.plugin.v2",
                    "id": "aboard.knowledge.source.txt",
                    "version": "1.0.0",
                    "publisher": "aboard",
                    "source": "github.com/abworks-dev/aboard-plugins/plugins/knowledge/source-txt",
                    "license": "Apache-2.0",
                    "domains": [{"id": "knowledge.source", "label": "TXT", "contract": "aboard.knowledge-runtime/1"}],
                }
            ),
            encoding="utf-8",
        )
        (pdir / "plugin.meta.json").write_text(
            plugin_ctl.format_json(
                {
                    "title": "TXT 纯文本知识源解析",
                    "summary": "解析 UTF-8 纯文本。",
                    "category": "knowledge-capability",
                    "tags": ["knowledge", "txt"],
                    "platforms": ["windows-amd64", "linux-amd64"],
                    "build": {"entry": ".", "sdks": [], "thirdPartyProxy": False},
                    "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.4.0"},
                }
            ),
            encoding="utf-8",
        )
        records = plugin_ctl.load_and_validate_plugins(root)
        (root / "market.json").write_text(plugin_ctl.format_json(plugin_ctl.generate_market_doc(records)), encoding="utf-8")

    def test_valid_synthetic_repo_passes_all_static_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            plugin_ctl.validate_repo_independence(root)
            records = plugin_ctl.load_and_validate_plugins(root)
            plugin_ctl.validate_market_and_release_ledger(records, root)

    def test_rejects_sibling_replace_and_private_host_import(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            gomod = root / "plugins/knowledge/source-txt/go.mod"
            gomod.write_text(gomod.read_text(encoding="utf-8") + "\nreplace example.com/x => ../aboard-host\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "forbidden"):
                plugin_ctl.validate_repo_independence(root)

    def test_rejects_examples_namespace_and_empty_actions(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            mpath = root / "plugins/knowledge/source-txt/manifest.json"
            doc = json.loads(mpath.read_text(encoding="utf-8"))
            doc["id"] = "aboard.examples.txt"
            mpath.write_text(plugin_ctl.format_json(doc), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "synthetic example namespace"):
                plugin_ctl.load_and_validate_plugins(root)

            doc["id"] = "aboard.knowledge.source.txt"
            doc["actions"] = []
            mpath.write_text(plugin_ctl.format_json(doc), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "omit empty 'actions'"):
                plugin_ctl.load_and_validate_plugins(root)

    def test_rejects_market_drift_and_enforces_immutable_release_ledger(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            records = plugin_ctl.load_and_validate_plugins(root)
            (root / "market.json").write_text("{}\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "market.json differs"):
                plugin_ctl.validate_market_and_release_ledger(records, root)

            # Restore market.json and test immutable release ledger
            (root / "market.json").write_text(plugin_ctl.format_json(plugin_ctl.generate_market_doc(records)), encoding="utf-8")
            ledger_dir = root / "release"
            ledger_dir.mkdir()
            (ledger_dir / "plugins.json").write_text(
                plugin_ctl.format_json(
                    {
                        "version": 1,
                        "packages": [
                            {
                                "id": "aboard.knowledge.source.txt",
                                "version": "1.0.0",
                                "platform": "windows-amd64",
                                "releaseTag": "v2.0.0",
                                "archive": "aboard.knowledge.source.txt-1.0.0-windows-amd64.zip",
                                "sha256": "a" * 64,
                                "size": 100,
                                "workerSha256": "b" * 64,
                            }
                        ],
                    }
                ),
                encoding="utf-8",
            )
            with self.assertRaisesRegex(plugin_ctl.GuardError, "missing release ledger entry"):
                plugin_ctl.validate_market_and_release_ledger(records, root, require_ledger=True)


if __name__ == "__main__":
    unittest.main()
