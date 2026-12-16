"""Keep v1 reproducible. Build v2 with the same command, module and test inputs."""
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

root = Path(__file__).resolve().parents[1]
if __name__ == '__main__':
    stage = root / '.data'
    stage.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=stage) as temp:
        project = Path(temp)
        for folder in ('scripts', 'deps', 'examples/outline'):
            shutil.copytree(root / folder, project / folder)
        shutil.copyfile(root / 'sdk.lock.json', project / 'sdk.lock.json')
        for source in (root / 'versions/outline-2').glob('*.go'):
            shutil.copyfile(source, project / 'examples/outline' / source.name)
        subprocess.run([sys.executable, '-B', 'scripts/build.py', '--out', str(root / 'dist-v2')], cwd=project, check=True)
