"""Build an immutable v2 Agent domain descriptor with the public SDK CLI."""

import argparse
from hashlib import sha256
import os
from pathlib import Path
import shutil
import subprocess
from zipfile import ZipFile

from build_assets import ASSET_ID, HEX, VERSION, json_bytes, known_digest, read_json, require, scratch, verify


ROOT = Path(__file__).resolve().parent
DOMAIN_ID = 'aboard.agent.runtime'
DOMAIN = {'id': 'agent.runtime', 'label': 'Agent runtime', 'contract': 'aboard-agent-runtime/1'}
GO_BUILD_FLAGS = ['-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-buildid=']
GO_VERSION = 'go1.27.2'


def run(argv, directory, env, *, timeout=300):
    return subprocess.run(argv, cwd=directory, env=env, stdin=subprocess.DEVNULL,
                          stdout=subprocess.PIPE, check=True, timeout=timeout).stdout


def sdk_cli(go, sdk_zip, pin, work, env):
    require(HEX.fullmatch(pin), 'invalid public SDK digest')
    with sdk_zip.open('rb') as source:
        data = source.read((64 << 20) + 1)
    require(len(data) <= 64 << 20 and sha256(data).hexdigest() == pin, 'public SDK digest mismatch')
    checked_zip = work / 'sdk.zip'
    checked_zip.write_bytes(data)
    sdk_dir = work / 'sdk'
    sdk_dir.mkdir()
    with ZipFile(checked_zip) as archive:
        roots = {name.split('/go.mod')[0] for name in archive.namelist() if name.endswith('/go.mod')}
        roots = {root for root in roots if root.startswith('github.com/abworks-dev/aboard-host/pluginsdk/v2@')}
        require(len(roots) == 1, 'expected public v2 SDK module ZIP')
        root = roots.pop() + '/'
        for entry in archive.infolist():
            require(entry.filename.startswith(root) and not entry.is_dir(), 'unexpected public SDK ZIP entry')
            path = entry.filename.removeprefix(root)
            require(all(part and part not in ('.', '..') and not part.endswith(('.', ' '))
                        for part in path.split('/')) and not any(char in path for char in ':\\\x00'),
                    'invalid public SDK path')
            target = sdk_dir / path
            target.parent.mkdir(parents=True, exist_ok=True)
            with archive.open(entry) as reader, target.open('xb') as writer:
                shutil.copyfileobj(reader, writer)
    cli = work / ('aboard-sdk.exe' if os.name == 'nt' else 'aboard-sdk')
    run([go, 'build', *GO_BUILD_FLAGS, '-o', cli, './cmd/aboard-sdk'], sdk_dir, env)
    return cli


def build_descriptor(go, directory, env, pin, platform):
    directory.mkdir()
    for name in ('go.mod', 'main.go'):
        shutil.copyfile(ROOT / 'descriptor' / name, directory / name)
    (directory / 'pin.json').write_bytes(pin)
    system, arch = platform.split('-')
    worker = directory / ('worker.exe' if system == 'windows' else 'worker')
    run([go, 'build', *GO_BUILD_FLAGS, '-o', worker, '.'], directory, dict(env, GOOS=system, GOARCH=arch))
    return worker


def manifest_for(platform):
    return {'format': 'aboard.plugin.v2', 'id': DOMAIN_ID, 'version': VERSION, 'publisher': 'aboard',
            'source': 'aboard-plugins/agents/runtime', 'license': 'LicenseRef-Aboard-Internal',
            'platform': platform, 'actions': [], 'domains': [DOMAIN]}


