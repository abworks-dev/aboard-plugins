"""Offline positive and negative synthetic tests for tools/inspect_plugin_permissions.py.

Uses purely synthetic fixtures (and read-only repo manifest templates packed into
temporary synthetic archives with dummy worker bytes). Never executes workers,
never accesses network, never reads user data or files outside aboard-plugins.
"""

from __future__ import annotations

from contextlib import redirect_stderr, redirect_stdout
from hashlib import sha256
import io
import json
import os
from pathlib import Path
import stat
import struct
import tempfile
import unittest
from unittest.mock import patch
import warnings
import zipfile
import zlib

from tools import inspect_plugin_permissions as inspector

REPO_ROOT = Path(__file__).resolve().parents[1]


def _sha256(data: bytes) -> str:
    return sha256(data).hexdigest()


def _closed_schema(props: dict | None = None, required: list[str] | None = None) -> dict:
    return {
        "type": "object",
        "properties": props if props is not None else {"value": {"type": "string", "maxLength": 64}},
        "required": required if required is not None else ["value"],
        "additionalProperties": False,
    }


def _base_manifest(
    *,
    platform: str = "windows-amd64",
    worker_bytes: bytes = b"SYNTHETIC-WORKER-BYTES",
    ui_bytes: bytes | None = None,
    **overrides,
) -> dict:
    manifest: dict = {
        "format": "aboard.plugin.v2",
        "id": "example.static.tool",
        "version": "1.0.0",
        "publisher": "example",
        "source": "https://example.invalid/plugins/static-tool",
        "license": "Apache-2.0",
        "platform": platform,
        "workerSha256": _sha256(worker_bytes),
        "actions": [
            {
                "id": "example.compute",
                "label": "Compute Synthetic Value",
                "scope": "workspace",
                "input": _closed_schema(),
                "output": _closed_schema(),
            }
        ],
    }
    if ui_bytes is not None:
        manifest["uiApp"] = {
            "title": "Synthetic Dashboard",
            "entry": "ui/index.html",
            "allowedActions": ["example.compute"],
            "maxBytes": 65536,
            "allowForms": True,
        }
        manifest["uiAppSha256"] = _sha256(ui_bytes)
    manifest.update(overrides)
    return manifest


