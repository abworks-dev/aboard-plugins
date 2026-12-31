"""Unit and offline end-to-end tests for tools/plugin_scaffold.py and plugin_ctl forge commands."""

from __future__ import annotations

from contextlib import redirect_stdout
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from tools import inspect_plugin_permissions  # noqa: E402
from tools import plugin_ctl  # noqa: E402
from tools import plugin_scaffold  # noqa: E402


def _make_postiz_gap_spec() -> dict:
    return {
        "schemaVersion": "aboard.plugin-gap-spec/1",
        "publisher": "acme",
        "suggestedId": "acme.postiz-scheduler",
        "version": "0.1.0",
        "title": "Postiz 社媒排期连接器",
        "summary": "连接社媒排期服务，支持查询发布队列、按乐观锁更新排期状态、读取图文素材、常驻状态同步与入站事件验签。",
        "license": "Apache-2.0",
        "source": "github.com/acme/aboard-plugin-postiz-scheduler",
        "tags": ["postiz", "social", "scheduler", "connector"],
        "buses": ["tool", "daemon", "webhook", "ui"],
        "permissions": {
            "network": True,
            "storage": ["kv"],
            "declarativeData": {
                "read": True,
                "writeCas": True,
                "mediaRead": True,
            },
        },
        "declarativeDataScope": {
            "allowedApps": ["social-hub"],
            "allowedTables": ["posts", "channels"],
            "allowRead": True,
            "allowWriteCas": True,
            "allowMediaRead": True,
        },
        "declaredTopics": [
            "connector.message.postiz",
            "plugin.custom.postiz.published",
        ],
        "requiredSecretKeys": [
            "postiz_api_key",
            "postiz_webhook_secret",
        ],
        "daemon": {
            "heartbeatIntervalMs": 15000,
            "maxEventBytes": 16384,
            "maxEventsPerMinute": 60,
            "supportsActionDispatch": True,
        },
        "webhook": {
            "signatureHeader": "X-Postiz-Signature",
            "eventTopic": "connector.message.postiz",
            "channel": "postiz",
        },
        "ui": {
            "title": "Postiz 排期管理面板",
            "allowForms": True,
            "maxBytes": 65536,
            "navGroup": "内容发布",
            "icon": "calendar",
        },
        "actions": [
            {
                "id": "postiz.list-queue",
                "label": "查询待发布排期队列",
                "scope": "workspace",
                "input": {
                    "type": "object",
                    "properties": {
                        "appId": {"type": "string", "maxLength": 64},
                        "table": {"type": "string", "maxLength": 64},
                        "query": {"type": "string", "maxLength": 256},
                        "limit": {"type": "integer", "minimum": 1, "maximum": 50},
                    },
                    "required": ["appId", "table"],
                    "additionalProperties": False,
                },
                "output": {
                    "type": "object",
                    "properties": {
                        "revision": {"type": "string", "maxLength": 128},
                        "total": {"type": "integer", "minimum": 0},
                        "synced": {"type": "integer", "minimum": 0},
                        "status": {"type": "string", "maxLength": 64},
                    },
                    "required": ["revision", "total", "synced", "status"],
                    "additionalProperties": False,
                },
            },
            {
                "id": "postiz.update-schedule",
                "label": "按乐观锁版本更新排期状态",
                "scope": "workspace",
                "input": {
                    "type": "object",
                    "properties": {
                        "appId": {"type": "string", "maxLength": 64},
                        "table": {"type": "string", "maxLength": 64},
                        "key": {"type": "string", "maxLength": 128},
                        "expectedVersion": {"type": "integer", "minimum": 1},
                        "status": {"type": "string", "maxLength": 64},
                    },
                    "required": ["appId", "table", "key", "expectedVersion", "status"],
                    "additionalProperties": False,
                },
                "output": {
                    "type": "object",
                    "properties": {
                        "key": {"type": "string", "maxLength": 128},
                        "version": {"type": "integer", "minimum": 1},
                        "revision": {"type": "string", "maxLength": 128},
                        "updated": {"type": "boolean"},
                    },
                    "required": ["key", "version", "revision", "updated"],
                    "additionalProperties": False,
                },
            },
            {
                "id": "postiz.read-media",
                "label": "读取排期关联图文素材",
                "scope": "workspace",
                "input": {
                    "type": "object",
                    "properties": {
                        "appId": {"type": "string", "maxLength": 64},
                        "table": {"type": "string", "maxLength": 64},
                        "recordKey": {"type": "string", "maxLength": 128},
                        "fieldId": {"type": "string", "maxLength": 64},
                        "mediaId": {"type": "string", "maxLength": 128},
                    },
                    "required": ["appId", "table", "recordKey", "fieldId", "mediaId"],
                    "additionalProperties": False,
                },
                "output": {
                    "type": "object",
                    "properties": {
                        "mediaId": {"type": "string", "maxLength": 128},
                        "filename": {"type": "string", "maxLength": 256},
                        "bytesRead": {"type": "integer", "minimum": 0},
                    },
                    "required": ["mediaId", "filename", "bytesRead"],
                    "additionalProperties": False,
                },
            },
        ],
    }


