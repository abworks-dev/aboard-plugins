"""Rebuild the XLSX Source candidate twice using pinned public SDK archives."""

import argparse
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from zipfile import ZipFile

from probe import probe

ROOT = Path(__file__).resolve().parent
GO_VERSION = 'go1.27.2'
PLATFORMS = ('windows-amd64', 'linux-amd64')
GO_FLAGS = ['-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-s -w -buildid=']
SOURCES = ('go.mod', 'go.sum', 'xlsx.go', 'xlsx_test.go', 'cmd/source/main.go', 'cmd/source/source.go')


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(data):
    return sha256(data).hexdigest()


def json_bytes(data):
    return (json.dumps(data, indent=2) + '\n').encode('utf-8')


def run(argv, cwd, env):
    return subprocess.run(argv, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, check=True, timeout=300).stdout


def locked_archive(path, pin):
    with path.open('rb') as stream:
        data = stream.read((64 << 20) + 1)
    require(len(data) <= 64 << 20 and digest(data) == pin['sha256'], 'public SDK digest mismatch')
    return data


def knowledge_proxy(directory, pin, data):
    target = directory / pin['module'] / '@v'
    target.mkdir(parents=True)
    version = pin['version']
    with ZipFile(BytesIO(data)) as archive:
        mod = archive.read(f"{pin['module']}@{version}/go.mod")
    (target / f'{version}.mod').write_bytes(mod)
    (target / f'{version}.zip').write_bytes(data)
    (target / f'{version}.info').write_bytes(json_bytes({'Version': version, 'Time': '1970-01-01T00:00:00Z'}))


def platform_cli(go, work, env, pin, data):
    sdk = work / 'platform-sdk'
    prefix = f"{pin['module']}@{pin['version']}/"
    with ZipFile(BytesIO(data)) as archive:
        for entry in archive.infolist():
            require(entry.filename.startswith(prefix) and not entry.is_dir(), 'unexpected public SDK ZIP entry')
            name = entry.filename.removeprefix(prefix)
            require(all(part and part not in ('.', '..') and not part.endswith(('.', ' '))
                        for part in name.split('/')) and not any(char in name for char in ':\\\x00'),
                    'invalid public SDK path')
            path = sdk / name
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open('xb') as stream:
                stream.write(archive.read(entry))
    cli = work / ('aboard-sdk.exe' if os.name == 'nt' else 'aboard-sdk')
    run([go, 'build', *GO_FLAGS, '-o', cli, './cmd/aboard-sdk'], sdk, env)
    return cli


