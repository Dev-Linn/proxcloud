# The node of TestNodeLeg: functions of the cases, sourced by bash in a network and mount namespace of their own. The
# node has a VLAN-aware vmbr0 with its own address, the platform vnet plat140 (a vnet of a VLAN zone: no address) and
# tenant vnets of a simple zone with SNAT, in the files Proxmox writes.
set -eEuo pipefail
trap 'echo "failed: $BASH_COMMAND"; tail -n 20 /run/out 2>/dev/null' ERR
LEG=192.168.140.2

eq() { [ "$2" = "$3" ] || { echo "$1: got '$2', want '$3'"; tail -n 20 /run/out; return 1; }; }

kernel() { # a node that is switched on: its uplink and nothing else
  mount -t sysfs sysfs /sys
  ip link set lo up; ip link add eth9 type dummy; ip link set eth9 up; sysctl -qw net.ipv4.ip_forward=1
}

files() { # /etc/network and /run/network of this node
  mount -t tmpfs tmpfs /run; mkdir /run/network; cp -a /etc/network /run/etc; mount --bind /run/etc /etc/network
  mkdir -p /etc/network/interfaces.d
  cat > /etc/network/interfaces <<'X'
auto lo
iface lo inet loopback

iface eth9 inet manual

auto vmbr0
iface vmbr0 inet static
	address 10.0.0.10/24
	gateway 10.0.0.1
	bridge-ports eth9
	bridge-stp off
	bridge-fd 0
	bridge-vlan-aware yes
	bridge-vids 2-4094

source /etc/network/interfaces.d/*
X
  sdn 1
}

V=1
sdn() { # tenant-vnets: the file an SDN apply writes
  V=$((V+1))
  { printf '#version:%s\n\nauto plat140\niface plat140\n\tbridge_ports vmbr0.140\n\tbridge_stp off\n\tbridge_fd 0\n' $V
    for i in $(seq "$1"); do
      printf '\nauto vten%s\niface vten%s\n\taddress 10.100.%s.1/24\n' "$i" "$i" "$i"
      printf "\tpost-up iptables -t nat -A POSTROUTING -s '10.100.%s.0/24' -o vmbr0 -j SNAT --to-source 10.0.0.10\n" "$i"
      printf "\tpost-down iptables -t nat -D POSTROUTING -s '10.100.%s.0/24' -o vmbr0 -j SNAT --to-source 10.0.0.10\n" "$i"
      printf '\tbridge_ports none\n\tbridge_stp off\n\tbridge_fd 0\n\tip-forward on\n'
    done; } > /etc/network/interfaces.d/sdn
}

boot() { rm -rf /run/network; mkdir /run/network; ifup -a --perfmode > /run/out 2>&1; }
reload() { ifreload -a > /run/out 2>&1; }
leg() { bash "/leg/$1" > /run/out 2>&1; } # the generated command, by the leg address it was made with

hand() { # <further words of the route>: a leg as the docs before v0.17 made it
  ip addr add "$LEG/24" dev plat140 noprefixroute
  ip route add 192.168.140.0/24 dev plat140 "$@" src "$LEG" table 140
  ip rule add pref 1400 from 10.100.0.0/16 to 192.168.140.0/24 lookup 140
  ip rule add pref 1401 from "$LEG" to 192.168.140.0/24 lookup 140
  iptables -t nat -I POSTROUTING 1 -s 10.100.0.0/16 -d 192.168.140.0/24 -o plat140 -j SNAT --to-source "$LEG"
}

have() { ip -4 -o addr show dev plat140 | awk '{print $4}' | xargs; }
rules() { ip rule | grep -c 'lookup 140' || true; }
snat() { iptables -t nat -S POSTROUTING | grep -c -- "--to-source $LEG" || true; }
gone() { eq address "$(have)" ""; eq route "$(ip route show table 140 2>/dev/null || true)" ""; eq rules "$(rules)" 0; eq SNAT "$(snat)" 0; }
kept() { cmp "$1" /etc/network/pc-tenant-leg.replaced; } # the operator's file is moved away, not lost
intact() { # the whole leg, each part once, and written in the command's file only
  eq address "$(have)" "$LEG/32"
  eq route "$(ip route show table 140 | awk '{print $1, $3, $NF}')" "192.168.140.0/24 plat140 $LEG"
  eq rules "$(rules)" 2; eq SNAT "$(snat)" 1
  eq files "$(ls /etc/network/interfaces.d | xargs)" "sdn zz-proxcloud-tenant-leg"
}

# What GET /nodes/{node}/sdn/zones/{zone}/content says of the platform vnet: Proxmox reads this output and keeps the
# last entry of a name (PVE::Network::SDN::Zones, ifquery_check). pass, or fail for "error plat140".
# ifquery itself exits 1 when an entry is fail.
pve() { eq "Proxmox state of plat140" "$( (ifquery -a -c -o json 2>/dev/null || true) | python3 -c 'import json, sys; print([i["status"] for i in json.load(sys.stdin) if i["name"] == "plat140"][-1])')" "$1"; }

watch() { ip monitor address route rule > /run/events & WATCH=$!; sleep .2; }
deleted() { # <pattern>: how many matching objects were deleted since watch
  sleep .2; kill $WATCH; wait $WATCH 2>/dev/null || true
  tr -d '\0' < /run/events | grep -i '^deleted' | grep -cE "$1" || true
}

guests() { # a tenant's server on vten1 and a platform machine on VLAN 140 of vmbr0, plugged in as Proxmox names ports
  ip netns add tenant; ip link add veth100i0 type veth peer name eth0 netns tenant; ip link set veth100i0 master vten1 up
  ip -n tenant addr add 10.100.1.5/24 dev eth0; ip -n tenant link set eth0 up; ip -n tenant route add default via 10.100.1.1
  ip netns add plat; ip link add veth101i0 type veth peer name eth0 netns plat; ip link set veth101i0 master vmbr0 up
  bridge vlan del dev veth101i0 vid 1; bridge vlan add dev veth101i0 vid 140 pvid untagged
  ip -n plat addr add 192.168.140.101/24 dev eth0; ip -n plat link set eth0 up
  ip netns exec plat python3 -c 'import socket
s = socket.create_server(("", 6443), backlog=512)
while True: s.accept()[0].close()' & SERVER=$!
  sleep .5
}

# The router of the platform VLAN announces an IPv6 prefix (after guests). took: the node has an address from it.
ra() {
  until ip -n plat -6 addr show dev eth0 scope link -tentative | grep -q fe80; do sleep .1; done # a RA has a link-local source
  ip netns exec plat python3 -c 'import socket, struct, time
s = socket.socket(socket.AF_INET6, socket.SOCK_RAW, socket.IPPROTO_ICMPV6); port = socket.if_nametoindex("eth0")
s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_MULTICAST_HOPS, 255); s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_MULTICAST_IF, port)
m = struct.pack("!BBHBBHII", 134, 0, 0, 64, 0, 1800, 0, 0) + struct.pack("!BBBBIII", 3, 4, 64, 0xc0, 86400, 14400, 0) + socket.inet_pton(socket.AF_INET6, "2001:db8:140::")
for i in range(3): s.sendto(m, ("ff02::1", 0, 0, port)); time.sleep(.2)'
}
took() { ip -6 addr show dev plat140 | grep -c 2001:db8:140: || true; }

# A client of the tenant opens a connection every 10 ms while "$@" runs. The first SYN must get through: the kernel
# sends the second after a second, which is too late here. FAILED is the count of connections that did not open.
traffic() {
  ip netns exec tenant python3 -c 'import signal, socket, time
go = True
def stop(*a):
    global go; go = False
signal.signal(signal.SIGTERM, stop); ok = bad = 0
while go:
    try: socket.create_connection(("192.168.140.101", 6443), 0.9).close(); ok += 1
    except OSError: bad += 1
    time.sleep(.01)
print(ok, bad)' > /run/traffic & local client=$!
  sleep .4; "$@"; sleep .4; kill $client; wait $client
  read -r OPENED FAILED < /run/traffic
}

blocked() { # until the command waits for the lock of ifupdown2 (a mount namespace is a case)
  local p
  while sleep .05; do
    for p in $(pgrep -x flock); do if [ "$(readlink /proc/$p/ns/mnt)" = "$(readlink /proc/$$/ns/mnt)" ]; then return; fi; done
  done
}

stops() { # <file of /leg> <words of the message>: the command stops, says why and changes nothing
  everything > /run/before
  if leg "$1"; then echo "the command did not stop: $2"; return 1; fi
  grep -q "^STOP: .*$2.*Nothing was changed\.$" /run/out || { echo "want a STOP with '$2'"; return 1; }
  everything > /run/after; diff /run/before /run/after
}
everything() {
  ip -4 -o addr; ip -4 route show table all; ip rule; iptables -t nat -S
  tail -n +1 /etc/network/interfaces /etc/network/interfaces.d/*; ls -A /etc/network
}
