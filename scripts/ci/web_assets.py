"""Stage the verified Vue build inside the control-plane package (D109).

``//go:embed`` cannot reach outside its package, so the built console is copied
into ``controlplane/internal/api/webconsole`` before a control-plane build.
The directory stays out of Git; only ``.gitkeep`` is committed so the embed
pattern always matches.
"""
import argparse
from contextlib import contextmanager
import shutil
import tempfile
from pathlib import Path

SOURCE = Path("web/dist")
EMBEDDED = Path("controlplane/internal/api/webconsole")
KEEP = ".gitkeep"


def sync(source=SOURCE, target=EMBEDDED):
    """Replace the embed directory with a fresh copy of the console build."""
    index = source / "index.html"
    if not index.is_file():
        raise FileNotFoundError(f"Missing frontend build: {index}")
    _reset(target)
    for path in sorted(source.rglob("*")):
        if not path.is_file():
            continue
        destination = target / path.relative_to(source)
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(path, destination)
    return target


def clean(target=EMBEDDED):
    """Remove staged assets, keeping the placeholder that makes embed match."""
    _reset(target)


def _reset(target):
    target.mkdir(parents=True, exist_ok=True)
    for entry in target.iterdir():
        if entry.name == KEEP:
            continue
        if entry.is_dir():
            shutil.rmtree(entry)
        else:
            entry.unlink()


@contextmanager
def embedded_web_console(source=SOURCE, target=EMBEDDED):
    """Stage assets for one build, then restore the directory as it was."""
    backup = None
    if target.exists():
        backup = Path(tempfile.mkdtemp(prefix="opscairn-webconsole-")) / "backup"
        shutil.copytree(target, backup)
    try:
        sync(source, target)
        yield target
    finally:
        _reset(target)
        if backup is not None:
            for path in sorted(backup.rglob("*")):
                if path.is_file() and path.name != KEEP:
                    destination = target / path.relative_to(backup)
                    destination.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(path, destination)
            shutil.rmtree(backup.parent, ignore_errors=True)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--clean", action="store_true", help="remove staged assets")
    parser.add_argument("--source", default=str(SOURCE))
    parser.add_argument("--target", default=str(EMBEDDED))
    args = parser.parse_args()
    target = Path(args.target)
    if args.clean:
        clean(target)
        print(f"Cleared {target}")
        return
    sync(Path(args.source), target)
    print(f"Staged console build in {target}")


if __name__ == "__main__":
    main()
