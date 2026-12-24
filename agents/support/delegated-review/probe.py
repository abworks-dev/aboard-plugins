"""Run the frozen Pi and Eino ADK processes with a local synthetic Host peer."""

import argparse
from hashlib import file_digest
import json
import os
from pathlib import Path
import platform
from queue import Queue
import subprocess
from tempfile import TemporaryDirectory
from threading import Thread
from uuid import uuid4
from zipfile import ZipFile

from deliver import check, digest, load, output, read_package, verify, wire


PINS = {
    'windows': {
        'pi_manifest': 'e5fb8512443e9a8e783f2949cba2e7b75a8c0e8a28f9e691a934e21522dfa7fd',
        'pi_pin': 'fb4ddf8b741fb207aa64b1a52d4fb0ecf9265bc3e440745aee5091f889b2421e',
        'eino_zip': '0d7d86e2b91b3af9e2196ea35ea253528d9b9570459517a64f7e6ad6eff9506d',
        'eino_worker': '99435d98d07dbd0f6ea382f4271b26c4eb2ed1311a207cff6b93b5c14da35337',
    },
    'linux': {
        'pi_manifest': 'c25dd2b52913d88b5636303318d3218a703bf2637812f8fbccf50ae5de801800',
        'pi_pin': 'cedc311073001224724c2705addd51a6bb40823204863510f2ef0f86cedba984',
        'eino_zip': '5d4c4bd8107fc41280beaec92c20648337b0fb31e5346ae43c45fa8e8b0127aa',
        'eino_worker': 'c361b0181e4a7aa2a61749565079c6c62a85d3f60c0832fc6be0f70dd9415004',
    },
}
MAX_FRAME = 4 * 1024 * 1024
TIMEOUT = 15


def uid():
    return str(uuid4())


def digest_file(path):
    with path.open('rb') as file:
        return file_digest(file, 'sha256').hexdigest()


def read_exact(pipe, size):
    result = bytearray()
    while len(result) < size:
        chunk = pipe.read(size - len(result))
        if not chunk:
            raise EOFError('worker closed its output')
        result.extend(chunk)
    return bytes(result)


def read_frames(pipe, events):
    try:
        while True:
            size = int.from_bytes(read_exact(pipe, 4), 'big')
            check(0 < size <= MAX_FRAME, 'invalid runtime frame length')
            events.put(load(read_exact(pipe, size)))
    except (EOFError, OSError, ValueError) as exc:
        events.put(exc)


