"""Exercise the locked build in an isolated source copy, including negative inputs."""
import hashlib
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]


def build(root, reject=None):
    run = subprocess.run([sys.executable, '-B', 'scripts/build.py'], cwd=root,
                         stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if reject:
        if run.returncode == 0 or reject not in run.stdout or (root / 'dist').exists():
            raise RuntimeError('failed to reject invalid inputs')
        print('rejected', reject.decode())
    elif run.returncode:
        sys.stdout.buffer.write(run.stdout)
        raise SystemExit(run.returncode)


def main():
    stage = ROOT / '.data'
    stage.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=stage) as temp:
        root = Path(temp) / 'author'
        for folder in ['scripts', 'examples', 'deps']:
            shutil.copytree(ROOT / folder, root / folder)
        shutil.copyfile(ROOT / 'sdk.lock.json', root / 'sdk.lock.json')
        archive = root / 'deps/pluginsdk-v0.1.0.zip'
        original = archive.read_bytes()
        archive.write_bytes(original + b'!')
        build(root, b'SDK ZIP digest mismatch')
        archive.write_bytes(original)
        mod = root / 'examples/outline/go.mod'
        data = mod.read_bytes()
        mod.write_bytes(data + b'\nreplace github.com/abworks-dev/aboard-host/pluginsdk => ../private\n')
        build(root, b'local dependency override')
        mod.write_bytes(data)
        build(root)
        for file in (root / 'dist').iterdir():
            if file.read_bytes() != (ROOT / 'dist' / file.name).read_bytes():
                raise ValueError('different clean build')
            print('clean build', file.name, hashlib.sha256(file.read_bytes()).hexdigest())


if __name__ == '__main__':
    main()
