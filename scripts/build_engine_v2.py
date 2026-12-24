"""Verify a frozen native Workflow worker and rebuild its v2 domain archive."""

from argparse import ArgumentParser
from hashlib import sha256
from io import BytesIO
from pathlib import Path
from shutil import copyfile
from tempfile import TemporaryDirectory
from zipfile import ZipFile
import json
import os
import re
import subprocess
import sys


ROOT = Path(__file__).resolve().parents[1]
PROJECT = ROOT / 'workflows/eino/v2'
SDK_SHA256 = 'ef294175c379a2f82c71caedd518f3f40d96d1400533581482094462b9627e14'
SDK_MODULE = 'github.com/abworks-dev/aboard-host/pluginsdk/v2'
SDK_VERSION = 'v2.1.0'
DOMAIN = dict(id='workflow.engine', label='Eino', contract='aboard-workflow-runtime/1')
PACKAGE = 'aboard.engine.eino-2.0.0-windows-amd64.zip'
PRODUCT_MAIN = 'github.com/abworks-dev/aboard-host/cmd/aboard-workflow-eino'
PRODUCT_EINO = 'github.com/cloudwego/eino\tv0.9.22\th1:qBSgj+H5geYTysjta/bgdE9OVXX+9MVXP74vA6QA4GQ='
PRODUCT_PROBE = b'aboard-workflow-eino|aboard-workflow-runtime/1|eino-compose|0.9.22+0a5ca53b9d3b|0a5ca53b9d3bf7b661dccc863465ec568a421eea\n'
LIMIT = 64 << 20


def read_pinned(path, pin):
    if not re.fullmatch('[0-9a-f]{64}', pin):
        raise ValueError('expected an independently supplied lowercase SHA-256')
    if not path.is_file() or path.stat().st_size > LIMIT:
        raise ValueError('expected a regular input file up to 64 MiB')
    data = path.read_bytes()
    if len(data) > LIMIT or sha256(data).hexdigest() != pin:
        raise ValueError(f'digest mismatch: {path.name}')
    return data


def prepare_proxy(proxy, sdk_zip):
    data = read_pinned(sdk_zip, SDK_SHA256)
    dest = proxy / SDK_MODULE / '@v'
    dest.mkdir(parents=True)
    (dest / f'{SDK_VERSION}.zip').write_bytes(data)
    with ZipFile(BytesIO(data)) as z:
        (dest / f'{SDK_VERSION}.mod').write_bytes(z.read(f'{SDK_MODULE}@{SDK_VERSION}/go.mod'))
    info = dict(Version=SDK_VERSION, Time='2026-12-22T00:00:00Z')
    (dest / f'{SDK_VERSION}.info').write_text(json.dumps(info), encoding='utf-8')


def run(args, cwd, env, *, quiet=False):
    if not quiet:
        print(subprocess.list2cmdline(map(str, args)), flush=True)
    result = subprocess.run(args, cwd=cwd, env=env, capture_output=True, timeout=180)
    if result.stderr:
        print(result.stderr.decode('utf-8', errors='replace'), end='', flush=True)
    if not quiet:
        print(result.stdout.decode('utf-8', errors='replace'), end='', flush=True)
    result.check_returncode()
    return result.stdout


def verify_product(go, worker, work, env):
    build_info = run([go, 'version', '-m', worker], work, env, quiet=True).decode('utf-8')
    lines = [line.strip() for line in build_info.splitlines()]
    if (not lines[0].endswith(': go1.27.2') or f'path\t{PRODUCT_MAIN}' not in lines
            or f'dep\t{PRODUCT_EINO}' not in lines or 'build\tGOOS=windows' not in lines
            or 'build\tGOARCH=amd64' not in lines):
        raise ValueError('worker build does not match the fixed Eino product profile')
    # The immutable worker bytes were verified before this probe. No Host state
    # or runtime endpoint is involved in the probe.
    result = subprocess.run([worker, '--probe'], cwd=work,
                            env={'SystemRoot': os.environ['SystemRoot']}, stdin=subprocess.DEVNULL,
                            capture_output=True, timeout=10, check=True)
    if result.stdout != PRODUCT_PROBE:
        raise ValueError('worker does not report the fixed Workflow RuntimeFrame profile')
    print(PRODUCT_PROBE.decode('ascii'), end='', flush=True)