class Peer:
    def __init__(self, argv, work, selection):
        self.argv = argv
        self.work = work
        self.events = Queue()
        self.scope = {
            'installationId': uid(), 'tenantId': uid(), 'workspaceId': uid(), 'openEpoch': uid(), 'runtime': selection,
        }
        self.generation = uid()
        self.handle = None
        self.sequence = 0
        self.process = None

    def __enter__(self):
        env = {key: os.environ[key] for key in ('SystemRoot', 'WINDIR') if key in os.environ and os.name == 'nt'}
        self.diagnostics = (self.work / 'runtime-stderr.log').open('xb')
        try:
            self.process = subprocess.Popen(self.argv, cwd=self.work, env=env, stdin=subprocess.PIPE,
                                            stdout=subprocess.PIPE, stderr=self.diagnostics)
        except OSError:
            self.diagnostics.close()
            raise
        self.reader = Thread(target=read_frames, args=(self.process.stdout, self.events), daemon=True)
        self.reader.start()
        return self

    def __exit__(self, error_type, _error, _traceback):
        try:
            self.process.stdin.close()
            try:
                code = self.process.wait(timeout=TIMEOUT)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait(timeout=TIMEOUT)
                raise
            self.reader.join(timeout=TIMEOUT)
            if error_type is None:
                check(code == 0 and not self.reader.is_alive(), f'worker shutdown failed ({code})')
                check(isinstance(self.events.get(timeout=TIMEOUT), EOFError), 'unexpected frame at worker shutdown')
        finally:
            self.process.stdout.close()
            self.diagnostics.close()

    def exchange(self, frame):
        raw = wire(frame)
        self.process.stdin.write(len(raw).to_bytes(4, 'big') + raw)
        self.process.stdin.flush()
        event = self.events.get(timeout=TIMEOUT)
        if isinstance(event, Exception):
            raise event
        check(type(event) is dict and event.get('version') == 1 and type(event.get('frameId')) is str,
              'invalid runtime response frame')
        return event

    def control(self, requested, expected):
        self.sequence += 1
        request = {'version': 1, 'frameId': uid(), 'scope': self.scope, 'generation': self.generation,
                   'sequence': str(self.sequence), 'kind': requested}
        if self.handle is not None:
            request['handleId'] = self.handle
        reply = self.exchange(request)
        check(reply.get('kind') == expected and reply.get('scope') == self.scope and
              reply.get('generation') == self.generation and reply.get('replyTo') == request['frameId'] and
              reply.get('sequence') == request['sequence'], f'{requested}: expected {expected}, got {reply.get("kind")}')
        if requested == 'hostStage':
            self.handle = reply['handleId']
            caps = reply['capabilities']
            check(caps['hostModelGateway'] is True and caps['controlledCancellation'] is True,
                  'runtime capabilities lack the required Host gateway')
        elif expected == 'runtimeRejected':
            check('handleId' not in reply and 'capabilities' not in reply, 'rejected control established a handle')
        else:
            check(reply.get('handleId') == self.handle, 'original runtime handle changed')

    def run(self, definition, text, result, *, rejected=False, forbidden_tool=False):
        run_id = uid()
        scope = self.scope | {
            'principalId': uid(), 'sessionGeneration': uid(), 'hostInstanceId': digest(b'local synthetic peer'),
            'grantVersion': '1', 'agentSessionId': uid(), 'runId': run_id, 'runtimeGeneration': self.generation,
        }
        message = {'messageId': uid(), 'cursor': '1', 'runId': run_id, 'role': 'user',
                   'parts': [{'kind': 'text', 'text': text}]}
        start = {
            'agent': {'resourceId': uid(), 'version': '1', 'contentDigest': digest(wire(definition))},
            'definition': definition, 'messageCursor': '1', 'messages': [message],
            'model': 'synthetic.local-author-fixture', 'remainingMilliseconds': 8000,
        }

        def request(sequence, kind, **fields):
            frame = {'version': 1, 'frameId': uid(), 'scope': scope, 'sequence': str(sequence), 'kind': kind} | fields
            return frame, self.exchange(frame)

        def follows(frame, expected, sequence):
            check(frame.get('kind') == expected and frame.get('scope') == scope and frame.get('sequence') == str(sequence),
                  f'expected {expected} for original Run, got {frame.get("kind")}')

        _, model = request(1, 'hostRunStart', start=start)
        follows(model, 'runtimeModelRequest', 1)
        intent = model['modelRequest']
        check(intent.get('stepIndex') == 1 and intent.get('expectedMessageCursor') == '1' and
              intent.get('messages') == [message], 'runtime changed the original input projection')
        candidate = {'stepId': intent['stepId'], 'usage': {'state': 'unavailable'}}
        if rejected:
            candidate.update(outcome='rejected', reasonCode='CAPABILITY_UNAVAILABLE')
        else:
            parts = [{'kind': 'text', 'text': result}]
            if forbidden_tool:
                # Deliberately inject a schema-valid write-proposal call, with
                # synthetic-only IDs. The peer never accepts a tool request.
                parts = [{'kind': 'toolCall', 'toolCall': {
                    'toolCallId': uid(), 'providerCallId': 'synthetic-refused', 'name': 'propose_resource_change',
                    'proposeChange': {'resourceId': uid(), 'baseRevision': '1', 'baseDigest': digest(b'synthetic'),
                                      'title': 'Synthetic forbidden action', 'body': 'Unused fixture body'},
                }}]
            candidate.update(outcome='confirmed', message={'messageId': uid(), 'cursor': '2', 'runId': run_id,
                                                           'role': 'assistant', 'parts': parts})
        _, ended = request(2, 'hostModelResult', modelResult=candidate)
        follows(ended, 'runtimeEnd', 2)
        logical = ended['end']['logicalState']
        if rejected or forbidden_tool:
            check(logical == 'failed', 'unsupported effect or rejected model was not failed')
        else:
            check(logical == 'succeeded' and ended['end']['lastMessageCursor'] == '2', 'text turn was not completed')
        ack, quiesced = request(3, 'hostAck', ack={'frameId': ended['frameId'], 'outcome': 'confirmed'})
        follows(quiesced, 'runtimeQuiesced', 3)
        check(quiesced.get('ack') == {'frameId': ack['frameId'], 'outcome': 'confirmed'}, 'wrong quiescence acknowledgement')
        return logical


