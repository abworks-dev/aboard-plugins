"""Exercise the pinned executable over the Workflow RuntimeFrame contract."""

from copy import deepcopy
from hashlib import sha256
from queue import Empty, Queue
from threading import Thread
from uuid import UUID
import json
import os
import struct
import subprocess


def encode(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':')).encode('utf-8')


def sample_id(number):
    return f'00000000-0000-4000-8000-{number:012x}'


def start_frame(package_digest, *, ancestor_binding=False):
    nodes = [('read', 'read-material'), ('check', 'required-check'), ('choose', 'condition'),
             ('missing', 'finish-missing'), ('render', 'template'), ('ready', 'finish-ready')]
    definition = {
        'typeVersion': 'workflow-definition-v1',
        'scenarioContract': 'material-preparation.v1',
        'title': 'Synthetic Eino wire test',
        'nodes': [dict(nodeId=key, kind=kind, capabilityVersion='1') for key, kind in nodes],
        'edges': [
            {'from': 'read', 'to': 'check'}, {'from': 'check', 'to': 'choose'},
            {'from': 'choose', 'to': 'missing', 'route': 'needs-material'},
            {'from': 'choose', 'to': 'render', 'route': 'ready'}, {'from': 'render', 'to': 'ready'},
        ],
        'fieldMappings': [dict(sourceAlias='product', sourcePath=f'body.{key}', targetField=field)
                          for key, field in [('id', 'materialId'), ('name', 'name'), ('facts', 'facts')]],
        'bindings': [],
        'rules': dict(trimName=True, trimFacts=True),
        'template': {'parts': [{'kind': 'name'}, {'kind': 'constant', 'text': '\n'},
                              {'kind': 'facts', 'separator': '\n'}]},
    }
    definition['bindings'] = [dict(fromNode=edge['from'], toNode=edge['to'], fromField=field, toField=field)
                              for edge, field in zip(definition['edges'],
                                                     ('material', 'checked', 'checked', 'checked', 'prepared'), strict=True)]
    if ancestor_binding:
        for binding in definition['bindings']:
            if binding['fromNode'] == 'choose':
                binding['fromNode'] = 'check'
    binding = dict(definitionId=sample_id(5), version='1', contentDigest=sha256(encode(definition)).hexdigest())
    engine = dict(engineId='eino-compose', engineVersion='0.9.22+0a5ca53b9d3b', contractVersion='aboard-workflow-runtime/1',
                  generationId=sample_id(6), packageDigest=package_digest, configurationDigest='a' * 64)
    scope = dict(tenantId=sample_id(1), principalId=sample_id(2), workspaceId=sample_id(3), openEpoch=sample_id(4),
                 runId=sample_id(7), definition=binding, engine=engine)
    start = dict(openEpoch=scope['openEpoch'], initiationId=sample_id(8), definition=binding,
                 sources=[dict(alias='product', resourceId=sample_id(9), version='1', contentDigest='b' * 64)],
                 target=dict(resourceId=sample_id(10), version='1', baseRevision='1', baseDigest='c' * 64), engine=engine)
    return dict(kind='start', scope=scope, callId=sample_id(11), sequence='0', definition=definition, start=start)


def receive_frames(pipe, frames):
    try:
        while header := pipe.read(4):
            if len(header) != 4:
                raise ValueError('incomplete frame header')
            size, = struct.unpack('>I', header)
            if not 1 <= size <= 1048576:
                raise ValueError('invalid frame length')
            body = pipe.read(size)
            if len(body) != size:
                raise ValueError('incomplete frame body')
            frames.put(json.loads(body))
        frames.put(None)
    except (ValueError, OSError) as exc:
        frames.put(exc)


def reply_to(call, kind, **fields):
    return dict(kind=kind, scope=call['scope'], callId=call['callId'], sequence=call['sequence'], **fields)


