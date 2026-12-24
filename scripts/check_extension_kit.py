"""Exercise the pinned Host author API with author-owned definitions offline."""
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
from tempfile import TemporaryDirectory
from zipfile import ZipFile

ROOT = Path(__file__).resolve().parents[1]
FILES = {'go.mod', 'README.md', 'impact.go', 'policy.go', 'impact_test.go', 'policy_test.go'}
DEFINITIONS = ('2.0.0/order.flow.json', '2.0.0/support.role.json',
               '2.1.0/reading.flow.json', '2.1.0/quantity.flow.json')


def verified_source():
    deps = ROOT / 'deps'
    lock = json.loads((deps / 'extension-kit.lock.json').read_bytes())
    version, digest = lock['version'], lock['sha256']
    if (lock['owner'] != 'abworks-dev/aboard-host' or version != 'v1-rc.1' or
            not re.fullmatch('[0-9a-f]{64}', digest) or
            lock['archive'] != f'plugin-extension-kit-{version}-{digest[:12]}.zip'):
        raise ValueError('invalid extension kit reference')
    path = deps / lock['archive']
    if path.resolve() != path or path.stat().st_size > 256 * 1024:
        raise ValueError('unexpected archive path or size')
    raw = path.read_bytes()
    if hashlib.sha256(raw).hexdigest() != digest:
        raise ValueError('extension kit digest mismatch')
    with ZipFile(io.BytesIO(raw)) as bundle:
        if len(bundle.namelist()) != len(FILES) or set(bundle.namelist()) != FILES:
            raise ValueError('unexpected extension kit contents')
        return {name: bundle.read(name) for name in FILES}


def check(run_dir):
    files = verified_source()
    with TemporaryDirectory(dir=run_dir, prefix='extension-') as tmp:
        work = Path(tmp).resolve()
        for name, content in files.items():
            (work / name).write_bytes(content)
        for source in [ROOT / 'scripts/extension_cases_test.go', *(ROOT / 'definitions' / p for p in DEFINITIONS)]:
            if source.resolve() != source:
                raise ValueError('linked author input')
            shutil.copyfile(source, work / source.name)
        env = dict(os.environ, GOENV='off', GOTOOLCHAIN='local', GOWORK='off', GOPROXY='off',
                   GOFLAGS='', CGO_ENABLED='0', GOSUMDB='off', GOMODCACHE=str(work / 'modcache'),
                   GOTELEMETRY='off', GOPATH=str(work / 'gopath'))
        if subprocess.check_output(['go', 'env', 'GOVERSION'], cwd=work, env=env).strip() != b'go1.27.3':
            raise ValueError('expected local Go 1.27.3')
        subprocess.run(['go', 'test', '-mod=readonly', '-count=1', '-v', '.'], cwd=work, env=env, check=True)
