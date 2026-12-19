### Added

- **Managed object storage: offered, documented and priced.** `docs/managed-object-storage.md` says what an operator
  enables (`spec.objectStore`: the two capacities, the gateway address and host, `adminSources`, `caCert`, and the
  three certificate modes `internal` / `upload` / `acme-dns-cloudflare`), what tenants get at `https://s3.<site>`
  path-style (buckets, per-project keys, quotas on the console and in MCP, `aws:SourceIp` and what it sees behind
  NAT), the admin path on TLS 9443/9444 restricted to the admin sources, the internal store and the `cnpg-backups`
  bucket reserved for platform-managed PostgreSQL backups (not wired in this build), capacity on the `system` group,
  the no-copy-outside-the-host warning, limits (single-node RustFS, no replication, path-style only, gateway caps),
  an Upgrade section for sites moving from a release without object storage, and the advisories read at the pinned
  RustFS 1.0.7. `docs/managed-services.md` links the page, its comparison table gains an Object storage row and a
  corrected Database backups row, and "What `shared` gives up" names the object stores as pods an escaped sandbox
  reaches on the pod network; `docs/README.md` lists the page.
- **Price of managed object storage**: the seed rule `Object storage (per GB)` moves from 0.00007 to **0.0000274
  per GB-hour** (0.02 per GB-month over 730 hours), `size_gb` storage only; the rule's name and shape are unchanged
  and a site's operator-set prices are not touched. `internal/platform/pricing/seed_bucket_test.go` holds the seed
  to the value and rates a bucket; `docs/pricing-rate-card.md` gives the rule and the decision.
