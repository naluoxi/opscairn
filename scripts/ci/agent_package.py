"""Build the Agent downloads and manifest shared by local builds and packaged Panels."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile
import zipfile

from go_notices import write_notices


PROJECT = Path(__file__).resolve().parents[2]
PANEL_TARGETS = (("linux", "amd64", ""),)
AGENT_TARGETS = (
    ("linux", "amd64", ""),
    ("linux", "arm64", ""),
    ("linux", "arm", "7"),
    ("darwin", "amd64", ""),
    ("darwin", "arm64", ""),
    ("windows", "amd64", ""),
    ("windows", "arm64", ""),
)


def build_version(sha):
    version = os.environ.get("RELEASE_VERSION") or "v0.0.1-dev-" + sha[:12]
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,95}", version):
        raise ValueError("RELEASE_VERSION must contain 1–96 letters, digits, dots, underscores or hyphens")
    return version


def agent_linker_flags(version, sha, architecture):
    return f"-X main.version={version} -X main.buildCommit={sha} -X main.packageArch={architecture}"


def sha256(path):
    with path.open("rb") as content:
        return hashlib.file_digest(content, "sha256").hexdigest()


def package_agent(executable, version, target, output, notice):
    """Package the Agent, its notices and the Windows service installer."""
    windows = target.startswith("windows-")
    binary_name = "opscairn-agent.exe" if windows else "opscairn-agent"
    entries = [(binary_name, executable, 0o755)]
    if windows:
        entries.append(("install-agent.ps1", PROJECT / "deploy/windows/install-agent.ps1", 0o644))
    entries.extend([
        ("LICENSE", PROJECT / "LICENSE", 0o644),
        ("THIRD-PARTY-NOTICES.txt", notice, 0o644),
    ])
    name = f"opscairn-agent-{version}-{target}"
    if windows:
        archive = output / (name + ".zip")
        with zipfile.ZipFile(archive, "w") as bundle:
            for member, source, mode in entries:
                info = zipfile.ZipInfo(member, (1980, 1, 1, 0, 0, 0))
                info.create_system = 3
                info.external_attr = (0o100000 | mode) << 16
                info.compress_type = zipfile.ZIP_DEFLATED
                with source.open("rb") as content, bundle.open(info, "w") as entry:
                    shutil.copyfileobj(content, entry)
    else:
        archive = output / (name + ".tar.gz")
        with archive.open("wb") as raw, gzip.GzipFile(fileobj=raw, filename="", mode="wb", mtime=0) as compressed, tarfile.open(fileobj=compressed, mode="w") as bundle:
            for member, source, mode in entries:
                info = tarfile.TarInfo(member)
                info.size = source.stat().st_size
                info.mode = mode
                with source.open("rb") as content:
                    bundle.addfile(info, content)
    return archive


def build_agent_packages(version, sha, output, targets=AGENT_TARGETS, *, workers=1, standalone_dir=None):
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]*", version) or not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise ValueError("Invalid Agent build identity")
    notice = write_notices("agent", AGENT_TARGETS, Path("dist/licenses"))
    output.mkdir(parents=True, exist_ok=True)

    def build_target(spec):
        system, architecture, arm = spec
        target = f"{system}-{'armv7' if arm else architecture}"
        print(f"Building Agent artifact: {target}", flush=True)
        with tempfile.TemporaryDirectory() as temporary:
            binary = Path(temporary) / ("opscairn-agent.exe" if system == "windows" else "opscairn-agent")
            env = dict(os.environ, CGO_ENABLED="0", GOOS=system, GOARCH=architecture,
                       GOARM=arm, GOFLAGS="-mod=readonly")
            subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-ldflags", agent_linker_flags(version, sha, target.split("-", 1)[1]),
                            "-o", str(binary), "./agent/cmd/agent"], env=env, check=True)
            archive = package_agent(binary, version, target, output, notice)
            if standalone_dir is not None and target in ("linux-amd64", "linux-armv7"):
                destination = standalone_dir / target / "opscairn-agent"
                destination.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(binary, destination)
            entry = {
                "os": system, "arch": "armv7" if arm else architecture,
                "filename": archive.name, "sha256": sha256(archive), "size": archive.stat().st_size,
            }
            if system == "linux":
                entry.update(binary_sha256=sha256(binary), binary_size=binary.stat().st_size)
            return entry

    # map preserves the target order in the manifest and release attachment list.
    with ThreadPoolExecutor(max_workers=workers) as pool:
        manifest_targets = list(pool.map(build_target, targets))
    manifest = output / "agent-manifest.json"
    manifest.write_text(json.dumps({"format_version": 1, "version": version,
                                    "commit": sha, "targets": manifest_targets}, indent=2) + "\n")
    return [output / entry["filename"] for entry in manifest_targets] + [manifest]


@contextmanager
def embedded_agent_manifest(manifest):
    generated = Path("controlplane/internal/agentinstall/assets/release-manifest.json")
    previous = generated.read_bytes() if generated.exists() else None
    generated.write_bytes(manifest.read_bytes())
    try:
        yield
    finally:
        if previous is None:
            generated.unlink()
        else:
            generated.write_bytes(previous)
