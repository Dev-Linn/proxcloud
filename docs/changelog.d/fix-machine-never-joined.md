### Fixed

- **A run says which platform machine never joined, and how to get past it.** `kubeadm join` runs once. A machine that booted while the platform
  cluster's API was away, for example in an apply that also replaced the only control plane machine, stayed without a Node, and the run waited with
  "8 of 9 machines are Running" until its deadline. After 8 minutes the stage now names the machine and, for a machine of a node group, the command that replaces it
  ([failure and retry](docs/managed-services.md#failure-retry-cancel-and-remove)). The run then goes on by itself.
