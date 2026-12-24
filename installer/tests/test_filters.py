#!/usr/bin/env python3
"""Runnable check of the installer's decisions: python3 installer/tests/test_filters.py"""
import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "filter_plugins"))
sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "library"))
import proxcloud as f  # noqa: E402
import proxcloud_api as api  # noqa: E402

STD = [
    {"storage": "local", "type": "dir", "content": "backup,iso,vztmpl,import"},
    {"storage": "local-lvm", "type": "lvmthin", "content": "images,rootdir"},
    {"storage": "local-zfs", "type": "zfspool", "content": "rootdir,images"},
    {"storage": "nas-backup", "type": "nfs", "content": "backup"},
    {"storage": "nas-capacity", "type": "nfs", "content": "images"},
    {"storage": "nas-templates", "type": "nfs", "content": "iso,import,images"},
]
c = f.classify_storages(STD)
assert c["tier"] == "standard"
assert set(c["profiles"]) == {"std", "local-lvm", "capacity"}, c["profiles"]
assert c["profiles"]["std"]["storages"] == {"*": "local-zfs"}
assert c["profiles"]["capacity"]["storages"] == {"*": "nas-capacity"}
assert c["templates"] == ["nas-templates"] and c["backups"] == ["local", "nas-backup"]
assert c["imports"] == ["local", "nas-templates"]
# An attached ESXi host lists import content and is read-only: the template build must not pick it.
assert f.classify_storages([{"storage": "esx-1", "type": "esxi", "content": "import"}, *STD])["imports"] == c["imports"]
assert f.default_profile(c["profiles"]) == "std" and f.default_profile(c["profiles"], "capacity") == "capacity"

c = f.classify_storages([{"storage": "ceph", "type": "rbd", "content": "images"}])
assert c["tier"] == "full" and c["profiles"]["ceph"]["shared"]
assert f.default_profile(c["profiles"]) == "ceph"

assert f.fio_class(0.5, 50000) == "performance"
assert f.fio_class(3, 50000) == "standard"
assert f.fio_class(9, 50000) == "capacity"
assert f.fio_class(0.5, 100) == "capacity"  # IOPS can only downgrade
assert f.fio_class(1.5, 900, 2, 5, 500) == "performance"  # thresholds are knobs

# A re-run keeps what the operator set on the provider, adds what is new, and a site value wins.
assert f.kept_profiles({"a": 1, "new": 2}, {}, {"a": 9}) == {"a": 9, "new": 2}
assert f.kept_profiles({"a": 1}, {"site": 3}, {"a": 9}) == {"site": 3}
assert f.kept_default_profile({"std": 1, "ceph": 2}, "ceph", "", "std") == "std"  # Ceph added later moves nothing
assert f.kept_default_profile({"std": 1, "ceph": 2}, "ceph", "", "") == "ceph"  # first run
assert f.kept_default_profile({"ceph": 2}, "ceph", "", "std") == "ceph"  # its profile is gone
assert f.kept_default_profile({"std": 1, "ceph": 2}, "ceph", "std", "ceph") == "std"
stored = {"a": {"class": "standard", "suggestedClass": "capacity"}}
assert f.storage_classes({"a": {"class": "performance"}, "b": {"class": "capacity"}}, {}, stored) == {
    "a": {"class": "standard", "suggestedClass": "performance"}, "b": {"suggestedClass": "capacity"}}
assert f.storage_classes({}, {"a": "capacity"}, stored)["a"]["class"] == "capacity"
assert stored["a"]["class"] == "standard"  # input untouched: the first run's `provider` is rendered again later

assert f.template_nodes(["b", "a"], False) == ["a", "b"]
assert f.template_nodes(["b", "a"], True) == ["a"]
assert f.template_nodes(["b", "a"], True, True) == ["a", "b"]
assert f.template_nodes(["b", "a"], False, False) == ["a"]

