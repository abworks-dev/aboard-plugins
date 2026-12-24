"""Exercise a packaged PDF Source through its public Knowledge frames."""

from base64 import b64encode
from hashlib import sha256
import json
import os
from pathlib import Path
import shutil
import subprocess
from zipfile import ZipFile
import zlib

VERSION = 'aboard.knowledge-runtime/1'
CONFIG = 'a' * 64
GENERATION = 'generation-pdf-probe'


def require(condition, message):
    if not condition:
        raise ValueError(message)


def make_pdf(pages, *, labels='', encrypt=False, unicode_cjk=False):
    parts = [b'%PDF-1.4\n']
    offsets = [0, 0]

    def add_obj(body: bytes) -> int:
        offsets.append(sum(len(p) for p in parts))
        num = len(offsets)
        parts.append(f'{num} 0 obj\n'.encode() + body + b'\nendobj\n')
        return num

    if unicode_cjk:
        cmap = (b'/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n'
                b'1 begincodespacerange\n<0001> <0004>\nendcodespacerange\n'
                b'4 beginbfchar\n<0001> <9000>\n<0002> <6B3E>\n<0003> <6761>\n<0004> <6B3E>\nendbfchar\n'
                b'endcmap\nend\nend\n')
        tu = add_obj(f'<< /Length {len(cmap)} >>\nstream\n'.encode() + cmap + b'\nendstream')
        font = add_obj(f'<< /Type /Font /Subtype /Type0 /BaseFont /SyntheticCJK /Encoding /Identity-H /ToUnicode {tu} 0 R >>'.encode())
    else:
        font = add_obj(b'<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>')

    kids = []
    for stream_text in pages:
        zb = zlib.compress(stream_text.encode('ascii'))
        c_obj = add_obj(f'<< /Filter /FlateDecode /Length {len(zb)} >>\nstream\n'.encode() + zb + b'\nendstream')
        p_obj = add_obj(f'<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 {font} 0 R >> >> /Contents {c_obj} 0 R >>'.encode())
        kids.append(f'{p_obj} 0 R')

    offsets[0] = sum(len(p) for p in parts)
    cat = '<< /Type /Catalog /Pages 2 0 R' + (f' /PageLabels {labels}' if labels else '') + ' >>'
    parts.append(f'1 0 obj\n{cat}\nendobj\n'.encode())
    offsets[1] = sum(len(p) for p in parts)
    parts.append(f'2 0 obj\n<< /Type /Pages /Kids [ {" ".join(kids)} ] /Count {len(kids)} >>\nendobj\n'.encode())

    xref = sum(len(p) for p in parts)
    parts.append(f'xref\n0 {len(offsets) + 1}\n0000000000 65535 f \n'.encode())
    for off in offsets:
        parts.append(f'{off:010d} 00000 n \n'.encode())
    trailer = f'<< /Size {len(offsets) + 1} /Root 1 0 R' + (' /Encrypt << /V 1 >>' if encrypt else '') + ' >>'
    parts.append(f'trailer\n{trailer}\nstartxref\n{xref}\n%%EOF\n'.encode())
    return b''.join(parts)


PDF_LATIN = make_pdf(
    ['BT /F1 12 Tf 72 720 Td (Intro policy) Tj ET', 'BT /F1 12 Tf 72 720 Td (Refund terms) Tj ET'],
    labels='<< /Nums [ 0 << /S /r /St 1 >> 1 << /P (A-) /S /D /St 10 >> ] >>',
)
PDF_CJK = make_pdf(['BT /F1 12 Tf <0001000200030004> Tj ET'], unicode_cjk=True)


def frame(archive_digest, raw=PDF_LATIN, **changes):
    source = dict(workspaceId='workspace-pdf-probe', principalId='principal-pdf-probe',
                  sourceId='source-pdf-probe', version=3, inputDigest=sha256(raw).hexdigest(),
                  packageDigest=archive_digest, configDigest=CONFIG, kind='pdf-text', allowedStart=0,
                  allowedEnd=len(raw), raw=b64encode(raw).decode(), budget=dict(maxBytes=len(raw), maxResults=10, timeout=0))
    source.update(changes)
    return dict(version=VERSION, operation='source', generation=GENERATION,
                packageDigest=archive_digest, configurationDigest=CONFIG, source=source)


def worker_from(path, expected, scratch, platform):
    require(sha256(path.read_bytes()).hexdigest() == expected, 'unexpected archive SHA-256')
    with ZipFile(path) as archive:
        manifest = json.loads(archive.read('manifest.json'))
        require(manifest['platform'] == platform, 'unexpected target platform')
        binary = archive.read('worker.exe' if platform == 'windows-amd64' else 'worker')
    require(sha256(binary).hexdigest() == manifest['workerSha256'], 'unexpected worker SHA-256')
    worker = scratch / ('worker.exe' if platform == 'windows-amd64' else 'worker')
    worker.write_bytes(binary)
    if platform == 'linux-amd64':
        worker.chmod(0o700)
    return worker


