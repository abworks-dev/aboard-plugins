"""Rebuild the fixed Agent runtime asset archive from a pinned Host export."""

import argparse
from contextlib import contextmanager
from hashlib import sha256
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import stat
import tempfile
import time
from zipfile import ZIP_STORED, ZipFile, ZipInfo


ASSET_ID = 'aboard.agent.runtime-assets'
VERSION = '1.0.0'
ENTRY = 'runtimes/agent-js/entry.mjs'
BINDINGS = 'bindings/host_runtime.mjs'
DEPENDENCY_LOCK = 'runtimes/agent-js/package-lock.json'
PACKAGE = 'runtimes/agent-js/package.json'
DEPENDENCIES = 'runtimes/agent-js/node_modules/'
NODES = {'windows-amd64': 'node.exe', 'linux-amd64': 'node'}
HEX = re.compile(r'[0-9a-f]{64}\Z')
COMPONENT = re.compile(r'[A-Za-z0-9_@+.() -]+\Z')
RESERVED = {'CON', 'PRN', 'AUX', 'NUL'} | {
    f'{prefix}{number}' for prefix in ('COM', 'LPT') for number in range(1, 10)
}
CHUNK = 1024 * 1024
MAX_BYTES = 512 * CHUNK
MAX_FILES = 25_000
MAX_MANIFEST = 16 * CHUNK


def require(condition, message):
    if not condition:
        raise ValueError(message)


@contextmanager
def scratch(prefix, directory=None):
    path = Path(tempfile.mkdtemp(prefix=prefix, dir=directory))
    try:
        yield path
    finally:
        # Windows can briefly retain a scanner handle on a just-exited image.
        for attempt in range(40):
            shutil.rmtree(path, ignore_errors=True)
            if not path.exists():
                break
            time.sleep(0.25)
        require(not path.exists(), f'could not clear owned scratch: {path}')


def strict_object(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, f'duplicate JSON field: {key}')
        result[key] = value
    return result


def read_json(data):
    return json.loads(data.decode('utf-8'), object_pairs_hook=strict_object)


def json_bytes(value):
    return (json.dumps(value, sort_keys=True, separators=(',', ':'), ensure_ascii=True, allow_nan=False) + '\n').encode()


def digest(source, target=None):
    checksum = sha256()
    count = 0
    while block := source.read(CHUNK):
        count += len(block)
        require(count <= MAX_BYTES, 'asset byte limit exceeded')
        checksum.update(block)
        if target is not None:
            target.write(block)
    return count, checksum.hexdigest()


def known_digest(path):
    with path.open('rb') as source:
        return digest(source)[1]


def read_source_lock(path):
    data = read_json(path.read_bytes())
    fields = {'schemaVersion', 'sourceId', 'platform', 'archiveSha256', 'nodeVersion'}
    require(type(data) is dict and data.keys() == fields and type(data['schemaVersion']) is int
            and data['schemaVersion'] == 1, 'invalid Host export lock')
    require(type(data['platform']) is str and data['platform'] in NODES, 'unsupported target platform')
    require(type(data['archiveSha256']) is str and HEX.fullmatch(data['archiveSha256']), 'invalid export digest')
    require(type(data['sourceId']) is str and re.fullmatch(r'[a-zA-Z0-9._/-]{1,128}', data['sourceId']),
            'invalid export source identity')
    require(type(data['nodeVersion']) is str and re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', data['nodeVersion']),
            'invalid Node version')
    return data


def check_path(path):
    parts = path.split('/')
    require(len(path) <= 512 and all(
        COMPONENT.fullmatch(part) and not part.endswith(('.', ' '))
        and part.split('.')[0].upper() not in RESERVED for part in parts
    ), f'invalid portable asset path: {path!r}')


def payload_entries(archive, node, include_manifest=False):
    entries = archive.infolist()
    if include_manifest:
        require(entries and entries[0].filename == 'manifest.json', 'asset manifest must be the first ZIP entry')
        entries = entries[1:]
    require(0 < len(entries) <= MAX_FILES, 'asset file limit exceeded')
    require(sum(entry.file_size for entry in entries) <= MAX_BYTES, 'asset expanded byte limit exceeded')
    paths = {}
    for entry in entries:
        path = entry.filename
        check_path(path)
        mode = entry.external_attr >> 16
        require(entry.orig_filename == path and not entry.is_dir() and not entry.flag_bits & 1
                and stat.S_IFMT(mode) in (0, stat.S_IFREG), f'asset is not a regular ZIP file: {path}')
        require(path in (node, BINDINGS, 'NODE-LICENSE') or path.startswith('runtimes/agent-js/'),
                f'asset outside fixed runtime closure: {path}')
        for parent in (str(p) for p in PurePosixPath(path).parents if str(p) != '.'):
            previous = paths.setdefault(parent.lower(), (parent, True))
            require(previous == (parent, True), f'conflicting asset path: {path}')
        require(path.lower() not in paths, f'conflicting asset path: {path}')
        paths[path.lower()] = (path, False)
    names = {entry.filename for entry in entries}
    required = {node, ENTRY, BINDINGS, DEPENDENCY_LOCK, PACKAGE}
    required.update(f'{DEPENDENCIES}{name}/package.json' for name in (
        '@cordisjs/core', '@earendil-works/pi-agent-core', '@earendil-works/pi-ai', '@earendil-works/pi-schema'
    ))
    require(required <= names, f'missing fixed runtime inputs: {sorted(required - names)}')
    return sorted(entries, key=lambda entry: entry.filename)


