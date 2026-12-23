# The node of TestNodeLeg (test/integration/node_leg_test.go): Debian 13 with Proxmox's own ifupdown2, which is what
# reloads the network at every SDN apply. Raise the version and the sum with each Proxmox release: whether a reload
# keeps the leg, and what state it reports, is this package's behaviour.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
RUN set -eu; export DEBIAN_FRONTEND=noninteractive; \
    deb=ifupdown2_3.3.0-1+pmx14_all.deb; sum=375c7abb47617b2e738ae5d35b3cb5325f836eed2d5a61b4556faf1ff11ec91a; \
    n=1; until apt-get update -qq && apt-get install -y -qq --no-install-recommends ca-certificates curl iproute2 iptables iputils-arping ethtool procps kmod python3 python3-six python3-setuptools python3-systemd >/dev/null \
      && curl -fsSL --max-time 60 -o /tmp/ifupdown2.deb "http://download.proxmox.com/debian/pve/dists/trixie/pve-no-subscription/binary-amd64/$deb"; do \
      [ "$n" -lt 3 ] || { echo "mirror: the packages or $deb were not downloaded in 3 tries" >&2; exit 1; }; \
      n=$((n+1)); sleep 10; \
    done; \
    echo "$sum  /tmp/ifupdown2.deb" | sha256sum -c; \
    mkdir -p /run/network /etc/network; dpkg -i /tmp/ifupdown2.deb; \
    rm -rf /tmp/ifupdown2.deb /var/lib/apt/lists/*
