#!/usr/bin/env python3
"""Seed what an operator needs before customers can use a Proxmox provider, through the
admin API: platform configuration + region, flavor catalog, billing configuration, public
price plan + rules, provider default quota. Idempotent: existing documents are updated,
never duplicated. Register the provider first (admin console or POST /admin/service).

    deploy/seed/seed-operator.py --provider "My Proxmox"

Environment: PROXCLOUD_ADMIN_KEY, an Admin API key as `proxcloud-api admin-key create` prints it
({"id": "pk...", "secretKey": "sk..."}; the operator console makes one under System -> API keys),
and PROXCLOUD_HOST (localhost; API :8080) or PROXCLOUD_API in full. Every call is signed with the
key (SigV4), so no client needs the password grant.
"""
import argparse, datetime, hashlib, hmac, json, os, pathlib, sys, urllib.error, urllib.parse, urllib.request

HERE = pathlib.Path(__file__).resolve().parent
HOST = os.environ.get("PROXCLOUD_HOST", "localhost")
API = os.environ.get("PROXCLOUD_API", f"http://{HOST}:8080/api/v1")
# Resource types the platform bills today; the seed file also prices managed services. The sandbox CPU + RAM rule
# holds the default price decided on 2026-11-28; the sandbox GPU and snapshot rules are placeholders until a rate is
# signed. All three keep their PLACEHOLDER names: the rules are matched by name below, so a renamed rule would be
# added beside the old one on a seeded site and both would be charged. The function rule carries the same decided
# price under a name of its own (no seeded site has an older one); a site that offers no functions has no FUNCTION
# row for it to bill. The same holds for the container registry's rule.
RULE_TYPES = {"instance", "instance_traffic", "volume", "floating_ip", "image", "bucket", "share", "server_protection",
              "server_snapshot", "sandbox", "sandbox_snapshot", "function", "registry"}
DEFAULT_QUOTA = {"servers": 20, "vcpus": 80, "ramMb": 102400, "diskGb": 2000, "networks": 10, "floatingIps": 5}


def admin_key():
    raw = os.environ.get("PROXCLOUD_ADMIN_KEY", "")
    try:
        key = json.loads(raw)
        return key["id"], key["secretKey"]
    except (ValueError, TypeError, KeyError):
        sys.exit('PROXCLOUD_ADMIN_KEY must be an Admin API key: {"id": "pk...", "secretKey": "sk..."}')


def _sign(key, msg):
    return hmac.new(key, msg.encode(), hashlib.sha256).digest()


def sigv4_headers(method, url, body, access_key, secret_key, amz_date):
    """The signer of installer/library/proxcloud_api.py: host + x-amz-date signed, scope us-east-1/execute-api,
    as pkg/auth/sigv4.go verifies (seed_test.go runs this one against it)."""
    u = urllib.parse.urlsplit(url)
    query = "&".join(sorted(
        "%s=%s" % (urllib.parse.quote(k, safe="-_.~"), urllib.parse.quote(v, safe="-_.~"))
        for k, v in urllib.parse.parse_qsl(u.query, keep_blank_values=True)
    ))
    canonical = "\n".join([
        method, u.path or "/", query,
        "host:%s\nx-amz-date:%s\n" % (u.netloc, amz_date),
        "host;x-amz-date", hashlib.sha256(body).hexdigest(),
    ])
    date = amz_date[:8]
    scope = "%s/us-east-1/execute-api/aws4_request" % date
    to_sign = "\n".join(["AWS4-HMAC-SHA256", amz_date, scope, hashlib.sha256(canonical.encode()).hexdigest()])
    key = ("AWS4" + secret_key).encode()
    for part in (date, "us-east-1", "execute-api", "aws4_request"):
        key = _sign(key, part)
    signature = hmac.new(key, to_sign.encode(), hashlib.sha256).hexdigest()
    return {
        "Host": u.netloc,
        "X-Amz-Date": amz_date,
        "Authorization": "AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=host;x-amz-date, Signature=%s" % (access_key, scope, signature),
    }


class Admin:
    def __init__(self, key):
        self.key_id, self.secret = key

    def __call__(self, method, path, body=None, ok_404=False):
        url = API + "/admin" + path
        data = json.dumps(body).encode() if body is not None else b""
        amz_date = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
        headers = sigv4_headers(method, url, data, self.key_id, self.secret, amz_date)
        headers["Content-Type"] = "application/json"
        req = urllib.request.Request(url, method=method, data=data or None, headers=headers)
        try:
            with urllib.request.urlopen(req, timeout=60) as res:
                raw = res.read()
        except urllib.error.HTTPError as err:
            if ok_404 and err.code == 404:
                return None
            sys.exit(f"{method} {path}: {err.code} {err.read().decode()[:400]}")
        return json.loads(raw).get("data") if raw else None


def load(name):
    return json.loads((HERE / name).read_text())


def upsert_by_name(admin, path, name, doc):
    """PUT over the document called name in the list at path, POST it when absent."""
    found = next((d for d in admin("GET", path) or [] if d.get("name") == name), None)
    if found:
        return admin("PUT", f"{path}/{found['id']}", doc)
    return admin("POST", path, doc)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--provider", required=True, help="name of the registered Proxmox provider")
    args = ap.parse_args()
    admin = Admin(admin_key())

    svc = next((s for s in admin("GET", "/service") or [] if s.get("name") == args.provider), None)
    if not svc:
        sys.exit(f'provider "{args.provider}" is not registered')
    cfg = svc.get("config") or {}
    region = cfg.get("region") or next(iter(cfg.get("regions") or {}), "")

    plat = load("platform-configuration.json")
    plat["regions"] = [{"serviceId": svc["id"], "region": region, "order": 0}]
    saved = upsert_by_name(admin, "/platform-configuration", plat["name"], plat)
    print(f"platform configuration {saved['id']} region {region}")

    for fl in load("flavors.json"):
        admin("PUT", f"/flavors/{fl['slug']}", fl)
    print("flavors:", ", ".join(f["slug"] for f in admin("GET", "/flavors")))

    bill = load("billing-configuration.json")
    current = admin("GET", "/billing/configuration/current", ok_404=True)
    saved = admin("PUT", f"/billing/configuration/{current['id']}", {**current, **bill}) if current \
        else admin("POST", "/billing/configuration", bill)
    print(f"billing configuration {saved['id']} ({saved.get('baseCurrency')})")

    seed = load("price-plan-seed.json")
    plan = upsert_by_name(admin, "/price-plan", seed["plan"]["name"], seed["plan"])
    existing = {r["name"]: r["id"] for r in admin("GET", f"/price-plan/{plan['id']}/rule") or []}
    rules = [r for r in seed["rules"] if r["resourceType"] in RULE_TYPES]
    for rule in rules:
        rule = {**rule, "pricePlanId": plan["id"]}
        if rule["name"] in existing:
            admin("PUT", f"/price-plan/rule/{existing[rule['name']]}", rule)
        else:
            admin("POST", "/price-plan/rule", rule)
    print(f"price plan {plan['id']}: {len(rules)} rules")

    admin("PUT", f"/service/{svc['id']}/quota", DEFAULT_QUOTA)
    print("default quota:", DEFAULT_QUOTA)


if __name__ == "__main__":
    main()
