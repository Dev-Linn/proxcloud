#!/usr/bin/env python3
"""Offline tests of the sandbox mirror's installer side (docs/template-updates.md §5): the Zot mirror account (stage 55),
its hand-over to the portal (stage 60), the portal pin read with its fail-closed path and the merge with images.yaml
(stage 55), and the prepull RBAC + admission policy rendered next to the DaemonSet. No cluster, registry or API.

Run with the installer venv: python installer/tests/test_sandbox_mirror.py
"""
import copy
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import yaml
from ansible.parsing.dataloader import DataLoader
from ansible.plugins.loader import filter_loader, init_plugin_loader
from ansible.template import Templar

HERE = Path(__file__).resolve().parent
INSTALLER = HERE.parent
sys.path.insert(0, str(INSTALLER / "filter_plugins"))
import proxcloud as f  # noqa: E402

init_plugin_loader()
filter_loader.add_directory(str(INSTALLER / "filter_plugins"))
DEFAULTS = yaml.safe_load((INSTALLER / "playbooks/group_vars/all/defaults.yml").read_text())["pc_defaults"]
STAGE55 = yaml.safe_load((INSTALLER / "playbooks/55-sandbox-registry.yml").read_text())
REGISTRATION = next(play for play in yaml.safe_load((INSTALLER / "playbooks/60-register.yml").read_text())
                    if play.get("name") == "Register with the portal")
POLICY = yaml.safe_load((INSTALLER / "playbooks/group_vars/all/prepull-policy.yml").read_text())
# The properties of the schemas the prepull policy must cover, as Kubernetes 1.35 (k8s.io/api v0.35.10) serves them in
# /openapi/v3 (the json names of the Go types; the installer's sandbox cluster runs k3s 1.35).
K8S135 = {
    "io.k8s.api.core.v1.PodSpec": ["volumes", "initContainers", "containers", "ephemeralContainers", "restartPolicy",
        "terminationGracePeriodSeconds", "activeDeadlineSeconds", "dnsPolicy", "nodeSelector", "serviceAccountName",
        "serviceAccount", "automountServiceAccountToken", "nodeName", "hostNetwork", "hostPID", "hostIPC",
        "shareProcessNamespace", "securityContext", "imagePullSecrets", "hostname", "subdomain", "affinity", "schedulerName",
        "tolerations", "hostAliases", "priorityClassName", "priority", "dnsConfig", "readinessGates", "runtimeClassName",
        "enableServiceLinks", "preemptionPolicy", "overhead", "topologySpreadConstraints", "setHostnameAsFQDN", "os",
        "hostUsers", "schedulingGates", "resourceClaims", "resources", "hostnameOverride", "workloadRef"],
    "io.k8s.api.core.v1.Container": ["name", "image", "command", "args", "workingDir", "ports", "envFrom", "env", "resources",
        "resizePolicy", "restartPolicy", "restartPolicyRules", "volumeMounts", "volumeDevices", "livenessProbe",
        "readinessProbe", "startupProbe", "lifecycle", "terminationMessagePath", "terminationMessagePolicy",
        "imagePullPolicy", "securityContext", "stdin", "stdinOnce", "tty"],
    "io.k8s.api.apps.v1.DaemonSetSpec": ["selector", "template", "updateStrategy", "minReadySeconds", "revisionHistoryLimit"],
    "io.k8s.api.core.v1.PodTemplateSpec": ["metadata", "spec"],
    "io.k8s.apimachinery.pkg.apis.meta.v1.ObjectMeta": ["name", "generateName", "namespace", "selfLink", "uid",
        "resourceVersion", "generation", "creationTimestamp", "deletionTimestamp", "deletionGracePeriodSeconds", "labels",
        "annotations", "ownerReferences", "finalizers", "managedFields"],
}
META = "io.k8s.apimachinery.pkg.apis.meta.v1.ObjectMeta"


def openapi(schemas):
    # Like the API server: each group-version document carries the schemas it references, so ObjectMeta is in both.
    core = {k: {"type": "object", "properties": {p: {} for p in v}} for k, v in schemas.items() if ".core." in k or ".meta." in k}
    apps = {k: {"type": "object", "properties": {p: {} for p in v}} for k, v in schemas.items() if ".apps." in k or ".meta." in k}
    return [{"openapi": "3.0.0", "components": {"schemas": core}}, {"openapi": "3.0.0", "components": {"schemas": apps}}]
REG = "192.0.2.226"
D1, D2, D3 = "sha256:" + "1" * 64, "sha256:" + "2" * 64, "sha256:" + "3" * 64


