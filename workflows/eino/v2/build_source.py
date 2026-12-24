"""Build and verify an Eino domain package from public Go sources."""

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

from runtime_check import check as check_runtime


PROJECT = Path(__file__).resolve().parent
PLATFORM_MODULE = 'github.com/abworks-dev/aboard-host/pluginsdk/v2'
PLATFORM_VERSION = 'v2.1.0'
PLATFORM_PIN = 'ef294175c379a2f82c71caedd518f3f40d96d1400533581482094462b9627e14'
LINUX_PLATFORM_VERSION = 'v2.2.0'
WORKFLOW_MODULE = 'github.com/abworks-dev/aboard-host/pluginsdk/workflow'
WORKFLOW_VERSION = 'v1.0.0'
ENGINE_MODULE = 'github.com/cloudwego/eino'
ENGINE_VERSION = 'v0.9.22'
ENGINE_SUM = 'h1:qBSgj+H5geYTysjta/bgdE9OVXX+9MVXP74vA6QA4GQ='
SONIC_SUM = 'h1:/PXeWFaR5ElNcVE84U0dOHjiMHQOwNIx3K4ymzh/uSE='
PLATFORMS = ('windows-amd64', 'linux-amd64')
DOMAIN = dict(id='workflow.engine', label='Eino', contract='aboard-workflow-runtime/1')
BUILD_FLAGS = ['-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-s -w -buildid=']


def stage_module(proxy, module, version, archive, expected):
    if not re.fullmatch(r'[0-9a-f]{64}', expected):
        raise ValueError('expected a SHA-256 pin from the SDK exporter')
    data = archive.read_bytes()
    if sha256(data).hexdigest() != expected:
        raise ValueError(f'{version} SDK ZIP digest mismatch: {module}')
    destination = proxy / module / '@v'
    destination.mkdir(parents=True)
    (destination / f'{version}.zip').write_bytes(data)
    with ZipFile(BytesIO(data)) as sdk:
        (destination / f'{version}.mod').write_bytes(sdk.read(f'{module}@{version}/go.mod'))
    (destination / f'{version}.info').write_text(json.dumps(dict(Version=version, Time='2026-12-23T00:00:00Z')),
                                                 encoding='utf-8')
    print(f'SDK {module}@{version} SHA-256 {expected}', flush=True)


def run(args, cwd, env, *, silent=False):
    print(subprocess.list2cmdline(map(str, args)), flush=True)
    result = subprocess.run(args, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                            encoding='utf-8', timeout=180)
    if not silent or result.returncode:
        print(result.stdout, end='', flush=True)
    result.check_returncode()
    return result.stdout


def clean_environment(work, proxy, dependency_proxy, goos='windows'):
    scratch = work / 'go-tmp'
    scratch.mkdir(parents=True)
    return dict(os.environ, GOENV='off', GOFLAGS='', GOWORK='off', GOTOOLCHAIN='local', GOEXPERIMENT='', GODEBUG='',
                GOPATH=str(work / 'path'), GOMODCACHE=str(work / 'modules'), GOCACHE=str(work / 'cache'),
                GOPROXY=proxy.as_uri() + ',' + dependency_proxy.as_uri(), GOPRIVATE='', GONOPROXY='none',
                GOSUMDB='off', GOVCS='*:off', GOTELEMETRY='off', GOTMPDIR=str(scratch), TEMP=str(scratch), TMP=str(scratch),
                GOOS=goos, GOARCH='amd64', GOAMD64='v1', CGO_ENABLED='0')


def stage_source(work, goos='windows'):
    source = PROJECT / 'source'
    project = work / 'author'
    for path in sorted([source / 'go.mod', source / 'go.sum', *source.rglob('*.go')]):
        if path.resolve() != path or not path.is_file():
            raise ValueError('missing or linked Eino author input')
        target = project / path.relative_to(source)
        target.parent.mkdir(parents=True, exist_ok=True)
        copyfile(path, target)
    packager = work / 'packager'
    packager.mkdir()
    sdk_lock = PROJECT if goos == 'windows' else PROJECT / 'linux-sdk'
    for name in ('go.mod', 'go.sum'):
        copyfile(sdk_lock / name, packager / name)
    manifest = 'source-manifest.json' if goos == 'windows' else 'source-manifest-linux-amd64.json'
    copyfile(PROJECT / manifest, packager / 'source-manifest.json')
    return project, packager


