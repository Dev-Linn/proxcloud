### Added

- **Functions: opt-in tag-following core** (`internal/cloud/function/follow.go`). The planner compares a tag's
  manifest digest with the serving image and proposes a digest pin only on change. It accepts explicit `ghcr.io`,
  `docker.io` and `quay.io` hosts, subject to the operator's allow-list. Failed reads propose nothing. A successful
  rollback pauses an existing selection in the same write that adopts the deployment. A stale proposal cannot
  claim a rollout after the function or its selection changes. This is internal only: no user-facing opt-in,
  registry client, scheduled reads or automatic rollouts.