def probe_worker(worker, package_digest, platform):
    env = {key: os.environ[key] for key in ('SystemRoot', 'WINDIR', 'PATH') if key in os.environ}
    probes = 0

    def invoke(payload, name, *, malformed=False, status=None):
        nonlocal probes
        data = (json.dumps(payload, separators=(',', ':')) + '\n').encode()
        result = subprocess.run([str(worker.resolve())], cwd=worker.parent, env=env, input=data, capture_output=True, timeout=10)
        if malformed:
            require(result.returncode != 0 and not result.stdout and not result.stderr, f'{name}: invalid request produced output')
            probes += 1
            return None
        require(result.returncode == 0 and not result.stderr and result.stdout.endswith(b'\n') and
                result.stdout.count(b'\n') == 1, f'{name}: worker did not emit one result')
        answer = json.loads(result.stdout)
        require(all(answer.get(key) == payload[key] for key in (
            'version', 'operation', 'generation', 'packageDigest', 'configurationDigest')),
                f'{name}: response binding differs')
        if status:
            require(answer.get('status') == status and answer.get('error') and 'source' not in answer,
                    f'{name}: worker returned a partial or successful source document')
        probes += 1
        return answer

    request = frame(package_digest)
    got = invoke(request, 'valid PDF with PageLabels')
    require(got.get('status') == 'ok' and 'error' not in got, 'valid PDF failed')
    src = got['source']
    units = src['document']['units']
    require(src['document']['kind'] == 'pdf-text' and src['document']['adapter'] == 'aboard.knowledge.source.pdf.v1' and
            src['parserVersion'] == 'pdf-text/1' and len(units) == 2 and
            units[0] == dict(unitId='page-1', text='Intro policy', location=dict(kind='pdf-page', pageOrdinal=1, pageLabel='i')) and
            units[1] == dict(unitId='page-2', text='Refund terms', location=dict(kind='pdf-page', pageOrdinal=2, pageLabel='A-10')),
            f'valid PDF unexpected units: {src}')

    cjk_got = invoke(frame(package_digest, raw=PDF_CJK, kind='pdf'), 'valid CJK ToUnicode PDF')
    require(cjk_got.get('status') == 'ok' and cjk_got['source']['document']['units'][0]['text'] == '退款条款',
            f'CJK PDF failed: {cjk_got}')

    enc = make_pdf(['BT /F1 12 Tf (secret) Tj ET'], encrypt=True)
    blank = make_pdf(['q 0 0 100 100 re f Q'])
    nul_label = make_pdf(['BT /F1 12 Tf (ok) Tj ET'], labels='<< /Nums [ 0 << /P (bad\\000label) >> ] >>')
    cases = {
        'missing workspace': frame(package_digest, workspaceId=''),
        'input digest mismatch': frame(package_digest, inputDigest='b' * 64),
        'wrong kind': frame(package_digest, kind='xlsx'),
        'byte budget exceeded': frame(package_digest, budget=dict(maxBytes=len(PDF_LATIN) - 1, maxResults=10, timeout=0)),
        'page budget exceeded': frame(package_digest, budget=dict(maxBytes=len(PDF_LATIN), maxResults=1, timeout=0)),
        'encrypted PDF': frame(package_digest, raw=enc, budget=dict(maxBytes=len(enc), maxResults=10, timeout=0)),
        'image-only PDF': frame(package_digest, raw=blank, budget=dict(maxBytes=len(blank), maxResults=10, timeout=0)),
        'nul page label': frame(package_digest, raw=nul_label, budget=dict(maxBytes=len(nul_label), maxResults=10, timeout=0)),
    }
    for name, payload in cases.items():
        invoke(payload, name, status='error')

    invoke(dict(request, operation='index'), 'wrong operation', malformed=True)
    invoke(dict(request, index={}), 'mixed payload', malformed=True)
    invoke(dict(request, unexpected=True), 'unknown property', malformed=True)
    return probes


def probe(package, platform, scratch, *, linux=False):
    with ZipFile(package) as archive:
        require(('worker.exe' if platform == 'windows-amd64' else 'worker') in archive.namelist(), 'worker absent from package')
    pin = sha256(package.read_bytes()).hexdigest()
    scratch.mkdir()
    if not linux:
        return probe_worker(worker_from(package, pin, scratch, platform), pin, platform)
    shutil.copyfile(package, scratch / 'candidate.zip')
    shutil.copyfile(Path(__file__), scratch / 'probe.py')
    script = ('import hashlib,json,pathlib,sys; sys.path.insert(0,"."); import probe; '
              'r=pathlib.Path("."); package=r/"candidate.zip"; pin=hashlib.sha256(package.read_bytes()).hexdigest(); '
              'w=probe.worker_from(package,pin,r,"linux-amd64"); print(json.dumps({"probes":probe.probe_worker(w,pin,"linux-amd64")}))')
    result = subprocess.run(['wsl.exe', '-d', 'Ubuntu', '--exec', 'python3', '-B', '-c', script],
                            cwd=scratch, capture_output=True, timeout=60)
    if result.returncode != 0:
        raise ValueError(f'Linux worker probe failed ({result.returncode}): {result.stderr.decode(errors="replace")}')
    return json.loads(result.stdout)['probes']
