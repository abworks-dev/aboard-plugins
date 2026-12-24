"""Exercise a packaged TXT Source through its public Knowledge frames."""

from base64 import b64encode
from hashlib import sha256
import json
import os
from pathlib import Path
import shutil
import subprocess
from zipfile import ZipFile

VERSION = 'aboard.knowledge-runtime/1'
CONFIG = 'a' * 64
GENERATION = 'generation-txt-probe'
TXT = '\ufeff售后说明\r\n支持七天退换\r\n\r\n退款条款\n请核对订单编号\n'.encode('utf-8')


def require(condition, message):
    if not condition:
        raise ValueError(message)


def frame(archive_digest, raw=TXT, **changes):
    source = dict(workspaceId='workspace-txt-probe', principalId='principal-txt-probe',
                  sourceId='source-txt-probe', version=3, inputDigest=sha256(raw).hexdigest(),
                  packageDigest=archive_digest, configDigest=CONFIG, kind='txt', allowedStart=0,
                  allowedEnd=len(raw), raw=b64encode(raw).decode(), budget=dict(maxBytes=len(raw), maxResults=10, timeout=0))
    source.update(changes)
    return dict(version=VERSION, operation='source', generation=GENERATION,
                packageDigest=archive_digest, configurationDigest=CONFIG, source=source)


def worker_from(path, expected, scratch, platform):
    require(sha256(path.read_bytes()).hexdigest() == expected, 'unexpected archive SHA-256')
    with ZipFile(path) as archive:
        manifest = json.loads(archive.read('manifest.json'))
        require(manifest['platform'] == platform, 'unexpected target platform')
        binary = archive.read('worker.exe' if platform == 'windows-amd64' else 'worker')
    require(sha256(binary).hexdigest() == manifest['workerSha256'], 'unexpected worker SHA-256')
    worker = scratch / ('worker.exe' if platform == 'windows-amd64' else 'worker')
    worker.write_bytes(binary)
    if platform == 'linux-amd64':
        worker.chmod(0o700)
    return worker


def probe_worker(worker, package_digest, platform):
    env = {key: os.environ[key] for key in ('SystemRoot', 'WINDIR', 'PATH') if key in os.environ}
    probes = 0

    def invoke(payload, name, *, malformed=False, status=None):
        nonlocal probes
        data = (json.dumps(payload, separators=(',', ':')) + '\n').encode()
        result = subprocess.run([str(worker.resolve())], cwd=worker.parent, env=env, input=data, capture_output=True, timeout=10)
        if malformed:
            require(result.returncode != 0 and not result.stdout and not result.stderr, f'{name}: invalid request produced output')
            probes += 1
            return None
        require(result.returncode == 0 and not result.stderr and result.stdout.endswith(b'\n') and
                result.stdout.count(b'\n') == 1, f'{name}: worker did not emit one result')
        answer = json.loads(result.stdout)
        require(all(answer.get(key) == payload[key] for key in (
            'version', 'operation', 'generation', 'packageDigest', 'configurationDigest')),
                f'{name}: response binding differs')
        if status:
            require(answer.get('status') == status and answer.get('error') and 'source' not in answer,
                    f'{name}: worker returned a partial or successful source document')
        probes += 1
        return answer

    request = frame(package_digest)
    got = invoke(request, 'valid TXT')
    require(got.get('status') == 'ok' and 'error' not in got, 'valid TXT failed')
    src = got['source']
    units = src['document']['units']
    require(src['document']['kind'] == 'txt' and src['document']['adapter'] == 'aboard.knowledge.source.txt.v1' and
            src['parserVersion'] == 'txt/1' and len(units) == 2 and
            units[0]['unitId'] == 'block-000001' and units[0]['text'] == '售后说明\n支持七天退换' and
            units[0]['location']['kind'] == 'text-lines' and units[0]['location']['row'] == 1 and
            units[1]['unitId'] == 'block-000002' and units[1]['text'] == '退款条款\n请核对订单编号' and
            units[1]['location']['kind'] == 'text-lines' and units[1]['location']['row'] == 4,
            f'valid TXT unexpected provenance/units: {src}')

    cases = {
        'missing workspace': frame(package_digest, workspaceId=''),
        'invalid source id': frame(package_digest, sourceId='bad/id'),
        'input digest mismatch': frame(package_digest, inputDigest='b' * 64),
        'partial byte range': frame(package_digest, allowedStart=1),
        'wrong kind': frame(package_digest, kind='srt'),
        'byte budget exceeded': frame(package_digest, budget=dict(maxBytes=len(TXT) - 1, maxResults=10, timeout=0)),
        'unit budget exceeded': frame(package_digest, budget=dict(maxBytes=len(TXT), maxResults=1, timeout=0)),
        'invalid UTF-8': frame(package_digest, raw=TXT + b'\xff'),
        'nul byte': frame(package_digest, raw=b'hello\x00world'),
        'whitespace only': frame(package_digest, raw=b'  \r\n\t\n'),
    }
    for name, payload in cases.items():
        invoke(payload, name, status='error')

    invoke(dict(request, operation='index'), 'wrong operation', malformed=True)
    invoke(dict(request, index={}), 'mixed payload', malformed=True)
    invoke(dict(request, unexpected=True), 'unknown property', malformed=True)
    return probes


def probe(package, platform, scratch, *, linux=False):
    with ZipFile(package) as archive:
        require(('worker.exe' if platform == 'windows-amd64' else 'worker') in archive.namelist(), 'worker absent from package')
    pin = sha256(package.read_bytes()).hexdigest()
    scratch.mkdir()
    if not linux:
        return probe_worker(worker_from(package, pin, scratch, platform), pin, platform)
    shutil.copyfile(package, scratch / 'candidate.zip')
    shutil.copyfile(Path(__file__), scratch / 'probe.py')
    script = ('import hashlib,json,pathlib,sys; sys.path.insert(0,"."); import probe; '
              'r=pathlib.Path("."); package=r/"candidate.zip"; pin=hashlib.sha256(package.read_bytes()).hexdigest(); '
              'w=probe.worker_from(package,pin,r,"linux-amd64"); print(json.dumps({"probes":probe.probe_worker(w,pin,"linux-amd64")}))')
    result = subprocess.run(['wsl.exe', '-d', 'Ubuntu', '--exec', 'python3', '-B', '-c', script],
                            cwd=scratch, capture_output=True, timeout=60)
    if result.returncode != 0:
        raise ValueError(f'Linux worker probe failed ({result.returncode}): {result.stderr.decode(errors="replace")}')
    return json.loads(result.stdout)['probes']
