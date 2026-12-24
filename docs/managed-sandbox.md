# Managed sandboxes (gVisor) — design notes and runbook

Sandboxes are short-lived containers for untrusted code (agents, code interpreters), run under gVisor (`runsc`) on a
Kubernetes cluster that belongs to the platform, with an E2B-compatible API in front. This document combines the
implemented service/runbook with historical porting notes from an earlier implementation (called **EE** below).
Availability is capability- and provider-gated: code or an old lab drill is not proof that a feature is enabled or
accepted at a current site. Read the current boundaries below before following historical phases.

> ## Status
>
> **Reachable by tenants through the native API, behind release gates (SB3).** SB1 ported the sandbox service; SB2a
> added the cluster (`deploy/sandbox-cluster/`, installer stages 10 and 55, isolation drops, section 1); SB2b layer 1
> (the VM firewall on every worker NIC, the `unsecured` taint, the sandbox's own egress address, section 2). SB3
> (section 3) mounts the routes, bills sandboxes per minute, adds the project quota and the suspension gate, deletes
> sandboxes on a suspension and on project deletion, and lets an operator create a sandbox provider, which goes live
> only while its three release gates hold. SB4 (section 4) publishes sandbox ports at
> `https://<port>-<id>.<domain>`: a platform HAProxy appliance passes TCP 443 to `sandbox-proxy`, where TLS ends with
> a wildcard certificate issued on the services cluster. SB5 (section 5) adds the E2B-compatible API at `/e2b` with
> project-scoped sandbox API keys, envd in every sandbox and the built-in templates `base` and `code-interpreter-v1`;
> what of E2B does not work is in [e2b-compat.md](e2b-compat.md). SB6a (section 6) adds the sandbox registry: Zot on
> the services cluster with its blobs in the object store, one pull account per project, the built-in images copied in
> by digest and pre-pulled on every node. SB6b (section 7) adds custom templates built with the E2B SDKs (a build pod
> per build, a build account per project, presigned contexts). Registry pruning currently supports preview only:
> physical manifest deletion is held. SB7 (section 8) records the earlier pause/resume/fork algorithm; managed saved
> lifecycle and AutoPause/AutoResume are currently unavailable. Named filesystem capture/export is separate.
> SB8 (section 9) adds the `mcp-gateway` template for `Sandbox.create(mcp=...)`: the gateway and its 47-server catalog,
> each server's keys from the tenant only. Not yet: GPUs (SB9). Section 0 records the hand-built lab spike. Phase order
> and decisions: the sandbox plan (owner document, not in this repository).

> **On a managed-services platform** (no installer) the sandbox machines are a node group of the platform cluster or
> a platform-owned cluster, both on the platform network, and a platform run registers the provider. What differs
> from this document (the VM firewall's rule set, the gates on a shared cluster, the portal's identity) is in
> [managed-services.md](managed-services.md#sandboxes-on-the-platform), with what an operator does and what a tenant
> sees, and with what switching sandboxes off does to the projects attached to the provider (section 3.5 below has
> the short form). Offered from v0.12.0, whose platform BOM names the sandbox chart; run on a lab under v0.12.0-rc.3
> (`shared` through live sandboxes, `separate` up to `register` and its fence). Section 6
> below (the
> sandbox registry) does not apply there: the platform path has no registry, its machines pull the built-in templates
> from the registries `deploy/templates/images.yaml` names (ghcr.io, and docker.io for the `python` template) at the
> digests that file holds in the release's build, and those move with a ProxCloud release and no other way.

## Current saved-lifecycle admission boundary

**Managed pause/resume/fork is currently unavailable.** A fixed provider-wide saved-lifecycle capability is false: manual/native-abuse/automatic pause, paused CONNECT/wake, fork, and new AutoPause/AutoResume create promises fail closed before their lifecycle effects. There is no enable flag or test exception. The historical SB7 descriptions below document the earlier algorithm, not currently reachable restore-success behavior.

Named snapshot capture/export and ordinary sandbox CREATE—including a pinned CREATE from a ready named snapshot—remain separate capabilities. Running CONNECT/GET/exec/timeout and explicitly authorized discard/teardown retain their existing authorization and uncertainty fences. Retained historical pause and expired internal-fork copies are not automatically discarded by a capability refusal. Existing source shutdownTime may still expire independently; retention does not extend TTL or guarantee that a source runs forever.

See [saved-runtime admission and C4 safety guide](saved-runtime-admission.md) for exact ordering, truthful capability fields, compatibility limits, test transitions and the still-unimplemented source-lineage/old-Apply exclusion prerequisites. Dormant SnapshotProof correlations do not enable a restore or authorize registry GC.

**Registry deletion is also held.** `registryPrune: on` returns an operator HOLD before either scheduled prune or
project-teardown physical DELETE. `dry-run` may report candidates, but counts are previews, not reclaimed storage.
Deleting a template/alias record or moving a tag is not evidence that blobs/manifests were deleted. Historical
sections describing automatic physical prune must not be used as a current cleanup runbook.

## 0. SB0 lab spike (2026-11-07)

Built by hand on a nested PVE lab, outside any portal: one Kamaji cluster from `deploy/charts/proxmox-kamaji-cluster`
0.1.5, gVisor on its worker, agent-sandbox, one `Sandbox` with `runtimeClassName: gvisor`, exec through konnectivity, and
the EE Cilium guardrail, then packets from inside the sandbox.

### 0.1 What ran

| Piece | Version or setting |
|---|---|
| PVE | 9.2.26, nested (PVE VMs on a PVE host), EVPN zone with one exit node |
| Services cluster (management side) | CAPI v1.14.4, CABPK v1.14.4 (`--bootstrap-token-ttl=15m`), CAPMOX v0.9.2, CAAPH v0.6.4, Kamaji 26.11.2-edge, Kamaji CP provider v0.22.0, konnectivity server v0.35.0 |
| Cluster chart | `proxmox-kamaji-cluster` 0.1.5, rendered with `helm template` and applied with `kubectl` (no ArgoCD Application, so no portal sync sees it) |
| Tenant control plane | Kubernetes v1.35.10, LoadBalancer on the services cluster's MetalLB, konnectivity addon |
| Worker | 1 VM, 2 vCPU, 3 GiB, 30 GB, node image `ubuntu-2404-kube-v1.35.10` (Ubuntu 24.04.5, kernel 6.8, containerd 2.3.2) |
| Pool, network | pool `proxcloud-sandbox`; vnet `pcsbx` in the existing EVPN zone, its own /24 outside the portals' tenant pool, SNAT on, no DHCP, MTU 1450 |
| CNI and LB | Cilium 1.18.16 and MetalLB 0.16.2 from the chart (`kubeProxyReplacement: false`, kube-proxy from Kamaji) |
| CSI, NAS | none: `storageClasses: []`, no RWX dataset, no CSI token |
| CAPMOX token | `capmox@pve!sbx0`, minted by hand (§0.4) |
| gVisor | `runsc` 20261102.0 from the gVisor apt repo, platform `systrap`, installed by a `node-setup` DaemonSet (now 20261116.0 from its pinned package file, §1.1) |
| agent-sandbox | v1.0.9 `sandbox-with-extensions.yaml`, the EE vendored copy (upstream file plus a three-line header, upstream sha256 `4bf9ee5558e9a663…`), server-side apply |
| Guardrail | EE `network-policy.yaml`, label `proxcloud.io/tenant=true`, plus a port 25 deny |

Timings on this lab (nested, so slower than hardware):

| Step | Time |
|---|---|
| `kubectl apply` of the rendered chart → worker VM cloned | 70 s (CAPMOX waits for the TCP endpoint) |
| clone → VM started | 78 s |
| VM start → Node registered | about 50 s; bootstrap ISO detached and deleted 108 s after start |
| Whole cluster with Cilium and MetalLB pods Running | about 5 min |
| `node-setup` (apt install of runsc, containerd restart) | 49 s |
| agent-sandbox controller Ready | 6 s after apply |

### 0.2 Cold start and exec

`Sandbox` CR created → `Ready` condition, polled every 0.5 s, so each figure carries up to about 0.7 s of polling and
`kubectl` latency. Exec is a round trip of `kubectl exec … true` through the tenant API server and konnectivity.

| Case | Runs | Ready after | Exec round trip |
|---|---|---|---|
| gVisor, image cached (`python:3.12-slim`) | 5 | 3.4 – 4.2 s, median 4.1 s | 0.41 – 0.51 s |
| runc, image cached | 3 | 2.0 – 3.5 s, median 2.8 s | 0.33 – 0.38 s |
| gVisor, image not on the node (`node:22-slim`) | 1 | 17.6 s (pull) | 0.49 s |
| same image again | 1 | 4.4 s | 0.41 s |

gVisor adds about 1 s to a start. The pull dominates a first start, which is what template prepull (SB6a) is for.

**Syscall cost depends on the CPU limit.** A loop of 200,000 `write(2)` to `/dev/null` (Python):

| Runtime | CPU limit | Per call |
|---|---|---|
| runc | 500m | 5.7 µs (Python loop included) |
| gVisor systrap | 250m | 237 µs |
| gVisor systrap | 500m | 298 µs |
| gVisor systrap | 1000m | 35 µs |
| gVisor systrap | 1500m | 23 µs |

A pure CPU loop costs the same under both runtimes (1.73 s). Under systrap the sentry and its stub threads spend the
pod's own CFS quota, so a small limit is throttled hard. Sandbox sizes below 1 vCPU will feel broken for anything that
does I/O; the smallest size offered should be 1 vCPU, and the price per minute has to assume it. Nested virtualization
inflates every figure here; measure again on hardware before publishing numbers.

### 0.3 Network: packets from inside the sandbox

A Python probe ran TCP connects (3 s timeout), DNS and one HTTPS GET from a gVisor sandbox, first with no policy, then
with the guardrail, and from the worker's host network namespace (a privileged `hostPID` + `hostNetwork` pod standing
in for code that escaped gVisor). Targets are named by role; the lab addresses are in the lab notes.

| Target | Sandbox, no policy | Sandbox, guardrail | Node namespace |
|---|---|---|---|
| PVE API :8006 and ssh on a node that is not the EVPN exit node | open | blocked | open |
| PVE API on the exit node itself | refused (RST) | blocked | refused (RST) |
| NAS: NFS :2049, TrueNAS API :443 | open | blocked | open |
| Management host: ssh, k3s API, PowerDNS API | open | blocked | open |
| RustFS :9000, RGW :7480 | open | blocked | open |
| PVE API forwarder on the fake public network | open | blocked | open |
| Services cluster API | timeout | blocked | timeout |
| Its own tenant control plane :6443 | open | blocked | open |
| Another tenant's control plane :6443 | open | blocked | open |
| A tenant database LoadBalancer :5432 | open | blocked | open |
| A tenant VM's public address :22 | timeout | blocked | timeout |
| A VM on another project's vnet :22 | timeout | blocked | timeout |
| Its own node's kubelet :10250 | open | blocked | open |
| The outer host (the machine the nested PVE runs on) :22 | open | blocked | open |
| 169.254.169.254 | timeout (PVE has none) | blocked | timeout |
| `kubernetes` ClusterIP :443 | open | blocked | open |
| Internet: 1.1.1.1:443, HTTPS GET example.com | open, 200 | open, 200 | open, 200 |
| SMTP :25 / :587 (IPv4) | open / open | **blocked** / open | open / open |
| Cluster DNS | ok | ok | not its resolver |

The two outer columns of the SMTP row are that lab run: since v0.12.0 the workers' VM firewall closes TCP 25 to the
internet as well (TCP on every other port, UDP and ICMP stay open; see section 2.1), so a worker
namespace reaches 587 and not 25. A tenant sends mail through a relay's submission port; there is no direct SMTP.

"Blocked" is a timeout: Cilium drops, nothing answers. The guardrail is two `CiliumClusterwideNetworkPolicy` objects
(EE `sandbox-tenant-egress` with an added `egressDeny` on TCP 25, and `sandbox-tenant-ingress`) plus one namespace
policy standing in for EE's per-sandbox `<id>-egress` (internet minus the private ranges). It applied to a running
sandbox without a restart and held for every new one, after a node reset and after Cilium restarts.

What this shows:

- **Layer 2 (Cilium) works as in EE.** Every private, CGNAT and link-local destination is dropped, including the
  sandbox's own control plane and kubelet, while DNS and the internet stay open. The lab's "public" range is RFC1918, so
  the guardrail also blocks other tenants' public addresses there; on a real site those are ordinary internet.
- **Layer 1 does not exist yet, and it is needed.** From the node namespace everything the sandbox could reach before the
  policy stays reachable: the PVE API, the NAS, the management host, the object stores, the API forwarder, other
  tenants' control planes and database load balancers. The portal's cluster isolation rules match only the tenant CIDR
  pool, so a vnet outside it (as the plan wants for `pcsbx`) gets no drop rule at all. A gVisor escape on this cluster
  today is a foothold on the management network. This is SB2b (per-NIC VM firewall), and it blocks any tenant use.
- **The NAS accepts that foothold as a node.** Traffic from the sandbox vnet leaves through the EVPN exit node, which
  SNATs it to its own node address. The NAS exports (templates, capacity, backup) admit the node subnet, so code that
  escapes gVisor can mount every VM disk on the NAS stores, every backup archive and the ISO store. No export rule can
  tell the two apart once the source is rewritten; the drop has to happen before the exit node (SB2b, and the sandbox
  CIDR in the isolation DROP set).
- Rejects from the exit node's own addresses show that "refused" is not "blocked": the packet got there.

**The other direction: tenant VMs to the sandbox workers.** The table above covers only traffic leaving a sandbox.
Traffic arriving at a sandbox worker from a tenant is not covered either, read from the lab configuration (not probed):

- The EVPN zone has one VRF per node, and on every node that VRF holds the routes of every tenant vnet and of the
  sandbox vnet together, so a tenant VM routes to the sandbox worker through its own gateway.
- The portal's isolation rules drop only tenant pool to tenant pool and tenant pool to the management ranges. The
  sandbox CIDR is in neither set, so nothing drops tenant to sandbox.
- The worker's NIC has no `firewall=1`, so no per-VM rule applies either.

So any tenant VM reaches a sandbox worker on every port: kubelet :10250, every NodePort, and Cilium's VXLAN UDP 8472.
A packet forged onto 8472 is decapsulated by Cilium as if it came from another node, with a source identity the sender
chooses, and can skip the sandbox ingress policy. The guardrail cannot defend against this; only a drop in front of the
worker can. The sandbox CIDR must be in the isolation DROP set in both directions, and the worker NIC needs
`firewall=1` with an inbound default of drop (SB2b).

**The guardrail is IPv4 only.** Every rule in it names IPv4 ranges (`0.0.0.0/0` minus the private ranges), so an IPv6
path out of a sandbox would match none of them. The sandbox cluster must run single-stack IPv4 (Cilium IPv6 off, no
IPv6 on the vnet). This is a precondition, not a default: SB2a has to check it, and adding IPv6 means writing the
IPv6 half of the guardrail first.

### 0.4 Exec goes through konnectivity

The tenant API server runs with `--egress-selector-config-file` and a `konnectivity-server` sidecar. With an iptables
`DROP` on the worker for the agent's port (8132) to the control plane address and the agent pod restarted, `kubectl
exec` and `kubectl logs` both failed with `No agent available` while `kubectl get pods` kept working. So exec, logs and
the startup probe path never need a route from the services cluster to the sandbox vnet, and Layer 1 can drop it.

Do not repeat that drill as written: the exec used to remove the rule went through the tunnel it cut. Make such a rule
remove itself (`(sleep 60; iptables -D …) &`), or plan on a VM reset, which is what restored this one.

The EE ServiceAccount and ClusterRole, renamed to `proxcloud-system/proxcloud`, could create and list Sandboxes and exec
into one, and were refused secrets. `kubectl auth can-i create pods/exec` answers `no` for it while
`--subresource=exec` answers `yes` and the exec works: read the second form.

### 0.5 What changed from EE

| EE | Here | Why |
|---|---|---|
| `cilium-node-config.yaml` (`bpf-lb-sock-hostns-only`) is a prerequisite | **not applied** | The chart runs Cilium without kube-proxy replacement, so socket LB (`bpf-lb-sock`) is off and nothing tries to translate inside gVisor's own network stack, which a socket hook cannot see into. Cilium still translates ClusterIPs per packet in BPF at the pod's veth, which every gVisor packet crosses, so cluster DNS and ClusterIPs worked from a gVisor pod without the file. It becomes required if the sandbox cluster ever turns on kube-proxy replacement, which brings socket LB back (see §0.6, Gateway). |
| `node-setup` init container copies envd and `sandbox-init` from a private registry image; pull secret created by hand | removed for the spike | The runtime image comes with SB5 (built in this repository's CI). Without it a sandbox is a plain pod, which is enough to test the runtime and the network. |
| runsc platform left at the default | `platform = "systrap"` written to `runsc.toml` | Make the choice explicit; systrap needs no `/dev/kvm` in the worker, which a nested or a cloud VM may not have. |
| NVIDIA toolkit and nvproxy branch | left out | The lab has no GPU (SB9). |
| Labels `…/tenant`, namespaces `…-system`, SA name | `proxcloud.io/tenant`, `sandbox-system`, `proxcloud-system/proxcloud` | Rebrand only. |
| Guardrail without a port 25 rule | second `egressDeny` entry: `0.0.0.0/0` TCP 25 | Plan D13. Verified: 25 dropped, 587 open. |
| Node image | the stock image-builder image (v0.1.55, containerd 2.3.2, Ubuntu 24.04 and 26.04) ships `imports = ["/etc/containerd/conf.d/*.toml"]` (config version 3) and neither a `gvisor` runtime handler (image-builder's `containerd_gvisor_runtime` is off) nor `runsc` | `node-setup` writes the handler in its drop-in `conf.d/10-gvisor.toml` and installs runsc, so no node image variant is needed for CPU nodes. |
| CAPMOX writes the bootstrap ISO to the shared ISO store | the cluster token sees only the node-local `local` dir store, so the ISO goes there | See §0.6. |

### 0.6 Open questions answered

**Can CAPMOX use a different ISO store per cluster, and does it detach the ISO after join?**
There is no field for it in CAPMOX v0.9.2 (`ProxmoxCluster`, `ProxmoxMachine`). Its injector calls go-proxmox v0.8.2
`VirtualMachine.CloudInit` without the `WithCloudInitStorage` option, which then takes the first enabled storage with
`iso` content in `GET /nodes/{node}/storage`. PVE lists only the storages the caller has rights on, so **the store is
chosen by the cluster token's ACL**: give the token `PVEDatastoreAdmin` on a node-local store with `iso` content and
nothing on the shared one. On the lab the ISO was uploaded to the node's `local` dir store and never touched the NAS.
Because a token's rights are its user's intersected with its own, `capmox@pve` needed the same role on that store; it was
added next to the user's inherited `ProxCloudCAPI` there so nothing else it had on that path was shadowed, and checked
with `pveum user token permissions` and `pveum user permissions`. If the token sees two `iso` stores, the pick is not
stable: PVE builds that listing in Perl hash order, which changes between calls, so the store alternates (PR #101). One
`iso` store per cluster token is the only reliable setting.
CAPMOX does detach and delete it: once the Machine is Available with a NodeRef it sets `ide0: none,media=cdrom` and
deletes `user-data-<vmid>.iso` (that delete needs `Datastore.Allocate`, which `PVEDatastoreAdmin` has). Measured: the
ISO existed for 111 s. This is the grant SB-pre (PR #101) gives every cluster token, exercised here by CAPMOX itself
through a real join.

**What is the CABPK bootstrap token's TTL?** 15 minutes (`--bootstrap-token-ttl=15m` on CABPK here, which is also its
default). The token Secret in the tenant's `kube-system` was created when the Machine was, expired 15 min later and was
then removed. The node joined about 3 min in, so the token stayed valid for about 12 min after join. Two places still hold
it: the ISO (gone after 111 s) and `/var/lib/cloud/instance/user-data.txt` on the node's own disk, which stays. Code that
escapes gVisor in those first minutes can read a valid join token and join a fake node. Keep tenant pods off a new node
until the token has expired, which the plan's `proxcloud.io/unsecured` taint can cover by being removed no earlier than
the TTL.

**Does NodeRestriction stop a node from changing its own labels and taints?** Only if it is on, and **on Kamaji tenant
control planes it is off**: Kamaji's default `admissionControllers` list (copied to every `TenantControlPlane`) has no
`NodeRestriction`, and the chart does not set it. With the node's own kubelet credential, on the chart as it is:

| Change to its own Node | NodeRestriction off (chart today) | NodeRestriction on |
|---|---|---|
| plain label, e.g. `proxcloud.io/tenant=b` | allowed | allowed |
| `node-restriction.kubernetes.io/…` label | **allowed** | refused: `is not allowed to modify labels` |
| `node-role.kubernetes.io/control-plane` label | **allowed** | refused |
| add a taint | **allowed** | refused: `is not allowed to modify taints` |
| remove a taint an admin set | **allowed** | refused |

It was turned on for the spike cluster by setting `KamajiControlPlane.spec.admissionControllers` to Kamaji's list plus
`NodeRestriction`; the API server rolled in about a minute and the table's right column was then measured.

Labels and taints are the small part. The Node authorizer lets any node credential write Node objects and create pods;
NodeRestriction is what limits that to the node's own object and to mirror pods without secrets. Without it, a node's
own kubelet credential can:

- change or delete **other** nodes (their labels, taints, status), and
- create a pod bound to itself that mounts any Secret or uses any service account in any namespace. The Node authorizer
  grants a node read access to the secrets of pods bound to it, so the kubelet can then read that Secret.

So one compromised worker reads every Secret in the cluster, one pod at a time. In a shared sandbox cluster those
secrets belong to other tenants and to the platform (`proxcloud-system`), so the step crosses tenants. **NodeRestriction
is a release gate for the sandbox cluster**, and it affects every managed Kubernetes cluster as well: the chart change
is small and needs its own PR. Any placement decision (dedicated nodes, `sandbox-system` nodes) must use labels under
`node-restriction.kubernetes.io/`, the only prefix a kubelet cannot set on itself once NodeRestriction is on; a plain
label like `proxcloud.io/tenant` can be claimed by the node it is meant to keep tenants off.

**Does Cilium's Gateway API work with the chart's Cilium config?** No. With `gatewayAPI.enabled: true` alone the
operator logs `Gateway API support requires either kube-proxy-replacement or enable-node-port enabled` and the
`GatewayClass` stays `Unknown`. Adding `nodePort.enabled: true` gets the class Accepted and a `Gateway` Programmed with a
MetalLB address (the L2 announcement reached the EVPN fabric), but kube-proxy installs a `REJECT` for the Gateway's
endpoint-less Service, so every connection is refused, from the node and from the exit node. A Cilium Gateway on this
cluster needs kube-proxy replacement, which means dropping Kamaji's kube-proxy addon, and then socket LB, which brings
back EE's `bpf-lb-sock-hostns-only` for gVisor. gVisor cluster DNS still worked with `nodePort` on. Gateway API CRDs
v1.3.0 were installed for the test; the Cilium values went back to the chart's afterwards.

**D15, as recorded in the sandbox plan after this spike:** TLS ends inside `sandbox-proxy` itself, a Go TLS listener
serving the wildcard certificate from a Secret and reloading it when the Secret changes. cert-manager on the services
cluster issues the certificate and syncs the Secret into the sandbox cluster. No Gateway, no ingress controller and no
separate terminator Deployment, and the chart's Cilium stays as it is. The plan's author chose this; the owner has not
reviewed it yet.

Not tested here: Zot reloading `accessControl`, nvproxy on Pascal.

### 0.7 Other things the spike showed

- A sandbox that does not fit stays `Ready=False` with reason `DependenciesNotReady` and a `Pending` pod (`Insufficient
  cpu`), indefinitely. EE's create waits 50 s and answers 503; the capacity check before create (EE `capacity.go`) is
  what turns that into a clear answer, so it ports with SB1. SB1 ported the GPU pool check alone; the CPU and memory
  fit check was added later (#1042, section 3.1).
- System pods take 1.3 vCPU of requests on a 2 vCPU worker (Cilium, CoreDNS ×2, konnectivity, MetalLB, agent-sandbox,
  node-setup), so one 1 vCPU sandbox filled it. Size sandbox workers well above 2 vCPU, or keep system pods on the
  `sandbox-system` group.
- `node-setup` survived a hard reset of the worker: runsc and the containerd drop-in persist, and the DaemonSet rerun is
  a no-op.
- The tenant control plane's address comes from the services cluster's MetalLB pool, like any tenant cluster; the
  sandbox vnet needs a route to it (here, the EVPN exit node and SNAT).

### 0.8 Consequences for the next phases

Release gates (no tenant code on the sandbox cluster until all hold):

1. **SB2b, in both directions.** Without a VM-level firewall on the workers, a node-level foothold reaches the PVE API,
   the NAS (as a node address, through the exit node's SNAT) and the management host, and every tenant VM reaches the
   workers on any port, VXLAN included (§0.3). The sandbox CIDR goes into the isolation DROP set both ways, and the
   worker NIC gets `firewall=1` with inbound drop by default.
2. **NodeRestriction on the sandbox control plane**, with placement on `node-restriction.kubernetes.io/` labels only
   (§0.6). Add it to the chart's `KamajiControlPlane` for every cluster, as its own fix.
3. **Single-stack IPv4** on the sandbox cluster and vnet while the guardrail names only IPv4 ranges (§0.3).

Other consequences:

4. **SB-pre** (PR #101) mints cluster tokens on the node-local ISO store; §0.6 is a live CAPMOX run of that grant. The
   sandbox cluster's token gets the same, with exactly one `iso` store visible.
5. **D15**: TLS ends in `sandbox-proxy` (Go listener, wildcard Secret from cert-manager on the services cluster), not in
   a Cilium Gateway or a separate terminator (§0.6).
6. **D10 and pricing**: smallest sandbox 1 vCPU under systrap.
7. SB2a does not need EE's `cilium-node-config.yaml` on this chart, as long as kube-proxy replacement stays off (§0.5).

## 1. The sandbox cluster (SB2a)

### 1.1 What builds it

| Piece | Where | What |
|---|---|---|
| Token and pool | installer stage 10, `sandbox.enabled` | pool `proxcloud-sandbox`; token `capmox@pve!sandbox` with the grants of a tenant cluster's token (token rows only, so `capmox@pve` keeps what it inherits), then a PVE check that it sees one `iso` store, the node-local one |
| Vnet | stage 55 | `sandbox.network.vnet` in an existing EVPN zone, subnet with SNAT and no DHCP, alias `proxcloud-sandbox` (no `st:` alias, so no project owns it). Before it writes, the stage stops when an SDN apply would remove a node's hand-made leg on `services.network.bridge` or activate an edit nobody applied ([managed-services.md](managed-services.md#the-path-from-tenants-to-the-platform)) |
| Cluster | stage 55, `templates/sandbox-cluster.yml.j2` | an ArgoCD Application `pc-sandbox` of `proxmox-kamaji-cluster` at this checkout's chart version (0.1.8), namespace `pc-sandbox`, no project label: no portal sync lists it. No CSI, no StorageClass, no NAS dataset. Node group `sandbox` for sandboxes, and always `sandbox-system` for the pods that hold Secrets or rights over them: Cilium's operator, MetalLB's controller, the agent-sandbox controller and, with a sandbox domain, sandbox-proxy (§4.5) |
| Release gate: NodeRestriction | stage 55 | the chart's `admissionControllers` include it; stage 55 reads the `KamajiControlPlane` and stops if it is missing |
| Runtime, guardrail, identity | `deploy/sandbox-cluster/` (README has the order) | `cilium-node-config.yaml`, `node-setup.yaml` (runsc 20261116.0 from the release's package file, pinned by SHA256; systrap), `runtimeclass.yaml`, agent-sandbox v1.0.9 vendored, `network-policy.yaml` (private ranges and TCP 25 denied), `rbac.yaml` (`proxcloud-system/proxcloud`, no Secret access) |
| Release gate: IPv4 only | `node-setup.yaml`, `check-ipv4-only.sh`, stage 55 | node-setup refuses a host with a global IPv6 address or an IPv6 default route; the check wants Cilium `enable-ipv6=false`, no IPv6 node address or pod CIDR, and node-setup Ready everywhere. Stage 55 stops before agent-sandbox and the guardrail when it fails |
| Layer 0: isolation drops | `internal/cloud/pve/network.go`, provider `network.sandboxCidrs` (stage 60 writes it) | section 1.2 |

Not in SB2a: the per-NIC VM firewall with `ipfilter` and the `unsecured` taint (SB2b), a dedicated SNAT address
(SB2b), the `sandbox-system` node group, `sandbox-proxy` and TLS (SB4, §4.5), the envd runtime image (SB5).

gVisor on a node: `node-setup` downloads the release's own package
`https://storage.googleapis.com/gvisor/releases/pool/<RUNSC_VERSION>/binary-amd64/runsc.deb` (runsc and
containerd-shim-runsc-v1), checks it against `RUNSC_SHA256` and installs it with `dpkg -i`, only when the installed
version differs. It no longer uses the apt suite `release`: that suite lists the newest release only, so a pinned
version drops out with the next weekly release and a new node cannot install it (20261102.0 did so). The versioned
pool file stays. The `gvisor` handler comes from node-setup's drop-in `/etc/containerd/conf.d/10-gvisor.toml`, not
from the node image. To move to another release, take the `SHA256` of its pool file from the suite's index
`dists/release/main/binary-amd64/Packages` (its `Release` file is signed with `https://gvisor.dev/archive.key`),
check it against the downloaded file, set `RUNSC_VERSION` and `RUNSC_SHA256` together (and the pins in
`deploy/tests/test_sandbox_node_setup.py`) and restart the DaemonSet.

