## 2026-12-22: VM catalog refusals are typed, and a refused rollback is stored

**What changed**
- `internal/templateupdates` (`catalog_*.go`): every catalog refusal is a `catalogCode`. The HTTP mapping, the audit and
  `GET …/template-updates/catalog` read the code through `errors.As`; an error without one reads `catalog_check_failed`
  and its cause goes to the API log.
- The catalog state row (`templateCatalog`) gained `refusedCandidate`: the signed catalog that was refused as a downgrade (an
  upload in `follow` mode) or as an equivocation (an upload or the target of a serial reset). The status reports it as `alert`.
- The catalog mirror client follows a `WWW-Authenticate: Bearer` realm for its anonymous pull token, on the mirror's own
  `https` host and port only. No new outbound address and no credential.

**Why**
- A wrapped refusal answered 503, a rollback handed to an operator left no mark on the page, and mirrors without a fixed
  `/token` could not be read (#1003).

**Diagrams updated:** none (no container, component or relation changed).
