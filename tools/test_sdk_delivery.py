"""Offline guards for the SDKs actually consumed by this source candidate."""

import base64
import hashlib
import io
import json
import re
import unittest
import zipfile
from pathlib import Path

from tools import plugin_ctl as ctl

ROOT = Path(__file__).resolve().parents[1]


def hash1(entries):
    """Go dirhash.Hash1 hashes sorted archive paths, including the module prefix."""
    total = hashlib.sha256()
    for path, content in sorted(entries.items()):
        total.update(f"{hashlib.sha256(content).hexdigest()}  {path}\n".encode("utf-8"))
    return "h1:" + base64.b64encode(total.digest()).decode("ascii")


def expected_sums(lock):
    module, version = lock["module"], lock["version"]
    with zipfile.ZipFile(io.BytesIO(lock["bytes"])) as archive:
        entries = {name: archive.read(name) for name in archive.namelist()}
    mod = entries[f"{module}@{version}/go.mod"]
    return [f"{module} {version} {hash1(entries)}",
            f"{module} {version}/go.mod {hash1({'go.mod': mod})}"]


class SDKDeliveryTest(unittest.TestCase):
    def test_current_space_and_application_display_terms(self):
        # Display copy changes independently of historic CHANGELOG files,
        # wire names, and the frozen definition bytes of imported templates.
        names = ["market.json", "templates/workspaces/index.json"]
        names += [p.relative_to(ROOT).as_posix() for p in (ROOT / "plugins/builder").glob("*/*.go")
                  if not p.name.endswith("_test.go")]
        for name in names:
            with self.subTest(file=name):
                text = (ROOT / name).read_text(encoding="utf-8")
                found = re.search(r"工作区|业务页面|业务应用|业务工作台", text)
                if found:
                    self.fail(f"{name} still displays {found.group(0)}")

    def test_author_examples_use_the_exact_platform_lock(self):
        platform = ctl.load_sdk_locks(ROOT)["platform"]
        starter_dir = ROOT / "templates/plugin-starter"
        starter_mod = (starter_dir / "go.mod").read_text(encoding="utf-8")
        match = re.search(r"github\.com/abworks-dev/aboard-host/pluginsdk/v2\s+(v\S+)", starter_mod)
        self.assertIsNotNone(match)
        ver = match.group(1)
        self.assertIn(ver, ctl.ALLOWED_PLATFORM_SDKS)
        archive_path = ROOT / f"sdk/pluginsdk-{ver}.zip"
        self.assertTrue(archive_path.is_file(), f"missing retained platform SDK archive {archive_path.name}")
        digest = hashlib.sha256(archive_path.read_bytes()).hexdigest()
        starter = (starter_dir / "README.md").read_text(encoding="utf-8")
        self.assertIn(f'v = "{ver}"', starter)
        self.assertIn(archive_path.name, starter)
        self.assertIn(f'hexdigest() != "{digest}"', starter)
        self.assertIn(platform["version"], ctl.ALLOWED_PLATFORM_SDKS)

    def test_source_catalog_documents_all_current_plugin_versions(self):
        catalog = json.loads((ROOT / "market.json").read_bytes())
        readme = (ROOT / "README.md").read_text(encoding="utf-8")
        rows = re.findall(r"^\| [^|]+ \| `(aboard\.[a-z0-9.-]+)` \| `([0-9.]+)` \|", readme, re.M)
        self.assertCountEqual(rows, [(p["id"], p["version"]) for p in catalog["items"]])
        self.assertIn(f'{len(rows)} 个插件', readme)
        self.assertIn(f'{sum(len(p["platforms"]) for p in catalog["items"])} 个安装包', readme)

    def test_active_archives_carry_module_license_and_notice(self):
        locks = ctl.load_sdk_locks(ROOT)
        self.assertEqual(
            set(locks),
            {"platform", "agent", "knowledge", "notification", "builder", "workflow-provider", "knowledge-provider", "connector"},
        )
        for name, lock in locks.items():
            with self.subTest(name=name):
                prefix = f"{lock['module']}@{lock['version']}/"
                with zipfile.ZipFile(io.BytesIO(lock["bytes"])) as z:
                    entries = z.namelist()
                    self.assertTrue(all(n.startswith(prefix) for n in entries))
                    self.assertEqual(len(entries), len(set(entries)))
                    for item in ("LICENSE", "NOTICE", "go.mod"):
                        self.assertIn(prefix + item, entries)
                    self.assertIn(b"Apache License", z.read(prefix + "LICENSE"))
                    self.assertIn(b"Version 2.0", z.read(prefix + "LICENSE"))
                    self.assertIn(lock["module"].encode(), z.read(prefix + "NOTICE"))
                    self.assertIn(lock["version"].encode(), z.read(prefix + "NOTICE"))
                    self.assertIn(f"module {lock['module']}\n".encode(), z.read(prefix + "go.mod"))

    def test_official_modules_and_starters_use_exact_archive_versions(self):
        sdk = ctl.load_sdk_locks(ROOT)
        pinned_sums = {k: expected_sums(lock) for k, lock in sdk.items()}
        platform_mod = sdk["platform"]["module"]
        retained_platform_sums: dict[str, list[str]] = {sdk["platform"]["version"]: pinned_sums["platform"]}
        for ver in ctl.ALLOWED_PLATFORM_SDKS:
            zpath = ROOT / f"sdk/pluginsdk-{ver}.zip"
            if ver not in retained_platform_sums and zpath.is_file():
                retained_platform_sums[ver] = expected_sums({
                    "module": platform_mod,
                    "version": ver,
                    "bytes": zpath.read_bytes(),
                })
        targets = [p.parent for p in (ROOT / "plugins").glob("*/*/go.mod")]
        targets += [ROOT / "templates" / "plugin-starter"]
        self.assertGreater(len(targets), 2)
        for folder in targets:
            with self.subTest(author=folder.relative_to(ROOT).as_posix()):
                meta = folder / "plugin.meta.json"
                descriptor = json.loads(meta.read_bytes()) if meta.exists() else {}
                keys = descriptor.get("build", {}).get("sdks", ["platform"])
                if meta.exists():
                    compat_ver = descriptor["compatibility"]["platformSdk"]
                    self.assertIn(compat_ver, ctl.ALLOWED_PLATFORM_SDKS)
                    if "knowledge-provider" in keys:
                        self.assertEqual(compat_ver, sdk["platform"]["version"])
                mod = (folder / "go.mod").read_text(encoding="utf-8")
                declared = re.findall(r"(github\.com/abworks-dev/aboard-host/pluginsdk/\S+)\s+(v\S+)", mod)
                expected_declared = []
                expected_sum_lines = []
                for k in keys:
                    if k == "platform":
                        plat_ver = dict(declared).get(platform_mod, sdk["platform"]["version"])
                        self.assertIn(plat_ver, retained_platform_sums, f"missing sdk/pluginsdk-{plat_ver}.zip")
                        expected_declared.append((platform_mod, plat_ver))
                        expected_sum_lines.extend(retained_platform_sums[plat_ver])
                    else:
                        expected_declared.append((sdk[k]["module"], sdk[k]["version"]))
                        expected_sum_lines.extend(pinned_sums[k])
                self.assertCountEqual(declared, expected_declared)
                sums = (folder / "go.sum").read_text(encoding="utf-8").splitlines()
                self.assertCountEqual(
                    [line for line in sums if line.startswith("github.com/abworks-dev/aboard-host/pluginsdk/")],
                    expected_sum_lines,
                )