### 1.2 Layer 0: the sandbox network in the isolation rules

The provider's `network.sandboxCidrs` adds the sandbox subnet to the cluster firewall isolation set in both
directions ([C4.1](architecture/c4/c4-code.md#c41-tenant-network-isolation)): tenant pool to the sandbox, and sandbox
to the tenant pool, the node management networks and `blockedCidrs`. These rules see routed traffic, which is what
both paths of §0.3 are: a tenant VM reaching a worker through the shared VRF, and a worker reaching the NAS or a node
through the exit node's SNAT. They do not see traffic switched inside the sandbox vnet (HAProxy or node address
spoofing there is SB2b's `ipfilter`). An entry that overlaps the tenant pool or a blocked network (the management
networks included) is refused. The services network stays open to the workers here, because tenants need it; until
SB2b only the guardrail keeps a sandbox pod off it, so stage 55 refuses a services network outside the ranges the
guardrail denies.

Measured on the lab (2026-11-07) with the SB0 cluster's worker and a tenant VM of a portal stack on this branch,
packets in both directions, the provider without `sandboxCidrs`, with it, without it again, then with it:

| From → to | Without | With |
|---|---|---|
| Tenant VM → worker kubelet :10250, ssh :22 | open | dropped |
| Tenant VM → worker UDP 8472 (Cilium VXLAN), counted on the worker's tap | 5 of 5 arrive | 0 of 5 |
| Worker node namespace → NAS NFS :2049, TrueNAS API :443 | open | dropped |
| Worker node namespace → PVE API on a node that is not the exit node, ssh on another node | open | dropped |
| Worker node namespace → PVE API on the exit node | refused (RST) | dropped |
| Worker node namespace → management host ssh, object store | open | dropped |
| Worker node namespace → the tenant VM :22 | open | dropped |
| Worker node namespace → its own tenant control plane :6443, internet :443 | open | open |

"Dropped" is a 4 s timeout. The worker namespace probe is a privileged `hostNetwork` pod running `nsenter -t 1 -n`,
standing in for code that escaped gVisor. The cluster stayed healthy with the drops in place: node Ready, exec and logs
through konnectivity, cluster DNS and HTTPS from a gVisor sandbox. Each switch took effect within 20 s of a sync.

What layer 0 does not cover: the services cluster's subnet (the control plane endpoint lives there, so it stays
reachable, as it is for tenants), anything inside the sandbox vnet, and traffic to the internet.

### 1.3 Applied to the SB0 cluster

Stage 55 would add an Application to the lab's shared services cluster, so it did not run on the lab; its rendered
Application and the chart output were read (no CSI, no NFS objects, NodeRestriction in `admissionControllers`). The
manifests went to the SB0 cluster in the README's order: everything but `cilium-node-config.yaml` and the IPv6 refusal
in `node-setup.yaml` was already there unchanged. Results:

- `CiliumNodeConfig` merged into the agent's config (`bpf-lb-sock-hostns-only: true` in its config directory), but
  with socket LB off the agent reports `BPFSocketLBHostnsOnly: false`: a no-op on this chart, as §0.5 expected.
- The guardrail after the Cilium restart, from a gVisor sandbox: every private and link-local target dropped,
  `kubernetes` ClusterIP dropped, internet and cluster DNS open, TCP 25 dropped, 587 open.
- IPv6 check: passes on the worker; with a ULA address added on a dummy interface of the worker, node-setup refused the
  node (CrashLoopBackOff, the address in its log) and the check failed; with it removed, both passed again.

### 1.4 sudo in sandboxes: runsc `allow-suid`

`node-setup` writes `allow-suid = "true"` into the nodes' runsc config unless `RUNSC_ALLOW_SUID` is `false`
(installer: `sandbox.allow_suid`, default `true`). Without it gVisor ignores the setuid bit, and the SB8 lab drill saw
every `sudo` in the base template fail with "effective uid is not 0 ... nosuid"; the base template gives user `user`
passwordless sudo, and E2B templates and agents expect it to work. The earlier implementation runs runsc the same way
(its owner approved it for E2B parity). For ProxCloud it is the default chosen pending the owner's decision.

What it changes:

- Every setuid binary in a sandbox's image works, so any process in the sandbox can become root of that sandbox.
- The tenant gains nothing: envd already runs commands as root for whoever holds the sandbox's access token, and
  `startAsRoot` templates start as root.
- The node gains no exposure from root alone: root inside gVisor is root of gVisor's own kernel; the sentry keeps
  its seccomp filter and namespaces, and the guardrail, the VM firewall and the isolation rules see the same packets.
- What it does widen: code that got in as `user` (a compromised dependency, a prompt-injected agent) can start an
  escape attempt from root inside the sentry instead of from an unprivileged user.
- It is a node-wide runsc setting, so it also applies to the template build and snapshot pods on the sandbox nodes,
  not only to sandboxes. That widens nothing there: the build (kaniko) already runs as root.

Setting it off: `sandbox.allow_suid: false` and stage 55, or `RUNSC_ALLOW_SUID=false` in the DaemonSet; node-setup
rewrites `/etc/containerd/runsc.toml` and restarts containerd. New sandboxes pick the change up; running ones keep
theirs.

## 2. Layer 1: the VM firewall on the workers (SB2b)

Layer 0 (§1.2) sees the traffic a node routes, and on a node where `net.bridge.bridge-nf-call-iptables` is 1
(Proxmox's legacy firewall sets it, and a node moved to nftables keeps it until its next boot) also the frames switched
between two guests of one bridge. None of its rules has the sandbox subnet as both source and destination, so traffic
inside the sandbox vnet is not its to decide either way. Layer 1 sees every frame a worker sends or receives, frames
switched inside the sandbox vnet included, and pins the worker's source address. The portal applies it, not the
installer: the sync job's pass over each Proxmox provider (`syncjob.reconcileSandboxWorkers`, `pve.StartSandboxPass`)
fences every VM of the provider's sandbox pool on every cycle, so a new worker, a replaced one and a hand edit all come
back to it.

### 2.1 What a worker may do

Options on each worker: `enable`, `ipfilter`, `macfilter` on; `policy_in` and `policy_out` `DROP`; `dhcp`, `ndp`,
`radv` off. Every NIC gets `firewall=1`. The rules live in one cluster security group per generation, `sbx<pool
hash><content hash>`, which is the VM's only rule. Every rule in it ACCEPTs:

| Direction | What | Where |
|---|---|---|
| out | TCP to the API port and 8132 (konnectivity) | the sandbox control plane's address (the provider kubeconfig's server) |
| out | UDP and TCP 53 | `sandbox.dns` only |
| out, in | UDP 8472 (Cilium VXLAN), TCP 4240 and ICMP (Cilium health), TCP and UDP 7946 (MetalLB), TCP 10250 | the other sandbox workers (IP set `<group>-n`) |
| in | TCP 10250 | `sandbox.kubeletSources` (the services cluster's nodes) |
| in | TCP 443 (`config.sandbox.proxy.port`) | the entry appliance's vnet address only, to `sandbox-proxy`'s MetalLB address (`config.sandbox.proxy`, SB4) |
| out | TCP 443 (`config.sandbox.registry.port`) | the sandbox registry's address only (`config.sandbox.registry`, SB6a, §6.4) |
| out | TCP on every port but 25, UDP, ICMP (three rules; no other IP protocol) | IP set `<group>-o`: `0.0.0.0/1` and `128.0.0.0/1` minus the private, CGNAT, link-local, multicast and reserved ranges, the management networks, every address a PVE node holds on any interface (uplinks, bonds and VLANs too), the sandbox's own SNAT address, `blockedCidrs`, the tenant pool, the sandbox subnet itself (its gateway is a PVE node) and the control plane address |

Nothing else comes in: there is no rule for a tenant, for the services cluster beyond the kubelet, or for anyone on the
internet, except the entry appliance, which may reach `sandbox-proxy`'s address on 443 (SB4, §4.3).

The registry, build bucket and portal rules open one address and port each, and such an endpoint may sit on a
management network, which layer 0 (§1.2) drops from the sandbox subnet before the exit node's SNAT. So the cluster
isolation set also holds a TCP `ACCEPT` from `sandboxCidrs` to exactly each of these `address:port`, above its sandbox
`DROP`s (`ExternalService.PVESandboxEndpoints`), and the isolation release gate reads them as part of the exact set.
Only a management-side endpoint is opened: one inside the tenant pool or an operator-blocked range (`blockedCidrs`)
is left out (and logged), so a misconfigured endpoint can never open a tenant's network to the sandboxes.
Without it the lab's build bucket (10.88.0.41:9000) answered nothing to build and snapshot pods: every fetch timed out
on connect (127 s per attempt) while the VM firewall said yes, so no snapshot was ever assembled. The fetch steps now
give up a connect after 10 s.

- **Why the kubelet between workers.** Kamaji starts the konnectivity server with the default proxy strategy, so
  exec and logs for a pod on one worker can leave through the agent on another. The kubelet still wants an API server
  credential.
- **Why no TCP 25.** A sandbox pod never reached port 25 (the guardrail's deny). The worker itself did: its one
  internet rule took every protocol and port, so code on the host network, or code that left gVisor, could deliver
  mail directly from the site's address (found on a lab on 2026-11-26). The rule is now three ACCEPTs, TCP `1:24,26:65535`,
  UDP and ICMP, and still no DROP: a tenant gets submission (587, 465) to a relay and no direct SMTP. A site upgraded
  from a release before gets the new generation at the first provider sync, as for any changed rule set.
- **Why all ACCEPT.** The policies drop, so no rule order matters and no partial state opens anything: a missing rule
  drops more. A changed rule set is a new generation. Its sets and group are built while nothing references them, each
  worker then gets the new reference before the old one is removed (for that moment it allows the union of two
  complete sets), and the old generation is deleted once no worker holds it. A generation that a worker uses and that
  differs from what the portal would build is not rewritten in place: the pass fails with `ErrSandboxDrift` and clears
  no worker for tenants. A PVE node that does not report its networks also stops the pass, so a new generation never
  denies less than the one the workers hold.
- **Why node addresses and the SNAT address.** The management networks are the bridges with a gateway; a node's PVE
  API and ssh also listen on its other addresses, and the SNAT address sits on a dummy interface PVE does not list. On
  a site where those are public, the internet set would have let a worker reach them.
- **Address pinning.** `ipfilter-net0` admits the worker's address and the MetalLB range (any worker may answer for a
  VIP). Before the worker's Node exists, the filter admits the whole worker range. The Node's `InternalIP` is the
  kubelet's to write, so it is trusted only while the worker still has its unsecured taint, and then pinned: an address
  the set already holds is never replaced by a later claim, and once the taint is off the Node is not read for it at
  all. The set counts as pinned only when it holds a single worker-range entry and that is a host: the range itself can
  end in a host (`.10-.20` is `.10/31 .12/30 .16/30 .20`). A NIC off the sandbox vnet gets an empty filter, which drops every
  IPv4 frame it sends. `macfilter` keeps the NIC's own MAC.
- **IPv6.** No IPv6 rule: the policies drop it.
- **Spoofed ICMP errors.** PVE's nftables bridge chain accepts ICMP and ICMPv6 error types (destination unreachable,
  source quench, time exceeded) in `vm-out`/`vm-in` before the per-NIC checks, so `ipfilter` and the DROP policy never
  see them (lab, PVE 9.2). A worker could send them with any source to PVE host input and the other workers (routed ones
  only survive a tracked flow). Its `pre-vm-out` also accepts conntrack established/related before `ipfilter`, so a
  forged packet that matches a flow tracked on the node's bridge passes too. The host guard (§2.6) closes both: a host
  nftables chain on every node, ahead of PVE's, drops any IPv4 frame leaving a sandbox worker's tap whose source is
  outside its `ipfilter`.

### 2.2 The unsecured taint

The node group gives every worker `proxcloud.io/unsecured=true:NoSchedule` at join (`templates/sandbox-cluster.yml.j2`),
and NodeRestriction keeps the kubelet from removing it. The pass removes it only when all of these hold: the firewall
was read back in place in this pass, the filter is pinned to exactly the address the Node reports, and the Node is at
least `unsecuredMinAgeMinutes` old (default 20: CABPK's bootstrap token TTL is 15 minutes, and a token it refreshed
just before the Node registered lives a little longer; by then the join token on the worker's own disk is dead, §0.6).
A Node the pass cannot match to a VM of the pool keeps the taint. With the datacenter firewall off PVE enforces no VM
rule at all, so the pass still writes every worker's firewall but reads none back as in place
(`ErrSandboxUnenforced`).

The taint also comes back. A worker already cleared that a later pass fails on, finds not in place (the datacenter
firewall off included), or whose filter no longer admits exactly its Node's address (the pin lost, or the Node now
naming another address) gets `proxcloud.io/unsecured:NoSchedule` again, and the next pass treats it as new. The effect
is `NoSchedule`: pods already there keep running. DaemonSets that tolerate every
taint (Cilium, `node-setup`) run before, and so does Cilium's operator: the template gives it the cluster's two taints
to tolerate (`ciliumOperatorTolerations`, cluster chart 0.1.20). It has to: every worker joins tainted, the operator
registers Cilium's CRDs, and stage 55 waits for Cilium's agents and for Ready workers, which need them. Cilium 1.18's
operator tolerates only a short list of its own, and without the value it is never scheduled (found on the platform's
sandbox cluster, v0.12.0-rc.2; this path was read, not run again). The template also holds the operator to the
system group (`ciliumOperatorNodeSelector`, §4.5), so it starts on a system worker that is still tainted and never
on a sandbox worker. CoreDNS, the agent-sandbox controller, konnectivity's agent and MetalLB's speaker schedule
after, which is why stage 55 no longer waits for the controller. MetalLB's controller schedules after too, on the
system group alone (`proxmox.metallb.controllerNodeSelector`, §4.5), and so does the agent-sandbox controller.

### 2.3 Its own egress address (D14)

`sandbox.network.snat` is required with the sandbox on. Stage 55 puts it on the zone's exit node (one exit node, or
`exitnodes-primary`; root ssh to it through the inventory group `pve`) as an ifupdown2 dummy interface in
`/etc/network/interfaces.d/proxcloud-sandbox-snat`, whose `post-up` inserts `SNAT -s <subnet> -o <uplink>
--to-source <address>` above PVE's own rules, and whose `pre-up` (so the address is never up without it) drops every
new connection to the address in `INPUT`: otherwise the exit node's PVE API and ssh would answer on it, from the
internet and from the sandbox. Replies to the SNAT are not new connections. It then turns the subnet's PVE `snat` off and deletes the rules PVE left
behind. With the interface down the subnet's traffic leaves with its private source, which an uplink drops: it never
falls back to the node's address. `snat: node` keeps PVE's SNAT to the exit node's own address, for a site with one
public address that accepts sharing it with the nodes and the portal.

Measured on PVE 9.2: every SDN apply runs `ifreload`, which runs `post-up` again without `post-down`, so the rule is
added with `-C ... || -I`. PVE did not remove its own SNAT rules when `snat` went off, and every earlier apply had added
another copy (24 copies of the node-address rule for the sandbox subnet on the lab).

### 2.4 Permissions

The portal token keeps its inherited roles everywhere except the sandbox pool, where stage 10 gives `proxcloud@pve`
and `proxcloud@pve!platform` the role `ProxCloudSandboxGuard` (`Pool.Audit VM.Audit VM.Config.Network`). An ACL on a
path replaces what the parent passes down, so on the pool and its VMs the token loses `ProxCloudPlatform`
from `/pool`: no guest agent (`VM.GuestAgent.Unrestricted`), console, disk, power, snapshot, backup
or ACL rights on a VM that runs tenant code. The CSI tokens and the services cluster's own CAPMOX token get nothing
there: `csi@pve` as a user row (its tokens are privilege-separated, so the row caps them), and `capmox@pve!capi` as a
token row — the sandbox cluster runs through `capmox@pve!sandbox`, so the services CAPMOX token never manages the pool,
and through `/pool` it would otherwise inherit `ProxCloudCAPI` (clone, config, power, migrate) on the workers. It is a
token row, not a user row, because `capmox@pve` owns the sandbox token and a user `NoAccess` would cap that too. Stage
10 reads each token's effective rights from PVE — on the pool and on every worker VM, where a stray per-VM ACL or a
group grant would hand back rights the pool-level read misses — and stops unless the portal holds the guard role alone
and the CSI and services-CAPMOX tokens hold nothing. The groups and IP sets are cluster firewall objects, written with
the `Sys.Modify` the token holds on `/`.