def check_node(archive, path, platform):
    with archive.open(path) as binary:
        header = binary.read(64)
        if platform == 'windows-amd64':
            require(len(header) == 64 and header.startswith(b'MZ'), 'invalid Windows Node image')
            offset = int.from_bytes(header[60:64], 'little')
            require(64 <= offset <= CHUNK, 'invalid Windows Node header offset')
            binary.seek(offset)
            require(binary.read(6) == b'PE\x00\x00\x64\x86', 'Node image must target Windows amd64')
        else:
            require(len(header) == 64 and header[:7] == b'\x7fELF\x02\x01\x01'
                    and header[18:20] == b'\x3e\x00', 'Node image must target Linux amd64')


def inventory(archive, entries, node):
    files = []
    for entry in entries:
        with archive.open(entry) as source:
            size, checksum = digest(source)
        require(size == entry.file_size, f'asset size drift: {entry.filename}')
        files.append({'path': entry.filename, 'bytes': size, 'sha256': checksum,
                      'executable': entry.filename == node})
    return files


def zip_entry(path, *, executable=False, size=0):
    entry = ZipInfo(path, date_time=(1980, 1, 1, 0, 0, 0))
    entry.create_system = 3
    entry.external_attr = (stat.S_IFREG | (0o755 if executable else 0o644)) << 16
    entry.file_size = size
    return entry


def archive_name(platform):
    return f'{ASSET_ID}-{VERSION}-{platform}.zip'


def pin_for(archive, manifest):
    return {'schemaVersion': 1, 'assetId': ASSET_ID, 'version': VERSION,
            'platform': manifest['platform'], 'archiveSha256': known_digest(archive),
            'manifestSha256': sha256(json_bytes(manifest)).hexdigest()}


