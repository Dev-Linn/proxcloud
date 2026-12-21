#!/usr/bin/env python3
"""Offline regressions: no PVE, network, Packer binary or credentials are used.

Run: python3 -m unittest discover -s images/tests -v
"""
import argparse
import contextlib
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import textwrap
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location("image_build", ROOT / "images/build.py")
build = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(build)


def workflow_run(name, step):
    text = (ROOT / ".github/workflows" / name).read_text()
    block = text.split("- name: " + step + "\n", 1)[1].split("        run: |\n", 1)[1]
    lines = []
    for line in block.splitlines():
        if line.strip() and not line.startswith("          "):
            break
        lines.append(line)
    return textwrap.dedent("\n".join(lines))


def arguments(vlan=29):
    return argparse.Namespace(os="debian-13", node="test-node", storage="disk-store", import_storage="import-store",
                              iso_storage=None, bridge="test-bridge", vlan=vlan, build_ip="192.0.2.40/24",
                              build_gateway="192.0.2.1", nameserver="", keep=2, if_missing=False)


class FakePVE:
    base, auth, ctx = "https://pve.invalid/api2/json", "fake", None

    def __init__(self, fail_cleanup=False, fail_smoke=False, stale_cleanup=False):
        self.rows, self.events, self.imports = {}, [], []
        self.fail_cleanup, self.fail_smoke, self.stale_cleanup = fail_cleanup, fail_smoke, stale_cleanup

    def vms(self):
        return [dict(value, vmid=key) for key, value in self.rows.items()]

    def wait(self, node, task):
        self.events.append(("wait", task))
        if task == "cleanup" and self.fail_cleanup:
            raise SystemExit("cleanup task failed")

    def destroy(self, node, vmid):
        self.events.append(("destroy", vmid))
        self.rows.pop(vmid, None)

    def call(self, method, path, **params):
        self.events.append((method, path, params.copy()))
        vm = re.search(r"/qemu/(\d+)", path)
        vmid = int(vm[1]) if vm else params.get("vmid")
        if path == "/pools/" + build.POOL:
            return {"members": [dict(value, vmid=key, type="qemu") for key, value in self.rows.items() if value.get("pool") == build.POOL]}
        if "/content?content=" in path:  # One list for both kinds; a volume ID says which it is.
            return [{"volid": volid} for volid in self.imports if ":%s/" % path.rsplit("=", 1)[1] in volid]
        if method == "DELETE" and "/content/" in path:
            self.imports.remove(build.urllib.parse.unquote(path.rsplit("/", 1)[1]))
        elif path.endswith("/qemu"):
            self.rows[vmid] = {"node": "test-node", "pool": build.POOL}
        elif path.endswith("/status/current"):
            return {"status": "stopped"}
        elif path.endswith("/resize"):
            assert method == "PUT" and params == {"disk": "scsi0", "size": "5G", "digest": "fake-digest"}
            self.rows[vmid]["scsi0"] = "disk-store:vm-%s-disk-0,discard=on,size=5G" % vmid
            return None  # synchronous PVE response; wait(None) is invalid
        elif path.endswith("/clone"):
            self.rows[params["newid"]] = dict(self.rows[vmid])
        elif path.endswith("/config"):
            if method == "GET":
                return dict(self.rows[vmid], digest="fake-digest")
            if params.get("delete") == "net0":
                if not self.fail_cleanup and not self.stale_cleanup:
                    self.rows[vmid].pop("net0", None)
                return "cleanup"
            row = self.rows[vmid]
            row.update({key: value for key, value in params.items() if key != "delete"})
            if "import-from=" in params.get("scsi0", ""):
                row["scsi0"] = "disk-store:vm-%s-disk-0,discard=on,size=3G" % vmid
            for key in params.get("delete", "").split(","):
                row.pop(key, None)
            if "pc-public" in params.get("tags", ""):
                assert "net0" not in row, "publication inherited build NIC"
        elif path.endswith("/status/start"):
            row = self.rows[vmid]
            assert row["net0"] == "virtio,bridge=test-bridge,tag=29", "smoke must keep build VLAN"
            self.events.append(("smoke-start", vmid))
            if self.fail_smoke:
                raise SystemExit("smoke boot failed")
        elif path.endswith("/template"):
            self.rows[vmid]["template"] = 1
        return "ok"