def exchange(worker, package_digest, mode, command):
    start = start_frame(package_digest, ancestor_binding=mode == 'ancestor-binding')
    calls = [('node-call', 'read'), ('node-call', 'check'), ('node-call', 'choose'), ('route-call', 'choose'),
             ('node-call', 'render'), ('node-call', 'ready')]
    pending_calls = {'ready': calls, 'ancestor-binding': calls, 'needs-material': [*calls[:4], ('node-call', 'missing')],
                     'cancel': calls[:1], 'stale-reply': calls[:2]}[mode]
    route = 'needs-material' if mode == 'needs-material' else 'ready'
    child_env = {'SystemRoot': os.environ['SystemRoot']} if os.name == 'nt' else {}
    with subprocess.Popen(command, cwd=worker.parent, env=child_env,
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as process:
        frames = Queue()
        reader = Thread(target=receive_frames, args=(process.stdout, frames))
        reader.start()

        def send(frame):
            raw = encode(frame)
            process.stdin.write(struct.pack('>I', len(raw)) + raw)
            process.stdin.flush()

        def receive():
            try:
                value = frames.get(timeout=30)
            except Empty as exc:
                poll = process.poll()
                raise ValueError(f'{mode}: timed out waiting for Workflow frame; process status={poll}') from exc
            if isinstance(value, Exception):
                raise value
            return value

        first_reply = None
        seen = {start['callId']}
        try:
            send(start)
            for sequence, (kind, node) in enumerate(pending_calls, 1):
                call = receive()
                if (call is None or call.get('kind') != kind or call.get('nodeId') != node or call.get('scope') != start['scope']
                        or call.get('sequence') != str(sequence) or UUID(call['callId']).version != 4 or call['callId'] in seen):
                    actual = None if call is None else (call.get('kind'), call.get('nodeId'), call.get('reasonCode'))
                    raise ValueError(f'{mode}: unexpected Workflow call {sequence}: {actual}')
                seen.add(call['callId'])
                if mode == 'cancel':
                    send(reply_to(start, 'cancel'))
                elif mode == 'stale-reply' and node == 'check':
                    send(first_reply)
                elif kind == 'route-call':
                    if call.get('route') != route or call['value']['route'] != route:
                        raise ValueError('unexpected confirmed route')
                    send(reply_to(call, 'route-reply', nodeId=node, confirmed=True, route=route))
                else:
                    value = deepcopy(call['value'])
                    if node == 'read':
                        value['material']['name'] = dict(present=True, value='Synthetic product')
                        if mode != 'needs-material':
                            value['material']['facts'] = dict(present=True, values=['Synthetic fact'])
                    elif node == 'check':
                        value['route'] = route
                        if mode == 'needs-material':
                            value['missing'] = [dict(field='facts', reason='absent')]
                    elif node == 'render':
                        value['content'] = 'Synthetic product\nSynthetic fact'
                    reply = reply_to(call, 'node-reply', nodeId=node, confirmed=True, value=value)
                    send(reply)
                    if node == 'read':
                        first_reply = reply
            end = receive()
            confirmed = mode in ('ready', 'ancestor-binding', 'needs-material')
            if (end is None or end.get('kind') != 'end' or end.get('scope') != start['scope'] or end.get('callId') != start['callId']
                    or end.get('sequence') != str(len(pending_calls) + 1) or end.get('confirmed') is not confirmed
                    or ('reasonCode' in end) == confirmed):
                raise ValueError(f'{mode}: unexpected Workflow end')
            if process.wait(timeout=10) != (0 if confirmed else 1) or receive() is not None:
                raise ValueError(f'{mode}: unexpected process exit or stdout after end')
        finally:
            if process.poll() is None:
                process.kill()
                process.wait()
            reader.join(timeout=10)


def check(worker, package_digest, *, command=None):
    if command is None:
        command = [worker]
    for mode in ('ready', 'needs-material', 'ancestor-binding', 'cancel', 'stale-reply'):
        print(f'checking Workflow RuntimeFrame {mode}', flush=True)
        exchange(worker, package_digest, mode, command)
        print(f'Workflow RuntimeFrame {mode}: passed', flush=True)
