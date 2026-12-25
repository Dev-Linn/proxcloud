#!/usr/bin/env python3
"""Production Docker Compose install (deploy/compose): contract tests, standard library only.

  python3 deploy/tests/test_compose_production.py

No container is started and no daemon is needed: the script runs with --dry-run, or against a fake
`docker` that records its calls. `helm` renders the chart templates the realm and seed files come from,
`docker compose config` checks the rendered model and `shellcheck` reads the script: all three are
required when CI is set, and skipped otherwise when absent.

After a change to the chart's realm or seed templates, regenerate the committed copies:

  UPDATE_COMPOSE_GENERATED=1 python3 deploy/tests/test_compose_production.py
"""
import json
import os
from pathlib import Path
import pty
import re
import shutil
import stat
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
CHART = ROOT / "deploy/charts/proxcloud"
COMPOSE = ROOT / "deploy/compose"
SCRIPT = "proxcloud-up.sh"
TLS_MODES = ("internal", "acme-http", "acme-dns-cloudflare")
SECRETS = ("PG_PASSWORD", "KEYCLOAK_DB_PASSWORD", "KC_ADMIN_PASSWORD", "SSO_CLIENT_SECRET", "ENCRYPTION_KEY")
# Opt-in features: the install flag, its .env key, and the API variable compose.yaml sets from it.
FEATURES = {
    "template-updates": ("TEMPLATE_UPDATES_VM_ENABLED", "PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED"),
    "scheduler": ("JOBS_SCHEDULER_ENABLED", "PROXCLOUD_JOBS_SCHEDULER_ENABLED"),
    "managed-services": ("PLATFORM_ENABLED", "PROXCLOUD_PLATFORM_ENABLED"),
}

# The chart values the Compose install stands for: two realms (customers in "clients", operators in
# "master"), per-organization SSO on, PKCE required, its own Keycloak with the login theme mounted.
# The console URLs stay placeholders that keycloak-config-cli substitutes from its environment at
# import (compose.yaml sets them).
CHART_VALUES = {
    "keycloakx": {"enabled": True},
    "keycloakConfigCli": {"enabled": True, "adminPassword": "render-only"},
    "auth": {
        "main": {"issuer": "https://id.invalid/realms/clients"},
        "admin": {"issuer": "https://id.invalid/realms/master"},
        "adminApi": {"issuer": "https://id.invalid/realms/master"},
        "sso": {"enabled": True, "clientSecret": "render-only"},
    },
    "api": {"selfUrls": {"ui": "$(env:PROXCLOUD_SELF_UI_BASE_URL)",
                         "admin": "$(env:PROXCLOUD_SELF_ADMIN_BASE_URL)"}},
}
# committed file -> (chart template, ConfigMap key)
GENERATED = {
    "keycloak-config/clients.json": ("templates/keycloak/config-cli.yaml", "clients.json"),
    "keycloak-config/master.json": ("templates/keycloak/config-cli.yaml", "master.json"),
    "seed/seed.sql": ("templates/api/seed-job.yaml", "seed.sql"),
}


def render_templates(values, templates, included=(), flags=()):
    """helm template output per template, from a copy of the chart without its subchart dependencies. values: a dict, or
    the text of a values file.

    included: templates that are only there for the others to include.
    That copy renders offline: the templates asked for read only the chart's values and files.
    """
    with tempfile.TemporaryDirectory(prefix="pc-compose-chart-") as tmp:
        chart = Path(tmp) / "proxcloud"
        chart.mkdir()
        (chart / "Chart.yaml").write_text((CHART / "Chart.yaml").read_text().split("\ndependencies:")[0] + "\n")
        shutil.copy(CHART / "values.yaml", chart)
        shutil.copytree(CHART / "files", chart / "files")
        for template in ["templates/_helpers.tpl", *included, *templates]:
            (chart / template).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy(CHART / template, chart / template)
        values_file = Path(tmp) / "values.json"  # JSON is YAML
        values_file.write_text(values if isinstance(values, str) else json.dumps(values))
        rendered = {}
        for template in templates:
            result = subprocess.run(["helm", "template", "pc", str(chart), "-f", str(values_file),
                                     "--show-only", template, *flags], capture_output=True, text=True, timeout=120)
            assert result.returncode == 0, result.stderr
            rendered[template] = result.stdout
    return rendered


def configmap_value(rendered, key):
    """One key of a rendered ConfigMap: "  <key>: |" then its lines, indented by four."""
    block = re.search(r"^  %s: \|\n((?:    .*\n|\n)*)" % re.escape(key), rendered, re.M)
    assert block, "%s not rendered" % key
    return "".join(line[4:] if line.strip() else "\n" for line in block.group(1).splitlines(True))


def render_from_chart():
    """The generated files, rendered by helm from the chart's own templates."""
    rendered = render_templates(CHART_VALUES, sorted({template for template, _ in GENERATED.values()}))
    return {path: configmap_value(rendered[template], key) for path, (template, key) in GENERATED.items()}


def need_helm(test):
    if not shutil.which("helm"):
        if os.environ.get("CI"):
            test.fail("helm is required in CI, or this test proves nothing")
        test.skipTest("helm not installed")


DRY = ".env.dry-run"  # what a dry run writes in place of .env


def read_env(directory, name=DRY):
    pairs = {}
    for line in (directory / name).read_text().splitlines():
        if line and not line.startswith("#"):
            key, _, value = line.partition("=")
            pairs[key] = value
    return pairs


class Install:
    """A throwaway copy of deploy/compose: the script only ever writes next to itself."""

    def __init__(self, test):
        tmp = tempfile.TemporaryDirectory(prefix="pc-compose-test-")
        test.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name) / "compose"
        shutil.copytree(COMPOSE, self.dir, ignore=shutil.ignore_patterns(".env*", "cf-token", "operator-password", "backups",
                                                                         "portal-ca.*", "traefik-tls"))
        self.log = Path(tmp.name) / "docker.log"
        self.bin = Path(tmp.name) / "bin"
        self.bin.mkdir()
        for name, body in (("docker", FAKE_DOCKER), ("curl", "#!/bin/sh\nprintf 200\n"), ("ip", FAKE_IP)):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)

    def run(self, *args, env=None, typed=None):
        """Run the script without a terminal, or on one with typed as the answers. PROXCLOUD_* and CF_* of the caller
        never leak in, and neither does this machine's own address: `ip` is always the stub (FAKE_IP)."""
        clean = {k: v for k, v in os.environ.items() if not k.startswith(("PROXCLOUD_", "CF_", "COMPOSE_"))}
        stub = self.bin / "only-ip"
        stub.mkdir(exist_ok=True)
        shutil.copy(self.bin / "ip", stub / "ip")
        clean["PATH"] = "%s:%s" % (stub, clean["PATH"])
        clean.update(env or {})
        command = ["bash", str(self.dir / SCRIPT), *args]
        if typed is None:
            return subprocess.run(command, env=clean, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=60)
        master, slave = pty.openpty()
        try:
            os.write(master, typed.encode())
            return subprocess.run(command, env=clean, stdin=slave, capture_output=True, text=True, timeout=60)
        finally:
            os.close(master)
            os.close(slave)

    def install(self, *args, env=None, typed=None):
        return self.run("install", "--dry-run", "--project-name", "pc-compose-test", *args, env=env, typed=typed)

    def adopt(self):
        """Make the last dry run's preview the install's .env, as the real run would have written it."""
        shutil.copy(self.dir / DRY, self.dir / ".env")

    def real(self, *args, env=None):
        """Run for real against the fake docker: everything but the containers happens."""
        return self.run(*args, env={"PATH": "%s:%s" % (self.bin, os.environ["PATH"]), "FAKE_LOG": str(self.log),
                                    **(env or {})})

    def calls(self):
        return self.log.read_text().splitlines() if self.log.exists() else []


# Every call is logged with the two variables a test exports to prove they do not reach Compose.
FAKE_DOCKER = r"""#!/bin/sh
echo "PROXCLOUD_VERSION=${PROXCLOUD_VERSION-} HTTP_PORT=${HTTP_PORT-} : $*" >> "$FAKE_LOG"
case "$*" in
  "version --format"*) echo 27.5.1 ;;
  "compose version --short") echo 2.32.4 ;;
  "ps -a --filter"*) [ -z "${FAKE_OTHER_DIR-}" ] || echo "$FAKE_OTHER_DIR" ;;
  "volume inspect"*) [ -n "${FAKE_VOLUME-}" ] ;;
  *" exec -T postgres pg_dumpall "*) echo "fake: dump" >&2 ;;
  *" exec -T postgres psql "*) [ -n "${FAKE_BUILDS-0}" ] && echo "${FAKE_BUILDS-0}" ;;
  *" ps -q"*|*" ps -aq "*) echo c0ffee ;;
  inspect*Health*) echo healthy ;;
  inspect*) echo exited:0 ;;
  *" exec -T keycloak "*) cat > /dev/null; echo created ;;
esac
"""

# This host's addresses are FAKE_ADDRESSES (192.0.2.7 without it), and it sends from FAKE_SOURCE (without it there is no
# route, and `ip route get` exits 2 as the real one does).
FAKE_IP = r"""#!/bin/sh
case "$*" in
  "-4 route get"*) [ -n "${FAKE_SOURCE-}" ] || { echo "RTNETLINK answers: Network is unreachable" >&2; exit 2; }
    echo "192.0.2.1 via 192.0.2.254 dev eth0 src $FAKE_SOURCE uid 0" ;;
  *"addr show"*) for a in ${FAKE_ADDRESSES-192.0.2.7}; do echo "2: eth0    inet $a/24 brd 192.0.2.255 scope global eth0"; done ;;
esac
"""


BASE = ("--domain", "cloud.example.com", "--operator-email", "ops@example.com")
# The first release the script runs with the scheduler on (test_the_scheduler_needs_a_release_after_v0_6_0).
LATER = ("--version", "v0.6.1")
# The first release with the platform API, the one the script runs with managed services on
# (test_managed_services_need_v0_8_0_or_later).
PLATFORM = ("--version", "v0.8.0")
# The first release whose API makes the cluster gateway's certificate (test_cluster_gateway_*).
GATEWAY = ("--version", "v0.11.0")


class GeneratedFromChartTests(unittest.TestCase):
    def test_realm_and_seed_files_equal_the_chart_render(self):
        need_helm(self)
        # Helm versions differ in how many newlines end a rendered document: compare and store one.
        rendered = {path: content.rstrip("\n") + "\n" for path, content in render_from_chart().items()}
        if os.environ.get("UPDATE_COMPOSE_GENERATED"):
            for path, content in rendered.items():
                (COMPOSE / path).parent.mkdir(parents=True, exist_ok=True)
                (COMPOSE / path).write_text(content)
        for path, content in rendered.items():
            with self.subTest(path=path):
                self.assertEqual((COMPOSE / path).read_text(), content,
                                 "stale: run UPDATE_COMPOSE_GENERATED=1 python3 deploy/tests/test_compose_production.py")

    def test_realm_files_carry_no_site_value(self):
        clients = json.loads((COMPOSE / "keycloak-config/clients.json").read_text())
        master = json.loads((COMPOSE / "keycloak-config/master.json").read_text())
        self.assertEqual((clients["realm"], master["realm"]), ("clients", "master"))
        by_id = {c["clientId"]: c for realm in (clients, master) for c in realm["clients"]}
        self.assertEqual(by_id["proxcloud-ui"]["redirectUris"], ["$(env:PROXCLOUD_SELF_UI_BASE_URL)/*"])
        self.assertEqual(by_id["proxcloud-admin"]["redirectUris"], ["$(env:PROXCLOUD_SELF_ADMIN_BASE_URL)/*"])
        self.assertEqual(by_id["proxcloud-idp-admin"]["secret"], "$(env:PROXCLOUD_SSO_KC_CLIENT_SECRET)")
        # Both token endpoints are public.
        self.assertTrue(clients["bruteForceProtected"] and master["bruteForceProtected"])
        # No client takes the password grant: both consoles sign in through the redirect, and the
        # machine Admin API client has no flow at all. Scripts use an Admin API key (#593).
        for client in ("proxcloud-ui", "proxcloud-admin", "proxcloud-admin-api", "proxcloud-mcp"):
            self.assertIs(by_id[client]["directAccessGrantsEnabled"], False, client)
        # A refresh token is good for one use. An access token is good for five minutes, and on the
        # operator realm `master` for Keycloak's own default there, one minute: never longer.
        for realm, lifespan in ((clients, 300), (master, 60)):
            self.assertEqual(
                (realm["revokeRefreshToken"], realm["refreshTokenMaxReuse"], realm["accessTokenLifespan"]),
                (True, 0, lifespan))
        # Every variable the import substitutes is one compose.yaml hands to keycloak-config-cli.
        used = set(re.findall(r"\$\(env:([A-Z_]+)\)", json.dumps([clients, master])))
        compose = (COMPOSE / "compose.yaml").read_text()
        for name in used:
            self.assertRegex(compose, r"(?m)^      %s: " % name)


SSO_FILE = CHART / "files/keycloak-sso.json"


