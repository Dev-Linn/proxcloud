"""What the registry chart renders and refuses. Needs helm and PyYAML; no cluster, no image."""

import copy
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

import yaml

CHART = Path(__file__).resolve().parents[1]
ROOT = CHART.parents[2]
DEFAULTS = yaml.safe_load((CHART / "values.yaml").read_text())
EXAMPLE = yaml.safe_load((CHART / "examples/values-enabled.yaml").read_text())
CA = "-----BEGIN CERTIFICATE-----\nQUJD\n-----END CERTIFICATE-----\n"


def values(**changes):
    """The example with changes: storage__sizeGiB=5 sets storage.sizeGiB."""
    out = copy.deepcopy(EXAMPLE)
    for key, value in changes.items():
        at, *path = [out, *key.split("__")]
        for part in path[:-1]:
            at = at.setdefault(part, {})
        at[path[-1]] = value
    return out


def helm(v, namespace="registry", command=("template", "registry")):
    return subprocess.run(["helm", *command, str(CHART), "-n", namespace, "-f", "-"], input=yaml.safe_dump(v), text=True, capture_output=True)


def render(**changes):
    result = helm(values(**changes))
    if result.returncode:
        raise AssertionError(result.stderr)
    return {d["kind"]: d for d in yaml.safe_load_all(result.stdout)}


