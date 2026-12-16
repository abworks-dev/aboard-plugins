"""Reproduce the standalone Xianyu catalog without a Host checkout."""
import argparse
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import zipfile

import build

SDK = 'v0.8.0'
MODULE = Path('versions/xianyu-1.1')
RELEASE = '1.1.0'
LOCK = 'automation.lock.json'


def package(output, initialize):
    def verify(out):
        build.verify(out, business=True)
        archive, = out.glob('*.zip')
        with zipfile.ZipFile(archive) as z:
            descriptor = json.loads(z.read('manifest.json'))
        manifest = descriptor['manifest']
        spec = manifest['extensions']['business']
        build.require(descriptor['sdk'] == SDK and manifest['package']['version'] == RELEASE and
                      [t['id'] for t in spec['tables']] == ['categories', 'products', 'inventory'] and
                      [p['kind'] for p in spec['pages']] == ['list','list','list','board','chart'] + (['dashboard'] if RELEASE == '1.1.0' else []), 'unexpected declaration')
    build.build(output, initialize, project=build.ROOT / MODULE, version=SDK, validate=verify)


def reproduce(output):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        shutil.copytree(build.ROOT / MODULE, root / MODULE)
        for name in (LOCK, f'deps/pluginsdk-{SDK}.zip', 'scripts/build.py',
                     'scripts/check_package.py', 'scripts/build_business.py'):
            (root / name).parent.mkdir(exist_ok=True)
            shutil.copyfile(build.ROOT / name, root / name)
        subprocess.run([sys.executable, '-B', 'scripts/build_business.py', '--out', 'candidate', *(['--legacy'] if RELEASE == '1.0.0' else [])], cwd=root, check=True)
        def contents(folder):
            return {p.relative_to(folder): p.read_bytes() for p in folder.rglob('*') if p.is_file()}
        build.require(contents(output) == contents(root / 'candidate'), 'independent build differs')
        print('catalog reproduced without adjacent repositories')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path)
    parser.add_argument('--legacy', action='store_true', help='rebuild 1.0.0')
    parser.add_argument('--initialize-sums', action='store_true')
    parser.add_argument('--verify-clean', action='store_true')
    args = parser.parse_args()
    if args.legacy:
        SDK, MODULE, RELEASE, LOCK = 'v0.7.0', Path('business/xianyu'), '1.0.0', 'business.lock.json'
    target = (args.out or build.ROOT / 'delivery/xianyu' / RELEASE).resolve()
    build.require(not target.exists(), 'use a fresh output directory')
    package(target, args.initialize_sums)
    if args.verify_clean:
        reproduce(target)