class SignInFlowTests(unittest.TestCase):
    """The customer realm's sign-in rules, from files/keycloak-sso.json (the chart and Compose render it into
    keycloak-config/clients.json, which GeneratedFromChartTests keeps equal; docker-compose.yml mounts the file)."""

    def setUp(self):
        self.realms = {"keycloak-sso.json": json.loads(SSO_FILE.read_text()),
                       "clients.json": json.loads((COMPOSE / "keycloak-config/clients.json").read_text())}

    def flows(self, realm):
        return {flow["alias"]: flow for flow in realm["authenticationFlows"]}

    def steps(self, flows, alias):
        """Every authenticator a flow runs, subflows included."""
        found = []
        for execution in sorted(flows[alias]["authenticationExecutions"], key=lambda e: e["priority"]):
            if execution["authenticatorFlow"]:
                found += self.steps(flows, execution["flowAlias"])
            else:
                found.append(execution["authenticator"])
        return found

    def test_first_login_links_only_after_a_sign_in_to_the_account(self):
        for name, realm in self.realms.items():
            with self.subTest(realm=name):
                flows = self.flows(realm)
                steps = self.steps(flows, "proxcloud first login")
                # No automatic link, no link by mail, no Review Profile, no "confirm link" page.
                for forbidden in ("idp-auto-link", "idp-email-verification", "idp-review-profile", "idp-confirm-link"):
                    self.assertNotIn(forbidden, steps)
                self.assertEqual(steps, ["idp-create-user-if-unique", "idp-username-password-form",
                                         "conditional-user-configured", "auth-otp-form"])
                self.assertTrue(flows["proxcloud first login"]["topLevel"])

    def test_post_login_asks_the_accounts_otp_and_lets_an_account_without_one_in(self):
        for name, realm in self.realms.items():
            with self.subTest(realm=name):
                flows = self.flows(realm)
                top = flows["proxcloud post login"]
                self.assertTrue(top["topLevel"])
                # A conditional subflow alone fails every sign-in of an account without OTP: the flow needs one
                # step that succeeds first (lab, Keycloak 26.8.2).
                first, otp = sorted(top["authenticationExecutions"], key=lambda e: e["priority"])
                self.assertEqual((first["authenticator"], first["requirement"]), ("allow-access-authenticator", "REQUIRED"))
                self.assertEqual(otp["requirement"], "CONDITIONAL")
                self.assertEqual(self.steps(flows, otp["flowAlias"]), ["conditional-user-configured", "auth-otp-form"])

    def test_a_password_reset_asks_the_accounts_otp(self):
        for name, realm in self.realms.items():
            with self.subTest(realm=name):
                flows = self.flows(realm)
                # Keycloak's own flow has reset-otp here: whoever reads the mail sets up a new code without the old one.
                self.assertEqual(self.steps(flows, "proxcloud reset password"),
                                 ["reset-credentials-choose-user", "reset-credential-email", "conditional-user-configured",
                                  "auth-otp-form", "reset-password"])
                self.assertTrue(flows["proxcloud reset password"]["topLevel"])
                # In force in the Keycloak ProxCloud installs only.
                self.assertEqual(realm.get("resetCredentialsFlow"), "proxcloud reset password" if name == "clients.json" else None)

    def test_the_address_stays_fixed_and_names_are_optional(self):
        for name, realm in self.realms.items():
            with self.subTest(realm=name):
                self.assertIs(realm["editUsernameAllowed"], False)
                # Never an empty list: keycloak-config-cli would delete the action it imported before.
                self.assertEqual([(a["alias"], a["enabled"]) for a in realm["requiredActions"]], [("UPDATE_EMAIL", False), ("idp_link", False)])  # idp_link: "Link account" in the account console
                attributes = {a["name"]: a for a in realm["userProfile"]["attributes"]}
                self.assertNotIn("required", attributes["firstName"])
                self.assertNotIn("required", attributes["lastName"])
                self.assertIn("required", attributes["email"])

    def test_roles_mail_and_providers(self):
        for name, realm in self.realms.items():
            with self.subTest(realm=name):
                service = next(u for u in realm["users"] if u.get("serviceAccountClientId") == "proxcloud-idp-admin")
                self.assertIn("view-realm", service["clientRoles"]["realm-management"])
                # The API sets the mail server of the Keycloak ProxCloud installs; the file an operator applies to a
                # Keycloak of their own gives no right to change the realm.
                self.assertEqual("manage-realm" in service["clientRoles"]["realm-management"], name == "clients.json")
                manage = next(r for r in realm["roles"]["client"]["account"] if r["name"] == "manage-account")
                self.assertEqual(manage["composites"], {"client": {"account": []}})
                self.assertNotIn("manage-account-links", json.dumps(realm))
                # No realm mail, no "Forgot password?" (the API sets both, with the portal's mail settings) and no
                # provider: the job neither creates nor removes one.
                for key in ("smtpServer", "resetPasswordAllowed", "identityProviders", "identityProviderMappers"):
                    self.assertNotIn(key, realm)
                idp_admin = next(c for c in realm["clients"] if c["clientId"] == "proxcloud-idp-admin")
                self.assertIs(idp_admin["directAccessGrantsEnabled"], False)

    def test_the_api_manages_realm_mail_only_where_the_chart_runs_keycloak(self):
        self.assertIn('\n      PROXCLOUD_SSO_KC_MANAGE_MAIL: "true"\n', (COMPOSE / "compose.yaml").read_text())
        need_helm(self)
        realm_file, api_file = "templates/keycloak/config-cli.yaml", "templates/api/deployment.yaml"
        values = dict(CHART_VALUES, api=dict(CHART_VALUES["api"], encryptionKey="render-only"),
                      postgresql={"auth": {"password": "render-only"}})
        for bundled in (True, False):
            with self.subTest(bundled=bundled):
                rendered = render_templates(dict(values, keycloakx={"enabled": bundled}), [realm_file, api_file],
                                            included=["templates/api/secret.yaml", "templates/api/configmap.yaml"])
                realm, api = rendered[realm_file], rendered[api_file]
                self.assertEqual("PROXCLOUD_SSO_KC_MANAGE_MAIL" in api, bundled)
                self.assertEqual('"manage-realm"' in realm, bundled)
                self.assertEqual('"resetCredentialsFlow": "proxcloud reset password"' in realm, bundled)
                # A Keycloak of the operator's own keeps what the job set before.
                self.assertEqual('"resetPasswordAllowed": true' in realm, not bundled)

    def test_every_install_path_keeps_flows_and_providers_made_by_hand(self):
        managed = ("IMPORT_MANAGED_AUTHENTICATION_FLOW", "IMPORT_MANAGED_IDENTITY_PROVIDER")
        for path in (COMPOSE / "compose.yaml", ROOT / "docker-compose.yml"):
            with self.subTest(path=path.name):
                job = path.read_text().split("\n  keycloak-config:\n", 1)[1].split("\n\n", 1)[0]
                for name in managed:
                    self.assertIn("\n      %s: no-delete\n" % name, job)
        dev = (ROOT / "docker-compose.yml").read_text()
        self.assertIn("- ./deploy/charts/proxcloud/files/keycloak-sso.json:/config/sso.json:ro", dev)
        need_helm(self)
        job = render_templates(CHART_VALUES, ["templates/keycloak/config-cli.yaml"])["templates/keycloak/config-cli.yaml"]
        for name in managed:
            self.assertRegex(job, r"- name: %s\n\s+value: no-delete\n" % name)


class MCPClientTests(unittest.TestCase):
    """The ready public client of MCP agents in the customer realm: its sign-in works without the realm letting clients
    register themselves (the default realm refuses that)."""

    def mcp_clients(self, realm):
        return [c for c in realm["clients"] if c["clientId"] == "proxcloud-mcp"]

    def assert_public_pkce_loopback(self, client):
        self.assertIs(client["enabled"], True)
        self.assertIs(client["publicClient"], True)
        self.assertIs(client["standardFlowEnabled"], True)
        # No token without the browser sign-in: no password grant, no implicit flow, no service account.
        for flow in ("directAccessGrantsEnabled", "implicitFlowEnabled", "serviceAccountsEnabled"):
            self.assertIs(client[flow], False, flow)
        self.assertEqual(client["attributes"]["pkce.code.challenge.method"], "S256")
        # The code goes back only to the machine that started the sign-in: a loopback address with no port (Keycloak
        # takes any port there, RFC 8252), never a host name an attacker could own.
        self.assertTrue(client["redirectUris"])
        for uri in client["redirectUris"]:
            self.assertRegex(uri, r"^http://(127\.0\.0\.1|localhost)/")
        self.assertNotIn("webOrigins", client)
        # Its tokens name /mcp as what they are for (internal/platform/mcp, SetRequireAudience).
        [mapper] = client["protocolMappers"]
        self.assertEqual(mapper["protocolMapper"], "oidc-audience-mapper")
        self.assertEqual(mapper["config"]["included.client.audience"], "proxcloud-mcp")
        self.assertEqual(mapper["config"]["access.token.claim"], "true")

    def test_the_realm_file_and_the_compose_realm_carry_it(self):
        sso = json.loads(SSO_FILE.read_text())
        clients = json.loads((COMPOSE / "keycloak-config/clients.json").read_text())
        for name, realm in (("keycloak-sso.json", sso), ("clients.json", clients)):
            with self.subTest(realm=name):
                [client] = self.mcp_clients(realm)
                self.assert_public_pkce_loopback(client)
                # The sign-in rules of organization SSO need the proxcloud-sso scope on its tokens.
                self.assertEqual(client["defaultClientScopes"], sso["defaultDefaultClientScopes"])
        # Operators use an Admin API key: the operator realm gets no MCP client.
        master = json.loads((COMPOSE / "keycloak-config/master.json").read_text())
        self.assertEqual(self.mcp_clients(master), [])

    def test_every_chart_install_gets_it_with_pkce(self):
        need_helm(self)
        # Without SSO the realm has no proxcloud-sso scope: Keycloak's default scopes. A console on plain HTTP turns
        # PKCE off for the consoles (no WebCrypto there); an agent is no browser and keeps it.
        values = dict(CHART_VALUES, auth=dict(CHART_VALUES["auth"], sso={"enabled": False}),
                      keycloakConfigCli=dict(CHART_VALUES["keycloakConfigCli"], requirePkce=False))
        rendered = render_templates(values, ["templates/keycloak/config-cli.yaml"])["templates/keycloak/config-cli.yaml"]
        [client] = self.mcp_clients(json.loads(configmap_value(rendered, "clients.json")))
        self.assert_public_pkce_loopback(client)
        self.assertNotIn("defaultClientScopes", client)
        self.assertEqual(self.mcp_clients(json.loads(configmap_value(rendered, "master.json"))), [])


THEME = CHART / "files/keycloak-theme/proxcloud"


class LoginThemeTests(unittest.TestCase):
    """The ProxCloud login theme: Keycloak's own pages, a stylesheet, a logo and texts on top."""

    def setUp(self):
        self.files = sorted(p.relative_to(THEME).as_posix() for p in THEME.rglob("*") if p.is_file())

    def test_the_theme_copies_no_template(self):
        # A copied .ftl would keep its old markup through a Keycloak upgrade and hide the fixes in it.
        self.assertEqual(self.files, ["login/messages/messages_en.properties", "login/resources/css/proxcloud.css",
                                      "login/resources/img/logo.svg", "login/theme.properties"])
        lines = (THEME / "login/theme.properties").read_text().splitlines()
        props = dict(line.split("=", 1) for line in lines if line and not line.startswith("#"))
        self.assertEqual(props, {"parent": "keycloak.v2", "styles": "css/styles.css css/proxcloud.css"})

    def test_the_bundled_keycloak_mounts_every_file_of_the_theme(self):
        need_helm(self)
        rendered = render_templates({"keycloakx": {"enabled": True}}, ["templates/keycloak/theme-configmap.yaml"])
        configmap = rendered["templates/keycloak/theme-configmap.yaml"]
        self.assertIn("name: pc-keycloak-theme\n", configmap)
        values = (CHART / "values.yaml").read_text()
        self.assertIn("name: {{ .Release.Name }}-keycloak-theme\n", values)
        self.assertIn("mountPath: /opt/keycloak/themes/proxcloud\n", values)
        items = re.findall(r"- \{key: ([^,]+), path: ([^}]+)\}", values)
        self.assertEqual(sorted(path for _, path in items), self.files)
        for key, path in items:
            with self.subTest(path=path):
                self.assertEqual(key, path.rsplit("/", 1)[-1])
                self.assertEqual(configmap_value(configmap, key).rstrip("\n"), (THEME / path).read_text().rstrip("\n"))
        # Helm calls a template that renders nothing not found.
        with self.assertRaisesRegex(AssertionError, "could not find template"):
            render_templates({"keycloakx": {"enabled": False}}, ["templates/keycloak/theme-configmap.yaml"])

    def test_the_branding_guide_mounts_its_theme_in_the_charts_place(self):
        # Helm replaces a string value whole: the guide's extraVolumes/extraVolumeMounts take the place of the
        # chart's. Its theme must sit alone at the path of the theme the job selects: Kubernetes refuses two
        # mounts on one path, and the job resets a theme under another name to proxcloud when it applies a changed
        # realm file.
        guide = (ROOT / "web/admin/src/docs/content/platform-admin/settings/login-branding.md").read_text()
        values = re.search(r"(?ms)^```yaml\n(keycloakx:\n.*?)^```", guide).group(1)
        self.assertRegex(values, r"(?m)^  extraVolumes: \|$")
        mounts = re.search(r"(?ms)^  extraVolumeMounts: \|\n(.*?)(?=^  \S)", values).group(1)
        chart = re.search(r"(?ms)^  extraVolumeMounts: \|\n(.*?)(?=^  \S)", (CHART / "values.yaml").read_text()).group(1)
        self.assertEqual(re.findall(r"mountPath: (\S+)", mounts), re.findall(r"mountPath: (\S+)", chart))
        self.assertEqual(re.findall(r"mountPath: (\S+)", chart), ["/opt/keycloak/themes/proxcloud"])
        # "Keep the theme's entries" beside your own theme was two mounts on one path.
        # The fragment is read until the release pull request joins it into the change log and deletes it.
        for doc in ("deploy/charts/proxcloud/values.yaml", "deploy/charts/proxcloud/README.md",
                    "web/client/src/docs/content/self-hosting/sso.md", "docs/changelog.d/feat-sso-login-theme.md"):
            if not (ROOT / doc).exists() and "changelog.d" in doc:
                continue
            with self.subTest(doc=doc):
                self.assertNotRegex((ROOT / doc).read_text(), r"(?i)\bkeeps?\s+(these|its|the theme's)\s+entries")

    def test_the_docs_say_when_the_job_sets_the_theme_and_that_the_two_values_go_together(self):
        # keycloak-config-cli keeps its import cache on: it skips a realm file it has already imported unchanged, so
        # the job does not set the theme again at every upgrade. Own extraVolumes without extraVolumeMounts leaves the
        # chart's mount without its volume: Kubernetes refuses the StatefulSet, Keycloak does not fall back.
        fragment = "docs/changelog.d/feat-sso-login-theme.md"
        sso = "web/client/src/docs/content/self-hosting/sso.md"
        # The fragment is read until the release pull request joins it into the change log and deletes it.
        joined = not (ROOT / fragment).exists()
        for doc in (fragment, sso, "web/admin/src/docs/content/platform-admin/settings/login-branding.md"):
            if joined and doc == fragment:
                continue
            with self.subTest(doc=doc):
                text = (ROOT / doc).read_text()
                self.assertRegex(text, r"imported\s+unchanged")
                self.assertNotRegex(text, r"(?i)\b(selects?|sets?|re-applies|reset)\b[^.]*\b(every|the next)\s+(install|upgrade)")
        for doc in (fragment, sso, "deploy/charts/proxcloud/README.md", "deploy/charts/proxcloud/values.yaml"):
            if joined and doc == fragment:
                continue
            with self.subTest(doc=doc):
                self.assertRegex((ROOT / doc).read_text(), r"\btwo(\s+values)?\s+(#\s+)?go\s+together")
        if not joined:
            self.assertIn('Not found: "proxcloud-theme"', (ROOT / fragment).read_text())

    def test_compose_mounts_the_charts_copy_read_only(self):
        compose = (COMPOSE / "compose.yaml").read_text()
        keycloak = compose.split("\n  keycloak:\n", 1)[1].split("\n\n", 1)[0]
        self.assertIn("\n      - ../charts/proxcloud/files/keycloak-theme/proxcloud:/opt/keycloak/themes/proxcloud:ro\n",
                      keycloak)

    def test_the_realm_job_selects_the_theme_where_the_chart_runs_keycloak(self):
        for name in ("clients.json", "master.json"):
            with self.subTest(realm=name):
                self.assertEqual(json.loads((COMPOSE / "keycloak-config" / name).read_text())["loginTheme"], "proxcloud")
        need_helm(self)
        # An external Keycloak has no copy of the theme: the job leaves its login theme alone.
        external = dict(CHART_VALUES, keycloakx={"enabled": False})
        rendered = render_templates(external, ["templates/keycloak/config-cli.yaml"])
        self.assertIn('"realm": "clients"', rendered["templates/keycloak/config-cli.yaml"])
        self.assertNotIn("loginTheme", rendered["templates/keycloak/config-cli.yaml"])

    def test_the_screenshot_check_runs_the_pinned_keycloak(self):
        check = (ROOT / "web/client/e2e-keycloak/compose.yaml").read_text()
        pinned = re.search(r"(?m)^    image: (quay\.io/keycloak/keycloak:\S+)$", (COMPOSE / "compose.yaml").read_text())
        self.assertIn("    image: %s\n" % pinned.group(1), check)
        self.assertIn("- ../../../deploy/charts/proxcloud/files/keycloak-theme/proxcloud:/opt/keycloak/themes/proxcloud:ro",
                      check)