class RegistryChart(unittest.TestCase):
    maxDiff = None

    @classmethod
    def setUpClass(cls):
        cls.docs = render()
        cls.pod = cls.docs["Deployment"]["spec"]["template"]["spec"]
        cls.zot, = cls.pod["initContainers"]
        cls.front, = cls.pod["containers"]

    def test_off_renders_nothing(self):
        for v in ({}, values(enabled=False)):
            result = helm(v, namespace="default")
            self.assertEqual((result.returncode, list(filter(None, yaml.safe_load_all(result.stdout)))), (0, []), result.stderr)
            self.assertEqual(helm(v, command=("lint", "--strict")).returncode, 0)
        self.assertEqual(helm(EXAMPLE, command=("lint", "--strict")).returncode, 0)

    def test_nothing_is_reachable_but_the_front(self):
        config = json.loads(self.docs["ConfigMap"]["data"]["zot.json"])
        self.assertEqual((config["http"]["address"], config["http"]["port"]), ("127.0.0.1", "5000"))
        self.assertNotIn("ports", self.zot)
        self.assertNotIn("extensions", config)
        service = self.docs["Service"]["spec"]
        self.assertEqual((service["type"], service["externalTrafficPolicy"], service["ports"]),
                         ("LoadBalancer", "Local", [{"name": "https", "port": 443, "targetPort": "https"}]))
        self.assertIn({"name": "https", "containerPort": 8443}, self.front["ports"])
        policy = self.docs["CiliumNetworkPolicy"]["spec"]
        # A network policy elsewhere may count on this label (README).
        labels = self.docs["Deployment"]["spec"]["template"]["metadata"]["labels"]
        self.assertEqual(labels, {"app": "proxcloud-registry"})
        self.assertEqual((service["selector"], policy["endpointSelector"]), (labels, {"matchLabels": labels}))
        self.assertEqual(policy["ingress"], [{"fromEntities": ["all"], "toPorts": [{"ports": [{"port": "8443", "protocol": "TCP"}]}]}])

    def test_the_pod_reaches_names_and_the_portal(self):
        for url, to in {
            "https://portal.example.invalid": {"toFQDNs": [{"matchName": "portal.example.invalid"}], "port": "443"},
            "https://portal.example.invalid:65535": {"toFQDNs": [{"matchName": "portal.example.invalid"}], "port": "65535"},
            "https://portal.example.invalid:8443": {"toFQDNs": [{"matchName": "portal.example.invalid"}], "port": "8443"},
            "https://192.0.2.9:4443": {"toCIDR": ["192.0.2.9/32"], "port": "4443"},
        }.items():
            with self.subTest(url):
                dns, portal = render(portalURL=url)["CiliumNetworkPolicy"]["spec"]["egress"]
                self.assertEqual(dns["toPorts"][0]["ports"], [{"port": "53", "protocol": "ANY"}])
                port = to.pop("port")
                self.assertEqual(portal, {**to, "toPorts": [{"ports": [{"port": port, "protocol": "TCP"}]}]})

    def test_zot_takes_the_portals_passes_only(self):
        bearer = json.loads(self.docs["ConfigMap"]["data"]["zot.json"])["http"]["auth"]
        self.assertEqual(bearer, {"bearer": {"realm": "https://registry.example.invalid/token", "service": "registry.example.invalid",
                                             "issuer": "proxcloud", "cert": "/etc/registry/pass.pub"}})
        self.assertEqual(self.docs["ConfigMap"]["data"]["pass.pub"], EXAMPLE["passPublicKey"])

    def test_storage_and_clean_up(self):
        storage = json.loads(self.docs["ConfigMap"]["data"]["zot.json"])["storage"]
        self.assertEqual(storage, {
            "rootDirectory": "/var/lib/registry", "dedupe": False, "commit": True, "gc": True, "gcDelay": "3600s", "gcInterval": "900s",
            "gcMaxSchedulerDelay": "1s", "retention": {"delay": "604800s", "policies": [{"repositories": ["**"], "deleteUntagged": True}]}})

    def test_delays_below_the_promise_need_the_test_switch(self):
        for key, lowest in {"uploadDelaySeconds": 3600, "untaggedDelaySeconds": 604800}.items():
            with self.subTest(key):
                render(**{f"cleanup__{key}": lowest})
                for off in ({}, {"cleanup__testDelays": False}):
                    result = helm(values(**{f"cleanup__{key}": lowest - 1}, **off))
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(f"/cleanup/{key}", result.stderr)
                render(**{f"cleanup__{key}": 60}, cleanup__testDelays=True)

    def test_the_volume_is_its_own_and_has_a_speed_limit(self):
        self.assertEqual((DEFAULTS["storage"]["diskMBps"], DEFAULTS["storage"]["diskIOPS"]), (0, 0))  # none: values.yaml
        docs = render(storage__sizeGiB=250, storage__diskMBps=80, storage__diskIOPS=700)
        cls = docs["StorageClass"]
        self.assertEqual((cls["metadata"], cls["provisioner"], cls["allowVolumeExpansion"], cls["reclaimPolicy"], cls["volumeBindingMode"]),
                         ({"name": "std-registry"}, "csi.proxmox.sinextra.dev", True, "Delete", "WaitForFirstConsumer"))
        self.assertEqual(cls["parameters"], {"csi.storage.k8s.io/fstype": "ext4", "storage": "local-lvm", "diskMBps": "80", "diskIOPS": "700"})
        claim = docs["PersistentVolumeClaim"]
        self.assertEqual(claim["spec"], {"storageClassName": "std-registry", "accessModes": ["ReadWriteOncePod"],
                                         "resources": {"requests": {"storage": "250Gi"}}})
        self.assertEqual(claim["metadata"]["annotations"], {"helm.sh/resource-policy": "keep",
                                                            "argocd.argoproj.io/sync-options": "Prune=false,Delete=false"})
        self.assertIn({"name": "data", "persistentVolumeClaim": {"claimName": claim["metadata"]["name"]}}, self.pod["volumes"])
        # Zot writes it, the front only counts.
        mounts = {c["name"]: next(m for m in c["volumeMounts"] if m["name"] == "data") for c in (self.zot, self.front)}
        self.assertEqual((mounts["zot"].get("readOnly", False), mounts["front"]["readOnly"]), (False, True))

    def test_the_pod(self):
        spec = self.docs["Deployment"]["spec"]
        self.assertEqual((spec["replicas"], spec["strategy"]), (1, {"type": "Recreate"}))
        self.assertEqual(self.pod["nodeSelector"], {"node-restriction.kubernetes.io/proxcloud-node-group": "system"})
        self.assertEqual(spec["template"]["metadata"]["annotations"]["cluster-autoscaler.kubernetes.io/safe-to-evict"], "false")
        self.assertIs(self.pod["automountServiceAccountToken"], False)
        # The links of Service "registry" would be variables REGISTRY_*, among the front's own.
        self.assertIs(self.pod["enableServiceLinks"], False)
        self.assertEqual(self.pod["securityContext"], {"runAsNonRoot": True, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532,
                                                       "fsGroupChangePolicy": "OnRootMismatch", "seccompProfile": {"type": "RuntimeDefault"}})
        for c in (self.zot, self.front):
            self.assertEqual(c["securityContext"], {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True, "capabilities": {"drop": ["ALL"]}})
        # Zot starts before the front and stops after it.
        self.assertEqual((self.zot["restartPolicy"], self.zot["args"]), ("Always", ["serve", "/etc/registry/zot.json"]))
        # What the platform's Check counts for a component with a volume: 512 MiB.
        self.assertEqual(sum(int(c["resources"]["requests"]["memory"].removesuffix("Mi")) for c in (self.zot, self.front)), 512)

    def test_the_fronts_settings(self):
        def env(docs):
            return {e["name"]: e["value"] for e in docs["Deployment"]["spec"]["template"]["spec"]["containers"][0]["env"]}
        want = {"REGISTRY_HOST": "registry.example.invalid", "REGISTRY_PORTAL_URL": "https://portal.example.invalid",
                "REGISTRY_UPSTREAM": "http://127.0.0.1:5000", "REGISTRY_DATA_DIR": "/var/lib/registry",
                "REGISTRY_PUBLIC_KEY_FILE": "/etc/registry/pass.pub", "REGISTRY_TLS_DIR": "/etc/registry-tls", "REGISTRY_UPLOADS_PER_PROJECT": "8"}
        self.assertEqual((self.front["args"], env(self.docs)), (["registry-front"], want))
        docs = render(portalCA=CA, uploadsPerProject=3)
        self.assertEqual(env(docs), {**want, "REGISTRY_UPLOADS_PER_PROJECT": "3", "SSL_CERT_FILE": "/etc/registry/portal-ca.crt"})
        self.assertEqual(docs["ConfigMap"]["data"]["portal-ca.crt"], CA)

    def test_what_a_container_reads_at_its_start_replaces_the_pod(self):
        def template(**changes):
            return render(**changes)["Deployment"]["spec"]["template"]
        key = EXAMPLE["passPublicKey"].replace("MCow", "MCox")
        for changes in ({"passPublicKey": key}, {"portalCA": CA.replace("QUJD", "QUJE")}, {"cleanup__uploadDelaySeconds": 7200}):
            with self.subTest(changes):
                self.assertNotEqual(template(**{"portalCA": CA, **changes}), template(portalCA=CA))
        self.assertEqual(template(storage__sizeGiB=500), template())  # a larger volume does not restart the registry

    def test_certificate(self):
        self.assertEqual((DEFAULTS["tls"]["mode"], DEFAULTS["tls"]["acmeServer"]),
                         ("acme-dns-cloudflare", "https://acme-v02.api.letsencrypt.org/directory"))
        acme = self.docs["Issuer"]["spec"]["acme"]
        self.assertEqual((acme["server"], acme["email"]), (DEFAULTS["tls"]["acmeServer"], "ops@example.invalid"))
        self.assertEqual(acme["solvers"], [{"dns01": {"cloudflare": {"apiTokenSecretRef": {"name": "registry-acme-cloudflare", "key": "api-token"}}}}])
        cert = self.docs["Certificate"]["spec"]
        self.assertEqual((cert["dnsNames"], cert["issuerRef"]["name"]), (["registry.example.invalid"], self.docs["Issuer"]["metadata"]["name"]))
        self.assertEqual((cert["duration"], cert["renewBefore"]), ("2160h", "720h"))  # renewed 30 days before its end
        # Uploaded: the platform writes the Secret, so nothing of cert-manager may.
        self.assertEqual({"Issuer", "Certificate", "Secret"} & set(render(tls__mode="upload")), set())

    def test_the_pod_serves_the_secret_that_is_named(self):
        for mode in ("acme-dns-cloudflare", "upload"):
            for name in ("site-cert", "1234", "true", "null"):  # names of Secrets, and numbers and words of YAML
                with self.subTest(mode=mode, name=name):
                    docs = render(tls__mode=mode, tls__secretName=name)
                    self.assertIn({"name": "tls", "secret": {"secretName": name, "defaultMode": 0o440}},
                                  docs["Deployment"]["spec"]["template"]["spec"]["volumes"])
                    self.assertEqual(docs["Certificate"]["spec"]["secretName"] if "Certificate" in docs else name, name)

    def test_the_publish_job_takes_only_a_chart_whose_own_images_have_a_digest(self):
        """The publish step of helm.yml with the real Helm, on a copy of the chart with other images in values.yaml."""
        flow = yaml.safe_load((ROOT / ".github/workflows/helm.yml").read_text())
        step = flow["jobs"]["publish-registry-chart"]["steps"][-1]["run"]
        good = {"front": "registry.invalid/front:v1@sha256:" + "0a" * 32, "zot": "registry.invalid/zot@sha256:" + "0b" * 32}
        bad = ("registry.invalid/x:v1", "registry.invalid/x:v1@pending", "registry.invalid/x:v1@sha256:deadbeef", '""')
        for images in (good, *({**good, name: ref} for name in good for ref in bad)):
            with self.subTest(images=images), tempfile.TemporaryDirectory() as tmp:
                chart = Path(tmp, flow["env"]["REGISTRY_CHART_DIR"])
                shutil.copytree(CHART, chart)
                values = (chart / "values.yaml").read_text()
                for name, ref in images.items():
                    values, found = re.subn(rf"(?m)^  {name}: .*$", f"  {name}: {ref}", values)
                    self.assertEqual(found, 1)
                (chart / "values.yaml").write_text(values)
                Path(tmp, ".github/scripts").mkdir(parents=True)
                Path(tmp, ".github/scripts/publish_chart.sh").write_text('ls "$2" && echo published\n')
                version = yaml.safe_load((chart / "Chart.yaml").read_text())["version"]
                result = subprocess.run(["bash", "-c", step.replace("/tmp/pkg", f"{tmp}/pkg")], cwd=tmp, text=True, capture_output=True, env={
                    **os.environ, **flow["env"], "OCI_REPO": "oci://registry.invalid/charts", "GITHUB_REF_NAME": f"proxcloud-registry-v{version}"})
                self.assertEqual((result.returncode == 0, "published" in result.stdout), (images == good,) * 2, result.stderr)
                if images != good:
                    self.assertIn("/images/", result.stdout + result.stderr)

    def test_refused(self):
        private = EXAMPLE["passPublicKey"].replace("PUBLIC", "PRIVATE")
        for path, bad in {
            "host": ("", "registry", "Registry.example.invalid", "*.example.invalid", "192.0.2.1", 'a.b"c', "https://registry.example.invalid"),
            "address": ("", "0.0.0.0", "192.0.2.256", "192.0.2.0/24", "2001:db8::1"),
            "portalURL": ("", "http://portal.example.invalid", "https://portal.example.invalid/", "https://portal.example.invalid/api",
                          "https://user:secret@portal.example.invalid", "https://[2001:db8::1]", "https://portal.example.invalid:65536"),
            "portalCA": ("text", private, CA + private),
            "passPublicKey": ("", "text", private, EXAMPLE["passPublicKey"] + private),
            "images__front": ("", "registry.invalid/front:dev@pending", "registry.invalid/front:latest"),
            "images__zot": ("", "registry.invalid/zot:v2"),
            "tls__mode": ("internal", ""),
            "tls__acmeEmail": ("", "ops"),
            "tls__acmeServer": ("", "http://acme.example.invalid"),
            "storage__proxmoxStorage": ("", "a b"),
            "storage__sizeGiB": (0, -1, "10"),
            "storage__diskMBps": (0,),
            "storage__diskIOPS": (0,),
            "uploadsPerProject": (0, None),  # None takes the default away
            "unknown": (1,),
        }.items():
            for value in bad:
                with self.subTest(path=path, value=value):
                    result = helm(values(**{path: value}))
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(path.split("__")[-1], result.stderr)
        for namespace in ("default", "services-gateway"):
            result = helm(EXAMPLE, namespace=namespace)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("namespace registry", result.stderr)


if __name__ == "__main__":
    unittest.main()
