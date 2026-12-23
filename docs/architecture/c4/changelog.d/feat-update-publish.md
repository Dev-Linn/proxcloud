## 2026-12-23: apps publish their version to the update receiver

**What changed:** the CI of an app sends `PUT /v1/<app>/release` with the identity token GitHub signs for the job. The
receiver checks it with GitHub's public keys and compares the repository id and the workflow file with the app's
configuration. The table `published` holds one row per app and channel. ProxCloud publishes like every other app: the job
`publish-update` of `docker.yml` starts `publish-update.yml` after the Release of a stable tag. `app-updates.yml` builds the
receiver's image and publishes it on an `app-updates-v*` tag.

**Why:** the receiver is shared with the project's other apps, and some of them have no public GitHub releases. A token that
lives for minutes needs no stored key.

**Diagrams updated:** none; the receiver's row in c1-context.md says it.
