## 2026-12-25: a platform run builds the container registry

**What changed**
- New component "Container registry, platform run": `internal/platformlife/registry.go` and `registry_run.go`. `spec.registry`
  selects the BOM feature `registry`; no BOM names it yet, so no platform is given one.
- Two keys in the installation's sealed secrets: the signing key of the passes, whose public half goes into the chart, and the
  pull key. Both are written to the provider row of the kind `registry`, which the run registers.
- New calls: the portal asks the registry over HTTPS before it registers the provider and in the Check, and a run calls the
  fence pass of the provider sync itself (`syncjob.FenceSandbox`, under the sync's lock).
- The fence gate of sandboxes takes, beside the current firewall group, the group of the same rules without the registry. A
  check that does not hold is made once more from the provider's settings on.
- A registry provider is registered under a lock on its host: one provider per host over all installations.

**Why**
- ArgoCD never prunes a component with a volume. On a change from the renewed certificate to an uploaded one the run deletes
  the Certificate and the Issuer, or cert-manager would write over the upload.
- The token service finds a registry by its host alone and signs for none when two providers have it.
- The registry's volume is recorded only when the chart's claim is bound to it in a namespace a run made: a Remove deletes
  what is recorded.
- The firewall group is named by its rules. Without the exception in the gate every cold start and every new sandbox would be
  refused from the new setting until the last machine had the new group.
- The registry's address is not in the cluster-wide isolation rules: it lies in the platform's load balancer range, which no
  blocked network may overlap, and a rewrite of those rules would refuse sandboxes meanwhile.

**Diagrams updated:** c2-containers.md (C2e, container table, trust boundaries), c3-components.md (component table).