class ComposeFileTests(unittest.TestCase):
    def setUp(self):
        self.text = (COMPOSE / "compose.yaml").read_text()

    def test_images_are_pinned_and_proxcloud_images_follow_the_release_variable(self):
        images = re.findall(r"(?m)^\s+image: (.+)$", self.text)
        self.assertEqual(len(images), 8)  # one Traefik (shared by the three TLS modes) + seven services
        for image in images:
            with self.subTest(image=image):
                if "/proxcloud-" in image:
                    self.assertRegex(image, r"^ghcr\.io/mutex-solutions/proxcloud-(api|web|admin):\$\{PROXCLOUD_VERSION(:\?[^}]*)?\}$")
                else:
                    self.assertRegex(image, r":v?\d+[\w.-]*(@sha256:[0-9a-f]{64})?$")
                    self.assertNotIn("latest", image)
        self.assertEqual({i.split("@")[0] for i in images if "/proxcloud-" not in i}, {
            "traefik:v3.7.18", "postgres:17.12-alpine", "quay.io/keycloak/keycloak:26.8.4",
            "docker.io/adorsys/keycloak-config-cli:6.5.1-26.5.5"})

    def test_every_install_path_runs_the_same_keycloak(self):
        # The chart's values.yaml counts: without a tag there the subchart runs the older version it was released with.
        image = r"(?m)^    image: quay\.io/keycloak/keycloak:(\S+)$"
        tag = r"(?m)^keycloakx:\n(?:(?:  .*)?\n)*?  image:\n(?:    #.*\n)*    tag: \"([^\"]+)\"$"
        found = {path: re.findall(pattern, (ROOT / path).read_text()) for path, pattern in {
            "deploy/compose/compose.yaml": image,
            "docker-compose.yml": image,
            "web/client/e2e-keycloak/compose.yaml": image,
            "deploy/charts/proxcloud/values.yaml": tag,
            "deploy/charts/proxcloud/values-quickstart.yaml": tag,
            "installer/playbooks/group_vars/all/versions.yml": r"(?m)^  keycloak: \"([^\"]+)\"$",
        }.items()}
        self.assertEqual(found, dict.fromkeys(found, found["deploy/compose/compose.yaml"]))
        self.assertEqual(len(found["deploy/compose/compose.yaml"]), 1)

    def test_the_database_image_is_pinned_by_digest(self):
        # The tag of a PostgreSQL version is rebuilt by its publisher. By the tag alone, the container an upgrade
        # leaves running is the build that was pulled first, and whatever recreates it later (a changed line, a new
        # host, "down" and "up") starts the build the tag names that day. The version stays in the line for the
        # reader and for Dependabot, which moves both.
        (image,) = re.findall(r"(?m)^  postgres:\n(?:    #.*\n)*    image: (.+)$", self.text)
        self.assertRegex(image, r"^postgres:\d+\.\d+-alpine@sha256:[0-9a-f]{64}$")
        # What the README's table and its upgrade section name is the line itself.
        readme = (COMPOSE / "README.md").read_text()
        self.assertIn("`%s@sha256:%s`" % tuple(image.split("@sha256:")), readme)
        self.assertNotRegex(readme, r"`postgres:[\w.-]+`")

    def test_a_new_api_container_is_asked_every_second_and_old_docker_still_reads_the_file(self):
        # Traefik routes to it only once it is healthy. Docker fills the settings the Compose file leaves out from the
        # image; in the file itself Compose before v2.20.2 cannot read start_interval, and a later one refuses an
        # Engine before 25.0.
        settings = re.sub(r"#.*", "", self.text)
        self.assertNotIn("start_interval", settings)
        api = settings.split("\n  api:\n", 1)[1].split("\n\n", 1)[0]
        self.assertNotIn("start_period", api)  # it would win over the image's, and start_interval counts only within it
        options, command = re.search(r"(?m)^HEALTHCHECK (.+) \\\n  CMD (.+)$", (ROOT / "deploy/Dockerfile").read_text()).groups()
        self.assertEqual(options, "--interval=5s --retries=30 --start-period=60s --start-interval=1s")
        self.assertIn("\n      test: %s\n" % command.replace("[", '["CMD", ', 1), api)

    def test_no_default_credentials(self):
        for name in SECRETS:
            with self.subTest(secret=name):
                uses = re.findall(r"\$\{%s[^}]*\}" % name, self.text)
                self.assertTrue(uses)
                self.assertTrue(any(":?" in use for use in uses), "the first use must be required")
                for use in uses:
                    self.assertNotRegex(use, r"^\$\{%s:?-" % name)  # no fallback value
        self.assertNotRegex(self.text, r"(?i)password: (?!\$\{)\S")
        self.assertNotIn("name:", self.text.split("services:")[0])  # the project name comes from .env

    def test_no_password_is_a_command_argument(self):
        self.assertNotRegex(self.text, r"(?m)^\s+(entrypoint|command): .*(PASSWORD|DB_URL)")
        script = (COMPOSE / SCRIPT).read_text()
        self.assertNotRegex(script, r"--(new-)?password")
        self.assertIn("pg_isready -h 127.0.0.1", self.text)  # not the socket-only server of the first start

    def test_optional_features_come_from_env_and_default_to_off(self):
        for key, variable in FEATURES.values():
            with self.subTest(variable=variable):
                self.assertEqual(re.findall(r"(?m)^      %s: (.+)$" % variable, self.text), ["${%s:-false}" % key])
        # The VM catalog mode: optional .env keys, the API's default when absent (follow, no pin).
        self.assertEqual(re.findall(r"(?m)^      PROXCLOUD_TEMPLATE_UPDATES_CATALOG: (.+)$", self.text),
                         ["${TEMPLATE_UPDATES_CATALOG:-follow}"])
        self.assertEqual(re.findall(r"(?m)^      PROXCLOUD_TEMPLATE_UPDATES_CATALOG_DIGEST: (.+)$", self.text),
                         ["${TEMPLATE_UPDATES_CATALOG_DIGEST:-}"])
        # v0.15.3: the catalog mirror host, default ghcr.io.
        self.assertEqual(re.findall(r"(?m)^      PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY: (.+)$", self.text),
                         ["${TEMPLATE_UPDATES_CATALOG_REGISTRY:-}"])
        script = (COMPOSE / SCRIPT).read_text()
        # All three keys join the drop list that shields the model from the calling shell's
        # environment. The pattern must not match the CATALOG keys by accident (a plain
        # "-u TEMPLATE_UPDATES_CATALOG" is a prefix of the other two): assert each entry as
        # written, the last one of the line.
        self.assertIn("-u TEMPLATE_UPDATES_CATALOG -u TEMPLATE_UPDATES_CATALOG_DIGEST -u TEMPLATE_UPDATES_CATALOG_REGISTRY) key",
                      script)
        # The update check is on unless .env says otherwise. DO_NOT_TRACK is not in the drop list: exported in the calling
        # shell to turn the check off, it is in .env before Compose starts anything.
        for variable, value in (("PROXCLOUD_UPDATE_CHECK", "${UPDATE_CHECK:-on}"), ("DO_NOT_TRACK", "${DO_NOT_TRACK:-}"),
                                ("PROXCLOUD_INSTALL_METHOD", "compose")):
            self.assertEqual(re.findall(r"(?m)^      %s: (.+)$" % variable, self.text), [value])
        self.assertIn(" -u UPDATE_CHECK ", script)
        self.assertNotIn("-u DO_NOT_TRACK", script)
        # Still not configurable here: they keep the API's own default (off).
        for variable in ("PROXCLOUD_JOBS_DEBUG_TRIGGERS", "PROXCLOUD_TEMPLATE_UPDATES_SANDBOX_ENABLED"):
            self.assertNotIn(variable, self.text)
        # Only the debug triggers flag mounts the unauthenticated job triggers on the management port,
        # never the scheduler, and it is not set above. Only Traefik publishes ports, and it routes to
        # the API's application port: the management port stays off the network, not off the
        # processes of the Docker host (ReadmeTests).
        self.assertEqual(len(re.findall(r"(?m)^\s+ports:$", self.text)), 1)
        self.assertIn('traefik.http.services.api.loadbalancer.server.port: "8080"', self.text)

    def test_the_dns_challenge_checks_the_authoritative_name_servers_unless_env_says_not_to(self):
        # The look-up a network that answers port 53 itself refuses ("NS ... returned REFUSED"): Traefik's own
        # default (checked) unless .env turns it off, and only on the DNS-01 Traefik.
        self.assertEqual(re.findall(r"(?m)^      - --certificatesresolvers\.le\.acme\.dnschallenge\.propagation\.(.+)$", self.text),
                         ["disableanschecks=${ACME_DNS_DISABLE_ANS_CHECKS:-false}",
                          "delaybeforechecks=${ACME_DNS_DELAY_BEFORE_CHECKS:-0s}"])
        self.assertEqual(self.text.count("ACME_DNS_DISABLE_ANS_CHECKS"), 1)
        self.assertEqual(self.text.count("ACME_DNS_DELAY_BEFORE_CHECKS"), 1)
        self.assertLess(self.text.index("  traefik-acme-dns-cloudflare:"), self.text.index("disableanschecks"))
        self.assertLess(self.text.index("disableanschecks"), self.text.index("\n  postgres:"))

    def test_internal_traefik_serves_the_issued_certificate_for_every_hostname(self):
        # Without a default certificate Traefik makes its own at every start, which names none of the hostnames.
        text = (COMPOSE / "traefik-internal.yaml").read_text()
        self.assertIn("    default:\n      defaultCertificate:\n        certFile: /etc/traefik/tls/portal.pem\n"
                      "        keyFile: /etc/traefik/tls/portal.pem\n", text)
        self.assertIn("      - ./traefik-tls:/etc/traefik/tls:ro\n", self.text)
        self.assertIn('PORTAL_PEM=traefik-tls/portal.pem\n', (COMPOSE / SCRIPT).read_text())

    def test_the_cluster_gateway_file_publishes_on_its_address_only(self):
        text = (COMPOSE / "compose.cluster-gateway.yaml").read_text()
        self.assertEqual(re.findall(r"(?m)^\s+- \"(.+)\"$", text), ["${CLUSTER_GATEWAY_ADDRESS:?run ./proxcloud-up.sh}:8444:8444"])
        self.assertNotIn("8081", text)  # never the management port
        self.assertIn('PROXCLOUD_CSI_GATEWAY_SELF_SIGNED: "true"', text)
        # The load balancer controllers run the API's own image, at the installed version.
        self.assertIn("PROXCLOUD_LB_CONTROLLER_IMAGE: ghcr.io/mutex-solutions/proxcloud-api:${PROXCLOUD_VERSION:?run ./proxcloud-up.sh}", text)


class DevRealmTests(unittest.TestCase):
    """The realm of the development stack (docker-compose.yml), which this install never imports."""

    def test_sign_in_returns_to_the_dev_ports_only(self):
        realm = json.loads((ROOT / "deploy/dev/keycloak-realm.json").read_text())
        ports = {"proxcloud-ui": "8082|5173", "proxcloud-admin": "8083|5174"}
        for client in realm["clients"]:
            name = client["clientId"]
            self.assertTrue(client["redirectUris"], name)
            for uri in client["redirectUris"]:
                self.assertRegex(uri, r"^http://(localhost|\$\{PROXCLOUD_HOST:localhost\}):(%s)/\*$" % ports[name])
            self.assertEqual(client["webOrigins"], ["+"], name)
            self.assertEqual(client["attributes"]["post.logout.redirect.uris"], "+", name)


