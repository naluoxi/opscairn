"""Prepare private installer output or verify an OpenSandbox endpoint."""
import http.client
from ipaddress import ip_network
import json
import os
from pathlib import Path
import re
import secrets
import stat
import subprocess
import sys
import time
from urllib.parse import urlsplit


def origin(raw):
    parsed = urlsplit(raw)
    if (not parsed.hostname or parsed.username is not None or parsed.password is not None
            or parsed.path not in ("", "/") or parsed.query or parsed.fragment
            or (parsed.scheme != "https" and not (
                parsed.scheme == "http" and parsed.hostname in ("127.0.0.1", "::1", "localhost")))):
        sys.exit("Use an HTTPS origin (HTTP is supported only on loopback)")
    return parsed


def decrypt(path, name):
    try:
        return subprocess.run(["systemd-creds", "--name=" + name, "decrypt", str(path), "-"],
                              check=True, capture_output=True).stdout
    except (OSError, subprocess.CalledProcessError):
        sys.exit("Cannot decrypt OpenSandbox credential. Check the original systemd host key.")


def encrypt(path, name, value):
    # Never pass plaintext in argv, the environment, or a staging file.
    try:
        subprocess.run(["systemd-creds", "--with-key=host", "--name=" + name, "encrypt", "-", str(path)],
                       input=value, check=True, capture_output=True)
    except (OSError, subprocess.CalledProcessError):
        sys.exit("Cannot encrypt OpenSandbox credential with the systemd host key")
    if decrypt(path, name) != value:
        sys.exit("OpenSandbox credential verification failed")


def read_key(directory):
    return decrypt(Path(directory) / "opensandbox.cred", "opensandbox.key").decode("ascii")


def check(path):
    runtime = json.loads(Path(path).read_text())["runtime"]
    url = origin(runtime["endpoint"])
    client = http.client.HTTPSConnection if url.scheme == "https" else http.client.HTTPConnection
    headers = {"OPEN-SANDBOX-API-KEY": read_key(Path(path).parent)}
    listing = "/v1/sandboxes?pageSize=1"
    deadline = time.monotonic() + 120
    while time.monotonic() < deadline:
        try:
            for route, auth in ((listing, False), ("/health", True), ("/version", True), (listing, True)):
                conn = client(url.hostname, url.port, timeout=8)
                try:
                    conn.request("GET", route, headers=headers if auth else {})
                    response = conn.getresponse()
                    if not auth:
                        if response.status not in (401, 403):
                            sys.exit("OpenSandbox must require an API key")
                    elif response.status != 200:
                        sys.exit(f"OpenSandbox {route} returned HTTP {response.status}")
                    elif route == "/version" and json.load(response).get("version") != "1.3.1":
                        sys.exit("Expected OpenSandbox Server 1.3.1")
                finally:
                    conn.close()
            return
        except (http.client.HTTPException, OSError):
            time.sleep(2)
    sys.exit("OpenSandbox health check failed")


def validate_cidrs(runtime, kubernetes, upgrade):
    pods = runtime.get("workspace_cidrs", [])
    control = runtime.get("control_cidrs", [])
    if not isinstance(pods, list) or not isinstance(control, list):
        sys.exit("Expected CIDR arrays in config.json")
    if kubernetes and not (pods and control):
        if upgrade:
            sys.exit("Set runtime.workspace_cidrs and runtime.control_cidrs in config.json before upgrading Kubernetes")
        sys.exit("Kubernetes requires --workspace-cidrs and --control-cidrs")
    if not kubernetes and pods:
        sys.exit("Docker detects its bridge automatically. Omit workspace_cidrs")
    if len(pods) + len(control) > 128:
        sys.exit("Specify at most 128 CIDRs in total")
    for cidr in pods + control:
        try:
            if not isinstance(cidr, str) or "%" in cidr:
                raise ValueError
            prefix = ip_network(cidr, strict=True)
            if (str(prefix) != cidr or not prefix.prefixlen or
                    (prefix.version == 6 and prefix.network_address.ipv4_mapped is not None)):
                raise ValueError
        except ValueError:
            sys.exit("Expected canonical IPv4 or IPv6 CIDRs with a nonzero prefix and no mapped addresses")


def mirror_url(value):
    if isinstance(value, str) and len(value) <= 1024 and re.fullmatch(
            r"https?://[a-zA-Z0-9.-]+(?::[0-9]{1,5})?(?:/[a-zA-Z0-9._~-]+)*/?", value):
        parsed = urlsplit(value)
        labels = parsed.hostname.split(".")
        if (len(parsed.hostname) <= 253 and all(1 <= len(label) <= 63 and not label.startswith("-")
                and not label.endswith("-") for label in labels)
                and not {".", ".."}.intersection(parsed.path.split("/"))
                and (":" not in parsed.netloc or 1 <= int(parsed.netloc.split(":")[1]) <= 65535)):
            return value.rstrip("/")
    sys.exit("Expected --apt-mirror http(s)://host[:port][/path] without credentials, query or fragment")


