"""Build v2 Retrieval candidates twice using independent caches and pinned SDKs."""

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
SOURCES = ('go.mod', 'go.sum', 'main.go', 'retrieval.go', 'retrieval_test.go')
BUILD = ['build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-s -w -buildid=']


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(raw):
    return sha256(raw).hexdigest()


def json_bytes(value):
    return (json.dumps(value, indent=2) + '\n').encode('utf-8')


def locked_zip(path, pin):
    with path.open('rb') as stream:
        data = stream.read((64 << 20) + 1)
    require(len(data) <= 64 << 20 and digest(data) == pin['sha256'], 'public SDK bytes do not match the lock')
    return data


def stage_knowledge(proxy, pin, data):
    version = pin['version']
    target = proxy / pin['module'] / '@v'
    target.mkdir(parents=True)
    with ZipFile(BytesIO(data)) as archive:
        (target / f'{version}.mod').write_bytes(archive.read(f"{pin['module']}@{version}/go.mod"))
    (target / f'{version}.zip').write_bytes(data)
    (target / f'{version}.info').write_bytes(json_bytes(dict(Version=version, Time='1970-01-01T00:00:00Z')))
    return f"{pin['module']}@{version}"


def stage_platform(target, pin, data):
    prefix = f"{pin['module']}@{pin['version']}/"
    with ZipFile(BytesIO(data)) as archive:
        for member in archive.infolist():
            name = member.filename.removeprefix(prefix)
            require(member.filename.startswith(prefix) and not member.is_dir() and
                    all(part and part not in ('.', '..') and not part.endswith(('.', ' ')) for part in name.split('/')) and
                    not any(char in name for char in ':\\\x00'), 'invalid public SDK ZIP path')
            path = target / name
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open('xb') as stream:
                stream.write(archive.read(member))


def build_round(go, work, sources, manifest, pins, sdk_bytes):
    author = work / 'source'
    author.mkdir(parents=True)
    for name, data in sources.items():
        (author / name).write_bytes(data)
    env = dict(os.environ, GOENV='off', GOWORK='off', GOFLAGS='', GOTOOLCHAIN='local', GOTELEMETRY='off',
               GOPATH=str(work / 'gopath'), GOMODCACHE=str(work / 'mods'), GOCACHE=str(work / 'cache'),
               GOPROXY='off', GOSUMDB='off', GONOPROXY='none', GOPRIVATE='', GOVCS='*:off',
               GOOS='', GOARCH='', GOAMD64='v1', CGO_ENABLED='0')

    def run(*argv, cwd=author, run_env=env):
        return subprocess.run(argv, cwd=cwd, env=run_env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                              check=True, timeout=300).stdout

    require(run(go, 'env', 'GOVERSION').decode().strip() == GO_VERSION, f'use {GO_VERSION}')
    native = '-'.join(run(go, 'env', 'GOHOSTOS', 'GOHOSTARCH').decode().splitlines())
    require(native in PLATFORMS, 'the build requires a native Windows or Linux amd64 Go toolchain')
    proxy = work / 'proxy'
    module = stage_knowledge(proxy, pins['knowledge'], sdk_bytes['knowledge'])
    run(go, 'mod', 'download', module, run_env=dict(env, GOPROXY=proxy.as_uri()))
    require((author / 'go.sum').read_bytes() == sources['go.sum'], 'Go sum changed')
    run(go, 'mod', 'verify')
    run(go, 'vet', '-mod=readonly', './...')
    print(run(go, 'test', '-mod=readonly', '-count=1', './...').decode().strip(), flush=True)
    sdk = work / 'platform-sdk'
    stage_platform(sdk, pins['platform'], sdk_bytes['platform'])
    cli = work / ('aboard-sdk.exe' if os.name == 'nt' else 'aboard-sdk')
    run(go, *BUILD, '-o', cli, './cmd/aboard-sdk', cwd=sdk)

    packages = {}
    for platform in PLATFORMS:
        goos, goarch = platform.split('-')
        directory = work / platform
        directory.mkdir()
        worker = directory / ('worker.exe' if goos == 'windows' else 'worker')
        run(go, *BUILD, '-o', worker, '.', run_env=dict(env, GOOS=goos, GOARCH=goarch))
        expected = dict(manifest, platform=platform)
        (directory / 'manifest.json').write_bytes(json_bytes(expected))
        name = f"{manifest['id']}-{manifest['version']}-{platform}.zip"
        archive_pin = run(cli, 'pack', '-manifest', 'manifest.json', '-worker', worker.name, '-out', name,
                          cwd=directory).decode().strip()
        package_path = directory / name
        package = package_path.read_bytes()
        worker_bytes = worker.read_bytes()
        worker_pin = digest(worker_bytes)
        require(digest(package) == archive_pin, 'platform SDK archive digest mismatch')
        run(cli, 'validate', '-package', name, '-sha256', archive_pin, cwd=directory)
        with ZipFile(BytesIO(package)) as archive:
            require(archive.namelist() == ['manifest.json', worker.name] and archive.read(worker.name) == worker_bytes and
                    json.loads(archive.read('manifest.json')) == dict(expected, workerSha256=worker_pin),
                    'worker or its manifest changed during packaging')
        if platform == native:
            probes = probe(package_path, platform, directory / 'probe')
        elif platform == 'linux-amd64':
            probes = probe(package_path, platform, directory / 'probe', linux=True)
        else:
            probes = 0
        packages[name] = (package, dict(platform=platform, archiveSHA256=archive_pin, workerSHA256=worker_pin, nativeProbes=probes))
    return packages


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--go', default='go')
    parser.add_argument('--knowledge-sdk', type=Path, required=True)
    parser.add_argument('--platform-sdk', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    go = shutil.which(args.go)
    output = args.out.resolve()
    require(go and not output.exists(), 'provide Go and a fresh output directory')
    output.parent.mkdir(parents=True, exist_ok=True)
    pins = json.loads((ROOT / 'sdk.lock.json').read_bytes())
    sdk_bytes = {key: locked_zip(getattr(args, f'{key}_sdk'), pin) for key, pin in pins.items()}
    sources = {name: (ROOT / name).read_bytes() for name in SOURCES}
    manifest = json.loads((ROOT / 'manifest.json').read_bytes())
    with tempfile.TemporaryDirectory(prefix='.attachment-retrieval-build-', dir=output.parent) as tmp:
        work = Path(tmp)
        first = build_round(go, work / 'first', sources, manifest, pins, sdk_bytes)
        second = build_round(go, work / 'second', sources, manifest, pins, sdk_bytes)
        require(first == second, 'independent builds produced different package bytes')
    output.mkdir()
    records = []
    for name, (package, record) in first.items():
        (output / name).write_bytes(package)
        (output / (name + '.sha256')).write_bytes(f"{record['archiveSHA256']}  {name}\n".encode())
        records.append(dict(archive=name, **record))
    evidence = dict(packageId=manifest['id'], version=manifest['version'], goVersion=GO_VERSION,
                    publicSDKs=pins, packages=records, sourceSHA256={name: digest(raw) for name, raw in sources.items()},
                    authorInputSHA256={name: digest((ROOT / name).read_bytes())
                                       for name in ('build.py', 'probe.py', 'manifest.json', 'sdk.lock.json')})
    (output / 'build.json').write_bytes(json_bytes(evidence))
    print(json_bytes(evidence).decode().rstrip(), flush=True)


if __name__ == '__main__':
    main()