def _build_zip_bytes(
    manifest_payload: dict | bytes,
    worker_bytes: bytes = b"SYNTHETIC-WORKER-BYTES",
    *,
    worker_name: str = "worker.exe",
    ui_bytes: bytes | None = None,
    compression: int = zipfile.ZIP_STORED,
    extra_entries: list[tuple[str, bytes]] | None = None,
    comment: bytes = b"",
) -> bytes:
    manifest_bytes = (
        manifest_payload
        if isinstance(manifest_payload, bytes)
        else json.dumps(manifest_payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    )
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", compression=compression) as zf:
        zf.writestr("manifest.json", manifest_bytes)
        zf.writestr(worker_name, worker_bytes)
        if ui_bytes is not None:
            zf.writestr("ui/index.html", ui_bytes)
        for name, data in extra_entries or []:
            zf.writestr(name, data)
        if comment:
            zf.comment = comment
    return buf.getvalue()


class InspectPluginPermissionsPositiveTests(unittest.TestCase):
    def setUp(self) -> None:
        logs = REPO_ROOT / ".data/logs"
        logs.mkdir(parents=True, exist_ok=True)
        tmp = tempfile.TemporaryDirectory(dir=logs, prefix="perm-inspect-test-")
        self.addCleanup(tmp.cleanup)
        self.tmp_dir = Path(tmp.name)

    def _write_pkg(self, name: str, raw: bytes) -> tuple[Path, str]:
        path = self.tmp_dir / name
        path.write_bytes(raw)
        return path, _sha256(raw)

    def test_minimal_local_tool_disclosure_and_trust_boundary(self) -> None:
        worker = b"MZ-SYNTHETIC-NO-EXEC"
        manifest = _base_manifest(platform="windows-amd64", worker_bytes=worker)
        manifest_bytes = json.dumps(manifest, separators=(",", ":")).encode("utf-8")
        raw = _build_zip_bytes(manifest_bytes, worker, worker_name="worker.exe")
        pkg_path, digest = self._write_pkg("example.static.tool-1.0.0-windows-amd64.zip", raw)

        stdout = io.StringIO()
        stderr = io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            rc = inspector.main([str(pkg_path), "--sha256", digest])

        self.assertEqual(rc, 0)
        self.assertEqual(stderr.getvalue(), "")
        report = json.loads(stdout.getvalue())

        # Ensure no files were extracted into the directory.
        self.assertEqual([p.name for p in self.tmp_dir.iterdir()], [pkg_path.name])

        self.assertEqual(report["schemaVersion"], inspector.SCHEMA_VERSION)
        self.assertEqual(
            report["inspection"],
            {
                "mode": "offline-static",
                "extractedToDisk": False,
                "executedWorker": False,
                "readUserData": False,
            },
        )
        tb = report["trustBoundary"]
        self.assertFalse(tb["isSignatureVerification"])
        self.assertFalse(tb["isLedgerVerification"])
        self.assertFalse(tb["grantsInstallationAuthority"])
        self.assertFalse(tb["grantsWorkspaceAuthority"])
        self.assertFalse(tb["grantsExecutionAuthority"])
        self.assertEqual(tb["claimsOrigin"], "self-declared-in-manifest")

        self.assertEqual(report["identity"]["format"], "aboard.plugin.v2")
        self.assertEqual(report["identity"]["id"], "example.static.tool")
        self.assertEqual(report["identity"]["version"], "1.0.0")
        self.assertEqual(report["identity"]["platform"], "windows-amd64")
        self.assertEqual(report["identity"]["contracts"], ["aboard.tool/2"])

        self.assertFalse(report["selfDeclaredOrigin"]["verified"])
        self.assertEqual(report["selfDeclaredOrigin"]["publisher"], "example")
        self.assertEqual(report["selfDeclaredOrigin"]["source"], "https://example.invalid/plugins/static-tool")
        self.assertEqual(report["selfDeclaredOrigin"]["license"], "Apache-2.0")
        self.assertFalse(report["selfDeclaredOrigin"]["officialNamespaceClaimed"])

        self.assertEqual(report["digests"]["archive"]["sha256"], digest)
        self.assertTrue(report["digests"]["archive"]["matched"])
        self.assertEqual(report["digests"]["manifest"]["sha256"], _sha256(manifest_bytes))
        self.assertEqual(report["digests"]["worker"]["entry"], "worker.exe")
        self.assertEqual(report["digests"]["worker"]["sha256"], _sha256(worker))
        self.assertTrue(report["digests"]["worker"]["matched"])
        self.assertIsNone(report["digests"]["uiApp"])

        self.assertFalse(report["directPermissions"]["network"])
        self.assertFalse(report["directPermissions"]["networkDeclared"])
        self.assertEqual(report["directPermissions"]["storage"], [])
        self.assertEqual(report["directPermissions"]["maxFrameBytes"], inspector.DEFAULT_MAX_FRAME_BYTES)

        self.assertEqual(report["actions"]["count"], 1)
        self.assertEqual(report["actions"]["scopes"], ["workspace"])
        self.assertEqual(report["actions"]["effectiveTargetScopes"], ["workspace"])
        self.assertFalse(report["actions"]["items"][0]["exposedToUiApp"])

        self.assertFalse(report["uiApp"]["declared"])
        self.assertEqual(report["uiApp"]["allowedActions"], [])
        self.assertEqual(report["dependencies"]["count"], 0)
        self.assertEqual(report["domains"]["count"], 0)

        self.assertIsNone(report["hostMediatedSideEffects"]["possibleExternalSideEffects"])
        self.assertIsNone(report["sideEffectSummary"]["anyExternalSideEffectsPossible"])
        self.assertIsNone(report["sideEffectSummary"]["externalSideEffectsDespiteDirectNetworkFalse"])

    def test_static_claims_do_not_disclose_untrusted_free_text(self) -> None:
        marker = "SYNTHETIC_PRIVATE_PAYLOAD"
        ui = b"<main>sample</main>"
        manifest = _base_manifest(ui_bytes=ui, source="https://example.invalid/p?token=" + marker,
                                  license="Bearer " + marker, domains=[
            {"id": "agent.runtime", "label": marker, "contract": "aboard.agent-runtime/1"},
        ])
        manifest["actions"][0]["label"] = marker
        manifest["uiApp"]["title"] = marker
        raw = _build_zip_bytes(manifest, ui_bytes=ui)
        doc = inspector.inspect_archive_bytes(raw, _sha256(raw))
        self.assertNotIn(marker, inspector.format_safe_json(doc))
        self.assertEqual(doc["selfDeclaredOrigin"]["source"], "[redacted]")
        self.assertEqual(doc["selfDeclaredOrigin"]["license"], "[redacted]")
        self.assertFalse(doc["trustBoundary"]["isHostAdmission"])
        self.assertEqual(doc["sideEffectSummary"]["hostCalls"], ["runtimeModelRequest", "runtimeToolRequest"])

    def test_console_only_storage_has_no_workspace_broker(self) -> None:
        manifest = _base_manifest(permissions={"storage": ["kv", "files"]})
        manifest["actions"][0]["scope"] = "console"
        raw = _build_zip_bytes(manifest)
        doc = inspector.inspect_archive_bytes(raw, _sha256(raw))
        self.assertEqual(doc["directPermissions"]["storage"], ["kv", "files"])
        self.assertFalse(any(f["code"] == "host_mediated_workspace_storage"
                             for f in doc["hostMediatedSideEffects"]["findings"]))
        self.assertEqual(doc["sideEffectSummary"]["hostCalls"], [])
        self.assertEqual(doc["sideEffectSummary"]["effects"], ["storage", "unknown"])
        self.assertIsNone(doc["sideEffectSummary"]["anyExternalSideEffectsPossible"])

    def test_storage_methods_restrict_each_declared_family_and_deduplicate(self) -> None:
        for kind, expected in (("kv", ["kv.delete", "kv.get", "kv.list", "kv.put"]),
                               ("files", ["file.delete", "file.list", "file.read", "file.write"])):
            with self.subTest(kind=kind):
                manifest = _base_manifest(permissions={"storage": [kind]})
                manifest["actions"][0]["scope"] = "both"
                manifest["actions"].append(dict(manifest["actions"][0], id="example.other"))
                raw = _build_zip_bytes(manifest)
                doc = inspector.inspect_archive_bytes(raw, _sha256(raw))
                self.assertEqual(doc["sideEffectSummary"].get("hostCalls"), expected)
                self.assertEqual(doc["hostMediatedSideEffects"]["findings"][0]["hostBrokeredChannels"], expected)

    def test_rejection_never_echoes_manifest_fields_or_arguments(self) -> None:
        marker = "SYNTHETIC_PRIVATE_ERROR"
        raw = _build_zip_bytes(_base_manifest(id=marker))
        path, digest = self._write_pkg("rejected.zip", raw)
        for args in ([str(path), "--sha256", digest], [str(path), "--sha256", digest, "--" + marker]):
            with self.subTest(mode=len(args)):
                out, err = io.StringIO(), io.StringIO()
                with redirect_stdout(out), redirect_stderr(err):
                    try:
                        rc = inspector.main(args)
                    except SystemExit as exc:
                        rc = exc.code
                self.assertEqual(rc, 2)
                self.assertEqual(out.getvalue(), "")
                self.assertNotIn(marker, err.getvalue())
                self.assertNotIn("Traceback", err.getvalue())

    def test_storage_ui_app_dependencies_and_no_business_body_leak(self) -> None:
        worker = b"ELF-SYNTHETIC-BINARY-PAYLOAD-MARKER"
        ui_html = b"<section><h1>Synthetic UI</h1><p>UI_BODY_MARKER_MUST_NOT_APPEAR</p></section>"
        dep_digest = "a" * 64
        manifest = _base_manifest(
            platform="linux-amd64",
            worker_bytes=worker,
            ui_bytes=ui_html,
            maxFrameBytes=4194304,
            permissions={"storage": ["kv", "files"], "network": False},
            actions=[
                {
                    "id": "example.compute",
                    "label": "Workspace Compute",
                    "scope": "workspace",
                    "input": _closed_schema(),
                    "output": _closed_schema(),
                },
                {
                    "id": "example.admin",
                    "label": "Console Inspect",
                    "scope": "console",
                    "input": _closed_schema(),
                    "output": _closed_schema(),
                },
                {
                    "id": "example.shared",
                    "label": "Shared Action",
                    "scope": "both",
                    "input": _closed_schema(),
                    "output": _closed_schema(),
                },
            ],
            dependencies=[
                {
                    "packageId": "example.dep.core",
                    "version": "2.1.0",
                    "digest": dep_digest,
                    "relation": "required",
                }
            ],
        )
        manifest["uiApp"]["allowedActions"] = ["example.compute", "example.shared"]
        raw = _build_zip_bytes(manifest, worker, worker_name="worker", ui_bytes=ui_html)
        report = inspector.inspect_archive_bytes(raw, _sha256(raw))
        rendered = inspector.format_safe_json(report)

        # Raw worker bytes and raw HTML body must never appear in disclosure JSON.
        self.assertNotIn("ELF-SYNTHETIC-BINARY-PAYLOAD-MARKER", rendered)
        self.assertNotIn("UI_BODY_MARKER_MUST_NOT_APPEAR", rendered)

        self.assertFalse(report["directPermissions"]["network"])
        self.assertTrue(report["directPermissions"]["networkDeclared"])
        self.assertEqual(report["directPermissions"]["storage"], ["kv", "files"])
        self.assertTrue(report["directPermissions"]["storageKv"])
        self.assertTrue(report["directPermissions"]["storageFiles"])
        self.assertEqual(report["directPermissions"]["maxFrameBytes"], 4194304)

        self.assertEqual(report["actions"]["scopes"], ["both", "console", "workspace"])
        self.assertEqual(report["actions"]["effectiveTargetScopes"], ["console", "workspace"])
        exposed = {a["id"]: a["exposedToUiApp"] for a in report["actions"]["items"]}
        self.assertEqual(
            exposed,
            {"example.compute": True, "example.admin": False, "example.shared": True},
        )

        self.assertTrue(report["uiApp"]["declared"])
        self.assertEqual(report["uiApp"]["allowedActions"], ["example.compute", "example.shared"])
        self.assertTrue(report["uiApp"]["allowForms"])
        self.assertEqual(report["uiApp"]["actualBytes"], len(ui_html))
        self.assertEqual(report["uiApp"]["sha256"], _sha256(ui_html))
        self.assertTrue(report["digests"]["uiApp"]["matched"])

        self.assertEqual(report["dependencies"]["count"], 1)
        self.assertEqual(report["dependencies"]["items"][0]["packageId"], "example.dep.core")
        self.assertEqual(report["dependencies"]["items"][0]["relation"], "required")

        self.assertTrue(report["hostMediatedSideEffects"]["possibleHostStateEffects"])
        self.assertIsNone(report["hostMediatedSideEffects"]["possibleExternalSideEffects"])

    def test_builder_domain_flags_host_mediated_external_side_effects_despite_network_false(self) -> None:
        worker = b"BUILDER-SYNTHETIC"
        manifest = _base_manifest(
            platform="darwin-arm64",
            worker_bytes=worker,
            permissions={"network": False},
            domains=[
                {
                    "id": "workspace.builder",
                    "label": "Synthetic Workspace Builder",
                    "contract": "aboard.workspace-builder/1",
                    "scope": "console",
                }
            ],
        )
        del manifest["actions"]
        raw = _build_zip_bytes(manifest, worker, worker_name="worker")
        report = inspector.inspect_archive_bytes(raw, _sha256(raw))

        self.assertFalse(report["directPermissions"]["network"])
        self.assertTrue(report["hostMediatedSideEffects"]["possibleExternalSideEffects"])
        self.assertTrue(
            report["hostMediatedSideEffects"]["possibleExternalSideEffectsDespiteDirectNetworkFalse"]
        )
        self.assertTrue(report["sideEffectSummary"]["anyExternalSideEffectsPossible"])
        self.assertTrue(report["sideEffectSummary"]["externalSideEffectsDespiteDirectNetworkFalse"])
        codes = [f["code"] for f in report["hostMediatedSideEffects"]["findings"]]
        self.assertIn("builder_host_brokered_external_calls", codes)
        builder_finding = next(
            f for f in report["hostMediatedSideEffects"]["findings"]
            if f["code"] == "builder_host_brokered_external_calls"
        )
        for channel in ("llm.complete", "agent.run", "mcp.call_tool", "source.list", "source.read"):
            self.assertIn(channel, builder_finding["hostBrokeredChannels"])

    def test_notification_domain_flags_external_side_effects_when_network_omitted(self) -> None:
        worker = b"NOTIFY-SYNTHETIC"
        manifest = _base_manifest(
            platform="linux-arm64",
            worker_bytes=worker,
            domains=[
                {
                    "id": "notification.channel",
                    "label": "Synthetic Webhook Channel",
                    "contract": "aboard.notification-channel/1",
                    "scope": "both",
                }
            ],
        )
        del manifest["actions"]
        raw = _build_zip_bytes(manifest, worker, worker_name="worker")
        report = inspector.inspect_archive_bytes(raw, _sha256(raw))

        self.assertFalse(report["directPermissions"]["network"])
        self.assertTrue(report["hostMediatedSideEffects"]["possibleExternalSideEffects"])
        self.assertTrue(report["sideEffectSummary"]["externalSideEffectsDespiteDirectNetworkFalse"])
        self.assertEqual(report["domains"]["effectiveTargetScopes"], ["console", "workspace"])
        codes = [f["code"] for f in report["hostMediatedSideEffects"]["findings"]]
        self.assertIn("notification_channel_outbound_delivery", codes)

    def test_agent_and_embedding_domains_flag_external_effects_and_other_knowledge_is_unknown(self) -> None:
        worker = b"DOMAIN-SYNTHETIC"
        for dom, expect_external in (
            ({"id": "agent.runtime", "label": "Agent", "contract": "aboard.agent-runtime/1"}, True),
            ({"id": "knowledge.embedding", "label": "Embed", "contract": "aboard.knowledge-runtime/1"}, True),
            ({"id": "knowledge.source", "label": "Source", "contract": "aboard.knowledge-runtime/1"}, None),
        ):
            with self.subTest(domain=dom["id"]):
                manifest = _base_manifest(platform="linux-amd64", worker_bytes=worker, domains=[dom])
                del manifest["actions"]
                raw = _build_zip_bytes(manifest, worker, worker_name="worker")
                report = inspector.inspect_archive_bytes(raw, _sha256(raw))
                self.assertEqual(
                    report["sideEffectSummary"]["externalSideEffectsDespiteDirectNetworkFalse"],
                    expect_external,
                )

    def test_direct_network_true_reported_distinct_from_hidden_host_effects(self) -> None:
        worker = b"NET-SYNTHETIC"
        manifest = _base_manifest(
            platform="windows-amd64",
            worker_bytes=worker,
            permissions={"network": True},
        )
        raw = _build_zip_bytes(manifest, worker, worker_name="worker.exe")
        report = inspector.inspect_archive_bytes(raw, _sha256(raw))

        self.assertTrue(report["directPermissions"]["network"])
        self.assertTrue(report["sideEffectSummary"]["directNetworkDeclared"])
        self.assertTrue(report["sideEffectSummary"]["anyExternalSideEffectsPossible"])
        self.assertFalse(report["sideEffectSummary"]["externalSideEffectsDespiteDirectNetworkFalse"])
        self.assertEqual(
            report["sideEffectSummary"]["externalSideEffectSources"],
            ["direct:permissions.network"],
        )

    def test_all_current_repo_official_manifests_succeed_when_synthetically_packed(self) -> None:
        manifests = sorted((REPO_ROOT / "plugins").glob("*/*/manifest.json"))
        self.assertGreaterEqual(len(manifests), 20)
        worker = b"SYNTHETIC-OFFICIAL-COMPAT"
        for mpath in manifests:
            with self.subTest(manifest=mpath.relative_to(REPO_ROOT).as_posix()):
                doc = json.loads(mpath.read_text(encoding="utf-8"))
                doc["platform"] = "windows-amd64"
                doc["workerSha256"] = _sha256(worker)
                ui_bytes = None
                if "uiApp" in doc:
                    ui_bytes = (mpath.parent / doc["uiApp"]["entry"]).read_bytes()
                    doc["uiAppSha256"] = _sha256(ui_bytes)
                raw = _build_zip_bytes(doc, worker, worker_name="worker.exe", ui_bytes=ui_bytes)
                report = inspector.inspect_archive_bytes(raw, _sha256(raw))
                self.assertEqual(report["identity"]["id"], doc["id"])
                self.assertTrue(report["selfDeclaredOrigin"]["officialNamespaceClaimed"])
                self.assertFalse(report["selfDeclaredOrigin"]["verified"])
                contracts = set(report["domains"]["contracts"])
                if (
                    "aboard.workspace-builder/1" in contracts
                    or "aboard.notification-channel/1" in contracts
                    or "aboard.agent-runtime/1" in contracts
                ):
                    self.assertTrue(report["sideEffectSummary"]["externalSideEffectsDespiteDirectNetworkFalse"])

    def test_knowledge_provider_dual_domain_and_ui_app_disclosure(self) -> None:
        worker = b"KP-DUAL-SYNTHETIC"
        ui_html = b"<main><h1>RAGFlow Visual Citation</h1></main>"
        manifest = _base_manifest(
            platform="windows-amd64",
            worker_bytes=worker,
            ui_bytes=ui_html,
            permissions={"network": True},
            domains=[
                {"id": "knowledge.provider", "label": "KB", "contract": "aboard.knowledge-provider/1"},
                {"id": "workflow.provider", "label": "WF", "contract": "aboard.workflow-provider/1"},
            ],
        )
        del manifest["actions"]
        manifest["uiApp"]["allowedActions"] = []
        raw = _build_zip_bytes(manifest, worker, worker_name="worker.exe", ui_bytes=ui_html)
        report = inspector.inspect_archive_bytes(raw, _sha256(raw))
        self.assertEqual(
            report["domains"]["contracts"],
            ["aboard.knowledge-provider/1", "aboard.workflow-provider/1"],
        )
        self.assertTrue(report["directPermissions"]["network"])
        self.assertTrue(report["uiApp"]["declared"])
        codes = [f["code"] for f in report["hostMediatedSideEffects"]["findings"]]
        self.assertIn("knowledge_provider_domain_surface", codes)
        self.assertIn("workflow_provider_domain_surface", codes)


class InspectPluginPermissionsNegativeTests(unittest.TestCase):
    def setUp(self) -> None:
        logs = REPO_ROOT / ".data/logs"
        logs.mkdir(parents=True, exist_ok=True)
        tmp = tempfile.TemporaryDirectory(dir=logs, prefix="perm-inspect-neg-")
        self.addCleanup(tmp.cleanup)
        self.tmp_dir = Path(tmp.name)

    def _assert_fails(self, expected_code: str, fn, *args, **kwargs) -> None:
        with self.assertRaises(inspector.InspectionError) as ctx:
            fn(*args, **kwargs)
        self.assertEqual(ctx.exception.code, expected_code)

    def test_library_errors_never_contain_rejected_input(self) -> None:
        marker = "DO_NOT_REPEAT_FIELD"
        for manifest in (_base_manifest(id=marker), _base_manifest(**{marker: 0})):
            raw = _build_zip_bytes(manifest)
            with self.assertRaises(inspector.InspectionError) as error:
                inspector.inspect_archive_bytes(raw, _sha256(raw))
            self.assertNotIn(marker, str(error.exception))
            self.assertNotIn(marker, error.exception.message)

    def test_nested_object_requires_explicit_closed_shape(self) -> None:
        manifest = _base_manifest()
        manifest["actions"][0]["input"]["properties"]["value"] = {
            "type": "object", "properties": {}, "required": []
        }
        raw = _build_zip_bytes(manifest)
        self._assert_fails("invalid_schema", inspector.inspect_archive_bytes, raw, _sha256(raw))

    def test_rejects_wrong_or_malformed_sha256(self) -> None:
        raw = _build_zip_bytes(_base_manifest())
        pkg = self.tmp_dir / "pkg.zip"
        pkg.write_bytes(raw)
        good = _sha256(raw)

        self._assert_fails("invalid_sha256", inspector.inspect_package_file, pkg, good.upper())
        self._assert_fails("invalid_sha256", inspector.inspect_package_file, pkg, "abc123")
        self._assert_fails("invalid_sha256", inspector.inspect_package_file, pkg, " " + good)
        wrong = ("0" if good[0] != "0" else "1") + good[1:]
        self._assert_fails("archive_sha256_mismatch", inspector.inspect_package_file, pkg, wrong)

        # CLI returns exit code 2 and nothing on stdout.
        stdout, stderr = io.StringIO(), io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            rc = inspector.main([str(pkg), "--sha256", wrong])
        self.assertEqual(rc, 2)
        self.assertEqual(stdout.getvalue(), "")
        self.assertIn("archive_sha256_mismatch", stderr.getvalue())

    def test_rejects_non_regular_input_files_and_oversized_files(self) -> None:
        # Non-.zip extension
        txt = self.tmp_dir / "not-a-zip.txt"
        txt.write_bytes(b"hello")
        self._assert_fails("invalid_archive_extension", inspector.inspect_package_file, txt, _sha256(b"hello"))

        # Directory named *.zip
        dir_zip = self.tmp_dir / "folder.zip"
        dir_zip.mkdir()
        self._assert_fails("non_regular_file", inspector.inspect_package_file, dir_zip, "0" * 64)

        # Simulated POSIX symlink via lstat
        fake_pkg = self.tmp_dir / "link.zip"
        fake_pkg.write_bytes(b"x")
        fake_symlink_stat = os.stat_result((stat.S_IFLNK | 0o777, 0, 0, 1, 0, 0, 1, 0, 0, 0))
        with patch.object(os, "lstat", return_value=fake_symlink_stat):
            self._assert_fails("non_regular_file", inspector.inspect_package_file, fake_pkg, "0" * 64)

        # Simulated Windows reparse point via lstat
        class _ReparseStat:
            st_mode = stat.S_IFREG | 0o644
            st_size = 100
            st_dev = 1
            st_ino = 1
            st_file_attributes = getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0x400)

        with patch.object(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0x400, create=True), \
                patch.object(os, "lstat", return_value=_ReparseStat()):
            self._assert_fails("non_regular_file", inspector.inspect_package_file, fake_pkg, "0" * 64)

        # Simulated oversized archive (> 64 MiB)
        fake_big_stat = os.stat_result((stat.S_IFREG | 0o644, 0, 0, 1, 0, 0, inspector.MAX_ARCHIVE_BYTES + 1, 0, 0, 0))
        with patch.object(os, "lstat", return_value=fake_big_stat):
            self._assert_fails("archive_size_out_of_bounds", inspector.inspect_package_file, fake_pkg, "0" * 64)

    def test_rejects_duplicate_entries_and_case_collisions(self) -> None:
        manifest_bytes = json.dumps(_base_manifest(), separators=(",", ":")).encode("utf-8")
        for dup_name in ("manifest.json", "Manifest.json"):
            with self.subTest(dup_name=dup_name):
                buf = io.BytesIO()
                with warnings.catch_warnings():
                    warnings.simplefilter("ignore", UserWarning)
                    with zipfile.ZipFile(buf, "w", compression=zipfile.ZIP_STORED) as zf:
                        zf.writestr("manifest.json", manifest_bytes)
                        zf.writestr(dup_name, manifest_bytes)
                        zf.writestr("worker.exe", b"SYNTHETIC-WORKER-BYTES")
                raw = buf.getvalue()
                self._assert_fails("duplicate_entry", inspector.inspect_archive_bytes, raw, _sha256(raw))

    def test_rejects_path_traversal_and_bad_entry_names(self) -> None:
        bad_names = [
            "../manifest.json",
            "ui/../index.html",
            "/manifest.json",
            "C:manifest.json",
            "./manifest.json",
            "ui/",
        ]
        manifest_bytes = json.dumps(_base_manifest(), separators=(",", ":")).encode("utf-8")
        for bad in bad_names:
            with self.subTest(bad_name=bad):
                raw = _build_zip_bytes(manifest_bytes, extra_entries=[(bad, b"x")])
                self._assert_fails("path_traversal", inspector.inspect_archive_bytes, raw, _sha256(raw))

        # Raw ZIP containing literal backslash in both LFH and CDH (bypassing Python ZipInfo Windows normalization).
        raw_slash = _build_zip_bytes(manifest_bytes, extra_entries=[("sub/file.txt", b"x")])
        self.assertEqual(raw_slash.count(b"sub/file.txt"), 2)
        raw_backslash = raw_slash.replace(b"sub/file.txt", b"sub\\file.txt")
        self._assert_fails("path_traversal", inspector.inspect_archive_bytes, raw_backslash, _sha256(raw_backslash))

    def test_rejects_non_regular_zip_entries_symlink_fifo_dos_dir(self) -> None:
        manifest_bytes = json.dumps(_base_manifest(), separators=(",", ":")).encode("utf-8")
        cases = [
            ("symlink", (stat.S_IFLNK | 0o777) << 16),
            ("fifo", (stat.S_IFIFO | 0o644) << 16),
            ("dos_dir", 0x10),
        ]
        for label, ext_attr in cases:
            with self.subTest(case=label):
                buf = io.BytesIO()
                with zipfile.ZipFile(buf, "w", compression=zipfile.ZIP_STORED) as zf:
                    zf.writestr("manifest.json", manifest_bytes)
                    zi = zipfile.ZipInfo("worker.exe")
                    zi.compress_type = zipfile.ZIP_STORED
                    zi.external_attr = ext_attr
                    zf.writestr(zi, b"SYNTHETIC-WORKER-BYTES")
                raw = buf.getvalue()
                self._assert_fails("non_regular_entry", inspector.inspect_archive_bytes, raw, _sha256(raw))

    def test_rejects_suspicious_archives_deflated_bomb_polyglot_trailing_comment_encrypted_mismatch(self) -> None:
        manifest = _base_manifest()
        good_raw = _build_zip_bytes(manifest)

        # 1. ZIP_DEFLATED / compression bomb vector
        deflated = _build_zip_bytes(manifest, b"A" * (128 * 1024), compression=zipfile.ZIP_DEFLATED)
        self._assert_fails("suspicious_archive", inspector.inspect_archive_bytes, deflated, _sha256(deflated))

        # 2. Prepended polyglot bytes before PK\x03\x04
        prepended = b"#!/bin/sh\n" + good_raw
        self._assert_fails("suspicious_archive", inspector.inspect_archive_bytes, prepended, _sha256(prepended))

        # 3. Trailing garbage after EOCD
        trailing = good_raw + b"TRAILING"
        self._assert_fails("suspicious_archive", inspector.inspect_archive_bytes, trailing, _sha256(trailing))

        # 4. Non-empty archive comment
        commented = _build_zip_bytes(manifest, comment=b"suspicious-comment")
        self._assert_fails("suspicious_archive", inspector.inspect_archive_bytes, commented, _sha256(commented))

        # 5. Extra unpermitted file (4 entries exceeds cap; 3 entries fails canonical layout)
        extra_4 = _build_zip_bytes(
            manifest,
            ui_bytes=b"<p>ok</p>",
            extra_entries=[("extra.txt", b"unexpected")],
        )
        self._assert_fails("suspicious_archive", inspector.inspect_archive_bytes, extra_4, _sha256(extra_4))

        extra_3 = _build_zip_bytes(manifest, extra_entries=[("extra.txt", b"unexpected")])
        self._assert_fails("invalid_package_layout", inspector.inspect_archive_bytes, extra_3, _sha256(extra_3))

        # 6. Encrypted flag bit set in LFH + CDH
        enc = bytearray(good_raw)
        # Set bit 0 in first LFH flags (offset 6..8) and CDH flags
        cd_pos = enc.index(b"PK\x01\x02")
        enc[6] |= 0x01
        enc[cd_pos + 8] |= 0x01
        enc_bytes = bytes(enc)
        self._assert_fails("suspicious_archive", inspector.inspect_archive_bytes, enc_bytes, _sha256(enc_bytes))

        # 7. LFH vs CDH filename spoofing (local header says different name than central directory)
        spoof = bytearray(good_raw)
        name_pos = spoof.index(b"manifest.json")
        spoof[name_pos : name_pos + 13] = b"xanifest.json"
        spoof_bytes = bytes(spoof)
        self._assert_fails("suspicious_archive", inspector.inspect_archive_bytes, spoof_bytes, _sha256(spoof_bytes))

        # 8. Reordered entries (worker before manifest)
        buf = io.BytesIO()
        with zipfile.ZipFile(buf, "w", compression=zipfile.ZIP_STORED) as zf:
            zf.writestr("worker.exe", b"SYNTHETIC-WORKER-BYTES")
            zf.writestr("manifest.json", json.dumps(manifest).encode("utf-8"))
        reordered = buf.getvalue()
        self._assert_fails("invalid_package_layout", inspector.inspect_archive_bytes, reordered, _sha256(reordered))

    def test_rejects_duplicate_and_case_equivalent_json_keys(self) -> None:
        base_str = json.dumps(_base_manifest(), separators=(",", ":"))
        # Top-level exact duplicate key
        dup_top = base_str[:-1] + ',"license":"MIT"}'
        raw_top = _build_zip_bytes(dup_top.encode("utf-8"))
        self._assert_fails("duplicate_json_key", inspector.inspect_archive_bytes, raw_top, _sha256(raw_top))

        # Nested duplicate key in permissions (attempting to smuggle network=true)
        dup_nested = base_str[:-1] + ',"permissions":{"network":true,"network":false}}'
        raw_nested = _build_zip_bytes(dup_nested.encode("utf-8"))
        self._assert_fails("duplicate_json_key", inspector.inspect_archive_bytes, raw_nested, _sha256(raw_nested))

        # Case-equivalent duplicate key (Go encoding/json ambiguity vector)
        dup_case = base_str[:-1] + ',"permissions":{"network":false,"Network":true}}'
        raw_case = _build_zip_bytes(dup_case.encode("utf-8"))
        self._assert_fails("duplicate_json_key", inspector.inspect_archive_bytes, raw_case, _sha256(raw_case))

        # UTF-8 BOM and unpaired UTF-16 surrogate
        bom_raw = _build_zip_bytes(b"\xef\xbb\xbf" + base_str.encode("utf-8"))
        self._assert_fails("invalid_json", inspector.inspect_archive_bytes, bom_raw, _sha256(bom_raw))

        surrogate_str = base_str.replace("Apache-2.0", "Apache\\uD8002.0")
        surrogate_raw = _build_zip_bytes(surrogate_str.encode("utf-8"))
        self._assert_fails("invalid_json", inspector.inspect_archive_bytes, surrogate_raw, _sha256(surrogate_raw))

    def test_rejects_non_v2_manifest_formats(self) -> None:
        for bad_format in ("aboard.plugin.v1", "aboard.plugin.v3", "aboard.app.v3", "", None):
            with self.subTest(bad_format=bad_format):
                manifest = _base_manifest()
                if bad_format is None:
                    del manifest["format"]
                else:
                    manifest["format"] = bad_format
                raw = _build_zip_bytes(manifest)
                self._assert_fails("unsupported_format", inspector.inspect_archive_bytes, raw, _sha256(raw))

    def test_rejects_worker_and_ui_app_sha256_mismatches_and_unsafe_ui(self) -> None:
        # Worker digest mismatch
        manifest = _base_manifest(worker_bytes=b"EXPECTED-WORKER")
        raw_bad_worker = _build_zip_bytes(manifest, b"TAMPERED-WORKER")
        self._assert_fails(
            "worker_sha256_mismatch",
            inspector.inspect_archive_bytes,
            raw_bad_worker,
            _sha256(raw_bad_worker),
        )

        # uiApp digest mismatch
        ui_manifest = _base_manifest(ui_bytes=b"<p>expected</p>")
        raw_bad_ui = _build_zip_bytes(ui_manifest, ui_bytes=b"<p>tampered</p>")
        self._assert_fails(
            "ui_app_sha256_mismatch",
            inspector.inspect_archive_bytes,
            raw_bad_ui,
            _sha256(raw_bad_ui),
        )

        # Forbidden HTML tag / sensitive token in ui/index.html
        for bad_html in (
            b"<iframe src='https://evil.invalid'></iframe>",
            b"<script>localStorage.setItem('x','1')</script>",
            b"<p>Bearer secret_token_12345</p>",
        ):
            with self.subTest(bad_html=bad_html):
                m = _base_manifest(ui_bytes=bad_html)
                r = _build_zip_bytes(m, ui_bytes=bad_html)
                self._assert_fails("invalid_ui_app", inspector.inspect_archive_bytes, r, _sha256(r))

        # uiApp.allowedActions referencing console-only action must fail
        console_manifest = _base_manifest(
            ui_bytes=b"<p>ok</p>",
            actions=[
                {
                    "id": "example.console.only",
                    "label": "Console Only",
                    "scope": "console",
                    "input": _closed_schema(),
                    "output": _closed_schema(),
                }
            ],
        )
        console_manifest["uiApp"]["allowedActions"] = ["example.console.only"]
        r_console = _build_zip_bytes(console_manifest, ui_bytes=b"<p>ok</p>")
        self._assert_fails("invalid_manifest", inspector.inspect_archive_bytes, r_console, _sha256(r_console))

    def test_rejects_invalid_domain_scopes_bidi_text_and_open_schemas(self) -> None:
        # Builder domain with non-console scope
        m_builder = _base_manifest(
            domains=[
                {
                    "id": "workspace.builder",
                    "label": "Bad Builder Scope",
                    "contract": "aboard.workspace-builder/1",
                    "scope": "workspace",
                }
            ]
        )
        del m_builder["actions"]
        r_builder = _build_zip_bytes(m_builder)
        self._assert_fails("invalid_manifest", inspector.inspect_archive_bytes, r_builder, _sha256(r_builder))

        # Workspace-only domain with explicit scope
        m_kn = _base_manifest(
            domains=[
                {
                    "id": "knowledge.source",
                    "label": "Bad Knowledge Scope",
                    "contract": "aboard.knowledge-runtime/1",
                    "scope": "workspace",
                }
            ]
        )
        del m_kn["actions"]
        r_kn = _build_zip_bytes(m_kn)
        self._assert_fails("invalid_manifest", inspector.inspect_archive_bytes, r_kn, _sha256(r_kn))

        # Unicode bidi override (Cf) in source field
        m_bidi = _base_manifest(source="https://example.invalid/\u202espoof")
        r_bidi = _build_zip_bytes(m_bidi)
        self._assert_fails("invalid_manifest", inspector.inspect_archive_bytes, r_bidi, _sha256(r_bidi))

        # Open action schema (additionalProperties: true)
        m_open = _base_manifest()
        m_open["actions"][0]["input"]["additionalProperties"] = True
        r_open = _build_zip_bytes(m_open)
        self._assert_fails("invalid_schema", inspector.inspect_archive_bytes, r_open, _sha256(r_open))

        # Unknown top-level manifest field
        m_unk = _base_manifest(unexpectedField=True)
        r_unk = _build_zip_bytes(m_unk)
        self._assert_fails("invalid_manifest", inspector.inspect_archive_bytes, r_unk, _sha256(r_unk))

        # Explicit null for actions
        m_null = _base_manifest(actions=None)
        r_null = _build_zip_bytes(m_null)
        self._assert_fails("invalid_manifest", inspector.inspect_archive_bytes, r_null, _sha256(r_null))

    def test_rejects_oversized_manifest_wrong_worker_name_bad_deps_and_crc_tamper(self) -> None:
        # Oversized manifest (> 1 MiB)
        oversized_manifest = b"{" + b" " * (inspector.MAX_MANIFEST_BYTES + 10) + b"}"
        r_big_manifest = _build_zip_bytes(oversized_manifest)
        self._assert_fails(
            "manifest_size_out_of_bounds",
            inspector.inspect_archive_bytes,
            r_big_manifest,
            _sha256(r_big_manifest),
        )

        # Wrong platform worker filename (worker on windows-amd64, worker.exe on linux-amd64)
        r_wrong_win = _build_zip_bytes(_base_manifest(platform="windows-amd64"), worker_name="worker")
        self._assert_fails("invalid_package_layout", inspector.inspect_archive_bytes, r_wrong_win, _sha256(r_wrong_win))
        r_wrong_lin = _build_zip_bytes(_base_manifest(platform="linux-amd64"), worker_name="worker.exe")
        self._assert_fails("invalid_package_layout", inspector.inspect_archive_bytes, r_wrong_lin, _sha256(r_wrong_lin))

        # Missing ui/index.html when uiApp is declared
        m_ui_missing = _base_manifest(ui_bytes=b"<p>ok</p>")
        r_ui_missing = _build_zip_bytes(m_ui_missing, ui_bytes=None)
        self._assert_fails("invalid_package_layout", inspector.inspect_archive_bytes, r_ui_missing, _sha256(r_ui_missing))

        # ui/index.html exceeding uiApp.maxBytes
        ui_over = b"<p>" + b"a" * 64 + b"</p>"
        m_ui_over = _base_manifest(ui_bytes=ui_over)
        m_ui_over["uiApp"]["maxBytes"] = 16
        r_ui_over = _build_zip_bytes(m_ui_over, ui_bytes=ui_over)
        self._assert_fails("invalid_ui_app", inspector.inspect_archive_bytes, r_ui_over, _sha256(r_ui_over))

        # Self-referencing dependency & invalid dependency relation
        m_self_dep = _base_manifest(
            dependencies=[
                {
                    "packageId": "example.static.tool",
                    "version": "1.0.0",
                    "digest": "b" * 64,
                    "relation": "required",
                }
            ]
        )
        r_self_dep = _build_zip_bytes(m_self_dep)
        self._assert_fails("invalid_manifest", inspector.inspect_archive_bytes, r_self_dep, _sha256(r_self_dep))

        m_bad_rel = _base_manifest(
            dependencies=[
                {
                    "packageId": "example.other",
                    "version": "1.0.0",
                    "digest": "b" * 64,
                    "relation": "peer",
                }
            ]
        )
        r_bad_rel = _build_zip_bytes(m_bad_rel)
        self._assert_fails("invalid_manifest", inspector.inspect_archive_bytes, r_bad_rel, _sha256(r_bad_rel))

        # Corrupt CRC-32 in payload bytes (matching LFH & CDH CRC, tampered data)
        good = bytearray(_build_zip_bytes(_base_manifest(), b"WORKER-PAYLOAD"))
        idx = good.index(b"WORKER-PAYLOAD")
        good[idx] ^= 0xFF
        corrupt = bytes(good)
        self._assert_fails("corrupt_archive", inspector.inspect_archive_bytes, corrupt, _sha256(corrupt))

        # Missing required --sha256 CLI flag -> SystemExit(2)
        with redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit) as ctx:
                inspector.main([str(self.tmp_dir / "missing.zip")])
        self.assertEqual(ctx.exception.code, 2)

        # Missing file -> unreadable_file
        self._assert_fails(
            "unreadable_file",
            inspector.inspect_package_file,
            self.tmp_dir / "does-not-exist.zip",
            "0" * 64,
        )