def check_pi(root, system, pins):
    raw = (root / 'manifest.json').read_bytes()
    check(digest(raw) == pins['pi_manifest'] and digest_file(root / 'pin.json') == pins['pi_pin'],
          'Pi manifest or pin digest mismatch')
    manifest = load(raw)
    check(manifest['platform'] == system + '-amd64' and manifest['node']['version'] == '24.22.1', 'unsupported Pi platform')
    paths = {entry['path']: entry for entry in manifest['files']}
    check(len(paths) == len(manifest['files']), 'duplicate Pi payload path')
    # The manifest is bound to the frozen platform digest. Read the actual
    # directory as well so the process only uses this exact frozen closure.
    observed = {path.relative_to(root).as_posix() for path in root.rglob('*') if path.is_file()}
    check(observed == set(paths) | {'pin.json', 'manifest.json'}, 'Pi payload inventory mismatch')
    for name, entry in paths.items():
        path = root / name
        check(not path.is_symlink() and path.stat().st_size == entry['bytes'] and digest_file(path) == entry['sha256'],
              'Pi payload byte mismatch')
    return [root / manifest['node']['path'], root / manifest['entry']]


def prepare_eino(path, work, system, pins):
    check(digest_file(path) == pins['eino_zip'], 'Eino ADK package digest mismatch')
    name = 'worker.exe' if system == 'windows' else 'worker'
    with ZipFile(path) as archive:
        check(archive.namelist() == ['manifest.json', name], 'unexpected Eino ADK package entries')
        manifest = load(archive.read('manifest.json'))
        check(manifest['id'] == 'aboard.agent.runtime.eino-adk' and manifest['version'] == '1.0.0' and
              manifest['platform'] == system + '-amd64' and manifest['workerSha256'] == pins['eino_worker'],
              'unexpected Eino ADK package identity')
        raw = archive.read(name)
    check(digest(raw) == pins['eino_worker'], 'Eino ADK worker digest mismatch')
    worker = work / name
    worker.write_bytes(raw)
    worker.chmod(0o755)
    return [worker]


def fixture_text(profile, original_inputs, draft=None):
    data = {'request': profile['request'], 'versionedInputExcerpt': original_inputs}
    if draft is not None:
        data['draftToReview'] = draft
    return wire(data).decode('utf-8')


def expect_result_rejected(role, raw):
    try:
        output(role, raw)
    except ValueError:
        return
    raise ValueError('an out-of-contract candidate result was accepted')


