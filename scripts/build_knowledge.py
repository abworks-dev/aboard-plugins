"""Build and independently reproduce the complete Windows knowledge application."""
import argparse
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import build

SDK = 'v0.4.0'
MODULE = Path('versions/sag-wiki-1.1')


def reproduce(output, module, sdk, legacy):
    with tempfile.TemporaryDirectory() as temp:
        clean = Path(temp)
        shutil.copytree(build.ROOT / module, clean / module)
        (clean / 'scripts').mkdir()
        (clean / 'deps').mkdir()
        for name in ('knowledge.lock.json' if legacy else 'frontend.lock.json', f'deps/pluginsdk-{sdk}.zip', 'scripts/build.py',
                     'scripts/check_package.py', 'scripts/build_knowledge.py'):
            shutil.copyfile(build.ROOT / name, clean / name)
        subprocess.run([sys.executable, '-B', 'scripts/build_knowledge.py', '--out', 'candidate', *(['--v1'] if legacy else [])],
                       cwd=clean, check=True)
        def contents(folder):
            return {p.name: p.read_bytes() for p in folder.iterdir()}
        build.require(contents(output) == contents(clean / 'candidate'), 'clean build differs')
        print('independent build matched ZIP and checksum')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path)
    parser.add_argument('--v1', action='store_true', help='reproduce the original 1.0.0 application')
    parser.add_argument('--verify-clean', action='store_true')
    parser.add_argument('--initialize-sums', action='store_true')
    args = parser.parse_args()
    module, sdk, release = (Path('knowledge/sag-wiki'), 'v0.3.0', '1.0.0') if args.v1 else (MODULE, SDK, '1.1.0')
    out = (args.out or build.ROOT / f'delivery/sag-wiki-{release}').resolve()
    build.build(out, args.initialize_sums, project=build.ROOT / module, version=sdk,
                validate=lambda path: build.verify(path, frontend=not args.v1))
    if args.verify_clean:
        reproduce(out, module, sdk, args.v1)