want = [{"path": "/pool", "role": "R", "propagate": 1, "user": "u@pve", "token": "u@pve!t"}]
rows = [{"path": "/pool", "roleid": "R", "type": "user", "ugid": "u@pve", "propagate": 1}]
assert f.pve_acl_missing(rows, want) == [{"path": "/pool", "roles": "R", "propagate": 1, "tokens": "u@pve!t"}]
rows.append({"path": "/pool", "roleid": "R", "type": "token", "ugid": "u@pve!t", "propagate": 1})
assert f.pve_acl_missing(rows, want) == []
# An entry for the user alone, or the token alone.
assert f.pve_acl_missing([], [{"path": "/s", "role": "R", "propagate": 1, "user": "u@pve", "token": ""}]) == [{"path": "/s", "roles": "R", "propagate": 1, "users": "u@pve"}]
assert f.pve_acl_missing([], [{"path": "/s", "role": "R", "propagate": 0, "user": "", "token": "u@pve!t"}]) == [{"path": "/s", "roles": "R", "propagate": 0, "tokens": "u@pve!t"}]

# Bootstrap ISOs hold kubeadm join tokens: node-local only, and the only iso store the CAPMOX token sees.
assert f.boot_iso_problem(STD, "local", "local-zfs") == ""
assert "is shared" in f.boot_iso_problem(STD, "nas-templates", "local-zfs")
assert "is shared" in f.boot_iso_problem(STD + [{"storage": "d", "type": "dir", "content": "iso", "shared": 1}], "d", "local-zfs")
assert "does not take ISO" in f.boot_iso_problem(STD, "local-zfs", "local-zfs")
assert "does not exist" in f.boot_iso_problem(STD, "gone", "local-zfs")
assert "on either" in f.boot_iso_problem(STD, "local", "nas-templates")
# Stage 00 refuses a tenant network the portal's save check would refuse at stage 60, after stages 10 to 55 ran.
import yaml  # noqa: E402

NET = yaml.safe_load(open(os.path.join(os.path.dirname(__file__), "..", "playbooks", "group_vars", "all", "defaults.yml")))["pc_defaults"]["network"]
assert f.tenant_network_problem(NET) == "", f.tenant_network_problem(NET)
for edit in [{"kind": "simple"}, {"kind": "vlan", "bridge": "vmbr1"}, {"isolation": "evpn"}, {"isolation": "evpn-per-project"},
             {"cidr_pool": "10.100.0.0/24"}, {"cidr_pool": "10.100.0.1/16"}, {"default_zone": "zone1234"}, {"kind": "overlay", "isolation": "evpn"},
             {"kind": "vlan", "bridge": "vmbr1", "vlan_min": 1, "vlan_max": 4094}, {"kind": "vlan", "bridge": "vmbr1", "vlan_min": 7, "vlan_max": 7},
             {"kind": "vlan", "bridge": "vmbr1", "vlan_min": "100", "vlan_max": " 199 "}, {"kind": "vlan", "bridge": "vmbr1", "vlan_min": 100.0, "vlan_max": "199.0"},
             {"kind": "simple", "vlan_min": 0, "vlan_max": "x"}]:
    assert f.tenant_network_problem(dict(NET, **edit)) == "", (edit, f.tenant_network_problem(dict(NET, **edit)))
for edit, want in [
    ({"kind": "vxlan"}, "network.kind must be evpn, simple or vlan"),
    ({"kind": "vlan"}, "network.kind vlan needs network.bridge"),  # the shipped bridge is ""
    ({"kind": "simple", "isolation": "evpn"}, "network.kind must be evpn"),
    ({"kind": "vlan", "bridge": "vmbr1", "isolation": "evpn-per-project"}, "not vlan"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_min": 0}, "network.kind vlan gives tenant networks the VLAN tags network.vlan_min to network.vlan_max"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_max": 4095}, "not 100 to 4095"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_min": None}, "not None to 199"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_min": 100.5}, "whole numbers from 1 to 4094"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_min": "-1"}, "whole numbers from 1 to 4094"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_max": "199.5"}, "whole numbers from 1 to 4094"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_max": "nan"}, "whole numbers from 1 to 4094"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_min": True}, "whole numbers from 1 to 4094"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_max": "many"}, "whole numbers from 1 to 4094"),
    ({"kind": "vlan", "bridge": "vmbr1", "vlan_min": 200, "vlan_max": 100}, "vlan_min at most vlan_max, not 200 to 100"),
    ({"cidr_pool": "10.100.0.0/25"}, "network.cidr_pool must be an IPv4 range of /24 or larger"),
    ({"cidr_pool": "fd00::/48"}, "network.cidr_pool must be"),
    ({"cidr_pool": "10.100.0.0"}, "network.cidr_pool must be"),
    ({"cidr_pool": "10.100.0.0/255.255.0.0"}, "network.cidr_pool must be"),
    ({"cidr_pool": ""}, "network.cidr_pool must be"),
    ({"default_zone": "overlay12"}, "network.default_zone must have 1 to 8 characters"),
    ({"default_zone": ""}, "network.default_zone must have 1 to 8 characters"),
]:
    assert want in f.tenant_network_problem(dict(NET, **edit)), (edit, f.tenant_network_problem(dict(NET, **edit)))

