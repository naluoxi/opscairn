"""Build Agent packages and the single manifest used for downloads and embedding."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import re
import subprocess

from agent_package import build_agent_packages, build_version, embedded_agent_manifest
from web_assets import embedded_web_console


def build_release_scripts(version, sha):
    # The bytes hashed by the release installers must be the exact archives
    # shipped in this Panel image, not a second build on a different runner.
    if os.environ.get("RELEASE_VERSION"):
        subprocess.run(["go", "run", "-mod=readonly", "./controlplane/cmd/agent-scripts",
                        "-version", version, "-commit", sha], check=True)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--build-panel", action="store_true")
    parser.add_argument("--source-revision", default=os.environ.get("SOURCE_REVISION"))
    args = parser.parse_args()
    sha = args.source_revision
    if sha is None:
        try:
            sha = subprocess.check_output(["git", "rev-parse", "--verify", "HEAD"], text=True).strip()
        except (OSError, subprocess.CalledProcessError):
            parser.error("supply --source-revision or SOURCE_REVISION for an exported source tree")
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        parser.error("source revision must be a full 40-character Git SHA")
    try:
        version = build_version(sha)
    except ValueError as err:
        parser.error(str(err))
    output = Path("dist/agent-assets")
    if not args.build_panel:
        build_agent_packages(version, sha, output, workers=2)
        build_release_scripts(version, sha)
        return

    environment = dict(os.environ, PANEL_BUILD_COMMIT=sha, PANEL_BUILD_VERSION=version)
    with ThreadPoolExecutor(max_workers=1) as pool:
        web = pool.submit(subprocess.run, ["make", "web-build"], env=environment, check=True)
        build_agent_packages(version, sha, output, workers=2, standalone_dir=Path("dist"))
        build_release_scripts(version, sha)
        web.result()
    with embedded_agent_manifest(output / "agent-manifest.json"), embedded_web_console():
        subprocess.run(["make", "build-panel-linux"], env=environment, check=True)


if __name__ == "__main__":
    main()