class UpdateCheckDocsTests(unittest.TestCase):
    def test_the_documented_ways_to_turn_it_off_with_helm_reach_the_api(self):
        need_helm(self)
        api = "templates/api/deployment.yaml"

        def mode(values, *flags):
            rendered = render_templates(values, [api], included=["templates/api/configmap.yaml", "templates/api/secret.yaml"],
                                        flags=("--set", "api.encryptionKey=render-only,postgresql.auth.password=render-only",
                                               *flags))[api]
            return re.search(r'- name: PROXCLOUD_UPDATE_CHECK\n +value: "(.*)"', rendered).group(1)
        doc = (ROOT / "docs/update-check.md").read_text()
        (block,) = re.findall(r"(?ms)^  ```yaml\n(.*?)^  ```$", doc)
        self.assertEqual(mode(block), "off")
        flags = set(re.findall(r"--set-string (api\.updateCheck=\w+)", doc))
        self.assertEqual(flags, {"api.updateCheck=off", "api.updateCheck=log"})
        for flag in flags:
            self.assertEqual(mode({}, "--set-string", flag), flag.split("=")[1])
        # As a line of a values file this is a key with a dot in its name, which the chart does not read.
        self.assertEqual(mode('api.updateCheck: "off"\n'), "on")
        self.assertNotIn("api.updateCheck: ", doc)


class ReadmeTests(unittest.TestCase):
    """What the README promises about the scheduler must be what the API does (cmd/api/main.go)."""

    def setUp(self):
        self.text = " ".join((COMPOSE / "README.md").read_text().split())

    def test_job_triggers_are_described_as_debug_triggers_only(self):
        # Only PROXCLOUD_JOBS_DEBUG_TRIGGERS mounts the unauthenticated /debug/* triggers, never the
        # scheduler (debugTriggers in cmd/api/main.go). An unpublished container port still answers
        # on the container's bridge address to every process of the Docker host.
        wrong = ("With the scheduler on, the API also serves", "With the scheduler on, the API serves",
                 "open to every local account", "only the containers of this Compose project",
                 "inside the Compose network only")
        self.assertEqual([claim for claim in wrong if claim in self.text], [])
        said = {
            "### Optional features": ("come only with `PROXCLOUD_JOBS_DEBUG_TRIGGERS`", "scheduler does not mount them",
                                      "every process on the Docker host can reach it", "/api/v1/admin/job/",
                                      "It needs a ProxCloud release after v0.6.0"),
            "## Security notes": ("The scheduler does not mount the unauthenticated job triggers",
                                  "the script runs no older release with the scheduler on"),
        }
        for section, texts in said.items():
            with self.subTest(section=section):
                body = self.text.split(section + " ", 1)[1].split("## ", 1)[0]
                self.assertEqual([text for text in texts if text not in body], [])

    def test_the_operator_job_api_is_not_promised_for_every_job(self):
        # /api/v1/admin/job/* runs eight jobs (internal/platform/job): bills, dunning, project deletion
        # and send-test-mail have no admin endpoint, only a debug trigger this stack never mounts.
        self.assertNotIn("To run a job on demand, use the authenticated operator job API", self.text)
        body = self.text.split("### Optional features ", 1)[1].split("## ", 1)[0]
        for text in ("runs the charge, metrics, sync, collect, savings expiry, reminder and transaction scan jobs",
                     "have no admin endpoint", "`send-test-mail` is not available"):
            self.assertIn(text, body)

    def test_a_rerun_names_the_setting_that_managed_services_change(self):
        # "--managed-services" also writes TEMPLATE_UPDATES_VM_ENABLED=true: the rerun paragraph must not
        # promise that only named settings change, nor count two optional features.
        body = self.text.split("The install is idempotent. ", 1)[1].split("The Compose project name", 1)[0]
        self.assertNotIn("the two [optional features]", body)
        self.assertIn("`--managed-services` also turns template updates on", body)

    def test_scheduler_off_is_not_described_as_no_billing_write(self):
        # The API's job worker runs with the scheduler off too: it processes the charge work that
        # is already queued in the database, for example in a restored backup.
        self.assertNotIn("usage is never charged", self.text)
        for section in ("### Optional features", "### Restore"):
            with self.subTest(section=section):
                body = self.text.split(section + " ", 1)[1].split("## ", 1)[0]
                self.assertIn("already queued in the database is still processed", body)


class ScriptLintTests(unittest.TestCase):
    def test_script_parses_and_is_shellcheck_clean(self):
        scripts = [str(COMPOSE / SCRIPT), str(COMPOSE / "postgres-init/10-keycloak.sh")]
        self.assertEqual(subprocess.run(["bash", "-n", scripts[0]], capture_output=True).returncode, 0)
        if not shutil.which("shellcheck"):
            if os.environ.get("CI"):
                self.fail("shellcheck is required in CI")
            self.skipTest("shellcheck not installed")
        result = subprocess.run(["shellcheck", *scripts], capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stdout)


