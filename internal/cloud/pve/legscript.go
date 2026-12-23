package pve

import (
	"fmt"
	"net/netip"
	"regexp"
)

// LegScript is the node leg command: the script an operator runs as root on a node that translates tenant traffic, so
// that the traffic to the platform network leaves the node on the platform bridge itself (docs/managed-services.md,
// "The path from tenants to the platform"). The leg is an address of the node on that bridge. It is written as
// `address <leg>/32` in a file of /etc/network/interfaces.d, because every network reload, and so every SDN apply,
// takes an address that is in no file off the bridge again and closes the path of every tenant cluster and database
// (#1167). The /32 puts nothing into the main routing table; table 140 and the rules 1400 and 1401 carry the tenants.
//
// The zero leg keeps the leg the node has. Run again it changes nothing; over a leg made by hand, or by the file
// pc-tenant-leg, it keeps the address and at no moment takes the address, the route or a rule away. bridge is an SDN
// vnet and the rest are typed, so the script holds no free text.
func LegScript(bridge string, network, pool netip.Prefix, leg netip.Addr) (string, error) {
	if !legBridge.MatchString(bridge) {
		return "", fmt.Errorf("bridge must be an SDN vnet: a letter, then letters and digits, at most 8")
	}
	if !network.Addr().Is4() || !pool.Addr().Is4() || (leg.IsValid() && !leg.Is4()) {
		return "", fmt.Errorf("the platform network, the tenant pool and the leg must be IPv4")
	}
	addr := ""
	if leg.IsValid() {
		addr = leg.String()
	}
	return fmt.Sprintf(`# ProxCloud: the leg of this node on the platform network, for the traffic of tenants.
# Paste into a root shell on the node. Safe to run again.
bash -c "$(cat <<'NODE_LEG'
set -eu
PC_BR='%s'; PC_NET='%s'; PC_POOL='%s'; PC_ASKED='%s'
`, bridge, network.Masked(), pool.Masked(), addr) + legScriptBody, nil
}

