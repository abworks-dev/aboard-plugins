"""Check author-owned catalogue and restriction fixtures without running a package."""
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def require(value, reason):
    if not value:
        raise ValueError(reason)


def catalog():
    market = json.loads((ROOT / 'market.json').read_bytes())
    doc = json.loads((ROOT / 'specs/005-plugin-scopes/plugin-catalog-v2.json').read_bytes())
    require(doc['version'] == 2, 'unexpected catalogue version')
    require({row['id'] for row in doc['releases']} >= {row['id'] for row in market['items']}, 'catalogue lost a market identity')
    require(len({(row['id'], row['version']) for row in doc['releases']}) == len(doc['releases']), 'duplicate release identity')
    ids = {row['id']: row for row in doc['releases']}
    require(ids['aboard.business.xianyu']['entries'] == ['application'] and ids['aboard.business.xianyu']['features'] == [], 'business gained retrieval')
    require(ids['aboard.agent.support']['entries'] == ['role'], 'adapter claimed a runtime')
    require(ids['aboard.examples.calc']['entries'] == ['tool', 'workflow'], 'tool entries merged or dropped')
    require(ids['aboard.workflow.settlement']['entries'] == ['workflow', 'view'] and 'calculate.tool' not in ids['aboard.workflow.settlement']['features'], 'settlement gained a tool')
    require(ids['aboard.engine.finite.auto']['features'] == [], 'restricted engine inherited approval')
    require(all(set(row) == {'id','version','product','scope','module','license','entries','features','notes'} and row['scope'] == 'workspace' for row in doc['releases']), 'unexpected catalogue field or scope')
    relations = {row['relation'] for row in doc['dependencies']}
    require(relations == {'required', 'optional', 'recommended', 'soft-conflict', 'conflict'}, 'dependency vocabulary incomplete')


def restrictions():
    data = json.loads((ROOT / 'specs/005-plugin-scopes/restriction-fixtures.json').read_bytes())
    context = data['context']
    implementations = {row['id']: row for row in data['implementations']}
    require(data['synthetic'] and len(implementations) == 2, 'need two synthetic implementations')
    for case in data['cases']:
        if not data['implementation'] if 'implementation' in data else False:
            pass
        implementation = implementations.get(case.get('implementation'))
        if implementation is None:
            actual = {'state': 'deny', 'fields': []}
        else:
            response = implementation['response']
            if (case.get('until', response['until']) <= 1 or
                    'body' in case.get('hide', response['hide']) or
                    case.get('workspace', context['workspace']) != context['workspace']):
                actual = {'state': 'deny', 'fields': []}
            elif case.get('effect', response['effect']) == 'review':
                actual = {'state': 'review', 'fields': []}
            else:
                denied = set(case.get('hide', response['hide']))
                actual = {'state': 'retain', 'fields': [field for field in data['fields'] if field not in denied]}
        require(actual == case['expected'], (case['name'], actual))
    require(all(set(implementation['response']) == {'policy','until','effect','hide'} for implementation in implementations.values()), 'implementation returned additional authority')


if __name__ == '__main__':
    catalog()
    restrictions()
    print('Author catalogue and restriction fixtures passed')
