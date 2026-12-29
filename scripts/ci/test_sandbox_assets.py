"""Check installation boundaries without Docker, root or a live cluster."""
from http.server import BaseHTTPRequestHandler, HTTPServer
import importlib.util
import json
from pathlib import Path
import subprocess
import tarfile
import tempfile
import threading
import unittest
from unittest.mock import patch

from agent_package import PROJECT, sha256
from sandbox_assets import package


spec = importlib.util.spec_from_file_location("sandbox_config", PROJECT / "deploy/sandbox/configure.py")
config = importlib.util.module_from_spec(spec)
spec.loader.exec_module(config)


class SandboxPackageTest(unittest.TestCase):
    def test_release_inputs_and_hash_are_reproducible(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notice = root / "notice"
            notice.write_text("license fixture")

            def build(command, **options):
                self.assertIn("./sandbox/cmd/connector", command)
                self.assertEqual(options["env"]["GOARCH"], "arm64")
                Path(command[command.index("-o") + 1]).write_bytes(b"connector")

            with patch("sandbox_assets.subprocess.run", side_effect=build):
                digest = package("v1", "arm64", notice, root)
                self.assertEqual(digest, package("v1", "arm64", notice, root))
            path = root / "opscairn-sandbox-v1-linux-arm64.tar.gz"
            self.assertEqual(digest, sha256(path))
            with tarfile.open(path) as archive:
                self.assertEqual(set(archive.getnames()), {"LICENSE", "THIRD-PARTY-NOTICES.txt",
                    "Dockerfile", "configure.py", "volume-helper.py", "opscairn-sandbox"})
                self.assertEqual(archive.extractfile("Dockerfile").read(),
                                 (PROJECT / "deploy/sandbox/Dockerfile").read_bytes())
                self.assertEqual(archive.getmember("opscairn-sandbox").mode, 0o755)

    def test_managed_server_and_upgrade(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config.configure(root, "v1", "https://panel/", "panel:9091", "", "", "", "", "", "")
            before = json.loads((root / "config.json").read_text())
            before["runtime"]["env"] = {"HTTPS_PROXY": "http://proxy.invalid:4444", "LANG": "C.UTF-8"}
            (root / "config.json").write_text(json.dumps(before))
            key = before["runtime"]["api_key"]
            self.assertEqual(len(key), 64)
            self.assertNotIn(key, (root / "deployment.json").read_text())
            server = (root / "server.toml").read_text()
            for field in (f'api_key = "{key}"', 'host = "127.0.0.1"', 'publish_host = "127.0.0.1"',
                          'mode = "dns+nft"', 'network_mode = "bridge"', 'allowed_host_paths = []'):
                self.assertIn(field, server)
            config.configure(root, "v2", "", "", "", "", "", "", "", tmp)
            after = json.loads((root / "config.json").read_text())
            self.assertEqual(after["runtime"].pop("image"), "127.0.0.1:1/opscairn-workspace:v2")
            self.assertNotIn("proxy.invalid", (root / "server.toml").read_text())
            before["runtime"].pop("image")
            self.assertEqual(before, after)

    def test_external_cluster_and_untrusted_input(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            key = root / "api-key"
            key.write_text("synthetic")
            args = (root, "v1", "https://panel", "panel:9091", "https://lifecycle", key, "registry/worker:v1")
            config.configure(*args, "sandbox", "fast", "", "10.42.0.0/16,fd00::/48", "10.43.0.1/32")
            self.assertFalse((root / "server.toml").exists())
            self.assertEqual((root / "volume-args").read_text(),
                             "kubernetes /var/lib/opscairn-sandbox-volumes sandbox fast")
            runtime = json.loads((root / "config.json").read_text())["runtime"]
            self.assertEqual(runtime["image"], "registry/worker:v1")
            self.assertEqual(runtime["workspace_cidrs"], ["10.42.0.0/16", "fd00::/48"])
            self.assertEqual(runtime["control_cidrs"], ["10.43.0.1/32"])
            config.configure(root, "v2", "", "", "", "", "", "", "", tmp)
            self.assertEqual(json.loads((root / "config.json").read_text())["runtime"], runtime)
            for unsafe in ("http://example.org", "https://a:b@host", "https://host?key=abc"):
                with self.assertRaises(SystemExit):
                    config.origin(unsafe)
            with self.assertRaises(SystemExit):
                config.configure(*args, "bad\nExecStart=sh", "fast", "")

    def test_cluster_requires_both_networks_including_on_upgrade(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            key = root / "api-key"
            key.write_text("synthetic")
            args = (root, "v1", "https://panel", "panel:9091", "https://lifecycle", key,
                    "registry/worker:v1", "sandbox", "fast", "")
            for pods, control in (("", ""), ("10.42.0.0/16", ""), ("", "10.43.0.1/32")):
                with self.assertRaisesRegex(SystemExit, "--workspace-cidrs and --control-cidrs"):
                    config.configure(*args, pods, control)
            config.configure(*args, "10.42.0.0/16", "10.43.0.1/32")
            path = root / "config.json"
            settings = json.loads(path.read_text())
            del settings["runtime"]["control_cidrs"]
            path.write_text(json.dumps(settings))
            with self.assertRaisesRegex(SystemExit, "runtime.control_cidrs in config.json"):
                config.configure(root, "v2", "", "", "", "", "", "", "", tmp)
            self.assertEqual(json.loads(path.read_text()), settings)

    def test_docker_network_overrides_and_invalid_prefixes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            args = (root, "v1", "https://panel", "panel:9091", "", "", "", "", "", "")
            with self.assertRaisesRegex(SystemExit, "Docker detects"):
                config.configure(*args, "10.42.0.0/16", "")
            invalid = ("10.0.0.1", "10.0.0.1/24", "10.0.0.0/255.0.0.0", "10.0.0.0/08",
                       "10.0.0.0/8,", "10.0.0.0/8, fd00::/64", "0.0.0.0/0", "::/0",
                       "fd00::/129", "FD00::/64", "fe80::%eth0/64", "::ffff:c000:201/128")
            for cidr in invalid:
                with self.subTest(cidr=cidr), self.assertRaisesRegex(SystemExit, "canonical"):
                    config.configure(*args, "", cidr)
            config.configure(*args, "", "10.0.0.8/32,fd00::/64")
            config.configure(root, "v2", "", "", "", "", "", "", "", tmp)
            runtime = json.loads((root / "config.json").read_text())["runtime"]
            self.assertEqual(runtime["control_cidrs"], ["10.0.0.8/32", "fd00::/64"])
            self.assertNotIn("workspace_cidrs", runtime)

    def test_combined_network_limit_and_array_types(self):
        runtime = {"workspace_cidrs": ["10.42.0.0/16"],
                   "control_cidrs": [f"10.43.0.{i}/32" for i in range(127)]}
        config.validate_cidrs(runtime, True, False)
        runtime["control_cidrs"].append("fd00::/64")
        with self.assertRaisesRegex(SystemExit, "128"):
            config.validate_cidrs(runtime, True, False)
        for value in ("10.43.0.1/32", None, [1]):
            with self.assertRaises(SystemExit):
                config.validate_cidrs({"control_cidrs": value}, False, True)

    def test_cidr_flags_are_accepted_once(self):
        script = PROJECT / "deploy/install-sandbox.sh"
        args = ["bash", script, "--workspace-cidrs", "10.42.0.0/16", "--control-cidrs", "10.43.0.1/32"]
        subprocess.run([*args, "--help"], check=True, capture_output=True)
        for flag in ("--control-cidrs", "--workspace-cidrs"):
            result = subprocess.run([*args, flag, "fd00::/64", "--help"], capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(b"once", result.stderr)

    def test_health_check_requires_pinned_server_and_authenticated_list(self):
        requests = []

        class Handler(BaseHTTPRequestHandler):
            version = "1.3.1"
            private = True

            def do_GET(self):
                requests.append((self.path, self.headers.get("OPEN-SANDBOX-API-KEY")))
                self.send_response(401 if self.private and not requests[-1][1] else 200)
                self.end_headers()
                self.wfile.write(json.dumps({"version": self.version}).encode())

            def log_message(self, *args):
                pass

        with HTTPServer(("127.0.0.1", 0), Handler) as server, tempfile.TemporaryDirectory() as tmp:
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                endpoint = f"http://127.0.0.1:{server.server_port}"
                path = Path(tmp) / "config.json"
                path.write_text(json.dumps({"runtime": {"endpoint": endpoint, "api_key": "synthetic"}}))
                config.check(path)
                self.assertEqual(requests[-1], ("/v1/sandboxes?pageSize=1", "synthetic"))
                Handler.version = "1.3.2-rc.1"
                with self.assertRaises(SystemExit):
                    config.check(path)
                self.assertEqual(requests[-1][0], "/version")
                Handler.version, Handler.private = "1.3.1", False
                with self.assertRaisesRegex(SystemExit, "require an API key"):
                    config.check(path)
                self.assertIsNone(requests[-1][1])
            finally:
                server.shutdown()
                thread.join()

    def test_unknown_flags_fail_without_reflecting_input(self):
        script = PROJECT / "deploy/install-sandbox.sh"
        result = subprocess.run(["bash", script, "--bogus-sensitive-argument"], capture_output=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn(b"sensitive", result.stdout + result.stderr)

    def test_enrollment_failure_guides_retry_without_exposing_token(self):
        script = (PROJECT / "deploy/install-sandbox.sh").read_text()
        # Run just the installer functions, without privileged operations.
        harness = script[:script.index("while (( $# )); do")] + r"""
setpriv() {
    [[ $OPSCAIRN_SANDBOX_TOKEN == synthetic-token && ${!#} == -enroll-only ]] || exit 2
    return "$enrollment_status"
}
if printenv token >/dev/null || printenv OPSCAIRN_SANDBOX_TOKEN >/dev/null; then exit 3; fi
enroll_connector
[[ -z ${token:-} && -z ${OPSCAIRN_SANDBOX_TOKEN:-} ]]
"""
        for status in ("0", "1"):
            with self.subTest(status=status):
                result = subprocess.run(["bash", "-c", harness], text=True, capture_output=True,
                                        env={"OPSCAIRN_SANDBOX_TOKEN": "synthetic-token",
                                             "token": "inherited", "enrollment_status": status})
                self.assertEqual(result.returncode, int(status))
                self.assertNotIn("synthetic-token", result.stdout + result.stderr)
                if status == "1":
                    self.assertIn("--upgrade", result.stderr)
                    self.assertIn("OPSCAIRN_SANDBOX_TOKEN", result.stderr)
