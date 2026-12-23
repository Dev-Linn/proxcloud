#!/usr/bin/env python3
"""Offline check of the size stage 50 gives the services cluster's control plane machine: the default for a new cluster,
and what it has for one that was built with the default of an earlier release, whose template cannot change. No cluster.

Run with the installer venv: python installer/tests/test_services_control_plane.py
"""
import unittest
from pathlib import Path

import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.plugins.loader import init_plugin_loader
from ansible.template import Templar

PLAYBOOKS = Path(__file__).resolve().parent.parent / "playbooks"
TASKS = {t["name"]: t for play in yaml.safe_load((PLAYBOOKS / "50-services-cluster.yml").read_text()) for t in play.get("tasks", [])}
READ, SAY, APPLY = "Read the memory of the control plane machine that is there", "Say that the control plane keeps its memory", "Apply the services cluster"
VERSIONS = {"kube_vip": "v0.8.9"}  # any: the memory is what is read
DEFAULTS = yaml.safe_load((PLAYBOOKS / "group_vars/all/defaults.yml").read_text())


def find(v, key):
    """The first mapping under key, wherever the defaults nest it."""
    if isinstance(v, dict):
        return v[key] if key in v else next((r for r in (find(x, key) for x in v.values()) if r), None)
    return None


class ServicesControlPlaneTests(unittest.TestCase):
    def test_memory(self):
        default = find(DEFAULTS, "control_plane")["memory"]
        self.assertEqual(default, 6144)
        init_plugin_loader([])  # for the lookup of the task's manifest
        loader = DataLoader()
        loader.set_basedir(str(PLAYBOOKS))
        self.assertLess(list(TASKS).index(READ), list(TASKS).index(APPLY))
        for there, asked, want, says in (("", default, 6144, False), ("4096", default, 4096, True), ("6144", default, 6144, False),
                                         ("4096", 8192, 8192, False), ("8192", 8192, 8192, False)):  # another size fails the apply, as before
            with self.subTest(there=there, asked=asked):
                services = dict(find(DEFAULTS, "services"), templates={"pve1": 9000}, control_plane={"node": "pve1", "cores": 2, "memory": asked, "disk": 30})
                # What the task applies: the manifest as the real template renders it with the task's own variables.
                t = Templar(loader=loader, variables={
                    "pc": {"services": services, "provider": {"region": "lab"}}, "pc_cp_memory": {"stdout": there}, "pc_ver": VERSIONS,
                    "pc_portal_pve_url": "https://192.0.2.1:8006", "pc_services_capi_token_id": "id", "pc_services_capi_token_secret": "s",
                    "pc_ssh_public_key": "ssh-ed25519 AAAA", "svc": TASKS[APPLY]["vars"]["svc"]})
                docs = [d for d in yaml.safe_load_all(t.template(TASKS[APPLY]["vars"]["manifest"])) if d]
                machine = next(d for d in docs if d["kind"] == "ProxmoxMachineTemplate" and d["metadata"]["name"] == "pc-services-cp")
                self.assertEqual(machine["spec"]["template"]["spec"]["memoryMiB"], want)
                self.assertIs(t.template("{{ " + TASKS[SAY]["when"] + " }}"), says)


if __name__ == "__main__":
    unittest.main()