def verify(archive_path, pin):
    require(type(pin) is dict and type(pin.get('platform')) is str and pin['platform'] in NODES, 'invalid asset pin')
    platform = pin['platform']
    node = NODES[platform]
    archive_sha = known_digest(archive_path)
    require(archive_sha == pin.get('archiveSha256'), 'asset archive digest mismatch')
    with ZipFile(archive_path) as archive:
        entries = payload_entries(archive, node, include_manifest=True)
        manifest_entry = archive.infolist()[0]
        require(manifest_entry.orig_filename == 'manifest.json' and manifest_entry.file_size <= MAX_MANIFEST,
                'invalid asset manifest entry')
        require(archive.namelist()[1:] == [entry.filename for entry in entries], 'unsorted assets')
        require(not archive.comment and all(entry.compress_type == ZIP_STORED and not entry.extra
                    and not entry.comment and entry.date_time == (1980, 1, 1, 0, 0, 0)
                    and entry.external_attr == zip_entry(entry.filename, executable=entry.filename == node).external_attr
                    for entry in archive.infolist()), 'non-canonical asset ZIP entries')
        raw = archive.read(manifest_entry)
        manifest = read_json(raw)
        require(raw == json_bytes(manifest) and sha256(raw).hexdigest() == pin.get('manifestSha256'),
                'asset manifest digest mismatch')
        fields = {'schemaVersion', 'assetId', 'version', 'platform', 'node', 'entry', 'bindings',
                  'dependencyLock', 'files', 'source'}
        require(type(manifest) is dict and manifest.keys() == fields and type(manifest['schemaVersion']) is int
                and manifest['schemaVersion'] == 1 and manifest['assetId'] == ASSET_ID and manifest['version'] == VERSION
                and manifest['platform'] == platform and manifest['entry'] == ENTRY and manifest['bindings'] == BINDINGS,
                'invalid asset manifest')
        check_node(archive, node, platform)
        files = inventory(archive, entries, node)
        by_path = {file['path']: file for file in files}
        require(json_bytes(manifest['files']) == json_bytes(files) and manifest['dependencyLock'] == {
            'path': DEPENDENCY_LOCK, 'sha256': by_path[DEPENDENCY_LOCK]['sha256']}, 'asset file inventory mismatch')
        require(type(manifest['source']) is dict and manifest['source'].keys() == {'id', 'archiveSha256'}
                and type(manifest['source']['id']) is str
                and re.fullmatch(r'[a-zA-Z0-9._/-]{1,128}', manifest['source']['id'])
                and type(manifest['source']['archiveSha256']) is str
                and HEX.fullmatch(manifest['source']['archiveSha256']), 'invalid asset source identity')
        require(type(manifest['node']) is dict and manifest['node'].keys() == {'path', 'version', 'sha256'}
                and manifest['node']['path'] == node and manifest['node']['sha256'] == by_path[node]['sha256']
                and type(manifest['node']['version']) is str
                and re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', manifest['node']['version']), 'invalid Node asset pin')
    expected_pin = {'schemaVersion': 1, 'assetId': ASSET_ID, 'version': VERSION, 'platform': platform,
                    'archiveSha256': archive_sha, 'manifestSha256': sha256(raw).hexdigest()}
    require(type(pin.get('schemaVersion')) is int and pin == expected_pin, 'unexpected asset pin')
    return manifest


def build(source_path, lock, out):
    platform = lock['platform']
    node = NODES[platform]
    out = out.resolve()
    out.parent.mkdir(parents=True, exist_ok=True)
    require(not out.exists(), 'asset output already exists')
    with scratch('.agent-assets-', out.parent) as staging:
        path = staging / archive_name(platform)
        with source_path.open('rb') as source:
            require(digest(source)[1] == lock['archiveSha256'], 'Host export digest mismatch')
            source.seek(0)
            with ZipFile(source) as source_archive:
                entries = payload_entries(source_archive, node)
                check_node(source_archive, node, platform)
                files = inventory(source_archive, entries, node)
                by_path = {file['path']: file for file in files}
                manifest = {
                    'schemaVersion': 1, 'assetId': ASSET_ID, 'version': VERSION, 'platform': platform,
                    'node': {'path': node, 'version': lock['nodeVersion'], 'sha256': by_path[node]['sha256']},
                    'entry': ENTRY, 'bindings': BINDINGS,
                    'dependencyLock': {'path': DEPENDENCY_LOCK, 'sha256': by_path[DEPENDENCY_LOCK]['sha256']},
                    'source': {'id': lock['sourceId'], 'archiveSha256': lock['archiveSha256']}, 'files': files,
                }
                with ZipFile(path, 'w', compression=ZIP_STORED, allowZip64=False) as archive:
                    archive.writestr(zip_entry('manifest.json'), json_bytes(manifest))
                    for entry in entries:
                        file = by_path[entry.filename]
                        with source_archive.open(entry) as data, archive.open(zip_entry(
                            file['path'], executable=file['executable'], size=file['bytes']
                        ), 'w') as destination:
                            count, checksum = digest(data, destination)
                        require((count, checksum) == (file['bytes'], file['sha256']), f'Host export changed: {file["path"]}')
        pin = pin_for(path, manifest)
        verify(path, pin)
        out.mkdir(exist_ok=False)
        os.rename(path, out / path.name)
        (out / 'pin.json').write_bytes(json_bytes(pin))
        (out / 'manifest.json').write_bytes(json_bytes(manifest))
    return pin


def copy_payload(archive_path, manifest, directory):
    with ZipFile(archive_path) as archive:
        for file in manifest['files']:
            target = directory / file['path']
            target.parent.mkdir(parents=True, exist_ok=True)
            with archive.open(file['path']) as reader, target.open('xb') as writer:
                count, checksum = digest(reader, writer)
            require((count, checksum) == (file['bytes'], file['sha256']), f'asset changed: {file["path"]}')
            if file['executable']:
                target.chmod(0o755)


def materialize(archive_path, pin, out):
    require(not out.exists() and not out.is_symlink(), 'product output already exists')
    manifest = verify(archive_path, pin)
    out.parent.mkdir(parents=True, exist_ok=True)
    with scratch('.agent-product-', out.parent) as staging:
        payload = staging / 'product'
        payload.mkdir()
        copy_payload(archive_path, manifest, payload)
        (payload / 'manifest.json').write_bytes(json_bytes(manifest))
        pin_file = staging / 'pin.json'
        pin_file.write_bytes(json_bytes(pin))
        out.mkdir(exist_ok=False)
        for child in sorted(payload.iterdir()):
            os.rename(child, out / child.name)
        os.rename(pin_file, out / pin_file.name)
    return pin


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    subparsers = parser.add_subparsers(dest='action', required=True)
    builder = subparsers.add_parser('build')
    builder.add_argument('--source', type=Path, required=True)
    builder.add_argument('--source-lock', type=Path, required=True)
    builder.add_argument('--out', type=Path, required=True)
    verifier = subparsers.add_parser('verify')
    verifier.add_argument('--archive', type=Path, required=True)
    verifier.add_argument('--pin', type=Path, required=True)
    materializer = subparsers.add_parser('materialize')
    materializer.add_argument('--archive', type=Path, required=True)
    materializer.add_argument('--pin', type=Path, required=True)
    materializer.add_argument('--out', type=Path, required=True)
    args = parser.parse_args()
    if args.action == 'build':
        result = build(args.source, read_source_lock(args.source_lock), args.out)
    elif args.action == 'materialize':
        result = materialize(args.archive, read_json(args.pin.read_bytes()), args.out)
    else:
        result = verify(args.archive, read_json(args.pin.read_bytes()))
        result = {key: value for key, value in result.items() if key != 'files'} | {'fileCount': len(result['files'])}
    print(json_bytes(result).decode().rstrip())


if __name__ == '__main__':
    main()