assert f.iso_stores(STD + [{"storage": "off", "type": "dir", "content": "iso", "disable": 1}]) == [s["storage"] for s in STD if "iso" in s.get("content", "")]
# Stage 10's check: a store is in the token's view with Datastore.Audit or AllocateSpace there, as PVE answers it.
res = [{"item": "local", "json": {"data": {"/storage/local": {"Datastore.Audit": 1, "Datastore.AllocateTemplate": 1}}}},
       {"item": "nas-templates", "json": {"data": {"/storage/nas-templates": {}}}},
       {"item": "cephfs", "json": {"data": {"/storage/cephfs": {"Datastore.AllocateSpace": 1}}}},
       {"item": "gone", "json": {"data": {}}}]
assert f.visible_stores(res) == ["local", "cephfs"]
assert "playbooks/10-pve-identity.yml playbooks/30" in open(os.path.join(os.path.dirname(__file__), "..", "Makefile")).read()  # make upgrade runs stage 10

# The services cluster's CAPMOX token sees only its boot and ISO stores, so CAPMOX cannot pick another iso store;
# its user keeps /storage for the boot stores of the tenant clusters' tokens.
assert "{path: /storage, role: ProxCloudCAPI, propagate: 1, user: capmox@pve, token: \"\"}" in open(
    os.path.join(os.path.dirname(__file__), "..", "playbooks", "10-pve-identity.yml")).read()

# An ACL on a path replaces what its parent passes down: wherever split mode grants the portal token the mint role on
# a path it works under, the same path must keep its platform role.
stage = open(os.path.join(os.path.dirname(__file__), "..", "playbooks", "10-pve-identity.yml")).read()
for path in ("/pool", "/storage", "/sdn/zones"):
    for role in ("ProxCloudKubeMint", "ProxCloudPlatform"):
        row = f"{{path: {path}, role: {role}, propagate: 1, user: proxcloud@pve, token: proxcloud@pve!platform}}"
        # No mint role on /pool: the cluster tokens' pool rows pass on Pool.Allocate, and Permissions.Modify there
        # would let the portal token write any role on every pool.
        assert (row in stage) == ((path, role) != ("/pool", "ProxCloudKubeMint")), (path, role)
assert "mint_old_paths: [/access/groups, /pool]" in stage and "item.path in mint_old_paths" in stage
# The portal creates tokens for the members of one group only. On /access/groups itself PVE takes User.Modify for
# every user of the cluster, root@pam included, so no row sits there and the role on the other paths lacks it.
assert "path: /access/groups," not in stage and "/access/groups/proxcloud-kube, role: ProxCloudKubeToken, propagate: 0, user: proxcloud@pve" in stage
assert 'ProxCloudKubeMint: "Permissions.Modify"' in stage and "mint_group_users: [capmox@pve, csi@pve]" in stage

# SigV4 against the worked example the Go verifier also accepts (pkg/auth/sigv4_test.go signs the same way).
h = api.sigv4_headers("POST", "http://10.0.0.1:8080/api/v1/admin/service?b=1&a=2", b'{"x":1}', "pkA", "skB", "20261107T010203Z")
assert h["Host"] == "10.0.0.1:8080"
assert h["Authorization"].startswith("AWS4-HMAC-SHA256 Credential=pkA/20261107/us-east-1/execute-api/aws4_request, SignedHeaders=host;x-amz-date, Signature=")
assert h["Authorization"] != api.sigv4_headers("POST", "http://10.0.0.1:8080/api/v1/admin/service?a=2&b=1", b"{}", "pkA", "skB", "20261107T010203Z")["Authorization"]

