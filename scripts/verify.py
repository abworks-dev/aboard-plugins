"""Fast offline checks only. No packaging, installation or adjacent repositories."""
import argparse
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time

import build
import build_knowledge
import plugin


def run(scope, run_dir, compute_go='go'):
    if scope == 'contract':
        with tempfile.TemporaryDirectory(dir=run_dir) as tmp:
            for version in (build.VERSION, plugin.SDK, 'v0.3.0', build_knowledge.SDK, 'v0.5.0', 'v0.6.0', 'v0.7.0', 'v0.8.0', 'v0.9.0', 'v0.10.0', 'v0.11.0', 'v0.12.0'):
                build.proxy(Path(tmp) / version, version)
    elif scope == 'extensions':
        from check_extension_kit import check
        check(run_dir)
    elif scope == 'policy':
        subprocess.run([sys.executable, '-B', 'scripts/check_policy_artifacts.py'], cwd=build.ROOT, check=True)
    elif scope == 'modules':
        from check_module_contract import check
        check(run_dir)
    elif scope == 'finite':
        subprocess.run([sys.executable, '-B', 'scripts/build_finite.py', '--test'], cwd=build.ROOT, check=True)
    elif scope == 'definitions':
        subprocess.run([sys.executable, '-B', 'scripts/check_definitions.py'], cwd=build.ROOT, check=True)
    elif scope == 'knowledge':
        build.build(run_dir / 'unused', False, project=build.ROOT / build_knowledge.MODULE,
                    version=build_knowledge.SDK, mode='test')
    elif scope == 'agent':
        build.build(run_dir / 'unused', False, project=build.ROOT / 'agents/support', version='v0.10.0', mode='test')
    elif scope in ('workflow', 'compute'):
        source = 'workflows/settlement/v2' if scope == 'workflow' else 'examples/calc/v2'
        subprocess.run([sys.executable, '-B', 'scripts/plugin.py', 'test', '--go', compute_go, '--source', source],
                       cwd=build.ROOT, check=True)
    else:
        project = build.DEMO if scope == 'outline' else build.ROOT / 'knowledge/passages'
        build.build(run_dir / 'unused', False, project=project, mode='test')


def main():
    checks = ('contract', 'modules', 'extensions', 'policy', 'definitions', 'outline', 'passages', 'compute', 'knowledge', 'workflow', 'agent', 'finite')
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('scope', choices=(*checks, 'all'))
    parser.add_argument('--go', default='go', help='Go 1.27.2 executable for compute and workflow')
    args = parser.parse_args()
    scope = args.scope
    parent = build.ROOT / '.data/logs/feedback'
    parent.mkdir(parents=True, exist_ok=True)
    run_dir = Path(tempfile.mkdtemp(prefix=scope + '-', dir=parent))
    for item in checks if scope == 'all' else (scope,):
        start = time.perf_counter()
        # Use a separate process to keep both Python and Go diagnostics local.
        log = run_dir / (item + '.log')
        with log.open('xb') as output:
            process = subprocess.run([sys.executable, '-B', '-c',
                                      'import verify,sys; verify.run(sys.argv[1],verify.Path(sys.argv[2]),sys.argv[3])',
                                      item, str(run_dir), args.go],
                                     cwd=build.ROOT / 'scripts', stdout=output, stderr=subprocess.STDOUT)
        summary = json.dumps(dict(scope=item, ok=process.returncode == 0, exitCode=process.returncode,
                                  ms=round(1000 * (time.perf_counter() - start)), log=str(log)))
        with (run_dir / 'results.jsonl').open('a', encoding='utf8') as stream:
            print(summary, file=stream)
        print(summary, flush=True)
        if process.returncode:
            return process.returncode
    return 0


if __name__ == '__main__':
    sys.exit(main())
