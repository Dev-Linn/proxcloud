### Upgrade notes

- **A site that updates and does nothing keeps its bills, its load balancers and its DNS as they are.** One new kind of
  timed job runs, also where the job scheduler is off: the portal's own upkeep, which charges nothing. Today it removes
  test records that a check of a DNS token left behind, so without a DNS token it does nothing.
- **To start a restored database without new timed jobs, turn off two switches**:
  `./proxcloud-up.sh install --no-scheduler --no-maintenance`, `api.jobs.schedulerEnabled: false` and
  `api.jobs.maintenanceEnabled: false` in the chart, or `jobs.scheduler_enabled: false` and
  `jobs.maintenance_enabled: false` in the installer's configuration. This is not a read-only start: work already queued
  in the database, such as bills and server builds, goes on as soon as the API runs. To read the data before anything is
  written, query the database while the API is stopped ([Restore](deploy/compose/README.md#restore)).

### Added

- **A project can store a DNS token of Cloudflare** (API only, no page yet): `/api/v1/project/{id}/dns-credentials`. The
  token is checked before it is stored, encrypted at rest, and in no answer, log line or audit event. The list shows
  every domain the token sees, and apart from that the ones where writing was proved: *check* writes a random TXT value
  at the name a certificate would need, and removes it. A value that is not removed yet is listed as `pending`, and the
  portal goes on trying; a project's deletion waits for it, for a day at most. Storing, changing, checking and deleting a
  token needs the permission `project:cloud_resource:api_access`; the built-in roles have it. Nothing uses the tokens yet:
  they are the base for certificates and names that the portal writes itself ([docs/api.md](docs/api.md)).
- The site can have DNS tokens of its own, on the same routes below `/api/v1/admin` (`admin:service:manage`).
- **Maintenance jobs run without billing** ([details](docs/jobs-scheduling.md#maintenance-jobs)). They have a scheduler of
  their own, on by default, and end at a stop like the scheduled jobs. `PROXCLOUD_JOBS_MAINTENANCE_ENABLED=false` turns
  them off (the chart refuses a value that is neither `true` nor `false`), and every page of the operator console then says
  so in red.
