"""Create a self-contained local starter from the tested outline project."""
import hashlib
from pathlib import Path
import sys
import zipfile

ROOT = Path(__file__).resolve().parents[1]

# No .git, caches, installation state, workflow credentials, build outputs or logs.
INPUTS = ('examples/outline/go.mod', 'examples/outline/go.sum',
          'examples/outline/retrieval.go', 'examples/outline/retrieval_test.go',
          'examples/outline/cmd/worker/main.go', 'examples/outline/cmd/pack/main.go',
          'deps/pluginsdk-v0.1.0.zip', 'sdk.lock.json', 'scripts/build.py',
          'scripts/check_package.py', 'scripts/verify_clean.py', 'SECURITY.md',
          '.gitignore', '.gitattributes')


def main():
    if len(sys.argv) != 2:
        raise SystemExit('starter.py <new-zip>')
    dest = Path(sys.argv[1])
    with zipfile.ZipFile(dest, 'x') as z:
        for name in sorted(INPUTS):
            source = ROOT / name
            if source.resolve() != source or not source.is_file():
                raise ValueError('invalid input ' + name)
            z.writestr(zipfile.ZipInfo(name), source.read_bytes())
        z.writestr(zipfile.ZipInfo('README.md'), (ROOT / 'docs/starter.md').read_bytes().replace(b'../SECURITY.md', b'SECURITY.md'))
    print(dest.name, hashlib.sha256(dest.read_bytes()).hexdigest())


if __name__ == '__main__':
    main()