def configure(directory, version, panel, grpc, endpoint, key_file, image, namespace,
              storage_class, previous, workspace_cidrs="", control_cidrs="", apt_mirror=""):
    target = Path(directory)
    if grpc or not previous:
        if not re.fullmatch(r"(?:[a-zA-Z0-9.-]+|\[[a-fA-F0-9:]+\]):[0-9]{1,5}", grpc) or not 1 <= int(grpc.rsplit(":", 1)[1]) <= 65535:
            sys.exit("Expected --grpc host:port")
    if previous:
        old = Path(previous)
        settings = json.loads((old / "config.json").read_text())
        if grpc:
            settings["grpc"] = grpc
        deployment = json.loads((old / "deployment.json").read_text())
        # Migrate the original installer format. Never replace a lost key
        # with a newly generated one on upgrade.
        key = settings["runtime"].pop("api_key", None)
        if key is None:
            key = read_key(old)
    else:
        origin(panel)
        if endpoint:
            origin(endpoint)
            with Path(key_file).open("rb") as source:
                info = os.fstat(source.fileno())
                if not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077:
                    sys.exit("Use a private API key file owned by the installer user (mode 0600)")
                try:
                    key = source.read().decode("ascii").strip()
                except UnicodeDecodeError:
                    sys.exit("Invalid OpenSandbox API key")
            if not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._:@/-]{0,511}", image):
                sys.exit("Invalid OCI image reference")
        else:
            endpoint = "http://127.0.0.1:18580"
            key = secrets.token_hex(32)
        deployment = {"managed": not key_file, "namespace": namespace, "storage_class": storage_class}
        settings = {"panel": panel.rstrip("/"), "grpc": grpc, "state_dir": "/var/lib/opscairn-sandbox",
                    "runtime": {"endpoint": endpoint.rstrip("/"), "image": image,
                                "volume_socket": "/run/opscairn-sandbox-volume.sock"}}
        if workspace_cidrs:
            settings["runtime"]["workspace_cidrs"] = workspace_cidrs.split(",")
        if control_cidrs:
            settings["runtime"]["control_cidrs"] = control_cidrs.split(",")

    if apt_mirror or "apt_mirror" in deployment:
        if not deployment["managed"]:
            sys.exit("--apt-mirror requires the managed Docker image build")
        deployment["apt_mirror"] = mirror_url(apt_mirror or deployment["apt_mirror"])
    namespace, storage_class = deployment["namespace"], deployment["storage_class"]
    if namespace:
        if not (re.fullmatch(r"[a-z0-9-]+", namespace) and re.fullmatch(r"[a-z0-9.-]+", storage_class)):
            sys.exit("Invalid Kubernetes namespace or storage class")
        args = f"kubernetes /var/lib/opscairn-sandbox-volumes {namespace} {storage_class}"
    else:
        args = "docker /var/lib/opscairn-sandbox-volumes"
    validate_cidrs(settings["runtime"], bool(namespace), bool(previous))
    if not isinstance(key, str) or not key or not key.isascii() or not key.isprintable() or key != key.strip():
        sys.exit("Invalid OpenSandbox API key")
    encrypt(target / "opensandbox.cred", "opensandbox.key", key.encode("ascii"))
    (target / "volume-args").write_text(args)
    if deployment["managed"]:
        settings["runtime"]["image"] = "127.0.0.1:1/opscairn-workspace:" + version
        encrypt(target / "server.cred", "server.toml", f'''[server]
host = "127.0.0.1"
port = 18580
api_key = {json.dumps(key)}

[proxy]
resolve_internal = false

[runtime]
type = "docker"
execd_image = "opensandbox/execd:release-1.3.1"

[storage]
allowed_host_paths = []

[docker]
network_mode = "bridge"
host_ip = "127.0.0.1"
publish_host = "127.0.0.1"
drop_capabilities = ["AUDIT_WRITE", "MKNOD", "NET_ADMIN", "NET_RAW", "SYS_ADMIN", "SYS_MODULE", "SYS_PTRACE", "SYS_TIME", "SYS_TTY_CONFIG"]
no_new_privileges = true
pids_limit = 512

[egress]
image = "127.0.0.1:1/opscairn-egress:{version}"
mode = "dns+nft"
disable_ipv6 = true
readiness_timeout_seconds = 60.0

[ingress]
mode = "direct"
'''.encode())
    (target / "deployment.json").write_text(json.dumps(deployment))
    (target / "config.json").write_text(json.dumps(settings, indent=2) + "\n")


if __name__ == "__main__":
    if sys.argv[1] == "check":
        check(sys.argv[2])
    else:
        configure(*sys.argv[1:])