class ScriptDryRunTests(unittest.TestCase):
    def test_each_tls_mode_renders_env_and_compose_model(self):
        for mode in TLS_MODES:
            with self.subTest(mode=mode):
                install = Install(self)
                extra, env = [], {}
                if mode != "internal":
                    extra += ["--acme-email", "acme@example.com"]
                if mode == "acme-dns-cloudflare":
                    env["CF_DNS_API_TOKEN"] = "render-only-token"
                result = install.install(*BASE, "--tls", mode, *extra, env=env)
                self.assertEqual(result.returncode, 0, result.stderr)
                values = read_env(install.dir)
                self.assertEqual(stat.S_IMODE((install.dir / DRY).stat().st_mode), 0o600)
                self.assertFalse((install.dir / ".env").exists())  # a dry run writes the preview only
                self.assertEqual(values["COMPOSE_PROFILES"], mode)
                self.assertEqual(values["COMPOSE_PROJECT_NAME"], "pc-compose-test")
                self.assertEqual([values[k] for k in ("APP_HOST", "ADMIN_HOST", "API_HOST", "AUTH_HOST")],
                                 ["app.cloud.example.com", "admin.cloud.example.com", "api.cloud.example.com",
                                  "id.cloud.example.com"])
                self.assertEqual((values["HTTP_PORT"], values["HTTPS_PORT"], values["URL_PORT"]), ("80", "443", ""))
                secrets = [values[name] for name in SECRETS]
                self.assertEqual(len(set(secrets)), len(SECRETS))
                for secret in secrets:
                    self.assertRegex(secret, r"^[0-9a-f]{48,64}$")
                    self.assertNotIn(secret, result.stdout + result.stderr)
                self.assertNotIn("OPERATOR_EMAIL", values)  # recorded only once the operator exists
                # The realms first; then the Traefik of the other two modes goes, then everything else.
                others = " ".join("traefik-" + other for other in TLS_MODES if other != mode)
                steps = [result.stdout.index("+ docker compose -p pc-compose-test " + step) for step in
                         ("up -d keycloak-config", "rm -sf " + others, "up -d --remove-orphans")]
                self.assertEqual(steps, sorted(steps))
                self.assertFalse((install.dir / "cf-token").exists())
                self.assertNotIn("render-only-token", result.stdout + result.stderr)
                # Only internal has a certificate of its own, and a dry run only says so.
                self.assertEqual("+ openssl: keep or issue traefik-tls/portal.pem" in result.stdout, mode == "internal")
                self.assertEqual([p.name for p in install.dir.glob("portal-ca.*")] + [p.name for p in install.dir.glob("traefik-tls")], [])
                self.assertNotIn("PORTAL_CERT_SHA256", values)
                # The next steps lead to the setup page; only a self-signed certificate needs ISO seeds.
                self.assertIn("System -> Platform setup", result.stdout)
                self.assertEqual('choose "On an ISO" in Platform setup -> Network' in result.stdout, mode == "internal")
                self.check_compose_model(install, mode, values)

    def compose_model(self, install, mode):
        """The model Compose builds from the dry run's preview; None without the Compose plugin."""
        if not shutil.which("docker") or subprocess.run(["docker", "compose", "version"], capture_output=True).returncode:
            if os.environ.get("CI"):
                self.fail("the Docker Compose plugin is required in CI")
            return None
        # .env selects the TLS profile; "setup" adds the realm import the script runs by name.
        result = subprocess.run(["docker", "compose", "--env-file", DRY, "--profile", mode, "--profile", "setup",
                                 "config", "--format", "json"],
                                cwd=install.dir, capture_output=True, text=True, timeout=60,
                                env={k: v for k, v in os.environ.items() if not k.startswith(("COMPOSE_", "PROXCLOUD_"))})
        self.assertEqual(result.returncode, 0, result.stderr)
        return json.loads(result.stdout)

    def check_compose_model(self, install, mode, values):
        model = self.compose_model(install, mode)
        if model is None:
            return  # no Compose plugin: the .env checks above still ran
        self.assertEqual(model["name"], "pc-compose-test")
        services = model["services"]
        self.assertEqual(set(services), {"traefik-" + mode, "postgres", "keycloak", "keycloak-config", "seed",
                                         "api", "web", "admin"})
        traefik = services["traefik-" + mode]
        command = " ".join(traefik["command"])
        self.assertEqual(sorted((p["published"], p["target"]) for p in traefik["ports"]), [("443", 443), ("80", 80)])
        self.assertIn("Label(`com.docker.compose.project`,`pc-compose-test`)", command)
        self.assertEqual("certresolver=le" in command, mode != "internal")
        self.assertEqual("acme.email=acme@example.com" in command, mode != "internal")
        self.assertEqual("httpchallenge.entrypoint=web" in command, mode == "acme-http")
        self.assertEqual("dnschallenge.provider=cloudflare" in command, mode == "acme-dns-cloudflare")
        self.assertEqual("--certificatesresolvers.le.acme.dnschallenge.propagation.disableanschecks=false" in traefik["command"],
                         mode == "acme-dns-cloudflare")
        self.assertEqual("--certificatesresolvers.le.acme.dnschallenge.propagation.delaybeforechecks=0s" in traefik["command"],
                         mode == "acme-dns-cloudflare")
        self.assertNotIn("disableanschecks=true", command)
        self.assertEqual("secrets" in traefik, mode == "acme-dns-cloudflare")
        volumes = sorted((Path(v["source"]).name, v["target"]) for v in traefik["volumes"])
        if mode == "internal":
            # The certificate proxcloud-up.sh issues, by Traefik's file provider; never the CA's key.
            self.assertIn("--providers.file.filename=/etc/traefik/internal.yaml", traefik["command"])
            self.assertEqual(volumes, [("docker.sock", "/var/run/docker.sock"),
                                       ("traefik-internal.yaml", "/etc/traefik/internal.yaml"), ("traefik-tls", "/etc/traefik/tls")])
            self.assertTrue(all(v.get("read_only") for v in traefik["volumes"]))
            self.assertEqual(traefik["labels"], {"proxcloud.portal-cert-sha256": ""})  # a dry run issues nothing
        else:
            # The ACME modes as before this change.
            self.assertEqual(volumes, [("docker.sock", "/var/run/docker.sock"), ("traefik-acme", "/acme")])
            self.assertNotIn("providers.file", command)
            self.assertNotIn("labels", traefik)
        for name in ("api", "web", "admin", "seed"):
            self.assertTrue(services[name]["image"].endswith(":" + values["PROXCLOUD_VERSION"]))
        # The API does not wait for a healthy Keycloak (it asks again by itself): with that wait a
        # plain "up -d" while Keycloak is unhealthy leaves every replaced container not started.
        self.assertEqual(services["api"]["depends_on"]["keycloak"]["condition"], "service_started")
        # Nor do the consoles wait for a healthy API: an upgrade would keep them away as long as it is.
        for name in ("web", "admin"):
            self.assertEqual(services[name]["depends_on"]["api"]["condition"], "service_started", name)
        api = services["api"]["environment"]
        self.assertEqual(api["PROXCLOUD_SELF_UI_BASE_URL"], "https://app.cloud.example.com")
        self.assertEqual(api["AUTH_MAIN_OAUTH2_ISSUER_URI"], "https://id.cloud.example.com/realms/clients")
        self.assertEqual(api["AUTH_ADMIN_OAUTH2_ISSUER_URI"], "https://id.cloud.example.com/realms/master")
        self.assertEqual(api["PROXCLOUD_ENCRYPTION_DEFAULT_KEY"], values["ENCRYPTION_KEY"])
        for _, variable in FEATURES.values():
            self.assertEqual(api[variable], "false")
        self.assertEqual(api["PROXCLOUD_TEMPLATE_UPDATES_CATALOG"], "follow")
        self.assertEqual(api["PROXCLOUD_TEMPLATE_UPDATES_CATALOG_DIGEST"], "")
        self.assertEqual(api["PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY"], "")
        self.assertEqual((api["PROXCLOUD_UPDATE_CHECK"], api["DO_NOT_TRACK"], api["PROXCLOUD_INSTALL_METHOD"]),
                         ("on", "", "compose"))
        self.assertEqual(services["keycloak"]["environment"]["KC_HOSTNAME"], "https://id.cloud.example.com")
        config = services["keycloak-config"]["environment"]
        self.assertEqual(config["PROXCLOUD_SELF_ADMIN_BASE_URL"], "https://admin.cloud.example.com")
        self.assertEqual(config["PROXCLOUD_SSO_KC_CLIENT_SECRET"], api["PROXCLOUD_SSO_KC_CLIENT_SECRET"])
        self.assertEqual(services["admin"]["labels"]["traefik.http.routers.admin.rule"], "Host(`admin.cloud.example.com`)")
        for name, service in services.items():
            self.assertEqual(service["logging"]["options"]["max-size"], "10m", name)
        # Without --cluster-gateway the API publishes nothing and serves no gateway.
        self.assertNotIn("ports", services["api"])
        self.assertNotIn("PROXCLOUD_CSI_GATEWAY_ADDR", api)
        self.assertEqual(values["COMPOSE_FILE"], "compose.yaml")

    def test_cluster_gateway_publishes_on_its_address_and_is_kept_until_turned_off(self):
        install = Install(self)
        result = install.install(*BASE, "--tls", "internal", *GATEWAY, "--cluster-gateway", "192.0.2.7")
        self.assertEqual(result.returncode, 0, result.stderr)
        values = read_env(install.dir)
        self.assertEqual((values["CLUSTER_GATEWAY_ADDRESS"], values["COMPOSE_FILE"]),
                         ("192.0.2.7", "compose.yaml:compose.cluster-gateway.yaml"))
        self.assertRegex(result.stdout, r"Cluster gateway +on: https://192\.0\.2\.7:8444")
        model = self.compose_model(install, "internal")
        if model is not None:
            api = model["services"]["api"]
            self.assertEqual([(p["host_ip"], p["published"], p["target"]) for p in api["ports"]], [("192.0.2.7", "8444", 8444)])
            env = api["environment"]
            self.assertEqual((env["PROXCLOUD_CSI_GATEWAY_ADDR"], env["PROXCLOUD_CSI_GATEWAY_URL"], env["PROXCLOUD_CSI_GATEWAY_SELF_SIGNED"]),
                             (":8444", "https://192.0.2.7:8444", "true"))
            self.assertRegex(env["PROXCLOUD_LB_CONTROLLER_IMAGE"], r"^ghcr\.io/mutex-solutions/proxcloud-api:v\d+\.\d+\.\d+")
            self.assertEqual([(v["type"], v["target"]) for v in api["volumes"]], [("volume", "/var/lib/proxcloud/gateway")])
            self.assertEqual(sorted((p["published"], p["target"]) for p in model["services"]["traefik-internal"]["ports"]),
                             [("443", 443), ("80", 80)])
        install.adopt()
        again = install.install(*BASE, "--tls", "internal", *GATEWAY)
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertEqual(read_env(install.dir)["CLUSTER_GATEWAY_ADDRESS"], "192.0.2.7")  # kept without the flag
        install.adopt()
        off = install.install(*BASE, "--tls", "internal", *GATEWAY, "--no-cluster-gateway")
        self.assertEqual(off.returncode, 0, off.stderr)
        values = read_env(install.dir)
        self.assertNotIn("CLUSTER_GATEWAY_ADDRESS", values)
        self.assertEqual(values["COMPOSE_FILE"], "compose.yaml")
        self.assertRegex(off.stdout, r"Cluster gateway +off")
        model = self.compose_model(install, "internal")
        if model is not None:
            self.assertNotIn("ports", model["services"]["api"])

    def test_cluster_gateway_needs_an_ipv4_address_and_v0_11_0(self):
        for bad in ("0.0.0.0", "256.1.1.1", "10.0.0.01", "gw.example.com", "2001:db8::1", "10.0.0"):
            with self.subTest(address=bad):
                result = Install(self).install(*BASE, "--tls", "internal", *GATEWAY, "--cluster-gateway", bad)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("invalid --cluster-gateway", result.stderr)
        old = Install(self).install(*BASE, "--tls", "internal", "--version", "v0.10.2", "--cluster-gateway", "192.0.2.7")
        self.assertNotEqual(old.returncode, 0)
        self.assertIn("--cluster-gateway needs ProxCloud v0.11.0 or later", old.stderr)
        for version in ("v0.11.0-rc.1", "v0.12.0", "dev-0123abc"):
            with self.subTest(version=version):
                result = Install(self).install(*BASE, "--tls", "internal", "--version", version, "--cluster-gateway", "192.0.2.7")
                self.assertEqual(result.returncode, 0, result.stderr)
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal", *GATEWAY).returncode, 0)
        install.adopt()
        for command in ("status", "upgrade", "backup"):
            refused = install.run(command, "--cluster-gateway", "192.0.2.7", "--dry-run")
            self.assertNotEqual(refused.returncode, 0)
            self.assertIn("%s does not take --cluster-gateway" % command, refused.stderr)

    MANAGED = (*BASE, "--tls", "internal", *GATEWAY, "--managed-services")
    COMMAND = "./proxcloud-up.sh install --cluster-gateway <address>"

    def gateway(self, install):
        return read_env(install.dir).get("CLUSTER_GATEWAY_ADDRESS")

    def test_turning_managed_services_on_takes_a_private_address_without_a_terminal(self):
        install = Install(self)
        result = install.install(*self.MANAGED, env={"FAKE_SOURCE": "10.20.0.5"})
        self.assertEqual((result.returncode, self.gateway(install)), (0, "10.20.0.5"), result.stderr)
        self.assertIn("goes on 10.20.0.5:8444, this host's own address (--no-cluster-gateway leaves it off", result.stdout)
        self.assertIn("a host firewall such as ufw may not cover it", result.stdout)
        # Never a public address, and nothing to guess from: said, with the command, and the install goes on.
        for source in ("203.0.113.9", "172.32.0.1", "100.64.0.9", ""):
            with self.subTest(source=source):
                install = Install(self)
                result = install.install(*self.MANAGED, env={"FAKE_SOURCE": source})
                self.assertEqual((result.returncode, self.gateway(install)), (0, None), result.stderr)
                self.assertIn("(%s) is not a private one" % (source or "not found"), result.stderr)
                self.assertIn(self.COMMAND, result.stderr)
        # Said no, named one, or a release that has no gateway: nothing is chosen.
        for args, want in ((("--no-cluster-gateway",), None), (("--cluster-gateway", "10.20.0.6"), "10.20.0.6"), (("--version", "v0.10.2"), None)):
            with self.subTest(args=args):
                install = Install(self)
                result = install.install(*self.MANAGED, *args, env={"FAKE_SOURCE": "10.20.0.5"})
                self.assertEqual((result.returncode, self.gateway(install)), (0, want), result.stderr)
                self.assertNotIn("this host's own address", result.stdout + result.stderr)
        # Without managed services nobody is asked and nothing is chosen.
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal", *GATEWAY, env={"FAKE_SOURCE": "10.20.0.5"}).returncode, 0)
        self.assertIsNone(self.gateway(install))

    def test_a_managed_site_without_a_gateway_keeps_its_choice(self):
        install = Install(self)
        self.assertEqual(install.install(*self.MANAGED, "--no-cluster-gateway").returncode, 0)
        install.adopt()
        for args in ((), ("--managed-services",)):
            again = install.install(*BASE, "--tls", "internal", *GATEWAY, *args, env={"FAKE_SOURCE": "10.20.0.5"})
            self.assertEqual((again.returncode, self.gateway(install)), (0, None), again.stderr)
            self.assertEqual(len([line for line in (again.stdout + again.stderr).splitlines() if self.COMMAND in line]), 1)
        upgrade = install.run("upgrade", "v0.12.0", "--dry-run")
        self.assertEqual((upgrade.returncode, self.gateway(install)), (0, None), upgrade.stderr)
        self.assertEqual(len([line for line in upgrade.stdout.splitlines() if self.COMMAND in line]), 1)

    def test_turning_managed_services_on_asks_for_the_gateway_on_a_terminal(self):
        for typed, source, want in (("\n", "10.20.0.5", "10.20.0.5"), ("10.20.0.6\n", "10.20.0.5", "10.20.0.6"),
                                    ("none\n", "10.20.0.5", None), ("\n", "203.0.113.9", None), ("gw\n10.20.0.6\n", "", "10.20.0.6")):
            with self.subTest(typed=typed, source=source):
                install = Install(self)
                result = install.install(*self.MANAGED, env={"FAKE_SOURCE": source}, typed=typed)
                self.assertEqual((result.returncode, self.gateway(install)), (0, want), result.stderr)
                self.assertIn("Docker publishes the port to everyone who", result.stderr)
                self.assertNotIn("203.0.113.9", result.stderr)
                self.assertEqual(self.COMMAND in result.stderr, want is None)

    def test_a_new_gateway_address_must_be_this_hosts(self):
        args = ("install", "--project-name", "pc-compose-test", *BASE, "--tls", "internal", *GATEWAY)
        install = Install(self)
        result = install.real(*args, "--cluster-gateway", "10.20.0.5", env={"FAKE_ADDRESSES": "192.0.2.7 10.20.0.50"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("--cluster-gateway 10.20.0.5 is not an address of this host (it has: 192.0.2.7 10.20.0.50)", result.stderr)
        self.assertFalse((install.dir / ".env").exists())
        self.assertFalse([call for call in install.calls() if " up " in call])

    def test_moving_or_dropping_the_gateway_warns_about_the_clusters(self):
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal", *GATEWAY, "--cluster-gateway", "10.20.0.5").returncode, 0)
        install.adopt()
        warning = "the clusters made so far keep calling https://10.20.0.5:8444"
        for args, warned in ((("--cluster-gateway", "10.20.0.6"), True), (("--no-cluster-gateway",), True), ((), False), (("--cluster-gateway", "10.20.0.5"), False)):
            with self.subTest(args=args):
                result = install.install(*BASE, "--tls", "internal", *GATEWAY, *args)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(warning in result.stderr, warned)

    def test_the_update_check_is_said_before_the_first_start_of_a_new_installation(self):
        args = ("install", "--project-name", "pc-compose-test", *BASE, "--tls", "internal")
        now, later = "when it first starts and then once a day", "24 hours after its first start and then once a day"
        for version, said in (("v0.18.0", now), ("v0.18.0-rc.1", now), ("v1.0.0", now), ("v0.17.1", later),
                              ("v0.17.0", None), ("dev-f6a9a11", None)):
            with self.subTest(version=version):
                out = Install(self).install(*BASE, "--tls", "internal", "--version", version).stdout
                self.assertEqual([when for when in (now, later) if when in out], [said] if said else [])
                self.assertEqual("Update check:" in out, bool(said))

        install = Install(self)
        first = install.real(*args)
        self.assertEqual(first.returncode, 0, first.stderr)
        (line,) = [line for line in first.stdout.splitlines() if line.startswith("Update check:")]
        for part in ("counts installations", "UPDATE_CHECK=off"):
            self.assertIn(part, line)
        self.assertLess(first.stdout.index(line), first.stdout.index("Waiting for Keycloak"))  # nothing has started yet
        self.assertNotIn("Update check:", install.real(*args).stdout)  # an installation that has started once

    def test_what_the_script_says_of_the_update_check_is_what_the_api_gets(self):
        # .env is written by hand here: the script reads it as Compose does.
        for lines, shell, sends in (
                ("", None, True), ("UPDATE_CHECK=off", None, False), ("UPDATE_CHECK=log", None, False),
                ("UPDATE_CHECK=on # daily", None, True), ('UPDATE_CHECK="on"', None, True), ("UPDATE_CHECK='ON'  ", None, True),
                ("UPDATE_CHECK=off  # not here", None, False), ('UPDATE_CHECK="off" # not here', None, False),
                ("UPDATE_CHECK=", None, True), ("UPDATE_CHECK=never", None, False), ("export UPDATE_CHECK=off", None, False),
                ("UPDATE_CHECK=off\nexport UPDATE_CHECK=on", None, True), ("WANT=on\nUPDATE_CHECK=$WANT", None, True),
                ("DO_NOT_TRACK=1", None, False), ("DO_NOT_TRACK=0", None, True), ("DO_NOT_TRACK=", None, True),
                ('DO_NOT_TRACK="false" # yet', None, True),
                # Exported in the shell it is written to .env, whatever stood there. The next run may not have it.
                ("", "1", False), ("DO_NOT_TRACK=", "1", False), ("DO_NOT_TRACK=0", "true", False),
                ("UPDATE_CHECK=on", "1", False), ("", "0", True), ("DO_NOT_TRACK=1", "0", False)):
            with self.subTest(lines=lines, shell=shell):
                install = Install(self)
                (install.dir / ".env").write_text(lines + "\n")
                result = install.install(*BASE, "--tls", "internal", env={"DO_NOT_TRACK": shell} if shell else None)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual("Update check:" in result.stdout, sends)
                self.assertEqual("DO_NOT_TRACK is set in this shell" in result.stdout,
                                 shell not in (None, "0") and "DO_NOT_TRACK=1" in (install.dir / DRY).read_text())
                if model := self.compose_model(install, "internal"):
                    api = model["services"]["api"]["environment"]
                    # As the API reads the two (updateCheckMode, internal/config).
                    self.assertEqual(api["PROXCLOUD_UPDATE_CHECK"].lower() in ("", "on", "true", "1", "yes")
                                     and api["DO_NOT_TRACK"].lower() in ("", "0", "false"), sends, api)

    def test_do_not_track_of_the_shell_holds_for_an_upgrade_and_after_it(self):
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal", "--version", "v0.17.0").returncode, 0)
        install.adopt()
        self.assertIn("DO_NOT_TRACK is set in this shell",
                      install.run("upgrade", "v0.18.0", "--dry-run", env={"DO_NOT_TRACK": "1"}).stdout)
        self.assertEqual(read_env(install.dir)["DO_NOT_TRACK"], "1")

    def test_rerun_keeps_secrets_and_applies_changed_settings(self):
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal").returncode, 0)
        install.adopt()
        before = read_env(install.dir)
        # A dry run creates no operator, so the email is still asked for; the rest comes from .env.
        again = install.install("--admin-host", "ops.example.com", "--https-port", "18443", "--http-port", "18080",
                                "--version", "v9.8.7", "--operator-email", "ops@example.com")
        self.assertEqual(again.returncode, 0, again.stderr)
        after = read_env(install.dir)
        for name in SECRETS:
            self.assertEqual(after[name], before[name])
        self.assertEqual(read_env(install.dir, ".env"), before)  # the dry run left the install's .env alone
        self.assertEqual(after["ADMIN_HOST"], "ops.example.com")
        self.assertEqual(after["APP_HOST"], "app.cloud.example.com")  # kept from .env without --domain
        self.assertEqual((after["HTTPS_PORT"], after["URL_PORT"], after["PROXCLOUD_VERSION"]), ("18443", ":18443", "v9.8.7"))
        lines = (install.dir / DRY).read_text().splitlines()
        keys = [line.split("=")[0] for line in lines if line and not line.startswith("#")]
        self.assertEqual(len(keys), len(set(keys)))

    def test_optional_features_are_set_by_flag_and_kept_by_a_rerun_without_it(self):
        # Each step is one more dry run on the same install, adopted afterwards: (flags, expected values
        # of template updates, scheduler and managed services, in FEATURES order).
        on, off = "true", "false"
        steps = [
            ((), (off, off, off)),  # a first install: all off, all written
            (("--template-updates",), (on, off, off)),
            (("--scheduler",), (on, on, off)),  # the other one is kept
            ((), (on, on, off)),  # a plain re-run turns nothing off
            (("--admin-host", "ops.example.com"), (on, on, off)),
            (("--no-scheduler",), (on, off, off)),
            (("--no-template-updates", "--scheduler"), (off, on, off)),
            (("--scheduler", "--no-scheduler"), (off, off, off)),  # the last one wins
            (("--managed-services",), (on, off, on)),  # implies template updates
            ((), (on, off, on)),
            (("--no-managed-services",), (on, off, off)),  # template updates stay on
            (("--no-template-updates", "--managed-services", "--no-managed-services"), (off, off, off)),
        ]
        install = Install(self)
        for flags, states in steps:
            expected = dict(zip(FEATURES, states))
            with self.subTest(flags=flags):
                result = install.install(*BASE, "--tls", "internal", *PLATFORM, *flags)
                self.assertEqual(result.returncode, 0, result.stderr)
                values = read_env(install.dir)
                self.assertEqual({flag: values[key] for flag, (key, _) in FEATURES.items()}, expected)
                # The dry run says what the real run would start with.
                self.assertRegex(result.stdout, r"Job scheduler +%s\b" % ("on" if expected["scheduler"] == on else "off"))
                self.assertRegex(result.stdout,
                                 r"Template updates +%s\b" % ("on" if expected["template-updates"] == on else "off"))
                self.assertRegex(result.stdout,
                                 r"Managed services +%s\b" % ("on" if expected["managed-services"] == on else "off"))
                model = self.compose_model(install, "internal")
                if model is not None:
                    api = model["services"]["api"]["environment"]
                    self.assertEqual({flag: api[variable] for flag, (_, variable) in FEATURES.items()}, expected)
                install.adopt()

    def test_maintenance_jobs_are_on_unless_turned_off_and_a_rerun_keeps_the_choice(self):
        install = Install(self)
        for flags, on in (((), True), (("--no-maintenance", "--no-scheduler"), False), ((), False), (("--scheduler",), False),
                          (("--maintenance",), True)):
            with self.subTest(flags=flags):
                result = install.install(*BASE, "--tls", "internal", *PLATFORM, *flags)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(read_env(install.dir)["JOBS_MAINTENANCE_ENABLED"], str(on).lower())
                self.assertEqual("Maintenance jobs  OFF" in result.stdout, not on)
                model = self.compose_model(install, "internal")
                if model is not None:
                    self.assertEqual(model["services"]["api"]["environment"]["PROXCLOUD_JOBS_MAINTENANCE_ENABLED"], str(on).lower())
                install.adopt()
        # The .env of an install older than the switch has no such key: on.
        env = install.dir / ".env"
        env.write_text("".join(line for line in env.read_text().splitlines(True) if not line.startswith("JOBS_MAINTENANCE_ENABLED=")))
        upgrade = install.run("upgrade", "v9.9.9", "--dry-run")
        self.assertEqual(upgrade.returncode, 0, upgrade.stderr)
        model = self.compose_model(install, "internal")
        if model is not None:
            self.assertEqual(model["services"]["api"]["environment"]["PROXCLOUD_JOBS_MAINTENANCE_ENABLED"], "true")
        refused = install.run("upgrade", "--no-maintenance", "--dry-run")
        self.assertNotEqual(refused.returncode, 0)

    def test_optional_features_survive_an_upgrade_and_belong_to_install_only(self):
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal", *PLATFORM, "--scheduler", "--managed-services").returncode, 0)
        install.adopt()
        upgrade = install.run("upgrade", "v9.9.9", "--dry-run")
        self.assertEqual(upgrade.returncode, 0, upgrade.stderr)
        values = read_env(install.dir)
        self.assertEqual([values[key] for key, _ in FEATURES.values()], ["true", "true", "true"])
        for command, flag in (("status", "--scheduler"), ("upgrade", "--no-scheduler"), ("backup", "--template-updates"),
                              ("status", "--managed-services"), ("upgrade", "--no-managed-services")):
            with self.subTest(command=command, flag=flag):
                refused = install.run(command, flag, "--dry-run")
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn("%s does not take %s" % (command, flag), refused.stderr)

    def test_the_authoritative_name_server_check_is_switched_by_flag_and_kept(self):
        dns = ("--tls", "acme-dns-cloudflare", "--acme-email", "acme@example.com")
        env = {"CF_DNS_API_TOKEN": "render-only-token"}
        flag = "--certificatesresolvers.le.acme.dnschallenge.propagation."
        install = Install(self)

        def step(*flags, expected):
            # Off, Let's Encrypt would be asked at once and find no record yet (NXDOMAIN): a 60 s wait goes with it.
            delay = "60s" if expected == "true" else "0s"
            result = install.install(*BASE, *dns, *flags, env=env)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(read_env(install.dir)["ACME_DNS_DISABLE_ANS_CHECKS"], expected)
            self.assertEqual(read_env(install.dir)["ACME_DNS_DELAY_BEFORE_CHECKS"], delay)
            self.assertRegex(result.stdout, r"DNS-01 check +%s" % ("not at" if expected == "true" else "at"))
            model = self.compose_model(install, "acme-dns-cloudflare")
            if model is not None:
                command = model["services"]["traefik-acme-dns-cloudflare"]["command"]
                self.assertEqual([c for c in command if c.startswith(flag)],
                                 [flag + "disableanschecks=" + expected, flag + "delaybeforechecks=" + delay])
            install.adopt()

        step(expected="false")  # off by default, and written
        step("--acme-dns-disable-ans-checks", expected="true")
        step(expected="true")  # a re-run without the flag keeps it
        upgrade = install.run("upgrade", "v9.9.9", "--dry-run")
        self.assertEqual(upgrade.returncode, 0, upgrade.stderr)
        self.assertEqual(read_env(install.dir)["ACME_DNS_DISABLE_ANS_CHECKS"], "true")  # and so does an upgrade
        self.assertEqual(read_env(install.dir)["ACME_DNS_DELAY_BEFORE_CHECKS"], "60s")
        step("--no-acme-dns-disable-ans-checks", expected="false")
        # Only the DNS-01 mode has the check, and only install takes the flag.
        other = Install(self).install(*BASE, "--tls", "internal", "--acme-dns-disable-ans-checks")
        self.assertNotEqual(other.returncode, 0)
        self.assertIn("--acme-dns-disable-ans-checks belongs to --tls acme-dns-cloudflare", other.stderr)
        for command in ("status", "upgrade", "backup"):
            with self.subTest(command=command):
                refused = install.run(command, "--acme-dns-disable-ans-checks", "--dry-run")
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn("%s does not take --acme-dns-disable-ans-checks" % command, refused.stderr)
        (install.dir / ".env").write_text((install.dir / ".env").read_text().replace(
            "ACME_DNS_DISABLE_ANS_CHECKS=false", "ACME_DNS_DISABLE_ANS_CHECKS=yes"))
        bad = install.install(*BASE, *dns, env=env)
        self.assertNotEqual(bad.returncode, 0)
        self.assertIn("invalid ACME_DNS_DISABLE_ANS_CHECKS 'yes' in .env", bad.stderr)

    def test_the_scheduler_needs_a_release_after_v0_6_0(self):
        # Up to v0.6.0 the API also mounts its unauthenticated /debug/* job triggers on the management
        # port whenever the scheduler is on (CHANGELOG, Security): the script starts none of them with it.
        for version, allowed in (("v0.4.0-rc.1", False), ("v0.6.0", False), ("v0.6.0-rc.1", False),
                                 ("v0.6.1", True), ("v0.7.0-rc.1", True), ("v0.10.0", True)):
            with self.subTest(version=version):
                install = Install(self)
                result = install.install(*BASE, "--tls", "internal", "--version", version, "--scheduler")
                if allowed:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    continue
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("the job scheduler needs a ProxCloud release after v0.6.0", result.stderr)
                self.assertFalse((install.dir / DRY).exists())
                self.assertEqual(install.install(*BASE, "--tls", "internal", "--version", version).returncode, 0)
        # The scheduler stays on across an upgrade, so an upgrade cannot go back to one of them either.
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal", *LATER, "--scheduler").returncode, 0)
        install.adopt()
        refused = install.run("upgrade", "v0.6.0", "--dry-run")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("the job scheduler needs a ProxCloud release after v0.6.0", refused.stderr)
        self.assertNotIn("+ docker", refused.stdout)

    def test_managed_services_need_v0_8_0_or_later(self):
        # The platform API (PROXCLOUD_PLATFORM_ENABLED, the Managed services page) arrives in v0.8.0. An
        # older API ignores the variable: the switch would read as on while nothing can run.
        for version, allowed in (("v0.6.1", False), ("v0.7.0", False), ("v0.7.9", False), ("v0.8.0-rc.1", True),
                                 ("v0.8.0", True), ("v0.10.0", True)):
            with self.subTest(version=version):
                install = Install(self)
                result = install.install(*BASE, "--tls", "internal", "--version", version, "--managed-services")
                if allowed:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    continue
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("managed services need ProxCloud v0.8.0 or later", result.stderr)
                self.assertFalse((install.dir / DRY).exists())
        # Recorded on, the switch also stops an upgrade back to such a release; recorded off, it does not.
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal", *PLATFORM, "--managed-services").returncode, 0)
        install.adopt()
        refused = install.run("upgrade", "v0.7.9", "--dry-run")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("managed services need ProxCloud v0.8.0 or later", refused.stderr)
        self.assertNotIn("+ docker", refused.stdout)
        self.assertEqual(install.install(*BASE, "--tls", "internal", *PLATFORM, "--no-managed-services").returncode, 0)
        install.adopt()
        self.assertEqual(install.run("upgrade", "v0.7.9", "--dry-run").returncode, 0)

    def test_a_dev_build_of_main_installs_and_upgrades_with_a_warning(self):
        # CI publishes dev-<short sha> on every push to main: the only images with the platform API before
        # v0.8.0 is cut. Lab M0 had to edit .env by hand, after which every script command died on the version.
        install = Install(self)
        result = install.install(*BASE, "--tls", "internal", "--version", "dev-f6a9a11", "--managed-services")
        self.assertEqual(result.returncode, 0, result.stderr)
        # The script cannot tell main from a release branch by the tag: the warning names neither.
        self.assertIn("warning: dev-f6a9a11 is a development build, not a release", result.stderr)
        self.assertNotIn("of main", result.stderr)
        self.assertIn("not for production", result.stderr)
        values = read_env(install.dir)
        self.assertEqual((values["PROXCLOUD_VERSION"], values["PLATFORM_ENABLED"]), ("dev-f6a9a11", "true"))
        install.adopt()
        # .env names a dev build: the later commands still run, and an upgrade to the next build too.
        self.assertEqual(install.run("status", "--dry-run").returncode, 0)
        rerun = install.install(*BASE, "--tls", "internal")
        self.assertEqual(rerun.returncode, 0, rerun.stderr)
        self.assertIn("not for production", rerun.stderr)
        upgrade = install.run("upgrade", "dev-0123456789abcdef0123456789abcdef01234567", "--dry-run")
        self.assertEqual(upgrade.returncode, 0, upgrade.stderr)
        self.assertIn("not for production", upgrade.stderr)
        # A release prints no such line.
        self.assertNotIn("development build", Install(self).install(*BASE, "--tls", "internal", *PLATFORM).stderr)
        # Nothing else passes as a version: no other tag, and nothing the shell or Compose would read as more.
        for bad in ("dev-", "dev-f6a9a1", "dev-F6A9A11", "dev-main", "dev-f6a9a11-x", "dev-f6a9a11 x", "latest",
                    "dev-f6a9a11@sha256:" + "0" * 64, "xdev-f6a9a11"):
            with self.subTest(version=bad):
                refused = Install(self).install(*BASE, "--tls", "internal", "--version", bad)
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn("invalid version", refused.stderr)
                self.assertIn("invalid version", install.run("upgrade", bad, "--dry-run").stderr)
        # Nor under the operator's locale: there [0-9a-f] and [0-9] also match letters and digits outside ASCII.
        # (Where en_US.UTF-8 is not installed bash falls back to C and these pass either way.)
        for bad in ("dev-ééééééé", "dev-àbcdef1", "v0.٨.0"):
            with self.subTest(version=bad):
                refused = Install(self).install(*BASE, "--tls", "internal", "--version", bad,
                                                env={"LC_ALL": "en_US.UTF-8"})
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn("invalid version", refused.stderr)
        # Back to a release: the managed-services floor still holds (the dev .env has them on), a release
        # that has the platform API is accepted without the development build warning.
        refused = install.run("upgrade", "v0.7.0", "--dry-run")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("managed services need ProxCloud v0.8.0", refused.stderr)
        self.assertNotIn("+ docker", refused.stdout)
        for release in ("v0.8.0", "v0.8.0-rc.1"):
            with self.subTest(version=release):
                upgrade = install.run("upgrade", release, "--dry-run")
                self.assertEqual(upgrade.returncode, 0, upgrade.stderr)
                self.assertNotIn("development build", upgrade.stderr)
        # The scheduler stays refused: a dev build cannot be placed after v0.6.0, whose API serves the
        # unauthenticated job triggers with the scheduler on.
        refused = Install(self).install(*BASE, "--tls", "internal", "--version", "dev-f6a9a11", "--scheduler")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("the job scheduler is not offered on a pre-release build", refused.stderr)
        refused = install.install(*BASE, "--tls", "internal", "--scheduler")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("the job scheduler is not offered on a pre-release build", refused.stderr)
        scheduled = Install(self)
        self.assertEqual(scheduled.install(*BASE, "--tls", "internal", *LATER, "--scheduler").returncode, 0)
        scheduled.adopt()
        refused = scheduled.run("upgrade", "dev-f6a9a11", "--dry-run")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("the job scheduler is not offered on a pre-release build", refused.stderr)
        self.assertNotIn("+ docker", refused.stdout)

    def test_managed_services_do_not_run_without_template_updates(self):
        # The platform job imports its node images through template updates.
        install = Install(self)
        args = (*BASE, "--tls", "internal", *PLATFORM)
        for flags in (("--managed-services", "--no-template-updates"), ("--no-template-updates", "--managed-services")):
            with self.subTest(flags=flags):
                refused = install.install(*args, *flags)
                self.assertNotEqual(refused.returncode, 0)
                self.assertIn("managed services need template updates", refused.stderr)
                self.assertFalse((install.dir / DRY).exists())
        result = install.install(*args, "--managed-services")
        self.assertEqual(result.returncode, 0, result.stderr)
        # The summary must not offer the flag that is refused below.
        self.assertRegex(result.stdout, r"Template updates +on \(needed by managed services\)")
        self.assertNotIn("--no-template-updates", result.stdout)
        install.adopt()
        # Recorded on, a later --no-template-updates alone is refused as well; with both off it passes.
        refused = install.install(*args, "--no-template-updates")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("managed services need template updates", refused.stderr)
        self.assertNotIn("+ docker", refused.stdout)
        self.assertEqual(install.install(*args, "--no-template-updates", "--no-managed-services").returncode, 0)
        self.assertEqual([read_env(install.dir)[key] for key, _ in FEATURES.values()], ["false", "false", "false"])

    def test_a_feature_value_edited_by_hand_must_be_true_or_false(self):
        for flag, (key, _) in FEATURES.items():
            for value in ("yes", "TRUE", "1"):
                with self.subTest(key=key, value=value):
                    install = Install(self)
                    self.assertEqual(install.install(*BASE, "--tls", "internal").returncode, 0)
                    install.adopt()
                    env = install.dir / ".env"
                    env.write_text(env.read_text().replace("%s=false" % key, "%s=%s" % (key, value)))
                    refused = install.install(*BASE, "--tls", "internal")
                    self.assertNotEqual(refused.returncode, 0)
                    self.assertIn("invalid %s '%s'" % (key, value), refused.stderr)
                    self.assertNotIn("+ docker", refused.stdout)
                    # The flag is the way out, in either direction.
                    self.assertEqual(install.install(*BASE, "--tls", "internal", "--no-" + flag).returncode, 0)
                    self.assertEqual(read_env(install.dir)[key], "false")

    def test_environment_and_single_hostnames_work_without_flags(self):
        install = Install(self)
        result = install.install(env={
            "PROXCLOUD_APP_HOST": "Portal.Example.com", "PROXCLOUD_ADMIN_HOST": "ops.example.com",
            "PROXCLOUD_API_HOST": "api.example.com", "PROXCLOUD_AUTH_HOST": "login.example.com",
            "PROXCLOUD_TLS_MODE": "acme-http", "PROXCLOUD_ACME_EMAIL": "acme@example.com",
            "PROXCLOUD_OPERATOR_EMAIL": "ops@example.com"})
        self.assertEqual(result.returncode, 0, result.stderr)
        values = read_env(install.dir)
        self.assertEqual((values["APP_HOST"], values["AUTH_HOST"], values["ACME_EMAIL"]),
                         ("portal.example.com", "login.example.com", "acme@example.com"))

    def test_missing_or_invalid_input_fails_without_prompting(self):
        cases = [
            ((), "missing: --tls --app-host --admin-host --api-host --auth-host --operator-email"),
            ((*BASE, "--tls", "acme-http"), "missing: --acme-email"),
            ((*BASE, "--tls", "acme-dns-cloudflare", "--acme-email", "a@example.com"), "--cloudflare-token-file"),
            ((*BASE, "--tls", "letsencrypt"), "invalid TLS mode"),
            ((*BASE, "--tls", "internal", "--app-host", "bad host"), "invalid hostname"),
            ((*BASE, "--tls", "internal", "--app-host", "localhost"), "invalid hostname"),
            ((*BASE, "--tls", "internal", "--api-host", "app.cloud.example.com"), "must differ"),
            ((*BASE, "--tls", "internal", "--https-port", "70000"), "invalid --https-port"),
            ((*BASE, "--tls", "internal", "--version", "latest"), "invalid version"),
            (("--domain", "cloud.example.com", "--tls", "internal", "--operator-email", "nobody"), "invalid operator email"),
            ((*BASE, "--tls", "internal", "--bogus", "x"), "unknown option"),
            ((*BASE, "--tls"), "--tls needs a value"),
            ((*BASE, "--tls", "internal", "--scheduler=true"), "unexpected argument 'true'"),  # a flag, not a value
            ((*BASE, "--tls", "internal", "--purge"), "--purge belongs to uninstall"),
            ((*BASE, "--tls", "internal", "--cloudflare-token-file", "/dev/null"), "belongs to --tls acme-dns-cloudflare"),
        ]
        for args, message in cases:
            with self.subTest(args=args):
                install = Install(self)
                result = install.install(*args)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stderr)
                self.assertNotIn("+ docker", result.stdout)
                self.assertFalse((install.dir / DRY).exists())  # nothing is written before validation passes

    def test_changing_the_tls_mode_removes_the_previous_traefik_after_the_realm_import(self):
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal").returncode, 0)
        install.adopt()
        result = install.install("--tls", "acme-http", "--acme-email", "acme@example.com", "--http-port", "8080",
                                 "--operator-email", "ops@example.com")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("public port 80", result.stderr)  # HTTP-01 behind a forwarded port: warned, not refused
        # A failed import must leave the old Traefik serving: it goes after the import, before the new one.
        steps = [result.stdout.index(step) for step in
                 ("up -d keycloak-config", "rm -sf traefik-internal traefik-acme-dns-cloudflare", "up -d --remove-orphans")]
        self.assertEqual(steps, sorted(steps))
        self.assertEqual(read_env(install.dir)["COMPOSE_PROFILES"], "acme-http")
        # The dry run did not record the new mode: the real run still has the old Traefik to remove.
        self.assertEqual(read_env(install.dir, ".env")["COMPOSE_PROFILES"], "internal")

    def test_project_name_defaults_away_from_the_development_stack_and_is_fixed_afterwards(self):
        install = Install(self)
        self.assertEqual(install.run("install", "--dry-run", *BASE, "--tls", "internal").returncode, 0)
        self.assertEqual(read_env(install.dir)["COMPOSE_PROJECT_NAME"], "proxcloud-prod")
        install.adopt()
        result = install.run("install", "--dry-run", "--project-name", "other")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("cannot change", result.stderr)

    def test_other_commands_need_an_install_and_print_their_docker_commands(self):
        install = Install(self)
        self.assertIn("install first", install.run("status", "--dry-run").stderr)
        self.assertEqual(install.install(*BASE, "--tls", "internal").returncode, 0)
        install.adopt()
        ignored = install.run("status", "--domain", "other.example.com", "--dry-run")
        self.assertNotEqual(ignored.returncode, 0)
        self.assertIn("status does not take --domain", ignored.stderr)

        self.assertIn("+ docker compose -p pc-compose-test ps", install.run("status", "--dry-run").stdout)
        self.assertIn("pg_dumpall", install.run("backup", "--dry-run").stdout)

        self.assertIn("usage:", install.run("upgrade", "--dry-run").stderr)
        self.assertIn("invalid version", install.run("upgrade", "0.6.0", "--dry-run").stderr)
        upgrade = install.run("upgrade", "v9.9.9", "--dry-run")
        self.assertEqual(upgrade.returncode, 0, upgrade.stderr)
        self.assertLess(upgrade.stdout.index("pg_dumpall"), upgrade.stdout.index("pull"))  # backup first
        self.assertLess(upgrade.stdout.index("pull"), upgrade.stdout.index("up -d keycloak-config"))
        self.assertEqual(read_env(install.dir)["PROXCLOUD_VERSION"], "v9.9.9")
        # The install's own .env keeps its release: the next plain install must not upgrade without a backup.
        self.assertNotEqual(read_env(install.dir, ".env")["PROXCLOUD_VERSION"], "v9.9.9")

    def test_uninstall_asks_and_deletes_volumes_only_with_purge(self):
        install = Install(self)
        self.assertEqual(install.install(*BASE, "--tls", "internal").returncode, 0)
        install.adopt()
        refused = install.run("uninstall", "--dry-run")  # no terminal, no --yes
        self.assertNotEqual(refused.returncode, 0)
        self.assertNotIn("+ docker", refused.stdout)
        refused = install.run("uninstall", "--purge", "--dry-run")
        self.assertNotEqual(refused.returncode, 0)
        self.assertNotIn("+ docker", refused.stdout)

        kept = install.run("uninstall", "--yes", "--dry-run")
        self.assertEqual(kept.returncode, 0, kept.stderr)
        self.assertIn("+ docker compose -p pc-compose-test --profile setup down --remove-orphans", kept.stdout)
        self.assertNotIn(" -v", kept.stdout)
        purged = install.run("uninstall", "--purge", "--yes", "--dry-run")
        self.assertIn("+ docker compose -p pc-compose-test --profile setup down -v", purged.stdout)
        self.assertTrue((install.dir / ".env").exists())  # secrets are never deleted by the script


class ScriptRealRunTests(unittest.TestCase):
    """The script run for real, against a fake docker (Install.real)."""

    ARGS = ("install", "--project-name", "pc-compose-test", "--domain", "cloud.example.com", "--tls", "internal",
            "--operator-email", "Ops@Example.com")

    def installed(self):
        install = Install(self)
        result = install.real(*self.ARGS)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ENCRYPTION_KEY", result.stderr)  # the back-it-up warning, once
        return install

    def test_the_vm_catalog_mode_comes_from_env(self):
        # The three optional .env keys reach the API (docs/template-updates.md, 2a); a shell variable does not.
        install = self.installed()
        if not shutil.which("docker") or subprocess.run(["docker", "compose", "version"], capture_output=True).returncode:
            if os.environ.get("CI"):
                self.fail("the Docker Compose plugin is required in CI")
            self.skipTest("no Docker Compose plugin")
        env = install.dir / ".env"
        pin = "sha256:" + "a" * 64
        env.write_text(env.read_text() + "TEMPLATE_UPDATES_CATALOG=pinned\nTEMPLATE_UPDATES_CATALOG_DIGEST=%s\n"
                       "TEMPLATE_UPDATES_CATALOG_REGISTRY=mirror.internal:5000\n" % pin)
        shell = {k: v for k, v in os.environ.items() if not k.startswith(("COMPOSE_", "PROXCLOUD_", "TEMPLATE_"))}
        result = subprocess.run(["docker", "compose", "--env-file", ".env", "--profile", "internal", "config", "--format", "json"],
                                cwd=install.dir, capture_output=True, text=True, timeout=60, env=shell)
        self.assertEqual(result.returncode, 0, result.stderr)
        api = json.loads(result.stdout)["services"]["api"]["environment"]
        self.assertEqual((api["PROXCLOUD_TEMPLATE_UPDATES_CATALOG"], api["PROXCLOUD_TEMPLATE_UPDATES_CATALOG_DIGEST"],
                          api["PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY"]), ("pinned", pin, "mirror.internal:5000"))

    def test_a_failed_first_run_does_not_disarm_the_project_guard(self):
        install = Install(self)
        failed = install.real(*self.ARGS[:-4], "--tls", "bogus", "--operator-email", "ops@example.com")
        self.assertIn("invalid TLS mode", failed.stderr)
        self.assertFalse((install.dir / ".env").exists())
        # The second run still sees the containers another directory created under this project name.
        taken = install.real(*self.ARGS, env={"FAKE_OTHER_DIR": "/srv/other-checkout"})
        self.assertNotEqual(taken.returncode, 0)
        self.assertIn("already has containers, created from '/srv/other-checkout'", taken.stderr)
        # A database volume without the .env it was created with is not adopted either.
        orphan = install.real(*self.ARGS, env={"FAKE_VOLUME": "1"})
        self.assertNotEqual(orphan.returncode, 0)
        self.assertIn("Restore your .env", orphan.stderr)
        self.assertFalse((install.dir / ".env").exists())
        self.assertFalse(any(" up -d" in call for call in install.calls()))
        # With its .env in place the same volume is this install's own.
        self.assertEqual(install.real(*self.ARGS).returncode, 0)
        self.assertEqual(install.real("install", env={"FAKE_VOLUME": "1"}).returncode, 0)

    def test_the_development_stack_project_name_is_refused(self):
        install = Install(self)  # .../compose under a temporary directory: make that its "repository root"
        (install.dir.parent.parent / "docker-compose.yml").write_text("services: {}\n")
        args = [install.dir.parent.parent.name if a == "pc-compose-test" else a for a in self.ARGS]
        result = install.real(*args)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("development stack", result.stderr)

    def test_install_writes_env_and_creates_the_operator_once(self):
        install = self.installed()
        values = read_env(install.dir, ".env")
        self.assertEqual(stat.S_IMODE((install.dir / ".env").stat().st_mode), 0o600)
        self.assertEqual(values["OPERATOR_EMAIL"], "ops@example.com")  # lower case, as Keycloak stores it
        self.assertEqual(stat.S_IMODE((install.dir / "operator-password").stat().st_mode), 0o600)
        again = install.real("install")
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertNotIn("ENCRYPTION_KEY", again.stderr)
        self.assertEqual(read_env(install.dir, ".env"), values)
        self.assertEqual(sum(" exec -T keycloak " in call for call in install.calls()), 1)
        # No password in any docker command line.
        for name in SECRETS:
            self.assertNotIn(values[name], install.log.read_text())
        self.assertNotIn((install.dir / "operator-password").read_text().strip(), install.log.read_text())

    def test_purge_forgets_the_operator_and_the_next_install_creates_it_again(self):
        install = self.installed()
        self.assertEqual(install.real("uninstall", "--purge", "--yes").returncode, 0)
        self.assertNotIn("OPERATOR_EMAIL", read_env(install.dir, ".env"))
        self.assertFalse((install.dir / "operator-password").exists())
        again = install.real("install", "--operator-email", "ops@example.com")
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertEqual(sum(" exec -T keycloak " in call for call in install.calls()), 2)
        self.assertTrue((install.dir / "operator-password").exists())

    def test_an_upgrade_warns_before_it_stops_server_builds(self):
        install = Install(self)
        self.assertEqual(install.real("install", "--tls", "internal", *BASE).returncode, 0)
        # Said whatever the count is: a create can start after it was taken.
        for builds, count in (("0", "0"), ("2", "2"), ("", "unknown")):
            with self.subTest(builds=builds):
                install.log.unlink(missing_ok=True)
                result = install.real("upgrade", "v9.9.9", env={"FAKE_BUILDS": builds})
                self.assertEqual(result.returncode, 0, result.stderr)  # a warning, never a stop
                warning = result.stderr.index("A server that is being created then is interrupted")
                self.assertIn("holds the stop for up to 16 minutes", result.stderr)
                self.assertIn("Servers being created at this moment: %s;" % count, result.stderr)
                # Said before the backup, and so long before the API is replaced.
                self.assertLess(warning, result.stderr.index("fake: dump"))
                calls = install.calls()
                self.assertLess(next(i for i, c in enumerate(calls) if " pg_dumpall " in c),
                                next(i for i, c in enumerate(calls) if " up -d" in c))
                # The table, the kind and the state are the ones the API writes for a server create.
                store = (ROOT / "internal/durablejobs/store.go").read_text()
                kind = re.search(r'\bServerCreate = "([^"]+)"', store).group(1)
                self.assertIn("UPDATE durable_job j SET state='running'", store)
                [asked] = [c for c in calls if " exec -T postgres psql " in c]
                self.assertTrue(asked.endswith("SELECT count(*) FROM durable_job WHERE kind = '%s' AND state = 'running'" % kind), asked)

    def test_the_shell_environment_does_not_reach_compose(self):
        install = self.installed()
        installed = read_env(install.dir, ".env")["PROXCLOUD_VERSION"]
        result = install.real("upgrade", "v9.9.9", env={"PROXCLOUD_VERSION": "v0.0.1", "HTTP_PORT": "1"})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(read_env(install.dir, ".env")["PROXCLOUD_VERSION"], "v9.9.9")
        compose = [call for call in install.calls() if " : compose -p pc-compose-test " in call]
        pulls = [call for call in compose if call.endswith(" pull")]
        self.assertEqual(pulls, ["PROXCLOUD_VERSION=v9.9.9 HTTP_PORT= : compose -p pc-compose-test pull"])
        for call in compose:
            if call not in pulls:
                self.assertTrue(call.startswith("PROXCLOUD_VERSION= HTTP_PORT= : "), call)  # .env decides
        self.assertNotEqual(installed, "v9.9.9")

    def test_an_exported_feature_variable_does_not_reach_compose(self):
        # An install made before the three feature keys existed has none in .env, and Compose would
        # take them from the shell: "upgrade" must not start the billing timers that way.
        install = self.installed()
        env = install.dir / ".env"
        keys = [key for key, _ in FEATURES.values()]
        env.write_text("".join(line for line in env.read_text().splitlines(True) if line.split("=")[0] not in keys))
        prefix = "".join("%s=${%s-} " % (key, key) for key in keys)
        (install.bin / "docker").write_text(FAKE_DOCKER.replace('echo "', 'echo "' + prefix, 1))
        install.log.unlink()
        result = install.real("upgrade", "v9.9.9", env={key: "true" for key in keys})
        self.assertEqual(result.returncode, 0, result.stderr)
        compose = [call for call in install.calls() if " : compose -p pc-compose-test " in call]
        self.assertTrue(any(call.endswith(" up -d --remove-orphans") for call in compose))
        for call in compose:
            self.assertTrue(call.startswith("".join(key + "= " for key in keys)), call)
        # A feature turned on with the flag is in .env, and is what a real run records.
        self.assertEqual(install.real("install", "--scheduler").returncode, 0)
        values = read_env(install.dir, ".env")
        self.assertEqual([values[key] for key in keys], ["false", "true", "false"])

    def test_a_finished_install_changes_release_only_through_upgrade(self):
        install = self.installed()
        before = len(install.calls())
        for env, args in (({}, ("--version", "v9.9.9")), ({"PROXCLOUD_VERSION": "v9.9.9"}, ())):
            result = install.real("install", *args, env=env)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("proxcloud-up.sh upgrade v9.9.9", result.stderr)
        self.assertFalse(any(" up -d" in call for call in install.calls()[before:]))
        self.assertNotEqual(read_env(install.dir, ".env")["PROXCLOUD_VERSION"], "v9.9.9")

    def test_the_cloudflare_token_is_written_by_a_real_run_only_and_never_shown(self):
        install = Install(self)
        (install.bin / "getent").write_text("#!/bin/sh\n[ \"$2\" != api.cloud.example.com ]\n")  # one name unresolved
        (install.bin / "getent").chmod(0o755)
        args = [*self.ARGS[:-4], "--tls", "acme-dns-cloudflare", "--acme-email", "acme@example.com",
                "--operator-email", "ops@example.com"]
        result = install.real(*args, env={"CF_DNS_API_TOKEN": "render-only-token"})
        self.assertEqual(result.returncode, 0, result.stderr)
        token = install.dir / "cf-token"
        self.assertEqual((token.read_text(), stat.S_IMODE(token.stat().st_mode)), ("render-only-token", 0o600))
        self.assertNotIn("render-only-token", result.stdout + result.stderr + install.log.read_text())
        self.assertIn("api.cloud.example.com does not resolve", result.stderr)
        self.assertNotIn("app.cloud.example.com does not resolve", result.stderr)

    def openssl(self, *args):
        result = subprocess.run(["openssl", *args], capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout

    def test_internal_tls_certificate_comes_from_a_site_ca_that_stays(self):
        # Traefik's own certificate names none of the hostnames and changed at every restart (spike S0-a), so no CA
        # could verify the portal. Now a CA made once signs a certificate for the four hostnames, and install,
        # upgrade and backup keep both: what a client trusts stays the same.
        install = Install(self)
        result = install.real(*self.ARGS)
        self.assertEqual(result.returncode, 0, result.stderr)
        ca, key, pem = (install.dir / name for name in ("portal-ca.crt", "portal-ca.key", "traefik-tls/portal.pem"))
        for path in (ca, key, pem):
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600, path)
        self.assertEqual(sorted(p.name for p in pem.parent.iterdir()), ["portal.pem"])  # no CA key, no leftover
        self.assertEqual(self.openssl("verify", "-CAfile", str(ca), str(pem)).strip(), "%s: OK" % pem)
        hosts = ["app.cloud.example.com", "admin.cloud.example.com", "api.cloud.example.com", "id.cloud.example.com"]
        self.assertEqual(self.openssl("x509", "-in", str(pem), "-noout", "-ext", "subjectAltName").splitlines()[1].strip(),
                         ", ".join("DNS:" + host for host in hosts))
        self.assertIn("CA:FALSE", self.openssl("x509", "-in", str(pem), "-noout", "-ext", "basicConstraints"))
        self.assertIn("CA:TRUE, pathlen:0", self.openssl("x509", "-in", str(ca), "-noout", "-ext", "basicConstraints"))
        self.openssl("x509", "-in", str(pem), "-noout", "-checkend", str(824 * 86400))
        self.assertIn("will expire", subprocess.run(["openssl", "x509", "-in", str(pem), "-noout", "-checkend", str(826 * 86400)],
                                                    capture_output=True, text=True).stdout)
        fingerprint = lambda: self.openssl("x509", "-in", str(pem), "-noout", "-fingerprint", "-sha256").split("=")[1].strip().replace(":", "")
        values = read_env(install.dir, ".env")
        self.assertEqual(values["PORTAL_CERT_SHA256"], fingerprint())
        self.assertIn("Made the site CA %s/portal-ca.crt" % install.dir, result.stdout)
        self.assertIn("Trust that file once", result.stdout)
        # No private key is printed or reaches a docker command line.
        keys = [b for b in re.findall(r"-----BEGIN PRIVATE KEY-----\n(.+?)\n-----END", key.read_text() + pem.read_text(), re.S)]
        self.assertEqual(len(keys), 2)
        for body in keys:
            for line in body.splitlines():
                self.assertNotIn(line, result.stdout + result.stderr + install.log.read_text())

        kept = {path: path.read_bytes() for path in (ca, key, pem)}
        for args in (("install",), ("upgrade", "v9.9.9"), ("backup",)):
            with self.subTest(args=args):
                again = install.real(*args)
                self.assertEqual(again.returncode, 0, again.stderr)
                self.assertEqual({path: path.read_bytes() for path in kept}, kept)
                self.assertNotIn("Issued", again.stdout)
        self.assertEqual(read_env(install.dir, ".env")["PORTAL_CERT_SHA256"], values["PORTAL_CERT_SHA256"])
        self.assertEqual({p.read_bytes() for p in (install.dir / "backups").glob("portal-ca-*.key")}, {kept[key]})
        self.assertEqual({p.read_bytes() for p in (install.dir / "backups").glob("portal-ca-*.crt")}, {kept[ca]})

        # Another hostname: the same CA, a certificate that names it, and a new fingerprint (Compose recreates Traefik).
        moved = install.real("install", "--admin-host", "ops.example.com")
        self.assertEqual(moved.returncode, 0, moved.stderr)
        self.assertEqual((ca.read_bytes(), key.read_bytes()), (kept[ca], kept[key]))
        self.assertIn("DNS:ops.example.com", self.openssl("x509", "-in", str(pem), "-noout", "-ext", "subjectAltName"))
        self.assertNotIn("admin.cloud.example.com", self.openssl("x509", "-in", str(pem), "-noout", "-ext", "subjectAltName"))
        self.assertEqual(self.openssl("verify", "-CAfile", str(ca), str(pem)).strip(), "%s: OK" % pem)
        self.assertNotEqual(read_env(install.dir, ".env")["PORTAL_CERT_SHA256"], values["PORTAL_CERT_SHA256"])
        self.assertEqual(read_env(install.dir, ".env")["PORTAL_CERT_SHA256"], fingerprint())

        # A certificate that ends within 90 days is issued again by the next install or upgrade. It names the same
        # hostnames and verifies against the CA, so its end alone is what makes it issued again.
        work = Path(tempfile.mkdtemp(dir=install.dir.parent))
        sans = self.openssl("x509", "-in", str(pem), "-noout", "-ext", "subjectAltName").splitlines()[1].strip()
        (work / "ext").write_text("subjectAltName = %s\n" % sans)
        self.openssl("req", "-new", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes", "-subj", "/CN=x",
                     "-keyout", str(work / "k"), "-out", str(work / "csr"))
        self.openssl("x509", "-req", "-in", str(work / "csr"), "-CA", str(ca), "-CAkey", str(key), "-days", "30",
                     "-extfile", str(work / "ext"), "-out", str(work / "c"))
        pem.write_text((work / "k").read_text() + (work / "c").read_text())
        self.assertEqual(self.openssl("x509", "-in", str(pem), "-noout", "-ext", "subjectAltName").splitlines()[1].strip(), sans)
        self.assertEqual(self.openssl("verify", "-CAfile", str(ca), str(pem)).strip(), "%s: OK" % pem)
        short = fingerprint()
        renewed = install.real("upgrade", "v9.9.10")
        self.assertEqual(renewed.returncode, 0, renewed.stderr)
        self.assertIn("Issued the portal's certificate", renewed.stdout)
        self.assertNotEqual(fingerprint(), short)
        self.openssl("x509", "-in", str(pem), "-noout", "-checkend", str(824 * 86400))
        self.assertEqual(read_env(install.dir, ".env")["PORTAL_CERT_SHA256"], fingerprint())

        # Half a CA is never replaced silently: the clients trust the one that is there.
        key.unlink()
        before = len(install.calls())
        refused = install.real("install")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("portal-ca.crt and portal-ca.key go together", refused.stderr)
        self.assertFalse(any(" up -d" in call for call in install.calls()[before:]))
        self.assertEqual(ca.read_bytes(), kept[ca])

    def test_internal_tls_needs_openssl_and_the_acme_modes_do_not(self):
        install = Install(self)
        # Every command of PATH but openssl.
        nossl = install.dir.parent / "nossl"
        nossl.mkdir()
        for directory in os.environ["PATH"].split(os.pathsep):
            for tool in Path(directory).glob("*") if Path(directory).is_dir() else ():
                if tool.name != "openssl" and not (nossl / tool.name).exists() and os.access(tool, os.X_OK):
                    (nossl / tool.name).symlink_to(tool)
        env = {"PATH": "%s:%s" % (install.bin, nossl), "FAKE_LOG": str(install.log)}
        refused = install.run(*self.ARGS, env=env)
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("TLS mode internal needs openssl on this host", refused.stderr)
        self.assertFalse((install.dir / ".env").exists())  # refused before anything is written
        self.assertFalse(any(" up -d" in call for call in install.calls()))
        acme = install.run(*self.ARGS[:-4], "--tls", "acme-http", "--acme-email", "acme@example.com",
                           "--operator-email", "ops@example.com", env=env)
        self.assertEqual(acme.returncode, 0, acme.stderr)
        self.assertEqual(list(install.dir.glob("portal-ca.*")) + list(install.dir.glob("traefik-tls")), [])
        self.assertNotIn("PORTAL_CERT_SHA256", read_env(install.dir, ".env"))

        # An OpenSSL before 1.1.1 cannot print the certificate's hostnames (x509 -ext): refused before anything is
        # written as well.
        old = Install(self)
        (old.bin / "openssl").write_text('#!/bin/sh\n[ "$1" != version ] || echo "OpenSSL 1.0.2k-fips  26 Jan 2017"\n')
        (old.bin / "openssl").chmod(0o755)
        refused = old.real(*self.ARGS)
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("needs OpenSSL 1.1.1 or later on this host (found: OpenSSL 1.0.2k-fips", refused.stderr)
        self.assertFalse((old.dir / ".env").exists())
        self.assertFalse(any(" up -d" in call for call in old.calls()))

    def test_an_unreachable_front_door_is_a_warning_and_the_operator_is_still_created(self):
        install = Install(self)
        (install.bin / "curl").write_text("#!/bin/sh\nprintf 000\n")
        (install.bin / "sleep").write_text("#!/bin/sh\n")
        (install.bin / "sleep").chmod(0o755)
        (install.dir / SCRIPT).write_text((install.dir / SCRIPT).read_text().replace(
            'wait_for 120 "the API through Traefik"', 'wait_for 0 "the API through Traefik"'))
        result = install.real(*self.ARGS)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("no answer from the API", result.stderr)
        self.assertEqual(read_env(install.dir, ".env")["OPERATOR_EMAIL"], "ops@example.com")


if __name__ == "__main__":
    unittest.main()
