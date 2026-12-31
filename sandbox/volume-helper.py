#!/usr/bin/env python3
"""One request per systemd socket activation. No paths or CLI options from clients."""
import fcntl
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys

LABEL = "opscairn.io/volume-owner"
GIB = 1 << 30


def require(ok):
    if not ok:
        raise ValueError("volume verification failed")


def run(*args, body=None):
    proc = subprocess.run(args, input=body, text=True, capture_output=True,
                          timeout=60, env={**os.environ, "LC_ALL": "C"})
    if proc.returncode:
        raise RuntimeError(args[0])
    return proc.stdout.strip()


def store(path, obj):
    tmp = path.with_suffix(".pending")
    with tmp.open("w") as stream:
        json.dump(obj, stream)
        stream.flush()
        os.fsync(stream.fileno())
    tmp.replace(path)
    fd = os.open(path.parent, os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def docker_workspace_cidrs():
    # The managed server uses only Docker's built-in bridge. The client
    # cannot select a network or supply Docker CLI arguments.
    networks = json.loads(run("docker", "network", "inspect", "bridge"))
    require(isinstance(networks, list) and len(networks) == 1)
    network = networks[0]
    require(isinstance(network, dict) and network.get("Name") == "bridge" and network.get("Driver") == "bridge"
            and network.get("Scope") == "local" and network.get("EnableIPv4") is True
            and type(network.get("EnableIPv6")) is bool
            and isinstance(network.get("Options"), dict)
            and network["Options"].get("com.docker.network.bridge.default_bridge") == "true")
    ipam = network.get("IPAM")
    require(isinstance(ipam, dict) and ipam.get("Driver") == "default"
            and ipam.get("Options") in (None, {}))
    configs = ipam.get("Config")
    expected = {4, 6} if network["EnableIPv6"] else {4}
    require(isinstance(configs, list) and len(configs) == len(expected))
    cidrs = {}
    for entry in configs:
        require(isinstance(entry, dict) and set(entry) <= {"Subnet", "Gateway", "IPRange", "AuxiliaryAddresses"}
                and entry.get("AuxiliaryAddresses") in (None, {}) and isinstance(entry.get("Subnet"), str)
                and isinstance(entry.get("Gateway"), str) and "/" in entry["Subnet"])
        subnet = ipaddress.ip_network(entry["Subnet"], strict=True)
        gateway = ipaddress.ip_address(entry["Gateway"])
        require(subnet.version in expected and subnet.version not in cidrs
                and subnet.prefixlen > 0 and subnet.num_addresses >= 4
                and gateway in subnet and gateway != subnet.network_address
                and (subnet.version == 6 or gateway != subnet.broadcast_address))
        if entry.get("IPRange") not in (None, ""):
            require(isinstance(entry["IPRange"], str))
            require(ipaddress.ip_network(entry["IPRange"], strict=True).subnet_of(subnet))
        cidrs[subnet.version] = str(subnet)
    return [cidrs[version] for version in sorted(cidrs)]


def docker_volume(name, root, record, delete):
    path = root / name
    mount = root / (name + ".mnt")
    opts = {"type": "none", "o": "bind", "device": str(mount)}
    # Listing exact names distinguishes a missing volume from a daemon failure.
    exists = name in run("docker", "volume", "ls", "-q").splitlines()

    def verify():
        vol, = json.loads(run("docker", "volume", "inspect", name))
        require(vol["Driver"] == "local" and vol["Options"] == opts and
                vol["Labels"].get(LABEL) == record["owner"])

    def verify_mount():
        device = run("findmnt", "-rn", "-o", "SOURCE", "--mountpoint", mount)
        require(re.fullmatch(r"/dev/loop[0-9]+", device))
        backing = run("losetup", "-n", "-O", "BACK-FILE", "--raw", device)
        require(backing == str(path))

    if exists:
        verify()
    if mount.is_mount():
        verify_mount()
    pending = root / (name + ".new")
    if delete:
        if exists:
            # Docker rejects removal while a container is still attached.
            run("docker", "volume", "rm", name)
        if mount.is_mount():
            run("umount", mount)
        if mount.exists():
            mount.rmdir()
        path.unlink(missing_ok=True)
        pending.unlink(missing_ok=True)
        return
    size = record["gib"] * GIB
    if not path.exists():
        require(not exists and not record.get("ready"))
        pending.unlink(missing_ok=True)
        sparse = record.get("sparse", False)
        if shutil.disk_usage(root).free < (0 if sparse else size) + (GIB // 2):
            raise OSError(28, "insufficient capacity")
        with pending.open("xb") as image:
            if sparse:
                image.truncate(size)
            else:
                os.posix_fallocate(image.fileno(), 0, size)
        run("mkfs.ext4", "-F", "-m", "0", "-E", "nodiscard", pending)
        pending.replace(path)
    require(path.stat().st_size == size)
    mount.mkdir(exist_ok=True)
    if not mount.is_mount():
        # Propagate ext4 frees through loop as hole punches only on sparse images.
        opts_mount = "loop,nodev,nosuid"
        if record.get("sparse"):
            opts_mount += ",discard"
        run("mount", "-o", opts_mount, path, mount)
        verify_mount()
    # The parent is 0700 root. Only the dedicated filesystem is mounted by name.
    os.chown(mount, 1000, 1000)
    if not exists:
        run("docker", "volume", "create", "--driver", "local", "--label",
            LABEL + "=" + record["owner"], "--opt", "type=none", "--opt",
            "o=bind", "--opt", "device=" + str(mount), name)
        verify()


def kubernetes_volume(name, record, delete, namespace, storage_class):
    require(re.fullmatch(r"[a-z0-9-]+", namespace))
    args = ["kubectl", "--request-timeout=15s", "-n", namespace]
    claims = "/api/v1/namespaces/" + namespace + "/persistentvolumeclaims"

    def get():
        data = run(*args, "get", "pvc", name, "-o", "json", "--ignore-not-found")
        return json.loads(data) if data else None

    claim = get()
    if claim is None:
        if delete:
            return
        # Losing an established PVC must not silently replace it with empty data.
        require(not record.get("ready"))
        pvc = {
            "apiVersion": "v1", "kind": "PersistentVolumeClaim",
            "metadata": {"name": name, "namespace": namespace, "labels": {LABEL: record["owner"]}},
            "spec": {"storageClassName": storage_class, "accessModes": ["ReadWriteOnce"],
                     "resources": {"requests": {"storage": str(record["gib"]) + "Gi"}}},
        }
        run(*args, "create", "--raw", claims, "-f", "-", body=json.dumps(pvc))
        claim = get()
    meta = claim["metadata"]
    require(meta["name"] == name and meta["namespace"] == namespace and
            meta["labels"].get(LABEL) == record["owner"] and
            meta["uid"] == record.get("uid", meta["uid"]))
    record["uid"] = meta["uid"]
    if delete:
        if not meta.get("deletionTimestamp"):
            run(*args, "delete", "--raw", claims + "/" + name, "-f", "-",
                body=json.dumps({"preconditions": {"uid": meta["uid"]}}))
        # Keep the deletion intent until Kubernetes has released the claim.
        require(get() is None)
    else:
        require(not meta.get("deletionTimestamp") and
                claim["spec"]["storageClassName"] == storage_class)


def handle(request, backend, root, *options):
    require(backend in ("docker", "kubernetes"))
    require(root.is_absolute() and root.resolve() == root and
            root.stat().st_uid == 0 and not root.stat().st_mode & 0o077)
    action = request["action"]
    if action == "status":
        stats = shutil.disk_usage(root)
        return {"backend": backend, "total_mib": stats.total >> 20,
                "used_mib": stats.used >> 20}
    if action == "usage":
        ids = request["ids"]
        require(backend == "docker" and isinstance(ids, list) and len(ids) <= 100)
        usage = {}
        for key in ids:
            require(re.fullmatch("[0-9a-f]{32}", key))
            image = root / ("opscairn-" + key)
            try:
                if image.with_suffix(".json").is_file():
                    usage[key] = image.lstat().st_blocks * 512
            except FileNotFoundError:
                continue  # concurrently retired
        return {"usage": usage}
    require(action in ("ensure", "delete"))
    sparse = request.get("sparse", False)
    require(type(sparse) is bool and (not sparse or backend == "docker"))
    require(re.fullmatch("[0-9a-f]{32}", request["id"]))
    gib = request["gib"]
    require(type(gib) is int and 1 <= gib <= 1024)
    name = "opscairn-" + request["id"]
    path = root / (name + ".json")
    delete = action == "delete"
    result = {}
    if backend == "docker" and not delete:
        result["workspace_cidrs"] = docker_workspace_cidrs()
    with (root / ".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if path.exists():
            record = json.loads(path.read_text())
            require(record["gib"] == gib and record["backend"] == backend and
                    record["options"] == list(options) and record.get("sparse", False) == sparse)
        elif delete:
            # No journal entry means this helper never provisioned the name.
            return {}
        else:
            # No adoption of a disk, mount, or temporary file left by another owner.
            if backend == "docker":
                require(not any((root / (name + suffix)).exists() for suffix in ("", ".mnt", ".new")))
            record = {"backend": backend, "gib": gib, "options": options,
                      "sparse": sparse, "owner": secrets.token_hex(16)}
            store(path, record)
        if backend == "docker":
            docker_volume(name, root, record, delete)
        else:
            kubernetes_volume(name, record, delete, *options)
        if delete:
            path.unlink()
        elif not record.get("ready"):
            record["ready"] = True
            store(path, record)
    return result


if __name__ == "__main__":
    os.umask(0o077)
    try:
        result = handle(json.loads(sys.stdin.buffer.readline(4096)), sys.argv[1],
                        Path(sys.argv[2]), *sys.argv[3:])
        print(json.dumps({"ok": True, **result}))
    except Exception as err:
        # Do not send subprocess output, environment, or private paths to the client.
        print(json.dumps({"ok": False, "full": getattr(err, "errno", None) == 28}))
        print("Volume operation failed (" + type(err).__name__ + ")", file=sys.stderr)
