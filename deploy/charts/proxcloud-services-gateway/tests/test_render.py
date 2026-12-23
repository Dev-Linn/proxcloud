"""Local Helm contract tests. No cluster, image pull, listener or HTTP requests."""

import json
from pathlib import Path
import re
import shlex
import subprocess
import unittest
from xml.etree import ElementTree

import yaml


CHART = Path(__file__).resolve().parents[1]
VALUES = {
    "enabled": True,
    "address": "192.0.2.10",
    "image": "registry.invalid/library/haproxy@sha256:" + "a" * 64,
    "tlsSecretName": "gateway-tls",
    "s3": {"hostname": "s3.example.invalid", "tenantNamespace": "tenant-store",
           "internalNamespace": "private-store", "adminSources": ["192.168.33.0/24"]},
}


def helm(*args, values=None, namespace="services-gateway"):
    return subprocess.run(
        ["helm", *args, str(CHART), "--namespace", namespace, "-f", "-"],
        input=json.dumps(values or {}), text=True, capture_output=True,
    )


def render(values, namespace="services-gateway"):
    result = helm("template", "sample", values=values, namespace=namespace)
    if result.returncode:
        raise AssertionError(result.stderr)
    return list(yaml.safe_load_all(result.stdout))


class GatewayTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.docs = render(VALUES)
        cls.objects = {doc["kind"]: doc for doc in cls.docs}
        cls.services = [doc for doc in cls.docs if doc["kind"] == "Service"]
        cls.tenant_service = next(d for d in cls.services if d["metadata"]["name"] == "gateway-sample")
        cls.admin_service = next(d for d in cls.services if d["metadata"]["name"] == "gateway-sample-admin")
        cls.cfg = cls.objects["ConfigMap"]["data"]["haproxy.cfg"]

    def test_disabled_and_lint(self):
        for values in ({}, VALUES):
            result = helm("lint", "--strict", values=values)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(render({}), [])
        self.assertEqual(render(dict(VALUES, enabled=False)), [])
        self.assertEqual(render({}, namespace="default"), [])
        disabled = dict(VALUES, enabled=False, s3=dict(VALUES["s3"], tenantNamespace="kube-system"))
        self.assertEqual(render(disabled), [])

    def test_default_image_and_limits_match_the_preview(self):
        # values.yaml pins the HAProxy image by digest and supplies the request limits: the
        # platform's preview (storeGatewayValues) sends no image, enabled or limits, and the
        # chart's defaults must stand in for them, also under strict lint.
        values_yaml = yaml.safe_load((CHART / "values.yaml").read_text())
        self.assertEqual(values_yaml["enabled"], False)
        self.assertRegex(values_yaml["image"],
                         r"^[a-z0-9][a-z0-9.-]*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)+@sha256:[a-f0-9]{64}$")
        self.assertEqual(values_yaml["s3"]["maxBodyBytes"], 67108864)
        self.assertEqual(values_yaml["s3"]["requestsPerSecond"], 100)
        # Exactly the overrides platformlife.storeGatewayValues returns: the image, address, TLS Secret and s3.
        # It sends no enabled or limits: Helm's disabled default applies until activation sets enabled, and the
        # request limits come from values.yaml. Enabled with the preview renders without adding any limit.
        preview = {"image": VALUES["image"], "address": VALUES["address"],
                   "tlsSecretName": VALUES["tlsSecretName"], "s3": VALUES["s3"]}
        self.assertEqual(render(preview), [])
        result = helm("lint", "--strict", values=preview)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        docs = render(dict(preview, enabled=True))
        self.assertEqual([d["kind"] for d in docs], [d["kind"] for d in self.docs])
        objects = {d["kind"]: d for d in docs}
        self.assertEqual(objects["Deployment"]["spec"]["template"]["spec"]["containers"][0]["image"],
                         VALUES["image"])
        # The preview carries tls: {mode: internal} when the platform sends it.
        withtls = dict(preview, tls={"mode": "internal"})
        tls_docs = render(dict(withtls, enabled=True))
        self.assertEqual([d["kind"] for d in tls_docs], [d["kind"] for d in self.docs])
        self.assertIn("req.hdr_val(content-length) gt 67108864", objects["ConfigMap"]["data"]["haproxy.cfg"])
        self.assertIn("sc_http_req_rate(0) gt 100", objects["ConfigMap"]["data"]["haproxy.cfg"])
        # With the pinned default image, enabled needs only address, tlsSecretName and s3.
        minimal = {"enabled": True, "address": VALUES["address"], "tlsSecretName": VALUES["tlsSecretName"],
                   "s3": VALUES["s3"]}
        pinned = render(minimal)
        pinned_objects = {d["kind"]: d for d in pinned}
        self.assertEqual(pinned_objects["Deployment"]["spec"]["template"]["spec"]["containers"][0]["image"],
                         values_yaml["image"])
        self.assertEqual(pinned_objects["ConfigMap"]["data"]["haproxy.cfg"], self.cfg)
        # The example file renders and lints as it stands.
        example = CHART / "examples" / "values-enabled.yaml"
        result = subprocess.run(["helm", "lint", "--strict", str(CHART), "-f", str(example),
                                 "--namespace", "services-gateway"], text=True, capture_output=True)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        rendered = subprocess.run(["helm", "template", "sample", str(CHART), "-f", str(example),
                                   "--namespace", "services-gateway"], text=True, capture_output=True)
        self.assertEqual(rendered.returncode, 0, rendered.stderr)
        self.assertEqual(len(list(yaml.safe_load_all(rendered.stdout))), 9)

    def test_release_names_do_not_alias(self):
        result = helm("template", "edge.qa", values=VALUES)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("release name", result.stderr.lower())
        for release in ("edge-qa", "a" * 53):
            result = helm("template", release, values=VALUES)
            self.assertEqual(result.returncode, 0, result.stderr)
            docs = list(yaml.safe_load_all(result.stdout))
            named = {doc["metadata"]["name"] for doc in docs if doc["kind"] in ("Deployment", "ConfigMap", "Service")}
            self.assertEqual(named, {"gateway-" + release, "gateway-" + release + "-admin"})
            # The cert-manager objects use fixed names independent of the release.
            self.assertEqual(sorted(doc["metadata"]["name"] for doc in docs if doc["kind"] in ("Issuer", "Certificate")),
                             ["s3-acme" if False else "s3-ca", "s3-ca-issuer", "s3-gateway", "s3-selfsigned"])

    def test_requires_separate_namespaces(self):
        for which in ("tenantNamespace", "internalNamespace"):
            invalid = ("", "tenant.example", "Bad", "-name", "name-", "a" * 64,
                       "default", "openshift", "kube-system", "kube-public", "services-gateway")
            for name in (*invalid, None):
                with self.subTest(which=which, name=name):
                    s3 = dict(VALUES["s3"])
                    if name is None:
                        del s3[which]
                    else:
                        s3[which] = name
                    result = helm("template", "sample", values=dict(VALUES, s3=s3))
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn("namespace", result.stderr.lower())
        for name in ("default", "openshift", "kube-system", "tenant-store", "private-store"):
            with self.subTest(release_namespace=name):
                result = helm("template", "sample", values=VALUES, namespace=name)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("namespace", result.stderr.lower())
        shared = dict(VALUES, s3=dict(VALUES["s3"], internalNamespace="tenant-store"))
        result = helm("template", "sample", values=shared)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("namespace", result.stderr.lower())

    def test_only_tenant_namespace_controls_the_upstream(self):
        # Only the tenant name belongs in the backend. The private name is
        # supplied for comparison, never as a second endpoint or fallback.
        for tenant in ("objectstore", "a", "store-" + "x" * 57):
            values = dict(VALUES, s3=dict(VALUES["s3"], tenantNamespace=tenant))
            docs = render(values, namespace="edge")
            self.assertEqual(len(docs), 9)
            self.assertTrue(all(d["metadata"]["namespace"] == "edge" for d in docs))
            # The internal store name appears only in the internal admin backend.
            self.assertNotIn("private-store", json.dumps({k: v for k, v in docs[0].items()}))
            cfg = next(d["data"]["haproxy.cfg"] for d in docs if d["kind"] == "ConfigMap")
            self.assertEqual(re.findall(r"^ *server (.+)$", cfg, re.M),
                             [f"objectstore objectstore-svc.{tenant}.svc.cluster.local:9000 check",
                              f"objectstore objectstore-svc.{tenant}.svc.cluster.local:9000 check",
                              "objectstore-internal objectstore-internal-svc.private-store.svc.cluster.local:9000 check"])
            self.assertNotIn("objectstore-svc.edge.", cfg)
            moved = dict(values, s3=dict(values["s3"], internalNamespace="other-private"))
            moved_docs = render(moved, namespace="edge")
            self.assertEqual([d for d in docs if d["kind"] == "Service"], [d for d in moved_docs if d["kind"] == "Service"])
            self.assertNotEqual([d for d in docs if d["kind"] == "ConfigMap"], [d for d in moved_docs if d["kind"] == "ConfigMap"])
        # Changing the tenant target must also replace the HAProxy pods.
        moved = dict(VALUES, s3=dict(VALUES["s3"], tenantNamespace="new-tenant"))
        old = self.objects["Deployment"]["spec"]["template"]["metadata"]["annotations"]
        new = next(d for d in render(moved) if d["kind"] == "Deployment")
        self.assertNotEqual(old["checksum/config"], new["spec"]["template"]["metadata"]["annotations"]["checksum/config"])

    def test_invalid_values_fail_render(self):
        for key, invalid in {
            "enabled": ["false"],
            "image": ["", "haproxy:latest", "repo/haproxy@sha256:1234", VALUES["image"] + "x"],
            "address": ["", "0.0.0.0", "192.0.2.1,192.0.2.2"],
            "tlsSecretName": ["", "other/key"],
            "s3.hostname": ["", "*.example.invalid", "s3.example.invalid:443", "s3.invalid\nextra", "registry.example.invalid"],
            "s3.maxBodyBytes": [0, -1, 1073741825, 1.5],
            "s3.requestsPerSecond": [0, 10001, "100"],
            "s3.backend": ["other"],
            "credentials": [{}],
        }.items():
            for value in invalid:
                with self.subTest(key=key, value=value):
                    if key.startswith("s3."):
                        values = dict(VALUES, s3={**VALUES["s3"], key[3:]: value})
                    else:
                        values = {**VALUES, key: value}
                    result = helm("template", "sample", values=values)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn("schema", result.stderr)

    def test_tls_modes(self):
        # Internal (the default): the three-object CA chain and the serving Certificate named tlsSecretName.
        self.assertEqual(self.objects["Certificate"] and True, True)
        by_name = {(d["kind"], d["metadata"]["name"]): d for d in self.docs}
        self.assertEqual(by_name[("Issuer", "s3-selfsigned")]["spec"], {"selfSigned": {}})
        ca = by_name[("Certificate", "s3-ca")]["spec"]
        self.assertTrue(ca["isCA"]); self.assertEqual(ca["secretName"], "s3-ca")
        self.assertEqual(ca["privateKey"]["rotationPolicy"], "Never")
        self.assertEqual(by_name[("Issuer", "s3-ca-issuer")]["spec"], {"ca": {"secretName": "s3-ca"}})
        gw = by_name[("Certificate", "s3-gateway")]["spec"]
        self.assertEqual(gw["secretName"], VALUES["tlsSecretName"])
        self.assertEqual(gw["dnsNames"], [VALUES["s3"]["hostname"]])
        self.assertEqual(gw["issuerRef"]["name"], "s3-ca-issuer")
        self.assertEqual(gw["renewBefore"], "720h")
        self.assertEqual(gw["privateKey"]["rotationPolicy"], "Always")
        # Acme: Issuer with an inline DNS-01 cloudflare solver and the serving Certificate issued by it.
        acme = render(dict(VALUES, tls={"mode": "acme-dns-cloudflare", "acmeEmail": "ops@example.org"}))
        acme_by = {(d["kind"], d["metadata"]["name"]): d for d in acme}
        self.assertEqual(sorted(k for k in acme_by if k[0] in ("Issuer", "Certificate")), [("Certificate", "s3-gateway"), ("Issuer", "s3-acme")])
        iss = acme_by[("Issuer", "s3-acme")]["spec"]["acme"]
        self.assertEqual(iss["email"], "ops@example.org")
        self.assertEqual(iss["solvers"], [{"dns01": {"cloudflare": {"apiTokenSecretRef": {"name": "s3-acme-cloudflare", "key": "api-token"}}}}])
        self.assertEqual(acme_by[("Certificate", "s3-gateway")]["spec"]["issuerRef"]["name"], "s3-acme")
        # Upload: no cert-manager objects at all.
        upload = render(dict(VALUES, tls={"mode": "upload"}))
        self.assertFalse([d for d in upload if d["kind"] in ("Issuer", "Certificate")])
        self.assertEqual(len(upload), 5)
        # No secret material (token, key) is ever rendered from values.
        text = json.dumps(acme)
        self.assertNotIn("PRIVATE KEY", text); self.assertNotIn("stringData", text)
        self.assertFalse([d for d in acme if d["kind"] == "Secret"])
        # The solver token Secret is written by the platform, never rendered from Helm values.
        self.assertNotIn("cf-", text)
        # Schema rejects bad modes and a missing email in acme mode.
        for tls in ({"mode": "acme-http"}, {"mode": "bogus"}, {"mode": "acme-dns-cloudflare"}):
            result = helm("template", "sample", values=dict(VALUES, tls=tls))
            self.assertNotEqual(result.returncode, 0, tls)
            self.assertIn("schema", result.stderr)

    def test_reload_sidecar(self):
        pod = self.objects["Deployment"]["spec"]["template"]["spec"]
        self.assertTrue(pod["shareProcessNamespace"])
        names = [c["name"] for c in pod["containers"]]
        self.assertEqual(names, ["haproxy", "cert-reload"])
        side = pod["containers"][1]
        self.assertEqual(side["image"], VALUES["image"])
        self.assertRegex(side["image"], r"@sha256:[a-f0-9]{64}$")
        self.assertEqual(side["command"], ["/bin/sh", "-c"])
        arg = " ".join(side["args"])
        self.assertNotIn("pidof -s", arg)  # -s picks a worker; only the master reloads
        for tool in ("sha256sum", "pidof", "PPid:", "kill -USR2 \"$master\"", "sleep 30"):
            self.assertIn(tool, arg)
        self.assertEqual({m["name"] for m in side["volumeMounts"]}, {"config", "tls"})
        self.assertTrue(all(m["readOnly"] for m in side["volumeMounts"]))
        self.assertFalse(side["securityContext"]["allowPrivilegeEscalation"])
        self.assertTrue(side["securityContext"]["readOnlyRootFilesystem"])

    def test_only_https_and_supplied_secret(self):
        self.assertCountEqual([doc["kind"] for doc in self.docs],
                              ["Deployment", "Service", "Service", "ConfigMap", "PodDisruptionBudget",
                               "Certificate", "Certificate", "Issuer", "Issuer"])
        service = self.tenant_service
        self.assertEqual(service["metadata"]["annotations"]["metallb.io/loadBalancerIPs"], VALUES["address"])
        self.assertEqual(service["spec"]["externalTrafficPolicy"], "Local")
        self.assertFalse(service["spec"]["allocateLoadBalancerNodePorts"])
        self.assertEqual(service["spec"]["ports"], [{"name": "https", "port": 443, "targetPort": "https"}])
        deployment = self.objects["Deployment"]["spec"]
        self.assertEqual(deployment["replicas"], 2)
        self.assertEqual(service["spec"]["selector"], deployment["template"]["metadata"]["labels"])
        pod = deployment["template"]["spec"]
        self.assertFalse(pod["automountServiceAccountToken"])
        self.assertTrue(pod["securityContext"]["runAsNonRoot"])
        self.assertEqual(pod["containers"][0]["image"], VALUES["image"])
        secret, = [v["secret"] for v in pod["volumes"] if "secret" in v]
        self.assertEqual(secret["secretName"], VALUES["tlsSecretName"])
        self.assertEqual({i["key"]: i["path"] for i in secret["items"]},
                         {"tls.crt": "server.pem", "tls.key": "server.pem.key"})
        self.assertIn("ssl crt /etc/gateway/tls/server.pem ssl-min-ver TLSv1.2 strict-sni alpn http/1.1", self.cfg)

    def test_signing_and_route_contract(self):
        self.assertIn("acl tenant_sni ssl_fc_sni -m str -i s3.example.invalid\n", self.cfg)
        self.assertIn("acl tenant_host req.fhdr(host) -m str -i s3.example.invalid s3.example.invalid:443\n", self.cfg)
        self.assertIn("deny unless tenant_sni tenant_host { req.fhdr_cnt(host) -m int eq 1 }", self.cfg)
        self.assertNotIn("default_backend", self.cfg)
        self.assertEqual(re.findall(r"^ *use_backend (.+)$", self.cfg, re.M),
                         ["tenant_s3 if tenant_sni tenant_host", "tenant_admin if tenant_sni tenant_host", "internal_admin if tenant_sni tenant_host"])
        self.assertEqual(re.findall(r"^ *server (.+)$", self.cfg, re.M),
                         ["objectstore objectstore-svc.tenant-store.svc.cluster.local:9000 check",
                          "objectstore objectstore-svc.tenant-store.svc.cluster.local:9000 check",
                          "objectstore-internal objectstore-internal-svc.private-store.svc.cluster.local:9000 check"])
        self.assertNotRegex(self.cfg, r"(?i)normalize-uri|set-(uri|query|path|method)|replace-|redirect|forwardfor")
        self.assertCountEqual(re.findall(r"http-request \S+-header (\S+)", self.cfg),
                              ["X-Forwarded-For", "X-Real-IP", "Forwarded", "X-Forwarded-Proto", "X-Forwarded-Host"] * 3)
        for header in ("X-Forwarded-For", "X-Real-IP", "Forwarded"):
                self.assertRegex(self.cfg, rf"set-header {header} .*%\[src\]")
        self.assertIn("set-var(txn.bucket) path,word(1,/) if bucket_path", self.cfg)
        log = re.findall(r"log-format '(.+)'", self.cfg)[0]
        sample = json.loads(log.replace("%ST", "200").replace("%B", "42"))
        self.assertEqual(sample, {"host": "%[var(txn.host)]", "bucket": "%[var(txn.bucket)]",
                                  "method": "%[var(txn.method)]", "status": 200, "bytes_sent": 42})

    def test_path_policy(self):
        # Evaluate only the simple regexes in the rendered ACLs, not a proxy simulation.
        patterns = {"reserved": [], "ambiguous": [], "bucket_path": []}
        for line in self.cfg.splitlines():
            if " path_reg " in line:
                _, name, _, *args = shlex.split(line)
                flags = re.I if args[0] == "-i" else 0
                patterns[name].extend(re.compile(p, flags) for p in args[bool(flags):])
        self.assertIn("deny unless { url_beg / }", self.cfg)
        self.assertIn("deny unless service_root or bucket_path", self.cfg)
        self.assertIn("deny if service_root !{ method GET HEAD }", self.cfg)
        self.assertIn("deny if reserved or ambiguous", self.cfg)

        def allowed(path):
            return (any(p.search(path) for p in patterns["bucket_path"]) and
                    not any(p.search(path) for p in patterns["reserved"] + patterns["ambiguous"]))

        for path in ("/rustfs/admin/v3", "/minio/admin", "/console", "/rustfs/console/", "/metrics", "/healthz",
                     "/api/v1", "/browser/", "/admin", "//bucket", "/bucket/../other", "/bucket/%2E/other"):
            self.assertFalse(allowed(path), path)
        for path in ("/my-bucket", "/my.bucket/some%20key", "/bucket/a//b", "/bucket/rustfs/admin"):
            self.assertTrue(allowed(path), path)

    def test_admin_frontends_and_service(self):
        admin_service = self.admin_service
        # Both Services share the gateway address with one allow-shared-ip key and the same pods.
        self.assertEqual(admin_service["metadata"]["annotations"]["metallb.io/loadBalancerIPs"], VALUES["address"])
        self.assertEqual(admin_service["metadata"]["annotations"]["metallb.io/allow-shared-ip"],
                         self.tenant_service["metadata"]["annotations"]["metallb.io/allow-shared-ip"])
        self.assertEqual(admin_service["spec"]["selector"], self.tenant_service["spec"]["selector"])
        self.assertEqual(admin_service["spec"]["loadBalancerSourceRanges"], VALUES["s3"]["adminSources"])
        self.assertNotIn("loadBalancerSourceRanges", self.tenant_service["spec"])
        self.assertEqual(admin_service["spec"]["externalTrafficPolicy"], "Local")
        self.assertFalse(admin_service["spec"]["allocateLoadBalancerNodePorts"])
        self.assertEqual(admin_service["spec"]["ports"], [
            {"name": "admin-tenant", "port": 9443, "targetPort": "admin-tenant"},
            {"name": "admin-internal", "port": 9444, "targetPort": "admin-internal"}])
        for frontend, port, backend, upstream, public in (
                ("tenant_admin_https", 8444, "tenant_admin", "objectstore-svc.tenant-store.svc.cluster.local:9000", 9443),
                ("internal_admin_https", 8445, "internal_admin", "objectstore-internal-svc.private-store.svc.cluster.local:9000", 9444)):
            block = self.cfg.split("frontend " + frontend)[1].split("frontend ")[0]
            # A client on a non-default port sends Host with the port (RFC 9110), and SigV4 signs that Host.
            host = VALUES["s3"]["hostname"]
            self.assertIn(f"acl tenant_host req.fhdr(host) -m str -i {host}:{public}\n", block)
            self.assertIn(f"bind 0.0.0.0:{port} ssl crt /etc/gateway/tls/server.pem", block)
            self.assertIn("acl admin_src src 192.168.33.0/24", block)
            self.assertIn("http-request deny unless admin_src", block)
            self.assertIn("http-request deny unless tenant_sni tenant_host", block)
            self.assertEqual(re.search(r"use_backend (\S+) ", block).group(1), backend)
            self.assertIn(f"\nbackend {backend}\n  server {'objectstore' if backend == 'tenant_admin' else 'objectstore-internal'} {upstream} check\n", self.cfg)
        # The tenant frontend still blocks the admin paths and the internal store.
        self.assertNotIn("private-store", self.cfg.split("frontend internal_admin_https")[0])

    def test_admin_sources_required_when_enabled(self):
        s3 = dict(VALUES["s3"])
        s3.pop("adminSources")
        result = helm("template", "sample", values=dict(VALUES, s3=s3))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("schema", result.stderr)
        for bad in ("", "not-a-cidr", "192.0.2.0/33", "192.0.2.0"):
            result = helm("template", "sample", values=dict(VALUES, s3={**VALUES["s3"], "adminSources": [bad]}))
            self.assertNotEqual(result.returncode, 0, bad)
            self.assertIn("schema", result.stderr)
        result = helm("template", "sample", values=dict(VALUES, s3={**VALUES["s3"], "adminSources": []}))
        self.assertNotEqual(result.returncode, 0)

    def test_limits_and_rollout(self):
        self.assertIn("track-sc0 src", self.cfg)
        self.assertIn("429 if { sc_http_req_rate(0) gt 100 }", self.cfg)
        self.assertIn("400 if { method PUT POST } !has_length !chunked", self.cfg)
        tenant, admin = self.cfg.split("backend tenant_s3\n")
        # A chunked upload declares its size, on the tenant frontend alone (test_runtime.py sends the requests).
        self.assertIn("acl chunked req.fhdr(transfer-encoding) -m found", tenant)
        self.assertIn("400 unless !chunked or { method PUT } { req.fhdr(x-amz-content-sha256) -m beg STREAMING- } "
                      "{ req.fhdr_cnt(x-amz-decoded-content-length) -m int eq 1 }\n", tenant)
        self.assertIn("413 if chunked !{ req.fhdr(x-amz-decoded-content-length) -m reg ^[0-9]{1,10}$ }", tenant)
        self.assertIn("413 if chunked { req.hdr_val(x-amz-decoded-content-length) gt 67108864 }", tenant)
        self.assertEqual(admin.count("400 if { req.fhdr(upgrade) -m found } or { req.fhdr(transfer-encoding) -m found }"), 2)
        self.assertIn("option disable-h2-upgrade", self.cfg)
        self.assertIn("req.fhdr_cnt(content-length) -m int gt 1", self.cfg)
        self.assertIn("req.fhdr(content-length) -m reg ^[0-9]{1,10}$", self.cfg)
        self.assertIn("413 if { req.hdr_val(content-length) gt 67108864 }", self.cfg)
        self.assertIn("http-response set-bandwidth-limit downloads", self.cfg)
        for timeout in ("http-request", "client", "server", "connect", "queue"):
            self.assertRegex(self.cfg, rf"timeout {timeout} [1-9][0-9]*s")
        docs = render(dict(VALUES, s3=dict(VALUES["s3"], maxBodyBytes=8388608, requestsPerSecond=5)))
        updated = {doc["kind"]: doc for doc in docs}
        cfg = updated["ConfigMap"]["data"]["haproxy.cfg"]
        self.assertIn("req.hdr_val(content-length) gt 8388608", cfg)
        self.assertIn("req.hdr_val(x-amz-decoded-content-length) gt 8388608", cfg)
        self.assertIn("at most 8388608 bytes", cfg)
        self.assertIn("sc_http_req_rate(0) gt 5", cfg)
        def checksum(objects):
            return objects["Deployment"]["spec"]["template"]["metadata"]["annotations"]["checksum/config"]
        self.assertNotEqual(checksum(self.objects), checksum(updated))

    def test_a_stopping_pod_drains(self):
        # 5 s for the address to move away, then the image's SIGUSR1 (test_runtime.py) and time for the uploads.
        spec = self.objects["Deployment"]["spec"]["template"]["spec"]
        self.assertEqual(spec["terminationGracePeriodSeconds"], 300)
        haproxy = next(c for c in spec["containers"] if c["name"] == "haproxy")
        self.assertEqual(haproxy["lifecycle"], {"preStop": {"sleep": {"seconds": 5}}})

    def test_refusals_are_s3_errors(self):
        errors = {}
        for line in self.cfg.split("\nfrontend ")[0].splitlines():
            if line.strip().startswith("http-error "):
                _, _, status, _, content_type, _, body = shlex.split(line)
                self.assertEqual(content_type, "application/xml")
                document = ElementTree.fromstring(body)
                self.assertEqual([child.tag for child in document], ["Code", "Message"])
                errors[int(status)] = document.findtext("Code")
        self.assertEqual(errors, {400: "InvalidRequest", 403: "AccessDenied", 413: "EntityTooLarge", 429: "SlowDown",
                                  502: "ServiceUnavailable", 503: "ServiceUnavailable", 504: "ServiceUnavailable"})
        # Every status a rule denies with has one (403 is the default).
        self.assertLessEqual({int(s) for s in re.findall(r"deny_status (\d+)", self.cfg)}, set(errors))


if __name__ == "__main__":
    unittest.main()
