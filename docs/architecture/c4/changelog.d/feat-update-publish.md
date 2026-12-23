## 2026-12-23: a stable release publishes its version to the update receiver

**What changed:** the job `publish-update` of `docker.yml` starts `publish-update.yml` after the Release of a stable tag. It
sends `PUT /v1/proxcloud/release` with the identity token GitHub signs for the job. The receiver checks the token with
GitHub's public keys and takes a version only from this repository and this workflow file on `main`.

**Why:** the receiver is shared with the project's other apps, and some of them have no public GitHub releases. A token that
lives for minutes needs no stored key.

**Diagrams updated:** none; the receiver's row in c1-context.md says it.
