"""Build the independent paragraph retriever in isolation, using the pinned SDK."""
import argparse
import hashlib
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

import build

ROOT = Path(__file__).resolve().parents[1]
MODULE = Path('knowledge/passages')


def verify_clean(output):
    # Do not give the clean process access to the example or a populated module cache.
    with tempfile.TemporaryDirectory() as directory:
        clean = Path(directory)
        for folder in ['scripts', 'deps', MODULE]:
            shutil.copytree(ROOT / folder, clean / folder)
        shutil.copyfile(ROOT / 'sdk.lock.json', clean / 'sdk.lock.json')
        subprocess.run([sys.executable, '-B', 'scripts/build_passages.py', '--out', 'candidate'], cwd=clean, check=True)
        candidate = clean / 'candidate'
        names = {f.name for f in output.iterdir()}
        if not names or names != {f.name for f in candidate.iterdir()}:
            raise ValueError('changed delivery contents')
        for name in sorted(names):
            raw = (output / name).read_bytes()
            if raw != (candidate / name).read_bytes():
                raise ValueError('independent rebuild differs')
            print('clean build', name, hashlib.sha256(raw).hexdigest())


if __name__ == '__main__':
    args = argparse.ArgumentParser(description=__doc__)
    args.add_argument('--out', type=Path, default=ROOT / 'delivery/passages-1.0.0')
    args.add_argument('--verify-clean', action='store_true')
    options = args.parse_args()
    out = options.out.resolve()
    build.DEMO = ROOT / MODULE
    build.build(out, False)
    if options.verify_clean:
        verify_clean(out)
