"""Rebuild one calculator or settlement package using the frozen public SDK."""

from argparse import ArgumentParser
from hashlib import sha256
from pathlib import Path
from shutil import copyfile
from tempfile import TemporaryDirectory
from zipfile import ZipFile
import json
import os
import subprocess


SOURCE = Path(__file__).resolve().parent
ROOT = SOURCE.parent.parent.parent
MODULE = 'github.com/abworks-dev/aboard-host/pluginsdk/v2'
VERSION = 'v2.0.0'
SDK_SHA256 = 'e3d8ec2cd5a1167cc47919fd1507a3d28f6462a1bf8cb6e12de7d048720d55c9'
BUILD_FLAGS = ['-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-buildid=']


def sdk_archive(override):
    if override is not None:
        return override
    lock = json.loads((ROOT / 'pluginsdk-v2.lock.json').read_text(encoding='utf-8'))
    expected = dict(module=MODULE, version=VERSION, archive='deps/pluginsdk-v2.0.0.zip', sha256=SDK_SHA256)
    if lock != expected:
        raise ValueError('unexpected SDK v2 repository lock')
    return ROOT / lock['archive']


def prepare_proxy(archive, proxy):
    data = archive.read_bytes()
    if sha256(data).hexdigest() != SDK_SHA256:
        raise ValueError('SDK ZIP digest mismatch')
    destination = proxy / MODULE / '@v'
    destination.mkdir(parents=True)
    module_zip = destination / f'{VERSION}.zip'
    module_zip.write_bytes(data)
    with ZipFile(module_zip) as sdk:
        (destination / f'{VERSION}.mod').write_bytes(sdk.read(f'{MODULE}@{VERSION}/go.mod'))
    info = {'Version': VERSION, 'Time': '2026-12-22T00:00:00Z'}
    (destination / f'{VERSION}.info').write_text(json.dumps(info), encoding='utf-8')


def go_env(work, proxy):
    return dict(os.environ, GOENV='off', GOFLAGS='', GOTOOLCHAIN='local', GOWORK='off',
                GOPROXY=proxy.as_uri(), GONOPROXY='none', GOPRIVATE='', GOSUMDB='off',
                GOVCS='*:off', GOTELEMETRY='off', GOPATH=str(work / 'gopath'),
                GOMODCACHE=str(work / 'mods'), GOCACHE=str(work / 'cache'),
                GOOS='windows', GOARCH='amd64', GOAMD64='v1', CGO_ENABLED='0')


def run(args, cwd, env, expected_exit=0, *, quiet=False):
    if not quiet:
        print(subprocess.list2cmdline(map(str, args)), flush=True)
    result = subprocess.run(args, cwd=cwd, env=env, stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, encoding='utf-8')
    if not quiet or result.returncode != expected_exit:
        print(result.stdout, end='', flush=True)
        print(f'exit={result.returncode}', flush=True)
    if result.returncode != expected_exit:
        raise RuntimeError(f'expected exit {expected_exit}, got {result.returncode}')
    return result.stdout


def copy_inputs(source, project):
    project.mkdir(parents=True)
    for path in [source / name for name in ('go.mod', 'go.sum', 'manifest.json', 'vectors.json')]:
        copyfile(path, project / path.name)
    for path in [*sorted(source.glob('*.go')), source / 'LICENSE', source / 'node-template.json']:
        if path.is_file():
            copyfile(path, project / path.name)


def prepare_go(go, work, proxy, project, *, quiet=False):
    env = go_env(work, proxy)
    version = run([go, 'version'], project, env, quiet=quiet)
    if version.strip() != 'go version go1.27.2 windows/amd64':
        raise ValueError('use Go 1.27.2 for Windows amd64')
    module = json.loads(run([go, 'mod', 'edit', '-json'], project, env, quiet=True))
    if (module.get('Require') != [{'Path': MODULE, 'Version': VERSION}]
            or any(module.get(key) for key in ('Replace', 'Exclude', 'Tool', 'Toolchain'))):
        raise ValueError('the author module may only require the pinned public SDK')
    sums = (project / 'go.sum').read_bytes()
    run([go, 'mod', 'download', '-modcacherw', f'{MODULE}@{VERSION}'], project, env, quiet=quiet)
    if (project / 'go.sum').read_bytes() != sums:
        raise RuntimeError('module checksums changed')
    env['GOPROXY'] = 'off'
    run([go, 'mod', 'verify'], project, env, quiet=quiet)
    return env