class BuildTests(unittest.TestCase):
    def test_os_catalog_urls_checksums_and_packer_users(self):
        expected = {
            "debian-13": ("https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2", "sha512", "debian"),
            "debian-12": ("https://cloud.debian.org/images/cloud/bookworm/latest/debian-12-genericcloud-amd64.qcow2", "sha512", "debian"),
            "ubuntu-2404": ("https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img", "sha256", "ubuntu"),
            "ubuntu-2604": ("https://cloud-images.ubuntu.com/releases/resolute/release-20261016/ubuntu-26.04-server-cloudimg-amd64.img", "sha256", "ubuntu"),
        }
        cachyos = "https://github.com/CachyOS/Server-Edition/releases/download/2026.11.30/cachyos-server-x86-64.qcow2"
        added = {
            "debian-13-desktop": ("https://cloud.debian.org/images/cloud/trixie/latest/debian-13-generic-amd64.qcow2", "sha512", "debian"),
            "cachyos": (cachyos, "sha256", "cachyos"),
            "cachyos-desktop": (cachyos, "sha256", "cachyos"),
            # Ubuntu with a desktop: the server cloud image of the same release.
            "ubuntu-2404-desktop": expected["ubuntu-2404"],
            "ubuntu-2604-desktop": expected["ubuntu-2604"],
        }
        self.assertEqual(set(build.IMAGES), set(expected) | set(added) | {"omarchy"})
        for os_slug, (url, algorithm, user) in (expected | added).items():
            image = build.IMAGES[os_slug]
            self.assertEqual((image["url"], image["algorithm"], image["user"]), (url, algorithm, user))
            self.assertEqual(image["sums"], url.rsplit("/", 1)[0] + "/" + algorithm.upper() + "SUMS")
            variables = (ROOT / ("images/packer/os/" + os_slug + ".pkrvars.hcl")).read_text()
            if os_slug in expected:  # The apt family without a desktop keeps the template's default scripts.
                self.assertEqual(variables, 'ssh_username = "' + user + '"\n')
                continue
            self.assertIn('ssh_username = "' + user + '"\n', variables)
            scripts = re.findall(r'"(scripts/[^"]+)"', re.search(r"(?m)^scripts += \[(.*)\]$", variables)[1])
            self.assertRegex(scripts[0], r"^scripts/base(-arch)?\.sh$")
            self.assertEqual(scripts[-1], "scripts/cleanup.sh")
            self.assertEqual("scripts/desktop-check.sh" in scripts, os_slug.endswith("-desktop"))
            for script in scripts:
                self.assertTrue((ROOT / "images/packer" / script).is_file(), script)
        # The server image's cachyos-server-settings conflicts with cachyos-settings (needed by cachyos-kde-settings)
        # and --noconfirm refuses to remove it: run 48659112422 stopped there. The script removes it before the install.
        desktop = (ROOT / "images/packer/scripts/desktop-cachyos.sh").read_text().splitlines()
        remove = [i for i, line in enumerate(desktop) if line.startswith("if pacman -Q cachyos-server-settings ")
                  and "pacman -R --noconfirm cachyos-server-settings;" in line]
        install = [i for i, line in enumerate(desktop) if line.startswith("pacman -S ") and "cachyos-kde-settings" in line]
        self.assertTrue(remove and install and remove[0] < install[0], desktop)
        # cachyos-settings brings zram-generator and a vendor zram0; the export's cold boot refuses any active swap
        # (run 48667401787). After the install: an empty /etc config, the xswap generator masked, a reload, then the
        # build stops unless no swap unit is loaded and /proc/swaps lists nothing.
        steps = [desktop.index(line) for line in (
            ": > /etc/systemd/zram-generator.conf",
            "ln -sf /dev/null /etc/systemd/system-generators/xswap-generator",
            "systemctl daemon-reload")]
        check = [i for i, line in enumerate(desktop) if "systemctl list-units --all --type=swap --plain --no-legend" in line
                 and '"$(wc -l < /proc/swaps)" -eq 1' in line and line.endswith("|| {")]
        self.assertTrue(check and install[0] < steps[0] < steps[1] < steps[2] < check[0] < desktop.index("systemctl enable sddm"),
                        desktop)
        self.assertIn("exit 1; }", desktop[check[0] + 2])
        # Ubuntu: the minimal desktop with its recommends. On 24.04 the display driver of vga std (bochs) is in
        # linux-modules-extra, which linux-virtual lacks: linux-generic for later kernels and the running kernel's own
        # copy, loaded, before the desktop install, so desktop-check.sh sees a connector. No snap (owner decision
        # 2026-12-11): Firefox from Mozilla's repository, its key checked by fingerprint, Ubuntu's snap-backed
        # firefox pinned away, and the build stops on any snap or snapd identity. No swap at boot, as above.
        desktop = (ROOT / "images/packer/scripts/desktop-ubuntu.sh").read_text().splitlines()
        steps = [desktop.index(line) for line in (
            "if ! modinfo bochs >/dev/null 2>&1; then",
            '  apt-get -y -qq install linux-generic "linux-modules-extra-$(uname -r)"',
            "  modprobe bochs",
            '[ "$fingerprint" = 35BAA0B33E9EB396F59CA838C0BA5CE6DC6315A3 ] || {',
            "cat > /etc/apt/sources.list.d/mozilla.sources <<'EOF'",
            "cat > /etc/apt/preferences.d/mozilla <<'EOF'",
            "apt-get update -qq",
            "apt-get -y -qq install ubuntu-desktop-minimal firefox",
            "snaps=$(snap list)",
            "systemctl daemon-reload",
            "systemctl set-default graphical.target")]
        check = [i for i, line in enumerate(desktop) if "systemctl list-units --all --type=swap --plain --no-legend" in line
                 and '"$(wc -l < /proc/swaps)" -eq 1' in line and line.endswith("|| {")]
        self.assertTrue(check and steps == sorted(steps) and steps[9] < check[0] < steps[10], desktop)
        self.assertIn("exit 1; }", desktop[check[0] + 2])
        text = "\n".join(desktop)
        self.assertNotIn("--no-install-recommends", text)
        self.assertNotIn("snap install", text)
        self.assertIn("URIs: https://packages.mozilla.org/apt\nSuites: mozilla\nComponents: main\n"
                      "Signed-By: /etc/apt/keyrings/packages.mozilla.org.asc\nEOF", text)
        self.assertIn("Package: firefox*\nPin: origin packages.mozilla.org\nPin-Priority: 1000\n\n"
                      "Package: firefox*\nPin: release o=Ubuntu\nPin-Priority: -1\nEOF", text)
        snap_guard = text[text.index("snaps=$(snap list)"):text.index("df -Pk /", text.index("snaps=$(snap list)"))]
        for needle in ('[ -z "$snaps" ]', "dpkg-query -W -f '${Version}' firefox | grep -q snap", "/var/lib/snapd/state.json",
                       '"serial"', '"session-macaroon"', '"users"', "exit 1; }"):
            self.assertIn(needle, snap_guard)
        # Omarchy is installed from its release ISO: one template of its own under packer/iso, no var file.
        self.assertEqual(build.IMAGES["omarchy"], {
            "url": "https://iso.omarchy.org/omarchy-4.5.0-x86.iso", "sums": "https://iso.omarchy.org/omarchy-4.5.0-x86.iso.sha256",
            "algorithm": "sha256", "user": "omarchy", "iso": True,
            "checksum": "5d6288bc57f96f6231719830457582c846a2291985201c36a9a7d1216978b00f"})
        self.assertFalse((ROOT / "images/packer/os/omarchy.pkrvars.hcl").exists())
        # Only a source upstream can replace is pinned, and both CachyOS slugs build from the same reviewed image.
        self.assertEqual({o for o, image in build.IMAGES.items() if "checksum" in image}, {"cachyos", "cachyos-desktop", "omarchy"})
        self.assertRegex(build.IMAGES["cachyos"]["checksum"], r"^[0-9a-f]{64}$")
        self.assertEqual(build.IMAGES["cachyos"]["checksum"], build.IMAGES["cachyos-desktop"]["checksum"])
        defaults = (ROOT / "installer/playbooks/group_vars/all/defaults.yml").read_text()
        self.assertIn("os: [debian-13, ubuntu-2404]", defaults)

    def test_pinned_image_replaced_upstream_stops_before_any_pve_call(self):
        image = build.IMAGES["cachyos"]

        def sums(digest):
            return contextlib.closing(io.BytesIO(("%s  %s\n" % (digest, image["url"].rsplit("/", 1)[1])).encode()))

        with patch.object(build.urllib.request, "urlopen", return_value=sums(image["checksum"])):
            self.assertEqual(build.checksum_of(image), image["checksum"])
        pve, a = FakePVE(), arguments()
        a.os = "cachyos"
        with patch.object(build.urllib.request, "urlopen", return_value=sums("0" * 64)), \
             self.assertRaisesRegex(SystemExit, "upstream replaced a pinned image"):
            build.ensure_cloud_image(pve, a, image)
        self.assertEqual(pve.events, [])

    def test_build_leaves_the_downloads_and_half_built_templates_of_a_longer_slug(self):
        """`pc-debian-13-` is also how the names of `debian-13-desktop` start: a build of the short slug removes its
        own superseded download and its own unpublished template, never those of the longer slug."""
        for os_slug in ("debian-13", "cachyos", "ubuntu-2404"):
            with self.subTest(os=os_slug):
                pve, a = FakePVE(), arguments()
                a.os = os_slug
                own_old = "import-store:import/pc-%s-000000000000.qcow2" % os_slug
                other = "import-store:import/pc-%s-desktop-111111111111.qcow2" % os_slug
                pve.imports = [own_old, other]
                building = {"node": "test-node", "pool": build.POOL, "template": 1, "tags": "proxcloud;pc-building"}
                pve.rows[9300] = dict(building, name="pc-%s-desktop-202612010000" % os_slug)
                pve.rows[9301] = dict(building, name="pc-%s-202612010000" % os_slug)

                def packer_stub(args, base, vmid, name, version):
                    pve.rows[vmid] = dict(pve.rows[base], name=name, tags="pc-building", template=1)
                response = contextlib.closing(io.BytesIO(json.dumps({"data": {"ip": "192.0.2.40"}}).encode()))
                with patch.object(build, "checksum_of", return_value="a" * 64), \
                     patch.object(build, "packer", side_effect=packer_stub), \
                     patch.object(build.urllib.request, "urlopen", return_value=response), \
                     contextlib.redirect_stdout(io.StringIO()):
                    build.cmd_build(pve, a, build.IMAGES[a.os])
                self.assertEqual(pve.imports, [other])
                downloads = [e[2]["filename"] for e in pve.events if e[0] == "POST" and e[1].endswith("/download-url")]
                self.assertEqual(downloads, ["pc-%s-aaaaaaaaaaaa.qcow2" % os_slug])
                self.assertIn(9300, pve.rows, "the unpublished template of the longer slug was destroyed")
                self.assertNotIn(9301, pve.rows, "this slug's own half-built template was left behind")

    def run_iso_build(self, pve, fail_packer=False, keep=2):
        a = arguments()
        a.os, a.keep = "omarchy", keep
        image = build.IMAGES["omarchy"]

        def packer_stub(args, base, vmid, name, version, iso):
            pve.events.append(("packer", base, vmid, iso))
            if fail_packer:
                raise SystemExit("packer failed")
            pve.rows[vmid] = {"node": "test-node", "pool": build.POOL, "name": name, "tags": "pc-building", "template": 1,
                              "net0": "virtio,bridge=test-bridge,tag=29"}

        def download(method, path, **params):  # What Proxmox does with a download-url call: the volume appears.
            if path.endswith("/download-url"):
                pve.imports.append("%s:%s/%s" % (path.split("/")[4], params["content"], params["filename"]))
            return FakePVE.call(pve, method, path, **params)
        response = contextlib.closing(io.BytesIO(json.dumps({"data": {"ip": "192.0.2.40"}}).encode()))
        with patch.object(build, "checksum_of", return_value=image["checksum"]), \
             patch.object(build, "create_base", side_effect=AssertionError("an ISO build has no base template")), \
             patch.object(build, "packer", side_effect=packer_stub), patch.object(pve, "call", side_effect=download), \
             patch.object(build.urllib.request, "urlopen", return_value=response), \
             contextlib.redirect_stdout(io.StringIO()) as out:
            build.cmd_build(pve, a, image)
        return json.loads(out.getvalue())

    def test_iso_build_shares_smoke_cleanup_tags_and_prune_and_makes_no_base(self):
        pve = FakePVE()
        iso = "import-store:iso/pc-omarchy-5d6288bc57f9.iso"
        pve.imports = ["import-store:iso/pc-omarchy-000000000000.iso", "import-store:iso/ubuntu-26.04.1-live-server-amd64.iso",
                       "import-store:import/pc-debian-13-111111111111.qcow2"]
        for vmid, version in ((9300, "202601010000"), (9301, "202601020000")):
            pve.rows[vmid] = {"node": "test-node", "pool": build.POOL, "template": 1, "name": "pc-omarchy-" + version,
                              "tags": "proxcloud;pc-public;pc-img-omarchy;pc-v-" + version}
        manifest = self.run_iso_build(pve)
        posts = [e for e in pve.events if e[0] == "POST"]
        # The pinned ISO goes to the ISO store (by default the import store) under this slug's own name, with the
        # reviewed digest for Proxmox to check; only this slug's superseded ISO is removed before it.
        self.assertEqual([e[2] for e in posts if e[1].endswith("/download-url")], [{
            "content": "iso", "filename": "pc-omarchy-5d6288bc57f9.iso", "url": "https://iso.omarchy.org/omarchy-4.5.0-x86.iso",
            "checksum": build.IMAGES["omarchy"]["checksum"], "checksum-algorithm": "sha256"}])
        # No VM is created or imported by build.py: Packer gets the ISO and a free ID, and no base.
        self.assertFalse([e for e in posts if e[1].endswith("/qemu") or "import-from" in str(e[2])])
        self.assertEqual([e for e in pve.events if e[0] == "packer"], [("packer", None, 9200, iso)])
        # Then the shared steps, in the shared order.
        identity = next(i for i, e in enumerate(pve.events) if e[0] == "POST" and e[2].get("agent") == 1)
        smoke = next(i for i, e in enumerate(pve.events) if e[0] == "smoke-start")
        clean = next(i for i, e in enumerate(pve.events) if e[0] == "POST" and e[2].get("delete") == "net0")
        publish = next(i for i, e in enumerate(pve.events) if e[0] == "POST" and "pc-public" in e[2].get("tags", ""))
        self.assertLess(identity, smoke)
        self.assertLess(smoke, clean)
        self.assertLess(clean, publish)
        self.assertNotIn("net0", pve.rows[9200])
        self.assertRegex(pve.rows[9200]["tags"], r"^proxcloud;pc-public;pc-img-omarchy;pc-v-[0-9]{12}$")
        self.assertEqual((manifest["os"], manifest["built"], manifest["vmid"], manifest["pruned"]), ("omarchy", True, 9200, [9300]))
        self.assertEqual(set(pve.rows), {9200, 9301})
        # The installer ISO of a finished build leaves the store; the other volumes there are not this build's.
        self.assertEqual(pve.imports, ["import-store:iso/ubuntu-26.04.1-live-server-amd64.iso",
                                       "import-store:import/pc-debian-13-111111111111.qcow2"])

    def test_failed_iso_build_publishes_nothing_and_keeps_the_iso_for_the_retry(self):
        pve = FakePVE()
        with self.assertRaisesRegex(SystemExit, "packer failed"):
            self.run_iso_build(pve, fail_packer=True)
        self.assertEqual(pve.imports, ["import-store:iso/pc-omarchy-5d6288bc57f9.iso"])
        self.assertFalse([e for e in pve.events if e[0] in ("smoke-start", "destroy", "DELETE")])
        self.assertFalse([e for e in pve.events if e[0] == "POST" and not e[1].endswith("/download-url")])

    def test_iso_build_that_fails_its_smoke_test_keeps_the_iso_for_the_retry(self):
        pve = FakePVE(fail_smoke=True)
        with self.assertRaisesRegex(SystemExit, "smoke boot failed"):
            self.run_iso_build(pve)
        self.assertFalse(any(e[0] == "POST" and "pc-public" in e[2].get("tags", "") for e in pve.events))
        self.assertEqual(pve.imports, ["import-store:iso/pc-omarchy-5d6288bc57f9.iso"])

    def test_iso_build_packer_environment_login_and_address(self):
        """The NIC gets a MAC made from the build address, which the build's static profile is bound to, and
        the gateway and nameserver of that profile; the login is made for one build and its key is gone when
        Packer returns."""
        self.assertEqual(build.build_mac("192.0.2.40/24"), "02:50:43:00:02:28")
        self.assertEqual(build.build_mac("10.20.30.249/24"), "02:50:43:14:1E:F9")
        a = arguments()
        a.os = "omarchy"
        seen = {}

        def run(command, **kwargs):
            if command[0] == "ssh-keygen":
                key = Path(command[command.index("-f") + 1])
                key.write_text("private\n")
                Path(str(key) + ".pub").write_text("ssh-ed25519 AAAA proxcloud-build\n")
            elif command[0] == "openssl":
                self.assertEqual(command, ["openssl", "passwd", "-6", "-stdin"])
                seen["password"] = kwargs["input"].strip()
                return subprocess.CompletedProcess(command, 0, stdout="$6$salt$hash\n")
            elif command[:2] == ["packer", "build"]:
                seen.update(command=command, cwd=kwargs["cwd"], env=kwargs["env"],
                            key_exists=Path(kwargs["env"]["PKR_VAR_ssh_private_key_file"]).is_file())
            return subprocess.CompletedProcess(command, 0)
        env = {"PVE_URL": "https://pve.invalid", "PVE_TOKEN_ID": "fake", "PVE_TOKEN_SECRET": "fake"}
        with patch.dict(os.environ, env), patch.object(build.subprocess, "run", side_effect=run):
            build.packer(a, None, 9200, "pc-omarchy-202612040000", "202612040000", "iso-store:iso/pc-omarchy-5d6288bc57f9.iso")
        self.assertEqual(seen["cwd"], str(ROOT / "images/packer/iso"))
        # Never -force here: it would let Packer destroy a VM that already has the ID.
        self.assertEqual(seen["command"], ["packer", "build", "-only", "proxmox-iso.omarchy", "."])
        variables = {k[8:]: v for k, v in seen["env"].items() if k.startswith("PKR_VAR_")}
        self.assertTrue(seen["key_exists"])
        self.assertFalse(Path(variables.pop("ssh_private_key_file")).exists())
        self.assertRegex(variables.pop("build_password"), r"^[0-9a-f]{48}$")
        self.assertEqual(seen["env"]["PKR_VAR_build_password"], seen["password"])
        self.assertEqual(variables, {
            "proxmox_url": "https://pve.invalid/api2/json", "token_id": "fake", "token_secret": "fake", "node": "test-node",
            "vmid": "9200", "name": "pc-omarchy-202612040000", "tags": "proxcloud;pc-building;pc-img-omarchy;pc-v-202612040000",
            "storage": "disk-store", "bridge": "test-bridge", "vlan": "29", "build_ip": "192.0.2.40/24",
            "build_gateway": "192.0.2.1", "nameserver": "192.0.2.1", "iso_file": "iso-store:iso/pc-omarchy-5d6288bc57f9.iso", "iso_storage": "iso-store", "build_mac": "02:50:43:00:02:28",
            "ssh_public_key": "ssh-ed25519 AAAA proxcloud-build", "build_password_hash": "$6$salt$hash"})
        # Every variable the template declares is one build.py passes, and the other way round.
        template = (ROOT / "images/packer/iso/omarchy.pkr.hcl").read_text()
        self.assertEqual(set(re.findall(r'(?m)^variable "([a-z_]+)"', template)), set(variables) | {"ssh_private_key_file", "build_password"})

    def test_iso_template_is_pinned_unattended_and_ends_in_the_shared_cleanup(self):
        template = (ROOT / "images/packer/iso/omarchy.pkr.hcl").read_text()
        clone = (ROOT / "images/packer/template.pkr.hcl").read_text()
        plugin = re.search(r"(?s)packer \{.*?\n\}\n", clone)[0]
        self.assertIn('version = "1.2.4"', plugin)
        self.assertIn(plugin, template)  # the same pinned plugin as the clone mode
        self.assertEqual(re.findall(r'(?m)^source "([a-z-]+)" "([a-z0-9-]+)"', template), [("proxmox-iso", "omarchy")])
        settings = {" ".join(line.split()) for line in template.splitlines()}
        for line in ('pool = "pc-templates"', 'cpu_type = "host"', 'scsi_controller = "virtio-scsi-single"',
                     'serials = ["socket"]', 'qemu_agent = false', 'cloud_init = true',
                     'cloud_init_disable_upgrade_packages = true', 'boot = "order=scsi0;ide2"', 'type = "std"',
                     'iso_file = var.iso_file', 'cd_label = "cidata"', 'mac_address = var.build_mac',
                     'ssh_username = "omarchy"', 'ssh_host = split("/", var.build_ip)[0]'):
            self.assertIn(line, settings)
        # No firmware, machine type or raw QEMU argument: a server from this template needs no setting of its own,
        # and `args` is a root-only key in Proxmox.
        self.assertNotRegex(template, r"(?m)^\s*(bios|machine|efi_config|efidisk|qemu_additional_args|tpm_config)\b")
        # Both ISOs leave the template, and nothing is fetched by a URL the builder did not check.
        self.assertEqual(len(re.findall(r"(?m)^    unmount +=", template)), 2)
        self.assertEqual(len(re.findall(r"(?m)^    unmount += true$", template)), 2)
        self.assertNotRegex(template, r"iso_url|iso_download_pve|http_directory|https?://")
        # The installer's three files, then the live ISO's own cloud-init seed (no DHCP on the build network: the
        # installed system gets a static profile for the build address, bound to the build MAC), and no fixed
        # credential: the hash and the key are this build's.
        self.assertEqual(re.findall(r'(?m)^      "([a-z_.-]+)"\s+=', template),
                         ["user_configuration.json", "user_credentials.json", "authorized_keys", "meta-data", "network-config", "user-data"])
        for line in ('match = { macaddress = lower(var.build_mac) }', 'addresses = [var.build_ip]',
                     'routes = [{ to = "default", via = var.build_gateway }]', 'mac-address=${var.build_mac}',
                     'address1=${var.build_ip},${var.build_gateway}', 'users = []',
                     'exec install -D -m 0600 /run/proxcloud/build.nmconnection /mnt/etc/NetworkManager/system-connections/proxcloud-build.nmconnection'):
            self.assertIn(line, settings)
        self.assertIn('p.get("name") == "Installing Arch + Omarchy" and p.get("status") == "ok"', template)
        self.assertNotRegex(template, r"(?i)(password|key)\s*=\s*\"[^$\"]")
        # The password is used by the first script alone, which locks it; the rest runs as on every other template.
        blocks = re.findall(r'(?s)provisioner "shell" \{\n    execute_command = "(.*?)"\n    scripts         = \[(.*?)\]\n  \}', template)
        self.assertEqual(blocks, [
            ("echo '${var.build_password}' | sudo -S -p '' sh -eu {{ .Path }}", '"${path.root}/../scripts/base-omarchy.sh"'),
            ("sudo -n sh -eu {{ .Path }}", '"${path.root}/../scripts/desktop-check.sh", "${path.root}/../scripts/cleanup.sh"')])
        base = (ROOT / "images/packer/scripts/base-omarchy.sh").read_text()
        self.assertTrue(base.endswith("passwd -l omarchy\npasswd -l root\n"))
        self.assertIn("\nrm -f /etc/NetworkManager/system-connections/proxcloud-build.nmconnection\n", base)
        self.assertIn("snapper -c root delete --sync", base)
        self.assertIn("systemctl enable proxcloud-pacman-keyring.service\n", base)
        # `qemu_agent = false` above makes Packer's "Stopping VM" the ACPI power key, and Omarchy ships
        # logind.conf.d/10-ignore-power-button.conf: a drop-in that sorts after it must undo that, the running
        # logind must read it, and the build must stop when it did not.
        drop_in = re.search(r"(?m)^printf '\[Login\]\\nHandlePowerKey=poweroff\\n' > /etc/systemd/logind\.conf\.d/(\S+\.conf)$", base)[1]
        self.assertGreater(drop_in, "10-ignore-power-button.conf")
        self.assertRegex(base, r"(?s)/logind\.conf\.d/%s\nsystemctl kill -s HUP systemd-logind\.service\n.*"
                               r"\nbusctl get-property \S+ \S+ \S+ HandlePowerKey \| grep poweroff\n" % re.escape(drop_in))

    def test_iso_installer_answers_are_what_the_installer_writes_for_this_disk(self):
        """user_configuration.json is the file Omarchy's own wizard writes for a full-disk install without
        encryption; the numbers are its arithmetic for the disk Packer creates: 1 MiB, a 2 GiB boot partition, the
        rest less 1 MiB for the backup partition table."""
        answers = json.loads((ROOT / "images/packer/iso/user_configuration.json").read_text())
        disk = build.build_disk_gib("omarchy") << 30
        self.assertIn('    disk_size    = "%dG"\n' % build.build_disk_gib("omarchy"), (ROOT / "images/packer/iso/omarchy.pkr.hcl").read_text())
        (device,) = answers["disk_config"]["device_modifications"]
        boot, root = device["partitions"]
        self.assertEqual((device["device"], device["wipe"]), ("/dev/sda", True))  # scsi0 on virtio-scsi-single
        self.assertEqual((boot["start"]["value"], boot["size"]["value"], boot["mountpoint"], boot["fs_type"]), (1 << 20, 2 << 30, "/boot", "fat32"))
        self.assertEqual((root["start"]["value"], root["size"]["value"], root["fs_type"]),
                         ((2 << 30) + (1 << 20), disk - (2 << 30) - (2 << 20), "btrfs"))
        self.assertNotIn("disk_encryption", answers["disk_config"])  # a shared passphrase would protect nothing
        self.assertEqual((answers["omarchy_install"]["mode"], answers["omarchy_install"]["defer_provisioning"]), ("full_disk", False))
        self.assertEqual(answers["network_config"], {"type": "iso"})
        self.assertEqual(answers["custom_commands"], [])
        self.assertEqual(answers["packages"], ["base-devel", "git", "omarchy-keyring", "omarchy-settings", "omarchy"])

    def test_cli_refuses_a_base_of_an_iso_os_and_a_machine_without_the_tools(self):
        argv = ["build.py", "build", "--os", "omarchy", "--node", "n", "--storage", "s", "--import-storage", "i",
                "--build-ip", "192.0.2.40/24", "--build-gateway", "192.0.2.1"]
        for command, tools, message in (("base", True, "it has no base template"), ("build", False, "an ISO build needs xorriso, openssl, ssh-keygen")):
            with self.subTest(command=command), patch.object(build.sys, "argv", [argv[0], command] + argv[2:]), \
                 patch.object(build.shutil, "which", return_value="/usr/bin/tool" if tools else None), \
                 patch.object(build, "PVE") as api, contextlib.redirect_stderr(io.StringIO()) as err:
                with self.assertRaises(SystemExit):
                    build.main()
                api.assert_not_called()
                self.assertIn(message, err.getvalue())
        with patch.object(build.sys, "argv", argv + ["--iso-storage", "isos"]), patch.object(build, "PVE"), \
             patch.object(build.shutil, "which", return_value="/usr/bin/tool"), patch.object(build, "cmd_build") as run:
            build.main()
        self.assertEqual((run.call_args.args[1].iso_storage, run.call_args.args[2]), ("isos", build.IMAGES["omarchy"]))

    def run_build(self, pve):
        a = arguments()
        def packer_stub(args, base, vmid, name, version):
            self.assertEqual(args.vlan, 29)
            pve.rows[vmid] = dict(pve.rows[base], name=name, tags="pc-building", template=1)
            pve.events.append(("packer", vmid))
        response = contextlib.closing(io.BytesIO(json.dumps({"data": {"ip": "192.0.2.40"}}).encode()))
        with patch.object(build, "ensure_cloud_image", return_value="import-store:import/source.qcow2"), \
             patch.object(build, "packer", side_effect=packer_stub), \
             patch.object(build.urllib.request, "urlopen", return_value=response), \
             contextlib.redirect_stdout(io.StringIO()):
            build.cmd_build(pve, a, build.IMAGES[a.os])

    def test_smoke_keeps_vlan_then_cleanup_precedes_publication(self):
        pve = FakePVE()
        self.run_build(pve)
        smoke = next(i for i, e in enumerate(pve.events) if e[0] == "smoke-start")
        clean = next(i for i, e in enumerate(pve.events) if e[0] == "POST" and e[2].get("delete") == "net0")
        publish = next(i for i, e in enumerate(pve.events) if e[0] == "POST" and "pc-public" in e[2].get("tags", ""))
        self.assertLess(smoke, clean)
        self.assertLess(clean, publish)
        self.assertNotIn("net0", pve.rows[9201])

    def test_failed_cleanup_task_prevents_publication(self):
        pve = FakePVE(fail_cleanup=True)
        with self.assertRaisesRegex(SystemExit, "cleanup task failed"):
            self.run_build(pve)
        self.assertFalse(any(e[0] == "POST" and "pc-public" in e[2].get("tags", "") for e in pve.events))

    def test_successful_cleanup_task_with_stale_nic_prevents_publication(self):
        pve = FakePVE(stale_cleanup=True)
        with self.assertRaisesRegex(SystemExit, "build NIC remains"):
            self.run_build(pve)
        self.assertFalse(any(e[0] == "POST" and "pc-public" in e[2].get("tags", "") for e in pve.events))

    def test_failed_smoke_prevents_cleanup_and_publication(self):
        pve = FakePVE(fail_smoke=True)
        with self.assertRaisesRegex(SystemExit, "smoke boot failed"):
            self.run_build(pve)
        self.assertFalse(any(e[0] == "POST" and (e[2].get("delete") == "net0" or "pc-public" in e[2].get("tags", "")) for e in pve.events))

    def test_prune_never_takes_a_portal_import_or_the_only_version(self):
        def row(vmid, version, imported=False, public=True, legacy=False):
            tags = ["proxcloud", "pc-img-debian-13", "pc-v-" + version] + (["pc-public"] if public else [])
            if imported:
                tags += ["pc-tu-import", "pc-src-aaaaaaaaaaaa"]
            if legacy:
                tags += ["pc-src-bbbbbbbbbbbb"]  # imported before the marker existed
            return {"vmid": vmid, "template": 1, "node": "test-node", "pool": build.POOL, "tags": ";".join(tags)}
        vms = [row(9201, "202601010000"), row(9202, "202602010000", imported=True), row(9203, "202603010000"),
               row(9204, "202604010000"), row(9205, "202605010000", imported=True, public=False),
               row(9206, "202601150000", legacy=True)]
        # An import still counts as an existing version for --if-missing ...
        self.assertIn(("202602010000", 9202), build.versions_of(vms, "debian-13", "test-node"))
        self.assertIn(("202601150000", 9206), build.versions_of(vms, "debian-13", "test-node"))
        # ... but is never a prune candidate (marker or legacy pc-src-) and takes no --keep slot.
        self.assertEqual(build.prune_candidates(vms, "debian-13", "test-node", 2), [9201])
        self.assertEqual(build.prune_candidates(vms, "debian-13", "test-node", 1), [9201, 9203])
        # The only published version is never pruned; keep < 1 is refused, never "prune everything".
        only = [row(9301, "202601010000")]
        self.assertEqual(build.prune_candidates(only, "debian-13", "test-node", 1), [])
        for keep in (0, -1):
            with self.assertRaises(SystemExit):
                build.prune_candidates(vms, "debian-13", "test-node", keep)

    def test_keep_argument_rejects_below_one(self):
        for value in ("1", "2", "999"):
            self.assertEqual(build.keep_arg(value), int(value))
        for value in ("0", "-1", "", "01", "1000", "two", " 2"):
            with self.subTest(value=value), self.assertRaises(argparse.ArgumentTypeError):
                build.keep_arg(value)
        with patch.object(build.sys, "argv", ["build.py", "build", "--os", "debian-13", "--node", "n", "--storage", "s", "--import-storage", "i",
                                               "--build-ip", "192.0.2.40/24", "--build-gateway", "192.0.2.1", "--keep", "0"]), \
             patch.object(build, "PVE") as api, contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit):
                build.main()
            api.assert_not_called()

    def test_build_prune_leaves_imports(self):
        pve = FakePVE()
        pve.rows[9300] = {"node": "test-node", "pool": build.POOL, "template": 1, "name": "pc-ghcr-debian-13-os-20260101000000",
                          "tags": "proxcloud;pc-public;pc-img-debian-13;pc-v-202601010000;pc-tu-import;pc-src-aaaaaaaaaaaa"}
        pve.rows[9301] = {"node": "test-node", "pool": build.POOL, "template": 1, "name": "pc-debian-13-202601020000",
                          "tags": "proxcloud;pc-public;pc-img-debian-13;pc-v-202601020000"}
        a = arguments()
        a.keep = 1
        def packer_stub(args, base, vmid, name, version):
            pve.rows[vmid] = dict(pve.rows[base], name=name, tags="pc-building", template=1)
        response = contextlib.closing(io.BytesIO(json.dumps({"data": {"ip": "192.0.2.40"}}).encode()))
        with patch.object(build, "ensure_cloud_image", return_value="import-store:import/source.qcow2"), \
             patch.object(build, "packer", side_effect=packer_stub), \
             patch.object(build.urllib.request, "urlopen", return_value=response), \
             contextlib.redirect_stdout(io.StringIO()):
            build.cmd_build(pve, a, build.IMAGES[a.os])
        self.assertIn(9300, pve.rows, "a portal import was pruned")
        self.assertNotIn(9301, pve.rows, "the older pipeline version beyond --keep was not pruned")

    def test_packer_plugin_install_keeps_build_stdout_valid_jsonl(self):
        a = arguments()
        pve = FakePVE()
        manifest, log = io.StringIO(), io.StringIO()
        env = {"PVE_URL": "https://pve.invalid", "PVE_TOKEN_ID": "fake", "PVE_TOKEN_SECRET": "fake"}

        def run_packer(command, *, env, cwd, check, stdout=manifest):
            if command == ["packer", "init", "."]:
                print("Installed plugin", file=stdout)
                return
            self.assertEqual(command[:2], ["packer", "build"])
            base, vmid = int(env["PKR_VAR_base_vmid"]), int(env["PKR_VAR_vmid"])
            pve.rows[vmid] = dict(pve.rows[base], name=env["PKR_VAR_name"], tags="pc-building", template=1)
            print("Build finished", file=stdout)

        response = contextlib.closing(io.BytesIO(b'{"data":{"ip":"192.0.2.40"}}'))
        with patch.dict(os.environ, env, clear=True), patch.object(build.subprocess, "run", side_effect=run_packer), \
             patch.object(build, "ensure_cloud_image", return_value="import-store:import/source.qcow2"), \
             patch.object(build.urllib.request, "urlopen", return_value=response), \
             contextlib.redirect_stdout(manifest), contextlib.redirect_stderr(log):
            build.cmd_build(pve, a, build.IMAGES[a.os])

        lines = manifest.getvalue().splitlines()
        self.assertEqual(len(lines), 1, lines)
        row = json.loads(lines[0])
        self.assertEqual((row["os"], row["built"], row["vmid"]), ("debian-13", True, 9201))
        self.assertEqual(log.getvalue().splitlines(), ["Installed plugin", "Build finished"])

    def test_vlan_argument_and_packer_propagation(self):
        for value in ("0", "1", "4094"):
            self.assertEqual(build.vlan_arg(value), int(value))
        for value in ("-1", "4095", "01", " 2", "2.0", "bad", "", "0x10"):
            with self.subTest(value=value), self.assertRaises(argparse.ArgumentTypeError):
                build.vlan_arg(value)
        env = {"PVE_URL": "https://pve.invalid", "PVE_TOKEN_ID": "fake", "PVE_TOKEN_SECRET": "fake"}
        with patch.dict(os.environ, env), patch.object(build.subprocess, "run") as command:
            build.packer(arguments(), 9200, 9201, "image", "version")
        self.assertEqual(command.call_args.kwargs["env"]["PKR_VAR_vlan"], "29")

    def test_cli_rejects_bad_vlan_before_api(self):
        with patch.object(build.sys, "argv", ["build.py", "base", "--os", "debian-13", "--node", "test-node", "--storage", "disk", "--import-storage", "import", "--vlan", "4095"]), \
             patch.object(build, "PVE") as api, contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit):
                build.main()
            api.assert_not_called()


