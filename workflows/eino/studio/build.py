"""Build and verify the Windows Workflow Studio package from the typed Eino source."""

import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import zipfile


STUDIO = Path(__file__).resolve().parent
EINO = STUDIO.parent
TYPED_MODULE = 'github.com/abworks-dev/aboard-host/pluginsdk'
TYPED_VERSION = 'v0.12.0'
TYPED_SHA256 = '7ce03c631adb7e707629c6e6c4dc8fd982eec8d1477022a7f9f489f3cf0b45dd'
PLATFORM_MODULE = TYPED_MODULE + '/v2'
PLATFORM_VERSION = 'v2.3.0'
PLATFORM_SHA256 = 'ca8bfcf1e35fcf83fe8c90bcb69c6e4a787ec53fc809cfefd83cd4e5692b84d9'
PACKAGE = 'aboard.workflow.studio-2.0.0-windows-amd64.zip'
BUILD_FLAGS = ['-mod=readonly', '-trimpath', '-buildvcs=false']


def digest(data):
    return hashlib.sha256(data).hexdigest()


def stage_sdk(proxy, module, version, archive, pin):
    data = archive.read_bytes()
    if digest(data) != pin:
        raise ValueError(f'public SDK archive digest mismatch for {module}@{version}')
    version_dir = proxy / module / '@v'
    version_dir.mkdir(parents=True)
    (version_dir / (version + '.zip')).write_bytes(data)
    with zipfile.ZipFile(io.BytesIO(data)) as sdk:
        (version_dir / (version + '.mod')).write_bytes(sdk.read(f'{module}@{version}/go.mod'))
    (version_dir / (version + '.info')).write_text(
        json.dumps({'Version': version, 'Time': '2026-12-23T00:00:00Z'}), encoding='utf-8')
    print(f'{module}@{version} SHA-256 {pin}', flush=True)


def run(command, cwd, env, *, quiet=False):
    result = subprocess.run(command, cwd=cwd, env=env, capture_output=True, timeout=240)
    if not quiet or result.returncode:
        print(result.stdout.decode('utf-8', errors='replace'), end='', flush=True)
    if result.stderr:
        print(result.stderr.decode('utf-8', errors='replace'), end='', flush=True)
    result.check_returncode()
    return result.stdout


def clean_environment(work, proxy, public_proxy):
    return dict(os.environ, GOENV='off', GOFLAGS='', GOWORK='off', GOTOOLCHAIN='local',
                GOPATH=str(work / 'gopath'), GOMODCACHE=str(work / 'modules'), GOCACHE=str(work / 'cache'),
                GOPROXY=f'{proxy.as_uri()},{public_proxy.as_uri()}', GOPRIVATE='', GONOPROXY='none',
                GOSUMDB='off', GOVCS='*:off', GOTELEMETRY='off', GOEXPERIMENT='', GODEBUG='',
                GOOS='windows', GOARCH='amd64', GOAMD64='v1', CGO_ENABLED='0')


def stage_source(work):
    author = work / 'author'
    (author / 'studio').mkdir(parents=True)
    source = ('engine.go', 'go.mod', 'go.sum', 'studio/main.go', 'studio/manifest.json', 'studio/typed-sdk.sum')
    tests = ('engine_test.go', 'studio/integration_test.go')
    hashes = hashlib.sha256()
    for name in source + tests:
        original = EINO / name
        if original.resolve() != original or not original.is_file():
            raise ValueError(f'missing or linked build input: {name}')
        data = original.read_bytes()
        (author / name).write_bytes(data)
        if name in source:
            hashes.update(name.encode('utf-8') + b'\0' + hashlib.sha256(data).digest())
    checksums = author / 'go.sum'
    kept = [line for line in checksums.read_text(encoding='utf-8').splitlines()
            if not line.startswith(TYPED_MODULE + ' ')]
    kept.extend((author / 'studio/typed-sdk.sum').read_text(encoding='utf-8').splitlines())
    checksums.write_text('\n'.join(sorted(kept)) + '\n', encoding='utf-8', newline='\n')
    return author, hashes.hexdigest()


def build_worker(go, author, source_pin, worker, env):
    version = run([go, 'version'], author, env).strip()
    if version != b'go version go1.27.3 windows/amd64':
        raise ValueError('use Go 1.27.3 on Windows amd64')

    typed = f'{TYPED_MODULE}@{TYPED_VERSION}'
    run([go, 'mod', 'edit', '-require=' + typed], author, env)
    module = json.loads(run([go, 'mod', 'edit', '-json'], author, env, quiet=True))
    direct = [(r['Path'], r['Version']) for r in module['Require'] if not r.get('Indirect')]
    if direct != [(TYPED_MODULE, TYPED_VERSION), ('github.com/cloudwego/eino', 'v0.9.22')] or any(
            module.get(key) for key in ('Replace', 'Exclude', 'Toolchain', 'Tool')):
        raise ValueError('unexpected typed Eino dependencies')
    checksums = (author / 'go.sum').read_bytes()
    run([go, 'mod', 'download', typed], author, env)
    run([go, 'list', '-mod=readonly', '-deps', '-test', './...'], author, env, quiet=True)
    run([go, 'mod', 'verify'], author, env)
    if (author / 'go.sum').read_bytes() != checksums:
        raise ValueError('typed Eino module checksums changed')

    source_var = 'github.com/abworks-dev/aboard-plugins/workflows/eino.SourceDigest'
    ldflags = f'-ldflags=-s -w -buildid= -X {source_var}={source_pin}'
    run([go, 'build', *BUILD_FLAGS, ldflags, '-o', worker, './studio'], author, dict(env, GOPROXY='off'))
    run([go, 'version', '-m', worker], author, env)
    return ldflags


