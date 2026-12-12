### Added

- **Functions: opt-in tag-following core** (`internal/cloud/function/follow.go`). The planner compares a tag's
  manifest digest with the serving image and proposes a digest pin only on change. It accepts explicit `ghcr.io`,
  `docker.io` and `quay.io` hosts, subject to the operator's allow-list. Failed reads propose nothing; a rollback
  can pause following until resumed. This is internal only: no registry client, scheduled reads or automatic rollouts.