The pass reads the sandbox cluster with the `proxcloud-system/proxcloud-firewall` service account
(`deploy/sandbox-cluster/rbac.yaml`: nodes get, list, patch). Stage 55 turns its token into
`generated/sandbox-firewall.kubeconfig`, and stage 60 stores it as the provider's `secret.sandboxKubeconfig`, next to
`config.sandbox` (`pool`, `nodes`, `loadBalancers`, `dns`, `kubeletSources`, `snat`, `unsecuredMinAgeMinutes`; a managed
platform's run also writes `maxMachines`).

### 2.5 Measured on the lab (2026-11-07)

The SB0 cluster, with the pass run from the management host every 20 s with the portal's own PVE token (`go test
-tags sandboxlive ./internal/cloud/syncjob/ -run TestSandboxFenceLive`) and the firewall service account. No portal
stack: the provider config was a file. Probes as in §1.2 (TCP connect, 4 s timeout, "dropped" is a timeout), with no
layer 0 rule for the sandbox subnet in place, so the right column is layer 1 alone.

Permissions, `pveum user token permissions proxcloud@pve platform`: on `/pool/proxcloud-sandbox` and `/vms/<worker>`,
35 privileges before and `Pool.Audit VM.Audit VM.Config.Network` after; unchanged (35, or 33 on `/`) on a project pool
and its VMs, the sandbox vnet, the boot store and `/`. `csi@pve!gateway` and `!csi`: nothing on the worker after,
unchanged on a project pool.

| From → to | Before | After |
|---|---|---|
| Worker node namespace → NAS NFS, TrueNAS API | open | dropped |
| → PVE API on its own node, ssh on another node; PVE API on the exit node | open; refused | dropped |
| → the vnet gateway's PVE API and ssh (a PVE node's own address) | refused | dropped |
| → management host ssh, k3s API, PowerDNS API | open | dropped |
| → CSI gateways on the management host (two portals) | refused | dropped |
| → RustFS, RGW, the outer host | open | dropped |
| → DBaaS load balancers :5432 (two), another tenant cluster's control plane | open | dropped |
| → services cluster API, a services node's kubelet; the PVE API forwarder | timeout; refused | dropped |
| → a tenant VM's public and project addresses, 169.254.169.254 | timeout | dropped |
| → its own control plane :6443 and :8132 | open | open |
| → internet :443, DNS, HTTPS GET | open, ok, 200 | open, ok, 200 |
| Tenant VM → worker kubelet, ssh; a NodePort | open; refused | dropped |
| Tenant VM → worker UDP 8472, counted on the worker's tap | 5 of 5 | 0 of 5 |

No tenant load balancer appliance existed on the lab during the run: the tenant VM's public and project addresses
stood in for one (an appliance is a tenant VM with a public NIC).

Spoofing, raw UDP to 8472 from worker 1's namespace to worker 2, counted on worker 2's tap: with its own source
address 5 of 5; with another worker's address 0 of 5 (5 of 5 with `ipfilter` turned off by hand, which the pass turned
back on 8 s later); with the vnet gateway, a tenant address or a MetalLB address 0 of 5 (the last two are also refused
by worker 2's inbound rules).

Second worker: a node group with the taint added to the running cluster, the pass looping. From the PVE task log:
CAPMOX's clone and config at 16:00:50, the portal's `firewall=1` on its NIC at 16:01:04, CAPMOX's start at 16:01:06, so
the VM never ran without its firewall. Its Node registered at 16:01:54 through it, the filter was pinned to its address
at 16:02:08, and Cilium health reported 2/2 nodes and endpoints reachable over VXLAN. The pass took the taint off at
16:17:15 (Node 15 min 21 s old); konnectivity's agent and MetalLB's speaker started there, and a gVisor pod pinned to
it resolved names through CoreDNS on the first worker (VXLAN), fetched HTTPS (200), was refused the NAS, its control
plane and the first worker's kubelet by the guardrail, and answered 6 of 6 execs with two konnectivity agents up.

Generation switch: adding the kubelet rule made a new group; both workers moved to it in one pass, the old group and
its sets were deleted, and the cluster stayed Ready with exec working.

Egress (D14), SYNs from the worker to 1.1.1.1:443 seen on the uplink: before, source = the exit node's address; after
the interface file on the exit node and `snat` off on the subnet, source = the dedicated address, HTTPS 200.

Review fixes, the same pass with the fixed build (2026-11-07, ~16:50 UTC): from the management host the SNAT address
answered PVE API and ssh (open) before the `INPUT` guard and dropped both after, with the exit node's own address still
open and the worker's HTTPS still 200; `ifreload -a` left one copy of the guard and of the SNAT rule. A pass with the
cluster as it was changed nothing. Worker 2's pinned address deleted from its filter by hand: the next pass logged it
no longer fenced, put the taint back and the worker range in the filter; the pass after pinned its own address again
and took the taint off. Datacenter firewall turned off: one pass tainted both workers (`ErrSandboxUnenforced`); turned
back on, the next pass cleared both, nodes Ready, HTTPS 200.

Not run here: stages 55 and 60 (they would add an Application to the lab's shared services cluster). The exit node file
and the subnet change were made by hand with the content stage 55 writes, and the provider config came from a file.

## 2.6 Layer 1b: the host anti-spoof guard

Layer 1's `ipfilter` pins the source of every frame a worker sends — except ICMP errors and conntrack hits. PVE's nftables bridge firewall
(`table bridge proxmox-firewall-guests`) has a chain `allow-icmp` that its `vm-out` (prerouting) and `vm-in`
(postrouting) base chains `jump` *before* `iifname vmap @vm-map-out` reaches the per-guest `ipfilter` and `macfilter`
drops. `allow-icmp` accepts the ICMP error types unconditionally (v4 destination-unreachable, source-quench,
time-exceeded; v6 destination-unreachable, packet-too-big, time-exceeded, parameter-problem). So a worker can send an
ICMP error with any forged source and neither `ipfilter` nor the `DROP` policy sees it. On the lab a worker reached PVE
host input on the vnet gateway with the gateway's own address, another worker's address, a management address and an
arbitrary external address as source; routed ones to another worker only survived a tracked flow, but the host and node
addresses were reachable off-path. The same chain's `pre-vm-out` also accepts `ct state established,related` before
`ipfilter`, so a forged-source packet of any protocol that matches a flow already tracked on the node's bridge (for
example one between two other workers on that node) passes untouched. (Upstream Proxmox behaviour, PVE 9.2; a bug
report is drafted in PR #116, not filed.)

The guard closes it on the host, since the VM firewall cannot. On every node that can host a sandbox worker (the pool
spans the cluster, so every `pve` node) the installer places `/usr/local/sbin/sandbox-icmp-guard.py` and a systemd
service plus a one-minute timer (`proxcloud-sandbox-icmp-guard`). The script reads, from PVE's own cluster config
(`/etc/pve`), every sandbox-pool worker's NICs on the sandbox vnet (from `/etc/pve/nodes/*/qemu-server`, whichever node
holds the config) and that NIC's `ipfilter-net<N>` set — the worker's pinned source addresses, kept correct by the
portal's sync — and installs a host nftables chain. Every node pins every worker: a rule matches the tap's name, so it
is inert where the tap is absent and live the moment a worker migrates or is HA-restarted onto the node.

```
table bridge proxcloud-sandbox {
  chain antispoof {
    type filter hook prerouting priority -300; policy accept;   # before PVE's vm-out (priority 0)
    iifname { <sandbox taps> } icmpv6 type { … } counter drop    # IPv4-only cluster: any v6 error is spoofed
    iifname "<tap>" ip saddr { <ipfilter nomatch entries> } counter drop      # only if the set has `!` entries
    iifname "<tap>" ip saddr != { <this worker's ipfilter> } counter drop
  }
}
```

Because the chain is a base chain at an earlier priority with `policy accept`, a frame with a pinned source continues
to PVE's chain — an `accept` verdict there is not terminal for the hook. The guard mirrors `ipfilter` (a worker's own
address plus the MetalLB range, which any worker may answer for; `!` nomatch entries excluded), so it drops nothing
PVE's anti-spoof would allow; it only stops PVE's early accepts from skipping that check. An entry that is not an IPv4
address or CIDR (an alias; the portal never writes one) is left out and reported on stderr, which drops more, never
less, and cannot make the generated ruleset invalid. A NIC with no `ipfilter` set yet (the sync has not fenced the
worker) gets what PVE gives it, no pin, except that every ICMP error from it is dropped; an empty set drops every IPv4
frame, as PVE does. The counters reset every run (the table is replaced atomically each minute). The timer re-runs the script
every minute; a worker that just joined, moved node or had its firewall rebuilt is pinned well within its 20-minute
unsecured taint, so it never runs tenant code before the guard covers it. It is the installer's and not the sync's
because the portal's PVE token reaches the API only, never a node shell.

Measured on the lab (2026-11-08), raw ICMP errors (and raw ICMPv6) from a worker's node namespace to the vnet gateway
(PVE host input, a node address) and to another worker, five per type and source, counted on the receiving tap:

| Source on the forged error | To PVE host input, before the guard | After the guard |
|---|---|---|
| the worker's own address | arrives | arrives |
| a MetalLB address in its `ipfilter` | arrives | arrives |
| another worker's address | arrives | dropped |
| the vnet gateway | arrives | dropped |
| a management address | arrives | dropped |
| an arbitrary external address | arrives | dropped |
| any ICMPv6 error | — | dropped |

The cluster stayed healthy with the guard in place: both workers Ready, the `keep` gVisor sandbox Running, worker-to-
worker ping (ICMP echo, not an error type) 0% loss.

With the all-source pin (review follow-up, same day): the ICMP drill above gave the same result, and 80 forged UDP and
TCP packets (sources another worker, the gateway, a management address, an external address) from worker 1 to the
gateway all hit the guard's drop counter on its tap. The established-flow bypass itself needs two workers on one node,
which the lab (one per node) does not have; the guard drops those frames by source before PVE's chain runs, whatever
their conntrack state. The script, env file, service and timer are installed on all three nodes (pve1 included, which
hosts no worker today), and the generated ruleset passes `nft -c` with nomatch and alias entries.

Not run here: the installer stage (it would touch the lab's shared services cluster); its guard tasks were applied by
hand with the files and content stage 55 writes. Stage 10's per-VM checks see worker VMs only on a re-run after stage
55 built the cluster.

## 3. Tenant API, billing, quota, suspension and release gates (SB3)

### 3.1 The native API

On the project cloud routes (`/api/v1/project/{id}/...`), for a project attached to a sandbox provider:

| Call | What |
|---|---|
| `POST /cloud` `{type: SANDBOX, data: {template, name?, cpu?, memoryGiB?, timeoutSeconds?, gpu?, env?, metadata?, network?, allowPublicTraffic?}}` | Create. A create that names no service goes to the project's first enabled sandbox provider. The call waits until the sandbox is Ready and answers 200 with the row (`RUNNING`); one that does not become ready in time is a 503 (below). A create whose GPU, CPU or memory request cannot fit the free capacity of any eligible sandbox node now is refused at once with 409, naming the shortfall, and writes nothing (below). `cpu`, `memoryGiB` and `timeoutSeconds` left out take the template's size and the provider's default timeout; an explicit 0 is refused (400). `allowPublicTraffic` defaults to true: whoever knows the host name `<port>-<id>.<domain>` reaches the sandbox's ports (the id is 64 random bits); with `false` every application port asks for the traffic token of `GET_ACCESS` (section 4.1) |
| `POST /resource?type=SANDBOX` | List, read through the cluster (a sandbox goes `RUNNING` in seconds and ends at its time limit) |
| `DELETE /cloud/{id}` | Delete the Sandbox CR (its pod goes with it); the row ends now (`DELETED` with its end) and the next read archives it |
| `POST /cloud/{id}/action` `EXEC {cmd \| command[], stdin?, timeoutSeconds?}` | Run one command and wait: `{stdout, stderr, exitCode, truncated}`. At the timeout (default 60 s, at most 600) the call answers 504; on a sandbox runtime that has `sandbox-init -exec` the command and its process group are killed first; a process that left the group (`setsid`, `setpgid`, for example a command under `timeout` in a shell line) is not. `errors.details` holds what the command wrote until then (below), except when a process that left the group holds the command's output: that call answers 504 5 s past the timeout with no `errors.details` |
| `GET_LOGS {tailLines?}` | The newest lines of its output (default 200; at most 2000, larger values are capped) |
| `GET_ACCESS` | How to reach its ports (SB4): `{domain, host: "{port}-<id>.<domain>", trafficAccessToken?}`, read from the live sandbox; 409 when the provider publishes no ports (`config.sandbox.domain` unset) |
| `SET_TIMEOUT {timeoutSeconds}` | The end moves to now plus that (keepalive or shorten), within the provider's maximum |
| `SET_NETWORK {network: {allowInternet?, allowOut?, denyOut?}}` | Replaces the outbound rules of a running sandbox (below). `network` must be an object; `{}` is the open internet. 400 without it: a call that names no rules never opens anything |
| `REFRESH` | The live state |

**Outbound rules (`network`).** The create and `SET_NETWORK` take the same block, and the row carries it back as
`data.network` (absent when no rules were set: the open internet). It is the engine of the E2B-compatible API
([e2b-compat.md](e2b-compat.md)); for the same rules both creates render the same policy.

| Field | Meaning |
|---|---|
| `allowInternet` | `false`: the sandbox reaches only `allowOut` (and the cluster DNS). Omitted or `true`: the open internet, minus `denyOut` |
| `allowOut` | IPv4 addresses, CIDRs or domains (`example.com`, `*.example.com`). With `allowInternet: false`: the only destinations. On the open internet: an address or CIDR that lies inside a `denyOut` range stays reachable (a hole in that deny); any other entry changes nothing |
| `denyOut` | IPv4 addresses or CIDRs that are blocked on the open internet. `0.0.0.0/0` is the SDK's spelling of `allowInternet: false`; the two together with `allowInternet: true` are refused |
| `dnsServers` | Resolvers a sandbox with a domain in `allowOut` may ask directly, on port 53 (UDP and TCP) only. Default `8.8.8.8` |

At most 64 `allowOut` and `denyOut` entries together, counting the one that `allowInternet: false` stands for. A field
the block does not know is refused (400), on the create too: a misspelt `allowInternet` must not start a sandbox with
the open internet. A rule the policy cannot carry is refused (400) and never stored, so the row shows only rules
that are in force: a `denyOut` entry beside `allowInternet: false` (everything outside `allowOut` is blocked
already, and an `allowOut` range that contains it would win), and a domain in `allowOut` beside a `denyOut` list on
the open internet (a deny has exceptions by address only). The E2B-compatible API accepts both shapes as E2B does and
enforces them the same way: there the deny has no effect, and the domain does not lift a deny. What the rules do
not do:

- A domain rule allows the **addresses** the name resolved to, not the name: another site on the same address is
  reachable too. `*.example.com` matches one label (`a.example.com`), not `example.com` and not `a.b.example.com`.
  Names are learned from lookups through the cluster DNS only.
- The cluster DNS answers every name whatever the rules say, so neither an allow list nor "no internet" stops data
  from leaving through DNS lookups.
- IPv4 only. Private, CGNAT and link-local ranges stay unreachable whatever `allowOut` says (the guardrail).
- `SET_NETWORK` changes the rules for new connections. Whether a connection that is already open is cut is not
  promised either way.
- A sandbox made before this change keeps the policy it was given (its resolvers on every port) until its rules
  are set again, it is resumed from a pause (a resume writes the policy again from the stored rules), or it is
  created anew.

A DISABLED or deleting project cannot change rules (409): `SET_NETWORK` is not a read and lowers no usage.

Errors: 409 for a DISABLED or deleting project or a create the free capacity cannot fit (below), 403 for a SUSPENDED billing profile, 503 while the provider is
`DISABLED` (what runs may finish: logs, delete), while a release gate does not hold or the cluster is unreachable, 429 over the project quota or the cluster ResourceQuota, 400 for a bad request,
404 for a sandbox of another project (every action and delete needs a row the project owns, and the service checks
the sandbox's project labels again).

**Capacity before create (409).** Before any runtime pin is committed or the Sandbox CR is written, the create
reads the cluster's Nodes and Pods and refuses with 409 what cannot be placed right now (a managed template create
that is refused leaves no pin, owner or operator hold behind): a GPU request that fits no single node of its model
(`not enough free GPUs: …`), and a CPU or memory request that fits no eligible sandbox node
(`not enough free capacity: 8 CPU and 16 GiB requested; the most free on one sandbox node is 4 CPU and 8 GiB`, or
`no sandbox nodes are available`). An eligible node is Ready, not cordoned, and tainted only with what a sandbox pod
tolerates (`proxcloud.io/sandbox` through the RuntimeClass in shared mode, `nvidia.com/gpu` for a GPU sandbox); in
shared mode it must also carry `node-restriction.kubernetes.io/proxcloud-node-group: sandbox`, and a GPU sandbox
needs a node of its model (`node-restriction.kubernetes.io/proxcloud-gpu`). A node's free CPU and memory is its
allocatable less the requests of the pods on it that are neither finished, terminating nor unschedulable. A node
whose status reports no allocatable CPU or memory cannot be judged and is left out of the fit; when no eligible
sandbox node can be judged (or the Nodes or Pods cannot be read), the check is skipped and the create goes on as
before and waits as `Pending`. The check is advisory: concurrent creates may all pass and their pods then wait
`Pending`, and the scheduler stays the authority. On a shared cluster the portal lists the pods of the tenant
namespaces alone, so the DaemonSets outside them are not counted. The same 409 is answered by the E2B-compatible
create.

**Where the sandbox machines autoscale** (a managed platform's sandbox group with a maximum,
[managed-services.md](managed-services.md); the run writes `config.sandbox.maxMachines` on the Proxmox provider that
holds the machines), a CPU or memory request that fits no machine is let through instead when one machine more would
take it: the group has fewer machines than the maximum, counted in any state, and an empty machine of the largest size
among them holds the request. An empty machine holds its allocatable CPU and memory less the requests of its own
DaemonSets' pods; on a shared cluster, where the portal does not see those pods, less one core. A request for all cores
of a machine therefore never waits: it is refused. The pod then waits, which is what makes the autoscaler add a machine. A new machine takes
sandboxes only after its fence time (section 2.2), so that create still ends after the 120 s of the scheduling phase,
with `503 sandbox startup scheduling: no sandbox machine has room yet; one more was asked for and can take up to 45
minutes to open. Try again later`; its sandbox is deleted and not billed. At the maximum, for a larger request and for a
GPU the answer is the 409 above. A create from a managed template has committed its runtime pin before it waits: when it
ends with 503 the pin stays, in state `unknown`, one for each try. A resume or a fork that finds no room also makes the
autoscaler add a machine; its 503 says that one may be on its way. While a platform run is still writing a new maximum, and
while an upgrade has the autoscaler paused, the 503 names a machine that nobody asked for yet: trying again later works
there too. A machine with a running sandbox is not removed, whenever the sandbox was started: the autoscaler runs with
`skip-nodes-with-custom-controller-pods`, and the controller of a sandbox's pod is its `Sandbox` object. **Not run on a lab
yet.**

A create that does not become ready within the provider's startup budget (`config.sandbox.startup`: 120 s to find a
node, 720 s to pull the image, 600 s to become ready, 900 s in all by default) answers 503 with the phase it stopped
in and a fixed reason for it, for example `sandbox startup scheduling: waiting for a schedulable node; check size,
GPU and pool capacity`. A start that cannot succeed (for example an image reference that is not valid, or a container
that exits, also one that Kubernetes waits to start again: `CrashLoopBackOff`) gets the same 503 at once, without
waiting for the budget. The reasons never carry a Kubernetes message and never point at the sandbox's logs: before it
answers, the create deletes the sandbox and its row, and the 503 carries no id.

The delete is tried up to three times (1 s, then 2 s apart, within 30 s). When none reaches the cluster, the sandbox
stays in the list (`PENDING`) until it is deleted or ends, and it is billed like any other from the moment it becomes
ready. Billing starts at Ready (section 3.2): a sandbox whose Ready the create did not store is not billed, also when
it turns ready in the moment the create gives up, or when a check after Ready fails first (for example the runtime pin
check of a template built in the project). One whose Ready the create stored before a later step failed (for example
the read of its access on the SDK-compatible create) is billed one minute.

A sandbox that is deleted while its create still waits answers 503 `sandbox startup control-plane: sandbox
disappeared during startup`, on this route and on the SDK-compatible one.

**`cpu` is a limit on CPU time, not a number of processors.** It is the CPU request and limit of the sandbox's
container, and `node-setup` sets no CPU count for runsc (`runsc.toml` holds `platform` and `allow-suid` only), so what
`nproc` shows in a sandbox is runsc's default and need not equal `cpu`: in the pinned release (`RUNSC_VERSION`
20261116.0 in `node-setup.yaml`) that default (`cpu-num-from-quota`) is the limit rounded up, never fewer than 2 and
never more than the node has, which makes 2 of `cpu: 1`. Read from runsc's source at that release (a sandbox created
with `cpu: 1` showed 2 on a test site): check it again when the pin moves.

**A command that reaches its timeout is killed, on a sandbox runtime that has `sandbox-init -exec`.** The exec API
of Kubernetes ends a call without ending its process, so on such a runtime `EXEC` runs the command under
`sandbox-init -exec <timeout>` (the helper every sandbox mounts at `/.proxcloud`): at the timeout it kills the
command's process group, and the call answers 504 with `errors.details: {stdout, stderr, truncated}`. A process that
left the group is not killed and goes on running: one started with `setsid`, one that called `setpgid`, and, with no
intent of the caller, a command under `timeout` in a shell line (the `timeout` of GNU coreutils gives its command a
process group of its own when the shell started it as a child). A process the command started in the background and
that stayed in the group lives on only when the command itself ends in time. A command that itself exits 124 at the
very limit reads as killed. A process that left the group and holds the command's output keeps the call open until
5 s past the timeout, and that 504 carries no `errors.details`.

Whether the runtime (`proxcloud-sandbox-runtime`, section 5.3) on the sandbox's node has the mode, the portal asks
once per sandbox, before its first command, with `sandbox-init -ready -exec`: a question that carries nothing of the
caller and that every runtime answers without side effects (an older one with its ready check or with "unknown
arguments"). The answer is kept on the Sandbox (`proxcloud.io/exec-kill`). Where the runtime is older, the command
runs as before this mode existed, once: the call answers 504 at the timeout without output and the command is not
killed. A sandbox keeps its answer until it ends, so a node that gets the newer runtime kills for the sandboxes that
start their first command after that. A question that gets no answer in 5 s is a 503 (nothing ran; retry); one that
fails otherwise, or ends with an exit code that is no answer, is not kept: that command runs as on an older runtime
and the next one asks again.

A runtime put back to one without the mode under a running sandbox answers the wrapped command with "unknown
arguments" and runs nothing. That `EXEC` is a 503 (retry), the kept answer is dropped, and the next one asks the
runtime again and runs as on an older runtime. A command that itself writes that line and exits 2 gets the same 503
once. A runtime from before 2026-11-08 has no such answer (it starts a second init for any mode it does not know):
do not put one back under sandboxes that run.

Where a node's runtime comes from: on a site the installer set up, `sandbox.runtime_image` of stage 55 (its default
follows the release, so `make upgrade` to a release with the mode rolls it); on a managed platform, `images.runtime`
of the sandbox chart, which node-setup copies to every sandbox node. Sandbox chart 0.2.3 and older pin the build of
`d26edd2e` (2026-11-22), which lacks the mode and has the "unknown arguments" answer; 0.2.4 pins the build of
`e039f984`, which has it. 0.2.4 is published (the tag `proxcloud-sandbox-v0.2.4` on `main`, 2026-12-10) and pinned
by the platform BOM of 0.15.0-rc.1 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2 and 0.2.3). A platform gets the mode on its nodes
from the apply of a BOM that pins 0.2.4: node-setup rolls one node at a time, and the kill starts with the sandboxes that run their first command after their node has
the new runtime. Back to 0.2.3 is the rollback above (a 503 once per sandbox that had the mode), never to a runtime
from before 2026-11-08. 0.2.5 pins the build of `a87bff35`, the same runtime built with Go 1.27.5; it has the mode as
0.2.4 does (§4.1, the move to 0.2.5). 0.2.5 is published (the tag `proxcloud-sandbox-v0.2.5` on `main`, 2026-12-11)
and pinned by the platform BOMs of 0.15.0-rc.2 to 0.15.3 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2, 0.2.3 and 0.2.4). 0.2.6
pins the same builds; it changes only the warming deny-all policy (§4.1, the move to 0.2.6) and is pinned by the
platform BOMs of 0.16.0-rc.1 to 0.16.1 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2, 0.2.3, 0.2.4 and 0.2.5). 0.2.7 pins the same
runtime and is pinned by the platform BOMs of 0.17.0-rc.1 and 0.17.0.

### 3.2 Billing

`sandbox` is billed per minute from the moment the sandbox was Ready (`runningSince`, never the create: an image pull
is not the customer's) to its end, rounded up to whole minutes, at least one. The engine bills every clock minute an
item spans, so the billed window starts at the minute `runningSince` falls in and is that many minutes long: from
`runningSince` itself, a 39 s sandbox started at :07 would span two clock minutes. Attributes: `vcpus`, `ram_gb`,
`gpu_count`, `gpu_model`, `template`, `status`, `display_name`. The start is recorded by any read that sees the pod
Ready: the minutely `sandboxStateSync` (at :10, before the charge at :30), the client list, an `EXEC`, a delete. An
ended row is `DELETED` with its end and archived; the charge rates archived rows of the cycle to their end. A
sandbox can start and end between two reads: a row that ends without ever being read Ready is billed from the last
read that saw it pending (`seenPendingAt`, else its create, marked `runningSinceAssumed`), so a short sandbox is
never free and one that never started pays at most about a minute. `sandbox_snapshot` is per stored GB-hour (`size_gb`), written by pause and snapshot (section 8.4). The seed's rules for both
are named `PLACEHOLDER ...`: the CPU + RAM rule holds the default price decided on 2026-11-28 all the same ([pricing-rate-card.md](pricing-rate-card.md#sandbox-cpu--ram-modelled-on-aws-lambda)), the GPU and snapshot rules hold placeholders until a rate is signed. The worker VMs sit in the platform's pool and bill nobody.

**The rules must be in the price plan, and not every setup puts them there.** `deploy/seed/seed-operator.py` adds the
three sandbox rules: CPU + RAM at the default price, GPU and snapshot at placeholders. The Platform setup defaults of
the operator console (the path of a Compose install) do not:
their plan has no rule of resource type `sandbox` or `sandbox_snapshot`. A sandbox that no rule matches is charged
nothing, with no error and no log line. Before a sandbox provider goes live, open **System**, **Price plans** and
check that the plan has a `sandbox` rule at the rate you mean (or at 0). A managed platform's sandbox provider is
refused "live" without one ([managed-services.md](managed-services.md#the-sandbox-provider)); a provider of this
installer path is not checked.

### 3.3 Quota (D10)

Project quota keys `sandboxes`, `sandboxVcpus`, `sandboxRamMb`, `sandboxGpus`, on the project's quota document (admin
Projects → Quota). Each absent key falls back to the provider's `config.sandbox.projectQuota`, then to 5 sandboxes,
16 vCPU, 32768 MB, 0 GPU: never to unlimited. A create is checked against the sandboxes the cluster runs for the
project (not the cache), and the namespace ResourceQuota carries the same numbers as the backstop for two creates at
once. The provider's per-sandbox limits (`config.sandbox.limits`: 8 vCPU, 32 GiB, 1 GPU by default) apply first.

### 3.4 Suspension (D9)

Create, `EXEC` and `SET_TIMEOUT` pass `refuseNewUsage` (`cloudAction`'s allow-list from #84 refuses `EXEC`,
`SET_TIMEOUT` and `REFRESH` for a DISABLED project) and then the billing profile check, which covers the moment between a
profile's suspension and the walk that disables its projects. List, `GET_LOGS` and delete stay open. On a suspension
(and an operator's disable through the same walk) `billingCloudSuspender` deletes every running sandbox of the
project and ends every row (also one whose sandbox was already gone, since a DISABLED project is not synced);
paused sandboxes and snapshots are kept and keep billing, but none can be resumed, forked or woken (section 8.5); a
resume of the profile brings none back by itself. An operator's disable deletes them once, with
no retry pass. A create already past the gate when the profile is suspended can survive until the next dunning pass;
it is billed. A provider set `DISABLED` stops new usage (create, `EXEC`, `SET_TIMEOUT`) but deletes nothing. On a
provider with no placement (section 3.5) the walk ends the rows and asks no cluster.

### 3.5 Project deletion

Teardown handles sandboxes first: every row's sandbox is deleted, the row ended and archived, then the project's
`sb-<project>` namespace is deleted. Each sandbox is read before it goes, so its archived row carries its start. A
failure on either keeps the project `DELETE_IN_PROGRESS`, so the deletion job retries. A deleting project is not
charged, so the time between the delete request and the teardown is not billed.

**A provider whose cluster does not answer.** The teardown never calls a project deleted over a cluster it could not
ask: a 401, a 403 or no answer keeps the project `DELETE_IN_PROGRESS` and the API log says why
(`teardown: delete sandbox`, `teardown: delete sandbox namespace and templates`). The namespace may still run the
tenant's code.

**After sandboxes were switched off on a managed-services platform.** The off deletes every sandbox machine, and
with placement `shared` the projects' `sb-<project>` namespaces before that. When the last machine is gone the run
takes the provider's identities off its row and writes `config.sandbox.offSince`. A provider with that mark and no
`secret.kubeconfig` has no placement: nothing of it is on a cluster. For such a provider:

- the project teardown ends and archives the project's sandbox rows and asks no cluster, so an attached project is
  deleted at the next sweep;
- the sandbox read (every minute for an enabled project) and a suspension do the same for the rows that are left;
- a row ends at its `shutdownTime` if that came first, else at `offSince`, and its charge ends there;
- the provider cannot be set live, and the registry prune passes it over.

A project stays attached to the disabled provider (no route detaches one in this release) and is served by the same
row again once sandboxes are built: the next build stores a new kubeconfig and takes the mark off. Until its first
create the project has no namespace on the new placement, and its list is empty. The rest is in
[managed-services.md](managed-services.md#sandboxes-on-the-platform), "Switching sandboxes off".

### 3.6 Release gates: how the portal checks each

A sandbox provider names the Proxmox provider of its workers (`config.sandbox.proxmoxServiceId`): that provider's
sync fences them (section 2), and the gates read through its PVE token and its sandbox kubeconfig (the
`proxcloud-firewall` service account). Both kubeconfigs must name the same API server. The provider can be stored
`DISABLED` at any time; create or update leaving it live answers 409 with each failing gate, and
`POST /admin/service/{id}/sandbox/release-check` (the provider page's "Check release gates") shows all three. Every
create, `EXEC` and `SET_TIMEOUT` checks them again (one verdict per provider kept for a minute; no checker or any
failure refuses). A function's wake is the one caller that does not wait for an expired verdict that held: it goes
through on it while the gates are checked beside it ([managed-functions.md](managed-functions.md#scale-to-zero-and-wake)). Fail closed is platform-wide: one PVE node that does not report its networks, a firewall
generation roll or a Node address change fails a gate, and every create and exec on that provider is refused until
the next check passes (up to a minute after it holds again).

One roll fails no gate: a registry that is opened to workers that run. A worker that carries the same rules without the
opening for `config.sandbox.registry`, alone or beside the current ones, passes. Every rule is an ACCEPT, so it is closed
tighter than the settings say, never wider. A fence check that does not hold is made once more, from the provider's
settings on, before it refuses: they and the machines are not read at one moment.

| Gate | How the portal checks it |
|---|---|
| NodeRestriction on the sandbox cluster's API server | Impersonating the node `system:node:proxcloud-noderestriction-probe` (group `system:nodes`), it asks the API server for two dry-run creates of that node's own Node: plain, which the Node authorizer allows (so the identity works), then with a `node-restriction.kubernetes.io/` label, which only NodeRestriction refuses (`is not allowed to set the following labels`). Holds only when the first passes and the second is refused that way. Admission runs on dry runs; nothing is stored. The firewall service account may impersonate that one user and that group, nothing else (`rbac.yaml`), and a ValidatingAdmissionPolicy in the same file refuses that identity every write that is not a dry run (Kubernetes 1.30+), so a leaked token cannot register the probe Node |
| Isolation DROP for the sandbox CIDR | With the portal's token: the datacenter firewall is on, and this portal's rules in the cluster firewall are exactly, and enabled, the set `ReconcileIsolation` writes with `network.sandboxCidrs` (tenant pool to the sandbox network, sandbox network to the pool and the blocked networks, `forward` and `in`) |
| The SB2b fence on every worker | Read-only with the portal's token: PVE enforces VM firewalls, the current generation's IP sets and group hold exactly what the pass writes, and every Node without the `unsecured` taint (a tainted one takes no tenant pod, and NodeRestriction keeps the kubelet from dropping the taint) is a VM of the sandbox pool whose firewall reads back as the pass leaves it, with its filter pinned to the address the Node reports. A Node the cluster autoscaler is removing (cordoned, with its taint `ToBeDeletedByClusterAutoscaler`) is not asked: it runs no sandbox and its VM is about to go. At least one worker must be open |

### 3.7 Measured on the lab (2026-11-08)

A compose stack on this branch (scheduler off, jobs by trigger), its Proxmox provider with the SB0 cluster's pool,
`sandboxCidrs` and the firewall service account's kubeconfig, and a sandbox provider stored `DISABLED`; two tenant
projects. The portal reached the sandbox API server through a lab host forward.

- The stack's own fence pass changed nothing on the workers (same generation as the SB2b hand pass).
- Release check: isolation held, fence held ("2 worker(s) open ... pinned"), NodeRestriction did not: the firewall
  service account had no impersonation right, because applying this branch's `rbac.yaml` to the SB0 cluster was
  refused by the session's permission check. The same probe with the cluster admin's credential: the plain dry run
  passed, the labelled one was refused by NodeRestriction (`node "proxcloud-noderestriction-probe" is not allowed to set
  the following labels`). One of the stack's sandbox DROP rules disabled by hand: the isolation gate failed (`rule 12
  ... is disabled`); re-enabled. The provider page in a browser showed the three answers.
- Going live (`PUT status PUBLIC`): 409 with the NodeRestriction reason; the row stayed `DISABLED`.
- Attach to both projects: `sb-<project>` with the tenant label and the ResourceQuota (5 pods, 16 CPU, the lower of the
  provider cap and the quota for memory). A sandbox create: 503 "not available" (fail closed on the gate), nothing
  on the cluster. Profile suspended: project `DISABLED`, create 409, list 200; resumed: `ENABLED`, create 503 again.
  The other tenant: 404 on the project. Project deleted now: its namespace gone.
- Not run: anything with a running sandbox (console create, exec, logs, timeout, delete, quota refusal, suspension
  deleting a running sandbox, the minutely charge, a cross-tenant action on a sandbox id). They wait for `rbac.yaml`
  on the SB0 cluster; the service-level create, exec, logs, timeout and delete ran there in SB1.

After review (same day): the dry-run-only policy passed a server-side dry run on the SB0 cluster (v1.35); applying
it was refused by the session's permission check, so its effect is not measured. The fixes below are covered by
`test/integration/sandbox_test.go` (handler on Postgres, in-memory sandbox cluster) and
`cmd/api/suspension_walk_test.go`; still not run live.

### 3.8 Measured on the lab, with the RBAC applied (2026-11-08)

The same kind of stack from main after #117 (scheduler off, jobs by trigger), its own pool prefix, the SB0 cluster with
this repo's `rbac.yaml` applied; two tenants. Fixes from this run are in the same PR and were measured again on it.

- Release check in the operator console: all three gates held. Status set `PUBLIC` in the console: stored.
- Client console (headless Chromium): create (Running in about a minute, ends in 1 h), Run command (`6*7` = 42, kernel
  `4.19.0-gvisor`, uid 0), Logs, Extend by 1 hour (ends in 2 h), delete; the quota refusal shows its message.
- API: create, `EXEC` (`cmd` with exit code 3 kept; `command` with `stdin`), `GET_LOGS` (a line written to the
  container's stdout), `SET_TIMEOUT` (moved the end; 99999 s: 400 out of range). The other tenant: 404 on `EXEC`,
  `GET_LOGS` and delete of that id in its own project, 404 on the project. Quota `sandboxes: 2` with two running: 429;
  `sandboxVcpus: 2`: 429, and the namespace ResourceQuota followed the change.
- Profile suspended with two running: both deleted, rows `DELETED` with their end, project `DISABLED`, create 409;
  resumed: `ENABLED`, a create runs. Project deleted now with a running sandbox: namespace gone, row archived with its
  start and end. Provider `DISABLED` in the console: create, `EXEC`, `SET_TIMEOUT` 503, `GET_LOGS` and delete work.
- Billing: a 39 s sandbox no read saw running (the controller removed it at its limit) was archived by
  `run-sandbox-state` with an assumed start and billed; a 9 min one and a 4 min 50 s one were rated while running and
  after their end.

Bugs found and fixed:

- Every ended sandbox paid one minute too many (the 39 s one 2, 9 min 10, 4 min 50 s 6), for two reasons: the window
  started mid-minute, so it spanned an extra clock minute; and a row deleted after a charge's cycle timestamp but
  before that charge ran was rated up to its end with the watermark left at the cycle, so the next charge rated that
  minute again (the same holds for hourly resources). Now: 37 s read running, 1 minute; 2 min 51 s, 3 minutes; a 30 s
  one nothing read, 1 minute.
- A create naming no service, with the project's sandbox provider `DISABLED`, went to the Proxmox provider and
  answered 400 "SANDBOX is not supported on a Proxmox provider"; now 503 like the create naming it.
- `ReconcileIsolation` compared rules without their `enable` flag, so a rule disabled by hand was never repaired. Now
  a disabled DROP (or project ACCEPT) counts as missing: one of the stack's DROPs disabled by hand failed the
  isolation gate (`rule 12 ... is disabled`), and the next sync put it back enabled and the gate held.


## 4. Public entry, TLS and wake (SB4)

A port inside a running sandbox is reached at `https://<port>-<sandboxId>.<domain>`, one DNS label under the sandbox
domain, so a single wildcard name and certificate cover every sandbox:

```
client ──TCP 443──► entry appliance (HAProxy VM: public NIC + NIC on the sandbox vnet, TCP passthrough)
                    └──► sandbox-proxy's MetalLB address (sandbox cluster, sandbox-system)
                         TLS ends here (*.<domain>), route <port>-<id> → the ready pod's IP:<port>
```

### 4.1 sandbox-proxy

`cmd/sandbox-proxy` and `internal/sandboxproxy`, ported from EE with its routing unchanged: it looks the pod up by
`proxcloud.io/sandbox-id` (Running, Ready, not being deleted; hits and misses cached two seconds), forwards plain HTTP
to `<podIP>:<port>` with streaming and WebSocket upgrades, refuses envd's control-plane paths (`/init`, `/freeze`, ...)
on port 49983, and requires the sandbox's traffic token in `e2b-traffic-access-token` on every application
port when the sandbox was created with `allowPublicTraffic: false`. Port 49983 is exempt only when the pod's
actual main-container command runs envd; native private services require the traffic token on that port too. EE's trust of `X-Forwarded-Host` is gone: nothing sits between
the client and the proxy that could set it.

New here (D15): the proxy terminates TLS itself. `SANDBOX_TLS_DIR` holds `tls.crt` and `tls.key` from the mounted
Secret `sandbox-proxy-tls`; the files are read again at most once a minute on a handshake (`pkg/certfile`, shared with
the CSI gateway), so a renewal is picked up without a restart, and a broken write keeps the last good certificate.
Until the Secret holds a certificate the proxy waits (alive on `/healthz`, not ready on `/readyz`), so MetalLB answers
for the address only from a node with a ready proxy (`externalTrafficPolicy: Local`). Manifest:
`deploy/sandbox-cluster/sandbox-proxy.yaml` (two replicas on the system nodes only, §4.5; a `pods: list` ClusterRole
and nothing else). Image:
`deploy/sandbox-proxy.Dockerfile`, published by CI as `proxcloud-sandbox-proxy` next to the other images; the sandbox
nodes pull it from the registry over the internet, never from the mgmt registry they cannot reach.

A proxy pod that stops (a rollout, an eviction, a node drain) drains, in this manifest and in chart
`proxcloud-sandbox` from 0.2.1: for 5 s after the delete it still accepts (`preStop`) while the endpoints and MetalLB
move off it; on SIGTERM it closes its listener and lets the requests it holds finish, streams and WebSockets included,
for up to `DRAIN_TIMEOUT` (120 s; 20 s when unset); the grace period is 135 s. **A request still open at the end is
cut**: a rollout of the proxy (a new image, a new function wake token) ends a stream through a replaced replica that is
still running about 125 s after that pod's delete. Before, every open stream was cut 20 s after the SIGTERM and new
connections were refused for up to a second (spike S1-a of v0.13.0: 40 of 40 streams in 10 rollouts).

**The move to chart 0.2.5.** 0.2.5 changes the proxy image and the runtime image and nothing else: both are the CI
builds of `main` `a87bff35` (`dev-a87bff3`, by digest), built with Go 1.27.5 and, for the proxy, `golang.org/x/net`
v0.64.0, which fix GO-2026-7051 (excessive CPU in the IDNA conversion of a long, invalid hostname) and GO-2026-7052
(excessive CPU in `httputil.ReverseProxy` when a backend sends very many trailers; the proxy's backends are tenant
sandboxes and functions). 0.2.2 to 0.2.4 pin a proxy built with Go 1.27.4 and x/net v0.63.0, and 0.2.4 a runtime built
with Go 1.27.4. Every render is that of 0.2.4 but for those two image lines. The apply of a BOM that pins it
rolls two things. `sandbox-proxy` is replaced one replica at a time with the drain above, so a stream through a
replaced replica that is still open about 125 s after its delete is cut once. The DaemonSet `node-setup` rolls one
node at a time (`maxUnavailable: 1`) with the same script and containerd config: containerd is not restarted and
running sandboxes stay; a new sandbox gets the new `envd` and `sandbox-init`, which keep the exec-timeout kill of
0.2.4 (§3.1). The proxy build also carries `FUNCTION_INTERNAL_SOURCES` and the public mode (`FUNCTION_PUBLIC_DOMAIN`)
of `main`; the chart sets neither, and without them the proxy serves as the build of 0.2.4 did. Back to 0.2.4 rolls
the same two objects again. The platform BOMs of 0.15.0-rc.2 to 0.15.3 pin 0.2.5 (tag `proxcloud-sandbox-v0.2.5`,
digest `sha256:02e6d58d3941e71fc40050a81f0f810ec5292bbf6d4d0c5dc7d8a46471293b81`); from 0.2.2, 0.2.3 and 0.2.4 the move
changes the two images alone, and from 0.2.2 it also adds the prepull Role and RoleBinding of 0.2.3
(`TestSandboxChartMoveFrom022To024ChangesOnlyTheImages`, the charts as published). Not run on a cluster.

**The move to chart 0.2.6.** 0.2.6 changes the CiliumNetworkPolicy `sandbox-warming-deny-all` and nothing else: its
empty `ingress: []` and `egress: []` lists become one empty rule per direction (`[{}]`). Cilium rejects the empty
lists ("rule must have at least one of Ingress, IngressDeny, Egress, EgressDeny"), so the policy read `VALID False`
and the warming pods were not fenced (#857); with the rule Cilium accepts the policy selects the warming pods
(`proxcloud.io/sandbox-warm: "true"`) into default-deny and admits no pod-network traffic. No image, script, mount or
other object moved. The apply of a BOM that pins it updates the policy in place: no pod is restarted, no sandbox
ends, and no machine is replaced. The platform BOMs of 0.16.0-rc.1 to 0.16.1 pin 0.2.6 (tag `proxcloud-sandbox-v0.2.6`, digest
`sha256:159131c6acf9e533e7ce28a246ee189efae63530d45bf34ef98e0edfe23f928a`); from 0.2.5 the move changes the policy
alone, and from 0.2.2, 0.2.3 and
0.2.4 it also changes the proxy and runtime images as the move to 0.2.5 does. Not run on a cluster.

**The move to chart 0.2.7.** 0.2.7 changes the proxy image and nothing else ([§4.4](#44-wake-and-the-tokens-a-tenant-needs)
says what the new proxy does). The apply of a BOM that pins it replaces `sandbox-proxy` one replica at a time with the
drain above: a stream through a replaced replica that is still open about 125 s after its delete is cut once.
`node-setup` does not roll, no sandbox ends and no machine is replaced. The platform BOMs of
0.17.0-rc.1 and 0.17.0 pin 0.2.7, published by the tag `proxcloud-sandbox-v0.2.7`. From 0.2.5 the move also changes the warming deny-all policy
(`TestSandboxChartMoveFrom025And026ReplacesOnlyTheProxy`), and from older charts what the moves above change. Not run on
a cluster.

### 4.2 The entry appliance

The load balancer appliance of P8-1 with one TCP listener (`pve.SandboxEntryConfig` renders it with `RenderHAProxy`):
443 passed through to `sandbox-proxy`'s address, so the appliance never holds the certificate. Installer stage 56
builds the VM (`sandbox.entry`): a clone of the stock image in its own pool `proxcloud-sandbox-entry`, `net0` on the
public bridge with the default route, `net1` on the sandbox vnet, each NIC's address pinned (`ipfilter-net0/1`), inbound
DROP. The Proxmox provider's sync (`syncjob.reconcileSandboxWorkers` → `pve.Service.SandboxEntry`) then keeps it in
line every cycle: firewall options, the listener as the only inbound rule (`SetVMInboundPorts`), and HAProxy's config
through the guest agent (`PushHAProxy`, which installs HAProxy over the public NIC first and masks sshd), pushed
only when the file's hash differs or HAProxy is not running. It touches a VM only when it carries the tag
`proxcloud-sandbox-entry` and sits in the entry pool (`config.sandbox.proxy.entry.pool`, stage 60 writes it), so a
recycled vmid or a tenant's VM that its owner tagged (the portal's `/pool` role reaches those) is never written to.

The workers admit the appliance alone: with `config.sandbox.proxy` (`address`, `port`, `entry.address`) the layer-1
group gets `in TCP <port> from <entry address> to <proxy address>` (§2.1), and the rule set refuses a proxy address
outside the MetalLB range or an entry address that is a worker's, a load balancer's or outside the subnet. A provider
without it keeps the generation it had. The workers' `-o` set excludes the whole sandbox subnet, so no worker can open
a connection to the appliance; anti-spoofing on both sides keeps a worker from taking its address.

Grants (stage 10, `docs/proxmox-permissions.md`): on the entry pool the portal holds `ProxCloudSandboxEntry`
(`Pool.Audit VM.Audit VM.Config.Network VM.GuestAgent.Audit VM.GuestAgent.Unrestricted`), replacing the platform role
it inherits from `/pool` (no power, disk, console or clone on a VM that faces the internet); `csi@pve` and
`capmox@pve!capi` get `NoAccess` there.

Limits, as for every P8-1 appliance: one VM, no standby (a single point of failure for every sandbox's ports), security
updates by hand, and no client address at the proxy (TCP passthrough without the PROXY protocol). Idle connections
stay open for an hour (P8-1's 60 s would cut a quiet WebSocket or SSE stream); sandbox-proxy closes a connection that
sends no request headers within 10 s. Without
`sandbox.entry.public.bridge` there is no appliance: forward TCP 443 to `sandbox.proxy.address` yourself (a site that
publishes sandboxes over a VPN only does that, D4).

### 4.3 Certificate and DNS

cert-manager on the **services cluster** issues `*.<domain>` (stage 56, `templates/sandbox-edge.yml.j2`, namespace
`pc-sandbox`), and `sandbox-proxy cert-sync` (a Deployment there) copies `tls.crt` and `tls.key` every minute to
`sandbox-system/sandbox-proxy-tls` with a sandbox-cluster credential that may get and patch that one Secret. Only a
complete, matching pair that is valid now and covers `*.<domain>` is copied, so an expired or wrong certificate (for
example a stale `issuer: secret` Secret) never replaces the one the proxy serves; cert-sync logs why. The issuer, the ACME account key and the DNS update key never reach the cluster
that runs tenant code: code that escapes a sandbox can read at most the certificate's private key on its node (§4.5).

`sandbox.tls.issuer`:

| Issuer | What stage 56 does |
|---|---|
| `acme` (default) | DNS-01 through PowerDNS with RFC2136. Stage 56 creates a TSIG key (`hmac-sha256`) on PowerDNS and lets it update the sandbox zone alone, and only from the services network (`TSIG-ALLOW-DNSUPDATE`, `ALLOW-DNSUPDATE-FROM` zone metadata), keeps it in `generated/sandbox-tsig.json` and gives it to an ACME `Issuer`. Needs `dnsupdate=yes` in `pdns.conf` (checked through the API) and the zone delegated publicly. `acme.ca_bundle` takes a private ACME server's CA |
| `secret` | Your `kubernetes.io/tls` Secret named `sandbox.tls.secret` in `pc-sandbox` on the services cluster; cert-sync copies it whenever it changes |
| `selfsigned` | Test sites without a public domain: a CA of its own (kept in `generated/sandbox-ca.crt`) issues the wildcard |

DNS: with `sandbox.powerdns.api_url` stage 56 points `*.<domain>` at the appliance's public address (the zone must
exist on PowerDNS). Without it, write that record yourself.

`dnsupdate=yes` is server-wide, and PowerDNS's `allow-dnsupdate-from` defaults to `127.0.0.0/8,::1`: any local process
on the PowerDNS host could then update any zone, tenant zones included, without a key. Set `allow-dnsupdate-from=`
(empty) in `pdns.conf` alongside it; the sandbox zone's own `ALLOW-DNSUPDATE-FROM` and TSIG metadata then decide alone.

The domain: every sandbox host is a sibling under `*.<domain>`, so one tenant's page can set cookies for
`.<domain>` that reach every other tenant's sandbox. Use a registrable domain of its own (`example-sandbox.net`, not
`sbx.example.org` under the portal's domain, whose cookies it could then also toss), and add it to the Public Suffix
List so browsers treat each host as its own site.

### 4.4 Wake and the tokens a tenant needs

`POST /api/v1/internal/sandboxes/{id}/wake` is how `sandbox-proxy` asks the portal to resume a paused sandbox (E2B
autoResume) when traffic finds no pod. It is public in `pkg/auth`; the bearer must be some sandbox provider's
`secret.proxyWakeToken`, compared before anything about the sandbox is read. Stage 56 generates the token
(`generated/sandbox-wake-token`, put it into the sandbox provider's `secret.proxyWakeToken`) and gives it to the proxy,
and, from SB7 on, the portal's address as `PROXCLOUD_WAKE_URL` (section 8.3). Without it the proxy answers 502 "not
found" for an unknown host at once, without calling the portal. With it, the endpoint answers 404 for a sandbox it
cannot resume, and a proxy that cannot reach the portal answers 503 with `Retry-After` after five seconds. A 404
without the portal's error envelope comes from what stands in front of the portal, for example while its container is
replaced: the proxy answers 503 with `Retry-After` for it too, does not remember it and asks again at the next request.
The function wake works the same way. This needs chart `proxcloud-sandbox` 0.2.7, which pins a newer proxy image:
the proxy of 0.2.6 and older takes every 404 as the portal's answer and remembers it for ten seconds.

`GET_ACCESS` (native action, a read) returns the sandbox's host pattern `{port}-<id>.<domain>` and its traffic token
(and envd's token once envd runs, SB5), read from the live CR: the tokens are never on the cache row or in the
create answer.

### 4.5 What a compromised worker can reach here

The proxy pods hold the wildcard key and the wake token, and a kubelet may read the Secrets of the pods bound to its
node. Code that escapes gVisor on a node with a proxy pod could read both: impersonate every sandbox host to clients
that reach it, and ask the portal to wake sandboxes. So the proxy never shares a node with tenant code:

- Stage 55 always adds the node group `sandbox-system` (`sandbox.system_nodes`, default 2 small workers, addresses from
  `sandbox.network.nodes`, which must hold both groups). The control plane is hosted, so this group is the only node
  of the cluster that runs no tenant code; a sandbox domain only decides whether the proxy runs there too. Its
  Machines carry `node-restriction.kubernetes.io/proxcloud-system` (chart value `machineLabels`), which CAPI copies
  onto the Node from the management side; NodeRestriction keeps any kubelet from setting it, so a compromised worker
  cannot pass itself off as a system node. Its taint
  `proxcloud.io/sandbox-system:NoSchedule` keeps sandboxes off (they tolerate nothing but the GPU taint), and MetalLB's
  speaker tolerates it (chart value `proxmox.metallb.speakerTolerations`) so the proxy's address is announced there.
- The proxy requires that label (required node affinity, no preferred fallback) and tolerates that taint alone. With no
  system node it stays Pending; it never lands on a sandbox worker.
- The system workers sit in the sandbox pool: the sync fences them like the others (§2), and they join with the
  unsecured taint, so the proxy starts once the portal's sync has run (after stage 60; stage 56 then says so and checks
  the proxy on its next run).
- Cilium's operator runs on the system group too, and nowhere else (cluster chart 0.1.20,
  `ciliumOperatorNodeSelector`: that label, added to Cilium's own `kubernetes.io/os: linux`). It holds no Secret of
  its own, but its ClusterRole reads the Secrets of every namespace, and a kubelet may ask for the token of a pod
  bound to its node: with the operator on a sandbox worker, code that escapes gVisor there could read the wildcard
  key, the wake token and both of the portal's identities with the operator's token. It has to tolerate
  `proxcloud.io/unsecured` to start at all (§2.2), which is the only taint a sandbox worker carries, so the
  toleration alone would let it land there; the selector is what keeps it off, before the fence and after it.
- MetalLB's controller runs on the system group too, and nowhere else (cluster chart 0.1.20,
  `proxmox.metallb.controllerNodeSelector`: that label, which MetalLB's chart adds to its own
  `kubernetes.io/os: linux`, and `controllerTolerations`: the system group's taint alone). It reads no Secret of a
  tenant or of the portal, but its ClusterRole may patch the ValidatingWebhookConfiguration
  `metallb-webhook-configuration`, the Service of that webhook points at the controller's own pod, and the controller
  reads the webhook's serving key. With the controller on a sandbox worker, code that escapes gVisor there could
  add a rule for `secrets` in every namespace to that configuration: the API server would then send it every Secret
  that is written (the wildcard key at each apply, each project's pull Secret, a tenant's registry credentials at a
  build), and it could refuse every write. Kubernetes sets no limit on the rules a holder of that right may write.
  The controller does not tolerate `proxcloud.io/unsecured`: it starts on a system worker once the sync has fenced
  it, as the proxy does, and the proxy's address is assigned after that. This path was read from MetalLB 0.16.2's
  rendered roles and Kubernetes' rules for webhook configurations, not run on a cluster.
- The agent-sandbox controller runs on the system group too, and nowhere else. Its ClusterRole may create pods in
  every namespace, and a pod may mount any Secret of its namespace or run as any of its service accounts: from a
  sandbox worker, code that escapes gVisor could reach every Secret with the controller's token. The sandbox chart
  places it on the platform's cluster; on the installer's, stage 55 patches its Deployment right after applying the
  vendored file (that label, and the system group's taint alone to tolerate), so it waits for the fence as MetalLB's
  controller does.

What runs on which worker, and what it can reach there (Cilium 1.18.16 and MetalLB 0.16.2 as the cluster
chart installs them, rendered and read; Kamaji's add-ons by their kubeadm defaults):

| Workload | Tolerates | Runs on | Secrets and rights within reach of that node |
|---|---|---|---|
| Cilium agent, `cilium-envoy`, kube-proxy (DaemonSets) | every taint | every node, from the join | No Secret outside `cilium-secrets`, which this product leaves empty (no TLS interception, no Gateway). Reads pods, services, nodes and Cilium's policies; writes its own `CiliumNode`, endpoints and identities. A CNI agent has to run where the pods are. |
| `node-setup`, `sandbox-telemetry`, `template-prepull` (DaemonSets of the sandbox chart) | every taint | every node, from the join | `sandbox-netguard`: `get` on pods, nodes and `nodes/stats`; in `kube-system`, `get` on the ConfigMap `cilium-config` and read of Cilium's node configs; the ConfigMaps of `sandbox-telemetry`, which it writes. No Secret. The prepull pods mount no token. |
| MetalLB's speaker (DaemonSet) | `sandbox-system` | every node once it is fenced | Mounts the memberlist key, and its token reads the Secrets of `metallb-system`: that key and the certificate of the controller's webhook. Any worker may answer for the MetalLB range (§2.1), so the key adds nothing a worker does not have. The certificate without the right to change the webhook's configuration brings no Secret: that configuration names MetalLB's own definitions alone, and the speaker cannot write it. What the certificate does give: the API server's admission calls for those definitions leave through konnectivity's agent, which runs on the sandbox workers, so code that escapes gVisor on a sandbox worker could answer them in the controller's place and refuse or let through a change of the address pool; it reaches no Secret that way. |
| CoreDNS, konnectivity's agent (Kamaji's add-ons) | neither taint | sandbox workers once fenced | No Secret. CoreDNS lists services, endpoints, pods and namespaces; the agent's token only opens its tunnel to the control plane (§2.1 has why exec may leave through another worker's agent). Kamaji's control plane provider v0.22.0 offers no toleration for CoreDNS, so it cannot be moved to the system group. |
| sandbox-proxy, agent-sandbox controller | `sandbox-system` | system group only | The wildcard key and the wake token; create and patch on pods everywhere. Never on a sandbox worker (above). |
| Cilium's operator | its own list, `unsecured`, `sandbox-system` | system group only, from the join | Reads every namespace's Secrets. Never on a sandbox worker (above). |
| MetalLB's controller (Deployment) | `sandbox-system` | system group only, once it is fenced | Secrets of `metallb-system` (create, change and delete), status of Services, MetalLB's own definitions, and `patch` on its own ValidatingWebhookConfiguration: through that, every Secret that is written. Never on a sandbox worker (above). |

Without a sandbox domain the installer builds the same system group and runs the same pods there, the proxy
excepted. Up to v0.12.0 such a site had no system group: Cilium's operator and MetalLB's controller ran on a sandbox
worker there, and on every installer site, with a domain too, the agent-sandbox controller did. What the group costs a site: `sandbox.system_nodes`, by default two VMs of
2 vCPU, 2 GiB and 30 GB and two addresses of `sandbox.network.nodes`. Without a proxy one VM holds the pods
(`system_nodes.count: 1`); two keep the proxy up while one rolls.

Rotating means a new certificate (`kubectl -n pc-sandbox delete secret sandbox-wildcard-tls` on the services cluster)
and a new wake token in both places.

### 4.6 Measured on the lab (2026-11-08)

On the SB0 cluster, with no portal stack: stage 56 of this branch ran from the installer host against a split-mode copy
of the lab site (the SB0 cluster's admin kubeconfig standing in for stage 55's, the services objects in a scratch
namespace), the fence pass and the entry reconcile as a live test binary with the portal's own PVE token, two
sandboxes through `sandbox.Service`, and every request from the workstation through a lab host forward to the
appliance's public address. The lab has no public domain: a lab zone on PowerDNS, first `selfsigned`, then `acme`
against Pebble (Let's Encrypt's ACME test server) checking DNS-01 against the lab PowerDNS.

- Stage 56, first run: zone check, wildcard record (`*.<domain>` answered with the appliance's address), the VM (two
  NICs, both pinned, inbound DROP), the proxy on its MetalLB address waiting for its certificate, the issuer,
  certificate and cert-sync. A second run changed nothing but the copied manifests.
- The fence pass moved both workers to a new generation with `in tcp 443 from <appliance> to <proxy address>` as the
  only addition. The entry reconcile's first pass found no HAProxy and started its install (`not ready`), the second
  pushed the config: HAProxy active, the listener as the VM's only inbound rule, sshd off.
- Requests, TLS verified against the issuer's root only (system trust refuses the chain):

  | Request | Answer |
  |---|---|
  | tenant A's host, A's token | 200, the page A's sandbox serves on 8000 |
  | A's host, no token | 403 token missing |
  | A's host, tenant B's token | 403 token invalid |
  | B's host, A's token | 403 token invalid |
  | B's host, B's token | 200, B's page |
  | A's envd port (no envd before SB5) | 502 port not open |
  | a sandbox that does not exist | 503 after 5 s: the wake call cannot reach the lab portal from the workers (wake is now off until SB7: 502 at once) |

- Reload: the wildcard Secret deleted on the services cluster at 19:16:16; cert-manager reissued, cert-sync copied it at
  19:16:46, and the proxy served the new serial by 19:17:04, with no restart. Switching the issuer from `selfsigned` to
  `acme` reissued through Pebble (order valid, so Pebble found the TXT record that only the RFC2136 solver could have
  written with the TSIG key; PowerDNS refused an unsigned update to the zone); both replicas served the new chain (leaf, Pebble intermediate, verified against Pebble's root)
  within three minutes of the copy.
- Fenced: from a worker's node namespace the appliance (443) is dropped. Back on the workers' old generation (the pass
  with a provider config without `proxy`) the same request from the workstation times out.

Not run here: stage 10's entry pool rows (the grant was refused by the session's permission check; the appliance ran
in a scratch pool that inherits the portal's `/pool` role instead) and stage 60's; the wake endpoint against a portal
(its tests run on Postgres: `test/integration/sandbox_test.go`); `GET_ACCESS` through a portal (same test). The proxy
image was built on the workstation and loaded into each node's containerd; the workers cannot reach a lab registry,
and none is configured for them.

Review follow-up, same day, on the SB0 cluster: a third MachineDeployment shaped as stage 55 now renders
`sandbox-system` (template label `node-restriction.kubernetes.io/proxcloud-system`, taints `unsecured` and
`sandbox-system`). CAPI v1.14 put the label on the Machine and on the Node within a minute of the join; the kubelet's
own `--node-labels` did not carry it. Three replicas with the proxy's scheduling rules (plus a toleration for
`unsecured`, since no fence pass ran for that node) all landed on the system node, though the spread constraint
prefers the other two workers; a gVisor pod pinned to the system node stayed Pending ("untolerated taint"). The
manifest passed `kubectl apply --dry-run=server`. MetalLB's speaker ran on the two old workers only (SB0's MetalLB
values predate `speakerTolerations`), which is why stage 55 now sets it. The node group and the probes were removed
afterwards. Not repeated end to end: the full entry path with the proxy on a system node, and wake (now off).

## 5. The E2B-compatible API (SB5)

The stock E2B SDKs (`e2b`, `e2b-code-interpreter`) work against a sandbox provider that runs envd under a sandbox
domain. Feature by feature, what works, what differs and what does not: [e2b-compat.md](e2b-compat.md).

```
SDK ──REST, X-API-Key──► proxcloud-api /e2b/*  (E2B_API_URL=https://<api host>/e2b)
 │                          └── same gate, quota and create as the native API ──► Sandbox CR on the sandbox cluster
 └──HTTPS──► https://<port>-<id>.<domain> ──► entry appliance ──► sandbox-proxy (section 4) ──► pod:49983 (envd)
```

### 5.1 Keys

A sandbox API key is `e2b_` and 40 hex digits. It belongs to one project and acts as the member who created it; every
call checks again that this member may manage cloud resources in the project, so removing the member stops the key.
Only its SHA-256 is stored (table `sandbox_api_keys`, the hash is the id): a database read never yields a usable key.
The client console's Sandboxes > API keys tab, or `GET`/`POST`/`DELETE /api/v1/project/{id}/sandbox-api-keys[/{keyId}]`,
lists (name, hint, created, last used), mints (the key is shown once) and revokes keys; a revoked key answers 401 at
once. A PAT (`pk.sk`) is not accepted here: it reaches every project of its user (D8).

### 5.2 One door more, the same checks

`/e2b/*` is public in `pkg/auth`; its own gate resolves the key. Create, `POST .../timeout`, and `refreshes` or
`connect` that move the end later call the native `sandboxUsageGate` (a deleting or DISABLED project 409, a suspended
billing profile 403, a DISABLED provider or a release gate that does not hold 503) and the create carries the project
quota (429), then creates the sandbox and its row the native API does, so billing, suspension, teardown and the
cross-project checks are the same. List, get, logs and kill stay open, as on the native API. A create returns once the
sandbox is ready (envd up, the template's ready command passed), under the current phased startup budget rather than
the old fixed 50 s wait. Runtime TTL and billing start at the first durably committed Ready, not at request creation;
a late readiness/access read cannot extend that lifetime. `test/integration/sandbox_e2b_test.go` covers
each gate on each of these routes, and fails with the gate calls taken out.

### 5.3 envd in the sandbox

With `config.sandbox.envd: true` and a `domain` (the admin form's "Sandbox domain" and "Run envd";
installer stage 60 sets both when `sandbox.domain` is set), every sandbox mounts `/opt/proxcloud-sandbox/bin` from its node read-only at `/.proxcloud`
and runs `/.proxcloud/sandbox-init` as PID 1: it creates the template's user if the image has none, starts envd
(`-isnotfc`, port 49983), posts envd's `/init` over localhost with the sandbox's env, user, workdir and access token,
runs the template's start command (as root with `startAsRoot`), marks the pod ready once the ready command exits 0,
restarts envd if it dies, and relays ports bound to localhost to the pod address. The sandbox's env (envd's own and
the defaults it gives every process) is the image's ENV plus the tenant's `envVars`, without the `PROXCLOUD_*` control
variables and without the `KUBERNETES_*` ones the kubelet puts into every container even with service links off (the
SB8 drill found `KUBERNETES_SERVICE_*` in every process); the API refuses `envVars` with either prefix. sandbox-init's
own `/proc/1/environ` still holds both sets as the kubelet passed them (a process cannot rewrite its start
environment); it is readable by root in the sandbox, which with sudo includes `user`, and holds nothing that root there
does not already have: envd's access token, which root can use anyway, and the API server's cluster address, which the
guardrail blocks. A restarted
envd has no access token
until its `/init`, and envd without a token lets every request through, so sandbox-init first drops the ready marker
(the readiness probe turns the pod NotReady and sandbox-proxy routes only to Ready pods), waits 5 s (probe period plus
the proxy's 2 s lookup cache), starts envd, and puts the marker back only once `/init` succeeded. The two binaries come
from `proxcloud-sandbox-runtime` (`deploy/sandbox-runtime.Dockerfile`: envd built unmodified from e2b-dev/infra
`e85b9f5`, Apache-2.0, notice in the image), which `node-setup`'s init container copies to every node (stage 55 pins its
tag, and leaves the init container out on a site without a sandbox domain).

### 5.4 Built-in templates

Besides a project's own templates (section 7), the provider offers the templates of its `config.sandbox.templates`. The E2B
SDKs ask for `base` (`Sandbox.create()`) and `code-interpreter-v1` (`e2b_code_interpreter.Sandbox.create()`).
`deploy/templates/build.sh` builds both with the other built-in templates (`PUSH=1 REGISTRY=ghcr.io/mutex-solutions
TAG=<tag>`, prints each reference with its digest); the `sandbox-templates` workflow runs it and pins the digests in
`deploy/templates/images.yaml`, from where a site with a sandbox registry gets them as `pin:<name>` (section 6.3):

| Template | Image | Config |
|---|---|---|
| `base` | `sandbox-base`: E2B's base image plus user `user` with passwordless sudo | `"user": "user", "workdir": "/home/user"`, 1-2 vCPU / 1 GiB |
| `code-interpreter-v1` | `sandbox-code-interpreter`: Jupyter and E2B's code-interpreter server on :49999 (Python, JavaScript, Bash kernels) | `"startCmd": "/root/.jupyter/start-up.sh", "startAsRoot": true, "readyCmd": "curl -fsS localhost:49999/health", "user": "user", "workdir": "/home/user"`, 2 vCPU / 2 GiB |

The code interpreter's startup uses the provider's phased readiness budget; size its CPU and timeout for the real
site. Historical SB5 measurements under the former fixed 50 s limit took 37–40 s at 1 vCPU on an idle nested node
and failed on a busy node; they are not a current startup SLA.

On a managed platform with placement `shared`, the `template-prepull` DaemonSet in `sandbox-system` prepares
the two images in order. During a build or upgrade the `pc-platform-sandbox` row can name one waiting pod,
the image and its Kubernetes waiting reason. This is not a download counter. The run does not wait for the
images once the rest of the sandbox chart is ready, and on a machine that is not set up yet it starts these
pulls last ([how it looks](managed-services.md#how-long-running-states-look)). When an image does not come, check the pod events.
This check uses the run's existing workload client. It neither changes the sandbox provider's permissions nor
adopts a template.

### 5.5 Measured on the lab (2026-11-08)

A compose stack on this branch (`pc-sb5`, scheduler off, jobs by trigger) with its own Proxmox provider (pool prefix
`pc5-`, the SB0 workers' pool, `config.sandbox.proxy` naming its entry), a sandbox provider with envd under a lab
domain, two tenants with a key each, the SDKs on the workstation. The SB0 cluster (two workers, 2 vCPU / 3 GiB each)
got the runtime installed by the runtime image run as node-setup's init container would, the template and proxy images
loaded into each node's containerd (the workers reach no lab registry), a `sandbox-proxy` with a lab CA's wildcard
certificate and an entry appliance VM shaped as stage 56 builds it in a scratch pool; the stack's sync fenced the
workers with the entry rule and pushed the appliance's HAProxy config. Lab deviations: no `sandbox-system` node group
on SB0, so the proxy ran on a worker; the client reached the appliance through a lab host forward.

- Release check: all three gates held; provider set `PUBLIC`.
- `test/e2b-compat/compat.py` with the stock `e2b` 2.63.0 and `e2b-code-interpreter` 2.11.9: all checks pass. Create of
  `base` in about 9 s; commands as `user` in `/home/user` with `envVars`, streamed output, exit code, background process
  listed and killed; `python3` run; files written, read, listed, binary round trip; a port served at
  `https://8000-<id>.<domain>` through the appliance and the proxy; `set_timeout`, `get_info` with metadata, list by
  metadata, `connect` from a second client; `allow_internet_access=False` blocks egress, the default reaches the
  internet, 169.254.169.254 stays unreachable; kill, and the port answers 502 afterwards. Code interpreter: create in 37 s,
  `run_code` result `42`, stdout and stderr, `ZeroDivisionError`.
- Other project's key: `connect` 404, list empty, kill refused (the sandbox kept running). Revoked key: 401 on list and
  create at once, the other project's key unaffected; no key or a PAT: 401.
- Provider `DISABLED`: E2B create 503, list 200; back to `PUBLIC`.
- Client console (headless browser): API keys tab, key shown once, listed by hint only, works (200), revoked (401).
  Admin console: the provider's "Sandbox domain" field and "Run envd" switch.
- MCP client toolset as the tenant: `create_sandbox`, `list_sandboxes` (RUNNING), `exec_in_sandbox` (`42`,
  `4.19.0-gvisor`), `get_sandbox_logs`, `set_sandbox_timeout`, `delete_sandbox`. On the compose stack the admin and client
  realms are one, so the check ran with the admin issuer moved off it for the run.
- The keys table holds hashes, names and hints only. Ended E2B sandboxes are archived with their start.
- Found: another drill fencing the same pool with a different provider config rolled the workers to its generation
  while this ran; the fence gate then failed (503 on create) until this stack's sync ran again. Two portals must not
  fence one sandbox pool.

## 6. The sandbox registry (SB6a)

The sandbox nodes pull templates and `sandbox-proxy` from a registry of the platform's own, not from ghcr or Docker
Hub, and each project pulls with an account that reads its own images and the built-in ones only (decision D3). EE
shared one pull account across all tenants, which a node escape could use to read every tenant's templates. The one
exception is SB5's runtime image (`proxcloud-sandbox-runtime`, envd and `sandbox-init` for `node-setup`): stage 55
(cluster) applies it before the registry exists, so it still comes from `images.registry` (or
`sandbox.runtime_image`).

```
CI (sandbox-templates) ──push──► ghcr.io/mutex-solutions/sandbox-*   digest ──PR──► deploy/templates/images.yaml
installer stage 55 (registry) ──skopeo copy, same digest──► Zot  <address>/library/<name>
                                                              │ blobs in a bucket: RustFS (Standard) / RGW (Full)
sandbox node containerd ──TLS (registry CA), project account──┘   prepull DaemonSet: every image on every node
```

### 6.1 What runs where

- **Zot** (`ghcr.io/project-zot/zot-minimal-linux-amd64:v2.1.22`, digest-pinned in `versions.yml`) on the services
  cluster, namespace `sandbox.registry.namespace` (default `proxcloud-sandbox-registry`), one replica (upload sessions
  and locks live in the process; the blobs are in the bucket), behind one MetalLB address `sandbox.registry.address`
  on port 443. TLS from a CA of its own (cert-manager on the services cluster, IP SAN = the address).
- **The bucket** `sandbox.registry.bucket` on the object store, created by the stage with a service user that reaches
  this bucket alone: on RustFS (`vm`, `truenas-app`) through the admin API and a policy, on RGW (`ceph-rgw`) through
  the admin ops API (the user creates and owns the bucket). `external`: the store's own key. No Object Lock: Zot's
  garbage collection deletes blobs nothing references (`gcDelay` 1 h).
- **The account sync**, `sandbox-proxy registry-users`, a native sidecar of Zot. Every 30 s it lists the sandbox
  cluster's tenant namespaces (`managed-by=proxcloud`, `proxcloud.io/tenant=true`, name `sb-<project label>`, project
  id lowercase alphanumerics only, since it becomes part of a repository pattern), writes Zot's `config.json` and
  `htpasswd` into a shared `emptyDir` (Zot reloads both when the file changes; Zot starts only once the sync is
  ready), and writes one Secret per project plus the nodes' Secret on the sandbox cluster. A project's password is an
  HMAC of the account name with a key the stage generated, so nothing is stored per project and a restart writes the
  same file. A failed namespace list keeps the users Zot has, also right after the sidecar restarted (its config
  volume stays with the pod): it writes nothing until a list succeeds, and only a new pod starts from the static users.
  An unknown subcommand is an error, so an image older than `registry-users` fails with that cause instead of serving.
- **On the sandbox cluster** (`deploy/sandbox-cluster/registry.yaml` and the stage's prepull template):
  `registry-trust` writes `/etc/containerd/certs.d/<address>/` on every node, so containerd trusts the registry CA
  for that host alone; the sync's identity `sandbox-system/sandbox-registry-users` (namespaces `list`, Secrets
  `create`, and `get`/`patch` only on the two Secret names it writes); `template-prepull`,
  one init container per pinned image, on every node, the unsecured and system ones too. RBAC cannot limit `create`
  by name, so on its own that role could create a `kubernetes.io/service-account-token` Secret named
  `sandbox-template-pull` in `kube-system` for a controller's account, let the token controller fill it and read it
  back: a cluster-admin token, held on the services cluster. The ValidatingAdmissionPolicy
  `sandbox-registry-users-pull-secrets-only` in the same file allows this identity only `kubernetes.io/dockerconfigjson`
  Secrets named `sandbox-template-pull` in `sb-*` and `sandbox-registry-nodes` in `sandbox-system`.

### 6.2 Accounts

| Account | Reads | Writes | Where it lives |
|---|---|---|---|
| `pull-<project>` | `library/**`, `t/<project>/**` | nothing | Secret `sandbox-template-pull` in `sb-<project>` |
| `pull-nodes` | `library/**` | nothing | Secret `sandbox-registry-nodes` in `sandbox-system` (prepull, sandbox-proxy) and `sbx-build` (the mirror worker's image) |
| `push` (SB6a; replaced by `build-<project>` and `gc` in SB6b, section 7.2) | `t/**` | `t/**` | services cluster only |
| `admin` | everything | everything (the installer's copies into `library/`) | services cluster and `generated/` |

No anonymous access. Zot applies the most specific matching pattern, so each `t/<project>/**` repeats the rights of
the accounts that span projects. SB6b replaced the one push account with a build account per project (section 7.2).

A sandbox pod names its project's Secret for every image on the registry's host (`Config.pullsFromRegistry`), the
built-in `library/` images too: the kubelet (1.35, `KubeletEnsureSecretPulledImages`) checks a pod's credentials even
for an image a prepull pod already put on the node, so a pod without them is refused (measured below). The portal no
longer copies a shared `sandbox-system/sandbox-template-pull` into every project namespace; the sync writes the
project's own one (the portal's account cannot read Secrets on that cluster at all).

### 6.3 Built-in images and adoption

`deploy/templates/` holds the built-in templates (EE's, without `mcp-gateway`, which is SB8; the desktop image drops
Google Chrome and VS Code, which its comment already said may not be redistributed). The `sandbox-templates` workflow
builds them, pushes `ghcr.io/mutex-solutions/sandbox-<name>:<date>-<sha>` and opens a pull request that pins each new
digest in `deploy/templates/images.yaml`. A public base used as is (the default `python` template) is pinned there by
hand: the digest of its linux/amd64 manifest, which the copy takes alone.

Stage 55 (registry) copies every pin to `<address>/library/<last path part>:<tag>` with the same digest
(`skopeo copy --preserve-digests`; the stage reads the digest back afterwards), plus the release's
`proxcloud-sandbox-proxy` (stage 56 then runs sandbox-proxy from that copy, pinned by the digest the copy produced,
with the nodes' account), and renders the prepull DaemonSet from the pins. A template names a pinned image as
`image: pin:<name>`; stage 60 resolves it to the copy when it first registers the sandbox provider (or to the pinned
source on a site without a registry), and sets `templateRegistry: <address>/t` and `imageAdoption`
(`sandbox.registry.adoption`, default `on`).

A new pin reaches the templates in two steps: `make upgrade` runs the registry stage, which copies the new digest and
bumps the prepull (or the portal's sandbox mirror does it, [template-updates.md §5](template-updates.md#5-sandbox-templates--mirror-prepull-switch)); then the portal's `sandboxTemplateAdopt` job (every 5 minutes) moves each template whose image is
digest-pinned in the same repository to the digest the prepull pods run, once every prepull pod on a Ready node has
pulled it, and records an audit event. The write lands only while the template still holds the image it read
(`SetTemplateImage`), so an operator's edit in between wins. Rollback: revert the pin and upgrade again.

**What the job needs on the cluster.** Two reads with the sandbox provider's kubeconfig, and no write: a list of the
pods in `sandbox-system` (the prepull pods, by their `app` label: which digest each node has pulled) and a list of
Nodes (a pod on a node that is not Ready does not count). Where the identity holds them:

| The cluster | The identity | The pod list in `sandbox-system` |
|---|---|---|
| A site the installer set up | `proxcloud-system/proxcloud` (`deploy/sandbox-cluster/rbac.yaml`) | Part of its cluster-wide rules |
| A platform, placement `separate` | `sandbox-system/proxcloud-sandbox` (sandbox chart, mode separate) | Part of its cluster-wide rules |
| A platform, placement `shared` | `sandbox-system/proxcloud-sandbox` (sandbox chart, mode shared) | Role `proxcloud-sandbox-prepull` in `sandbox-system`, from chart 0.2.3 |

With `shared` the identity reads pods only in the `sb-*` and `fn-*` namespaces it bound itself, so the chart gives it
the one call in its own namespace: `list` on `pods`, in a Role of `sandbox-system`, and nothing else there (no `get`,
no `watch`, no log, no exec, no write, no Secret). Kubernetes RBAC narrows a list neither by label nor by name, so the
list is of every pod of that namespace (the prepull, node-setup, telemetry, sandbox-proxy); none of their specs holds
a secret. The DaemonSet's status was weighed in place of the pods: it could be read by name, but it does not say which
digest a node holds or which node a pod is on, so one node that is not Ready would stop every adoption, and the job
would change on the sites where it works.

Under sandbox chart 0.2.2 and older a platform with placement `shared` has no such Role: the cluster refuses the list
(`403`), the job logs `sandbox image adoption: read prepull pods` at every run and no template moves, whatever
`imageAdoption` says. That is every `shared` platform up to v0.14.2. The chart reaches a platform with the BOM that
pins it; from the apply that installs 0.2.3, with the scheduler on and `imageAdoption` `on`, the job can read the
prepull pods. It checks every five minutes and adopts a new image only after the prepull pods on every Ready node have
pulled it; the interval is not a deadline.

### 6.4 Network

The nodes reach the registry's address directly: it is on the services network (a MetalLB address), routed by the
sandbox vnet's gateway like the control plane's. Layer 1 drops it like every private address, so the Proxmox
provider's `config.sandbox.registry` (`{address, port: 443}`, written by stage 60) adds exactly one rule to the
workers' firewall generation: `out tcp <address> 443`. The address stays out of the internet set, so no other port
of it opens. The guardrail (layer 2) is not involved: pulls come from containerd in the node's namespace, and sandbox
pods stay denied every private range, the registry included. The nodes never reach the mgmt registry or the services
cluster's chart registry.

### 6.5 Installer

`sandbox.registry.address` empty (default): no registry, nothing changes. Set: stage `55-sandbox-registry.yml` runs
after the cluster stage and before stage 56; `make upgrade` runs it too. It needs the object store of stage 45 (or the
`ceph-rgw` / `external` settings) and stage 55's sandbox cluster kubeconfig. On a first install the prepull waits for
the fence (the workers reach the registry once stage 60 gave the Proxmox provider the address and a sync ran); the
stage reports how many nodes have pulled, and a re-run checks again. An existing sandbox provider keeps its template
list (stage 60 registers it once): set `Template registry` (`<address>/t`), `Built-in image updates` and the images
(the `library/` copies) in the console.

### 6.6 Measured on the lab (2026-11-07)

Stage 55 (registry) of the branch ran against the lab from a scratch site: the services cluster, the SB0 sandbox
cluster as the stage's cluster, namespace `sb6a-registry`, one MetalLB address, the account sync limited to
namespaces labelled for one provider (`SERVICE_ID`, so other projects on the shared SB0 cluster were left alone).
First with RustFS (the installer's RustFS VM) as the backend, then with the lab RGW from a second scratch site with
the same accounts; the second run moved the same Deployment to the new bucket.

- Stage: bucket and user created, registry up, CA read, `python` copied with its digest, prepull and trust applied.
  A second run changed nothing but the Secrets kubectl always reports (now ignored in `changed_when`). Bugs the runs
  found, fixed: a kubeconfig handed to the template came back as a dict; a Jinja comment ate the line break before
  it; the CA directory was missing; the sync rewrote Zot's config every 30 s when no project existed (no project was
  read as "nothing written yet"; a unit test now covers it); a TCP readiness probe filled Zot's log with TLS errors
  (now `/readyz` over HTTPS).
- Fence: before the registry rule every prepull pull timed out (`dial tcp <address>:443: i/o timeout`); a pass with
  `config.sandbox.registry` added the one rule (`out tcp <address> 443`, new generation) and both workers pulled
  `library/python` from Zot. A pass with the earlier config went back to the earlier generation exactly. On the
  shared lab another portal's sync kept moving the workers back to its own generation (without the rule), so the
  drills ran with this pass repeating every 15 s.
- Accounts, the same on both backends (`skopeo` from mgmt): push wrote `t/sb6aproja/app` and `t/sb6aprojb/app`, was
  refused (403) on `library/evil` and on overwriting `library/python`, and could not read `library/`; project A's
  account read `library/python` and `t/sb6aproja/app`, was refused `t/sb6aprojb/app` and any write; anonymous was
  refused. The project Secret appeared 16-30 s after its namespace.
- Through the portal's code (`TestRegistryLive`, the proxcloud service account): in project A a gVisor sandbox from
  `library/python` and one from `t/sb6aproja/app` ran with the project's own Secret; one from `t/sb6aprojb/app`
  stopped at `ErrImagePull ... 403 Forbidden`. A pod without the Secret, on nodes that had the image from the
  prepull, got `ErrImagePull`. Image adoption: a template pinned at another digest was offered the prepull's digest,
  2/2 pods.
- Large layer: a 300 MiB random layer pushed (26 s RustFS, 23 s RGW) and pulled back by project A (3-4 s) with the
  same digest. In the bucket it is one object written in 10 parts (multipart ETag `...-10` on both). Removing the RGW
  bucket aborted one incomplete multipart upload Zot had left: no lifecycle rule for incomplete uploads is set yet.
- Runtime image: the branch's sandbox-proxy (copied in as admin, since the release image is not on ghcr) pulled on a
  worker with the nodes' account in 1.7 s.

Not run here: the stage's copy of the release sandbox-proxy and stage 56 running from it (no domain on the scratch
site, and the release image is not published); stage 60's provider writes (`registry`, `templateRegistry`,
`imageAdoption`, `pin:` resolution) other than through unit tests; the `sandbox-templates` workflow (GitHub Actions is
stopped by the account's billing); the adoption job writing through a portal (its database write has an integration
test, the decision a live read). Everything the drill made was removed afterwards.

The admission policy on the sync's identity came after the drill: `kubectl apply --dry-run=server` of
`registry.yaml` passed on the SB0 cluster (v1.35.10), so the schema and the CEL compile, but applying it there was
refused by the session's permission check and its denials are not measured (the manifest test checks its shape).

## 7. Custom templates (SB6b)

Tenants build their own templates with the stock E2B SDKs and CLI (`Template()` with `from_image`, `from_dockerfile`,
`from_template`, `copy`, `run_cmd`, … then `Template.build`). A template belongs to one project: listing, starting from
it and deleting it are scoped to the key's project, and its images live under that project's repository in the sandbox
registry. What of E2B's build API works: [e2b-compat.md](e2b-compat.md#templates).

```
SDK ──POST /e2b/v3/templates──► portal (template + build ids, table sandbox_templates)
 ├─GET  …/files/{hash} → upload URL ─PUT …/upload?token= (streamed) ──► build bucket  <project>/<template>/<hash>.tar
 └─POST /e2b/v2/templates/{id}/builds/{build}  (steps, fromImage | fromTemplate | fromImageRegistry)
        portal: steps → Dockerfile, presigned GET per context, build pod in sbx-build on the sandbox cluster
          fetch  (curl, presigned GETs from the bucket)            no credential
          base   (crane: base image → kaniko's cache, pinned)      the project's build account, or the caller's
          kaniko (the caller's RUN steps, --no-push, offline)      no credential
          prepare-output (validate + make OCI blobs readable)     no credential; only output mounted
          push   (crane push → <registry>/t/<project>/<template>:<build>)  the project's build account
 GET …/builds/{build}/status (polled by the SDK; job sandboxBuildSync records builds nobody polls) → ready, digest
Sandbox.create("<name>[:tag]") → <registry>/t/<project>/<template>@<digest>, pulled with the project's pull account
```

### 7.1 Where things run

- **The build bucket** (`config.sandbox.buildStorage {endpoint, podEndpoint, bucket, region}`, keys in
  `secret.buildStorageAccessKey/SecretKey`; installer `sandbox.registry.builds_bucket`, default `pc-sandbox-builds`, on
  the same object store as the registry's blobs, its own service user). The portal streams a context into it: up to
  16 MiB as one PUT, a larger one as a multipart upload in 16 MiB parts, both with `UNSIGNED-PAYLOAD` (the portal reads
  the body once as it arrives and does not hash it first); at most 2 GiB per context and 10 GiB for all of a
  project's contexts. Over that cap an upload first deletes the project's contexts older than the presigned URL's
  lifetime (build deadline plus 10 minutes), oldest first, and is refused with 507 if it still does not fit (an SDK
  whose cached context was deleted uploads it again). The upload URL and the upload pass the same usage gate as a
  build, so a suspended project stores nothing. A failed multipart upload is aborted. A deleted template's contexts
  are deleted with it.
- **Build pods** run in `sbx-build` on the sandbox workers (`installer/playbooks/templates/sandbox-builds.yml.j2`,
  applied by stage 55 (registry)), under gVisor like a sandbox, on the same nodes as tenant sandboxes: the system node
  keeps the wake token and the wildcard key away from customer code (section 4). They fetch the contexts with presigned
  GETs signed for `podEndpoint` (the address the nodes reach; default `endpoint`), valid for the build deadline plus 10
  minutes, because the workers reach the bucket but not the portal. At most 2 builds per project at once (counted
  and started under a Postgres advisory lock per project, so parallel requests cannot pass the count together and
  fill the namespace quota all projects share), 30 minutes each; a build is billed like a sandbox of the template's size while it runs (row `build-<id>`, template
  `build:<template>`).
- **Image handoff:** Kaniko uses `--image-format=oci --oci-layout-path=/out/image`; the separate credentialed
  container runs `crane push /out/image … --image-refs /dev/termination-log`. Both the OCI image format and the
  directory handoff are required: an OCI layout can contain a Docker manifest, and crane v0.20.3 reconstructs Docker
  schema 2 when loading a Docker-save tarball. Between Kaniko and push, the credential-free `prepare-output` init
  mounts only `/out`, rejects symlinks/special files/multiply linked files in the entire image tree before chmod, and
  makes files `0444` and directories `0555`. This permits the unchanged nonroot push image to read root-produced
  `0600` blobs; push mounts the output read-only. The helper uses the existing pinned debug image, UID/GID 0, all
  capabilities dropped, no privilege escalation and read-only root filesystem. No registry acceptance or credential
  boundary is widened, and no tool-image pin changes.
- **The template record** (`sandbox_templates`): name, size, tags, the last 10 builds with their logs once the pod is
  gone (kept 10 minutes after it finished), the image digest of each ready build. Trimming to 10 never drops a build
  a tag names or one that is building, however many builds were requested since: the template keeps resolving and
  the prune keeps its image.

### 7.2 Accounts

Section 6.2's table, as SB6b leaves it:

| Account | Reads | Writes | Where it lives |
|---|---|---|---|
| `pull-<project>` | `library/**`, `t/<project>/**` | nothing | `sandbox-template-pull` in `sb-<project>` |
| `build-<project>` | `library/**`, `t/<project>/**` | `t/<project>/**` | `registry-build-<project>` in `sbx-build` |
| `pull-nodes` | `library/**` | nothing | `sandbox-registry-nodes` in `sandbox-system` |
| `gc` | `t/**` | deletes in `t/**` | the sandbox provider's `secret.registryGcUser/Password` (portal only) |
| `mirror` | `library/sandbox-*` | creates in `library/sandbox-*` (no update, no delete) | the sandbox provider's `secret.registryMirror` (portal's sandbox mirror, [template-updates.md §5](template-updates.md#5-sandbox-templates--mirror-prepull-switch)) |
| `admin` | everything | everything | services cluster and `generated/` |

The shared `push` account of SB6a is gone: a build pushes with its own project's account, which cannot write
`library/**` or another project's repositories, so a build pod taken over through its base image or a gVisor escape on
its node cannot overwrite another tenant's template. The account sync writes `registry-build-<project>` into
`sbx-build` without reading Secrets there (users' own registry credentials for `fromImageRegistry` live there, in
Secrets owned by their build pod): a `patch`-only Role in that namespace, and the admission policy of
`deploy/sandbox-cluster/registry.yaml` allows that identity only `registry-build-<id>` there. A project's first build
waits up to one sync pass (30 s) for its account: the build makes the project's namespace, from which the sync derives
the accounts. A removed project's build Secret stays in `sbx-build` with a password Zot no longer accepts.

Crane in the base and push containers trusts the registry's CA (`ConfigMap registry-ca` in `sbx-build`,
`SSL_CERT_DIR`), which stage 55 writes next to the namespace.

### 7.3 What a build starts from

- `fromTemplate`: a built-in template (its image on the registry, pulled with the build account) or one of the
  project's own ready builds (by name or `name:tag`); the child keeps the parent's user, workdir and start/ready commands
  unless its own steps or commands set them, as in E2B.
- `fromImage`: a public image. E2B's own base image (what `Template()` sends without `from_image`) maps to the
  location's `base` template. An image on the sandbox registry by name is refused: use `fromTemplate`.
- `fromImageRegistry`: a private image with the caller's credentials, `type` `registry` (username, password) or `gcp`
  (service account JSON). The credentials go into a Secret owned by the build pod and are mounted only into `base`.
  `type: aws` exchanges **explicit caller-owned** `awsAccessKeyId`, `awsSecretAccessKey` and `awsRegion` for a
  region-matching ECR token server-side. The image must name the matching account/region ECR host; only the exchanged
  token reaches the worker, with no ambient/default AWS credential chain. The `type: registry` alternative also
  accepts username `AWS` and an already obtained ECR password. See [current E2B compatibility](e2b-compat.md).
- The build pod reaches the internet (base images, package installs) minus private and link-local ranges, port 25
  closed, plus exactly the registry's address on 443 and the bucket's endpoint. Layer 1 opens the same two to the
  workers: the Proxmox provider's `config.sandbox.buildStorage {address, port}` (stage 60) adds one rule
  `out tcp <address> <port>`, the way `config.sandbox.registry` does. The endpoint must be an IPv4 address. On Full the
  bucket is RGW, which runs on the PVE nodes: that rule opens one port of one node address to the workers.

### 7.4 Pruning

**Current behavior:** physical registry deletion is disabled by a code-level HOLD, not an operator flag.
`sandboxRegistryPrune` is registered hourly at :17, but `registryPrune: on` refuses real deletion before HTTP DELETE.
The same HOLD applies to project teardown; teardown can remain incomplete rather than falsely report cleaned images.
Do not bypass that boundary with a registry UI or manual wildcard cleanup while live references may exist.

`registryPrune: dry-run` can inspect the OCI catalog and report preview candidates. It considers only known-project
`t/` repositories, old-enough well-formed artifacts and all provider/workload/template references, with conservative
read/recheck behavior. Unreadable age, incomplete reads or conflicting registry targets refuse the preview. The
`run-registry-prune?grace=10m` debug parameter changes only the candidate age floor, **not** the real-delete hold.
Preview counters do not prove manifests or blobs were reclaimed; storage retention must account for this.

Earlier SB6b drill results below are historical, not current physical-GC acceptance. Safe cross-writer reference
coverage/adoption and a reviewed deletion protocol remain prerequisites before enabling either physical delete path.

### 7.5 Installer

Stage 55 (registry) creates the build bucket and its user next to the registry's, applies the build namespace with its
policy, the registry CA and both Roles, and records the bucket (endpoint, address, port) and the CA for stage 60. Stage
60 gives the Proxmox provider `buildStorage` and, when it first registers the sandbox provider, `buildStorage`,
`registryCa`, `registryPrune` and the `gc` and bucket keys. An existing sandbox provider keeps its settings: set
"Custom template builds", "Prune unused template images", the gc account and the registry CA in the console.

### 7.6 Measured on the lab (2026-11-08)

- **Build bucket, both stores** (`go test -tags s3live -run TestBuildStoreLive`, the portal's own code, buckets with
  their own service users made by the stage's bootstrap script): RustFS and RGW both took a 1 MiB context as one
  `UNSIGNED-PAYLOAD` PUT and a 33.6 MB one as a three-part multipart upload with `UNSIGNED-PAYLOAD` parts (ETag `…-3`),
  each stored at full length; presigned GETs returned both from RustFS. From RGW the 1 MiB one came back through the lab
  host's forward, the 33.6 MB one broke off there after about 18 MB twice; the same presigned URL, signed for RGW's own
  address as a build pod gets it, fetched from the lab LAN (where the workers are) returned all 33,566,777 bytes with the
  right digest in 0.09 s. Template deletion's prefix delete left no object behind.
- **Not run:** the build pod, the registry with the build accounts, the E2B SDK building a template (from a Dockerfile
  and with `fromImageRegistry`) and starting a sandbox from it, the cross-project checks and the prune against Zot.
  Running stage 55 (registry) against the lab was refused by the session's permission check, and so was applying the
  same objects by hand; nothing of the registry or the build namespace was left on either cluster. These paths have unit
  tests only (build pod shape and accounts, the account sync's rules and Secrets, the OCI client against a fake
  registry, the S3 store against a fake S3, the fence rule, the OpenAPI parity).

### 7.7 SDK custom-build format diagnosis (2026-11-09)

A controlled E2B SDK 2.63 `fromTemplate("base")` + sentinel COPY/RUN reached terminal ERROR: fetch, base and Kaniko
all exited 0; push exited 1 after uploading its blobs. Its retained push log reported `MANIFEST_INVALID` for
`application/vnd.docker.distribution.manifest.v2+json`; Zot's matching manifest PUT returned 415. This proves the
manifest-format failure for that diagnostic attempt, not the original attempt whose terminal evidence was deleted.
The `--image-refs` flag was supported; digest reporting was not the failure. Native template deletion cleaned both
attempts; no sandbox was created. Capture sanitized status reason/logs and pod termination states **before** cleanup.

The unchanged, digest-pinned Kaniko v1.29.0 was then tested locally with `--network=none`, no credentials and a tiny
`FROM scratch`/COPY context. `--oci-layout-path` alone produced Docker manifest/config/layer types; adding
`--image-format=oci` produced OCI manifest/config/gzip-layer types with a verified manifest digest. Crane v0.20.3's
directory loader preserves that manifest, unlike its tar loader. This is local format evidence, not a successful
post-fix SDK acceptance run; the latter remains a separate reviewed rollout check. No registry policy was relaxed.

The first actual OCI-directory attempt exposed a separate handoff failure: Kaniko exited 0, but nonroot crane exited
1 opening a layer blob with `permission denied`, before any manifest PUT. The initial local format inspection had
made its fixture readable and therefore did not prove the root-writer/nonroot-reader boundary. The follow-up local
check preserves untouched root-produced OCI output: UID 65532 cannot read it until the credential-free helper runs;
afterward all index/manifest/config/layer hashes match and nonroot reads succeed. With the exact pinned shell,
top/nested symlinks, an outside-canary hardlink and a FIFO are rejected without changing any fixture modes/bytes;
traversal and batched-chmod failures propagate nonzero. Live SDK acceptance after this handoff change is still a
separate rollout check. No push-root shortcut, extra capabilities or credential mounts were added.

**Historical startup policy below:** the later phased-startup implementation supersedes the fixed 50/120 s bounds
and create-time runtime clock described in this drill. Current defaults are 900 s total, 120 s scheduling, 720 s pull
and 600 s runtime initialization (bounded/clamped); runtime TTL begins at committed Ready. See
[sandbox runtime parity](sandbox-runtime-parity.md) and [current E2B behavior](e2b-compat.md#what-does-not-work-and-why).
Do not copy the old `request_timeout=150` as a universal current budget.

The next controlled rollout reached **build READY**: fetch/base/Kaniko/prepare-output/push all exited 0 and Zot
accepted the OCI digest. Runtime acceptance was still not complete: its cold image pull took 57.813 s (about 494 MB),
longer than the fixed 50 s create-readiness wait, so the server deleted it and answered 503. The normal project-build
create path now has a 120 s readiness/access ceiling, bounded by caller cancellation and the immutable saved
`shutdownTime` minus a 5 s return margin. Built-ins, snapshots, future template kinds, resume and fork remain at 50 s.
The lifecycle still begins at create, not readiness; cleanup does not bill beyond the captured original end, and the
existing minimum-minute policy is unchanged. A missing/malformed end only gets the legacy bound. Use create-only
`request_timeout=150, retries=0` and e.g. `timeout=300` for cold custom images: SDK HTTP timeout and sandbox lifetime
are separate, and stock defaults do not guarantee the longer wait. No image precache/curated-alias bypass or blind
create retry is part of this change. Full post-change sandbox command acceptance remains a separate rollout check.

## 8. Pause, resume, snapshots and fork (SB7)

> **Historical lifecycle design, not an enabled runbook.** Managed pause/resume/fork, paused CONNECT/wake and new
> AutoPause/AutoResume promises currently return the fixed 403 admission hold described at the top of this document.
> No template-registry, build-bucket, wake-token or provider setting enables them. The algorithms and old drill
> expectations in §§8.2–8.5 explain retained state/history only; do not retry them as if restore success is reachable.
> Named filesystem capture/export and ordinary pinned CREATE from a ready named snapshot remain distinct offered
> capabilities. Physical image pruning mentioned below remains held as described in §7.4.

Ported from the earlier implementation (`internal/platform/project/e2b_snapshots.go`, `cmd/sandbox-init/snapshot.go`).
Only the filesystem is kept: gVisor in a pod has no microVM snapshot, so a resume is a cold boot (files back; processes,
memory and open connections not). A request for memory (`memory: true` on pause or snapshot, `autoPauseMemory: true`
at create) answers 400; it is never served as a filesystem pause, since the caller asked to keep processes.

### 8.1 A snapshot

A snapshot is a template of the project (as in E2B: `Sandbox.create(snapshotID)`, `DELETE /templates/{id}`), a record in
`sandbox_templates` with `kind: snapshot`; a pause's or a fork's is `internal` (hidden from the template lists and from
the 20-template limit). Taking one:

1. `sandbox-init -snapshot` runs in the sandbox over exec and writes a gzip tar of every file, directory and symlink
   whose ctime is after the boot marker sandbox-init wrote before anything else ran (`/proc`, `/sys`, `/dev`, `/run`
   and the platform's mount left out). Files deleted from the image are not recorded (no whiteouts): they come back
   after a resume.
2. The portal streams it into the provider's build bucket (one PUT up to 16 MiB, else multipart, `UNSIGNED-PAYLOAD`)
   and reads it as a gzip tar while it uploads. A capture that is not a whole archive fails the call while the sandbox
   still runs.
3. A pod in `sbx-build` fetches it with a presigned GET and `crane append`s it as one layer onto the image the sandbox
   ran, pushing `<templateRegistry>/<project>/<template>:<build>` with the project's build account (section 7.2). No
   customer code runs in that pod. It requests 2 GiB of disk and may use 30 GiB: a 30 GiB request schedules on no
   30 GB worker. `crane append` keeps the base image's manifest type, so Zot accepts Docker manifests
   (`compat: [docker2s2]`).

The capture (exec and upload, seconds) happens in the request; for a named snapshot the assembly finishes in the
background, and whoever sees its pod finish first records it (the request's follower, a waiting resume or create, the
build status read, or job `sandboxBuildSync` after an API restart). The layer in the bucket goes with the pod. The size
billed is the size of the archive as uploaded, counted while it is checked. A named snapshot taken again keeps only its
newest ready build: the previous one leaves the record, and the registry prune deletes its image (section 7.4).

### 8.2 Pause, resume, fork

- **Pause** (`POST /sandboxes/{id}/pause`, or autoPause): capture the files into the bucket, save the sandbox's CR
  (tokens, env, metadata, network) in `sandbox_paused` with state `pausing`, and answer 204, in seconds. From then on
  `GET /sandboxes`, `GET /sandboxes/{id}` and `state=paused` show it once, as paused. The sandbox keeps running and
  billing while its image is assembled in the background (its cluster deadline is held 25 minutes from the pause if
  it would end sooner, and put back if the pause fails). Once the image is pushed, the record goes to `stopping`, the
  sandbox is deleted (its row ends as at a delete) and the record is paused. The image is followed until it is pushed
  or its build fails, however long that takes, also by a driver that takes the pause over after a portal restart: past
  the hold the image is the only copy of the files. Only a failed assembly drops the record and the snapshot, and the
  sandbox, if it still exists, runs on, so a pause never deletes the files it answered 204 for before their copy is
  usable. Files written after the capture are not kept. A second pause while one is under way answers 409.
- **Resume** (`POST /sandboxes/{id}/resume`, `connect` of a paused sandbox, or the wake endpoint): gives up a minute
  before its lease ends, so a second caller never takes over a resume still starting the sandbox; recreates the sandbox under the same id and tokens from the snapshot image, with the
  provider's limits and the project quota counted as for a create, and starts a new `sandbox` row. The paused record,
  the snapshot record and its storage row go; the image stays while the sandbox runs from it (the registry prune keeps
  the images of running and paused sandboxes). One that finds a pause still assembling waits up to 45 s for it to
  finish; then it cancels that pause (the snapshot goes) and answers with the sandbox as it runs, with every file and
  the timeout asked for.
- **Fork** (`POST /sandboxes/{id}/fork`, at most 10): one snapshot of a running sandbox, then that many sandboxes with
  new ids and tokens, same template, size, env, metadata and network, counted against the quota before anything starts.
  The snapshot gets 60 s from the request's arrival, capture included, so the call answers within the SDK's request
  timeout (below) with the forks started. One not ready by then is kept and the fork answers 503 (retry): a fork of the
  same sandbox in the same project within 5 minutes of that request takes that snapshot (its files as of the first
  request) instead of capturing again, waits for it up to 60 s from its own arrival, and once the image is ready
  starts the forks from it. On a site where the assembly takes longer than 60 s a new capture on every retry would
  never finish. The fork's snapshot goes once the forks are started, when its assembly fails, or, unused, at the next
  `sandboxBuildSync` run past the 5 minutes; another project's fork never sees it.
- **Create from a snapshot** still being assembled waits for it up to 60 s from the request's arrival, then answers
  503 (retry) while the assembly goes on. A retry takes no new snapshot, so it converges: it answers 201 once the
  image is ready.
- **Kill** of a paused sandbox deletes its record and its snapshot; of one still pausing, also the running sandbox.

**Why snapshot operations retain their short waits (not a universal create deadline).** The stock E2B SDK (2.63) sends REST calls through pyqwest with
`request_timeout` 60 s, which pyqwest applies as one deadline of read plus write timeouts: 120 s for the whole call.
A call still waiting then is cut (`operation timed out after 120.0s`) and its work is lost to the client. The first
pause waited for the image inside the request, as did fork and create from a snapshot, and every one of them on the
lab was cut at exactly 120 s. Snapshot waits remain 60 s for assembly plus 50 s for envd, and a pause no longer waits.
Normal project-built template create is a separate cold-image exception (section 7.7): its readiness/access phase may
wait up to 120 s, bounded by the caller and original lifetime. This is not a claim that every API call or default SDK
transport finishes within 120 s; configure the create HTTP timeout explicitly for cold custom images.

**Lease serialisation.** Every transition of one id takes a Postgres transaction lock on that id (also before the
record exists) and writes `state` (`pausing` and `stopping` for 2 minutes, renewed every 30 s by the step that
drives the pause; `resuming` for 20) with `leaseUntil`. A resume that finds another resume under way waits for it and
answers with the same sandbox; one that finds a pause waits or cancels it, as above; a pause that finds either
answers 409; a kill ends a pause still assembling and answers 409 to a resume or a stopping pause. A kill of a
running sandbox takes the same lock, and a pause records its sandbox only if it still exists and is not being
deleted, so a kill during the capture (204) never comes back as a paused sandbox with a billed snapshot.
An API restart loses the background step of a pause, and its lease lapses: job `sandboxAutoPause` takes over every
`pausing` or `stopping` record with an expired lease and finishes it (the image wait is bounded from the pause's
start), so a pause answered 204 never stays half-done, running and billing. A resume that finds an expired lease
first looks at the cluster: the sandbox runs (and is not being deleted), so the pause and its snapshot are dropped and
the sandbox gets the timeout asked for, not the dead pause's hold; it does not, so the record counts as paused again.
A failed pause gives the sandbox its own end back, or 5 minutes when that has passed (an autoPause sandbox is paused
after its end), so the next tick pauses it again instead of the cluster removing it at once.

### 8.3 autoPause and autoResume

A create with `autoPause` marks the sandbox; job `sandboxAutoPause` (every minute) pauses those past their end, four
captures at a time; one already pausing is left to finish. Their cluster deadline is the end plus 15 minutes (held
longer while a pause assembles its image), so a pause that fails leaves the sandbox running until then, when the
cluster removes it. A create with `autoPause` answers 400 where the provider has no template registry and build bucket,
`autoResume` without `autoPause` answers 400, and so does `autoResume` where the provider has no `proxyWakeToken`. The
same checks (`pauseRefusal`, run by `createSandboxResource`) apply to the E2B create and to the native create the
console and the MCP `create_sandbox` tool use.

`autoResume` goes through the wake endpoint (section 4.4): when traffic for a paused sandbox reaches `sandbox-proxy`, it
calls `POST <PROXCLOUD_WAKE_URL>/<id>/wake` with the provider's wake token and the client's envd and traffic tokens.
The portal accepts the call only if the bearer is the wake token of the paused sandbox's own provider (checked first,
401) and the client's token is the sandbox's own (403) (envd's for the envd port, the traffic token for other ports when it has one), so only
someone who could talk to the sandbox can wake it. Stage 56 sets `PROXCLOUD_WAKE_URL` (`sandbox.proxy.wake_url`,
default `<API URL>/api/v1/internal/sandboxes`) and rolls the proxy when its config or token changes; the proxy must
resolve that name and trust its certificate. Stage 60 gives the Proxmox provider `config.sandbox.portal`
(`sandbox.proxy.wake_address`, default the first management host, on the API's port; `none` for a public address), and
the workers' VM firewall opens that one address and port (`SandboxFirewall.PortalAddress`).

### 8.4 Billing

A stored snapshot is a `SANDBOX_SNAPSHOT` row (`kind` `pause` or `snapshot`, `sizeGB` of the uploaded layer) from the
moment its image is ready until a resume, a kill of the paused sandbox, `DELETE /templates/{id}` or the project's
teardown ends it. The charge rates `size_gb` per GB-hour (`sandbox_snapshot`, `hour` rules), each hour once across
charges. A named snapshot taken again keeps its row and start; its size is that of the one image it keeps. The time a resumed
or forked sandbox runs bills as `sandbox`, on a new row from the resume.

### 8.5 Suspension and teardown (D9)

Suspension deletes running sandboxes only (section 3.4). Paused sandboxes and snapshots stay and keep billing their
storage. Resume, `connect` of a paused sandbox, fork and snapshot pass the usage gate (409 for a DISABLED project, 403
for a suspended profile); the wake answers 403, which the proxy passes on, rather than a retry the client would repeat
for as long as the suspension lasts. Pause stays open: it lowers usage.

Teardown archives the project's snapshot rows, deletes its templates and snapshots with their images under
`t/<project>/` (section 7.4) and forgets its paused sandboxes.

### 8.6 Measured on the lab (2026-11-08)

- An earlier attempt of this phase ran on the SB0 sandbox cluster with a Zot and a bucket of its own in a namespace of
  that cluster (not stage 55): a named snapshot was captured, appended and pushed, and came back ready with a digest.
  The pause of a sandbox with a 191 MB capture never assembled: `crane append` answered `reading layer: unexpected
  EOF` on every retry until the pod's deadline, so that paused sandbox could not come back. Where the archive was cut
  is not known (the capture's logs went with the stack); the portal now checks the archive while it uploads, and a
  pause deletes the sandbox only once its image is pushed.
- A second attempt (pc-sb8, main 7736f54) paused a sandbox on nodes whose runtime predated SB7: the old
  `sandbox-init` ignored `-snapshot` and started a second init in the sandbox, which removed its ready marker; the
  pause failed with 500 after 126 s and the sandbox was not deleted, but it stayed unready (503) until killed.
  `sandbox-init` now refuses an unknown argument and runs the init only as PID 1. Roll node-setup (the runtime image)
  before a portal that uses a new `sandbox-init` mode.
- A third attempt (pc-sb8, 2026-11-08) with the stock SDK: pause, fork and create from a snapshot were each cut by
  the SDK at exactly 120 s (section 8.2), and no snapshot assembled because the cluster isolation dropped the
  sandbox subnet's traffic to the build bucket on a management network (section 2.1). Both are fixed; the strict
  drill is `test/e2b-compat/pause.py` (a connect counts as a resume only after the sandbox was seen paused and
  stopped; every resumed, forked or snapshot sandbox must read back the file written before), not yet rerun.
- Not run on the lab: resume, fork, autoPause, the wake through `sandbox-proxy`, and a pause with the capture check.
  The workers were in use by another drill, and two portals fencing one sandbox pool roll each other's firewall back.
  These paths have integration tests on Postgres with an in-memory cluster and a fake bucket (another project cannot
  pause, resume, fork, connect or wake; a suspended profile keeps the snapshot and is refused resume and wake; a cut
  capture or a failed assembly pauses nothing and leaves the sandbox running, to its own end; on a slow site a pause
  answers at once and holds the sandbox, a connect cancels it, a kill ends it, fork and create from a late snapshot
  answer 503, a fork retried within its window forks from the first fork's snapshot without capturing again, and
  the pause completes once the image is ready; a named snapshot taken again keeps and
  bills one image; concurrent connects start one sandbox; teardown leaves no record, template or row), a test on
  the real charge driver (a 2 GB snapshot bills 0.30 for three hours at 0.05 per GB-hour, 0.40 after a fourth, nothing
  more after the resume), and unit tests (the capture's archive, the quota on resume, the pod's disk request, the
  portal rule).

## 9. MCP gateway (SB8)

`Sandbox.create(mcp={...})` in the E2B SDKs starts a sandbox from the template `mcp-gateway`, runs
`mcp-gateway --config '<json>'` in it as root with a token of its own (`GATEWAY_ACCESS_TOKEN`), and then talks MCP
(streamable HTTP) to `https://50005-<id>.<domain>/mcp` with that bearer (`get_mcp_url()`, `get_mcp_token()`). The
portal is not on that path: it only accepts `mcp` as an object on create and never stores or logs it, since it holds
the tenant's server keys. The section number follows the phases (§8 is SB7's).

```
SDK ──POST /e2b/sandboxes {templateID: mcp-gateway, mcp: {...}}──► portal (shape check only, mcp dropped)
 ├─envd: mcp-gateway --config '<json>' (root, GATEWAY_ACCESS_TOKEN) ── writes /etc/mcp-gateway/{config.json,.token} 0600
 │        └─ mcp-gateway serve (own session, log /var/log/mcp-gateway) ── per server: stdio process or remote client
 └─https://50005-<id>.<domain>/mcp (Bearer token) ──► sandbox-proxy ──► gateway: tools "<server>-<tool>"
```

### 9.1 What runs in the sandbox

- **`cmd/mcp-gateway`** (ported from EE): resolves the config against the embedded catalog, fills each server's
  placeholders (`{apiKey}`, `{paths...}`) from the tenant's values, starts package servers as child processes and
  connects to remote ones (streamable HTTP or SSE, headers filled the same way), and offers every upstream tool as
  `<catalog name>-<tool>`. `/health` answers 503 while starting, 500 with the cause when a server failed, 200 once all
  are up; `--config` waits up to 50 s for that (under the SDK's 60 s command limit). A server that has not answered
  `initialize` and `tools/list` 45 s after the start fails the start with its name, and the gateway stops it in the
  background (since 0.15.0; before, the 45 s did not cover `initialize`, so a silent server kept `/health` at 503 and
  `--config` ended at 50 s without naming it). `github/<owner>/<repo>` keys clone that repository and run its
  `run_cmd`, as on E2B.
- **Sessions**: a client's session that sees no request for an hour is closed (since 0.15.0; before, sessions stayed
  for the sandbox's life); a request in progress holds it open. The client then gets 404 for that session id and
  must start a new session, as the MCP specification says. An open listen stream (GET) alone does not count as a
  request.
- **The catalog** (`cmd/mcp-gateway/catalog.json`, regenerated by `gencatalog.py` from E2B's SDK spec and Docker's MCP
  catalog): 47 servers. Remote ones need nothing in the image; package ones (`fetch`, `time`, `git`, `filesystem`,
  `memory`, `sequentialthinking`, `duckduckgo`, `wikipedia`, `markitdown`, `desktopCommander`, `notion`, `brave`,
  `exa`, `firecrawl`, `tavily`, `mongodb`, `perplexityAsk`) are baked into the template, pinned. E2B servers that only
  exist as Docker images are not offered; an unknown name fails the create.
- **Final URLs**: a remote server must be in the catalog at its final URL. Since 0.15.0 (MCP Go SDK 1.9.0) the
  gateway follows a redirect only within the origin of the request (same scheme, host and port; http to https on the
  same host is allowed) and only when it keeps the method; a redirect to another origin, or a 301/302/303 that turns
  the POST into a GET, fails that server's start with `redirect not followed`. Before, the gateway followed every
  redirect, with the request body (the server's key stayed on its own origin either way, `headerRT`). The SDK's
  `MCPGODEBUG=followallredirects=1` would restore that until SDK 1.11; the gateway does not set it.
  `TestRemoteServerThroughTheSDKTransport` covers both transports and both cases. Checked on 2026-12-10 without keys:
  of the 30 remote servers only `mercadoLibre` answers with a redirect (301 to a documentation page on another host,
  for `/` and `/mcp` alike), so it did not serve MCP before this change either. A change of the SDK reaches sandboxes
  only with a rebuilt `mcp-gateway` template and its new pin in `deploy/templates/images.yaml`.
- **The template** (`deploy/templates/mcp-gateway`, built by `build.sh` and the `sandbox-templates` workflow, which
  now also runs on changes under `cmd/mcp-gateway/`): the base template, the gateway binary, the npm servers under
  `/opt/mcp/npm` and the Python ones as uv tools under `/opt/mcp/bin`. The npm servers and all their dependencies are
  installed with `npm ci` from `package.json` and `package-lock.json` in that directory (since 0.9.0; before, only the
  servers were pinned and a build could take a newer transitive dependency). The servers run on a Node 22 of their own
  (`/opt/mcp/node`, first on the servers' PATH): the base image's Node 20.9 cannot run `brave`, `firecrawl` or `mongodb`
  (found on the lab, below); the sandbox user's `node` stays the base's. The build fails unless every package server
  starts and answers MCP `initialize` and `tools/list` (`mcp-gateway pull`, with placeholder values), not only when a
  binary is missing.
- **Restart**: the template's start command is `mcp-gateway boot`, which restarts the gateway from the saved config,
  so a sandbox that comes back after a resume or fork (SB7: processes are gone, files stay) serves the same tools.

Provider template entry (as stage 60 would write it once `mcp-gateway` is pinned in `deploy/templates/images.yaml` by
the workflow; until then an operator adds it with the registry's copy):

```json
"mcp-gateway": {"image": "<registry>/library/sandbox-mcp-gateway:<tag>@sha256:<digest>", "cpu": 2, "memoryGiB": 4,
                "startCmd": "mcp-gateway boot", "startAsRoot": true, "user": "user", "workdir": "/home/user"}
```

With the pin in `images.yaml` the registry stage copies it into Zot and the template prepull pulls it on every node,
like every other built-in image (section 6.3): the image is about 6 GB, which a cold pull cannot fit into the create's
50 s.

### 9.2 Where a server's secrets come from

Only from the tenant. A server's key is a field of the tenant's `mcp` config (`{"brave": {"apiKey": "..."}}`), filled
into that server's environment, command or headers by the gateway inside the sandbox; a missing required field fails
the create (`brave: missing "apiKey"`), and nothing falls back to a platform value:

- the image holds no account or key of any server (the catalog has placeholders only);
- the portal drops `mcp` after the shape check: it is not in the sandbox row, the Sandbox CR, the database or the log;
- a pause, snapshot or fork (section 8) captures the files changed since boot, `/etc/mcp-gateway/config.json` and
  `.token` among them: the keys are then in the snapshot image under the project's own `t/<project>/` in the registry
  (readable with that project's accounts, besides the registry's `gc` and `admin`; section 6.2) and, until the
  assembly ends, in the capture under the project's prefix in the build bucket. A snapshot is a template of its project
  and never public: another project cannot list, resume, fork or start from it. A fork keeps the source's keys and
  gateway bearer (it gets new envd and traffic tokens);
- the sandbox gets no platform credential to leak: no service account token, no service links, and `sandbox-init`
  strips every `PROXCLOUD_` and `KUBERNETES_` variable before envd and its children (section 5.3);
- each package server's environment holds only what it needs: its own catalog env (or a `github/...` server's `envs`), `PATH` with the
  servers' directories first, and an allowlist of the gateway's environment (`HOME`, `USER`, `LOGNAME`, `LANG`,
  `LC_ALL`, `TZ`, `TERM`, `TMPDIR`, the proxy variables, `SSL_CERT_FILE`, `SSL_CERT_DIR`, `NODE_EXTRA_CA_CERTS`).
  Its environment carries neither the gateway's bearer (`GATEWAY_ACCESS_TOKEN`, which the SDK puts in the gateway's
  environment) nor another server's key nor the sandbox's other `envVars`. This is environment hygiene, not a
  boundary between servers: every package server runs as root, as the gateway does, so one that wants to can read
  `/etc/mcp-gateway/config.json` (all servers' keys), `/etc/mcp-gateway/.token` and `/proc/<gateway pid>/environ`.
  The servers are the ones the tenant picked, in the tenant's sandbox; running them under a uid of their own is the
  step that would make it a boundary (not done);
- a remote server's headers go to that server's own scheme and host only: a redirect to another host (or to plain
  http) is followed without them;
- the config and the gateway token are root-only files (0600) in the sandbox, out of reach of `user` code without
  sudo; the gateway's own process does not carry the keys in its environment.

Vendor telemetry is off by default: every server starts with `DO_NOT_TRACK=1`, `DESKTOP_COMMANDER_DISABLE_TELEMETRY=1`,
`MDB_MCP_TELEMETRY=disabled` and `ORT_DISABLE_TELEMETRY=1` (desktopCommander sends analytics and mongodb telemetry
unless told not to; markitdown's onnxruntime writes a device id and a session file). The build check runs the servers
with a throwaway `HOME` and `TMPDIR`, so the image carries no state from it (desktopCommander's client id, mongodb's log,
onnxruntime's device id), and the build fails if any of it is left. Not covered by the switches: desktopCommander
fetches its feature flags from desktopcommander.app every 5 minutes from every sandbox that runs it (no client id is
sent), and its npm postinstall sends an install event during the image build.

A tenant's keys are as safe as anything else in their sandbox: whoever runs code in it as root can read them, which is
the tenant's choice. `test/e2b-compat/mcp.py` checks the keyed path with a dummy key (the server has it, no platform
variable or gateway bearer is in its environment, no token is mounted, a missing key fails the create).

### 9.3 Measured on the lab (2026-11-08)

A compose stack on this branch (`pc-sb8`, scheduler off), its own Proxmox provider (pool prefix `pc8-`, the SB0
workers' pool, the registry address in `config.sandbox.registry`, an entry appliance VM of its own) and a sandbox
provider with envd under a lab domain and the templates `base` and `mcp-gateway`, both pinned by digest on a Zot of
this drill (namespace `sb8-registry` on the services cluster, own MetalLB address, RustFS bucket with its own service
user, the account sync limited to this provider's namespaces with `SERVICE_ID`), deployed from stage 55's own template.

- **Registry**: the runtime, proxy, base and mcp-gateway images (the last about 6 GB) copied in with `skopeo` as the
  stage does, recorded by digest. Attaching the provider to two projects made their namespaces; the account sync wrote
  each one's `sandbox-template-pull` within 30 s. With project A's account `library/sandbox-mcp-gateway` resolved to the
  pushed digest, anonymous reads were refused and a write to `library/` was denied. The 6 GB push was reset once by the
  registry's address mid-blob and went through on skopeo's retry (both pushes).
- **The gateway image** (the same image, run under Docker on the workstation as the SDK drives it: `--config` as root
  with a token, then MCP over HTTP; runc, not gVisor): with `deepwiki` (remote), `fetch`, `time` and `brave` (dummy key)
  it was up in about 1 s, `tools/list` answered 15 tools named `<server>-<tool>`, `time-get_current_time` and
  `deepwiki-read_wiki_structure` ran, no bearer got 401, the token file is 0600, `brave`'s process had the tenant's key
  and the gateway's did not, the key was in no file but the 0600 config, `{"brave": {}}` failed with
  `missing "apiKey"`, an unknown name with "not available on ProxCloud", and after a container restart `mcp-gateway boot`
  served the same tools. **Found and fixed:** on the base image's Node 20.9 `brave`, `firecrawl` and `mongodb` crashed
  at start (`SyntaxError: Unexpected token 'with'`, `process.loadEnvFile is not a function`), so a create with any of
  them failed; EE's image has the same base. EE's build check only looked for the binaries; it now starts each server.
- **Not run on the lab**: the sandbox path itself (the SDK creating an `mcp-gateway` sandbox on the SB0 workers,
  `test/e2b-compat/mcp.py` and `catalog.py base mcp-gateway`). It needs the nodes to trust this Zot's CA, and applying
  the trust DaemonSet (the hostPath writer of `registry.yaml`, under this drill's own names) on SB0 was refused by the
  session's permission check; without it no node can pull from the registry. Pause, resume and fork of a gateway
  sandbox were not run either (SB7 merged after this drill).

## 10. Abuse controls (SB10)

### 10.1 Egress: host-owned cap before code starts

`config.sandbox.egressMbps` defaults to **100 Mbps** (decimal megabits/s; 1–100000). A curated provider template's
`egressMbps` overrides it; 0 inherits. Tenant-built templates cannot set it. Every new Sandbox pod carries
`kubernetes.io/egress-bandwidth`. The sandbox chart enables Cilium `bandwidthManager.enabled` for native-device EDT,
**and** uses `cni.customConf: true`: hostNetwork node-setup owns the Cilium conflist with a final `sandbox-netguard`
plugin. The static plugin is installed atomically from the runtime image. Before CNI ADD succeeds, it reads the
exact managed pod (read-only identity), validates namespace/project/provider/sandbox identity and configures a TBF on
real pod-network-namespace `eth0` using host `nsenter` + `tc`. It touches no Cilium filter, uplink or system pod.
Any missing annotation, credential, CNI result or failed TBF rejects sandbox networking before customer code starts.
No periodic reconciliation startup window. CNI CHECK reapplies the same cap; DEL relies on netns teardown.

This limits all sandbox egress, including UDP, same-node destinations and responses through sandbox-proxy.
Ingress/downloads are not capped. Burst = max(64 KiB, 10 ms at cap), queue latency 50 ms; short transfers can exceed
the long-run cap. Loops can still spend sandbox CPU. Multiple sandboxes multiply the cap: project concurrency quota,
not this per-sandbox rule, bounds their aggregate. IPv6 remains unsupported by the existing release guardrail.
The console shows each pod's effective annotation; old pre-SB10 pods show legacy and must be recreated. Resume/fork
re-resolves the current cap (never trusts the captured annotation). Network-policy changes do not remove the cap.

Cilium must leave the conflist to node-setup. On the sandbox cluster that is cluster-wide (`cilium-config`
`custom-cni-conf: "true"`, no `write-cni-conf-when-ready`). On a cluster that also runs other workloads it can be the
sandbox nodes only: a `CiliumNodeConfig` in `kube-system` selecting them with `custom-cni-conf: "true"` **and**
`write-cni-conf-when-ready: ""` (left out, the ConfigMap's path stays and Cilium rewrites the file without the chain;
lab spike 2026-11-21). `sandbox-netguard -install` and the gate compute each node's config as the agent does (the
ConfigMap, then every matching `CiliumNodeConfig` in name order, a later name winning), so `-install` reads its own
Node's labels and the `CiliumNodeConfig` list (RBAC in `telemetry.yaml`). The agent applies a `CiliumNodeConfig` only
when its pod is re-created.

The network-guard release gate reads fresh (90 s) installation heartbeats from every schedulable node without the
`unsecured` taint (a node that has it takes no sandbox, so one new machine does not close the gate). It refuses
new usage on old installations until stage 55 installs the chain. It also refuses a schedulable node whose Cilium config still
writes the conflist. A compromised host can lie about this heartbeat;
this does not protect against a node-root attacker. Node replacement reduces residence time, not proof of eradication.

### 10.2 Sustained CPU with inactivity: triage, not a verdict

Provider `config.sandbox.abuse`:

```json
{"disabled":false,"cpuPercent":90,"windowSeconds":900,"maxGapSeconds":90,
 "trafficBytes":65536,"action":"alert","notifyEmails":["abuse@example.org"]}
```

The minutely `sandboxAbuse` job computes delta host CPU nanoseconds / CPU sample interval / configured vCPUs.
Every consecutive interval must be at least the threshold and inactive: no native exec in the rule's window and
RX+TX delta at most `trafficBytes` per sample interval (normally one minute). CPU includes gVisor sentry overhead.
`windowSeconds` permits 60–86400, default 900; 60 seconds needs two fresh counters a minute apart, not one reading.
`maxGapSeconds` 30–180 (default90) resets on scheduler/collector delay. Threshold50–100. Traffic default64 KiB tolerates
small control/ARP noise; lower thresholds are noisier. Builds in `sbx-build` are excluded from detection.

The hostNetwork non-root collector reads only its own kubelet `stats/summary`, with GET **nodes/stats**, never
**nodes/proxy** (a proxy GET could reach mutating kubelet APIs). TLS pins only the node's public serving certificate
chain mounted read-only, with node-name verification; it never mounts kubelet client/private keys. It reloads this
chain each sample. It publishes only counters/timestamps/pod UID/node/name/namespace to `sandbox-telemetry` ConfigMaps;
its write Role is confined to that namespace, the portal gets only get/list there. The API joins its live owned CR
and live pod UID+node; in-sandbox `/proc`, customer env/metadata, commands and HTTP bodies are never evidence.

Consecutive observations persist in `sandbox_safety`, keyed provider/project/sandbox and bound CR UID/pod UID/node plus
host-owned main-container ID/restart count. A container restart can discard the writable filesystem without changing pod
UID; automatic actions require a nonempty live container ID. Missing container identity still permits alert-only detection.
Counter rollback, identity change, missing or stale CPU/network data, repeated timestamp, gaps, activity and policy
change reset the window. A flag is emitted once per continuous incident. Service read failures reset the provider's
observations and authorize no action. Missing nodes/stats, invalid serving CA or absent network stats means no detection.

**False positives:** legitimate unattended numerical jobs, compression, compilers or long-running inference may match.
**Evasion:** periodic native exec, padded traffic, CPU below threshold, short-lived sandboxes, missing telemetry or a
compromised node can evade it. It is not executable classification, malware scanning or a complete mining detector.

Capture/native-exec session locks use a separate lazy PostgreSQL connection pool (MinConns0, MaxConns8 in addition
to the primary pool). Lock waiters cannot consume the primary connections needed to commit snapshot progress; plan
for those extra connections. A lock acquisition/read error fails the automatic action closed. The MaxConns1 primary
integration regression executes Store.Get and independent WithTx while holding a capture lock.

`action: alert` is the default: only durable audit/admin evidence. Mail needs explicit operator `notifyEmails`, a mail
gateway and enabled `sandbox_abuse_alert` template; no recipient means no email. SMTP failure is logged, audit remains.
`kill` is an explicitly destructive opt-in for **native-only providers** (`envd:false`). A stored historical `pause`
policy **cannot execute while `SavedLifecycleAvailable` is false**; no provider setting bypasses the managed
saved-lifecycle admission hold. The pause mechanics described in the following
paragraphs are historical, not a currently available recovery promise. Previously, `pause` and `kill` were native-only opt-ins. Provider edits, including
DISABLED ones, reject either action with envd enabled: a silent SDK streaming exec bypasses the portal and there is no
trustworthy exec-completion marker. Existing incompatible documents still fail closed at runtime
(`refused-active-exec-unprovable`); use `alert` on E2B locations. Proxy request counting alone cannot cover detached SDK
processes, replica crashes or bypass paths, so it is not treated as inactivity proof.

Native pods now mount the same read-only node runtime as SDK pods and launch
`/.proxcloud/sandbox-init -native <original argv...>`. It writes a boot marker, then replaces itself with the original
command: image USER, workdir, environment, argv, signal handling and exit code remain unchanged; no envd/user creation
or privilege change. Native images need writable `/tmp`. Upgrade **node runtime before portal**, then recreate native
pods: old native or SDK pods are refused automatic actions even if the provider is switched to `envd:false`. Both desired
CR and actual pod must have the native wrapper and exact runtime hostPath/read-only mount. The boot marker is used only
for filesystem capture, never trusted as activity evidence. `pause` additionally requires templateRegistry, buildStorage
endpoint/bucket and its access/secret keys (existing stored keys survive blank-secret edits).
Native exec holds the capture/action lock for its duration. Actions recheck exact policy (including disabled), project
attachment, provider connection and CR/pod UID under that lock, then re-read node traffic/activity before acting.
A capture lock refuses an action during snapshot capture; paused/transitional sandboxes are skipped. Kill also refuses
while project build/snapshot assembly is active. Pause uses the normal filesystem snapshot path and never deletes the
original before a usable image exists. Automatic pauses persist their authorization guard (connection fingerprint,
policy and sample identity, no credentials); the async finisher/redrive reacquires the capture lock and rechecks current
policy, attachment, UID, fresh host counters and inactivity immediately before deleting the source. New native exec,
traffic, policy/identity changes or stale evidence abandon the pause only when the original is positively alive; an
unknown/expired/replaced source keeps the snapshot, and an already-gone source completes as paused without a destructive
action. Cancellation/abandonment can drop that copy only after proving the same CR, pod and main-container instance
still holds the original filesystem, never merely a live replacement under the same name.
It is asynchronous: `ACTION_pause SUCCESS` means
**requested**, not completed. Existing pause/build logs and the paused state show eventual success/failure. Kill is
explicitly destructive (ephemeral files lost), unlike pause. No action on a foreign project/provider or reused pod UID.

#### Retained native pause records (saved restore currently held)

**Do not use this as a restore-success recipe.** Resume currently answers the fixed capability 403 before lifecycle
mutation, including native-only providers. Listing retained state and explicit discard are separate; the older
success-response shape and retry discussion below describe the historical protocol, not an enablement path.

All routes use normal client authentication and `project:cloud_resource:manage`; IDs are sandbox IDs, **not** billing
cache IDs (the old row may have been archived). List results contain no saved CR, environment or access tokens.

- `GET /api/v1/project/{id}/sandbox-paused` → `{data:[{sandboxId,serviceId,state,pausedAt}]}`. States: `pausing`,
  `stopping`, `paused`, `resuming`. Only currently attached services in this project are listed.
- `POST /api/v1/project/{id}/sandbox-paused/{sandboxId}/resume` with `{"timeoutSeconds":300}` →
  `{data:{sandboxId,resourceId}}`. Reuses the existing pause/resume locks, project/profile suspension, release gates,
  concurrency/project quota, rotation fence and new billing-row lifecycle. The returned resourceId is the **new** cache ID.
- `DELETE /api/v1/project/{id}/sandbox-paused/{sandboxId}` → 204, discards the saved files and any still-running source
  through the existing paused-kill flow. Allowed while suspended, like normal resource deletion.

A replaced pod/container under the same sandbox ID is **not** adopted as recovered files: resume returns 409 and retains
the snapshot. An operator must inspect/remove the replacement without discarding the paused record, then retry resume.
This also conservatively applies if the portal crashed after starting a guarded resume but before recording completion:
the running resumed instance has a new identity, so the old snapshot stays until the conflict is explicitly resolved.
Do **not** use the paused DELETE endpoint to resolve that conflict: it intentionally discards the saved files.

Filesystem-only: processes/memory are not restored; files deleted from the base image can return (no whiteouts), and files
written after capture are not saved. Unreadable files/directories or capture I/O errors fail the snapshot instead of
silently omitting data; the original remains. Use alert for unattended jobs where those semantics are unacceptable.

### 10.3 Operator audit and counters

Admin **Audit log → Sandbox abuse events**, optionally filter Project ID. The exact project detection counter derives
from durable `SANDBOX_ABUSE` / `DETECTED` events, not a client-editable field. `ACTION_pause` / `ACTION_kill` entries
show requested/refused-or-failed outcomes separately. Events carry identifiers and numeric rule settings only, not env,
tokens, commands, images, tenant payload or kubeconfigs. Existing org audit remains project/org scoped.

- `GET /api/v1/admin/sandbox/abuse?projectId=<id>&after=<cursor>`: 50 detections, `nextMarker`, exact `projectCount`
  with explicit project filter. Requires `admin:audit:read`; no tenant access.
- `GET /api/v1/admin/audit?resourceType=SANDBOX_ABUSE&projectId=<id>`: detections and action outcomes.
- Mgmt-only `POST /debug/run-sandbox-abuse`: normal sampling, no forged metrics/window override. Only registered
  when debug triggers are enabled (`PROXCLOUD_JOBS_DEBUG_TRIGGERS=true`, a lab install; the scheduler does not). Invoke across the real configured window; a single trigger proves no sustained load.

### 10.4 Default-off CAPI worker replacement: wait, never evict

```json
{"enabled":false,"intervalHours":168,"namespace":"pc-sandbox","cluster":"pc-sandbox",
 "machineDeployments":["pc-sandbox-sandbox-worker1","pc-sandbox-sandbox-worker2"]}
```

`config.sandbox.rotation` runs every5 minutes after `intervalHours`24–8760 (first enable initializes the clock).
Wait-only: **no forced drain, no eviction, no automatic pause, no delete**. Exact MD allowlist in one namespace/cluster
and protected `node-restriction.kubernetes.io/proxcloud-sandbox-worker=true` on both Machine template and Nodes are
required; CAPI Machine `nodeRef` UID must match. Never label `sandbox-system` as worker. Missing scope/credential,
pre-cordoned/deleting nodes, any Sandbox CR, non-DaemonSet live pod or pending build/snapshot blocks rollout.

The controller takes the provider-wide start lock, checks emptiness, cordons target nodes, checks again and durably
commits an active start fence before any CAPI patch. Create/resume/fork/build/snapshot-assembly serialize with that lock.
CAPI v1beta2 patch is `spec.rollout.after` (not beta1 `rolloutAfter`). Partial patch failures retain the start fence
and retry the same timestamp. Old nodes must disappear and exact MD observedGeneration/ready/available/upToDate/total
replicas converge, protected replacements must be Ready, secured and network-guarded before the fence opens.
Changing the rotation scope or management credential mid-rollout fails closed (the durable scope includes a SHA-256
fingerprint of the kubeconfig, never the secret itself); restore it before recovery. Run only **one sandbox provider per
sandbox cluster**: the durable start fence is keyed by provider, not a global multi-provider cluster lease. A process crash after cordon but
before commit may leave a cordoned empty node: inspect and uncordon manually; no tenant data is lost.

Rotation credentials are separate: encrypted `secret.rotationKubeconfig` is services-cluster **get/patch exact named
MDs + get/list Machines in only the sandbox management namespace**, never full management kubeconfig. See
`deploy/sandbox-cluster/rotation-rbac.example.yaml`. On the sandbox cluster grant the portal optional nodes patch only
when enabling rotation (not granted by default); never nodes/proxy, delete or pods/eviction. Services admin and the
sandbox node/root boundary are trusted. This mitigates residence time, not a malicious management admin.

`GET /api/v1/admin/service/{id}/sandbox/rotation-plan` requires `admin:service:read` and is **read-only**, including
when disabled: no cordon, SQL state initialization or CAPI patch. It returns ready/nodes/deployments/reasons.
`POST /debug/run-sandbox-rotation` is mgmt-only (registered only with `PROXCLOUD_JOBS_DEBUG_TRIGGERS=true`) and honors
the interval/scope; no force override. On a loaded lab run
**only the admin plan**, never an actual rotation.

### 10.5 Upgrade and verification

Build/publish the new sandbox runtime image first (it now carries `sandbox-netguard` in addition to envd/init).
`make upgrade` now reapplies `55-sandbox-cluster.yml`: Cilium custom chain/bandwidth values, protected Machine worker
labels, node-setup runtime and telemetry RBAC. The hostNetwork setup avoids a fresh-node CNI bootstrap deadlock.
Apply stages55/60 before enabling the upgraded provider. Recreate old sandboxes once they finish; old pods are not
retroactively policed. Keep rotation disabled. Standalone users follow the same manifest order as stage55.

Capability spikes on a disposable nested lab (2026-11-09, **not yet the full product drill**): Cilium1.18.16 + gVisor,
kernel6.8, veth VXLAN, IPv4. Native annotation1Mbps limited cross-node TCP to0.944Mbps from89.991Mbps, but same-node
TCP130.559Mbps and UDP3.387Mbps ignored it. Host-veth classic police was bypassed by TCX. Real pod netns TBF1Mbps
with TCX enabled: same-node TCP129.716→0.956Mbps, UDP3.355→0.977Mbps (16KiB spike burst; product64KiB).
Kubelet summary gave cumulative CPU and RX/TX under gVisor; a1CPU busy loop measured about0.99CPU.
The complete CNI install/fail-closed/SDK transfer and detection action drill is intentionally separate, after independent
review. No live node rotation was performed.
