#!/usr/bin/env python3
"""Unit and fail-closed negative tests for tools/ag001_license_audit.py."""

from __future__ import annotations

from hashlib import sha256
import json
from pathlib import Path
import sys
import tempfile
import unittest
from zipfile import ZIP_STORED, ZipFile, ZipInfo

REPO_ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(REPO_ROOT / "tools"))

import ag001_license_audit as audit  # noqa: E402


def make_synthetic_closure(
    dest_dir: Path,
    *,
    pkg_license: str | None = "MIT",
    top_license_text: str | None = None,
    tamper_manifest_hash: bool = False,
    tamper_pin_hash: bool = False,
) -> tuple[Path, Path]:
    node_bytes = b"fake-node-binary-v24.22.1"
    bindings_bytes = b"export const runtime = 1;\n"
    entry_bytes = b"console.log('ok');\n"
    pkg_json_obj: dict = {"name": "demo-pkg", "version": "1.0.0", "author": "Demo Author"}
    if pkg_license is not None:
        pkg_json_obj["license"] = pkg_license
    pkg_json_bytes = json.dumps(pkg_json_obj).encode("utf-8")

    lock_pkg: dict = {
        "version": "1.0.0",
        "resolved": "https://registry.npmjs.org/demo-pkg/-/demo-pkg-1.0.0.tgz",
        "integrity": "sha512-fake",
    }
    if pkg_license is not None:
        lock_pkg["license"] = pkg_license
    lock_bytes = json.dumps({
        "lockfileVersion": 3,
        "packages": {"": {"name": "agent-js"}, "node_modules/demo-pkg": lock_pkg},
    }).encode("utf-8")

    payload: dict[str, tuple[bytes, bool]] = {
        "bindings/host_runtime.mjs": (bindings_bytes, False),
        "node.exe": (node_bytes, True),
        "runtimes/agent-js/entry.mjs": (entry_bytes, False),
        "runtimes/agent-js/package-lock.json": (lock_bytes, False),
        "runtimes/agent-js/node_modules/demo-pkg/package.json": (pkg_json_bytes, False),
    }
    if top_license_text is not None:
        payload["runtimes/agent-js/node_modules/demo-pkg/LICENSE"] = (top_license_text.encode("utf-8"), False)

    files_meta = []
    for p in sorted(payload.keys()):
        raw, exe = payload[p]
        h = sha256(raw).hexdigest()
        if tamper_manifest_hash and p == "runtimes/agent-js/entry.mjs":
            h = "0" * 64
        files_meta.append({"bytes": len(raw), "executable": exe, "path": p, "sha256": h})

    manifest = {
        "assetId": "aboard.agent.runtime-assets",
        "bindings": "bindings/host_runtime.mjs",
        "dependencyLock": {"path": "runtimes/agent-js/package-lock.json", "sha256": sha256(lock_bytes).hexdigest()},
        "entry": "runtimes/agent-js/entry.mjs",
        "files": files_meta,
        "node": {"path": "node.exe", "sha256": sha256(node_bytes).hexdigest(), "version": "24.22.1"},
        "platform": "windows-amd64",
        "schemaVersion": 1,
        "source": {"archiveSha256": "a" * 64, "id": "synthetic.test"},
        "version": "1.0.0",
    }
    manifest_bytes = (json.dumps(manifest, sort_keys=True, separators=(",", ":")) + "\n").encode("utf-8")
    zip_path = dest_dir / "closure.zip"
    with ZipFile(zip_path, "w", compression=ZIP_STORED) as zf:
        zi = ZipInfo("manifest.json", date_time=(1980, 1, 1, 0, 0, 0))
        zf.writestr(zi, manifest_bytes)
        for p in sorted(payload.keys()):
            zi = ZipInfo(p, date_time=(1980, 1, 1, 0, 0, 0))
            zf.writestr(zi, payload[p][0])

    pin_sha = "f" * 64 if tamper_pin_hash else sha256(zip_path.read_bytes()).hexdigest()
    pin_path = dest_dir / "pin.json"
    pin_path.write_text(json.dumps({
        "archiveSha256": pin_sha,
        "assetId": "aboard.agent.runtime-assets",
        "manifestSha256": sha256(manifest_bytes).hexdigest(),
        "platform": "windows-amd64",
        "schemaVersion": 1,
        "version": "1.0.0",
    }), encoding="utf-8")
    return zip_path, pin_path


