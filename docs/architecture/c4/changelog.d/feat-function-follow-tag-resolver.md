## 2026-12-22: Functions: read followed tags from the public registries

**What changed**
- `internal/cloud/function/resolve.go`: `RegistryResolver`, the digest resolver of `TagSync`. It reads a tag's manifest
  digest from Docker Hub, GHCR or Quay with an anonymous token. The API and token addresses are a table in the code.
- `internal/platform/project/cloud_function_follow_scan.go`: `FunctionFollowScan`, run by the new scheduler job
  `functionFollow` (`25,55 * * * * *`). It lists the functions that follow a tag, reads each image once per run, and
  hands a changed digest to `startFollowDeployment`. Bounded per registry and run; pauses an unavailable registry.
- `tagFollowTarget` refuses a function with registry credentials, in the scan and again in the claim's transaction.
- New relation: the portal reads the public registries. Unused until a route lets a function follow a tag.

**Why**
- The repository and tag are a customer's words. Choosing a fixed address by them, instead of connecting to what they
  or the registry's answer name, keeps the portal from being sent to another host. A `HEAD` request is asked first:
  Docker Hub does not count it against the pull limit of the address the machines may share.
- The end of the retries keeps an image that never starts from pushing the deployments to roll back to out of the
  history. The wait between rollouts only slows down a tag that moves all the time.

**Diagrams updated:** `c1-context.md` (the public image registries), `c3-components.md` (the row "Functions, portal
side")
