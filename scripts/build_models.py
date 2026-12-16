"""Offline two-version example for record retention and declarative extensions."""
import argparse
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import zipfile

import build

SDK = 'v0.6.0'
MODULE = Path('versions/glossary-model')


def package(release, output, initialize):
    def verify(out):
        build.verify(out)
        archive, = out.glob('*.zip')
        with zipfile.ZipFile(archive) as z:
            descriptor = json.loads(z.read('manifest.json'))
        manifest = descriptor['manifest']
        build.require(descriptor['sdk'] == SDK and manifest['package']['version'] == release and
                      manifest['extensions']['model']['layout'] == ('cards' if release == '2.0.0' else 'table') and
                      manifest['extensions']['node'] == 'search' and manifest['extensions']['scope'] == 'both' and
                      manifest['extensions']['tool'] == 'none', 'unexpected declaration')
    build.build(output, initialize, project=build.ROOT / MODULE, version=SDK, validate=verify,
                flags_for=lambda: f'-X github.com/abworks-dev/aboard-plugins/versions/glossary-model.Release={release}')


def reproduce(output):
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        shutil.copytree(build.ROOT / MODULE, root / MODULE)
        for name in ('models.lock.json', f'deps/pluginsdk-{SDK}.zip', 'scripts/build.py',
                     'scripts/check_package.py', 'scripts/build_models.py'):
            (root / name).parent.mkdir(exist_ok=True)
            shutil.copyfile(build.ROOT / name, root / name)
        subprocess.run([sys.executable, '-B', 'scripts/build_models.py', '--out', 'candidate'], cwd=root, check=True)
        def contents(folder):
            return {p.relative_to(folder): p.read_bytes() for p in folder.rglob('*') if p.is_file()}
        build.require(contents(output) == contents(root / 'candidate'), 'independent build differs')
        print('both versions reproduced without adjacent repositories')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, default=build.ROOT / 'delivery/glossary-model')
    parser.add_argument('--initialize-sums', action='store_true')
    parser.add_argument('--verify-clean', action='store_true')
    args = parser.parse_args()
    target = args.out.resolve()
    build.require(not target.exists(), 'use a fresh output directory')
    package('2.0.0', target / '2.0.0', args.initialize_sums)
    package('2.1.0', target / '2.1.0', False)
    if args.verify_clean:
        reproduce(target)
