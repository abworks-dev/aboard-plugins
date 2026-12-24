"""Exercise a packaged Terms-V1 Retrieval worker over public Knowledge frames."""

from hashlib import sha256
import json
import os
from pathlib import Path
import shutil
import subprocess
from zipfile import ZipFile

VERSION = 'aboard.knowledge-runtime/1'
INDEX_PKG = '1' * 64
INDEX_CFG = '2' * 64
RETRIEVAL_CFG = 'b' * 64
FRAME_GENERATION = '3'
INDEX_GENERATION = '33333333-3333-4333-8333-333333333333'


def require(condition, message):
    if not condition:
        raise ValueError(message)


def seal_artifact(artifact):
    canonical = dict(
        generationId=artifact['generationId'],
        packageDigest=artifact['packageDigest'],
        configDigest=artifact['configDigest'],
        format=artifact['format'],
        indexDigest='',
        entries=artifact['entries'],
    )
    raw = json.dumps(canonical, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
    sealed = dict(canonical)
    sealed['indexDigest'] = sha256(raw).hexdigest()
    return sealed


def base_frame(package_digest, *, fmt='terms-v1', query='款', allowed=None, **overrides):
    sources = [
        dict(sourceId='source-a', version=1, contentDigest='a' * 64),
        dict(sourceId='source-b', version=2, contentDigest='c' * 64),
    ]
    entries = [
        dict(sourceId='source-a', version=1, unitId='u-1', start=0, end=len('售后校验'.encode()),
             text='售后校验', terms=['售', '后', '校', '验']),
        dict(sourceId='source-b', version=2, unitId='u-2', start=0, end=len('退款条款'.encode()),
             text='退款条款', terms=['退', '款', '条', '款']),
    ]
    artifact = seal_artifact(dict(generationId=INDEX_GENERATION, packageDigest=INDEX_PKG,
                                  configDigest=INDEX_CFG, format=fmt, entries=entries))
    retrieval = dict(
        workspaceId='workspace-retrieval-probe', principalId='principal-retrieval-probe',
        query=query, limit=5, allowed=sources if allowed is None else allowed,
        generation=dict(generationId=INDEX_GENERATION, sources=sources, packageDigest=INDEX_PKG,
                        configDigest=INDEX_CFG, format=fmt, state='published',
                        budget=dict(maxBytes=4096, maxResults=10, timeout=0)),
        packageDigest=INDEX_PKG, configDigest=INDEX_CFG,
        budget=dict(maxBytes=4096, maxResults=10, timeout=0),
        index=artifact,
    )
    retrieval.update(overrides)
    return dict(version=VERSION, operation='retrieval', generation=FRAME_GENERATION,
                packageDigest=package_digest, configurationDigest=RETRIEVAL_CFG, retrieval=retrieval)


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
        data = (json.dumps(payload, ensure_ascii=False, separators=(',', ':')) + '\n').encode('utf-8')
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
            require(answer.get('status') == status and answer.get('error') and 'retrieval' not in answer,
                    f'{name}: expected error status without retrieval payload')
        probes += 1
        return answer

    for fmt in ('terms-v1', 'index-v1'):
        req = base_frame(package_digest, fmt=fmt)
        got = invoke(req, f'valid {fmt}')
        cands = got['retrieval']['candidates']
        require(got['status'] == 'ok' and got['generation'] == FRAME_GENERATION and
                got['retrieval']['generationId'] == INDEX_GENERATION and len(cands) == 1 and
                cands[0]['generationId'] == INDEX_GENERATION and
                cands[0]['sourceId'] == 'source-b' and cands[0]['unitId'] == 'u-2' and
                (cands[0]['start'], cands[0]['end']) == (3, 6) and cands[0]['text'] == '款' and
                cands[0]['packageDigest'] == INDEX_PKG and cands[0]['configDigest'] == INDEX_CFG,
                f'{fmt}: unexpected retrieval hit')

    # Revoked source excluded cleanly
    revoked = invoke(base_frame(package_digest, allowed=[dict(sourceId='source-a', version=1, contentDigest='a' * 64)]),
                     'revoked source filtered')
    require(revoked['status'] == 'ok' and revoked['retrieval']['candidates'] == [], 'revoked source leaked')

    # Negative controls
    invoke(base_frame(package_digest, packageDigest=package_digest), 'outer pin used as inner lock', status='error')
    bad_art = base_frame(package_digest)
    bad_art['retrieval']['index']['indexDigest'] = 'f' * 64
    invoke(bad_art, 'tampered artifact digest', status='error')
    invoke(base_frame(package_digest, query='   '), 'blank query', status='error')
    invoke(base_frame(package_digest, allowed=[]), 'empty allowed set', status='error')
    invoke(base_frame(package_digest, budget=dict(maxBytes=4, maxResults=10, timeout=0)), 'byte budget exceeded', status='error')

    req = base_frame(package_digest)
    invoke(dict(req, operation='index'), 'wrong operation', malformed=True)
    invoke(dict(req, index={}), 'mixed payload', malformed=True)
    invoke(dict(req, unexpected=True), 'unknown property', malformed=True)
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