def prepare_worker(go, work, proxy, source):
    project = work / 'author'
    copy_inputs(source, project)
    env = prepare_go(go, work, proxy, project)
    worker = work / 'worker.exe'
    run([go, 'build', *BUILD_FLAGS, '-o', worker, '.'], project, env)
    return project, env, worker


def test_worker(go, project, env, worker):
    copyfile(SOURCE / 'testdata' / 'worker_test.go', project / 'worker_test.go')
    env['ABOARD_ARTIFACT_WORKER'] = str(worker)
    run([go, 'test', '-mod=readonly', '-count=1', '-v', './...'], project, env)


def build(go, work, proxy, source, output):
    project, env, worker = prepare_worker(go, work, proxy, source)
    test_worker(go, project, env, worker)
    cli = work / 'aboard-sdk.exe'
    run([go, 'build', *BUILD_FLAGS, '-o', cli, f'{MODULE}/cmd/aboard-sdk'], project, env)

    packed = run([cli, 'pack', '-manifest', 'manifest.json', '-worker', worker, '-out', output], project, env)
    pin = sha256(output.read_bytes()).hexdigest()
    if packed.strip() != pin:
        raise RuntimeError('pack pin differs from independently calculated package digest')
    package_flags = ['-package', output, '-sha256', pin]
    run([cli, 'inspect', *package_flags], project, env)
    run([cli, 'validate', *package_flags], project, env)
    run([cli, 'test', *package_flags, '-vectors', 'vectors.json'], project, env)
    invalid = [{"action": manifest(project)['actions'][0]['id'], "input": {"expression": 1, "places": 2},
                "output": {"code": "ok"}}]
    (project / 'invalid.json').write_text(json.dumps(invalid), encoding='utf-8')
    rejected = run([cli, 'test', *package_flags, '-vectors', 'invalid.json'], project, env, expected_exit=1)
    if 'vector 1:' not in rejected:
        raise RuntimeError('expected diagnostic for invalid vector')

    worker_pin = sha256(worker.read_bytes()).hexdigest()
    with ZipFile(output) as package:
        if set(package.namelist()) != {'manifest.json', 'worker.exe'}:
            raise RuntimeError('unexpected package contents')
        if json.loads(package.read('manifest.json'))['workerSha256'] != worker_pin:
            raise RuntimeError('packed manifest has the wrong worker digest')
        if sha256(package.read('worker.exe')).hexdigest() != worker_pin:
            raise RuntimeError('packaged worker differs from the tested executable')
    return pin, worker_pin


def manifest(source):
    return json.loads((source / 'manifest.json').read_text(encoding='utf-8'))


def write_pin(path, pin):
    path.with_name(path.name + '.sha256').write_text(f'{pin}  {path.name}\n', encoding='ascii', newline='\n')


def rebuild(go, source, archive, output):
    output = output.resolve()
    source = source.resolve(strict=True)
    output.mkdir(parents=True)
    print(f'SDK {MODULE}@{VERSION} SHA-256 {SDK_SHA256}', flush=True)
    with TemporaryDirectory(prefix='aboard-compute-v2-') as temp:
        root = Path(temp)
        snapshot = root / 'source'
        copy_inputs(source, snapshot)
        identity = manifest(snapshot)
        name = f'{identity["id"]}-{identity["version"]}-windows-amd64.zip'
        package = output / name
        proxy = root / 'proxy'
        prepare_proxy(archive, proxy)
        first = build(go, root / 'first', proxy, snapshot, root / name)
        second = build(go, root / 'second', proxy, snapshot, root / f'rebuild-{name}')
        if first != second:
            raise RuntimeError(f'rebuild digest mismatch: {first} != {second}')
        copyfile(root / name, package)
        write_pin(package, first[0])
        for artifact in ('LICENSE', 'node-template.json'):
            if (snapshot / artifact).is_file():
                path = output / artifact
                copyfile(snapshot / artifact, path)
                pin = sha256(path.read_bytes()).hexdigest()
                write_pin(path, pin)
                print(f'{artifact} SHA-256 {pin}', flush=True)
    print(f'Rebuild SHA-256 {first[0]}  {package}', flush=True)
    print(f'Worker SHA-256 {first[1]}', flush=True)


def main():
    parser = ArgumentParser(description=__doc__)
    parser.add_argument('--go', default='go')
    parser.add_argument('--sdk-zip', type=Path)
    parser.add_argument('--source', default=SOURCE, type=Path)
    parser.add_argument('--out', required=True, type=Path)
    args = parser.parse_args()
    rebuild(args.go, args.source, sdk_archive(args.sdk_zip), args.out)


if __name__ == '__main__':
    main()
