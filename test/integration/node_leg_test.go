//go:build integration

package integration

import (
	"context"
	"io"
	"net/netip"
	"os"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// legProduction is /etc/network/interfaces.d/pc-tenant-leg as a production site wrote it by hand while the product had
// no command: the address as a /32, and rules that are added only when they are absent.
const legProduction = `iface plat140
    address 192.168.140.2/32
    post-up ip route replace 192.168.140.0/24 dev plat140 src 192.168.140.2 table 140
    post-up ip rule list pref 1400 | grep -q . || ip rule add pref 1400 from 10.100.0.0/16 to 192.168.140.0/24 lookup 140
    post-up ip rule list pref 1401 | grep -q . || ip rule add pref 1401 from 192.168.140.2 to 192.168.140.0/24 lookup 140
    post-up iptables -t nat -C POSTROUTING -s 10.100.0.0/16 -d 192.168.140.0/24 -o plat140 -j SNAT --to-source 192.168.140.2 2>/dev/null || iptables -t nat -I POSTROUTING 1 -s 10.100.0.0/16 -d 192.168.140.0/24 -o plat140 -j SNAT --to-source 192.168.140.2
`

// legDocs is the same file as the docs before v0.17 gave it.
const legDocs = `iface plat140
    post-up ip addr replace 192.168.140.2/24 dev plat140 noprefixroute
    post-up ip route replace 192.168.140.0/24 dev plat140 src 192.168.140.2 table 140
    post-up ip rule del pref 1400 2>/dev/null; ip rule add pref 1400 from 10.100.0.0/16 to 192.168.140.0/24 lookup 140
    post-up ip rule del pref 1401 2>/dev/null; ip rule add pref 1401 from 192.168.140.2 to 192.168.140.0/24 lookup 140
    post-up iptables -t nat -C POSTROUTING -s 10.100.0.0/16 -d 192.168.140.0/24 -o plat140 -j SNAT --to-source 192.168.140.2 2>/dev/null || iptables -t nat -I POSTROUTING 1 -s 10.100.0.0/16 -d 192.168.140.0/24 -o plat140 -j SNAT --to-source 192.168.140.2
`

// takeover runs the command over a leg that make() made, five times, while a tenant opens connections: none fails, and
// the next reload deletes nothing. BEFORE is the old leg's address, KEEP what the command must never delete: the route
// and the rules, and for a leg whose address is a /32 already, the address too.
const takeover = `boot; guests
for i in 1 2 3 4 5; do
  make; eq "address before" "$(have)" "$BEFORE"
  watch; traffic leg none
  eq "deleted by the command, try $i" "$(deleted "$KEEP")" 0; eq "failed connections, try $i" "$FAILED" 0; [ "$OPENED" -ge 20 ]
  intact; pve pass
  watch; traffic reload; eq "deleted by the reload" "$(deleted '192\.168\.140|lookup 140')" 0; eq "failed connections in the reload" "$FAILED" 0
  bash /leg/undo; gone
done; kill $SERVER
`

// TestNodeLeg runs the node leg command, as the API generates it, and the undo of the docs on Proxmox's own ifupdown2
// (#1167: a network reload, so any customer's new network, took the leg away and cut every tenant cluster and database).
// The control is first: a leg made by hand must be lost at every reload, or the test proves nothing. Each case is a
// node of its own (a network and mount namespace). What a container does not show is the connection-tracking fault
// that makes the leg necessary: here there is no path without a leg because no router answers.
func TestNodeLeg(t *testing.T) {
	ctx := context.Background()
	prefix, pool := netip.MustParsePrefix("192.168.140.0/24"), netip.MustParsePrefix("10.100.0.0/16")
	gen := func(bridge string, network netip.Prefix, leg string) string {
		t.Helper()
		var a netip.Addr
		if leg != "" {
			a = netip.MustParseAddr(leg)
		}
		s, err := pve.LegScript(bridge, network, pool, a)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	doc, err := os.ReadFile("../../docs/managed-services.md")
	if err != nil {
		t.Fatal(err)
	}
	fromDocs := func(what string) string {
		t.Helper()
		_, rest, _ := strings.Cut(string(doc), "<!-- node leg: "+what+" -->\n```sh\n")
		commands, _, ok := strings.Cut(rest, "```\n")
		if !ok {
			t.Fatalf("docs/managed-services.md has no block %q", what)
		}
		return commands
	}
	lib, err := os.ReadFile("testdata/node-leg.sh")
	if err != nil {
		t.Fatal(err)
	}
	var files []testcontainers.ContainerFile
	for name, text := range map[string]string{
		"lib": string(lib), "undo": fromDocs("undo"), "connected": strings.ReplaceAll(fromDocs("a connected address in a file"), "192.0.2.", "192.168.140."), "no-ipv6": fromDocs("no IPv6 on the bridge"), "docs": legDocs, "production": legProduction,
		"none": gen("plat140", prefix, ""), "2": gen("plat140", prefix, "192.168.140.2"),
		"7": gen("plat140", prefix, "192.168.140.7"), "9": gen("plat140", prefix, "192.168.140.9"),
		"vmbr0": gen("vmbr0", netip.MustParsePrefix("10.0.0.0/24"), ""),
		"vmbr1": gen("vmbr1", netip.MustParsePrefix("192.168.141.0/24"), ""),
	} {
		files = append(files, testcontainers.ContainerFile{Reader: strings.NewReader(text), ContainerFilePath: "/leg/" + name, FileMode: 0o644})
	}
	var build strings.Builder
	node, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true, ContainerRequest: testcontainers.ContainerRequest{
		FromDockerfile:     testcontainers.FromDockerfile{Context: "images", Dockerfile: "node-leg.Dockerfile", BuildLogWriter: &build},
		Cmd:                []string{"sleep", "infinity"},
		Files:              files,
		HostConfigModifier: func(hc *container.HostConfig) { hc.Privileged = true },
	}})
	testcontainers.CleanupContainer(t, node)
	if err != nil {
		t.Fatalf("the node: %v\n%s", err, build.String())
	}

	for _, tc := range []struct{ name, run string }{
		{"control: a leg made by hand is lost at every reload", `boot; pve pass
lost=0; for i in 1 2 3 4 5; do
  hand; pve fail; reload; [ -n "$(have)" ] || lost=$((lost+1))
  ip rule del pref 1400; ip rule del pref 1401; iptables -t nat -D POSTROUTING 1; ip addr flush dev plat140; ip route flush table 140
done; eq "legs lost in 5 reloads" $lost 5
guests; hand; traffic reload; kill $SERVER; [ "$FAILED" -gt 0 ] || { echo "tenants kept the path without the leg"; exit 1; }`},

		// What the portal's check before an SDN apply reads (GET …/sdn/zones/{zone}/content).
		{"the state Proxmox reports", `boot; pve pass
for p in tap100i0 fwpr101p0; do ip link add $p type veth peer name x$p; ip link set $p master plat140 up; done
pve pass; hand; pve fail; leg none; pve pass; reload; pve pass; intact
bash /leg/undo; cp /leg/docs /etc/network/interfaces.d/pc-tenant-leg; reload; pve pass; eq address "$(have)" $LEG/24
rm /etc/network/interfaces.d/pc-tenant-leg; cp /leg/production /etc/network/interfaces.d/pc-tenant-leg; ip addr flush dev plat140; reload; pve pass; eq address "$(have)" $LEG/32
rm /etc/network/interfaces.d/pc-tenant-leg; ip addr flush dev plat140; ip rule del pref 1400; ip rule del pref 1401; ip route flush table 140; iptables -t nat -D POSTROUTING 1
# what the docs say that nobody sees: a leg made by hand beside any other stanza of the same bridge, wherever it is written. ifquery
# puts the difference on the first stanza and Proxmox shows the last
cp /etc/network/interfaces /run/interfaces; printf 'iface plat140\n    address 2001:db8:9::1/64\n' > /run/six
for where in interfaces.d/lan6 interfaces.d/z-lan6 interfaces; do
  if [ $where = interfaces ]; then cat /run/six /run/interfaces > /etc/network/interfaces; else cp /run/six /etc/network/$where; fi # above the source line
  reload; hand; pve pass; reload; eq "address beside $where" "$(have)" ""; leg none; reload; eq address "$(have)" $LEG/32; bash /leg/undo
  rm -f /etc/network/interfaces.d/*lan6; cp /run/interfaces /etc/network/interfaces
done`},

		// An IPv6 address from a router advertisement reads as a leg made by hand does. A node takes none by default
		// (ifupdown2 turns IPv6 forwarding on for the bridge), and one with accept_ra 2 does. Both ways out that the docs
		// name must end that state and hold over a reload.
		{"an address from a router advertisement", `boot; guests; ra; reload; ra; eq "IPv6 address by default" "$(took)" 0; pve pass
sysctl -qw net.ipv6.conf.all.accept_ra=2; reload; ra; eq "IPv6 address" "$(took)" 1; pve fail
bash /leg/no-ipv6 > /run/out; eq "IPv6 address" "$(took)" 0; pve pass; ra; reload; ra; eq "IPv6 address" "$(took)" 0; pve pass
sysctl -qw net.ipv6.conf.plat140.disable_ipv6=0; ra; eq "IPv6 address" "$(took)" 1; pve fail
leg 2; pve pass; ra; pve pass; reload; ra; eq "IPv6 address" "$(took)" 1; pve pass; intact; kill $SERVER`},

		// The third reason for "error <bridge>": a connected address of a node that gets no leg. The way out of the docs.
		{"a connected address added by hand", `boot; pve pass; ip addr add $LEG/24 dev plat140; pve fail; stops none "gets no leg"
bash /leg/connected; pve pass; reload; pve pass; eq address "$(have)" $LEG/24; eq route "$(ip route show table main dev plat140 | awk '{print $1}')" 192.168.140.0/24
unshare -nm bash -c '. /leg/lib; kernel; boot; pve pass; eq address "$(have)" $LEG/24'`},

		{"a new leg stays over 20 reloads", `boot; leg 2; intact; leg none; intact; leg 2; intact; pve pass
watch; for i in $(seq 20); do sdn $((i%3+1)); reload; done
eq "deleted in 20 reloads" "$(deleted '192\.168\.140|lookup 140')" 0; intact; pve pass`},

		{"takeover: a /24 made by hand", `BEFORE=$LEG/24 KEEP='table 140|lookup 140'; make() { hand; }; ` + takeover},
		{"takeover: a scope link route", `BEFORE=$LEG/24 KEEP='table 140|lookup 140'; make() { hand scope link; }; ` + takeover},
		{"takeover: the file of the docs", `BEFORE=$LEG/24 KEEP='table 140|lookup 140'; make() { cp /leg/docs /etc/network/interfaces.d/pc-tenant-leg; reload; }; ` + takeover + `kept /leg/docs`},
		{"takeover: the /32 file of a production site", `BEFORE=$LEG/32 KEEP='192\.168\.140|lookup 140'; make() { cp /leg/production /etc/network/interfaces.d/pc-tenant-leg; reload; }; ` + takeover + `kept /leg/production`},

		// ifupdown2 does not wait for its lock: a reload that starts in the moment of the command's change says so and ends.
		{"started while a reload runs", `sdn 12; boot
for s in 0 .05 .1 .2 .3 .4 .6 .8 1 1.5; do
  hand; (ifreload -a > /run/reload 2>&1) & r=$!; sleep $s; leg 2; wait $r || grep -q "Another instance" /run/reload; intact; bash /leg/undo; gone
done`},

		{"after a boot", `boot; leg 2
unshare -nm bash -c '. /leg/lib; kernel; boot; intact; pve pass'`},

		{"the undo needs no reload", `boot; leg 2; bash /leg/undo; gone; reload; gone; pve pass; eq files "$(ls /etc/network/interfaces.d)" sdn
if bash /leg/undo > /run/out 2>&1; then echo "an undo of nothing did not say so"; exit 1; fi`},

		// What stands beside the leg, under the same priorities, in the same table and with the same address, is not the leg's.
		{"the undo removes the leg only", `boot; leg 2
ip rule add pref 1400 from 192.0.2.4 lookup 99; ip rule add pref 1401 from 192.0.2.5 lookup 140; ip route add 198.51.100.0/24 dev vmbr0 table 140
iptables -t nat -A POSTROUTING -s 192.0.2.0/24 -o vmbr0 -j SNAT --to-source $LEG
bash /leg/undo; eq address "$(have)" ""; eq SNAT "$(iptables -t nat -S POSTROUTING | grep -- "$LEG")" "-A POSTROUTING -s 192.0.2.0/24 -o vmbr0 -j SNAT --to-source $LEG"
eq rules "$(ip rule | grep -c -e '192.0.2.4 lookup 99' -e '192.0.2.5 lookup 140')" 2; eq route "$(ip route show table 140 | awk '{print $1}')" 198.51.100.0/24
eq "rules of the leg" "$(ip rule | grep -c "to 192.168.140.0/24" || true)" 0
ip rule del pref 1400; ip rule del pref 1401; ip route flush table 140; iptables -t nat -F; leg 2; ip addr add 192.0.2.9/32 dev plat140 # or the kernel takes the routes away with the last address
ip route replace 192.168.140.0/24 dev plat140 src 10.0.0.10 table 140; bash /leg/undo 2> /run/out || true; eq "a route of another source" "$(ip route show table 140 | awk '{print $NF}')" 10.0.0.10`},

		// A read that failed must not count as an empty one, and a leg whose file stays comes back at the next reload.
		{"the undo stops when it cannot read or cannot remove", `boot; leg 2; ip route add 198.51.100.0/24 dev plat140 table 150
cp "$(type -P ip)" /run/ip; printf '#!/bin/sh\n[ "$*" != "$(cat /run/refuse)" ] || { echo refused >&2; exit 2; }\nexec /run/ip "$@"\n' > /run/noread; chmod +x /run/noread
mount --bind /run/noread "$(type -P ip)"
for read in "-N rule show" "-4 -o addr show" "-N -4 -o route show table all"; do echo "$read" > /run/refuse; stops undo "could not be read"; done
echo none > /run/refuse; stops undo "other routes would go .* table 150"; umount "$(type -P ip)"; ip route flush table 150
D=/etc/network/interfaces.d; mount --bind $D $D; mount -o remount,bind,ro $D; stops undo "could not be removed"; umount $D; intact; reload; intact; bash /leg/undo; gone`},

		{"the undo names what it could not remove", `boot; leg 2
cp "$(type -P ip)" /run/ip; printf '#!/bin/sh\n[ "$1 $2 $4" != "rule del 1400" ] || { echo refused >&2; exit 2; }\nexec /run/ip "$@"\n' > /run/nodel; chmod +x /run/nodel
mount --bind /run/nodel "$(type -P ip)"; if bash /leg/undo > /run/out 2>&1; then echo "the undo did not fail"; exit 1; fi; umount "$(type -P ip)"
grep -q "^NOT COMPLETE: " /run/out; eq "commands left" "$(grep -c '^  ' /run/out)" 1; eq rules "$(rules)" 1; grep '^  ' /run/out | bash; gone`},

		// The file is the undo's only when every line is the one that the command wrote.
		{"the undo of a changed file", `boot; F=/etc/network/interfaces.d/zz-proxcloud-tenant-leg
for change in 's|post-up iptables.*|address 2001:db8:9::1/64|' 's|post-up ip route.*|post-up ip route replace 198.51.100.0/24 dev vmbr0|' 's/pref 1401/pref 1402/' '$a address 192.168.140.3/32' '/pref 1400/d'; do
  leg 2; sed -i "$change" $F; stops undo "is not as the command wrote it.*iface plat140"; rm $F; leg none
done; sed -i 's/^    /\t/; s/$/ /; 1i # mine' $F; bash /leg/undo; gone`},

		// The kernel drops every route over a bridge with its last address, and takes the first rule that matches in part.
		{"the undo stops before it takes something else away", `boot; leg 2
ip route add 198.51.100.0/24 dev plat140 table 150; stops undo "other routes would go .* table 150"; ip route flush table 150
ip route replace 192.168.140.0/24 dev plat140 src 10.0.0.10 table 140; stops undo "other routes would go .* src 10.0.0.10"
ip route replace 192.168.140.0/24 dev plat140 src $LEG table 140
for proto in kernel static; do # a local route is the leg's when it is that of the leg's address
  ip route add local 198.51.100.25 dev plat140 table local proto $proto; stops undo "other routes would go .*first: [^ ]* 198.51.100.25 dev plat140"; ip route del local 198.51.100.25 dev plat140 table local
done
leg 2 || true; ip route replace 192.168.140.0/24 dev plat140 src $LEG table 140; ip addr add 192.0.2.9/32 dev plat140
ip route add 198.51.100.0/24 dev vmbr0 src $LEG; stops undo "other routes would go .* src $LEG"; ip route del 198.51.100.0/24; ip addr del 192.0.2.9/32 dev plat140
for r in "pref 1400 fwmark 7 from 10.100.0.0/16" "pref 1401 iif vmbr0 from $LEG"; do
  ip rule add $r to 192.168.140.0/24 lookup 140; stops undo "differs from the leg's by a condition"; ip rule del $r to 192.168.140.0/24 lookup 140; intact
done; bash /leg/undo; gone`},

		{"the undo after the vnet is gone", `boot; leg 2; ip link del plat140; bash /leg/undo > /run/undo 2>&1; eq output "$(cat /run/undo)" ""
eq rules "$(rules)" 0; eq SNAT "$(snat)" 0; eq files "$(ls /etc/network/interfaces.d)" sdn`},

		{"a lost leg comes back with its address", `boot
leg 2; grep -q "New: .* $LEG as the source" /run/out; ip addr del $LEG/32 dev plat140; leg none; intact
if grep -q "as the source" /run/out; then echo "a leg that came back is not new"; exit 1; fi; bash /leg/undo
hand; reload; eq address "$(have)" ""; leg none; intact; bash /leg/undo
cp /leg/production /etc/network/interfaces.d/pc-tenant-leg; reload; ip addr del $LEG/32 dev plat140; leg none; intact`},

		// The old address goes only after the new form of it is there.
		{"an address that cannot be added deletes nothing", `boot; hand
cp "$(type -P ip)" /run/ip; printf '#!/bin/sh\ncase "$*" in "addr add "*) echo refused >&2; exit 2;; esac\nexec /run/ip "$@"\n' > /run/noadd; chmod +x /run/noadd
mount --bind /run/noadd "$(type -P ip)"; if leg none; then echo "the command did not fail"; exit 1; fi; umount "$(type -P ip)"
grep -q 'NOT IN PLACE: the address' /run/out; eq address "$(have)" $LEG/24; eq rules "$(rules)" 2; eq SNAT "$(snat)" 1
leg none; intact`},

		// The command replaces the whole file, so a line that is no part of the leg would be lost: at the next reload, or at a boot.
		{"a leg file with other lines", `boot; OLD=/etc/network/interfaces.d/pc-tenant-leg; NEW=/etc/network/interfaces.d/zz-proxcloud-tenant-leg; V6=2001:db8:9::1/64
six() { eq "IPv6 address" "$(ip -6 -o addr show dev plat140 scope global | awk '{print $4}')" "$V6"; eq "the other route" "$(ip route show 198.51.100.0/24 | awk '{print $3}')" vmbr0; }
printf '    address %s\n    post-up ip route replace 198.51.100.0/24 dev vmbr0\n' $V6 > /run/lines
cp /run/lines /etc/network/interfaces.d/lan6; if reload; then echo "ifupdown2 takes lines with no iface line above them"; exit 1; fi; eq "IPv6 address" "$(ip -6 -o addr show dev plat140 scope global)" ""; rm /etc/network/interfaces.d/lan6
for form in docs production; do
  cat /leg/$form /run/lines > $OLD; reload; six; stops none "pc-tenant-leg is not one leg .*: \"address $V6\" \"post-up ip route replace 198.51.100.0/24 dev vmbr0\"\\..*below a line \"iface plat140\" of their own"; six; stops 2 "is not one leg"
  cp /leg/$form $OLD; { echo 'iface plat140'; cat /run/lines; } > /etc/network/interfaces.d/lan6; leg none; six; reload; six; eq address "$(have)" $LEG/32
  rm /etc/network/interfaces.d/lan6; reload; intact; kept /leg/$form
  cat /run/lines >> $NEW; stops none "zz-proxcloud-tenant-leg is not one leg .*\"address $V6\""; stops undo "is not as the command wrote it"; sed -i '8,$d' $NEW; bash /leg/undo; gone; reload; ip route del 198.51.100.0/24 2>/dev/null || true
done
# one line each, and it is the one that the message names
while IFS= read -r line; do { cat /leg/production; echo "    $line"; } > $OLD; stops none "Not a part of it: \"$(printf '%s' "$line" | sed 's/[][\\.*^$]/\\&/g')\"\\."; done <<'X'
mtu 1400
netmask 255.255.255.0
address 192.168.140.3/32
bridge-ports vmbr0.140 eth7
iface lo
iface plat140 inet6 static
auto vten1
source /etc/network/more/*
post-down ip addr del 192.168.140.2/32 dev plat140
post-up ip rule add pref 1402 from 192.0.2.4 lookup 99
post-up ip rule list pref 1400 | grep -q . || touch /run/x
post-up ip route replace 192.168.140.0/24 dev plat140 src 192.168.140.2 table 140 & touch /run/x
post-up iptables -t nat -I POSTROUTING 1 -s 10.100.0.0/16 -d 192.168.140.0/24 -o plat140 -j MASQUERADE
post-up true \
X
# and what a careful hand adds to the leg itself is understood
{ printf '# mine\n\nauto plat140\n'; sed 's/^iface plat140/& inet manual/; s/    /\t/; s/-t nat/-w -t nat/g; s/table 140$/& 2>\/dev\/null || true/' /leg/production; } > $OLD; reload; leg none; intact`},

		// With arp_ignore 2 the kernel answers for an address only to a sender in the address's own subnet: a leg with a /24
		// works and the same leg as a /32 does not. The first loop is the proof of that, on a leg that is in place.
		{"arp_ignore", `boot; guests; leg 2; for n in 0 1 3 2 8; do
  sysctl -qw net.ipv4.conf.plat140.arp_ignore=$n; a=no; if ip netns exec plat arping -q -f -w 2 -I eth0 $LEG; then a=yes; fi
  case $n in 0|1|3) eq "answers with $n" $a yes; leg none; intact;; *) eq "answers with $n" $a no; stops none "arp_ignore is $n on plat140 .*net.ipv4.conf.plat140.arp_ignore";; esac
done; sysctl -qw net.ipv4.conf.plat140.arp_ignore=0; bash /leg/undo; hand
for which in all plat140; do sysctl -qw net.ipv4.conf.$which.arp_ignore=2; stops none "arp_ignore is 2 on plat140 .*net.ipv4.conf.all.arp_ignore"
  eq "the setting" "$(sysctl -n net.ipv4.conf.$which.arp_ignore)" 2; ip netns exec plat arping -q -f -w 2 -I eth0 $LEG; sysctl -qw net.ipv4.conf.$which.arp_ignore=1; done
leg none; intact; kill $SERVER`},

		// An address on the bridge is the leg when a rule or a leg file says so, or when the operator does.
		{"a lone address of something else", `boot; ip addr add 172.20.0.5/32 dev plat140; stops none "nothing says that it is a leg"; stops 2 "has the address 172.20.0.5, not $LEG"
ip addr flush dev plat140; ip addr add $LEG/32 dev plat140; stops none "nothing says that it is a leg"; leg 2; intact`},

		// A leg in another file than pc-tenant-leg: its lines would go on beside the command's.
		{"a leg in a file of another name", `boot; cp /leg/docs /etc/network/interfaces.d/my-leg; reload
stops none "is written in another file too: \"/etc/network/interfaces.d/my-leg: post-up ip addr replace $LEG/24 dev plat140 noprefixroute\" \""; mv /etc/network/interfaces.d/my-leg /root/my-leg.$$; leg none; intact; pve pass
# in whatever words, and a part of a leg too. ifupdown2 takes any spaces
for change in 's/ lookup 140/  lookup 140/' 's/ lookup 140/\ttable\t140/' 's/ lookup 140/ table legs/; s/pref/priority/' 's/ip addr/ip  addr/; /rule/d'; do
  sed "$change" /leg/docs > /etc/network/interfaces.d/my-leg; stops none "is written in another file too: \"/etc/network/interfaces.d/my-leg: "
done; bash /leg/undo
while IFS= read -r line; do printf 'iface plat140\n    %s\n' "$line" > /etc/network/interfaces.d/my-leg; stops 2 "is written in another file too: \"/etc/network/interfaces.d/my-leg: $line\"\\."; done <<'X'
post-up ip rule add from 10.100.0.0/16  to 192.168.140.0/24 table legs
post-up ip rule add to 192.168.140.0/24 iif vten1 from 10.100.0.0/16 table legs
post-up ip  rule  del  pref  1400
post-up ip rule add from 192.0.2.4 lookup 99 priority 1401
post-up ip route flush table  140
address  192.168.140.2/24
X
printf '# lookup 140\n  # address 192.168.140.2/32\niface plat140\n    mtu 1400\n    address 192.168.140.21/32\n    post-up ip route replace 198.51.100.0/24 dev vmbr0 table 1400\n' > /etc/network/interfaces.d/my-leg; leg 2; bash /leg/undo; gone`},

		// The node's own way to the platform network, over another router, is no leg: it stays, and so does the leg beside it.
		{"a rule of the node itself in another file", `boot; O=/etc/network/interfaces.d/own; printf 'iface vmbr0\n    post-up ip rule list pref 800 | grep -q . || ip rule add pref 800 from 10.0.0.10 to 192.168.140.0/24 lookup 100\n    #post-up nft x\n' > $O; reload
own() { eq "the node's rule" "$(ip rule show pref 800 | sed 's/.*from/from/; s/ *$//')" "from 10.0.0.10 to 192.168.140.0/24 lookup 100"; eq files "$(ls /etc/network/interfaces.d | xargs)" "own sdn zz-proxcloud-tenant-leg"; }
sed -i 's/#post-up.*/post-up true set 1400 rule 1401/' $O; hand; leg none; own; reload; own; leg none; own; eq address "$(have)" $LEG/32; bash /leg/undo; eq rules "$(ip rule | grep -c '^800:')" 1`},

		// The hook of another interface puts a wider SNAT rule first at every reload. The leg's must come before it again, or
		// the platform sees an address that it has no way back to. The first lines prove that on the form of the docs.
		{"a wider SNAT rule that every reload puts first", `boot; guests; OLD=/etc/network/interfaces.d/pc-tenant-leg; first() { iptables -t nat -S POSTROUTING 1; }
W="-s 10.100.0.0/16 -j SNAT --to-source 10.0.0.10"; printf 'iface vmbr0\n    post-up iptables -t nat -D POSTROUTING %s 2>/dev/null; iptables -t nat -I POSTROUTING 1 %s\n' "$W" "$W" > /etc/network/interfaces.d/wide
cp /leg/docs $OLD; reload; reload; eq "first rule" "$(first)" "-A POSTROUTING $W"; traffic true; eq "connections with the wider rule first" "$OPENED" 0; ip neigh flush dev plat140 # the kernel asked for the machine with the wrong source, and asks again only after a second
for i in 1 2 3; do
  if [ $i = 1 ]; then leg none; else reload; fi; eq "first rule, try $i" "$(first)" "-A POSTROUTING -s 10.100.0.0/16 -d 192.168.140.0/24 -o plat140 -j SNAT --to-source $LEG"
  eq "copies" "$(snat)" 1; traffic true; eq "failed connections, try $i" "$FAILED" 0; [ "$OPENED" -ge 20 ]
done; bash /leg/undo; gone; eq "first rule" "$(first)" "-A POSTROUTING $W"; kill $SERVER`},

		// The leg's rule comes first, so an exception of the node for some tenant traffic on this bridge would end: the command stops.
		// A rule for another interface, one for a chain of its own and a wide one do not count.
		{"a NAT rule of the node for tenant traffic on the bridge", `boot; nat() { iptables -w -t nat "$1" POSTROUTING $R; }; for with in 2 none; do
  if [ $with = none ]; then cp /leg/docs /etc/network/interfaces.d/pc-tenant-leg; reload; fi
  for R in "-s 10.100.1.0/24 -d 192.168.140.101/32 -o plat140 -j ACCEPT" "-s 10.100.1.0/24 -j RETURN" "-s 10.100.1.0/24 ! -o vmbr0 -j ACCEPT" "-s 10.100.0.0/16 -o plat+ -j ACCEPT" "-s 10.100.1.0/24 -d 192.168.140.0/24 -j SNAT --to-source 10.0.0.10"; do
    nat -I; stops $with "NAT rules of its own .*\"-A POSTROUTING ${R%%/*}"; nat -D
  done
done; iptables -w -t nat -N own; for R in "-s 10.100.0.0/16 -o vmbr0 -j ACCEPT" "-j own" "-s 172.17.0.0/16 ! -o docker0 -j MASQUERADE" "-s 10.100.0.0/16 -j MASQUERADE --random-fully"; do nat -A; done; leg none; intact; reload; intact`},

		// A read that failed is not an empty one: the route of something else that came while the command waited stays.
		{"the command stops when it cannot read the routes or the NAT rules", `boot
printf '#!/bin/sh\n[ "$*" != "-N -4 -o route show table all" ] || { echo refused >&2; exit 2; }\nexec /run/ip "$@"\n' > /run/noread; cp "$(type -P ip)" /run/ip; chmod +x /run/noread
ip route add 192.168.140.0/24 via 10.0.0.1 dev vmbr0 table 140; mount --bind /run/noread "$(type -P ip)"; stops 2 "the routes of this node could not be read"; umount "$(type -P ip)"
eq "the route" "$(ip route show table 140 | awk '{print $3}')" 10.0.0.1; stops 2 "routing table 140 is used by something else: 192.168.140.0/24 via 10.0.0.1"; ip route flush table 140
mkdir /run/bin; printf '#!/bin/sh\n[ "$*" != "-w -t nat -S POSTROUTING" ] || { echo refused >&2; exit 4; }\nexec %s "$@"\n' "$(type -P iptables)" > /run/bin/iptables; chmod +x /run/bin/iptables; P=$PATH; PATH=/run/bin:$PATH; stops 2 "the NAT rules of this node could not be read"; PATH=$P; leg 2; intact`},

		// A file that inserts its rule without a look adds a copy at every reload. One that stays would go on translating.
		{"the undo removes every copy of the SNAT rule", `boot; sed 's/iptables -t nat -C.*|| //' /leg/production > /etc/network/interfaces.d/pc-tenant-leg; for i in 1 2 3; do reload; done
[ "$(snat)" -ge 3 ]; leg none; bash /leg/undo; gone; reload; gone`},

		// One read of the rules that fails after the first copy: what is left is said, and the command it names ends it.
		{"the undo that cannot read the NAT rules", `boot; leg 2; for i in 1 2; do iptables -t nat -A POSTROUTING -s 10.100.0.0/16 -d 192.168.140.0/24 -o plat140 -j SNAT --to-source $LEG; done
I=$(type -P iptables); mkdir /run/bin; printf '#!/bin/sh\ncase " $* " in *" -S "*) echo refused >&2; exit 4;; esac\nexec %s "$@"\n' "$I" > /run/bin/iptables; chmod +x /run/bin/iptables
if PATH=/run/bin:$PATH bash /leg/undo > /run/out 2>&1; then echo "the undo did not say so"; exit 1; fi; grep -q "^NOT COMPLETE: " /run/out; eq "copies left" "$(snat)" 2
C=$(grep '^  iptables' /run/out); while bash -c "$C" 2>/dev/null; do :; done; gone`},

		// A rule sends its traffic over the leg as soon as table 140 has a route, also when the table was empty before.
		{"a rule of something else that uses table 140", `boot; for r in "pref 800 from 10.0.0.10" "pref 2000 iif vten1" "pref 1300 from 10.100.0.0/16 to 192.168.140.0/24"; do
  ip rule add $r lookup 140; p=${r#pref }; stops 2 "routing table 140 .*: ${p%% *}: from .* lookup 140"; hand; stops none "routing table 140 "; ip rule del $r lookup 140; leg none; intact; bash /leg/undo; gone
done`},

		// The command sets up the leg. A rule before the leg's can send tenants elsewhere, so it does not say that they arrive.
		{"another rule comes first", `boot; guests; ip route add default via 10.0.0.1 dev vmbr0 table 100; ip rule add pref 1000 from 10.100.0.0/16 lookup 100; leg 2; intact
eq "the way of a tenant" "$(ip route get 192.168.140.101 from 10.100.1.5 iif vten1 | grep -c plat140 || true)" 0; grep -q "now test the path from a tenant.*a priority below 1400" /run/out
if grep -q "platform now sees" /run/out; then echo "nobody looked at the way of a tenant"; exit 1; fi; kill $SERVER`},

		{"a root shell with aliases, and a named table", `boot; mkdir -p /run/iproute2/rt_tables.d; echo '140 legs' > /run/iproute2/rt_tables.d/x.conf
hand
paste() { # <file of /leg>: in an interactive shell, with table 140 named
  { echo "alias ip='ip -c' grep='grep --color=always'"; cat "/leg/$1"; echo exit; } > /run/paste
  mount --bind /run/iproute2 /etc/iproute2; ip rule | grep 'lookup legs' > /dev/null; bash --norc -i < /run/paste > /run/out 2>&1 || true; umount /etc/iproute2
}
paste none; intact; ip rule add pref 1400 fwmark 7 from 10.100.0.0/16 to 192.168.140.0/24 lookup 140
paste undo; grep 'STOP: a rule of priority' /run/out > /dev/null; ip rule del pref 1400 fwmark 7; intact; paste undo; gone`},

		{"two at once", `boot; hand; leg none & a=$!; (bash /leg/none > /run/second 2>&1) & b=$!; wait $a; wait $b; intact; eq "left behind" "$(ls -A /etc/network | grep -c '^\.proxcloud' || true)" 0`},
		// Two first runs with different addresses: the second finds the leg of the first.
		{"two new legs at once", `boot; for i in 1 2 3; do
  (bash /leg/2 > /run/first 2>&1) & a=$!; sleep .35; if leg 9; then echo "the second run did not stop"; exit 1; fi; wait $a
  grep -q "has the address $LEG, not 192.168.140.9" /run/out; intact; bash /leg/undo; gone
done`},

		// Somebody else's address that comes while the command probes, or waits for a reload to end, is not removed.
		{"an address that comes while the command runs", `boot; guests
(bash /leg/2 > /run/out 2>&1) & a=$!; sleep .5; ip addr add 192.168.140.3/32 dev plat140; if wait $a; then echo "it did not stop"; exit 1; fi
grep -q 'STOP: plat140 has the address 192.168.140.3, not' /run/out; eq address "$(have)" 192.168.140.3/32; eq rules "$(rules)" 0; ip addr flush dev plat140
hand; exec 7>>/run/network/.lock; flock 7; (bash /leg/none > /run/out 2>&1) 7>&- & a=$!; sleep .7; ip addr add 192.168.140.3/32 dev plat140; exec 7>&-
if wait $a; then echo "it did not stop"; exit 1; fi; grep -q 'STOP: plat140 has more than one address' /run/out
eq address "$(have)" "$LEG/24 192.168.140.3/32"; eq files "$(ls /etc/network/interfaces.d)" sdn; ip addr del 192.168.140.3/32 dev plat140
sysctl -qw net.ipv4.conf.all.promote_secondaries=0 net.ipv4.conf.plat140.promote_secondaries=0 # the kernel deletes .3 with the old form of the leg
cp "$(type -P ip)" /run/ip; printf '#!/bin/sh\ncase "$*" in "addr add "*) /run/ip addr add 192.168.140.3/24 dev plat140 noprefixroute;; esac\nexec /run/ip "$@"\n' > /run/both; chmod +x /run/both
mount --bind /run/both "$(type -P ip)"; if leg none; then echo "the command did not fail"; exit 1; fi; umount "$(type -P ip)"
grep -q 'NOT IN PLACE: the address' /run/out; eq address "$(have)" "$LEG/24 $LEG/32 192.168.140.3/24"; eq rules "$(rules)" 2; eq SNAT "$(snat)" 1; kill $SERVER`},

		// While the command waits for a reload: another machine takes the address, or an undo ends and somebody adds the
		// same address for a purpose of his own. What was read and probed before the wait counts for nothing.
		{"what changes while the command waits", `boot; guests; exec 7>>/run/network/.lock
flock 7; (bash /leg/9 > /run/out 2>&1) 7>&- & a=$!; blocked; ip -n plat addr add 192.168.140.9/24 dev eth0; flock -u 7
if wait $a; then echo "it did not stop"; exit 1; fi; grep -q 'STOP: 192.168.140.9 is in use' /run/out; gone; kill $SERVER
for late in "" "ip addr add $LEG/24 dev plat140 noprefixroute"; do
  leg 2; flock 7; (bash /leg/none > /run/out 2>&1) 7>&- & a=$!; blocked; grep -v flock /leg/undo | bash; $late; flock -u 7
  if wait $a; then echo "it did not stop"; exit 1; fi; grep -q "^STOP: .*${late:+nothing says that it is a leg}" /run/out
  eq address "$(have)" "${late:+$LEG/24}"; eq rules "$(rules)" 0; eq files "$(ls /etc/network/interfaces.d)" sdn
done`},

		// The leg's own parts are added and nothing else is configured anew.
		{"what others added to the bridge and its port", `boot; ip addr add 192.168.140.1/24 dev vmbr0.140; ip -6 addr add 2001:db8:9::1/64 dev plat140 nodad
others() { ip -4 -o addr show dev vmbr0.140; ip -4 route; ip -6 -o addr show dev plat140 scope global; ip -6 route show dev plat140; ip link show plat140; }
others > /run/others; leg 9; others | diff /run/others -; eq address "$(have)" 192.168.140.9/32; bash /leg/undo; others | diff /run/others -
hand; leg none; others | diff /run/others -; intact`},

		{"stops", `stops 2 "no bridge plat140"; boot
stops none "no leg yet: enter a free address of 192.168.140.0/24"
stops vmbr0 "only when it leaves on vmbr0 with no router between is one SNAT rule"
printf 'auto vmbr1\niface vmbr1 inet static\n\taddress 192.168.141.1/24\n\tbridge-ports none\n\tbridge-stp off\n\tbridge-fd 0\n' > /etc/network/interfaces.d/lan; reload
stops vmbr1 "one SNAT rule"
# another route over the bridge does not say that tenants reach the platform over it
for r in 198.51.100.0/24 "192.168.140.0/24 via 192.0.2.1 onlink" "192.168.140.0/24 scope link"; do ip route add $r dev plat140; stops none "a route over plat140: ${r%% *}"; if grep -e SNAT -e "connected address" /run/out; then exit 1; fi; ip route del $r dev plat140; done
for n in 24 25; do ip addr add $LEG/$n dev plat140; stops none 'has a connected address there .*"SNAT only".*without noprefixroute'; ip addr flush dev plat140; done
hand; ip addr flush dev plat140; ip addr add $LEG/32 dev plat140 valid_lft 600 preferred_lft 600; stops none "an address that expires (valid_lft): $LEG/32"; ip addr flush dev plat140
ip rule del pref 1400; ip rule del pref 1401; iptables -t nat -D POSTROUTING 1; ip route flush table 140
ip addr add $LEG/32 dev plat140; ip addr add 192.168.140.3/32 dev plat140; stops none "more than one address"; ip addr flush dev plat140
ip netns add other; ip link add veth102i0 type veth peer name eth0 netns other; ip link set veth102i0 master plat140 up
ip -n other addr add 192.168.140.7/24 dev eth0; ip -n other link set eth0 up; sleep 1; stops 7 "192.168.140.7 is in use"
# the address of a lost leg was given away in the meantime: neither the empty address nor the typed one takes it back
hand; reload; ip -n other addr add $LEG/24 dev eth0; stops none "$LEG is in use"; stops 2 "$LEG is in use"
ip -n other addr del $LEG/24 dev eth0; leg none; eq address "$(have)" $LEG/32; bash /leg/undo
ip rule add pref 1400 from 192.0.2.4 lookup 99; stops 2 "rule priorities"; ip rule del pref 1400
ip route add 198.51.100.0/24 dev plat140 table 140; stops 2 "routing table 140"; ip route flush table 140
# the same rule but for the table, the same route but for its source
ip rule add pref 1401 from $LEG to 192.168.140.0/24 lookup 1400; stops none "no leg yet"; stops 2 "rule priorities"; ip rule del pref 1401
for src in "" "src 10.0.0.10"; do ip route add 192.168.140.0/24 dev plat140 $src table 140; stops 2 "routing table 140"; ip route flush table 140; done
# the leg's address elsewhere on this node, also for a leg that was lost
ip addr add $LEG/32 dev lo; stops 2 "this node has $LEG on lo"; hand; ip addr del $LEG/24 dev plat140; stops none "this node has $LEG on lo"
ip addr del $LEG/32 dev lo; ip rule del pref 1400; ip rule del pref 1401; iptables -t nat -D POSTROUTING 1; ip route flush table 140
printf "iface lo\n\taddress $LEG/32\n" > /etc/network/interfaces.d/own; stops 2 "is written in another file too: \"/etc/network/interfaces.d/own: "; rm /etc/network/interfaces.d/own
# a leg file for a bridge or a network of the past, one that names no address, and evidence that does not agree
OLD=/etc/network/interfaces.d/pc-tenant-leg
for change in s/plat140/plat150/ s/192.168.140/192.168.150/g /1401/d; do sed "$change" /leg/docs > $OLD; stops none "pc-tenant-leg is not one leg on plat140"; stops 2 "is not one leg"; done
printf "    address $LEG/32\n" > $OLD; stops none "is not one leg"; printf "iface plat140\n    address $LEG/32\n" > $OLD; stops none "is not one leg"
sed 1d /leg/production > $OLD; stops none "is not one leg"; sed "s,addr replace $LEG,addr replace 192.168.140.9," /leg/docs > $OLD; stops none "is not one leg"
sed 's/-o plat140/-o plat150/' /leg/docs > $OLD; stops none "is not one leg"
for n in 192.168.140.0/25 10.100.0.0/17; do sed "s,${n%/*}/[0-9]*,$n,g" /leg/docs > $OLD; stops none "is not one leg"; done
sed 's/192.168.140.2/172.20.0.5/g' /leg/production > $OLD; stops none "172.20.0.5 is not a host address"; stops 2 "has the address 172.20.0.5, not"
for a in 0 255; do sed "s/192.168.140.2/192.168.140.$a/g" /leg/production > $OLD; stops none "192.168.140.$a is not a host address"; done
cp /leg/production $OLD; ip rule add pref 1401 from 192.168.140.4 to 192.168.140.0/24 lookup 140; stops none "more than one address"; ip rule del pref 1401
ip addr add 192.168.140.4/32 dev plat140; stops none "but the leg file or the rule 1401 names $LEG"; ip addr flush dev plat140; rm $OLD
sed -i 's,^source.*,source /etc/network/interfaces.d/sdn,' /etc/network/interfaces; stops 2 "does not have the line"
sed -i 's,^source.*,&\nsource /etc/network/interfaces.d/*.conf,' /etc/network/interfaces; stops 2 "does not have the line"
sed -i '$d' /etc/network/interfaces
sed -i 's,^source.*,source /etc/network/interfaces.d/*,' /etc/network/interfaces
leg 2; stops 9 "has the address 192.168.140.2, not 192.168.140.9"; bash /leg/undo
mount --bind /bin/false "$(type -P arping)"; stops 2 "iputils-arping"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, r, err := node.Exec(ctx, []string{"unshare", "-nm", "bash", "-c", ". /leg/lib; kernel; files\n" + tc.run}, tcexec.Multiplexed())
			if err != nil {
				t.Fatal(err)
			}
			if out, _ := io.ReadAll(r); code != 0 {
				t.Fatalf("exit %d\n%s", code, out)
			}
		})
	}
}
