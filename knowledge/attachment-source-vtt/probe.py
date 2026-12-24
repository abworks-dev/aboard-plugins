"""Exercise a packaged WebVTT Source through its public Knowledge frames."""

from base64 import b64encode
from hashlib import sha256
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
from zipfile import ZipFile

VERSION = 'aboard.knowledge-runtime/1'
CONFIG = 'a' * 64
GENERATION = 'generation-vtt-probe'
VTT = ('WEBVTT\n\nintro\n00:00:00.500 --> 00:00:02.000\n售后校验\n\n'
       '00:03.000 --> 00:04.250\n退款条款\n').encode()


def require(condition, message):
    if not condition:
        raise ValueError(message)


def frame(archive_digest, raw=VTT, **changes):
    source = dict(workspaceId='workspace-vtt-probe', principalId='principal-vtt-probe',
                  sourceId='source-vtt-probe', version=3, inputDigest=sha256(raw).hexdigest(),
                  packageDigest=archive_digest, configDigest=CONFIG, kind='vtt', allowedStart=0,
                  allowedEnd=len(raw), raw=b64encode(raw).decode(), budget=dict(maxBytes=len(raw), maxResults=2, timeout=0))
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
    got = invoke(request, 'valid VTT')
    expected_units = [
        dict(unitId='cue-000001', text='售后校验',
             location=dict(kind='subtitle-cue', cueOccurrence=1, cueId='intro', startMs=500, endMs=2000)),
        dict(unitId='cue-000002', text='退款条款',
             location=dict(kind='subtitle-cue', cueOccurrence=2, startMs=3000, endMs=4250)),
    ]
    source = request['source']
    expected = dict(generationId=GENERATION, sourceId=source['sourceId'], version=source['version'],
                    inputDigest=source['inputDigest'], packageDigest=package_digest, configDigest=CONFIG,
                    document=dict(contract='aboard.knowledge.source/1', kind='vtt', inputSha256=source['inputDigest'],
                                  inputBytes=len(VTT), adapter='aboard.knowledge.source.vtt.v1', units=expected_units),
                    parserVersion='vtt/1', summary='parsed 2 subtitle cues')
    require(got.get('status') == 'ok' and got.get('source') == expected and 'error' not in got,
            'valid VTT: worker returned different document provenance or coordinates')

    # Local time map is deliberately not interpreted as a host media clock.
    mapped = b'WEBVTT\nX-TIMESTAMP-MAP=LOCAL:00:00:00.000,MPEGTS:900000\n\n00:00.000 --> 00:01.000\ncue\n'
    cases = {
        'missing workspace': frame(package_digest, workspaceId=''),
        'missing principal': frame(package_digest, principalId=''),
        'invalid source identity': frame(package_digest, sourceId='path/source'),
        'invalid source version': frame(package_digest, version=0),
        'input digest mismatch': frame(package_digest, inputDigest='b' * 64),
        'package digest mismatch': frame(package_digest, packageDigest='c' * 64),
        'configuration digest mismatch': frame(package_digest, configDigest='d' * 64),
        'partial byte range': frame(package_digest, allowedStart=1),
        'wrong source kind': frame(package_digest, kind='srt'),
        'byte budget exceeded': frame(package_digest, budget=dict(maxBytes=len(VTT) - 1, maxResults=2, timeout=0)),
        'cue budget exceeded': frame(package_digest, budget=dict(maxBytes=len(VTT), maxResults=1, timeout=0)),
        'invalid source time order': frame(package_digest, raw=VTT.replace(b'00:03.000', b'00:00.000')),
        'invalid source grammar': frame(package_digest, raw=b'1\n00:00:00,000 --> 00:00:01,200\ncaption'),
        'invalid UTF-8': frame(package_digest, raw=VTT + b'\xff'),
        'unsupported time map': frame(package_digest, raw=mapped, budget=dict(maxBytes=len(mapped), maxResults=2, timeout=0)),
    }
    for name, payload in cases.items():
        invoke(payload, name, status='error')
    crowded = b'00:00.000 --> 00:00.001\na\n\n' * 12000
    payload = frame(package_digest, raw=b'WEBVTT\n\n' + crowded, budget=dict(maxBytes=len(crowded) + 8, maxResults=12000, timeout=0))
    answer = invoke(payload, 'result frame budget exceeded', status='error')
    require(answer['error'] == 'VTT source result exceeds the Knowledge frame budget', 'result frame budget: different failure')
    invoke(dict(request, operation='index'), 'wrong operation', malformed=True)
    invoke(dict(request, index={}), 'mixed operation payload', malformed=True)
    invoke(dict(request, unexpected=True), 'unknown frame property', malformed=True)
    return probes


def probe(package, platform, scratch, *, linux=False):
    with ZipFile(package) as archive:
        require(('worker.exe' if platform == 'windows-amd64' else 'worker') in archive.namelist(), 'worker absent from package')
    pin = sha256(package.read_bytes()).hexdigest()
    if not linux:
        scratch.mkdir()
        return probe_worker(worker_from(package, pin, scratch, platform), pin, platform)
    # Windows Python can invoke the pinned distribution without installing anything in it.
    scratch.mkdir()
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
