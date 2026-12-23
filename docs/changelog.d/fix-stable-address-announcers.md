### Upgrade notes

- **The upgrade moves no load balancer address of the platform** (#1202): tenant cluster APIs, databases, ArgoCD. The fix
  below starts with the first apply afterwards that changes machines of `kamaji` or `dbaas`: more or fewer, another size,
  node, node template or boot store, or autoscaling turned on. That run moves addresses once, before the machines change,
  and a connection open to an address that moves can be cut. The plan has the row `announcers`. How many requests fail then
  was not measured on a site: choose a quiet hour.
- **Do not change machines in the same apply as the upgrade.** Upgrade first, then change them. Only machines that high
  availability or etcd's third member needs come before it, with an apply of their own at a quiet hour: each one that joins can disturb every
  address for some seconds ([managed-services.md](docs/managed-services.md#how-to-become-highly-available)).
- **Give the group `system` two machines.** With one, the machines of `kamaji` and `dbaas` answer too where these groups have
  a fixed size, and a machine that joins them still disturbs the addresses. When both autoscale, the one `system` machine
  answers alone, and no address answers while it is away. The plan says so.

### Fixed

- **A new machine of the platform cluster no longer disturbs every load balancer address** (#1202). MetalLB on a machine
  that joins answers for all addresses until it has found the other machines: on a test site a customer cluster with three
  control planes lost about 340 requests in 25 seconds, and none of its pods had moved. Now only the machines of `system`
  answer when it has two or more, so a machine that joins or leaves `kamaji`, `dbaas` or the sandbox group, also one the
  autoscaler adds, moves no address. New installations have this from the start.
  When `system` moves to other nodes, the machines of one old node stay until a new one answers.
  A machine added to `system` still can move addresses
  ([managed-services.md](docs/managed-services.md#which-machines-answer-for-the-addresses)).

### Changed

- The chart `proxcloud-platform` 0.1.5 takes `platform.metallb.nodeSelectors`, the machines that answer for the addresses.
  Empty, it renders what 0.1.4 rendered. The platform BOM names 0.1.5 on `capi`, `capi-tenant` and `platform`; the chart is
  published by its own tag.
- `status.clusters[].announcers` of an installation holds the groups a run named. When a restored portal database has no
  record of them, a run takes them over from the platform as they are.
