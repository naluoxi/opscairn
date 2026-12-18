"""Verify the public Agent build entry point and download contents."""

import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile
from unittest.mock import patch

from agent_assets import main as build_agent_assets
from agent_package import AGENT_TARGETS, PROJECT, build_agent_packages, build_version, package_agent, sha256


class AgentPackageTest(unittest.TestCase):
    def test_agent_assets_resolves_source_revision_once(self):
        explicit = "a" * 40
        checkout = "b" * 40
        with patch.dict(os.environ, {}, clear=True), \
                patch("agent_assets.subprocess.check_output", return_value=checkout + "\n") as git, \
                patch("agent_assets.build_agent_packages") as build:
            with patch("sys.argv", ["agent_assets.py", "--source-revision", explicit]):
                build_agent_assets()
            git.assert_not_called()
            build.assert_called_once_with("v0.0.1-dev-" + explicit[:12], explicit, Path("dist/agent-assets"), workers=2)

            build.reset_mock()
            with patch("sys.argv", ["agent_assets.py"]):
                build_agent_assets()
            git.assert_called_once_with(["git", "rev-parse", "--verify", "HEAD"], text=True)
            build.assert_called_once_with("v0.0.1-dev-" + checkout[:12], checkout, Path("dist/agent-assets"), workers=2)

            build.reset_mock()
            with patch("sys.argv", ["agent_assets.py", "--source-revision", "abc"]), \
                    patch("sys.stderr"), self.assertRaises(SystemExit):
                build_agent_assets()
            build.assert_not_called()

    def test_agent_only_archive(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            binary = root / "agent"
            binary.write_bytes(b"agent-only-payload")
            notice = root / "agent-notice.txt"
            notice.write_text("Agent attribution fixture")
            linux = package_agent(binary, "v1", "linux-armv7", root, notice)
            with tarfile.open(linux) as archive:
                self.assertEqual(archive.getnames(), ["opscairn-agent", "LICENSE", "THIRD-PARTY-NOTICES.txt"])
                self.assertEqual(archive.extractfile("LICENSE").read(), (PROJECT / "LICENSE").read_bytes())
                self.assertEqual(archive.extractfile("THIRD-PARTY-NOTICES.txt").read(), notice.read_bytes())
                self.assertEqual(archive.getmember("opscairn-agent").mode, 0o755)
                self.assertEqual(archive.extractfile("opscairn-agent").read(), binary.read_bytes())
            windows = package_agent(binary, "v1", "windows-amd64", root, notice)
            with zipfile.ZipFile(windows) as archive:
                self.assertEqual(archive.namelist(), [
                    "opscairn-agent.exe", "install-agent.ps1", "LICENSE", "THIRD-PARTY-NOTICES.txt",
                ])
                self.assertEqual(archive.read("LICENSE"), (PROJECT / "LICENSE").read_bytes())
                self.assertEqual(archive.read("THIRD-PARTY-NOTICES.txt"), notice.read_bytes())
                self.assertEqual(archive.read("opscairn-agent.exe"), binary.read_bytes())
                self.assertIn(b"New-Service -Name", archive.read("install-agent.ps1"))
            self.assertEqual(sha256(linux), hashlib.sha256(linux.read_bytes()).hexdigest())

    def test_release_archives_ignore_source_paths_and_timestamps(self):
        with tempfile.TemporaryDirectory() as temporary:
            hashes = []
            for build, timestamp in (("local", 1650000000), ("runner", 1750000000)):
                root = Path(temporary) / build
                root.mkdir()
                binary = root / "agent"
                notice = root / "notice"
                binary.write_bytes(b"agent")
                notice.write_text("Agent attribution fixture")
                for source in (binary, notice):
                    os.utime(source, (timestamp, timestamp))
                hashes.append([
                    sha256(package_agent(binary, "v1.2.3", target, root, notice))
                    for target in ("linux-amd64", "windows-arm64")
                ])
            self.assertEqual(hashes[0], hashes[1])

    def test_seven_agent_builds_share_one_attribution_file(self):
        def build_fixture(args, **kwargs):
            Path(args[args.index("-o") + 1]).write_bytes(b"test agent")

        with tempfile.TemporaryDirectory() as temporary:
            output = Path(temporary)
            notice = output / "notice.txt"
            notice.write_text("Agent attribution fixture")
            with patch("agent_package.write_notices", return_value=notice) as generate, \
                    patch("agent_package.subprocess.run", side_effect=build_fixture):
                files = build_agent_packages("v1.2.3", "a" * 40, output)
            generate.assert_called_once_with("agent", AGENT_TARGETS, Path("dist/licenses"))
            manifest = json.loads(files[-1].read_text())
            self.assertEqual(len(manifest["targets"]), 7)
            self.assertEqual({(item["os"], item["arch"]) for item in manifest["targets"]}, {
                ("linux", "amd64"), ("linux", "arm64"), ("linux", "armv7"),
                ("darwin", "amd64"), ("darwin", "arm64"),
                ("windows", "amd64"), ("windows", "arm64"),
            })
            for item in manifest["targets"]:
                self.assertEqual(item["binary_sha256"], hashlib.sha256(b"test agent").hexdigest())
                self.assertEqual(item["binary_size"], len(b"test agent"))
                archive = output / item["filename"]
                self.assertEqual((sha256(archive), archive.stat().st_size), (item["sha256"], item["size"]))

    def test_release_version_is_an_optional_shared_build_input(self):
        sha = "a" * 40
        for version in ("v0.1.1", "v0.1.1-rc.1"):
            with self.subTest(version=version), patch.dict(os.environ, {"RELEASE_VERSION": version}, clear=True), \
                    patch("agent_assets.build_agent_packages") as build, \
                    patch("agent_assets.subprocess.run") as run, \
                    patch("sys.argv", ["agent_assets.py", "--source-revision", sha]):
                build_agent_assets()
                self.assertEqual(build_version(sha), version)
                build.assert_called_once_with(version, sha, Path("dist/agent-assets"), workers=2)
                run.assert_called_once_with(["go", "run", "-mod=readonly", "./controlplane/cmd/agent-scripts",
                                             "-version", version, "-commit", sha], check=True)

        with patch.dict(os.environ, {"RELEASE_VERSION": ""}, clear=True):
            self.assertEqual(build_version(sha), "v0.0.1-dev-" + sha[:12])

        with patch.dict(os.environ, {"RELEASE_VERSION": "../outside"}, clear=True):
            with self.assertRaises(ValueError):
                build_version(sha)

    def test_public_entry_point_loads_without_maintainer_driver(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            scripts = root / "scripts/ci"
            scripts.mkdir(parents=True)
            for name in ("agent_assets.py", "agent_package.py", "go_notices.py", "web_assets.py"):
                shutil.copyfile(PROJECT / "scripts/ci" / name, scripts / name)
            result = subprocess.run(
                [sys.executable, "-E", str(scripts / "agent_assets.py"), "--help"],
                cwd=root, capture_output=True, text=True, check=True,
            )
            self.assertIn("--source-revision", result.stdout)


if __name__ == "__main__":
    unittest.main()
