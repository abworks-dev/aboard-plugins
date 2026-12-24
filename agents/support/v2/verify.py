"""Rebuild and exercise both support role packages using the public SDK ZIP."""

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
PROFILES = ('pi', 'eino')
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
    info = dict(Version=VERSION, Time='2026-12-22T00:00:00Z')
    (destination / f'{VERSION}.info').write_text(json.dumps(info), encoding='utf-8')


def run(args, cwd, env):
    print(subprocess.list2cmdline(map(str, args)), flush=True)
    process = subprocess.run(args, cwd=cwd, env=env, stdout=subprocess.PIPE,
                             stderr=subprocess.STDOUT, encoding='utf-8')
    print(process.stdout, end='', flush=True)
    process.check_returncode()
    return process.stdout


def stage(project, profile):
    project.mkdir(parents=True)
    for name in ('go.mod', 'go.sum', 'main.go', 'main_test.go'):
        copyfile(SOURCE / name, project / name)
    for name in ('manifest.json', 'role-contribution.json', 'vectors.json'):
        copyfile(SOURCE / 'profiles' / profile / name, project / name)


def prepare_go(go, work, proxy, project):
    go_temp = work / 'go-tmp'
    go_temp.mkdir()
    env = dict(os.environ, GOENV='off', GOFLAGS='', GOTOOLCHAIN='local', GOWORK='off',
               GOPROXY=proxy.as_uri(), GONOPROXY='none', GOPRIVATE='', GOSUMDB='off',
               GOVCS='*:off', GOTELEMETRY='off', GOPATH=str(work / 'gopath'),
               GOMODCACHE=str(work / 'mods'), GOCACHE=str(work / 'cache'),
               GOTMPDIR=str(go_temp), TEMP=str(go_temp), TMP=str(go_temp),
               GOOS='windows', GOARCH='amd64', GOAMD64='v1', CGO_ENABLED='0')
    if run([go, 'version'], project, env).strip() != 'go version go1.27.2 windows/amd64':
        raise ValueError('use Go 1.27.2 for Windows amd64')
    module = json.loads(run([go, 'mod', 'edit', '-json'], project, env))
    if (module.get('Require') != [{'Path': MODULE, 'Version': VERSION}]
            or any(module.get(key) for key in ('Replace', 'Exclude', 'Tool', 'Toolchain'))):
        raise ValueError('module must use only the pinned SDK')
    sums = (project / 'go.sum').read_bytes()
    run([go, 'mod', 'download', '-modcacherw', f'{MODULE}@{VERSION}'], project, env)
    if (project / 'go.sum').read_bytes() != sums:
        raise RuntimeError('module checksums changed')
    env['GOPROXY'] = 'off'
    run([go, 'mod', 'verify'], project, env)
    return env


def build_round(go, work, proxy, variants):
    projects = {profile: work / profile for profile in variants}
    for profile, project in projects.items():
        stage(project, profile)
    first = next(iter(projects.values()))
    env = prepare_go(go, work, proxy, first)
    cli = work / 'aboard-sdk.exe'
    run([go, 'build', *BUILD_FLAGS, '-o', cli, f'{MODULE}/cmd/aboard-sdk'], first, env)
    results = {}
    for profile, project in projects.items():
        worker = project / 'worker.exe'
        run([go, 'build', *BUILD_FLAGS, '-o', worker, '.'], project, env)
        run([go, 'test', '-mod=readonly', '-count=1', '-v', '.'], project,
            dict(env, ABOARD_SUPPORT_WORKER=str(worker)))
        m = json.loads((project / 'manifest.json').read_text(encoding='utf-8'))
        package = project / f'{m["id"]}-{m["version"]}-windows-amd64.zip'
        packed = run([cli, 'pack', '-manifest', 'manifest.json', '-worker', worker, '-out', package], project, env)
        package_pin = sha256(package.read_bytes()).hexdigest()
        worker_pin = sha256(worker.read_bytes()).hexdigest()
        if packed.strip() != package_pin:
            raise RuntimeError('pack returned the wrong archive digest')
        inspected = run([cli, 'inspect', '-package', package, '-sha256', package_pin], project, env)
        if json.loads(inspected)['manifest']['workerSha256'] != worker_pin:
            raise RuntimeError('packaged manifest did not pin the tested worker')
        with ZipFile(package) as archive:
            if set(archive.namelist()) != {'manifest.json', 'worker.exe'}:
                raise RuntimeError('unexpected package contents')
            if sha256(archive.read('worker.exe')).hexdigest() != worker_pin:
                raise RuntimeError('archived worker differs from the tested executable')
        package_args = ['-package', package, '-sha256', package_pin]
        run([cli, 'validate', *package_args], project, env)
        run([cli, 'test', *package_args, '-vectors', 'vectors.json'], project, env)
        role = project / 'role-contribution.json'
        results[profile] = dict(package=package, role=role, worker_pin=worker_pin,
                                package_pin=package_pin, role_pin=sha256(role.read_bytes()).hexdigest(),
                                action=m['actions'][0])
    return results


def deliver(artifact, out, pin):
    path = out / artifact.name
    copyfile(artifact, path)
    path.with_name(path.name + '.sha256').write_text(f'{pin}  {path.name}\n', encoding='ascii', newline='\n')
    print(f'{pin}  {path}', flush=True)


def main():
    parser = ArgumentParser(description=__doc__)
    parser.add_argument('--go', default='go')
    parser.add_argument('--sdk-zip', required=True, type=Path)
    parser.add_argument('--out', required=True, type=Path)
    parser.add_argument('--profile', choices=PROFILES)
    args = parser.parse_args()
    variants = (args.profile,) if args.profile else PROFILES
    out = args.out.resolve()
    if out.exists():
        raise ValueError('use a new output directory')
    out.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(dir=out.parent, prefix='aboard-support-v2-') as tmp:
        work = Path(tmp)
        proxy = work / 'proxy'
        prepare_proxy(args.sdk_zip, proxy)
        first = build_round(args.go, work / 'first', proxy, variants)
        second = build_round(args.go, work / 'second', proxy, variants)
        for profile in variants:
            for key in ('package_pin', 'worker_pin', 'role_pin', 'action'):
                if first[profile][key] != second[profile][key]:
                    raise RuntimeError(f'{profile} {key} differs across clean rebuilds')
        if len(variants) > 1 and first[variants[0]]['action'] != first[variants[1]]['action']:
            raise RuntimeError('role variants must use the same action declaration')
        out.mkdir(parents=True)
        for profile, artifact in first.items():
            target = out / profile
            target.mkdir()
            print(f'{profile} worker SHA-256 {artifact["worker_pin"]}', flush=True)
            deliver(artifact['package'], target, artifact['package_pin'])
            deliver(artifact['role'], target, artifact['role_pin'])


if __name__ == '__main__':
    main()