def task(play, name):
    for t in play["tasks"]:
        if t.get("name") == name:
            return t
        for sub in t.get("block", []) + t.get("rescue", []):
            if sub.get("name") == name:
                return sub
    raise KeyError(name)


def pin(name, tag, digest, previous="", action="mirror"):
    return {"id": "%s/library/sandbox-%s" % (REG, name), "template": name, "registry": REG, "tag": tag, "digest": digest,
            "ref": "%s/library/sandbox-%s:%s@%s" % (REG, name, tag, digest), "action": action, "previous": previous}


class MirrorAccountTests(unittest.TestCase):
    def test_stage55_generates_the_mirror_password_next_to_gc(self):
        users = STAGE55[1]["vars"]["pc_sbx_reg_users"]
        self.assertIn("mirror", users)
        self.assertIn("pc_gen ~ '/sandbox-registry-mirror ' ~ pc_alnum", users["mirror"])
        self.assertIn("ansible.builtin.password", users["mirror"])  # generated once, kept in generated/
        # Same lookup on a re-run: the password file persists, so the Secret and Zot's htpasswd do not change.
        with tempfile.TemporaryDirectory() as d:
            t = Templar(loader=DataLoader(), variables={"pc_gen": d, "pc_alnum": "chars=ascii_letters,digits length=32"})
            first, again = t.template(users["mirror"]), t.template(users["mirror"])
            self.assertEqual(first, again)
            self.assertEqual(len(first), 32)
            self.assertEqual((Path(d) / "sandbox-registry-mirror").read_text().split()[0], first)

    def test_registry_users_secret_carries_the_mirror_password(self):
        # The account sync reads one file per user from the Secret: the template writes the whole users dict.
        tpl = (INSTALLER / "playbooks/templates/sandbox-registry.yml.j2").read_text()
        self.assertIn("stringData: {{ pc_sbx_reg_users | to_json }}", tpl)
        self.assertIn("pc_sbx_reg_users | to_json", tpl.split("proxcloud.io/config")[1].split("\n")[0])  # restart on change

    def test_stage60_hands_it_over_write_only_and_idempotent(self):
        reg = task(REGISTRATION, "Register the sandbox provider")
        self.assertIn("'registryMirror': lookup('ansible.builtin.file', pc_gen ~ '/sandbox-registry-mirror') | trim", reg["proxcloud_api"]["body"]["secret"])
        hand = task(REGISTRATION, "Hand the registry mirror account to the sandbox provider")
        put = hand["block"][0]
        self.assertIs(put["no_log"], True)
        self.assertEqual(put["proxcloud_api"]["method"], "PUT")
        self.assertEqual(list(put["proxcloud_api"]["body"]), ["secret"])  # nothing but the secret is written
        self.assertEqual(list(put["proxcloud_api"]["body"]["secret"]), ["registryMirror"])
        when = " ".join(hand["when"])
        self.assertIn("sandbox-registry-mirror.handed", when)  # re-run: nothing written unless the password changed
        # The marker never holds the password itself.
        mark = hand["vars"]["pc_sbx_mirror_mark"]
        self.assertIn("hash('sha256')", mark)
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / "sandbox-registry-mirror").write_text("MIRROR-PW-DO-NOT-STORE\n")
            t = Templar(loader=DataLoader(), variables={"pc_gen": d, "pc_sbx_row": {"id": "sbx-1"}})
            m1 = t.template(mark)
            self.assertNotIn("MIRROR-PW", m1)
            self.assertEqual(m1, t.template(mark))
            (Path(d) / "sandbox-registry-mirror").write_text("rotated\n")
            t = Templar(loader=DataLoader(), variables={"pc_gen": d, "pc_sbx_row": {"id": "sbx-1"}})
            self.assertNotEqual(m1, t.template(mark))
        rows = [{"id": "pve-1", "config": {"provider": "proxmox"}}, {"id": "sbx-1", "config": {"provider": "sandbox"}}, {"id": "x"}]
        t = Templar(loader=DataLoader(), variables={"pc_services": {"json": {"data": rows}}})
        self.assertEqual(t.template(hand["vars"]["pc_sbx_row"])["id"], "sbx-1")


