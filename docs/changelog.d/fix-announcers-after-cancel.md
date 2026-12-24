### Fixed

- **The plan says when an apply after an interrupted change moves load balancer addresses** (#1219). A change of machines
  that was cancelled after ArgoCD had taken groups off the machines that answer, with the settings put back afterwards, left
  a record that agreed with the settings: the next apply moved addresses, which closes open connections, and the plan said
  nothing. The row `announcers` now goes by what answers on the platform.
- **A run waits for the right machines while the newest sync runs or after it failed** (#1219). On a restored portal
  database it ignored the last successful sync then, and could add machines to a group that still answered for the
  addresses.
