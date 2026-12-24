### Fixed

- **A platform run no longer fails while the sandbox template images are pulled slowly** (#922). With shared sandboxes, stage
  `workload-platform` waited for `template-prepull` and failed after 20 minutes, although the cluster went on. The run now goes
  on when everything else of the sandbox chart is ready. On the first build, and while a new or replaced sandbox machine is not
  set up yet, it starts these pulls last, so that they do not hold back the chart's own images. The row `pc-platform-sandbox`
  still names the pod, the image and the reason, also when a pull fails, and the platform shows **Needs attention** until the
  images are there ([more](docs/managed-services.md#how-long-running-states-look)).
- **The plan names machines that get another size.** A saved change of the cores, memory or disk of the control plane or of a
  node group had no row, although the apply replaces those machines one by one. The rows `controlPlane.size` and `size/<group>`
  now give both sizes and what stops meanwhile.
