### Fixed

- **`kubectl logs`, `exec`, webhooks and the metrics API of a customer cluster come back by themselves after its API
  address moved** (See #1204, `proxmox-kamaji-cluster` 0.2.0). They run through a connection that an agent on each worker
  opens. When that connection died without a reset, the agent noticed after up to one hour. Agent and server now check
  after 60 silent seconds: in 20 rounds with containers requests failed for 27 to 82 seconds, and for more than 400
  seconds without the setting. An existing cluster gets it with its platform update, which replaces the pods of its
  hosted control plane once, as chart 0.2.0 does in any case. Unless the platform upgrade has done it
  before, that update also replaces the konnectivity agents, one worker at a time; a cluster with one worker has no `logs` and
  `exec` for some seconds meanwhile.
