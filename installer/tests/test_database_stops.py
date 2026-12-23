#!/usr/bin/env python3
"""Offline check that stages 40 and 50 let CloudNativePG update in place, so that its move restarts no database, that they
shorten the shutdown of each PostgreSQL database BEFORE that move, and that an operator that refuses the patch stops
neither. No cluster.

Run with the installer venv: python installer/tests/test_database_stops.py
"""
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.template import Templar

PLAYBOOKS = Path(__file__).resolve().parent.parent / "playbooks"
SCRIPT = (PLAYBOOKS / "files/services-platform.sh").read_text()
TASKS = yaml.safe_load((PLAYBOOKS / "40-mgmt-platform.yml").read_text())[0]["tasks"]
PATCH = '--type merge -p {"spec":{"smartShutdownTimeout":5}}'
# kubectl for both stages (`k3s kubectl` drops its first word): two databases answer the list, each patch is written down.
KUBECTL = """#!/bin/bash
[ "$1" = kubectl ] && shift
case "$*" in
  "get crd clusters.postgresql.cnpg.io") [ -n "$DBS" ] ;;
  *" patch "*) echo "$*" >> "$LOG"; [ -z "$REFUSE" ] ;;
  *"get clusters.postgresql.cnpg.io"*"smartShutdownTimeout==180"*) printf "$DBS" ;;
  *) echo "unexpected: kubectl $*" >&2; exit 9 ;;
esac
"""


def run(shell, dbs, refuse=""):
    """The exit code of shell and the patches it made."""
    with tempfile.TemporaryDirectory() as d:
        for name in ("kubectl", "k3s"):
            (Path(d) / name).write_text(KUBECTL)
            (Path(d) / name).chmod(0o755)
        log = Path(d) / "log"
        log.touch()
        env = dict(os.environ, PATH=d + ":" + os.environ["PATH"], DBS=dbs, REFUSE=refuse, LOG=str(log))
        r = subprocess.run(["bash", "-c", shell], env=env, capture_output=True, text=True)
        return r.returncode, log.read_text().splitlines()


class DatabaseStopsTests(unittest.TestCase):
    def test_stage50_before_the_operator(self):
        block = re.search(r"^if kubectl get crd clusters\.postgresql\.cnpg\.io .*?^fi$", SCRIPT, re.M | re.S)
        self.assertLess(block.end(), SCRIPT.index("up cnpg "))
        shell = "set -euo pipefail\n" + block.group()
        want = [f"-n pc-db-{n} patch clusters.postgresql.cnpg.io db-{n} {PATCH}" for n in (1, 2)]
        for refuse in ("", "1"):
            self.assertEqual(run(shell, r"pc-db-1 db-1\npc-db-2 db-2\n", refuse), (0, want))
        self.assertEqual(run(shell, ""), (0, []))  # first run: no CRD yet

    def test_stage40_before_the_operator(self):
        names = [t["name"] for t in TASKS]
        task = TASKS[names.index("Let the portal's database restart within seconds")]
        self.assertLess(names.index(task["name"]), names.index("Apply the operator Applications"))
        self.assertIs(task["ignore_errors"], True)
        shell = Templar(loader=DataLoader(), variables={"ns": "proxcloud"}).template(task["ansible.builtin.shell"])
        self.assertEqual(run(shell, r"proxcloud-pg\n"), (0, [f"-n proxcloud patch clusters.postgresql.cnpg.io proxcloud-pg {PATCH}"]))
        self.assertEqual(run(shell, ""), (0, []))
        chart = (PLAYBOOKS.parent.parent / "deploy/charts/proxcloud/templates/cnpg/cluster.yaml").read_text()
        self.assertIn("\n  smartShutdownTimeout: 5\n", chart)  # the value a new portal database gets, and keeps

    def test_the_operator_updates_in_place(self):
        # The string "true": as a boolean the ConfigMap is refused, and the new operator restarts every database.
        self.assertRegex(SCRIPT, r"up cnpg cloudnative-pg (?:.*\\\n)*.*--set-string config\.data\.ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES=true\n")
        text = (PLAYBOOKS / "templates/apps-operators.yml.j2").read_text()
        cnpg = yaml.safe_load(Templar(loader=DataLoader(), variables={"pc_ver": {"cnpg_chart": "1.2.3"}}).template(text.split("\n---\n")[0]))
        self.assertEqual(cnpg["spec"]["source"]["helm"]["valuesObject"],
                         {"config": {"data": {"ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES": "true"}}})


if __name__ == "__main__":
    unittest.main()
