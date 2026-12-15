#!/usr/bin/env python3
"""Read-only checks inside one owned cold-boot clone. vm_export.coldboot pipes this file over SSH to

    sudo -n /usr/bin/python3 -I - <os|kubernetes> <ID> <VERSION_ID> <default user> <kubernetes version|-> <sha256 of the job key> [desktop]

(ID and VERSION_ID as /etc/os-release names them, e.g. `ubuntu 26.04` or `debian 13`; CachyOS is rolling and has
no VERSION_ID, so its BUILD_ID stands in: `cachyos rolling`. The default user is the image's cloud-init user,
`ubuntu`, `debian` or `cachyos`. `desktop`, last, for an OS slug that ends in -desktop.)

Prints ONE line of bounded facts: booleans, counters and identities as sha256 only. No credential, raw
log or guest text, and no package or configuration write. Stdlib only; never imported inside a guest.
"""
import hashlib
import json
import os
import pathlib
import re
import subprocess
import sys
import time

COMMON = ("os_release", "cloud_init_done_no_errors", "default_user_exactly_job_key", "build_user_only_own_group",
          "build_user_no_sudo", "build_user_locked", "build_user_no_keys", "machine_id_valid",
          "qemu_guest_agent_active", "snapd_active", "snapd_reregistered_new_key", "snapd_no_change_errors",
          "no_active_swap", "disk_30g", "root_grown")
OS_ONLY = ("apt_metadata_available", "root_partition_grown")
# CachyOS: pacman's local database instead of apt metadata, and the pacman keyring the sanitizer removed, made again
# on this clone by cachyos-pacman-init.service (active, so its condition held: no keyring at boot) with exactly one
# private key, its own master key. Read as files: gpg would start an agent in the keyring directory.
PACMAN_ONLY = ("pacman_db_available", "pacman_keyring_initialised", "root_partition_grown")
PACMAN_KEYRING = "/etc/pacman.d/gnupg"
# A desktop template (slug ending in -desktop): it boots to the greeter, as images/packer/scripts/desktop-check.sh
# saw in the build VM. The display manager may still be starting when cloud-init is done: DESKTOP_WAIT seconds.
DESKTOP = ("graphical_target_default", "display_manager_active")
DESKTOP_WAIT = 120
K8S = ("builder_account_retained", "kubelet_enabled", "containerd_active", "k8s_binaries_exact",
       "crictl_talks_to_containerd", "container_signals_not_stacked")
# Ubuntu 26.04 sets this to 1. Since kernel 7.0.0-42 that forces a "//&unconfined" stack on container tasks, and
# containerd's AppArmor profile (to 2.3.2 at least) allows signals to its own plain label only: a container's processes
# cannot signal each other and PostgreSQL never starts (Launchpad 2172640 for the symptom; the setting of 0 is the
# workaround of containerd issue 14485 and pull request 14487). images/k8s-build-config.py writes 0. Remove this check
# with that sysctl, when the image carries a containerd release with the backport of #14487 (2.3: #14590).
APPARMOR_STACK = "/proc/sys/kernel/apparmor_restrict_unprivileged_unconfined"
BUILD_USERS = ("builder", "packer")
SERIAL_WAIT = 300  # snapd asks for its new serial asynchronously after first boot.


def names(variant, os_id, desktop=False):
    """The checks a clone reports: by variant, for a native OS by its package manager, and a desktop's."""
    return (COMMON + (K8S if variant == "kubernetes" else PACMAN_ONLY if os_id == "cachyos" else OS_ONLY)
            + (DESKTOP if desktop else ()))


def run(args, timeout=60):
    r = subprocess.run(args, capture_output=True, text=True, timeout=timeout)
    if len(r.stdout) + len(r.stderr) > 262144:
        raise RuntimeError("bounded result refused")
    return r


def sha(text):
    return hashlib.sha256(text.encode()).hexdigest()


def active(unit):
    return run(["/usr/bin/systemctl", "is-active", unit]).stdout.strip() == "active"


def build_user(name, home, shadow):
    """(only own group, no sudo, locked, no keys) of one build account that exists."""
    line = run(["/usr/bin/id", name]).stdout.strip()
    groups = re.findall(r"\d+\(([^)]+)\)", line.split("groups=", 1)[1]) if "groups=" in line else []
    listed = run(["/usr/bin/sudo", "-n", "-l", "-U", name])
    text = (listed.stdout + listed.stderr).lower()
    no_sudo = ("not allowed" in text or "may not run" in text) and "(all" not in text
    return (groups == [name], no_sudo, shadow.get(name, "").startswith("!"),
            not pathlib.Path(home, ".ssh", "authorized_keys").exists())


