"""Build the workflow engine with a pinned local SDK and public Go module checksums."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import zipfile
import build

SDK = 'v0.11.0'
PROJECT = Path('workflows/eino')
MODULE = 'github.com/abworks-dev/aboard-plugins/workflows/eino'
NAME = 'aboard.engine.eino-1.0.0-windows-amd64.zip'
INPUTS = ('cmd/pack/main.go', 'cmd/worker/main.go', 'engine.go', 'engine_test.go', 'go.mod', 'go.sum')
sha = lambda data: hashlib.sha256(data).hexdigest()


def source(root):
    h = hashlib.sha256()
    for name in INPUTS:
        p = root / name
        build.require(p.resolve() == p, 'linked input')
        if p.is_file():
            h.update(name.encode() + b'\0' + hashlib.sha256(p.read_bytes()).digest())
        else:
            build.require(name == 'go.sum', 'missing historical build input')
    return h.hexdigest()


def compile_engine(temp, init, online, test=False):
    root = build.ROOT / PROJECT
    work = temp / PROJECT
    for name in INPUTS:
        src = root / name
        build.require(src.resolve() == src, 'linked input')
        if name == 'go.sum' and not src.exists() and init:
            continue
        target = work / name
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(src, target)
    build.proxy(temp / 'proxy', SDK)
    cache = Path(subprocess.check_output(['go','env','GOMODCACHE'], text=True).strip()) / 'cache/download'
    public = 'https://proxy.golang.org' if online else cache.as_uri()
    env = dict(os.environ, GOENV='off', GOWORK='off', GOFLAGS='', GOTOOLCHAIN='local', GOOS='windows', GOARCH='amd64', GOAMD64='v1',
               GOPATH=str(temp/'path'), GOMODCACHE=str(temp/'mod'), GOCACHE=str(build.ROOT/'.data/build-cache'),
               GONOPROXY='none', GOPRIVATE='', GOSUMDB='off', GOVCS='*:off', CGO_ENABLED='0', GOTELEMETRY='off',
               GOPROXY=(temp/'proxy').as_uri())
    def go(*args, read=False):
        return subprocess.run(['go',*args],cwd=work,env=env,check=True,stdout=subprocess.PIPE if read else None).stdout
    build.require(go('env','GOVERSION',read=True).strip()==b'go1.27.3','use Go 1.27.3')
    mod = json.loads(go('mod','edit','-json',read=True))
    build.require(not any(mod.get(k) for k in ('Replace','Exclude','Toolchain','Tool')) and
                  [(r['Path'],r['Version']) for r in mod['Require'] if not r.get('Indirect')] == [(build.MODULE,SDK),('github.com/cloudwego/eino','v0.9.22')], 'module input')
    before = source(root)
    go('mod','download',build.MODULE+'@'+SDK)
    env['GOPROXY']=public
    if init:
        build.require(not online and not (root/'go.sum').exists(), 'initialize only once from local cache')
        go('list','-mod=mod','-deps','-test','./...',read=True)
        go('mod','edit','-fmt')
        build.require(source(root)==before,'module changed')
        for name in ('go.mod','go.sum'):
            (root/name).write_bytes((work/name).read_bytes())
        return
    go('list','-mod=readonly','-deps','-test','./...',read=True)
    # verify also reads transitive go.mod files outside the compiled package set.
    go('mod','verify')
    build.require(source(work)==before, 'module checksums changed')
    env['GOPROXY']='off'
    go('test','-mod=readonly','-count=1','-v','./...')
    if test:
        return
    flags = ['build','-mod=readonly','-buildvcs=false','-trimpath','-ldflags=-s -w -buildid= -X '+MODULE+'.SourceDigest='+before]
    for cmd in ['pack','worker']:
        go(*flags,'-o',str(temp/(cmd+'.exe')),'./cmd/'+cmd)
    build.require(source(root)==source(work)==before,'build input drift')
    subprocess.run([temp/'pack.exe',temp/'worker.exe',temp/'out'],env=env,cwd=temp,check=True)
    data=(temp/'out'/NAME).read_bytes()
    with zipfile.ZipFile(temp/'out'/NAME) as archive:
        build.require(archive.namelist()==['manifest.json','engine.exe'],'unexpected files')
        d=json.loads(archive.read('manifest.json'))
        build.require(d['imageSha256']==sha(archive.read('engine.exe')) and d['sdk']==SDK and d['protocol']=='aboard.workflow-engine/1' and before in d['manifest']['package'].values(),'bad identity')
    print('engine',len(data),sha(data),'image',d['imageSha256'],'source',before)
    return data


def main():
    ap=argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--out',type=Path,default=build.ROOT/'dist-engine')
    ap.add_argument('--initialize-sums',action='store_true')
    ap.add_argument('--verify-clean',action='store_true')
    ap.add_argument('--fetch-public',action='store_true',help='allow downloading checksum-locked public Go dependencies')
    ap.add_argument('--test',action='store_true')
    args=ap.parse_args()
    with tempfile.TemporaryDirectory() as td:
        data=compile_engine(Path(td),args.initialize_sums,args.fetch_public,args.test)
    if not data:
        return
    if args.verify_clean:
        with tempfile.TemporaryDirectory() as td:
            build.require(compile_engine(Path(td),False,args.fetch_public)==data,'clean build differs')
    ref=build.ROOT/'delivery/eino-1.0.0'/NAME
    if ref.exists():
        build.require(ref.read_bytes()==data,'changed released engine')
    args.out.mkdir(parents=True,exist_ok=False)
    (args.out/NAME).write_bytes(data)
    (args.out/(NAME+'.sha256')).write_bytes(f'{sha(data)}  {NAME}\n'.encode())


if __name__=='__main__':
    main()
