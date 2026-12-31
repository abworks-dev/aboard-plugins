"""End-to-end cross-package worker matrix probe (Source -> Index -> Retrieval).

Exercises real packaged v2 Knowledge workers over public aboard.knowledge-runtime/1
stdin/stdout frames on windows-amd64 and (via WSL) linux-amd64 without installing
or touching Host/Workbench state.
"""

import argparse
from base64 import b64encode
from copy import deepcopy
from hashlib import sha256
from io import BytesIO
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from zipfile import ZIP_DEFLATED, ZipFile
import zlib

VERSION = 'aboard.knowledge-runtime/1'
SOURCE_CONFIG = 'a' * 64
INDEX_CONFIG = 'b' * 64
RETRIEVAL_CONFIG = 'c' * 64
OUTER_GENERATIONS = dict(source='1', index='2', retrieval='3')
INDEX_GENERATION = '44444444-4444-4444-8444-444444444444'


def require(condition, message):
    if not condition:
        raise ValueError(message)


def make_srt():
    return (
        '1\r\n00:00:00,000 --> 00:00:01,500\r\n字幕前言\r\n\r\n'
        '2\r\n00:00:01,500 --> 00:00:03,000\r\n退款政策 SRTMARKER 说明\r\n'
    ).encode('utf-8')


def make_vtt():
    return (
        'WEBVTT\n\n'
        'cue-alpha\n00:00:00.500 --> 00:00:02.000\n退款流程 VTTMARKER 校验\n'
    ).encode('utf-8')


def make_txt():
    return ('\ufeff第一段概述\n\n第二段：退款细则 TXTMARKER 记录\n').encode('utf-8')


def make_xlsx():
    buf = BytesIO()
    with ZipFile(buf, 'w', compression=ZIP_DEFLATED) as zf:
        zf.writestr('[Content_Types].xml',
                    '<?xml version="1.0" encoding="UTF-8"?>'
                    '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
                    '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
                    '<Default Extension="xml" ContentType="application/xml"/>'
                    '<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>'
                    '<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>'
                    '<Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>'
                    '</Types>')
        zf.writestr('_rels/.rels',
                    '<?xml version="1.0" encoding="UTF-8"?>'
                    '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
                    '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>'
                    '</Relationships>')
        zf.writestr('xl/workbook.xml',
                    '<?xml version="1.0" encoding="UTF-8"?>'
                    '<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" '
                    'xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">'
                    '<sheets><sheet name="Pricing" sheetId="1" r:id="rId1"/></sheets>'
                    '</workbook>')
        zf.writestr('xl/_rels/workbook.xml.rels',
                    '<?xml version="1.0" encoding="UTF-8"?>'
                    '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
                    '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>'
                    '<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>'
                    '</Relationships>')
        zf.writestr('xl/sharedStrings.xml',
                    '<?xml version="1.0" encoding="UTF-8"?>'
                    '<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="3" uniqueCount="3">'
                    '<si><t>Item</t></si><si><t>Amount</t></si><si><t>退款条目 XLSXMARKER</t></si>'
                    '</sst>')
        zf.writestr('xl/worksheets/sheet1.xml',
                    '<?xml version="1.0" encoding="UTF-8"?>'
                    '<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
                    '<sheetData>'
                    '<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>1</v></c></row>'
                    '<row r="2"><c r="A2" t="s"><v>2</v></c><c r="B2"><f>100+99</f><v>199</v></c></row>'
                    '</sheetData>'
                    '</worksheet>')
    return buf.getvalue()


