"""Verify the released declarative examples offline, including clean copies."""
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
ENGINE_EXAMPLES = ('reading.flow.json', 'quantity.flow.json')


def check_branch_sample(flow, key, first, expression, requirement):
    # Pin this example's public behavior, without selecting an engine or granting access.
    if set(flow) != {'format', 'id', 'version', 'title', 'requires', 'nodes'} or not flow['title'].strip():
        raise ValueError('unexpected branch example fields')
    if (flow['format'], flow['id'], flow['version']) != ('flow/1', key, '1'):
        raise ValueError('unexpected branch example identity')
    if flow['requires'] != ['workflow.engine/1', requirement, 'human.approval/1']:
        raise ValueError('unexpected branch example requirements')
    nodes = flow['nodes']
    if len(nodes) != 3 or nodes[0]['template'] != expression or nodes[1]['template'] == nodes[2]['template']:
        raise ValueError('expected two distinct review outcomes')
    for i, node in enumerate(nodes):
        if set(node) != {'kind', 'template', 'next', 'otherwise', 'places'} or not node['template'].strip():
            raise ValueError('unexpected branch node')
        if any(type(node[k]) is not int for k in ('next', 'otherwise', 'places')):
            raise ValueError('expected integer edge and precision')
        if (node['kind'], node['next'], node['otherwise'], node['places']) != ((first, 2, 3, 0) if not i else ('review', 0, 0, 0)):
            raise ValueError('unexpected branch destination')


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
    if files == ENGINE_EXAMPLES:
        check_branch_sample(definitions[0], 'reading.evidence', 'search', '$input', 'knowledge.search/1')
        check_branch_sample(definitions[1], 'stock.quantity', 'condition', '$input < 10', 'workflow.branch/1')
        return expected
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
    examples = ROOT / 'definitions/2.1.0'
    pins = verify(examples, ENGINE_EXAMPLES)
    with tempfile.TemporaryDirectory() as name:
        copy = shutil.copytree(examples, Path(name) / 'flows')
        if verify(copy, ENGINE_EXAMPLES) != pins:
            raise ValueError('branch example copy mismatch')
        stock = json.loads((copy / ENGINE_EXAMPLES[1]).read_bytes())
        bad_edge = [dict(stock['nodes'][0], otherwise=2), *stock['nodes'][1:]]
        for bad in [dict(stock, engine='pinned'), dict(stock, requires=[]), dict(stock, nodes=bad_edge)]:
            try:
                check_branch_sample(bad, 'stock.quantity', 'condition', '$input < 10', 'workflow.branch/1')
            except ValueError:
                continue
            raise ValueError('invalid branch example accepted')
    print(*pins, 'clean branch templates and negative cases verified', sep='\n')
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
