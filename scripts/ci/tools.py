#!/usr/bin/env python3
"""Pinned, user-local CI tools; no apt install or system service changes."""
import argparse
import hashlib
import fcntl
import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import urllib.request

PG_VERSION = "17.11"
NODE_VERSION = "22.23.4"
PNPM_VERSION = "10.18.3"
PNPM_SHA256 = "797d0059bc5fc3356d79c681615a137c7b35e4efc03a4449a8a1abfcbcc4bdc7"
PACKAGES = [
    ("postgresql-17", "pool/main/p/postgresql-17/postgresql-17_17.11-1.pgdg12+2_amd64.deb", "cb33e6465c2b8b223ceabedfc2009bdaf7d678729b8466b43011b7914e5213c8"),
    ("postgresql-client-17", "pool/main/p/postgresql-17/postgresql-client-17_17.11-1.pgdg12+2_amd64.deb", "1e286c060f8f9ab6485b1b02df6543ce38610bc828c63695528f0593658113ed"),
    ("libpq5", "pool/main/p/postgresql-18/libpq5_18.6-1.pgdg12+2_amd64.deb", "9dc15f3f41090e632e0449693323f18c96bfd25794c439d8bcde06af6c5012f6"),
]
NODE_SHA256 = "1805bcd35e6815559bd2eb97db438d3fdb0eb3a5e6a977b7c1badca76337e9ce"


def download(url, target, digest):
    if not target.exists():
        temporary = target.with_suffix(target.suffix + ".download")
        with urllib.request.urlopen(url, timeout=60) as response, temporary.open("wb") as output:
            while chunk := response.read(1024 * 1024):
                output.write(chunk)
        temporary.replace(target)
    if hashlib.sha256(target.read_bytes()).hexdigest() != digest:
        raise SystemExit(f"SHA-256 mismatch: {target.name}")


def install_postgres(cache):
    pg = cache / "postgresql-17.11-pgdg12-2-libpq18.6"
    if not (pg / ".complete").exists():
        with tempfile.TemporaryDirectory(dir=cache) as temporary:
            root = Path(temporary)
            for _, filename, digest in PACKAGES:
                archive = cache / Path(filename).name
                # The live PGDG repository removes superseded packages.
                download("https://apt-archive.postgresql.org/pub/repos/apt/" + filename, archive, digest)
                subprocess.run(["dpkg-deb", "-x", str(archive), str(root)], check=True)
            (root / ".complete").touch()
            root.rename(pg)
    return pg / "usr/lib/postgresql/17/bin", pg / "usr/lib/x86_64-linux-gnu"


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--web-only", action="store_true", help="install Node and pnpm only")
    args = parser.parse_args()
    if os.geteuid() == 0:
        raise SystemExit("Run CI tools as the unprivileged runner account")
    cache = Path.home() / ".cache/opscairn-ci"
    cache.mkdir(parents=True, exist_ok=True)
    lock = (cache / ".install.lock").open("w")
    fcntl.flock(lock, fcntl.LOCK_EX)
    node = cache / f"node-v{NODE_VERSION}-linux-x64"
    if not node.exists():
        filename = f"node-v{NODE_VERSION}-linux-x64.tar.xz"
        archive = cache / filename
        download(f"https://nodejs.org/dist/v{NODE_VERSION}/{filename}", archive, NODE_SHA256)
        with tempfile.TemporaryDirectory(dir=cache) as temporary:
            subprocess.run(["tar", "-xJf", str(archive), "-C", temporary], check=True)
            (Path(temporary) / node.name).rename(node)
    if subprocess.check_output([str(node / "bin/node"), "--version"], text=True).strip() != f"v{NODE_VERSION}":
        raise SystemExit("Unexpected Node version")
    pnpm = cache / f"pnpm-{PNPM_VERSION}"
    if not pnpm.exists():
        archive = cache / f"pnpm-{PNPM_VERSION}.tgz"
        download(f"https://registry.npmjs.org/pnpm/-/pnpm-{PNPM_VERSION}.tgz", archive, PNPM_SHA256)
        with tempfile.TemporaryDirectory(dir=cache) as temporary:
            subprocess.run(["tar", "-xzf", str(archive), "-C", temporary], check=True)
            (Path(temporary) / "package").rename(pnpm)
    # The registry package ships pnpm.cjs; expose it without a global install.
    launcher = pnpm / "bin/pnpm"
    if not launcher.exists():
        launcher.symlink_to("pnpm.cjs")
    paths = [str(node / "bin"), str(pnpm / "bin")]
    exports = {}
    if not args.web_only:
        pg_bin, library = install_postgres(cache)
        paths.extend([str(pg_bin), "/usr/local/go/bin"])
        exports.update(
            LD_LIBRARY_PATH=str(library),
            OPSCAIRN_PG_BIN=str(pg_bin),
            GOTOOLCHAIN="go1.27.2",
            GOPROXY="https://goproxy.cn,direct",
            GOSUMDB="sum.golang.org",
        )
    exports["PATH"] = ":".join([*paths, os.environ["PATH"]])
    env = dict(os.environ, **exports)
    if subprocess.check_output([str(launcher), "--version"], env=env, text=True).strip() != PNPM_VERSION:
        raise SystemExit("Unexpected pnpm version")
    if not args.web_only:
        for tool in ["postgres", "pg_dump", "psql"]:
            version = subprocess.check_output([str(pg_bin / tool), "--version"], env=env, text=True)
            if PG_VERSION not in version:
                raise SystemExit(f"Unexpected {tool} version")
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text("".join(f"export {key}={shlex.quote(value)}\n" for key, value in exports.items()))
    args.output.chmod(0o600)


if __name__ == "__main__":
    main()
