#!/usr/bin/env python3
"""The sign-in drill's scenarios (run.sh starts the stack; docs/ci-release.md, "The sign-in drill").

A scripted browser (cookie jar, no JavaScript) signs in through Keycloak as the console does: client proxcloud-ui,
PKCE, kc_idp_hint. The fake identity providers return the claims each step asks for. Every scenario ends in checks
on Keycloak (admin API) and on the API; a failed check is printed and the drill exits 1 after the last scenario.
Standard library only.
"""
import base64
import email as mailparser
import email.policy
import glob
import hashlib
import hmac
import html.parser
import http.cookiejar
import json
import os
import secrets
import ssl
import struct
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

KC = "http://localhost:18082"
REALM = KC + "/realms/clients"
ADMIN = KC + "/admin/realms/clients"
API = "http://127.0.0.1:18090/api/v1"
FAKE_GOOGLE = "https://127.0.0.1:18443"  # where this host reaches the fake answering on Google's names
GOOGLE_HOSTS = {"accounts.google.com", "oauth2.googleapis.com", "openidconnect.googleapis.com", "www.googleapis.com"}
ORG_ISS = "http://172.29.199.10"
APP = "https://" + os.environ["APP_HOST"]
CALLBACK = APP + "/callback"
DIR = os.environ["DRILL_DIR"]
COMPOSE = json.loads(os.environ["DRILL_COMPOSE"])
os.environ["KC_CLI_PASSWORD"] = os.environ["KC_ADMIN_PASSWORD"]  # for kcadm.sh inside the container
MAIL, ORG_DOMAIN = "people.test", "orgco.test"  # outside drill.test, which the portal's own hosts reserve
FIRST, POST = "proxcloud first login", "proxcloud post login"
LOOPS = 50  # each race, every run (docs/ci-release.md: a loop of a race test is never shortened)
PASSWORD = secrets.token_urlsafe(18)  # every password account of the drill

FAILED = []


def check(name, ok, detail=""):
    print("%s  %s%s" % ("PASS" if ok else "FAIL", name, (": " + detail) if detail else ""), flush=True)
    if not ok:
        FAILED.append(name)
    return ok


def raw(method, url, body=None, headers=None, timeout=30):
    request = urllib.request.Request(url, body, method=method, headers=headers or {})
    try:
        with urllib.request.urlopen(request, timeout=timeout) as answer:
            return answer.status, answer.read().decode("utf-8", "replace")
    except urllib.error.HTTPError as error:
        return error.code, error.read().decode("utf-8", "replace")


def form(data):
    return urllib.parse.urlencode(data).encode()


def claims_of(token):
    part = token.split(".")[1]
    return json.loads(base64.urlsafe_b64decode(part + "=" * (-len(part) % 4)))


# ---------------------------------------------------------------- Keycloak, as the operator
class Admin:
    token, expires = None, 0

    def bearer(self):
        if time.time() > self.expires - 20:
            status, text = raw("POST", KC + "/realms/master/protocol/openid-connect/token", form(
                {"grant_type": "password", "client_id": "admin-cli", "username": "admin",
                 "password": os.environ["KC_ADMIN_PASSWORD"]}), {"Content-Type": "application/x-www-form-urlencoded"})
            if status != 200:
                raise RuntimeError("Keycloak admin token: %s" % status)
            answer = json.loads(text)
            self.token, self.expires = answer["access_token"], time.time() + answer["expires_in"]
        return self.token

    def call(self, method, path, data=None, ok=(200, 201, 204)):
        status, text = raw(method, ADMIN + path, json.dumps(data).encode() if data is not None else None,
                           {"Authorization": "Bearer " + self.bearer(), "Content-Type": "application/json"})
        if ok and status not in ok:
            raise RuntimeError("%s %s: %s %s" % (method, path, status, text[:200]))
        return json.loads(text) if text.strip()[:1] in ("{", "[") else text

    def users(self, email):
        return self.call("GET", "/users?exact=true&briefRepresentation=false&email=" + urllib.parse.quote(email))

    def user(self, email):
        found = self.users(email)
        return found[0] if len(found) == 1 else None

    def links(self, user_id):
        return sorted((f["identityProvider"], f["userId"]) for f in self.call("GET", "/users/%s/federated-identity" % user_id))

    def linked(self, alias, external_id):
        """The accounts that hold the link (alias, external id)."""
        return self.call("GET", "/users?idpAlias=%s&idpUserId=%s" % (alias, urllib.parse.quote(external_id)))

    def count(self):
        return int(self.call("GET", "/users/count"))

    def make_user(self, email, verified, password=PASSWORD):
        self.call("POST", "/users", {"username": email, "email": email, "emailVerified": verified, "enabled": True})
        user_id = self.user(email)["id"]
        if password:
            self.call("PUT", "/users/%s/reset-password" % user_id, {"type": "password", "value": password, "temporary": False})
        return user_id

    def idp(self, alias):
        return self.call("GET", "/identity-provider/instances/" + alias)

    def flows(self):
        return {f["alias"]: f["id"] for f in self.call("GET", "/authentication/flows")}


ADMIN_API = Admin()


# ---------------------------------------------------------------- the browser
class Page(html.parser.HTMLParser):
    """The forms and links of a Keycloak page, and its visible text."""

    def __init__(self, text):
        super().__init__(convert_charrefs=True)
        self.forms, self.links, self.words, self._skip, self._form = [], [], [], 0, None
        self.feed(text)

    def handle_starttag(self, tag, attrs):
        a = {k: v or "" for k, v in attrs}
        if tag in ("script", "style"):
            self._skip += 1
        elif tag == "form":
            self._form = {"action": a.get("action", ""), "inputs": {}, "buttons": {}}
            self.forms.append(self._form)
        elif tag in ("input", "select", "textarea") and self._form is not None and a.get("name"):
            if a.get("type") == "submit":
                self._form["buttons"][a["name"]] = a.get("value", "")
            else:
                self._form["inputs"].setdefault(a["name"], a.get("value", ""))
        elif tag == "button" and self._form is not None and a.get("name"):
            self._form["buttons"][a["name"]] = a.get("value", "")
        elif tag == "a":
            self.links.append(a)

    def handle_endtag(self, tag):
        if tag in ("script", "style"):
            self._skip -= 1
        elif tag == "form":
            self._form = None

    def handle_data(self, data):
        if not self._skip and data.strip():
            self.words.append(" ".join(data.split()))

    def text(self):
        return " ".join(self.words)

    def form_with(self, name):
        return next((f for f in self.forms if name in f["inputs"]), None)

    def provider_link(self, alias):
        return next((l["href"] for l in self.links if l.get("id") == "social-" + alias), None)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


class AnyCookie(http.cookiejar.DefaultCookiePolicy):
    def return_ok_secure(self, cookie, request):
        return True  # Keycloak marks its cookies Secure; the drill reaches it on http://localhost


