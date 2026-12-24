"""Exercise a packaged XLSX Source through its public Knowledge frames."""

from base64 import b64encode
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
import shutil
import subprocess
from zipfile import ZipFile, ZIP_DEFLATED

VERSION = 'aboard.knowledge-runtime/1'
CONFIG = 'a' * 64
GENERATION = 'generation-xlsx-probe'


def require(condition, message):
    if not condition:
        raise ValueError(message)


def make_xlsx(extra=None):
    entries = {
        '[Content_Types].xml': '<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/></Types>',
        'xl/workbook.xml': '<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="价格表" sheetId="1" r:id="rId1"/></sheets></workbook>',
        'xl/_rels/workbook.xml.rels': '<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/></Relationships>',
        'xl/sharedStrings.xml': '<?xml version="1.0" encoding="UTF-8"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>品名</t></si><si><t>退款条款</t></si><si><t>标准纸箱</t></si></sst>',
        'xl/worksheets/sheet1.xml': '<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row><row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"><f>1+1</f><v>42</v></c></row></sheetData></worksheet>',
    }
    if extra:
        entries.update(extra)
    buf = BytesIO()
    with ZipFile(buf, 'w', ZIP_DEFLATED) as z:
        for name in sorted(entries):
            z.writestr(name, entries[name].encode('utf-8'))
    return buf.getvalue()


XLSX = make_xlsx()


def frame(archive_digest, raw=XLSX, **changes):
    source = dict(workspaceId='workspace-xlsx-probe', principalId='principal-xlsx-probe',
                  sourceId='source-xlsx-probe', version=3, inputDigest=sha256(raw).hexdigest(),
                  packageDigest=archive_digest, configDigest=CONFIG, kind='xlsx', allowedStart=0,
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
    got = invoke(request, 'valid XLSX')
    require(got.get('status') == 'ok' and 'error' not in got, 'valid XLSX failed')
    src = got['source']
    units = src['document']['units']
    require(src['document']['kind'] == 'xlsx' and src['document']['adapter'] == 'aboard.knowledge.source.xlsx.v1' and
            src['parserVersion'] == 'xlsx/1' and len(units) == 2 and
            units[0]['unitId'] == 'sheet-01-row-00001' and
            units[0]['location'] == dict(kind='xlsx-row', sheet='价格表', range='A1:B1', row=1) and
            units[1]['unitId'] == 'sheet-01-row-00002' and
            units[1]['location'] == dict(kind='xlsx-row', sheet='价格表', range='A2:B2', row=2) and
            '42 [formula: 1+1]' in units[1]['text'],
            f'valid XLSX unexpected units: {src}')

    macro_raw = make_xlsx({'xl/vbaProject.bin': 'macro'})
    cases = {
        'missing workspace': frame(package_digest, workspaceId=''),
        'input digest mismatch': frame(package_digest, inputDigest='b' * 64),
        'wrong kind': frame(package_digest, kind='txt'),
        'byte budget exceeded': frame(package_digest, budget=dict(maxBytes=len(XLSX) - 1, maxResults=10, timeout=0)),
        'unit budget exceeded': frame(package_digest, budget=dict(maxBytes=len(XLSX), maxResults=1, timeout=0)),
        'macro rejected': frame(package_digest, raw=macro_raw, budget=dict(maxBytes=len(macro_raw), maxResults=10, timeout=0)),
        'corrupt zip': frame(package_digest, raw=b'not-a-zip'),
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
