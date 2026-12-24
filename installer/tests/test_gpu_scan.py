"""Checks for installer/playbooks/files/gpu-scan.py against a fake /sys, /etc/pve and pvesh."""
import contextlib
import importlib.util
import io
import json
import os
import sys
import tempfile

here = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("scan", os.path.join(here, "..", "playbooks", "files", "gpu-scan.py"))
g = importlib.util.module_from_spec(spec)
spec.loader.exec_module(g)

root = os.path.realpath(tempfile.mkdtemp())
g.SYS, g.PVE = root + "/sys", root + "/pve"
node = os.uname().nodename.split(".")[0]


def put(path, text):
    os.makedirs(os.path.dirname(f"{root}/{path}"), exist_ok=True)
    with open(f"{root}/{path}", "w") as f:
        f.write(text + "\n")


def device(path, cls, group, vendor="0x10de", numa="-1", speed="16.0 GT/s PCIe", width="16", now=None):
    addr = os.path.basename(path)
    for k, v in {"class": cls, "vendor": vendor, "device": "0x2204", "subsystem_vendor": "0x1458", "subsystem_device": "0x403b",
                 "numa_node": numa, "max_link_speed": speed, "max_link_width": width, "current_link_width": now or width}.items():
        put(f"sys/devices/{path}/{k}", v)
    os.makedirs(f"{root}/sys/bus/pci/devices", exist_ok=True)
    os.symlink(f"{root}/sys/devices/{path}", f"{root}/sys/bus/pci/devices/{addr}")
    if group:
        os.makedirs(f"{root}/sys/kernel/iommu_groups/{group}/devices", exist_ok=True)
        os.symlink(f"{root}/sys/devices/{path}", f"{root}/sys/kernel/iommu_groups/{group}/devices/{addr}")
        os.symlink(f"{root}/sys/kernel/iommu_groups/{group}", f"{root}/sys/devices/{path}/iommu_group")


for cpu, package in enumerate("0011"):
    put(f"sys/devices/system/cpu/cpu{cpu}/topology/physical_package_id", package)
put("sys/devices/system/node/node0/cpulist", "0-1")
put("sys/devices/system/node/node1/cpulist", "2-3")
VGA, AUDIO, BRIDGE = "0x030000", "0x040300", "0x060400"
# a card with its audio function, behind a root port in the same group whose slot is slower than the card
device("pci0000:15/0000:15:01.0", BRIDGE, "27", vendor="0x8086", speed="5.0 GT/s PCIe")
device("pci0000:15/0000:15:01.0/0000:16:00.0", VGA, "27", numa="0")
device("pci0000:15/0000:15:01.0/0000:16:00.1", AUDIO, "27", numa="0")
# and the empty host bridge that many boards have beside the root port
device("pci0000:15/0000:15:03.0", "0x060000", "27", vendor="0x1022")
# the other socket; eight lanes of sixteen are wired
device("pci0000:85/0000:85:01.0/0000:86:00.0", VGA, "61", numa="1", now="8")
# not mapped yet
device("pci0000:85/0000:85:04.0/0000:89:00.0", VGA, "63", numa="1")
# shares its group with a network card
device("pci0000:85/0000:85:02.0/0000:87:00.0", VGA, "62", numa="1")
device("pci0000:85/0000:85:02.0/0000:87:00.5", AUDIO, "62", numa="1")
device("pci0000:85/0000:85:03.0/0000:88:00.0", "0x020000", "62", vendor="0x8086", numa="1")
# two cards in one group, each with its audio; the firmware gives no node for the first
device("pci0000:90/0000:90:01.0/0000:91:00.0", VGA, "70")
device("pci0000:90/0000:90:01.0/0000:91:00.1", AUDIO, "70")
device("pci0000:90/0000:90:02.0/0000:92:00.0", VGA, "70", numa="1")
device("pci0000:90/0000:90:02.0/0000:92:00.1", AUDIO, "70", numa="1")
device("pci0000:00/0000:00:01.0/0000:01:00.0", VGA, "1", vendor="0x1a03", numa="0")  # the board's own display
# the board's own display in one group with a card
device("pci0000:85/0000:85:05.0/0000:8a:00.0", VGA, "64", numa="1")
device("pci0000:85/0000:85:06.0/0000:8b:00.0", VGA, "64", vendor="0x1a03", numa="1")
# an accelerator of another vendor, known by its mapping
device("pci0000:85/0000:85:07.0/0000:8c:00.0", "0x120000", "65", vendor="0x1002", numa="1")
os.makedirs(f"{root}/sys/kernel/iommu_groups", exist_ok=True)

