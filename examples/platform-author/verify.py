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
MODULE = 'github.com/abworks-dev/aboard-host/pluginsdk/v2'
VERSION = 'v2.0.0'
SDK_SHA256 = 'e3d8ec2cd5a1167cc47919fd1507a3d28f6462a1bf8cb6e12de7d048720d55c9'
PACKAGE = 'acme.demo-1.0.0-windows-amd64.zip'
BUILD_FLAGS = ['-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-buildid=']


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


def run(args, cwd, env, expected_exit=0):
    print(subprocess.list2cmdline(map(str, args)), flush=True)
    result = subprocess.run(args, cwd=cwd, env=env, stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, encoding='utf-8')
    print(result.stdout, end='', flush=True)
    print(f'exit={result.returncode}', flush=True)
    if result.returncode != expected_exit:
        raise RuntimeError(f'expected exit {expected_exit}, got {result.returncode}')
    return result.stdout


def build(go, work, proxy, output, *, source=SOURCE, cache=None):
    project = work / 'author'
    project.mkdir(parents=True)
    for name in ('go.mod', 'go.sum', 'manifest.json', 'vectors.json', 'vectors.invalid.json'):
        copyfile(source / name, project / name)
    for path in sorted(source.glob('*.go')):
        copyfile(path, project / path.name)
    env = go_env(cache if cache is not None else work, proxy)
    version = run([go, 'version'], project, env)
    if version.strip() != 'go version go1.27.2 windows/amd64':
        raise ValueError('use Go 1.27.2 for Windows amd64')
    sums = (project / 'go.sum').read_bytes()
    run([go, 'mod', 'download', '-modcacherw', f'{MODULE}@{VERSION}'], project, env)
    if (project / 'go.sum').read_bytes() != sums:
        raise RuntimeError('module checksums changed')
    env['GOPROXY'] = 'off'
    run([go, 'mod', 'verify'], project, env)
    worker = work / 'worker.exe'
    cli = work / 'aboard-sdk.exe'
    run([go, 'build', *BUILD_FLAGS, '-o', worker, '.'], project, env)
    env['ABOARD_ARTIFACT_WORKER'] = str(worker)
    run([go, 'test', '-mod=readonly', '-count=1', '-v', './...'], project, env)
    run([go, 'build', *BUILD_FLAGS, '-o', cli, f'{MODULE}/cmd/aboard-sdk'], project, env)
    packed = run([cli, 'pack', '-manifest', 'manifest.json', '-worker', worker, '-out', output], project, env)
    pin = sha256(output.read_bytes()).hexdigest()
    if packed.strip() != pin:
        raise RuntimeError('pack pin differs from the independently calculated package digest')
    package_flags = ['-package', output, '-sha256', pin]
    run([cli, 'inspect', *package_flags], project, env)
    run([cli, 'validate', *package_flags], project, env)
    run([cli, 'test', *package_flags, '-vectors', 'vectors.json'], project, env)
    rejected = run([cli, 'test', *package_flags, '-vectors', 'vectors.invalid.json'], project, env, expected_exit=1)
    if 'vector 1:' not in rejected:
        raise RuntimeError('expected diagnostic for the invalid vector')
    return pin


def main():
    parser = ArgumentParser(description='复建并验证合成作者样例')
    parser.add_argument('--go', default='go')
    parser.add_argument('--sdk-zip', required=True, type=Path)
    parser.add_argument('--out', required=True, type=Path)
    args = parser.parse_args()
    output = args.out.resolve()
    output.mkdir(parents=True)
    package = output / PACKAGE
    print(f'SDK {MODULE}@{VERSION} SHA-256 {SDK_SHA256}', flush=True)
    with TemporaryDirectory(dir=output, prefix='build-') as temp:
        root = Path(temp)
        proxy = root / 'proxy'
        prepare_proxy(args.sdk_zip, proxy)
        first = build(args.go, root / 'first', proxy, package)
        second = build(args.go, root / 'second', proxy, root / PACKAGE)
        if first != second:
            raise RuntimeError(f'rebuild digest mismatch: {first} != {second}')
    (output / f'{PACKAGE}.sha256').write_text(f'{first}  {PACKAGE}\n', encoding='ascii')
    print(f'Rebuild SHA-256 {first}  {package}', flush=True)


if __name__ == '__main__':
    main()