class Browser:
    def __init__(self):
        context = ssl.create_default_context(cafile=DIR + "/ca.pem")
        context.check_hostname = False  # the fake's certificate names Google's hosts; this host reaches it on 127.0.0.1
        self.opener = urllib.request.build_opener(NoRedirect, urllib.request.HTTPCookieProcessor(
            http.cookiejar.CookieJar(AnyCookie())), urllib.request.HTTPSHandler(context=context))

    def fetch(self, method, url, data=None):
        parts = urllib.parse.urlsplit(url)
        real = FAKE_GOOGLE + url[url.index(parts.path):] if parts.hostname in GOOGLE_HOSTS else url
        request = urllib.request.Request(real, form(data) if data is not None else None, method=method)
        try:
            answer = self.opener.open(request, timeout=30)
        except urllib.error.HTTPError as error:
            answer = error
        location = answer.headers.get("Location")
        return answer.status, urllib.parse.urljoin(url, location) if location else None, answer.read().decode("utf-8", "replace")


def pkce():
    verifier = secrets.token_urlsafe(48)
    return verifier, base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()


def authorize_url(client, redirect, challenge, hint=None, extra=None):
    query = {"client_id": client, "redirect_uri": redirect, "response_type": "code", "scope": "openid",
             "state": secrets.token_hex(8), "nonce": secrets.token_hex(8), "code_challenge": challenge,
             "code_challenge_method": "S256"}
    if hint:
        query["kc_idp_hint"] = hint
    query.update(extra or {})
    return REALM + "/protocol/openid-connect/auth?" + urllib.parse.urlencode(query)


def exchange(code, verifier, client, redirect):
    status, text = raw("POST", REALM + "/protocol/openid-connect/token", form(
        {"grant_type": "authorization_code", "client_id": client, "code": code, "redirect_uri": redirect,
         "code_verifier": verifier}), {"Content-Type": "application/x-www-form-urlencoded"})
    if status != 200:
        return {"end": "token-refused", "status": status}
    tokens = json.loads(text)
    return {"end": "signed-in", "access_token": tokens["access_token"], "claims": claims_of(tokens["id_token"])}


def is_fake(url):
    host = urllib.parse.urlsplit(url).hostname
    return host in GOOGLE_HOSTS or "http://%s" % host == ORG_ISS


def follow(browser, url, identities, act=None, client="proxcloud-ui", redirect=CALLBACK, verifier=None, max_hops=25):
    """Follow a sign-in from url. At a fake provider the next identity of the list answers (its claims); at a
    Keycloak page act(page, state) returns the next request (method, url, data) or None to stop there.
    Returns the hops [(host, status, page or None)] and the end."""
    identities, hops, state, method, data = list(identities), [], {}, "GET", None
    for _ in range(max_hops):
        if is_fake(url) and method == "GET":
            if not identities:
                return hops, {"end": "provider-reached", "url": url}
            query = {k: v[0] for k, v in urllib.parse.parse_qs(urllib.parse.urlsplit(url).query).items()}
            method, data = "POST", dict(query, claims=json.dumps(identities.pop(0)))
            url = url.split("?")[0]
        status, location, text = browser.fetch(method, url, data)
        host = urllib.parse.urlsplit(url).netloc
        page = Page(text) if "<html" in text[:600].lower() else None
        hops.append((host, status, page))
        if location:
            if location.startswith(redirect):
                query = {k: v[0] for k, v in urllib.parse.parse_qs(urllib.parse.urlsplit(location).query).items()}
                if "code" not in query:
                    return hops, {"end": "app-error", "error": query.get("error")}
                return hops, exchange(query["code"], verifier, client, redirect) if verifier else {"end": "code"}
            url, method, data = location, "GET", None
            continue
        if page is not None and status == 200 and act:
            step = act(page, state)
            if step:
                method, target, data = step
                url = urllib.parse.urljoin(url, target)
                continue
        return hops, {"end": "page" if page else "status", "status": status, "text": page.text()[:300] if page else text[:200]}
    return hops, {"end": "loop"}


def sign_in(browser, hint, identities, act=None, client="proxcloud-ui", redirect=CALLBACK, extra=None):
    verifier, challenge = pkce()
    return follow(browser, authorize_url(client, redirect, challenge, hint, extra), identities, act, client, redirect, verifier)


def keycloak_answers(hops):
    """The answers of the Keycloak host that were not a redirect: the pages a person would have seen."""
    return [(status, p.text()[:120] if p else "") for host, status, p in hops if host == "localhost:18082" and not 300 <= status < 400]


def google(sub, email, verified=True):
    identity = {"sub": sub, "email_verified": verified, "name": "Drill " + sub, "given_name": "Drill", "family_name": sub}
    if email is not None:
        identity["email"] = email
    return identity


# ---------------------------------------------------------------- page actions
def type_password(password, username=None):
    """Type the password once (and the address on the plain sign-in page, where the field is empty)."""
    def act(page, state):
        f = page.form_with("password")
        if not f or state.get("typed"):
            return None
        state["typed"] = True
        fields = dict(f["inputs"], password=password)
        if username:
            fields["username"] = username
        return "POST", f["action"], fields
    return act


def press_provider(alias):
    def act(page, state):
        href = page.provider_link(alias)
        if not href or state.get("pressed"):
            return None
        state["pressed"] = True
        return "GET", href, None
    return act


def press_button(name, value=""):
    """Submit the page's form that has the button name (once)."""
    def act(page, state):
        f = next((f for f in page.forms if name in f["buttons"]), None)
        if not f or state.get("pressed_" + name):
            return None
        state["pressed_" + name] = True
        return "POST", f["action"], dict(f["inputs"], **{name: value})
    return act


def chain(*acts):
    def act(page, state):
        return next((step for step in (a(page, state) for a in acts) if step), None)
    return act


