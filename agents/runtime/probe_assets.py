"""Probe a verified Agent closure using one exported synthetic HostStage vector."""

import argparse
from hashlib import sha256
import os
from pathlib import Path
import platform
import subprocess

from build_assets import copy_payload, json_bytes, read_json, require, scratch, verify


def probe(archive_path, pin_path, vector_path, vector_digest):
    pin = read_json(pin_path.read_bytes())
    manifest = verify(archive_path, pin)
    machine = platform.machine().lower()
    system = platform.system().lower()
    require(machine in ('amd64', 'x86_64') and manifest['platform'] == f'{system}-amd64',
            'probe requires the matching native platform')

    vectors_bytes = vector_path.read_bytes()
    require(sha256(vectors_bytes).hexdigest() == vector_digest, 'exported Agent vector digest mismatch')
    vectors = read_json(vectors_bytes)
    stages = [case for case in vectors if case.get('id') == 'control-hostStage']
    require(len(stages) == 1, 'expected one exported synthetic HostStage vector')
    request = stages[0]['raw'].encode()
    stage = read_json(request)
    require(stage['kind'] == 'hostStage' and stage['scope']['runtime']['contractVersion'] == 'aboard-agent-runtime/1',
            'wrong Agent HostStage vector')

    env = {key: os.environ[key] for key in ('SystemRoot', 'WINDIR') if key in os.environ and system == 'windows'}
    with scratch('aboard-agent-probe-') as directory:
        copy_payload(archive_path, manifest, directory)
        node = directory / manifest['node']['path']
        prefix = len(request).to_bytes(4, 'big')
        version = subprocess.run([node, '--version'], cwd=directory, env=env, stdin=subprocess.DEVNULL,
                                 capture_output=True, check=True, timeout=10)
        require(version.stdout.strip().decode() == f'v{manifest["node"]["version"]}' and not version.stderr,
                'Node version differs from the asset manifest')
        result = subprocess.run([node, directory / manifest['entry']], cwd=directory, env=env,
                                input=prefix + request, capture_output=True, timeout=20)
        require(result.returncode == 0 and not result.stderr, f'Agent process failed, exit {result.returncode}')
        size = int.from_bytes(result.stdout[:4], 'big')
        require(0 < size <= 1048576 and len(result.stdout) == size + 4, 'expected one Agent control frame')
        reply = read_json(result.stdout[4:])
        require(reply['kind'] == 'runtimeStaged' and reply['replyTo'] == stage['frameId'] and
                reply['scope'] == stage['scope'] and reply['generation'] == stage['generation'] and
                reply['sequence'] == stage['sequence'] and reply['capabilities']['multiTurn'] is True,
                'Stage acknowledgement does not match the exported request')
    return {'platform': manifest['platform'], 'archiveSha256': pin['archiveSha256'],
            'nodeVersion': manifest['node']['version'], 'vectorSha256': vector_digest, 'frame': reply['kind'],
            'runtime': stage['scope']['runtime']['runtimeId'], 'exitCode': result.returncode}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--archive', type=Path, required=True)
    parser.add_argument('--pin', type=Path, required=True)
    parser.add_argument('--vectors', type=Path, required=True)
    parser.add_argument('--vectors-sha256', required=True)
    args = parser.parse_args()
    print(json_bytes(probe(args.archive, args.pin, args.vectors, args.vectors_sha256)).decode().rstrip())


if __name__ == '__main__':
    main()