def _make_canonical_host_workbench_gap_spec() -> dict:
    """Verbatim PluginGapSpecV1 JSON shape emitted by Host plugin_gap_spec.go & Workbench plugin-gap-spec.ts."""
    return {
        "schemaVersion": "aboard.plugin-gap-spec/1",
        "exportedAt": "2026-12-30T17:55:00Z",
        "sourceBlueprint": {
            "suggestedName": "Postiz Social Workspace",
            "originMode": "external",
            "inventoryDigest": "a" * 64,
            "generatedAt": "2026-12-30T17:50:00Z",
            "goalSummary": "管理跨平台社媒内容排期、素材审核与实时发布状态同步。",
        },
        "identity": {
            "suggestedId": "local.postiz-scheduler",
            "publisher": "local",
            "version": "0.1.0",
            "license": "Apache-2.0",
            "displayName": "Postiz 社媒排期连接器",
            "summary": "同步社媒排期任务、接收发布状态回调并在隔离面板展示排期进度。",
        },
        "module": {
            "moduleId": "postiz-scheduler",
            "name": "Postiz 社媒排期连接器",
            "resourceKind": "connector",
            "capabilityId": "connectors",
            "strategy": "custom",
            "groundingStatus": "ungrounded_gap",
            "deliveryTier": "follow-up-custom",
            "sourceModule": "postiz",
            "rationale": "需要连接外部社媒排期接口并同步回空间记录表。",
            "gapNote": "官方目录暂无该外部排期连接器，需按本地扩展方式构建。",
        },
        "buses": {
            "tool": {
                "enabled": True,
                "contract": "aboard.tool/2",
                "actions": [
                    {
                        "id": "postiz-scheduler.sync",
                        "label": "同步排期队列",
                        "scope": "workspace",
                        "description": "拉取外部排期状态并同步记录",
                        "inputFields": ["cursor", "limit"],
                    },
                    {
                        "id": "postiz-scheduler.dispatch",
                        "label": "派发定时发布动作",
                        "scope": "workspace",
                        "description": "向外部渠道派发定时发布任务",
                        "inputFields": ["target", "message"],
                    },
                ],
            },
            "connectorDaemon": {
                "enabled": True,
                "contract": "aboard.connector-daemon/1",
                "declaredTopics": [
                    "connector.message.postiz_scheduler.received",
                    "connector.message.postiz_scheduler.sent",
                ],
                "requiredSecretKeys": ["api_token"],
                "supportsActionDispatch": True,
            },
            "connectorWebhook": {
                "enabled": True,
                "contract": "aboard.connector-webhook/1",
                "declaredTopics": ["connector.message.postiz_scheduler.webhook"],
                "allowedHeaders": ["X-Signature", "X-Timestamp"],
            },
            "uiApp": {
                "enabled": True,
                "title": "Postiz 社媒排期连接器",
                "entryPath": "ui/index.html",
                "eventTopics": ["plugin.custom.postiz_scheduler.updated"],
            },
        },
        "permissions": {
            "network": True,
            "storageKv": True,
            "declarativeData": {
                "read": True,
                "writeCas": True,
                "mediaRead": True,
            },
        },
        "suggestedBindingScope": {
            "purpose": "connector.daemon.postiz-scheduler",
            "declarativeDataScope": {
                "allowedApps": ["social-hub"],
                "allowedTables": ["social-hub:posts", "social-hub:channels"],
                "allowRead": True,
                "allowWriteCas": True,
                "allowMediaRead": True,
            },
        },
        "acceptanceChecklist": [
            "Keep plugin id outside reserved aboard.* namespace and publisher non-aboard.",
            "Build with CGO_ENABLED=0 and sign the archive using an active local-dev Ed25519 key.",
            "Declare least-privilege declarativeData permissions and handle PERMISSION_DENIED cleanly.",
        ],
    }


