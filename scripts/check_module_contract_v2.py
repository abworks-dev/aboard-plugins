"""Verify the locked V2 Host contract and author fixtures without adjacent sources."""
import hashlib
import io
import json
from pathlib import Path
import re
import subprocess
import tempfile
from zipfile import ZipFile

ROOT = Path(__file__).resolve().parents[1]
FILES = {'USAGE.txt', 'modules.json', 'bindings/host.ts', 'bindings/host_compatibility.json',
         'bindings/host_digest.ts', 'bindings/host_runtime.d.mts', 'bindings/host_runtime.mjs',
         'pluginsdk/modules-v2.test.mjs', 'testdata/contracts/plugin-modules-v2.json'}


def check(run_dir):
    deps = ROOT / 'deps'
    lock = json.loads((deps / 'plugin-modules-v2.lock.json').read_bytes())
    version, digest = lock['version'], lock['sha256']
    if (lock['owner'] != 'abworks-dev/aboard-host' or version != 'v2-rc.1' or
            not re.fullmatch('[0-9a-f]{64}', digest) or
            lock['archive'] != f'plugin-modules-{version}-{digest[:12]}.zip'):
        raise ValueError('invalid V2 contract lock')
    path = deps / lock['archive']
    if path.resolve() != path or path.stat().st_size > 2 << 20:
        raise ValueError('unexpected V2 archive path or size')
    raw = path.read_bytes()
    if hashlib.sha256(raw).hexdigest() != digest:
        raise ValueError('V2 contract digest mismatch')
    with ZipFile(io.BytesIO(raw)) as bundle:
        if set(bundle.namelist()) != FILES or len(bundle.namelist()) != len(FILES):
            raise ValueError('unexpected V2 contract files')
        compat_bytes = bundle.read('bindings/host_compatibility.json')
        compat = json.loads(compat_bytes)
        if hashlib.sha256(compat_bytes).hexdigest() != lock['compatibilitySHA256']:
            raise ValueError('compatibility manifest digest mismatch')
        if compat['openapiSHA256'] != lock['openapiSHA256']:
            raise ValueError('unexpected V2 OpenAPI fingerprint')
        for name in FILES - {'bindings/host_compatibility.json'}:
            if name.startswith('bindings/') and hashlib.sha256(bundle.read(name)).hexdigest() != compat['artifacts'][name]:
                raise ValueError('binding digest mismatch: ' + name)
        with tempfile.TemporaryDirectory(dir=run_dir, prefix='modules-v2-') as folder:
            bundle.extractall(folder)
            subprocess.run(['node', '--test', 'pluginsdk/modules-v2.test.mjs'], cwd=folder, check=True)
