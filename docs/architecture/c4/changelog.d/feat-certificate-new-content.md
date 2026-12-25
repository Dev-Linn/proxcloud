## 2026-12-25: A certificate has an id that stays and content that changes

**What changed**
- `lb_certificates` rows get `generation`, `updatedAt` and `status`, all optional. New route `PUT
  /api/v1/project/{id}/certificates/{certId}` (`lbCertNewContent`); `lbCertDeliver` starts an apply of each load
  balancer that names the id, and repeats it until every appliance is in order (`lbCertsSeen`, which `places` goes by as
  well). A saved change (`UPDATE_CONFIG`) starts the same when a certificate is not in service everywhere.
- The answers of the certificate routes hold `places`: what each appliance was seen to serve, compared by the hash of
  its own config (`lbCertPlaces`), not by the balancer's `appliedHash`, and by the generation of each certificate it was
  seen with (`certGenerations`, new and optional in the balancer's row).
- The apply of a load balancer asks for the project's state itself (`lbEnabledProject`), and its callers no longer do. It
  asks again before each start and each push, and a suspension takes each balancer's lock once before it lists the VMs to
  pause (`WaitForLoadBalancers`, called by `pauseProjectServers` in `cmd/api/main.go`).
- A save of listeners that name certificates and the delete of a certificate take one advisory lock per project.

**Why**
- A renewal must not need an edit of every listener, and "renewed" may be said only when it was seen: the hash of a
  pair says that one of its appliances serves the config, which may be the standby.
- A certificate that is still being issued can be named already, so that its first content is a push as any other. It
  has no other record that could disagree with the listener.
- An apply starts a stopped appliance, so a caller that forgot to ask would start one of a suspended project. A check at
  the start alone leaves the time of the reads after it, and a walk that does not wait can list the VMs before the start
  of an apply at work is done.
- Content that comes back (A, B, A again) has the hash of the read before B: the hash alone is no proof.

**Diagrams updated:** `c4-code.md` (rows `Handler.lbCertCreate` and `Handler.pveLBApply`)

**Files:** `internal/platform/project/cloud_lb_{certs,pve,pair_pve,cluster_pve}.go`, `internal/cloud/pve/lbtls.go`,
`internal/platformlife/certificate.go`, `cmd/api/main.go`, `web/client/src/pages/network/CertificatesPage.tsx`.
