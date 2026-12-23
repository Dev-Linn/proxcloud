# What one real setup found

Notes from one complete setup: ProxCloud v0.16.0-rc.1, one Proxmox VE 9.3 node, the portal as a VM on that node, the
platform on a VLAN, certificates through Cloudflare DNS. Each note is something the product's guide does not say or
says differently. They are hints from one site, not rules: check each against the release you install before you
act on it. Addresses below are documentation examples.

## 1. Network

- **The portal must reach the Proxmox API from its own network.** With the portal VM on a VLAN that the site's
  router does not route to the node's management address, no packet arrived. The fix was an address for the node on
  that VLAN, in a file under `/etc/network/interfaces.d/`, used as the provider's API address. The certificate
  fingerprint stayed the same. It is the operator's step, and it has two conditions: the node's firewall must admit
  the portal host to port 8006 there (by default only the node's own network is admitted), and the new address
  belongs in the provider's blocked networks, because the product does not count it as management.
- **An extra address for the node on the platform VLAN did not make that VLAN a management network.** The product
  counts as management only the network of the bridge that holds the node's cluster address or its default route,
  so load-balancer addresses on the VLAN were accepted.
- **The platform ran on a VLAN in bridge mode.** The other layout, a network the product makes and the node routes,
  is what the docs recommend for one node, and the docs of v0.16.0 say it was not verified on a lab. Tell the
  operator in the plan which of the two has been seen working.
- **A tagged NIC on a bridge that is not VLAN-aware worked here.** Proxmox made the `vmbr0v<tag>` bridge itself. The
  docs of v0.16.0 list this case as not verified on a lab.
- **Reloading the node's whole network configuration for one new file had a side effect.** `post-up` lines of the main
  file ran again and duplicated their firewall rules. The operator can check the file with `ifquery` and bring up the
  one interface instead.
- **Tenants reached the platform only through the node.** This is the one-node site with the platform on a VLAN. The
  Check row `tenant-path` only ever warns, also after the path was repaired, so it is no signal. **Test the tenant
  path** opens real connections once a database or a cluster exists, and can end `failed`. Where the node already had
  an address on the platform network, one source-NAT rule was enough here, not the five commands of the guide,
  which the docs call not lab-verified. The operator adds either as root and tests again after each SDN Apply and
  reboot.
- **After that rule, tenants arrive at a database with the node's address.** A customer who limits database access
  by address has to allow the node's platform address. The console only tells them to ask the operator, so give the
  operator that address.
- **Stopping one server cut the others' outbound traffic for about 45 seconds** on a tenant network, when the
  stopped server's port held the bridge's MAC address. `net.ipv4.conf.all.arp_notify=1` on the node removed the
  outage in a drill. Pull request #1125 proposes to document it and to set it from the installer; check the
  release's docs first, and treat the setting as a root step for the operator.

## 2. Portal install

- **Tenant clusters get load balancers only with a second flag.** `--managed-services` switches the platform on;
  `--cluster-gateway <an address of the portal host that the platform machines reach>` serves the listener their
  load-balancer controller calls. Pass both at the first install. The Kubernetes provider also needs its
  `config.cluster.loadBalancer`. Read `./proxcloud-up.sh --help` of the release.
- **Before choosing `--acme-dns-disable-ans-checks`,** test whether the portal host can ask the zone's own name
  servers: `dig +norecurse @<one of the zone's name servers> <zone> SOA`. `NOERROR` with the flag `aa` means the
  flag is not needed. Without `+norecurse` a network that answers DNS itself can look fine here and still refuse
  Traefik's look-up.

## 3. Provider, stores and templates

- **Import store.** `local` with `import` content added is the simple choice. Do not pick a store that is exported
  to another system (a CI runner, another cluster) only because it already takes imports.
- **Save the GitHub token before the first platform check.** Without it the check fails on a row about feature
  flags, which does not sound like a missing token.
- **Server backups need a shared backup store.** With a node-local one the console of this release still offered
  the button and the request was refused. Either set a shared store or tell the operator backups are off.

## 4. Prices

- **The default rates leave out managed databases and Kubernetes control planes.** They then run for free although
  the docs give them a price. Before the scheduler goes on, list the price plan rules and compare them with every
  service the site offers.
- **Object storage needs its own price plan rule** for stored data, added after the store is enabled.

## 5. Managed services

- **Give the platform its own boot store** when the check warns that the provider's import store is also the boot
  store. A separate store (a ZFS dataset and a store on it) cleared the warning. Rights granted on the old store
  stay behind and are removed by hand.
- **A seed backup is asked for by a warning** after the install. It is one `vzdump` of the seed VM, a root step.
- **A project made through the API alone is not provisioned.** The console calls an init request when a project is
  first opened; an API-only flow has to send it too.

## 6. Sandboxes and functions

- **Without a public DNS zone for sandboxes,** a name of the form `<address with dashes>.sslip.io` and a self-signed
  certificate worked for a lab. Clients then need the sandbox CA.
- **The last release gate took 34 minutes** after the sandbox machine was built; the guide says about 21. Do not
  treat it as stuck before 45.

## 7. Object storage

- **On v0.16.0 and its release candidate, object storage cannot be switched on for an installed platform:** the run
  stops with `object_store_preserved` (#1102), here after a check that had passed. It worked in the first apply. A
  release with #1116 has the fix. On those releases the operator decides it in the plan: in the first install, or
  not before a release with the fix.
- **Never run Remove on a platform with object storage as part of a repair,** least of all on v0.16.0: it can delete
  the stored data (#1102).

## 8. Customer steps

- **A customer needs a network before the first server.** The guide says no customer tool creates one and the
  customer makes it in the console; look at the tool list of the release before you ask them to.

## 9. Working from an agent's shell

- **zsh does not split unquoted variables into words,** and a here-document piped to `ssh` hands its input to the
  first command inside. Run multi-step logic with `bash <<'EOF'`, or copy a script file to the host and run that.
