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
    def setUp(self):
        # CI runs unprivileged. Model systemd's name binding and keep the
        # fixture contents in memory, separate from the installed files.
        self.credentials = {}
        substitution = patch.object(config, "subprocess", wraps=subprocess)
        self.creds = substitution.start()
        self.addCleanup(substitution.stop)
        self.creds.CalledProcessError = subprocess.CalledProcessError
        self.creds.run.side_effect = self.credential_command

    def credential_command(self, command, *, check, capture_output, input=None):
        self.assertEqual(command[0], "systemd-creds")
        self.assertTrue(check and capture_output)
        name = next(v for v in command if v.startswith("--name="))
        if input is not None:
            self.assertIn("--with-key=host", command)
            self.assertEqual(command[-3:-1], ["encrypt", "-"])
            self.assertNotIn(input.decode(), " ".join(command))
            marker = str(len(self.credentials)).encode()
            self.credentials[name, marker] = input
            Path(command[-1]).write_bytes(marker)
            return subprocess.CompletedProcess(command, 0)
        self.assertEqual(command[-3], "decrypt")
        self.assertEqual(command[-1], "-")
        value = self.credentials.get((name, Path(command[-2]).read_bytes()))
        if value is None:
            raise subprocess.CalledProcessError(1, command)
        return subprocess.CompletedProcess(command, 0, value)

    def test_release_inputs_and_hash_are_reproducible(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            notice = root / "notice"
            notice.write_text("license fixture")

            def build(command, **options):
                self.assertIn(command[-1], ("./sandbox/cmd/connector", "./sandbox/cmd/egress"))
                self.assertEqual(options["env"]["GOARCH"], "arm64")
                Path(command[command.index("-o") + 1]).write_bytes(b"connector")

            with patch("sandbox_assets.subprocess.run", side_effect=build):
                digest = package("v1", "arm64", notice, root)
                self.assertEqual(digest, package("v1", "arm64", notice, root))
            path = root / "opscairn-sandbox-v1-linux-arm64.tar.gz"
            self.assertEqual(digest, sha256(path))
            with tarfile.open(path) as archive:
                self.assertEqual(set(archive.getnames()), {"LICENSE", "THIRD-PARTY-NOTICES.txt",
                    "Dockerfile", "configure.py", "volume-helper.py", "opscairn-sandbox",
                    "Dockerfile.egress", "egress-kubernetes.yaml", "opscairn-egress"})
                self.assertEqual(archive.extractfile("Dockerfile").read(),
                                 (PROJECT / "deploy/sandbox/Dockerfile").read_bytes())
                self.assertEqual(archive.getmember("opscairn-sandbox").mode, 0o755)

    def test_workspace_base_pull(self):
        base = (PROJECT / "deploy/sandbox/Dockerfile").read_text().splitlines()[0].split()[1]
        script = (PROJECT / "deploy/install-sandbox.sh").read_text()
        start = script.index('if [[ -f $tmp/server.cred ]]; then')
        prebuild = script[start:script.index('    mkdir "$tmp/egress"', start)] + "fi"
        harness = r"""
set -eu
tmp=$PWD
docker() {
    case "$1" in
        image) [[ "$3" != "$base" || "$state" == cached ]] ;;
        pull) echo "$2"; [[ "$state" != failed ]] ;;
        *) exit 2 ;;
    esac
}
"""
        for state in ("external", "cached", "missing", "failed"):
            with self.subTest(state=state), tempfile.TemporaryDirectory() as tmp:
                if state != "external":
                    (Path(tmp) / "server.cred").touch()
                result = subprocess.run(["bash", "-c", harness + prebuild], cwd=tmp,
                                        env={"base": base, "state": state}, text=True, capture_output=True)
                self.assertEqual(result.returncode, int(state == "failed"), result.stderr)
                self.assertEqual(result.stdout.splitlines(), [base] if state in ("missing", "failed") else [])

    def test_build_mirror_upgrade(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            args = (root, "v1", "https://panel", "panel:9091", "", "", "", "", "")
            deployment = root / "deployment.json"
            config.configure(*args, "")
            config.configure(*args, tmp)
            self.assertNotIn("apt_mirror", json.loads(deployment.read_text()))
            for mirror in ("https://example.org", "http://mirror.test:8080/repo/deb-1"):
                config.configure(*args, tmp, apt_mirror=mirror + "/")
                config.configure(*args, tmp)
                self.assertEqual(json.loads(deployment.read_text())["apt_mirror"], mirror)
                self.assertNotIn(mirror, (root / "config.json").read_text())

    def test_reject_unsafe_build_mirror(self):
        for value in ("file:///var", "https://u:p@mirror", "http://mirror/?token=x", "http://mirror#ref",
                      "https://bad host", "https://mirror/../dir", "http://mirror//", "http://mirror:65536",
                      "http://mirror/%0a", "http://mirror/|e", "https://mirror/\nSuites: evil", "http://-bad"):
            with self.subTest(value=value), self.assertRaises(SystemExit):
                config.mirror_url(value)

    def test_managed_server_and_upgrade(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config.configure(root, "v1", "https://panel/", "panel:9091", "", "", "", "", "", "")
            before = json.loads((root / "config.json").read_text())
            before["runtime"]["env"] = {"HTTPS_PROXY": "http://proxy.invalid:4444", "LANG": "C.UTF-8"}
            (root / "config.json").write_text(json.dumps(before))
            key = config.read_key(root)
            self.assertNotIn("api_key", before["runtime"])
            self.assertFalse((root / "server.toml").exists())
            self.assertEqual(len(key), 64)
            self.assertTrue(all(key.encode() not in f.read_bytes() for f in root.iterdir()))
            server = config.decrypt(root / "server.cred", "server.toml").decode()
            for field in (f'api_key = "{key}"', 'host = "127.0.0.1"', 'publish_host = "127.0.0.1"',
                          'mode = "dns+nft"', 'network_mode = "bridge"', 'allowed_host_paths = []'):
                self.assertIn(field, server)
            config.configure(root, "v2", "", "", "", "", "", "", "", tmp)
            after = json.loads((root / "config.json").read_text())
            self.assertEqual(after["runtime"].pop("image"), "127.0.0.1:1/opscairn-workspace:v2")
            self.assertNotIn("proxy.invalid", config.decrypt(root / "server.cred", "server.toml").decode())
            self.assertEqual(config.read_key(root), key)
            before["runtime"].pop("image")
            self.assertEqual(before, after)

    def test_upgrade_can_correct_grpc_without_changing_identity_settings(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config.configure(root, "v1", "https://panel", "panel:9091", "", "", "", "", "", "")
            before = json.loads((root / "config.json").read_text())
            key = config.read_key(root)
            for invalid in ("other:0", "other:65536", "host", "https://invalid:9"):
                with self.assertRaisesRegex(SystemExit, "--grpc"):
                    config.configure(root, "v1", "", invalid, "", "", "", "", "", tmp)
            config.configure(root, "v1", "", "agent.example.com:19091", "", "", "", "", "", tmp)
            self.assertEqual(json.loads((root / "config.json").read_text()),
                             {**before, "grpc": "agent.example.com:19091"})
            self.assertEqual(config.read_key(root), key)

    def test_external_cluster_and_untrusted_input(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            key = root / "api-key"
            key.write_text("synthetic")
            key.chmod(0o600)
            args = (root, "v1", "https://panel", "panel:9091", "https://lifecycle", key, "registry/worker:v1")
            with self.assertRaisesRegex(SystemExit, "managed Docker"):
                config.configure(*args, "", "", "", apt_mirror="https://example.org")
            config.configure(*args, "sandbox", "fast", "", "10.42.0.0/16,fd00::/48", "10.43.0.1/32")
            self.assertFalse((root / "server.toml").exists())
            self.assertEqual((root / "volume-args").read_text(),
                             "kubernetes /var/lib/opscairn-sandbox-volumes sandbox fast")
            runtime = json.loads((root / "config.json").read_text())["runtime"]
            self.assertNotIn("api_key", runtime)
            self.assertFalse((root / "server.cred").exists())
            key.chmod(0o644)
            with self.assertRaisesRegex(SystemExit, "private API key"):
                config.configure(*args, "", "", "")
            key.chmod(0o600)
            self.assertEqual(config.read_key(root), "synthetic")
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

    def test_upgrade_migrates_inline_key_and_fails_closed_on_credential_loss(self):
        for managed in (False, True):
            with self.subTest(managed=managed), tempfile.TemporaryDirectory() as tmp:
                old = Path(tmp)
                next_dir = old / "staging"
                next_dir.mkdir()
                presets = {"LANG": "C.UTF-8"}
                legacy = {"runtime": {"api_key": "synthetic", "env": presets, "image": "worker:v1"}}
                (old / "config.json").write_text(json.dumps(legacy))
                (old / "deployment.json").write_text(json.dumps({
                    "managed": managed, "namespace": "", "storage_class": ""}))
                config.configure(next_dir, "v2", "", "", "", "", "", "", "", old)
                self.assertEqual(config.read_key(next_dir), "synthetic")
                self.assertTrue(all(b"synthetic" not in f.read_bytes() for f in next_dir.iterdir()))
                self.assertEqual(json.loads((next_dir / "config.json").read_text())["runtime"]["env"], presets)
                self.assertEqual((next_dir / "server.cred").exists(), managed)
                self.assertEqual(json.loads((old / "config.json").read_text()), legacy)
                self.credentials.clear()
                with self.assertRaisesRegex(SystemExit, "Cannot decrypt"):
                    config.configure(old, "v3", "", "", "", "", "", "", "", next_dir)
                self.assertEqual(json.loads((old / "config.json").read_text()), legacy)

    def test_services_load_separate_encrypted_credentials(self):
        script = (PROJECT / "deploy/install-sandbox.sh").read_text()
        for credential, filename in [("opensandbox.key", "opensandbox.cred"), ("server.toml", "server.cred")]:
            self.assertIn(f"LoadCredentialEncrypted={credential}:/etc/opscairn-sandbox/{filename}", script)
            self.assertIn(f'install -m 0600 "$tmp/{filename}"', script)
        self.assertIn("RuntimeDirectoryMode=0700", script)
        self.assertIn("src=/run/opscairn-opensandbox/server.toml", script)
        self.assertNotIn("src=/etc/opscairn-sandbox/server.toml", script)
        self.assertLess(script.index('systemctl restart opscairn-opensandbox'), script.index('rm -f -- "$etc/server.toml"'))

    def test_cluster_requires_both_networks_including_on_upgrade(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            key = root / "api-key"
            key.write_text("synthetic")
            key.chmod(0o600)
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
                path.write_text(json.dumps({"runtime": {"endpoint": endpoint}}))
                config.encrypt(path.parent / "opensandbox.cred", "opensandbox.key", b"synthetic")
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

    def test_prompt_token_does_not_consume_script_input_or_accept_two_sources(self):
        script = PROJECT / "deploy/install-sandbox.sh"
        for env in ({}, {"OPSCAIRN_SANDBOX_TOKEN": "fixture-only"}):
            result = subprocess.run(["bash", script, "--prompt-token"], env=env, text=True,
                                    input="fixture-only\n", capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn("fixture-only", result.stdout + result.stderr)
            self.assertIn("one registration" if env else "interactive terminal", result.stderr)

    def test_reenroll_pauses_renewal_and_recovers_on_failure(self):
        script = (PROJECT / "deploy/install-sandbox.sh").read_text()
        harness = script[:script.index("while (( $# )); do")] + r"""
previous=installed
etc=$1
systemctl() { echo "$1"; }
setpriv() {
    [[ ${*: -2:1} == "$etc/config.json.new" ]] || exit 2
    echo enroll
    return "$enrollment_status"
}
activate_connector
"""
        with tempfile.TemporaryDirectory() as tmp:
            active = Path(tmp) / "config.json"
            active.write_text("old")
            (Path(tmp) / "config.json.new").write_text("new")
            for status in ("1", "0"):
                result = subprocess.run(["bash", "-c", harness, "installer", tmp], text=True, capture_output=True,
                                        env={"OPSCAIRN_SANDBOX_TOKEN": "fixture-only", "enrollment_status": status})
                self.assertEqual(result.returncode, int(status))
                self.assertEqual(result.stdout.splitlines(),
                                 ["is-active", "stop", "enroll"] + (["start"] if status == "1" else []))
                self.assertNotIn("fixture-only", result.stderr)
                self.assertEqual(active.read_text(), "old" if status == "1" else "new")