class WorkflowTests(unittest.TestCase):
    def env(self, vlan="0"):
        return dict(os.environ, PVE_BUILD_NETWORK_MODE="dhcp", PVE_URL="https://pve.invalid", PVE_TOKEN_ID="fake", PVE_TOKEN_SECRET="fake", PVE_NODES="test-node",
                    PVE_TEMPLATE_STORAGE="disk", PVE_IMPORT_STORAGE="import", PVE_BRIDGE="bridge", BUILD_IP="192.0.2.40/24",
                    BUILD_GATEWAY="192.0.2.1", BUILD_NAMESERVER="", PVE_BUILD_VLAN=vlan, DHCP_RANGE="", DHCP_GATEWAY="", K8S_VERSION="1.35.10", K8S_OS="ubuntu-2604")

    def test_secret_default_and_validation_both_workflows(self):
        for name in ("vm-templates.yml", "k8s-node-templates.yml"):
            text = (ROOT / ".github/workflows" / name).read_text()
            self.assertIn("PVE_BUILD_VLAN: ${{ secrets.PVE_BUILD_VLAN || '0' }}", text)
            script = workflow_run(name, "Validate required configuration")
            for vlan in ("0", "1", "4094", "-1", "4095", "01", "", " 2", "2.0", "$(bad)"):
                with self.subTest(workflow=name, vlan=vlan):
                    result = subprocess.run(["bash", "-c", script], env=self.env(vlan), capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0 if vlan in ("0", "1", "4094") else 1, result.stderr)
                    if result.returncode:
                        self.assertIn("PVE_BUILD_VLAN must be", result.stdout)
                        self.assertNotIn("$(bad)", result.stdout)

    def test_os_workflow_choice_defaults_and_bounded_serial_selection(self):
        workflow = (ROOT / ".github/workflows/vm-templates.yml").read_text()
        self.assertIn("options: [debian-13, debian-12, ubuntu-2404, ubuntu-2604, debian-13-desktop, ubuntu-2404-desktop, ubuntu-2604-desktop, "
                      "cachyos, cachyos-desktop, omarchy, all]", workflow)
        self.assertIn("default: debian-13", workflow)
        with tempfile.TemporaryDirectory() as tmp:
            stub = Path(tmp) / "python3"
            stub.write_text('#!/bin/bash\nprintf "%s\\n" "$4" >> "$CAPTURE"\nprintf "{}\\n"\n')
            stub.chmod(0o755)
            for choice, expected in (("", ["debian-13", "ubuntu-2404"]), ("all", ["debian-13", "debian-12", "ubuntu-2404", "ubuntu-2604"]), ("debian-12", ["debian-12"]), ("ubuntu-2604", ["ubuntu-2604"]), ("ubuntu-2604\n", []), ("debian-12 ubuntu-2604", []),
                                     # A desktop or CachyOS slug builds only when chosen by name: never with `all`, never on a schedule.
                                     ("debian-13-desktop", ["debian-13-desktop"]), ("cachyos", ["cachyos"]), ("cachyos-desktop", ["cachyos-desktop"]),
                                     ("cachyos cachyos-desktop", []),
                                     ("ubuntu-2404-desktop", ["ubuntu-2404-desktop"]), ("ubuntu-2604-desktop", ["ubuntu-2604-desktop"]),
                                     ("ubuntu-2404 ubuntu-2404-desktop", []),
                                     # Omarchy the same: by name only.
                                     ("omarchy", ["omarchy"]), ("omarchy cachyos", []), ("Omarchy", [])):
                capture = Path(tmp) / "captured"
                capture.write_text("")
                env = self.env() | dict(PATH=tmp + ":" + os.environ["PATH"], CAPTURE=str(capture), OS_CHOICE=choice)
                result = subprocess.run(["bash", "-c", workflow_run("vm-templates.yml", "Build")], cwd=tmp, env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0 if expected else 1, result.stderr)
                self.assertEqual(capture.read_text().splitlines(), expected)

    def test_os_workflow_build_target_is_an_environment_only_when_named(self):
        workflow = (ROOT / ".github/workflows/vm-templates.yml").read_text()
        self.assertIn('      environment:\n        description: "Build target: ', workflow)
        self.assertIn('        type: string\n        required: false\n        default: ""\n  schedule:\n', workflow)
        default, named = workflow.split("\njobs:\n", 1)[1].split("\n  build-environment:\n")
        # No name: the job as it always was, with no environment key at all (repository secrets, no deployment).
        self.assertTrue(default.startswith("  build:\n"))
        self.assertIn("    if: github.repository == 'mutex-solutions/proxcloud' && inputs.environment == ''\n", default)
        self.assertNotRegex(default, r"(?m)^\s*environment:")
        # A name: the same settings and steps, read inside that environment. Fails if the key is removed.
        self.assertEqual(named, "    runs-on: [self-hosted, proxcloud-pve]\n"
                         "    if: github.repository == 'mutex-solutions/proxcloud' && inputs.environment != ''\n"
                         "    timeout-minutes: 240\n    environment: ${{ inputs.environment }}\n"
                         "    env: *build-env\n    steps: *build-steps\n")
        # Two job conditions, the key, the first step's variable, and the group name twice: never inside a script.
        self.assertEqual(workflow.count("inputs.environment"), 6)
        for script in re.findall(r"(?m)^ +run: (?:\|\n((?:(?: {10}.*)?\n)+)|(.+)\n)", workflow):
            self.assertNotIn("inputs.", "".join(script))
        self.assertLess(default.index("- name: Select build target\n"), default.index("- name: Validate required configuration\n"))
        self.assertEqual(default.split("    steps: &build-steps\n", 1)[1].split("\n", 1)[0], "      - name: Select build target")
        script = workflow_run("vm-templates.yml", "Select build target")
        self.assertNotIn("${{", script)
        with tempfile.TemporaryDirectory() as tmp:
            for name, target in (("", "repository secrets"), ("site-b", "environment site-b"), ("Site_2", "environment Site_2"),
                                 ("a" * 64, "environment " + "a" * 64), ("a" * 65, None), ("site b", None), ("site-b\n", None), (" ", None),
                                 ("a/b", None), ("a.b", None), ("$(id)", None), ("${{ secrets.PVE_URL }}", None), ("sité", None)):
                with self.subTest(environment=name):
                    summary = Path(tmp) / "summary"
                    summary.write_text("")
                    result = subprocess.run(["bash", "-c", script], env=self.env() | dict(BUILD_ENVIRONMENT=name, GITHUB_STEP_SUMMARY=str(summary)),
                                            capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0 if target else 1, result.stderr)
                    self.assertEqual(summary.read_text(), "Build target: %s\n" % target if target else "")
                    self.assertEqual(result.stdout, summary.read_text() if target else
                                     "::error::The environment input must be 1 to 64 letters, digits, dashes or underscores\n")

    def test_os_workflow_named_target_has_its_own_concurrency_group(self):
        workflow = (ROOT / ".github/workflows/vm-templates.yml").read_text()
        # No target named (schedule and push runs have no input at all: null == '' holds in an Actions expression):
        # the group shared with the node-template workflow and the export job. A named target: the group named
        # after it, so an OS build and a node build on one second cluster are never in two groups.
        self.assertIn("\nconcurrency:\n  group: ${{ inputs.environment == '' && 'vm-templates' || format('vm-templates-{0}', inputs.environment) }}\n"
                      "  cancel-in-progress: false\n", workflow)
        self.assertEqual(workflow.count("concurrency:"), 1)
        self.assertEqual(workflow.count("cancel-in-progress: false"), 1)
        # The group does not give two builds at once: each document that names it names the one runner label beside it.
        for doc in ("docs/ci-release.md", "images/README.md"):
            paragraphs = [" ".join(p.split()) for p in (ROOT / doc).read_text().split("\n\n") if "`vm-templates-<name>`" in p]
            self.assertTrue(paragraphs, doc)
            for paragraph in paragraphs:
                self.assertRegex(paragraph, r"`vm-templates-<name>`.*runner label `proxcloud-pve`.*one (such )?runner", doc)

    def test_os_workflow_triggers_are_dispatch_schedule_and_main_push_only(self):
        workflow = (ROOT / ".github/workflows/vm-templates.yml").read_text()
        triggers = workflow.split("\non:\n", 1)[1].split("\npermissions:\n", 1)[0]
        # A pull request (or any other new trigger) would run its code on the runner inside the Proxmox network.
        self.assertEqual(re.findall(r"^  (\S+):", triggers, re.M), ["workflow_dispatch", "schedule", "push"])
        self.assertNotRegex(workflow, r"(?m)^[^#\n]*\bpull_request")
        self.assertIn("  push:\n    branches: [main]\n", triggers)
        self.assertEqual(workflow.count("\non:"), 1)

    def test_k8s_workflow_selector_defaults_and_invalid_values(self):
        workflow = (ROOT / ".github/workflows/k8s-node-templates.yml").read_text()
        self.assertIn("K8S_OS: ${{ inputs.os || 'ubuntu-2604' }}", workflow)
        self.assertIn("options: [ubuntu-2604, ubuntu-2404]", workflow)
        self.assertIn("PVE_BUILD_NETWORK_MODE: ${{ inputs.network_mode || 'static' }}", workflow)
        for value in ("ubuntu-2604", "ubuntu-2404", "debian-12", "debian-13", "ubuntu-2604\n", "", "ubuntu-2404;BAD"):
            env = self.env() | dict(K8S_OS=value)
            result = subprocess.run(["bash", "-c", workflow_run("k8s-node-templates.yml", "Validate required configuration")], env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0 if value in ("ubuntu-2604", "ubuntu-2404") else 1)
            self.assertNotIn("BAD", result.stdout + result.stderr)

    def test_k8s_workflow_build_target_is_an_environment_only_when_named(self):
        workflow = (ROOT / ".github/workflows/k8s-node-templates.yml").read_text()
        self.assertIn('      environment:\n        description: "Build target: ', workflow)
        self.assertIn('        type: string\n        required: false\n        default: ""\n\npermissions:\n', workflow)
        default, named = workflow.split("\njobs:\n", 1)[1].split("\n  build-environment:\n")
        # No name: the job as it always was, with no environment key at all (repository secrets, no deployment).
        self.assertTrue(default.startswith("  build:\n    runs-on: [self-hosted, proxcloud-pve]\n"))
        self.assertIn("    if: github.repository == 'mutex-solutions/proxcloud' && inputs.environment == ''\n", default)
        self.assertNotRegex(default, r"(?m)^\s*environment:")
        # A name: the same settings and steps, read inside that environment. Fails if the key is removed.
        self.assertEqual(named, "    runs-on: [self-hosted, proxcloud-pve]\n"
                         "    if: github.repository == 'mutex-solutions/proxcloud' && inputs.environment != ''\n"
                         "    timeout-minutes: 240\n    environment: ${{ inputs.environment }}\n"
                         "    env: *build-env\n    steps: *build-steps\n")
        # Every setting the build script reads is in the shared block, so a named target supplies each of them.
        settings = default.split("    env: &build-env\n", 1)[1].split("    steps: &build-steps\n", 1)[0]
        self.assertEqual(re.findall(r"secrets\.([A-Z_]+)", settings),
                         ["PVE_URL", "PVE_TOKEN_ID", "PVE_TOKEN_SECRET", "PVE_NODES", "PVE_TEMPLATE_STORAGE", "PVE_ISO_STORAGE", "PVE_BRIDGE",
                          "PVE_BUILD_VLAN", "BUILD_IP", "BUILD_GATEWAY", "BUILD_NAMESERVER", "BUILD_DHCP_RANGE", "BUILD_GATEWAY"])
        self.assertNotIn("secrets.", workflow.replace(settings, ""))
        # The name is used as a value four times and as a group name twice, never inside a script.
        self.assertEqual(workflow.count("inputs.environment"), 6)
        for script in re.findall(r"(?m)^ +run: (?:\|\n((?:(?: {10}.*)?\n)+)|(.+)\n)", workflow):
            self.assertNotIn("${{", "".join(script))
        self.assertEqual(default.split("    steps: &build-steps\n", 1)[1].split("\n", 1)[0], "      - name: Select build target")
        script = workflow_run("k8s-node-templates.yml", "Select build target")
        with tempfile.TemporaryDirectory() as tmp:
            for name, target in (("", "repository secrets"), ("site-b", "environment site-b"), ("Site_2", "environment Site_2"),
                                 ("a" * 64, "environment " + "a" * 64), ("a" * 65, None), ("site b", None), ("site-b\n", None), (" ", None),
                                 ("a/b", None), ("a.b", None), ("$(id)", None), ("${{ secrets.PVE_URL }}", None), ("sité", None)):
                with self.subTest(environment=name):
                    summary = Path(tmp) / "summary"
                    summary.write_text("")
                    result = subprocess.run(["bash", "-c", script], env=self.env() | dict(BUILD_ENVIRONMENT=name, GITHUB_STEP_SUMMARY=str(summary)),
                                            capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0 if target else 1, result.stderr)
                    self.assertEqual(summary.read_text(), "Build target: %s\n" % target if target else "")
                    self.assertEqual(result.stdout, summary.read_text() if target else
                                     "::error::The environment input must be 1 to 64 letters, digits, dashes or underscores\n")

    def test_k8s_workflow_named_target_has_its_own_concurrency_group(self):
        workflow = (ROOT / ".github/workflows/k8s-node-templates.yml").read_text()
        # No target named: the group shared with the OS template workflow and the export job. A named target: its own.
        self.assertIn("\nconcurrency:\n  group: ${{ inputs.environment == '' && 'vm-templates' || format('vm-templates-{0}', inputs.environment) }}\n"
                      "  cancel-in-progress: false\n", workflow)
        self.assertEqual(workflow.count("concurrency:"), 1)
        self.assertEqual(workflow.count("cancel-in-progress: false"), 1)

    def test_k8s_workflow_trigger_is_dispatch_only(self):
        workflow = (ROOT / ".github/workflows/k8s-node-templates.yml").read_text()
        triggers = workflow.split("\non:\n", 1)[1].split("\npermissions:\n", 1)[0]
        # A pull request (or any other new trigger) would run its code on the runner inside the Proxmox network.
        self.assertEqual(re.findall(r"^  (\S+):", triggers, re.M), ["workflow_dispatch"])
        self.assertNotRegex(workflow, r"(?m)^[^#\n]*\bpull_request")
        self.assertEqual(workflow.count("\non:"), 1)

    def test_vm_workflow_passes_vlan_to_build_command(self):
        with tempfile.TemporaryDirectory() as tmp:
            binpath = Path(tmp) / "python3"
            binpath.write_text('#!/bin/bash\nprintf "%s\\n" "$@" > "$CAPTURE"\nprintf "{\\"os\\":\\"test\\",\\"built\\":true}\\n"\n')
            binpath.chmod(0o755)
            env = self.env("29")
            env.update(PATH=tmp + ":" + env["PATH"], CAPTURE=tmp + "/args", OS_CHOICE="debian-13")
            result = subprocess.run(["bash", "-c", workflow_run("vm-templates.yml", "Build")], cwd=tmp, env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            args = Path(tmp + "/args").read_text().splitlines()
            self.assertEqual(args[args.index("--vlan") + 1], "29")


class KubernetesTests(unittest.TestCase):
    def run_pipeline(self, vlan="29", iso=None, fail="", existing=False, extra_env=None):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            bindir = root / "bin"
            bindir.mkdir()
            work = root / "work"
            capi = work / "image-builder/images/capi"
            upstream = capi / "packer/proxmox/packer.json.tmpl"
            upstream.parent.mkdir(parents=True)
            upstream.write_text(json.dumps({
                "builders": [{"network_adapters": [{"vlan_tag": "{{user `vlan_tag`}}"}], "iso_file": "{{user `iso_file`}}"}],
                "variables": {"vlan_tag": "{{env `PROXMOX_VLAN`}}", "ssh_password": "$SSH_PASSWORD"},
                "provisioners": [{"pause_before": "10s"}, {"type": "goss"}, {"type": "shell", "expect_disconnect": True, "inline": ["sudo shutdown"]}],
            }))
            fixtures = ROOT / 'images/tests/fixtures/image-builder-v0.1.55'
            for os_slug, release in (("ubuntu-2404", "24.04"), ("ubuntu-2604", "26.04")):
                (upstream.parent / (os_slug + '.json')).write_text((fixtures / (os_slug + '.json')).read_text())
                seed = capi / ('packer/proxmox/linux/ubuntu/http/' + release + '/user-data.tmpl')
                seed.parent.mkdir(parents=True)
                seed.write_text((fixtures / 'ubuntu-bios-user-data.tmpl').read_text())
            kubeadm = capi / 'ansible/roles/kubernetes/templates/etc/kubeadm.yml'
            kubeadm.parent.mkdir(parents=True)
            kubeadm.write_text((fixtures / 'kubeadm.yml').read_text())
            # No real git process/network: a stub presents a pristine reviewed cache.
            (work / 'image-builder/.git').mkdir()
            # Fixed object bytes are separate from the mutable cached working tree.
            (capi / 'Makefile').write_text('# reviewed object fixture\n')
            object_rows = {}
            for file in (work / 'image-builder').rglob('*'):
                if file.is_file():
                    data = file.read_bytes()
                    oid = hashlib.sha1(b'blob ' + str(len(data)).encode() + b'\0' + data).hexdigest()
                    object_rows[str(file.relative_to(work / 'image-builder'))] = dict(oid=oid, text=data.decode())
            objects = root / 'objects.json'
            objects.write_text(json.dumps(object_rows))
            if (extra_env or {}).get('CACHED_WORKTREE_EDIT'):
                (capi / 'Makefile').write_text('UNREVIEWED working-tree content\n')
            activate = work / "venv/bin/activate"
            activate.parent.mkdir(parents=True)
            activate.write_text("# Stub virtualenv; tests use host Python only.\n")
            state = root / "state.json"
            initial = {"events": [], "vms": {}, "nextid": 9201}
            if existing or (extra_env or {}).get("PREEXISTING_BUILD_ID"):
                os_slug = (extra_env or {}).get("K8S_OS", "ubuntu-2604")
                initial["vms"]["9200"] = {"name": os_slug + "-kube-v1.35.10" if existing else "packer-old",
                                          "node": "test-node", "template": 1 if existing else 0,
                                          "net0": "virtio=02:00:00:00:00:01,bridge=test-bridge,tag=29,firewall=1,mtu=1450"}
            state.write_text(json.dumps(initial))
            curl_stub = r'''#!/usr/bin/env python3
import json, os, re, sys
from pathlib import Path
path = Path(os.environ['STATE'])
s = json.loads(path.read_text())
args = sys.argv[1:]
method = args[args.index('-X') + 1] if '-X' in args else 'GET'
url = next(arg for arg in args if arg.startswith('https://'))
params = {}
for i, arg in enumerate(args):
    if arg in ('-d', '--data-urlencode'):
        key, value = args[i+1].split('=', 1)
        params[key] = value
s['events'].append({'method': method, 'url': url, 'params': params})
data = None
match = re.search(r'/nodes/([^/]+)/qemu/(\d+)', url)
if '/cluster/resources?' in url:
    data = [dict(v, vmid=int(k)) for k, v in s['vms'].items()]
    if s.get('made'):
        n = s.get('discovery_reads', 0); s['discovery_reads'] = n + 1
        mode = os.environ.get('DISCOVERY', '')
        if mode == 'read-error':
            path.write_text(json.dumps(s)); sys.exit(22)
        if mode == 'malformed': data = None
        if mode == 'absent' or (mode == 'lag' and n == 0): data = []
        if mode == 'lag' and n == 1:
            data = [dict(data[0], name='packer-current-run', template=0)]
        if mode == 'ambiguous': data.append(dict(data[0], vmid=9299))
elif '/pools/' in url:
    data = {'members': [dict(v, vmid=int(k), type='qemu') for k, v in s['vms'].items() if v.get('pool') == url.rsplit('/', 1)[1]]}
    if os.environ.get('DISCOVERY') == 'wrong-pool': data['members'] = []
elif url.endswith('/status/current'):
    data = {'status': 'running' if os.environ.get('DISCOVERY') == 'running' else 'stopped'}
elif url.endswith('/cluster/nextid'):
    data = s['nextid']; s['nextid'] += 1
elif '/tasks/' in url:
    data = {'status': 'stopped', 'exitstatus': 'download failed' if 'download-task' in url and os.environ.get('FAIL') == 'iso' else 'OK'}
elif '/download-url' in url:
    data = None if os.environ.get('FAIL') == 'iso-refused' else 'download-task'
elif '/content?content=iso' in url:
    # The file is on the store once its download task was read to its end, unless the download failed.
    waited = any('/tasks/download-task/' in e.get('url', '') for e in s['events'])
    names = [e['params']['filename'] for e in s['events'] if '/download-url' in e.get('url', '')]
    present = os.environ.get('FAIL') == 'iso-refused' or (waited and os.environ.get('FAIL') != 'iso')
    data = [{'volid': url.split('/storage/')[1].split('/')[0] + ':iso/' + name} for name in names] if present else []
elif url.endswith('/clone'):
    assert 'net0' not in s['vms'][match[2]], 'clone inherited build NIC'
    s['vms'][params['newid']] = dict(s['vms'][match[2]], name=params['name'], node=params['target'])
    data = 'clone-task'
elif url.endswith('/template'):
    s['vms'][match[2]]['template'] = 1
elif url.endswith('/config'):
    vm = s['vms'][match[2]]
    if method == 'GET':
        data = dict(vm, digest='fake-digest')
        if os.environ.get('DISCOVERY') == 'wrong-name': data['name'] = 'packer-not-final'
        if os.environ.get('DISCOVERY') == 'not-template': data['template'] = 0
    else:
        if params.get('delete') == 'net0':
            assert params['digest'] == 'fake-digest'
            if os.environ.get('FAIL') == 'cleanup':
                path.write_text(json.dumps(s)); sys.exit(22)
            if os.environ.get('FAIL') != 'readback':
                vm.pop('net0', None)
        if 'tags' in params:
            assert 'net0' not in vm, 'publication inherited build NIC'
            vm['tags'] = params['tags']
else:
    raise AssertionError(url)
path.write_text(json.dumps(s))
print(json.dumps({'data': data}))
'''
            make_stub = r'''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
path = Path(os.environ['STATE']); s = json.loads(path.read_text())
s['events'].append({'make': dict({key: os.environ.get(key) for key in ('PROXMOX_VLAN','PROXMOX_ISO_POOL','PROXMOX_STORAGE_POOL','ISO_FILE')}, target=sys.argv[-1], vars=json.loads(Path(os.environ['PACKER_VAR_FILES']).read_text()))})
path.write_text(json.dumps(s))
if os.environ.get('FAIL') == 'make': sys.exit(37)
assert Path('Makefile').read_text() == '# reviewed object fixture\n', 'Build must use pinned object bytes'
assert not Path('../../.git').exists(), 'Build must not inherit cached git config/hooks'
template = json.loads(Path('packer/proxmox/packer.json').read_text())
assert template['variables']['vlan_tag'] == '{{env `PROXMOX_VLAN`}}'
assert template['builders'][0]['network_adapters'][0]['vlan_tag'] == '{{user `vlan_tag`}}'
vlan = os.environ['PROXMOX_VLAN']
net = 'virtio=02:00:00:00:00:01,bridge=test-bridge,firewall=1,mtu=1450' + (',tag='+vlan if vlan else '')
s['vms']['9200'] = {'name': os.environ['K8S_OS']+'-kube-v'+os.environ['K8S_VERSION'], 'node': 'test-node','template': 1, 'net0':net, 'pool': os.environ.get('TEMPLATE_POOL', 'pc-templates')}
s['made'] = True
path.write_text(json.dumps(s))
'''
            git_stub = r'''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
args = sys.argv[1:]
assert args[0] == '-C', 'Tests must not clone/fetch or mutate git'
assert args[2] in ('remote', 'rev-parse', 'ls-files', 'status', 'ls-tree', 'cat-file'), 'Only read-only git checks/object reads are allowed'
if args[2] == 'remote':
    print(os.environ.get('CACHED_ORIGIN', 'https://github.com/kubernetes-sigs/image-builder'))
elif '--show-toplevel' in args:
    print(Path(args[1]).resolve())
elif args[2] == 'rev-parse':
    print(os.environ.get('CACHED_COMMIT', '7ffb9b7f1f26cd66891874463cc9411e3633325f'))
elif args[2] == 'ls-files':
    sys.stdout.write(os.environ.get('CACHED_FLAGS', 'H') + ' images/capi/Makefile\0')
elif args[2] == 'status':
    if os.environ.get('CACHED_DIRTY'): print(' M private-change')
else:
    rows = json.loads(Path(os.environ['OBJECTS']).read_text())
    if args[2] == 'ls-tree':
        assert args[3:] == ['-r', '-z', '7ffb9b7f1f26cd66891874463cc9411e3633325f']
        for name, row in sorted(rows.items()):
            sys.stdout.buffer.write(('100644 blob ' + row['oid'] + '\t' + name).encode() + b'\0')
    else:
        assert args[3:] == ['--batch']
        blobs = {row['oid']: row['text'].encode() for row in rows.values()}
        for oid in sys.stdin.buffer.read().splitlines():
            data = blobs[oid.decode()]
            sys.stdout.buffer.write(oid + b' blob ' + str(len(data)).encode() + b'\n' + data + b'\n')
'''
            for tool, script in (("curl", curl_stub), ("make", make_stub), ("git", git_stub),
                                 ("xorriso", "#!/bin/bash\nexit 0\n")):
                target = bindir / tool
                target.write_text(script)
                target.chmod(0o755)
            # Source the production wrapper with only sleep replaced: advance its
            # SECONDS deadline without wall-clock waits in timeout cases.
            env = WorkflowTests().env(vlan)
            env.update(PATH=str(bindir) + ":" + env["PATH"], WORK=str(work), STATE=str(state), OBJECTS=str(objects), FAIL=fail,
                       PVE_NODES="test-node other-node", PVE_TEMPLATE_STORAGE="disk-store", PVE_BRIDGE="test-bridge", HOME=str(root))
            env.pop("PVE_ISO_STORAGE", None)
            if iso is not None:
                env["PVE_ISO_STORAGE"] = iso
            if extra_env:
                env.update(extra_env)
            result = subprocess.run(["bash", "-c", 'sleep() { SECONDS=$((SECONDS + $1)); }; source "$1"',
                                     "test-wrapper", str(ROOT / "images/k8s-node-template.sh")], env=env,
                                    capture_output=True, text=True, timeout=15)
            return result, json.loads(state.read_text())

    def test_both_os_selectors_keep_name_target_iso_and_version_tags_consistent(self):
        for os_slug, iso_name, checksum in (("ubuntu-2404", "ubuntu-24.04.4-live-server-amd64.iso", "e907d92eeec9df64163a7e454cbc8d7755e8ddc7ed42f99dbc80c40f1a138433"),
                                            ("ubuntu-2604", "ubuntu-26.04.1-live-server-amd64.iso", "cc8a95cde20f6ced61a322420de00f10cc3c90ced545daa46cb9c1a117f1d927")):
            with self.subTest(os=os_slug):
                result, state = self.run_pipeline(extra_env={"K8S_OS": os_slug})
                self.assertEqual(result.returncode, 0, result.stderr)
                make = next(e["make"] for e in state["events"] if "make" in e)
                self.assertEqual(make["target"], "build-proxmox-" + os_slug)
                self.assertTrue(make["ISO_FILE"].endswith("/" + iso_name))
                self.assertEqual(make["vars"]["iso_checksum"], checksum)
                for vm in state["vms"].values():
                    self.assertEqual(vm["name"], os_slug + "-kube-v1.35.10")
                    self.assertIn("pc-k8s-1-35-10", vm["tags"].split(";"))
                    self.assertIn("pc-k8s-os-" + os_slug, vm["tags"].split(";"))
                self.assertTrue(result.stdout.rstrip().endswith("1.35.10=test-node=9200,other-node=9201"))

    def test_invalid_os_pin_and_cached_ref_fail_before_api_or_build(self):
        cases = [{"K8S_OS": value} for value in ("debian-12", "debian-13", "ubuntu-2604\n", "ubuntu-2404;BAD", "")]
        cases += [{"IMAGE_BUILDER_REF": "main"}, {"IMAGE_BUILDER_COMMIT": "0" * 40}, {"CACHED_COMMIT": "0" * 40}, {"CACHED_DIRTY": "yes"}]
        cases += [{"CACHED_ORIGIN": origin} for origin in ("https://private.invalid/secret-origin", "https://github.com/kubernetes-sigs/image-builder\nhttps://github.com/kubernetes-sigs/image-builder.git", "")]
        cases += [{"CACHED_FLAGS": flag} for flag in ("h", "S", "s")]
        for extra in cases:
            with self.subTest(extra=extra):
                result, state = self.run_pipeline(extra_env=extra)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(state["events"], [])
                self.assertNotIn("BAD", result.stdout + result.stderr)
                self.assertNotIn("secret-origin", result.stdout + result.stderr)
                if any(key.startswith("CACHED_") for key in extra):
                    self.assertIn("use a new WORK", result.stderr)

    def test_export_ignores_changed_worktree_and_accepts_approved_dot_git_origin(self):
        result, state = self.run_pipeline(extra_env={"CACHED_WORKTREE_EDIT": "yes", "CACHED_ORIGIN": "https://github.com/kubernetes-sigs/image-builder.git"})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(any("make" in event for event in state["events"]))
        # The make stub asserts its Makefile came from the pinned object fixture.

    def test_tagged_build_uses_upstream_vlan_and_separate_iso_store(self):
        result, state = self.run_pipeline(iso="iso-store")
        self.assertEqual(result.returncode, 0, result.stderr)
        make = next(e['make'] for e in state['events'] if 'make' in e)
        self.assertEqual(make['PROXMOX_VLAN'], '29')
        self.assertEqual(make['PROXMOX_ISO_POOL'], 'iso-store')
        self.assertEqual(make['PROXMOX_STORAGE_POOL'], 'disk-store')
        self.assertTrue(make['ISO_FILE'].startswith('iso-store:iso/'))
        self.assertTrue(any('/storage/iso-store/download-url' in e.get('url','') for e in state['events']))
        cleaned = next(i for i,e in enumerate(state['events']) if e.get('params',{}).get('delete') == 'net0')
        cloned = next(i for i,e in enumerate(state['events']) if e.get('url','').endswith('/clone'))
        published = next(i for i,e in enumerate(state['events']) if 'pc-k8s' in e.get('params',{}).get('tags',''))
        self.assertLess(cleaned, cloned)
        self.assertLess(cleaned, published)
        for vm in state['vms'].values():
            self.assertNotIn('net0', vm)

    def test_build_waits_for_the_installer_iso_and_stops_without_it(self):
        """A cluster that never built this OS has no installer ISO: the download is a task, and image-builder
        must not start before the task has ended and the file is on the store."""
        result, state = self.run_pipeline(iso="iso-store")
        self.assertEqual(result.returncode, 0, result.stderr)
        urls = [e.get("url", "make" if "make" in e else "") for e in state["events"]]
        order = [next(i for i, url in enumerate(urls) if part in url) for part in
                 ("/storage/iso-store/download-url", "/tasks/download-task/status", "/storage/iso-store/content?content=iso", "make")]
        self.assertEqual(order, sorted(order))
        # The download failed: no file, no image-builder, nothing made on Proxmox.
        result, state = self.run_pipeline(iso="iso-store", fail="iso")
        self.assertEqual(result.returncode, 1)
        self.assertIn("Installer ISO is not on the ISO store", result.stderr)
        self.assertFalse(any("make" in e for e in state["events"]))
        self.assertEqual(state["vms"], {})
        # Proxmox started no task and the file is there: the build goes on, as it did.
        result, state = self.run_pipeline(iso="iso-store", fail="iso-refused")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(any("/tasks/download-task/" in e.get("url", "") for e in state["events"]))
        self.assertTrue(any("make" in e for e in state["events"]))

    def test_untagged_default_and_iso_storage_fallback(self):
        result, state = self.run_pipeline(vlan="")
        self.assertEqual(result.returncode, 0, result.stderr)
        make = next(e['make'] for e in state['events'] if 'make' in e)
        self.assertEqual(make['PROXMOX_VLAN'], '')
        self.assertEqual(make['PROXMOX_ISO_POOL'], 'disk-store')
        self.assertTrue(make['ISO_FILE'].startswith('disk-store:iso/'))
        self.assertTrue(any(e.get('params',{}).get('delete') == 'net0' for e in state['events']))

    def test_existing_source_healed_before_clone(self):
        result, state = self.run_pipeline(existing=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(any('make' in e for e in state['events']))
        self.assertNotIn('net0', state['vms']['9200'])

    def test_post_build_discovery_waits_for_empty_and_old_packer_cache(self):
        result, state = self.run_pipeline(extra_env={'DISCOVERY': 'lag'})
        self.assertEqual(result.returncode, 0, result.stderr)
        events = state['events']
        made = next(i for i, e in enumerate(events) if 'make' in e)
        cleaned = next(i for i, e in enumerate(events) if e.get('params', {}).get('delete') == 'net0')
        polls = [e for e in events[made + 1:cleaned] if '/cluster/resources?' in e.get('url', '')]
        self.assertEqual(len(polls), 3)
        checks = [e['url'] for e in events[made + 1:cleaned] if e.get('method') == 'GET']
        self.assertTrue(any('/pools/pc-templates' in url for url in checks))
        self.assertTrue(any('/qemu/9200/config' in url for url in checks))
        self.assertTrue(any('/qemu/9200/status/current' in url for url in checks))
        self.assertNotIn('net0', state['vms']['9200'])

    def test_persistent_discovery_absence_is_bounded_before_mutation(self):
        result, state = self.run_pipeline(extra_env={'DISCOVERY': 'absent'})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('discovery timed out after 120s', result.stderr)
        # Fake sleep advances 3 seconds per empty lookup; wall time may reduce this.
        self.assertGreater(state['discovery_reads'], 1)
        self.assertLessEqual(state['discovery_reads'], 40)
        self.assertFalse(any(e.get('url', '').endswith('/clone') or
                             e.get('params', {}).get('delete') == 'net0' or
                             'tags' in e.get('params', {}) for e in state['events']))

    def test_discovery_read_ambiguity_and_identity_errors_are_not_retried(self):
        for mode in ('read-error', 'malformed', 'ambiguous', 'wrong-pool', 'wrong-name', 'not-template', 'running'):
            with self.subTest(mode=mode):
                result, state = self.run_pipeline(extra_env={'DISCOVERY': mode})
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(state['discovery_reads'], 1)
                self.assertNotIn('timed out', result.stderr)
                self.assertFalse(any(e.get('url', '').endswith('/clone') or
                                     e.get('params', {}).get('delete') == 'net0' or
                                     'tags' in e.get('params', {}) for e in state['events']))

    def test_build_discovery_refuses_any_baseline_vmid(self):
        result, state = self.run_pipeline(extra_env={'PREEXISTING_BUILD_ID': 'yes'})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('refuses a preexisting VMID', result.stderr)
        self.assertEqual(state['discovery_reads'], 1)
        self.assertFalse(any(e.get('url', '').endswith('/clone') or
                             e.get('params', {}).get('delete') == 'net0' or
                             'tags' in e.get('params', {}) for e in state['events']))

    def test_static_existing_name_refused_without_build_or_wait(self):
        result, state = self.run_pipeline(existing=True, extra_env={
            'PVE_BUILD_NETWORK_MODE': 'static', 'BUILD_NAMESERVER': '192.0.2.53'})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('Static build refuses existing same-name templates', result.stderr)
        self.assertEqual(len(state['events']), 1)
        self.assertFalse(any('make' in e for e in state['events']))

    def test_failed_cleanup_or_readback_prevents_clone_and_publish(self):
        for fail in ('cleanup','readback'):
            with self.subTest(fail=fail):
                result, state = self.run_pipeline(fail=fail)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(any(e.get('url','').endswith('/clone') or 'tags' in e.get('params',{}) for e in state['events']))

    def test_failed_build_prevents_cleanup_and_publish(self):
        result, state = self.run_pipeline(fail='make')
        self.assertEqual(result.returncode, 1)
        self.assertIn('Image-builder failed', result.stderr)
        self.assertNotIn('discovery_reads', state)
        self.assertFalse(any(e.get('params',{}).get('delete') == 'net0' or 'tags' in e.get('params',{}) for e in state['events']))

    def test_static_missing_fields_fail_before_api_and_existing_name_is_not_adopted(self):
        for key in ('BUILD_IP', 'BUILD_GATEWAY', 'BUILD_NAMESERVER'):
            extra = {'PVE_BUILD_NETWORK_MODE': 'static', 'BUILD_NAMESERVER': '192.0.2.53', key: ''}
            result, state = self.run_pipeline(extra_env=extra)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(state['events'], [])
            self.assertIn('Missing required static build setting', result.stderr)

    def test_invalid_vlan_fails_before_any_api_or_build(self):
        for vlan in ('-1','4095','01','bad',' 2','2.0'):
            with self.subTest(vlan=vlan):
                result, state = self.run_pipeline(vlan=vlan)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(state['events'], [])
                self.assertIn('PVE_BUILD_VLAN must be', result.stderr)


if __name__ == "__main__":
    unittest.main()
