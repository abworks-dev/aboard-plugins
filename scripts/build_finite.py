"""Build two isolated, SDK-only interpreter packages without a public proxy."""
import argparse
from hashlib import sha256
import json
from pathlib import Path
import shutil
from tempfile import TemporaryDirectory
from zipfile import ZipFile

import build

MODULE = 'github.com/abworks-dev/aboard-plugins/workflows/finite'
SOURCE = build.ROOT / 'workflows/finite'
PROFILES = {'full': ('v0.11.0', 'go', 'workflow.engine.v1', 'finite'),
            'auto': ('v0.12.0', 'auto', 'workflow.engine.auto.v1', 'finite.auto')}


def compile_profile(profile, initialize=False, test=False):
    sdk, base, contract, suffix = PROFILES[profile]
    name = f'aboard.engine.{suffix}-1.0.0-windows-amd64.zip'
    lock = SOURCE / (base + '.sum')
    build.require(not initialize or not lock.exists(), 'existing lock')
    with TemporaryDirectory() as tmp:
        work = Path(tmp).resolve() / 'finite'
        work.mkdir()
        for p in [*SOURCE.rglob('*.go'), SOURCE/(base+'.mod'), *([] if initialize else [lock])]:
            build.require(p.resolve() == p, 'linked input')
            dest = work / (p.relative_to(SOURCE) if p.suffix == '.go' else 'go'+p.suffix)
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(p, dest)
        out = work.parent / 'out'

        def flags():
            h = sha256(profile.encode())
            for p in sorted(work.rglob('*')):
                if p.is_file():
                    h.update(p.relative_to(work).as_posix().encode()+b'\0'+sha256(p.read_bytes()).digest())
            return f'-X {MODULE}.Profile={profile} -X {MODULE}.SourceDigest={h.hexdigest()}'

        def verify(directory):
            with ZipFile(directory / name) as z:
                build.require(z.namelist() == ['manifest.json','engine.exe'], 'unexpected content')
                d = json.loads(z.read('manifest.json'))
                build.require(d['sdk']==sdk and d['protocol']=='aboard.workflow-engine/1' and
                              d['manifest']['contract']==contract and d['manifest']['slot']=='engine' and
                              flags().split('=')[-1] in d['manifest']['package'].values() and
                              d['imageSha256']==sha256(z.read('engine.exe')).hexdigest(), 'wrong profile')
        build.build(out, initialize, project=work, version=sdk, flags_for=flags, validate=verify,
                    mode='test' if test or initialize else 'pack')
        if initialize:
            with lock.open('xb') as f:
                f.write((work/'go.sum').read_bytes())
        if test or initialize:
            return
        data = (out/name).read_bytes()
        digest = sha256(data).hexdigest()
        build.require((out/(name+'.sha256')).read_bytes() == f'{digest}  {name}\n'.encode(), 'digest file')
        print(name, len(data), digest)
        return name, data


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--out', type=Path, default=build.ROOT/'dist-finite')
    ap.add_argument('--verify-clean', action='store_true')
    ap.add_argument('--test', action='store_true')
    ap.add_argument('--initialize', choices=PROFILES, help='first receipt only, no packaging')
    args=ap.parse_args()
    if args.initialize:
        compile_profile(args.initialize, initialize=True)
        return
    packages = {}
    for profile in PROFILES:
        result=compile_profile(profile, test=args.test)
        if args.test:
            continue
        name, data = result
        if args.verify_clean:
            build.require(compile_profile(profile) == result, 'clean build differs')
        ref=build.ROOT/'delivery/finite-1.0.0'/name
        build.require(not ref.exists() or ref.read_bytes()==data, 'changed delivered package')
        packages[name]=data
    if packages:
        args.out.mkdir(parents=True,exist_ok=False)
        for name,data in packages.items():
            (args.out/name).write_bytes(data)
            (args.out/(name+'.sha256')).write_bytes(f'{sha256(data).hexdigest()}  {name}\n'.encode())


if __name__ == '__main__':
    main()
