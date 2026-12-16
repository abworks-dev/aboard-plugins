"""Verify the two declarative examples offline, including a clean copy."""
import hashlib
import json
from pathlib import Path
import shutil
import tempfile

ROOT = Path(__file__).resolve().parents[1]
FILES = ('reading.workflow.json', 'reviewer.agent.json')


def unique(pairs):
    row = dict(pairs)
    if len(row) != len(pairs):
        raise ValueError('duplicate key')
    return row


PORTABLE = ('order.flow.json', 'support.role.json')


def check_samples(flow, role):
    # These checks constrain our two shipped examples. Host owns the open schema.
    common = {'format', 'id', 'version', 'title', 'requires'}
    if set(flow) != common | {'nodes'} or set(role) != common | {'instructions'}:
        raise ValueError('unexpected template fields')
    for obj, fmt, key in [(flow, 'flow/1', 'orders.amount-review'), (role, 'role/1', 'support.reviewer')]:
        if (obj['format'], obj['id'], obj['version']) != (fmt, key, '1') or not obj['title'].strip():
            raise ValueError('unexpected template version')
    if role['requires'] != ['agent.runtime/1', 'resource.read/1', 'knowledge.search/1'] or not role['instructions'].strip():
        raise ValueError('unexpected role requirements')
    kinds = {'search': 'knowledge.search/1', 'calculate': 'tool.calculate/1', 'condition': 'workflow.branch/1',
             'agent': 'agent.runtime/1', 'review': 'human.approval/1'}
    if flow['requires'] != ['workflow.engine/1', *kinds.values()] or len(flow['nodes']) != len(kinds):
        raise ValueError('unexpected flow requirements')
    for i, (node, kind) in enumerate(zip(flow['nodes'], kinds), 1):
        if set(node) != {'kind', 'template', 'next', 'otherwise', 'places'} or node['kind'] != kind or not node['template'].strip():
            raise ValueError('invalid sample node')
        if (node['next'], node['otherwise'], node['places']) != (0 if kind == 'review' else i + 1, 0, 2 if kind == 'calculate' else 0):
            raise ValueError('invalid sample branch')


def verify(folder, files=FILES):
    if {p.name for p in folder.iterdir()} != {*files, 'SHA256SUMS'}:
        raise ValueError('unexpected definition contents')
    if any(p.is_symlink() or not p.is_file() for p in folder.iterdir()):
        raise ValueError('only ordinary files allowed')
    expected = []
    definitions = []
    for file in files:
        data = (folder / file).read_bytes()
        if not 0 < len(data) <= 65536:
            raise ValueError('invalid definition size')
        expected.append(f'{hashlib.sha256(data).hexdigest()}  {file}')
        definitions.append(json.loads(data.decode('utf-8'), object_pairs_hook=unique))
    if (folder / 'SHA256SUMS').read_text(encoding='utf-8').splitlines() != expected:
        raise ValueError('unexpected digest')
    if files == PORTABLE:
        check_samples(*definitions)
        return expected
    flow, agent = definitions
    if set(agent) != {'instructions', 'tools', 'typeVersion'} or agent['typeVersion'] != 'agent-definition-v1' or agent['tools'] != [] or not agent['instructions'].strip():
        raise ValueError('unexpected agent fields')
    if set(flow) != {'id', 'label', 'provider', 'requires', 'contract', 'settings', 'workflow'} or flow['id'] != 'workflow' or flow['requires'] != ['knowledge'] or flow['provider'] != 'local.research' or flow['contract'] != 'workflow.research.v1':
        raise ValueError('unexpected workflow target')
    if flow['settings'] != [{'key': 'minimum', 'value': '没有命中'}, {'key': 'output', 'value': '摘录与出处'}]:
        raise ValueError('unexpected branch rules')
    if flow['workflow'] != {'knowledgeProvider': 'sag.rank.v1', 'steps': ['retrieve', 'body-match', 'deduplicate', 'extract'], 'excerpts': 2}:
        raise ValueError('unexpected workflow steps')
    return expected


if __name__ == '__main__':
    templates = ROOT / 'definitions/2.0.0'
    portable = verify(templates, PORTABLE)
    with tempfile.TemporaryDirectory() as name:
        copy = Path(name) / 'templates'
        shutil.copytree(templates, copy)
        if verify(copy, PORTABLE) != portable:
            raise ValueError('copy mismatch')
        flow, role = [json.loads((copy / file).read_bytes()) for file in PORTABLE]
        for bad in [dict(role, adapter={}), dict(role, requires=[]), dict(role, publishedFrom={})]:
            try:
                check_samples(flow, bad)
            except ValueError:
                continue
            raise ValueError('invalid role accepted')
        (copy / PORTABLE[0]).write_bytes(b'{}')
        try:
            verify(copy, PORTABLE)
        except ValueError as error:
            if str(error) != 'unexpected digest':
                raise
        else:
            raise ValueError('modified template accepted')
    print(*portable, 'clean portable definitions and negative cases verified', sep='\n')
    original = ROOT / 'definitions/1.0.0'
    pins = verify(original)
    with tempfile.TemporaryDirectory() as name:
        copy = Path(name) / '1.0.0'
        shutil.copytree(original, copy)
        if verify(copy) != pins:
            raise ValueError('copy mismatch')
        role = copy / FILES[1]
        role.write_bytes(role.read_bytes() + b' ')
        try:
            verify(copy)
        except ValueError as error:
            if str(error) != 'unexpected digest':
                raise
        else:
            raise ValueError('modified input accepted')
    print(*pins, 'clean copy and modified input verified', sep='\n')