# The CSI gateway admits the services nodes: a range covers exactly its addresses, nothing next to it.
assert f.ip_cidrs(["192.0.2.201-192.0.2.209"]) == ["192.0.2.201/32", "192.0.2.202/31", "192.0.2.204/30", "192.0.2.208/31"]
assert f.ip_cidrs(["192.0.2.7", "198.51.100.0/28"]) == ["192.0.2.7/32", "198.51.100.0/28"]

# The gateway's URL names the first mgmt node by address; the API is pinned to the node that has it.
nodes = {"items": [
    {"metadata": {"name": "m2"}, "status": {"addresses": [{"type": "InternalIP", "address": "192.0.2.11"}]}},
    {"metadata": {"name": "m1"}, "status": {"addresses": [{"type": "InternalIP", "address": "192.0.2.10"}, {"type": "Hostname", "address": "m1"}]}},
]}
assert f.node_with_address(nodes, "192.0.2.10") == "m1"
try:
    f.node_with_address(nodes, "192.0.2.99")
    raise AssertionError("an address no node has must fail")
except ValueError:
    pass

# The sandbox subnet: outside the tenant pool, every cluster address inside it.
sbx = {"subnet": "10.110.0.0/24", "gateway": "10.110.0.1", "nodes": "10.110.0.10-10.110.0.19", "metallb": "10.110.0.200-10.110.0.209",
       "snat": "198.51.100.7"}
assert f.sandbox_net_problem(sbx, "10.100.0.0/16") == ""
# Its own egress address (D14): required with no default, outside the subnet and the tenant pool; "node" shares
# the exit node's. The empty-case message says what to set and why, not just "invalid".
empty = f.sandbox_net_problem(dict(sbx, snat=""), "10.100.0.0/16")
assert "sandbox.network.snat is required and has no default" in empty and "abuse reports" in empty, empty
assert "sandbox.network.snat must be" in f.sandbox_net_problem(dict(sbx, snat="198.51.100.0/24"), "10.100.0.0/16")
assert "outside" in f.sandbox_net_problem(dict(sbx, snat="10.110.0.250"), "10.100.0.0/16")
assert "outside" in f.sandbox_net_problem(dict(sbx, snat="10.100.7.1"), "10.100.0.0/16")
assert "outside" in f.sandbox_net_problem(dict(sbx, snat="2001:db8::1"), "10.100.0.0/16")
assert f.sandbox_net_problem(dict(sbx, snat="node"), "10.100.0.0/16") == ""
assert "overlaps" in f.sandbox_net_problem(dict(sbx, subnet="10.100.9.0/24", gateway="10.100.9.1",
                                                nodes="10.100.9.10-10.100.9.19", metallb="10.100.9.200-10.100.9.209"), "10.100.0.0/16")
assert "IPv4 network" in f.sandbox_net_problem(dict(sbx, subnet=""), "10.100.0.0/16")
assert "IPv4" in f.sandbox_net_problem(dict(sbx, subnet="fd00::/64"), "10.100.0.0/16")
assert "outside" in f.sandbox_net_problem(dict(sbx, gateway="10.111.0.1"), "10.100.0.0/16")
assert "nodes" in f.sandbox_net_problem(dict(sbx, nodes="10.110.0.1-10.110.0.9"), "10.100.0.0/16")  # holds the gateway
assert "metallb" in f.sandbox_net_problem(dict(sbx, metallb="10.111.0.200-10.111.0.209"), "10.100.0.0/16")
assert "metallb" in f.sandbox_net_problem(dict(sbx, metallb=""), "10.100.0.0/16")
# The node range holds every machine of both groups (the system group is always built): ten addresses, ten machines.
assert f.sandbox_net_problem(sbx, "10.100.0.0/16", None, 10) == ""
short = f.sandbox_net_problem(sbx, "10.100.0.0/16", None, 11)
assert "holds 10 addresses and the cluster has 11 machines" in short and "sandbox.system_nodes.count" in short, short
# Nor any other network the isolation rules or the guardrail rely on: a services network equal to the sandbox subnet
# would cut tenants off their control planes, a blocked or public one would cut it off the nodes.
avoid = {"services.network": "10.110.0.1/24", "network.blocked_cidrs": [], "network.public.cidr": ""}
assert "services.network 10.110.0.1/24" in f.sandbox_net_problem(sbx, "10.100.0.0/16", avoid)
assert "network.blocked_cidrs" in f.sandbox_net_problem(sbx, "10.100.0.0/16", {"network.blocked_cidrs": ["10.0.0.0/8"]})
assert "network.public.cidr" in f.sandbox_net_problem(sbx, "10.100.0.0/16", {"network.public.cidr": "10.110.0.128/25"})
assert f.sandbox_net_problem(sbx, "10.100.0.0/16", {"services.network": "10.89.0.1/24", "network.blocked_cidrs": [],
                                                    "network.public.cidr": "203.0.113.0/24"}) == ""

