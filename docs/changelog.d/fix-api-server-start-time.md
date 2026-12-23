### Upgrade notes

- **Look at the processor use of the `kamaji` machines before the platform upgrade.** When the upgrade gives etcd three
  members, it replaces the API servers of one customer cluster after the other, and each has its old and its new ones side by side for
  some minutes. When a machine uses more than about half of its cores in normal work, add machines or cores in the apply before the upgrade
  ([how](docs/managed-services.md#how-to-upgrade)). The plan does not check this.

### Fixed

- **The API server of a customer cluster no longer restarts in a loop on a busy machine** (`proxmox-kamaji-cluster` 0.2.1). It was killed
  when it was not live 30 seconds after its start, or when three answers in a row took longer than a second. On test sites with slow
  processors a cluster with one replica was away for 5 to 8 minutes in a platform upgrade. The API server, the controller manager and the
  scheduler now have the times of kubeadm: 240 seconds to start, and eight failed checks of up to 15 seconds each before a restart. One that is only
  slow also stays in the load balancer. An existing cluster gets the new times with its platform update, which
  replaces the pods of its hosted control plane once. The platform's own cluster does not change.
