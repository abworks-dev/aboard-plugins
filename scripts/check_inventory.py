"""Read-only audit of the 005/SC-001 baseline. Never extract or run a package."""
import hashlib
import json
from pathlib import Path
import zipfile

ROOT = Path(__file__).resolve().parents[1]
RELEASE_SUM = '7859387c11358a7308f1f51363c38310786b2b59c149fb2233ca58cf98cc495d'
ENGINES = {
    'aboard.engine.eino': ('eino', '16027a643f7c0bfd20cd6dd981f3c4cea8eee6d215c09f567372d4f56114a9da'),
    'aboard.engine.finite': ('finite', 'ce326cf3ae1422399c536fb2b4f931fad3e1ad24b5b65fead043a11634dfa105'),
    'aboard.engine.finite.auto': ('finite', '853abdb1e610e49d88d57cd46dce380cc3afd76b2386b0e1bc0c4c08d66cf91e'),
}


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def check_legacy_contributions(items):
    # This is the observed v1 baseline, not a registry for future packages.
    known = {('panel', 'knowledge.settings', 'settings'), ('action', 'knowledge.settings', 'reset')}
    for item in items:
        require(set(item) == {'kind', 'slot', 'renderer'} and
                (item['kind'], item['slot'], item['renderer']) in known, 'unsupported legacy contribution')


def inventory(root, sums):
    require(digest(sums) == RELEASE_SUM, 'unexpected release checksum list')
    checksums = {name: sha for sha, name in map(str.split, sums.decode().splitlines())}
    catalog = json.loads((root / 'market.json').read_bytes())
    require(catalog['version'] == 1 and catalog['kind'] == 'plugins', 'unsupported index')
    rows = catalog['items']
    require(len(rows) == len({row['id'] for row in rows}) == 8, 'expected eight unique market identities')
    for key, (source, sha) in ENGINES.items():
        rows.append(dict(id=key, path='workflows/' + source, version='1.0.0', license='LicenseRef-Aboard-Internal'))
        checksums[f'{key}-1.0.0-windows-amd64.zip'] = sha
    locks = {}
    for path in root.glob('*.lock.json'):
        lock = json.loads(path.read_bytes())
        require(lock['version'] not in locks, 'duplicate SDK lock')
        locks[lock['version']] = lock
    archives = {}
    for directory in ('dist', 'dist-v2', 'delivery'):
        for path in (root / directory).rglob('*.zip'):
            if path.name in checksums:
                require(path.resolve() == path, 'linked archive')
                archives.setdefault(path.name, []).append(path)
    results = []
    for row in rows:
        key = row['id']
        filename = f"{key}-{row['version']}-windows-amd64.zip"
        require(filename in archives, f'missing artifact: {filename}')
        candidates = sorted(archives[filename])
        for path in candidates:
            require(digest(path.read_bytes()) == checksums[filename], f'changed release: {filename}')
        with zipfile.ZipFile(candidates[0]) as package:
            manifest = json.loads(package.read('manifest.json'))
            image, = (name for name in package.namelist() if name.endswith('.exe'))
            require(digest(package.read(image)) == manifest['imageSha256'], f'image digest: {key}')
            desc = manifest['manifest']
            require((desc['package']['packageId'], desc['package']['version'], desc['license'], desc['platform']) ==
                    (key, row['version'], row['license'], 'windows-amd64'), f'identity: {key}')
            check_legacy_contributions(desc['contributions'])
        source = root / row['path']
        require(source.resolve() == source and source.is_relative_to(root) and source.is_dir(), f'source: {key}')
        # The v2 source replaces only Go files of the outline v1 module in build_v2.py.
        if key == 'aboard.examples.outline':
            source = root / 'examples/outline'
        module = source / ('auto.mod' if key == 'aboard.engine.finite.auto' else 'go.mod')
        sdk = manifest['sdk']
        lock = locks[sdk]
        require(lock['protocol'] == manifest['protocol'], f'protocol: {key}')
        require(any(line.split()[-2:] == [lock['module'], sdk] for line in module.read_text(encoding='utf-8').splitlines()),
                f'module SDK: {key}')
        results.append(dict(id=key, version=row['version'], sdk=sdk, provider=desc['provider'],
                            slot=desc['slot'], contract=desc['contract'], requires=desc['requires'],
                            license=desc['license'], platform=desc['platform'], sha256=checksums[filename],
                            distribution='internal' if key in ENGINES else 'prerelease-602ab4a',
                            files=[p.relative_to(root).as_posix() for p in candidates]))
    require(len({r['id'] for r in results}) == 11, 'engine and market identities overlap')
    return results


if __name__ == '__main__':
    import argparse
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('checksums', type=Path, help='SHA256SUMS for plugin-bundle-602ab4a')
    args = parser.parse_args()
    for item in inventory(ROOT, args.checksums.read_bytes()):
        print(json.dumps(item, ensure_ascii=False, sort_keys=True))