# The guardrail must deny the services network, and its list must be the one network-policy.yaml denies.
assert f.sandbox_guardrail_problem({"services.network": "10.89.0.1/24"}) == ""
assert "services.network 192.0.2.0/24" in f.sandbox_guardrail_problem({"services.network": "192.0.2.1/24"})
assert "outside" in f.sandbox_guardrail_problem({"x": ["10.0.0.0/8", "11.0.0.0/8"]})  # partly outside
assert "outside" in f.sandbox_guardrail_problem({"x": "10.0.0.0/7"})
import re  # noqa: E402

policy = open(os.path.join(os.path.dirname(__file__), "..", "..", "deploy", "sandbox-cluster", "network-policy.yaml")).read()
assert set(re.findall(r"- cidr: (\S+)", policy)) - {"0.0.0.0/0"} == set(f.SANDBOX_GUARDRAIL_DENY), "guardrail drift"

# Stage 60 keeps svc/pve-api while any cluster still runs its tenant-side proxmox-csi controller on its own token.
import base64  # noqa: E402
import importlib.util  # noqa: E402

_spec = importlib.util.spec_from_file_location(
    "pve_forward", os.path.join(os.path.dirname(__file__), "..", "playbooks", "files", "pve-forward.py"))
fwd = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(fwd)


def _sec(name, csi_yaml):
    return {"metadata": {"namespace": "p1", "name": name}, "data": {"csi.yaml": base64.b64encode(csi_yaml.encode()).decode()}}


def _app(name, csi, managed=True):
    labels = {"app.kubernetes.io/managed-by": "proxcloud"} if managed else {}
    return {"metadata": {"namespace": "argocd", "name": name, "labels": labels},
            "spec": {"source": {"helm": {"valuesObject": {"proxmox": {"csi": csi}}}}}}


SC = [{"name": "std", "storage": "local-zfs"}]
GW = {"secretName": "c1-csi-gateway", "kubeconfigSecretName": "c1-admin-kubeconfig"}
assert fwd.users([_sec("c1-csi-config", "token_secret: x"), _sec("c2-csi-config", "namespace: csi-proxmox"),
                  _sec("c1-csi-gateway", "token_secret: x"), {"metadata": {"namespace": "p1", "name": "c3-csi-config"}}],
                 []) == ["p1/c1-csi-config"]
# A half-finished migration: the config Secret was rewritten but the Application patch failed.
assert fwd.users([_sec("c1-csi-config", "namespace: csi-proxmox")], [_app("c1", {"storageClasses": SC})]) == ["argocd/c1"]
assert fwd.users([], [_app("c1", {"storageClasses": SC, "gateway": GW}), _app("c2", {"storageClasses": []}),
                      _app("c3", {}), _app("x", {"storageClasses": SC}, managed=False)]) == []

# The sandbox's public entry (stage 56): the proxy on a MetalLB address, the appliance off every cluster address.
edge = {"domain": "sbx.example.org", "network": sbx, "proxy": {"address": "10.110.0.200"},
        "tls": {"issuer": "acme", "acme": {"email": "ops@example.org"}},
        "powerdns": {"api_url": "http://192.0.2.53:8081", "nameserver": "192.0.2.53:53"},
        "entry": {"address": "10.110.0.5", "public": {"bridge": "vmbr1", "address": "203.0.113.10/24", "gateway": "203.0.113.1"}}}
