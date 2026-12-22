### Changed

- **VM catalog: a refused rollback stays visible.** The VM catalog panel now shows a notice when a correctly signed
  catalog is refused because it is older than the stored one (an upload in `follow` mode) or because it reuses the
  stored serial with other contents (an upload or the target of a serial reset). The notice has the serial, who
  supplied it and when, and `GET …/template-updates/catalog` reports `alert` and `refusedCandidate`. An older target of
  a serial reset is still accepted: that is what the reset is for. The notice clears when an upload or a serial reset is accepted, or when the
  registry serves a newer catalog. Before, only the upload's own answer and the audit log had it.

### Fixed

- **VM catalog mirrors with their own token endpoint.** A catalog mirror that names its token endpoint in
  `WWW-Authenticate` (Harbor, for one) now works with anonymous pull. The endpoint must be `https` on the mirror's own
  host and port; any other address is refused as `catalog_token_realm_refused` and not contacted.
- **VM catalog refusal codes.** A signed catalog this portal cannot read is refused as 409 `catalog_invalid_document`
  instead of 503 `catalog_check_failed`. The catalog status no longer shows internal error text: a failure without a
  code of its own reads `catalog_check_failed`. The API log has the cause, also for a refused upload, serial reset or
  entry decision, where it was lost before.
- **VM catalog upload size.** The request body limit is now what the three files need as base64 plus 32 KiB, about half
  of what it was. The limits of the files themselves are unchanged.
