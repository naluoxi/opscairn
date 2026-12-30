"""Package the Linux connector and the Workspace build recipe separately from Panel."""
import argparse
import gzip
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile

from agent_package import PANEL_TARGETS, build_version, sha256
from go_notices import write_notices


def package(version, architecture, notice, output):
    archive = output / f"opscairn-sandbox-{version}-linux-{architecture}.tar.gz"
    with tempfile.TemporaryDirectory() as temporary:
        binary = Path(temporary) / "opscairn-sandbox"
        env = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH=architecture)
        subprocess.run(["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
                        "-ldflags", f"-X main.version={version}", "-o", binary,
                        "./sandbox/cmd/connector"], env=env, check=True)
        guard = Path(temporary) / "opscairn-egress"
        subprocess.run(["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
                        "-o", guard, "./sandbox/cmd/egress"], env=env, check=True)
        entries = [
            ("opscairn-egress", guard),
            ("Dockerfile.egress", Path("deploy/sandbox/Dockerfile.egress")),
            ("egress-kubernetes.yaml", Path("deploy/sandbox/egress-kubernetes.yaml")),
            ("opscairn-sandbox", binary),
            ("volume-helper.py", Path("sandbox/volume-helper.py")),
            ("Dockerfile", Path("deploy/sandbox/Dockerfile")),
            ("configure.py", Path("deploy/sandbox/configure.py")),
            ("LICENSE", Path("LICENSE")),
            ("THIRD-PARTY-NOTICES.txt", notice),
        ]
        with archive.open("wb") as raw, gzip.GzipFile(fileobj=raw, filename="", mode="wb", mtime=0) as compressed, tarfile.open(fileobj=compressed, mode="w") as bundle:
            for name, path in entries:
                info = tarfile.TarInfo(name)
                info.size = path.stat().st_size
                info.mode = 0o755 if path in (binary, guard) else 0o644
                with path.open("rb") as content:
                    bundle.addfile(info, content)
    return sha256(archive)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--source-revision", default=os.environ.get("SOURCE_REVISION"))
    args = parser.parse_args()
    sha = args.source_revision or subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        parser.error("expected a full Git commit SHA")
    version = build_version(sha)
    output = Path("dist/sandbox")
    output.mkdir(parents=True, exist_ok=True)
    notice = write_notices("sandbox", PANEL_TARGETS, Path("dist/licenses"))
    script = Path("deploy/install-sandbox.sh").read_text().replace("@VERSION@", version)
    for _, architecture, _ in PANEL_TARGETS:
        checksum = package(version, architecture, notice, output)
        script = script.replace(f"@SHA256_{architecture}@", checksum)
    installer = output / "install-sandbox.sh"
    installer.write_text(script)
    installer.chmod(0o755)
    subprocess.run(["bash", "-n", installer], check=True)


if __name__ == "__main__":
    main()
