from argparse import ArgumentParser
from hashlib import sha256
from pathlib import Path
from shutil import copyfile
from tempfile import TemporaryDirectory
from zipfile import ZipFile
import json

from verify import MODULE, SDK_SHA256, SOURCE, VERSION, build, prepare_proxy


BASELINE_SHA256 = 'd2d3246460f02f4f7ecdbbdd4ab9a6c6ae1fd4a6e945ad15cf76f857a18517c6'
CANDIDATES = [('acme', '1.1.0'), ('contoso', '1.0.0'), ('fabrikam', '1.0.0')]


def prepare_inputs(directory, baseline, publisher, version):
    directory.mkdir(parents=True)
    alternatives = SOURCE / 'testdata' / 'alternatives'
    copyfile(alternatives / 'worker.go', directory / 'main.go')
    copyfile(alternatives / publisher / 'count.go', directory / 'count.go')
    for name in ('go.mod', 'go.sum', 'main_test.go', 'vectors.invalid.json'):
        copyfile(SOURCE / name, directory / name)
    vectors = json.loads((SOURCE / 'vectors.json').read_bytes())
    vectors.append({'action': 'demo.count', 'input': {'text': 'e\u0301'}, 'output': {'count': 2}})
    (directory / 'vectors.json').write_text(json.dumps(vectors), encoding='utf-8')

    manifest = json.loads((SOURCE / 'manifest.json').read_bytes())
    if manifest != {key: value for key, value in baseline.items() if key != 'workerSha256'}:
        raise RuntimeError('source manifest differs from the frozen baseline')
    manifest.update(id=f'{publisher}.demo', publisher=publisher, version=version)
    if publisher != 'acme':
        manifest['source'] = f'https://example.org/{publisher}-demo'
    next(action for action in manifest['actions'] if action['id'] == 'demo.count')['scope'] = 'both'
    (directory / 'manifest.json').write_text(json.dumps(manifest), encoding='utf-8')


def inspect_worker(path):
    with ZipFile(path) as archive:
        manifest = json.loads(archive.read('manifest.json'))
        digest = sha256(archive.read('worker.exe')).hexdigest()
    if manifest['workerSha256'] != digest:
        raise RuntimeError(f'worker digest mismatch in {path.name}')
    return manifest, digest


def main():
    parser = ArgumentParser(description='离线复建控制台与工作区通用的作者换版样例')
    parser.add_argument('--go', default='go')
    parser.add_argument('--sdk-zip', required=True, type=Path)
    parser.add_argument('--baseline', required=True, type=Path)
    parser.add_argument('--out', required=True, type=Path)
    args = parser.parse_args()
    if sha256(args.baseline.read_bytes()).hexdigest() != BASELINE_SHA256:
        raise ValueError('baseline ZIP digest mismatch')
    baseline, baseline_worker = inspect_worker(args.baseline)
    output = args.out.resolve()
    output.mkdir(parents=True)
    print(f'SDK {MODULE}@{VERSION} SHA-256 {SDK_SHA256}', flush=True)
    print(f'Baseline {baseline["id"]}@{baseline["version"]} SHA-256 {BASELINE_SHA256}', flush=True)

    receipts = []
    worker_digests = {baseline_worker}
    with TemporaryDirectory(dir=output, prefix='build-') as temp:
        root = Path(temp)
        proxy = root / 'proxy'
        prepare_proxy(args.sdk_zip, proxy)
        for publisher, version in CANDIDATES:
            source = root / 'inputs' / publisher
            prepare_inputs(source, baseline, publisher, version)
            filename = f'{publisher}.demo-{version}-windows-amd64.zip'
            package = output / filename
            first = root / 'first'
            second = root / 'second'
            pin = build(args.go, first / publisher, proxy, package, source=source, cache=first)
            repeat = build(args.go, second / publisher, proxy, second / filename, source=source, cache=second)
            if pin != repeat:
                raise RuntimeError(f'{filename}: rebuild digest mismatch: {pin} != {repeat}')
            _, digest = inspect_worker(package)
            if digest in worker_digests:
                raise RuntimeError(f'{filename}: worker duplicates an existing implementation')
            worker_digests.add(digest)
            receipts.append((package, pin, digest))
            print(f'Rebuild SHA-256 {pin}  {package} (worker {digest})', flush=True)

    for package, pin, _ in receipts:
        package.with_suffix('.zip.sha256').write_text(f'{pin}  {package.name}\n', encoding='ascii')


if __name__ == '__main__':
    main()