class PinMergeTests(unittest.TestCase):
    YAML = {"python": "docker.io/library/python:3.12-slim@" + D1,
            "base": "ghcr.io/mutex-solutions/sandbox-base:20261101-aaaaaaa@" + D1}

    def test_newer_pin_wins_and_older_never_silently_rolls_back(self):
        out = f.sandbox_portal_pins(self.YAML, [pin("base", "20261112-9d00563", D2)], REG)
        self.assertEqual(out["pins"]["base"], "ghcr.io/mutex-solutions/sandbox-base:20261112-9d00563@" + D2)
        self.assertEqual(out["pins"]["python"], self.YAML["python"])
        self.assertEqual(out["commit"], ["  base: ghcr.io/mutex-solutions/sandbox-base:20261112-9d00563@" + D2])
        # images.yaml moved past the pin: images.yaml wins, nothing to commit.
        newer = dict(self.YAML, base="ghcr.io/mutex-solutions/sandbox-base:20261120-bbbbbbb@" + D3)
        out = f.sandbox_portal_pins(newer, [pin("base", "20261112-9d00563", D2)], REG)
        self.assertEqual(out["pins"]["base"], newer["base"])
        self.assertEqual(out["commit"], [])
        # Same digest: no change.
        same = dict(self.YAML, base="ghcr.io/mutex-solutions/sandbox-base:20261112-9d00563@" + D2)
        self.assertEqual(f.sandbox_portal_pins(same, [pin("base", "20261112-9d00563", D2)], REG)["pins"], same)

    def test_a_portal_rollback_of_the_yaml_pin_is_kept(self):
        # images.yaml = D2 (the newer one); the portal rolled back to D1 from exactly D2: the rollback stays.
        yml = dict(self.YAML, base="ghcr.io/mutex-solutions/sandbox-base:20261112-9d00563@" + D2)
        rb = pin("base", "20261101-aaaaaaa", D1, previous="%s/library/sandbox-base:20261112-9d00563@%s" % (REG, D2), action="rollback")
        out = f.sandbox_portal_pins(yml, [rb], REG)
        self.assertEqual(out["pins"]["base"], "ghcr.io/mutex-solutions/sandbox-base:20261101-aaaaaaa@" + D1)

    def test_unorderable_or_malformed_pins_stop_the_upgrade(self):
        with self.assertRaisesRegex(ValueError, "cannot be told"):
            f.sandbox_portal_pins(self.YAML, [pin("base", "20261101-bbbbbbb", D2)], REG)  # same date, other digest
        bad = pin("base", "20261112-9d00563", D2)
        bad["id"] = REG + "/library/proxcloud-api"
        with self.assertRaisesRegex(ValueError, "malformed"):
            f.sandbox_portal_pins(self.YAML, [bad], REG)
        with self.assertRaisesRegex(ValueError, "malformed"):
            f.sandbox_portal_pins(self.YAML, [dict(pin("base", "latest", D2))], REG)

    def test_other_registries_ignored_and_new_images_added(self):
        other = dict(pin("base", "20261112-9d00563", D2), registry="198.51.100.9")
        self.assertEqual(f.sandbox_portal_pins(self.YAML, [other], REG)["pins"], self.YAML)
        out = f.sandbox_portal_pins(self.YAML, [pin("node", "20261112-9d00563", D2)], REG)
        self.assertEqual(out["pins"]["node"], "ghcr.io/mutex-solutions/sandbox-node:20261112-9d00563@" + D2)
        # The merged list still renders through the mirror list (same digest, library/ target).
        imgs = {i["name"]: i for i in f.sandbox_images(out["pins"], REG)}
        self.assertEqual(imgs["node"]["target"], "%s/library/sandbox-node:20261112-9d00563@%s" % (REG, D2))

    def test_stage55_reads_pins_and_fails_closed(self):
        play = STAGE55[1]
        self.assertIn("pc_sbx_pins_merged.pins | pc_sandbox_images(host)", play["vars"]["images"])
        read = task(play, "Read the portal's sandbox image pins")
        get = read["block"][1]
        self.assertTrue(get["proxcloud_api"]["url"].startswith("http://{{ pc_sbx_api_ip.stdout }}:8080/api/v1/admin/template-updates/sandbox/pins"))
        self.assertNotIn("method", get["proxcloud_api"])  # GET only: the read-only path
        self.assertEqual(read["when"], "pc_sbx_key.stat.exists")
        stop = read["rescue"][0]
        self.assertIn("ansible.builtin.fail", stop)
        self.assertIn("stops here", stop["ansible.builtin.fail"]["msg"])
        self.assertIn("pc_sandbox_portal_pins_unavailable_ok", stop["when"])
        # The pin read happens before anything is copied or applied.
        names = [t.get("name") for t in play["tasks"]]
        self.assertLess(names.index("Merge the pins with images.yaml"), names.index("Copy the pinned images in"))
        self.assertLess(names.index("Merge the pins with images.yaml"), names.index("Apply the prepull and the registry's address on the sandbox cluster"))

    def test_pins_answer_shape_is_checked(self):
        check = task(STAGE55[1], "Check the pins answer")["ansible.builtin.assert"]["that"]
        good = {"json": {"data": {"pins": [pin("base", "20261112-9d00563", D2)]}}}
        empty = {"json": {"data": {"pins": []}}}
        bad = [{"json": {"data": {"pins": None}}}, {"json": {"data": {"pins": "x"}}}, {"json": {"data": {"items": []}}},
               {"json": {"data": []}}, {"json": "<html>proxy</html>"}, {"json": None}, {"json": {"data": {"pins": ["x"]}}},
               {"json": {"data": {"pins": {"a": 1}}}}]

        def ok(answer):
            t = Templar(loader=DataLoader(), variables={"pc_sbx_portal_pins": answer})
            try:
                return all(t.template("{{ " + c + " }}") for c in check)
            except Exception:
                return False  # an expression error fails the assert too
        self.assertTrue(ok(good))
        self.assertTrue(ok(empty))
        for b in bad:
            self.assertFalse(ok(b), b)
        # The filter refuses a non-list too (defence in depth).
        with self.assertRaises(ValueError):
            f.sandbox_portal_pins(self.YAML, {"pins": []}, REG)
        with self.assertRaises(ValueError):
            f.sandbox_portal_pins(self.YAML, ["x"], REG)

    def test_handed_mirror_without_admin_key_stops(self):
        stop = task(STAGE55[1], "Stop when the portal may hold pins this run cannot read")
        self.assertIn("ansible.builtin.fail", stop)
        for handed, key, override, want in ((True, False, False, True), (True, True, False, False), (False, False, False, False),
                                            (True, False, True, False)):
            t = Templar(loader=DataLoader(), variables={"pc_sbx_handed": {"stat": {"exists": handed}},
                                                        "pc_sbx_key": {"stat": {"exists": key}},
                                                        "pc_sandbox_portal_pins_unavailable_ok": override})
            self.assertEqual(t.template("{{ " + stop["when"] + " }}"), want, (handed, key, override))
        names = [x.get("name") for x in STAGE55[1]["tasks"]]
        self.assertLess(names.index("Stop when the portal may hold pins this run cannot read"), names.index("Merge the pins with images.yaml"))
        # The override does not skip the read silently: a loud warning, exactly when the stop above was overridden.
        warn = task(STAGE55[1], "Say that the pins were not read without the admin key, on request")
        msg = warn["ansible.builtin.debug"]["msg"]
        for want in ("WARNING", "were NOT read", "pc_sandbox_portal_pins_unavailable_ok", "{{ key_file }}",
                     "may roll back", "portal pin"):
            self.assertIn(want, msg)
        for handed, key, override, want in ((True, False, True, True), (True, False, False, False), (True, True, True, False),
                                            (False, False, True, False), (False, True, True, False)):
            t = Templar(loader=DataLoader(), variables={"pc_sbx_handed": {"stat": {"exists": handed}},
                                                        "pc_sbx_key": {"stat": {"exists": key}},
                                                        "pc_sandbox_portal_pins_unavailable_ok": override})
            self.assertEqual(t.template("{{ " + warn["when"] + " }}"), want, (handed, key, override))
        self.assertLess(names.index("Stop when the portal may hold pins this run cannot read"),
                        names.index("Say that the pins were not read without the admin key, on request"))
        self.assertLess(names.index("Say that the pins were not read without the admin key, on request"),
                        names.index("Merge the pins with images.yaml"))
        # The rescue's override says it as loudly.
        skipped = task(STAGE55[1], "Say that the pins were skipped on request")["ansible.builtin.debug"]["msg"]
        self.assertIn("WARNING", skipped)
        self.assertIn("may roll back", skipped)
        # The error texts point at the pin delete endpoint.
        rescue = task(STAGE55[1], "Read the portal's sandbox image pins")["rescue"][0]["ansible.builtin.fail"]["msg"]
        self.assertIn("DELETE", rescue)
        self.assertIn("/api/v1/admin/template-updates/sandbox/pins/", rescue)
        with self.assertRaisesRegex(ValueError, "DELETE /api/v1/admin/template-updates/sandbox/pins/"):
            f.sandbox_portal_pins(self.YAML, [pin("base", "20261101-bbbbbbb", D2)], REG)

    def test_merge_task_renders(self):
        merge = task(STAGE55[1], "Merge the pins with images.yaml")["ansible.builtin.set_fact"]["pc_sbx_pins_merged"]
        ok = {"json": {"data": {"pins": [pin("base", "20261112-9d00563", D2)]}}, "failed": False, "changed": False}
        for portal, want in ((ok, D2), (None, D1), ({}, D1)):
            v = {"pc_sandbox_pins": self.YAML, "host": REG}
            if portal is not None:
                v["pc_sbx_portal_pins"] = portal
            t = Templar(loader=DataLoader(), variables=v)
            out = t.template(merge)
            self.assertTrue(out["pins"]["base"].endswith(want), out)


