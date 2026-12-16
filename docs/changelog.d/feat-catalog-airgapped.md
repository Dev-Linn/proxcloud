### Added

- **Air-gapped signed VM catalog: offline upload and registry mirror** (v0.15.3,
  `internal/templateupdates/catalog_upload.go`, `catalog_fetch.go`, `catalog_store.go`,
  `catalog_recovery.go`, `catalog_reader.go`, `internal/platform/admin/templatecatalog.go`):
  - `POST /admin/template-updates/catalog/upload` (`admin:service:manage`) takes the artifact's
    three exact files — `catalog`, the `catalog.json` bytes, `manifest`, the signed `manifest.json`
    bytes (what `oras manifest fetch ghcr.io/mutex-solutions/proxcloud-vm-catalog@<digest>` prints),
    and `bundle`, the `bundle.json` bytes — base64, bounded after decoding (256 KiB / 64 KiB /
    64 KiB; the JSON body, and the serial reset carrying the same fields, is bounded to the three
    fields as base64 plus the envelope). They are bound together before verification exactly as the registry fetch path binds
    its responses (the manifest's sha256 is the accepted digest, its single `catalog.json` layer
    must name the uploaded document by digest and size, and the bundle's statement subject must be
    that same manifest digest — nothing is recomputed from the `catalog.json`, whose real manifest
    carries a push-time created annotation) and verified **offline** with the embedded Sigstore
    trusted root — no TUF refresh, no registry request at all (a test counts zero network calls) —
    with the same identity policy, the same serial rules (floor, signing-time bound, downgrade,
    equivocation, the local revocation list) and the same acceptance path as a fetched catalog, in
    one transaction under the catalog lock: approvals, withdrawals and the display audit behave
    exactly as for a fetch. Audited `template_catalog.uploaded` with the actor and the before/after
    marks; `GET catalog` reports the source as `uploaded` (`lastUpload` carries the actor and time
    of the acceptance that produced the stored last-good) while that upload is its origin — an
    accepted registry read supersedes it (never mislabelling a cached or last-good read); an
    uploaded serial reset re-marks the proof on its own actor, a fetched one clears it. Refusals
    keep the documented fixed codes — one mapping both routes share: `400`
    `catalog_invalid_upload`/`catalog_invalid_size`/`catalog_invalid_manifest` for a malformed
    body/upload field, `409` for any policy or verification refusal of the candidate (the reset's
    own `catalog_state_changed` and `catalog_invalid_recovery_target` layer on top at `409`),
    `503` `catalog_check_failed` only when the site cannot answer (database, registry or verifier
    unavailable) — and a refused upload is one FAILURE `template_catalog.uploaded` operator event, a
    refused serial reset one FAILURE `template_catalog.serial_reset` event (source `uploaded` or
    `registry`), with the real actor, the fixed code, the candidate's manifest digest once read and
    its serial once verified, never raw bytes (request checks before any candidate is read are
    not audited). A pinned upload of an older pin never lowers the stored
    high-water mark. In `pinned` mode the pin rule still applies (an
    upload must be the pin; moving a pinned site is the serial reset's job); in `off` mode the
    endpoint stays inert (409 `catalog_disabled`).
  - `PROXCLOUD_TEMPLATE_UPDATES_CATALOG_REGISTRY`: a mirror host (`host[:port]` — a DNS name or an
    IP literal — dotted-quad IPv4 or bracketed IPv6, both parsed with net/netip: no octet over
    255, no IPv4 in the brackets, no zone, no mapped v6; no scheme, path, credentials, bare IPv6,
    empty host or whitespace; a bad value refuses the API start) serving the same repository path. The catalog
    and bundle fetches go to it instead of `ghcr.io`, the pull-token service is the mirror itself,
    and a mirror that needs no token is served anonymously. `GET catalog` reports it as `registry`.
    Compose: the `.env` key `TEMPLATE_UPDATES_CATALOG_REGISTRY` (like the other catalog keys, read
    when the API starts); Helm: `api.extraEnv`.
  - The serial reset accepts an uploaded target: the `catalog`/`manifest`/`bundle` fields on
    `POST …/catalog/serial/reset` supply the target's three artifact files instead of fetching the
    digest (an air-gapped site), verified with the full policy except the downgrade rule; without
    them the fetch behaviour is unchanged.
  - The admin console (the VM catalog panel on Template updates) gains the air-gapped actions: an
    **Upload catalog…** dialog with the three artifact file inputs (`catalog.json`, `manifest.json`,
    `bundle.json`, each labelled with the `oras` command that produces it), base64-encoded in the
    browser, the backend's decoded size bounds (256 KiB / 64 KiB / 64 KiB) checked client-side before
    any POST, the refusal shown with its code and message and the catalog status re-read after
    success or refusal, and offered only when the site has a catalog reader (`mode` not `off`); the
    **Reset serial…** dialog gains an optional *use uploaded files* section sending the same three
    fields with the reset body (the target digest must equal the uploaded manifest's digest). The
    panel header shows the source `uploaded` with `lastUpload` (actor and time) and the mirror
    registry when `GET catalog` reports one.

### Upgrade notes

- Nothing to migrate: no new table or column that an older binary would refuse (the upload mark is
  a field of the existing `templateCatalog` state row). A site that does not set
  `TEMPLATE_UPDATES_CATALOG_REGISTRY` behaves exactly as before, on `ghcr.io`. An air-gapped site
  either `oras copy`s the `v1-<serial>` and `v1-<serial>-bundle` tags into a mirror and points the
  env key at it, or uploads each catalog's three files on the Template updates page (export on a
  connected machine: `oras pull` of `v1-<serial>` for `catalog.json`, `oras manifest fetch` of the
  same digest for `manifest.json`, `oras pull` of `v1-<serial>-bundle` for `bundle.json`).
  Verifying an upload or an uploaded reset target makes no network call (the bundle carries the
  Rekor proof and the signed timestamp, and the trusted root is embedded); the reader's daily
  refresh of that root from the Sigstore TUF CDN is still attempted in `follow` and `pinned`, and a
  failed refresh only keeps the embedded root.
