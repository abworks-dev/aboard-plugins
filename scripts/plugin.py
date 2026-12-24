"""Offline v2 inspection and author trial, plus the historical v1 arithmetic entry."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time
import zipfile

from build import ROOT, build, require, proxy

PROJECT = ROOT / 'examples/calc'
MODULE = 'github.com/abworks-dev/aboard-plugins/examples/calc'
SDK = 'v0.2.0'
IDENTITY = re.compile(r'[a-z][a-z0-9]*(?:[.-][a-z0-9]+)+')
VERSION = re.compile(r'(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}')
HISTORICAL_INPUTS = (
    'cmd/pack/main.go', 'cmd/worker/main.go', 'expr.go', 'go.mod', 'go.sum',
    'LICENSE', 'measure.go', 'measure_test.go', 'plugin.go', 'plugin_test.go',
)


def inputs():
    require(PROJECT.resolve() == PROJECT, 'linked project')
    for name in HISTORICAL_INPUTS:
        p = PROJECT / name
        require(p.resolve() == p and p.is_file(), 'missing or linked historical input')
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


def verify_historical_package(out):
    package, = out.glob('*.zip')
    pin = hashlib.sha256(package.read_bytes()).hexdigest()
    require(package.with_suffix('.zip.sha256').read_bytes() == f'{pin}  {package.name}\n'.encode(), 'archive digest')
    with zipfile.ZipFile(package) as z:
        require(z.namelist() == ['manifest.json', 'compute.exe'], 'archive entries')
        desc = json.loads(z.read('manifest.json'))
        manifest = desc['manifest']
        require(desc['sdk'] == SDK and desc['protocol'] == 'aboard.compute/1'
                and manifest['contract'] == 'math.expression.v1'
                and manifest['package']['artifactDigest'] == digest()
                and hashlib.sha256(z.read('compute.exe')).hexdigest() == desc['imageSha256'], 'descriptor')
    print('verified historical archive', package.name, pin)


def candidate(out, version, mode='pack', initialize=False):
    require(VERSION.fullmatch(version) and len(version) <= 80, 'invalid version')
    def flags():
        return f'-X {MODULE}.SourceDigest={digest()} -X {MODULE}.Version={version}'
    with tempfile.TemporaryDirectory(prefix='aboard-calc-v1-') as td:
        project = Path(td)
        for p in inputs():
            target = project / p.relative_to(PROJECT)
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(p.read_bytes())
        build(out, initialize, project=project, version=SDK, validate=verify_historical_package, mode=mode, flags_for=flags)


def verify_clean(version):
    with tempfile.TemporaryDirectory() as td:
        clean = Path(td) / 'author'
        create(clean)
        first = Path(td) / 'first'
        candidate(first, version)
        package, = first.glob('*.zip')
        frozen = ROOT / 'delivery' / f'calc-{version}' / package.name
        if frozen.is_file():
            require(frozen.read_bytes() == package.read_bytes(), 'drift from delivered calculator')
        def run(*args):
            return subprocess.run([sys.executable, '-B', 'scripts/plugin.py', 'legacy-v1', *args], cwd=clean, timeout=300)
        require(run('pack', '--version', version, '--out', 'second').returncode == 0, 'clean build failed')
        def contents(directory):
            return {p.name: p.read_bytes() for p in directory.iterdir()}
        require(contents(first) == contents(clean / 'second'), 'archive drift')
        archive = clean / 'deps/pluginsdk-v0.2.0.zip'
        original = archive.read_bytes()
        archive.write_bytes(original + b'x')
        require(run('check', '--version', version).returncode != 0, 'corrupt SDK accepted')
        archive.write_bytes(original)
        with (clean / 'examples/calc/go.mod').open('a') as f:
            f.write('\nreplace github.com/abworks-dev/aboard-host/pluginsdk => ../outside\n')
        require(run('check', '--version', version).returncode != 0, 'override accepted')
        print('independent byte comparison, SDK and replacement refusals passed')


def legacy_main(argv):
    parser = argparse.ArgumentParser(prog='plugin.py legacy-v1', description='Historical v1 arithmetic tools')
    old = parser.add_subparsers(dest='cmd', required=True)
    new = old.add_parser('new'); new.add_argument('directory', type=Path); new.add_argument('identity')
    old.add_parser('doctor'); old.add_parser('logs')
    report = old.add_parser('report')
    report.add_argument('output', type=Path)
    report.add_argument('--version', required=True)
    old.add_parser('starter').add_argument('zip', type=Path)
    for name in ['check', 'test', 'pack', 'verify-clean', 'dev']:
        p = old.add_parser(name)
        p.add_argument('--version', required=True)
        if name == 'pack':
            p.add_argument('--out', type=Path, required=True)
            p.add_argument('--initialize-sums', action='store_true')
    args = parser.parse_args(argv)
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
            flags = [] if cmd == 'doctor' else ['--version', args.version]
            run = subprocess.run([sys.executable, '-B', 'scripts/plugin.py', 'legacy-v1', cmd, *flags], cwd=ROOT, timeout=300)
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
V2_LOG = LOG.with_name('events-v2.jsonl')


def author_main(argv):
    sys.path.insert(0, str(ROOT))
    try:
        from examples.calc.v2 import author
    finally:
        sys.path.pop(0)
    author.main(argv)


def main(argv):
    historical = argv[:1] == ['legacy-v1']
    args = argv[1:] if historical else argv
    log = LOG if historical else V2_LOG
    commands = (('doctor', 'check', 'test', 'dev', 'pack', 'starter', 'new', 'verify-clean') if historical else
                ('doctor', 'check', 'test', 'pack', 'verify-clean', 'inspect', 'try'))
    start = time.monotonic()
    status = 'failed'
    try:
        (legacy_main if historical else author_main)(args)
        status = 'passed'
        return 0
    except SystemExit as exc:
        status = 'failed' if exc.code else 'passed'
        raise
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError, zipfile.BadZipFile) as exc:
        print(str(exc) if isinstance(exc, ValueError) else type(exc).__name__, file=sys.stderr)
        return 1
    finally:
        if args and args[0] in commands:
            log.parent.mkdir(parents=True, exist_ok=True)
            with log.open('a', encoding='utf8') as f:
                print(json.dumps(dict(command=args[0], status=status, time=int(time.time()),
                                      durationMs=int((time.monotonic()-start)*1000))), file=f)


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
