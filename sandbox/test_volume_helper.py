"""Storage contract tests. No Docker, mounts, or cluster access."""
import importlib.util
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location("helper", Path(__file__).with_name("volume-helper.py"))
helper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helper)


class VolumeTests(unittest.TestCase):
    def setUp(self):
        self.name = "opscairn-" + "e" * 32
        self.record = {"owner": "a" * 32, "gib": 2}

    def bridge(self):
        return {"Name": "bridge", "Driver": "bridge", "Scope": "local",
                "EnableIPv4": True, "EnableIPv6": False,
                "Options": {"com.docker.network.bridge.default_bridge": "true"},
                "IPAM": {"Driver": "default", "Options": None, "Config": [
                    {"Subnet": "172.17.0.0/16", "Gateway": "172.17.0.1"}]}}

    def owned_root(self, root):
        stat = Path.stat

        def fake_owner(path, *args, **kwargs):
            if path == root:
                return SimpleNamespace(st_uid=0, st_mode=0o700)
            return stat(path, *args, **kwargs)

        return patch.object(Path, "stat", fake_owner)

    def test_network_discovery_only_on_docker_ensure(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            with self.owned_root(root), patch.object(helper, "docker_volume"), \
                    patch.object(helper, "run", return_value=json.dumps([self.bridge()])) as run:
                helper.handle({"action": "status"}, "docker", root)
                run.assert_not_called()
                request = {"id": "b" * 32, "gib": 1, "network": "--help"}
                result = helper.handle(dict(request, action="ensure"), "docker", root)
                self.assertEqual(result, {"workspace_cidrs": ["172.17.0.0/16"]})
                helper.handle(dict(request, action="delete"), "docker", root)
                run.assert_called_once_with("docker", "network", "inspect", "bridge")

    def test_allocated_blocks_and_persisted_mode(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp).resolve()
            key = "e" * 32
            image = root / self.name
            image.write_bytes(b"test")
            record = dict(self.record, backend="docker", options=[], sparse=True)
            image.with_suffix(".json").write_text(json.dumps(record))
            with self.owned_root(root), patch.object(helper, "docker_workspace_cidrs", return_value=[]):
                usage = helper.handle({"action": "usage", "ids": [key, "a" * 32]}, "docker", root)
                self.assertEqual(usage, {"usage": {key: image.stat().st_blocks * 512}})
                for action in ("ensure", "delete"):
                    with self.assertRaises(ValueError):
                        helper.handle({"action": action, "id": key, "gib": 2, "sparse": False}, "docker", root)

    def test_dual_stack_bridge(self):
        bridge = self.bridge()
        bridge["EnableIPv6"] = True
        bridge["IPAM"]["Config"][0]["IPRange"] = "172.17.1.0/24"
        bridge["IPAM"]["Config"].insert(0, {"Subnet": "fd12:34::/64", "Gateway": "fd12:34::1"})
        with patch.object(helper, "run", return_value=json.dumps([bridge])):
            self.assertEqual(helper.docker_workspace_cidrs(), ["172.17.0.0/16", "fd12:34::/64"])

    def test_reject_unexpected_bridge(self):
        bridge = self.bridge()
        ipam = bridge["IPAM"]
        entry = ipam["Config"][0]
        for invalid in [
            [], [bridge, bridge], [dict(bridge, Name="private")], [dict(bridge, Driver="overlay")],
            [dict(bridge, Scope="global")], [dict(bridge, EnableIPv6=True)],
            [dict(bridge, Options={})], [dict(bridge, IPAM=None)],
            [dict(bridge, IPAM=dict(ipam, Driver="custom"))],
            [dict(bridge, IPAM=dict(ipam, Config=[]))],
            [dict(bridge, EnableIPv6=True, IPAM=dict(ipam, Config=[entry, entry]))],
        ]:
            with patch.object(helper, "run", return_value=json.dumps(invalid)):
                with self.assertRaises(ValueError):
                    helper.docker_workspace_cidrs()
        for invalid in [{}, dict(entry, Gateway="10.0.0.1"), dict(entry, Subnet="0.0.0.0/0"),
                        dict(entry, IPRange="192.168.1.0/24"), dict(entry, Subnet="172.17.1.1/16"),
                        dict(entry, Subnet="172.17.0.1"), dict(entry, Subnet="not-a-cidr")]:
            ipam["Config"] = [invalid]
            with patch.object(helper, "run", return_value=json.dumps([bridge])):
                with self.assertRaises(ValueError):
                    helper.docker_workspace_cidrs()

    def test_disk_modes(self):
        for sparse in (True, False):
            with tempfile.TemporaryDirectory() as tmp, patch.object(helper, "run") as run, \
                    patch.object(helper.os, "posix_fallocate", create=True) as allocate, \
                    patch.object(helper.shutil, "disk_usage", return_value=SimpleNamespace(free=4*helper.GIB)):
                root = Path(tmp)
                image = root / self.name
                allocate.side_effect = lambda fd, offset, size: helper.os.ftruncate(fd, size)
                run.side_effect = ["", "", "", "/dev/loop12", str(image), RuntimeError("stop before docker create")]
                with patch.object(helper.os, "chown"), self.assertRaisesRegex(RuntimeError, "stop before"):
                    helper.docker_volume(self.name, root, dict(self.record, sparse=sparse), False)
                self.assertEqual(image.stat().st_size, 2*helper.GIB)
                self.assertEqual(allocate.call_count, int(not sparse))
                mount = run.call_args_list[2].args
                self.assertEqual(mount[0], "mount")
                self.assertEqual("discard" in mount[2].split(","), sparse)

    def test_foreign_docker_volume(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(helper, "run") as run:
            root = Path(tmp)
            volume = {"Driver": "local", "Labels": {helper.LABEL: "foreign"},
                      "Options": {"type": "none", "o": "bind", "device": str(root / (self.name + ".mnt"))}}
            for delete in (False, True):
                run.side_effect = [self.name, json.dumps([volume])]
                with self.assertRaises(ValueError):
                    helper.docker_volume(self.name, root, self.record, delete)
            self.assertEqual(len(run.call_args_list), 4)
            self.assertFalse(any("rm" in c.args for c in run.call_args_list))

    def claim(self):
        return {"metadata": {"uid": "uid", "name": self.name, "namespace": "demo",
                             "labels": {helper.LABEL: self.record["owner"]}},
                "spec": {"storageClassName": "dedicated"}}

    def pvc(self, delete=False):
        helper.kubernetes_volume(self.name, self.record, delete, "demo", "dedicated")

    def test_pvc_creation_and_cleanup(self):
        with patch.object(helper, "run") as run:
            observed = json.dumps(self.claim())
            run.side_effect = ["", "", observed, observed, "", ""]
            self.pvc()
            body = json.loads(run.call_args_list[1].kwargs["body"])
            claims = "/api/v1/namespaces/demo/persistentvolumeclaims"
            self.assertIn(claims, run.call_args_list[1].args)
            self.assertEqual(body["spec"]["resources"]["requests"]["storage"], "2Gi")
            self.assertEqual(body["metadata"]["labels"][helper.LABEL], self.record["owner"])
            self.assertEqual(body["metadata"]["namespace"], "demo")
            self.pvc(delete=True)
            self.assertIn("delete", run.call_args_list[4].args)
            self.assertIn(claims + "/" + self.name, run.call_args_list[4].args)
            self.assertEqual(json.loads(run.call_args_list[4].kwargs["body"]),
                             {"preconditions": {"uid": "uid"}})

    def test_pvc_replacement_and_missing_claim(self):
        claim = self.claim()
        self.record.update(ready=True, uid="old")
        with patch.object(helper, "run") as run:
            run.side_effect = [json.dumps(claim), json.dumps(claim), ""]
            for delete in (True, False, False):
                with self.assertRaises(ValueError):
                    self.pvc(delete=delete)
            self.assertTrue(all("get" in c.args for c in run.call_args_list))

    def test_pending_pvc_is_not_reused(self):
        claim = self.claim()
        claim["metadata"]["deletionTimestamp"] = "2026-01-01"
        with patch.object(helper, "run", return_value=json.dumps(claim)) as run:
            for delete in (True, False):
                with self.assertRaises(ValueError):
                    self.pvc(delete=delete)
            self.assertTrue(all("get" in c.args for c in run.call_args_list))


if __name__ == "__main__":
    unittest.main()