def test_worker(go, author, worker, ldflags, env):
    typed_manifest = run([worker, '--manifest'], author, {'SystemRoot': os.environ['SystemRoot']}, quiet=True)
    run([go, 'test', '-mod=readonly', '-count=1', '-v', ldflags, '.', './studio'], author,
        dict(env, GOPROXY='off', ABOARD_STUDIO_TEST_WORKER=str(worker)))
    return typed_manifest


def build_round(go, work, proxy, public_proxy):
    author, source_pin = stage_source(work)
    packager = work / 'packager'
    packager.mkdir()
    env = clean_environment(work, proxy, public_proxy)
    worker = work / 'worker.exe'
    ldflags = build_worker(go, author, source_pin, worker, env)

    platform = f'{PLATFORM_MODULE}@{PLATFORM_VERSION}'
    run([go, 'mod', 'init', 'example.invalid/studio-packager'], packager, env)
    run([go, 'mod', 'edit', '-require=' + platform], packager, env)
    run([go, 'mod', 'download', platform], packager, env)
    run([go, 'mod', 'verify'], packager, env)
    env['GOPROXY'] = 'off'

    tool = work / 'aboard-sdk.exe'
    run([go, 'build', *BUILD_FLAGS, '-o', tool, PLATFORM_MODULE + '/cmd/aboard-sdk'], packager, env)

    manifest = author / 'studio/manifest.json'
    archive = work / PACKAGE
    packed = run([tool, 'pack', '-manifest', manifest, '-worker', worker, '-out', archive], packager, env)
    archive_bytes = archive.read_bytes()
    pin = digest(archive_bytes)
    if packed.strip() != pin.encode('ascii'):
        raise ValueError('pack returned the wrong archive digest')
    flags = ['-package', archive, '-sha256', pin]
    run([tool, 'inspect', *flags], packager, env)
    run([tool, 'validate', *flags], packager, env)
    with zipfile.ZipFile(archive) as package:
        if package.namelist() != ['manifest.json', 'worker.exe']:
            raise ValueError('unexpected Studio archive entries')
        manifest_bytes = package.read('manifest.json')
        packaged_worker = package.read('worker.exe')
    if packaged_worker != worker.read_bytes() or json.loads(manifest_bytes) != dict(
            json.loads(manifest.read_bytes()), workerSha256=digest(packaged_worker)):
        raise ValueError('worker or manifest changed during v2 packaging')

    probe_worker = packager / 'worker.exe'
    probe_worker.write_bytes(packaged_worker)
    old_manifest = test_worker(go, author, probe_worker, ldflags, env)
    print(f'package SHA-256 {pin}\nworker SHA-256 {digest(packaged_worker)}\n'
          f'v2 manifest SHA-256 {digest(manifest_bytes)}\ntyped manifest SHA-256 {digest(old_manifest)}', flush=True)
    return archive_bytes, manifest_bytes, packaged_worker, old_manifest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--go', default='go')
    parser.add_argument('--typed-sdk-zip', type=Path, required=True)
    parser.add_argument('--platform-sdk-zip', type=Path, required=True)
    parser.add_argument('--module-proxy', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    output = args.out.resolve()
    public_proxy = args.module_proxy.resolve(strict=True)
    if output.exists() or not public_proxy.is_dir():
        raise ValueError('use a new output directory and an existing offline Go module proxy')
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output.parent, prefix='studio-') as tmp:
        root = Path(tmp)
        proxy = root / 'sdk-proxy'
        stage_sdk(proxy, TYPED_MODULE, TYPED_VERSION, args.typed_sdk_zip, TYPED_SHA256)
        stage_sdk(proxy, PLATFORM_MODULE, PLATFORM_VERSION, args.platform_sdk_zip, PLATFORM_SHA256)
        first = build_round(args.go, root / 'first', proxy, public_proxy)
        if first != build_round(args.go, root / 'second', proxy, public_proxy):
            raise ValueError('detached Studio builds produced different bytes')

    output.mkdir()
    archive, manifest, worker, typed_manifest = first
    for name, data in ((PACKAGE, archive), ('manifest.json', manifest), ('worker.exe', worker),
                       ('typed-manifest.json', typed_manifest)):
        if name != 'worker.exe':
            (output / name).write_bytes(data)
        (output / (name + '.sha256')).write_bytes(f'{digest(data)}  {name}\n'.encode('ascii'))


if __name__ == '__main__':
    main()
