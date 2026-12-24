"""Verify or archive the two native role definitions and their synthetic vectors."""

import argparse
from hashlib import sha256
import json
from pathlib import Path
import re
from zipfile import ZIP_STORED, ZipFile, ZipInfo


ROOT = Path(__file__).resolve().parent
FILES = ('cases.json', 'draft.agent.json', 'review.agent.json')
ARCHIVE = 'support-delegated-review-author.zip'
CONTROL = 'aboard-agent-runtime/1'
RUNTIMES = {'draft': ('pi', '1.5.0'), 'review': ('eino-adk', '1.0.0')}


def check(condition, message):
    if not condition:
        raise ValueError(message)


def strict_object(pairs):
    value = {}
    for key, item in pairs:
        check(key not in value, 'duplicate JSON field')
        value[key] = item
    return value


def reject_constant(_):
    raise ValueError('invalid JSON constant')


def load(raw):
    return json.loads(raw, object_pairs_hook=strict_object, parse_constant=reject_constant)


def wire(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'), sort_keys=True, allow_nan=False).encode('utf-8')


def digest(raw):
    return sha256(raw).hexdigest()


def exact(value, fields):
    return type(value) is dict and value.keys() == set(fields)


def plain(value, maximum):
    return type(value) is str and 0 < len(value) <= maximum and bool(value.strip()) and value.isprintable()


def output(role, text):
    check(type(text) is bytes and 0 < len(text) <= 8192, 'output byte limit')
    value = load(text)
    if role == 'draft':
        check(exact(value, ('draft',)) and plain(value['draft'], 1000), 'expected a bounded draft')
    elif role == 'review':
        check(exact(value, ('verdict', 'findings')) and type(value['findings']) is list and
              len(value['findings']) <= 4 and all(plain(item, 300) for item in value['findings']) and
              ((value['verdict'] == 'supported' and not value['findings']) or
               (value['verdict'] == 'needs_revision' and bool(value['findings']))), 'expected a bounded read-only review')
    else:
        raise ValueError('unknown author role')
    return value


def verify(files):
    check(set(files) == set(FILES), 'unexpected fixture files')
    definitions = {}
    for role in RUNTIMES:
        definition = load(files[f'{role}.agent.json'])
        check(exact(definition, ('typeVersion', 'instructions', 'tools')) and
              definition['typeVersion'] == 'agent-definition-v1' and plain(definition['instructions'], 2000) and
              definition['tools'] == [], 'expected adapter-free AgentDefinition with no tools')
        definitions[role] = definition
    case = load(files['cases.json'])
    check(exact(case, ('synthetic', 'inputs', 'draft', 'review')) and case['synthetic'] is True and
          type(case['inputs']) is list and len(case['inputs']) == 2, 'expected one synthetic task and two inputs')
    for item, key in zip(case['inputs'], ('fixture-case', 'fixture-policy'), strict=True):
        check(exact(item, ('key', 'version', 'text')) and item['key'] == key and
              type(item['version']) is str and re.fullmatch(r'[1-9][0-9]{0,8}', item['version']) and
              plain(item['text'], 2000), 'invalid fixture input reference')
    for role, selection in RUNTIMES.items():
        profile = case[role]
        fields = {'runtime', 'request', 'reply'}
        if role == 'review':
            fields |= {'alternateDraft', 'alternateReply'}
        check(exact(profile, fields) and profile['runtime'] == {
            'runtimeId': selection[0], 'runtimeVersion': selection[1], 'contractVersion': CONTROL,
        } and plain(profile['request'], 300), 'invalid fixture runtime selection')
        output(role, wire(profile['reply']))
    output('draft', wire(case['review']['alternateDraft']))
    output('review', wire(case['review']['alternateReply']))
    check(case['review']['reply']['verdict'] == 'supported' and
          case['review']['alternateReply']['verdict'] == 'needs_revision', 'expected both review verdict vectors')
    return definitions, case


def checksums(files):
    return ''.join(f'{digest(raw)}  {name}\n' for name, raw in sorted(files.items())).encode('ascii')


def package(path, files):
    with ZipFile(path, 'x', ZIP_STORED, allowZip64=False) as archive:
        members = files | {'SHA256SUMS': checksums(files)}
        for name, raw in sorted(members.items()):
            info = ZipInfo(name, (1980, 1, 1, 0, 0, 0))
            info.create_system = 3
            info.external_attr = 0o100644 << 16
            archive.writestr(info, raw)


def read_package(path):
    with ZipFile(path) as archive:
        names = archive.namelist()
        check(names == sorted((*FILES, 'SHA256SUMS')) and
              all(item.file_size <= 32_768 and item.compress_type == ZIP_STORED for item in archive.infolist()),
              'unexpected fixture archive inventory')
        files = {name: archive.read(name) for name in FILES}
        check(archive.read('SHA256SUMS') == checksums(files), 'fixture file digest mismatch')
        verify(files)
        return files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument('--out', type=Path)
    group.add_argument('--verify', type=Path)
    args = parser.parse_args()
    if args.out:
        files = {name: (ROOT / name).read_bytes() for name in FILES}
        verify(files)
        args.out.mkdir(parents=True)
        path = args.out / ARCHIVE
        package(path, files)
        check(read_package(path) == files, 'fixture archive content changed')
        (args.out / 'SHA256SUMS').write_bytes(checksums(files))
    else:
        path = args.verify
        check(read_package(path), 'fixture archive was empty')
    print(f'{digest(path.read_bytes())}  {path.name}')


if __name__ == '__main__':
    main()