def totp(secret, at=None):
    counter = int((at or time.time()) // 30)
    digest = hmac.new(secret.encode(), struct.pack(">Q", counter), hashlib.sha1).digest()
    offset = digest[-1] & 15
    return "%06d" % ((struct.unpack(">I", digest[offset:offset + 4])[0] & 0x7FFFFFFF) % 1000000)


def type_code(code, seen=None):
    """Type a one-time code once; seen gets whether the page showed an error."""
    def act(page, state):
        f = page.form_with("otp")
        if not f or state.get(code):
            return None
        state[code] = True
        if seen is not None:
            seen.append("Invalid" in page.text())
        return "POST", f["action"], dict(f["inputs"], otp=code)
    return act


def next_window():
    time.sleep(31 - time.time() % 30)  # Keycloak refuses a code it has already taken


# ---------------------------------------------------------------- the API
def api(method, path, token=None, body=None):
    headers = {"Content-Type": "application/json", "Accept": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    status, text = raw(method, API + path, json.dumps(body).encode() if body is not None else None, headers)
    try:
        answer = json.loads(text)
    except ValueError:
        answer = text[:300]
    return status, answer.get("data", answer) if isinstance(answer, dict) else answer


def api_user(token):
    """POST /user as the console sends it after a sign-in (init=1: get-or-create from the claims, binds)."""
    status, text = raw("POST", API + "/user", b"init=1", {"Authorization": "Bearer " + token, "Accept": "application/json",
                                                          "Content-Type": "application/x-www-form-urlencoded"})
    try:
        answer = json.loads(text)
    except ValueError:
        return status, text[:300]
    return status, answer.get("data", answer) if isinstance(answer, dict) else answer


def compose(*args):
    subprocess.run(COMPOSE + list(args), check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def eventually(condition, seconds=60):
    """Whether condition() holds within the time (a read that fails counts as not yet)."""
    deadline = time.time() + seconds
    while time.time() < deadline:
        try:
            if condition():
                return True
        except (OSError, RuntimeError, ValueError, KeyError):
            pass
        time.sleep(1)
    return False


def restart_api():
    """The API reconciles Keycloak when it starts (and every 5 minutes): a restart is the drill's reconcile."""
    compose("up", "-d", "--wait", "--wait-timeout", "180", "--force-recreate", "--no-deps", "api")


# ---------------------------------------------------------------- set-up
def setup():
    """The providers an operator adds by hand in Keycloak (two of kind google), then the API, whose reconcile at start
    pins them."""
    for alias in ("google", "google2"):
        ADMIN_API.call("POST", "/identity-provider/instances", {
            "alias": alias, "providerId": "google", "enabled": True, "displayName": alias,
            "config": {"clientId": "drill-" + alias, "clientSecret": secrets.token_hex(16)}})
    compose("up", "-d", "--wait", "--wait-timeout", "180", "api")  # --wait: until the API's readiness check passes


def pins():
    eventually(lambda: all(ADMIN_API.idp(a).get("firstBrokerLoginFlowAlias") == FIRST for a in ("google", "google2")))
    rep = ADMIN_API.idp("google")
    config = rep.get("config", {})
    got = (rep.get("firstBrokerLoginFlowAlias"), rep.get("postBrokerLoginFlowAlias"), rep.get("trustEmail"),
           config.get("syncMode"), config.get("claimFilterName"), config.get("claimFilterValue"))
    check("the API pinned the hand-added Google providers: flows, Trust Email, IMPORT, the email_verified claim",
          got == (FIRST, POST, True, "IMPORT", "email_verified", "true"), repr(got))


S = {}  # what one scenario leaves for the next: accounts, the organization, its provider


def owner_token():
    """olga: a password account the operator made (proven), owner of the organization Drill Co."""
    hops, end = sign_in(Browser(), None, [], type_password(PASSWORD, "olga@" + MAIL))
    return end["access_token"]


def invite_token(org, email):
    status, invites = api("GET", "/organizations/%s/invites" % org, owner_token())
    url = next(i["inviteUrl"] for i in invites if i["email"] == email)
    return urllib.parse.parse_qs(urllib.parse.urlsplit(url).query)["invite-token"][0]


# ---------------------------------------------------------------- scenarios
def new_person():
    email = "ann@" + MAIL
    hops, end = sign_in(Browser(), "google", [google("g-ann", email)])
    pages = keycloak_answers(hops)
    check("a new person signs in with Google and never gets a Keycloak page",
          end["end"] == "signed-in" and not pages, "%s, Keycloak answers that were no redirect: %s" % (end["end"], pages))
    user = ADMIN_API.user(email)
    check("the new account is proven and holds one link: (google, its sub)",
          user and user["emailVerified"] and ADMIN_API.links(user["id"]) == [("google", "g-ann")],
          repr(user and (user["emailVerified"], ADMIN_API.links(user["id"]))))
    status, row = api_user(end["access_token"])
    check("the API counts the new account's address as proven", status == 200 and bool(row.get("emailConfirmedAt")),
          "POST /user %s, emailConfirmedAt %s" % (status, isinstance(row, dict) and row.get("emailConfirmedAt")))
    S["ann"] = user["id"]


def invited_person():
    ADMIN_API.make_user("olga@" + MAIL, True)
    token = owner_token()
    api_user(token)
    status, org = api("POST", "/organizations", token, {"name": "Drill Co"})
    S["org"] = org["id"]
    for email in ("bea@" + MAIL, "pat@" + MAIL):
        api("POST", "/organizations/%s/member" % S["org"], token, {"email": email, "role": "MEMBER"})
    hops, end = sign_in(Browser(), "google", [google("g-bea", "bea@" + MAIL)])
    bea = end["access_token"]
    api_user(bea)
    status, mine = api("GET", "/organization-invites/mine", bea)
    accepted = api("POST", "/organization-invites/accept/" + invite_token(S["org"], "bea@" + MAIL), bea)[0]
    status, orgs = api("GET", "/organizations", bea)
    check("an invited address signs in with Google, sees its invitation and accepts it",
          len(mine) == 1 and accepted in (200, 202) and [o["id"] for o in orgs] == [S["org"]],
          "invitations %d, accept %s, organizations %s" % (len(mine), accepted, [o.get("id") for o in orgs]))


def second_provider():
    email = "ann@" + MAIL
    hops, end = sign_in(Browser(), "google2", [google("g2-ann", email)])
    links_at_page = ADMIN_API.links(S["ann"])
    check("a second provider with the same address stops on a re-authentication page and links nothing",
          end["end"] == "page" and "link your account" in end["text"] and links_at_page == [("google", "g-ann")],
          "%s %r, links %s" % (end["end"], end.get("text", "")[:80], links_at_page))
    hops, end = sign_in(Browser(), "google2", [google("g2-ann", email), google("g-ann", email)], press_provider("google"))
    check("after re-authenticating with its linked Google, the second provider ends on the same sub",
          end["end"] == "signed-in" and end["claims"]["sub"] == S["ann"]
          and ADMIN_API.links(S["ann"]) == [("google", "g-ann"), ("google2", "g2-ann")],
          "%s sub %s, links %s" % (end["end"], end.get("claims", {}).get("sub"), ADMIN_API.links(S["ann"])))


def other_external_id():
    email = "ann@" + MAIL
    before = ADMIN_API.count()
    hops, end = sign_in(Browser(), "google", [google("g-ann-2", email), google("g2-intruder", email)], press_provider("google2"))
    offered = [p for h, status, p in hops if status == 200 and p]
    check("another Google id with the same address is asked to re-authenticate, Google itself is not offered there",
          bool(offered) and offered[0].provider_link("google") is None and "link your account" in offered[0].text(),
          offered[0].text()[:100] if offered else end["end"])
    check("a re-authentication with an identity the account does not hold links nothing and makes no account",
          end["end"] != "signed-in" and ADMIN_API.links(S["ann"]) == [("google", "g-ann"), ("google2", "g2-ann")]
          and not ADMIN_API.linked("google", "g-ann-2") and not ADMIN_API.linked("google2", "g2-intruder")
          and ADMIN_API.count() == before, "%s, links %s" % (end["end"], ADMIN_API.links(S["ann"])))


def refused_identity(name, identity):
    before = ADMIN_API.count()
    hops, end = sign_in(Browser(), "google", [identity])
    check(name, end["end"] == "page" and end["status"] >= 400 and len(hops) < 10
          and ADMIN_API.count() == before and not ADMIN_API.linked("google", identity["sub"]),
          "%s %s after %d hops: %r; accounts %d -> %d" % (end["end"], end.get("status"), len(hops), end.get("text", "")[:90],
                                                           before, ADMIN_API.count()))


def no_address():
    refused_identity("an identity with no address ends on an error page: no loop, no account", google("g-noaddr", None))


def unverified_google():
    refused_identity("Google with email_verified false is refused: no account", google("g-unv", "unv@" + MAIL, False))


def password_account():
    email = "pat@" + MAIL
    pat = ADMIN_API.make_user(email, False)  # registered with a password, address never proven
    S["pat"] = pat
    hops, end = sign_in(Browser(), "google", [google("g-pat", email)], type_password("not-" + PASSWORD))
    check("Google with the address of a password account does not enter it without its password",
          end["end"] == "page" and "Invalid" in end["text"] and ADMIN_API.links(pat) == [],
          "%s %r, links %s" % (end["end"], end.get("text", "")[:80], ADMIN_API.links(pat)))
    hops, end = sign_in(Browser(), "google", [google("g-pat", email)], type_password(PASSWORD))
    user = ADMIN_API.user(email)
    status, row = api_user(end["access_token"]) if end["end"] == "signed-in" else (None, {})
    check("its holder links Google with the password and the account stays unproven (Keycloak and the API)",
          end["end"] == "signed-in" and ADMIN_API.links(pat) == [("google", "g-pat")] and user["emailVerified"] is False
          and status == 200 and not row.get("emailConfirmedAt"),
          "%s, links %s, emailVerified %s, POST /user %s emailConfirmedAt %s" % (
              end["end"], ADMIN_API.links(pat), user["emailVerified"], status, row.get("emailConfirmedAt")))
    token = end["access_token"]
    status, mine = api("GET", "/organization-invites/mine", token)
    accepted, answer = api("POST", "/organization-invites/accept/" + invite_token(S["org"], email), token)
    check("the unproven account sees no invitation and cannot accept the one sent to its address",
          status == 200 and mine == [] and accepted >= 400, "invitations %s, accept %s %s" % (mine, accepted, answer))


def address_is_fixed():
    email = "ann@" + MAIL
    hops, end = sign_in(Browser(), "google", [google("g-ann", "ann.moved@" + MAIL)])
    check("a later Google sign-in with another address leaves the account's address as it is (sync mode IMPORT)",
          end["end"] == "signed-in" and end["claims"]["email"] == email and ADMIN_API.user(email) is not None,
          "%s, token address %s" % (end["end"], end.get("claims", {}).get("email")))
    account = REALM + "/account/"
    browser = Browser()
    hops, end = sign_in(browser, "google", [google("g-ann", email)], client="account-console", redirect=account)
    headers = {"Authorization": "Bearer " + end["access_token"], "Content-Type": "application/json", "Accept": "application/json"}
    profile = json.loads(raw("GET", account, None, headers)[1])
    status, _ = raw("POST", account, json.dumps(dict(profile, email="ann.rest@" + MAIL)).encode(), headers)
    check("the account REST API cannot change the address", ADMIN_API.user(email) is not None
          and not ADMIN_API.users("ann.rest@" + MAIL), "POST account %s, address %s" % (status, ADMIN_API.call("GET", "/users/" + S["ann"])["email"]))
    hops, end = sign_in(browser, "google", [google("g-ann", email)], extra={"kc_action": "UPDATE_EMAIL"})
    shown = [p.text()[:80] for h, status, p in hops if p and p.form_with("email")]
    check("kc_action=UPDATE_EMAIL shows no form and changes nothing", end["end"] == "signed-in" and not shown
          and ADMIN_API.user(email) is not None, "%s, email forms %s" % (end["end"], shown))

    def other_name(page, state):
        f = page.form_with("firstName")
        if not f or state.get("sent"):
            return None
        state["sent"] = True
        return "POST", f["action"], dict(f["inputs"], firstName="Ann", lastName="Drill", email="ann.profile@" + MAIL)

    hops, end = sign_in(browser, "google", [google("g-ann", email)], other_name, extra={"kc_action": "UPDATE_PROFILE"})
    check("kc_action=UPDATE_PROFILE has no address field, and an address sent with it is ignored",
          end["end"] == "signed-in" and ADMIN_API.user(email) is not None and not ADMIN_API.users("ann.profile@" + MAIL),
          end["end"])


def console_link():
    """Keycloak lets every account link a provider to itself (manage-account is enough). The product offers it nowhere:
    the account console lists no provider that is not linked, and the action behind its button does nothing (#923)."""
    email = "pat@" + MAIL
    account = REALM + "/account/"
    browser = Browser()
    hops, end = sign_in(browser, None, [], type_password(PASSWORD, email), client="account-console", redirect=account)
    status, text = raw("GET", account + "linked-accounts?linked=false&first=0&max=100", None,
                       {"Authorization": "Bearer " + end["access_token"], "Accept": "application/json"})
    check("the account console offers no provider to link", status == 200 and json.loads(text) == [], "%s %s" % (status, text[:200]))
    before = ADMIN_API.links(S["pat"])
    # Keycloak's two older ways to start a link: the account REST API and the broker's link URL, asked as the client
    # that signed in, with the hash Keycloak wants.
    status, text = raw("GET", account + "linked-accounts/google2?redirectUri=" + urllib.parse.quote(account, safe=""), None,
                       {"Authorization": "Bearer " + end["access_token"], "Accept": "application/json"})
    nonce, session = secrets.token_hex(8), claims_of(end["access_token"])["sid"]
    proof = hashlib.sha256((nonce + session + "account-console" + "google2").encode()).digest()
    broker, location, _ = browser.fetch("GET", REALM + "/broker/google2/link?" + urllib.parse.urlencode(
        {"client_id": "account-console", "redirect_uri": account, "nonce": nonce,
         "hash": base64.urlsafe_b64encode(proof).rstrip(b"=").decode()}))
    check("Keycloak's older link addresses are closed", status >= 400 and broker >= 400, "REST %s %s, broker %s %s" % (
        status, text[:120], broker, location or ""))
    hops, end = sign_in(browser, None, [google("g2-someone", "someone@" + MAIL)], press_button("continue"),
                        client="account-console", redirect=account, extra={"kc_action": "idp_link:google2"})
    check("the account console's link action links nothing", ADMIN_API.links(S["pat"]) == before
          and not ADMIN_API.linked("google2", "g2-someone"), "%s, links %s" % (end["end"], ADMIN_API.links(S["pat"])))


def mcp_audience():
    """A token of the realm's MCP client is issued for /mcp; the console's is not, and the drill's API requires it."""
    def initialize(client, redirect):
        end = sign_in(Browser(), "google", [google("g-ann", "ann@" + MAIL)], client=client, redirect=redirect)[1]
        audience = claims_of(end["access_token"]).get("aud")
        status, _ = raw("POST", API[:-len("/api/v1")] + "/mcp", json.dumps(
            {"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {}}).encode(),
            {"Authorization": "Bearer " + end["access_token"], "Content-Type": "application/json",
             "Accept": "application/json, text/event-stream"})
        return status, [audience] if isinstance(audience, str) else audience or []

    status, audience = initialize("proxcloud-mcp", "http://127.0.0.1:33418/callback")
    check("a sign-in with proxcloud-mcp gives a token for /mcp", status == 200 and "proxcloud-mcp" in audience,
          "%s, audience %s" % (status, audience))
    status, audience = initialize("proxcloud-ui", CALLBACK)
    check("control: the console's token is refused on /mcp", status == 401 and "proxcloud-mcp" not in audience,
          "%s, audience %s" % (status, audience))


def otp_after_social():
    email = "tom@" + MAIL
    sign_in(Browser(), "google", [google("g-tom", email)])
    user = ADMIN_API.user(email)
    ADMIN_API.call("PUT", "/users/" + user["id"], dict(user, requiredActions=["CONFIGURE_TOTP"]))
    key = {}

    def configure(page, state):
        f = page.form_with("totpSecret")
        if not f:
            return None
        key["secret"] = f["inputs"]["totpSecret"]
        return "POST", f["action"], dict(f["inputs"], totp=totp(key["secret"]), userLabel="drill")

    sign_in(Browser(), "google", [google("g-tom", email)], configure)
    next_window()
    right = totp(key["secret"])
    wrong = "%06d" % ((int(right) + 1) % 1000000)
    seen = []

    hops, end = sign_in(Browser(), "google", [google("g-tom", email)], chain(type_code(wrong, seen), type_code(right, seen)))
    check("an account with OTP is asked for it after a Google sign-in: a wrong code refused, the right one accepted",
          seen == [False, True] and end["end"] == "signed-in", "OTP pages %s (error shown), %s" % (seen, end["end"]))
    hops, end = sign_in(Browser(), "google", [google("g-ann", "ann@" + MAIL)])
    check("control: an account without OTP is not asked", end["end"] == "signed-in" and not keycloak_answers(hops),
          end["end"])


def another_user_in_the_session():
    """A browser signed in through Google that is asked to sign in again cannot come back as another account. A rule
    the product rests on, not a test for one CVE: it holds on Keycloak 26.8.2 too."""
    for how, hint, identities, act in (
            ("through Google", "google", [google("g-bea", "bea@" + MAIL)], None),
            ("with a password", None, [], type_password(PASSWORD, "olga@" + MAIL))):
        browser = Browser()
        first = sign_in(browser, "google", [google("g-ann", "ann@" + MAIL)])[1]
        end = sign_in(browser, hint, identities, act, extra={"prompt": "login"})[1]
        check("a browser signed in through Google: the login as another user %s is refused" % how,
              first["end"] == "signed-in" and first["claims"]["sub"] == S["ann"] and end["end"] == "page"
              and (end["status"] >= 400 or "Invalid" in end["text"]),
              "%s, then %s %s %r" % (first["end"], end["end"], end.get("status"), end.get("text", "")[:120]))
        after = sign_in(browser, None, [])[1]
        check("and the browser's session is still the first user's", after["end"] == "signed-in"
              and after["claims"]["sub"] == S["ann"], after["end"])


def org_rules():
    token = owner_token()
    status, domain = api("POST", "/organizations/%s/sso/domains" % S["org"], token, {"domain": ORG_DOMAIN})
    with open(DIR + "/dns/txt.json", "w") as txt:  # in place: the fake DNS reads the same file
        json.dump({domain["recordName"].rstrip(".").lower(): [domain["recordValue"]]}, txt)
    status, verified = api("POST", "/organizations/%s/sso/domains/%s/verify" % (S["org"], ORG_DOMAIN), token)
    owner = ADMIN_API.user("olga@" + MAIL)["id"]
    status, sso = api("PUT", "/organizations/%s/sso" % S["org"], token, {
        "protocol": "oidc", "discoveryUrl": ORG_ISS + "/.well-known/openid-configuration", "clientId": "drill-org",
        "clientSecret": secrets.token_hex(16), "providerName": "Orgco SSO", "defaultRole": "MEMBER", "autoProvision": True,
        "trustEmail": True, "enabled": True, "enforceSso": True, "breakGlassSubs": [owner]})
    if not check("the organization verifies %s and enforces its own provider" % ORG_DOMAIN,
                 status == 200 and verified.get("verified") is True and sso.get("enforceSso") is True, "%s %s" % (status, sso)):
        return
    email = "otto@" + ORG_DOMAIN
    hops, end = sign_in(Browser(), "google", [google("g-otto", email)])
    status, answer = api_user(end["access_token"])
    check("Google with an address of the enforcing organization's domain is refused (sso_required)",
          status == 403 and "sso_required" in json.dumps(answer), "POST /user %s %s" % (status, answer))
    restart_api()
    check("the reconcile removes the account Google made there, which holds nothing",
          eventually(lambda: not ADMIN_API.users(email)), "")

    squat = "oscar@" + ORG_DOMAIN
    squatter = ADMIN_API.make_user(squat, False, "the-squatters-" + PASSWORD)
    pages = []

    def watch(page, state):
        pages.append(page.text()[:120])
        return press_button("submitAction", "linkAccount")(page, state)

    hops, end = sign_in(Browser(), sso["alias"], [{"sub": "o-oscar", "email": squat, "email_verified": True, "name": "Oscar"}], watch)
    mail = [t for t in pages + [end.get("text", "")] if "email" in t.lower() and ("sent" in t.lower() or "verify" in t.lower())]
    # The stock flow would first show "Account already exists" with Review profile and Add to existing account.
    confirm = [t for t in pages if "already exists" in t.lower() or "review profile" in t.lower()]
    flow = ADMIN_API.idp(sso["alias"]).get("firstBrokerLoginFlowAlias")
    check("a squatted address and the organization's first sign-in (product flow): no link by mail, no confirm page, "
          "only the squatter's password",
          flow == FIRST and end["end"] == "page" and "link your account" in end["text"] and end["text"].count("Password")
          and not mail and not confirm and ADMIN_API.links(squatter) == []
          and not ADMIN_API.linked(sso["alias"], "o-oscar") and not ADMIN_API.call("GET", "")["smtpServer"],
          "flow %r, pages %s, end %r, links %s" % (flow, pages, end.get("text", "")[:80], ADMIN_API.links(squatter)))


def verify_email_rule():
    ADMIN_API.call("PUT", "", {"verifyEmail": True})
    ADMIN_API.call("POST", "/identity-provider/instances", {
        "alias": "github", "providerId": "github", "enabled": True, "config": {"clientId": "drill-github", "clientSecret": "x"}})
    restart_api()
    off = eventually(lambda: ADMIN_API.idp("github")["enabled"] is False)
    check("a provider that does not prove the address cannot stay on while Verify email is on",
          off and ADMIN_API.idp("google")["enabled"] is True, "github on %s, google (control) on %s" % (
              ADMIN_API.idp("github")["enabled"], ADMIN_API.idp("google")["enabled"]))
    ADMIN_API.call("PUT", "", {"verifyEmail": False})


def sql(database, statement):
    return subprocess.run(COMPOSE + ["exec", "-T", "postgres", "psql", "-U", "proxcloud", "-d", database, "-v", "ON_ERROR_STOP=1", "-qtAc", statement],
                          check=True, capture_output=True, text=True).stdout.strip()


def realm_mail():
    """The customer realm's mail server and whether "Forgot password?" is on. The password from Keycloak's database:
    its admin API masks it."""
    realm = ADMIN_API.call("GET", "")
    smtp = realm["smtpServer"]
    if "password" in smtp:
        smtp["password"] = sql("keycloak", "SELECT s.value FROM realm_smtp_config s JOIN realm r ON r.id = s.realm_id "
                                           "WHERE r.name = 'clients' AND s.name = 'password'")
    return smtp, realm["resetPasswordAllowed"]


def forgot_link():
    verifier, challenge = pkce()
    browser = Browser()
    url = authorize_url("proxcloud-ui", CALLBACK, challenge)
    page = Page(browser.fetch("GET", url)[2])
    return browser, next((urllib.parse.urljoin(url, l["href"]) for l in page.links if "reset-credentials" in l.get("href", "")), None)


def ask_reset(who):
    """Ask for a reset on the sign-in page: the browser, and the link of the mail (None: no mail within 30 seconds)."""
    old = set(glob.glob(DIR + "/mail/*.eml"))
    browser, link = forgot_link()
    form_page = Page(browser.fetch("GET", link)[2]).form_with("username")
    browser.fetch("POST", urllib.parse.urljoin(link, form_page["action"]), {"username": who})
    eventually(lambda: set(glob.glob(DIR + "/mail/*.eml")) - old, 30)
    mails = [mailparser.message_from_bytes(open(f, "rb").read(), policy=mailparser.policy.default)
             for f in set(glob.glob(DIR + "/mail/*.eml")) - old]
    urls = [w for m in mails for w in m.get_body(("plain",)).get_content().split() if "/login-actions/action-token" in w]
    check("the reset mail arrives from the portal's sender", len(mails) == 1 and mails[0]["To"] == who and len(urls) == 1
          and mails[0]["From"] == "Drill Cloud <no-reply@drill.test>", repr([(m["From"], m["To"], m["Subject"]) for m in mails]))
    return browser, urls[0] if urls else REALM


def choose_password(password):
    def act(page, state):
        f = page.form_with("password-new")
        if not f or state.get("chosen"):
            return None
        state["chosen"] = True
        return "POST", f["action"], dict(f["inputs"], **{"password-new": password, "password-confirm": password})
    return act


def reset_with_otp():
    """An account with a one-time code: the mail alone sets no password and no new code."""
    who, key, new_password = "omar@" + MAIL, "drill-omar-secret-20", secrets.token_urlsafe(18)
    ADMIN_API.call("POST", "/users", {"username": who, "email": who, "emailVerified": True, "enabled": True, "credentials": [
        {"type": "password", "value": PASSWORD, "temporary": False},
        {"type": "otp", "secretData": json.dumps({"value": key}), "credentialData": json.dumps(
            {"subType": "totp", "digits": 6, "counter": 0, "period": 30, "algorithm": "HmacSHA1"})}]})
    user_id = ADMIN_API.user(who)["id"]

    def codes():
        return [c["id"] for c in ADMIN_API.call("GET", "/users/%s/credentials" % user_id) if c["type"] == "otp"]

    before, link = codes(), ask_reset(who)[1]
    right = totp(key)
    wrong = "%06d" % ((int(right) + 1) % 1000000)
    # In another browser than the one that asked, as a mail is often opened.
    hops, end = follow(Browser(), link, [], chain(type_code(wrong), type_code(right), choose_password(new_password)))
    forms = [n for _, _, p in hops if p for n in ("otp", "totpSecret", "password-new") if p.form_with(n)]
    check("a reset of an account with OTP asks for its code before the new password: a wrong one refused, no new one set up",
          forms == ["otp", "otp", "password-new"] and codes() == before, "%s, codes %d -> %d" % (forms, len(before), len(codes())))
    next_window()
    hops, end = sign_in(Browser(), None, [], chain(type_password(new_password, who), type_code(totp(key))))
    check("then the new password signs in with the code of before", end["end"] == "signed-in", repr(end.get("text", end["end"])))


def smtp_integration(username="", password=""):
    """The operator's SMTP integration, straight into the database (the password in plain text, which the API takes)."""
    sql("proxcloud", """INSERT INTO "thirdPartyIntegration" (id, doc) VALUES ('drill-smtp', '%s') ON CONFLICT (id) DO UPDATE SET doc = EXCLUDED.doc"""
        % json.dumps({"thirdParty": "SMTP", "config": {"domain": "fake-smtp", "port": 25, "username": username,
                      "fromName": "Drill Cloud", "fromEmail": "no-reply@drill.test"}, "secret": {"password": password}}))
    restart_api()


def realm_mail_rule():
    # As an installation made before v0.17.1 has it, with settings changed by hand that Keycloak resets when a write
    # leaves them out.
    device = {"oauth2DeviceCodeLifespan": 607, "oauth2DevicePollingInterval": 12}
    changed = dict({k: str(v) for k, v in device.items()}, parRequestUriLifespan="99", cibaBackchannelTokenDeliveryMode="ping",
                   cibaExpiresIn="300", cibaInterval="9")
    ADMIN_API.call("PUT", "", dict(device, resetPasswordAllowed=True, attributes=dict(ADMIN_API.call("GET", "")["attributes"], **changed)))

    def others():
        return {k: v for k, v in ADMIN_API.call("GET", "").items() if k not in ("smtpServer", "resetPasswordAllowed")}

    def check_others(when):
        now = others()
        check("%s changes no other setting of the realm" % when, now == by_hand,
              repr({k: (by_hand.get(k), now.get(k)) for k in by_hand.keys() | now.keys() if by_hand.get(k) != now.get(k)}))

    by_hand = others()
    check("the settings changed by hand are in the realm", changed.items() <= by_hand["attributes"].items(), repr(by_hand["attributes"]))
    restart_api()
    off = eventually(lambda: realm_mail() == ({}, False))
    check("without a mail server the sign-in page does not offer Forgot password?", off and forgot_link()[1] is None, repr(realm_mail()))
    check_others("turning the link off")

    who = "maya@" + MAIL
    ADMIN_API.make_user(who, True)
    smtp_integration()
    on = eventually(lambda: realm_mail()[1])
    link = forgot_link()[1]
    if not check("the SMTP integration reaches the customer realm and the sign-in page offers Forgot password?",
                 on and link is not None, repr(realm_mail())):
        return
    check_others("writing the mail server")
    browser, url = ask_reset(who)
    new_password = secrets.token_urlsafe(18)
    follow(browser, url, [], choose_password(new_password))
    hops, end = sign_in(Browser(), None, [], type_password(new_password, who))
    check("the link of the mail sets a new password that signs in", end["end"] == "signed-in", repr(end.get("text", end["end"])))

    reset_with_otp()

    ADMIN_API.call("PUT", "", {"resetCredentialsFlow": "reset credentials"})  # as before v0.17.1: the job below sets it
    smtp_integration("relay", "drill-mail-secret")
    wrote = eventually(lambda: realm_mail()[0].get("password") == "drill-mail-secret")
    before = realm_mail()
    compose("run", "--rm", "-e", "IMPORT_CACHE_ENABLED=false", "keycloak-config")
    check("a password set in the integration reaches the realm, and the realm job run again keeps the mail server",
          wrote and realm_mail() == before and before[1], "%s -> %s" % (sorted(before[0]), sorted(realm_mail()[0])))
    flow = ADMIN_API.call("GET", "")["resetCredentialsFlow"]
    check("the realm job puts an older realm on the reset flow that asks for the one-time code", flow == "proxcloud reset password", flow)
    logs = subprocess.run(COMPOSE + ["logs", "api", "keycloak"], capture_output=True, text=True).stdout
    trail = sql("proxcloud", """SELECT string_agg(doc::text, ' ') FROM "auditEvent" WHERE doc->>'action' = 'sso.realm_mail_updated'""")
    check("the password is in no log and no audit event", "fake-smtp" in trail and "drill-mail-secret" not in logs + trail, trail[:300])

    ADMIN_API.call("PUT", "", {"smtpServer": {"host": "by-hand.drill.test", "from": "it@drill.test"}})
    restart_api()
    time.sleep(5)
    check("a mail server set in Keycloak by hand stays", realm_mail()[0].get("host") == "by-hand.drill.test", repr(realm_mail()))
    # The command of the self-hosting guide (sso.md).
    kcadm = "/opt/keycloak/bin/kcadm.sh"
    compose("exec", "-T", "-e", "KC_CLI_PASSWORD", "keycloak", kcadm, "config", "credentials", "--config", "/tmp/kcadm.config",
            "--server", "http://localhost:8080", "--realm", "master", "--user", "admin")
    compose("exec", "-T", "keycloak", kcadm, "update", "realms/clients", "--config", "/tmp/kcadm.config", "-s", "smtpServer={}")
    restart_api()
    check("removed there, the portal's comes back", eventually(lambda: realm_mail()[0].get("host") == "fake-smtp"), repr(sorted(realm_mail()[0].items())))

    sql("proxcloud", """DELETE FROM "thirdPartyIntegration" WHERE id = 'drill-smtp'""")
    restart_api()
    check("the integration removed takes the mail server and the link away", eventually(lambda: realm_mail() == ({}, False)), repr(realm_mail()))


# ---------------------------------------------------------------- races
def to_callback(browser, hint, identity):
    """A sign-in up to the provider's answer: the URL of Keycloak's broker endpoint with the code, not yet opened."""
    verifier, challenge = pkce()
    hops, end = follow(browser, authorize_url("proxcloud-ui", CALLBACK, challenge, hint), [])
    query = {k: v[0] for k, v in urllib.parse.parse_qs(urllib.parse.urlsplit(end["url"]).query).items()}
    status, location, _ = browser.fetch("POST", end["url"].split("?")[0], dict(query, claims=json.dumps(identity)))
    return location, verifier


def race(legs):
    """Open the broker endpoints of the legs [(browser, callback, verifier)] at the same instant and follow each to its
    end. Returns the ends and whether the legs ran at the same time."""
    barrier, ends, spans = threading.Barrier(len(legs)), [None] * len(legs), [None] * len(legs)

    def run(i, browser, callback, verifier):
        barrier.wait()
        start = time.monotonic()
        try:
            ends[i] = follow(browser, callback, [], None, "proxcloud-ui", CALLBACK, verifier)[1]
        except Exception as error:  # a leg that dies is an end too; the outcome check judges the accounts
            ends[i] = {"end": "error", "error": str(error)}
        spans[i] = (start, time.monotonic())

    threads = [threading.Thread(target=run, args=(i,) + leg) for i, leg in enumerate(legs)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    together = all(a[0] < b[1] and b[0] < a[1] for a in spans for b in spans)
    return ends, together


def one_identity_defects(email, alias, sub):
    """What is wrong after two tabs signed one new identity in: anything but one account holding exactly that link."""
    users = ADMIN_API.users(email)
    defects = [] if len(users) == 1 else ["%d accounts" % len(users)]
    if len(users) == 1 and ADMIN_API.links(users[0]["id"]) != [(alias, sub)]:
        defects.append("links %s" % ADMIN_API.links(users[0]["id"]))
    if len(ADMIN_API.linked(alias, sub)) != 1:
        defects.append("%d accounts hold the link" % len(ADMIN_API.linked(alias, sub)))
    return defects


def one_address_defects(email, identities):
    """What is wrong after two providers brought one new address: anything but one account holding one of the links."""
    users = ADMIN_API.users(email)
    if len(users) != 1:
        return ["%d accounts" % len(users)]
    links = ADMIN_API.links(users[0]["id"])
    held = sum(len(ADMIN_API.linked(alias, sub)) for alias, sub in identities)
    return [] if len(links) == 1 and links[0] in identities and held == 1 else ["links %s, %d links in all" % (links, held)]


def races():
    # The control: each check sees the broken outcome it is there to catch, built by hand.
    orphan = ADMIN_API.make_user("race-control-1@" + MAIL, True, None)
    double = ADMIN_API.make_user("race-control-2@" + MAIL, True, None)
    for alias, sub in (("google", "rc-a"), ("google2", "rc-b")):
        ADMIN_API.call("POST", "/users/%s/federated-identity/%s" % (double, alias),
                       {"identityProvider": alias, "userId": sub, "userName": sub})
    check("control: the outcome checks catch an account left without its link and an account with two links",
          one_identity_defects("race-control-1@" + MAIL, "google", "rc-orphan") != []
          and one_address_defects("race-control-2@" + MAIL, [("google", "rc-a"), ("google2", "rc-b")]) != [], "")
    for name, make in (
            ("two tabs, one new identity", lambda i: [("google", "r1-%d" % i)] * 2),
            ("two providers, one new address", lambda i: [("google", "r2a-%d" % i), ("google2", "r2b-%d" % i)])):
        bad, together, collided = [], 0, 0
        for i in range(LOOPS):
            email = "%s-%d@%s" % (name.split(",")[0].replace(" ", "-"), i, MAIL)
            identities = make(i)
            shared = Browser()  # two tabs share one browser; two providers are two people
            legs = []
            for alias, sub in identities:
                browser = shared if identities[0] == identities[1] else Browser()
                legs.append((browser,) + to_callback(browser, alias, google(sub, email)))
            ends, same_time = race(legs)
            together += same_time
            # Both legs reached the account's creation at once: one of them ends on Keycloak's error, not on the
            # re-authentication page a later leg gets.
            collided += any(e["end"] != "signed-in" and "link your account" not in e.get("text", "") for e in ends)
            defects = one_identity_defects(email, *identities[0]) if identities[0] == identities[1] else \
                one_address_defects(email, identities)
            if defects:
                bad.append("loop %d: %s (%s)" % (i, defects, [e["end"] for e in ends]))
        check("%s, %d times at the same instant: one account, one link each time" % (name, LOOPS),
              not bad and together == LOOPS and collided > 0,
              "legs ran together %d/%d, both reached the account's creation at once %d/%d; %s" % (
                  together, LOOPS, collided, LOOPS, bad[:3]))


# ---------------------------------------------------------------- the realm job
def flow_pointers():
    return {a: (ADMIN_API.idp(a).get("firstBrokerLoginFlowAlias"), ADMIN_API.idp(a).get("postBrokerLoginFlowAlias"))
            for a in ("google", "google2")}


def realm_job_again():
    ADMIN_API.call("POST", "/authentication/flows/browser/copy", {"newName": "drill hand-made"})
    ADMIN_API.call("POST", "/identity-provider/instances", {
        "alias": "hand-oidc", "providerId": "oidc", "enabled": False, "config": {
            "clientId": "drill-hand", "clientSecret": "x", "authorizationUrl": ORG_ISS + "/o/oauth2/v2/auth",
            "tokenUrl": ORG_ISS + "/token"}})
    before = (ADMIN_API.flows(), {a: ADMIN_API.idp(a)["internalId"] for a in ("google", "google2", "hand-oidc")}, flow_pointers())
    compose("run", "--rm", "keycloak-config")
    after = (ADMIN_API.flows(), {a: ADMIN_API.idp(a)["internalId"] for a in ("google", "google2", "hand-oidc")}, flow_pointers())
    check("the realm job run again keeps the hand-made flow, the hand-added providers and the flows they point at",
          after == before and "drill hand-made" in after[0], "flows %d -> %d, providers %s" % (len(before[0]), len(after[0]), after[1:]))


def killed_realm_job():
    """keycloak-config-cli changes a flow in use by pointing its providers at Keycloak's stock flow for a moment. A job
    killed then leaves them there; the API's reconcile puts the product's flow back."""
    clients = json.load(open(os.path.join(os.environ["DRILL_SRC"], "..", "..", "deploy", "compose", "keycloak-config", "clients.json")))
    mid = None
    for attempt in range(6):
        changed = os.path.join(DIR, "changed")
        os.makedirs(changed, exist_ok=True)
        for f in clients["authenticationFlows"]:
            if f["alias"] == FIRST:
                f["description"] = "drill change %d" % attempt  # a changed flow each time: the job makes it again
        with open(os.path.join(changed, "clients.json"), "w") as out:
            json.dump(clients, out)
        os.chmod(changed, 0o755)
        os.chmod(os.path.join(changed, "clients.json"), 0o644)
        name = "proxcloud-sso-drill-killed-job"
        job = subprocess.Popen(COMPOSE + ["run", "--rm", "--name", name, "-v", changed + ":/config:ro", "keycloak-config"],
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        while job.poll() is None:
            if ADMIN_API.idp("google").get("firstBrokerLoginFlowAlias") != FIRST:
                subprocess.run(["docker", "kill", name], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                break
        job.wait()
        subprocess.run(["docker", "rm", "-f", name], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        mid = flow_pointers()
        if any(first != FIRST for first, post in mid.values()):
            break
    if not check("the realm job killed while it changes a flow leaves the providers off the product's flow",
                 any(first != FIRST for first, post in mid.values()), "%s after %d attempts" % (mid, attempt + 1)):
        return
    # The next run of the job makes the flow again if the kill left it half made. Without the import cache: the killed
    # run never stored its checksum (the last step of an import), so the realm still holds the checksum of the files
    # the job runs with now and a cached run would skip the realm.
    rerun = subprocess.run(COMPOSE + ["run", "--rm", "-e", "IMPORT_CACHE_ENABLED=false", "keycloak-config"],
                           stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    print(rerun.stdout, end="", flush=True)
    if not check("the realm job run again after the kill makes the product's flow", rerun.returncode == 0
                 and FIRST in ADMIN_API.flows(), "exit %d" % rerun.returncode):
        return
    restart_api()
    restored = eventually(lambda: all(first == FIRST for first, post in flow_pointers().values()))
    check("the API's reconcile puts the product's flow back on every provider", restored, "%s -> %s" % (mid, flow_pointers()))


SCENARIOS = (pins, new_person, mcp_audience, invited_person, second_provider, other_external_id, no_address, unverified_google,
             password_account, address_is_fixed, console_link, otp_after_social, another_user_in_the_session, org_rules,
             verify_email_rule, realm_mail_rule, races, realm_job_again, killed_realm_job)

if __name__ == "__main__":
    setup()
    for scenario in SCENARIOS:
        print("== " + scenario.__name__, flush=True)
        try:
            scenario()
        except Exception as error:  # the next scenario still runs; this one counts as failed
            check(scenario.__name__ + " stopped", False, "%s: %s" % (type(error).__name__, error))
    print("\n%d check(s) failed: %s" % (len(FAILED), FAILED) if FAILED else "\nevery check passed")
    sys.exit(1 if FAILED else 0)
