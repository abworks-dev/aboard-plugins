"""Check asset reproducibility and integrity failures with synthetic bytes."""

from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from zipfile import ZipFile

from build_assets import (BINDINGS, DEPENDENCIES, DEPENDENCY_LOCK, ENTRY, PACKAGE, archive_name, build,
                          known_digest, materialize, verify)


class AssetBuildTest(unittest.TestCase):
    def setUp(self):
        self.directory = TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.root = Path(self.directory.name)
        self.source = self.root / 'synthetic.zip'
        self.platform = 'windows-amd64'

    def create_source(self, extra=()):
        image = bytearray(64)
        image[0:2] = b'MZ'
        image[60:64] = (64).to_bytes(4, 'little')
        image.extend(b'PE\x00\x00\x64\x86')
        with ZipFile(self.source, 'w') as archive:
            archive.writestr('node.exe', image)
            for path in (ENTRY, BINDINGS, PACKAGE, DEPENDENCY_LOCK):
                archive.writestr(path, '{}')
            for name in ('@cordisjs/core', '@earendil-works/pi-agent-core', '@earendil-works/pi-ai',
                         '@earendil-works/pi-schema'):
                archive.writestr(f'{DEPENDENCIES}{name}/package.json', '{}')
            for path in extra:
                archive.writestr(path, '{}')
        return {'schemaVersion': 1, 'sourceId': 'synthetic.author-check', 'platform': self.platform,
                'archiveSha256': known_digest(self.source), 'nodeVersion': '24.22.1'}

    def test_reproducible_and_pinned(self):
        lock = self.create_source()
        first = self.root / 'first'
        second = self.root / 'second'
        pin = build(self.source, lock, first)
        self.assertEqual(pin, build(self.source, lock, second))
        archive = first / archive_name(self.platform)
        self.assertEqual(archive.read_bytes(), (second / archive.name).read_bytes())
        self.assertEqual((first / 'manifest.json').read_bytes(), (second / 'manifest.json').read_bytes())
        self.assertEqual([file['path'] for file in verify(archive, pin)['files'] if file['executable']], ['node.exe'])
        with self.assertRaisesRegex(ValueError, 'already exists'):
            build(self.source, lock, first)
        with self.assertRaisesRegex(ValueError, 'manifest digest mismatch'):
            verify(archive, pin | {'manifestSha256': '0' * 64})
        with archive.open('ab') as file:
            file.write(b'synthetic drift')
        with self.assertRaisesRegex(ValueError, 'archive digest mismatch'):
            verify(archive, pin)

    def test_wrapped_export_digest(self):
        lock = self.create_source()
        with self.assertRaisesRegex(ValueError, 'Host export digest mismatch'):
            build(self.source, lock | {'archiveSha256': '0' * 64}, self.root / 'out')
        self.assertFalse((self.root / 'out').exists())

    def test_materialize_verified_assets(self):
        lock = self.create_source()
        built = self.root / 'built'
        pin = build(self.source, lock, built)
        archive = built / archive_name(self.platform)
        out = self.root / 'product'
        with self.assertRaisesRegex(ValueError, 'archive digest mismatch'):
            materialize(archive, pin | {'archiveSha256': '0' * 64}, out)
        self.assertFalse(out.exists())
        materialize(archive, pin, out)
        with self.assertRaisesRegex(ValueError, 'already exists'):
            materialize(archive, pin, out)
        self.assertEqual((out / 'manifest.json').read_bytes(), (built / 'manifest.json').read_bytes())
        self.assertEqual((out / 'pin.json').read_bytes(), (built / 'pin.json').read_bytes())
        manifest = verify(archive, pin)
        self.assertEqual({file['path']: file['sha256'] for file in manifest['files']}, {
            path.relative_to(out).as_posix(): known_digest(path) for path in out.rglob('*')
            if path.is_file() and path not in (out / 'manifest.json', out / 'pin.json')
        })

    def test_rejects_portable_path_collision(self):
        lock = self.create_source((ENTRY.upper(),))
        with self.assertRaises(ValueError):
            build(self.source, lock, self.root / 'out')
        lock = self.create_source(('runtimes/agent-js/ENTRY.MJS',))
        with self.assertRaisesRegex(ValueError, 'conflicting asset path'):
            build(self.source, lock, self.root / 'out')

    def test_rejects_traversal(self):
        lock = self.create_source(('runtimes/agent-js/../outside',))
        with self.assertRaisesRegex(ValueError, 'invalid portable asset path'):
            build(self.source, lock, self.root / 'out')


if __name__ == '__main__':
    unittest.main()
