# Current support boundaries and first-release readiness

Status snapshot: **2026-12-25**, the patch `v0.17.1` tagged on `4e8dd82d` 2026-12-24 and published as Latest, on the
release branch `release/v0.17`, on top of the stable `v0.17.0` (tagged on `b9d6fe06` the same day). It had no candidate:
the images built from the release commit ran on a test site before the tag was pushed
([below](#managed-services-lab-rounds)). After the tag the branch moved to `0.17.2-dev`. This is an
evidence summary, not a release announcement or a production SLA.
`v0.4.0-rc.1` (tag 2026-11-11) was published as a non-latest prerelease, `v0.4.0` (tag 2026-11-12)
as the first stable release, `v0.5.0` (tag 2026-11-13) as the second, the patches `v0.5.1` and `v0.5.2` and the
stable `v0.6.0` (tags 2026-11-14), and `v0.7.0-rc.1` as a non-latest prerelease and the stable `v0.7.0` (tags 2026-11-15), the stable `v0.8.0` (tag 2026-11-17), the patches `v0.8.1` and `v0.8.2` (tags 2026-11-18), and `v0.9.0-rc.1` and `v0.9.0-rc.2` as non-latest prereleases, the stable `v0.9.0` and the patch `v0.9.1` (tags 2026-11-19), and `v0.10.0-rc.1` as a non-latest prerelease, the stable `v0.10.0`, and `v0.10.1-rc.1` and `v0.10.1-rc.2` as non-latest prereleases (tags 2026-11-20), and the stable `v0.10.1`, `v0.10.2-rc.1` as a non-latest prerelease, the stable `v0.10.2` and `v0.11.0-rc.1` as a non-latest prerelease (tags 2026-11-21), and `v0.11.0-rc.2` as a non-latest prerelease and the stable `v0.11.0` (tags 2026-11-22), and `v0.11.1-rc.1` (tag 2026-11-23), `v0.11.1-rc.2` and `v0.11.1-rc.3` (tags 2026-11-24) and `v0.11.1-rc.4` and `v0.11.1-rc.5` (tags 2026-11-25) as non-latest prereleases, and the stable `v0.11.1` and `v0.12.0-rc.1` (tags 2026-11-26), `v0.12.0-rc.2` (tag 2026-11-27) and `v0.12.0-rc.3` (tag 2026-11-29) as non-latest prereleases, and the stable `v0.12.0` (tag 2026-11-29), and `v0.13.0-rc.1` (tag 2026-11-30) and `v0.13.0-rc.2` (tag 2026-12-02) as non-latest prereleases, and the stable `v0.13.0` (tag 2026-12-03), and `v0.14.0-rc.1` as a non-latest prerelease and the stable `v0.14.0` (tags 2026-12-04), and `v0.14.1-rc.1` (tag 2026-12-05) as a non-latest prerelease, and the stable `v0.14.1` (tag 2026-12-06), and the stable `v0.14.2` (tag 2026-12-07), and the stable `v0.14.3` (tag 2026-12-10), and `v0.15.0-rc.1` (tag 2026-12-10) and `v0.15.0-rc.2` (tag 2026-12-11) as non-latest prereleases, the stable `v0.15.0` (tag 2026-12-12) and the patch `v0.15.1` (tag 2026-12-12), and `v0.15.2-rc.1` (tag 2026-12-16) as a non-latest prerelease. `v0.15.2` (tag 2026-12-16) took Latest. `v0.15.3-rc.1` (tag 2026-12-17) is a non-latest prerelease. `v0.15.3` (tag 2026-12-18) took Latest. `v0.16.0-rc.1` (tag 2026-12-21) is a non-latest prerelease. `v0.16.0` (tag 2026-12-22) took Latest; it had no second candidate (owner's waiver of that day). `v0.16.1` (tag 2026-12-22) took Latest; it had no candidate. `v0.17.0-rc.1` (tag 2026-12-24) is a non-latest prerelease. `v0.17.0` (tag 2026-12-24) took Latest, from that unchanged candidate. `v0.17.1` (tag 2026-12-24) took Latest; it had no candidate. `v0.5.1` to `v0.17.1` have no breaking API change against
`v0.5.0` (`v0.6.0` changes the VM image size contract; `v0.7.0` stops serving the management port job triggers with
only the scheduler on and refuses a new problem in a Proxmox provider's network block on save; `v0.8.0` ignores a
node group's `imageId`, answers a VLAN-zone tenant network without DHCP and SNAT, and changes the Proxmox grant
that mints cluster tokens, which existing managed Kubernetes sites must migrate; `v0.8.1` deletes a security
group rule by `ruleId` only, refuses rule fields it cannot store and `enableDhcp: true` in a zone without a DHCP
server; `v0.8.2` adds answers and takes none away; `v0.9.0` reserves security group names that start with `k8s-`,
refuses `spec.sandbox` and a preset on an installed platform, and checks the worker repair and worker firewall
settings of a Kubernetes provider on save; `v0.9.1` changes no answer of the API; `v0.10.0` adds answers and takes none away; `v0.10.1` refuses a network with host bits in a field that ends in Kubernetes and adds answers; `v0.10.2` adds answers and takes none away; `v0.11.0` adds answers and builds a new load balancer on two appliances unless the request says `ha: false`; `v0.11.1` adds answers, bills the address of a cluster's Service from its allocation where it had no floating IP row, and answers no ICMP "port unreachable" for a UDP port without a listener on a pair with a UDP listener; `v0.12.0` adds answers, refuses an `ssh-dss` key, a project's delete while the job scheduler is off and a certificate signed over SHA-1, MD5, MD2 or RIPEMD-160 at the upload, selects no node for a node selector term without a key, and asks for a price rule before a sandbox provider goes live; `v0.13.0` adds answers, caps request bodies at 1 MiB and writes at a rate per principal (`413`, `429`), opens a project only to a current member of its organization, refuses `project:cloud_resource:read`-less custom roles on the older cloud read routes and the password grant on `proxcloud-ui`, and answers a replayed or still-running server create with the same `Idempotency-Key` as the first; `v0.14.0` adds answers, refuses a project's 11th security group and 101st rule by default (`409`), stores an organization member added by a customer as an invitation (`202`), refuses the operator realm's password grant, and gives a rule made in Proxmox with an ICMP type a new id once; `v0.14.1` adds one route, answers `404` for a snapshot delete with a name the server does not have where it answered `502`, refuses with `409` a node group edit over the project's quota that two edits shortly after each other let through, and changes the other answers its release notes list; `v0.14.2` and `v0.14.3` change no answer of the API; `v0.15.0` adds routes and changes the answers its release notes list under "Answers that change", among them `409` with `Retry-After` for a server still being built and `400` for request fields it took and read wrongly; `v0.15.3` adds admin catalog routes and the refusal codes its release notes list (`409` `catalog_entry_not_approved`, `catalog_image_missing`, `preview_not_acknowledged`, `digest_withdrawn_upstream`, `400` catalog upload codes and `503` `catalog_check_failed`), and changes no other answer; `v0.16.0` adds routes and answers `202 Accepted` to a Proxmox server create where it answered `200`, so a client reads the row until its status leaves `BUILD`; `v0.16.1` adds answers, omits `data.dueAmount` of a project's cost overview where it answered `0` for an amount the caller may not read or that could not be read, answers `409` where a kubeconfig download during a create was an internal error, and refuses with `409` `object_store_preserved` a Remove of a platform with recorded stores that does not carry the approval; `v0.17.0` adds routes and changes the answers its release notes list under "What changes for your customers and scripts", among them `200` for a server power action as soon as Proxmox accepts the task, `409` for a sandbox that fits no machine and for a database action while an earlier change is not applied, no `0` for a figure of a project's cost overview that cannot be read, and a `PUT` of an installation without `spec.objectStore` that no longer keeps the block; `v0.17.1` leaves out a billing figure that cannot be read where it answered `0`, refuses a credit with more than 2 decimals with `400`, answers the page that `limit` and `offset` ask for on lists that ignored them, and answers `409` where a billing or organization change of a project that is being deleted was a `400`; see the changelog);
`v0.5.0` contains breaking API changes against `v0.4.0`; see the [changelog](../CHANGELOG.md). This source change publishes
nothing and performs no live acceptance; the [lab acceptance of Platform setup](#platform-setup-lab-acceptance)
was run on `v0.7.0-rc.1`, and the [managed services lab rounds](#managed-services-lab-rounds) on builds of
`main` before `v0.8.0`, for `v0.8.1` and `v0.8.2` on the released `v0.8.0` followed by a build of `main`, and for `v0.9.0` on a build of `main` and on its two release candidates; the fixes of `v0.9.1` were not run on a lab; `v0.10.0` on its release candidate `v0.10.0-rc.1`; `v0.10.1` on its two release candidates, without the fixes merged after the second; `v0.10.2` on its release candidate `v0.10.2-rc.1`; `v0.11.0` on its two release candidates; `v0.11.1` on its five release candidates; `v0.12.0` on its three release candidates, `separate` up to `register` only; `v0.13.0` on its two release candidates, `shared` only; `v0.14.0` on its release candidate `v0.14.0-rc.1`; `v0.14.1` on its release candidate `v0.14.1-rc.1`; `v0.14.2`, which had no candidate, in a short round on CI's images of its release commit before the tag; `v0.14.3`, which had no candidate, in a short round on CI's images of its release commit `c7475537`, before the two pull requests (#825 docs, #830 template source) that its tag's commit adds; `v0.15.0-rc.1` in two rounds, on CI's images of its commit before its tag and on its published images; `v0.15.0-rc.2`, which adds the Go 1.27.5 security fix to that code and to the sandbox chart (0.2.5), in a focused round on CI's images of its commit before its tag and a round on its published images, and on the owner's site from the published `v0.14.3`; `v0.15.0` on those two candidates; `v0.15.1` on two labs on CI's images of its tagged commit before its tag; `v0.15.2-rc.1` on two labs on CI's images of its tagged commit `64db9ed8` before its tag (a first round on the untagged `c26a85ae` found #984 and #986); `v0.15.3-rc.1` on two QA portals on CI's images of its tagged commit `7b018b1a` before its tag (2026-12-17; the two portals upgraded from the v0.15.2-rc.1 commit, the catalog modes, the floor refusal and the decision refusals; no template import or smoke); `v0.16.0-rc.1` on a lab on CI's images of its commit before its tag (2026-12-21; the portal upgraded from the 26779e10 commit, the platform installed from the candidate's BOM with object storage on, the object storage drills, the PostgreSQL backup and point-in-time restore; no template import or smoke, and no managed platform move); `v0.16.0` on the same lab on CI's images of its commit `255db01d` before its tag (2026-12-22; the portal upgraded from the candidate's build, the platform moved from `0.16.0-rc.1` to `0.16.0`, the claim validation, the object storage drills, the PostgreSQL backup and point-in-time restore); `v0.16.1`, which had no candidate, on CI's images of its commit `d69cf6e3` before its tag (2026-12-22: the portal upgraded, the refused and the approved Remove, an install at `0.16.1`, object storage enabled on that running platform, backups turned on for an older database, and a point-in-time restore); for `v0.17.0-rc.1` on builds of `main` before its commit (2026-12-23 and 2026-12-24: twenty-two platform upgrades from `0.16.1` under load, a fresh install, a Remove and power cuts of machines), and on CI's images of its commit before its tag (2026-12-24: nine platform upgrades from `0.16.1` under load, two of them interrupted on purpose and one with an older portal database put back; then on these images a second `system` machine, the replacement of three control plane machines and autoscaling of the group `dbaas`, once each); `v0.17.0`, whose code is that of its candidate, on that candidate and on its published images (2026-12-24: twenty-one platform upgrades from `0.16.1` under load, six of them interrupted on purpose and four with an older portal database put back), and on CI's images of its commit `b9d6fe06` before its tag (2026-12-24: four platforms moved from `0.17.0-rc.1`, record only, and two from `0.16.1` under load); the fixes of `v0.17.1` on builds of `release/v0.17` (2026-12-24: the portal upgraded from `v0.17.0` on four sites under load, the reset mail, a locked VM, and a platform run on a slow line); `v0.17.1`, which had no candidate, with a portal API built from its commit `4e8dd82d` (eight platforms moved from `0.17.0` under load) and on CI's images of that commit before its tag (2026-12-24: one site, its portal and then its platform from `0.17.0` under load). Check GitHub's Releases/Actions pages before choosing a deployment
commit.

## What is available now

- Source on `main`, public development container images on GHCR, the
  `v0.4.0-rc.1`, `v0.7.0-rc.1`, `v0.9.0-rc.1`, `v0.9.0-rc.2`, `v0.10.0-rc.1`, `v0.10.1-rc.1`, `v0.10.1-rc.2`, `v0.10.2-rc.1`, `v0.11.0-rc.1`, `v0.11.0-rc.2`, `v0.11.1-rc.1`, `v0.11.1-rc.2`, `v0.11.1-rc.3`, `v0.11.1-rc.4`, `v0.11.1-rc.5`, `v0.12.0-rc.1`, `v0.12.0-rc.2`, `v0.12.0-rc.3`, `v0.13.0-rc.1`, `v0.13.0-rc.2`, `v0.14.0-rc.1`, `v0.14.1-rc.1`, `v0.15.0-rc.1`, `v0.15.0-rc.2`, `v0.15.2-rc.1`, `v0.15.3-rc.1`, `v0.16.0-rc.1`, `v0.17.0-rc.1` prereleases and the stable releases `v0.4.0`, `v0.5.0`, `v0.5.1`, `v0.5.2`,
  `v0.6.0`, `v0.7.0`, `v0.8.0`, `v0.8.1`, `v0.8.2`, `v0.9.0`, `v0.9.1`, `v0.10.0`, `v0.10.1`, `v0.10.2`, `v0.11.0`, `v0.11.1`, `v0.12.0`, `v0.13.0`, `v0.14.0`, `v0.14.1`, `v0.14.2`, `v0.14.3`, `v0.15.0`, `v0.15.1`, `v0.15.2`, `v0.15.3`, `v0.16.0`, `v0.16.1`, `v0.17.0` and `v0.17.1` (images and app charts of the same versions). The
  app chart `0.17.1`, appVersion and installer BOM `v0.17.1` and the platform BOM `0.17.1` name the current stable release; its tag publishes those artifacts.
  Verify they are pullable before using `images.build: false`; a source pin is not proof that a registry artifact exists.
- The installer defaults to `images.build: true`, building the API and two
  consoles plus app chart from the checkout. A source/local-registry installation
  is a different path from pulling a released chart with `images.build: false`.
- Five images have a CI publication path: API, customer console, admin console,
  sandbox proxy and sandbox runtime. The local-image installer stage builds only
  the first three; sandbox images require separately available, compatible pins.
- The installer minimum is **PVE 9.2**, with the documented network, firewall and
  storage prerequisites. Controlled OS-template canaries ran on a PVE 9.2 host;
  there is no general compatibility or production certification for every later
  PVE version, storage backend or cluster topology.

See [quickstart](quickstart.md), [installation](install.md),
[CI/release operations](ci-release.md) and the
[chart guide](../deploy/charts/proxcloud/README.md) for executable instructions.

## Evidence is narrower than feature availability

| Area | Evidence / boundary |
|---|---|
| Backend and consoles | Hosted Go unit/integration tests, both SPA smoke builds, installer tests and image builds pass on reviewed commits. A green build is not an end-to-end user journey or security certification. |
| Debian 13 OS template | [Controlled build/smoke canary](https://github.com/mutex-solutions/proxcloud/actions/runs/42730711792) succeeded. Final-template readback verified cloud-init/guest agent/SCSI boot, removed build NIC/identity, and cleaned temporary guests. |
| Ubuntu 24.04 OS template | [Controlled build/smoke canary](https://github.com/mutex-solutions/proxcloud/actions/runs/42732526994) succeeded with the same cleanup checks. These templates are site-local PVE objects, not public downloadable VM disks. |
| Kubernetes static node-template build | Code, synthetic failure/cleanup tests, NoCloud ISO tooling and generated Packer configuration were validated. **Real ISO boot, installed reboot, Goss and final seed cleanup have not been accepted on PVE yet.** Pick a Kubernetes version and run a controlled canary before advertising it as supported. |
| Helm charts | App/Kubernetes lint and local render checks, plus database example renders, are not proof of OCI publication, anonymous pull or clean installation from released artifacts. |
| Template updates (admin portal) | Discovery, GitHub classic PAT integration, VM import, smoke test, publish and withdraw have unit and integration tests only. The VM import and smoke test are **not lab-verified on PVE 9.2**, and the PAT integration has not been verified against the real GitHub packages. The VM executor is off unless `PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED=true`. Sandbox image mirroring (GHCR → sandbox registry, prepull switch, rollback) has unit, PostgreSQL, integration and offline CEL admission-policy tests only; it is **not lab-verified** on a real sandbox cluster with Zot and GHCR, and runs only with `PROXCLOUD_TEMPLATE_UPDATES_SANDBOX_ENABLED=true`. It pulls public `sandbox-*` packages anonymously (private packages are refused). Residual risks: the narrow Zot `mirror` account may create a new `library/sandbox-<name>` repository (it cannot overwrite or delete an image), and the optional, operator-applied `warming-rbac.yaml` already gives the portal's sandbox identity wider pod/Secret rights in `sandbox-system` (not a regression; [§5.3](template-updates.md#53-prepull-rbac-and-admission-policy)). See [template updates](template-updates.md#7-open-items). |
| Kubernetes node VM image | `ghcr.io/mutex-solutions/proxcloud-vm-ubuntu-2604-k8s` was published on 2026-11-12 as a separate, manually dispatched artifact; it is not part of the app chart or the release tag. Publication is not node acceptance: no kubeadm join or NodeReady is claimed, and the runtime checks in [the sanitization boundary](public-vm-sanitization.md#kubernetes-variant---k8s-os-ubuntu-2604) remain the acceptance gate. |
| Managed services / split installer | Existing code and historical lab records are not blanket current-main fresh-install, upgrade or all-engine acceptance. Verify the selected service/operator/chart combination. |
| Serverless functions on the managed platform | Released in `v0.13.0`: the platform BOM pins sandbox chart `proxcloud-sandbox` `0.2.2` by digest (`upgradeFrom` `0.1.0` and `0.2.1`; `0.14.3` pins `0.2.3`, `0.15.0-rc.1` pins `0.2.4`, the runtime that kills a timed-out exec, and `0.15.0-rc.2` to `0.15.3` pin `0.2.5`, that runtime and the proxy built with Go 1.27.5, and the candidate `0.16.0-rc.1`, `0.16.0` and `0.16.1` pin `0.2.6`, whose warming deny-all policy Cilium accepts, with `upgradeFrom` `0.1.0`, `0.2.1`, `0.2.2`, `0.2.3`, `0.2.4` and `0.2.5`, not run on a lab; the candidate `0.17.0-rc.1`, `0.17.0` and `0.17.1` pin `0.2.7`, a newer sandbox-proxy), and functions are **off until an operator ticks them**, with placement `shared` only. Run on a lab through the product on `v0.13.0-rc.1` and `v0.13.0-rc.2` (`shared`): the BOM move with a sandbox running, the tick and the provider's gate, wakes, cold starts, kills of a function's only instance, rollbacks, isolation of a function's instance, the off, and bills to the cent. **Not run on a lab**: placement `separate`, scaling past one instance, a private image, a proxy replica killed, the 90-day certificate renewal and a portal rollback. The [release notes of v0.13.0](releases/v0.13.0.md) list what ran and what did not. |

No environment-specific endpoint, token, node name, build address or runner
registration belongs in public documentation or release artifacts.

## Platform setup lab acceptance

On 2026-11-15 the Platform setup page (`/setup`) was run end to end on the `v0.7.0-rc.1` tag
(commit `938a5ce`) against a nested three-node Proxmox VE 9.2 cluster. The portal was a fresh Docker
Compose install of the tag with TLS mode `internal` and `--template-updates`, all containers healthy.
It used a new token, its own project network range and its own pool prefix, so the isolation rules of the
other portal on that cluster were not touched.

| Step | What was checked |
|---|---|
| Dashboard | The Platform setup card showed the fresh Compose seed as not done. |
| 1 Prepare | `GET /api/v1/admin/setup/proxmox-script` returned the script; run as root on one node, it created the token. The role it uses gained no privilege. |
| 2 Connect | Without a pin the connection failed on TLS and the answer carried the fingerprint the server presented; with that fingerprint pinned every check passed, and the GPU mapping row warned (the cluster has no GPU). The provider was saved with `attachToNewProjects: false`, and the response held no secret. |
| 3 Network | A simple zone with its own `cidrPool`. |
| 4 Storage | Detect listed the cluster's stores; the two proposed profiles were saved, with an import store and a backup store. |
| 5 OS templates | Done at once: the cluster already had three published OS images. No template was imported through the page. |
| 6 Catalog | An apply without `confirmRates` was refused (`400`). The first apply created the flavors, the price plan (7 rules, USD), the default quota and the region row; a second apply skipped all four. |
| 7 Go live | The attach policy was turned on, the provider sync was accepted (`202`), and the bulk attach had nothing to attach. Go live then showed only the warning that the job scheduler is off. |
| Tenant | A user registered in the customer realm and created an organisation and a project. The project stayed disabled until the operator activated its billing profile, then was enabled and bootstrapped (its pool was created on the cluster). A tenant network became active, and a Debian 13 server became active with its address shown in the customer console after a sync. |
| Pricing | The customer price preview of the server's flavor matched the rate card. The hourly charge job created the open bill, with no item yet (the server was younger than the charged hour). |

**Finding, fixed after the prerelease.** URL seeds cannot work on such an install: the lab VMs could not
reach the portal host, and TLS mode `internal` is self-signed. The first server booted without its seed
(the template's hostname, no guest agent). With `config.metadata.forceIso: true` the second server got its
seed (its own hostname, guest agent up). The setup page had no seed item and no warning, and the
`proxcloud-up.sh` next steps pointed at Cloud providers. The fixes are in the changelog (`[0.7.0]`, Fixed and
the server seed choice under Added). They were re-checked on the same install with images built from `main`
at `9c09945`: the network step's `seeds` item was done ("server seeds go on an ISO"), the setup status
carried the portal's real seed URL, the Network step showed the Server seeds form with the stored choice,
and the console showed no errors. Not re-checked: the `proxcloud-up.sh` next steps (the install was not run
again) and saving the seed choice from the form (`forceIso` was set before the fix).

**Not checked on the lab:** a password or SSH login into a tenant server, a public IP, an hourly bill
item (it needs the next hour), a template import through the page, the job scheduler turned on, and the
seed ISO left on the store after a server is deleted (known, see [server seed safety](server-seed-safety.md)).
This is one run on one lab, not a clean install from released artifacts (gate step 5 below), not an
installer or Helm install, and not acceptance of `v0.7.0` itself.

## Managed services lab rounds

`v0.8.0` carries the managed-services platform (ADR 0009). Its lab record is kept in the operator guide, section
[Not verified on a lab yet](managed-services.md#not-verified-on-a-lab-yet): the rounds ran on builds of `main`
(the last on 2026-11-17, `cb2f052`), on one lab Proxmox VE cluster. In short, from that section: the install
finished (the second time in one run without a Retry, on cluster chart 0.1.13 and platform chart 0.1.2), Remove
of a ready platform and from a failed stage 7 passed, a tenant cluster on a VLAN zone had three workers Ready,
two clean seed reboots passed on the fixed image, and one seed restore passed. The checks L0 to L11 of the design
are not recorded as passed, no tenant database was recorded healthy, and nothing was run on the published
artifacts of `v0.8.0` in those rounds: this is not acceptance of the release (gate step 5 below).

For `v0.8.1` one more round ran on 2026-11-18. The lab portal was set to the released `v0.8.0` (its published
images, through `proxcloud-up.sh upgrade v0.8.0`), a platform was installed from the 0.8.0 BOM in one run without
a Retry, and the portal was then upgraded to the build `dev-751a190` of `main`, which is the code of `v0.8.1`
without the release commit and the changelog. The platform stayed on the 0.8.0 BOM: the plan had no change, the
Check was green with its two new rows, and **Apply this release** succeeded in 6.6 seconds without touching the
seed's Applications. The fixes of `v0.8.1` were then run one by one; what passed and what was not run (volume
attach, detach and rebuild among them) is in the changelog section of `v0.8.1`. Nothing was run on the published
artifacts of `v0.8.1` itself on the lab.

For `v0.8.2` the same lab platform (installed by the released `v0.8.0`) was used on 2026-11-18. The portal was
upgraded to the build `dev-03bc9f3` of `main`, which is the code of `v0.8.2` without the sandbox template image
pins (they are in no image), the fix of the break-glass port-forward rule, the changelog and the release commit.
The platform stayed on the 0.8.0 BOM with no change in the plan, and the Check passed with its new row
`tenant-path`. The row was read in its ok case (a VLAN zone) and its warning case (a `simple` zone); a joined
one-worker tenant cluster was deleted and its Proxmox token and ACL rows were revoked by the release job 2
minutes 53 seconds later without a provider sync; the platform kubeconfig and both ArgoCD commands of the
ready card worked. Of the customer console fixes only two were run, at the API: the lab node that holds the OS
image had no capacity for a tenant server. What passed and what was not run is in the changelog section of
`v0.8.2`. Nothing was run on the published artifacts of `v0.8.2` itself. Outside the lab, one production site
was upgraded to the released `v0.8.1` on 2026-11-18: its installed platform stayed on its BOM (a plan with no
change, an apply that succeeded, `onboot` set on the platform's machines).

For `v0.9.0` the lab ran three rounds on 2026-11-19. The first, on the build `dev-68a15e8` of `main` over the
platform that `v0.8.0` installed, found the defects that the fixes of this release close. The second, on the
published images of the candidate `v0.9.0-rc.1`, moved that platform from the BOM `0.8.0` to `0.9.0-rc.1` in one
run of 72.8 seconds with no machine replaced, on a platform without a tenant cluster or a database, and ran the
features of cluster chart 0.1.14 on new tenant clusters. The third, on the published images of the candidate
`v0.9.0-rc.2`, removed that platform, installed a new one in bridge mode in one run of 40 minutes, and used it
as a tenant: a cluster of two workers, a load balancer, a database, and the tenant path test with the verdict
`passed`. Not run on a lab: the upgrade on a platform with tenants, the published artifacts of `v0.9.0` itself,
the one root command on a fresh token set, the Homelab preset as an install, `routed` mode, a replacement by the
health check, three control plane machines and the console pages. The full lists are in the
[release notes of v0.9.0](releases/v0.9.0.md).

For `v0.9.1` no lab round was run: its fixes are covered by tests alone. Outside the lab, one production site
with one tenant cluster and one database was upgraded to the released `v0.9.0` on 2026-11-19 and its platform
moved from the BOM `0.8.0` to `0.9.0` in one run of 68.6 seconds with no machine replaced; three of the fixes of
`v0.9.1` come from that run. What is not verified is listed in the
[release notes of v0.9.1](releases/v0.9.1.md).

For `v0.10.0` the lab ran one round on 2026-11-20, on the published images of the candidate `v0.10.0-rc.1`: the
portal upgrade from `v0.9.1` with the PostgreSQL and Keycloak containers kept, the move of the platform from the
BOM `0.9.1` to `0.10.0-rc.1` in one run of 22.8 seconds with no machine replaced (one tenant server present, no
tenant cluster or database), the graphical console, Delete of a withdrawn template, the ArgoCD address on a layout
without SNAT, and a tenant cluster on chart 0.1.15. Not run on a lab: the upgrade of the seed's k3s and the
replacement of the platform cluster's machines (this BOM moves neither k3s nor Kubernetes), the fixes merged after
the candidate, the published artifacts of `v0.10.0` itself and any move to the BOM `0.10.0`. The full lists are in
the [release notes of v0.10.0](releases/v0.10.0.md).

For `v0.10.1` the lab ran two drills on 2026-11-20 and 21, on the published images of its candidates: the move of a
platform from the BOM `0.10.0` to Kubernetes 1.36.6, with one tenant cluster and one database under a write loop.
On `v0.10.1-rc.1`: the part "Seed and node image" (the seed's k3s to `v1.36.6+k3s1`, the seed's API away 43 seconds)
and the control plane's unit, after which the run stood. On `v0.10.1-rc.2`: one Retry that took that platform on,
the units `system`, `kamaji` and `dbaas`, Pause and Resume, and a new tenant cluster at 1.36.6. Not run on a lab:
the fix of the wait for the tenants between two units merged after the second candidate, the published artifacts of
`v0.10.1` itself, any move to the BOM `0.10.1`, a one-node site, a site with SNAT or a routed tenant path, a unit
replaced delete-first, the seed's way back by its snapshot, and the moves from BOMs older than `0.10.0`. The full
lists are in the [release notes of v0.10.1](releases/v0.10.1.md).

For `v0.10.2` the lab ran one drill on 2026-11-21, on the published images of its candidate `v0.10.2-rc.1`: the move
of a platform from the BOM `0.10.1`, cert-manager `v1.20.2` to `v1.21.3` on the seed and on the platform cluster,
with one tenant cluster and one database probed. One run of 3 minutes 8 seconds; no Certificate issued again, no
webhook refusal, no tenant probe failed, nothing written on Proxmox; afterwards a new and a renewed Certificate on
1.36. Not run on a lab: the installer path, the moves from `0.10.1-rc.1` and `0.10.1-rc.2`, a site with the images
already cached, a failed `startupapicheck` and the Retry after it, a seed of more than one node, a production site,
the published artifacts of `v0.10.2` itself and any move to the BOM `0.10.2`. The full lists are in the
[release notes of v0.10.2](releases/v0.10.2.md).

For `v0.11.0` the lab ran two drills, each followed by a read-only audit: on the published images of
`v0.11.0-rc.1` (2026-11-21) and of `v0.11.0-rc.2` (2026-11-22). One lab, every appliance on one Proxmox node, Ubuntu
26.04 appliances, a public test range on a plain bridge, every step through the API. The first drill passed the
pair, 15 failovers of 0.7 to 3.5 s, a cluster's controller, the refusals, billing rows and clean-up, and found two
faults that blocked the release: Replace appliances left an address refusing connections for 458 s, and a stopped
master appliance was started again in 1 of 6 tries. The second drill showed both corrected (three replaces under
load with one switch of 0.7 to 0.8 s each; a stopped master started by the next sync three times of three), the
upgrade between the candidates pushing no balancer that served, and a cluster's listeners following a Service's
ports with no request lost on the other listener. It also measured what the release lists as known issues: requests
lost for seconds when a worker is added or removed, and at each reload for a policy `Local` Service on a cluster
with a node that has no endpoint. Not run on a lab: two nodes (VRRP across nodes, the loss of a node), the consoles,
a production site, the default Debian 13 appliance image, a balancer made before `v0.11.0` across the upgrade, the
scheduler, the installer path, the sandbox node fix, the published artifacts of `v0.11.0` itself and any move to the
BOM `0.11.0`. UDP listeners and TLS termination are not in this release. The full lists are in the
[release notes of v0.11.0](releases/v0.11.0.md).

For `v0.11.1` the same lab ran five drills, each followed by a read-only audit: on the published images of
`v0.11.1-rc.1` (2026-11-23), `v0.11.1-rc.2` (2026-11-23 and 2026-11-24), `v0.11.1-rc.3` (2026-11-24),
`v0.11.1-rc.4` (2026-11-24) and `v0.11.1-rc.5` (2026-11-25), dates in UTC. One lab, every appliance on one Proxmox
node, Ubuntu 26.04 appliances of one vCPU, the scheduler off. The first drill ran the upgrade from `v0.11.0` (31365
requests, 0 failed), TLS on a single balancer and a cluster's move to the new controller, and found that a pair
with a UDP listener read as degraded. The second ran Kubernetes Services and a tenant's own pair with UDP and TLS,
and found three faults: a change waited while the image's package manager ran, a changed UDP connection limit did
not reach the kernel, and an address annotated just before its delete was given back. The third showed those
corrected and found that a UDP client that was sending before its listener existed got no answer. The fourth showed
that corrected and found no defect; the tests of the release then found one in a case that drill had tried once: a
UDP client that keeps sending while the UDP service of an appliance stops and starts could stay unanswered. The
fifth looped that case, 160 stops and starts and 30 starts alone on the appliance that holds the address under
twelve clients, with no client left unanswered, beside a control under `v0.11.1-rc.4` on the same pair that left
one in 22 of 112 stops and starts; its audit's verdict was that the candidate can become the release unchanged.
Each upgrade between two neighbours ran under client loops with 0 failed requests, but for one UDP datagram of
133,169 in the minute of the fifth candidate's push. What the fifth drill does not show: its appliances have one
vCPU, where `v0.11.1-rc.4` loses a client almost only at 500 datagrams a second, so the lab tells the fix from
`v0.11.1-rc.4` at that rate alone. Not run on a lab: the published artifacts of `v0.11.1` itself and any move to
the BOM `0.11.1`, the upgrade from `v0.11.0` straight to the release, Debian 13 appliances, appliances with more
than one vCPU, two nodes, a node change under load, the consoles, a production site, the scheduler, a rollback of
the portal, and what a charge run bills for the rows a pass wrote. The full lists are in the [release notes of
v0.11.1](releases/v0.11.1.md).

For `v0.12.0` the same lab ran three drills, each followed by a read-only audit: on the published images of
`v0.12.0-rc.1` (2026-11-26), `v0.12.0-rc.2` (2026-11-27 and 2026-11-28) and `v0.12.0-rc.3` (2026-11-29), dates in
UTC. The first ran the platform's move from the BOM `0.11.1` with nothing rolled and built and removed both
placements, but no placement reached "live", and it found three defects of the sandbox code. The second showed
those corrected, took `shared` live and ran real sandboxes, and found four more: the certificate the current E2B
SDK refused, ended sandboxes left running, `separate` never coming up, and projects that could not be deleted after
an off. The third showed those corrected: the upgrade from rc.2 with the scheduler on and its start-up repair, the
two-row BOM move with nothing rolled, `shared` built, live and switched off with the pinned SDK passing the
compatibility suite 24 of 24 in 5 runs in a row (after one false `502` of the suite's own preview-URL check) and
no private target answering from inside a sandbox, and `separate`
at the product's minimum built up to `register` and its fence and switched off. Its audit found no must-fix defect,
and its verdict was that the candidate can become the release unchanged. What the drills do not show: `separate`
beyond its fence (go-live, sandboxes, packets), because the lab's node reached the drill's memory stop line; the
replacement of an old certificate at an apply; the price rule refusal at "live"; a node with
`bridge-nf-call-iptables` at 0; a new install, Remove and the installer path; a sent bill with the sandbox line, a
browser, the JavaScript SDK and the MCP gateway; Debian 13 appliances; the published artifacts of `v0.12.0` itself
and any move to the BOM `0.12.0`. The full lists are in the [release notes of v0.12.0](releases/v0.12.0.md).

For `v0.13.0` the same lab ran two drills, each followed by a read-only audit: on the published images of
`v0.13.0-rc.1` (2026-11-30 and 2026-12-01) and `v0.13.0-rc.2` (2026-12-02), dates in UTC. The first ran the portal
upgrade from `v0.12.0`, the BOM move from `0.12.0` with `shared` built and a sandbox running, functions switched on
through the product, cold starts, rollbacks under load and the isolation of a function's instance, and found one
must-fix defect: a start of a function that never served was billed (#581). The second showed it corrected (13 of 13
never-ready starts void), the portal upgrade from `v0.13.0-rc.1` and the two-row BOM move with only `sandbox-proxy`
rolled, a function's only instance killed with no request failed that started after it was gone, a cold start p50 of
4.8 s, both consoles in their new look (51 customer and 42 operator routes), access tied to organization membership,
sign-in with PKCE and without the customer client's password grant, server creates with an `Idempotency-Key`, and
bills to the cent. Its audit found no must-fix defect, and its verdict was that the candidate can become the release
unchanged. What the drills do not show: the upgrade from `v0.12.0` to this code on a lab (it ran on one test site
only), placement
`separate`, scaling past one instance, the request body cap and the write rate limit, sign-in through an external
identity provider, what needs a payment gateway, the installer path, and the published artifacts of `v0.13.0`
itself. The full lists are in the [release notes of v0.13.0](releases/v0.13.0.md).

For `v0.14.0` the same lab ran one drill on 2026-12-04, followed by a read-only audit, on `v0.14.0-rc.1`, whose code
is that of the release: three Proxmox VE 9.2.26 nodes on the nftables firewall, both bridge kinds, everything through
the product's APIs and consoles. It ran the portal upgrade from `v0.13.0` (35.8 s, the API unavailable for 7.2 s) and
the one record-only platform row with no write to Proxmox, the security group limits, an ICMP type, rules by group
(a member let in or shut out within 6.4 s, 20 of 20 each way on each node, and 0 of 11,855 tries by a new server that
got a deleted member's address), the outbound filter of a server across attaches, detaches, resizes, snapshot rollbacks
and rebuilds, a project teardown, and a sandbox's outbound rules from the console and the native API. Its audit found no
defect that had to be fixed before the release; it found that one failed upload of a server's seed disk blocks server
creation and stops the provider's billing (in `v0.13.0` too), and that a project in that state gets no outbound-filter
check, which are known issues of the release. What the drill does not show: a restore from a backup of a filtered
server, the outbound switch on a Kubernetes worker, the enforcement report turning red, concurrent writers, a DHCP
network with a filtered server, an EVPN zone, a portal rollback, the installer path, and the published artifacts of
`v0.14.0` itself. The full lists are in the [release notes of v0.14.0](releases/v0.14.0.md).

For `v0.14.1` a lab of three Proxmox VE nodes with the Docker Compose portal and a managed-services platform ran its
rounds on 2026-12-05 on the code of `v0.14.1-rc.1`, whose product code is that of the release: first on CI's images of
the candidate's commit, then on the published candidate images, followed by a read-only audit. It ran the portal
upgrade from `v0.14.0` (only the API, seed, web and admin containers recreated, the API away for under 10 s) and the
platform plan of four rows with no machine replaced and no tenant pod restarted, node groups removed and moved, the
read of one cluster, the bill of a removed group, servers right after their create, creates with outbound `deny`,
volume rows of another project's disk, a load balancer pair with a UDP listener across the upgrade and repeated
reloads, and one scenario for each other fix. Its audit found no defect of the candidate. What the rounds do not show:
sandboxes and functions, the node group quota of an edit, a sync that meets a `deny` server still under its build name,
a group moved to nodes of its own, a sign-in through a provider of the customer realm next to organization SSO,
appliances on Debian 13, the move from `v0.14.1-rc.1` to `v0.14.1`, a portal rollback, the installer path, and the
published artifacts of `v0.14.1` itself. The full lists are in the [release notes of v0.14.1](releases/v0.14.1.md).

`v0.14.2` had no candidate. Its product change is the sandbox template images (npm with `tar` 8.1.3) and the docs
pages of both consoles; no Go file of the product changed since `v0.14.1`. Before its tag, the integration tests run 20 times over on
its release commit, and a short lab round runs on CI's images of that commit, with the tag pushed only if both pass.
Nothing of it had run on a lab when its release pull request was opened. Not shown before the tag: the installer
path, the separate sandbox placement, a portal rollback, and the published artifacts of `v0.14.2` itself. The lists
are in the [release notes of v0.14.2](releases/v0.14.2.md).

`v0.14.3` had no candidate. Its product change is sandbox chart 0.2.3, pinned by the platform BOM: with placement
`shared` the portal's identity may list the pods of `sandbox-system`, so image adoption can read the prepull pods
there. No Go file of the product changed since `v0.14.2`. Before its tag, the hand-started nightly run of `test.yml`
on its release commit runs every job and every real-guest test 20 times, and a short lab round runs on CI's images of that commit, with the tag pushed only if both pass. Nothing of it had run
on a lab when its release commit was prepared. Not shown before the tag: live image adoption on a `shared` platform,
the installer path, the separate sandbox placement on a lab, a portal rollback, and the published artifacts of
`v0.14.3` itself. The lists are in the [release notes of v0.14.3](releases/v0.14.3.md).

`v0.15.0-rc.1` is the first candidate of `v0.15.0`, cut on `release/v0.15` from `main`. Its platform BOM moves the
sandbox chart to 0.2.4 (the runtime that kills a command at its exec timeout; `node-setup` rolls one node at a time and
no sandbox ends) and the tenant cluster chart to 0.1.21 (new clusters only). The app chart, the installer's pin and the
Compose default stay on `v0.14.3`. Managed public function endpoints are not offered in `v0.15.0`. Before its tag, the
hand-started nightly run of `test.yml` runs on its commit and a lab round runs on CI's images of that commit, with the
tag pushed only if both pass; nothing of it had run on a lab when its pull request was opened. The lists are in the
[release notes of v0.15.0-rc.1](releases/v0.15.0-rc.1.md).

`v0.15.0-rc.2` is the second candidate of `v0.15.0`, on `release/v0.15`. It has the code of `v0.15.0-rc.1` and one
security fix merged after that tag: Go 1.27.5 and `golang.org/x/net` 0.64.0 (#866, GO-2026-7051 and GO-2026-7052).
Its platform BOM has the pins of `0.15.0-rc.1` but the sandbox chart 0.2.5 (#878), whose `sandbox-proxy` and runtime
are built with the same Go and `x/net`, and the build keeps that candidate's BOM as a previous BOM. The first candidate's
two lab rounds (2026-12-10, on CI's images of its commit and on its published images) found no defect of the product:
the portal upgrade from `v0.14.3`, the platform run from `0.14.3` with sandboxes, the exec-timeout kill in 10 of 10
rounds, function egress before and after a redeploy, a new tenant cluster on chart 0.1.21, and ten checks of other
fixes. They led to two corrections of the notes and issues #857 to #860. Before the tag of `v0.15.0-rc.2`, the
hand-started nightly run of `test.yml` runs on its commit and a focused lab round runs on CI's images of that commit
(the portal from `v0.15.0-rc.1`, the platform plan and run from `0.15.0-rc.1` with the roll of `sandbox-proxy` and
`node-setup`), with the tag pushed only if both pass; the exec-timeout kill runs again on its published images, with
the scheduler on. The lists are in the [release notes of
v0.15.0-rc.2](releases/v0.15.0-rc.2.md).

`v0.15.0` is the release these two candidates prepared, with the product code of `v0.15.0-rc.2`. The candidate's rounds
on 2026-12-11 ran on CI's images of its commit and on its published images: the portal upgrade from `v0.15.0-rc.1` (API,
seed, web and admin recreated, Keycloak kept, the API away 7.2 s), the platform plan and run from `0.15.0-rc.1` with
sandboxes built (two rows, `sandbox-proxy` replaced one replica at a time with its drain, `node-setup` once without a
containerd restart, the running binaries on Go 1.27.5), the exec-timeout kill in 10 of 10 rounds, and streams held
through a `sandbox-proxy` roll on the same BOM. The owner's site moved on the same day from the published `v0.14.3` to
the published `v0.15.0-rc.2`, portal and platform (the three rows of the notes); the owner then signed in with Google
through the console's own page there, with the provider he configured, and reported that it worked. The Keycloak sign-in
checks (account linking, the one-time code after a provider sign-in, optional names, the realm import) ran on a lab on
2026-12-06 with a stand-in Google issuer, not on the real Google; the owner accepted that lab result, and that
Keycloak's account console still offers **Linked accounts** (a known issue of the release, #923). On both lab rounds and
on the site the first platform run failed at the workload-platform deadline while the template images pulled slowly from
GitHub's registry, and a second apply finished it in seconds (a known issue of the release, #922). The rounds found no
defect of the product. What they do not show: a running sandbox through `node-setup`'s roll, held requests through a
`sandbox-proxy` roll made by a BOM move, the per-function egress policy on any cluster, `node-setup` on more than one
node, several fixes that rest on their tests, the move from `0.15.0-rc.2` to `0.15.0`, a portal rollback, the installer
path, the `separate` sandbox placement, and the published artifacts of `v0.15.0` itself. The full lists are in the
[release notes of v0.15.0](releases/v0.15.0.md).

On 2026-12-12 a lab moved from `0.15.0-rc.2` to `0.15.0` using the CI images of `a781b1f7`, with sandboxes off.
The platform recorded the release without replacing any pods. This did not test the published `v0.15.0` images.

`v0.15.1` is a patch of `v0.15.0`. Its platform BOM changes only the release label. It was tagged on `fb4498aa` on
2026-12-15 after the push checks, the hand-started nightly run at that commit and a lab round on two
labs. Offline discovery of both
published CachyOS packages on the backport tree checked metadata, not an import or a boot. See the
[release notes of v0.15.1](releases/v0.15.1.md) for the upgrade precautions and limits.

`v0.15.2-rc.1` is the first candidate of `v0.15.2`, on `release/v0.15`. Everything it holds is in template updates: the
OS families table (#949), the read-only signed VM catalog reader (#974; one new egress host,
`tuf-repo-cdn.sigstore.dev`, in the fetching modes), the Ubuntu desktop lines on the portal side (#976; their images are
built from `main` only) and two fixes of the reader's surfaces (#985, #987). Its platform BOM moves `0.15.1` to
`0.15.2-rc.1` with no pin change, and its compiled catalog serial floor is the serial of the published,
attestation-verified catalog v1. The app chart, the installer's pin and the Compose default stay on `v0.15.1`. Before
its tag, the hand-started nightly run of `test.yml` runs on its commit and a lab round runs on CI's images of that
commit, with the tag pushed only if both pass. A first round ran on CI's images of `c26a85ae`, the release commit before
the two fixes (never tagged): it found #984 (the catalog status digest in `pinned` mode) and #986 (a Compose install
could not choose the catalog mode). It was tagged on `64db9ed8` on 2026-12-16 after both passed. The lists are in the
[release notes of v0.15.2-rc.1](releases/v0.15.2-rc.1.md).

`v0.15.2` is the patch from that unchanged candidate: since the candidate's tag the branch took only the pull request
after it (#990), and its release commit moves the version lines and the BOM's release to `0.15.2`. It was tagged on
`dbba52fe` on 2026-12-16 after the push checks and the hand-started nightly run at that commit, and took Latest; its
lab round is the candidate's.
See the [release notes of v0.15.2](releases/v0.15.2.md).

`v0.15.3-rc.1` is the first candidate of `v0.15.3`, on `release/v0.15`. The signed VM catalog stops being read-only:
the operator approval with the import gate and the serial reset (#995), the upstream-withdrawal refusals and the
display-change audit (#998), the catalog decisions in the admin console (#1001), the air-gapped upload and the mirror
registry (#1002, #1004), and two x/net v0.64.0 dependency bumps (#996, #999). Its platform BOM moves `0.15.2` to
`0.15.3-rc.1` with no pin change, and its compiled catalog serial floor rises from `20261215154507` to
`20261216020216`, the serial of the current published, attestation-verified catalog v1: a site pinned below the new
floor finds its pin refused `catalog_below_floor` (follow falls back to a fresh fetch, pinned falls back to the
built-in list until a newer digest is pinned). The app chart, the installer's pin and the Compose default stay on
`v0.15.2`. Before its tag, the hand-started nightly run of `test.yml` runs on its commit and a lab round runs on
CI's images of that commit, with the tag pushed only if both pass; nothing of it had run on a lab when its pull
request was opened. It was tagged on `7b018b1a` on 2026-12-17; its lab round ran the same day on CI's images of that
commit: two QA portals upgraded from the v0.15.2-rc.1 commit, the catalog `follow`, `pinned` and `off` modes, the
refusal of a pin below the new floor `20261216020216`, and the decision refusals on a built-in entry and on the
air-gapped upload (below-floor 409, foreign bundle 409, current 200, each audited); no template import or smoke ran.
The lists are in the [release notes of v0.15.3-rc.1](releases/v0.15.3-rc.1.md).

`v0.15.3` is the final from that unchanged candidate: since the candidate's tag the branch took only the pull request
after it (#1008, the BOM carry), and its release commit joins the fragments and moves the version lines and the BOM's
release to `0.15.3`. It was tagged on `1509d295` on 2026-12-18 after the push checks and the hand-started nightly run
at that commit, and took Latest; its lab round is the candidate's. See the [release notes of v0.15.3](releases/v0.15.3.md).

`v0.16.0-rc.1` is the first candidate of `v0.16.0`, cut on `release/v0.16` from `main` at `37d2f5ec`. Managed object
storage (two RustFS stores and the path-style S3 gateway with certificate modes `internal`, `upload` and
`acme-dns-cloudflare`, priced 0.02 per GB-month) and per-project PostgreSQL backups to the internal store; the
platform BOM's step to Kubernetes 1.36.8, k3s `v1.36.8+k3s1` and kube-vip v1.3.2, and its patched Proxmox provider
`proxcloud-capmox:v0.9.2-pc.1` for pve-manager 9.2.30 and later; a Proxmox server create that answers `202 Accepted`
in a durable job; per-function outbound rules; MCP bucket and S3 key tools; Ubuntu desktop templates and CachyOS
export. The app chart, the installer's pin and the Compose default stay on `v0.15.3`. Before its tag, the
hand-started nightly run of `test.yml` ran on its commit (twenty rounds, green on the first attempt) and a lab round ran
on CI's images of that commit; the tag was pushed after both passed. It was tagged on `0d3d6064` on 2026-12-21; its lab
round upgraded the portal from the 26779e10 commit and installed the platform from the candidate's BOM with object
storage on: two RustFS stores, the gateway with `tls.mode` `internal`, per-project backup buckets, the object storage
drills (the off refusal 409, a 1 GiB multipart upload matching its sha256, key rotation, cross-project access denied
20/20 with its control 20/20, the quota refusal, the admin path refused on 443, usage and the Check rows; the
node-reset drill ran on 26779e10, whose object store code is unchanged), and the PostgreSQL backup and point-in-time
restore (5 rows before T, 0 after). No template import or smoke ran and no move to or from 0.16.0-rc.1 ran. The
lists are in the [release notes of v0.16.0-rc.1](releases/v0.16.0-rc.1.md).

`v0.16.0` is the final after that candidate, without a second one. Since the candidate's tag the branch took #1076 (the
BOM carry of `0.16.0-rc.1`), #1081 (validation of enabled object-store claim settings on save and at apply preflight, a
product change) and #1084 (operator docs on the network and DNS of object storage, text only). The rule that a minor's
final is cut only from an unchanged candidate ([ci-release.md](ci-release.md#a-patch-a-later-candidate-or-the-final))
would ask for a second candidate; the owner waived it for this release on 2026-12-22, and the rule stays for later ones.
In its place CI's images of the release commit `255db01d` were drilled on the lab on 2026-12-22, before the tag was
pushed, and the round passed: the portal upgraded from the candidate's build with the database unchanged; the platform
plan from `0.16.0-rc.1` to `0.16.0` had one record-only row and the run succeeded; the claim validation of #1081 refused
a create with sizes 0 and 70000 GiB and a storage profile other than `std` with `400` naming the three fields and saved
nothing, and a plain save answered `200`; the nine object storage checks passed with full cleanup; an on-demand
PostgreSQL backup completed in about 10 seconds, and a point-in-time restore returned the five rows written before the
chosen time and none of the five written after it. The hand-started nightly run of `test.yml` on that commit (twenty
rounds) was green on its first attempt. The tag is on that commit (2026-12-22) and took Latest. Not run on a lab for `v0.16.0`:
distributed mode of the object store, a copy outside the host,
sandboxes, tenant servers and a browser against the lab portal. The release pull request joins the fragments, moves the
version lines, the app chart and the installer pin, and the BOM's release from `0.16.0-dev` to `0.16.0`, and keeps all
45 previous BOMs; see the [release notes of v0.16.0](releases/v0.16.0.md).

`v0.16.1` is a patch without a candidate. It lets a platform that already runs enable object storage (#1102), refuses a
Remove that would delete recorded stores without the approval, lets the operator console apply and remove such a
platform and the owner of an older PostgreSQL database turn on its backups, moves Keycloak to 26.8.4
(CVE-2026-127227) and fixes a kubeconfig answer and three billing displays. Its BOM has the pins of `0.16.0`. The
lab round on CI's images of the release commit `d69cf6e3`, before the tag was pushed, passed
([ci-release.md](ci-release.md#release-candidates)). The hand-started nightly
run of `test.yml` on that commit: run 51069452908, twenty rounds, green on its first attempt. The tag is on that commit (2026-12-22) and took Latest. A site then ran the
published images and moved its platform from `0.16.0`. Not run for `v0.16.1`: a move of a platform from a BOM older than
`0.16.0`, turning on backups for a database with replicas, and a Helm install that moves from Keycloak 26.6.2. See the
[release notes of v0.16.1](releases/v0.16.1.md).

`v0.17.0-rc.1` is the first candidate of `v0.17.0`, cut on `release/v0.17` from `main` at `f664a70b`. A platform upgrade
that keeps customer APIs and databases running (three members of etcd, API servers that leave the load balancer before
they stop, databases that do not restart); high availability for existing clusters and databases; node groups that
autoscale; block volumes on new platforms; the node leg command and the pause of network changes that would cut
customers off (#1167); the tax settings of a billing profile (#891); a daily update check that is on by default; and the
BOM's moves of cert-manager, Cilium, the Proxmox storage driver, CloudNativePG, Kamaji and its etcd. The app chart, the
installer's pin and the Compose default stay on `v0.16.1`. Builds of `main` before the cut ran on test sites of three
Proxmox nodes, themselves VMs: twenty-two platform upgrades from `0.16.1` to the end under about 40 streams of requests and
writes, with no machine replaced and none of about 4,800,000 records and 70,000 objects missing or changed; one fresh
install with the highly available layout; one Remove with its stores; and power cuts of a machine of each kind. Where the
`kamaji` machines had processor time to spare no new request to a customer API and no database write failed; where they
were short of it customers noticed more ([figures](managed-services.md#what-stops-and-for-how-long)). Before its tag, on
2026-12-24, the hand-started nightly run of `test.yml` passed on its commit, and nine sites ran a lab round on CI's images
of that commit ([figures](ci-release.md#release-candidates)). The lists are in the [release notes of
v0.17.0-rc.1](releases/v0.17.0-rc.1.md).

`v0.17.0` is the final after that candidate and changes no code of the product: since the candidate's tag the branch took
only #1241 (the BOM carry of `0.17.0-rc.1`), as the rule for a minor's final asks
([ci-release.md](ci-release.md#a-patch-a-later-candidate-or-the-final)). On the images of the candidate's commit nine
platform upgrades from `0.16.1` ran to the end, and after them, once each, a second `system` machine, the replacement of
three control plane machines and autoscaling of the group `dbaas`
([figures](managed-services.md#machine-changes-after-the-upgrade)). On the candidate's published images twenty-one upgrades ran to the end on nine sites ([figures](releases/v0.17.0.md#on-the-published-images-of-the-candidate)).
Before the tag, on CI's images of the release commit `b9d6fe06`, four platforms moved from `0.17.0-rc.1` to `0.17.0`,
record only, and two from `0.16.1` under load, all to the end, with none of about 484,000 records missing or changed
([figures](ci-release.md#release-candidates)). The push runs of that commit and the hand-started nightly run of
`test.yml` on it (51509877918) were green, the nightly run on its first attempt. The tag is on that commit (2026-12-24);
its runs: both green. Not run for `v0.17.0`: anything on its published images, the route from a platform older than
`0.16.0`, tax settings with a real payment gateway, and autoscaling of the groups `system`, `kamaji` and sandbox. The
release pull request joins the fragments, moves the version lines, the app chart, the installer pin and the Compose
default, and the BOM's release from `0.17.0-dev` to `0.17.0`, and keeps all 48 previous BOMs; see the [release notes of
v0.17.0](releases/v0.17.0.md). Five more platforms moved from `0.16.1` to `0.17.0` under load. In two complete rounds none
of 426,906 records was missing or changed. In two more complete rounds on fresh sites, one with an interruption of the upgrade at each step,
every record was there afterwards. On another one autoscaling was turned on for `dbaas` and then `kamaji` under load: in the first run
the API of one customer cluster did not answer for about 39 seconds, and in the second no request failed.

`v0.17.1` is a patch without a candidate. It lets a project whose servers cannot be read wait alone (#1181), sends the password
reset mail through the portal's mail server (#1207), takes the billing settings from the default configuration (#891), warns
when the `kamaji` machines are short of CPU (#1276), and raises the memory limit of two Cluster API
providers (#1094). It deletes the disks that deleted clusters left on LVM and LVM-thin stores (#1268), and keeps a volume or an image on
the server of its own Proxmox cluster (#1288). Its BOM has the pins of `0.17.0`. Cluster chart `0.2.2`, which gives hosted control planes a CPU
request, is published and not pinned: on three of seven test sites the API of a cluster that moved to it failed for 10 to 56 seconds. Run on test sites on builds of the
branch: the portal's upgrade from `v0.17.0` under load on four sites, the reset mail, a VM locked by a backup and by a clone, a platform run
with slow template pulls, the disks of a deleted cluster on an LVM-thin store, a PostgreSQL restore after `max_connections` was raised,
and `make remove-node` on a real cluster of three nodes, for a node that ran and for a dead one (#1289).
Not run: #1286, #1288 on two real Proxmox clusters, #1290, #1291, #1292, a machine that is being cloned while the two
providers restart, and the new activation with a real payment gateway. Eight platforms moved from `0.17.0` to `0.17.1` under load
with a portal API built from the release commit `4e8dd82d`, and before the tag one more did on CI's images of that commit, after its
portal, all to the end. No record was missing or changed ([figures](ci-release.md#release-candidates)). The push runs of that commit
and the hand-started twenty-fold run of `test.yml` on it (51661142614) were green, the latter on its first attempt. The tag is on that
commit (2026-12-24); its Docker, Helm and `publish-update` runs were green. Not run for `v0.17.1`: anything on its published images.
See the [release notes of v0.17.1](releases/v0.17.1.md).

## Intentional safety holds and operational defaults

- **Managed sandbox saved lifecycle is held.** Pause, saved resume, paused
  connect/wake, fork and new AutoPause/AutoResume promises have no override flag.
  Named snapshot capture/export and ordinary pinned CREATE are separate. See
  [saved-runtime admission](saved-runtime-admission.md), not historical successful
  drills as evidence that the current managed lifecycle can be enabled.
- **Registry deletion is not generally enabled.** Dry-run/retained reference
  evidence is not authority to delete manifests. Follow the current
  [registry reference boundaries](durable-registry-pins.md).
- **Portal template updates are off by default.** The VM import, smoke test,
  publish and withdraw run only with `PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED=true`;
  sandbox image mirroring runs only with `PROXCLOUD_TEMPLATE_UPDATES_SANDBOX_ENABLED=true`
  (set it the same on every API replica). Enable either only after the lab checks in
  [template updates](template-updates.md#7-open-items). The first `make upgrade` of
  `v0.5.0` restarts the sandbox registry (Zot) pod once.
- **Cron/debug producers are off by default.** Primary PostgreSQL workers continue
  already-accepted jobs. Enabling scheduling is an explicit operator decision,
  especially for billing, resource sync and cloud mutations.
- **Mail outbox integration is bounded and opt-in.** A producer that enqueues an
  encrypted mail decision does not imply a production SMTP dispatcher is running.
  See [mail safety limits](mail-outbox-safety-limits.md) and each producer's guide.
- **Old installations need a migration decision.** The new API neither consumes
  nor imports old RabbitMQ messages. Stop/drain/reconcile and retain evidence and
  data before upgrading; never use `down -v`, broker/PVC deletion or blind rollback
  as a substitute for the [migration runbook](postgres-jobs-migration.md).
- **Demo settings are not production settings.** Plain HTTP, default development
  users/passwords and single-replica convenience services require deliberate TLS,
  identity, key management, backups and availability design before real use.

## Minimum gate for a release

The owner decided on 2026-11-12 to release `v0.4.0` as stable, and on 2026-11-13
that the next release is the stable `v0.5.0`, each with a narrowly scoped core and
explicitly held features; neither need claim every managed service. Those decisions
are not evidence of publication or installation. The releases `v0.5.1`, `v0.5.2` and `v0.6.0` (2026-11-14),
`v0.7.0` (2026-11-15), `v0.8.0` (2026-11-17), `v0.8.1` and `v0.8.2` (2026-11-18), `v0.9.0` and `v0.9.1` (2026-11-19), `v0.10.0` (2026-11-20), `v0.10.1` and `v0.10.2` (2026-11-21), `v0.11.0` (2026-11-22), `v0.11.1` (2026-11-26), `v0.12.0` (2026-11-29), `v0.13.0` (2026-12-03), `v0.14.0` (2026-12-04), `v0.14.1` (2026-12-06), `v0.14.2` (2026-12-07), `v0.14.3` (2026-12-10), `v0.15.0` (2026-12-12), `v0.15.1` (2026-12-15), `v0.15.2` (2026-12-16), `v0.15.3` (2026-12-18), `v0.16.0` (2026-12-22), `v0.16.1` (2026-12-22), `v0.17.0` (2026-12-24) and `v0.17.1` (2026-12-24) follow the same gate. For every release:

1. Review the exact release commit for the release and its supported core surface
   and explicit experimental/held features. The version is not published until
   its tag's workflows succeed.
2. Verify app/chart/installer BOM alignment with that exact version. Keep managed
   charts independent: `database-cluster`, `proxmox-kamaji-cluster` and `proxcloud-platform`, at the
   versions the platform BOM pins (`deploy/platform/platform-bom.yaml`),
   need their own tag/publication checks. A newer version of one of them needs its own tag
   and then its digest in the platform BOM before an app release names it. Do not move existing provider
   pins or managed data as a consequence of the app release.
3. Verify the release-policy tests on the selected commit. The Release job accepts
   strict stable/RC tags from the environment: RCs use
   `--prerelease --latest=false`, stable releases use `--latest`. Notes and release
   creation use only the validated tag/version and fixed policy flags.
   The release pull request holds `docs/releases/vX.Y.Z.md`, the Release body,
   next to the complete `CHANGELOG.md` section, joined from the change log fragments
   ([release notes](ci-release.md#release-notes),
   [change log fragments](ci-release.md#change-log-fragments)).
4. Require successful tests for the exact release commit (`main`'s own runs of
   `test.yml`, `docker.yml` and `security-scan.yml` on it: the tag step waits for
   them, the merging steps do not), the `--release` run of `bom-verify.yml` on the
   release pull request's head, and a newest nightly run of `test.yml` that is
   green or named by a triage verdict (the tag's workflows refuse otherwise:
   [the nightly run](ci-release.md#the-nightly-run)). Then verify **all** image
   and chart publication jobs, package visibility and anonymous pulls. The current
   image and Helm workflows are independent; image completion alone is not chart
   completion or a deployment. Keep the default `images.build: true` meanwhile.
5. After publication, install the exact released chart/images with
   `images.build: false` on a clean evaluation site (not performed for `v0.4.0`,
   and not yet performed for `v0.5.0` to `v0.13.0` when this was prepared; a portal-only Docker Compose
   site is running `v0.5.2` on a homelab, and the [Platform setup lab acceptance](#platform-setup-lab-acceptance)
   used a Docker Compose install of `v0.7.0-rc.1`; neither is this acceptance). The installer
   accepts valid SemVer with **base version >= 0.4.0**, including prereleases; this local guard
   does not prove publication or a stable release. Check login/client/admin,
   provider connection, one basic server create/delete, configuration/secrets and
   the explicit scheduler choice. A source-build installation is not this acceptance.
6. Record rollback/backup/migration limits. `v0.5.x` is stable by owner decision,
   **not** by acceptance: neither this preparation nor a green build clears full
   live installer (P6) or split/managed-service (P7) acceptance, which the owner
   deferred. Intentional safety holds stay in place.
7. Confirm the exact-commit `security-scan` gate passed. Fixable HIGH/CRITICAL
   findings block; findings without an upstream fix are tracked (not blocking)
   until 2027-03-12 ([review of 2026-11-15](security-unfixed-review.md)); the one
   owner VEX entry (pip's SBOM setuptools) expires on 2026-12-31; raw upstream
   bases are report-only; the GPU/CUDA
   template is not scanned. The default `python` template is a public image pinned
   as is and scanned only as the report-only base `external-python`, so its findings
   never block, even with a fixed version: read `base/external-python` in the
   security comment by hand. The other built-in sandbox template digests in
   `deploy/templates/images.yaml` must come from a `sandbox-templates` build of the
   release sources.

A `v*` tag is an app publication trigger, not a PVE template trigger. Later
owner-authorized template canaries remain separate reviewed branch/run operations;
this change neither triggers them nor changes their credentials or runner routing.

## How to read older documentation

Current runbooks and code/configuration take precedence over historical lab
sections. ADRs preserve the original decision and carry supersession notes when
runtime behavior changed. The architecture changelog is history, not a current
feature enablement guide. `Implemented` in a C4 diagram means code exists; it does
not mean the path is enabled, production-accepted or released. If instructions
contradict current configuration, report the exact commit through
[GitHub Issues](https://github.com/mutex-solutions/proxcloud/issues/new/choose).
