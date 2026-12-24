"""Build and validate a reproducible Eino ADK v1.1.0 Agent author package offline."""

import argparse
from hashlib import sha256
import json
import os
from pathlib import Path, PurePosixPath
import shutil
import subprocess
from tempfile import TemporaryDirectory
from zipfile import ZipFile


ROOT = Path(__file__).resolve().parent
IDENTITY = 'aboard.agent.runtime.eino-adk'
VERSION = '1.1.0'
AGENT_MODULE = 'github.com/abworks-dev/aboard-host/pluginsdk/agent'
AGENT_VERSION = 'v1.0.0'
AGENT_SHA = 'e081b6eb4b483f166eb6912b2152ef082bc4d654ce0340bb421e83916aac65f9'
PLATFORM_MODULE = 'github.com/abworks-dev/aboard-host/pluginsdk/v2'
PLATFORM_VERSION = 'v2.3.0'
PLATFORM_SHA = 'ca8bfcf1e35fcf83fe8c90bcb69c6e4a787ec53fc809cfefd83cd4e5692b84d9'
OPENAPI_SHA = 'fdf74eae2f10f803da65e73ede4c085406e40ba2e7a6dfcf4ee4b1721d8db356'
BUILD_FLAGS = ['-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-buildid=']
SOURCES = ['go.mod', 'go.sum', 'main.go', 'turn.go', 'runtime_test.go']


def digest(path):
    return sha256(path.read_bytes()).hexdigest()


