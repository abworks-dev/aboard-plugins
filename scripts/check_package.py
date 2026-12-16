"""Smoke test the actual CI-produced executable, never an incoming archive."""
import hashlib
import json
from pathlib import Path
import struct
import subprocess
import tempfile
import zipfile


def check(ok, why):
    if not ok:
        raise ValueError(why)


def frame(obj):
    raw = json.dumps(obj, ensure_ascii=False, separators=(',', ':')).encode()
    return struct.pack('>I', len(raw)) + raw


def verify(output: Path, *, frontend=False, business=False):
    archive, = output.glob('*.zip')
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    check(archive.with_suffix('.zip.sha256').read_bytes() == f'{digest}  {archive.name}\n'.encode(), 'wrong archive digest')
    with zipfile.ZipFile(archive) as z:
        check(z.namelist() == ['manifest.json', 'retriever.exe'] + (['frontend.json'] if frontend else []), 'unexpected payload')
        if frontend:
            resource = Path(__file__).resolve().parents[1] / 'versions/sag-wiki-1.1/cmd/pack/frontend.json'
            check(z.read('frontend.json') == resource.read_bytes().strip(), 'frontend differs from author input')
        desc = json.loads(z.read('manifest.json'))
        image = z.read('retriever.exe')
    check(hashlib.sha256(image).hexdigest() == desc['imageSha256'], 'wrong image')
    manifest = desc['manifest']
    call = 'b' * 32
    hello = dict(protocol=desc['protocol'], id=call, provider=manifest['provider'],
                 package=manifest['package']['packageId'], version=manifest['package']['version'])
    with tempfile.TemporaryDirectory(dir=output.parent) as temp:
        exe = Path(temp) / 'retriever.exe'
        exe.write_bytes(image)

        def invoke(data):
            return subprocess.run([exe], input=data, cwd=temp, capture_output=True, timeout=10)

        rejected = invoke(frame({**hello, 'protocol': 'unexpected'}))
        check(rejected.returncode != 0 and not rejected.stdout, 'wrong protocol received an answer')
        if business:
            data = dict(Query='probe', Documents=[dict(ID='probe@1', Title='', Body='probe')], Settings=[])
            reply = invoke(frame(hello) + frame(dict(id=call, input=data)))
            check(reply.returncode == 0 and reply.stdout.startswith(frame(hello)), 'business handshake failed')
            payload = reply.stdout[len(frame(hello)):]
            check(len(payload) > 4 and struct.unpack('>I', payload[:4])[0] == len(payload)-4 and
                  json.loads(payload[4:]) == dict(id=call, matches=[]), 'unexpected business probe result')
            return
        for scope, query, wanted in [('仅正文', '借阅', 'Body'), ('仅标题', '借阅', 'Title'), ('仅正文', '其他', None)]:
            doc = dict(ID='doc@1', Title='借阅', Body='📕\n  • 借阅期限')
            request = dict(Query=query, Documents=[doc], Settings=[dict(key='scope', value=scope)])
            reply = invoke(frame(hello) + frame(dict(id=call, input=request)))
            check(reply.returncode == 0 and not reply.stderr and reply.stdout.startswith(frame(hello)), 'worker handshake failed')
            rest = reply.stdout[len(frame(hello)):]
            check(len(rest) > 4 and struct.unpack('>I', rest[:4])[0] == len(rest) - 4, 'bad frame')
            result = json.loads(rest[4:])
            check(result['id'] == call, 'changed call id')
            hits = result['matches']
            if wanted:
                offset = 11 if wanted == 'Body' else 0
                other = 'Title' if wanted == 'Body' else 'Body'
                check(len(hits) == 1 and hits[0]['Index'] == 0 and hits[0].get(other) is None and
                      hits[0][wanted] == {'Start': offset, 'End': offset + 6}, 'wrong matched field or byte span')
            else:
                check(hits == [], 'wrong empty answer')
        if frontend:
            def indexed(q, exchange):
                req = dict(Query=q, Documents=[doc], Settings=[dict(key='retention', value='跨启动复用')], index=exchange)
                result = invoke(frame(hello) + frame(dict(id=call, input=req)))
                check(result.returncode == 0 and result.stdout.startswith(frame(hello)), 'bad index exchange')
                payload = result.stdout[len(frame(hello)):]
                frames = []
                while payload:
                    size, = struct.unpack('>I', payload[:4])
                    frames.append(json.loads(payload[4:4+size]))
                    payload = payload[4+size:]
                check(len(frames) == 2 and all(f['id'] == call for f in frames), 'invalid index response')
                return frames
            a, fresh = indexed('重建索引', {'buildOnly': True})
            b, reused = indexed('期限', {'previous': fresh['built']})
            check(not a['matches'] and not fresh['reused'] and reused['reused'] and len(b['matches']) == 1 and 'built' not in reused, 'no cross-process reuse')
    print('worker protocol, refusal, UTF-8 offsets, scope and miss verified')
