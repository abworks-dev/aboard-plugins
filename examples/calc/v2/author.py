"""Inspect a v2 archive or try freshly built, trusted local author source."""

from argparse import ArgumentParser
from pathlib import Path
from shutil import copyfile
from tempfile import TemporaryDirectory
import json
import subprocess

from .verify import (BUILD_FLAGS, MODULE, ROOT, SOURCE, copy_inputs, prepare_go, prepare_proxy,
                     prepare_worker, rebuild, run, sdk_archive, test_worker)


def inspect(args, work, proxy):
    project = work / 'author'
    project.mkdir()
    for name in ('go.mod', 'go.sum'):
        copyfile(SOURCE / name, project / name)
    env = prepare_go(args.go, work, proxy, project, quiet=True)
    cli = work / 'aboard-sdk.exe'
    run([args.go, 'build', *BUILD_FLAGS, '-o', cli, f'{MODULE}/cmd/aboard-sdk'], project, env, quiet=True)
    subprocess.run([cli, 'inspect', '-package', args.archive.resolve(strict=True), '-sha256', args.sha256],
                   cwd=project, check=True, timeout=20)


def trial(args, work, proxy):
    project = work / 'author'
    copy_inputs(args.source.resolve(strict=True), project)
    env = prepare_go(args.go, work, proxy, project, quiet=True)
    worker = work / 'worker.exe'
    run([args.go, 'build', *BUILD_FLAGS, '-o', worker, '.'], project, env, quiet=True)
    driver = project / 'trial.go'
    copyfile(SOURCE / 'testdata' / 'trial' / 'main.go', driver)
    cli = work / 'author-trial.exe'
    run([args.go, 'build', *BUILD_FLAGS, '-o', cli, driver], project, env, quiet=True)
    payload = json.dumps({'expression': args.expression, 'places': args.places}).encode('utf-8')
    subprocess.run([cli, project / 'manifest.json', worker], input=payload, cwd=project, check=True, timeout=15)


def check_source(args, work, proxy):
    if args.command == 'test':
        project, env, worker = prepare_worker(args.go, work, proxy, args.source.resolve(strict=True))
        test_worker(args.go, project, env, worker)
        return
    project = work / 'author'
    copy_inputs(args.source.resolve(strict=True), project)
    env = prepare_go(args.go, work, proxy, project)
    if args.command == 'check':
        run([args.go, 'vet', '-mod=readonly', './...'], project, env)


def main(argv):
    parser = ArgumentParser(prog='plugin.py', description=__doc__,
                            epilog='Use legacy-v1 --help for historical arithmetic tools.')
    commands = parser.add_subparsers(dest='command', required=True)
    check = commands.add_parser('inspect', help='read an independently pinned v2 ZIP without running it')
    check.add_argument('archive', type=Path)
    check.add_argument('sha256')
    local = commands.add_parser('try', help='run one trusted, freshly built local worker')
    local.add_argument('expression')
    local.add_argument('--places', type=int, default=10)
    local.add_argument('--source', type=Path, default=SOURCE)
    for name in ('doctor', 'check', 'test', 'pack', 'verify-clean'):
        command = commands.add_parser(name)
        command.add_argument('--source', type=Path, default=SOURCE)
        if name in ('pack', 'verify-clean'):
            command.add_argument('--out', type=Path, required=True)
    commands.add_parser('logs', help='show recent v2 author command status')
    for name, command in commands.choices.items():
        if name != 'logs':
            command.add_argument('--go', default='go')
            command.add_argument('--sdk-zip', type=Path)
    args = parser.parse_args(argv)
    if args.command == 'logs':
        from collections import deque
        log = ROOT / '.data/logs/compute/events-v2.jsonl'
        if log.is_file():
            with log.open(encoding='utf-8') as stream:
                for line in deque(stream, 20):
                    print(line.rstrip())
        return
    archive = sdk_archive(args.sdk_zip)
    if args.command in ('pack', 'verify-clean'):
        rebuild(args.go, args.source, archive, args.out)
        return
    with TemporaryDirectory(prefix='aboard-author-v2-') as tmp:
        work = Path(tmp)
        proxy = work / 'proxy'
        prepare_proxy(archive, proxy)
        if args.command == 'inspect':
            inspect(args, work, proxy)
        elif args.command == 'try':
            trial(args, work, proxy)
        else:
            check_source(args, work, proxy)