assert f.sandbox_edge_problem(edge) == "", f.sandbox_edge_problem(edge)
assert "sandbox.domain" in f.sandbox_edge_problem(dict(edge, domain=""))
assert "sandbox.domain" in f.sandbox_edge_problem(dict(edge, domain="*.sbx.example.org"))
assert "metallb" in f.sandbox_edge_problem(dict(edge, proxy={"address": "10.110.0.50"}))
assert "proxy.address is required" in f.sandbox_edge_problem(dict(edge, proxy={}))
assert "issuer" in f.sandbox_edge_problem(dict(edge, tls={"issuer": "letsencrypt"}))
assert "tls.secret" in f.sandbox_edge_problem(dict(edge, tls={"issuer": "secret"}))
assert f.sandbox_edge_problem(dict(edge, tls={"issuer": "secret", "secret": "wild"}, powerdns={})) == ""
assert "PowerDNS" in f.sandbox_edge_problem(dict(edge, powerdns={}))
assert f.sandbox_edge_problem(dict(edge, tls={"issuer": "selfsigned"}, powerdns={})) == ""
for bad in ["10.110.0.1", "10.110.0.12", "10.110.0.205", "10.111.0.5", ""]:  # gateway, worker, MetalLB, outside, unset
    assert "entry.address" in f.sandbox_edge_problem(dict(edge, entry=dict(edge["entry"], address=bad))), bad
pub = edge["entry"]["public"]
assert "public.address" in f.sandbox_edge_problem(dict(edge, entry=dict(edge["entry"], public=dict(pub, address="203.0.113.10"))))
assert "public.address" in f.sandbox_edge_problem(dict(edge, entry=dict(edge["entry"], public=dict(pub, gateway="198.51.100.1"))))
assert "public.address" in f.sandbox_edge_problem(dict(edge, entry=dict(edge["entry"], public=dict(pub, address="10.110.0.6/24"))))
assert f.sandbox_edge_problem(dict(edge, entry={"public": {"bridge": ""}})) == ""  # the operator forwards 443 itself

# The sandbox registry (stage 55): pinned images land under library/ with the same digest; templates name them.
D = "sha256:" + "a" * 64
pins = {"python": "docker.io/library/python:3.12-slim@" + D, "base": "ghcr.io/example/sandbox-base@" + D}
imgs = f.sandbox_images(pins, "192.0.2.226")
assert [i["target"] for i in imgs] == ["192.0.2.226/library/sandbox-base:pinned@" + D,
                                      "192.0.2.226/library/python:3.12-slim@" + D], imgs
assert imgs[1]["source_ref"] == "docker.io/library/python@" + D and imgs[1]["target_ref"] == "192.0.2.226/library/python@" + D
assert imgs[1]["target_tagged"] == "192.0.2.226/library/python:3.12-slim" and imgs[0]["target_tagged"].endswith(":pinned")
assert f.sandbox_images({"r": "reg.example.org:5000/x/y@" + D}, "h")[0]["source_ref"] == "reg.example.org:5000/x/y@" + D
for bad in [{"x": "docker.io/library/python:3.12"}, {"x": "python@" + D}, {"Bad": "docker.io/a/b@" + D},
            {"a": "docker.io/x/python:1@" + D, "b": "ghcr.io/y/python:1@" + D}]:  # unpinned, no registry, name, clash
    try:
        f.sandbox_images(bad, "h")
        raise AssertionError(bad)
    except ValueError:
        pass
tpl = {"python": {"image": "pin:python", "cpu": 1}, "own": {"image": "docker.io/library/node:22"}}
assert f.sandbox_templates(tpl, pins, "192.0.2.226")["python"] == {"image": "192.0.2.226/library/python:3.12-slim@" + D, "cpu": 1}
assert f.sandbox_templates(tpl, pins)["python"]["image"] == pins["python"]  # no registry: straight from the source
assert f.sandbox_templates(tpl, pins)["own"]["image"] == "docker.io/library/node:22"
try:
    f.sandbox_templates({"x": {"image": "pin:nope"}}, pins)
    raise AssertionError("unknown pin")
