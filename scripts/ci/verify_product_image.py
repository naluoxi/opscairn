#!/usr/bin/env python3
"""Verify the assembled image's filesystem and the Panel's embedded console."""
import argparse
from pathlib import PurePosixPath
import subprocess
import tarfile


def verify_image(docker, image):
    container = subprocess.check_output(
        [*docker, "create", "--network", "none", image], text=True
    ).strip()
    try:
        panel = None
        release_checksums = None
        with subprocess.Popen([*docker, "export", container], stdout=subprocess.PIPE) as export:
            with tarfile.open(fileobj=export.stdout, mode="r|*") as archive:
                for entry in archive:
                    path = PurePosixPath(entry.name)
                    if "dist-demo" in path.parts or path.name.startswith(
                        ("DemoToolbar", "DemoPrompts", "DemoMonitoringActions")
                    ):
                        raise SystemExit(f"Unexpected Demo artifact in image: {path}")
                    if path.name.startswith("opscairn-sandbox") or path.name in ("install-sandbox.sh", "volume-helper.py"):
                        raise SystemExit(f"Unexpected Sandbox release asset in image: {path}")
                    if "agent-artifacts" in path.parts or "agent-scripts" in path.parts or (
                        path.name.startswith("opscairn-agent-") and path.name.endswith((".tar.gz", ".zip"))
                    ):
                        raise SystemExit(f"Unexpected Agent release asset in image: {path}")
                    if path == PurePosixPath("usr/local/share/opscairn/agent-release.sha256") and entry.isfile():
                        release_checksums = archive.extractfile(entry).read()
                    if path == PurePosixPath("usr/local/bin/controlplane") and entry.isfile():
                        panel = archive.extractfile(entry).read()
            if export.wait() != 0:
                raise SystemExit("Could not export the product image")
        if not panel or b"<title>OpsCairn</title>" not in panel:
            raise SystemExit("The product image is missing the embedded console")
        if not release_checksums or b"agent-assets/agent-manifest.json" not in release_checksums:
            raise SystemExit("The product image is missing the Agent manifest checksum")
        for marker in (b"data-opscairn-demo", b"opscairn-demo.language", b"sales-report-worker"):
            if marker in panel:
                raise SystemExit(f"The Panel embeds Demo content: {marker!r}")
        print("Product image filesystem and embedded console passed Demo isolation checks")
    finally:
        subprocess.run([*docker, "rm", container], stdout=subprocess.DEVNULL, check=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("image")
    parser.add_argument("--context")
    args = parser.parse_args()
    docker = ["docker"] if args.context is None else ["docker", "--context", args.context]
    verify_image(docker, args.image)


if __name__ == "__main__":
    main()
