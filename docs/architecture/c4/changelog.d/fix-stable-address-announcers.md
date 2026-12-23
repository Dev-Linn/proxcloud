## 2026-12-23: the machines that answer for the load balancer addresses

**What changed**
- The platform run names the node groups whose machines answer for the addresses of the platform cluster: the value
  `platform.metallb.nodeSelectors` of the chart `proxcloud-platform` 0.1.5, rendered into the L2Advertisement `services`.
  It is `system`, and with fewer than two machines there also `kamaji` and `dbaas` where they have a fixed size.
- A new installation has it from the start. An installed platform keeps every machine answering, also through the upgrade,
  until a run changes machines of a group that is not in the list.
- Stage 7 of that run puts the list in place and waits for its sync before it writes the change of the machines. It renews
  the seed ArgoCD's token for the platform cluster first, as stage 8 does, because that sync needs it.
- Stage 7 reads the speaker pods of the platform cluster. It deletes the last `system` machines with a ready MetalLB
  speaker only when a new one has it, and takes no group off while no `system` machine has one.
- New record: `status.clusters[].announcers`. When a restored portal database lacks it, stage 9 renders and records
  what the seed's Application names, and stage 7 waits for the sync of that before it changes machines. New plan row: `announcers`; the plan reads the Application `pc-platform` on the
  seed for it.

**Why**
- A MetalLB speaker that starts answers for every address until it has found the others, so every machine that joined
  `system`, `kamaji` or `dbaas` cut connections to all tenant cluster APIs and databases (#1202).
- Naming the machines moves addresses once and cuts connections to them, so an upgrade does not do it.

**Diagrams updated:** none: no container and no edge changes.