def verify_module(go, cwd, env, direct):
    data = json.loads(run([go, 'mod', 'edit', '-json'], cwd, env, silent=True))
    required = [(item['Path'], item['Version']) for item in data.get('Require', []) if not item.get('Indirect')]
    if required != direct or any(data.get(key) for key in ('Replace', 'Exclude', 'Toolchain', 'Tool')):
        raise ValueError('unexpected author module dependency or override')
    lock = cwd / 'go.sum'
    before = lock.read_bytes()
    for module, version in direct:
        run([go, 'mod', 'download', '-modcacherw', f'{module}@{version}'], cwd, env)
    if len(direct) > 1:
        run([go, 'list', '-mod=readonly', '-deps', '-test', './...'], cwd, env, silent=True)
    run([go, 'mod', 'verify'], cwd, env)
    if lock.read_bytes() != before:
        raise ValueError('Go module checksums changed')


def verify_worker_build(go, project, env, worker_path):
    info = run([go, 'version', '-m', worker_path], project, env)
    required = (
        'path\tgithub.com/abworks-dev/aboard-plugins/workflows/eino/v2/cmd/worker',
        f'dep\t{WORKFLOW_MODULE}\t{WORKFLOW_VERSION}\t',
        f'dep\t{ENGINE_MODULE}\t{ENGINE_VERSION}\t{ENGINE_SUM}',
        f'dep\tgithub.com/bytedance/sonic\tv1.15.0\t{SONIC_SUM}',
        f'build\tGOOS={env["GOOS"]}', 'build\tGOARCH=amd64', 'build\tCGO_ENABLED=0',
    )
    if any(fragment not in info for fragment in required) or '\n\t=>\t' in info:
        raise ValueError('unexpected worker build profile or locally replaced dependency')


def build_worker(go, project, env, worker):
    verify_module(go, project, env, [(WORKFLOW_MODULE, WORKFLOW_VERSION), (ENGINE_MODULE, ENGINE_VERSION)])
    env = dict(env, GOPROXY='off')
    run([go, 'test', '-mod=readonly', '-count=1', './...'], project, env)
    run([go, 'build', *BUILD_FLAGS, '-o', worker, './cmd/worker'], project, env)
    verify_worker_build(go, project, env, worker)


def check_worker(worker, archive_pin, goos, host, distribution):
    if goos == host:
        check_runtime(worker, archive_pin)
        return
    if (host, goos) != ('windows', 'linux'):
        raise ValueError(f'no native RuntimeFrame runner from {host} to {goos}')
    wsl = ['wsl.exe', '--distribution', distribution, '--exec']
    result = subprocess.run([*wsl, 'wslpath', '-a', str(worker)], capture_output=True,
                            check=True, encoding='utf-8', errors='replace', timeout=15)
    path = result.stdout.strip()
    if not path.startswith('/') or '\n' in path:
        raise ValueError('cannot resolve worker path in WSL')
    check_runtime(worker, archive_pin, command=[*wsl, path])


def build_round(go, work, proxy, dependency_proxy, host, platform, platform_version, distribution):
    goos = platform.split('-')[0]
    project, packager = stage_source(work, goos)
    env = clean_environment(work, proxy, dependency_proxy, goos=host)
    if run([go, 'version'], project, env).strip() != f'go version go1.27.2 {host}/amd64':
        raise ValueError(f'use Go 1.27.2 for {host} amd64')
    worker_entry = 'worker.exe' if goos == 'windows' else 'worker'
    worker = work / worker_entry
    build_worker(go, project, dict(env, GOOS=goos), worker)
    verify_module(go, packager, env, [(PLATFORM_MODULE, platform_version)])
    env['GOPROXY'] = 'off'
    cli = work / ('aboard-sdk.exe' if host == 'windows' else 'aboard-sdk')
    run([go, 'build', *BUILD_FLAGS, '-o', cli, PLATFORM_MODULE + '/cmd/aboard-sdk'], packager, env)
    archive = work / f'aboard.engine.eino-2.1.0-{platform}.zip'
    pack_pin = run([cli, 'pack', '-manifest', 'source-manifest.json', '-worker', worker, '-out', archive], packager, env)
    payload = archive.read_bytes()
    archive_pin = sha256(payload).hexdigest()
    worker_bytes = worker.read_bytes()
    worker_pin = sha256(worker_bytes).hexdigest()
    if pack_pin.strip() != archive_pin:
        raise ValueError('pack returned the wrong archive digest')
    with ZipFile(BytesIO(payload)) as package:
        if package.namelist() != ['manifest.json', worker_entry] or package.read(worker_entry) != worker_bytes:
            raise ValueError('unexpected archive entries or worker bytes')
        manifest = json.loads(package.read('manifest.json'))
    original = json.loads((packager / 'source-manifest.json').read_text(encoding='utf-8'))
    if (manifest != dict(original, workerSha256=worker_pin) or manifest['platform'] != platform
            or manifest['actions'] != [] or manifest['domains'] != [DOMAIN]):
        raise ValueError('unexpected Eino domain manifest')
    package_flags = ['-package', archive, '-sha256', archive_pin]
    run([cli, 'inspect', *package_flags], packager, env)
    run([cli, 'validate', *package_flags], packager, env)
    check_worker(worker, archive_pin, goos, host, distribution)
    return archive.name, payload, archive_pin, worker_entry, worker_pin


