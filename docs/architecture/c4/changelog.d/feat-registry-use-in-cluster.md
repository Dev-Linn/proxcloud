## 2026-12-25: the portal writes a registry login into a customer's cluster

**What changed**
- Component "Container registry, token service", new file `internal/platform/project/registry_cluster.go`: on a member's request
  the portal makes a pull-only registry token and writes it as the Secret `proxcloud-registry` into one namespace of the
  project's Kubernetes cluster. It uses the cluster's admin kubeconfig and the path it reads StorageClasses on; no new
  connection and no new credential of the platform.
- One request per cluster runs at a time, on all API replicas (a PostgreSQL advisory lock).
- The token service refuses such a token once the project has no cluster of that id, however the cluster went away.

**Why**
- A cluster needs a login of its own that hangs on no member, and that ends with the cluster.

**Diagrams updated:** c3-components.md (component table). No new container or external system.