var legBridge = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,7}$`)

// Spaces and no tabs: a pasted tab can start the shell's completion. No `!`: an interactive shell expands it. In a bash
// of its own, because an alias of the root shell (ip='ip -c') changes what the script reads. No ifup: it configures the
// bridge and the port under it anew, and so takes away what others added there. The script adds the leg's own parts.
const legScriptBody = `PC_F=/etc/network/interfaces.d/zz-proxcloud-tenant-leg # beside the file "sdn", which every SDN apply writes anew
PC_OLD=/etc/network/interfaces.d/pc-tenant-leg # a file written by hand, from the docs before v0.17
stop() { echo "STOP: $*. Nothing was changed."; exit 1; }
fail() { echo "NOT IN PLACE: $1. Tenants may be cut off: run this command again"; exit 1; }
have() { ip -4 -o addr show dev "$PC_BR" | awk '{print $4}'; }
bare() { sed 's,/.*,,' | sort -u; }
rule() { ip -N rule show pref "$1" | sed 's/^[0-9]*:[[:space:]]*//; s/[[:space:]]*$//'; }
num() { local IFS=.; set -- $1; echo $(((10#$1 << 24) + (10#$2 << 16) + (10#$3 << 8) + 10#$4)); }
host() { local n=$(($(num "$1") - $(num "${2%/*}"))); [ $n -gt 0 ] && [ $n -lt $(((1 << (32 - ${2#*/})) - 1)) ]; }
# all that must hold before a change, from what the node says now. PC_WAS: the addresses of the bridge; PC_HAS: the leg this node has or had
look() {
  local says f a c d x
  [ -d "/sys/class/net/$PC_BR/bridge" ] || stop "this node has no bridge $PC_BR"
  a=$(cat /proc/sys/net/ipv4/conf/all/arp_ignore "/proc/sys/net/ipv4/conf/$PC_BR/arp_ignore"); a=$(echo "$a" | sort -n | tail -n 1)
  # with 2 the kernel answers only a sender of the address's own subnet, and a /32 has none; with 8 it answers nobody
  [[ $a == [013] ]] || stop "arp_ignore is $a on $PC_BR (the larger of net.ipv4.conf.all.arp_ignore and net.ipv4.conf.$PC_BR.arp_ignore), so this node would not answer for the leg, which is a /32, and tenants would be cut off. This command does not change the setting: set both to 0 or 1 if your site allows it, then run this again"
  grep -Eq '^[[:space:]]*source[[:space:]]+/etc/network/interfaces\.d/\*[[:space:]]*$' /etc/network/interfaces || stop "/etc/network/interfaces does not have the line: source /etc/network/interfaces.d/*"
  a=$(ip -4 route show table main dev "$PC_BR"); c=$(ip -4 route show table main proto kernel dev "$PC_BR")
  [ -z "$c" ] || stop "the main routing table uses $PC_BR: this node has a connected address there and gets no leg. If tenants do not reach the platform, look up the route of their traffic first (docs/managed-services.md, \"SNAT only\"): only when it leaves on $PC_BR with no router between is one SNAT rule what is missing. (A leg added without noprefixroute looks the same: remove its route, then run this again)"
  [ -z "$a" ] || stop "the main routing table has a route over $PC_BR: $(echo $a). This command is made for a bridge without one. If nothing needs that route, remove it and run this again"
  a=$(ip -4 -o addr show dev "$PC_BR" dynamic | awk '{print $4}')
  [ -z "$a" ] || stop "$PC_BR has an address that expires (valid_lft): $(echo $a). A leg must stay: make the address permanent, then run this again"
  PC_WAS=$(have); PC_HAS=$(echo "$PC_WAS" | bare)
  [ "$(echo "$PC_HAS" | grep -c .)" -le 1 ] || stop "$PC_BR has more than one address: $(echo $PC_HAS)"
  # what says that an address is a leg: a leg file, or the rule of a leg made by hand, which stays when a reload takes the address away
  says=$(rule 1401 | sed -nE "s,^from ([0-9.]+) to $PC_NET lookup 140$,\1,p")
  for f in "$PC_F" "$PC_OLD"; do
    [ -e "$f" ] || continue
    # this command replaces the whole file, so every line in it (d) must be one that it knows as a part of the one leg (a) that the rule 1401 names. x: the others
    d=$(sed -E 's/[[:space:]]+/ /g; s/^ //; s/ $//; /^(#|$)/d' "$f")
    a=$(echo "$d" | sed -nE "s,^post-up .*ip rule add pref 1401 from ([0-9.]+)(/32)? to $PC_NET lookup 140( .*)?$,\1,p" | sort -u | paste -sd ' ' -)
    c="ip addr (add|replace) $a/(32|${PC_NET#*/}) dev $PC_BR( noprefixroute)?|ip route (add|replace) $PC_NET dev $PC_BR( scope link)? src $a table 140"
    c="$c|ip rule (del|list) pref 140[01]|ip rule add pref 1400 from $PC_POOL to $PC_NET lookup 140|ip rule add pref 1401 from $a(/32)? to $PC_NET lookup 140"
    x="-s $PC_POOL -d $PC_NET -o $PC_BR -j SNAT --to-source $a"
    c="($c|iptables( -w)? -t nat -[CIA] POSTROUTING( 1)? $x|grep -q [.]|true)( 2>/dev/null)?"
    c="($c|[{] echo '[*]nat'; echo '-D POSTROUTING $x'; echo '-I POSTROUTING 1 $x'; echo COMMIT; [}] [|] iptables-restore -w -n)"
    x=$(echo "$d" | grep -vxE "auto $PC_BR|iface $PC_BR( inet (manual|static))?|address $a(/32)?|post-up $c( ?(;|&&|[|][|]?) ?$c)*" || true)
    [ -n "$a" ] && [ -z "$x" ] && echo "$d" | grep -q '^iface ' && echo "$d" | grep -qE '^(address|post-up ip addr) ' ||
      stop "$f is not one leg on $PC_BR for $PC_POOL to $PC_NET${x:+. Not a part of it: $(echo "$x" | sed 's/.*/"&"/' | paste -sd ' ' -)}. This command replaces the file. If those lines are something else, move them to a file of another name there, below a line \"iface $PC_BR\" of their own: without that line every reload fails and drops them. If they are the leg in other words, or if the file is not for this platform, move the whole file out of /etc/network/interfaces.d. Then reload nothing and run this again"
    says="$says $a"
  done
  says=$(echo $says | xargs -n 1 | sort -u)
  [ "$(echo "$says" | grep -c .)" -le 1 ] || stop "the leg files and the rule 1401 name more than one address: $(echo $says)"
  [ -n "$PC_ASKED$says" ] || [ -z "$PC_HAS" ] || stop "$PC_BR has the address $PC_HAS and nothing says that it is a leg: enter it as the address if it is"
  PC_HAS=${PC_HAS:-$says}
  [ -z "$says" ] || [ "$says" = "$PC_HAS" ] || stop "$PC_BR has the address $PC_HAS, but the leg file or the rule 1401 names $says"
  # kept, whatever it is: tenants' databases may name it
  PC_LEG=${PC_ASKED:-$PC_HAS}
  [ -n "$PC_LEG" ] || stop "this node has no leg yet: enter a free address of $PC_NET"
  [ -z "$PC_HAS" ] || [ "$PC_HAS" = "$PC_LEG" ] || stop "$PC_BR has the address $PC_HAS, not $PC_LEG"
  host "$PC_LEG" "$PC_NET" || stop "$PC_LEG is not a host address of $PC_NET"
  a=$(ip -4 -o addr show to "$PC_LEG" | awk '{print $2}' | grep -vxF "$PC_BR" || true)
  [ -z "$a" ] || stop "this node has $PC_LEG on $(echo $a) already"
  # an active line of another file that is a part of a leg, however it is spaced: the leg's address, a rule from the tenants to this network,
  # table 140, the priorities 1400 and 1401. A rule of the node itself to this network is none
  c="[[:space:]]+"; a="$PC_LEG|from$c$PC_POOL$c(.*$c)?to$c$PC_NET|to$c$PC_NET$c(.*$c)?from$c$PC_POOL|(lookup|table)${c}140|(pref[a-z]*|prio[a-z]*|order)${c}140[01]"
  a=$(grep -HsE "^[[:space:]]*[^#[:space:]](.*[^0-9.])?($a)([^0-9.]|$)" /etc/network/interfaces /etc/network/interfaces.d/* | grep -v -e "^$PC_F:" -e "^$PC_OLD:" -e 'ip -6 ' | sed -E 's/:[[:space:]]*/: /; s/.*/"&"/' | paste -sd ' ' -)
  [ -z "$a" ] || stop "a leg, or a part of one, is written in another file too: $a. If these lines are the leg, take them out of the file (or move the file out of /etc/network/interfaces.d when it holds nothing else), reload nothing, and run this again. If this node needs one of them for something else, keep it: this command works only when that line uses another address, table and priority"
  PC_R0="from $PC_POOL to $PC_NET lookup 140"; PC_R1="from $PC_LEG to $PC_NET lookup 140"
  # also a rule that finds nothing in table 140 today: it would find the leg's route
  a=$(ip -4 -N rule show); a=$(echo "$a" | sed -E 's/[[:space:]]+/ /g; s/ $//' | grep -E '^140[01]:| lookup 140( |$)' | grep -vxF -e "1400: $PC_R0" -e "1401: $PC_R1" || true)
  [ -z "$a" ] || stop "the rule priorities 1400 and 1401 or the routing table 140 are used by something else (ip rule): $(echo $a)"
  # of all tables: a read of table 140 alone fails for a table without a route as it does for one that cannot be read
  a=$(ip -N -4 -o route show table all) || stop "the routes of this node could not be read"
  a=$(echo "$a" | sed 's/$/ /' | grep ' table 140 ' | grep -vxE "$PC_NET dev $PC_BR table 140( proto [0-9]+)?( scope 253)? src $PC_LEG( linkdown)? *" || true)
  [ -z "$a" ] || stop "the routing table 140 is used by something else: $(echo $a)"
  # the leg's SNAT rule goes before every other rule. Before a wider one that is right. A rule that spares some tenant traffic on this bridge
  # from NAT, or gives it another source, would end. x: the rules for another interface (041 is the exclamation mark), and those that end nothing, left out
  PC_SNAT="-s $PC_POOL -d $PC_NET -o $PC_BR -j SNAT --to-source $PC_LEG"
  a=$(iptables -w -t nat -S POSTROUTING) || stop "the NAT rules of this node could not be read"
  x='$1 == "-A" { for (i = 4; i < NF; i++) if ($i == "-o") { o = $(i + 1); if ($(i - 1) == "\041" || o == br || o ~ /[+]$/) continue; next } print }'
  a=$(echo "$a" | awk -v br="$PC_BR" "$x" | grep -E ' -j (ACCEPT|RETURN|SNAT|MASQUERADE|NETMAP)( |$)' | grep -vxF -e "-A POSTROUTING $PC_SNAT" |
    grep -vxE -e "-A POSTROUTING( -s [0-9./]+)?([^-]* -o [^ ]+)? -j (MASQUERADE|SNAT --to-source [0-9.]+)( --random(-fully)?)?" | sed 's/.*/"&"/' | paste -sd ' ' - || true)
  [ -z "$a" ] || stop "this node has NAT rules of its own that can match tenant traffic on $PC_BR, and the leg's rule would come before them at every network reload: $a. If nothing needs them, delete them where they are written and run this again. If this node needs them, this command is not made for it"
}
free() { # whenever the bridge has no address: that of a leg which comes back was free for anybody, and so it was during a wait
  [ -z "$PC_WAS" ] || return 0
  arping -V 2>&1 | grep -q iputils || stop "the package iputils-arping is needed to see whether $PC_LEG is free"
  arping -q -D "$@" -I "$PC_BR" "$PC_LEG" || stop "$PC_LEG is in use on $PC_BR"
}
umask 022
look; free -c 2 -w 3
# the lock of ifupdown2, to the end: a reload that runs already would take the address away again, and neither a reload nor
# another run of this command may start before the leg is whole. What was read before the wait is read again
exec 9>>/run/network/.lock
flock -w 120 9 || stop "a network reload, or another run of this command, has not ended"
look; free -c 1 -w 1
PC_ROUTE="$PC_NET dev $PC_BR( proto [a-z]+)?( scope link)? src $PC_LEG( linkdown)?[[:space:]]*"
# the SNAT rule goes to the first place at every reload, in one step: the hook of another interface may have put a wider
# rule before it. No backslash in the file: ifupdown2 makes a space of it
cat > /etc/network/.proxcloud-tenant-leg.new <<LEG
# Written by the ProxCloud node leg command. The address is a /32 of its own stanza: a reload keeps it.
iface $PC_BR
    address $PC_LEG/32
    post-up ip route replace $PC_NET dev $PC_BR src $PC_LEG table 140
    post-up ip rule add pref 1400 $PC_R0 2>/dev/null || true
    post-up ip rule add pref 1401 $PC_R1 2>/dev/null || true
    post-up iptables -w -t nat -C POSTROUTING $PC_SNAT 2>/dev/null && { echo '*nat'; echo '-D POSTROUTING $PC_SNAT'; echo '-I POSTROUTING 1 $PC_SNAT'; echo COMMIT; } | iptables-restore -w -n || iptables -w -t nat -I POSTROUTING 1 $PC_SNAT
LEG
mv /etc/network/.proxcloud-tenant-leg.new "$PC_F"
# only now: one of the two files is there at every moment. The old one is kept, where no reload reads it
if [ -e "$PC_OLD" ]; then mv --backup=numbered "$PC_OLD" /etc/network/pc-tenant-leg.replaced; fi
# a leg made by hand: the same address as a /32 first, then its old form goes, so the address and its route never go away.
# Not while another address is there: the kernel can delete it with the old form, as a secondary of the same network
echo "$PC_WAS" | grep -qxF "$PC_LEG/32" || ip addr add "$PC_LEG/32" dev "$PC_BR" || fail "the address"
if [ "$(have | bare)" = "$PC_LEG" ]; then for a in $PC_WAS; do [ "$a" = "$PC_LEG/32" ] || ip addr del "$a" dev "$PC_BR" || true; done; fi
sed -n 's/^ *post-up //p' "$PC_F" | bash || true # what a reload runs
[ "$(have | xargs)" = "$PC_LEG/32" ] || fail "the address ($PC_BR has $(echo $(have)))"
ip -4 route show table 140 | xargs | grep -qxE "$PC_ROUTE" || fail "the route"
[ "$(rule 1400)" = "$PC_R0" ] && [ "$(rule 1401)" = "$PC_R1" ] || fail "the two rules"
[ "$(iptables -w -t nat -S POSTROUTING 1)" = "-A POSTROUTING $PC_SNAT" ] || fail "the SNAT rule, as the first one of POSTROUTING"
[ -n "$PC_HAS" ] || echo "New: the platform sees $PC_LEG as the source of all tenant traffic that takes this leg, also from subnets with SNAT off. The allowedCidrs of the databases must hold it."
echo "The leg $PC_LEG on $PC_BR is set up and stays over network reloads and reboots. This command opens no connection: now test the path from a tenant (docs/managed-services.md, \"Test the tenant path\"). A rule of this node with a priority below 1400 (ip rule) can still send tenants another way, and so can a NAT rule that is put before the leg's later. If this node has such rules of its own, test again after the next network reload."
NODE_LEG
)"
`
