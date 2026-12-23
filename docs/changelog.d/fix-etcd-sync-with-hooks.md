### Fixed

- **An upgrade no longer waits for ever for etcd to be synced.** ArgoCD lists objects that a hook of the chart left on the cluster without a state. The run took them for a difference that is still to be applied, when etcd grows to three members.
