"""Test Source, Index and Retrieval archives without installing them."""

import argparse
from base64 import b64encode
from copy import deepcopy
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import tempfile
from zipfile import ZipFile

VERSION = 'aboard.knowledge-runtime/1'
CONFIG = 'a' * 64
RETRIEVAL_CONFIG = 'b' * 64
GENERATION = 'generation-attachment-probe'
SRT = ('1\r\n00:00:00,000 --> 00:00:01,200\r\n售后校验\r\n\r\n'
       '2\r\n00:00:01,200 --> 00:00:02,400\r\n退款条款\r\n').encode()


def require(condition, message):
    if not condition:
        raise ValueError(message)


def worker_from(path, expected, scratch, name):
    require(sha256(path.read_bytes()).hexdigest() == expected, f'{name}: unexpected archive SHA-256')
    with ZipFile(path) as archive:
        manifest = json.loads(archive.read('manifest.json'))
        require(manifest['platform'] == 'windows-amd64', f'{name}: expected a Windows amd64 candidate')
        binary = archive.read('worker.exe')
    require(sha256(binary).hexdigest() == manifest['workerSha256'], f'{name}: unexpected worker SHA-256')
    worker = scratch / f'{name}.exe'
    worker.write_bytes(binary)
    return worker


def invoke(worker, operation, pin, configuration, value):
    frame = dict(version=VERSION, operation=operation, generation=GENERATION,
                 packageDigest=pin, configurationDigest=configuration, **{operation: value})
    env = {key: os.environ[key] for key in ('SystemRoot', 'WINDIR') if key in os.environ}
    result = subprocess.run([worker], cwd=worker.parent, env=env, timeout=15,
                            input=(json.dumps(frame, separators=(',', ':')) + '\n').encode(), capture_output=True)
    require(not result.returncode and not result.stderr and result.stdout.endswith(b'\n') and result.stdout.count(b'\n') == 1,
            f'{worker.stem}: wrong process response')
    response = json.loads(result.stdout)
    require(all(response.get(key) == frame[key] for key in ('version', 'operation', 'generation', 'packageDigest', 'configurationDigest')),
            f'{worker.stem}: response binding differs')
    return response


def parse_source(worker, pin):
    request = dict(workspaceId='workspace-attachment-probe', principalId='principal-attachment-probe',
                   sourceId='source-attachment-probe', version=3, inputDigest=sha256(SRT).hexdigest(),
                   packageDigest=pin, configDigest=CONFIG, kind='srt', allowedStart=0, allowedEnd=len(SRT),
                   raw=b64encode(SRT).decode(), budget=dict(maxBytes=len(SRT), maxResults=2, timeout=0))
    parsed = invoke(worker, 'source', pin, CONFIG, request)
    require(parsed['status'] == 'ok' and parsed['source']['document']['kind'] == 'srt', 'SRT Source did not return a subtitle document')
    document = parsed['source']['document']
    require(document['inputBytes'] == len(SRT) and document['inputSha256'] == request['inputDigest'] and
            [unit['location']['kind'] for unit in document['units']] == ['subtitle-cue'] * 2,
            'SRT Source lost the original digest, size or location')
    version = dict(sourceId=request['sourceId'], version=request['version'], contentDigest='c' * 64)
    return dict(source=version, document=document)


def project_attachment(source):
    projected = deepcopy(source)
    projected['document']['kind'] = 'existing'
    for unit in projected['document']['units']:
        unit['location'] = dict(kind='existing-text')
    return projected


def build_index(worker, pin, source):
    binding = dict(generationId=GENERATION, sources=[source['source']], packageDigest=pin,
                   configDigest=CONFIG, format='terms-v1', state='building',
                   budget=dict(maxBytes=1024, maxResults=10, timeout=0))
    return invoke(worker, 'index', pin, CONFIG, dict(generation=binding, documents=[source])), binding