ID = "id=10de:2204,iommugroup=%s,node=%s,path=%s,subsystem-id=1458:403b"
store = {
    "gpu1": [ID % (27, node, "0000:16:00.0") + ",description=slot 1 proxcloud socket=1 numa=1 at=old", ID % (3, "other", "0000:16:00.0")],
    "gpu2": [ID % (61, node, "0000:86:00")],
    "both": [ID % (70, node, "0000:91:00.0"), ID % (70, node, "0000:92:00.0")],
    "gone": [ID % (9, node, "0000:99:00.0")],
    "amd": [ID % (65, node, "0000:8c:00.0")],
    "audio": [ID % (27, node, "0000:16:00.0"), ID % (27, node, "0000:16:00.1")],
    "far": [ID % (3, "other", "0000:16:00.0")],
}
writes = []


def pvesh(*args):
    if args[0] == "get" and args[1] == "/cluster/mapping/pci":
        return json.dumps([{"id": k, "map": v} for k, v in store.items()])
    name = args[1].rpartition("/")[2]
    if args[0] == "get":
        return json.dumps({"map": store[name], "digest": f"d{len(writes)}"})
    assert args[0] == "set" and args[args.index("--digest") + 1] == f"d{len(writes)}", args  # the digest of now, not of the start
    writes.append(name)
    store[name] = [args[i + 1] for i, a in enumerate(args) if a == "--map"]
    return ""


g.pvesh = pvesh


def run(*args):
    sys.argv, out = ["gpu-scan.py", *args], io.StringIO()
    with contextlib.redirect_stdout(out):
        g.main()
    return out.getvalue()


# A VM of ProxCloud, one by hand through a raw address, a snapshot and a template that hold nothing.
put("pve/local/qemu-server/101.conf", "tags: fl-x;proxcloud\nhostpci0: mapping=gpu1,pcie=1")
put("pve/local/qemu-server/900.conf", "tags: ops\nhostpci0: 0000:86:00,pcie=1\n\n[old]\nhostpci1: 0000:16:00.0")
put("pve/local/qemu-server/901.conf", "template: 1\nhostpci0: mapping=gpu1")

before = json.dumps(store)
out = run()
assert not writes and json.dumps(store) == before and "Nothing was written" in out, out
assert "8 GPU(s), 2 CPU socket(s)" in out and "0000:01:00.0" not in out, out
assert "in one IOMMU group with 0000:92:00" in out and "does not say which CPU socket" in out, out
assert "mapping both names several devices" in out and "mapping gone names 0000:99:00.0" in out, out
assert "mapping audio names several devices" in out and "delete none that a VM still has" in out, out
assert (f"--id gpu-{node}-000089000 --map 'node={node},path=0000:89:00.0,id=10de:2204,subsystem-id=1458:403b,iommugroup=63,"
        "description=proxcloud socket=1 ") in out and out.count("to offer it") == 1, out  # not the refused one

cards = {c["addr"]: c for c in g.scan([{"id": k, "map": v} for k, v in store.items()], node)}
assert cards["0000:16:00.0"]["text"] == "proxcloud socket=0 numa=0 link=5.0x16 at=pci0000:15/0000:15:01.0/0000:16:00.0", cards
assert cards["0000:86:00.0"]["text"] == "proxcloud socket=1 numa=1 link=16.0x8 refused=held-by-vm at=pci0000:85/0000:85:01.0/0000:86:00.0", cards
assert " refused=shared-group " in cards["0000:87:00.0"]["text"], cards
assert " refused=shared-group " in cards["0000:8a:00.0"]["text"] and "0000:8b:00.0" in str(cards["0000:8a:00.0"]["warn"]), cards
assert cards["0000:91:00.0"]["text"].startswith("proxcloud socket=? numa=-1 ") and "refused" not in cards["0000:92:00.0"]["text"], cards

others = {k: store[k] for k in ("both", "gone", "far", "audio")}
assert "mapping gpu1: written" in run("--apply") and sorted(writes) == ["amd", "gpu1", "gpu2"], writes
assert store["gpu1"][0].endswith(",description=slot 1 " + cards["0000:16:00.0"]["text"]), store  # the operator's own words stay
assert store["gpu1"][1] == ID % (3, "other", "0000:16:00.0"), store  # another node's entry goes back as it was
assert {k: store[k] for k in others} == others, store
assert "up to date" in run("--apply") and len(writes) == 3, writes

# Only what a scan wrote is replaced, never a word of the operator.
for own in ("GPU for proxcloud-lab tenants", "reserved for proxcloud use", "proxcloud"):
    once = g.described(ID % (1, node, "0000:16:00.0") + ",description=" + own, "proxcloud socket=0")
    assert once.endswith(f",description={own} proxcloud socket=0") and g.described(once, "proxcloud socket=1").endswith(f"={own} proxcloud socket=1"), once

# One socket: a board that reports no NUMA node still has only one place to be.
for cpu in range(4):
    put(f"sys/devices/system/cpu/cpu{cpu}/topology/physical_package_id", "0")
assert g.socket_of("-1") == "0"
print("gpu scan: ok")
