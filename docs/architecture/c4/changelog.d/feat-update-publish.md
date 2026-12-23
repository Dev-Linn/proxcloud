## 2026-12-23: other apps publish their version to the update receiver

**What changed:** the update receiver has a second source of versions. The CI of an app sends `PUT /v1/<app>/release` with
the identity token GitHub signs for the job; the receiver checks it with GitHub's public keys and compares the repository id
and the workflow file with the app's entry. The new table `published` holds one row per app. ProxCloud is still read from
its GitHub releases every hour, and its request and answer are the same.

**Why:** the receiver is shared with the project's other apps, and some of them have no public GitHub releases. A token that
lives for minutes needs no stored key.

**Diagrams updated:** none; the receiver's row in c1-context.md says it.