except ValueError:
    pass
assert f.sandbox_registry_problem({"registry": {"address": "192.0.2.226"}}, "192.0.2.210-192.0.2.229", "vm") == ""
assert "inside" in f.sandbox_registry_problem({"registry": {"address": "192.0.2.230"}}, "192.0.2.210-192.0.2.229", "vm")
assert "IPv4" in f.sandbox_registry_problem({"registry": {"address": ""}}, "192.0.2.210-192.0.2.229", "vm")
assert "bucket" in f.sandbox_registry_problem({"registry": {"address": "192.0.2.226"}}, "192.0.2.210-192.0.2.229", "none")
# An SDN apply of the installer is refused for what the portal refuses one for (pve/applyguard_test.go).
kinds = [{"zone": "overlay", "type": "evpn"}, {"zone": "lan", "type": "vlan"}]
plat = {"vnet": "plat140", "zone": "lan", "tag": 140}
assert f.leg_zone(kinds, [plat], "plat140", "overlay") == "lan"
assert f.leg_zone(kinds, [plat], "plat140", "new") == "lan"  # no tenant network was made yet
assert f.leg_zone(kinds, [plat], "plat140", "lan") == ""  # no node translates
assert f.leg_zone(kinds, [plat, {"vnet": "v1", "zone": "overlay", "alias": "st:p1:web"}], "plat140", "lan") == "lan"
assert f.leg_zone(kinds, [{**plat, "zone": "overlay"}], "plat140", "overlay") == f.leg_zone(kinds, [plat], "vmbr0", "overlay") == f.leg_zone(kinds, [plat], "", "overlay") == ""


def sdn(zones=(), vnets=(), networks=None, content=None):
    rows = {n: {"data": [{"vnet": "plat140", **row}]} for n, row in (content or {}).items()}
    return f.sdn_apply_problem("plat140", list(zones), list(vnets), networks or {"pve1": {"data": [], "changes": None}, "pve2": {"data": []}}, rows)


leg = {"status": "error", "statusmsg": "missing vx, error plat140"}
assert sdn(kinds, [plat], content={"pve1": {"status": "available"}}) == ""
assert "on node pve2:" in sdn(content={"pve1": {"status": "available"}, "pve2": leg}) and "node leg command" in sdn(content={"pve2": leg})
assert sdn(content={"pve1": {"status": "error", "statusmsg": "error plat1401"}}) == ""
assert "node pve1 has not loaded" in sdn(content={"pve1": {"status": "pending", "statusmsg": "local sdn network configuration is too old, please reload"}})
assert sdn(content={"pve1": {"status": "pending", "statusmsg": "local sdn network configuration is not yet generated, please reload"}}) == ""
edit = {"pve2": {"data": [], "changes": "--- /etc/network/interfaces"}}
assert "node pve2 has a network edit" in sdn(networks=edit) and "apply it or revert it there" in sdn(networks=edit)
assert "apply it only after the node leg command" in sdn(networks=edit, content={"pve1": leg})
assert "(zone lan, vnet plat140)" in sdn([{"zone": "lan", "state": "changed"}], [{**plat, "state": "deleted"}])
assert "(vnet v1)" in sdn(vnets=[{"vnet": "v1", "alias": "st:p1:web", "state": "changed"}])
assert sdn([{"zone": "p1", "state": "deleted"}, {"zone": "x", "state": "new"}], [{"vnet": "v1", "alias": "st:p1:web", "state": "deleted"},
           {"vnet": "pcplat0", "alias": "proxcloud-platform:pi-1", "state": "deleted"}, {"vnet": "pcsbx", "state": "new"}]) == ""
# Stage 60's connection/trust payload matrix runs with the normal installer test target too.
import unittest  # noqa: E402
import test_registration  # noqa: E402

registration = unittest.TextTestRunner(verbosity=1).run(unittest.defaultTestLoader.loadTestsFromModule(test_registration))
assert registration.wasSuccessful(), "stage 60 registration matrix failed"
print("ok")
