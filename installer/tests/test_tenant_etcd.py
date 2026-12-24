#!/usr/bin/env python3
"""Offline check of stage 50's etcd of the tenant clusters: a new services cluster gets one with three members, one that is
there with one member is not touched and the play says so, one of three members keeps the CPU request it has, also none, and a
store without its StatefulSet stops the stage. No cluster.

Run with the installer venv: python installer/tests/test_tenant_etcd.py
"""
import os
import re
import shlex
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.plugins.loader import init_plugin_loader
from ansible.template import Templar

init_plugin_loader()
PLAYBOOKS = Path(__file__).resolve().parent.parent / "playbooks"
SCRIPT = (PLAYBOOKS / "files/services-platform.sh").read_text()
VERSIONS = yaml.safe_load((PLAYBOOKS / "group_vars/all/versions.yml").read_text())["pc_versions"]
TASKS = {t["name"]: t for play in yaml.safe_load((PLAYBOOKS / "50-services-cluster.yml").read_text()) for t in play.get("tasks", [])}
ORDER = list(TASKS)
LOOK, LOST, CPU, SAY, NOCPU, RUN = ("Look at the etcd of the tenant clusters", "Stop when it is gone and its volume is not",
                                     "Look at the CPU its members request", "Say that an etcd with one member stays as it is",
                                     "Say that an etcd of three members keeps requesting no CPU", "Run the platform script")
BLOCK = re.search(r"^\[ \"\$KAMAJI_ETCD_HOLD\" .*?(?=^up kamaji kamaji )", SCRIPT, re.M | re.S).group()
HEAD = "set -euo pipefail\nup() { echo up \"$@\"; }\nKAMAJI_ETCD_VERSION=c KAMAJI_ETCD_IMAGE_TAG=i ETCD_DEFRAG_IMAGE=d\n"
KUBECTL = """#!/bin/bash
case "$*" in
  "-n kamaji-system get statefulset kamaji-etcd --ignore-not-found -o jsonpath={.spec.replicas}") [ -z "$DOWN" ] || exit 1; printf "$MEMBERS" ;;
  "-n kamaji-system get pvc data-kamaji-etcd-0 --ignore-not-found -o jsonpath={.metadata.name}") printf "$VOLUME" ;;
  '-n kamaji-system get statefulset kamaji-etcd --ignore-not-found -o jsonpath={.spec.template.spec.containers[?(@.name=="etcd")].resources.requests.cpu}') printf "$CPU" ;;
  *) echo "unexpected: kubectl $*" >&2; exit 9 ;;
esac
"""


def shell(text, **env):
    with tempfile.TemporaryDirectory() as d:
        (Path(d) / "kubectl").write_text(KUBECTL)
        (Path(d) / "kubectl").chmod(0o755)
        names = dict({"MEMBERS": "", "VOLUME": "", "DOWN": "", "CPU": ""}, PATH=d + ":" + os.environ["PATH"], **env)
        return subprocess.run(["bash", "-c", text], env=dict(os.environ, **names), capture_output=True, text=True)


class TenantEtcdTests(unittest.TestCase):
    def test_what_stage_50_does_with_it(self):
        self.assertEqual(sorted((LOOK, LOST, CPU, SAY, NOCPU, RUN), key=ORDER.index), [LOOK, LOST, CPU, SAY, NOCPU, RUN])
        for name in (LOOK, LOST, CPU, SAY, NOCPU):  # their text must be seen
            self.assertNotIn("no_log", TASKS[name])
        for env, stops, says, hold in (
                ({}, False, False, "no"),
                ({"MEMBERS": "3", "VOLUME": "data-kamaji-etcd-0"}, False, False, "no"),
                ({"MEMBERS": "1", "VOLUME": "data-kamaji-etcd-0"}, False, True, "yes"),
                ({"MEMBERS": "2", "VOLUME": "data-kamaji-etcd-0"}, False, True, "yes"),
                ({"VOLUME": "data-kamaji-etcd-0"}, True, True, "yes")):
            with self.subTest(env):
                r = shell(TASKS[LOOK]["ansible.builtin.shell"], **env)
                self.assertEqual(r.returncode, 0, r.stderr)
                t = Templar(loader=DataLoader(), variables={"pc_etcd": {"stdout": r.stdout.strip()}, "pc_ver": VERSIONS})
                self.assertIs(t.template("{{ " + TASKS[LOST]["when"] + " }}"), stops)
                self.assertIs(t.template("{{ " + TASKS[SAY]["when"] + " }}"), says)
                self.assertEqual(t.template(TASKS[RUN]["environment"]["KAMAJI_ETCD_HOLD"], convert_data=False), hold)
                self.assertIn("v3.6.18 with three members", t.template(TASKS[SAY]["ansible.builtin.debug"]["msg"]))
        self.assertNotEqual(shell(TASKS[LOOK]["ansible.builtin.shell"], DOWN="1").returncode, 0)  # not read as "none"

    def test_a_running_store_keeps_its_cpu_request(self):
        # From the look at the cluster to helm's arguments: another request would replace all three members with no check between.
        for env, cpu, says in (
                ({}, "50m", False),
                ({"MEMBERS": "3"}, "", True),
                ({"MEMBERS": "3", "CPU": "50m"}, "50m", False),
                ({"MEMBERS": "3", "CPU": "200m"}, "200m", False)):
            with self.subTest(env):
                look = shell(" ".join(map(shlex.quote, TASKS[CPU]["ansible.builtin.command"]["argv"])), **env)
                self.assertEqual(look.returncode, 0, look.stderr)
                t = Templar(loader=DataLoader(), variables={"pc_etcd": {"stdout": env.get("MEMBERS", "")}, "pc_etcd_cpu": {"stdout": look.stdout.strip()}})
                self.assertIs(t.template("{{ " + TASKS[NOCPU]["when"] + " }}"), says)
                r = shell(HEAD + BLOCK, KAMAJI_ETCD_HOLD="no", KAMAJI_ETCD_CPU=t.template(TASKS[RUN]["environment"]["KAMAJI_ETCD_CPU"], convert_data=False))
                self.assertEqual(r.returncode, 0, r.stderr)
                self.assertEqual(re.findall(r"--set resources\.requests\.cpu=(\S*)", r.stdout), [cpu] if cpu else [])
                self.assertIn(" --set resources.requests.memory=256Mi ", r.stdout)
                self.assertNotIn("  ", r.stdout)  # no empty argument

    def test_the_script_moves_only_a_new_one(self):
        for hold, want in (("no", True), ("yes", False), ("", False)):
            r = shell(HEAD + BLOCK + "echo on", KAMAJI_ETCD_HOLD=hold, KAMAJI_ETCD_CPU="50m")
            self.assertEqual((r.returncode, r.stdout.startswith("up kamaji-etcd kamaji-etcd ")), (0, want), r.stderr)
            self.assertEqual("--set replicas=3 " in r.stdout, want)
            self.assertTrue(r.stdout.endswith("on\n"))
        r = shell(HEAD.replace("echo up", "false; return 1; echo") + BLOCK + "echo on", KAMAJI_ETCD_HOLD="no", KAMAJI_ETCD_CPU="50m")
        self.assertNotEqual(r.returncode, 0)  # a failed install still ends the script
        self.assertNotIn("on\n", r.stdout)


if __name__ == "__main__":
    unittest.main()
