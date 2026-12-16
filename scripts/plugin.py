"""Offline Windows amd64 author tools for a trusted Aboard computation project."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time
import zipfile

from build import ROOT, build, require, proxy
from check_package import frame

PROJECT = ROOT / 'examples/calc'
MODULE = 'github.com/abworks-dev/aboard-plugins/examples/calc'
SDK = 'v0.2.0'
IDENTITY = re.compile(r'[a-z][a-z0-9]*(?:[.-][a-z0-9]+)+')
VERSION = re.compile(r'(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}')


def inputs():
    require(PROJECT.resolve() == PROJECT, 'linked project')
    for p in sorted(PROJECT.rglob('*')):
        require(p.resolve() == p, 'linked project input')
        if p.is_file():
            require(p.suffix == '.go' or p.name in ('LICENSE', 'go.mod', 'go.sum'), 'unexpected project input')
            yield p


def digest():
    h = hashlib.sha256()
    for p in inputs():
        h.update(p.relative_to(PROJECT).as_posix().encode() + b'\0')
        h.update(hashlib.sha256(p.read_bytes().replace(b'\r\n', b'\n')).digest())
    return h.hexdigest()


def starter():
    for name in ['scripts/plugin.py', 'scripts/build.py', 'scripts/check_package.py', 'compute.lock.json',
                 'deps/pluginsdk-v0.2.0.zip', 'docs/compute.md', '.gitattributes', '.gitignore']:
        p = ROOT / name
        require(p.resolve() == p, 'linked starter input')
        yield p
    yield from inputs()


def create(dest, identity=None):
    require(not dest.exists() and not dest.is_symlink(), 'use a new directory')
    if identity:
        require(IDENTITY.fullmatch(identity) and len(identity) <= 72 and not identity.startswith('local.'), 'invalid identity')
    files = list(starter())
    dest.mkdir(parents=True)
    for p in files:
        target = dest / p.relative_to(ROOT)
        target.parent.mkdir(parents=True, exist_ok=True)
        data = p.read_bytes()
        if identity and p.name == 'plugin.go':
            data, n = re.subn(rb'const PackageID = "[a-z0-9.-]+"', f'const PackageID = "{identity}"'.encode(), data)
            require(n == 1, 'missing package identity')
            data = data.replace(b'Publisher: "Aboard"', b'Publisher: "Local author"')
        target.write_bytes(data)


def smoke(out):
    package, = out.glob('*.zip')
    pin = hashlib.sha256(package.read_bytes()).hexdigest()
    require(package.with_suffix('.zip.sha256').read_bytes() == f'{pin}  {package.name}\n'.encode(), 'archive digest')
    with zipfile.ZipFile(package) as z:
        require(z.namelist() == ['manifest.json', 'compute.exe'], 'archive entries')
        desc = json.loads(z.read('manifest.json'))
        image = z.read('compute.exe')
    m = desc['manifest']
    require(desc['sdk'] == SDK and desc['protocol'] == 'aboard.compute/1' and m['contract'] == 'math.expression.v1'
            and m['package']['artifactDigest'] == digest() and hashlib.sha256(image).hexdigest() == desc['imageSha256'], 'descriptor')
    hello = dict(protocol=desc['protocol'], id='c' * 32, provider=m['provider'], package=m['package']['packageId'], version=m['package']['version'])
    # Only exercise the binary just built from the local project. External archives
    # go exclusively through the separately trusted native receiver.
    with tempfile.TemporaryDirectory(dir=out.parent) as td:
        exe = Path(td) / 'compute.exe'
        exe.write_bytes(image)
        request = dict(id=hello['id'], input=dict(expression='0.1+0.2', places=3))
        result = dict(id=hello['id'], result=dict(exact='3/10', decimal='0.3', rounded=False, code='ok'))
        run = subprocess.run([exe], input=frame(hello) + frame(request), cwd=td, timeout=10,
                             env={'SystemRoot': os.environ['SystemRoot'], 'GOMAXPROCS': '1'}, capture_output=True)
        require(run.returncode == 0 and run.stdout == frame(hello) + frame(result), 'protocol or result mismatch')
    print('verified', package.name, pin)


def candidate(out, version, mode='pack', initialize=False):
    require(VERSION.fullmatch(version) and len(version) <= 80, 'invalid version')
    def flags():
        return f'-X {MODULE}.SourceDigest={digest()} -X {MODULE}.Version={version}'
    build(out, initialize, project=PROJECT, version=SDK, validate=smoke, mode=mode, flags_for=flags)


def verify_clean(version):
    with tempfile.TemporaryDirectory() as td:
        clean = Path(td) / 'author'
        create(clean)
        first = Path(td) / 'first'
        candidate(first, version)
        def run(*args):
            return subprocess.run([sys.executable, '-B', 'scripts/plugin.py', *args], cwd=clean, timeout=300)
        require(run('pack', '--version', version, '--out', 'second').returncode == 0, 'clean build failed')
        def contents(directory):
            return {p.name: p.read_bytes() for p in directory.iterdir()}
        require(contents(first) == contents(clean / 'second'), 'archive drift')
        archive = clean / 'deps/pluginsdk-v0.2.0.zip'
        original = archive.read_bytes()
        archive.write_bytes(original + b'x')
        require(run('check').returncode != 0, 'corrupt SDK accepted')
        archive.write_bytes(original)
        with (clean / 'examples/calc/go.mod').open('a') as f:
            f.write('\nreplace github.com/abworks-dev/aboard-host/pluginsdk => ../outside\n')
        require(run('check').returncode != 0, 'override accepted')
        print('independent byte comparison, SDK and replacement refusals passed')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='cmd', required=True)
    new = commands.add_parser('new'); new.add_argument('directory', type=Path); new.add_argument('identity')
    commands.add_parser('doctor'); commands.add_parser('logs')
    commands.add_parser('report').add_argument('output', type=Path)
    commands.add_parser('starter').add_argument('zip', type=Path)
    for name in ['check', 'test', 'pack', 'verify-clean', 'dev']:
        p = commands.add_parser(name)
        p.add_argument('--version', default='1.0.0')
        if name == 'pack':
            p.add_argument('--out', type=Path, required=True)
            p.add_argument('--initialize-sums', action='store_true')
    for name in ['inspect', 'try']:
        p = commands.add_parser(name)
        p.add_argument('archive', type=Path); p.add_argument('sha256')
        p.add_argument('--receiver', type=Path, required=True)
        if name == 'try':
            p.add_argument('expression'); p.add_argument('--places', type=int, default=10)
    args = parser.parse_args()
    if args.cmd == 'new':
        create(args.directory, args.identity)
    elif args.cmd == 'doctor':
        with tempfile.TemporaryDirectory() as td:
            proxy(Path(td), SDK)
        require(sys.platform == 'win32' and sys.version_info >= (3, 11), 'requires Windows and Python >= 3.11')
        require(subprocess.check_output(['go', 'version']).split()[2:] == [b'go1.27.3', b'windows/amd64'], 'Go version or architecture')
        print('Go 1.27.3 windows/amd64, Python', sys.version.split()[0], 'project -> SDK -> stdlib', digest())
    elif args.cmd == 'starter':
        args.zip.parent.mkdir(parents=True, exist_ok=True)
        with zipfile.ZipFile(args.zip, 'x') as z:
            for p in starter():
                z.writestr(zipfile.ZipInfo(p.relative_to(ROOT).as_posix()), p.read_bytes())
        print(args.zip.name, hashlib.sha256(args.zip.read_bytes()).hexdigest())
    elif args.cmd == 'verify-clean':
        verify_clean(args.version)
    elif args.cmd in ('inspect', 'try'):
        require(re.fullmatch('[0-9a-f]{64}', args.sha256), 'trusted digest required')
        trial = args.cmd == 'try'
        body = json.dumps(dict(expression=args.expression, places=args.places)).encode() if trial else b''
        subprocess.run([args.receiver.resolve(strict=True), 'try-compute' if trial else 'inspect',
                        args.archive.resolve(strict=True), args.sha256], input=body, check=True, timeout=20)
    elif args.cmd == 'dev':
        last = None
        try:
            while True:
                try:
                    current = digest()
                    if current != last:
                        last = current
                        candidate(ROOT / 'delivery' / f'candidate-{time.time_ns()}', args.version)
                except (ValueError, OSError, subprocess.CalledProcessError):
                    print('candidate failed, waiting for an input change', file=sys.stderr)
                time.sleep(1)
        except KeyboardInterrupt:
            return
    elif args.cmd == 'report':
        from collections import deque
        source = digest()
        checks = {}
        for cmd in ('doctor', 'check', 'test'):
            run = subprocess.run([sys.executable, '-B', 'scripts/plugin.py', cmd], cwd=ROOT, timeout=300)
            checks[cmd] = run.returncode == 0
        require(source == digest(), 'project changed during checks')
        events = []
        with LOG.open(encoding='utf8') as f:
            for line in deque(f, 20):
                event = json.loads(line)
                if event['command'] in ('doctor','check','test','dev','pack','try','inspect','starter','new','verify-clean') and event['status'] in ('passed','failed'):
                    events.append(dict(command=event['command'], status=event['status'], time=int(event['time']), durationMs=int(event['durationMs'])))
        with args.output.open('x', encoding='utf8') as f:
            json.dump(dict(format='aboard.compute.report/1', sdk=SDK, protocol='aboard.compute/1',
                           sdkDigest=hashlib.sha256((ROOT / 'deps/pluginsdk-v0.2.0.zip').read_bytes()).hexdigest(),
                           sourceDigest=source, checks=checks, events=events), f, indent=2)
        require(all(checks.values()), 'one or more checks failed')
    elif args.cmd == 'logs':
        if LOG.is_file():
            from collections import deque
            with LOG.open(encoding='utf8') as f:
                for line in deque(f, 20):
                    print(line.rstrip())
    else:
        out = args.out.resolve() if args.cmd == 'pack' else ROOT / '.data/unused-output'
        candidate(out, args.version, args.cmd, getattr(args, 'initialize_sums', False))


LOG = ROOT / '.data/logs/compute/events.jsonl'
if __name__ == '__main__':
    start = time.monotonic()
    status = 'failed'
    try:
        main()
        status = 'passed'
    except (OSError, ValueError, subprocess.SubprocessError, zipfile.BadZipFile) as exc:
        print(str(exc) if isinstance(exc, ValueError) else type(exc).__name__, file=sys.stderr)
        sys.exit(1)
    finally:
        if sys.argv[1:2] and sys.argv[1] in ('doctor','check','test','dev','pack','try','inspect','starter','new','verify-clean'):
            LOG.parent.mkdir(parents=True, exist_ok=True)
            with LOG.open('a', encoding='utf8') as f:
                print(json.dumps(dict(command=sys.argv[1], status=status, time=int(time.time()),
                                      durationMs=int((time.monotonic()-start)*1000))), file=f)
