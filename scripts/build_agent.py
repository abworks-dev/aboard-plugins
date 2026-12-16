"""Build both agent versions offline. Refuse to overwrite a release."""
import argparse
from hashlib import sha256
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import zipfile

import build

PROJECT = Path('agents/support')
SDK = 'v0.10.0'
VERSIONS = ('1.0.0', '1.1.0')
MODULE = 'github.com/abworks-dev/aboard-plugins/agents/support'


def source(version):
    root = build.ROOT / PROJECT
    h = sha256(version.encode())
    for file in sorted(p for p in root.rglob('*') if p.is_file()):
        h.update(file.relative_to(root).as_posix().encode() + b'\0')
        h.update(sha256(file.read_bytes()).digest())
    return h.hexdigest()


def verify(out, version):
    name = f'aboard.agent.support-{version}-windows-amd64.zip'
    package = out / name
    digest = sha256(package.read_bytes()).hexdigest()
    build.require((out / (name + '.sha256')).read_bytes() == f'{digest}  {name}\n'.encode(), 'checksum')
    with zipfile.ZipFile(package) as z:
        build.require(z.namelist() == ['manifest.json', 'adapter.exe', 'agent.json'], 'archive entries')
        descriptor = json.loads(z.read('manifest.json'))
        manifest = descriptor['manifest']
        profile = json.loads(z.read('agent.json'))
        build.require(descriptor['sdk'] == SDK and descriptor['protocol'] == 'aboard.agent-adapter/1' and
                      descriptor['imageSha256'] == sha256(z.read('adapter.exe')).hexdigest(), 'executor')
        build.require(manifest['package']['version'] == version and source(version) in manifest['package'].values()
                      and not manifest['contributions'] and manifest['extensions']['tool'] == 'none'
                      and manifest['extensions']['node'] == 'none', 'manifest')
        first = version == VERSIONS[0]
        build.require(manifest['slot'] == 'agent' and manifest['contract'] == 'agent.adapter.v1' and
                      manifest['package']['packageId'] == 'aboard.agent.support' and 'agent' not in manifest and
                      profile['format'] == 'aboard.agent.v1' and profile['runtime'] == ('pi' if first else 'eino') and
                      profile['layout'] == ('conversation' if first else 'review') and
                      profile['tools'] == ['read_resource_version'] + ([] if first else ['search_knowledge', 'calculate']) and
                      set(profile) == {'format','runtime','layout','role','instructions','example','tools'}, 'agent profile')
        print(version, digest, descriptor['imageSha256'], source(version))


def files(root):
    return {p.relative_to(root): sha256(p.read_bytes()).digest() for p in root.rglob('*') if p.is_file()}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, default=build.ROOT / 'dist-agent')
    parser.add_argument('--initialize-sums', action='store_true')
    parser.add_argument('--verify-clean', action='store_true')
    args = parser.parse_args()
    out = args.out.resolve()
    for version in VERSIONS:
        target = out / ('support-' + version)
        build.build(target, args.initialize_sums and version == VERSIONS[0], project=build.ROOT / PROJECT,
                    version=SDK, validate=lambda d: verify(d, version),
                    flags_for=lambda: f'-X {MODULE}.Version={version} -X {MODULE}.SourceDigest={source(version)}')
        reference = build.ROOT / 'delivery' / target.name
        if reference.is_dir() and target != reference:
            build.require(files(reference) == files(target), 'drift from delivered agent')
    if args.verify_clean:
        with tempfile.TemporaryDirectory() as tmp:
            clean = Path(tmp)
            shutil.copytree(build.ROOT / PROJECT, clean / PROJECT)
            for name in ('scripts/build.py', 'scripts/check_package.py', 'scripts/build_agent.py',
                         'agent.lock.json', f'deps/pluginsdk-{SDK}.zip'):
                (clean / name).parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(build.ROOT / name, clean / name)
            subprocess.run([sys.executable, '-B', 'scripts/build_agent.py'], cwd=clean, check=True)
            for version in VERSIONS:
                target = 'support-' + version
                build.require(files(out / target) == files(clean / 'dist-agent' / target), 'isolated rebuild')
            print('clean standalone agent builds matched both releases')


if __name__ == '__main__':
    main()
