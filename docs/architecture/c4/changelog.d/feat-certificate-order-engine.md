## 2026-12-25: an engine that orders certificates from an ACME authority

**What changed**
- New component "Certificate orders", `internal/acme/`: tables `certificateOrder` (one row per try) and `acmeAccount` (one
  account per project and authority), and the durable job kind `certificate.issue/v1` (`internal/durablejobs/store.go`,
  external). No route calls it and `cmd/api` does not start its runner.
- `durablejobs.WithLease` (`internal/durablejobs/lease.go`) is the lease of a running job, taken out of the server create
  runner without a change, since both use it now.
- `powerdns.Query` (`internal/cloud/powerdns/proof_resolver.go`) asks the operator's fixed resolvers for any type of record.
  The proof of ownership uses the same transport and checks as before.

**Why**
- An authority limits how many certificates it makes for a domain in a week, whoever asks. A process that stops in the middle
  of an order must not ask for one more each time, so what counts is stored before it is done.
- A crashed order is started again instead of continued: only the seconds between finalize and store can cost a certificate,
  it is counted, and no private key has to be stored for an order that may never end.
- One account per project: the authority may skip the proof for a name that the same account proved in the last weeks, and
  would give one project a certificate for another one's name.

**Diagrams updated:** c3-components.md (component table). The certificate authority is not drawn in c1-context.md before
something calls it.