class GapSpecValidationTests(unittest.TestCase):
    def test_rejects_official_aboard_namespace_spoofing(self):
        spec = _make_postiz_gap_spec()
        spec["publisher"] = "aboard"
        spec["suggestedId"] = "aboard.postiz-scheduler"
        with self.assertRaisesRegex(plugin_ctl.GuardError, "official publisher namespace"):
            plugin_scaffold.validate_gap_spec(spec)

        spec2 = _make_postiz_gap_spec()
        spec2["publisher"] = "acme"
        spec2["suggestedId"] = "aboard.postiz-scheduler"
        with self.assertRaisesRegex(plugin_ctl.GuardError, "official plugin namespace"):
            plugin_scaffold.validate_gap_spec(spec2)

    def test_rejects_wrong_schema_version_and_oversized_file(self):
        spec = _make_postiz_gap_spec()
        spec["schemaVersion"] = "aboard.plugin-gap-spec/999"
        with self.assertRaisesRegex(plugin_ctl.GuardError, "schemaVersion"):
            plugin_scaffold.validate_gap_spec(spec)

        with tempfile.TemporaryDirectory() as tmp:
            big_path = Path(tmp) / "huge-gap.json"
            big_path.write_bytes(b" " * (64 * 1024 + 10))
            with self.assertRaisesRegex(plugin_ctl.GuardError, "65536 bytes"):
                plugin_scaffold.validate_gap_spec_file(big_path)

    def test_rejects_secret_patterns(self):
        for token in (
            "Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
            "sk-live-9876543210abcdef",
            "ghp_abcdefghijklmnopqrstuvwxyz1234",
            "-----BEGIN PRIVATE KEY-----\nMIIB...",
        ):
            with self.subTest(token=token[:18]):
                spec = _make_postiz_gap_spec()
                spec["summary"] = f"leaked credential {token}"
                with self.assertRaisesRegex(plugin_ctl.GuardError, "forbidden secret pattern"):
                    plugin_scaffold.validate_gap_spec(spec)

    def test_rejects_path_traversal_and_bad_topics_and_secret_keys(self):
        spec = _make_postiz_gap_spec()
        spec["source"] = "github.com/acme/../../aboard-host"
        with self.assertRaisesRegex(plugin_ctl.GuardError, "path traversal"):
            plugin_scaffold.validate_gap_spec(spec)

        spec2 = _make_postiz_gap_spec()
        spec2["declaredTopics"] = ["workspace.records.updated"]
        with self.assertRaisesRegex(plugin_ctl.GuardError, "connector.message.*plugin.custom"):
            plugin_scaffold.validate_gap_spec(spec2)

        spec3 = _make_postiz_gap_spec()
        spec3["requiredSecretKeys"] = ["../bad-secret"]
        with self.assertRaisesRegex(plugin_ctl.GuardError, "requiredSecretKeys"):
            plugin_scaffold.validate_gap_spec(spec3)

    def test_rejects_non_closed_or_enum_action_schemas(self):
        spec = _make_postiz_gap_spec()
        spec["actions"][0]["input"]["properties"]["mode"] = {"type": "string", "maxLength": 16, "enum": ["a", "b"]}
        with self.assertRaisesRegex(plugin_ctl.GuardError, "enum"):
            plugin_scaffold.validate_gap_spec(spec)

        spec2 = _make_postiz_gap_spec()
        spec2["actions"][0]["input"]["properties"]["query"] = {"type": "string"}  # missing maxLength
        with self.assertRaisesRegex(plugin_ctl.GuardError, "maxLength"):
            plugin_scaffold.validate_gap_spec(spec2)

        spec3 = _make_postiz_gap_spec()
        spec3["actions"][0]["input"]["additionalProperties"] = True
        with self.assertRaisesRegex(plugin_ctl.GuardError, "additionalProperties=false"):
            plugin_scaffold.validate_gap_spec(spec3)

    def test_canonical_nested_gap_spec_negative_guards(self):
        # 1. Anti-official-namespace spoofing in nested identity
        spec = _make_canonical_host_workbench_gap_spec()
        spec["identity"]["publisher"] = "aboard"
        spec["identity"]["suggestedId"] = "aboard.postiz-scheduler"
        with self.assertRaisesRegex(plugin_ctl.GuardError, "official publisher namespace"):
            plugin_scaffold.validate_gap_spec(spec)

        spec_id = _make_canonical_host_workbench_gap_spec()
        spec_id["identity"]["suggestedId"] = "aboard.postiz-scheduler"
        with self.assertRaisesRegex(plugin_ctl.GuardError, "official plugin namespace"):
            plugin_scaffold.validate_gap_spec(spec_id)

        # 2. Secret leaked inside nested module.rationale
        spec_sec = _make_canonical_host_workbench_gap_spec()
        spec_sec["module"]["rationale"] = "uses sk-live-1234567890abcdef"
        with self.assertRaisesRegex(plugin_ctl.GuardError, "forbidden secret pattern"):
            plugin_scaffold.validate_gap_spec(spec_sec)

        # 3. Topic outside allowed connector.message.* / plugin.custom.* namespaces
        spec_topic = _make_canonical_host_workbench_gap_spec()
        spec_topic["buses"]["connectorDaemon"]["declaredTopics"] = ["workspace.records.updated"]
        with self.assertRaisesRegex(plugin_ctl.GuardError, "connector.message.*plugin.custom"):
            plugin_scaffold.validate_gap_spec(spec_topic)

        # 4. suggestedBindingScope exceeding permissions.declarativeData
        spec_esc = _make_canonical_host_workbench_gap_spec()
        spec_esc["permissions"]["declarativeData"]["writeCas"] = False
        with self.assertRaisesRegex(plugin_ctl.GuardError, "exceeds declared permissions.declarativeData.writeCas"):
            plugin_scaffold.validate_gap_spec(spec_esc)


