## 2026-12-24: the portal is the token service of a container registry

**What changed**
- New component "Container registry, token service": `internal/cloud/registry` (what a login may do, the signed pass) and
  `internal/platform/project/registry_tokens.go` (a project's tokens, table `registry_tokens`, and `GET
  /api/v1/internal/registry/token`).
- New trust boundary: a registry client proves itself to the portal with a registry token or a function's derived pull
  login, in the Basic header, on one more public path of `pkg/auth`. No session and no shared secret with the registry.
- New provider kind `registry` (`internal/platform/externalservice/registry.go`) with the signing key and the pull key.
  Projects are attached to it like to every other provider. No code makes such a provider yet, so the token service
  refuses every login on every site.

**Why**
- The registry's own password file would have to be written again for each token and each project, and be read again
  before a new token works. Passes signed for each pull and push decide rights and ends in one place, at once.

**Diagrams updated:** c2-containers.md (HTTP surface, trust boundaries), c3-components.md (component table). The registry
itself is not drawn before something builds it.