def build_round(go, work, proxy, worker_bytes, worker_pin):
    project = work / 'author'
    project.mkdir(parents=True)
    for name in ('go.mod', 'go.sum', 'manifest.json'):
        copyfile(PROJECT / name, project / name)
    go_tmp = work / 'go-tmp'
    go_tmp.mkdir()
    env = dict(os.environ, GOENV='off', GOWORK='off', GOFLAGS='', GOTOOLCHAIN='local',
               GOPATH=str(work / 'gopath'), GOMODCACHE=str(work / 'mods'), GOCACHE=str(work / 'cache'),
               GOPROXY=proxy.as_uri(), GONOPROXY='none', GOPRIVATE='', GOSUMDB='off', GOVCS='*:off',
               GOTELEMETRY='off', GOTMPDIR=str(go_tmp), TEMP=str(go_tmp), TMP=str(go_tmp),
               GOOS='windows', GOARCH='amd64', GOAMD64='v1', CGO_ENABLED='0')
    if run([go, 'version'], project, env).strip() != b'go version go1.27.2 windows/amd64':
        raise ValueError('use Go 1.27.2 for Windows amd64')
    module = json.loads(run([go, 'mod', 'edit', '-json'], project, env, quiet=True))
    if (module.get('Require') != [{'Path': SDK_MODULE, 'Version': SDK_VERSION}]
            or any(module.get(key) for key in ('Replace', 'Exclude', 'Toolchain', 'Tool'))):
        raise ValueError('packager may depend only on the frozen public SDK')
    go_sum = (project / 'go.sum').read_bytes()
    run([go, 'mod', 'download', '-modcacherw', f'{SDK_MODULE}@{SDK_VERSION}'], project, env)
    if (project / 'go.sum').read_bytes() != go_sum:
        raise ValueError('Go checksum lock changed')
    env['GOPROXY'] = 'off'
    run([go, 'mod', 'verify'], project, env)
    worker = work / 'worker.exe'
    worker.write_bytes(worker_bytes)
    verify_product(go, worker, work, env)
    cli = work / 'aboard-sdk.exe'
    run([go, 'build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-buildid=',
         '-o', cli, SDK_MODULE + '/cmd/aboard-sdk'], project, env)
    package = work / PACKAGE
    packed = run([cli, 'pack', '-manifest', 'manifest.json', '-worker', worker, '-out', package], project, env)
    data = package.read_bytes()
    pin = sha256(data).hexdigest()
    if packed.strip() != pin.encode('ascii'):
        raise ValueError('pack returned the wrong archive digest')
    with ZipFile(BytesIO(data)) as archive:
        if archive.namelist() != ['manifest.json', 'worker.exe'] or archive.read('worker.exe') != worker_bytes:
            raise ValueError('unexpected archive entries or worker bytes')
        actual = json.loads(archive.read('manifest.json'))
    expected = json.loads((project / 'manifest.json').read_text(encoding='utf-8'))
    if actual != dict(expected, workerSha256=worker_pin) or actual['actions'] != [] or actual['domains'] != [DOMAIN]:
        raise ValueError('domain-only manifest mismatch')
    flags = ['-package', package, '-sha256', pin]
    run([cli, 'inspect', *flags], project, env)
    run([cli, 'validate', *flags], project, env)
    sys.path.insert(0, str(ROOT))
    try:
        from workflows.eino.v2.runtime_check import check
    finally:
        sys.path.pop(0)
    check(worker, pin)
    return data, pin


def main():
    parser = ArgumentParser(description=__doc__)
    parser.add_argument('--go', default='go')
    parser.add_argument('--sdk-zip', type=Path, default=ROOT / 'deps/pluginsdk-v2.1.0.zip')
    parser.add_argument('--worker', type=Path, required=True, help='frozen native RuntimeFrame worker from Host')
    parser.add_argument('--worker-sha256', required=True, help='the independently verified frozen worker digest')
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    out = args.out.resolve()
    if out.exists():
        raise ValueError('use a new output directory')
    worker_bytes = read_pinned(args.worker, args.worker_sha256)
    out.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(dir=out.parent, prefix='eino-pack-v2-') as tmp:
        work = Path(tmp)
        proxy = work / 'proxy'
        prepare_proxy(proxy, args.sdk_zip)
        first = build_round(args.go, work / 'first', proxy, worker_bytes, args.worker_sha256)
        second = build_round(args.go, work / 'second', proxy, worker_bytes, args.worker_sha256)
        if first != second:
            raise ValueError('v2 archive differs across independent packaging runs')
    out.mkdir()
    (out / PACKAGE).write_bytes(first[0])
    (out / f'{PACKAGE}.sha256').write_text(f'{first[1]}  {PACKAGE}\n', encoding='ascii', newline='\n')
    (out / 'worker.sha256').write_text(f'{args.worker_sha256}  worker.exe\n', encoding='ascii', newline='\n')
    print(f'package SHA-256 {first[1]}\nworker SHA-256 {args.worker_sha256}', flush=True)


if __name__ == '__main__':
    main()
