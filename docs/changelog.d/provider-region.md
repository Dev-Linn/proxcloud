### Upgrade notes

- **Set `config.region` for multi-region providers** (#1148, `internal/platform/externalservice/externalservice.go`).
  Use `PUT /api/v1/admin/service/{id}` with `{"config":{"region":"<name>"}}` now, even on v0.16.0. This stabilizes the
  provider region for all projects. Otherwise v0.16.0 can change regions between reads, disrupting PostgreSQL restores
  and incident detection for any project. Choose the sync-enabled region with the most bound projects, breaking ties
  by the fewest mismatched rows (first query below).

  **When you set it:** Projects bound elsewhere lose PostgreSQL restores immediately. A mismatched server, including
  one they create later, can stop replication and high-availability incident detection across the Proxmox provider.
  Node and provider checks continue. Reattaching cannot move a binding; this release has no supported way to do so.

  **When you upgrade:** MySQL, MariaDB and FerretDB restores also require matching provider, binding and source
  regions. Staying on v0.16.0 preserves those restores across a mismatch but leaves the PostgreSQL and incident risks.

  **Before choosing:** This query excludes deleted and deleting projects from the count and IDs. `rows_elsewhere`
  counts mismatched server and database rows. The console's read-only Region field can show a different region.

  ```sql
  WITH providers AS (
    SELECT id, doc->>'name' AS name, doc#>'{config,regions}' AS regions,
           CASE WHEN jsonb_typeof(doc#>'{config,region}') = 'string' THEN doc#>>'{config,region}' END AS region
    FROM "externalService"
  ), bindings AS (
    SELECT s->>'serviceId' AS service_id, s->>'region' AS bound_region,
           CASE WHEN coalesce(p.doc->>'status','') NOT IN ('SCHEDULED_FOR_DELETION','DELETE_IN_PROGRESS','DELETED')
                THEN p.id END AS project_id
    FROM "project" p, jsonb_array_elements(CASE WHEN jsonb_typeof(p.doc->'services') = 'array'
                                              THEN p.doc->'services' END) s
  )
  SELECT id, name, bound_region, count(DISTINCT project_id) AS projects,
         array_agg(DISTINCT project_id) FILTER (WHERE project_id IS NOT NULL) AS project_ids,
         (SELECT count(*) FROM "cloudResource" r WHERE r.doc->>'serviceId' = providers.id
            AND r.doc->>'type' IN ('SERVER', 'DATABASE_CLUSTER')
            AND r.doc->>'region' IS DISTINCT FROM bound_region) AS rows_elsewhere
  FROM providers LEFT JOIN bindings ON service_id = id
  WHERE coalesce(region,'') ~ U&'^[\0009-\000D \0085\00A0\1680\2000-\200A\2028\2029\202F\205F\3000]*$'
    AND (region <> '' OR (SELECT count(*) FROM jsonb_object_keys(
         CASE WHEN jsonb_typeof(regions) = 'object' THEN regions END)) > 1)
  GROUP BY id, name, bound_region ORDER BY id, projects DESC, rows_elsewhere, bound_region;
  ```

  After upgrade, a blank setting selects the first region by name with sync enabled (`compute` for Proxmox, any
  service for sandbox), or the first name if none qualifies. A service switch can still move that choice.

  **After setting it:** Replace `<id>` below. Recheck whenever a project bound elsewhere creates a server.

  ```sql
  SELECT r.id AS resource_id, r.doc->>'projectId' AS project_id, r.doc->>'type' AS type,
         r.doc->>'region' AS stored_region, e.doc#>>'{config,region}' AS effective_region, count(*) OVER () AS affected
  FROM "cloudResource" r JOIN "externalService" e ON e.id = r.doc->>'serviceId'
  WHERE e.id = '<id>' AND r.doc->>'type' IN ('SERVER', 'DATABASE_CLUSTER')
    AND r.doc->>'region' IS DISTINCT FROM e.doc#>>'{config,region}'
  ORDER BY project_id, resource_id;
  ```

  Even manual sync skips region-only differences. There is no supported way to force a repair. Recheck after sync
  rewrites changed data. The proposed follow-up covers moving bindings and correcting stale regions.

  - A mismatched source row blocks PostgreSQL restores even with a matching binding.
  - Placement skips workers still being built for tenant Kubernetes clusters created under another Proxmox region.
    A node can be overfilled. Let one cluster change finish before starting another on that provider.
  - New servers and databases use the bound region. Sync can change a region-filtered charge once per row it rewrites.

### Fixed

- **Provider reads now agree on one region** (#1148). The admin API returns `400` when a create or a region edit leaves
  several regions without `config.region`. Unrelated edits still work (`internal/platform/externalservice/`:
  `externalservice.go`, `proxmox.go`, `kamaji.go`, `dbaas.go`, `sandbox.go`;
  `internal/platform/admin/externalservicemut.go`).