def build(go, sdk_zip, sdk_pin, archive, pin_path, output):
    pin = read_json(pin_path.read_bytes())
    verified = verify(archive, pin)
    require(verified['assetId'] == ASSET_ID, 'wrong Agent asset')
    platform = pin['platform']
    expected = manifest_for(platform)
    output = output.resolve()
    output.parent.mkdir(parents=True, exist_ok=True)
    require(not output.exists(), 'domain output already exists')

    with scratch('.agent-domain-', output.parent) as work:
        cache = work / 'cache'
        cache.mkdir()
        env = dict(os.environ, GOENV='off', GOWORK='off', GOFLAGS='', GOTOOLCHAIN='local', GOTELEMETRY='off',
                   GOPATH=str(work / 'gopath'), GOMODCACHE=str(work / 'mods'), GOCACHE=str(cache), GOPROXY='off',
                   GOSUMDB='off', GOVCS='*:off', GOOS='', GOARCH='', GOAMD64='v1', CGO_ENABLED='0')
        go_version = run([go, 'version'], work, env).decode().split()
        require(go_version[:3] == ['go', 'version', GO_VERSION], f'use the pinned {GO_VERSION} toolchain')
        cli = sdk_cli(go, sdk_zip, sdk_pin, work, env)
        pin_bytes = json_bytes(pin)
        worker = build_descriptor(go, work / 'first', env, pin_bytes, platform)
        second = build_descriptor(go, work / 'second', env, pin_bytes, platform)
        require(worker.read_bytes() == second.read_bytes(), 'descriptor differs across independent source directories')
        worker_pin = known_digest(worker)
        host_platform = run([go, 'env', 'GOHOSTOS', 'GOHOSTARCH'], work, env).decode().splitlines()
        probed = '-'.join(host_platform) == platform
        if probed:
            worker_env = {key: os.environ[key] for key in ('SystemRoot', 'WINDIR') if key in os.environ}
            result = subprocess.run([worker], cwd=work, env=worker_env, stdin=subprocess.DEVNULL,
                                    capture_output=True, check=True, timeout=10)
            require(result.stdout == pin_bytes and not result.stderr, 'descriptor returned a different asset pin')
        manifest = work / 'manifest.json'
        manifest.write_bytes(json_bytes(expected))
        filename = f'{DOMAIN_ID}-{VERSION}-{platform}.zip'
        package = work / filename
        packed = run([cli, 'pack', '-manifest', manifest, '-worker', worker, '-out', package], work, env)
        package_pin = known_digest(package)
        require(packed.strip().decode('ascii') == package_pin, 'SDK pack returned the wrong archive digest')
        repeat = work / f'repeat-{filename}'
        run([cli, 'pack', '-manifest', manifest, '-worker', second, '-out', repeat], work, env)
        require(package.read_bytes() == repeat.read_bytes(), 'v2 package differs across independent workers')
        with ZipFile(package) as zip_file:
            require(zip_file.namelist() == ['manifest.json', worker.name] and
                    zip_file.read(worker.name) == worker.read_bytes() and
                    read_json(zip_file.read('manifest.json')) == expected | {'workerSha256': worker_pin},
                    'v2 domain archive content mismatch')
        run([cli, 'validate', '-package', package, '-sha256', package_pin], work, env)

        output.mkdir(exist_ok=False)
        os.rename(package, output / filename)
        (output / 'pin.json').write_bytes(pin_bytes)
        result = {'platform': platform, 'packageId': DOMAIN_ID, 'version': VERSION, 'archive': filename,
                  'archiveSha256': package_pin, 'workerSha256': worker_pin, 'sdkArchiveSha256': sdk_pin,
                  'goVersion': GO_VERSION, 'assetArchiveSha256': pin['archiveSha256'],
                  'workerProbedNatively': probed}
        (output / 'build.json').write_bytes(json_bytes(result))
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--go', default='go')
    parser.add_argument('--sdk-zip', type=Path, required=True)
    parser.add_argument('--sdk-sha256', required=True)
    parser.add_argument('--asset-archive', type=Path, required=True)
    parser.add_argument('--asset-pin', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    result = build(args.go, args.sdk_zip, args.sdk_sha256, args.asset_archive, args.asset_pin, args.out)
    print(json_bytes(result).decode().rstrip())


if __name__ == '__main__':
    main()