class PluginForgeEndToEndTests(unittest.TestCase):
    def _run_ctl(self, argv: list[str]) -> str:
        buf = io.StringIO()
        with redirect_stdout(buf):
            rc = plugin_ctl.main(argv)
        self.assertEqual(rc, 0, f"plugin_ctl {argv} failed with exit code {rc}")
        return buf.getvalue()

    def test_e2e_postiz_4bus_scaffold_build_sign_verify_inspect_and_tamper(self):
        with tempfile.TemporaryDirectory(prefix="aboard-forge-e2e-") as tmp:
            root = Path(tmp)
            gap_path = root / "postiz.gap-spec.json"
            proj_dir = root / "postiz-plugin"
            dist_dir = root / "dist"
            priv_key = root / "keys/local-priv.json"
            pub_keys = root / "keys/local-pub.json"
            sig_path = dist_dir / "acme.postiz-scheduler-0.1.0-windows-amd64.zip.sig.json"

            spec = _make_postiz_gap_spec()
            gap_path.write_text(plugin_ctl.format_json(spec), encoding="utf-8")

            # 1. Scaffold 4-bus plugin via plugin_ctl.py
            self._run_ctl(
                [
                    "scaffold",
                    "--from-gap",
                    str(gap_path),
                    "--out",
                    str(proj_dir),
                    "--buses",
                    "tool,daemon,webhook,ui",
                    "--platform",
                    "windows-amd64",
                ]
            )

            expected_files = (
                "manifest.json",
                "plugin.meta.json",
                "go.mod",
                "go.sum",
                "main.go",
                "main_test.go",
                "ui/index.html",
                "vectors.json",
                "README.md",
                "CHANGELOG.md",
                "binding-scope.example.json",
            )
            for rel in expected_files:
                self.assertTrue((proj_dir / rel).is_file(), f"missing scaffolded file {rel}")

            # Verify locked SDK versions from sdk-locks.json
            sdks = plugin_ctl.load_sdk_locks(REPO_ROOT)
            gomod = (proj_dir / "go.mod").read_text(encoding="utf-8")
            self.assertIn(f"{sdks['platform']['module']} {sdks['platform']['version']}", gomod)
            self.assertIn(f"{sdks['connector']['module']} {sdks['connector']['version']}", gomod)

            # Verify binding-scope.example.json matches exact declarativeDataScope from gap-spec.json
            binding_doc = json.loads((proj_dir / "binding-scope.example.json").read_text(encoding="utf-8"))
            self.assertEqual(binding_doc["declarativeDataScope"], spec["declarativeDataScope"])

            # Verify ui/index.html topbar clearance and bridge usage
            ui_html = (proj_dir / "ui/index.html").read_text(encoding="utf-8")
            self.assertIn("padding-right: 160px", ui_html)
            self.assertIn("window.aboardIsolatedApp", ui_html)

            # 2. Build local plugin offline via plugin_ctl.py
            build_out = self._run_ctl(
                [
                    "build-local",
                    "--dir",
                    str(proj_dir),
                    "--platform",
                    "windows-amd64",
                    "--out",
                    str(dist_dir),
                ]
            )
            self.assertIn("vectorTestPassed=True", build_out)
            pkg_zip = dist_dir / "acme.postiz-scheduler-0.1.0-windows-amd64.zip"
            self.assertTrue(pkg_zip.is_file())
            self.assertTrue((dist_dir / "SHA256SUMS").is_file())
            self.assertTrue((dist_dir / "build-manifest.json").is_file())

            build_manifest = json.loads((dist_dir / "build-manifest.json").read_text(encoding="utf-8"))
            self.assertTrue(build_manifest["vectorTestPassed"])
            pkg_info = build_manifest["packages"][0]
            archive_sha = pkg_info["sha256"]
            self.assertEqual(plugin_ctl.sha256_bytes(pkg_zip.read_bytes()), archive_sha)

            # 3. Generate local Ed25519 keypair
            keygen_out = self._run_ctl(
                [
                    "local-keygen",
                    "--key-id",
                    "acme-postiz-local-v1",
                    "--out-key",
                    str(priv_key),
                    "--out-pub",
                    str(pub_keys),
                ]
            )
            self.assertIn("WARNING:", keygen_out)
            self.assertTrue(priv_key.is_file())
            self.assertTrue(pub_keys.is_file())

            # 4. Sign package + immediate verify-package self-check
            sign_out = self._run_ctl(
                [
                    "local-sign",
                    "--package",
                    str(pkg_zip),
                    "--out",
                    str(sig_path),
                    "--key-file",
                    str(priv_key),
                    "--sequence",
                    "1",
                    "--ttl-hours",
                    "720",
                    "--pub-keys",
                    str(pub_keys),
                ]
            )
            self.assertIn("Self-check passed: verified-package", sign_out)
            sig_doc = json.loads(sig_path.read_text(encoding="utf-8"))
            self.assertEqual(sig_doc["packageId"], "acme.postiz-scheduler")
            self.assertEqual(sig_doc["archiveSha256"], archive_sha)
            self.assertEqual(sig_doc["workerSha256"], pkg_info["workerSha256"])

            # Also verify --key-env path works
            env_sig_path = dist_dir / "env.sig.json"
            old_env = os.environ.get("TEST_FORGE_PRIV_KEY")
            os.environ["TEST_FORGE_PRIV_KEY"] = priv_key.read_text(encoding="utf-8")
            try:
                self._run_ctl(
                    [
                        "local-sign",
                        "--package",
                        str(pkg_zip),
                        "--out",
                        str(env_sig_path),
                        "--key-env",
                        "TEST_FORGE_PRIV_KEY",
                        "--sequence",
                        "2",
                        "--pub-keys",
                        str(pub_keys),
                    ]
                )
            finally:
                if old_env is None:
                    os.environ.pop("TEST_FORGE_PRIV_KEY", None)
                else:
                    os.environ["TEST_FORGE_PRIV_KEY"] = old_env

            # 5. Explicitly invoke ledgersign verify-package
            go_bin = shutil.which("go")
            self.assertIsNotNone(go_bin)
            tool_dir = REPO_ROOT / "tools/ledgersign"
            verify_env = plugin_ctl.isolated_go_env(root / "verify-env", goproxy="off")
            verify_res = subprocess.run(
                [
                    go_bin,
                    "run",
                    "-mod=readonly",
                    ".",
                    "verify-package",
                    "-package",
                    str(pkg_zip),
                    "-sig",
                    str(sig_path),
                    "-keys",
                    str(pub_keys),
                    "-min-sequence",
                    "1",
                ],
                cwd=str(tool_dir),
                env=verify_env,
                capture_output=True,
                text=True,
                timeout=120,
            )
            self.assertEqual(verify_res.returncode, 0, f"verify-package failed: {verify_res.stderr}")
            self.assertIn("verified-package keyId=acme-postiz-local-v1", verify_res.stdout)

            # 6. Negative: 1-byte ZIP tamper MUST be rejected by ledgersign verify-package
            tampered_zip = dist_dir / "tampered.zip"
            raw_zip = bytearray(pkg_zip.read_bytes())
            raw_zip[-1] ^= 0x01
            tampered_zip.write_bytes(bytes(raw_zip))
            tamper_res = subprocess.run(
                [
                    go_bin,
                    "run",
                    "-mod=readonly",
                    ".",
                    "verify-package",
                    "-package",
                    str(tampered_zip),
                    "-sig",
                    str(sig_path),
                    "-keys",
                    str(pub_keys),
                ],
                cwd=str(tool_dir),
                env=verify_env,
                capture_output=True,
                text=True,
                timeout=120,
            )
            self.assertNotEqual(tamper_res.returncode, 0, "1-byte tampered ZIP should have been rejected")

            # 7. Explicitly invoke inspect_plugin_permissions.py CLI
            insp_res = subprocess.run(
                [
                    sys.executable,
                    "-B",
                    str(REPO_ROOT / "tools/inspect_plugin_permissions.py"),
                    str(pkg_zip),
                    "--sha256",
                    archive_sha,
                ],
                capture_output=True,
                text=True,
                timeout=60,
            )
            self.assertEqual(insp_res.returncode, 0, f"inspect_plugin_permissions failed: {insp_res.stderr}")
            disclosure = json.loads(insp_res.stdout)
            self.assertEqual(disclosure["identity"]["id"], "acme.postiz-scheduler")
            self.assertEqual(
                disclosure["directPermissions"]["declarativeData"],
                {"declared": True, "read": True, "writeCas": True, "mediaRead": True},
            )
            self.assertTrue(disclosure["uiApp"]["declared"])
            self.assertIn("aboard.connector-daemon/1", disclosure["identity"]["contracts"])
            self.assertIn("aboard.connector-webhook/1", disclosure["identity"]["contracts"])
            self.assertIn("aboard.tool/2", disclosure["identity"]["contracts"])

            # 8. UI copy hygiene check via aboard-workbench/scripts/check-ui-copy.mjs (when present)
            copy_script = REPO_ROOT.parent / "aboard-workbench/scripts/check-ui-copy.mjs"
            node_bin = shutil.which("node")
            if copy_script.is_file() and node_bin:
                copy_res = subprocess.run(
                    [
                        node_bin,
                        str(copy_script),
                        "--only-extra",
                        "--extra",
                        str(proj_dir / "manifest.json"),
                        "--extra",
                        str(proj_dir / "README.md"),
                        "--extra",
                        str(proj_dir / "ui/index.html"),
                    ],
                    capture_output=True,
                    text=True,
                    timeout=60,
                )
                self.assertEqual(
                    copy_res.returncode,
                    0,
                    f"check-ui-copy.mjs rejected generated scaffold:\nstdout={copy_res.stdout}\nstderr={copy_res.stderr}",
                )

    def test_tool_only_scaffold_and_build_local_offline(self):
        with tempfile.TemporaryDirectory(prefix="aboard-forge-tool-") as tmp:
            root = Path(tmp)
            spec = {
                "schemaVersion": "aboard.plugin-gap-spec/1",
                "publisher": "acme",
                "suggestedId": "acme.record-helper",
                "title": "记录整理助手",
                "summary": "读取和按乐观锁更新指定应用表的记录数据。",
                "permissions": {
                    "network": False,
                    "declarativeData": {"read": True, "writeCas": True, "mediaRead": False},
                },
            }
            gap_path = root / "tool.gap-spec.json"
            gap_path.write_text(plugin_ctl.format_json(spec), encoding="utf-8")
            proj_dir = root / "tool-plugin"
            dist_dir = root / "dist"

            plugin_scaffold.scaffold_from_gap(gap_path, proj_dir, buses=["tool"], platform="linux-amd64", repo_root=REPO_ROOT)
            gomod = (proj_dir / "go.mod").read_text(encoding="utf-8")
            self.assertNotIn("pluginsdk/connector", gomod)
            self.assertIn("sdk.ServeWithOptions", (proj_dir / "main.go").read_text(encoding="utf-8"))

            res = plugin_scaffold.build_local_plugin(proj_dir, "linux-amd64", dist_dir, repo_root=REPO_ROOT)
            self.assertTrue(res["vectorTestPassed"])
            self.assertEqual(res["archive"], "acme.record-helper-0.1.0-linux-amd64.zip")

    def test_daemon_webhook_only_scaffold_and_build_local_offline(self):
        with tempfile.TemporaryDirectory(prefix="aboard-forge-conn-") as tmp:
            root = Path(tmp)
            spec = {
                "schemaVersion": "aboard.plugin-gap-spec/1",
                "publisher": "acme",
                "suggestedId": "acme.webhook-relay",
                "title": "入站事件转发器",
                "summary": "仅启用常驻守护进程与入站验签能力的外部连接器。",
                "declaredTopics": ["connector.message.relay"],
                "requiredSecretKeys": ["relay_token"],
                "permissions": {"network": True},
            }
            gap_path = root / "conn.gap-spec.json"
            gap_path.write_text(plugin_ctl.format_json(spec), encoding="utf-8")
            proj_dir = root / "conn-plugin"
            dist_dir = root / "dist"

            plugin_scaffold.scaffold_from_gap(gap_path, proj_dir, buses=["daemon", "webhook"], platform="windows-amd64", repo_root=REPO_ROOT)
            self.assertFalse((proj_dir / "vectors.json").exists())
            manifest = json.loads((proj_dir / "manifest.json").read_text(encoding="utf-8"))
            self.assertNotIn("actions", manifest)

            res = plugin_scaffold.build_local_plugin(proj_dir, "windows-amd64", dist_dir, repo_root=REPO_ROOT)
            self.assertFalse(res["vectorTestPassed"])
            self.assertEqual(res["archive"], "acme.webhook-relay-0.1.0-windows-amd64.zip")
            disclosure = inspect_plugin_permissions.inspect_package_file(Path(res["archivePath"]), res["sha256"])
            self.assertEqual(
                disclosure["identity"]["contracts"],
                ["aboard.connector-daemon/1", "aboard.connector-webhook/1"],
            )

    def test_e2e_canonical_host_workbench_nested_gap_spec_scaffold_build_sign(self):
        with tempfile.TemporaryDirectory(prefix="aboard-forge-canonical-") as tmp:
            root = Path(tmp)
            gap_path = root / "local.postiz-scheduler.gap-spec.json"
            proj_dir = root / "local-postiz"
            dist_dir = root / "dist"
            priv_key = root / "keys/local-priv.json"
            pub_keys = root / "keys/local-pub.json"
            sig_path = dist_dir / "local.postiz-scheduler-0.1.0-windows-amd64.zip.sig.json"

            canonical_spec = _make_canonical_host_workbench_gap_spec()
            gap_path.write_text(plugin_ctl.format_json(canonical_spec), encoding="utf-8")

            # Omit --buses so scaffold auto-enables all 4 buses from nested buses.*
            self._run_ctl(
                [
                    "scaffold",
                    "--from-gap",
                    str(gap_path),
                    "--out",
                    str(proj_dir),
                    "--platform",
                    "windows-amd64",
                ]
            )

            manifest = json.loads((proj_dir / "manifest.json").read_text(encoding="utf-8"))
            self.assertEqual(manifest["id"], "local.postiz-scheduler")
            self.assertEqual(manifest["publisher"], "local")
            self.assertEqual(manifest["permissions"]["storage"], ["kv"])
            self.assertEqual(
                manifest["permissions"]["declarativeData"],
                {"read": True, "writeCas": True, "mediaRead": True},
            )
            self.assertEqual([a["id"] for a in manifest["actions"]], ["postiz-scheduler.sync", "postiz-scheduler.dispatch"])
            # inputFields ["cursor", "limit"] synthesized into strict closed sdk.Schema
            sync_input = manifest["actions"][0]["input"]
            self.assertFalse(sync_input["additionalProperties"])
            self.assertEqual(sync_input["properties"]["limit"]["type"], "integer")
            self.assertEqual(sync_input["properties"]["cursor"]["type"], "string")
            self.assertIn("maxLength", sync_input["properties"]["cursor"])

            binding_doc = json.loads((proj_dir / "binding-scope.example.json").read_text(encoding="utf-8"))
            self.assertEqual(binding_doc["purpose"], "connector.daemon.postiz-scheduler")
            self.assertEqual(
                binding_doc["declarativeDataScope"],
                canonical_spec["suggestedBindingScope"]["declarativeDataScope"],
            )

            ui_html = (proj_dir / "ui/index.html").read_text(encoding="utf-8")
            self.assertIn("plugin.custom.postiz_scheduler.updated", ui_html)
            self.assertIn("padding-right: 160px", ui_html)

            # Build offline + keygen + sign + verify-package self-check
            build_out = self._run_ctl(
                [
                    "build-local",
                    "--dir",
                    str(proj_dir),
                    "--platform",
                    "windows-amd64",
                    "--out",
                    str(dist_dir),
                ]
            )
            self.assertIn("vectorTestPassed=True", build_out)
            pkg_zip = dist_dir / "local.postiz-scheduler-0.1.0-windows-amd64.zip"
            self.assertTrue(pkg_zip.is_file())

            self._run_ctl(
                [
                    "local-keygen",
                    "--key-id",
                    "local-dev-canonical-v1",
                    "--out-key",
                    str(priv_key),
                    "--out-pub",
                    str(pub_keys),
                ]
            )
            sign_out = self._run_ctl(
                [
                    "local-sign",
                    "--package",
                    str(pkg_zip),
                    "--out",
                    str(sig_path),
                    "--key-file",
                    str(priv_key),
                    "--sequence",
                    "1",
                    "--ttl-hours",
                    "720",
                    "--pub-keys",
                    str(pub_keys),
                ]
            )
            self.assertIn("Self-check passed: verified-package", sign_out)

            # UI copy hygiene check on canonical nested scaffold outputs
            copy_script = REPO_ROOT.parent / "aboard-workbench/scripts/check-ui-copy.mjs"
            node_bin = shutil.which("node")
            if copy_script.is_file() and node_bin:
                copy_res = subprocess.run(
                    [
                        node_bin,
                        str(copy_script),
                        "--only-extra",
                        "--extra",
                        str(proj_dir / "manifest.json"),
                        "--extra",
                        str(proj_dir / "README.md"),
                        "--extra",
                        str(proj_dir / "ui/index.html"),
                        "--extra",
                        str(proj_dir / "CHANGELOG.md"),
                    ],
                    capture_output=True,
                    text=True,
                    timeout=60,
                )
                self.assertEqual(
                    copy_res.returncode,
                    0,
                    f"check-ui-copy.mjs failed:\nstdout={copy_res.stdout}\nstderr={copy_res.stderr}",
                )


if __name__ == "__main__":
    unittest.main()