def make_pdf():
    out = bytearray(b'%PDF-1.4\n')
    offsets = [0, 0]

    def add_obj(body_bytes):
        offsets.append(len(out))
        num = len(offsets)
        out.extend(f'{num} 0 obj\n'.encode('ascii'))
        out.extend(body_bytes)
        out.extend(b'\nendobj\n')
        return num

    # Type0 font with ToUnicode mapping for "退款" (<0001> -> U+9000, <0002> -> U+6B3E)
    cmap = (
        '/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n'
        '1 begincodespacerange\n<0001> <0002>\nendcodespacerange\n'
        '2 beginbfchar\n<0001> <9000>\n<0002> <6B3E>\nendbfchar\n'
        'endcmap\nend\nend\n'
    ).encode('ascii')
    tu_obj = add_obj(f'<< /Length {len(cmap)} >>\nstream\n'.encode('ascii') + cmap + b'\nendstream')
    cjk_font = add_obj(
        f'<< /Type /Font /Subtype /Type0 /BaseFont /MatrixCJK /Encoding /Identity-H /ToUnicode {tu_obj} 0 R >>'.encode('ascii')
    )
    lat_font = add_obj(b'<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>')

    p1_stream = zlib.compress(b'BT /F2 12 Tf 72 720 Td (Cover summary) Tj ET')
    p1_content = add_obj(
        f'<< /Filter /FlateDecode /Length {len(p1_stream)} >>\nstream\n'.encode('ascii') + p1_stream + b'\nendstream'
    )
    p1_obj = add_obj(
        f'<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 {cjk_font} 0 R /F2 {lat_font} 0 R >> >> /Contents {p1_content} 0 R >>'.encode('ascii')
    )

    p2_stream = zlib.compress(b'BT /F1 12 Tf 72 720 Td <00010002> Tj /F2 12 Tf ( PDFMARKER policy) Tj ET')
    p2_content = add_obj(
        f'<< /Filter /FlateDecode /Length {len(p2_stream)} >>\nstream\n'.encode('ascii') + p2_stream + b'\nendstream'
    )
    p2_obj = add_obj(
        f'<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 {cjk_font} 0 R /F2 {lat_font} 0 R >> >> /Contents {p2_content} 0 R >>'.encode('ascii')
    )

    offsets[0] = len(out)
    out.extend(b'1 0 obj\n<< /Type /Catalog /Pages 2 0 R /PageLabels << /Nums [ 0 << /S /r /St 1 >> 1 << /P (A-) /S /D /St 10 >> ] >> >>\nendobj\n')
    offsets[1] = len(out)
    out.extend(f'2 0 obj\n<< /Type /Pages /Kids [ {p1_obj} 0 R {p2_obj} 0 R ] /Count 2 >>\nendobj\n'.encode('ascii'))

    xref_start = len(out)
    out.extend(f'xref\n0 {len(offsets) + 1}\n0000000000 65535 f \n'.encode('ascii'))
    for off in offsets:
        out.extend(f'{off:010d} 00000 n \n'.encode('ascii'))
    out.extend(f'trailer\n<< /Size {len(offsets) + 1} /Root 1 0 R >>\nstartxref\n{xref_start}\n%%EOF\n'.encode('ascii'))
    return bytes(out)


def extract_worker(archive_path, scratch, name, platform):
    raw_zip = archive_path.read_bytes()
    pin = sha256(raw_zip).hexdigest()
    exe_name = 'worker.exe' if platform == 'windows-amd64' else 'worker'
    with ZipFile(BytesIO(raw_zip)) as zf:
        manifest = json.loads(zf.read('manifest.json'))
        require(manifest['platform'] == platform, f'{name}: manifest platform {manifest["platform"]} != {platform}')
        binary = zf.read(exe_name)
    require(sha256(binary).hexdigest() == manifest['workerSha256'], f'{name}: worker SHA-256 mismatch')
    out_path = scratch / f'{name}{".exe" if platform == "windows-amd64" else ""}'
    out_path.write_bytes(binary)
    if not platform.startswith('windows-'):
        out_path.chmod(0o700)
    return out_path, pin, manifest['id']


def invoke(worker, operation, pin, cfg, value):
    frame = dict(
        version=VERSION,
        operation=operation,
        generation=OUTER_GENERATIONS[operation],
        packageDigest=pin,
        configurationDigest=cfg,
        **{operation: value},
    )
    env = {k: os.environ[k] for k in ('SystemRoot', 'WINDIR', 'PATH') if k in os.environ}
    data = (json.dumps(frame, ensure_ascii=False, separators=(',', ':')) + '\n').encode('utf-8')
    res = subprocess.run([str(worker.resolve())], cwd=worker.parent, env=env, input=data, capture_output=True, timeout=20)
    require(res.returncode == 0 and not res.stderr and res.stdout.endswith(b'\n') and res.stdout.count(b'\n') == 1,
            f'{worker.name}: process error rc={res.returncode} stderr={res.stderr.decode(errors="replace")!r}')
    ans = json.loads(res.stdout)
    require(all(ans.get(k) == frame[k] for k in ('version', 'operation', 'generation', 'packageDigest', 'configurationDigest')),
            f'{worker.name}: response binding mismatch')
    return ans