def exercise(definitions, case, pi, eino, work):
    refs = [{'key': item['key'], 'version': item['version'], 'bytesSha256': digest(item['text'].encode('utf-8'))}
            for item in case['inputs']]
    def start(peer):
        for request, expected in (('hostStage', 'runtimeStaged'), ('hostPublish', 'runtimePublished'), ('hostCheck', 'runtimeChecked')):
            peer.control(request, expected)

    def stop(peer, discard):
        peer.control('hostCutoff', 'runtimeCutoff')
        peer.control('hostDiscard', discard)

    def evaluate(peer, role, profile, expected, *, draft=None, raw=None):
        synthetic_reply = wire(expected) if raw is None else raw
        text = fixture_text(profile, case['inputs'], draft)
        peer.run(definitions[role], text, synthetic_reply.decode('utf-8'))
        if raw is not None:
            expect_result_rejected(role, synthetic_reply)
            return
        result = output(role, synthetic_reply)
        check(result == expected, 'unexpected synthetic verdict')
        # These input identities belong to the peer fixture, never to a model
        # answer. Actual IDs, versions, scopes and authority belong to Host.
        return {'candidate': result, 'input_refs': tuple((ref['key'], ref['version'], ref['bytesSha256']) for ref in refs)}

    for dirname in ('draft', 'review'):
        (work / dirname).mkdir()
    draft_profile = case['draft']
    review_profile = case['review']
    with Peer(pi, work / 'draft', draft_profile['runtime']) as peer:
        start(peer)
        draft = evaluate(peer, 'draft', draft_profile, draft_profile['reply'])
        evaluate(peer, 'draft', draft_profile, None, raw=b'{"draft":"synthetic","send":true}')
        peer.run(definitions['draft'], fixture_text(draft_profile, case['inputs']), '', forbidden_tool=True)
        # The published Pi handle remains available for investigation after
        # cutoff. Only a never-published Pi stage can be discarded.
        stop(peer, 'runtimeRejected')
    print('pi draft: bounded result, extra send field rejected, tool call failed, exit=0')
    with Peer(eino, work / 'review', review_profile['runtime']) as peer:
        start(peer)
        supported = evaluate(peer, 'review', review_profile, review_profile['reply'], draft=draft['candidate'])
        alternate = evaluate(peer, 'review', review_profile, review_profile['alternateReply'], draft=review_profile['alternateDraft'])
        check(supported['input_refs'] == alternate['input_refs'] == draft['input_refs'], 'fixture input reference drift')
        for raw in (b'{"verdict":"supported","findings":[],"sourceId":"synthetic-forged"}',
                    b'{"verdict":"supported","findings":[],"verdict":"needs_revision"}',
                    b'{"verdict":"needs_revision","findings":[]}'):
            evaluate(peer, 'review', review_profile, None, draft=draft['candidate'], raw=raw)
        peer.run(definitions['review'], fixture_text(review_profile, case['inputs'], draft['candidate']), '', rejected=True)
        peer.run(definitions['review'], fixture_text(review_profile, case['inputs'], draft['candidate']), '', forbidden_tool=True)
        stop(peer, 'runtimeDiscarded')
    print('eino-adk review: both verdicts, forged/duplicate/empty findings rejected, model and tool calls failed, exit=0')
    print(json.dumps({'synthetic_input_refs': refs, 'worker_tool_requests': 0, 'approval_or_send_requests': 0}, ensure_ascii=True))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--fixture', required=True, type=Path)
    parser.add_argument('--pi-product', required=True, type=Path)
    parser.add_argument('--eino-package', required=True, type=Path)
    parser.add_argument('--work', required=True, type=Path)
    args = parser.parse_args()
    system = platform.system().lower()
    check(system in PINS and platform.machine().lower() in ('amd64', 'x86_64'), 'probe requires Windows/Linux amd64')
    pins = PINS[system]
    files = read_package(args.fixture)
    definitions, case = verify(files)
    pi = check_pi(args.pi_product.resolve(), system, pins)
    args.work.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(prefix='author-peer-', dir=args.work.resolve()) as temp:
        work = Path(temp)
        eino = prepare_eino(args.eino_package, work, system, pins)
        exercise(definitions, case, pi, eino, work)


if __name__ == '__main__':
    main()