class InspectPluginPermissionsDiffTests(unittest.TestCase):
    def setUp(self) -> None:
        logs = REPO_ROOT / ".data/logs"
        logs.mkdir(parents=True, exist_ok=True)
        tmp = tempfile.TemporaryDirectory(dir=logs, prefix="perm-diff-test-")
        self.addCleanup(tmp.cleanup)
        self.tmp_dir = Path(tmp.name)

    def _write_manifest(self, name: str, doc: dict) -> Path:
        p = self.tmp_dir / name
        p.write_text(json.dumps(doc, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        return p

    def _source_manifest(self, **overrides) -> dict:
        doc = _base_manifest(**overrides)
        doc.pop("platform", None)
        doc.pop("workerSha256", None)
        doc.pop("uiAppSha256", None)
        return doc

    def test_diff_identical_returns_none_risk(self) -> None:
        m = self._source_manifest()
        base_p = self._write_manifest("base.json", m)
        head_p = self._write_manifest("head.json", m)
        report = inspector.diff_plugin_permissions(base_p, head_p)
        self.assertEqual(report["schemaVersion"], inspector.DIFF_SCHEMA_VERSION)
        self.assertEqual(report["riskDelta"], "none")
        self.assertFalse(report["permissionEscalated"])
        self.assertFalse(report["breakingChange"])
        self.assertTrue(report["schemaCompat"]["compatible"])
        self.assertEqual(report["changes"], [])

    def test_diff_detects_permission_escalations_and_markdown_output(self) -> None:
        base_m = self._source_manifest(
            version="1.0.0",
            permissions={"network": False, "storage": ["kv"]},
            maxFrameBytes=1048576,
            ui_bytes=b"<p>v1</p>",
        )
        base_m["uiApp"]["allowForms"] = False
        base_m["uiApp"]["allowedActions"] = []

        head_m = self._source_manifest(
            version="1.1.0",
            permissions={
                "network": True,
                "storage": ["kv", "files"],
                "declarativeData": {"read": True, "writeCas": True},
            },
            maxFrameBytes=4194304,
            ui_bytes=b"<p>v2</p>",
        )
        head_m["uiApp"]["allowForms"] = True
        head_m["uiApp"]["maxBytes"] = 131072
        head_m["uiApp"]["allowedActions"] = ["example.compute"]
        head_m["managedRuntime"] = {
            "runtimeId": "example.local.engine",
            "upstreamLicense": "MIT",
            "pinnedArtifacts": [
                {"platform": "windows-amd64", "sha256": "a" * 64, "size": 1024}
            ],
        }

        base_p = self._write_manifest("base-esc.json", base_m)
        head_p = self._write_manifest("head-esc.json", head_m)

        stdout = io.StringIO()
        stderr = io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            rc = inspector.main(["--diff", str(base_p), str(head_p), "--schema-compat", "--format", "json"])
        self.assertEqual(rc, 0)
        self.assertEqual(stderr.getvalue(), "")
        report = json.loads(stdout.getvalue())
        self.assertEqual(report["riskDelta"], "elevated")
        self.assertTrue(report["permissionEscalated"])
        self.assertFalse(report["breakingChange"])
        fields = {c["field"] for c in report["changes"]}
        self.assertIn("permissions.network", fields)
        self.assertIn("permissions.storage.files", fields)
        self.assertIn("permissions.declarativeData.writeCas", fields)
        self.assertIn("maxFrameBytes", fields)
        self.assertIn("uiApp.allowForms", fields)
        self.assertIn("uiApp.allowedActions", fields)
        self.assertIn("managedRuntime", fields)

        md_out = io.StringIO()
        with redirect_stdout(md_out):
            rc_md = inspector.main(["--diff", str(base_p), str(head_p), "--schema-compat", "--format", "markdown"])
        self.assertEqual(rc_md, 0)
        md_text = md_out.getvalue()
        self.assertIn("Plugin Permission & Schema Diff Report", md_text)
        self.assertIn("`elevated`", md_text)
        self.assertIn("permissions.network", md_text)

        c1_out = io.StringIO()
        with redirect_stdout(c1_out):
            rc_c1 = inspector.main(["--diff", str(base_p), str(head_p), "--schema-compat", "--format", "contract-v1"])
        self.assertEqual(rc_c1, 0)
        c1 = json.loads(c1_out.getvalue())
        self.assertEqual(c1["schemaVersion"], "permission-diff/1")
        self.assertEqual(c1["packageId"], "example.static.tool")
        self.assertEqual(c1["riskDelta"], "elevated")
        self.assertTrue(c1["permissionEscalated"])
        self.assertTrue(c1["managedRuntimeChanged"])
        self.assertIn("permissions.network", c1["addedPermissions"])

    def test_diff_detects_breaking_schema_and_semver_warning_across_zips(self) -> None:
        base_m = _base_manifest(version="1.0.0")
        head_m = _base_manifest(version="1.1.0")
        # 1) Add new required input field, 2) tighten existing maxLength, 3) remove output field
        head_m["actions"][0]["input"]["properties"]["value"]["maxLength"] = 16
        head_m["actions"][0]["input"]["properties"]["extra"] = {"type": "string", "maxLength": 32}
        head_m["actions"][0]["input"]["required"] = ["value", "extra"]
        head_m["actions"][0]["output"] = _closed_schema(props={"renamed": {"type": "string", "maxLength": 64}}, required=["renamed"])

        base_raw = _build_zip_bytes(base_m)
        head_raw = _build_zip_bytes(head_m)
        base_zip = self.tmp_dir / "base.zip"
        head_zip = self.tmp_dir / "head.zip"
        base_zip.write_bytes(base_raw)
        head_zip.write_bytes(head_raw)

        report = inspector.diff_plugin_permissions(
            base_zip,
            head_zip,
            base_sha256=_sha256(base_raw),
            head_sha256=_sha256(head_raw),
            include_schema_compat=True,
        )
        self.assertEqual(report["riskDelta"], "breaking")
        self.assertTrue(report["breakingChange"])
        self.assertFalse(report["schemaCompat"]["compatible"])
        reasons = {b["reason"] for b in report["schemaCompat"]["breakingChanges"]}
        self.assertIn("required_input_added", reasons)
        self.assertIn("max_length_tightened", reasons)
        self.assertIn("property_removed", reasons)
        self.assertIsNotNone(report["semverAdvisory"]["warning"])
        self.assertFalse(report["semverAdvisory"]["majorBumped"])

        # Major bump clears SemVer warning while preserving breakingChange=True
        head_m2 = json.loads(json.dumps(head_m))
        head_m2["version"] = "2.0.0"
        head_raw2 = _build_zip_bytes(head_m2)
        head_zip2 = self.tmp_dir / "head-v2.zip"
        head_zip2.write_bytes(head_raw2)
        report_v2 = inspector.diff_plugin_permissions(base_zip, head_zip2)
        self.assertEqual(report_v2["riskDelta"], "breaking")
        self.assertTrue(report_v2["semverAdvisory"]["majorBumped"])
        self.assertIsNone(report_v2["semverAdvisory"]["warning"])

    def test_diff_detects_connector_daemon_and_domain_changes(self) -> None:
        base_m = self._source_manifest(
            domains=[{"id": "connector.relay", "label": "Relay", "contract": "aboard.connector-daemon/1"}],
            connectorDaemon={
                "declaredTopics": ["connector.message.chat"],
                "requiredSecretKeys": ["botToken"],
                "supportsActionDispatch": False,
            },
        )
        del base_m["actions"]
        head_m = self._source_manifest(
            domains=[{"id": "connector.relay", "label": "Relay", "contract": "aboard.connector-daemon/1"}],
            connectorDaemon={
                "declaredTopics": ["connector.message.chat", "plugin.custom.alert"],
                "requiredSecretKeys": ["botToken", "signingKey"],
                "supportsActionDispatch": True,
            },
        )
        del head_m["actions"]
        report = inspector.diff_plugin_permissions(
            self._write_manifest("cd-base.json", base_m),
            self._write_manifest("cd-head.json", head_m),
        )
        self.assertEqual(report["riskDelta"], "elevated")
        self.assertTrue(report["permissionEscalated"])
        fields = {c["field"] for c in report["changes"]}
        self.assertIn("connectorDaemon.declaredTopics", fields)
        self.assertIn("connectorDaemon.requiredSecretKeys", fields)
        self.assertIn("connectorDaemon.supportsActionDispatch", fields)

    def test_knowledge_chunker_and_rerank_side_effect_disclosures(self) -> None:
        worker = b"MZ-SYNTHETIC-NO-EXEC"
        chunker_m = _base_manifest(
            id="aboard.knowledge.chunker.demo",
            publisher="aboard",
            platform="windows-amd64",
            worker_bytes=worker,
            permissions={"network": False},
            domains=[{"id": "knowledge.chunker", "label": "Chunker", "contract": "aboard.knowledge-runtime/1"}],
        )
        del chunker_m["actions"]
        chunker_raw = _build_zip_bytes(json.dumps(chunker_m, separators=(",", ":")).encode("utf-8"), worker, worker_name="worker.exe")
        chunker_zip = self.tmp_dir / "chunker.zip"
        chunker_zip.write_bytes(chunker_raw)
        c_out = io.StringIO()
        with redirect_stdout(c_out):
            rc = inspector.main([str(chunker_zip), "--sha256", _sha256(chunker_raw)])
        self.assertEqual(rc, 0)
        c_report = json.loads(c_out.getvalue())
        c_findings = {f["code"]: f for f in c_report["hostMediatedSideEffects"]["findings"]}
        self.assertIn("knowledge_chunker_source_segmentation", c_findings)
        self.assertFalse(c_findings["knowledge_chunker_source_segmentation"]["externalSideEffect"])
        self.assertFalse(c_report["sideEffectSummary"]["directNetworkDeclared"])

        rerank_m = _base_manifest(
            id="aboard.knowledge.rerank.demo",
            publisher="aboard",
            platform="windows-amd64",
            worker_bytes=worker,
            permissions={"network": True},
            domains=[{"id": "knowledge.rerank", "label": "Rerank", "contract": "aboard.knowledge-runtime/1"}],
        )
        del rerank_m["actions"]
        rerank_raw = _build_zip_bytes(json.dumps(rerank_m, separators=(",", ":")).encode("utf-8"), worker, worker_name="worker.exe")
        rerank_zip = self.tmp_dir / "rerank.zip"
        rerank_zip.write_bytes(rerank_raw)
        r_out = io.StringIO()
        with redirect_stdout(r_out):
            rc = inspector.main([str(rerank_zip), "--sha256", _sha256(rerank_raw)])
        self.assertEqual(rc, 0)
        r_report = json.loads(r_out.getvalue())
        r_findings = {f["code"]: f for f in r_report["hostMediatedSideEffects"]["findings"]}
        self.assertIn("knowledge_rerank_candidate_scoring", r_findings)
        self.assertTrue(r_findings["knowledge_rerank_candidate_scoring"]["externalSideEffect"])
        self.assertTrue(r_report["sideEffectSummary"]["anyExternalSideEffectsPossible"])


if __name__ == "__main__":
    unittest.main()