def retrieve(worker, pin, index_result, binding, source):
    artifact = index_result['index']['artifact']
    require(index_result['status'] == 'ok' and index_result['index']['state'] == 'ready' and
            index_result['index']['indexDigest'] == artifact['indexDigest'], 'Index did not return a ready artifact')
    units = {unit['unitId']: unit for unit in source['document']['units']}
    require(len(artifact['entries']) == len(units), 'Index changed unit coverage')
    for entry in artifact['entries']:
        unit = units[entry['unitId']]
        require(entry['sourceId'] == source['source']['sourceId'] and entry['version'] == source['source']['version'] and
                entry['text'] == unit['text'] and entry['start'] == 0 and entry['end'] == len(unit['text'].encode()),
                'Index changed source version, unit text or UTF-8 byte range')
    retrieval = dict(workspaceId='workspace-attachment-probe', principalId='principal-attachment-probe',
                     query='款', limit=3, allowed=[source['source']], generation=dict(binding, state='published'),
                     packageDigest=binding['packageDigest'], configDigest=binding['configDigest'],
                     budget=dict(maxBytes=1024, maxResults=10, timeout=0), index=artifact)
    response = invoke(worker, 'retrieval', pin, RETRIEVAL_CONFIG, retrieval)
    candidates = response['retrieval']['candidates'] if response['status'] == 'ok' else []
    require(len(candidates) == 1, 'frozen Retrieval did not accept the untouched Index artifact')
    candidate = candidates[0]
    require(candidate['sourceId'] == source['source']['sourceId'] and candidate['version'] == source['source']['version'] and
            candidate['unitId'] == 'cue-000002' and (candidate['start'], candidate['end']) == (3, 6) and
            (candidate['packageDigest'], candidate['configDigest']) == (binding['packageDigest'], binding['configDigest']),
            'Retrieval did not preserve the Index binding and original source unit')
    unit = units[candidate['unitId']]
    require(unit['text'].encode()[candidate['start']:candidate['end']].decode() == candidate['text'] == '款' and
            unit['location'] == dict(kind='subtitle-cue', cueOccurrence=2, cueId='2', startMs=1200, endMs=2400),
            'candidate failed the exact UTF-8 span or original subtitle location check')
    rejected = invoke(worker, 'retrieval', pin, RETRIEVAL_CONFIG, dict(retrieval, packageDigest=pin))
    require(rejected['status'] == 'error', 'Retrieval accepted its outer package lock as the inner Index lock')
    return dict(indexFormat=artifact['format'], indexDigest=artifact['indexDigest'], byteRange=[3, 6],
                location=unit['location'], mismatchedInnerBinding='error')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ('source', 'index', 'prior-index', 'retrieval'):
        parser.add_argument(f'--{name}', type=Path, required=True)
        parser.add_argument(f'--{name}-sha256', required=True)
    parser.add_argument('--scratch-parent', type=Path, required=True)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix='.index-probe-', dir=args.scratch_parent.resolve()) as temp:
        scratch = Path(temp)
        source_worker = worker_from(args.source, args.source_sha256, scratch, 'source')
        new_index = worker_from(args.index, args.index_sha256, scratch, 'index')
        prior_index = worker_from(args.prior_index, args.prior_index_sha256, scratch, 'prior-index')
        retrieval = worker_from(args.retrieval, args.retrieval_sha256, scratch, 'retrieval')
        original = parse_source(source_worker, args.source_sha256)
        projected = project_attachment(original)
        matrix = {}
        for label, worker, pin, document in (
            ('subtitle_new_index', new_index, args.index_sha256, original),
            ('projection_new_index', new_index, args.index_sha256, projected),
            ('projection_prior_index', prior_index, args.prior_index_sha256, projected),
        ):
            ready, binding = build_index(worker, pin, document)
            matrix[label] = retrieve(retrieval, args.retrieval_sha256, ready, binding, original)
        rejected, _ = build_index(prior_index, args.prior_index_sha256, original)
        require(rejected['status'] == 'error' and rejected.get('index', {}).get('state') != 'ready',
                'frozen Index accepted a real subtitle document')
        matrix['subtitle_prior_index'] = dict(status=rejected['status'], reason=rejected.get('error'))
        require(matrix['subtitle_new_index']['indexDigest'] == matrix['projection_new_index']['indexDigest'],
                'location-preserving and text-only requests changed the derived artifact bytes')
        pins = dict(source=args.source_sha256, index=args.index_sha256,
                    priorIndex=args.prior_index_sha256, retrieval=args.retrieval_sha256)
        print(json.dumps(dict(packageSHA256=pins, inputSHA256=sha256(SRT).hexdigest(),
                              sourceVersion=original['source'], matrix=matrix), indent=2))


if __name__ == '__main__':
    main()
