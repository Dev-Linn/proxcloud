### Upgrade notes

- **Nothing changes for a function until somebody switches following on.** The job that reads the tags runs since v0.17.0 and
  asks no registry while no function follows a tag. Once one does, the API replicas connect to its registry over HTTPS,
  without a proxy: `registry-1.docker.io` and `auth.docker.io`, `ghcr.io` or `quay.io`. Where the portal cannot reach them,
  the function stays on its image.
- **End following before you go back to v0.17.** That release has the job and not the setting: it goes on deploying
  functions that follow a tag, and neither its API nor its console shows or ends that. Only a rollback of the function
  pauses it there. While the API replicas are being upgraded, one of the old release still lets an update change the image of
  such a function; the job then deploys the tag's image again.

### Added

- **A function can follow a tag of its image** (`internal/platform/project/cloud_function_follow.go`). It is deployed by
  itself with the image the tag names, by digest: within about a minute, again whenever the tag moves, and at most every 5
  minutes. The old one serves until the new one is ready, and a rollback pauses it. For public images on Docker Hub, GHCR
  and Quay. Switch: **Functions → Details and deployments → Deployments**; API: `imageFollow` on `PATCH
  /api/v1/project/{id}/functions/{fn}`; MCP: `update_function`
  ([details](docs/managed-functions.md#functions-that-follow-a-tag)).
