#!/bin/sh
# Ubuntu with a desktop: ubuntu-desktop-minimal (GNOME and the GDM greeter, with its recommends) started at boot, and
# no snap (owner decision 2026-12-11; images/README.md). snapd stays as Ubuntu ships it, as on the server images.
export DEBIAN_FRONTEND=noninteractive
# The cloud image's kernel is linux-virtual. On 24.04 its display driver for the server's vga std (bochs) is in
# linux-modules-extra: linux-generic carries it into every later kernel, and the running kernel gets its own copy
# so desktop-check.sh can see a display connector before the first reboot. On 26.04 bochs is in linux-modules.
if ! modinfo bochs >/dev/null 2>&1; then
  apt-get -y -qq install linux-generic "linux-modules-extra-$(uname -r)"
  modprobe bochs
fi
# Firefox is Mozilla's deb from packages.mozilla.org. Ubuntu's `firefox` is a transitional deb whose install is the
# Firefox snap: the one snap-backed package that ubuntu-desktop-minimal's recommends pull on 24.04 and 26.04. The
# repository key must be exactly the one key whose fingerprint Mozilla documents
# (https://support.mozilla.org/kb/install-firefox-linux). The pin takes firefox* from Mozilla and never from Ubuntu,
# for this install and for every later upgrade.
apt-get -y -qq install curl gpg
install -d -m 0755 /etc/apt/keyrings
curl -fsSL --proto '=https' https://packages.mozilla.org/apt/repo-signing-key.gpg -o /etc/apt/keyrings/packages.mozilla.org.asc
gnupg=$(mktemp -d)
fingerprint=$(gpg --homedir "$gnupg" --show-keys --with-colons /etc/apt/keyrings/packages.mozilla.org.asc |
  awk -F: '$1 == "pub" { getline; print $10 }')
rm -rf "$gnupg"
[ "$fingerprint" = 35BAA0B33E9EB396F59CA838C0BA5CE6DC6315A3 ] || {
  echo "desktop: the packages.mozilla.org key is not Mozilla's documented key: $fingerprint" >&2; exit 1; }
cat > /etc/apt/sources.list.d/mozilla.sources <<'EOF'
Types: deb
URIs: https://packages.mozilla.org/apt
Suites: mozilla
Components: main
Signed-By: /etc/apt/keyrings/packages.mozilla.org.asc
EOF
cat > /etc/apt/preferences.d/mozilla <<'EOF'
Package: firefox*
Pin: origin packages.mozilla.org
Pin-Priority: 1000

Package: firefox*
Pin: release o=Ubuntu
Pin-Priority: -1
EOF
apt-get update -qq
apt-get -y -qq install ubuntu-desktop-minimal firefox
# No snap may reach the template: none installed, Firefox not Ubuntu's snap package, and snapd never registered (the
# export resets a serial but refuses a session macaroon or a store user, images/vm_sanitize.py).
snap wait system seed.loaded
snaps=$(snap list)
[ -z "$snaps" ] && ! dpkg-query -W -f '${Version}' firefox | grep -q snap && python3 -c '
import json, os, sys
path = "/var/lib/snapd/state.json"
auth = json.load(open(path)).get("data", {}).get("auth") or {} if os.path.exists(path) else {}
device = auth.get("device") or {}
sys.exit(1 if device.get("serial") or device.get("session-macaroon") or auth.get("users") else 0)' || {
  echo "desktop: a snap is installed, firefox is the snap package, or snapd registered a device serial, session" \
    "macaroon or store user: the Ubuntu desktop ships no snap" >&2
  printf '%s\n' "$snaps" >&2; apt-cache policy firefox >&2; exit 1; }
df -Pk /
# The export's cold boot refuses any active swap (images/vm_export/coldboot_guest.py, no_active_swap). Ubuntu
# enables none on a desktop that its installer did not make (no /swap.img, no zram): stop the build if that changes.
systemctl daemon-reload
[ -z "$(systemctl list-units --all --type=swap --plain --no-legend)" ] && [ "$(wc -l < /proc/swaps)" -eq 1 ] || {
  echo "desktop: a swap unit or an active swap after the desktop install" >&2; systemctl list-units --all --type=swap >&2
  cat /proc/swaps >&2; exit 1; }
# gdm3's postinst makes display-manager.service its alias (24.04's gdm.service has no [Install] to enable).
systemctl set-default graphical.target
