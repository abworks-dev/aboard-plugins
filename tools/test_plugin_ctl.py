"""Unit tests for tools/plugin_ctl.py static guards, market generation, and immutable release ledger."""

from contextlib import redirect_stderr, redirect_stdout
import io
import json
from pathlib import Path
import shutil
import tempfile
import unittest
from unittest.mock import patch

import sys

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from tools import plugin_ctl  # noqa: E402


class PluginCtlGuardTests(unittest.TestCase):
    def _make_synthetic_repo(self, root: Path) -> None:
        (root / "LICENSE").write_text("Apache License\nVersion 2.0\n", encoding="utf-8")
        (root / "NOTICE").write_text("Aboard Official Capability Plugins\n", encoding="utf-8")
        (root / "THIRD_PARTY_NOTICES.txt").write_text("Third-Party Software Notices\n", encoding="utf-8")
        (root / "TRADEMARKS.md").write_text("# Trademarks\n", encoding="utf-8")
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
        (pdir / "CHANGELOG.md").write_text(
            "# Changelog\n\n## [1.0.0] - 2026-12-25\n\n- 首发版本支持 UTF-8 纯文本分段解析。\n",
            encoding="utf-8",
        )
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
            market = plugin_ctl.generate_market_doc(records)
            item = market["items"][0]
            self.assertEqual(item["changelog"], "plugins/knowledge/source-txt/CHANGELOG.md")
            self.assertEqual(item["updatedAt"], "2026-12-25")
            self.assertEqual(item["compatibility"], {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.4.0"})
            self.assertEqual(
                item["versions"],
                [{"version": "1.0.0", "date": "2026-12-25", "notes": ["首发版本支持 UTF-8 纯文本分段解析。"]}],
            )

    def test_changelog_preserves_calendar_dates_whitespace_and_notes(self):
        for release_date in (
            "0001-01-01", "0004-02-29", "0099-12-31", "0100-02-28", "0400-02-29",
            "1900-02-28", "2000-02-29", "2026-04-30", "2100-02-28", "2400-02-29", "9999-12-31",
        ):
            with self.subTest(release_date=release_date):
                text = (
                    "## Overview\r\n"
                    f"  ##\t [ 1.0.0 ] \t-\t{release_date}  \r\n"
                    "## Changes\r\n- current\r\n"
                    "### [Details]\r\n##[not a release]\r\n* extra\r\n"
                    "## [0.9.0]-0001-01-01\r\n- previous\r\n"
                )
                self.assertEqual(
                    plugin_ctl.parse_changelog(text, "1.0.0", "synthetic"),
                    [
                        {"version": "1.0.0", "date": release_date, "notes": ["current", "extra"]},
                        {"version": "0.9.0", "date": "0001-01-01", "notes": ["previous"]},
                    ],
                )

    def test_changelog_rejects_impossible_calendar_dates_after_valid_release(self):
        for day in (
            "0000-01-01", "0001-02-29", "0099-02-29", "0100-02-29", "1900-02-29",
            "2100-02-29", "2026-02-29", "2024-02-30", "2026-04-31", "2026-06-31",
            "2026-09-31", "2026-11-31", "2026-01-32", "2026-00-01", "2026-13-01", "2026-01-00",
        ):
            text = f"## [1.0.0] - 2026-12-25\n- current\n## [0.9.0] - {day}\n- previous\n"
            with self.subTest(day=day), self.assertRaisesRegex(
                plugin_ctl.GuardError, "synthetic: invalid CHANGELOG release date.*line 3"
            ):
                plugin_ctl.parse_changelog(text, "1.0.0", "synthetic")

    def test_changelog_never_skips_malformed_release_headings(self):
        valid = "## [1.0.0] - 2026-12-25\n- current\n"
        for heading in (
            "## [", "## [] - 2026-01-01", "## [0.9.0]", "## [0.9.0] -", "## [0.9.0 - 2026-01-01",
            "## [0.9.0] : 2026-01-01", "## [0.9.0] - 2026-01-01 extra", "  ##\t [0.9.0] - 2026-1-1  ",
            "## [0.9.0] - 2026-01-1", "## [0.9.0] - 001-01-01", "## [0.9.0] - 10000-01-01",
            "## [0.9.0] - 20260101", "## [0.9.0] - 2026-W01-1", "## [0.9.0] - 2026/01/01",
            "## [0.9.0] - ２０２６-01-01", "## [0.9.0] - 2026-٠١-01", "## [0.9.0] - 2026-01-０１",
        ):
            malformed = f"{heading}\n- must not leak\n"
            for line, text in ((1, malformed + valid), (3, valid + malformed)):
                with self.subTest(heading=heading, line=line), self.assertRaisesRegex(
                    plugin_ctl.GuardError, f"synthetic: invalid CHANGELOG heading on line {line},"
                ):
                    plugin_ctl.parse_changelog(text, "1.0.0", "synthetic")

    def test_changelog_rejects_invalid_version_even_with_a_valid_date(self):
        for version in ("bad", "0.9", "01.0.0"):
            text = f"## [1.0.0] - 2026-12-25\n## [{version}] - 2026-01-01\n"
            with self.subTest(version=version), self.assertRaisesRegex(
                plugin_ctl.GuardError, "invalid CHANGELOG version heading"
            ):
                plugin_ctl.parse_changelog(text, "1.0.0", "synthetic")

    def test_rejects_mismatched_or_invalid_changelog_entries(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            cpath = root / "plugins/knowledge/source-txt/CHANGELOG.md"
            cpath.write_text("# Changelog\n\n## [0.9.0] - 2026-12-25\n\n- old\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "top CHANGELOG.md release"):
                plugin_ctl.load_and_validate_plugins(root)

            cpath.write_text("# Changelog\n\n## [1.0.0] - 2026-02-31\n\n- bad date\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid CHANGELOG release date"):
                plugin_ctl.load_and_validate_plugins(root)

            cpath.write_text(
                "# Changelog\n\n## [1.0.0] - 2026-12-25\n\n- current\n\n## [1.0.0] - 2026-12-20\n\n- dup\n",
                encoding="utf-8",
            )
            with self.assertRaisesRegex(plugin_ctl.GuardError, "duplicate CHANGELOG version"):
                plugin_ctl.load_and_validate_plugins(root)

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

    def test_requires_third_party_notices_and_trademarks(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            (root / "THIRD_PARTY_NOTICES.txt").unlink()
            with self.assertRaisesRegex(plugin_ctl.GuardError, "THIRD_PARTY_NOTICES.txt"):
                plugin_ctl.load_and_validate_plugins(root)

            (root / "THIRD_PARTY_NOTICES.txt").write_text("Third-Party Software Notices\n", encoding="utf-8")
            (root / "TRADEMARKS.md").unlink()
            with self.assertRaisesRegex(plugin_ctl.GuardError, "TRADEMARKS.md"):
                plugin_ctl.load_and_validate_plugins(root)

    def test_validates_yanked_entries_and_blocks_yanked_active_version(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            records = plugin_ctl.load_and_validate_plugins(root)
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
                            },
                            {
                                "id": "aboard.knowledge.source.txt",
                                "version": "1.0.0",
                                "platform": "linux-amd64",
                                "releaseTag": "v2.0.0",
                                "archive": "aboard.knowledge.source.txt-1.0.0-linux-amd64.zip",
                                "sha256": "c" * 64,
                                "size": 100,
                                "workerSha256": "d" * 64,
                            },
                        ],
                        "yanked": [
                            {
                                "id": "aboard.knowledge.source.txt",
                                "version": "1.0.0",
                                "reason": "CVE-2026-0001 emergency yank",
                                "replacementVersion": "1.0.1",
                            }
                        ],
                    }
                ),
                encoding="utf-8",
            )
            with self.assertRaisesRegex(plugin_ctl.GuardError, "is yanked in release/plugins.json"):
                plugin_ctl.validate_market_and_release_ledger(records, root, require_ledger=True, verify_signature=False)

    def test_verifies_real_repo_ed25519_ledger_signature(self):
        info = plugin_ctl.verify_release_ledger_signature(REPO_ROOT)
        self.assertEqual(info["keyId"], "aboard-plugins-root-2026-v1")
        self.assertGreaterEqual(info["sequence"], 1)

    def test_readme_hygiene_rejects_xss_tracking_http_and_broken_links(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            readme = root / "plugins/knowledge/source-txt/README.md"
            self.assertEqual(plugin_ctl.validate_readme_hygiene(root), 2)

            # Code block examples with http://localhost or <script> stay allowed.
            readme.write_text("# Safe\n\n```html\n<script>alert(1)</script>\nhttp://localhost:8080\n```\n", encoding="utf-8")
            self.assertEqual(plugin_ctl.validate_readme_hygiene(root), 2)

            # Raw HTML tag rejected.
            readme.write_text("# Bad\n\n<script>alert(1)</script>\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "forbidden raw HTML tag"):
                plugin_ctl.validate_readme_hygiene(root)

            # Remote tracking pixel image rejected.
            readme.write_text("# Bad\n\n![pixel](https://tracker.example/p.png)\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "remote markdown image"):
                plugin_ctl.validate_readme_hygiene(root)

            # Insecure http:// link rejected.
            readme.write_text("# Bad\n\nSee [site](http://example.com/docs).\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "insecure http:// link"):
                plugin_ctl.validate_readme_hygiene(root)

            # Broken relative link rejected.
            readme.write_text("# Bad\n\nSee [missing](./DOES_NOT_EXIST.md).\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "broken relative link"):
                plugin_ctl.validate_readme_hygiene(root)

    def test_license_classifier_blocks_copyleft_and_accepts_permissive(self):
        self.assertEqual(
            plugin_ctl.classify_license_text("Apache License\nVersion 2.0, January 2004\nhttp://www.apache.org/licenses/"),
            ("Apache-2.0", "permissive"),
        )
        self.assertEqual(
            plugin_ctl.classify_license_text(
                'MIT License\nPermission is hereby granted, free of charge, to any person obtaining a copy, '
                'to deal in the Software without restriction. THE SOFTWARE IS PROVIDED "AS IS".'
            ),
            ("MIT", "permissive"),
        )
        self.assertEqual(
            plugin_ctl.classify_license_text(
                "Redistribution and use in source and binary forms, with or without modification, are permitted. "
                "Neither the name of the copyright holder nor the names of its contributors may be used."
            ),
            ("BSD-3-Clause", "permissive"),
        )
        self.assertEqual(
            plugin_ctl.classify_license_text(
                "GNU GENERAL PUBLIC LICENSE\nVersion 3, 29 June 2007\nEveryone is permitted to copy and distribute verbatim copies"
            ),
            ("GPL-3.0-only", "restrictive"),
        )
        self.assertEqual(
            plugin_ctl.classify_license_text("GNU AFFERO GENERAL PUBLIC LICENSE\nVersion 3, 19 November 2007"),
            ("AGPL-3.0-only", "restrictive"),
        )
        self.assertEqual(
            plugin_ctl.classify_license_text("Server Side Public License (SSPL) v1"),
            ("SSPL-1.0", "restrictive"),
        )
        self.assertEqual(
            plugin_ctl.classify_license_text("Business Source License 1.1"),
            ("BSL-1.1", "restrictive"),
        )
        self.assertEqual(
            plugin_ctl.classify_license_text("Proprietary All Rights Reserved."),
            ("UNKNOWN", "unknown"),
        )

    def test_changed_plugins_incremental_ci_classification(self):
        records = plugin_ctl.load_and_validate_plugins(REPO_ROOT)

        # Docs-only PR skips matrix rebuild.
        docs_scope = plugin_ctl.classify_changed_paths(["README.md", "docs/development.md"], records)
        self.assertEqual(docs_scope["mode"], "none")
        self.assertEqual(docs_scope["buildPlugins"], [])

        # Single Eino plugin PR only rebuilds that plugin.
        eino_scope = plugin_ctl.classify_changed_paths(["plugins/agent/eino-adk/main.go"], records)
        self.assertEqual(eino_scope["mode"], "subset")
        self.assertEqual(eino_scope["plugins"], ["agent/eino-adk"])
        self.assertEqual(eino_scope["buildPlugins"], ["agent/eino-adk"])

        # Single Knowledge plugin PR expands to all Knowledge plugins so the cross-plugin matrix probe runs,
        # while still skipping the heavy Eino and Notification plugins.
        kn_scope = plugin_ctl.classify_changed_paths(["plugins/knowledge/source-pdf/main.go"], records)
        self.assertEqual(kn_scope["mode"], "subset")
        self.assertEqual(kn_scope["plugins"], ["knowledge/source-pdf"])
        expected_kn = sorted(r["slug"] for r in records if r["slug"].startswith("knowledge/"))
        self.assertEqual(kn_scope["buildPlugins"], expected_kn)
        self.assertNotIn("agent/eino-adk", kn_scope["buildPlugins"])

        # Single Notification plugin PR only rebuilds that plugin.
        notify_scope = plugin_ctl.classify_changed_paths(["plugins/notification/webhook/main.go"], records)
        self.assertEqual(notify_scope["mode"], "subset")
        self.assertEqual(notify_scope["plugins"], ["notification/webhook"])
        self.assertEqual(notify_scope["buildPlugins"], ["notification/webhook"])

        # Single Workspace Builder plugin PR only rebuilds that plugin.
        builder_scope = plugin_ctl.classify_changed_paths(["plugins/builder/dsl-migrator/main.go"], records)
        self.assertEqual(builder_scope["mode"], "subset")
        self.assertEqual(builder_scope["plugins"], ["builder/dsl-migrator"])
        self.assertEqual(builder_scope["buildPlugins"], ["builder/dsl-migrator"])

        # Shared SDK/tools/workflow change forces full rebuild.
        sdk_scope = plugin_ctl.classify_changed_paths(["sdk/sdk-locks.json"], records)
        self.assertEqual(sdk_scope["mode"], "all")
        self.assertEqual(len(sdk_scope["buildPlugins"]), len(records))

    def test_resolve_release_tag_scope(self):
        records = plugin_ctl.load_and_validate_plugins(REPO_ROOT)
        packs = plugin_ctl.load_and_validate_packs(records, REPO_ROOT)

        bundle = plugin_ctl.resolve_release_tag_scope("v2.0.0", records, packs=packs)
        self.assertEqual(bundle["mode"], "all")
        self.assertEqual(len(bundle["buildPlugins"]), len(records))

        versions = {r["id"]: r["version"] for r in records}
        single = plugin_ctl.resolve_release_tag_scope(
            "aboard.knowledge.source.pdf-v" + versions["aboard.knowledge.source.pdf"], records, packs=packs
        )
        self.assertEqual(single["mode"], "subset")
        self.assertEqual(single["buildPlugins"], ["knowledge/source-pdf"])

        single_notify = plugin_ctl.resolve_release_tag_scope(
            "aboard.notify.webhook-v" + versions["aboard.notify.webhook"], records, packs=packs
        )
        self.assertEqual(single_notify["mode"], "subset")
        self.assertEqual(single_notify["buildPlugins"], ["notification/webhook"])

        single_builder = plugin_ctl.resolve_release_tag_scope(
            "aboard.builder.dsl-migrator-v" + versions["aboard.builder.dsl-migrator"], records, packs=packs
        )
        self.assertEqual(single_builder["mode"], "subset")
        self.assertEqual(single_builder["buildPlugins"], ["builder/dsl-migrator"])

        single_mcp_builder = plugin_ctl.resolve_release_tag_scope(
            "aboard.builder.mcp-reverse-v" + versions["aboard.builder.mcp-reverse"], records, packs=packs
        )
        self.assertEqual(single_mcp_builder["mode"], "subset")
        self.assertEqual(single_mcp_builder["buildPlugins"], ["builder/mcp-reverse"])

        pack_notify = plugin_ctl.resolve_release_tag_scope("aboard.pack.notification-channels-v1.0.0", records, packs=packs)
        self.assertEqual(pack_notify["mode"], "subset")
        self.assertEqual(
            pack_notify["buildPlugins"],
            [
                "notification/email",
                "notification/feishu",
                "notification/qqbot",
                "notification/webhook",
                "notification/wechat-clawbot",
            ],
        )

        with self.assertRaisesRegex(plugin_ctl.GuardError, "unknown official pack id"):
            plugin_ctl.resolve_release_tag_scope("aboard.pack.nonexistent-v1.0.0", records, packs=packs)

        with self.assertRaisesRegex(plugin_ctl.GuardError, "does not match"):
            plugin_ctl.resolve_release_tag_scope("aboard.knowledge.source.pdf-v9.9.9", records, packs=packs)

        with self.assertRaisesRegex(plugin_ctl.GuardError, "unsupported release tag"):
            plugin_ctl.resolve_release_tag_scope("bad-tag", records, packs=packs)

    def test_notification_channel_domain_scope_validation(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            pdir = root / "plugins/notification/webhook"
            pdir.mkdir(parents=True)
            (pdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/notification/webhook\n\ngo 1.27.2\n",
                encoding="utf-8",
            )
            (pdir / "README.md").write_text("# Webhook\n", encoding="utf-8")
            (pdir / "CHANGELOG.md").write_text("# Changelog\n\n## [1.0.0] - 2026-12-25\n\n- 首发。\n", encoding="utf-8")
            (pdir / "plugin.meta.json").write_text(
                plugin_ctl.format_json(
                    {
                        "title": "Webhook 通知渠道",
                        "summary": "通用 Webhook 通知渠道。",
                        "category": "notification-channel",
                        "tags": ["notification", "webhook"],
                        "platforms": ["windows-amd64", "linux-amd64"],
                        "build": {"entry": ".", "sdks": ["notification"], "thirdPartyProxy": False},
                        "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.4.0"},
                    }
                ),
                encoding="utf-8",
            )
            manifest_path = pdir / "manifest.json"
            base_manifest = {
                "format": "aboard.plugin.v2",
                "id": "aboard.notify.webhook",
                "version": "1.0.0",
                "publisher": "aboard",
                "source": "github.com/abworks-dev/aboard-plugins/plugins/notification/webhook",
                "license": "Apache-2.0",
                "domains": [
                    {
                        "id": "notification.channel",
                        "label": "Webhook",
                        "contract": "aboard.notification-channel/1",
                        "scope": "both",
                    }
                ],
            }
            manifest_path.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")
            records = plugin_ctl.load_and_validate_plugins(root)
            self.assertIn("aboard.notify.webhook", {r["id"] for r in records})

            # Missing scope on notification-channel domain must fail.
            missing_scope = json.loads(json.dumps(base_manifest))
            missing_scope["domains"][0].pop("scope")
            manifest_path.write_text(plugin_ctl.format_json(missing_scope), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must declare exactly id, label, contract, and scope"):
                plugin_ctl.load_and_validate_plugins(root)

            # Invalid scope value must fail.
            bad_scope = json.loads(json.dumps(base_manifest))
            bad_scope["domains"][0]["scope"] = "global"
            manifest_path.write_text(plugin_ctl.format_json(bad_scope), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid notification channel domain scope"):
                plugin_ctl.load_and_validate_plugins(root)

            # Extra scope field on workspace-only knowledge domain must remain forbidden.
            manifest_path.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")
            kn_manifest_path = root / "plugins/knowledge/source-txt/manifest.json"
            kn_doc = json.loads(kn_manifest_path.read_text(encoding="utf-8"))
            kn_doc["domains"][0]["scope"] = "both"
            kn_manifest_path.write_text(plugin_ctl.format_json(kn_doc), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid domain entry"):
                plugin_ctl.load_and_validate_plugins(root)

    def test_workspace_builder_domain_console_scope_validation(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            pdir = root / "plugins/builder/dsl-migrator"
            pdir.mkdir(parents=True)
            (pdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/builder/dsl-migrator\n\ngo 1.27.2\n",
                encoding="utf-8",
            )
            (pdir / "README.md").write_text("# DSL Migrator\n", encoding="utf-8")
            (pdir / "CHANGELOG.md").write_text("# Changelog\n\n## [1.0.0] - 2026-12-29\n\n- 首发。\n", encoding="utf-8")
            (pdir / "plugin.meta.json").write_text(
                plugin_ctl.format_json(
                    {
                        "title": "DSL 迁移引擎",
                        "summary": "确定性迁移工作区构建引擎。",
                        "category": "workspace-builder",
                        "tags": ["builder", "dsl"],
                        "platforms": ["windows-amd64", "linux-amd64"],
                        "build": {"entry": ".", "sdks": ["builder"], "thirdPartyProxy": False},
                        "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.7.0"},
                    }
                ),
                encoding="utf-8",
            )
            manifest_path = pdir / "manifest.json"
            base_manifest = {
                "format": "aboard.plugin.v2",
                "id": "aboard.builder.dsl-migrator",
                "version": "1.0.0",
                "publisher": "aboard",
                "source": "github.com/abworks-dev/aboard-plugins/plugins/builder/dsl-migrator",
                "license": "Apache-2.0",
                "permissions": {"network": False},
                "domains": [
                    {
                        "id": "workspace.builder",
                        "label": "Workspace Builder Engine",
                        "contract": "aboard.workspace-builder/1",
                        "scope": "console",
                    }
                ],
            }
            manifest_path.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")
            records = plugin_ctl.load_and_validate_plugins(root)
            self.assertIn("aboard.builder.dsl-migrator", {r["id"] for r in records})

            # Missing scope on workspace-builder domain must fail closed.
            missing_scope = json.loads(json.dumps(base_manifest))
            missing_scope["domains"][0].pop("scope")
            manifest_path.write_text(plugin_ctl.format_json(missing_scope), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must declare exactly id, label, contract, and scope"):
                plugin_ctl.load_and_validate_plugins(root)

            # Non-console scope must fail closed in v1.
            for bad_scope_val in ("workspace", "both", "global"):
                bad_scope = json.loads(json.dumps(base_manifest))
                bad_scope["domains"][0]["scope"] = bad_scope_val
                manifest_path.write_text(plugin_ctl.format_json(bad_scope), encoding="utf-8")
                with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid workspace builder domain scope"):
                    plugin_ctl.load_and_validate_plugins(root)

    def _add_synthetic_plugin(
        self,
        root: Path,
        *,
        rel: str,
        pid: str,
        version: str,
        title: str,
        category: str,
        domain_id: str,
        contract: str,
        tags: list[str],
    ) -> None:
        pdir = root / rel
        pdir.mkdir(parents=True, exist_ok=True)
        (pdir / "go.mod").write_text(
            f"module github.com/abworks-dev/aboard-plugins/{rel}\n\ngo 1.27.2\n",
            encoding="utf-8",
        )
        (pdir / "README.md").write_text(f"# {title}\n", encoding="utf-8")
        (pdir / "CHANGELOG.md").write_text(
            f"# Changelog\n\n## [{version}] - 2026-12-25\n\n- 首发版本。\n",
            encoding="utf-8",
        )
        (pdir / "manifest.json").write_text(
            plugin_ctl.format_json(
                {
                    "format": "aboard.plugin.v2",
                    "id": pid,
                    "version": version,
                    "publisher": "aboard",
                    "source": f"github.com/abworks-dev/aboard-plugins/{rel}",
                    "license": "Apache-2.0",
                    "domains": [{"id": domain_id, "label": title, "contract": contract}],
                }
            ),
            encoding="utf-8",
        )
        (pdir / "plugin.meta.json").write_text(
            plugin_ctl.format_json(
                {
                    "title": title,
                    "summary": f"{title} 摘要。",
                    "category": category,
                    "tags": tags,
                    "platforms": ["windows-amd64", "linux-amd64"],
                    "build": {"entry": ".", "sdks": [], "thirdPartyProxy": False},
                    "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.4.0"},
                }
            ),
            encoding="utf-8",
        )

    def _make_synthetic_pack_repo(self, root: Path) -> dict:
        self._make_synthetic_repo(root)
        self._add_synthetic_plugin(
            root,
            rel="plugins/knowledge/source-srt",
            pid="aboard.knowledge.source.srt",
            version="1.0.0",
            title="SRT 字幕解析",
            category="knowledge-capability",
            domain_id="knowledge.source",
            contract="aboard.knowledge-runtime/1",
            tags=["knowledge", "srt"],
        )
        self._add_synthetic_plugin(
            root,
            rel="plugins/knowledge/index-attachment",
            pid="aboard.knowledge.index.attachment",
            version="1.0.0",
            title="知识索引构建器",
            category="knowledge-capability",
            domain_id="knowledge.index",
            contract="aboard.knowledge-runtime/1",
            tags=["knowledge", "index"],
        )
        self._add_synthetic_plugin(
            root,
            rel="plugins/agent/eino-adk",
            pid="aboard.agent.runtime.eino-adk",
            version="1.1.0",
            title="智能体运行时",
            category="agent-runtime",
            domain_id="agent.runtime",
            contract="aboard.agent-runtime/1",
            tags=["agent", "eino"],
        )

        packs_dir = root / "packs"
        packs_dir.mkdir()
        pack_doc = {
            "id": "aboard.pack.knowledge-test",
            "title": "知识库测试套装",
            "summary": "用于验证声明式插件套装与离线导出的合成套装。",
            "category": "knowledge-capability",
            "tags": ["knowledge", "pack"],
            "slots": [
                {
                    "id": "source",
                    "label": "文档解析层",
                    "domain": "knowledge.source",
                    "contract": "aboard.knowledge-runtime/1",
                    "role": "recommended",
                    "multi": True,
                    "defaultPlugins": ["aboard.knowledge.source.txt"],
                    "optionalPlugins": ["aboard.knowledge.source.srt"],
                },
                {
                    "id": "index",
                    "label": "索引构建层",
                    "domain": "knowledge.index",
                    "contract": "aboard.knowledge-runtime/1",
                    "role": "recommended",
                    "multi": False,
                    "defaultPlugins": ["aboard.knowledge.index.attachment"],
                },
                {
                    "id": "agent-ext",
                    "label": "可选智能体扩展",
                    "domain": "agent.runtime",
                    "contract": "aboard.agent-runtime/1",
                    "role": "optional",
                    "multi": False,
                    "defaultPlugins": ["aboard.agent.runtime.eino-adk"],
                },
            ],
        }
        (packs_dir / "knowledge-test.pack.json").write_text(plugin_ctl.format_json(pack_doc), encoding="utf-8")
        records = plugin_ctl.load_and_validate_plugins(root)
        packs = plugin_ctl.load_and_validate_packs(records, root)
        (root / "market.json").write_text(plugin_ctl.format_json(plugin_ctl.generate_market_doc(records, packs)), encoding="utf-8")
        return pack_doc

    def test_valid_packs_aggregate_into_market_and_enforce_zero_drift(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_pack_repo(root)
            plugin_ctl.validate_repo_independence(root)
            records = plugin_ctl.load_and_validate_plugins(root)
            packs = plugin_ctl.load_and_validate_packs(records, root)
            plugin_ctl.validate_market_and_release_ledger(records, root, packs=packs)

            market = json.loads((root / "market.json").read_text(encoding="utf-8"))
            self.assertEqual(market["version"], 2)
            self.assertEqual(market["kind"], "plugins")
            self.assertEqual(len(market["packs"]), 1)
            pack = market["packs"][0]
            self.assertEqual(pack["id"], "aboard.pack.knowledge-test")
            self.assertEqual([s["id"] for s in pack["slots"]], ["source", "index", "agent-ext"])
            self.assertEqual(pack["slots"][0]["optionalPlugins"], ["aboard.knowledge.source.srt"])
            self.assertNotIn("optionalPlugins", pack["slots"][1])

            # Mutating pack descriptor without syncing market.json must fail zero-drift check.
            pack_path = root / "packs/knowledge-test.pack.json"
            mutated = json.loads(pack_path.read_text(encoding="utf-8"))
            mutated["summary"] = "修改后的套装摘要。"
            pack_path.write_text(plugin_ctl.format_json(mutated), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "market.json differs"):
                plugin_ctl.validate_market_and_release_ledger(records, root)

    def test_real_repo_packs_are_pure_manifest_and_match_market(self):
        records = plugin_ctl.load_and_validate_plugins(REPO_ROOT)
        packs = plugin_ctl.load_and_validate_packs(records, REPO_ROOT)
        self.assertEqual(
            [p["id"] for p in packs],
            [
                "aboard.pack.agent-workflow-suite",
                "aboard.pack.knowledge-local",
                "aboard.pack.knowledge-providers",
                "aboard.pack.notification-channels",
                "aboard.pack.workflow-adapters",
                "aboard.pack.workflow-ecosystem-starters",
            ],
        )
        market = json.loads((REPO_ROOT / "market.json").read_text(encoding="utf-8"))
        self.assertEqual(market["packs"], packs)
        by_id = {p["id"]: p for p in packs}
        self.assertEqual(
            [s["id"] for s in by_id["aboard.pack.workflow-adapters"]["slots"]],
            ["providers"],
        )
        self.assertEqual(
            [s["id"] for s in by_id["aboard.pack.workflow-ecosystem-starters"]["slots"]],
            ["workflow-providers", "dsl-migration", "knowledge-connectors", "notification-channels"],
        )
        self.assertEqual(
            [s["id"] for s in by_id["aboard.pack.knowledge-local"]["slots"]],
            ["source", "index", "retrieval", "chunker", "rerank"],
        )
        self.assertEqual(
            [s["id"] for s in by_id["aboard.pack.knowledge-providers"]["slots"]],
            ["providers"],
        )
        self.assertEqual(
            [s["id"] for s in by_id["aboard.pack.agent-workflow-suite"]["slots"]],
            ["agent-runtime"],
        )
        self.assertEqual(
            [s["id"] for s in by_id["aboard.pack.notification-channels"]["slots"]],
            ["general-channels", "im-channels"],
        )

    def test_pack_validation_rejects_invalid_descriptors(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            base_pack = self._make_synthetic_pack_repo(root)
            records = plugin_ctl.load_and_validate_plugins(root)
            pack_path = root / "packs/knowledge-test.pack.json"

            def write_pack(doc: dict) -> None:
                pack_path.write_text(plugin_ctl.format_json(doc), encoding="utf-8")

            # 1. Unknown plugin ID in defaultPlugins
            bad = json.loads(json.dumps(base_pack))
            bad["slots"][1]["defaultPlugins"] = ["aboard.knowledge.index.nonexistent"]
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "unknown plugin id"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 2. Unknown plugin ID in optionalPlugins
            bad = json.loads(json.dumps(base_pack))
            bad["slots"][0]["optionalPlugins"] = ["aboard.knowledge.source.missing"]
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "unknown plugin id"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 3. Domain mismatch (valid plugin not used in other slots, wrong domain for slot)
            bad = json.loads(json.dumps(base_pack))
            bad["slots"][0].pop("optionalPlugins", None)
            bad["slots"][1]["defaultPlugins"] = ["aboard.knowledge.source.srt"]
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "requires \\('knowledge.index', 'aboard.knowledge-runtime/1'\\)"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 4. Contract mismatch
            bad = json.loads(json.dumps(base_pack))
            bad["slots"][1]["contract"] = "aboard.agent-runtime/1"
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "requires \\('knowledge.index', 'aboard.agent-runtime/1'\\)"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 5. Duplicate slot ID
            bad = json.loads(json.dumps(base_pack))
            bad["slots"][1]["id"] = "source"
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "duplicate slot id"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 6. Duplicate plugin ID across a slot's defaultPlugins and optionalPlugins
            bad = json.loads(json.dumps(base_pack))
            bad["slots"][0]["optionalPlugins"] = ["aboard.knowledge.source.txt"]
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "duplicate plugin id"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 7. Duplicate plugin ID within defaultPlugins
            bad = json.loads(json.dumps(base_pack))
            bad["slots"][0]["defaultPlugins"] = ["aboard.knowledge.source.txt", "aboard.knowledge.source.txt"]
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "duplicate plugin id"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 7b. Duplicate plugin ID across two slots in the same pack
            bad = json.loads(json.dumps(base_pack))
            bad["slots"].append(
                {
                    "id": "source-alt",
                    "label": "重复解析槽位",
                    "domain": "knowledge.source",
                    "contract": "aboard.knowledge-runtime/1",
                    "role": "optional",
                    "multi": False,
                    "defaultPlugins": ["aboard.knowledge.source.txt"],
                }
            )
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "duplicate plugin id .* across slots"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 8. Invalid role
            bad = json.loads(json.dumps(base_pack))
            bad["slots"][0]["role"] = "required"
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid role"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 9. Invalid category / tags
            bad = json.loads(json.dumps(base_pack))
            bad["category"] = "unknown-category"
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid pack category"):
                plugin_ctl.load_and_validate_packs(records, root)

            bad = json.loads(json.dumps(base_pack))
            bad["tags"] = ["BAD_TAG"]
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid pack tag"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 10. Non-multi slot with >1 defaultPlugins
            bad = json.loads(json.dumps(base_pack))
            bad["slots"][0]["multi"] = False
            bad["slots"][0]["defaultPlugins"] = ["aboard.knowledge.source.txt", "aboard.knowledge.source.srt"]
            bad["slots"][0].pop("optionalPlugins", None)
            write_pack(bad)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "non-multi slot"):
                plugin_ctl.load_and_validate_packs(records, root)

            # 11. Duplicate pack ID across two pack files
            write_pack(base_pack)
            dup_path = root / "packs/duplicate.pack.json"
            dup_path.write_text(plugin_ctl.format_json(base_pack), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "duplicate pack id"):
                plugin_ctl.load_and_validate_packs(records, root)
            dup_path.unlink()

            # 12. Stray non-.pack.json file inside packs/
            stray_path = root / "packs/typo.json"
            stray_path.write_text("{}\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must end with '.pack.json'"):
                plugin_ctl.load_and_validate_packs(records, root)

    def _populate_synthetic_release_and_archives(self, root: Path, archives_dir: Path) -> dict[str, bytes]:
        archives_dir.mkdir(parents=True, exist_ok=True)
        blobs = {
            ("aboard.knowledge.source.txt", "1.0.0", "windows-amd64"): b"PK-synthetic-txt-win-bytes",
            ("aboard.knowledge.source.srt", "1.0.0", "windows-amd64"): b"PK-synthetic-srt-win-bytes-extra",
            ("aboard.knowledge.index.attachment", "1.0.0", "windows-amd64"): b"PK-synthetic-index-win",
            ("aboard.agent.runtime.eino-adk", "1.1.0", "windows-amd64"): b"PK-synthetic-agent-win-110",
        }
        packages = []
        by_name: dict[str, bytes] = {}
        for (pid, ver, plat), raw in sorted(blobs.items()):
            name = f"{pid}-{ver}-{plat}.zip"
            (archives_dir / name).write_bytes(raw)
            by_name[name] = raw
            packages.append(
                {
                    "id": pid,
                    "version": ver,
                    "platform": plat,
                    "releaseTag": "v2.0.0",
                    "archive": name,
                    "sha256": plugin_ctl.sha256_bytes(raw),
                    "size": len(raw),
                    "workerSha256": plugin_ctl.sha256_bytes(b"worker:" + raw),
                }
            )
        ledger_dir = root / "release"
        ledger_dir.mkdir(exist_ok=True)
        (ledger_dir / "plugins.json").write_text(
            plugin_ctl.format_json({"version": 1, "packages": packages}),
            encoding="utf-8",
        )
        return by_name

    def test_export_offline_pack_with_and_without_optional(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            root.mkdir()
            self._make_synthetic_pack_repo(root)
            archives_dir = Path(tmp) / "archives"
            by_name = self._populate_synthetic_release_and_archives(root, archives_dir)

            # Default export (without --include-optional): only recommended slots' defaultPlugins (txt + index).
            out_default = Path(tmp) / "out-default"
            manifest_default = plugin_ctl.export_offline_pack(
                "aboard.pack.knowledge-test",
                "windows-amd64",
                archives_dir,
                out_default,
                include_optional=False,
                repo_root=root,
            )
            self.assertEqual(manifest_default["format"], "aboard.offline-pack.v1")
            self.assertFalse(manifest_default["includeOptional"])
            self.assertEqual(manifest_default["packageCount"], 2)
            self.assertEqual(
                [p["id"] for p in manifest_default["packages"]],
                ["aboard.knowledge.source.txt", "aboard.knowledge.index.attachment"],
            )
            self.assertEqual(
                json.loads((out_default / "pack-manifest.json").read_text(encoding="utf-8")),
                manifest_default,
            )
            expected_default_zips = [
                "aboard.knowledge.index.attachment-1.0.0-windows-amd64.zip",
                "aboard.knowledge.source.txt-1.0.0-windows-amd64.zip",
            ]
            for name in expected_default_zips:
                self.assertEqual((out_default / name).read_bytes(), by_name[name])
            self.assertFalse((out_default / "aboard.knowledge.source.srt-1.0.0-windows-amd64.zip").exists())
            self.assertFalse((out_default / "aboard.agent.runtime.eino-adk-1.1.0-windows-amd64.zip").exists())
            expected_sums = "".join(f"{plugin_ctl.sha256_bytes(by_name[n])}  {n}\n" for n in expected_default_zips)
            self.assertEqual((out_default / "SHA256SUMS").read_text(encoding="ascii"), expected_sums)
            self.assertTrue((out_default / "LICENSE").is_file())
            self.assertTrue((out_default / "NOTICE").is_file())
            self.assertTrue((out_default / "THIRD_PARTY_NOTICES.txt").is_file())

            # Full export (with --include-optional): includes optionalPlugins (srt) AND optional slot (agent-ext).
            out_opt = Path(tmp) / "out-optional"
            manifest_opt = plugin_ctl.export_offline_pack(
                "aboard.pack.knowledge-test",
                "windows-amd64",
                archives_dir,
                out_opt,
                include_optional=True,
                repo_root=root,
            )
            self.assertTrue(manifest_opt["includeOptional"])
            self.assertEqual(manifest_opt["packageCount"], 4)
            self.assertEqual(
                [p["id"] for p in manifest_opt["packages"]],
                [
                    "aboard.knowledge.source.txt",
                    "aboard.knowledge.source.srt",
                    "aboard.knowledge.index.attachment",
                    "aboard.agent.runtime.eino-adk",
                ],
            )
            for name, raw in by_name.items():
                self.assertEqual((out_opt / name).read_bytes(), raw)
            expected_opt_sums = "".join(f"{plugin_ctl.sha256_bytes(by_name[n])}  {n}\n" for n in sorted(by_name))
            self.assertEqual((out_opt / "SHA256SUMS").read_text(encoding="ascii"), expected_opt_sums)

    def test_export_offline_pack_refuses_missing_mismatched_and_yanked_archives(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "repo"
            root.mkdir()
            self._make_synthetic_pack_repo(root)
            archives_dir = Path(tmp) / "archives"
            by_name = self._populate_synthetic_release_and_archives(root, archives_dir)
            target_name = "aboard.knowledge.source.txt-1.0.0-windows-amd64.zip"
            orig_bytes = by_name[target_name]

            # 1. Digest mismatch (same byte length, mutated content) -> refused cleanly, no partial output dir.
            (archives_dir / target_name).write_bytes(b"X" + orig_bytes[1:])
            out_bad_sha = Path(tmp) / "out-bad-sha"
            with self.assertRaisesRegex(plugin_ctl.GuardError, "SHA-256 mismatch"):
                plugin_ctl.export_offline_pack(
                    "aboard.pack.knowledge-test",
                    "windows-amd64",
                    archives_dir,
                    out_bad_sha,
                    repo_root=root,
                )
            self.assertFalse(out_bad_sha.exists())

            # 2. Size mismatch -> refused cleanly, no partial output dir.
            (archives_dir / target_name).write_bytes(orig_bytes + b"!")
            out_bad_size = Path(tmp) / "out-bad-size"
            with self.assertRaisesRegex(plugin_ctl.GuardError, "size mismatch"):
                plugin_ctl.export_offline_pack(
                    "aboard.pack.knowledge-test",
                    "windows-amd64",
                    archives_dir,
                    out_bad_size,
                    repo_root=root,
                )
            self.assertFalse(out_bad_size.exists())

            # 3. Missing archive -> refused cleanly, no partial output dir.
            (archives_dir / target_name).unlink()
            out_missing = Path(tmp) / "out-missing"
            with self.assertRaisesRegex(plugin_ctl.GuardError, "missing required archive"):
                plugin_ctl.export_offline_pack(
                    "aboard.pack.knowledge-test",
                    "windows-amd64",
                    archives_dir,
                    out_missing,
                    repo_root=root,
                )
            self.assertFalse(out_missing.exists())

            # 4. Restore archive and verify existing output directory is refused.
            (archives_dir / target_name).write_bytes(orig_bytes)
            existing_out = Path(tmp) / "already-exists"
            existing_out.mkdir()
            with self.assertRaisesRegex(plugin_ctl.GuardError, "output directory already exists"):
                plugin_ctl.export_offline_pack(
                    "aboard.pack.knowledge-test",
                    "windows-amd64",
                    archives_dir,
                    existing_out,
                    repo_root=root,
                )

            # 5. Yanked plugin version in release/plugins.json -> refused cleanly.
            ledger_path = root / "release/plugins.json"
            ledger = json.loads(ledger_path.read_text(encoding="utf-8"))
            ledger["yanked"] = [
                {
                    "id": "aboard.knowledge.source.txt",
                    "version": "1.0.0",
                    "reason": "security advisory",
                }
            ]
            ledger_path.write_text(plugin_ctl.format_json(ledger), encoding="utf-8")
            out_yanked = Path(tmp) / "out-yanked"
            with self.assertRaisesRegex(plugin_ctl.GuardError, "yanked plugin version"):
                plugin_ctl.export_offline_pack(
                    "aboard.pack.knowledge-test",
                    "windows-amd64",
                    archives_dir,
                    out_yanked,
                    repo_root=root,
                )
            self.assertFalse(out_yanked.exists())

            # 6. A release candidate may not have a ledger entry yet. Exercise
            # both rejection paths with a controlled ledger and no archives.
            ledger["yanked"] = []
            ledger_path.write_text(plugin_ctl.format_json(ledger), encoding="utf-8")
            empty_archives = Path(tmp) / "empty-archives"
            empty_archives.mkdir()
            cli_out = Path(tmp) / "cli-out"
            stderr_buf = io.StringIO()
            args = [
                "export-offline-pack", "--pack", "aboard.pack.knowledge-test",
                "--platform", "windows-amd64", "--archives-dir", str(empty_archives), "--out", str(cli_out),
            ]
            with patch.object(plugin_ctl, "REPO_ROOT", root), redirect_stderr(stderr_buf):
                rc = plugin_ctl.main(args)
            self.assertEqual(rc, 1)
            self.assertIn("missing required archive", stderr_buf.getvalue())
            self.assertFalse(cli_out.exists())

            ledger["packages"] = [p for p in ledger["packages"] if p["archive"] != target_name]
            ledger_path.write_text(plugin_ctl.format_json(ledger), encoding="utf-8")
            stderr_buf = io.StringIO()
            with patch.object(plugin_ctl, "REPO_ROOT", root), redirect_stderr(stderr_buf):
                rc = plugin_ctl.main(args)
            self.assertEqual(rc, 1)
            self.assertIn("missing release/plugins.json entry", stderr_buf.getvalue())
            self.assertFalse(cli_out.exists())

    def test_five_platforms_and_v260_sdk_accepted_and_unknown_platform_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            meta_path = root / "plugins/knowledge/source-txt/plugin.meta.json"
            meta = json.loads(meta_path.read_text(encoding="utf-8"))
            meta["platforms"] = ["windows-amd64", "linux-amd64", "linux-arm64", "darwin-arm64", "darwin-amd64"]
            meta["compatibility"]["platformSdk"] = "v2.6.0"
            meta_path.write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")

            records = plugin_ctl.load_and_validate_plugins(root)
            self.assertEqual(len(records), 1)
            self.assertEqual(
                records[0]["platforms"],
                ["windows-amd64", "linux-amd64", "linux-arm64", "darwin-arm64", "darwin-amd64"],
            )
            self.assertEqual(records[0]["compatibility"]["platformSdk"], "v2.6.0")

            meta["platforms"] = ["windows-amd64", "freebsd-amd64"]
            meta_path.write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid platforms"):
                plugin_ctl.load_and_validate_plugins(root)

    def test_invalid_platforms_raise_guard_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            meta_path = root / "plugins/knowledge/source-txt/plugin.meta.json"
            meta = json.loads(meta_path.read_text(encoding="utf-8"))

            invalid_cases = [
                ["windows-amd64", {"os": "darwin"}],
                [{"os": "windows"}],
                ["windows-amd64", ["linux-amd64"]],
                [["darwin-arm64"]],
                ["windows-amd64", 123],
                ["windows-amd64", None],
                ["windows-amd64", True],
                "windows-amd64",
                {"windows-amd64": True},
                None,
                [],
                ["darwin-arm64", "linux-amd64", "darwin-arm64"],
                [*plugin_ctl.PLATFORMS, "windows-amd64"],
                ["darwin-ppc64"],
            ]
            for bad_platforms in invalid_cases:
                with self.subTest(platforms=bad_platforms):
                    meta["platforms"] = bad_platforms
                    meta_path.write_text(plugin_ctl.format_json(meta), encoding="utf-8")
                    with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid platforms"):
                        plugin_ctl.load_and_validate_plugins(root)

    def test_ui_app_permissions_and_max_frame_bytes_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            bdir = root / "plugins/business/demo-ui"
            (bdir / "ui").mkdir(parents=True)
            (bdir / "go.mod").write_text("module github.com/abworks-dev/aboard-plugins/plugins/business/demo-ui\n\ngo 1.27.2\n", encoding="utf-8")
            (bdir / "README.md").write_text("# Demo UI Plugin\n", encoding="utf-8")
            (bdir / "CHANGELOG.md").write_text("# Changelog\n\n## [1.0.0] - 2026-12-26\n\n- 首发版本支持隔离界面面板。\n", encoding="utf-8")
            (bdir / "ui/index.html").write_text("<main><h1>Briefing</h1></main>\n", encoding="utf-8")
            manifest_doc = {
                "format": "aboard.plugin.v2",
                "id": "aboard.business.demo-ui",
                "version": "1.0.0",
                "publisher": "aboard",
                "source": "github.com/abworks-dev/aboard-plugins/plugins/business/demo-ui",
                "license": "Apache-2.0",
                "maxFrameBytes": 4194304,
                "permissions": {"storage": ["kv"], "network": False},
                "uiApp": {
                    "title": "Demo Panel",
                    "entry": "ui/index.html",
                    "allowedActions": ["demo.list"],
                    "maxBytes": 262144,
                    "allowForms": True,
                },
                "actions": [
                    {
                        "id": "demo.list",
                        "label": "List",
                        "scope": "workspace",
                        "input": {"type": "object", "properties": {}, "additionalProperties": False},
                        "output": {"type": "object", "properties": {"ok": {"type": "boolean"}}, "required": ["ok"], "additionalProperties": False},
                    }
                ],
            }
            (bdir / "manifest.json").write_text(plugin_ctl.format_json(manifest_doc), encoding="utf-8")
            (bdir / "plugin.meta.json").write_text(
                plugin_ctl.format_json(
                    {
                        "title": "演示工作台面板",
                        "summary": "提供隔离界面与托管存储示例。",
                        "category": "business",
                        "tags": ["business", "ui"],
                        "platforms": ["windows-amd64", "linux-amd64"],
                        "build": {"entry": ".", "sdks": ["platform"], "thirdPartyProxy": False},
                        "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.5.0"},
                    }
                ),
                encoding="utf-8",
            )
            records = plugin_ctl.load_and_validate_plugins(root)
            self.assertEqual(len(records), 2)

            # Forbidden <meta> tag in ui/index.html must fail closed.
            (bdir / "ui/index.html").write_text('<meta charset="utf-8"><main>bad</main>', encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "forbidden tag"):
                plugin_ctl.load_and_validate_plugins(root)

            # Undeclared allowedActions must fail closed.
            (bdir / "ui/index.html").write_text("<main>ok</main>", encoding="utf-8")
            manifest_doc["uiApp"]["allowedActions"] = ["demo.undeclared"]
            (bdir / "manifest.json").write_text(plugin_ctl.format_json(manifest_doc), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "allowedActions must reference declared actions"):
                plugin_ctl.load_and_validate_plugins(root)

    def test_knowledge_matrix_extract_worker_chmods_unix_platforms(self):
        from hashlib import sha256
        from unittest import mock
        from zipfile import ZipFile
        from tools.probes import knowledge_matrix

        worker_bytes = b"synthetic-worker-binary"
        worker_sha = sha256(worker_bytes).hexdigest()

        for platform, expect_chmod in (
            ("darwin-arm64", True),
            ("darwin-amd64", True),
            ("linux-amd64", True),
            ("linux-arm64", True),
            ("windows-amd64", False),
        ):
            with self.subTest(platform=platform):
                with tempfile.TemporaryDirectory() as tmp:
                    tmp_path = Path(tmp)
                    archive_path = tmp_path / f"worker-{platform}.zip"
                    exe_name = "worker.exe" if platform == "windows-amd64" else "worker"
                    with ZipFile(archive_path, "w") as zf:
                        zf.writestr(
                            "manifest.json",
                            json.dumps(
                                {
                                    "id": "aboard.knowledge.source.srt",
                                    "platform": platform,
                                    "workerSha256": worker_sha,
                                }
                            ),
                        )
                        zf.writestr(exe_name, worker_bytes)
                    scratch = tmp_path / "scratch"
                    scratch.mkdir()
                    with mock.patch.object(Path, "chmod") as chmod_mock:
                        out_path, _, pkg_id = knowledge_matrix.extract_worker(archive_path, scratch, "srt", platform)
                    self.assertEqual(pkg_id, "aboard.knowledge.source.srt")
                    self.assertTrue(out_path.is_file())
                    if expect_chmod:
                        chmod_mock.assert_called_once_with(0o700)
                    else:
                        chmod_mock.assert_not_called()

    def test_update_release_ledger_append_missing_only_preserves_immutable_entries(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger_dir = root / "release"
            ledger_dir.mkdir()
            existing_win = {
                "id": "aboard.knowledge.source.txt",
                "version": "1.0.0",
                "platform": "windows-amd64",
                "releaseTag": "v2.0.0",
                "archive": "aboard.knowledge.source.txt-1.0.0-windows-amd64.zip",
                "sha256": "1" * 64,
                "size": 1024,
                "workerSha256": "2" * 64,
            }
            (ledger_dir / "plugins.json").write_text(
                plugin_ctl.format_json({"version": 1, "packages": [existing_win]}),
                encoding="utf-8",
            )
            rebuilt_win_different = {
                "id": "aboard.knowledge.source.txt",
                "version": "1.0.0",
                "platform": "windows-amd64",
                "archive": "aboard.knowledge.source.txt-1.0.0-windows-amd64.zip",
                "sha256": "9" * 64,
                "size": 2048,
                "workerSha256": "8" * 64,
            }
            new_darwin = {
                "id": "aboard.knowledge.source.txt",
                "version": "1.0.0",
                "platform": "darwin-arm64",
                "archive": "aboard.knowledge.source.txt-1.0.0-darwin-arm64.zip",
                "sha256": "3" * 64,
                "size": 1500,
                "workerSha256": "4" * 64,
            }

            # Default mode must still reject mutating an existing immutable entry.
            with self.assertRaisesRegex(plugin_ctl.GuardError, "immutable release ledger violation"):
                plugin_ctl.update_release_ledger(
                    [rebuilt_win_different, new_darwin],
                    "v2.1.0",
                    replace_unreleased=False,
                    append_missing_only=False,
                    repo_root=root,
                )

            # append_missing_only=True preserves existing v2.0.0 entry verbatim and appends only missing darwin-arm64.
            recorded = plugin_ctl.update_release_ledger(
                [rebuilt_win_different, new_darwin],
                "v2.1.0",
                append_missing_only=True,
                repo_root=root,
            )
            self.assertEqual(len(recorded), 1)
            self.assertEqual(recorded[0]["platform"], "darwin-arm64")
            self.assertEqual(recorded[0]["releaseTag"], "v2.1.0")

            doc = json.loads((ledger_dir / "plugins.json").read_text(encoding="utf-8"))
            by_plat = {p["platform"]: p for p in doc["packages"]}
            self.assertEqual(by_plat["windows-amd64"], existing_win)
            self.assertEqual(by_plat["darwin-arm64"]["sha256"], "3" * 64)

            # verify_built_against_ledger with allow_prior_tags=True verifies new tag strictly while honoring prior tag.
            matched = plugin_ctl.verify_built_against_ledger(
                [rebuilt_win_different, new_darwin],
                "v2.1.0",
                repo_root=root,
                allow_prior_tags=True,
            )
            self.assertEqual([m["platform"] for m in matched], ["darwin-arm64"])

            # Mutating the new tag digest must still fail closed.
            tampered_darwin = dict(new_darwin, sha256="f" * 64)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "differs from signed release/plugins.json"):
                plugin_ctl.verify_built_against_ledger(
                    [rebuilt_win_different, tampered_darwin],
                    "v2.1.0",
                    repo_root=root,
                    allow_prior_tags=True,
                )

    def test_connector_category_v280_connector_daemon_and_sdk_lock_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)

            # Register synthetic connector SDK v1.0.0 in sdk/sdk-locks.json
            fake_conn_sdk = b"synthetic-connector-sdk-bytes"
            (root / "sdk/pluginsdk-connector-v1.0.0.zip").write_bytes(fake_conn_sdk)
            lock_path = root / "sdk/sdk-locks.json"
            lock_doc = json.loads(lock_path.read_text(encoding="utf-8"))
            lock_doc["sdks"]["connector"] = {
                "module": "github.com/abworks-dev/aboard-host/pluginsdk/connector",
                "version": "v1.0.0",
                "archive": "sdk/pluginsdk-connector-v1.0.0.zip",
                "sha256": plugin_ctl.sha256_bytes(fake_conn_sdk),
                "size": len(fake_conn_sdk),
            }
            lock_path.write_text(plugin_ctl.format_json(lock_doc), encoding="utf-8")

            pdir = root / "plugins/connector/sample-relay"
            (pdir / "ui").mkdir(parents=True)
            (pdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/connector/sample-relay\n\n"
                "go 1.27.2\n\n"
                "require (\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/connector v1.0.0\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/v2 v2.8.0\n"
                ")\n",
                encoding="utf-8",
            )
            (pdir / "README.md").write_text("# Sample Relay\n", encoding="utf-8")
            (pdir / "CHANGELOG.md").write_text("# Changelog\n\n## [1.0.0] - 2026-12-30\n\n- 首发。\n", encoding="utf-8")
            (pdir / "ui/index.html").write_text("<main><h1>Inbox</h1></main>\n", encoding="utf-8")
            (pdir / "plugin.meta.json").write_text(
                plugin_ctl.format_json(
                    {
                        "title": "示例连接器",
                        "summary": "用于校验连接器分类与守护清单约束。",
                        "category": "connector",
                        "tags": ["connector", "daemon", "webhook"],
                        "platforms": ["windows-amd64", "linux-amd64"],
                        "build": {"entry": ".", "sdks": ["platform", "connector"], "thirdPartyProxy": False},
                        "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.8.0"},
                    }
                ),
                encoding="utf-8",
            )
            base_manifest = {
                "format": "aboard.plugin.v2",
                "id": "aboard.connector.sample-relay",
                "version": "1.0.0",
                "publisher": "aboard",
                "source": "github.com/abworks-dev/aboard-plugins/plugins/connector/sample-relay",
                "license": "Apache-2.0",
                "permissions": {"storage": ["kv"], "network": True},
                "domains": [
                    {"id": "connector.daemon", "label": "Daemon", "contract": "aboard.connector-daemon/1"},
                    {"id": "connector.webhook", "label": "Webhook", "contract": "aboard.connector-webhook/1"},
                ],
                "connectorDaemon": {
                    "heartbeatIntervalMs": 15000,
                    "maxEventBytes": 32768,
                    "maxEventsPerMinute": 60,
                    "declaredTopics": ["connector.message.received", "plugin.custom.relay_status"],
                    "requiredSecretKeys": ["relay_token"],
                    "supportsActionDispatch": True,
                },
                "uiApp": {
                    "title": "Inbox",
                    "entry": "ui/index.html",
                    "allowedActions": ["relay.inbox.list"],
                },
                "actions": [
                    {
                        "id": "relay.inbox.list",
                        "label": "List",
                        "scope": "workspace",
                        "input": {"type": "object", "properties": {}, "required": [], "additionalProperties": False},
                        "output": {"type": "object", "properties": {"ok": {"type": "boolean"}}, "required": ["ok"], "additionalProperties": False},
                    }
                ],
            }
            manifest_path = pdir / "manifest.json"
            manifest_path.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")

            sdks = plugin_ctl.validate_repo_independence(root)
            records = plugin_ctl.load_and_validate_plugins(root)
            plugin_ctl.validate_plugin_sdk_locks(records, sdks)
            rec = next(r for r in records if r["id"] == "aboard.connector.sample-relay")
            self.assertEqual(rec["category"], "connector")
            self.assertEqual(rec["compatibility"]["platformSdk"], "v2.8.0")
            self.assertEqual(
                rec["contracts"],
                ["aboard.connector-daemon/1", "aboard.connector-webhook/1", "aboard.tool/2"],
            )

            # Workspace-only connector domain must reject explicit scope.
            bad_scope = json.loads(json.dumps(base_manifest))
            bad_scope["domains"][0]["scope"] = "workspace"
            manifest_path.write_text(plugin_ctl.format_json(bad_scope), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid domain entry"):
                plugin_ctl.load_and_validate_plugins(root)

            # Missing connectorDaemon when aboard.connector-daemon/1 is declared must fail closed.
            missing_cd = json.loads(json.dumps(base_manifest))
            missing_cd.pop("connectorDaemon")
            manifest_path.write_text(plugin_ctl.format_json(missing_cd), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must provide a connectorDaemon object"):
                plugin_ctl.load_and_validate_plugins(root)

            # Disallowed topic namespace in connectorDaemon must fail closed.
            bad_topic = json.loads(json.dumps(base_manifest))
            bad_topic["connectorDaemon"]["declaredTopics"] = ["workspace.records.created"]
            manifest_path.write_text(plugin_ctl.format_json(bad_topic), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must stay under connector.message"):
                plugin_ctl.load_and_validate_plugins(root)

            # connectorDaemon without connector-daemon domain must fail closed.
            extra_cd = json.loads(json.dumps(base_manifest))
            extra_cd["domains"] = [extra_cd["domains"][1]]
            manifest_path.write_text(plugin_ctl.format_json(extra_cd), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "connectorDaemon is forbidden"):
                plugin_ctl.load_and_validate_plugins(root)

            # Mismatched connector SDK pin in go.mod must fail validate_plugin_sdk_locks.
            manifest_path.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")
            (pdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/connector/sample-relay\n\ngo 1.27.2\n",
                encoding="utf-8",
            )
            records = plugin_ctl.load_and_validate_plugins(root)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must pin locked connector SDK"):
                plugin_ctl.validate_plugin_sdk_locks(records, sdks)

    def test_v290_connector_v110_and_declarative_data_permission_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)

            fake_conn_sdk = b"synthetic-connector-sdk-v110-bytes"
            (root / "sdk/pluginsdk-connector-v1.1.0.zip").write_bytes(fake_conn_sdk)
            lock_path = root / "sdk/sdk-locks.json"
            lock_doc = json.loads(lock_path.read_text(encoding="utf-8"))
            lock_doc["sdks"]["connector"] = {
                "module": "github.com/abworks-dev/aboard-host/pluginsdk/connector",
                "version": "v1.1.0",
                "archive": "sdk/pluginsdk-connector-v1.1.0.zip",
                "sha256": plugin_ctl.sha256_bytes(fake_conn_sdk),
                "size": len(fake_conn_sdk),
            }
            lock_path.write_text(plugin_ctl.format_json(lock_doc), encoding="utf-8")

            pdir = root / "plugins/connector/decl-relay"
            pdir.mkdir(parents=True)
            (pdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/connector/decl-relay\n\n"
                "go 1.27.2\n\n"
                "require (\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/connector v1.1.0\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/v2 v2.9.0\n"
                ")\n",
                encoding="utf-8",
            )
            (pdir / "README.md").write_text("# Decl Relay\n", encoding="utf-8")
            (pdir / "CHANGELOG.md").write_text("# Changelog\n\n## [1.0.0] - 2026-12-30\n\n- 首发。\n", encoding="utf-8")
            (pdir / "plugin.meta.json").write_text(
                plugin_ctl.format_json(
                    {
                        "title": "声明数据中继器",
                        "summary": "验证 v2.9.0、connector v1.1.0 与 declarativeData 权限守卫。",
                        "category": "connector",
                        "tags": ["connector", "declarative"],
                        "platforms": ["windows-amd64", "linux-amd64"],
                        "build": {"entry": ".", "sdks": ["platform", "connector"], "thirdPartyProxy": False},
                        "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.9.0"},
                    }
                ),
                encoding="utf-8",
            )
            base_manifest = {
                "format": "aboard.plugin.v2",
                "id": "aboard.connector.decl-relay",
                "version": "1.0.0",
                "publisher": "aboard",
                "source": "github.com/abworks-dev/aboard-plugins/plugins/connector/decl-relay",
                "license": "Apache-2.0",
                "permissions": {
                    "storage": ["kv"],
                    "network": True,
                    "declarativeData": {"read": True, "writeCas": True, "mediaRead": False},
                },
                "domains": [
                    {"id": "connector.daemon", "label": "Daemon", "contract": "aboard.connector-daemon/1"},
                ],
                "connectorDaemon": {
                    "declaredTopics": ["connector.message.received"],
                },
            }
            mpath = pdir / "manifest.json"
            mpath.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")

            sdks = plugin_ctl.validate_repo_independence(root)
            records = plugin_ctl.load_and_validate_plugins(root)
            plugin_ctl.validate_plugin_sdk_locks(records, sdks)
            rec = next(r for r in records if r["id"] == "aboard.connector.decl-relay")
            self.assertEqual(rec["compatibility"]["platformSdk"], "v2.9.0")

            # Empty declarativeData {} must fail closed.
            bad_empty = json.loads(json.dumps(base_manifest))
            bad_empty["permissions"]["declarativeData"] = {}
            mpath.write_text(plugin_ctl.format_json(bad_empty), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must enable at least one capability"):
                plugin_ctl.load_and_validate_plugins(root)

            # All-false declarativeData must fail closed.
            bad_false = json.loads(json.dumps(base_manifest))
            bad_false["permissions"]["declarativeData"] = {"read": False, "writeCas": False, "mediaRead": False}
            mpath.write_text(plugin_ctl.format_json(bad_false), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must enable at least one capability"):
                plugin_ctl.load_and_validate_plugins(root)

            # Unknown key inside declarativeData must fail closed.
            bad_key = json.loads(json.dumps(base_manifest))
            bad_key["permissions"]["declarativeData"] = {"read": True, "admin": True}
            mpath.write_text(plugin_ctl.format_json(bad_key), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid manifest.permissions.declarativeData"):
                plugin_ctl.load_and_validate_plugins(root)

            # Console-only plugin declaring declarativeData must fail closed.
            cdir = root / "plugins/builder/console-decl"
            cdir.mkdir(parents=True)
            (cdir / "go.mod").write_text("module github.com/abworks-dev/aboard-plugins/plugins/builder/console-decl\n\ngo 1.27.2\n", encoding="utf-8")
            (cdir / "README.md").write_text("# Console Builder\n", encoding="utf-8")
            (cdir / "CHANGELOG.md").write_text("# Changelog\n\n## [1.0.0] - 2026-12-30\n\n- 首发。\n", encoding="utf-8")
            (cdir / "plugin.meta.json").write_text(
                plugin_ctl.format_json(
                    {
                        "title": "控制台构建器",
                        "summary": "验证控制台专用插件禁止声明 declarativeData。",
                        "category": "workspace-builder",
                        "tags": ["builder"],
                        "platforms": ["windows-amd64"],
                        "build": {"entry": ".", "sdks": [], "thirdPartyProxy": False},
                        "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.9.0"},
                    }
                ),
                encoding="utf-8",
            )
            (cdir / "manifest.json").write_text(
                plugin_ctl.format_json(
                    {
                        "format": "aboard.plugin.v2",
                        "id": "aboard.builder.console-decl",
                        "version": "1.0.0",
                        "publisher": "aboard",
                        "source": "github.com/abworks-dev/aboard-plugins/plugins/builder/console-decl",
                        "license": "Apache-2.0",
                        "permissions": {"declarativeData": {"read": True}},
                        "domains": [
                            {
                                "id": "workspace.builder",
                                "label": "Builder",
                                "contract": "aboard.workspace-builder/1",
                                "scope": "console",
                            }
                        ],
                    }
                ),
                encoding="utf-8",
            )
            mpath.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "console-only plugin cannot declare"):
                plugin_ctl.load_and_validate_plugins(root)

    def test_workflow_provider_domain_v2100_ui_app_and_sdk_lock_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)

            fake_wp_sdk = b"synthetic-workflow-provider-sdk-bytes"
            (root / "sdk/pluginsdk-workflowprovider-v1.0.0.zip").write_bytes(fake_wp_sdk)
            lock_path = root / "sdk/sdk-locks.json"
            lock_doc = json.loads(lock_path.read_text(encoding="utf-8"))
            lock_doc["sdks"]["workflow-provider"] = {
                "module": "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider",
                "version": "v1.0.0",
                "archive": "sdk/pluginsdk-workflowprovider-v1.0.0.zip",
                "sha256": plugin_ctl.sha256_bytes(fake_wp_sdk),
                "size": len(fake_wp_sdk),
            }
            lock_path.write_text(plugin_ctl.format_json(lock_doc), encoding="utf-8")

            pdir = root / "plugins/workflow/sample-provider"
            (pdir / "ui").mkdir(parents=True)
            (pdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/workflow/sample-provider\n\n"
                "go 1.27.2\n\n"
                "require (\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/v2 v2.10.0\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/workflowprovider v1.0.0\n"
                ")\n",
                encoding="utf-8",
            )
            (pdir / "README.md").write_text("# Sample Provider\n", encoding="utf-8")
            (pdir / "CHANGELOG.md").write_text("# Changelog\n\n## [2.0.0] - 2026-12-30\n\n- 升级为标准外部工作流服务。\n", encoding="utf-8")
            (pdir / "ui/index.html").write_text("<main><h1>Queue</h1></main>\n", encoding="utf-8")
            (pdir / "plugin.meta.json").write_text(
                plugin_ctl.format_json(
                    {
                        "title": "示例外部工作流服务",
                        "summary": "用于校验外部工作流服务清单与依赖锁。",
                        "category": "workflow-integration",
                        "tags": ["workflow", "provider"],
                        "platforms": ["windows-amd64", "linux-amd64"],
                        "build": {"entry": ".", "sdks": ["platform", "workflow-provider"], "thirdPartyProxy": False},
                        "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.10.0"},
                    }
                ),
                encoding="utf-8",
            )
            base_manifest = {
                "format": "aboard.plugin.v2",
                "id": "aboard.workflow.adapter.sample",
                "version": "2.0.0",
                "publisher": "aboard",
                "source": "github.com/abworks-dev/aboard-plugins/plugins/workflow/sample-provider",
                "license": "Apache-2.0",
                "maxFrameBytes": 4194304,
                "permissions": {"network": True},
                "domains": [
                    {
                        "id": "workflow.provider",
                        "label": "示例外部工作流服务",
                        "contract": "aboard.workflow-provider/1",
                    }
                ],
                "uiApp": {
                    "title": "队列视图",
                    "entry": "ui/index.html",
                    "allowedActions": [],
                },
            }
            manifest_path = pdir / "manifest.json"
            manifest_path.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")

            sdks = plugin_ctl.validate_repo_independence(root)
            records = plugin_ctl.load_and_validate_plugins(root)
            plugin_ctl.validate_plugin_sdk_locks(records, sdks)
            rec = next(r for r in records if r["id"] == "aboard.workflow.adapter.sample")
            self.assertEqual(rec["category"], "workflow-integration")
            self.assertEqual(rec["compatibility"]["platformSdk"], "v2.10.0")
            self.assertEqual(rec["contracts"], ["aboard.workflow-provider/1"])

            # Workspace-only workflow.provider domain must omit scope (matches pluginsdk/v2).
            bad_scope = json.loads(json.dumps(base_manifest))
            bad_scope["domains"][0]["scope"] = "workspace"
            manifest_path.write_text(plugin_ctl.format_json(bad_scope), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid domain entry"):
                plugin_ctl.load_and_validate_plugins(root)

            # Missing workflow-provider SDK pin in go.mod must fail validate_plugin_sdk_locks.
            manifest_path.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")
            (pdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/workflow/sample-provider\n\ngo 1.27.2\n",
                encoding="utf-8",
            )
            records = plugin_ctl.load_and_validate_plugins(root)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must pin locked workflow-provider SDK"):
                plugin_ctl.validate_plugin_sdk_locks(records, sdks)

    def test_workflow_provider_v110_shared_dsl_sdk_lock_for_tool_and_builder_plugins(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)

            fake_wp_sdk = b"synthetic-workflow-provider-v110-sdk-bytes"
            (root / "sdk/pluginsdk-workflowprovider-v1.1.0.zip").write_bytes(fake_wp_sdk)
            lock_path = root / "sdk/sdk-locks.json"
            lock_doc = json.loads(lock_path.read_text(encoding="utf-8"))
            lock_doc["sdks"]["workflow-provider"] = {
                "module": "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider",
                "version": "v1.1.0",
                "archive": "sdk/pluginsdk-workflowprovider-v1.1.0.zip",
                "sha256": plugin_ctl.sha256_bytes(fake_wp_sdk),
                "size": len(fake_wp_sdk),
            }
            lock_path.write_text(plugin_ctl.format_json(lock_doc), encoding="utf-8")

            cdir = root / "plugins/workflow/sample-converter"
            cdir.mkdir(parents=True)
            (cdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/workflow/sample-converter\n\n"
                "go 1.27.2\n\n"
                "require (\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/v2 v2.11.0\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/workflowprovider v1.1.0\n"
                ")\n",
                encoding="utf-8",
            )
            (cdir / "README.md").write_text("# Sample Converter\n", encoding="utf-8")
            (cdir / "CHANGELOG.md").write_text("# Changelog\n\n## [1.2.0] - 2026-12-31\n\n- 迁移至共享解析库。\n", encoding="utf-8")
            (cdir / "plugin.meta.json").write_text(
                plugin_ctl.format_json(
                    {
                        "title": "示例离线转换工具",
                        "summary": "用于校验工具插件消费共享工作流解析库的依赖锁。",
                        "category": "workflow-integration",
                        "tags": ["workflow", "dsl"],
                        "platforms": ["windows-amd64", "linux-amd64"],
                        "build": {"entry": ".", "sdks": ["platform", "workflow-provider"], "thirdPartyProxy": False},
                        "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.11.0"},
                    }
                ),
                encoding="utf-8",
            )
            (cdir / "manifest.json").write_text(
                plugin_ctl.format_json(
                    {
                        "format": "aboard.plugin.v2",
                        "id": "aboard.workflow.converter.sample",
                        "version": "1.2.0",
                        "publisher": "aboard",
                        "source": "github.com/abworks-dev/aboard-plugins/plugins/workflow/sample-converter",
                        "license": "Apache-2.0",
                        "maxFrameBytes": 4194304,
                        "permissions": {"network": False},
                        "actions": [
                            {
                                "id": "dsl.sample",
                                "label": "Sample",
                                "scope": "workspace",
                                "input": {"type": "object", "properties": {}, "required": [], "additionalProperties": False},
                                "output": {"type": "object", "properties": {}, "required": [], "additionalProperties": False},
                            }
                        ],
                    }
                ),
                encoding="utf-8",
            )

            sdks = plugin_ctl.validate_repo_independence(root)
            records = plugin_ctl.load_and_validate_plugins(root)
            plugin_ctl.validate_plugin_sdk_locks(records, sdks)

            # Dropping workflow-provider pin in go.mod while keeping it in build.sdks must fail closed.
            (cdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/workflow/sample-converter\n\n"
                "go 1.27.2\n\n"
                "require github.com/abworks-dev/aboard-host/pluginsdk/v2 v2.11.0\n",
                encoding="utf-8",
            )
            records = plugin_ctl.load_and_validate_plugins(root)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must pin locked workflow-provider SDK"):
                plugin_ctl.validate_plugin_sdk_locks(records, sdks)

    def test_knowledge_provider_domain_v2110_ui_app_dual_domain_and_sdk_lock_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)

            fake_kp_sdk = b"synthetic-knowledge-provider-sdk-bytes"
            fake_wp_sdk = b"synthetic-workflow-provider-sdk-bytes"
            (root / "sdk/pluginsdk-knowledgeprovider-v1.0.0.zip").write_bytes(fake_kp_sdk)
            (root / "sdk/pluginsdk-workflowprovider-v1.0.0.zip").write_bytes(fake_wp_sdk)
            lock_path = root / "sdk/sdk-locks.json"
            lock_doc = json.loads(lock_path.read_text(encoding="utf-8"))
            lock_doc["sdks"]["knowledge-provider"] = {
                "module": "github.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider",
                "version": "v1.0.0",
                "archive": "sdk/pluginsdk-knowledgeprovider-v1.0.0.zip",
                "sha256": plugin_ctl.sha256_bytes(fake_kp_sdk),
                "size": len(fake_kp_sdk),
            }
            lock_doc["sdks"]["workflow-provider"] = {
                "module": "github.com/abworks-dev/aboard-host/pluginsdk/workflowprovider",
                "version": "v1.0.0",
                "archive": "sdk/pluginsdk-workflowprovider-v1.0.0.zip",
                "sha256": plugin_ctl.sha256_bytes(fake_wp_sdk),
                "size": len(fake_wp_sdk),
            }
            lock_path.write_text(plugin_ctl.format_json(lock_doc), encoding="utf-8")

            pdir = root / "plugins/knowledge/provider-dual"
            (pdir / "ui").mkdir(parents=True)
            (pdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/knowledge/provider-dual\n\n"
                "go 1.27.2\n\n"
                "require (\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/knowledgeprovider v1.0.0\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/v2 v2.11.0\n"
                "\tgithub.com/abworks-dev/aboard-host/pluginsdk/workflowprovider v1.0.0\n"
                ")\n",
                encoding="utf-8",
            )
            (pdir / "README.md").write_text("# Dual Provider\n", encoding="utf-8")
            (pdir / "CHANGELOG.md").write_text("# Changelog\n\n## [1.0.0] - 2026-12-30\n\n- 首发双域提供方。\n", encoding="utf-8")
            (pdir / "ui/index.html").write_text("<main><h1>KB View</h1></main>\n", encoding="utf-8")
            (pdir / "plugin.meta.json").write_text(
                plugin_ctl.format_json(
                    {
                        "title": "示例双域知识库与工作流提供方",
                        "summary": "校验 knowledge.provider、v2.11.0、uiApp 与双域组合守卫。",
                        "category": "knowledge-capability",
                        "tags": ["knowledge", "provider", "dual-domain"],
                        "platforms": ["windows-amd64", "linux-amd64"],
                        "build": {"entry": ".", "sdks": ["platform", "knowledge-provider", "workflow-provider"], "thirdPartyProxy": False},
                        "compatibility": {"pluginFormat": "aboard.plugin.v2", "platformSdk": "v2.11.0"},
                    }
                ),
                encoding="utf-8",
            )
            base_manifest = {
                "format": "aboard.plugin.v2",
                "id": "aboard.knowledge.provider.dual",
                "version": "1.0.0",
                "publisher": "aboard",
                "source": "github.com/abworks-dev/aboard-plugins/plugins/knowledge/provider-dual",
                "license": "Apache-2.0",
                "maxFrameBytes": 4194304,
                "permissions": {"network": True},
                "domains": [
                    {"id": "knowledge.provider", "label": "知识库提供方", "contract": "aboard.knowledge-provider/1"},
                    {"id": "workflow.provider", "label": "工作流提供方", "contract": "aboard.workflow-provider/1"},
                ],
                "uiApp": {"title": "知识解析视图", "entry": "ui/index.html", "allowedActions": []},
            }
            manifest_path = pdir / "manifest.json"
            manifest_path.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")

            sdks = plugin_ctl.validate_repo_independence(root)
            records = plugin_ctl.load_and_validate_plugins(root)
            plugin_ctl.validate_plugin_sdk_locks(records, sdks)
            rec = next(r for r in records if r["id"] == "aboard.knowledge.provider.dual")
            self.assertEqual(rec["compatibility"]["platformSdk"], "v2.11.0")
            self.assertEqual(rec["contracts"], ["aboard.knowledge-provider/1", "aboard.workflow-provider/1"])

            bad_scope = json.loads(json.dumps(base_manifest))
            bad_scope["domains"][0]["scope"] = "workspace"
            manifest_path.write_text(plugin_ctl.format_json(bad_scope), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "invalid domain entry"):
                plugin_ctl.load_and_validate_plugins(root)

            manifest_path.write_text(plugin_ctl.format_json(base_manifest), encoding="utf-8")
            (pdir / "go.mod").write_text(
                "module github.com/abworks-dev/aboard-plugins/plugins/knowledge/provider-dual\n\ngo 1.27.2\n",
                encoding="utf-8",
            )
            records = plugin_ctl.load_and_validate_plugins(root)
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must pin locked workflow-provider SDK|must pin locked knowledge-provider SDK"):
                plugin_ctl.validate_plugin_sdk_locks(records, sdks)

    def test_upstream_watch_validation_positive_and_negative(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._make_synthetic_repo(root)
            meta_path = root / "plugins/knowledge/source-txt/plugin.meta.json"
            meta = json.loads(meta_path.read_text(encoding="utf-8"))
            meta["upstreamWatch"] = {
                "sourceUrl": "https://github.com/example/upstream-engine",
                "upstreamLicense": "Apache-2.0",
                "pinnedVersion": "v1.2.3",
                "schedule": "weekly",
                "apiSpecRef": "docs/openapi.yaml",
            }
            meta_path.write_text(plugin_ctl.format_json(meta), encoding="utf-8")

            records = plugin_ctl.load_and_validate_plugins(root)
            self.assertEqual(len(records), 1)
            market_doc = plugin_ctl.generate_market_doc(records)
            self.assertNotIn("upstreamWatch", market_doc["items"][0])

            # Invalid schedule
            bad = json.loads(json.dumps(meta))
            bad["upstreamWatch"]["schedule"] = "hourly"
            meta_path.write_text(plugin_ctl.format_json(bad), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "upstreamWatch.schedule"):
                plugin_ctl.load_and_validate_plugins(root)

            # Insecure http:// sourceUrl
            bad = json.loads(json.dumps(meta))
            bad["upstreamWatch"]["sourceUrl"] = "http://github.com/example/upstream-engine"
            meta_path.write_text(plugin_ctl.format_json(bad), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "upstreamWatch.sourceUrl"):
                plugin_ctl.load_and_validate_plugins(root)

            # Unknown key
            bad = json.loads(json.dumps(meta))
            bad["upstreamWatch"]["extraKey"] = "nope"
            meta_path.write_text(plugin_ctl.format_json(bad), encoding="utf-8")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "unknown plugin.meta.json upstreamWatch keys"):
                plugin_ctl.load_and_validate_plugins(root)

    def test_skill_sync_guard_passes_and_detects_drift(self):
        sdks = plugin_ctl.load_sdk_locks(plugin_ctl.REPO_ROOT)
        plugin_ctl.validate_skill_sync(sdks, plugin_ctl.REPO_ROOT)

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            skill_path = root / plugin_ctl.SKILL_DOC_REL
            skill_path.parent.mkdir(parents=True, exist_ok=True)
            skill_path.write_text(plugin_ctl.render_skill_doc(sdks), encoding="utf-8", newline="\n")
            plugin_ctl.validate_skill_sync(sdks, root)

            # Drift inside managed block must fail closed.
            drifted = skill_path.read_text(encoding="utf-8").replace(sdks["platform"]["version"], "v2.0.0", 1)
            # Ensure managed block specifically drifted
            drifted = skill_path.read_text(encoding="utf-8").replace(sdks["platform"]["sha256"][:16], "0000000000000000")
            skill_path.write_text(drifted, encoding="utf-8", newline="\n")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "drifted from sdk/sdk-locks.json"):
                plugin_ctl.validate_skill_sync(sdks, root)

            # Missing markers must fail closed.
            skill_path.write_text("# Unmanaged skill doc\n", encoding="utf-8", newline="\n")
            with self.assertRaisesRegex(plugin_ctl.GuardError, "missing managed markers"):
                plugin_ctl.validate_skill_sync(sdks, root)

    def test_verify_custom_market_positive_and_negative(self):
        go_bin = shutil.which("go")
        self.assertIsNotNone(go_bin, "Go executable required for custom-market verification test")
        logs_dir = plugin_ctl.REPO_ROOT / ".data/logs"
        logs_dir.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix=".test-custom-market-", dir=logs_dir) as tmp:
            work = Path(tmp)
            priv_path = work / "priv.json"
            pub_path = work / "pub.json"
            other_priv = work / "other-priv.json"
            other_pub = work / "other-pub.json"

            env = plugin_ctl.isolated_go_env(work / "gocache", goproxy="off")
            tool_dir = (plugin_ctl.REPO_ROOT / "tools/ledgersign").resolve()
            plugin_ctl.run_cmd(
                [go_bin, "run", "-mod=readonly", ".", "keygen", "-key-id", "acme-2026-v1", "-out-private", priv_path, "-out-public", pub_path],
                tool_dir,
                env,
            )
            plugin_ctl.run_cmd(
                [go_bin, "run", "-mod=readonly", ".", "keygen", "-key-id", "other-2026-v1", "-out-private", other_priv, "-out-public", other_pub],
                tool_dir,
                env,
            )
            pub_b64 = json.loads(pub_path.read_text(encoding="utf-8"))["keys"][0]["publicKey"]
            other_pub_b64 = json.loads(other_pub.read_text(encoding="utf-8"))["keys"][0]["publicKey"]

            # 5-platform custom market matching Host wireCustomMarketDoc (incl. linux-arm64)
            market_doc = {
                "version": 2,
                "kind": "plugins",
                "items": [
                    {
                        "id": "acme.workflow.custom",
                        "title": "Acme Custom Workflow",
                        "version": "1.0.0",
                        "format": "aboard.plugin.v2",
                        "license": "Apache-2.0",
                        "platforms": list(plugin_ctl.PLATFORMS),
                        "archives": {
                            plat: {
                                "url": f"https://example.com/releases/acme.workflow.custom-1.0.0-{plat}.zip",
                                "sha256": "a" * 64,
                                "size": 1024,
                            }
                            for plat in plugin_ctl.PLATFORMS
                        },
                    }
                ],
            }
            market_path = work / "market.json"
            sig_path = work / "market.json.sig"
            market_path.write_text(plugin_ctl.format_json(market_doc), encoding="utf-8", newline="\n")
            plugin_ctl.run_cmd(
                [go_bin, "run", "-mod=readonly", ".", "sign", "-domain", "custom-market", "-market", market_path, "-private-key-file", priv_path, "-out", sig_path],
                tool_dir,
                env,
            )

            info = plugin_ctl.verify_custom_market_signature(market_path, sig_path, pub_key_b64=pub_b64, go_bin=go_bin)
            self.assertTrue(info["verified"])
            self.assertEqual(info["itemCount"], 1)

            # Wrong public key must fail.
            with self.assertRaises(plugin_ctl.GuardError):
                plugin_ctl.verify_custom_market_signature(market_path, sig_path, pub_key_b64=other_pub_b64, go_bin=go_bin)

            # Tampered market.json must fail.
            tampered_path = work / "tampered.json"
            tampered_doc = json.loads(json.dumps(market_doc))
            tampered_doc["items"][0]["version"] = "1.0.1"
            tampered_path.write_text(plugin_ctl.format_json(tampered_doc), encoding="utf-8", newline="\n")
            with self.assertRaises(plugin_ctl.GuardError):
                plugin_ctl.verify_custom_market_signature(tampered_path, sig_path, pub_key_b64=pub_b64, go_bin=go_bin)

            # Official namespace spoofing (aboard.*) must fail before signature verification.
            spoof_doc = json.loads(json.dumps(market_doc))
            spoof_doc["items"][0]["id"] = "aboard.spoofed.tool"
            with self.assertRaisesRegex(plugin_ctl.GuardError, "reserved official namespace"):
                plugin_ctl.validate_custom_market_document(plugin_ctl.format_json(spoof_doc).encode("utf-8"))

            # Unknown item key (such as 'publisher', rejected by Host DisallowUnknownFields) must fail.
            unknown_doc = json.loads(json.dumps(market_doc))
            unknown_doc["items"][0]["publisher"] = "acme"
            with self.assertRaisesRegex(plugin_ctl.GuardError, "unknown wireCustomMarketItem keys"):
                plugin_ctl.validate_custom_market_document(plugin_ctl.format_json(unknown_doc).encode("utf-8"))

            # Non-HTTPS URL must fail.
            http_doc = json.loads(json.dumps(market_doc))
            http_doc["items"][0]["archives"]["linux-arm64"]["url"] = "http://insecure.example/a.zip"
            with self.assertRaisesRegex(plugin_ctl.GuardError, "must use https://"):
                plugin_ctl.validate_custom_market_document(plugin_ctl.format_json(http_doc).encode("utf-8"))

    def test_scaffold_from_plugin_spec_and_dev_build_all_three_contracts(self):
        from tools import workshop_scaffold

        go_bin = shutil.which("go")
        self.assertIsNotNone(go_bin, "Go executable required for scaffold --spec & dev-build E2E test")
        host_plat = plugin_ctl._detect_host_platform()
        logs_dir = plugin_ctl.REPO_ROOT / ".data/logs"
        logs_dir.mkdir(parents=True, exist_ok=True)

        with tempfile.TemporaryDirectory(prefix=".test-workshop-scaffold-", dir=logs_dir) as tmp:
            work = Path(tmp)

            # Negative clean-room & loopback guards
            bad_spec = work / "bad-cleanroom.json"
            bad_spec.write_text(
                plugin_ctl.format_json(
                    {
                        "schemaVersion": "plugin-spec/1",
                        "pluginIdentity": {"id": "acme.bad.tool", "publisher": "acme", "version": "1.0.0"},
                        "contracts": {"domains": [], "actions": ["bad.run"]},
                        "compliance": {"upstreamCodeCopied": True},
                    }
                ),
                encoding="utf-8",
            )
            with self.assertRaisesRegex(plugin_ctl.GuardError, "upstreamCodeCopied"):
                workshop_scaffold.load_and_validate_plugin_spec(bad_spec)

            bad_mr = work / "bad-mr.json"
            bad_mr.write_text(
                plugin_ctl.format_json(
                    {
                        "schemaVersion": "plugin-spec/1",
                        "pluginIdentity": {"id": "acme.bad.mr", "publisher": "acme", "version": "1.0.0"},
                        "contracts": {"domains": [], "actions": ["mr.run"]},
                        "securityEnvelope": {"managedRuntime": {"runtimeId": "acme.rt", "loopbackOnly": False}},
                    }
                ),
                encoding="utf-8",
            )
            with self.assertRaisesRegex(plugin_ctl.GuardError, "loopbackOnly"):
                workshop_scaffold.load_and_validate_plugin_spec(bad_mr)

            specs = [
                (
                    "tool",
                    {
                        "schemaVersion": "plugin-spec/1",
                        "specId": "spec-tool-1",
                        "pluginIdentity": {
                            "id": "acme.workshop.echo",
                            "publisher": "acme",
                            "version": "1.0.0",
                            "category": "business",
                            "displayName": "Acme Echo Tool",
                            "summary": "Clean-room tool scaffold test.",
                            "license": "Apache-2.0",
                        },
                        "contracts": {
                            "platformSdk": "v2.11.0",
                            "domains": [],
                            "actions": ["echo.run"],
                            "hasUiApp": False,
                        },
                        "securityEnvelope": {
                            "permissions": {"network": False, "storage": ["kv"]},
                            "maxFrameBytes": 1048576,
                        },
                        "compliance": {"cleanRoomVerified": True, "upstreamCodeCopied": False},
                    },
                ),
                (
                    "workflow",
                    {
                        "schemaVersion": "plugin-spec/1",
                        "specId": "spec-wf-1",
                        "pluginIdentity": {
                            "id": "acme.workflow.sample",
                            "publisher": "acme",
                            "version": "1.0.0",
                            "category": "workflow-integration",
                            "displayName": "Acme Workflow Adapter",
                            "summary": "Clean-room workflow provider scaffold test.",
                            "license": "Apache-2.0",
                        },
                        "contracts": {
                            "platformSdk": "v2.11.0",
                            "domains": [
                                {"id": "workflow.provider", "contract": "aboard.workflow-provider/1", "scope": "workspace"}
                            ],
                            "actions": [],
                            "hasUiApp": True,
                            "uiAppSpec": {"title": "Acme Queue", "entry": "ui/index.html", "maxBytes": 65536, "allowForms": False, "allowedActions": []},
                        },
                        "securityEnvelope": {
                            "permissions": {"network": True, "storage": []},
                            "maxFrameBytes": 4194304,
                            "secretFields": [{"key": "apiKey", "label": "API Key", "required": True}],
                        },
                        "compliance": {"cleanRoomVerified": True, "upstreamCodeCopied": False},
                    },
                ),
                (
                    "knowledge",
                    {
                        "schemaVersion": "plugin-spec/1",
                        "specId": "spec-kp-1",
                        "pluginIdentity": {
                            "id": "acme.knowledge.sample",
                            "publisher": "acme",
                            "version": "1.0.0",
                            "category": "knowledge-capability",
                            "displayName": "Acme Knowledge Adapter",
                            "summary": "Clean-room knowledge provider scaffold test.",
                            "license": "Apache-2.0",
                        },
                        "contracts": {
                            "platformSdk": "v2.11.0",
                            "domains": [
                                {"id": "knowledge.provider", "contract": "aboard.knowledge-provider/1", "scope": "workspace"}
                            ],
                            "actions": [],
                            "hasUiApp": False,
                        },
                        "securityEnvelope": {
                            "permissions": {"network": True, "storage": []},
                            "maxFrameBytes": 4194304,
                            "secretFields": [{"key": "apiKey", "label": "API Key", "required": True}],
                        },
                        "upstreamBaseline": {
                            "sourceUrl": "https://github.com/example/kb-engine",
                            "upstreamLicense": "Apache-2.0",
                            "pinnedVersion": "v1.0.0",
                            "watchEnabled": True,
                            "watchSchedule": "weekly",
                        },
                        "compliance": {"cleanRoomVerified": True, "upstreamCodeCopied": False},
                    },
                ),
            ]

            tool_v1_zip: Path | None = None
            tool_src_dir: Path | None = None
            for name, spec_doc in specs:
                spec_path = work / f"spec-{name}.json"
                src_dir = work / f"src-{name}"
                dist_dir = work / f"dist-{name}"
                spec_path.write_text(plugin_ctl.format_json(spec_doc), encoding="utf-8", newline="\n")

                stdout_buf = io.StringIO()
                with redirect_stdout(stdout_buf):
                    rc = plugin_ctl.main(["scaffold", "--spec", str(spec_path), "--out", str(src_dir)])
                self.assertEqual(rc, 0, stdout_buf.getvalue())
                self.assertTrue((src_dir / "manifest.json").is_file())
                self.assertTrue((src_dir / "plugin.meta.json").is_file())
                self.assertTrue((src_dir / "main_test.go").is_file())

                stdout_buf = io.StringIO()
                with redirect_stdout(stdout_buf):
                    rc = plugin_ctl.main(["dev-build", "--dir", str(src_dir), "--platform", host_plat, "--out", str(dist_dir), "--go", go_bin])
                self.assertEqual(rc, 0, stdout_buf.getvalue())
                self.assertTrue((dist_dir / "permission-disclosure.json").is_file())
                self.assertTrue((dist_dir / "build-manifest.json").is_file())
                zips = list(dist_dir.glob("*.zip"))
                self.assertEqual(len(zips), 1)
                if name == "tool":
                    tool_v1_zip = zips[0]
                    tool_src_dir = src_dir

            # Exercise dev-build --base diff emission on an escalated v1.1.0 tool build
            self.assertIsNotNone(tool_v1_zip)
            self.assertIsNotNone(tool_src_dir)
            mpath = tool_src_dir / "manifest.json"
            m = json.loads(mpath.read_text(encoding="utf-8"))
            m["version"] = "1.1.0"
            m["permissions"]["network"] = True
            mpath.write_text(plugin_ctl.format_json(m), encoding="utf-8", newline="\n")
            dist_v2 = work / "dist-tool-v2"
            stdout_buf = io.StringIO()
            with redirect_stdout(stdout_buf):
                rc = plugin_ctl.main(
                    [
                        "dev-build",
                        "--dir",
                        str(tool_src_dir),
                        "--platform",
                        host_plat,
                        "--out",
                        str(dist_v2),
                        "--base",
                        str(tool_v1_zip),
                        "--go",
                        go_bin,
                    ]
                )
            self.assertEqual(rc, 0, stdout_buf.getvalue())
            diff_doc = json.loads((dist_v2 / "permission-diff.json").read_text(encoding="utf-8"))
            self.assertEqual(diff_doc["riskDelta"], "elevated")
            self.assertTrue(diff_doc["permissionEscalated"])
            self.assertTrue((dist_v2 / "permission-diff.md").is_file())


if __name__ == "__main__":
    unittest.main()