class AG001LicenseAuditTests(unittest.TestCase):
    def test_spdx_expression_classification(self) -> None:
        for expr in ("MIT", "Apache-2.0", "BSD-3-Clause", "0BSD", "Unlicense", "(MIT OR Apache-2.0)", "MIT AND Apache-2.0"):
            _, cat = audit.classify_spdx_expression(expr)
            self.assertEqual(cat, "permissive", expr)
        for expr in ("GPL-3.0-only", "AGPL-3.0-or-later", "LGPL-2.1", "SSPL-1.0", "Commons-Clause", "MIT AND GPL-3.0-only"):
            _, cat = audit.classify_spdx_expression(expr)
            self.assertEqual(cat, "restrictive", expr)
        self.assertEqual(audit.classify_spdx_expression(None)[1], "missing")
        self.assertEqual(audit.classify_spdx_expression("")[1], "missing")
        self.assertEqual(audit.classify_spdx_expression("UNLICENSED")[1], "unknown")

    def test_negative_gpl_package_fails_clearance(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            zp, pp = make_synthetic_closure(Path(td), pkg_license="GPL-3.0-only")
            res = audit.audit_pi_asset_zip(zp, pp)
            self.assertFalse(res["allPermissive"])
            self.assertEqual(res["restrictiveOrMissingCount"], 1)
            self.assertEqual(res["restrictiveOrMissingPackages"][0]["category"], "restrictive")

    def test_negative_gpl_license_file_contradicting_mit_metadata_fails(self) -> None:
        gpl_text = "GNU GENERAL PUBLIC LICENSE Version 3, 29 June 2007\nEveryone is permitted to copy and distribute verbatim copies of this license document."
        with tempfile.TemporaryDirectory() as td:
            zp, pp = make_synthetic_closure(Path(td), pkg_license="MIT", top_license_text=gpl_text)
            res = audit.audit_pi_asset_zip(zp, pp)
            self.assertFalse(res["allPermissive"])
            self.assertEqual(res["restrictiveOrMissingCount"], 1)

    def test_negative_missing_license_fails_clearance(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            zp, pp = make_synthetic_closure(Path(td), pkg_license=None)
            res = audit.audit_pi_asset_zip(zp, pp)
            self.assertFalse(res["allPermissive"])
            self.assertEqual(res["restrictiveOrMissingPackages"][0]["category"], "missing")

    def test_negative_tampered_payload_or_pin_hash_raises(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            (root / "m").mkdir()
            zp1, pp1 = make_synthetic_closure(root / "m", tamper_manifest_hash=True)
            with self.assertRaises(audit.AuditError):
                audit.audit_pi_asset_zip(zp1, pp1)

            (root / "p").mkdir()
            zp2, pp2 = make_synthetic_closure(root / "p", tamper_pin_hash=True)
            with self.assertRaises(audit.AuditError):
                audit.audit_pi_asset_zip(zp2, pp2)

    def test_b1_repo_static_audit_zero_restrictive(self) -> None:
        res = audit.audit_b1_plugins_repo(REPO_ROOT, go_bin=None)
        expected_plugins = audit.pc.discover_plugins(REPO_ROOT)
        self.assertTrue(res["rootLicenseApache2"])
        self.assertTrue(res["b1Cleared"])
        self.assertEqual(res["restrictiveViolationCount"], 0)
        self.assertGreaterEqual(len(expected_plugins), 20)
        self.assertEqual(res["auditedPluginCount"], len(expected_plugins))

    def test_candidate_clearance_zip_deterministic_and_preserves_original_bytes(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            zp, pp = make_synthetic_closure(root, pkg_license="MIT")
            notices = b"Third-Party Notices\n"
            node_lic = b"The MIT License\nPermission is hereby granted, free of charge...\n"
            c1 = root / "cand1.zip"
            c2 = root / "cand2.zip"
            m1 = audit.build_candidate_clearance_zip(zp, c1, notices_bytes=notices, node_license_bytes=node_lic)
            m2 = audit.build_candidate_clearance_zip(zp, c2, notices_bytes=notices, node_license_bytes=node_lic)
            self.assertEqual(m1["archiveSha256"], m2["archiveSha256"])
            self.assertEqual(m1["manifestSha256"], m2["manifestSha256"])
            re_audit = audit.audit_pi_asset_zip(c1, Path(m1["pinPath"]))
            self.assertTrue(re_audit["pinVerified"])
            self.assertTrue(re_audit["allPermissive"])
            self.assertTrue(re_audit["hasNodeLicense"])
            self.assertTrue(re_audit["hasThirdPartyNotices"])
            with ZipFile(zp, "r") as orig_zf, ZipFile(c1, "r") as cand_zf:
                for name in orig_zf.namelist():
                    if name == "manifest.json":
                        continue
                    self.assertEqual(orig_zf.read(name), cand_zf.read(name))


if __name__ == "__main__":
    unittest.main()