def main():
    parser = ArgumentParser(description=__doc__)
    parser.add_argument('--go', default='go', help='Go 1.27.2 amd64 executable for the build host')
    parser.add_argument('--platform', choices=PLATFORMS, default=PLATFORMS[0])
    parser.add_argument('--platform-sdk-zip', type=Path, required=True)
    parser.add_argument('--platform-sdk-sha256', help='required pin for the Linux-capable platform SDK')
    parser.add_argument('--workflow-sdk-zip', type=Path, required=True)
    parser.add_argument('--workflow-sdk-sha256', required=True)
    parser.add_argument('--module-proxy', type=Path, required=True, help='local Go file proxy containing Eino modules')
    parser.add_argument('--wsl-distribution', default='Ubuntu', help='existing WSL distro for Linux verification from Windows')
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    host = {'nt': 'windows', 'posix': 'linux'}.get(os.name)
    target = args.platform.split('-')[0]
    if host is None or (host, target) == ('linux', 'windows') or host == 'linux' and not os.uname().sysname == 'Linux':
        parser.error('use Windows amd64 or native Linux amd64 with --platform linux-amd64')
    if target == 'linux':
        if not args.platform_sdk_sha256:
            parser.error('Linux requires --platform-sdk-sha256 for SDK v2.2.0')
        platform_version, platform_pin = LINUX_PLATFORM_VERSION, args.platform_sdk_sha256
    else:
        if args.platform_sdk_sha256 not in (None, PLATFORM_PIN):
            parser.error('Windows requires the frozen SDK v2.1.0 pin')
        platform_version, platform_pin = PLATFORM_VERSION, PLATFORM_PIN
    output = args.out.resolve()
    dependency_proxy = args.module_proxy.resolve(strict=True)
    if output.exists() or not dependency_proxy.is_dir():
        raise ValueError('use a new output directory and an existing offline module proxy')
    output.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(dir=output.parent, prefix='eino-source-v2-') as temp:
        root = Path(temp)
        proxy = root / 'sdk-proxy'
        stage_module(proxy, WORKFLOW_MODULE, WORKFLOW_VERSION, args.workflow_sdk_zip, args.workflow_sdk_sha256)
        stage_module(proxy, PLATFORM_MODULE, platform_version, args.platform_sdk_zip, platform_pin)
        first = build_round(args.go, root / 'first', proxy, dependency_proxy, host, args.platform, platform_version, args.wsl_distribution)
        second = build_round(args.go, root / 'second', proxy, dependency_proxy, host, args.platform, platform_version, args.wsl_distribution)
        if first != second:
            raise RuntimeError('source builds did not produce identical archive and worker bytes')
    name, package, package_pin, worker_entry, worker_pin = first
    output.mkdir()
    (output / name).write_bytes(package)
    (output / (name + '.sha256')).write_text(f'{package_pin}  {name}\n', encoding='ascii', newline='\n')
    (output / 'worker.sha256').write_text(f'{worker_pin}  {worker_entry}\n', encoding='ascii', newline='\n')
    print(f'package SHA-256 {package_pin}\nworker SHA-256 {worker_pin}', flush=True)


if __name__ == '__main__':
    main()