def snapd():
    """(active, serial, device key, failed changes, installed snaps); read-only presence and values to hash.
    snapd on a classic system with no snap installed does not register with the store until the first
    install, so only a system that has snaps is given time to get its new serial."""
    ok = run(["/usr/bin/snap", "version"]).returncode == 0
    listed = run(["/usr/bin/snap", "list"])
    snaps = max(0, len(listed.stdout.splitlines()) - 1) if listed.returncode == 0 else 0
    end = time.monotonic() + (SERIAL_WAIT if snaps else 0)
    while True:
        model = run(["/usr/bin/snap", "model", "--serial", "--assertion"], timeout=120)
        assertion = model.stdout if model.returncode == 0 else ""
        serial = re.search(r"(?m)^serial: (\S+)$", assertion)
        key = re.search(r"(?m)^device-key-sha3-384: (\S+)$", assertion)
        if (serial and key) or time.monotonic() >= end:
            break
        time.sleep(10)
    errors = sum(1 for row in run(["/usr/bin/snap", "changes"]).stdout.splitlines() if " Error " in row)
    return ok and active("snapd"), serial and serial.group(1), key and key.group(1), errors, snaps


def main(argv):
    variant, os_id, version_id, user, k8s_version, key_sha256, *edition = argv
    if edition not in ([], ["desktop"]):
        raise ValueError("edition")
    if re.fullmatch(r"[a-z][a-z0-9_-]{0,31}", user) is None:  # A path part below: a plain account name only.
        raise ValueError("user")
    osr = dict(row.split("=", 1) for row in pathlib.Path("/etc/os-release").read_text().splitlines() if "=" in row)
    cloud = json.loads(run(["/usr/bin/cloud-init", "status", "--format", "json", "--wait"], timeout=600).stdout)
    errors = list(cloud.get("errors", []))
    for stage in ("init-local", "init", "modules-config", "modules-final"):
        if isinstance(cloud.get(stage), dict):
            errors += cloud[stage].get("errors", [])
    rows = [row.split(":") for row in pathlib.Path("/etc/passwd").read_text().splitlines()]
    homes = {row[0]: row[5] for row in rows if len(row) == 7}
    shadow = {row.split(":")[0]: row.split(":")[1] for row in pathlib.Path("/etc/shadow").read_text().splitlines()
              if row.count(":") >= 8}
    keys = pathlib.Path("/home", user, ".ssh", "authorized_keys")
    lines = [row.split() for row in keys.read_text().splitlines() if row.strip() and not row.startswith("#")] \
        if keys.is_file() else []
    # Present build accounts must be unusable; the kubernetes image keeps a locked `builder` by review.
    build = [build_user(name, homes[name], shadow) for name in BUILD_USERS if name in homes]
    machine_id = pathlib.Path("/etc/machine-id").read_text().strip()
    host_key = pathlib.Path("/etc/ssh/ssh_host_ed25519_key.pub").read_text().split()[1]
    snapd_present = os.path.exists("/usr/bin/snap")
    snapd_ok, serial, device_key, snap_errors, snaps = snapd() if snapd_present else (True, None, None, 0, 0)
    key_dir = pathlib.Path("/var/lib/snapd/device/private-keys-v1")
    key_files = key_dir.is_dir() and any(key_dir.iterdir())
    lsblk = json.loads(run(["/usr/bin/lsblk", "-b", "-J", "-o", "NAME,TYPE,SIZE,MOUNTPOINTS"]).stdout)
    disks = [d for d in lsblk.get("blockdevices", []) if d.get("type") == "disk"]
    disk = disks[0] if disks else {}
    root = os.statvfs("/")
    checks = {
        "os_release": osr.get("ID") == os_id
        and osr.get("VERSION_ID", osr.get("BUILD_ID", "")).strip('"') == version_id,
        "cloud_init_done_no_errors": cloud.get("status") == "done" and not errors,
        "default_user_exactly_job_key": len(lines) == 1 and len(lines[0]) >= 2 and lines[0][0] == "ssh-ed25519"
        and sha(lines[0][1]) == key_sha256,
        "build_user_only_own_group": all(row[0] for row in build),
        "build_user_no_sudo": all(row[1] for row in build),
        "build_user_locked": all(row[2] for row in build),
        "build_user_no_keys": all(row[3] for row in build),
        "machine_id_valid": re.fullmatch("[0-9a-f]{32}", machine_id) is not None,
        "qemu_guest_agent_active": active("qemu-guest-agent"),
        "snapd_active": snapd_ok,
        # Registered again with a key of its own, or (no snap installed) not registered at all: no serial,
        # no device key and no key file, so there is no identity a clone could share. Anything between fails.
        "snapd_reregistered_new_key": not snapd_present or (bool(serial) and bool(device_key) and key_files) or (
            snaps == 0 and not serial and not device_key and not key_files),
        # `snap changes` must show no failed change. cloud-init's recoverable warnings stay a reported counter.
        "snapd_no_change_errors": snap_errors == 0,
        "no_active_swap": not pathlib.Path("/proc/swaps").read_text().splitlines()[1:],
        "disk_30g": disk.get("size") == 30 << 30,
        # Of the 30G disk: a Kubernetes node image has one partition. A native image also has /boot and the ESP,
        # and its root filesystem measured just under 28 GiB on the first accepted ubuntu-2604 image.
        "root_grown": root.f_blocks * root.f_frsize >= (26 if variant == "os" else 28) << 30,
    }
    if variant == "os":
        parts = [row for d in disks for row in d.get("children", []) if "/" in (row.get("mountpoints") or [])]
        checks.update({
            "root_partition_grown": len(parts) == 1 and parts[0].get("size", 0) >= 28 << 30,
        })
    if variant == "os" and os_id == "cachyos":
        listed = run(["/usr/bin/pacman", "-Q", "cloud-init", "qemu-guest-agent", "openssh"])
        keyring = pathlib.Path(PACMAN_KEYRING)
        private = keyring / "private-keys-v1.d"
        secret = [path for path in private.iterdir() if path.name.endswith(".key")] if private.is_dir() else []
        checks.update({
            "pacman_db_available": listed.returncode == 0 and len(listed.stdout.splitlines()) == 3,
            "pacman_keyring_initialised": active("cachyos-pacman-init") and (keyring / "trustdb.gpg").is_file()
            and len(secret) == 1,
        })
    elif variant == "os":
        apt = run(["/usr/bin/apt-cache", "policy", "cloud-init", "qemu-guest-agent", "openssh-server"])
        checks.update({
            "apt_metadata_available": apt.returncode == 0 and all(
                name in apt.stdout for name in ("cloud-init:", "qemu-guest-agent:", "openssh-server:")),
        })
    if edition:
        end = time.monotonic() + DESKTOP_WAIT
        while not (active("graphical.target") and active("display-manager")) and time.monotonic() < end:
            time.sleep(5)
        checks.update({
            "graphical_target_default": run(["/usr/bin/systemctl", "get-default"]).stdout.strip() == "graphical.target"
            and active("graphical.target"),
            "display_manager_active": active("display-manager"),
        })
    if variant == "kubernetes":
        want = "v" + k8s_version
        kubectl = run(["/usr/bin/kubectl", "version", "--client", "-o", "json"])
        client = json.loads(kubectl.stdout).get("clientVersion", {}).get("gitVersion") if kubectl.returncode == 0 else None
        crictl = run(["/usr/local/bin/crictl", "--runtime-endpoint", "unix:///run/containerd/containerd.sock", "version"])
        stack = pathlib.Path(APPARMOR_STACK)
        checks.update({
            "builder_account_retained": "builder" in homes,
            "kubelet_enabled": run(["/usr/bin/systemctl", "is-enabled", "kubelet"]).stdout.strip() == "enabled",
            "containerd_active": active("containerd"),
            "k8s_binaries_exact": run(["/usr/bin/kubeadm", "version", "-o", "short"]).stdout.strip() == want
            and run(["/usr/bin/kubelet", "--version"]).stdout.split()[-1:] == [want] and client == want,
            "crictl_talks_to_containerd": crictl.returncode == 0 and "containerd" in crictl.stdout,
            # The setting, not the behaviour: no container is started here. Absent on a kernel without it.
            "container_signals_not_stacked": not stack.exists() or stack.read_text().strip() == "0",
        })
    print(json.dumps({
        "checks": checks, "machine_id_sha256": sha(machine_id), "host_key_sha256": sha(host_key),
        "snapd_present": snapd_present, "snapd_serial_sha256": sha(serial) if serial else None,
        "snapd_device_key_sha256": sha(device_key) if device_key else None,
        "snapd_changes_error_lines": snap_errors, "snapd_snaps": snaps,
        "cloud_init_recoverable_warnings": sum(
            len(v["recoverable_errors"].get("WARNING", [])) for v in cloud.values()
            if isinstance(v, dict) and isinstance(v.get("recoverable_errors"), dict))}, sort_keys=True), flush=True)


if __name__ == "__main__":
    main(sys.argv[1:])
