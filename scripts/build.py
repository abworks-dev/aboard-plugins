"""Build from the pinned SDK archive using a fresh, offline Go module cache."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import zipfile

from check_package import verify

ROOT = Path(__file__).resolve().parents[1]
MODULE = 'github.com/abworks-dev/aboard-host/pluginsdk'
VERSION = 'v0.1.0'
DEMO = ROOT / 'examples/outline'


def require(ok, message):
    if not ok:
        raise ValueError(message)


def proxy(base, version=VERSION):
    engine = version in ('v0.11.0', 'v0.12.0')
    agent = engine or version == 'v0.10.0'
    workflow = agent or version == 'v0.9.0'
    compute = version == 'v0.2.0'
    frontend = version == 'v0.4.0'
    knowledge = frontend or version == 'v0.3.0'
    filename = {VERSION: 'sdk.lock.json', 'v0.2.0': 'compute.lock.json', 'v0.3.0': 'knowledge.lock.json', 'v0.4.0': 'frontend.lock.json', 'v0.5.0': 'extensions.lock.json', 'v0.6.0': 'models.lock.json', 'v0.7.0': 'business.lock.json', 'v0.8.0': 'automation.lock.json', 'v0.9.0': 'workflow.lock.json', 'v0.10.0': 'agent.lock.json', 'v0.11.0': 'engine.lock.json', 'v0.12.0': 'engine-auto.lock.json'}[version]
    lock = json.loads((ROOT / filename).read_bytes())
    protocol = 'aboard.workflow-engine/1' if engine else 'aboard.agent-adapter/1' if agent else 'aboard.compute/1' if compute or workflow else 'aboard.retrieval/2' if frontend else 'aboard.retrieval/1'
    require((lock['module'], lock['version'], lock['protocol']) == (MODULE, version, protocol), 'unexpected SDK')
    archive = ROOT / 'deps' / f'pluginsdk-{version}.zip'
    raw = archive.read_bytes()
    require(hashlib.sha256(raw).hexdigest() == lock['sha256'], 'SDK ZIP digest mismatch')
    dest = base / MODULE / '@v'
    dest.mkdir(parents=True)
    (dest / f'{version}.zip').write_bytes(raw)
    with zipfile.ZipFile(dest / f'{version}.zip') as z:
        prefix = f'{MODULE}@{version}/'
        expected = ['go.mod', 'process/archive.go', 'process/protocol.go', 'retrieval.go', 'testkit/retrieval.go']
        if engine:
            expected.extend(['engine.go', 'process/engine.go'])
        if agent:
            expected.extend(['agent.go', 'process/agent.go'])
        if workflow:
            expected.append('workflow.go')
        if workflow or version == 'v0.8.0':
            expected.append('automation.go')
        if workflow or version in ('v0.7.0','v0.8.0'):
            expected.append('business.go')
        if workflow or version in ('v0.6.0', 'v0.7.0', 'v0.8.0'):
            expected.append('model.go')
        if workflow or version in ('v0.5.0', 'v0.6.0', 'v0.7.0', 'v0.8.0'):
            expected.extend(['extensions.go', 'frontend.go', 'knowledge.go', 'compute.go', 'process/compute.go', 'testkit/compute.go'])
        if frontend:
            expected.append('frontend.go')
        if knowledge:
            expected.append('knowledge.go')
        if compute or knowledge:
            expected.extend(['compute.go', 'process/compute.go', 'testkit/compute.go'])
        require(sorted(z.namelist()) == [prefix + name for name in sorted(expected)], 'unexpected SDK content')
        (dest / f'{version}.mod').write_bytes(z.read(prefix + 'go.mod'))
    (dest / f'{version}.info').write_text(json.dumps({'Version': version, 'Time': '2026-12-14T00:00:00Z'}), encoding='utf8')
    print('verified SDK', version, lock['sha256'], flush=True)


def build(output, initialize, *, project=None, version=VERSION, validate=verify, mode='pack', flags_for=None):
    project = project or DEMO
    require(sys.platform == 'win32', 'the first supported target is Windows amd64')
    require(not output.exists(), 'use a fresh output directory')
    stage = ROOT / '.data'
    stage.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=stage) as temp:
        work = Path(temp)
        proxy(work / 'proxy', version)
        env = dict(os.environ, GOENV='off', GOWORK='off', GOFLAGS='', GOTOOLCHAIN='local',
                   GOPATH=str(work / 'gopath'), GOMODCACHE=str(work / 'mods'), GOPROXY=(work / 'proxy').as_uri(),
                   GONOPROXY='none', GOPRIVATE='', GOSUMDB='off', GOVCS='*:off', GOTELEMETRY='off',
                   GOOS='windows', GOARCH='amd64', GOAMD64='v1', CGO_ENABLED='0', GOCACHE=str(stage / 'build-cache'))

        def go(*args, read=False):
            p = subprocess.run(['go', *args], cwd=project, env=env, stdout=subprocess.PIPE if read else None, check=True)
            return p.stdout

        require(go('env', 'GOVERSION', read=True).strip() == b'go1.27.3', 'use Go 1.27.3 for the reproducible worker build')
        module = json.loads(go('mod', 'edit', '-json', read=True))
        require(not any(module.get(key) for key in ['Replace', 'Exclude', 'Tool', 'Toolchain']), 'local dependency override')
        require(module.get('Require') == [{'Path': MODULE, 'Version': version}], 'only the locked SDK is supported')
        require(project.resolve() == project and not any(p.resolve() != p for p in project.rglob('*')), 'linked author input')
        sums = project / 'go.sum'
        if initialize:
            require(not sums.exists(), 'refusing to overwrite go.sum')
            go('mod', 'download', MODULE + '@' + version)
        before = sums.read_bytes()
        go('mod', 'download', MODULE + '@' + version)
        require(sums.read_bytes() == before, 'module checksums changed')
        env['GOPROXY'] = 'off'
        go('mod', 'verify')
        extra = flags_for() if flags_for else ''
        if mode == 'check':
            go('vet', '-mod=readonly', './...')
            return
        go('test', '-mod=readonly', '-count=1', '-v', *(['-ldflags=' + extra] if extra else []), './...')
        if mode == 'test':
            return
        flags = ['build', '-mod=readonly', '-trimpath', '-buildvcs=false', ('-ldflags=-s -w -buildid= ' + extra).rstrip()]
        pack = work / 'pack.exe'
        go(*flags, '-o', str(pack), './cmd/pack')
        for i in (1, 2):
            image = work / f'worker{i}.exe'
            go(*flags, '-o', str(image), './cmd/worker')
            subprocess.run([pack, image, work / f'out{i}'], check=True, cwd=work, env=env)
        def files(directory):
            return {f.name: hashlib.sha256(f.read_bytes()).hexdigest() for f in directory.iterdir()}
        require(files(work / 'out1') == files(work / 'out2'), 'reproducibility failure')
        if flags_for:
            require(flags_for() == extra, 'inputs changed while building')
        validate(work / 'out1')
        output.parent.mkdir(parents=True, exist_ok=True)
        shutil.copytree(work / 'out1', output)
        print('verified reproducible build', output, flush=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', type=Path, default=ROOT / 'dist')
    parser.add_argument('--initialize-sums', action='store_true', help='only for the first receipt of the SDK')
    args = parser.parse_args()
    build(args.out.resolve(), args.initialize_sums)
