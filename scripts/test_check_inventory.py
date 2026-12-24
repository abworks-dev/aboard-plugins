"""Negative checks for the read-only inventory. No executable inputs needed."""
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import check_inventory as audit


class InventoryTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.index = self.root / 'market.json'
        self.items = [dict(id=f'example.plugin{i}', version='1.0.0') for i in range(8)]
        self.sums = b'0000  example.plugin0-1.0.0-windows-amd64.zip\n'

    def check_error(self, reason):
        self.index.write_text(json.dumps(dict(version=1, kind='plugins', items=self.items)), encoding='utf-8')
        with patch.object(audit, 'RELEASE_SUM', audit.digest(self.sums)):
            with self.assertRaisesRegex(ValueError, reason):
                audit.inventory(self.root, self.sums)

    def test_unknown_release(self):
        with self.assertRaisesRegex(ValueError, 'unexpected release'):
            audit.inventory(self.root, self.sums)

    def test_duplicate_identity(self):
        self.items[-1] = self.items[0]
        self.check_error('unique market identities')

    def test_unknown_contribution(self):
        with self.assertRaisesRegex(ValueError, 'unsupported legacy contribution'):
            audit.check_legacy_contributions([dict(kind='page', slot='console', renderer='arbitrary')])

    def test_missing_artifact(self):
        self.check_error('missing artifact')

    def test_changed_archive_rejected_before_open(self):
        directory = self.root / 'delivery'
        directory.mkdir()
        (directory / 'example.plugin0-1.0.0-windows-amd64.zip').write_bytes(b'untrusted')
        self.check_error('changed release')


if __name__ == '__main__':
    unittest.main()
