"""Verify the locked public Host module contract and exercise it offline."""
import hashlib
import io
import json
from pathlib import Path
import re
import subprocess
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
FILES = {
    'USAGE.txt', 'modules.json', 'bindings/host_compatibility.json', 'bindings/host.ts',
    'bindings/host_digest.ts', 'bindings/host_runtime.d.mts', 'bindings/host_runtime.mjs',
    'pluginsdk/modules.test.mjs', 'testdata/contracts/plugin-modules.json',
}


def verify_bytes(raw, expected, subject):
    if hashlib.sha256(raw).hexdigest() != expected:
        raise ValueError(f'{subject}: digest mismatch')


def check(run_dir):
    lock = json.loads((ROOT / 'module-contract.lock.json').read_bytes())
    version, digest = lock['version'], lock['sha256']
    if not re.fullmatch(r'v[0-9]+-rc\.[0-9]+', version) or not re.fullmatch('[0-9a-f]{64}', digest):
        raise ValueError('invalid module contract lock')
    relative = f'deps/plugin-modules-{version}-{digest[:12]}.zip'
    if lock['owner'] != 'abworks-dev/aboard-host' or lock['archive'] != relative:
        raise ValueError('unexpected module contract origin')
    archive = ROOT / relative
    if archive.resolve() != archive or archive.stat().st_size > 2 << 20:
        raise ValueError('invalid module contract archive')
    raw = archive.read_bytes()
    verify_bytes(raw, digest, 'module contract archive')
    with zipfile.ZipFile(io.BytesIO(raw)) as bundle:
        if len(bundle.namelist()) != len(FILES) or set(bundle.namelist()) != FILES:
            raise ValueError('unexpected module contract files')
        compat_bytes = bundle.read('bindings/host_compatibility.json')
        verify_bytes(compat_bytes, lock['compatibilitySHA256'], 'compatibility manifest')
        compat = json.loads(compat_bytes)
        schema = json.loads(bundle.read('modules.json'))
        if compat['openapiSHA256'] != lock['openapiSHA256'] or schema['openapiSHA256'] != lock['openapiSHA256']:
            raise ValueError('unexpected OpenAPI fingerprint')
        for name in FILES - {'bindings/host_compatibility.json'}:
            if name.startswith('bindings/'):
                verify_bytes(bundle.read(name), compat['artifacts'][name], name)
        with tempfile.TemporaryDirectory(dir=run_dir, prefix='modules-') as folder:
            bundle.extractall(folder)
            subprocess.run(['node', '--test', 'pluginsdk/modules.test.mjs',
                            str(ROOT / 'scripts/test_module_contract.mjs')], cwd=folder, check=True)