def run_matrix(archives, platform, scratch):
    workers = {}
    pins = {}
    package_ids = {}
    for role, path in archives.items():
        w, pin, pkg_id = extract_worker(path, scratch, role, platform)
        workers[role] = w
        pins[role] = pin
        package_ids[role] = pkg_id

    specs = [
        ('srt', 'srt', 'srt', 'subtitle-cue', 'SRTMARKER', make_srt()),
        ('vtt', 'vtt', 'vtt', 'subtitle-cue', 'VTTMARKER', make_vtt()),
        ('txt', 'txt', 'txt', 'text-lines', 'TXTMARKER', make_txt()),
        ('xlsx', 'xlsx', 'xlsx', 'xlsx-row', 'XLSXMARKER', make_xlsx()),
        ('pdf', 'pdf', 'pdf-text', 'pdf-page', 'PDFMARKER', make_pdf()),
    ]

    source_docs = []
    source_meta = {}
    units_by_source = {}
    for idx, (role, req_kind, want_kind, want_loc_kind, token, raw) in enumerate(specs, start=1):
        input_digest = sha256(raw).hexdigest()
        req = dict(
            workspaceId='ws-matrix',
            principalId='principal-matrix',
            sourceId=f'src-{role}',
            version=idx,
            inputDigest=input_digest,
            packageDigest=pins[role],
            configDigest=SOURCE_CONFIG,
            kind=req_kind,
            allowedStart=0,
            allowedEnd=len(raw),
            raw=b64encode(raw).decode('ascii'),
            budget=dict(maxBytes=len(raw) + 4096, maxResults=100, timeout=0),
        )
        ans = invoke(workers[role], 'source', pins[role], SOURCE_CONFIG, req)
        require(ans['status'] == 'ok', f'source {role} failed: {ans.get("error")}')
        doc = ans['source']['document']
        require(doc['kind'] == want_kind, f'source {role} kind {doc["kind"]!r} != {want_kind!r}')
        require(doc['inputSha256'] == input_digest and doc['inputBytes'] == len(raw), f'source {role} lost input binding')
        require(len(doc['units']) >= 1 and all(u['location']['kind'] == want_loc_kind for u in doc['units']),
                f'source {role} unexpected locations: {doc["units"]}')
        if role == 'xlsx':
            require(len(doc['units']) == 2 and
                    doc['units'][0]['location'] == dict(kind='xlsx-row', sheet='Pricing', range='A1:B1', row=1) and
                    doc['units'][1]['location'] == dict(kind='xlsx-row', sheet='Pricing', range='A2:B2', row=2),
                    f'xlsx unexpected locations: {[u["location"] for u in doc["units"]]}')
            require('[formula: 100+99]' in doc['units'][1]['text'] and '199' in doc['units'][1]['text'],
                    f'xlsx lost cached formula text: {doc["units"][1]["text"]!r}')
        if role == 'pdf':
            require(len(doc['units']) == 2 and
                    doc['units'][0]['location'] == dict(kind='pdf-page', pageOrdinal=1, pageLabel='i') and
                    doc['units'][1]['location'] == dict(kind='pdf-page', pageOrdinal=2, pageLabel='A-10'),
                    f'pdf unexpected page locations: {[u["location"] for u in doc["units"]]}')

        src_ver = dict(sourceId=req['sourceId'], version=idx, contentDigest=sha256(f'content-{role}'.encode()).hexdigest())
        source_docs.append(dict(source=src_ver, document=doc))
        units_by_source[req['sourceId']] = {u['unitId']: u for u in doc['units']}
        source_meta[role] = dict(
            sourceId=req['sourceId'],
            documentKind=doc['kind'],
            adapter=doc['adapter'],
            inputSHA256=input_digest,
            unitCount=len(doc['units']),
            token=token,
        )

    sources = [item['source'] for item in source_docs]

    # Projected (existing-text) copy to verify digest invariance vs location-preserving index
    projected_docs = deepcopy(source_docs)
    for item in projected_docs:
        item['document']['kind'] = 'existing'
        for u in item['document']['units']:
            u['location'] = dict(kind='existing-text')

    format_results = {}
    for fmt in ('terms-v1', 'index-v1'):
        binding = dict(
            generationId=INDEX_GENERATION,
            sources=sources,
            packageDigest=pins['index'],
            configDigest=INDEX_CONFIG,
            format=fmt,
            state='building',
            budget=dict(maxBytes=65536, maxResults=100, timeout=0),
        )
        idx_res = invoke(workers['index'], 'index', pins['index'], INDEX_CONFIG,
                         dict(generation=binding, documents=source_docs))
        require(idx_res['status'] == 'ok' and idx_res['generation'] == OUTER_GENERATIONS['index'] and
                idx_res['index']['generationId'] == INDEX_GENERATION and
                idx_res['index']['artifact']['generationId'] == INDEX_GENERATION and
                idx_res['index']['state'] == 'ready' and idx_res['index']['format'] == fmt,
                f'index {fmt} failed: {idx_res}')
        artifact = idx_res['index']['artifact']
        require(artifact['indexDigest'] == idx_res['index']['indexDigest'], f'index {fmt} digest mismatch')

        if fmt == 'terms-v1':
            proj_res = invoke(workers['index'], 'index', pins['index'], INDEX_CONFIG,
                              dict(generation=binding, documents=projected_docs))
            require(proj_res['status'] == 'ok' and proj_res['index']['indexDigest'] == artifact['indexDigest'],
                    'projected existing-text artifact digest diverged from location-preserving artifact')

        # 1) Multi-source CJK query hitting all 5 sources
        ret_req = dict(
            workspaceId='ws-matrix',
            principalId='principal-matrix',
            query='退款',
            limit=10,
            allowed=sources,
            generation=dict(binding, state='published'),
            packageDigest=binding['packageDigest'],
            configDigest=binding['configDigest'],
            budget=dict(maxBytes=65536, maxResults=10, timeout=0),
            index=artifact,
        )
        ret_res = invoke(workers['retrieval'], 'retrieval', pins['retrieval'], RETRIEVAL_CONFIG, ret_req)
        require(ret_res['status'] == 'ok' and ret_res['generation'] == OUTER_GENERATIONS['retrieval'] and
                ret_res['retrieval']['generationId'] == INDEX_GENERATION,
                f'retrieval {fmt} failed: {ret_res}')
        cands = ret_res['retrieval']['candidates']
        hit_sources = sorted({c['sourceId'] for c in cands})
        require(hit_sources == ['src-pdf', 'src-srt', 'src-txt', 'src-vtt', 'src-xlsx'],
                f'{fmt}: expected all 5 sources, got {hit_sources}')

        verified_hits = {}
        for c in cands:
            require(c['generationId'] == INDEX_GENERATION, f'{fmt}: candidate generationId mismatch')
            unit = units_by_source[c['sourceId']][c['unitId']]
            sliced = unit['text'].encode('utf-8')[c['start']:c['end']].decode('utf-8')
            require(sliced == c['text'] and '退款' in sliced,
                    f'{fmt}: bad span for {c["sourceId"]}: {sliced!r} vs {c["text"]!r}')
            require(c['packageDigest'] == pins['index'] and c['configDigest'] == INDEX_CONFIG,
                    f'{fmt}: candidate lost Index lock')
            verified_hits[c['sourceId']] = dict(
                unitId=c['unitId'],
                byteRange=[c['start'], c['end']],
                text=c['text'],
                location=unit['location'],
            )

        # 2) Targeted per-source unique token queries
        for role, _, _, _, token, _ in specs:
            t_req = dict(ret_req, query=token)
            t_res = invoke(workers['retrieval'], 'retrieval', pins['retrieval'], RETRIEVAL_CONFIG, t_req)
            require(t_res['status'] == 'ok' and len(t_res['retrieval']['candidates']) == 1 and
                    t_res['retrieval']['candidates'][0]['sourceId'] == f'src-{role}',
                    f'{fmt}: targeted token {token} failed: {t_res}')

        # 3) Revocation isolation (exclude pdf & xlsx)
        allowed_subset = [s for s in sources if s['sourceId'] not in ('src-pdf', 'src-xlsx')]
        rev_res = invoke(workers['retrieval'], 'retrieval', pins['retrieval'], RETRIEVAL_CONFIG,
                         dict(ret_req, allowed=allowed_subset))
        require(rev_res['status'] == 'ok', f'{fmt}: revocation query failed')
        rev_sources = sorted({c['sourceId'] for c in rev_res['retrieval']['candidates']})
        require(rev_sources == ['src-srt', 'src-txt', 'src-vtt'],
                f'{fmt}: revoked sources leaked: {rev_sources}')

        # 4) Outer-vs-inner package lock separation
        bad_lock = invoke(workers['retrieval'], 'retrieval', pins['retrieval'], RETRIEVAL_CONFIG,
                          dict(ret_req, packageDigest=pins['retrieval']))
        require(bad_lock['status'] == 'error' and 'retrieval' not in bad_lock,
                f'{fmt}: retrieval accepted outer lock as inner Index lock')

        format_results[fmt] = dict(
            indexDigest=artifact['indexDigest'],
            entryCount=len(artifact['entries']),
            multiSourceHits=verified_hits,
            revokedSourcesFiltered=rev_sources,
            mismatchedInnerBinding='error',
        )

    return dict(
        platform=platform,
        packageIds=package_ids,
        packageSHA256=pins,
        sources=source_meta,
        formats=format_results,
        projectedDigestMatchesTermsV1=True,
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for role in ('srt', 'vtt', 'txt', 'xlsx', 'pdf', 'index', 'retrieval'):
        parser.add_argument(f'--{role}', type=Path, required=True)
    parser.add_argument(
        '--platform',
        choices=('windows-amd64', 'linux-amd64', 'linux-arm64', 'darwin-arm64', 'darwin-amd64'),
        default='windows-amd64',
    )
    parser.add_argument('--wsl', action='store_true', help='Run linux-amd64 matrix inside WSL Ubuntu')
    parser.add_argument('--scratch-parent', type=Path, required=True)
    args = parser.parse_args()

    archives = {role: getattr(args, role).resolve() for role in ('srt', 'vtt', 'txt', 'xlsx', 'pdf', 'index', 'retrieval')}
    scratch_parent = args.scratch_parent.resolve()
    scratch_parent.mkdir(parents=True, exist_ok=True)

    with tempfile.TemporaryDirectory(prefix='.matrix-probe-', dir=scratch_parent) as tmp:
        scratch = Path(tmp)
        if args.wsl:
            require(args.platform == 'linux-amd64', '--wsl requires --platform linux-amd64')
            staged = {}
            for role, path in archives.items():
                dst = scratch / f'{role}.zip'
                shutil.copyfile(path, dst)
                staged[role] = dst.name
            shutil.copyfile(Path(__file__), scratch / 'matrix_probe.py')
            script = (
                'import json, pathlib, sys; sys.path.insert(0, "."); import matrix_probe; '
                'r = pathlib.Path("."); '
                f'archives = {{k: r / v for k, v in {json.dumps(staged)}.items()}}; '
                'print(json.dumps(matrix_probe.run_matrix(archives, "linux-amd64", r), ensure_ascii=False, indent=2))'
            )
            res = subprocess.run(['wsl.exe', '-d', 'Ubuntu', '--exec', 'python3', '-B', '-c', script],
                                 cwd=scratch, capture_output=True, timeout=90)
            if res.returncode != 0:
                raise ValueError(f'WSL matrix probe failed ({res.returncode}): {res.stderr.decode(errors="replace")}')
            print(res.stdout.decode('utf-8').rstrip())
        else:
            report = run_matrix(archives, args.platform, scratch)
            print(json.dumps(report, ensure_ascii=False, indent=2))


if __name__ == '__main__':
    main()
