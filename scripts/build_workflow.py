"""Rebuild the two historical order settlement packages offline."""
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

PROJECT = Path('workflows/settlement')
SDK = 'v0.9.0'
VERSIONS = ('1.0.0', '1.1.0')
MODULE = 'github.com/abworks-dev/aboard-plugins/workflows/settlement'
HISTORICAL_INPUTS = ('cmd/pack/main.go', 'cmd/worker/main.go', 'go.mod', 'go.sum', 'settlement.go', 'settlement_test.go')


def source(version):
    root = build.ROOT / PROJECT
    h = sha256(version.encode())
    for name in HISTORICAL_INPUTS:
        file = root / name
        build.require(file.resolve() == file and file.is_file(), 'missing or linked historical input')
        h.update(name.encode() + b'\0')
        h.update(sha256(file.read_bytes()).digest())
    return h.hexdigest()


def verify(out, version):
    name = f'aboard.workflow.settlement-{version}-windows-amd64.zip'
    package = out / name
    digest = sha256(package.read_bytes()).hexdigest()
    build.require((out / (name + '.sha256')).read_bytes() == f'{digest}  {name}\n'.encode(), 'checksum')
    with zipfile.ZipFile(package) as z:
        build.require(z.namelist() == ['manifest.json', 'compute.exe', 'workflow.json'], 'archive entries')
        descriptor = json.loads(z.read('manifest.json'))
        manifest = descriptor['manifest']
        flow = json.loads(z.read('workflow.json'))
        build.require(descriptor['sdk'] == SDK and descriptor['protocol'] == 'aboard.compute/1' and
                      descriptor['imageSha256'] == sha256(z.read('compute.exe')).hexdigest(), 'executor')
        build.require(manifest['package']['version'] == version and source(version) in manifest['package'].values()
                      and not manifest['contributions'] and manifest['extensions']['tool'] == 'none'
                      and manifest['extensions']['node'] == 'calculate', 'manifest')
        first = version == VERSIONS[0]
        expected = [('units', 3), ('deduct', 200)] + ([] if first else [('fee', 500)]) + [('split', 2)]
        build.require(flow == {'format': 'aboard.workflow.v1', 'layout': 'columns' if first else 'vertical',
                              'nodes': [dict(kind=k, initial=v, places=2) for k, v in expected]}, 'workflow')
        print(version, digest, descriptor['imageSha256'], source(version))


def files(root):
    return {p.relative_to(root): sha256(p.read_bytes()).digest() for p in root.rglob('*') if p.is_file()}


def copy_inputs(project):
    for name in HISTORICAL_INPUTS:
        src = build.ROOT / PROJECT / name
        build.require(src.resolve() == src and src.is_file(), 'missing or linked historical input')
        target = project / name
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(src, target)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, default=build.ROOT / 'dist-workflow')
    parser.add_argument('--version', choices=VERSIONS, required=True)
    parser.add_argument('--initialize-sums', action='store_true')
    parser.add_argument('--verify-clean', action='store_true')
    args = parser.parse_args()
    out = args.out.resolve()
    version = args.version
    target = out / ('settlement-' + version)
    with tempfile.TemporaryDirectory(prefix='aboard-settlement-v1-') as tmp:
        project = Path(tmp)
        copy_inputs(project)
        build.build(target, args.initialize_sums, project=project,
                     version=SDK, validate=lambda d: verify(d, version),
                     flags_for=lambda: f'-X {MODULE}.Version={version} -X {MODULE}.SourceDigest={source(version)}')
    reference = build.ROOT / 'delivery' / target.name
    if reference.is_dir() and target != reference:
        build.require(files(reference) == files(target), 'drift from delivered workflow')
    if args.verify_clean:
        with tempfile.TemporaryDirectory() as tmp:
            clean = Path(tmp)
            copy_inputs(clean / PROJECT)
            for name in ('scripts/build.py', 'scripts/check_package.py', 'scripts/build_workflow.py',
                         'workflow.lock.json', f'deps/pluginsdk-{SDK}.zip'):
                (clean / name).parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(build.ROOT / name, clean / name)
            subprocess.run([sys.executable, '-B', 'scripts/build_workflow.py', '--version', version], cwd=clean, check=True)
            build.require(files(target) == files(clean / 'dist-workflow' / target.name), 'isolated rebuild')
            print('clean standalone workflow build matched the frozen release')


if __name__ == '__main__':
    main()
