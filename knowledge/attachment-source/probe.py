"""Exercise the packaged SRT Source over the public Knowledge frames."""

from base64 import b64encode
from hashlib import sha256
import json
import os
import subprocess
from zipfile import ZipFile

VERSION = 'aboard.knowledge-runtime/1'
CONFIG = 'a' * 64
SRT = ('1\r\n00:00:00,000 --> 00:00:01,200\r\n售后校验\r\n\r\n'
       '2\r\n00:00:01,200 --> 00:00:02,400\r\n退款条款\r\n').encode()


def require(condition, message):
    if not condition:
        raise ValueError(message)


def frame(archive_digest, raw=SRT, **changes):
    source = dict(workspaceId='workspace-srt-probe', principalId='principal-srt-probe',
                  sourceId='source-srt-probe', version=3, inputDigest=sha256(raw).hexdigest(),
                  packageDigest=archive_digest, configDigest=CONFIG, kind='srt', allowedStart=0,
                  allowedEnd=len(raw), raw=b64encode(raw).decode(), budget=dict(maxBytes=len(raw), maxResults=2, timeout=0))
    source.update(changes)
    return dict(version=VERSION, operation='source', generation='generation-srt-probe',
                packageDigest=archive_digest, configurationDigest=CONFIG, source=source)


def probe(package, platform, directory):
    directory.mkdir()
    worker = directory / ('worker.exe' if platform == 'windows-amd64' else 'worker')
    with ZipFile(package) as archive:
        worker.write_bytes(archive.read(worker.name))
    if os.name != 'nt':
        worker.chmod(0o700)
    package_digest = sha256(package.read_bytes()).hexdigest()
    env = {key: os.environ[key] for key in ('SystemRoot', 'WINDIR') if key in os.environ}
    probes = 0

    def invoke(payload, name, *, malformed=False):
        nonlocal probes
        data = (json.dumps(payload, separators=(',', ':')) + '\n').encode()
        result = subprocess.run([worker], cwd=directory, env=env, input=data, capture_output=True, timeout=10)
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
        probes += 1
        return answer

    request = frame(package_digest)
    got = invoke(request, 'valid SRT')
    expected_units = [
        dict(unitId='cue-000001', text='售后校验',
             location=dict(kind='subtitle-cue', cueOccurrence=1, cueId='1', endMs=1200)),
        dict(unitId='cue-000002', text='退款条款',
             location=dict(kind='subtitle-cue', cueOccurrence=2, cueId='2', startMs=1200, endMs=2400)),
    ]
    source = request['source']
    expected = dict(generationId=request['generation'], sourceId=source['sourceId'], version=source['version'],
                    inputDigest=source['inputDigest'], packageDigest=package_digest, configDigest=CONFIG,
                    document=dict(contract='aboard.knowledge.source/1', kind='srt', inputSha256=source['inputDigest'],
                                  inputBytes=len(SRT), adapter='aboard.knowledge.source.srt.v1', units=expected_units),
                    parserVersion='srt/1', summary='parsed 2 subtitle cues')
    require(got.get('status') == 'ok' and got.get('source') == expected and 'error' not in got,
            'valid SRT: worker returned different document provenance or coordinates')

    cases = {
        'missing workspace': frame(package_digest, workspaceId=''),
        'missing principal': frame(package_digest, principalId=''),
        'invalid source identity': frame(package_digest, sourceId='path/source'),
        'invalid source version': frame(package_digest, version=0),
        'input digest mismatch': frame(package_digest, inputDigest='b' * 64),
        'package digest mismatch': frame(package_digest, packageDigest='c' * 64),
        'configuration digest mismatch': frame(package_digest, configDigest='d' * 64),
        'partial byte range': frame(package_digest, allowedStart=1),
        'wrong source kind': frame(package_digest, kind='vtt'),
        'byte budget exceeded': frame(package_digest, budget=dict(maxBytes=len(SRT) - 1, maxResults=2, timeout=0)),
        'cue budget exceeded': frame(package_digest, budget=dict(maxBytes=len(SRT), maxResults=1, timeout=0)),
        'invalid source timing': frame(package_digest, raw=SRT.replace(b'00:00:01,200', b'00:00:00,000', 1)),
        'invalid UTF-8': frame(package_digest, raw=SRT + b'\xff'),
    }
    for name, payload in cases.items():
        answer = invoke(payload, name)
        require(answer.get('status') == 'error' and answer.get('error') and 'source' not in answer,
                f'{name}: worker returned a partial or successful source document')
    crowded = b'1\n00:00:00,000 --> 00:00:00,001\na\n\n' * 12000
    payload = frame(package_digest, raw=crowded, budget=dict(maxBytes=len(crowded), maxResults=12000, timeout=0))
    answer = invoke(payload, 'result frame budget exceeded')
    require(answer.get('status') == 'error' and answer.get('error') == 'SRT source result exceeds the Knowledge frame budget'
            and 'source' not in answer, 'result frame budget: worker returned a partial response or a different failure')
    invoke(dict(request, operation='index'), 'wrong operation', malformed=True)
    invoke(dict(request, index={}), 'mixed operation payload', malformed=True)
    invoke(dict(request, unexpected=True), 'unknown frame property', malformed=True)
    return probes