def build_round(go, work, sources, manifest, pins, archives):
    work.mkdir()
    source = work / 'source'
    for name, data in sources.items():
        path = source / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
    env = dict(os.environ, GOENV='off', GOWORK='off', GOFLAGS='', GOTOOLCHAIN='local', GOTELEMETRY='off',
               GOPATH=str(work / 'gopath'), GOMODCACHE=str(work / 'mods'), GOCACHE=str(work / 'cache'),
               GOPROXY='off', GOSUMDB='off', GONOPROXY='none', GOPRIVATE='', GOVCS='*:off',
               GOOS='', GOARCH='', GOAMD64='v1', CGO_ENABLED='0')
    version = run([go, 'env', 'GOVERSION'], work, env).decode().strip()
    require(version == GO_VERSION, f'use the pinned {GO_VERSION} toolchain')
    native = '-'.join(run([go, 'env', 'GOHOSTOS', 'GOHOSTARCH'], work, env).decode().splitlines())
    require(native in PLATFORMS, 'the build requires a native Windows or Linux amd64 Go toolchain')
    proxy = work / 'proxy'
    knowledge_proxy(proxy, pins['knowledge'], archives['knowledge'])
    module = f"{pins['knowledge']['module']}@{pins['knowledge']['version']}"
    run([go, 'mod', 'download', module], source, dict(env, GOPROXY=proxy.as_uri()))
    require((source / 'go.sum').read_bytes() == sources['go.sum'], 'Go module checksums changed')
    run([go, 'mod', 'verify'], source, env)
    run([go, 'vet', '-mod=readonly', './...'], source, env)
    print(run([go, 'test', '-mod=readonly', '-count=1', './...'], source, env).decode().strip(), flush=True)
    cli = platform_cli(go, work, env, pins['platform'], archives['platform'])

    packages = {}
    for platform in PLATFORMS:
        goos, goarch = platform.split('-')
        target = work / platform
        target.mkdir()
        worker = target / ('worker.exe' if goos == 'windows' else 'worker')
        run([go, 'build', *GO_FLAGS, '-o', worker, './cmd/source'], source, dict(env, GOOS=goos, GOARCH=goarch))
        declaration = target / 'manifest.json'
        expected = dict(manifest, platform=platform)
        declaration.write_bytes(json_bytes(expected))
        package = target / f"{manifest['id']}-{manifest['version']}-{platform}.zip"
        reported = run([cli, 'pack', '-manifest', declaration, '-worker', worker, '-out', package], target, env)
        archive_pin = digest(package.read_bytes())
        require(reported.decode().strip() == archive_pin, 'SDK pack returned the wrong archive digest')
        run([cli, 'validate', '-package', package, '-sha256', archive_pin], target, env)
        worker_bytes = worker.read_bytes()
        worker_pin = digest(worker_bytes)
        with ZipFile(package) as archive:
            require(archive.namelist() == ['manifest.json', worker.name] and
                    archive.read(worker.name) == worker_bytes and
                    json.loads(archive.read('manifest.json')) == dict(expected, workerSha256=worker_pin),
                    'SDK package contents differ from the authorized worker and manifest')
        if platform == native:
            probes = probe(package, platform, target / 'probe')
        elif platform == 'linux-amd64':
            probes = probe(package, platform, target / 'probe', linux=True)
        else:
            probes = 0
        packages[platform] = (package, dict(platform=platform, archive=package.name,
                                          archiveSHA256=archive_pin, workerSHA256=worker_pin, nativeProbes=probes))
    return packages


def build(go, knowledge_zip, platform_zip, output):
    pins = json.loads((ROOT / 'sdk.lock.json').read_bytes())
    archives = {name: locked_archive(path, pins[name])
                for name, path in (('knowledge', knowledge_zip), ('platform', platform_zip))}
    sources = {name: (ROOT / name).read_bytes() for name in SOURCES}
    manifest = json.loads((ROOT / 'manifest.json').read_bytes())
    output = output.resolve()
    require(not output.exists(), 'use a fresh output directory')
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='.xlsx-source-build-', dir=output.parent) as temporary:
        work = Path(temporary)
        first = build_round(go, work / 'first', sources, manifest, pins, archives)
        second = build_round(go, work / 'second', sources, manifest, pins, archives)
        for platform, (archive, record) in first.items():
            other, other_record = second[platform]
            require(record == other_record and archive.read_bytes() == other.read_bytes(),
                    f'independent {platform} package builds differ')
        output.mkdir(exist_ok=False)
        for archive, record in first.values():
            shutil.copyfile(archive, output / archive.name)
            (output / (archive.name + '.sha256')).write_text(
                f"{record['archiveSHA256']}  {archive.name}\n", encoding='ascii', newline='\n')
        author_inputs = ('build.py', 'probe.py', 'manifest.json', 'sdk.lock.json')
        result = dict(packageId=manifest['id'], version=manifest['version'], goVersion=GO_VERSION,
                      sourceSHA256={name: digest(data) for name, data in sources.items()},
                      authorInputSHA256={name: digest((ROOT / name).read_bytes()) for name in author_inputs},
                      publicSDKs=pins, packages=[record for _, record in first.values()])
        (output / 'build.json').write_bytes(json_bytes(result))
        print(json_bytes(result).decode().rstrip(), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--go', default='go')
    parser.add_argument('--knowledge-sdk', type=Path, required=True)
    parser.add_argument('--platform-sdk', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    go = shutil.which(args.go)
    require(go, 'Go toolchain executable not found')
    build(go, args.knowledge_sdk, args.platform_sdk, args.out)


if __name__ == '__main__':
    main()