class PrepullPolicyTests(unittest.TestCase):
    def render(self, part=None):
        pc = copy.deepcopy(DEFAULTS)
        pc["sandbox"]["registry"]["address"] = REG
        imgs = f.sandbox_images({"base": "ghcr.io/mutex-solutions/sandbox-base:20261101-aaaaaaa@" + D1}, REG)
        v = {"pc": pc, "pc_sbx_images": imgs, "pc_sbx_reg_ca": "CA", "pc_ver": {"pause_image": "pause"},
             "pc_sbx_reg_system_ns": "sandbox-system", **POLICY}
        if part:
            v["pc_prepull_part"] = part
        t = Templar(loader=DataLoader(), variables=v)
        text = t.template((INSTALLER / "playbooks/templates/sandbox-prepull.yml.j2").read_text())
        return {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(text)}

    def test_role_is_get_patch_on_the_two_daemonsets_only(self):
        docs = self.render()
        role = docs[("Role", "proxcloud-template-prepull")]
        self.assertEqual(role["metadata"]["namespace"], "sandbox-system")
        self.assertEqual(role["rules"], [{"apiGroups": ["apps"], "resources": ["daemonsets"],
                                          "resourceNames": ["template-prepull", "template-prepull-gpu"], "verbs": ["get", "patch"]}])
        rb = docs[("RoleBinding", "proxcloud-template-prepull")]
        # the sandbox provider's kubeconfig identity (deploy/sandbox-cluster/rbac.yaml, stage 55 sandbox-portal.kubeconfig)
        self.assertEqual(rb["subjects"], [{"kind": "ServiceAccount", "name": "proxcloud", "namespace": "proxcloud-system"}])
        rbac = (INSTALLER.parent / "deploy/sandbox-cluster/rbac.yaml").read_text()
        self.assertIn("name: proxcloud\n  namespace: proxcloud-system", rbac)
        # The trusted worker's image Secret: get on that one name only, same subject.
        worker = docs[("Role", "proxcloud-import-worker")]
        self.assertEqual(worker["rules"], [{"apiGroups": [""], "resources": ["secrets"], "resourceNames": ["sandbox-import-worker"], "verbs": ["get"]}])
        self.assertEqual(docs[("RoleBinding", "proxcloud-import-worker")]["subjects"], rb["subjects"])
        roles = [d for (k, _), d in docs.items() if k in ("Role", "ClusterRole")]
        self.assertEqual(len(roles), 2, "no other Role may be rendered next to the prepull")

    def test_the_grant_is_rendered_apart_from_everything_else(self):
        grant = {("Role", "proxcloud-template-prepull"), ("RoleBinding", "proxcloud-template-prepull")}
        base, granted, whole = set(self.render("base")), set(self.render("grant")), set(self.render())
        self.assertEqual(granted, grant)
        self.assertEqual(base, whole - grant)
        self.assertIn(("ValidatingAdmissionPolicy", "proxcloud-template-prepull-images-only"), base)
        self.assertIn(("ValidatingAdmissionPolicyBinding", "proxcloud-template-prepull-images-only"), base)
        self.assertIn(("DaemonSet", "template-prepull"), base)

    def test_stage55_grants_the_patch_right_only_behind_an_enforced_policy(self):
        play = STAGE55[1]
        names = [t.get("name") for t in play["tasks"]]
        apply_base = task(play, "Apply the prepull and the registry's address on the sandbox cluster")
        self.assertEqual(apply_base["vars"]["pc_prepull_part"], "base")
        blk = task(play, "Grant the portal the prepull patch right behind the admission policy")
        self.assertLess(names.index(apply_base["name"]), names.index(blk["name"]))
        steps = [t["name"] for t in blk["block"]]
        self.assertEqual(steps, ["Wait until the API server enforces the prepull admission policy",
                                 "Check that the admission policy refused the probe",
                                 "Grant the portal get and patch on the prepull DaemonSets"])
        probe, check, grant = blk["block"]
        cmd = probe["ansible.builtin.command"]
        for want in ("--dry-run=server", "--as=system:serviceaccount:proxcloud-system:proxcloud", "--as-group=system:masters",
                     "patch daemonset template-prepull"):
            self.assertIn(want, cmd)
        self.assertIn("proxcloud-template-prepull-images-only", probe["until"])
        self.assertEqual(probe["until"], check["ansible.builtin.assert"]["that"])
        self.assertLessEqual(probe["retries"] * probe["delay"], 120, "the wait is bounded")
        self.assertEqual(grant["vars"]["pc_prepull_part"], "grant")
        # Every other apply of this template renders the base part only: no other task can grant early.
        for t in play["tasks"]:
            for sub in [t] + t.get("block", []) + t.get("rescue", []):
                if "sandbox-prepull.yml.j2" in json.dumps(sub.get("ansible.builtin.command", "")):
                    self.assertIn(sub.get("vars", {}).get("pc_prepull_part"), ("base", "grant"), sub["name"])
        # A policy that never takes effect revokes the grant and stops the stage.
        revoke, stop = blk["rescue"]
        self.assertIn("delete rolebinding proxcloud-template-prepull", revoke["ansible.builtin.command"])
        # The message names what failed: the grant's own apply, or the policy not taking effect.
        for failed_task, failed_result, want, unwanted in (
                ({"name": grant["name"]}, {"stderr": "etcdserver: request timed out"}, "etcdserver: request timed out", "did not enforce"),
                ({"name": probe["name"]}, {"msg": "Retries exhausted"}, "did not enforce", "applying the portal's patch right")):
            v = {"ansible_failed_task": failed_task, "ansible_failed_result": failed_result,
                 "pc_sbx_policy_probe": {"stderr": "forbidden"}}
            v.update({k: Templar(loader=DataLoader(), variables=v).template(e) for k, e in stop["vars"].items()})
            msg = Templar(loader=DataLoader(), variables=v).template(stop["ansible.builtin.fail"]["msg"])
            self.assertIn(want, msg)
            self.assertNotIn(unwanted, msg)

    def test_policy_covers_every_kubernetes_135_field(self):
        # The reviewer's gap (hostnameOverride, workloadRef, restartPolicyRules) is closed, and nothing else is open.
        self.assertEqual(f.prepull_policy_gaps(openapi(K8S135), POLICY["pc_prepull_policy_fields"]), [])
        # A field a newer cluster adds is reported, and so is a schema the cluster does not serve.
        newer = copy.deepcopy(K8S135)
        newer["io.k8s.api.core.v1.Container"].append("futureField")
        newer["io.k8s.api.core.v1.PodSpec"].append("futurePodField")
        self.assertEqual(f.prepull_policy_gaps(openapi(newer), POLICY["pc_prepull_policy_fields"]),
                         ["Container.futureField", "PodSpec.futurePodField"])
        partial = {k: v for k, v in K8S135.items() if ".apps." not in k}
        self.assertEqual(f.prepull_policy_gaps(openapi(partial), POLICY["pc_prepull_policy_fields"]),
                         ["io.k8s.api.apps.v1.DaemonSetSpec (schema not served)"])
        self.assertTrue(f.prepull_policy_gaps([], POLICY["pc_prepull_policy_fields"]))

    def test_gap_check_covers_object_meta(self):
        fields = POLICY["pc_prepull_policy_fields"]
        # A field a newer ObjectMeta adds stops the upgrade, like a PodSpec one.
        newer = copy.deepcopy(K8S135)
        newer[META].append("futureMetaField")
        self.assertEqual(f.prepull_policy_gaps(openapi(newer), fields), ["ObjectMeta.futureMetaField"])
        # So does a cluster that does not serve the ObjectMeta schema.
        no_meta = {k: v for k, v in K8S135.items() if k != META}
        self.assertEqual(f.prepull_policy_gaps(openapi(no_meta), fields), [META + " (schema not served)"])
        # Every ObjectMeta field is compared or listed as uncompared with a reason, never both.
        unc = fields["uncompared"][META]
        self.assertEqual(set(fields["metadata"]) | set(unc), set(K8S135[META]))
        self.assertFalse(set(fields["metadata"]) & set(unc))
        for schema, entries in fields["uncompared"].items():
            self.assertIsInstance(entries, dict, schema)
            for name, why in entries.items():
                self.assertTrue(isinstance(why, str) and len(why) > 20, "%s.%s needs a reason" % (schema, name))
        for name in ("managedFields", "resourceVersion", "generation", "uid", "creationTimestamp", "selfLink", "deletionTimestamp",
                     "deletionGracePeriodSeconds", "generateName", "name", "namespace", "annotations"):
            self.assertIn(name, unc)
        # The lists say what the rendered policy does: it reads exactly these DaemonSet metadata fields, compares the
        # metadata list field by field, and the uncompared annotations and name have rules of their own.
        vap = PrepullPolicyTests().render()[("ValidatingAdmissionPolicy", "proxcloud-template-prepull-images-only")]
        text = "\n".join(v["expression"] for v in vap["spec"]["validations"] + vap["spec"]["variables"])
        self.assertEqual(set(re.findall(r"\bobject\.metadata\.([A-Za-z]+)", text)), set(fields["metadata"]) | {"annotations", "name"})
        for name in fields["metadata"]:
            self.assertIn("object.metadata.%s == oldObject.metadata.%s" % (name, name), text)
        self.assertIn('object.metadata.name in ["template-prepull", "template-prepull-gpu"]', text)
        self.assertIn("variables.oldAnnotations[k] == variables.annotations[k]", text)
        # The pod template's metadata is compared whole, so its ObjectMeta needs no list of its own.
        self.assertIn("object.spec.template.metadata == oldObject.spec.template.metadata", text)
        # The fixture serves ObjectMeta like the API server: in the core and in the apps document.
        core, apps = openapi(K8S135)
        self.assertIn(META, core["components"]["schemas"])
        self.assertIn(META, apps["components"]["schemas"])

    def test_stage55_checks_the_schemas_before_applying_the_policy(self):
        play = STAGE55[1]
        names = [t.get("name") for t in play["tasks"]]
        check = names.index("Check that the prepull policy compares every field")
        self.assertLess(names.index("Read the cluster's schemas the prepull policy must cover"), check)
        self.assertLess(check, names.index("Apply the prepull and the registry's address on the sandbox cluster"))
        read = task(play, "Read the cluster's schemas the prepull policy must cover")
        self.assertEqual(read["loop"], ["/openapi/v3/api/v1", "/openapi/v3/apis/apps/v1"])
        assertion = task(play, "Check that the prepull policy compares every field")
        self.assertEqual(assertion["ansible.builtin.assert"]["that"], "gaps | length == 0")
        # The check renders against real stdout and fails on a gap.
        newer = copy.deepcopy(K8S135)
        newer["io.k8s.api.core.v1.PodSpec"].append("futurePodField")
        meta = copy.deepcopy(K8S135)
        meta[META].append("futureMetaField")
        for schemas, want in ((K8S135, []), (newer, ["PodSpec.futurePodField"]), (meta, ["ObjectMeta.futureMetaField"])):
            results = [{"stdout": json.dumps(d)} for d in openapi(schemas)]
            t = Templar(loader=DataLoader(), variables={"pc_sbx_openapi": {"results": results}, **POLICY})
            self.assertEqual(t.template(assertion["vars"]["gaps"]), want)

    def test_prepull_init_containers_are_hardened(self):
        ds = self.render()[("DaemonSet", "template-prepull")]
        for c in ds["spec"]["template"]["spec"]["initContainers"]:
            self.assertEqual(c["securityContext"], {"runAsNonRoot": True, "runAsUser": 65532, "allowPrivilegeEscalation": False,
                                                    "readOnlyRootFilesystem": True, "capabilities": {"drop": ["ALL"]}})
            self.assertEqual(c["command"], ["sh", "-c", "true"])

    def test_the_cel_policy_cases_run_offline(self):
        # k8s.io/apiserver's own CEL admission libraries evaluate the rendered policy (test/policy, its own module).
        go = shutil.which("go")
        if not go:
            self.skipTest("go is not installed")
        with tempfile.TemporaryDirectory() as d:
            out = Path(d) / "policy.yaml"
            subprocess.run([sys.executable, str(HERE / "render_prepull_policy.py"), str(out)], check=True)
            r = subprocess.run([go, "test", "-count=1", "./..."], cwd=INSTALLER.parent / "test/policy",
                               env=dict(os.environ, POLICY_YAML=str(out)), capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertNotIn("no test files", r.stdout)

    def test_policy_shape(self):
        docs = self.render()
        vap = docs[("ValidatingAdmissionPolicy", "proxcloud-template-prepull-images-only")]
        binding = docs[("ValidatingAdmissionPolicyBinding", "proxcloud-template-prepull-images-only")]
        self.assertEqual(binding["spec"], {"policyName": "proxcloud-template-prepull-images-only", "validationActions": ["Deny"]})
        self.assertEqual(vap["spec"]["failurePolicy"], "Fail")
        self.assertEqual(vap["spec"]["matchConditions"][0]["expression"],
                         'request.userInfo.username == "system:serviceaccount:proxcloud-system:proxcloud"')
        rules = vap["spec"]["matchConstraints"]["resourceRules"]
        self.assertEqual(rules[0]["resources"], ["daemonsets"])
        self.assertEqual(set(rules[0]["operations"]), {"CREATE", "UPDATE", "DELETE"})
        # The digest-ref regex, rendered with this registry, accepts exactly mirrored digest refs.
        ref = vap["spec"]["variables"][0]["expression"].strip()
        m = re.fullmatch(r"r'(.*)'", ref)
        self.assertIsNotNone(m, ref)
        rx = re.compile(m.group(1))
        for good in ["%s/library/sandbox-base:20261112-9d00563@%s" % (REG, D2), "%s/library/sandbox-code-interpreter-gpu@%s" % (REG, D2)]:
            self.assertTrue(rx.fullmatch(good), good)
        for bad in ["%s/library/sandbox-base:20261112-9d00563" % REG, "%s/library/proxcloud-sandbox-import@%s" % (REG, D2),
                    "%s/t/p/x@%s" % (REG, D2), "192.0.2.2266/library/sandbox-base@%s" % D2, "192x0x2x226/library/sandbox-base@%s" % D2,
                    "ghcr.io/mutex-solutions/sandbox-base@%s" % D2, "%s/library/sandbox-base@sha256:%s" % (REG, "A" * 64),
                    "%s/library/sandbox-base:latest@%s" % (REG, D2), "%s/library/sandbox-base@%s\nx" % (REG, D2)]:
            self.assertIsNone(rx.fullmatch(bad), bad)

    def test_policy_compares_every_pod_and_container_field(self):
        vap = self.render()[("ValidatingAdmissionPolicy", "proxcloud-template-prepull-images-only")]
        exprs = "\n".join(v["expression"] for v in vap["spec"]["validations"])
        fields = POLICY["pc_prepull_policy_fields"]
        for field in fields["pod"]:
            self.assertIn("object.spec.template.spec.%s == oldObject.spec.template.spec.%s" % (field, field), exprs)
        for field in fields["container"]:
            self.assertIn("c.%s == o.%s" % (field, field), exprs)
        # A replaced image stays in its repository; an added p<N> must be hardened.
        self.assertIn("o.image.find(variables.repo) == c.image.find(variables.repo)", exprs)
        self.assertIn("c.securityContext.runAsUser == 65532", exprs)
        self.assertIn("c.securityContext.capabilities.drop == ['ALL']", exprs)
        for field in ["containers", "volumes", "imagePullSecrets", "tolerations", "nodeSelector", "hostNetwork", "securityContext",
                      "serviceAccountName", "automountServiceAccountToken", "runtimeClassName"]:
            self.assertIn("object.spec.template.spec.%s" % field, exprs)
        for field in ["command", "args", "env", "volumeMounts", "securityContext", "resources"]:
            self.assertIn("c.%s == o.%s" % (field, field), exprs)
        for field in ["selector", "updateStrategy", "template.metadata"]:
            self.assertIn("object.spec.%s == oldObject.spec.%s" % (field, field), exprs)
        for field in ["labels", "ownerReferences", "finalizers"]:
            self.assertIn("object.metadata.%s == oldObject.metadata.%s" % (field, field), exprs)
        # annotations: all compared but the API server's template-generation bookkeeping
        self.assertIn('k == "deprecated.daemonset.template.generation"', exprs)
        self.assertIn("variables.oldAnnotations[k] == variables.annotations[k]", exprs)
        # Lightweight syntax check of every CEL expression: balanced brackets and quotes.
        for v in vap["spec"]["validations"] + vap["spec"]["variables"] + vap["spec"]["matchConditions"]:
            e = v["expression"]
            for o, c in ("()", "[]", "{}"):
                self.assertEqual(e.count(o), e.count(c), e)
            self.assertEqual(e.count('"') % 2, 0, e)
        self.assertIn('object.metadata.name in ["template-prepull", "template-prepull-gpu"]', exprs)
        self.assertIn('request.operation == "UPDATE"', exprs)
        # The policy text is shared with the Go policy test (internal/cloud/sandbox/prepull_policy_test.go).
        self.assertIn("variables.newInit.size() <= variables.oldInit.size() + 1", exprs)


if __name__ == "__main__":
    unittest.main(verbosity=2)