def dump(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n', encoding='utf-8', newline='\n')


def run(argv, cwd, env):
    return subprocess.run(argv, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, check=True, timeout=300).stdout.decode('utf-8')


def verify_sdk(path, module, version, checksum):
    if path.stat().st_size > 64 << 20 or digest(path) != checksum:
        raise ValueError(f'{module} {version} archive digest mismatch')
    return f'{module}@{version}/'


def checked_members(archive, prefix):
    for entry in archive.infolist():
        name = entry.filename.removeprefix(prefix)
        parts = PurePosixPath(name).parts
        if not entry.filename.startswith(prefix) or not parts or entry.is_dir() or '/'.join(parts) != name or any(
            part in ('/', '..') or part.endswith(('.', ' ')) or ':' in part or '\\' in part for part in parts
        ):
            raise ValueError('unexpected frozen SDK member')
        yield name, entry


def agent_proxy(proxy, src):
    prefix = verify_sdk(src, AGENT_MODULE, AGENT_VERSION, AGENT_SHA)
    dest = proxy / AGENT_MODULE / '@v'
    dest.mkdir(parents=True)
    with ZipFile(src) as archive:
        members = dict(checked_members(archive, prefix))
        if len(members) != len(archive.infolist()):
            raise ValueError('duplicate frozen SDK member')
        (dest / f'{AGENT_VERSION}.mod').write_bytes(archive.read(members['go.mod']))
    shutil.copyfile(src, dest / f'{AGENT_VERSION}.zip')
    dump(dest / f'{AGENT_VERSION}.info', {'Version': AGENT_VERSION, 'Time': '1980-01-01T00:00:00Z'})


def platform_source(dest, src):
    prefix = verify_sdk(src, PLATFORM_MODULE, PLATFORM_VERSION, PLATFORM_SHA)
    dest.mkdir()
    with ZipFile(src) as archive:
        for name, entry in checked_members(archive, prefix):
            target = dest / name
            target.parent.mkdir(parents=True, exist_ok=True)
            with target.open('xb') as writer:
                writer.write(archive.read(entry))


def environment(work, proxy, modules):
    return dict(os.environ, GOENV='off', GOWORK='off', GOFLAGS='-mod=readonly -modcacherw', GOTOOLCHAIN='local',
                GOTELEMETRY='off', GOPATH=str(work / 'gopath'), GOMODCACHE=str(work / 'modules'),
                GOCACHE=str(work / 'gocache'), GOPROXY=f'{proxy.as_uri()},{modules.as_uri()}', GOSUMDB='off',
                GOVCS='*:off', GOPRIVATE='', GONOPROXY='none', GONOSUMDB='none', GOOS='', GOARCH='',
                GOAMD64='v1', GOEXPERIMENT='', CGO_ENABLED='0')


def publish_licenses(go, worker, env, output, cwd):
    version = run([go, 'version', '-m', worker], cwd, env)
    mod_cache = Path(env['GOMODCACHE'])
    goroot = Path(run([go, 'env', 'GOROOT'], cwd, env).strip())
    report = [{'module': 'Go toolchain', 'version': '1.27.2', 'files': []}]
    (output / 'licenses').mkdir()
    for name in ('LICENSE', 'PATENTS'):
        p = goroot / name
        if p.is_file():
            dest = output / 'licenses' / f'go-{name}'
            shutil.copyfile(p, dest)
            report[0]['files'].append({'path': dest.relative_to(output).as_posix(), 'sha256': digest(p)})
    for line in version.splitlines():
        fields = line.strip().split()
        if len(fields) < 4 or fields[0] != 'dep':
            continue
        _, module, pinned, go_sum = fields
        base = mod_cache / f'{module}@{pinned}'
        files = []
        if base.is_dir():
            for p in sorted(base.iterdir()):
                if not p.is_file() or not p.name.upper().startswith(('LICENSE', 'NOTICE', 'COPYING', 'PATENTS')):
                    continue
                dest = output / 'licenses' / f'{module}@{pinned}' / p.name
                dest.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(p, dest)
                files.append({'path': dest.relative_to(output).as_posix(), 'sha256': digest(p)})
        report.append({'module': module, 'version': pinned, 'goSum': go_sum, 'files': files})
    dump(output / 'third-party-licenses.json', report)
    (output / 'build-info.txt').write_text(version, encoding='utf-8')


def candidate(go, args, directory, output):
    project = directory / 'author'
    project.mkdir(parents=True)
    for name in SOURCES:
        shutil.copyfile(ROOT / name, project / name)
    proxy = directory / 'proxy'
    agent_proxy(proxy, args.agent_sdk)
    sdk = directory / 'platform-sdk'
    platform_source(sdk, args.platform_sdk)
    env = environment(directory, proxy, args.module_proxy)
    go_version = run([go, 'version'], project, env).strip().split()
    if go_version[:3] != ['go', 'version', 'go1.27.2']:
        raise ValueError('use the pinned Go 1.27.2 toolchain')
    for subcommand in ('download', 'verify'):
        print(run([go, 'mod', subcommand], project, env).strip(), flush=True)
    if any((project / name).read_bytes() != (ROOT / name).read_bytes() for name in SOURCES):
        raise ValueError('offline dependency resolution modified pinned source bytes')
    env['GOPROXY'] = 'off'
    run([go, 'vet', '-mod=readonly', './...'], project, env)
    cli = directory / ('aboard-sdk.exe' if os.name == 'nt' else 'aboard-sdk')
    run([go, 'build', *BUILD_FLAGS, '-o', cli, './cmd/aboard-sdk'], sdk, env)
    os_name, arch = args.platform.split('-')
    target = dict(env, GOOS=os_name, GOARCH=arch)
    worker = directory / ('worker.exe' if os_name == 'windows' else 'worker')
    run([go, 'build', *BUILD_FLAGS, '-o', worker, '.'], project, target)

    manifest = directory / 'manifest.json'
    dump(manifest, {'format': 'aboard.plugin.v2', 'id': IDENTITY, 'version': VERSION, 'publisher': 'aboard',
                    'source': 'aboard-plugins/agents/runtime/eino/v1.1.0', 'license': 'LicenseRef-Aboard-Internal',
                    'platform': args.platform, 'actions': [],
                    'domains': [{'id': 'agent.runtime', 'label': 'Eino ADK', 'contract': 'aboard-agent-runtime/1'}]})
    output.mkdir()
    package = output / f'{IDENTITY}-{VERSION}-{args.platform}.zip'
    reported = run([cli, 'pack', '-manifest', manifest, '-worker', worker, '-out', package], project, env).strip()
    checksum = digest(package)
    if reported != checksum:
        raise ValueError('platform SDK reported a different package digest')
    run([cli, 'validate', '-package', package, '-sha256', checksum], project, env)
    wrong = subprocess.run([cli, 'validate', '-package', package, '-sha256', '0' * 64],
                           cwd=project, env=env, capture_output=True, timeout=20)
    if wrong.returncode != 1 or b'archive SHA-256 mismatch' not in wrong.stderr:
        raise ValueError('platform SDK did not report archive SHA-256 mismatch')
    print(f'{args.platform} platform SDK reject wrong digest: exit={wrong.returncode}', flush=True)
    with ZipFile(package) as archive:
        if archive.namelist() != ['manifest.json', worker.name] or archive.read(worker.name) != worker.read_bytes():
            raise ValueError('packaged worker does not match the compiled binary')
        installed = output / worker.name
        installed.write_bytes(archive.read(worker.name))
        installed.chmod(0o755)
        (output / 'manifest.json').write_bytes(archive.read('manifest.json'))
    probe = output / ('probe.test.exe' if os_name == 'windows' else 'probe.test')
    run([go, 'test', '-c', *BUILD_FLAGS, '-o', probe, '.'], project, target)
    publish_licenses(go, worker, env, output, project)
    fingerprints = {'package': package.name, 'packageSha256': checksum, 'workerSha256': digest(worker),
                    'agentSDKSha256': AGENT_SHA, 'platformSDKSha256': PLATFORM_SHA, 'openAPISha256': OPENAPI_SHA,
                    'platform': args.platform, 'goVersion': go_version[2], 'einoVersion': '0.9.22',
                    'sources': {name: digest(ROOT / name) for name in SOURCES}}
    dump(output / 'build.json', fingerprints)
    print(f'{args.platform} package={checksum} worker={fingerprints["workerSha256"]}', flush=True)
    return fingerprints


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--go', type=Path, required=True)
    parser.add_argument('--agent-sdk', type=Path, required=True)
    parser.add_argument('--platform-sdk', type=Path, required=True)
    parser.add_argument('--module-proxy', type=Path, required=True)
    parser.add_argument('--platform', choices=('windows-amd64', 'linux-amd64'), required=True)
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    for name in ('go', 'agent_sdk', 'platform_sdk', 'module_proxy', 'out'):
        setattr(args, name, getattr(args, name).resolve())
    if args.out.exists():
        raise ValueError('use a new candidate output directory')
    args.out.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(prefix='eino-author-v110-', dir=args.out.parent) as temp:
        root = Path(temp)
        first = root / 'first'
        second = root / 'second'
        a = candidate(args.go, args, first, root / 'candidate')
        b = candidate(args.go, args, second, root / 'repeat')
        if a != b or (root / 'candidate' / a['package']).read_bytes() != (root / 'repeat' / b['package']).read_bytes():
            raise ValueError('independent builds did not reproduce the exact candidate')
        print('Independent builds reproduced the exact package', flush=True)
        (root / 'candidate').rename(args.out)


if __name__ == '__main__':
    main()
