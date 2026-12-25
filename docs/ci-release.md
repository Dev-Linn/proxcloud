# CI, template builds and release operations

This page describes the checked-in workflows, not a guarantee that a release has
already been published. As of **2026-12-04**, GHCR has public development images,
the `v0.4.0-rc.1` prerelease (tag 2026-11-11, images and app chart `0.4.0-rc.1`)
and the first stable release `v0.4.0` (tag 2026-11-12, images and app chart
`0.4.0`), then the stable `v0.5.0` (tag 2026-11-13), the patches `v0.5.1` and `v0.5.2` and the stable `v0.6.0` (tags 2026-11-14),
the `v0.7.0-rc.1` prerelease and the stable `v0.7.0` (tags 2026-11-15), the stable `v0.8.0` (tag 2026-11-17) and the patches `v0.8.1` and `v0.8.2` (tags 2026-11-18), and the release candidates
`v0.9.0-rc.1` and `v0.9.0-rc.2`, prereleases, the stable `v0.9.0` and the patch `v0.9.1` (tags 2026-11-19; [Release candidates](#release-candidates)), and the first candidate of `v0.10.0`, `v0.10.0-rc.1`, a prerelease, the stable `v0.10.0` and the two candidates of `v0.10.1`, `v0.10.1-rc.1` and `v0.10.1-rc.2`, prereleases (tags 2026-11-20), and the stable `v0.10.1`, the first candidate of `v0.10.2`, `v0.10.2-rc.1`, a prerelease, the stable `v0.10.2` and the first candidate of `v0.11.0`, `v0.11.0-rc.1`, a prerelease (tags 2026-11-21), and its second candidate, `v0.11.0-rc.2`, a prerelease, and the stable `v0.11.0` (tags 2026-11-22), and the first candidate of `v0.11.1`, `v0.11.1-rc.1`, a prerelease (tag 2026-11-23), and its second and third candidates, `v0.11.1-rc.2` and `v0.11.1-rc.3`, prereleases (tags 2026-11-24), and its fourth and fifth candidates, `v0.11.1-rc.4` and `v0.11.1-rc.5`, prereleases (tags 2026-11-25), and the stable `v0.11.1` and the first candidate of `v0.12.0`, `v0.12.0-rc.1`, a prerelease (tags 2026-11-26), and its second candidate, `v0.12.0-rc.2`, a prerelease (tag 2026-11-27), and its third candidate, `v0.12.0-rc.3`, a prerelease, and the stable `v0.12.0` (tags 2026-11-29), and the first candidate of `v0.13.0`, `v0.13.0-rc.1`, a prerelease (tag 2026-11-30), and its second candidate, `v0.13.0-rc.2`, a prerelease (tag 2026-12-02), and the stable `v0.13.0` (tag 2026-12-03), and the first candidate of `v0.14.0`, `v0.14.0-rc.1`, a prerelease, and the stable `v0.14.0` (tags 2026-12-04), and the first candidate of `v0.14.1`, `v0.14.1-rc.1`, a prerelease, on the release branch `release/v0.14` (tag 2026-12-05), and the stable `v0.14.1`, on that branch (tag 2026-12-06), and the stable `v0.14.2`, on that branch (tag 2026-12-07), and the stable `v0.14.3`, on that branch (tag 2026-12-10), and the first candidate of `v0.15.0`, `v0.15.0-rc.1`, a prerelease, on the release branch `release/v0.15` (tag 2026-12-10), and its second candidate, `v0.15.0-rc.2`, a prerelease, on that branch (tag 2026-12-11), and the stable `v0.15.0`, on that branch (tag 2026-12-12), and the patch `v0.15.1`, on that branch (tag 2026-12-12), and the first candidate of `v0.15.2`, `v0.15.2-rc.1`, a prerelease, on that branch (tag 2026-12-16), and the patch `v0.15.2`, on that branch (tag 2026-12-16). The first candidate of `v0.15.3`, `v0.15.3-rc.1`, a prerelease, on that branch (tag 2026-12-17), and the patch `v0.15.3`, on that branch (tag 2026-12-18). The release branch `release/v0.16` was cut from `main` at `37d2f5ec`; the first candidate of `v0.16.0`, `v0.16.0-rc.1`, a prerelease, on that branch (tag 2026-12-21). The stable `v0.16.0`, on that branch (tag 2026-12-22), without a second candidate: the owner waived it for this release ([Release candidates](#release-candidates)). The branch then moved to `0.16.1-dev`. The patch `v0.16.1`, on that branch (tag 2026-12-22), without a candidate ([Release candidates](#release-candidates)). The branch then moved to `0.16.2-dev`. The release branch `release/v0.17` is cut from `main` at `f664a70b`, and the first candidate of `v0.17.0`, `v0.17.0-rc.1`, a prerelease, is its first pull request (tag 2026-12-24). The stable `v0.17.0`, on that branch (tag 2026-12-24), from the unchanged candidate ([Release candidates](#release-candidates)). The branch then moved to `0.17.1-dev`. The patch `v0.17.1`, on that branch (tag 2026-12-24), without a candidate ([Release candidates](#release-candidates)). The branch then moved to `0.17.2-dev`. The branch `release/v0.15` is ended with `v0.15.3` and `release/v0.16` with `v0.17.0`; both take no more fixes. Pushing a tag runs the app image/chart publication and GitHub Release
creation.
This source change does none of those operations, and installation from released
artifacts and later controlled PVE template canaries remain separate steps. Read
[release readiness](release-readiness.md) before publication or evaluation. The steps of a
release, from the cut of its branch to the tag: [The release procedure on a release
branch](#the-release-procedure-on-a-release-branch).

## Workflow map

"Hosted runner" in this table is a machine of GitHub. A job that publishes nothing and holds no rights can also run on
[our own runners](#our-own-runners), when they are turned on.

| Workflow | Triggers | Effect / runner |
|---|---|---|
| `test.yml` | PRs targeting `main` (only the jobs the changed files can affect: [What runs when](#what-runs-when)); the merge queue (`merge_group`); pushes to `main`; nightly schedule, or the same nightly run started by hand (`workflow_dispatch`) | Hosted Go unit/integration tests, both SPA build/smoke tests, installer syntax/tests, credential-free Packer validation and offline image-pipeline tests, naming gates; required check `test-gate`. The nightly run loops every real-guest test 20 times ([The nightly run](#the-nightly-run)). Not triggered by release tags. |
| `security-scan.yml` | PRs targeting `main` (only the scans the changed files can affect: [What runs when](#what-runs-when)); the merge queue (the same, for the group's changes); pushes to `main`; daily schedule, which then starts a manual run on the newest release branch; manual dispatch | Exact-head Trivy 0.76.2 scans of lockfiles, six local product images, eleven non-GPU template outputs, thirteen raw upstream bases (report-only) and a nondefault controlled-base prototype; required `security-gate` job and a PR summary comment. Nothing is pushed. Not triggered by release tags. |
| `docker.yml` | PRs to `main`, the merge queue, `main` pushes, `v*` tags, manual dispatch | Job `bom-verify` runs first; on a tag it is the [platform BOM release gate](#platform-bom-verification-and-release-gate) and [the nightly gate](#the-nightly-run), and the builds wait for it. Required check `docker-gate`; a merge queue run builds like a PR and pushes nothing. PRs build, without pushing, those of the five images whose sources they change ([What runs when](#what-runs-when)). Image-relevant `main` pushes publish `dev-<7-char-sha>`; docs/chart-only changes can skip. Tags publish exact image tags, and after the Release the job `release-issues` comments on the issues it fixes ([What a release does to issues](#what-a-release-does-to-issues)); manual dispatch pushes `dev-<sha>` or `dev-<suffix>`. Every image is scanned with the gate of `security-scan.yml` before it is pushed ([the build cache](#the-build-cache-of-the-product-images)). Hosted runner. |
| `helm.yml` | PRs that change a chart, the platform BOM or this workflow; app or managed-chart tags | PR lint/render, and the services gateway on its pinned HAProxy image in front of the BOM's RustFS image (`test_runtime.py`, about 80 s) and the container registry's Zot with the Docker client (its `test_runtime.py`, about four minutes); no publication. App `v*` publishes `proxcloud`; `database-cluster-v*`, `proxmox-kamaji-cluster-v*`, `proxcloud-platform-v*`, `proxcloud-sandbox-v*`, `proxcloud-services-gateway-v*` and `proxcloud-registry-v*` publish their independent charts. A chart version already published is skipped when its content is the same and fails the job when it differs. Hosted runner; no publication on ordinary merge. |
| `charts-mirror.yml` | PRs to `main` that touch the mirror manifest, the BOM, the script or its tests; `charts-mirror-v*` tags | PR runs the script's tests and a dry run with a read-only token: every third-party chart of the BOM is fetched, verified against its pin and packaged, nothing is pushed. A tag on a commit of `main` pushes each chart version that [the chart mirror](#chart-mirror) definitely does not serve yet to `ghcr.io/mutex-solutions/charts-mirror`, does not push over a served version, and records the digests. That is a rule of the script, not of the registry; see [limits of the gate](#limits-of-the-gate). Hosted runner. |
| `bom-verify.yml` | PRs to `main` that touch `deploy/platform/**` or the script; weekly schedule; manual dispatch | Compares every pin of the platform BOM, and of each [previous BOM](#previous-boms), with its registry by anonymous pull; on a release PR (the BOM's `release` is not `-dev`) with `--release`, the tag's gate before the tag. Never a required check (it has a `paths` filter). Read-only token, no secret, nothing is pushed. Hosted runner. |
| `release-base.yml` | PRs targeting a release branch (`release/**`) only: opened, a new head, reopened, and `edited` (a change of the base, of the title or of the body) | Check `release-base-check`: `release_policy.py base`, with the full history, fails when the head holds commits of `main` that the release branch lacks. It is the check of job `base-check` of `test.yml`, under a name of its own and started by a change of the base too ([The base of a pull request into a release branch](#the-base-of-a-pull-request-into-a-release-branch)). Read-only token, no secret, nothing is pushed. Hosted runner. |
| `disarm.yml` | `pull_request` on `synchronize` (a new head of any PR) | When the PR's merge is armed (auto-merge on, or in the merge queue), disables auto-merge, takes it out of the queue and leaves one comment ([The merge flow](#the-merge-flow)). No checkout, no file of the PR runs, token `pull-requests: write` only (read-only on a fork's PR). Hosted runner. |
| `sandbox-templates.yml` | Selected source pushes/PRs, schedule, manual dispatch | PR read-only build; trusted runs push built-in images, then `main` opens a digest-pin PR. Not cluster deployment. Hosted runner. |
| `vm-export-tools.yml` | Tool-image recipe pushes/PRs, manual dispatch on `main` | PR builds, smokes and scans the VM export tool image with a read-only token. `main` then pushes it to GHCR under one tag it never replaces and records the digest; `capsule.py` pins one reviewed digest and the export job pulls it. Hosted runner. |
| `clusterctl.yml` | Image-recipe PRs to `main`; `proxcloud-clusterctl-v*` tags | PR builds and scans `proxcloud-clusterctl` (clusterctl and kubectl built from the upstream source of their release tags with patched `golang.org/x/net` and `golang.org/x/text`, baked provider manifests, the proxmox provider's rewritten to the image of `images.capmox`). A tag is refused while the Dockerfile's `CAPMOX_IMAGE` is `pending` with a read-only token. A tag that equals the image's version label and points at a commit of `main` pushes it once to GHCR under that version, refusing an existing tag, and records the digest. Hosted runner. |
| `capmox.yml` | Image-recipe PRs to `main` and `release/**`; `proxcloud-capmox-v*` tags | PR builds and scans `proxcloud-capmox` (`deploy/capmox`: cluster-api-provider-proxmox v0.9.2 built from the upstream source of its release tag with go-proxmox v0.12.0, the two commits of upstream pull request 978 as a sha256-pinned patch, from `-pc.2` a patch that compares the VM's identity before a delete, and the `golang.org/x/net` and `golang.org/x/text` versions of the clusterctl image; the upstream unit tests of the patched packages run in the build) with a read-only token. A tag `proxcloud-capmox-v<version>-pc.<n>` that equals the image's version label and points at a commit of `main` pushes it once to GHCR under that version, refusing an existing tag, records the digest and attests its build provenance (verified in the same run). A reviewed change then pins the digest as `images.capmox` in the BOM, as `capmox_image` in the installer's `versions.yml` and as `CAPMOX_IMAGE` in `deploy/clusterctl/Dockerfile`; until then the three hold `pending`. Hosted runner. |
| `publish-update.yml` | Manual dispatch; the job `publish-update` of `docker.yml` starts it after the Release of a stable tag | Tells the [update service](update-check.md#what-the-receiver-does-with-it) the newest version, with GitHub's identity token (`id-token: write` and nothing else). A lower version than the published one changes nothing and stays green; the input `rollback` allows it. Hosted runner. |
| `autoscaler.yml` | Nightly schedule, manual dispatch, PRs that touch the cluster chart, `test/autoscaler` or the provider pins of `deploy/clusterctl/Dockerfile` | `test/autoscaler`: the cluster autoscaler as the chart renders it, with the real Cluster API core and no Proxmox, in one kind cluster per Kubernetes minor of the chart's image map. Never a required check (it has a `paths` filter). Read-only token, no secret, nothing is pushed. Hosted runner. |
| `vm-artifact-export.yml` | Manual dispatch on `main` only: `variant`, `os`, `kubernetes_version`, `template_vmid`, optional build target `environment` | One run from a lab template to a published image. `export` (self-hosted, label `proxcloud-vm-artifact-export`, no registry credential): template guard, read-only copy, inventory, review, sanitize, postscan, cold boot, bundle, public evidence. Then hosted: `publish` (calls `vm-artifacts.yml`), `attest` (build provenance for the pushed digest, verified in the job, and for the evidence record's sha256) and `verify` (anonymous pull, no credential). No PR/fork trigger; the export job uses the environment `vm-artifact-export` (a named build target: that environment instead), and its runner must be restricted to this workflow on `main` (owner settings, not expressible here). See [VM artifact export and publishing](vm-artifact-publishing.md). |
| `vm-artifacts.yml` | Called by `vm-artifact-export.yml` only (`workflow_call`); no manual or event trigger | The reusable publisher: accepts only the successful `export` job of the calling run and only for what was dispatched, re-verifies the three files, refuses an existing tag, pushes with ORAS and records the digest of that push. Hosted runner. |
| `vm-templates.yml` | Selected image-source pushes to `main`, weekly schedule, manual dispatch | Builds Debian/Ubuntu templates directly in PVE and publishes by pool/tags. Privileged self-hosted runner; no PR/fork trigger. |
| `k8s-node-templates.yml` | Manual dispatch, required Kubernetes `version` | Builds node templates; `network_mode` defaults `static`. Privileged self-hosted runner; no PR/fork trigger. |

The source of truth is [.github/workflows](../.github/workflows/). Image-relevant
path filters and per-job conditions matter: a green skipped Docker workflow does
not prove new images were pushed for that commit.

## What runs when

A pull request runs the jobs its changed files can affect. A push to `main`, a tag, the schedule
and a manual run are unchanged: they run everything (for `docker.yml` on `main`, everything the
existing image-source filter of its `changes` job lets through). A merge queue run (`merge_group`)
is classified by the changes of its group (`merge_group.base_sha` to `head_sha`), like a pull
request, except that it always runs every Go test, the real-guest load balancer tests included.

Each of `test.yml`, `docker.yml` and `security-scan.yml` starts with a job `changes`. It runs
`.github/scripts/ci_changes.py detect`, which lists the files between the point where the pull
request left its base branch and its head (`git diff --name-only --no-renames`, so a moved file
counts under both names and a deleted file under its own) and matches them against the table
`RULES` of that script. The table below is that table.

| Area (changed files) | `test.yml` | `docker.yml` (build, no push) | `security-scan.yml` |
|---|---|---|---|
| Documentation: `docs/**/*.md`, root `*.md`, `LICENSE` | `rebrand-gate` | none | none |
| Brand images: `docs/assets/brand/*.svg`, `docs/assets/brand/*.png` | `rebrand-gate` | none | none |
| Documentation a test reads: `CHANGELOG.md` | `installer`, `rebrand-gate` | none | none |
| `docs/releases/**` (a release pull request) | `installer`, `go-guest`, `rebrand-gate` | none | none |
| `docs/managed-services.md`, `docs/proxmox-permissions.md`, `docs/vm-artifact-publishing.md`, `docs/billing.md` | `go-test`, `rebrand-gate` | none | none |
| Go: `cmd/**`, `internal/**`, `pkg/**` | `go-test`, `installer` | api, sandbox-proxy, sandbox-runtime | filesystem, api, sandbox-proxy, sandbox-runtime (and sandbox-import for `cmd/sandbox-import/**`, `internal/sandboximport/**`; `template-images` for `cmd/mcp-gateway/**`) |
| `go.mod`, `go.sum` | `go-test`, `installer` | api, sandbox-proxy, sandbox-runtime | filesystem, the four Go images, `template-images` |
| `test/**` | `go-test`, `installer` | none | filesystem |
| `deploy/**` (charts, Compose, cluster manifests, clusterctl, ...) | `go-test`, `installer` | none | filesystem |
| of which `deploy/seed/**`, `deploy/platform/**`, `deploy/embed.go`, the two `argocd-health.yaml`, `deploy/Dockerfile` (and a `deploy/Dockerfile.dockerignore`) | the same | api | also api (`base-images` for the Dockerfile) |
| of which `deploy/sandbox-*.Dockerfile` | the same | that image | also that image and `base-images` |
| of which `deploy/templates/**` except `images.yaml` | the same | none | also `template-images`, controlled-base-prototype, `base-images` |
| of which `deploy/templates/images.yaml` | the same | none | also `base-images` |
| Sign-in: `internal/platform/{sso,user,org,projectinvite,account}/**`, `pkg/auth/**`, the Keycloak and realm job pins (`deploy/compose/compose.yaml`, the chart's `Chart.yaml`, `Chart.lock` and `values*.yaml`, `installer/playbooks/group_vars/all/versions.yml`, `web/client/e2e-keycloak/compose.yaml`), the realm files and seed of the Compose install, `deploy/charts/proxcloud/files/keycloak-sso.json`, `test/sso-drill/**` | also `sso-drill` | as their other rows | as their other rows |
| `installer/**` | `go-test`, `installer` | none | filesystem |
| `images/**` | `installer` | none | filesystem |
| `web/client/**` (its bundled Markdown under `src/docs/content` included) | `spa-smoke (client)` | web | filesystem, web-client |
| of which `web/client/src/lib/menu-url-placeholders.json` (a Go test reads it) | also `go-test` | as above | as above |
| `web/admin/**` (the same) | `spa-smoke (admin)` | admin | filesystem, web-admin |
| other `web/**` (`Dockerfile`, `nginx.conf`, entrypoint, `web/tests`) | `installer` | web, admin | filesystem, web-client, web-admin (`base-images` for the Dockerfile) |
| `.github/**` (workflows, scripts, their tests) | everything | everything | everything |
| anything else (root `Makefile`, `.dockerignore`, `docker-compose.yml`, a new top-level directory, a file under `docs/` that is not Markdown) | everything | everything | everything |

Rules behind the table:

- **Unknown means everything.** A file that matches no row, an empty diff, a diff that cannot be
  computed, and any event that is not a pull request run every job. The output `reason` of
  `changes` says which of these applied.
- **Under `docs/` only Markdown is documentation.** `go test ./...` compiles a `.go` file there
  and the filesystem scan reads a lockfile there, so any other file type under `docs/` is unknown.
- **A new path in no row also turns one test red.** `test_ci_changes.py` keeps a reviewed list of
  the tracked paths that are in no row. A pull request that adds such a path (`.editorconfig`, a
  new top-level directory) runs every job, and the `installer` job of `test.yml` (not a required
  check) fails on that test until the path has a row in `RULES` or is on the list. The `changes`
  job of `security-scan.yml` skips this one test, so the required check is not held by it.
- **The image rows follow the Dockerfiles.** `test_ci_changes.py` reads the `COPY` sources of
  every scanned Dockerfile and fails, in `changes` of `security-scan.yml` too, when one of them
  does not select its image. It also fails on a tracked symbolic link, which would show a file
  under a path the diff does not list.
- **Tests read across directories**, so the test jobs are wider than the image jobs: Go tests
  render the charts under `deploy/`, read installer playbooks, three documents and one console
  file (`web/client/src/lib/menu-url-placeholders.json`); the script tests of the `installer`
  job read Go sources, Dockerfiles, workflows, `CHANGELOG.md` and `docs/releases/`. A Go test
  that starts reading another document or file under `web/` must add it to `RULES`:
  `test_ci_changes.py` finds such a read in the Go tests and fails until the row exists.
  One exception: `TestEveryReleaseHasItsPreviousBOM` reads the release headings of
  `CHANGELOG.md`, yet the file alone does not run `go-test`. Only a release pull request
  edits it ([Change log fragments](#change-log-fragments)), and a release sets the BOM's
  `release` line, which runs `go-test`.
- **`go-test` in the table stands for the four Go jobs** `go-test`, `go-integration`, `go-platform` and `go-guest`:
  one output of `changes` (`go_test`) selects the first three, and on a pull request `go_guest` is set
  whenever `go_test` is ([The Go test jobs](#the-go-test-jobs)).
- **`go-guest` (the nine real-guest load balancer tests, five shards of at most about 11 minutes) runs on
  every pull request that runs `go-test`**, and on a release pull request (a file under
  `docs/releases/`). It always runs in the merge queue, on `main`, in a full run and every night
  (20 times, [The nightly run](#the-nightly-run)). Running it on a pull request only for the files
  those tests drive (the appliance code `internal/cloud/pve/lb*` and `agent.go`, the tests' own files
  and guest images, the Go modules) waits for the owner's condition: the merge queue on, which then
  runs every guest test before a change lands. The list stays in `ci_changes.py`
  (`LB_GUEST_PATHS`), unused until then.
- **`rebrand-gate` always runs**: it reads every file, documentation included, in about 10 seconds.
  `bom-verify` of `docker.yml` always runs too (off a tag: its unit tests, 5 seconds).
- **`template-images`** builds and scans the eleven sandbox templates in about 15 minutes. On a
  pull request it runs for `deploy/templates/**` (not `images.yaml`, which only holds published
  digests), `cmd/mcp-gateway/**`, `go.mod`/`go.sum` (the gateway template compiles with them)
  and `.github/**` (the scanner, its policy, the Trivy pin and the workflow live there).

To see what a branch would run: `git diff --name-only --no-renames origin/main...HEAD | python3 .github/scripts/ci_changes.py classify`.

### The required checks when jobs are skipped

Three checks are meant to be required on `main`, one per workflow: `security-gate`
(`security-scan.yml`), `test-gate` (`test.yml`) and `docker-gate` (`docker.yml`). Until the
settings of [The merge flow](#the-merge-flow) are applied, the ruleset `require-security-gate`
requires `security-gate` alone. Each gate job runs on every pull request and merge queue run
(`if: always()`), so its check is never left waiting, and `needs` every other job of its workflow
except the ones that come after it and judge nothing of a change (`nightly-issue` and
`forward-notice` of `test.yml`; `full-scan-issue`, `scan-release-line` and the two comment jobs
of `security-scan.yml`; `release-issues` and `publish-update` of `docker.yml`). `.github/scripts/tests/test_ci_gates.py` (job `installer`) fails
when a job is missing from its gate's `needs`, and when `changes` has no output under a needed
job's name (`-` as `_`) that the job's `if` reads, or the literal `'true'` for a job that always
runs (`rebrand-gate`, `bom-verify`). A shard of a matrix is never a required check: the gate
judges the whole matrix, and a reshaped matrix would leave a required shard name waiting. Each
gate hands its whole `needs` context to `ci_changes.py gate`:

| State of a needed job | Verdict |
|---|---|
| `success` | passes |
| `failure` or `cancelled` | blocks, whatever `changes` said |
| `skipped`, and `changes` succeeded and did not ask for the job | passes as **not applicable**; the job summary and the pull request comment name every target that was not scanned |
| `skipped`, but `changes` asked for the job | blocks |
| `changes` itself failed, was cancelled, or gave no output | blocks: no scan runs and no skip is trusted |
| any state, and `changes` has no readable output for that job (`true`, `false` or a JSON list) | blocks: a job added to `needs` must get an output of `changes` |

A documentation-only pull request therefore gets a green `security-gate` whose summary says that
nothing was scanned, and the comment `security-summary` writes shows `Coverage: 0/32 targets ·
32 not scanned in this run`. In `docker.yml` a skipped `build` is not applicable when the event
has no image to build (and, on `main`, when the image-source filter saw no change), a skipped
`release` off a tag. When the `changes` job of `test.yml` fails, its gated jobs still run, and
`test-gate` blocks.

### The base of a pull request into a release branch

A pull request into a release branch (`release/vX.Y`) must not bring commits of `main` that the
branch lacks: a branch made from `main` after the cut, squashed into the release branch, would
carry them all. `release_policy.py base` refuses such a head (every merge base of the head with
`origin/main` has to be on the release branch), and two jobs run it:

| Job | Runs on | What it is for |
|---|---|---|
| `base-check` of `test.yml`, in the `needs` of `test-gate` | opened, a new head, reopened | A wrong branch turns `test-gate` red with the other tests |
| `release-base-check` of `release-base.yml` | the same, and `edited`; pull requests into `release/**` only | A change of the base (`gh pr edit --base`) |

The second exists because a change of the base is the event `edited`, which starts none of
`test.yml`, `docker.yml` and `security-scan.yml`. A pull request opened against `main` from a
branch of `main`, green there and then moved to a release branch, kept three green required
checks from runs that never saw the release branch, and the ruleset looks for a check by its
name on the head commit. `release-base-check` never runs against `main`, so a head whose only
pull request is the one against `main` has no result under that name until the run of the base
change reports, and that run fails for a branch of `main`.

- **The setting** (repository owner, not in this repository): the ruleset `release-lines` requires
  the check context `release-base-check` of GitHub Actions, next to `security-gate`, `test-gate`
  and `docker-gate` (applied; read on 2026-12-07).
- **`edited` is not added to the three gate workflows.** An edit of a title or of a body would
  start their whole runs again, and jobs skipped for an edit that changed no base would put a
  passing gate over a red one of the same head. `release-base-check` has no `if`: every edit
  runs the whole check, in seconds.
  `test_ci_gates.py` fails when a gate workflow names `types`, when the job is renamed or can be
  skipped, and when its step is not the check of `test.yml`.
- **What a run judges:** the head, `origin/main` as it is when the run starts, and the base commit
  GitHub keeps on the pull request. That commit is the tip of the base branch when the pull request
  was opened or got this base; a push does not move it, and neither do later commits of the release
  branch. So a later run of the same head can give another answer.
- **Known, a wrong refusal** (the same in `base-check`): a head that holds commits of the release
  branch newer than the kept base commit (the release branch merged in, or a rebase onto its newer
  tip) passes. Once the release branch is merged into `main`, those commits are on `main` and not
  on the kept base commit, and the next run refuses the same head: an edit of the title is enough.
  A pull request opened anew from the same branch is judged against the tip of that day. To judge
  against the tip of the release branch (`origin/$BASE_REF`) in both jobs is a follow-up.
- **Not closed by it:** after a change of the base, `security-gate`, `test-gate` and `docker-gate`
  are still those of the runs against the old base, also for a branch with a right lineage. A push,
  or a close and a reopen about a minute later, starts them against the new base, and whoever merges
  reads their start times ([CONTRIBUTING.md](../CONTRIBUTING.md#release-branches)).
- **Not closed by it: the result is named by the head commit, not by the base.** The check rightly
  passes a branch of `main` against a release branch that holds `main`'s commits: the next release
  branch, on the day of its cut. With that head in two pull requests, one into the new release
  branch and one into an older one, the first gives a green `release-base-check` and the second a
  red one, on the same commit under the same name. An edit of the first pull request, or its run
  started again (it keeps its event, with the base it had), puts a green result after the red one.
  - It needs a second branch `release/**`; with one release branch it cannot happen. Not tried on
    GitHub.
  - What the owner can set: a rule of `release-lines` that restricts the creation of `release/**`.
    It holds an account with write access; it does not hold an admin with a bypass, and it ends
    nothing once two release branches are maintained.
  - What whoever merges reads, from the second release branch on: the log of the run behind the
    result (`gh pr checks <number> --json name,link`, then `gh run view <run> --log`). It names
    the pull request (`pull/<number>/merge`) and `BASE_REF`; both have to be this pull request and
    its base. Closing it takes the base in the check's name and one required context per release
    branch.
- A pull request whose head conflicts with its new base gets no run at all (GitHub starts no
  `pull_request` run without a merge commit): the check stays missing, and GitHub refuses the merge.
  That holds for a pull request moved from `main`. One moved from another release branch keeps the older result of
  `release-base-check` on its head: read in its log which base it judged.

### Older release branches and the forward merge

A fix made on a release branch reaches `main`, and with it the next minor, by a merge of that
branch into `main`: one merge commit, never a squash, so that the branch's commits become
ancestors of `main`. A rule, a notice and a script keep that merge from being forgotten.

- **The rule.** `release_policy.py line`, the first step of the tag gate in `docker.yml` and
  `helm.yml`, refuses a tag `vX.Y.Z` or `vX.Y.Z-rc.N` while a branch `release/vA.B` of an older
  minor on `origin` holds commits that are not ancestors of the tagged commit, and names the
  branch and the count: "origin/release/v0.14 holds 2 commits that v0.15.0-rc.1 lacks: merge it
  forward first". A tag on `release/v0.14` is not asked about its own branch or about a newer
  one. A pick of the fix does not satisfy the rule; a shallow checkout is refused. The push run
  of `test.yml` that creates a release branch runs the same rule (`release_policy.py older`, a
  step of `base-check`): a cut that lacks a fix is red on the day of the cut. So is
  the push that creates a branch `release/<anything else>`: the name is no release line.
  The rule reads `origin` when the gate runs: a gate started again after an older branch got a commit refuses
  a tag it accepted before. Once a newer release branch exists, a fix on the older one has to be merged into
  the newer one too before its next tag; the script below does not make that merge.
- **The notice.** Job `forward-notice` of `test.yml`, on a pull request into `main` and on a push
  of `main`, says "release/vX.Y holds N commits main does not" as a notice and in its job
  summary. On a pull request it counts against `main` with the pull request merged, so the pull
  request of a forward merge shows none. It is not a check: it runs after `test-gate`, no job
  needs it, the script exits 0 whatever it finds, and the job may fail without failing the run.
  After a forward that was squashed the notice stays; one more forward merge repairs it.
- **The script.** `.github/scripts/forward_merge.sh release/vX.Y <number>`. Run `main`'s copy: start
  in a clean checkout of `origin/main` (`git switch --detach origin/main`), with Go, Helm and the
  Python of `.github/scripts/tests` (PyYAML). The copy the command starts is the one that runs, and a
  release branch's copy can be older. It makes the branch `forward/vX.Y-<number>` from `origin/main`,
  merges the release branch with `--no-ff`, keeps `main`'s `release:` value in the BOM and merges the
  rest of the BOM three ways, takes `main`'s goldens where they conflict and regenerates them
  (`go test ./internal/platformlife -update`), checks the fragments, and runs every test under
  `.github/scripts/tests` on the merged tree: a test of one branch that a change of the other breaks
  (the text merged, the meaning did not) stops before the commit. Then it commits
  `chore(release): merge release/vX.Y into main` and checks that the merge commit lacks no commit of
  the release branch, that `main`'s release value did not move, that the previous BOMs equal those of
  the release branch, and that no message `main` would take (`git log --format=%B <merge>^1..<merge>`)
  has a closing word before an issue number: GitHub would close the issue when the commit reaches
  `main`.
  - **Stops.** On a real conflict (a pin both branches moved, or any other file), a fragment a
    release already listed, a failing test, and changes that are not staged or untracked files that
    are not ignored: the tests read the work tree, so it must be what the commit takes. After the
    resolution by hand and `git add`, `--continue` goes on. `--no-commit` stops before the commit
    with the merged tree staged, also when Git reports no conflict, so that a resolution by hand goes
    into the merge commit and never needs an amend.
  - **A new attempt takes the next number.** A pushed branch is never rewritten: on a number whose
    branch exists here or on `origin`, the script stops and names the next free number.
  - **The pull request.** `--pr` also pushes the branch and opens the draft pull request. Its body
    lists the files where the commit differs from Git's own merge and holds the output of
    `git show --remerge-diff`; `--body=<file>` puts the text of a file first: say there what was
    resolved by hand and why.
  - **The review.** `forward_merge.sh release/vX.Y --check <merge commit>` runs the four checks alone
    on an existing merge commit, against `origin/main` and `origin/release/vX.Y` as they are then
    (it fetches; it changes nothing in the checkout). It reads the two as `refs/remotes/origin/...`
    once, so a local branch or tag of the same name counts for nothing. It first checks the
    direction, since the checks read the first parent as `main`: the commit has two parents, the
    first is on `origin/main` and not on the release branch, the second is on the release branch.
    The middle condition matters once a forward merge has landed: the tip of the release branch is
    then on `main`, and a merge of `main` into the release branch would land as a fast-forward of
    `main` with the release branch's `release:` value. The script itself runs the same checks after
    its commit, and stops before the merge while `origin/main` has no commit of its own since the
    cut.
  - It never pushes to `main` and uses no force flag: the landing is the command it prints, a
    fast-forward push of the reviewed merge commit after green checks, never the merge button, which
    squashes.

### What still scans everything

Before this split, every pull request rescanned all 32 targets with that hour's vulnerability
database, so a new CVE in a sandbox template showed up on the next pull request of anyone. Now:

- every push to `main` runs the full `security-scan.yml` (unchanged);
- `security-scan.yml` runs in full **every day at 02:23 UTC** on `main` (`schedule`) and on
  demand (`workflow_dispatch`). This run is the one that finds a new CVE in a target nobody
  touched.
- GitHub runs a schedule on the default branch only, so the daily run of `main` starts the same
  workflow on the newest release branch (`release/vX.Y`, by version) once `main`'s scan has
  ended (job `scan-release-line`, the only job of `security-scan.yml` with `actions: write`; it
  runs no repository file). That run is a manual run of the release branch: it scans everything
  there with that branch's own files, and when it fails it opens the issue of that branch,
  `security-scan: the full scan of release/vX.Y fails`. An ended release branch is not scanned.
- a full scan of `main` (push, schedule or manual run) that fails opens the issue
  `security-scan: the full scan of main fails` with a link to the run, or adds a comment to it
  while it is open (job `full-scan-issue`, the only job of `security-scan.yml` with
  `issues: write`; it runs no repository file). A person closes the issue. **It blocks nothing**: no pull request and no
  `v*` tag waits for a green full scan. `docker.yml` does not read the scan result on a tag,
  and `security-scan.yml` has never run on tags; `docker.yml` scans each image it is about to
  push itself, with the same Trivy release and gate (below).
- a full scan of `main` is not cancelled by the next merge: the next one waits for it. Pull
  request runs still cancel their older run.
- `sandbox-templates.yml` rebuilds and republishes the templates weekly, but it does not scan
  them; and `security-scan.yml` scans images built from the source at that commit, not the
  digests published in `deploy/templates/images.yaml`.

### The Go test jobs

The Go tests of `test.yml` run in four jobs side by side, so that a round waits for the longest
of them and not for their sum (until 2026-12 one job, `go-test`, ran them one after the other in
about 41 minutes, 30 of them the nine real-guest load balancer tests):

| Job | What it runs |
|---|---|
| `go-test` | `gofmt`, `govulncheck` (with the release toolchain), the unit tests (`go test ./...`), the Compose install test and the prepull policy module |
| `go-integration` | the integration tests of `test/integration` that start no load balancer guest, with `cmd/api`. One of them, `TestNodeLeg` (`node_leg_test.go`), runs the node leg command in a privileged container and builds its image, `test/integration/images/node-leg.Dockerfile`, in every run: it needs the Debian mirror and `download.proxmox.com`. When one of them does not answer in three tries the job is red and the build says `mirror:`. The test takes about 1 to 2 minutes |
| `go-guest (udp-stop-start)`, `go-guest (udp-a)`, `go-guest (udp-b)`, `go-guest (other-a)`, `go-guest (other-b)` | the nine real-guest load balancer tests (build tags `integration && guest`), each shard on its own runner, with the four guest images (below) |
| `go-platform` | integration tests of `internal/platform/project` (function tests under `-race`), `internal/platform/admin`, `internal/cloud/syncjob` and `internal/cloud/dbaascred` (including backup credential repair and concurrent creation); one PostgreSQL per test |

- **Every guest test runs in exactly one shard, by construction.** The shards are `-run` / `-skip`
  pairs over the names that start with `TestLB`:

  | Shard | `-run` | `-skip` | Tests (seconds on 2026-12-07) |
  |---|---|---|---|
  | `udp-stop-start` | `^TestLB.*UDPStopStart` | | `TestLBApplianceUDPStopStart` (492) |
  | `udp-a` | `^TestLBApplianceUDP$` | | `TestLBApplianceUDP` (285) |
  | `udp-b` | `^TestLB.*UDP` | `UDPStopStart\|^TestLBApplianceUDP$` | `TestLBApplianceUDPChanges` (269), `TestLBApplianceUDPClientBeforeListener` (125) |
  | `other-a` | `^TestLBApplianceServesWhatIsRecorded$` | | `TestLBApplianceServesWhatIsRecorded` (301) |
  | `other-b` | `^TestLB` | `UDP\|^TestLBApplianceServesWhatIsRecorded$` | `TestLBFirstApplianceServesAlone` (145), `TestLBApplianceTLS` (138), `TestLBPairConfigsPassTheirChecks` (25), `TestLBSingleApplianceInstalls` (21) |

  A shard of one test names it anchored at both ends, and the shard of the rest skips it by the
  same anchored name, so a new guest test lands in exactly one shard whatever its name: one with
  `UDP` in `udp-b` (or `udp-stop-start`), any other in `other-b`. Until 2026-12-10 there were
  three shards (`udp`, `other`, `udp-stop-start`) and the round waited for `udp`, about 12.5
  minutes; with five it waits for `udp-stop-start`, about 10.
  `.github/scripts/tests/test_go_test_split.py` (job `installer`) fails when a
  file with the `guest` tag holds a test whose name does not start with `TestLB` (no shard would
  run it), when a guest test or a name that does not exist yet matches no shard or two, and when
  the list `expect` of a shard is not exactly the guest tests it runs. The plain
  `TestLBCertificateRoutes` also matches the pattern of `other-b` and runs there as well as in
  `go-integration`.
- **A shard cannot turn green with nothing tested.** Each shard passes its `expect` list to the
  report script, which fails unless every test on it passed with no subtest skipped: a pattern
  that matches nothing, a test that skips, or a test whose subtests skip (the UDP tests skip
  inside their per-distribution subtests, and their top-level test still says PASS) fails the
  shard. In `go-guest` a runner whose kernel has no IPVS fails the job
  at `sudo modprobe ip_vs`, and `LB_UDP_REQUIRE_IPVS=1` is set for every shard, so the UDP tests
  fail instead of skipping. The guest tests run with `-count=1`, never from the test cache.
- **Failures early, times at the end.** Every `go test` of `test.yml` runs with `-json` through
  `.github/scripts/go_test_report.py`: it prints a failed test with its output when the test
  ends (not when its package ends, which for `test/integration` was half an hour later), the
  package lines as before, the 20 slowest tests (by wall time, so a test with parallel subtests
  shows its real length), and in two collapsed groups the tests that passed and the tests and
  subtests that skipped, with their reason. A command in which no test passed fails.
- **A time budget.** Every job of `test.yml` has `timeout-minutes` of 20 or less, and the Go
  commands with the long tests stop at `-timeout 17m`, which prints the test still running. A
  job that no longer fits gets another job or shard. A loop of a race test is never shortened to
  fit: `TestLBApplianceUDPStopStart` loops 120 stops and starts of the UDP service in each of two
  guests (about 10 minutes), and those cycles are the evidence for the fix of the stop/start race
  (#477); a pull request that lowers such a count must carry the detection arithmetic, as #477's
  tables did.
- **Superseded runs are cancelled on pull requests only.** `test.yml` and `docker.yml` have a
  `concurrency` group per pull request with `cancel-in-progress`; a run of `main`, of a tag or of
  a manual dispatch has a group of its own and is never cancelled or queued behind another.
- Locally: `make test-integration` runs all of `test/integration`, guest tests included
  (`-tags=integration,guest`); `go test -tags=integration ./test/integration/...` leaves the
  guest tests out.

### The sign-in drill

The job `sso-drill` of `test.yml` runs `test/sso-drill/run.sh`: the product's sign-in flows against a real Keycloak,
in about 6 minutes. It starts the Compose install itself (`deploy/compose/compose.yaml`, so the Keycloak and realm job
pins, the realm files, the seed and the API's settings are the product's), with the changes of
`test/sso-drill/compose.yaml`: Keycloak on `http://localhost:18082` trusting a throwaway CA, the API built from the
tree, a fake DNS server, a fake mail server, and fake identity providers (`fake_idp.py`). The fake answers on Google's host names inside the
drill's network, so Keycloak's own Google provider runs unchanged; it also plays an organization's own OIDC issuer on
http and a private address, which the API accepts only because the drill sets the development switch
`PROXCLOUD_SSO_ALLOW_INTERNAL_IDP`. `drill.py` then adds two providers of kind Google by hand, as an operator does,
starts the API (whose reconcile pins them) and signs in with a scripted browser as the console does (client
`proxcloud-ui`, PKCE, `kc_idp_hint`).

| Scenario | Checked |
|---|---|
| A new person with Google | every answer of Keycloak is a redirect, never a page; the account is proven and holds one link; the API counts the address as proven |
| An invited address | it sees its invitation and accepts it |
| A second provider with the same address | a re-authentication page and no link; after signing in with the linked provider, the same `sub` with both links |
| Another id of the same provider with the address | asked to re-authenticate, that provider is not offered; an identity the account does not hold links nothing and makes no account |
| No address; Google with `email_verified` false | an error page, no loop, no account |
| A password account whose address was never proven | Google does not enter it without the password; its holder links Google and the account stays unproven in Keycloak and the API, sees no invitation and cannot accept one |
| The address stays fixed | a later sign-in with another address, the account REST API, `kc_action=UPDATE_EMAIL` and `UPDATE_PROFILE` change nothing |
| Linked accounts | the account console offers no provider to link, its link action (`kc_action=idp_link`) links nothing, and Keycloak's older link addresses (account REST API, `/broker/<alias>/link`) refuse: the row fails while one of them can be reached |
| The MCP client | a sign-in with `proxcloud-mcp` gives a token with that audience and `/mcp` answers it; the console's token is refused there (the drill sets `PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE`) |
| OTP | asked after a Google sign-in, a wrong code refused; an account without OTP is not asked |
| Another user in the same browser | signed in through Google and asked to sign in again, the login as another user, through Google or with a password, is refused, and the session stays the first user's |
| An organization that enforces its own provider | Google with an address of its domain is refused (`sso_required`) and the reconcile removes that account; a squatted address and the organization's first sign-in: no link by mail, only the squatter's password would link; the realm has no mail server |
| Verify email | a provider that does not prove the address (GitHub) is turned off while Verify email is on; Google stays on |
| Password reset mail | without a mail server the sign-in page has no "Forgot password?"; an SMTP integration reaches the realm, whose other settings all stay as they were, and the reset mail arrives at a fake mail server (`fake_smtp.py`), its link sets a password that signs in; an account with a one-time code is asked for it before the new password, and gets no new code; the realm job run again keeps the server and its password, and puts a realm on Keycloak's own reset flow back on `proxcloud reset password`; the password is in no log and no audit event; a mail server set by hand stays; without the integration both are gone |
| The realm job | run again, it keeps a hand-made flow and the hand-added providers; killed while it changes a flow in use (it points the providers at Keycloak's stock flow for a moment), the job run again without its import cache makes the flow again and the API's reconcile puts the product's flow back |
| Races, 50 times each | two tabs with one new identity, two providers with one new address: one account and one link each time. Each loop opens both legs at the same instant and counts the loops in which both reached the account's creation; the check fails if none did, and the outcome checks are first shown to catch an account without its link and an account with two links |

- **When it runs.** On a pull request for the files of the sign-in row of [What runs when](#what-runs-when): a
  change of the Keycloak pin always runs it (a Keycloak release can change what its first-login flow does), and `test_ci_changes.py` fails when a file that sets a Keycloak or realm job version is not
  in that row. It finds the version in three forms: an image reference (`keycloak/keycloak:26…`,
  `keycloak-config-cli:6…`), the installer's `keycloak: "26…"`, and a `tag:` with a version under a `keycloakx:` key
  (`keycloakx.image.tag`). Also on every push to `main` and to a release line, in the merge queue and every night.
- **Not in it.** The portal's own sign-in page (the drill sends the console's request itself), real Google, Microsoft
  and GitHub (their hosts are not faked; the pins of those kinds have unit tests), the chart and installer paths (the
  same realm file, kept equal by `deploy/tests/test_compose_production.py`).
- **Locally**: `bash test/sso-drill/run.sh` (Docker with Compose, Go, openssl, python3; ports 18082, 18090 and 18443
  of `127.0.0.1`). `DRILL_KEEP=1` leaves the stack up (project `proxcloud-sso-drill`), `DRILL_API_BIN` takes a built
  API instead of building one.

### The MariaDB drill

`python3 test/mariadb/drill.py` runs the chart `database-cluster` against the real mariadb-operator with its webhook, the
Cilium and the operator that the platform BOM pins, and a RustFS store, in kind with three machines whose volumes cannot
move. No workflow runs it: run it by hand when the chart's MariaDB part or the operator's version changes, and before a lab
run. It needs Docker, kind, kubectl, helm and curl, about 12 GiB of memory and half an hour. It works in a directory
of its own below `DRILL_DIR` (or the temporary directory) with a cluster whose name it makes up, and removes only these.
`test/mariadb/test_drill.py` checks that without a cluster, in the `installer` job.

- **The known defects**, each looked for on chart 0.6.2 and on the chart of the tree. `OPEN` in the script says on which
  chart a defect is still expected; one that is gone fails the drill as well as a new one, so the change that repairs it
  takes it out.
- **A restore of an older backup**, by its time, with the rows counted: into one instance, and from three into three with the
  rows of each.
- **The update**: databases made on 0.6.2 take the chart of the tree. One had a schedule change that was refused, one is a
  restored one, one runs 10.11 with three instances.
- `drill.py big` measures the staging space of a backup and a restore of data that does not compress, in about 25 minutes,
  and fails when it is more than half of a 40 GiB system disk; the other half is for the system, its images and logs.
  5 GiB took 10.9 GiB at most in the backup and 16.7 GiB in the restore.
- **Not in it**: ArgoCD (helm merges, prunes and stops at a refusal as its sync does), Proxmox storage, a load balancer.

### The nightly run

`test.yml` runs every night on `main` (`schedule`, 19:41 UTC). GitHub may start a scheduled run
late under load, or skip it: the first slot, 2026-12-03 19:41 UTC, never started, and the tag of
v0.14.0-rc.1 waited for it. The same run can be started by hand
([Starting the nightly run by hand](#starting-the-nightly-run-by-hand)). It runs every job, as a
push to `main` does, and `go-guest` runs every test of its shards 20 times: each shard on four
runners (the matrix value `rep`, jobs named `go-guest (<shard> <rep>/4)`), each runner running
every test of the shard 5 times in one `go test` (`-count=5`). That is about 140 runs of every
guest test a week. That loop adds a sized loop to what the guest tests on every pull request
round do by chance (the stop/start race of v0.11.1 failed one run in 20). Until 2026-12 one
runner per shard ran `-count=20`, and the run took about 4 hours (on 2026-12-10: 235 minutes for
`other`, 228 for `udp`, 175 for `udp-stop-start`); a replica takes about a quarter of a shard's
loop, and the run about 80 minutes. Its limits are its own: 90 minutes for the tests and 100 for
a replica's job. At most 10 replicas run at once (`max-parallel`), so that a night leaves half of
the organisation's 20 concurrent jobs to pull requests.
A nightly replica that no longer fits fails, and its shard is split like a daytime one, never
shortened.

- **The evidence is the same 20 runs.** Every replica is a job of the matrix `go-guest`, and
  `test-gate` judges the matrix as one result: it is green only when every replica of every
  shard is, each with every test on its `expect` list passing all 5 times. A run green on its
  first attempt (what `release_policy.py nightly` reads) therefore still stands for 20 passes of
  every guest test on one commit. `test_go_test_split.py` fails when the replicas times `COUNT`
  is not 20, or when a shard of the matrix has no `expect` list.

- **A red night opens one issue.** When `test-gate` of a nightly run of `main` or of a release
  branch is not green, the job `nightly-issue` (the only job of `test.yml` with a write token,
  `issues: write`, no checkout) opens the issue `test: the nightly run of <branch> fails` with the
  run's link and id, or comments on it while it is open. A person closes it when the nights are
  green again. A run started by hand on any other branch opens no issue.
- **A tag needs a nightly run of its release branch at the tagged commit.**
  `release_policy.py nightly`, a step of the job `bom-verify` of `docker.yml` (which every image
  build and the GitHub Release wait for) and of the job `publish` of `helm.yml` (before the
  registry login), judges the completed runs of `test.yml` started by hand (`workflow_dispatch`)
  on the release branch of the tag (`release/vX.Y` for `vX.Y.Z` and `vX.Y.Z-rc.N`) whose head was
  the tagged commit. The scheduled run of `main`, a run of another branch and a run of another
  commit never count. The tag goes on when that set is not empty and every run in it is green on
  its first attempt or named by a triage verdict: a comment, on the issue or on the pull request
  of the fix, by an owner, member or collaborator of the repository (not a bot), with a line that
  starts `triage-verdict: <run id> ` followed by what it was and why the tag may go on. Without
  one for each red run the step fails and nothing is published; with no such run, it fails too,
  and with more runs to judge than one page of the API (100) it fails and asks for a look by hand.
- **Nothing clears a red run but its verdict.** A second run started by hand at the same commit,
  green or not, only adds a run that must be green or triaged. Starting runs by hand until one is
  green is a rerun by another name.
- **A rerun is not a verdict.** A nightly run made green by re-running its jobs (attempt 2 or
  later) still needs a verdict. A failed test is a finding, never a rerun: the triage names the
  cause with evidence (a product defect whose fix is in the tagged commit, a test defect with its
  fix, a package mirror that did not answer and ran no test).

#### Starting the nightly run by hand

Before every tag, candidate, final or patch, the release chain starts the same run on the release
branch while the commit to be tagged is its head, and nothing merges into the branch before the
run has started (step 4 of [the release procedure](#the-release-procedure-on-a-release-branch)):

```sh
gh workflow run test.yml --ref release/vX.Y
gh run list --workflow test.yml --event workflow_dispatch --branch release/vX.Y --limit 1   # its id, state and commit
```

It takes no inputs and runs exactly as the scheduled run: every job, `go-guest` 20 times (4
replicas of `-count=5`) with the limits of 90 and 100 minutes, and `nightly-issue` when it is red. A red one needs a triage
verdict that names its id, and a later green run does not replace that verdict. A run still in
progress does not count. Started on `main`, it stands in for a skipped or late scheduled slot and
opens the issue of `main` when red; it does not count for a tag. Started on any other branch
(`--ref <branch>`), it runs the same loop for that branch, opens no issue and does not count for a
tag.

### The guest images of the load balancer tests

The real-guest load balancer tests of `test/integration` run in privileged systemd
containers of `debian:trixie` and `ubuntu:26.04`. Each shard of `go-guest` builds two images per
distribution before its tests (`test/integration/images`, `docker buildx`
through `docker/build-push-action`, loaded into the runner's Docker, pushed nowhere),
so that no test installs from a distribution mirror while it runs:

- the default target, with every package the tests need, named to the tests with
  `LB_TEST_IMAGE_DEBIAN` and `LB_TEST_IMAGE_UBUNTU`;
- the target `install`, the guest of the two tests of the product's own install
  (below), named with `LB_TEST_INSTALL_IMAGE_DEBIAN` and `LB_TEST_INSTALL_IMAGE_UBUNTU`.

- **Current packages, from a cache.** The base is pinned by digest (Dependabot moves
  it). The package layer installs what the mirror serves, with no version pinned, and
  its cache key holds the build argument `REFRESH`, which the job sets to the ISO week:
  the first run of a week installs again, a later run takes the layer from the
  Actions cache (scopes `lb-test-debian-trixie`, `lb-test-ubuntu-26.04`,
  `lb-test-install-debian-trixie` and `lb-test-install-ubuntu-26.04`). The step
  "What the appliance test images hold" prints the versions in every run.
- **The cache is not a promise.** GitHub keeps 10 GB of cache per repository and
  evicts the least recently used entries first. Only a push to `main` writes these
  four entries (from the shard `other-b` of `go-guest`), and every run of every pull request
  reads them, which keeps them in use. A run that finds no layer installs from the mirror (about 70 seconds for the
  two appliance images, 12 from the cache): after an eviction, in the first days of a week until
  `main` moves, and in a pull request that changes the Dockerfiles. On 2026-11-26, a
  day of many pull requests with the repository at 10.8 GB, an entry that only its
  own pull request read was gone within the hour. So the mirror can still fail this
  job, at the build step and under its own name; it can no longer fail a test.
- **A mirror failure reads as one.** The package step tries three times and then fails
  with a line that starts with `mirror`; the job adds the annotation "Appliance test
  images not built" and runs no guest test. That is the mirror: run the job
  again. A failed test after that step is a test.
- **The product's own install runs in the test, from the image when the mirror does
  not answer.** `TestLBApplianceServesWhatIsRecorded` (the pair's install line and the
  UDP service's) and `TestLBSingleApplianceInstalls` (the single appliance's) show the
  product installing HAProxy, keepalived and nftables, so their guest (target
  `install`) has none of those installed: it has what a cloud image has (systemd,
  procps, sshd) and the `.deb` files of the install lines in apt's cache, with the
  package lists of the build. The product's `apt-get update` takes the mirror's current
  lists when the mirror answers; when it does not, the lists stay and `apt-get install`
  takes the files from the cache. Both tests fail when the image already has what the
  product installs, and the probe that names the mirror in a failure must report
  nothing but fetches from the mirror. Neither installs anything of its own: on 2026-12-01 an `apt-get` of
  the test's own, its output thrown away, met an outage of Ubuntu's archive and the
  test failed with `Unit ssh.service not found`. Where an install does not end all the
  same, the failure says `package mirror` if the mirror does not answer the guest.
  Without the variables (a local run) both tests run on the plain image and need the
  mirror.
- **A package a test needs and the images lack fails that test**, with the files to add
  it to. Without that, the test would install it from the mirror in every run, unseen.

Building them locally: [CONTRIBUTING.md](../CONTRIBUTING.md#the-guest-images-of-the-load-balancer-tests).

### The build cache of the product images

`docker.yml` keeps BuildKit layers of the five images in the repository's Actions cache
(`type=gha`). GitHub keeps 10 GB per repository and evicts the least recently used
entries first. Six rules; the first three were measured in #516:

- **Only a run on `main` writes; only pull requests and the merge queue read.** An entry belongs
  to the ref that wrote it: a pull request reads its own entries and those of `main`, a tag could
  read its own and those of `main`, and nothing else reads what a pull request or a tag wrote.
  Until #516 every pull request run wrote its layers (0.5 GB for the three Go images,
  1.4 GB for all five). On 2026-11-27 the cache held 714 entries and 11.1 GB, 8.5 GB of
  it written by six pull requests in the two hours before, and whatever `main` had
  written went out with the rest. A pull request, a tag and a manual run from a branch
  now write nothing (`cache-to` is empty there); a pull request from a fork or from
  Dependabot builds the same way.
- **One scope per image** (`scope=<image name>`). The five legs of the build matrix
  shared the default scope, and a scope holds the entry of its last writer: a leg
  mostly found the layers of another image.
- **`mode=max` only for `proxcloud-sandbox-runtime`.** Its `envd` stage clones and
  builds a pinned commit (46 seconds) that no source of ours changes, and only
  `mode=max` keeps the layers of a stage that is not the final image. The four other
  images write `mode=min`, the layers of the final image (4 to 33 MB an image). What
  `mode=max` added for them was the Go module download (201 MB, in each of three
  images), `npm ci` (137 and 161 MB) and the Go compile (49 and 168 MB, rebuilt by
  every source change). The downloads take as long to fetch from the cache (10 to 13
  seconds) as to run again (4 to 12 seconds).
- **What is pushed reads nothing.** Any job of a run of `main` can write the entries of `main`, a test job on
  [our own runners](#our-own-runners) too, so the job `build` of a tag, of `main`, of a release line and of a manual
  run takes no layer from there (`cache-from` is empty but for a pull request and the merge queue). It costs the
  `proxcloud-sandbox-runtime` leg the 46 seconds of its `envd` stage.
- **The final stage is never taken from the cache.** The last stage of each Dockerfile
  is named `runtime`, and the build passes `no-cache-filters: runtime` and `pull: true`:
  its base image is resolved again and its `apk upgrade` runs again in every build, tags
  included. Until this rule the cache kept the `RUN apk upgrade` layer of
  `proxcloud-api` and the whole `proxcloud-sandbox-runtime` image across builds:
  `v0.13.0-rc.1` and the `dev-` images of `main` after it shipped `libssl3`/`libcrypto3`
  3.5.9-r1 (CVE-2026-124709 and CVE-2026-107494, high, both fixed), while
  `security-scan.yml`, which builds with `--pull` and no cache, scanned fresh packages
  and passed. Only `proxcloud-sandbox-runtime` (`mode=max`) can still take its build stages
  (envd, the Go compile) from the cache; the four `mode=min` images cached nothing but
  their final stage, so they now run every stage in every build.
- **Scanned before it is pushed.** Each leg loads its image (`load: true`, no
  provenance attestation, so the registry gets a single-platform manifest), scans it
  with the Trivy release and the commands of `security-scan.yml`, and runs
  `check_scan_report.py` with the scanned image ID. A blocking finding fails the leg
  before the registry login and the push, and the `release` job, which needs every leg,
  creates no GitHub Release. The other legs of a tag still push their images: the
  matrix does not wait for every scan before the first push. The reports are kept for
  three days (artifact `docker-scan-<image>-<sha>`).

What to expect on a pull request: `proxcloud-sandbox-runtime` takes its build stages from the
cache and runs only its final stage again; the four other images compile in every build, which a
build whose sources changed did before too (16 to 79 seconds a leg). The scan adds about
10 seconds a leg (Trivy and database downloads, the scan). Measured on the pull request
that made this change: 45 to 108 seconds a leg in all, against 19 to 91 seconds on the
last run of `main` before it. A pull request that changes a Dockerfile, `go.mod` or a
lockfile finds less in the cache, and one opened after an eviction finds nothing: the
cache makes a build faster, never different.
`security-scan.yml`, `helm.yml` and the template and VM image workflows keep no build
cache. The two guest images of the load balancer tests (above) follow the same rule.

## The merge flow

**Intended:** a pull request is merged by GitHub, not by a person or an agent: a reviewer arms
the merge, and GitHub's merge queue lands it once every required check is green on the tree that
would become `main`. The rules below describe that flow.

**Current (read on 2026-12-07):** the merge queue is not on, and the ruleset on `main` requires
`security-gate` alone ([Intended controls and the current
settings](#intended-controls-and-the-current-settings)). Until the queue and the three required
checks are applied, a reviewer who is not the author merges with a squash, after its review and
once `security-gate`, `test-gate` and `docker-gate` are all green on the reviewed head; nobody
merges with `--admin`.

- **The reviewer arms the merge after its review**, at the head it reviewed:
  `gh pr merge <number> --auto --squash --match-head-commit <reviewed sha>`. On a branch that
  requires the queue, `gh` adds the pull request to the queue when its checks are green, and
  otherwise turns on auto-merge, which adds it when they turn green. The writer of a change never
  arms it; nobody merges with `--admin` or bypasses the queue.
- **A new commit takes the arm off.** `disarm.yml` runs on every new head of a pull request
  (`pull_request`, `synchronize`): when the merge is armed it disables auto-merge, takes the
  pull request out of the queue and leaves one comment. GitHub itself keeps auto-merge on after a
  push by anyone with write access, so without this a fix pushed after the review would merge
  unreviewed. The reviewer arms again only after reviewing the new commits. The workflow checks
  nothing out and runs no file of the pull request. Who it covers:
  - A pull request from a branch of this repository: its run gets the write token, so pushes by
    maintainers and agents, the users with write access whom GitHub does not disarm, are covered.
  - A pull request from a fork: its run gets a read-only token and cannot disarm. GitHub itself
    disables auto-merge when a user without write access pushes. A maintainer's push to a fork's
    branch is not covered (the run fails red if it finds the pull request armed), so a fork's pull
    request is armed only after its last push.
  - Dependabot: a run that Dependabot starts gets the write token too. GitHub gives it a
    read-only token by default, and the workflow's `permissions` key raises it, as it does for the
    security comment of `security-scan.yml` on Dependabot's pull requests. Dependabot pull requests
    are still never armed (below).
  - It is `pull_request`, not `pull_request_target`, because GitHub restricts
    `pull_request_target` on public repositories by default. So a run uses `disarm.yml` as the
    pull request has it: a pull request that changes the file is reviewed for that. A push that
    leaves a pull request conflicting starts no `pull_request` run, but it cannot merge either, and
    the push that resolves the conflict starts one.
- **A red check or a removal from the queue is a finding.** When a required check fails on an
  armed pull request, or the queue removes it (a failed check on the group, a timeout, a
  conflict), it is re-armed or re-queued only after a triage verdict, as for any failed test. A
  failure of a package mirror or a registry keeps its two reruns.
- **A held pull request** ("nothing merges before the tag" of a release in progress) is armed only
  when its hold ends, by the step that ends it.
- **Dependabot pull requests are never armed**, by anyone: their updates land through a batch
  pull request that a maintainer or an agent opens, reviewed and armed like any other.
- **The queue tests what lands.** Its run (`merge_group`) has every required check: `test.yml`
  runs every Go test, the guest tests included, and the other jobs the group's changes can
  affect; `security-scan.yml` scans what they can affect; `docker.yml` builds those images. A
  queue run pushes no image (the login and push steps of `docker.yml` run on `push` and
  `workflow_dispatch` only), writes no build cache (`main` only), creates no Release (tag pushes
  only), opens no issue (`full-scan-issue` needs `refs/heads/main`, a queue run's ref is
  `refs/heads/gh-readonly-queue/main/...`; `nightly-issue` needs a nightly run of
  `refs/heads/main`) and writes no pull
  request comment (`pull_request` only). `test_ci_gates.py` reads those conditions.
- **No merging step waits for `main`'s run any more.** `main`'s head is a tree the queue tested
  before it landed. The tag step still waits for the release branch's own push runs of
  `test.yml`, `docker.yml` and `security-scan.yml` on the release commit, and for a green or
  triaged nightly run of the release branch at that commit ([The nightly run](#the-nightly-run)).
- **The settings** (repository owner, not in this repository): the ruleset on `main` requires
  `security-gate`, `test-gate` and `docker-gate`, and the merge queue with squash merges, only
  non-failing pull requests merged (`ALLGREEN`), one entry built at a time, at least one entry per
  merge and a check timeout of at least 90 minutes (`template-images` has run 69). `bom-verify.yml`
  is never required. Until they are applied, a reviewer merges as before, once every check of the
  round is green.

## Container images and chart versions

Five app-release image repositories are used:

- `ghcr.io/mutex-solutions/proxcloud-api`
- `ghcr.io/mutex-solutions/proxcloud-web`
- `ghcr.io/mutex-solutions/proxcloud-admin`
- `ghcr.io/mutex-solutions/proxcloud-sandbox-proxy`
- `ghcr.io/mutex-solutions/proxcloud-sandbox-runtime`

Do not assume `latest` or the Compose-only `dev` tag is a CI output. Pin an
actually published version/digest; source `main` image tags use `dev-<short-sha>`.
No image is produced for some documentation/chart-only commits.

The API image knows its version: `docker.yml` passes the build argument `REVISION` (the tag on a tag, else the
commit), the Go build stamps it into `internal/version`, and `proxcloud-api version` prints `0.17.0`, `0.17.0-rc.1`
or `0.17.0-dev+<7-char-sha>`. Before the scan and the push, the build runs that command and fails when the answer is
not the version it builds (the linker ignores a stamp whose variable was renamed). The images of a tag are built at
the tag, so a release never carries the stamp of the `dev-<short-sha>` image of its commit. Stage 35 of the
installer (`images.build`, the default) passes the same argument: the `vX.Y.Z` or `vX.Y.Z-rc.N` tag of its checkout
when no image source is modified, else the commit. A build without the argument, or from a source archive without
git, says `X.Y.Z-dev`: the base is `PortalVersion`, whose meaning does not change. The consoles read the version from
the API after the sign-in; it is not stamped into their images, whose files anybody can fetch.

The configured destination for app Helm publication is
`oci://ghcr.io/mutex-solutions/charts` (it holds the `0.4.0-rc.1` prerelease and
`0.4.0` stable charts).
On an app release tag, the workflow sets chart version to the tag without `v` and
appVersion to the full tag, matching the image tags. The release contract is app
chart `0.17.1`, appVersion/image tag and installer BOM `v0.17.1`, platform BOM `release: 0.17.1`, and the same tag as
`DEFAULT_VERSION` of the Docker Compose install (`deploy/compose/proxcloud-up.sh`).
Keep `images.build: true` until the exact chart and images are published and
verified; use `false` explicitly for released-artifact evaluation after that.
The installer's broker-free floor compares the SemVer **base** against `0.4.0`:
valid prereleases and build metadata are accepted syntactically, not verified as
published. App publication tags are narrower (stable/RC, no build metadata), since
images use the raw tag and Docker tags cannot contain `+`.

Managed charts use their own metadata versions and reject a mismatching tag.
`database-cluster`, `proxmox-kamaji-cluster` (new tenant clusters, the sandbox cluster and the platform cluster),
`proxcloud-platform`, `proxcloud-services-gateway` and `proxcloud-sandbox`,
all published from their own tags and pinned by version and digest in the platform BOM
(`deploy/platform/platform-bom.yaml`), need separate
publication checks/tags; the app tag does not publish them or move existing
provider pins or managed data. A published chart version is never replaced
(`.github/scripts/publish_chart.sh`): when the version exists, the job compares the
published chart with the one it packaged, file by file; the same content is skipped (a
job run again), other content fails the job. A read of the registry that does not say
"not found" (or GHCR's "denied" for a chart that has no package yet) fails the job too and
pushes nothing: GHCR moves a tag on push, so a push after a misread would replace the
version. A push that GHCR takes but cannot tag yet (`failed to perform "Tag" on destination
… not found`, seen on `v0.15.3` and `v0.16.0`) is tried again up to four times, here and in the
chart mirror's script. See the
[chart overview](../deploy/charts/README.md).

Two chart versions were published on 2026-12-10 and are pinned by the platform BOM of `v0.15.0-rc.1`:
`proxcloud-sandbox` `0.2.4` (tag `proxcloud-sandbox-v0.2.4` on `main` `0b7d1b2c`, `helm` run 48527572734,
digest `sha256:66e36fa6968c77a0be743b3b09a9674f3656417581434f2066945ee819d71f4b`, `upgradeFrom` `0.1.0`, `0.2.1`,
`0.2.2` and `0.2.3`) and `proxmox-kamaji-cluster` `0.1.21` (tag `proxmox-kamaji-cluster-v0.1.21` on `main`
`58ec323d`, `helm` run 48527573136, digest `sha256:0ff5d7e9efc2b84b5949d84397d2f8f75d5724ba561279532e3b7c77d550ebac`).
`proxcloud-sandbox` `0.2.5` (the Go 1.27.5 proxy and runtime) was published on 2026-12-11 (tag
`proxcloud-sandbox-v0.2.5` on `main` `32ad1ca5`, `helm` run 48684892355, digest
`sha256:02e6d58d3941e71fc40050a81f0f810ec5292bbf6d4d0c5dc7d8a46471293b81`, `upgradeFrom` `0.1.0`, `0.2.1`, `0.2.2`,
`0.2.3` and `0.2.4`) and is pinned by the platform BOMs of `v0.15.0-rc.2` to `v0.15.3`. All three runs succeeded on their first attempt.
`proxcloud-sandbox` `0.2.6` (the warming deny-all rules Cilium accepts, #857) is published from the tag
`proxcloud-sandbox-v0.2.6` (digest `sha256:159131c6acf9e533e7ce28a246ee189efae63530d45bf34ef98e0edfe23f928a`,
`upgradeFrom` `0.1.0`, `0.2.1`, `0.2.2`, `0.2.3`, `0.2.4` and `0.2.5`) and is pinned by the platform BOMs of the
candidate `0.16.0-rc.1`, of `0.16.0` and of `0.16.1`.

Five versions the BOMs of the candidate `0.17.0-rc.1` and of `0.17.0` name were published for `0.17.0`, each by its own tag: `proxmox-kamaji-cluster` `0.2.1` (and `0.2.0` before it, which no BOM of a release pins),
`database-cluster` `0.6.2`, `proxcloud-platform` `0.1.5` (`upgradeFrom` `0.1.2` to `0.1.4`), `proxcloud-services-gateway` `0.3.3` (`upgradeFrom` `0.3.1` and `0.3.2`) and
`proxcloud-sandbox` `0.2.7` (`upgradeFrom` as `0.2.6`, and `0.2.6`).

One version was published for `0.17.1`: `proxmox-kamaji-cluster` `0.2.2` (a CPU request for each container of a hosted control
plane, #1276), by the tag `proxmox-kamaji-cluster-v0.2.2`, digest
`sha256:cce35a127ee60d9b4157bf3487ed09ea8116c72a83dba8f76f73f3da44d2ae47`. No BOM pins it, and the chart source on
`release/v0.17` is `0.2.1` again: when a running cluster moved from `0.2.1` to it, its API failed for 10 to 56 seconds on three of
seven test sites ([why](managed-k8s.md#cpu-of-a-hosted-control-plane)). The next version from that branch is
above `0.2.2`. The source on `main`, `0.3.0`, still has the request, so no BOM may pin it either.

`make image` / `make push` build/push **only the API**. `make deploy` sets only
`api.image.tag`; it does not roll matching frontend/sandbox images automatically.
For a coordinated development deployment, set all required image pins explicitly
or use an actually published versioned chart. These commands mutate an image
registry or cluster; they are not CI verification steps.

## Permissions and secrets

Normal test/container/chart CI does not need a manually created GHCR PAT, PVE
credential or kubeconfig. GitHub supplies `GITHUB_TOKEN`; publish jobs request
`packages: write`, and release creation requests `contents: write`. Three jobs request
`issues: write` and nothing else to write: `nightly-issue` of `test.yml`, `full-scan-issue`
of `security-scan.yml`, and `release-issues` of `docker.yml`, which runs after the Release
of a tag ([What a release does to issues](#what-a-release-does-to-issues)). Three jobs request
`actions: write` and nothing else to write: `scan-release-line` of `security-scan.yml`, which
starts the daily scan of the newest release branch, `publish-update` of `docker.yml`, which
starts `publish-update.yml` after the Release of a stable tag, and the job of
`vm-artifact-export.yml` that starts `vm-catalog.yml`. Keep the
repository token default read-only and grant only necessary job permissions.
Existing packages must grant the workflow repository access. A public repository
does not automatically make every newly created GHCR package public: verify each
package's visibility and anonymous pull behavior.

The built-in-template pin job pushes a branch and opens a PR. It requires the
Actions policy **Allow GitHub Actions to create and approve pull requests** at the
applicable organization/repository levels, plus its declared PR/content rights.
A token-created pin PR may need a reviewed GitHub App/manual check path if normal
PR checks are not triggered; never bypass this by running unreviewed code under
`pull_request_target` with privileged credentials.

**No secret is a repository secret.** A repository secret can be read by every workflow of every
branch that a person with write access pushes. Each secret is in a GitHub environment, which names
the refs that may use it, and only the job that reads it names the environment:

| Environment | May be used by | Read by |
|---|---|---|
| `pve-build-1` | Branch `main` | `vm-templates.yml`, `k8s-node-templates.yml` |
| `pve-build-2` | Branch `main` | The same two, and the `export` job, when a dispatch names it as its build target |
| `vm-artifact-export` | Branch `main` | The `export` job of `vm-artifact-export.yml` |
| `release` | Tags `v*` | The `proxcloud-api` leg of the `build` job of `docker.yml`, on a tag only |

- The ref is the one of the run, so a dispatch on another branch is refused before the job reaches a
  runner. A pull request's ref is `refs/pull/<n>/merge`, which none of them allows.
- `release` protects its secret only while a ruleset restricts who may create a tag `v*`: the workflow
  that runs for a tag is the one of the tagged commit.
- An environment decides which run GitHub gives a secret to, not which run reaches a machine. The
  self-hosted runners are persistent, so whoever can start a job on one can take the secrets of a later
  job there. Limit each runner to its workflows on `main`
  ([Trust model](vm-artifact-publishing.md#trust-model), precondition 1), and only then replace the
  Proxmox token.
- An environment name that is empty is no environment. That is how the other legs of `build`, and every
  leg on a branch or a pull request, have none. A name that does not exist is created by GitHub without
  secrets and without a rule: create the environment, its rule and its secrets before a workflow names it.
- A called workflow (`workflow_call`) sees an environment's secrets only when its own job names the
  environment and the caller passes the secrets; the calling job cannot name one. No called workflow
  here gets a secret.
- A job that names an environment is listed under the repository's deployments.

GitHub's pages: [Deployments and environments](https://docs.github.com/en/actions/reference/workflows-and-actions/deployments-and-environments),
[Reuse workflows](https://docs.github.com/en/actions/how-tos/reuse-automations/reuse-workflows). They do
not describe the empty name; GitHub's published parser reads it as no environment
([`ConvertToActionEnvironmentReference`](https://github.com/actions/runner/blob/main/src/Sdk/WorkflowParser/Conversion/WorkflowTemplateConverter.cs)).

PVE template jobs read all cluster values from secrets; the placeholder-only
[configuration example](../.github/pve-actions.env.example) explains exact keys. Secrets masking is
best-effort and does not sanitize artifacts, substrings or transformed values.
The OS manifest intentionally exports only `os`, `built`, `version`.

`docker.yml` reads one secret besides its token, `UPDATE_CHECK_MASTER` of the environment `release`:
the master key of the daily [update check](update-check.md), which only this workflow and the
receiver hold. On a `v*` tag
`.github/scripts/update_check_key.py` derives the key of that one release, HMAC-SHA256(master key,
version without the `v`), and only that key goes into the API's build, as a build secret:

- `internal/updatecheck/maskkey` writes it into the source under random bytes that are new in every
  build, so it is in no build log, no layer, label, environment or history, and not readable in the
  binary. Whoever takes the program apart can still get it; it is worth that one version.
- Before the push, a step asks the built image to sign and checks the version and the signature. It
  then searches every layer and the image's configuration for the key and the master key, as bytes,
  hexadecimal and base64. A build that is no release must have no key.
- Without the secret a release builds with a warning and never sends the request.

To set it:

- `openssl rand -hex 32` makes the master key. The receiver holds the same value.
- Add the secret to the environment `release` last, when the receiver answers under its host: a
  release has the host and its key compiled in.
- A key taken out of one release needs no new master key: the receiver switches that version off.
  Change the master key only when it leaked itself. Every older release then stops being counted and
  no longer hears of a newer version.

## Hosted versus privileged self-hosted runners

Standard hosted runners for public repositories do not consume the private-repo
included compute allowance. Larger runners/storage/billing-account restrictions
are separate; see [GitHub Actions billing](https://docs.github.com/en/billing/concepts/product-billing/github-actions).
Public packages are free to use under the current
[Packages billing policy](https://docs.github.com/en/billing/concepts/product-billing/github-packages).
These policies are not permission to assume unlimited storage or ignore an account
payment restriction.

The PVE scripts orchestrate VMs on Proxmox; the runner itself need not run nested
virtualization. It does need PVE API access, SSH routing to the build guest and
appropriate tooling. OS builds use a reserved static build IP; Kubernetes static
mode uses a private local seed ISO with xorriso/OpenSSL and scoped ISO rights.
Legacy DHCP mode additionally needs guest-to-runner HTTP reachability and trusted
DHCP on the guest network. A routed runner is not automatically on that VLAN's L2.

**Never route ordinary public-PR builds onto a persistent PVE runner.** Labels are
routing hints, not authorization boundaries. Two systemd users or containers on
one host do not isolate a compromised host/kernel or privileged network. Protect
workflow changes and restrict runner access; a private ops repository is safer
for credentials with cloud mutation rights. For the export runner the concrete
settings (a runner group restricted to `vm-artifact-export.yml` on `main`, approval
for every outside contributor's fork pull request, protection of `main`, lab secrets
in an environment limited to `main`) are listed under "Trust model" in
[VM artifact export and publishing](vm-artifact-publishing.md#trust-model). A
compromised export or template runner can publish a bad image with a valid
attestation, so these settings are part of the release process, not optional hardening.
What a maintainer checks before the workflows of an outside pull request run is in
[Pull requests from outside the organisation](#pull-requests-from-outside-the-organisation).

Both PVE template workflows and the `export` job of `vm-artifact-export.yml` run in the concurrency group
of their build target, `vm-templates-<name>`, so an OS build, a node build and an export on one target
never run together: they share its network and its build address. The name is the `environment` input, and
`pve-build-1` when it is blank, for the export too. The group is all that separates the targets: both
template jobs ask for the runner label `proxcloud-pve`, so while one runner carries it a build on the
second cluster still waits for that runner behind a build on the first
([images/README.md](../images/README.md#runner)). Two registered runners do
not imply two concurrent template builds are safe. Before enabling final routing
labels, review/cancel stale queued runs: assigning a matching runner can start an
old workflow immediately. Runner registration must not accidentally execute an
all-OS scheduled run when only one canary was approved.

## Our own runners

GitHub runs 20 jobs at a time for all repositories of the organisation together. While the repository variable
`CI_OWN_RUNNERS` is `on`, the jobs that hold no rights run on runners of our own instead (labels `self-hosted` and
`proxcloud-ci`), so they neither wait for those 20 places nor take them.

| Run | Where |
|---|---|
| Push to `main` or `release/**`, merge queue, schedule, manual run, pull request from a branch of this repository | Our own runners, for the jobs in the next table |
| Pull request from a fork | GitHub |
| Any run of a tag (`v*` or a chart's) | GitHub |
| Any run while the variable is not `on`, or not set | GitHub |

| Workflow | Jobs that may move | Jobs that stay on GitHub's machines |
|---|---|---|
| `test.yml` | all but one | `nightly-issue` |
| `security-scan.yml` | `changes`, `scan`, `template-images`, `security-gate`, `render-comment` | `base-images`, `comment`, `full-scan-issue`, `scan-release-line` |
| `docker.yml` | `changes`, `bom-verify`, `build-check`, `docker-gate` | `build`, `release`, `release-issues`, `publish-update` |
| `helm.yml` | `lint` | every publishing job |
| `capmox.yml`, `clusterctl.yml`, `charts-mirror.yml`, `sandbox-templates.yml`, `vm-export-tools.yml` | `check` | `publish`, `attest`, `build` |
| `autoscaler.yml`, `bom-verify.yml`, `release-base.yml`, `gh-source-build.yml`, `krb5-source-build.yml`, `openssh-backport.yml` | all | |
| `disarm.yml`, `publish-update.yml`, `vm-catalog.yml`, `vm-artifacts.yml`, `vm-artifact-export.yml`, `vm-templates.yml`, `k8s-node-templates.yml` | | all, on the runners they had |

**The rule.** A job stays on GitHub's machines when its token may write anything, when it reads an environment or a
secret, or when it runs for a tag only. That is why `docker.yml` has two build jobs: `build` publishes, and `build-check`
builds and scans the same way for a pull request and the merge queue, with a read-only token.

Whoever controls a machine decides what its jobs report. So a job that may write takes nothing from a job that may move: no
cache, no artifact and no output, except in its `if`, where the output can only skip the job (`build` names its images itself
instead of reading the list of `changes`). The one exception is the text of the security comment on a pull request of this
repository. What remains is the result: such a machine could call a failed test green.

`base-images` holds no rights and stays all the same: it reads the manifests of ten Docker Hub images past every mirror, and
Docker Hub limits what one address reads without a login. GitHub's machines are exempt.

**The switch.** A maintainer sets the variable; no commit is needed:

```sh
gh variable set CI_OWN_RUNNERS --body on
gh variable set CI_OWN_RUNNERS --body off
```

`off` takes effect within seconds for every run that starts after it. It does not move a job that already waits for one of
our runners: GitHub keeps the labels of a waiting job, for up to 24 hours. This lists the runs that have one:

```sh
repo="$(gh repo view --json nameWithOwner --jq .nameWithOwner)"
for status in queued in_progress; do
  gh api --paginate "repos/$repo/actions/runs?status=$status&per_page=100" --jq '.workflow_runs[].id'
done | sort -u | while read -r run; do
  gh api --paginate "repos/$repo/actions/runs/$run/jobs?per_page=100" \
    --jq '.jobs[] | select(.status == "queued" and (.labels | index("proxcloud-ci"))) | .run_id'
done | sort -u
```

- **The runners are healthy:** leave them on until the list is empty, then take them away.
- **They are gone, or not trusted any more:** stop them first, or a waiting job can still start on one. Then, for each run
  of the list, `gh api -X POST "repos/$repo/actions/runs/<run>/force-cancel"`. A plain cancel spares a job with
  `if: always()`, which every gate has. Start the work again: a new push to the pull request, the pull request into the
  merge queue again, or "Re-run all jobs". Nobody has tried yet whether a re-run, or a later job of a run that is already
  going, reads the new value: run the list again afterwards. A cancelled nightly run of a release line needs
  [a triage verdict](#the-nightly-run) also when the next one is green.

**Why forks do not.** Anyone can open a pull request with any code in it. Each job that may move has the same
`runs-on` expression, which names every case that may use our runners: the four events that only a maintainer or merged
code starts, and a pull request whose head repository is this one. Everything else gets the hosted label, an event or a
field it does not know included.

The expression keeps our own files right. It is no wall: a pull request brings its own copy of the workflow files, and
`test_ci_outside.py` runs from that copy too. What a pull request cannot change is this:

1. [The approval](#every-run-waits-for-a-maintainer) and
   [its checklist](#the-checklist-before-approve-workflows-to-run). A member of the organisation needs none for a pull
   request from his own fork.
2. The runner's own check. Before the first step of a job, a script in the image of the virtual machine compares the event,
   the ref and the head repository by the same rule and ends a job that should not be there. Never turn the switch on with
   runners that lack it (`ACTIONS_RUNNER_HOOK_JOB_STARTED`).
3. The virtual machine around the job (below).

GitHub's own lock, a runner group that is limited to named workflows, does not fit here. It names a workflow with its branch,
and a pull request runs its own copy, so it would shut out our own pull requests with those of the forks.

**What a job finds there.** A new virtual machine that is removed after the job: nothing is left for the next one, and
there is no shared disk. It reaches the internet and no private network, which is enforced outside the machine. The
runner is registered for one job, and no other credential is on the host. The machine ends a little after the longest time
limit of a job, 120 minutes, so every job that may move has a `timeout-minutes` of its own.

**What it means for a tag.** The nightly gate (`release_policy.py nightly`) reads the workflow, the branch, the commit,
the result and the attempt of a run, never the machine, so a nightly run on our own runners counts. A runner that dies
in the middle of one makes that run red, and a rerun does not clear it: it needs
[a triage verdict](#the-nightly-run) like any other red run. Before the runs for a release, check that the runners are
healthy, or turn the switch off.

`test_ci_outside.py` holds the expression to the letter, evaluates it for each kind of run and refuses it in a job with
rights. A new job copies the line of its neighbour (`runs-on: *runner`, or the whole expression in a file with one such
job).

## Pull requests from outside the organisation

A pull request from a fork whose author is not a member of the organisation is welcome, and its checks
can be green: no job that `security-gate`, `test-gate` or `docker-gate` judges needs a write token or a
secret on a pull request. This section says what such a pull request runs with, and what a maintainer
does before its checks start. The contributor's side is in
[CONTRIBUTING.md](../CONTRIBUTING.md#pull-requests-from-a-fork).

### What runs, and with what rights

- **The workflow files of the pull request.** A `pull_request` run uses the files under
  `.github/workflows` as the pull request has them, merged onto the base branch. Nothing on `main`
  binds that copy: not a trigger list, not an `if:`, not a runner label.
- **A read-only token and no secret.** This is GitHub's rule, not ours: "With the exception of
  `GITHUB_TOKEN`, secrets are not passed to the runner when a workflow is triggered from a forked
  repository. The `GITHUB_TOKEN` has read-only permissions in pull requests from forked repositories."
  ([Events that trigger workflows](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflows-in-forked-repositories)).
  A job that declares `packages: write` gets a read token all the same.
- **GitHub-hosted runners**, because every job that runs for a pull request names `ubuntu-latest`,
  `ubuntu-24.04` or the one expression of [Our own runners](#our-own-runners), which gives a fork the hosted
  label. This is the one part GitHub does not enforce: see the checklist.
- **No environment, no deployment, nothing published.** Images are built and scanned, never pushed; no
  cache of `main` is written.

What differs from a pull request of a branch of this repository:

| Step | On a fork |
|---|---|
| `security-scan.yml`, job `security-comment` | Skipped: it needs a token that can write a comment. The same text is on the run's summary page (job `security-summary`) |
| `docker.yml`, registry login and push | Skipped, as on every pull request |
| `disarm.yml` | Passes while the merge is not armed. If a maintainer armed it and a new commit arrives, the job cannot take the arm off and turns red; GitHub takes auto-merge off by itself on a push by a user without write access. It is not a required check. Arm a fork's pull request only after its last push |
| Caches | A run saves into the pull request's own scope or not at all; a failed save is a warning |
| The test environment | A fork's branch cannot be dispatched to it (`docker.yml`, `workflow_dispatch`). Never push a contributor's head to a branch of this repository to try it: it would run as our own push, with our secrets and any runner |

### Every run waits for a maintainer

The repository setting **Approval for running fork pull request workflows from contributors** is
**Require approval for all external contributors**: "All users that are not a member or owner of this
repository and not a member of the organization will require approval to run workflows"
([GitHub's page on the setting](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/enabling-features-for-your-repository/managing-github-actions-settings-for-a-repository#controlling-changes-from-forks-to-workflows-in-public-repositories)).
Until a maintainer with write access approves, no job of the pull request starts
([Approving workflow runs from forks](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/approve-runs-from-forks));
a run that waits more than 30 days expires and is marked failed.

A later push to the same pull request waits again. GitHub checks the rule for every pull request event,
against the author and against the user who caused the event, and a push is a new event; an approval
covers the runs that were waiting when it was given. GitHub's pages state the rule and not this
consequence in so many words, so do not rely on a banner: if a run of an outside pull request started
without an approval, stop it and tell the owner.

The approval is the only wall between an outside pull request and the self-hosted runners. (On
[our own runners](#our-own-runners) for tests, the runner's own check and the virtual machine around each job follow.) The other
two are registered at this repository for the maintainers' image builds (`vm-templates.yml`,
`k8s-node-templates.yml`, `vm-artifact-export.yml`) and for nothing else. They must never run the code of
a pull request: they sit inside the build network, their jobs hold a build token for the Proxmox cluster,
and they are not cleaned between jobs, so whatever one job leaves behind is there for the next image
build. GitHub's page on the setting says the same: with self-hosted runners, the code of a pull request
runs on them once the run is approved. A runner label is a routing hint, not a permission.

### The checklist before "Approve workflows to run"

Every time, also for the second and the tenth push of a pull request you approved before. Read
**Files changed** at the head you are about to approve, open the files GitHub shows collapsed too, and look
again that the head is still the same one when you press the button.

1. **Does the diff touch what the run executes?** `.github/` (workflows, scripts, `CODEOWNERS`,
   `dependabot.yml`), a Dockerfile or build script that a workflow runs (`deploy/`, `images/`,
   `test/integration/images/`), a test or build entry point (`Makefile`, `package.json` scripts, a `go
   generate` line, a test helper that starts a process). If yes, read those parts line by line: the run
   executes them on a hosted runner as they are.
2. **Does a workflow file in the diff name a runner that is not `ubuntu-latest` or `ubuntu-24.04`, change a
   `runs-on` expression or its anchor `&runner`, take `runs-on` from a matrix, add a trigger, an
   `environment:`, a `permissions:` entry with `write`, a `concurrency:` group of the image builds, or a call
   of another workflow?** If yes, **do not approve.** Ask the author to drop that part, or a maintainer carries the change in a pull request of his own. The same answer when you are
   not sure what a change under `.github/` does.
3. **Nothing of the kind:** approve, and look at the list of jobs that started. Every job of an outside
   pull request shows a hosted runner.

A pull request that aims at the self-hosted runners on purpose is closed, and the owner blocks its author.

### What keeps our own files honest

`.github/scripts/tests/test_ci_outside.py` (job `installer`) reads every workflow file and fails when a
workflow gets a trigger that runs with our rights on outside input (`pull_request_target`,
`workflow_run`, `issue_comment` and the like), when a workflow that runs for a pull request names a
runner that is neither hosted nor the one expression of [Our own runners](#our-own-runners), declares an
environment, reads a secret other than `GITHUB_TOKEN` (one exact exception: `UPDATE_CHECK_MASTER` and its environment in `docker.yml`, only in the expressions that ask for a tag first) or has a
job with a write token that no condition keeps away from a pull request (and from the merge queue, where
the workflow runs there), and when one of the three image build workflows gets a trigger other than a
dispatch, the schedule and its one push filter. In every workflow, a secret other than `GITHUB_TOKEN` is read
only by a job that names an environment, and a job whose token may write (a `write`
permission, or no `permissions` at all) names each action and each called workflow by a full commit hash,
not by a tag or a branch that its owner can move; a local one (`./`) and a job with a read-only token may
keep a tag. It runs from
the pull request's own tree, so it catches our mistakes. It does not stop a fork that changes its copy:
the approval does.

[`.github/CODEOWNERS`](../.github/CODEOWNERS) asks the maintainers for a review when a pull request
touches `.github/` or `images/`. It requests the review; no rule requires it today. GitHub sends no
request for a draft until it is marked ready, and it reads the file from the base branch: a pull request
to a branch without the file (`release/v0.14` has none) gets no request. So a missing review request
does not mean `.github/` is untouched. The checklist above is done from **Files changed** every time.

A weakness in any of this is reported privately: [SECURITY.md](../SECURITY.md#reporting-a-vulnerability).

## Platform BOM verification and release gate

`deploy/platform/platform-bom.yaml` pins everything the managed-services platform
runs. [`bom_verify.py`](../.github/scripts/bom_verify.py) (standard library only,
no credentials) prints one line per pin and exits 1 on any failure:

| Pin | What is compared |
|---|---|
| OCI chart, container image, VM image | Anonymous pull token, then `HEAD` of the tag's manifest: its `Docker-Content-Digest` header must equal the pin. An image in a component's Helm values counts too, as `<repository>:<tag>@<digest>` or as `{repository: …, tag: "<tag>@<digest>"}` for a chart without a digest field (`kamaji-etcd`). |
| Chart in an `https://` repository | The repository's `index.yaml` is fetched; the `digest` of the entry with that exact name and version must equal the pin. |
| k3s binary and install script (`url` + `sha256`) | The file is downloaded (at most `--max-download-mb`, default 256) and hashed. |

A `pending` digest has nothing to compare and is printed as `skip` (the BOM
holds none today). A mismatch, a
missing digest header, a missing tag or index entry, a download over the size
cap, a pin the script cannot read, a `release` line that is not one plain
version, and a network error or cut response after three attempts all fail the
run. A manifest request is never redirected, so the pull token stays with the
registry that issued the challenge; a file download follows `https://`
redirects only.

Where it runs:

- `bom-verify.yml`, on pull requests that touch the BOM, the script or its
  tests, and every Monday on `main`. On a release pull request (a BOM whose
  `release` is not `-dev`, a candidate or a stable release) it runs with
  `--release`: the check the tag will run, once per candidate, before the tag.
  Whoever needs that check reads this run at the release pull request's head
  commit instead of running the script again. The schedule was chosen over a run on each
  `main` push: the BOM only changes through a pull request, which already ran
  the check, while a tag or index entry moved upstream is independent of our
  pushes. GitHub disables a schedule after 60 days without repository activity.
- `docker.yml`, job `bom-verify`, on every `v*` tag with `--release`. This also
  fails on a `-dev` release, a `pending` digest and a `0.0.0+` version. `build`
  needs this job and `release` needs `build`, so a failing gate publishes no
  image and creates no GitHub Release. Off a tag the job only runs the script's
  offline unit tests; it exists on every event because a skipped job would skip
  the builds that need it.
  On a tag the job also checks each [previous BOM](#previous-boms).
- `helm.yml`, job `publish`, on every `v*` tag with `--release`, as a step
  before the registry login. A published chart version is never replaced, so a
  tag that fails the gate must not publish the `proxcloud` chart either.

The release commit of `v0.8.0` sets the BOM's `release` to `0.8.0`. `0.8.0-dev`
was the only thing the gate still refused: no pin is `pending` and no version is
`0.0.0+` since the BOM takes its third-party charts from
[the chart mirror](#chart-mirror) (checked on 2026-11-17 on that commit:
`--release` prints `all pins match`). A commit whose BOM is `-dev` cannot be
tagged, as `vX.Y.Z` or as `vX.Y.Z-rc.N`. After the `v0.8.0` tag the BOM on `main`
was set to `0.9.0-dev`, so `main` could not be tagged again until the next release
commit dropped `-dev`: the release commit of `v0.8.1` sets it to `0.8.1` (checked on
2026-11-18 on that commit: `--release` prints `all pins match`, on the BOM and on the
previous BOM `0.8.0`). The pull request after that release commit set the BOM on
`main` to `0.9.0-dev` again and added `deploy/platform/previous/0.8.1.yaml`
([Previous BOMs](#previous-boms)), so `main` could not be tagged until the next release
commit dropped `-dev`: the release commit of `v0.8.2` sets it to `0.8.2` (checked on
2026-11-18 on that commit: `--release` prints `all pins match`, on the BOM and on the
previous BOMs `0.8.0` and `0.8.1`). The pull request after that release commit set the
BOM on `main` to `0.9.0-dev` again and added `deploy/platform/previous/0.8.2.yaml`, so
`main` could not be tagged until the next release commit dropped `-dev`: the commit of the
candidate `v0.9.0-rc.1` sets the release to `0.9.0-rc.1` (checked on 2026-11-19 on that
commit: `--release` prints `all pins match`, on the BOM and on the previous BOMs `0.8.0`,
`0.8.1` and `0.8.2`). The pull request after that tag set the BOM on `main` to
`0.9.0-dev` again and added `deploy/platform/previous/0.9.0-rc.1.yaml`, so `main` could not
be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.9.0-rc.2` sets the release to `0.9.0-rc.2` (checked on 2026-11-19 on that commit:
`--release` prints `all pins match`, on the BOM and on the previous BOMs `0.8.0`, `0.8.1`,
`0.8.2` and `0.9.0-rc.1`). The pull request after that tag set the BOM on `main` to
`0.9.0-dev` again and added `deploy/platform/previous/0.9.0-rc.2.yaml`, so `main` could not
be tagged until the next release commit dropped `-dev`: the release commit of `v0.9.0` sets
the release to `0.9.0` (checked on 2026-11-19 on that commit: `--release` prints
`all pins match`, on the BOM and on the five previous BOMs). The pull request after that
tag set the BOM on `main` to `0.10.0-dev` and added
`deploy/platform/previous/0.9.0.yaml`, so `main` could not be tagged until the next release
commit dropped `-dev`: the release commit of `v0.9.1` sets the release to `0.9.1` (checked on
2026-11-19 on that commit: `--release` prints `all pins match`, on the BOM and on the six
previous BOMs). The pull request after that tag set the BOM on `main` to `0.10.0-dev` again
and added `deploy/platform/previous/0.9.1.yaml`, so `main` could not be tagged until the next
release commit dropped `-dev`: the commit of the candidate `v0.10.0-rc.1` sets the release to
`0.10.0-rc.1` (checked on 2026-11-20 on that commit: `--release` prints `all pins match`, on
the BOM and on the seven previous BOMs). The pull request after that tag set the BOM on `main`
to `0.10.0-dev` again and added `deploy/platform/previous/0.10.0-rc.1.yaml`, so `main` could not
be tagged until the next release commit dropped `-dev`: the release commit of `v0.10.0` sets the
release to `0.10.0` (checked on 2026-11-20 on that commit: `--release` prints `all pins match`, on
the BOM and on the eight previous BOMs). The pull request after that tag set the BOM on `main`
to `0.11.0-dev` and added `deploy/platform/previous/0.10.0.yaml`, so `main` could not be tagged
until the next release commit dropped `-dev`: the commit of the candidate `v0.10.1-rc.1` sets the
release to `0.10.1-rc.1` (checked on 2026-11-20 on that commit: `--release` prints `all pins match`,
on the BOM and on the nine previous BOMs). The pull request after that tag set the BOM on `main`
to `0.11.0-dev` again and added `deploy/platform/previous/0.10.1-rc.1.yaml`, so `main` could not be
tagged until the next release commit dropped `-dev`: the commit of the second candidate
`v0.10.1-rc.2` sets the release to `0.10.1-rc.2` (checked on 2026-11-20 on that commit: `--release`
prints `all pins match`, on the BOM and on the ten previous BOMs). The pull request after that tag
set the BOM on `main` to `0.11.0-dev` again and added `deploy/platform/previous/0.10.1-rc.2.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the release commit of
`v0.10.1` sets the release to `0.10.1` (checked on 2026-11-21 on that commit: `--release` prints
`all pins match`, on the BOM and on the eleven previous BOMs). The pull request after that tag
set the BOM on `main` to `0.11.0-dev` again and added `deploy/platform/previous/0.10.1.yaml`, so
`main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.10.2-rc.1` sets the release to `0.10.2-rc.1` (checked on 2026-11-21 on that commit: `--release`
prints `all pins match`, on the BOM and on the twelve previous BOMs). The pull request after that
tag set the BOM on `main` to `0.11.0-dev` again and added `deploy/platform/previous/0.10.2-rc.1.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the release commit of
`v0.10.2` sets the release to `0.10.2` (checked on 2026-11-21 on that commit: `--release` prints
`all pins match`, on the BOM and on the thirteen previous BOMs). The pull request after that tag
set the BOM on `main` to `0.11.0-dev` again and added `deploy/platform/previous/0.10.2.yaml`, so
`main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.11.0-rc.1` sets the release to `0.11.0-rc.1` (checked on 2026-11-21 on that commit: `--release`
prints `all pins match`, on the BOM and on the fourteen previous BOMs). The pull request after that
tag set the BOM on `main` to `0.11.0-dev` again and added `deploy/platform/previous/0.11.0-rc.1.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.11.0-rc.2` sets the release to `0.11.0-rc.2` (checked on 2026-11-22 on that commit: `--release`
prints `all pins match`, on the BOM and on the fifteen previous BOMs). The pull request after that
tag set the BOM on `main` to `0.11.0-dev` again and added `deploy/platform/previous/0.11.0-rc.2.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the release commit of
`v0.11.0` sets the release to `0.11.0` (checked on 2026-11-22 on that commit: `--release` prints
`all pins match`, on the BOM and on the sixteen previous BOMs). The pull request after that tag
set the BOM on `main` to `0.12.0-dev` and added `deploy/platform/previous/0.11.0.yaml`, so
`main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.11.1-rc.1` sets the release to `0.11.1-rc.1` (checked on 2026-11-23 on that commit: `--release`
prints `all pins match`, on the BOM and on the seventeen previous BOMs). The pull request after that
tag set the BOM on `main` to `0.12.0-dev` again and added `deploy/platform/previous/0.11.1-rc.1.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.11.1-rc.2` sets the release to `0.11.1-rc.2` (checked on 2026-11-24 on that commit: `--release`
prints `all pins match`, on the BOM and on the eighteen previous BOMs). The pull request after that
tag set the BOM on `main` to `0.12.0-dev` again and added `deploy/platform/previous/0.11.1-rc.2.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.11.1-rc.3` sets the release to `0.11.1-rc.3` (checked on 2026-11-24 on that commit: `--release`
prints `all pins match`, on the BOM and on the nineteen previous BOMs). The pull request after that
tag set the BOM on `main` to `0.12.0-dev` again and added `deploy/platform/previous/0.11.1-rc.3.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.11.1-rc.4` sets the release to `0.11.1-rc.4` (checked on 2026-11-25 on that commit: `--release`
prints `all pins match`, on the BOM and on the twenty previous BOMs). The pull request after that
tag set the BOM on `main` to `0.12.0-dev` again and added `deploy/platform/previous/0.11.1-rc.4.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.11.1-rc.5` sets the release to `0.11.1-rc.5` (checked on 2026-11-25 on that commit: `--release`
prints `all pins match`, on the BOM and on the twenty-one previous BOMs). The pull request after that
tag set the BOM on `main` to `0.12.0-dev` again and added `deploy/platform/previous/0.11.1-rc.5.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the release commit of
`v0.11.1` sets the release to `0.11.1` (checked on 2026-11-26 on that commit: `--release` prints
`all pins match`, on the BOM and on the twenty-two previous BOMs). The pull request after that tag
set the BOM on `main` to `0.12.0-dev` again and added `deploy/platform/previous/0.11.1.yaml`, so
`main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.12.0-rc.1` sets the release to `0.12.0-rc.1` (checked on 2026-11-26 on that commit: `--release`
prints `all pins match`, on the BOM and on the twenty-three previous BOMs). The pull request after that
tag set the BOM on `main` to `0.12.0-dev` again and added `deploy/platform/previous/0.12.0-rc.1.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.12.0-rc.2` sets the release to `0.12.0-rc.2` (checked on 2026-11-27 on that commit: `--release`
prints `all pins match`, on the BOM and on the twenty-four previous BOMs). The pull request after that
tag set the BOM on `main` to `0.12.0-dev` again and added `deploy/platform/previous/0.12.0-rc.2.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.12.0-rc.3` sets the release to `0.12.0-rc.3` (checked on 2026-11-29 on that commit: `--release`
prints `all pins match`, on the BOM and on the twenty-five previous BOMs). The pull request after that
tag set the BOM on `main` to `0.12.0-dev` again and added `deploy/platform/previous/0.12.0-rc.3.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the release commit of
`v0.12.0` sets the release to `0.12.0` (checked on 2026-11-29 on that commit: `--release` prints
`all pins match`, on the BOM and on the twenty-six previous BOMs). The pull request after that tag
set the BOM on `main` to `0.13.0-dev` and added `deploy/platform/previous/0.12.0.yaml`, so `main`
could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.13.0-rc.1` sets the release to `0.13.0-rc.1` (checked on 2026-11-30 on that commit: `--release`
prints `all pins match`, on the BOM and on the twenty-seven previous BOMs). The pull request after that
tag set the BOM on `main` to `0.13.0-dev` again and added `deploy/platform/previous/0.13.0-rc.1.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.13.0-rc.2` sets the release to `0.13.0-rc.2` (checked on 2026-12-02 on that commit: `--release`
prints `all pins match`, on the BOM and on the twenty-eight previous BOMs). The pull request after that
tag set the BOM on `main` to `0.13.0-dev` again and added `deploy/platform/previous/0.13.0-rc.2.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the release commit of
`v0.13.0` sets the release to `0.13.0` (checked on 2026-12-03 on that commit: `--release` prints
`all pins match`, on the BOM and on the twenty-nine previous BOMs). The pull request after that tag
set the BOM on `main` to `0.14.0-dev` and added `deploy/platform/previous/0.13.0.yaml`, so `main`
could not be tagged until the next release commit dropped `-dev`: the commit of the candidate
`v0.14.0-rc.1` sets the release to `0.14.0-rc.1` (checked on 2026-12-04 on that commit: `--release`
prints `all pins match`, on the BOM and on the thirty previous BOMs). The pull request after that
tag set the BOM on `main` to `0.14.0-dev` again and added `deploy/platform/previous/0.14.0-rc.1.yaml`,
so `main` could not be tagged until the next release commit dropped `-dev`: the release commit of
`v0.14.0` sets the release to `0.14.0` (checked on 2026-12-04 on that commit: `--release` prints
`all pins match`, on the BOM and on the thirty-one previous BOMs). The pull request after that tag
set the BOM on `main` to `0.15.0-dev` and added `deploy/platform/previous/0.14.0.yaml`, so `main`
could not be tagged until the next release commit dropped `-dev`. `release/v0.15` was cut from `main` at `7fe8bebd`
with that BOM, and the pull request after the cut set the BOM on `main` to `0.16.0-dev`. `release/v0.16` was cut
from `main` at `37d2f5ec` with that BOM, and `main` moved to `0.17.0-dev` after the release `v0.16.1`. `release/v0.17`
was cut from `main` at `f664a70b` with that BOM, and the pull request after the cut set the BOM on `main` to
`0.18.0-dev`, so `main` cannot be tagged until the next release commit drops `-dev`. The release branch `release/v0.14`, cut at
the tag `v0.14.0`, was set to `0.14.1-dev` with the same kept BOM (#702), so it could not be tagged
either: the commit of the candidate `v0.14.1-rc.1` sets its release to `0.14.1-rc.1` (checked on
2026-12-05 on that commit: `--release` prints `all pins match`, on the BOM and on the thirty-two
previous BOMs). The pull request after that tag set the branch back to `0.14.1-dev` and added
`deploy/platform/previous/0.14.1-rc.1.yaml`, so the branch could not be tagged until the next release commit
dropped `-dev`: the release commit of `v0.14.1` sets the release to `0.14.1` (checked on 2026-12-06 on that commit:
`--release` prints `all pins match`, on the BOM and on the thirty-three previous BOMs). The pull request after the
`v0.14.1` tag set the branch to `0.14.2-dev` and added `deploy/platform/previous/0.14.1.yaml`, so the branch could not
be tagged until the next release commit dropped `-dev`: the release commit of `v0.14.2` sets the release to `0.14.2`
(checked on 2026-12-07 on that commit: `--release` prints `all pins match`, on the BOM and on the thirty-four previous
BOMs). The pull request after the `v0.14.2` tag set the branch to `0.14.3-dev` and added
`deploy/platform/previous/0.14.2.yaml`, so the branch could not be tagged until the next release commit dropped
`-dev`: the release commit of `v0.14.3` sets the release to `0.14.3` (checked on 2026-12-07 on that commit:
`--release` prints `all pins match`, on the BOM and on the thirty-five previous BOMs). The pull request after the
`v0.14.3` tag set the branch to `0.14.4-dev` and added `deploy/platform/previous/0.14.3.yaml`, so the branch cannot be
tagged until the next release commit drops `-dev`. The release branch `release/v0.15`, cut from `main`, holds `main`'s
`0.15.0-dev`, so it could not be tagged either: the commit of the candidate `v0.15.0-rc.1` sets its release to
`0.15.0-rc.1` (`bom-verify.yml` compares it with `--release` on its pull request, and the thirty-six previous BOMs).
No pull request after that tag set the branch back to `0.15.0-dev`: the release pull request of the second candidate
`v0.15.0-rc.2` adds `deploy/platform/previous/0.15.0-rc.1.yaml` and sets the release to `0.15.0-rc.2` in one commit
(checked on 2026-12-11 on its head: `--release` prints `all pins match`, on the BOM and on the thirty-seven previous
BOMs), and the release pull request of `v0.15.0` in the same way adds `deploy/platform/previous/0.15.0-rc.2.yaml` and
sets the release to `0.15.0` (checked on 2026-12-11 on its head: `--release` prints `all pins match`, on the BOM and
on the thirty-eight previous BOMs). After the `v0.15.0` tag, `release/v0.15` keeps the tag's BOM under
`deploy/platform/previous/0.15.0.yaml` and moves to `0.15.1-dev` with no pin change. The `v0.15.1` release pull
request drops `-dev` and keeps all 39 previous BOMs. The pull request after the `v0.15.1` tag (#965) sets the branch
to `0.15.2-dev` and adds `deploy/platform/previous/0.15.1.yaml`, so the branch cannot be tagged until the next release
commit drops `-dev`. The release pull request of the candidate `v0.15.2-rc.1` sets it to `0.15.2-rc.1` with the pins
of the branch (`bom-verify.yml` compares it with `--release` on its pull request, and the forty previous
BOMs; on its commit, before the tag, `--release` prints `all pins match`), and its commit also replaces the release placeholder of the compiled catalog serial floor
(`internal/templateupdates/catalog_floor.go`) with the serial of the published, attestation-verified catalog v1:
`release_policy.py line` refuses a tag whose floor is still the placeholder. The release pull request of the candidate `v0.15.3-rc.1` sets the branch to `0.15.3-rc.1` with the same pins
(`bom-verify.yml` compares it with `--release` on its pull request, and the forty-two previous
BOMs; on its commit, before the tag, `--release` prints `all pins match`), and its commit also raises the compiled catalog serial floor
(`internal/templateupdates/catalog_floor.go`) from `20261215154507` to `20261216020216`, the serial of the current published,
attestation-verified catalog v1 (`python3 images/vm_catalog.py floor` on `main`):
`release_policy.py line` refuses a tag whose floor is still the placeholder. The release branch `release/v0.16`, cut from `main` at `37d2f5ec`, holds `main`'s `0.16.0-dev`, so it could not be tagged either: the commit of the candidate `v0.16.0-rc.1` sets its release to `0.16.0-rc.1` (`bom-verify.yml` compares it with `--release` on its pull request, and the forty-four previous BOMs). The release pull request of `v0.16.0` sets it to `0.16.0` in the same way (forty-five previous BOMs), and the pull request after that tag (#1100) sets the branch to `0.16.1-dev` and adds `deploy/platform/previous/0.16.0.yaml`. The release pull request of `v0.16.1` sets it to `0.16.1` in the same way (forty-six previous BOMs), and the pull request after that tag (#1165) sets the branch to `0.16.2-dev` and adds `deploy/platform/previous/0.16.1.yaml`, so the branch cannot be tagged until the next release commit drops `-dev`. The release branch `release/v0.17`, cut from `main` at `f664a70b`, held what `main` had at the cut, `0.17.0-dev`, so it could not be tagged either: the commit of the candidate `v0.17.0-rc.1` sets its release to `0.17.0-rc.1` (`bom-verify.yml` compares it with `--release` on its pull request, and the forty-seven previous BOMs), and the pull request after that tag (#1241) sets the branch back to `0.17.0-dev` and adds `deploy/platform/previous/0.17.0-rc.1.yaml`. The release pull request of `v0.17.0` sets it to `0.17.0` in the same way (forty-eight previous BOMs), and the pull request after that tag (#1253) sets the branch to `0.17.1-dev` and adds `deploy/platform/previous/0.17.0.yaml`. The release pull request of `v0.17.1` sets it to `0.17.1` in the same way (forty-nine previous BOMs), and the pull request after that tag (#1321) sets the branch to `0.17.2-dev` and adds `deploy/platform/previous/0.17.1.yaml`, so the branch cannot be tagged until the next release commit drops `-dev`. The gate does not compare the BOM's release with the tag
(below): a commit whose BOM has no `-dev` passes this part for any tag.

Not verified:

- The content behind a digest: OCI layers are not pulled and chart archives of
  `https://` repositories are not downloaded. Only the digest that the registry
  or the index states is compared.
- Signatures and provenance of third-party charts and images.
- That the BOM's `release` equals the tag. Only `-dev` is refused.
- That both workflows see the same answer. `docker.yml` and `helm.yml` run the
  gate separately on the same tag; a registry error that hits only one of them
  fails that one and not the other. A BOM that is `-dev`, `pending` or `0.0.0+`
  fails both. `helm.yml` still does not wait for the image builds.
- The chart index parser against anything but the layout Helm writes. It reads
  `index.yaml` by indentation, not with a YAML library.
- Whether a pinned version is still the wanted one. The check proves a pin is
  still served, not that it is current.

## The release procedure on a release branch

From `v0.14` on, every app tag of a minor (`vX.Y.0-rc.N`, `vX.Y.0`, `vX.Y.1`, ...) is on its release
branch `release/vX.Y`, and `main` holds the next minor at `X.(Y+1).0-dev`. The release branch is the
only source of app tags: `release_policy.py line` (the first step of the tag gate in `docker.yml` and
`helm.yml`) refuses a `v*` tag whose commit is not on `origin/release/vX.Y` of its version, whose
BOM `release:` is not the tag's version, whose `templateupdates.PortalVersion`
(`internal/templateupdates/version.go`) has another `X.Y.Z` core than the tag, or whose
`catalogSerialFloor` (`internal/templateupdates/catalog_floor.go`) still holds the release placeholder
(replace it with `python3 images/vm_catalog.py floor` — the release prep of the VM catalog), and nothing
is built or published. `PortalVersion` is what a VM catalog entry's `min_portal` is compared with; it is always the
next patch of its branch with `-dev` (`main`: `X.(Y+1).0-dev`), so a candidate and every build between
tags carry the core of the release they become. The tags `v0.14.0` and
older were cut from `main`; the sections below that say "cut from `main`" are their record. The
contributors' side (where a fix goes, who merges into a release branch): [CONTRIBUTING.md](../CONTRIBUTING.md#release-branches).
The steps below are the release chain: the owner runs them or names who does.

### The first release of a minor: the cut

A minor's release branch is cut at the release pull request of its first candidate `vX.Y.0-rc.1`,
from a commit of `main` whose push runs are green. The cut is the feature freeze of `X.Y`; `main` is
never frozen. (`release/v0.14` was the one exception: it was cut at the tag `v0.14.0`, which had
been made from `main`.)

1. **The older branch is in `main`.** `git log origin/main..origin/release/vA.B` prints nothing for
   the newest older branch; if not, [forward merge](#older-release-branches-and-the-forward-merge)
   first. A cut that lacks one of its commits turns the push run of `test.yml` of the new branch red
   (`release_policy.py older`, job `base-check`), and every tag of the new minor is refused until the
   older branch is merged into it.
2. **The cut.** The branch is made at the chosen commit of `main`:
   `git push origin <commit>:refs/heads/release/vX.Y`. Its first push runs build and scan every image
   (`dev-<short-sha>`) and run every test.
3. **`main` moves on.** In the same hour, one small pull request into `main` sets its BOM to
   `X.(Y+1).0-dev` (the release line and the regenerated goldens) and `PortalVersion` to `X.(Y+1).0-dev`. Until `main` has a commit of its
   own, `forward_merge.sh` stops ("main has no commit of its own since the cut").
4. **The release pull request of `vX.Y.0-rc.1`** is the first pull request into the new branch; then
   [before every tag](#before-every-tag-candidate-final-or-patch).

The older branch ends when the final `vX.Y.0` is tagged; between the cut and that final it takes only
an emergency fix the owner names, and that fix is merged forward into the new branch and into `main`.

### A patch, a later candidate or the final

No cut: the branch exists and its BOM says `X.Y.Z-dev` (set by the pull request after the previous
tag). A patch `vX.Y.Z` (`Z` from 1) is cut with a candidate (`v0.14.1`) or without one (`v0.14.2`);
the owner decides which. When there is a candidate (always for a minor's final `vX.Y.0`, and for
a patch when the owner chose one), the final is cut only from an unchanged candidate: the branch
since the candidate's tag holds nothing but the pull request after that tag, else a new candidate
is cut. A patch without a candidate goes straight to its release pull request.

### Before every tag: candidate, final or patch

1. **Forward merge** until `git log origin/main..origin/release/vX.Y` prints nothing, so that the
   release pull request does not list a fix twice ([Change log fragments](#change-log-fragments)).
   For a tag of this branch this is the procedure, not a gate: `release_policy.py line` asks only
   about older branches, and `forward-notice` only reports. The one exception to "before every
   release pull request": when `main` is red or the forward conflicts, the patch may still go out
   and the release report says so; the next minor cannot be tagged until the merge lands.
2. **The release pull request into `release/vX.Y`**: a candidate as in [Release
   candidates](#release-candidates); a final or a patch joins the fragments
   ([The release step](#the-release-step)), moves the stable pins and writes
   `docs/releases/vX.Y.Z.md` ([Release notes](#release-notes)). Its head gets the `--release` run of
   `bom-verify.yml`. An independent reviewer reviews it and someone other than its author merges it,
   with `security-gate`, `test-gate`, `docker-gate` and `release-base-check` green against the
   branch: the release commit `C`.
3. **The push runs of `C`** on the branch (`test.yml`, `docker.yml`, `security-scan.yml`) are green:
   `gh run list --branch release/vX.Y --commit C`.
4. **The 20-times run.** `gh workflow run test.yml --ref release/vX.Y` while `C` is the branch's head;
   nothing merges into the branch before it has started. It must be green on its first attempt or
   named by a triage verdict ([The nightly run](#the-nightly-run)); the tag's runs refuse otherwise.
5. **The lab round** on CI's `dev-<short-sha>` images of `C`, or on the candidate's published images:
   its scope is the owner's ([release readiness](release-readiness.md#minimum-gate-for-a-release)).
   The tag is pushed only if it passes.
6. **The tag gate, before the tag**, from a full checkout of `C` (`git switch --detach C`, with
   `origin/release/vX.Y` and the older branches fetched), as the tag's runs will run it:

   ```sh
   export GITHUB_REF_NAME=vX.Y.Z   # or vX.Y.Z-rc.N
   python3 .github/scripts/release_policy.py         # the flags: --latest, or --prerelease --latest=false
   python3 .github/scripts/release_policy.py line
   python3 .github/scripts/bom_verify.py --release
   for bom in deploy/platform/previous/*.yaml; do python3 .github/scripts/bom_verify.py --release --bom "$bom"; done
   GITHUB_REPOSITORY=mutex-solutions/proxcloud GH_TOKEN="$(gh auth token)" python3 .github/scripts/release_policy.py nightly
   ```

7. **The tag**: `git tag vX.Y.Z C && git push origin vX.Y.Z`. The tag's runs gate again, then publish
   the five images, the app chart and the GitHub Release; read the `docker` and `helm` runs and the
   Release before telling anyone to install. After a stable tag read the `publish-update` run too, and
   start it again if it is red: `docker` stays green without it. A tag is never moved or deleted.
8. **After the tag**, one pull request into the branch keeps the tag's BOM under `previous/` and sets
   the next `-dev` ([Previous BOMs](#previous-boms)), in the BOM and in `PortalVersion`
   (`X.Y.(Z+1)-dev`; after a candidate `vX.Y.Z-rc.N` it stays `X.Y.Z-dev`); then a forward merge brings
   the tag, its notes and that change to `main`, which keeps its own `PortalVersion` (`forward_merge.sh`
   does not resolve that line yet: take `main`'s value by hand).

### The forward merge in short

The details and the checks: [Older release branches and the forward
merge](#older-release-branches-and-the-forward-merge). When: the same day a fix lands on the branch,
before every release pull request (except when `main` is red or the forward conflicts: step 1
above), and after the pull request that follows each tag. Run `main`'s copy
of `.github/scripts/forward_merge.sh`, from a clean checkout of `origin/main`:

| Command | What it does |
|---|---|
| `forward_merge.sh release/vX.Y <number>` | Makes `forward/vX.Y-<number>` from `origin/main`, merges the branch, runs the tests and commits; stops on a real conflict, a fragment a release already lists, a failing test or a loose file. `<number>` names the attempt: a used one stops with the next free number |
| `... <number> --no-commit` | Stops before the commit with the merged tree staged, also when Git reports no conflict |
| `... <number> --continue` | Goes on after a stop, once the resolution is staged with `git add` |
| `... <number> --pr [--body=<file>]` | Also pushes the branch and opens the draft pull request into `main`; the file's text opens its body (what was resolved by hand and why) |
| `forward_merge.sh release/vX.Y --check <merge commit>` | Runs the checks alone on an existing merge commit (direction, no commit of the branch lacking, `main`'s release value kept, previous BOMs equal, no closing word): for a review |

The merge lands as a fast-forward push of the reviewed merge commit to `main`, after green checks on
its draft pull request and an independent review of `git show --remerge-diff`, never by the merge
button, which squashes. The script prints that command and never pushes to `main` itself.

### Intended controls and the current settings

The repository settings are the owner's and are not in this repository. Read on 2026-12-07:

| Control | Intended | Current setting |
|---|---|---|
| Merges into `main` | `security-gate`, `test-gate` and `docker-gate` required, through the merge queue ([The merge flow](#the-merge-flow)) | Ruleset `require-security-gate` requires `security-gate` alone; `protect-main` refuses deletion and force pushes; no merge queue |
| Merges into `release/**` | The four checks required, squash only | Ruleset `release-lines` requires `security-gate`, `test-gate`, `docker-gate` and `release-base-check`, and refuses deletion and force pushes. The repository allows squash merges only |
| Release tags (`v*` and the six chart prefixes) | Never moved or deleted | Ruleset `release-tags` refuses updates and deletion. Whether it already names `proxcloud-registry-v*`, the newest prefix, has to be checked [before that chart's first tag](../deploy/charts/proxcloud-registry/README.md#before-the-first-tag) |
| Who may create `release/**` and push a release tag | Restricted to named people: an open owner decision, to be taken before `release/v0.15` is cut | No rule restricted it on that date. The secret of the environment `release` needs the rule for `v*` ([Permissions and secrets](#permissions-and-secrets)); for the rest the guards are the tag gate above and that a tag never moves |
| The forward merge | A real merge commit on `main`, by a fast-forward push after green checks and a review | The push meets the rules of `main` above like any other; that the commit was reviewed and green is the procedure's, no setting checks it |

## Release candidates

A candidate `vX.Y.Z-rc.N` is a prerelease for a lab, not the stable release. Its first
use is the upgrade between BOMs, which takes only a release BOM as its target: a build of
`main` cannot drill it ([Upgrade drill builds](#upgrade-drill-builds)). What its commit
changes, and what it leaves:

| Item | At a candidate | Why |
|---|---|---|
| `release:` of the platform BOM | `X.Y.Z-rc.N` | A `-dev` BOM fails the release gate and is refused as an upgrade target. `-rc.N` is a release to both: `Validate` and `bom_verify.py` ask only whether the release ends in `-dev`, and a release takes no `pending` digest and no `0.0.0+` version |
| Renderer goldens | Regenerated (`-update`) | They carry the release label. The goldens of the previous BOMs do not change |
| App chart `version` and `appVersion`, `pc_versions.proxcloud`, `DEFAULT_VERSION` | Stay on the stable release | `test_chart_images_and_installer_pin_exact_same_stable_release` wants a pin whose policy is `--latest`. The workflows take the image tag, the chart version and the appVersion from the tag, not from these files |
| "Current stable release" in README, SECURITY and the guides | Unchanged | A candidate is not the stable release |
| `CHANGELOG.md` | `[Unreleased]` stays; a short `## [X.Y.Z-rc.N]` section is added, written from the fragments; the fragments stay | The final's release pull request joins the fragments into its section ([Change log fragments](#change-log-fragments)). `test_release_notes.py` wants a changelog section for every file under `docs/releases/` |
| `docs/releases/vX.Y.Z-rc.N.md` | Added, short | It is the body of the prerelease. Without it the body is the changelog section |

The tag publishes the five images as `vX.Y.Z-rc.N` and the app chart as `X.Y.Z-rc.N`, and
creates the GitHub Release with `--prerelease --latest=false`
(`GITHUB_REF_NAME=vX.Y.Z-rc.N python3 .github/scripts/release_policy.py` prints the flags).

After the tag, the pull request that sets the BOM of the release branch back to `-dev` (up to
`v0.14.0`: of `main`) keeps the candidate's BOM as a previous BOM, exactly as after a release
([Previous BOMs](#previous-boms), with `X.Y.Z-rc.N` as the name). A platform that a lab
moved to the candidate's BOM is applied by later builds only while they carry that file;
from it to the BOM of the release is one more upgrade run. `Previous` takes any name
whose BOM validates as a release, and `TestEveryReleaseHasItsPreviousBOM` reads
`## [X.Y.Z-rc.N]` sections too, so the pull request fails its tests without the file.

`v0.9.0-rc.1` is the first candidate cut this way (`v0.4.0-rc.1` and `v0.7.0-rc.1` had no
platform BOM gate, no previous BOM and no release notes file). Its tag is on the commit
`eee7b3dc`; the `docker` and `helm` runs of the tag succeeded and the GitHub Release is a
prerelease, with `v0.8.2` still the latest (read on 2026-11-19). The pull request after
it added `deploy/platform/previous/0.9.0-rc.1.yaml` ([Previous BOMs](#previous-boms)).
A lab moved a platform from the BOM `0.8.0` to that of the candidate with its published
images on 2026-11-19 ([managed-services.md](managed-services.md#upgrade-between-boms)).

`v0.9.0-rc.2` is the second: the same pins, the `release` line alone differs, and its
commit holds the three fixes for what that lab round found. Neither chart of the product
changed since its tag (`git diff proxmox-kamaji-cluster-v0.1.14 -- deploy/charts/proxmox-kamaji-cluster`
and `git diff proxcloud-platform-v0.1.3 -- deploy/charts/proxcloud-platform` print nothing),
so the BOM needs no new chart version. Its tag is on the commit `8906fa93`; the `docker`
and `helm` runs of the tag succeeded and the GitHub Release is a prerelease, with `v0.8.2`
still the latest (read on 2026-11-19). The pull request after it added
`deploy/platform/previous/0.9.0-rc.2.yaml`. A lab installed a platform from the published
images of `v0.9.0-rc.2` on 2026-11-19, in bridge mode, and removed one
([managed-services.md](managed-services.md#not-verified-on-a-lab-yet)).

`v0.9.0` is the release the two candidates were cut for: the same pins once more, and its
BOM differs from that of `0.9.0-rc.2` in the `release` line alone. Neither chart of the
product changed since its tag (the two `git diff` commands above print nothing on the
release commit). The app chart, the installer pin and `DEFAULT_VERSION` move with it, as
at every stable release. Its tag is on the commit `ed82439a`; the `docker` run of the tag
succeeded, the `helm` run failed once at `helm push` on a registry error and succeeded on
a rerun of the failed job, and the GitHub Release is the latest (read on 2026-11-19). The
pull request after it added `deploy/platform/previous/0.9.0.yaml` and set the BOM on
`main` to `0.10.0-dev`.

`v0.9.1` is a patch on top of it, cut from `main`: its release commit takes the BOM from
`0.10.0-dev` to `0.9.1`, with the pins of `0.9.0` and the `release` line alone different.
Neither chart of the product changed since its tag (the two `git diff` commands above
print nothing on the release commit), so the BOM needs no new chart version. The app chart
did change (the CloudNativePG image name) and is published as `0.9.1` by the release tag,
as at every stable release. Its tag is on the commit `5ceca5e0`; the `docker` and `helm`
runs of the tag succeeded on the first attempt, and the GitHub Release is the latest (read
on 2026-11-19). The pull request after it added `deploy/platform/previous/0.9.1.yaml` and
set the BOM on `main` back to `0.10.0-dev`.

`v0.10.0-rc.1` is the first candidate of `v0.10.0`, cut from `main`: its commit takes the BOM
from `0.10.0-dev` to `0.10.0-rc.1`, with the pins `main` had (cluster chart 0.1.15, database
chart 0.5.2, platform chart 0.1.3). No chart of the product changed since its tag
(`git diff proxmox-kamaji-cluster-v0.1.15 -- deploy/charts/proxmox-kamaji-cluster`,
`git diff database-cluster-v0.5.2 -- deploy/charts/database-cluster` and
`git diff proxcloud-platform-v0.1.3 -- deploy/charts/proxcloud-platform` print nothing on its
commit), so the BOM needs no new chart version. The BOM names the k3s, the Kubernetes version
and the node image of `0.9.1`: no upgrade to it replaces the seed's k3s or a machine of the
platform cluster. The app chart, the installer pin and `DEFAULT_VERSION` stay on `v0.9.1`. Its
tag is on the commit `12492cb2`; the `docker` and `helm` runs of the tag succeeded on the first
attempt, and the GitHub Release is a prerelease, with `v0.9.1` still the latest (read on
2026-11-20). The pull request after it added `deploy/platform/previous/0.10.0-rc.1.yaml` and set
the BOM on `main` back to `0.10.0-dev`. The lab round of 2026-11-20 ran on its published images
([managed-services.md](managed-services.md#upgrade-between-boms)).

`v0.10.0` is the release that candidate prepared, cut from `main`: its release commit takes the
BOM from `0.10.0-dev` to `0.10.0`, with the pins of `0.10.0-rc.1` and the `release` line alone
different. No chart of the product changed since its tag (the three `git diff` commands above
print nothing on the release commit), so the BOM needs no new chart version. The BOM still names
k3s `v1.35.10+k3s1` (no newer patch of 1.35 existed on 2026-11-20), Kubernetes 1.35.10 and the
node image of `0.9.1`: no upgrade to it replaces the seed's k3s or a machine of the platform
cluster. The app chart, the installer pin and `DEFAULT_VERSION` move to `0.10.0` / `v0.10.0`. The
code differs from the candidate's in one change, the fixes for what the lab round found (the
`seed-backup` row, the withdraw warning, the audit row of a Delete that deleted nothing), which
has not run on a lab. Its tag is on the commit `8797f8ac`; the `docker` and `helm` runs of the tag
succeeded on the first attempt, and the GitHub Release is the latest (read on 2026-11-20). The
pull request after it added `deploy/platform/previous/0.10.0.yaml` and set the BOM on `main` to
`0.11.0-dev`.

`v0.10.1-rc.1` is the first candidate of `v0.10.1`, cut from `main` as the patch `v0.9.1` was: its
commit takes the BOM from `0.11.0-dev` to `0.10.1-rc.1`, with the pins `main` had. It is the first
release BOM that names another k3s and another Kubernetes than the ones before it: k3s
`v1.36.6+k3s1`, Kubernetes 1.36.6 and its node image, one minor up from every previous BOM, so
every upgrade to it replaces the seed's k3s and every machine of the platform cluster, in two
parts ([managed-services.md](managed-services.md#upgrade-to-kubernetes-1366)). No chart of the
product changed since its tag (the three `git diff` commands above print nothing on its commit),
so the BOM needs no new chart version, and no third-party chart or provider moves: cert-manager
v1.20.2 and Cilium 1.18.16 are then outside the Kubernetes versions their own documents list,
accepted as "to be proven by the lab drill" (cert-manager moves to v1.21.3, which lists 1.36, in the
BOM after 0.10.1). The app chart, the installer pin and
`DEFAULT_VERSION` stay on `v0.10.0`, and the installer's k3s and Kubernetes pins stay at 1.35.10.
Its tag is on the commit `dd14e17c`; the `docker` and `helm` runs of the tag succeeded on the first
attempt, and the GitHub Release is a prerelease while the latest stays `v0.10.0` (read on
2026-11-20). The pull request after it added `deploy/platform/previous/0.10.1-rc.1.yaml` and set
the BOM on `main` back to `0.11.0-dev`, with the pins of the candidate. Its drill ran on one lab
on 2026-11-20: part "seed" to the end, with a tenant cluster and a database serving, and part
"platform" as far as the control plane's unit, where it stopped (the old control plane machine's
Node object stayed; [managed-services.md](managed-services.md#upgrade-to-kubernetes-1366)).

`v0.10.1-rc.2` is the second candidate of `v0.10.1`, cut from `main` after the corrections of that
drill and after the tag `proxmox-kamaji-cluster-v0.1.16` had published the corrected cluster chart
(`sha256:2a58fa81b5a96fd7b23c76b06418af5a477586f151ec8e9eab1bad1536e6f000`, read from the registry manifest and by
`helm pull`). Its commit takes the BOM from `0.11.0-dev` to `0.10.1-rc.2` and pins that chart for
`pc-platform` and for `tenantCharts.kubernetes`; `pc-platform` lists 0.1.13, 0.1.14 and 0.1.15 in
`upgradeFrom`, so every previous BOM reaches it. Nothing else of the BOM moves, and the three
`git diff` commands, against `proxmox-kamaji-cluster-v0.1.16`, `database-cluster-v0.5.2` and
`proxcloud-platform-v0.1.3`, print nothing on its commit. Its Kubernetes pins are those of
`0.10.1-rc.1`, so an installation whose machines are being replaced toward `0.10.1-rc.1` goes on
under it with a Retry (`Upgrade.Carried`). The app chart, the installer pin and `DEFAULT_VERSION`
stay on `v0.10.0`. Its tag is on the commit `ef44cdaf`; the `docker` and `helm` runs of the tag
succeeded on the first attempt, and the GitHub Release is a prerelease while the latest stays
`v0.10.0` (read on 2026-11-21). The pull request after it added
`deploy/platform/previous/0.10.1-rc.2.yaml` and set the BOM on `main` back to `0.11.0-dev`, with
the pins of the candidate. Its drill ran on the same lab on 2026-11-20 and 21, on its published
images: one Retry took the platform the first drill had left on, and the units `system`, `kamaji`
and `dbaas` were replaced ([managed-services.md](managed-services.md#upgrade-to-kubernetes-1366)).

`v0.10.1` is the release those two candidates prepared, cut from `main`: its release commit takes
the BOM from `0.11.0-dev` to `0.10.1`, with the pins of `0.10.1-rc.2` and the `release` line alone
different. No chart of the product changed since its tag (`git diff` against
`proxmox-kamaji-cluster-v0.1.16`, `database-cluster-v0.5.2` and `proxcloud-platform-v0.1.3` prints
nothing on the release commit), so the BOM needs no new chart version. It names k3s
`v1.36.6+k3s1`, Kubernetes 1.36.6 and its node image, cluster chart 0.1.16 and the third-party
charts of `0.10.0`: cert-manager v1.20.2 and Cilium 1.18.16 run outside the Kubernetes versions
their own documents list, with no fault seen in the two drills. The app chart, the installer pin and
`DEFAULT_VERSION` move to `0.10.1` / `v0.10.1`; the installer's k3s and Kubernetes pins stay at
1.35.10. The code differs from that of `v0.10.1-rc.2` in one change, the fixes for what the second
drill found (the wait for the tenants between two units, the item and audit entry of a deleted
Node, the ACL rows of a released token, the reason of a database that waits for room), which has
not run on a lab. Its tag is on the commit `7cb4bee0`; the `docker` and `helm` runs of the tag
succeeded on the first attempt, and the GitHub Release is the latest (read on 2026-11-21). The
pull request after it added `deploy/platform/previous/0.10.1.yaml` and set the BOM on `main` back
to `0.11.0-dev`, with the pins of the release.

`v0.10.2-rc.1` is the first candidate of `v0.10.2`, cut from `main` as the patch `v0.9.1` was: its
commit takes the BOM from `0.11.0-dev` to `0.10.2-rc.1`, with the pins `main` had. They are those of
`0.10.1` but cert-manager, v1.21.3 on the seed and on the platform cluster with `upgradeFrom:
["v1.20.2"]`, the digest the `charts-mirror-v2` run pushed
([managed-services.md](managed-services.md#what-this-release-moves-and-what-it-refuses)). It is the
first release BOM that moves a third-party chart, in an upgrade that replaces no machine and
writes nothing on Proxmox, and the first that carries no unfinished replacement of the machines
(the move from 0.10.0 also has machines rows, so the pair gate refuses cert-manager's). No chart of
the product changed since its tag (the three `git diff` commands above print nothing on its
commit), so the BOM needs no new chart version. The installer's `cert_manager_chart` is v1.21.3 on
its commit too (stage 40 moves at `make upgrade`, stage 50 at the next `make install`; no drill
covers that path). The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on
`v0.10.1`, and the installer's k3s and Kubernetes pins stay at 1.35.10. Its tag is on the commit
`e0eb3b78`; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub
Release is a prerelease, with `v0.10.1` still the latest (read on 2026-11-21). The pull request
after it added `deploy/platform/previous/0.10.2-rc.1.yaml` and set the BOM on `main` back to
`0.11.0-dev`, with the pins of the candidate. Its drill ran on the same lab on 2026-11-21, on its
published images: the move of a platform from the BOM `0.10.1`, one run of 3 minutes 8 seconds with
no Certificate issued again and no webhook refusal, and a new and a renewed Certificate on 1.36
afterwards ([managed-services.md](managed-services.md#a-cert-manager-move)). The installer path and
the moves from `0.10.1-rc.1` and `0.10.1-rc.2` were not drilled.

`v0.10.2` is the release that candidate prepared, cut from `main`: its release commit takes the BOM
from `0.11.0-dev` to `0.10.2`, with the pins of `0.10.2-rc.1` and the `release` line alone different.
No chart of the product changed since its tag (`git diff` against `proxmox-kamaji-cluster-v0.1.16`,
`database-cluster-v0.5.2` and `proxcloud-platform-v0.1.3` prints nothing on the release commit), so
the BOM needs no new chart version. The app chart, the installer's ProxCloud pin and
`DEFAULT_VERSION` move to `0.10.2` / `v0.10.2`; the installer's `cert_manager_chart` stays at
v1.21.3, and its k3s and Kubernetes pins at 1.35.10. The code is that of `v0.10.2-rc.1` with the
texts the drill asked for: the plan's impact text of a cert-manager row gives the drill's figures in
place of "not measured". Its tag is on the commit `4d83e6be`; the `docker` and `helm` runs of the
tag succeeded on the first attempt, and the GitHub Release is the latest (read on 2026-11-21). The
pull request after it added `deploy/platform/previous/0.10.2.yaml` and set the BOM on `main` back
to `0.11.0-dev`, with the pins of the release.

`v0.11.0-rc.1` is the first candidate of `v0.11.0`, cut from `main`: its commit takes the BOM from
`0.11.0-dev` to `0.11.0-rc.1`, with the pins `main` had. They are those of `0.10.2` but
`tenantCharts.kubernetes`, the cluster chart `proxmox-kamaji-cluster` 0.1.17 (digest
`sha256:dfdccf67de36238f4ae7e7914035f99f394fb6f45ed80540d6e1a2bf5076e914`, published from the tag
`proxmox-kamaji-cluster-v0.1.17`) for new tenant clusters; the platform cluster stays on 0.1.16. No chart of the
product changed since its tag (`git diff` against `proxmox-kamaji-cluster-v0.1.17`, `database-cluster-v0.5.2` and
`proxcloud-platform-v0.1.3` prints nothing on its commit), so the BOM needs no new chart version. It carries the load
balancer pair, the gateway's cluster state, the load balancer controller and the Compose gateway listener (#415 to
#418). The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.10.2`. Its tag is on the
commit `8164d6ee`; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is a
prerelease, with `v0.10.2` still the latest (read on 2026-11-21). The pull request after it added
`deploy/platform/previous/0.11.0-rc.1.yaml` and set the BOM on `main` back to `0.11.0-dev`, with the pins of the
candidate. Its drill ran on one lab on 2026-11-21, in full once the lab had a public test range: the pair, 15
failovers under their targets (0.7 to 3.5 s), a cluster's controller, the billing rows and the clean-up passed, and
two faults block a release. Replace appliances left the address refusing connections for 458 s while the row read
`ACTIVE`, or `DEGRADED` while the second appliance was built, and a stopped master appliance was started again by
the services sync in 1 of 6 tries.

`v0.11.0-rc.2` is the second candidate of `v0.11.0`, cut from `main` after the corrections of that drill (#424, the
appliance apply; #425, the services sync, the cluster lock, the converge rate and the gateway's audit trail). Its
commit takes the BOM from `0.11.0-dev` to `0.11.0-rc.2`, with the pins of `0.11.0-rc.1` and the `release` line alone
different. No chart of the product changed since its tag (`git diff` against `proxmox-kamaji-cluster-v0.1.17`,
`database-cluster-v0.5.2` and `proxcloud-platform-v0.1.3` prints nothing on its commit), so the BOM needs no new
chart version. The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.10.2`. Its tag is on
the commit `82759e1a`; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release
is a prerelease, with `v0.10.2` still the latest (read on 2026-11-22). The pull request after it added
`deploy/platform/previous/0.11.0-rc.2.yaml` and set the BOM on `main` back to `0.11.0-dev`, with the pins of the
candidate. Its drill ran on the same lab on 2026-11-22, on its published images, and a read-only audit followed: the
portal upgrade from `v0.11.0-rc.1` (27.6 s) and the platform run to `0.11.0-rc.2` (one record-only row, 8.5 s, no VM
restarted); balancers that served not pushed by the upgrade; Replace appliances under load three times with one
switch of 0.7 to 0.8 s each; a stopped master started by the next sync three times of three; and a cluster's
controller following a Service's ports with no request lost on the other listener. It also found what the release
lists as known issues: requests lost for seconds when a worker is added or removed and, for a policy `Local`
Service, at each reload; a change cut by an API stop live only after 190 to 209 s; a paused VM that still leaves its
project's inventory unproved; and a Service's address written before the pair serves it.

`v0.11.0` is the release those candidates prepared, cut from `main`: its release commit takes the BOM from
`0.11.0-dev` to `0.11.0`, with the pins of `0.11.0-rc.2` and the `release` line alone different. No chart of the
product changed since its tag (`git diff` against `proxmox-kamaji-cluster-v0.1.17`, `database-cluster-v0.5.2` and
`proxcloud-platform-v0.1.3` prints nothing on the release commit), so the BOM needs no new chart version. The app
chart, the installer's ProxCloud pin and `DEFAULT_VERSION` move to `0.11.0` / `v0.11.0`; the installer's k3s and
Kubernetes pins stay at 1.35.10. The code is that of `v0.11.0-rc.2`; the release adds the texts its drill asked
for. Its tag is on the commit `a20575cb`; the `docker` and `helm` runs of the tag succeeded on the first attempt, and
the GitHub Release is the latest (read on 2026-11-22). The pull request after it added
`deploy/platform/previous/0.11.0.yaml` and set the BOM on `main` to `0.12.0-dev`, with the pins of the release.

`v0.11.1-rc.1` is the first candidate of `v0.11.1`, "complete layer 4", cut from `main` as the patches before it
were: its commit takes the BOM from `0.12.0-dev` to `0.11.1-rc.1`, with the pins `main` had. They are those of
`0.11.0` but `tenantCharts.kubernetes`, cluster chart `proxmox-kamaji-cluster` 0.1.19 (#442; the tag
`proxmox-kamaji-cluster-v0.1.19` published it from the commit of #439). No chart of the product differs from its
newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.19`, `database-cluster-v0.5.2`,
`proxcloud-platform-v0.1.3` and `proxcloud-sandbox-v0.1.0` prints nothing on its commit), so the BOM needs no new
chart version. The code holds the layer 4 work (#430, #431, #433, #434), its Kubernetes side (#435, #438 to #442)
and the sandbox platform work of `v0.12.0` (#422, #423, #432, #436), which stays switched off: no component of the
sandbox feature is in the BOM (`TestSandboxIsDark`), and the chart `proxcloud-sandbox` 0.1.0 is pinned by nothing.
The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.11.0`. Its tag is on the commit
`e799d655`; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is a
prerelease, with `v0.11.0` still the latest (read on 2026-11-23). The pull request after it added
`deploy/platform/previous/0.11.1-rc.1.yaml` and set the BOM on `main` back to `0.12.0-dev`, with the pins of the
candidate. Nothing of it
had run on a lab when it was tagged: only a spike of the method had, by hand, before the code (2026-11-22). Its
drill ran on one lab on 2026-11-23, in parts: the upgrade from `v0.11.0` (portal, platform, an existing cluster and
its update) and TLS on a single balancer. The upgrade did what its notes said. The drill found one defect that
must not reach the release (a pair with a UDP listener did not know which appliance holds its address) and smaller
ones.

`v0.11.1-rc.2` is the second candidate of `v0.11.1`, cut from `main` the same way: its commit takes the BOM from
`0.12.0-dev` to `0.11.1-rc.2`, with the pins `main` had, which are those of `0.11.1-rc.1`. It exists because of
that drill: it holds the three fixes merged since the first candidate (#446, a lone appliance of a pair serves, and
a project sees which public addresses its quota counts; #447, the read of which appliance of a pair with a UDP
listener holds the address, with the smaller findings of the same part; #448, a damaged certificate file is
noticed and healed, and a push writes only the certificate files that differ), and one change of the repository's
own tests, which now pull each published chart once (#449; no product code). No chart of the product differs
from its newest tag (the same four `git diff` commands print nothing on its commit), so the BOM needs no new chart
version, and no component of the sandbox feature is in the BOM (`TestSandboxIsDark`). The app chart, the
installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.11.0`. For a pair that ran under `v0.11.1-rc.1` the
portal's upgrade is one more push of keepalived's files, with one keepalived reload per appliance, the standby
first; HAProxy's config is the same to the byte. Nothing of the three fixes has run on a lab: what the notes of
this candidate call verified ran on `v0.11.1-rc.1`, and they say so. Its tag is on the commit `da92b501`; the
`docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is a prerelease, with
`v0.11.0` still the latest (read on 2026-11-24). The pull request after it added
`deploy/platform/previous/0.11.1-rc.2.yaml` and set the BOM on `main` back to `0.12.0-dev`, with the pins of the
candidate. Its drill ran on the same lab on 2026-11-23 and 2026-11-24, every part of its plan: the upgrade from
`v0.11.1-rc.1` (portal and platform, one record-only row), Kubernetes on the moved cluster and on a new one, and a
tenant's own pair with UDP, TLS and faults. The upgrade did what its notes said, the three fixes held, and no
regression against `v0.11.0` was found. It found three defects that should not reach the release (a change waited
while the image's package manager ran on an appliance; a changed connection limit of a UDP listener did not reach
the kernel; an address annotated to be kept and deleted within a second was given back) and smaller ones.

`v0.11.1-rc.3` is the third candidate of `v0.11.1`, cut from `main` the same way: its commit takes the BOM from
`0.12.0-dev` to `0.11.1-rc.3`, with the pins `main` had, which are those of `0.11.1-rc.1` and `0.11.1-rc.2`. It
holds the three fixes merged since the second candidate: #452 (the controller names the Services that are being
deleted, so an annotation set just before a delete counts; no Warning for a credential rotation; the pass that
takes an address writes its `FLOATING_IP` row), #453 (an appliance takes a change while the image's package
manager runs, a pair that serves is never `DOWN`, the platform's own retries, the health read after a failover,
one log line per push, sshd masked, a certificate file made with mode 0600) and #454 (a changed UDP connection
limit reaches the kernel, quicker UDP changes, a replace that waits for UDP members, the UDP unit tied to
`nftables.service`). No chart of the product differs from its newest tag (the same four `git diff` commands print
nothing on its commit), so the BOM needs no new chart version, and no component of the sandbox feature is in the
BOM (`TestSandboxIsDark`). The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.11.0`.
For a balancer that ran under `v0.11.1-rc.2` the portal's upgrade pushes one thing: a pair with a UDP listener
gets `lvs.conf` and a drop-in of its UDP unit, with one reload of that unit per appliance, the standby first;
every other balancer gets nothing. Its notes put one thing before the steps: a cluster balancer's addresses that
have no `FLOATING_IP` row get one at the first pass after the upgrade, billed from the allocation's time. Nothing
of the three fixes has run on a lab: what the notes of this candidate call verified ran on `v0.11.1-rc.1` or on
`v0.11.1-rc.2`, and they say on which. Its tag is on the commit `f8d30482`; the `docker` and `helm` runs of the
tag succeeded on the first attempt, and the GitHub Release is a prerelease, with `v0.11.0` still the latest (read
on 2026-11-24). The pull request after it added `deploy/platform/previous/0.11.1-rc.3.yaml` and set the BOM on
`main` back to `0.12.0-dev`, with the pins of the candidate. Its drill ran on the same lab on 2026-11-24, every
part of its plan: the upgrade from `v0.11.1-rc.2` (portal and platform, one record-only row), the three fixes, and
the clean-up. The upgrade did what its notes said, the three fixes held, and no regression against `v0.11.0` or
`v0.11.1-rc.2` was found. It found one defect that should not reach the release (a UDP client that was already
sending from one source port when the listener for its port was added got no answer while it kept sending: 0 of
2584 datagrams in 8 minutes) and smaller ones.

`v0.11.1-rc.4` is the fourth candidate of `v0.11.1`, cut from `main` the same way: its commit takes the BOM from
`0.12.0-dev` to `0.11.1-rc.4`, with the pins `main` had, which are those of `0.11.1-rc.1`, `0.11.1-rc.2` and
`0.11.1-rc.3`. It holds the one pull request merged since the third candidate, #473: the nftables table of an
appliance's UDP service gains the chain `lb-input`, which drops a first UDP datagram that IPVS did not take before
its connection entry is made, so that a client that sends before its listener exists is answered once the listener
is served; and the health read takes back the pass's marks "its VM is stopped; starting it" and "it does not
answer" from an appliance that serves again. No chart of the product differs from its newest tag (the same four
`git diff` commands print nothing on its commit), so the BOM needs no new chart version, and no component of the
sandbox feature is in the BOM (`TestSandboxIsDark`). The app chart, the installer's ProxCloud pin and
`DEFAULT_VERSION` stay on `v0.11.0`. For a balancer that ran under `v0.11.1-rc.3` the portal's upgrade pushes one
thing: a pair with a UDP listener gets `lvs.nft`, with one reload of its UDP unit per appliance, the standby first;
every other balancer gets nothing. Its notes name one change on the wire: a UDP datagram for a port without a
listener gets no ICMP "port unreachable" any more. Nothing of #473 has run on a lab: what the notes of this
candidate call verified ran on `v0.11.1-rc.1`, on `v0.11.1-rc.2` or on `v0.11.1-rc.3`, and they say on which. Its
tag is on the commit `a017132e`; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the
GitHub Release is a prerelease, with `v0.11.0` still the latest (read on 2026-11-25). The pull request after it
added `deploy/platform/previous/0.11.1-rc.4.yaml` and set the BOM on `main` back to `0.12.0-dev`, with the pins of
the candidate. Its drill ran on the same lab on 2026-11-24 (UTC), every part of its plan: the upgrade from
`v0.11.1-rc.3` (portal and platform, one record-only row), the two fixes, and the clean-up. The upgrade did what its
notes said, the fixes held in every case it tried, and it found no defect. One case was tried once: a restart of
`nftables.service` on the appliance that holds the address, where three one-socket UDP flows lost 1.6 s and were
answered again. The notes of the candidate had said that such a client is answered once the members are back. CI on
the release pull request of `v0.11.1` then failed that step of the real-guest test about one run in twenty: under
`v0.11.1-rc.4` a client that keeps sending through a stop and start of the UDP service can stay unanswered for as
long as it sends (in real guests, per restart of `nftables.service`, about 1 client in 8 at 5 datagrams a second and
3 in 4 at 50).

`v0.11.1-rc.5` is the fifth candidate of `v0.11.1`, cut from `main` the same way: its commit takes the BOM from
`0.12.0-dev` to `0.11.1-rc.5`, with the pins `main` had, which are those of `0.11.1-rc.1`, `0.11.1-rc.2`,
`0.11.1-rc.3` and `0.11.1-rc.4`. It holds the one pull request merged since the fourth candidate, #477: the script
of an appliance's UDP service empties the kernel's connection table at a start that found no nftables table, so that
a client that sent while the service stopped and started is answered again. One more pull request merged since,
#479, changes a unit test and nothing in the product. No chart of the product differs from its newest tag (the same
four `git diff` commands print nothing on its commit), so the BOM needs no new chart version, and no component of
the sandbox feature is in the BOM (`TestSandboxIsDark`). The app chart, the installer's ProxCloud pin and
`DEFAULT_VERSION` stay on `v0.11.0`. For a balancer that ran under `v0.11.1-rc.4` the portal's upgrade pushes one
thing: a pair with a UDP listener gets `/usr/local/sbin/proxcloud-lvs-net`, with one reload of its UDP unit per
appliance, the standby first; every other balancer gets nothing. That reload finds the table and empties nothing, so
a client that is unanswered before the upgrade stays so until it is silent for more than 30 s or sends from another
source port. Nothing of #477 had run on a lab when it was tagged: what the notes of this candidate call verified ran on `v0.11.1-rc.1`,
on `v0.11.1-rc.2`, on `v0.11.1-rc.3` or on `v0.11.1-rc.4`, and they say on which, with the correction above. Its
tag is on the commit `a7e3c8df`; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the
GitHub Release is a prerelease, with `v0.11.0` still the latest (read on 2026-11-25). The pull request after it
added `deploy/platform/previous/0.11.1-rc.5.yaml` and set the BOM on `main` back to `0.12.0-dev`, with the pins of
the candidate. Its drill ran on the same lab on 2026-11-25 (UTC), on its published images, on the pair and the
appliances of one vCPU that had run a control under `v0.11.1-rc.4` the same day, and a read-only audit followed
that counted again from the raw client logs. The upgrade from `v0.11.1-rc.4` (32 s; twelve one-socket UDP clients
at 5, 50 and 500 datagrams a second and a TCP loop: 1,461,283 datagrams and 6,590 requests across it and the ten
minutes after, none unanswered) gave each appliance the script alone and one reload of its UDP unit, the standby
first by 15 s, with the unit's process kept, at the services sync after those minutes (in the minute of that push
1 of 133,169 datagrams went unanswered, cause not found); the platform run to `0.11.1-rc.5` was one record-only
row (8.5 s).
Looped on the appliance that holds the address, with the clients sending throughout: the last UDP listener removed
and added again 40 times, the unit's keepalived killed 60 times, `nftables.service` restarted 40 times and
`proxcloud-lvs.service` 20 times, and a first listener added 30 times: no client was left unanswered (0 of 1,920
and 0 of 360), where the control under `v0.11.1-rc.4` had left one in 4 of 20, 10 of 52 and 8 of 40 of the first
three. What that lab can tell apart: at 500 datagrams a second the two candidates differ (27 of 448 clients caught
under `v0.11.1-rc.4`); at 5 and 50 a second `v0.11.1-rc.4` is nearly clean there too (1 and 2 of 688), so those
rates rest on the real-guest runs. The audit found no defect and no new known issue, and its verdict was that the
candidate can become `v0.11.1` unchanged.

`v0.11.1` is the release those five candidates prepared, cut from `main`: its release commit takes the BOM from
`0.12.0-dev` to `0.11.1`, with the pins of `0.11.1-rc.5` and the `release` line alone different. Between the tag
`v0.11.1-rc.5` and `main` before that commit no product file changed: `git diff v0.11.1-rc.5..origin/main -- .
':!deploy/platform/previous' ':!internal/platformlife/testdata/previous' ':!docs' ':!CHANGELOG.md'` shows the
BOM's release line set back to `0.12.0-dev`, the two goldens that carry it, and the three test files that name
the kept BOM of `0.11.1-rc.5`, all of the pull request after the candidate's tag. The release commit adds the
version lines a final moves and nothing of the product. No chart of the product differs from its newest tag
(`git diff` against `proxmox-kamaji-cluster-v0.1.19`, `database-cluster-v0.5.2`, `proxcloud-platform-v0.1.3` and
`proxcloud-sandbox-v0.1.0` prints nothing on the release commit), so the BOM needs no new chart version, and no
component of the sandbox feature is in it (`TestSandboxIsDark`). The app chart, the installer's ProxCloud pin and
`DEFAULT_VERSION` move to `0.11.1` / `v0.11.1`; the installer's k3s and Kubernetes pins stay at 1.35.10. The
release adds the texts the five drills asked for. A first release pull request, written after the fourth
candidate, was withdrawn when its tests found the defect that `v0.11.1-rc.5` fixes. Its tag is on the commit
`9968956a`; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is the
latest (read on 2026-11-26). The pull request after it added `deploy/platform/previous/0.11.1.yaml` and set the BOM
on `main` back to `0.12.0-dev`, with the pins of the release.

`v0.12.0-rc.1` is the first candidate of `v0.12.0`, "sandboxes on the managed platform", cut from `main` as the
candidates before it were: its commit takes the BOM from `0.12.0-dev` to `0.12.0-rc.1`, with the pins `main` had.
They are those of `0.11.1` but two (#483): the platform's own cluster chart, `proxmox-kamaji-cluster` 0.1.19 where
it was 0.1.16, and the component `sandbox`, chart `proxcloud-sandbox` 0.1.0, marked `feature: sandbox`
(`TestSandboxIsOffered`). No chart of the product differs from its newest tag (`git diff` against
`proxmox-kamaji-cluster-v0.1.19`, `database-cluster-v0.5.2`, `proxcloud-platform-v0.1.3` and
`proxcloud-sandbox-v0.1.0` prints nothing on its commit), so the BOM needs no new chart version. Since `v0.11.1`
`main` took four pull requests up to `65c24cc0`, where the candidate's notes were closed: #482 (the kept BOM of
0.11.1), #484 (fourteen dependency updates), #483 and #493 (the Workers column of the customer console); the
sandbox code itself (#422, #423, #432, #436) was in `v0.11.1`, switched off. The app chart, the installer's
ProxCloud pin and `DEFAULT_VERSION` stay on `v0.11.1`. Its tag is on the commit `18db7d78`; the `docker` and
`helm` runs of the tag succeeded on the first attempt, and the GitHub Release is a prerelease, with `v0.11.1` still
the latest (read on 2026-11-26). The pull request after it added `deploy/platform/previous/0.12.0-rc.1.yaml` and
set the BOM on `main` back to `0.12.0-dev`, with the pins of the candidate. When it was cut nothing of it had run
on a lab: only a spike of the method did, by hand, on a throwaway tenant cluster, before the code (2026-11-21), and
the candidate exists for the drill
([managed-services.md](managed-services.md#not-verified-on-a-lab-yet)).

`v0.12.0-rc.2` is the second candidate of `v0.12.0`, cut from `main` the same way: its commit takes the BOM from
`0.12.0-dev` to `0.12.0-rc.2`, with the pins `main` had, which are those of `0.12.0-rc.1`. It exists because of
that candidate's drill (one lab, 2026-11-26), which found it not fit to become the release. The platform upgrade
from the BOM of 0.11.1 replaced no machine there and both placements were built and removed, but no placement
reached "live" and no sandbox started, and three defects must be fixed: the provider-wide isolation rule cut a
`shared` sandbox machine off its own cluster on a node where bridged frames pass the forward chain; after
sandboxes were switched on or off every run stopped at stage `validate` until a provider sync, the off included;
and outbound TCP 25 was open from a sandbox machine. #515 holds the fixes of the three, #514 what an off left
behind and the writes a run repeated on Proxmox. With them the candidate holds what `main` took since the first:
the load balancer fixes #486 to #492, the follow-ups of the `v0.11.1` drills (#485: the controller update offered
when only its image changed, a tenant balancer's floating address row at allocation, a project's delete refused
with the scheduler off, PostgreSQL pinned by digest in the Compose file), eight dependency updates (#517), two
changes of CI (#499, #516), the kept BOM of the first candidate (#500), and serverless function code that is
switched off (#494, #496, #497, #513: no BOM pin, no provider can enable it). No chart of the product differs from
its newest tag on its commit (the four tags named above), so the BOM needs no new chart version. The app chart,
the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.11.1`. Its tag is on the commit `93a1aa40`; the
`docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is a prerelease, with
`v0.11.1` still the latest (read on 2026-11-27). The pull request after it added
`deploy/platform/previous/0.12.0-rc.2.yaml` and set the BOM on `main` back to `0.12.0-dev`, with the pins of the
candidate. When it was cut none of its fixes had run on a lab: the candidate exists for the second drill.

`v0.12.0-rc.3` is the third candidate of `v0.12.0`, cut from `main` the same way. It exists because of the second
candidate's drill (one lab, 2026-11-27 and 28), which found it not fit to become the release: `shared` went live
and ran real sandboxes, but four defects must be fixed. The SDK version the E2B compatibility tests pin refused the
run's certificate, an authority's certificate served as the proxy's own (#523); the minutely sandbox read failed
for every project, so ended sandboxes stayed RUNNING and a lost one would have been charged until its timeout
(#524); `separate` could not be built, because Cilium's operator tolerated none of the taints the sandbox cluster's
nodes join with (#525); and after an off no project attached to the sandbox provider could be deleted (#524). With
them the candidate holds the drill's small findings (#522), the default price of a sandbox minute (#527), two test
fixes (#519, #526) and the kept BOM of the second candidate (#521). Its commit takes the BOM from `0.12.0-dev` to
`0.12.0-rc.3` and moves one pin: `tenantCharts.kubernetes` to cluster chart `proxmox-kamaji-cluster` 0.1.20, which
#525 made and the chart tag `proxmox-kamaji-cluster-v0.1.20` published from `main` before the release commit (its
`helm` run succeeded on the first attempt); `separate` is refused under an older tenant chart. `pc-platform` stays
at 0.1.19. No other chart of the product differs from its newest tag on its commit. The app chart, the installer's
ProxCloud pin and `DEFAULT_VERSION` stay on `v0.11.1`. Its tag is on the commit `6c5af32c`; the `docker` and `helm`
runs of the tag succeeded on the first attempt, and the GitHub Release is a prerelease, with `v0.11.1` still the
latest (read on 2026-11-29). The pull request after it added `deploy/platform/previous/0.12.0-rc.3.yaml` and set
the BOM on `main` back to `0.12.0-dev`, with the pins of the candidate. When it was cut none of its fixes had run
on a lab: the candidate exists for the third drill. Its drill ran on the same lab on 2026-11-29 (UTC), on its
published images, with the watchers on a machine of the lab, and a read-only audit followed that recomputed its
figures from the saved files and found no must-fix defect. The portal upgrade from `v0.12.0-rc.2` with the
scheduler on took 32.8 s with the backup first, did not recreate the database container and kept the API away 7.5
s; the API's start repaired the site the second drill had left (the stuck project delete finished at the first
sweep, the stale running row ended at its timeout); the platform run of two record-only rows took 13.6 s, and
nothing rolled (298 ticks, 0 objects modified or deleted, 0 Proxmox writes). `shared` was built with the scheduler
on (16 min 30 s, one pool create and one ACL write), went live and ran sandboxes: the pinned SDK, e2b 2.63.0,
passed the compatibility suite 24 of 24 in 5 runs in a row against the new server certificate (after a first run
that got a `502` at the suite's one preview-URL request, finding R2-a), ended sandboxes were
archived within 60 s, no private target answered from inside a sandbox, and its off (7 min 05 s) deleted the
projects' namespaces and left the access list byte-equal. `separate` was built at the product's minimum up to
`register` and its fence (18 min 21 s, Cilium's operator on the system node only) and switched off cleanly (2 min
34 s), but its go-live, sandboxes and packet isolation were not run: the lab's node reached the drill's memory stop
line while the sandbox chart pulled its images. The audit's verdict was that the candidate can become `v0.12.0`
unchanged, with the notes saying that `separate` went no further than `register` on a lab.

`v0.12.0` is the release those three candidates prepared, cut from `main`: its release commit takes the BOM from
`0.12.0-dev` to `0.12.0`, with the pins of `0.12.0-rc.3` and the `release` line alone different. Between the tag
`v0.12.0-rc.3` and `main` before that commit no product file changed: `git log v0.12.0-rc.3..origin/main` shows one
commit, the pull request after the candidate's tag (#529), and `git diff v0.12.0-rc.3..origin/main -- .
':!deploy/platform/previous' ':!internal/platformlife/testdata/previous' ':!docs' ':!CHANGELOG.md'` shows the BOM's
release line set back to `0.12.0-dev`, the two goldens that carry it, and the four test files that name the kept
BOM of `0.12.0-rc.3`. The release commit adds the version lines a final moves and nothing of the product. No chart
of the product differs from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.20`,
`database-cluster-v0.5.2`, `proxcloud-platform-v0.1.3` and `proxcloud-sandbox-v0.1.0` prints nothing on the release
commit), so the BOM needs no new chart version. The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION`
move to `0.12.0` / `v0.12.0`; the installer's k3s and Kubernetes pins stay at 1.35.10. The release adds the texts
the three drills asked for. The serverless function code stays switched off. Its tag is on the commit `4589db5b`;
the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is the latest (read on
2026-11-29). The pull request after it added `deploy/platform/previous/0.12.0.yaml` and set the BOM on `main` to
`0.13.0-dev`, with the pins of the release.

`v0.13.0-rc.1` is the first candidate of `v0.13.0`, "serverless functions on the managed platform", cut from `main`
as the candidates before it were: its commit takes the BOM from `0.13.0-dev` to `0.13.0-rc.1`, with the pins `main`
had. They are those of `0.12.0` but one (#571): the component `sandbox`, chart `proxcloud-sandbox` 0.2.1 where it
was 0.1.0, with `upgradeFrom: ["0.1.0"]`. 0.2.1 holds the function objects behind `functions.enabled` (off by
default) and a `sandbox-proxy` that drains for up to 120 s when it stops; the tag `proxcloud-sandbox-v0.2.1`
published it from `main` (`84da1635`) before the release commit. No chart of the product differs from its newest tag
(`git diff` against `proxmox-kamaji-cluster-v0.1.20`, `database-cluster-v0.5.2`, `proxcloud-platform-v0.1.3` and
`proxcloud-sandbox-v0.2.1` prints nothing on its commit), so the BOM needs no new chart version. Since `v0.12.0`
`main` took twenty-five pull requests up to `54710ffb`, where the candidate's notes were closed: the function work
(#495, #510, #511, #512, #518, #556, #571), the fixes of its reviews and of the lab spike of 2026-11-29 (#551, #552,
#553, #554, #555, #557, #558, #560, #561, #563, #564), the stable site CA of the Compose TLS mode `internal` (#559),
the billing fix at a month boundary (#530), the installer's sandbox system group (#533), two dependency decisions
(#532, #534), a test fix (#562) and the kept BOM of 0.12.0 (#550). Functions are offered with placement `shared`
only and stay off until an operator switches them on; the upgrade of a platform builds nothing of them. The app
chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.12.0`. Its tag is on the commit `bae063bc`;
the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is a prerelease, with
`v0.12.0` still the latest (read on 2026-12-01). The pull request after it added
`deploy/platform/previous/0.13.0-rc.1.yaml` and set the BOM on `main` back to `0.13.0-dev`, with the pins of the
candidate. When it was cut nothing of functions had run on a lab through the product: the spike tried pieces of it
by hand on the lab's `v0.12.0` portal, and the candidate exists for the drill.

`v0.13.0-rc.2` is the second candidate of `v0.13.0`, cut from `main` as the first was: its commit takes the BOM from
`0.13.0-dev` to `0.13.0-rc.2`, with the pins of `main`: those of `0.13.0-rc.1` but the sandbox chart
`proxcloud-sandbox`, 0.2.2 where the first candidate has 0.2.1 (#606), so against `main` the release line alone
differs. No chart of the product differs from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.20`,
`database-cluster-v0.5.2`, `proxcloud-platform-v0.1.3` and `proxcloud-sandbox-v0.2.2` prints nothing on its commit),
so no chart tag is owed. The drill of the first candidate (2026-11-30 and 2026-12-01, through the product on one lab)
found one defect that keeps it from becoming the release: a start of a function that never served was billed (6 of 12
such starts, 2 minutes each). #581 fixes it. Since that candidate `main` took thirty pull requests up to
`ef4ad36a`, where the notes were closed: that fix, the three fixes the drill recommended (the `sandbox-proxy` hold for
a function's only instance, #589, which chart 0.2.2 pins, #601, and the BOM pins, #606; the release gates off the wake
path and the stop dated at a floor's lowering, #600), `cross-spawn` 7.1.2 for CVE-2026-137199 in the lockfiles of the
consoles and of the `mcp-gateway` template (#603; the template image the candidate pins was built before it), OpenSSL
in the console images for CVE-2026-124709 (#604), BusyBox in the console images for CVE-2026-140044 (#614), release
images built with fresh OS packages and scanned before their push (#610), an owner-approved scan exception for npm's
own `tar` in the sandbox templates that expires on 2026-12-31 (#612), an organization's billing profile change settled
as a project move (#609), a server rebuild under the project's lease (#616), two corrections of the upgrade notes
(#613, #615), the consoles' look and pages (#575, #576, #579, #582, #587, #590),
the consoles' browser hardening and realms (#580), server creates (#583), the API's bounds and shutdown (#585),
authorization (#586), billing and payments (#588), the customer console's `Idempotency-Key` on server creates
(#607), three test fixes (#584, #605, #608) and the kept BOM of `0.13.0-rc.1` (#574). Twelve of them (#575, #576, #579, #580, #582, #583, #584, #585, #586, #587, #588, #590) were opened and merged
by a second maintainer with no review before the merge; the candidate was cut before their review after the merge
ended and before any lab drill of it, by the project owner's choice. The app chart, the installer's ProxCloud pin and
`DEFAULT_VERSION` stay on `v0.12.0`. Its tag is on the commit `031a494f`; the `docker` and `helm` runs of the tag
succeeded on the first attempt, and the GitHub Release is a prerelease, with `v0.12.0` still the latest (read on
2026-12-02). The pull request after it added `deploy/platform/previous/0.13.0-rc.2.yaml` and set the BOM on `main`
back to `0.13.0-dev`, with the pins of the candidate. When that pull request was opened the review after the merge
of those twelve pull requests had not ended and no lab drill of the candidate had run: the tag went out before both,
by the owner's choice, and none of the fixes since the first candidate had run on a lab.

The review after the merge of those twelve pull requests ended before the drill of the candidate. Its five fixes
for this release (#607, #609, #613, #615, #616) had been merged before the candidate's commit, so they are in it;
its other fixes follow in a later release. The drill of `v0.13.0-rc.2` ran on the same lab on 2026-12-02 (UTC),
through the product, on the candidate's published images, and a read-only audit followed that recomputed its
figures from the raw logs and found no must-fix defect. The portal upgrade from `v0.13.0-rc.1` took 37.6 s with
the backup first and recreated neither the database, Keycloak nor Traefik; the API was unreachable through Traefik
for 6.9 s. The BOM move from `0.13.0-rc.1` with `shared` built and a sandbox running had exactly two rows and took
43.5 s: only `sandbox-proxy` rolled, one replica at a time with its drain, and no machine, node, DaemonSet or QEMU
process changed. A start that never served billed nothing (13 of 13), a function's only instance killed failed
none of the 3,004 requests that started after it was gone, and a cold start from zero took p50 4.8 s and p95 6.4 s.
Both consoles opened 51 customer and 42 operator routes with no page error; access followed organization membership;
both realms signed in with PKCE and refused the customer client's password grant; server creates with an
`Idempotency-Key` replayed the same server; and the bills were right to the cent. The audit's verdict was that the
candidate can become `v0.13.0` unchanged, with the release line and the notes changed.

`v0.13.0` is the release those two candidates prepared, cut from `main`: its release commit takes the BOM from
`0.13.0-dev` to `0.13.0`, with the pins of `0.13.0-rc.2` and the `release` line alone different. Between the tag
`v0.13.0-rc.2` and `main` before that commit no product file changed: `git log v0.13.0-rc.2..origin/main` shows one
commit, the pull request after the candidate's tag (#618), and `git diff v0.13.0-rc.2..origin/main -- .
':!deploy/platform/previous' ':!internal/platformlife/testdata/previous' ':!docs' ':!CHANGELOG.md'` shows the BOM's
release line set back to `0.13.0-dev`, the two goldens that carry it, and the five test files that name the kept
BOM of `0.13.0-rc.2`. The release commit adds the version lines a final moves and nothing of the product. No chart
of the product differs from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.20`,
`database-cluster-v0.5.2`, `proxcloud-platform-v0.1.3` and `proxcloud-sandbox-v0.2.2` prints nothing on the release
commit), so the BOM needs no new chart version. The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION`
move to `0.13.0` / `v0.13.0`; the installer's k3s and Kubernetes pins stay at 1.35.10. The release adds the texts
the drill asked for. Its tag is on the commit `4171804d`; the `docker` and `helm` runs of the tag succeeded on the
first attempt, and the GitHub Release is the latest (read on 2026-12-03). The pull request after it added
`deploy/platform/previous/0.13.0.yaml` and set the BOM on `main` to `0.14.0-dev`, with the pins of the release.

`v0.14.0-rc.1` is the first candidate of `v0.14.0`, the firewall: limits on a project's security groups and rules,
ICMP types, more protocols and descriptions, rules by group on networks whose addresses the platform assigns (refused
on a network with DHCP), a site's firewall enforcement report, one writer per provider for the cluster's firewall file
with the site's total on the provider page, an outbound filter per server, and a sandbox's outbound rules from the
console and the native API. It is cut from `main` as the candidates of `v0.13.0` were: its commit takes the BOM from
`0.14.0-dev` to `0.14.0-rc.1`, with the pins of `main`, which are those of `0.13.0` (no pull request since that tag
moved a pin), so against `main` the release line alone differs. No chart of the product differs from its newest tag
(`git diff` against `proxmox-kamaji-cluster-v0.1.20`, `database-cluster-v0.5.2`, `proxcloud-platform-v0.1.3` and
`proxcloud-sandbox-v0.2.2` prints nothing on its commit), and nothing the sandbox chart's pinned builds come from
(`cmd/sandbox-proxy`, `internal/sandboxproxy`, `deploy/sandbox-runtime.Dockerfile`) changed since `v0.13.0`, so no
chart tag is owed. Since `v0.13.0` `main` took thirty-seven pull requests up to `a5752d9d`, where the notes were
closed: the firewall (#566, #567, #569, #570, #572, #577, #578), the sandbox outbound rules (#568), the two fixes a
site's check found (#598, #599), the reviewed fixes that waited for `v0.13.0` (#620, #622, #627, #628, #630, #633,
#634, #635, #636, #637, #639, #640, #644), the Compose option for DNS-01 behind a refusing resolver (#647), the default
projects of single sign-on (#648), the dependency batch (#626), test changes (#617, #619, #624, #646), CI (#623,
#625, #629, #643, #645), the README (#621) and the kept BOM of `0.13.0` (#638). It is the first candidate cut with
change log fragments ([Change log fragments](#change-log-fragments)): its `## [0.14.0-rc.1]` section of
`CHANGELOG.md` and `docs/releases/v0.14.0-rc.1.md` are written from them, and the fragments stay for the release. The
app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.13.0`. Its tag is on the commit
`ea92e2df`, the newest `main` then, two pull requests after the candidate's commit `24919de5`: the onboarding guides
(#649, docs) and the nightly run started by hand (#652, CI); neither changes the product, the BOM, a chart or an image
(`git diff 24919de5 ea92e2df` touches `docs/` and `.github/` alone). The `docker` and `helm` runs of the tag
succeeded on the first attempt, and the GitHub Release is a prerelease, with `v0.13.0` still the latest (read on
2026-12-04). The pull request after it added `deploy/platform/previous/0.14.0-rc.1.yaml` and set the BOM on `main`
back to `0.14.0-dev`, with the pins of the candidate. Of the firewall only a spike ran on a lab (2026-11-30, the
Proxmox objects made by hand on the lab's `v0.12.0` portal); nothing of the candidate had run there when that pull
request was opened, and the candidate exists for the drill.

The drill of `v0.14.0-rc.1` ran on 2026-12-04 on one lab of three Proxmox VE 9.2.26 nodes, all on the nftables
firewall, with both bridge kinds (`bridge-nf-call-iptables` 0 and 1), through the product's APIs and consoles, and a
read-only audit recomputed its figures from the records and found no defect that had to be fixed before the release. The portal upgrade from `v0.13.0` took 35.8 s with its backup first and recreated
neither the database, Keycloak nor Traefik; the API was unavailable for 7.2 s. The platform upgrade was the one
record-only row (41.6 s), and all 20 firewall files of the cluster were byte-equal before it and after the first two
services syncs. The limits refused the 11th group and the 101st rule with nothing written; a member added to or
removed from a group was let in or shut out within 6.4 s, 20 of 20 times each way on each node; the outbound filter cut
an unlisted target within 5.2 s of the call and held across attaches, detaches, resizes, snapshot rollbacks and
rebuilds; ports no rule names stayed closed (0 of 215,345 tries); and a sandbox's outbound rules behaved as documented
from the console and the native API. Not run there: a restore from a backup, the outbound switch on a Kubernetes
worker, the enforcement report turning red, concurrent writers, an EVPN zone, a portal rollback and the installer path.
The drill found that one failed upload of a server's seed disk blocks server creation and stops the provider's billing
(in `v0.13.0` too), and that the services sync skips the outbound-filter check of a project in that state: known issues
of the release. The audit's verdict was that the candidate can become `v0.14.0` unchanged, with the release line and
the notes changed.

`v0.14.0` is the release that candidate prepared, cut from `main`: its release commit takes the BOM from `0.14.0-dev`
to `0.14.0`, with the pins of `0.14.0-rc.1` and the `release` line alone different. Between the tag `v0.14.0-rc.1` and
`main` before that commit no product file changed: `git log v0.14.0-rc.1..origin/main` shows one commit, the pull
request after the candidate's tag (#680), and `git diff v0.14.0-rc.1..origin/main -- .
':!deploy/platform/previous' ':!internal/platformlife/testdata/previous' ':!docs' ':!CHANGELOG.md'` shows the BOM's
release line set back to `0.14.0-dev`, the two goldens that carry it, and the five test files that name the kept BOM
of `0.14.0-rc.1`. The release commit adds the version lines a final moves and nothing of the product, and joins the
change log fragments into `CHANGELOG.md` and the C4 change log ([Change log fragments](#change-log-fragments)). No
chart of the product differs from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.20`,
`database-cluster-v0.5.2`, `proxcloud-platform-v0.1.3` and `proxcloud-sandbox-v0.2.2` prints nothing on the release
commit), so the BOM needs no new chart version. The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION`
move to `0.14.0` / `v0.14.0`; the installer's k3s and Kubernetes pins stay at 1.35.10. Its tag is on the commit
`efe21fdc`; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is the latest
(read on 2026-12-04). The pull request after it added `deploy/platform/previous/0.14.0.yaml` and set the BOM on `main`
to `0.15.0-dev`, with the pins of the release.

`v0.14.1-rc.1` is the first candidate of `v0.14.1`, a patch release of fixes on top of `v0.14.0`, and the first
candidate cut on a release branch: `release/v0.14` was made at the tag `v0.14.0` and set to `0.14.1-dev` (#702), and
`main` is not part of it. Its commit takes the BOM of the branch from `0.14.1-dev` to `0.14.1-rc.1`, with the pins of
the branch, so against the branch the release line alone differs. Against `0.14.0` one pin differs: the platform chart
`proxcloud-platform` 0.1.4 on `capi`, `capi-tenant` and `platform` (#713; `delete` on MachineDeployments in the
provider's ClusterRole, which #686 needs), tagged `proxcloud-platform-v0.1.4` on the branch before its pin. No chart of
the product differs from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.20`,
`database-cluster-v0.5.2`, `proxcloud-platform-v0.1.4` and `proxcloud-sandbox-v0.2.2` prints nothing on its commit),
and nothing the sandbox chart's pinned builds come from changed since `v0.14.0`, so no chart tag is owed. Since
`v0.14.0` the branch took twenty-four pull requests up to `222a51aa`, where the notes were closed: Kubernetes node
groups and the cluster read (#671, #679, #686, #714) with the chart's pin (#713), servers and volumes on Proxmox (#694,
#709, #677, #697), the load balancer appliance's forward chain (#718), sign-in (#682, #711), the MCP endpoint and the
write limit (#678, #712), sandboxes (#683), functions (#684), databases (#681), the billing texts (#685), and the
release branch itself (#699, #700, #702, #705, #708, #716). Its `## [0.14.1-rc.1]` section of `CHANGELOG.md` and
`docs/releases/v0.14.1-rc.1.md` are written from the fragments, and the fragments stay for the release. The app chart,
the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.14.0`. Nothing of the candidate had run on a lab when
its pull request was opened: the lab rounds (the upgrade from `v0.14.0`, node groups, the cluster read, the load
balancer reload, one scenario per fix) run on a build of its commit before the tag is pushed, and the tag is pushed
only if they pass. They ran on 2026-12-05 and none held the tag: no defect of the build was seen, and some of their
rows could not be judged on that lab. Its tag is on that commit, `56cdda11`, the newest `release/v0.14` then; the
`docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is a prerelease, with
`v0.14.0` still the latest (read on 2026-12-06). The pull request after it added
`deploy/platform/previous/0.14.1-rc.1.yaml` and set the BOM of the branch back to `0.14.1-dev`, with the pins of the
candidate.

The lab rounds of `v0.14.1-rc.1` ran on 2026-12-05 on a lab of three Proxmox VE nodes with the Docker Compose portal
and a managed-services platform, first on CI's images of the candidate's commit, then on the published `v0.14.1-rc.1`
images, and a read-only audit read their records afterwards. The portal upgrade from `v0.14.0` took its backup first
and recreated only the API, seed, web and admin containers; the API was away for under 10 s. The platform plan had the
four rows and refused nothing, and the run replaced no machine and restarted no tenant pod. The workers of a node
group removed on `v0.14.0` went at the cluster's first edit after the platform upgrade; five removals in a row each
removed only their own group; a group moved to other nodes kept its old objects until its new worker was ready; and a
read of one cluster showed each count change at once. On a pair of appliance VMs the first pass after the upgrade
wrote the new filter file to the standby, then to the active appliance, and reloaded the UDP unit without a restart,
while a client sending to the balancer's address once a second lost nothing. One scenario ran for each other fix.
Not run there: sandboxes and functions, the node group quota of an edit, a sync that meets a `deny` server while it
still has its build name, a group moved to nodes of its own, a sign-in through a provider of the customer realm next
to organization SSO, appliances on Debian 13, the move from `v0.14.1-rc.1` to `v0.14.1`, a portal rollback and the
installer path. The audit found no defect of the candidate, and its verdict was that the candidate can become
`v0.14.1` unchanged, with the release line, the stable pins and the docs changed.

`v0.14.1` is the release that candidate prepared, cut from `release/v0.14`: its release commit takes the BOM of the
branch from `0.14.1-dev` to `0.14.1`, with the pins of `0.14.1-rc.1` and the `release` line alone different. Between
the tag `v0.14.1-rc.1` and the branch before that commit no product file changed: `git log
v0.14.1-rc.1..origin/release/v0.14` shows one commit, the pull request after the candidate's tag (#723), which kept
the candidate's BOM, its goldens and the tests that name it, and set the release line back to `0.14.1-dev`. The
release commit adds the version lines a final moves and nothing of the product, and joins the change log fragments of
the branch into `CHANGELOG.md` and the C4 change log ([Change log fragments](#change-log-fragments)). No chart of the
product differs from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.20`, `database-cluster-v0.5.2`,
`proxcloud-platform-v0.1.4` and `proxcloud-sandbox-v0.2.2` prints nothing on the release commit), so the BOM needs no
new chart version. The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` move to `0.14.1` / `v0.14.1`;
the installer's k3s and Kubernetes pins stay at 1.35.10. Its tag is on that commit, `8e5c0c88`, the newest
`release/v0.14` then; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is
the latest (read on 2026-12-06): `v0.14.1` is the newest stable release. The pull request after it added
`deploy/platform/previous/0.14.1.yaml` and set the BOM of the branch to `0.14.2-dev`, with the pins of the release.

`v0.14.2` is a patch release cut from `release/v0.14` without a candidate: its release commit takes the BOM of the
branch from `0.14.2-dev` to `0.14.2`, with the pins of `0.14.1` and the `release` line alone different. Since the tag
`v0.14.1` the branch took five pull requests: the kept BOM of `0.14.1` (#726), npm with `tar` 8.1.3 in the recipes of
the sandbox template images and the controlled base prototype (#732), stale text removed from the docs pages of both
consoles (#742), the daily scan of the newest release branch and the chart publish check (#754), and the pins of the
template images that `main` built from those recipes (#757). No Go file of the product changed, and no chart of the
product differs from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.20`, `database-cluster-v0.5.2`,
`proxcloud-platform-v0.1.4` and `proxcloud-sandbox-v0.2.2` prints nothing on the release commit), so the BOM needs no
new chart version and no chart tag is owed. The release commit adds the version lines a final moves and joins the
change log fragments of the branch into `CHANGELOG.md` ([Change log fragments](#change-log-fragments)). The app chart,
the installer's ProxCloud pin and `DEFAULT_VERSION` move to `0.14.2` / `v0.14.2`; the installer's k3s and Kubernetes
pins stay at 1.35.10. Nothing of it had run on a lab when its pull request was opened: before the tag, the integration
tests run 20 times over on its commit (`test.yml` started by hand on the branch while that commit is its head) and a
short lab round runs on CI's images of that commit (the portal upgrade from `v0.14.1`, the platform run from `0.14.1`,
the template prepull and the templates' move), and the tag is pushed only if both pass. Both passed on that commit,
`76240416`: the hand run of `test.yml` succeeded on its first attempt, and the lab round on CI's `dev-7624041` moved a
platform from `0.14.1` to `0.14.2` with the one row, the release, record only (that lab runs no sandbox, so the
template images were checked by pulling the pinned `base` and `node` images). Its tag is on that commit, the newest
`release/v0.14` then; the `docker` and `helm` runs of the tag succeeded on the first attempt, and the GitHub Release is
the latest (read on 2026-12-07): `v0.14.2` is the newest stable release. The pull request after it added
`deploy/platform/previous/0.14.2.yaml` and set the BOM of the branch to `0.14.3-dev`, with the pins of the release.

`v0.14.3` is a patch release cut from `release/v0.14` without a candidate: its release commit takes the BOM of the
branch from `0.14.3-dev` to `0.14.3`. Since the tag `v0.14.2` the branch took three pull requests: the kept BOM of
`0.14.2` (#782), sandbox chart 0.2.3, which lets image adoption list the prepull pods of `sandbox-system` with
placement `shared` (#788, tag `proxcloud-sandbox-v0.2.3`), and the pin of that chart in the BOM (#792). The BOM differs
from `0.14.2` in the release line and the sandbox chart alone (0.2.2 to 0.2.3, its digest, `upgradeFrom` 0.1.0, 0.2.1
and 0.2.2, and its comment). No Go file of the product changed, and no chart of the product differs from its newest
tag (`git diff` against `proxmox-kamaji-cluster-v0.1.20`, `database-cluster-v0.5.2`, `proxcloud-platform-v0.1.4` and
`proxcloud-sandbox-v0.2.3` prints nothing on the release commit), so no chart tag is owed. The release commit adds the
version lines a final moves and joins the change log fragments of the branch into `CHANGELOG.md` and the C4 change log
([Change log fragments](#change-log-fragments)). The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION`
move to `0.14.3` / `v0.14.3`; the installer's k3s and Kubernetes pins stay at 1.35.10. Nothing of it had run on a lab
when its release commit was prepared: before the tag, `test.yml` is started by hand on the branch while that commit
is its head (every job, and every real-guest test of the `go-guest` shards 20 times) and a short lab round runs on
CI's images of that commit (the portal upgrade from `v0.14.2` and the platform run from `0.14.2`), and the tag is pushed only if both
pass. Two pull requests came after the release commit: #825 (docs only) and #830 (the mcp-gateway template source,
unzipper 0.12.5; the pinned image is still that of `v0.14.2`). The tag is on `a75c7b6a`, the head of `release/v0.14`
after them: the hand run of `test.yml` on that commit (48526713848) succeeded on its first attempt, and the `docker`
(48569447815) and `helm` (48569447748) runs of the tag succeeded on the first attempt. The GitHub Release is the
latest (read on 2026-12-10): `v0.14.3` is the newest stable release. The pull request after it added
`deploy/platform/previous/0.14.3.yaml` and set the BOM of the branch to `0.14.4-dev`, with the pins of the release.

`v0.15.0-rc.1` is the first candidate of `v0.15.0`, the first minor cut on a release branch: `release/v0.15` was made
from `main` holding every commit of `release/v0.14`, and `main` moved on to the next minor. Its commit takes the BOM of
the branch from `0.15.0-dev` to `0.15.0-rc.1`, with the pins of the branch, so against the branch the release line
alone differs. Against `0.14.3` two pins differ: the sandbox chart `proxcloud-sandbox` 0.2.4 (`upgradeFrom` 0.1.0,
0.2.1, 0.2.2 and 0.2.3; the runtime image of `node-setup`, whose `sandbox-init` kills a command at its exec timeout)
and `tenantCharts.kubernetes` `proxmox-kamaji-cluster` 0.1.21 (the Gateway API schema carriers synced with
server-side apply, for new tenant clusters), both pinned on `main` by #848 after their tags. No chart of the product
differs from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.21`, `database-cluster-v0.5.2`,
`proxcloud-platform-v0.1.4` and `proxcloud-sandbox-v0.2.4` prints nothing), so no chart tag is owed. Its `##
[0.15.0-rc.1]` section of `CHANGELOG.md` and `docs/releases/v0.15.0-rc.1.md` are written from the fragments, and the
fragments stay for the release. The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.14.3`.
Managed public function endpoints are not offered in `v0.15.0`, and the server create as a job is not in it. Nothing
of the candidate had run on a lab when its pull request was opened: before the tag, the hand-started nightly run of
`test.yml` runs on its commit and a lab round runs on CI's images of that commit (the portal upgrade from `v0.14.3`,
the platform run from `0.14.3` with sandboxes, the exec-timeout kill on a chart-managed node, the function egress
policy, a new tenant cluster on chart 0.1.21 with NGINX Gateway Fabric, one scenario per fix), and the tag is pushed
only if both pass. No pull request after its tag set the branch back to `0.15.0-dev`: the release pull request of
`0.15.0-rc.2` adds `deploy/platform/previous/0.15.0-rc.1.yaml` together with its own release line.

The lab rounds of `v0.15.0-rc.1` ran on 2026-12-10 on a lab of three Proxmox VE nodes with the Docker Compose portal
and a managed-services platform with one sandbox node, first on CI's images of the candidate's commit, then on the
published `v0.15.0-rc.1` images. The portal upgrade from the code of `v0.14.3` took its backup first and recreated
Keycloak (for the theme mount), the API, seed, web and admin containers; the API was away for 7.1 s and sign-in for
54.0 s. The platform plan from `0.14.3` with sandboxes built (`shared`) had exactly its three rows and no machine row,
and the run replaced `node-setup` once on the sandbox node without restarting containerd, and `template-prepull`,
which pulled the rebuilt template images for about 5 minutes; no machine was replaced. On the published images, with
the scheduler on, a sandbox command was killed at its exec timeout in 10 of 10 rounds; a function's egress was the
site-wide allow and the guardrail before and after a second deploy, its own policy refused by the cluster (`403`); a
new tenant cluster on chart 0.1.21 with NGINX Gateway Fabric stayed Synced with its 11 carriers; and ten checks covered
twelve other fixes and the `proxcloud-mcp` client. Not run there: a running sandbox through the chart move, the per-function egress policy on
any cluster, `node-setup` on more than one node, the upgrade from the published `v0.14.3` images, several fixes that
rest on their tests, a portal rollback and the installer path. The rounds found no defect of the product; they led to
two corrections of the notes (`template-prepull` is replaced too; on a managed platform no function has an egress
policy of its own) and four issues (#857 to #860). The nightly run of `test.yml` on its commit and its tag's runs
succeeded on their first attempt.

`v0.15.0-rc.2` is the second candidate of `v0.15.0`, on `release/v0.15`. A final is cut only from an unchanged
candidate, and after the tag of the first the branch took one product change: Go 1.27.5 and `golang.org/x/net` 0.64.0
(#866) for GO-2026-7051 (CVE-2026-97044) and GO-2026-7052 (CVE-2026-97047), which govulncheck in `go-test` found
reachable, and with it sandbox chart 0.2.5, whose `sandbox-proxy` and runtime images are built with that Go and
`x/net`, pinned by the branch's BOM (#878). Its commit takes the BOM of the branch from `0.15.0-rc.1` to
`0.15.0-rc.2`, so the two files differ in the release line and the sandbox chart (0.2.4 to 0.2.5), and keeps the first candidate's BOM (`deploy/platform/previous/0.15.0-rc.1.yaml`,
the file of the tag byte for byte, sha256 `c2a46c54f7717afd356a3137204f21dcc7090c0a60737946fc2fbc4ac5b370e8`, with its
eight goldens and the test lines that name it), the work of the pull request after a tag, which the first candidate did
not get. The sandbox chart 0.2.5 is published from its own tag (`proxcloud-sandbox-v0.2.5`, above), so no chart tag
is owed. Its `## [0.15.0-rc.2]` section of `CHANGELOG.md` and `docs/releases/v0.15.0-rc.2.md` name the fix, the sandbox chart 0.2.5, the upgrade
from `v0.14.3` and from `v0.15.0-rc.1`, what the first candidate's rounds showed and the two corrections; the fragments
stay for the release. The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.14.3`. Nothing
of the candidate itself had run on a lab when its pull request was opened: before the tag, the hand-started nightly
run of `test.yml` runs on its commit and a focused lab round runs on CI's images of that commit (the portal upgrade
from `v0.15.0-rc.1`, the platform plan and run from `0.15.0-rc.1` with the roll of `sandbox-proxy` and `node-setup`),
and the tag is pushed only if both pass; the exec-timeout kill runs again on its published images, with the scheduler
on. No pull request after its tag set the branch back to `0.15.0-dev`: the release pull request of `v0.15.0` adds
`deploy/platform/previous/0.15.0-rc.2.yaml` together with its own release line.

The lab rounds of `v0.15.0-rc.2` ran on 2026-12-11 on the same lab, first on CI's images of the candidate's commit,
then on its published images. The portal upgrade from `v0.15.0-rc.1` took its backup first and recreated the API, seed,
web and admin containers only; Keycloak went on running, and the API was away for 7.2 s. The platform plan from
`0.15.0-rc.1` with sandboxes built had exactly its two rows and no machine row; the run replaced `sandbox-proxy` one
replica at a time with its drain (402 of 402 new connections answered) and `node-setup` once without restarting
containerd, and left `template-prepull` alone. The running proxy read go1.27.5 and `x/net` v0.64.0, the node's runtime
binaries go1.27.5. On the published images, with the scheduler on, a sandbox command was killed at its exec timeout in
10 of 10 rounds, and streams held through a `sandbox-proxy` roll on the same BOM (made by the functions switch) were
kept through the drain and cut 120.0 s after their pod's stop signal. On both rounds the first sandbox build failed at
the workload-platform deadline while `template-prepull` pulled the template images from GitHub's registry at 15 to
170 KB/s, and a second apply succeeded in 51 s and 12 s. On the same day the owner's site moved from the published
`v0.14.3` to the published `v0.15.0-rc.2`: the portal (Keycloak away about 21 s, the API about 4 s), the realm and
provider changes of the notes, and the platform plan from `0.14.3` with its three rows, whose first run failed at the
same deadline (`template-prepull` ready after 87 minutes) and whose second run succeeded in 5.2 s. The owner then
signed in with Google through the console's own page on his site and reported that it worked. He accepted the lab's
sign-in checks with a stand-in Google issuer, not a test of account linking with Google, and accepted **Linked accounts**
as a known issue (#923). The rounds found no defect of the product. The nightly run of `test.yml` on its
commit and its tag's runs succeeded on their first attempt.

`v0.15.0` is the release these candidates prepared, cut from `release/v0.15`: its release commit takes the BOM of the
branch from `0.15.0-rc.2` to `0.15.0`, with the pins of `0.15.0-rc.2` and the `release` line alone different. The
branch had taken no commit since the tag `v0.15.0-rc.2` (`git log v0.15.0-rc.2..origin/release/v0.15` is empty), so
the release commit also keeps the candidate's BOM (`deploy/platform/previous/0.15.0-rc.2.yaml`, the file of the tag
byte for byte, sha256 `cced69c321541cd8139bb68029e245e0886127b18e407822ea863142e9f4c349`, its eight goldens and the
test lines that name it). It adds the version lines a final moves, a test of the login theme that skips the fragment
the join deleted, and nothing else of the product, and joins the change log fragments of the branch into
`CHANGELOG.md` and the C4 change log ([Change log fragments](#change-log-fragments)). No chart of the product differs
from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.21`, `database-cluster-v0.5.2`,
`proxcloud-platform-v0.1.4` and `proxcloud-sandbox-v0.2.5` prints nothing on the release commit), so the BOM needs no
new chart version. The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` move to `0.15.0` / `v0.15.0`;
the installer's k3s and Kubernetes pins stay at 1.35.10. The tag `v0.15.0` on `a781b1f7` on `release/v0.15` took
Latest on 2026-12-12, ending `release/v0.14`. The nightly run (48923297555) and the tag's Docker (48932402056) and
Helm (48932401973) runs succeeded on their first attempt. On that date the five image digests and the app chart
digest matched the publisher logs, and the Release body began with the release notes at the tag. The pull request
after the tag adds `deploy/platform/previous/0.15.0.yaml` and sets the branch to `0.15.1-dev`.

`v0.15.1` is the first patch of `v0.15`, cut from `release/v0.15` without a candidate: its release commit takes the
BOM of the branch from `0.15.1-dev` to `0.15.1` and nothing else of the BOM. Since the tag `v0.15.0` the branch took
the pull request that kept the `0.15.0` BOM (#924), the backport pull request of 24 changes from `main` (#926, the
CachyOS discovery and console fixes, billing and Admin API), the release commit (#928) and two fixes merged on the
branch itself, which reach `main` by the next forward merge (#929, the LB appliance filtering chains; #931, the selected
server console after sign-in). The tag `v0.15.1` on `fb4498aa` on `release/v0.15` took Latest on 2026-12-15,
ending `v0.15.0` as the newest stable release. The nightly run at the tagged commit (49130997854) and the tag's Docker (49458169999) and Helm (49458169968) runs succeeded on
their first attempt. Its `## [0.15.1]` section of `CHANGELOG.md` and `docs/releases/v0.15.1.md` name the changes and
the upgrade notes. The pull request after the tag (#965) adds `deploy/platform/previous/0.15.1.yaml` and sets the
branch to `0.15.2-dev`.

`v0.15.2-rc.1` is the first candidate of `v0.15.2`, on `release/v0.15`, cut with the owner's decision of 2026-12-15:
the release is the OS families table of the VM lines (#949), the read-only signed VM catalog reader (#974) and the
Ubuntu desktop lines on the portal side (#976), with the release prep of the catalog floor. Its commit takes the BOM
of the branch from `0.15.2-dev` to `0.15.2-rc.1` with the pins of the branch, so against the branch the release line
alone differs, and it replaces the release placeholder of the compiled catalog serial floor
(`internal/templateupdates/catalog_floor.go`) with `20261215154507`, the serial of the published,
attestation-verified catalog v1 read with `python3 images/vm_catalog.py floor` on `main`; the tag gate
(`release_policy.py line`) refuses a tag whose floor is still the placeholder, and the two goldens that carry the
release label (`render-secrets`, `render-seed-argocd`) follow. `PortalVersion` stays `0.15.2-dev` (the tag gate
checks its `0.15.2` core). The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.15.1`,
and no chart of the product differs from its newest tag, so no chart tag is owed. Its
`## [0.15.2-rc.1]` section of `CHANGELOG.md` and `docs/releases/v0.15.2-rc.1.md` are written from the fragments,
and the fragments stay for the final of `v0.15.2`. Before its tag, the hand-started nightly run of `test.yml` runs
on its commit and a lab round runs on CI's images of that commit, with the tag pushed only if both pass. The first
release commit, `c26a85ae`, was never tagged: its lab round found #984 and #986, and the candidate's release pull
request was made again on top of their fixes (#985, #987). The pull request after its tag adds
`deploy/platform/previous/0.15.2-rc.1.yaml` and keeps the branch at `0.15.2-dev` (after a candidate a patch of the
same release, the pull request after the tag keeps the value; the final of `v0.15.2` takes `0.15.2`).
The tag `v0.15.2-rc.1` is on `64db9ed8` (2026-12-16), a non-latest prerelease. That commit changes docs only, so its
push run of `docker.yml` built no image; the images of the lab round came from a `workflow_dispatch` of `docker.yml` on
the branch at that commit (49703437964, tag `dev-64db9ed`). Its push checks, the nightly run at the commit (49702946721)
and the tag's Docker (49714298613) and Helm (49714298636) runs succeeded on their first attempt, and the lab round
passed on two labs. The pull request after the tag is #990.
The `v0.15.2` release pull request, cut from that unchanged candidate, joins the fragments, moves the version lines and
the BOM's release from `0.15.2-dev` to `0.15.2`, and keeps all 41 previous BOMs; its code is the candidate's.
The tag `v0.15.2` is on `dbba52fe` (2026-12-16) and took Latest. Its push checks and the nightly run at the commit
(49725713188) succeeded on their first attempt; of the tag's runs, Docker (49738941895) succeeded on its first attempt
and Helm (49738941988) on its second, after its first stopped on a registry error while tagging the chart (`failed to
perform "Tag" on destination: ... not found`; the chart's manifest was there, its tag was not). The pull request after
the tag adds `deploy/platform/previous/0.15.2.yaml` and sets the branch and `PortalVersion` to `0.15.3-dev` (#993).

`v0.15.3-rc.1` is the first candidate of `v0.15.3`, on `release/v0.15`, cut with the owner's decision of 2026-12-16:
the release is the operator approval of the signed VM catalog (#995, the import gate and the serial reset), the
upstream-withdrawal refusals and the display-change audit (#998), the catalog decisions in the admin console (#1001),
the air-gapped upload and the mirror registry (#1002, #1004) and two x/net v0.64.0 dependency bumps (#996, #999),
with the release prep of the catalog floor. Its commit takes the BOM of the branch from `0.15.3-dev` to
`0.15.3-rc.1` with the pins of the branch, so against the branch the release line alone differs, and it raises the
compiled catalog serial floor (`internal/templateupdates/catalog_floor.go`) from `20261215154507` to
`20261216020216`, the serial of the current published, attestation-verified catalog v1 read with
`python3 images/vm_catalog.py floor` on `main`; the tag gate (`release_policy.py line`) refuses a tag whose floor is
still the placeholder, and the two goldens that carry the release label (`render-secrets`, `render-seed-argocd`)
follow. `PortalVersion` stays `0.15.3-dev` (the tag gate checks its `0.15.3` core). The app chart, the installer's
ProxCloud pin and `DEFAULT_VERSION` stay on `v0.15.2`, and no chart of the product differs from its newest tag, so
no chart tag is owed. Its `## [0.15.3-rc.1]` section of `CHANGELOG.md` and `docs/releases/v0.15.3-rc.1.md` are
written from the fragments, and the fragments stay for the final of `v0.15.3`. Before its tag, the hand-started
nightly run of `test.yml` runs on its commit and a lab round runs on CI's images of that commit, with the tag pushed
only if both pass; nothing of it had run on a lab when its pull request was opened. The pull request after its tag
adds `deploy/platform/previous/0.15.3-rc.1.yaml` and keeps the branch at `0.15.3-dev` (the final of `v0.15.3` takes
`0.15.3`). The tag `v0.15.3-rc.1` is on `7b018b1a` (2026-12-17), a non-latest prerelease; its tag's Docker
(50048441908) and Helm (50048441945) runs succeeded on their first attempt and five images at the tag pull anonymously.
The lab round of 2026-12-17 upgraded two QA portals from the v0.15.2-rc.1 commit to the candidate's commit and checked
the catalog `follow`, `pinned` and `off` modes, the refusal of a pin below the new floor `20261216020216`, and the
decision refusals on a built-in entry and on the air-gapped upload (below-floor 409, foreign bundle 409, current 200,
each audited); it ran no template import or smoke and had no managed-services platform. The pull request after the tag
is #1008.
The `v0.15.3` release pull request, cut from that unchanged candidate, joins the fragments, moves the version lines and
the BOM's release from `0.15.3-dev` to `0.15.3`, and keeps all 43 previous BOMs; its code is the candidate's.
The tag `v0.15.3` is on `1509d295` (2026-12-18) and took Latest. Its push checks and the nightly run at the commit
(50118787908) succeeded on their first attempt; of the tag's runs, Docker (50139664124) succeeded on its first attempt
and Helm (50139664511) on its second, after its first stopped on a registry error while tagging the chart (`failed to
perform "Tag" on destination: ... not found`; the chart's manifest was there, its tag was not), as on `v0.15.2`. The
pull request after the tag adds `deploy/platform/previous/0.15.3.yaml` and sets the branch and `PortalVersion` to
`0.15.4-dev` (#1010).

`v0.16.0-rc.1` is the first candidate of `v0.16.0`, the first minor cut with its release pull request at the cut: the
branch `release/v0.16` was made from `main` at `37d2f5ec`, which held every commit of `release/v0.15`, and `main` moved
on to `0.16.0-dev`. Its commit takes the BOM of the branch from `0.16.0-dev` to `0.16.0-rc.1`, with the pins of the
branch, so against the branch the release line alone differs. Against `0.15.3` the BOM moves Kubernetes 1.36.6 to
1.36.8 and its node image, `seed.k3s` to `v1.36.8+k3s1`, `images.kubeVip` v0.8.9 to v1.3.2, `tenantCharts.database`
`database-cluster` 0.5.2 to 0.5.3, adds `images.capmox` (`proxcloud-capmox:v0.9.2-pc.1`), moves `images.clusterctl`
to `v1.14.4-2`, and adds `barman-cloud` 0.8.1, `objectstore` and `objectstore-internal` (chart `rustfs` 1.0.7 from
`https://charts.rustfs.com`, server image `ghcr.io/rustfs/rustfs:1.0.7` by digest) and `services-gateway` 0.3.1. The
sandbox chart moves from 0.2.5 to 0.2.6 (#1038, the release pin of the chart fix of #857), whose warming deny-all policy Cilium accepts. No
chart of the product differs from its newest tag (`git diff` against `proxmox-kamaji-cluster-v0.1.21`,
`database-cluster-v0.5.3`, `proxcloud-platform-v0.1.4`, `proxcloud-sandbox-v0.2.6` and
`proxcloud-services-gateway-v0.3.1` prints nothing), so no chart tag is owed. Its `## [0.16.0-rc.1]` section of
`CHANGELOG.md` and `docs/releases/v0.16.0-rc.1.md` are written from the fragments, and the fragments stay for the
release. The compiled catalog serial floor stays `20261216020216`: it is not the placeholder and its serial is the
current published, attestation-verified catalog v1. `PortalVersion` stays `0.16.0-dev` (the tag gate checks its
`0.16.0` core). The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.15.3`. The candidate's
lab round ran on CI's images of its commit before the tag, and the hand-started nightly run of `test.yml` on its
commit: twenty rounds (50735540046), green on the first attempt. The tag `v0.16.0-rc.1` is on `0d3d6064`
(2026-12-21), a non-latest prerelease; its Docker (50756787546) and Helm (50756787679) runs succeeded on their first
attempt and the images are tagged `0.16.0-rc.1`. The lab round of 2026-12-21 ran on one lab on CI's images of the
candidate's commit: the portal upgraded from the 26779e10 commit; the platform was installed from the `0.16.0-rc.1`
BOM with object storage on (two RustFS 1.0.7 stores, the gateway with `tls.mode` `internal`, per-project backup
buckets), and the round checked object storage through the product (the refusal to turn it off with a bucket 409, a
1 GiB multipart upload through the gateway matching its sha256, key rotation, cross-project access denied 20/20 with
its control 20/20, the bucket quota refusing past 64 MiB, `/rustfs/admin` refused on 443, usage and the Check rows; the
node-reset drill, a store pod back after 250 s with objects intact, ran on the previous candidate 26779e10, whose
object store code is unchanged), and PostgreSQL backup with point-in-time restore into a new database (5 rows before T,
0 after T, the original 5/5). It ran no template import or smoke, and no move to or from `0.16.0-rc.1` on a lab. The
pull request after the tag is #1076; it adds `deploy/platform/previous/0.16.0-rc.1.yaml` and keeps the branch at
`0.16.0-dev`. The branch then took #1081 (the validation of enabled object-store claim settings on save and at apply
preflight, a product change: `internal/platformlife`, `internal/platform/admin/platform.go` and their tests) and #1084
(operator docs on the network and DNS of object storage, text only).

`v0.16.0` is the final of that minor, tagged without a second candidate. #1081 changed the product after the candidate's
tag (about 36 lines outside tests, docs and the BOM's release line), so
[the rule for a final](#a-patch-a-later-candidate-or-the-final) would ask for a second candidate. The owner waived it for
this release on 2026-12-22; the rule stays as it is for later releases. In its place the images built from the release
commit itself were drilled on the lab before the tag was pushed, and the tag was not to be pushed if that round failed.
The round of 2026-12-22 ran on one lab on CI's images of `255db01d` and passed:

- the portal upgraded from the candidate's build to these images, with the database unchanged;
- the platform plan from `0.16.0-rc.1` to `0.16.0` had one row, the release, record only, and the run succeeded;
- the claim validation of #1081 refused a create with sizes 0 and 70000 GiB and a storage profile other than `std` with
  `400` naming the three fields and saved nothing, and a plain save answered `200`;
- the nine object storage checks passed with full cleanup: the store's state, a tenant project with bucket and key, the
  off refusal `409`, a 1 GiB multipart upload matching its sha256 with a key rotation, cross-project access denied 20/20
  with its control 20/20, the bucket quota refusal, the admin paths refused on 443, usage, and the Check rows. The
  node-reset drill was not repeated;
- an on-demand PostgreSQL backup completed in about 10 seconds, and a point-in-time restore into a new database returned
  the five rows written before the chosen time and none of the five written after it.

The hand-started nightly run of `test.yml` on the commit, twenty rounds (50971367200), was green on its first attempt.
The tag `v0.16.0` is on `255db01d` (2026-12-22) and took Latest. The pull request after the tag (#1100) adds
`deploy/platform/previous/0.16.0.yaml` and sets the branch and `PortalVersion` to `0.16.1-dev`. The
`v0.16.0` release pull request joins the fragments, moves the version lines, the app chart and the installer pin, and the
BOM's release from `0.16.0-dev` to `0.16.0`, and keeps all 45 previous BOMs (through `0.16.0-rc.1`).

`v0.16.1` is a patch release cut from `release/v0.16` without a candidate, which
[the rule for a patch](#a-patch-a-later-candidate-or-the-final) allows. Its release commit takes the BOM of the branch
from `0.16.1-dev` to `0.16.1`, with the pins of `0.16.0`: the release line alone differs. Since the tag `v0.16.0` the
branch took the pull request after that tag (#1100), the fixes of object storage on a platform that already runs (#1116,
#1127, the operator console's Apply and Remove with object storage in #1161, and backups for the databases made before
the store in #1143), Keycloak 26.8.4 for CVE-2026-127227 (#1122), and fixes outside the platform: the kubeconfig answers
during a create (#1119, #1146), a bill's issue and due dates (#1120, #1150), the lines of a statement PDF (#1121), the
outstanding amount (#1118) and the note on invoice rounding (#1145).
The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` move to `0.16.1` / `v0.16.1`; `PortalVersion` stays
`0.16.1-dev` (the tag gate checks its `0.16.1` core) and the catalog serial floor stays `20261216020216`. The release pull
request joins the fragments and keeps all 46 previous BOMs (through `0.16.0`). The images built from the release commit
itself were to be drilled on the lab before the tag was pushed, and the tag was not to be pushed if that round failed.
The round on CI's images of `d69cf6e3`:

- the portal upgraded from a build of `0ea2c7be` to these images, Keycloak from 26.8.2 to 26.8.4;
- a Remove of a platform with both stores was refused with `409` without the approval, and succeeded with
  `deleteData: "delete the data"`;
- a platform was installed at BOM `0.16.1` without object storage, with a tenant project and a PostgreSQL database in
  it. Then object storage was enabled: the plan had the one row `object-store`, the run succeeded in about two minutes,
  and the existing project got the provider;
- the database offered backups and did not have them. `CREATE_BACKUP`, and `SET_BACKUP` without `enabled`, answered
  `409`. `SET_BACKUP` with `enabled: true` restarted it, away for 4.6 seconds with one instance. The first scheduled
  backup failed during that restart, as the notes say, and an on-demand backup completed in 3 seconds;
- a point-in-time restore into a new database returned the five rows written before the chosen time and none of the
  five written after it.

After the tag, one site ran the published images (2026-12-22): the portal moved from `v0.16.0` to `v0.16.1` (the API did
not answer for about 5 seconds, Keycloak for about 30), and one run moved its platform from BOM `0.16.0` to `0.16.1` and
built object storage in under 4 minutes, with a certificate from Let's Encrypt over DNS-01 at Cloudflare. No machine was
replaced.

The hand-started nightly run of `test.yml` on the commit: run 51069452908, twenty rounds, green on its first attempt.
The tag `v0.16.1` is on `d69cf6e3` (2026-12-22) and took Latest. The pull request after the tag (#1165) adds
`deploy/platform/previous/0.16.1.yaml` and sets the branch and `PortalVersion` to `0.16.2-dev`.

`v0.17.0-rc.1` is the first candidate of `v0.17.0`. Its commit is the first pull request into the release branch
`release/v0.17`, cut from `main` at `f664a70b`, which holds every commit of `release/v0.16`. It takes the BOM of the
branch from `0.17.0-dev` to `0.17.0-rc.1`, with the pins of the branch, so against the branch the release line alone
differs, and the three goldens that carry the release label (`render-secrets`, `render-seed-argocd`,
`render-databases-mariadb`) follow. Against `0.16.1` the BOM moves cert-manager v1.21.3 to v1.21.4 on both clusters,
`cilium` 1.18.16 to 1.19.12, `cnpg` 0.29.1 to 0.29.2, `proxmox-csi` 0.5.15 to 0.5.17, `kamaji-crds` and `kamaji`
26.11.2-edge to 26.12.4-edge and `kamaji-etcd` 0.18.1 to 0.19.0 with etcd v3.6.18; `images.clusterctl` to `v1.14.4-3`
and `images.capmox` to `v0.9.2-pc.2`; the product's own charts `proxmox-kamaji-cluster` 0.1.21 (tenant clusters) and
0.1.19 (`pc-platform`) to 0.2.1, `database-cluster` 0.5.3 to 0.6.2, `proxcloud-platform` 0.1.4 to 0.1.5,
`proxcloud-services-gateway` 0.3.1 to 0.3.3 and `proxcloud-sandbox` 0.2.6 to 0.2.7; and it adds `mariadb-operator`
26.10.2. Kubernetes, k3s, the node image, kube-vip and `barman-cloud` do not move. No chart tag is owed: `git diff`
against `proxmox-kamaji-cluster-v0.2.1`, `database-cluster-v0.6.2`, `proxcloud-platform-v0.1.5` and
`proxcloud-sandbox-v0.2.7` prints nothing, and against `proxcloud-services-gateway-v0.3.3` one address of the example
values and of a test, which no install renders. Its `## [0.17.0-rc.1]` section of `CHANGELOG.md` and
`docs/releases/v0.17.0-rc.1.md` are written from the fragments, and the fragments stay for the final. The compiled
catalog serial floor stays `20261216020216`: it is not the placeholder, and its serial is the current published,
attestation-verified catalog v1 (read on 2026-12-24). `PortalVersion` stays `0.17.0-dev` (the tag gate checks its
`0.17.0` core). The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` stay on `v0.16.1`. Before the tag,
the push runs of its commit, the hand-started nightly run of `test.yml` on it and a lab round on CI's images of it
have to pass; none of them had run when its pull request was opened. What ran on test sites are builds of `main`
before the cut: twenty-two platform upgrades from `0.16.1` to the end under load, one fresh install, one Remove and
power cuts of a machine of each kind ([managed-services.md](managed-services.md#what-stops-and-for-how-long)), the
last nine with the same pins. On its commit the push runs of `test.yml`, `docker.yml` and `security-scan.yml` and the
hand-started nightly run (51456091708) passed on their first attempt. A lab round on CI's images of that commit
(`dev-88a435a`) followed, on nine sites: each platform went from `0.16.1` to the candidate under load, and then the
clusters took cluster chart 0.2.1. All nine ended `succeeded`, two of them after the API was killed and the run cancelled
at several steps. On one site the portal database from before the upgrade was put back: the apply was refused with
`record_outdated`, and the upgrade, started again, went to the end. About 3,548,000 written records were compared and
none was missing or changed. No database write failed. On two sites short of processor time the API of the cluster
with one replica was away for 26 and 28.5 seconds while Cilium restarted, and on one of them a few requests to the one
with three replicas failed for up to 13.5 seconds; on a third site, also one of the slow ones, one write to a cluster with
three replicas got a `500`. Object storage was away for 3 to 13 seconds. The tag was pushed on 2026-12-24; its Docker run
(51471774422) and its Helm run (51471774414) were green. The pull request after its tag (#1241) adds
`deploy/platform/previous/0.17.0-rc.1.yaml` and sets the branch back to `0.17.0-dev`; `PortalVersion` stays there.

`v0.17.0` is the final of that minor, cut from its unchanged candidate: the branch since the tag `v0.17.0-rc.1` holds only
the pull request after that tag (#1241), so [the rule for a final](#a-patch-a-later-candidate-or-the-final) asks for no
second candidate. Its release commit takes the BOM of the branch from `0.17.0-dev` to `0.17.0`, with the pins of
`0.17.0-rc.1`: the release line alone differs, and the same three goldens follow. It changes no code of the product. The
release pull request joins the fragments, moves the app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` to
`0.17.0` / `v0.17.0`, and keeps all 48 previous BOMs (through `0.17.0-rc.1`). `PortalVersion` stays `0.17.0-dev` (the tag
gate checks its `0.17.0` core) and the catalog serial floor stays `20261216020216`. After the nine upgrades above the
images of the candidate's commit also ran, on test sites: a second `system` machine as the first change of machines after
the upgrade, three control plane machines replaced one by one for more memory, and the group `dbaas` autoscaled from 3 to
5 machines, once each ([managed-services.md](managed-services.md#machine-changes-after-the-upgrade)). On the published
images of the candidate twenty-one more upgrades from `0.16.1` ran under load on nine sites, all to the end: six interrupted
on purpose and four with an older portal database put back. Of about 4,396,000 records none was missing or changed, and no
database write on a new connection failed ([figures](releases/v0.17.0.md#on-the-published-images-of-the-candidate)). The push runs of
the release commit `b9d6fe06` were green (`docker.yml` 51509856206, `test.yml` 51509856216, `security-scan.yml`
51509856214), and the hand-started nightly run of `test.yml` on it (51509877918) was green on its first attempt. On CI's
images of that commit (`dev-b9d6fe0`), before the tag, six platforms on test sites moved to the BOM `0.17.0`:

- four from `0.17.0-rc.1`, a record-only upgrade: three in 16 to 35 seconds with no gap for customers, and one in about 3
  minutes on a host that was short of processor time;
- two straight from `0.16.1`, under load, both to the end. About 484,000 records were compared and none was missing or
  changed. No database write on a new connection failed. On one of the two, a site short of processor time, new requests
  to the API with one replica failed on and off for 34 seconds. Object storage was away for 4 and 17 seconds.

The tag `v0.17.0` is on that commit and was pushed on 2026-12-24. Its Docker run (51526224787) and its Helm run
(51526224751), both green; the Release was published at 06:33 UTC that day and is Latest. The run of `publish-update` it started failed with a `403`, because the update service was not reachable yet. The pull request after the tag (#1253) adds `deploy/platform/previous/0.17.0.yaml`
and sets the branch and `PortalVersion` to `0.17.1-dev`.

`v0.17.1` is a patch release cut from `release/v0.17` without a candidate, which
[the rule for a patch](#a-patch-a-later-candidate-or-the-final) allows. Its release commit takes the BOM of the branch
from `0.17.1-dev` to `0.17.1`. Every pin is that of `0.17.0`. Since the tag `v0.17.0` the branch took the pull request after that tag (#1253) and these fixes:

- the platform: slow sandbox template pulls (#1254), the warning when the `kamaji` machines are short of CPU (#1276), the memory of two
  Cluster API providers and the Helm values of the gateway listener (#1277), and what a run says it did (#1278);
- billing: a project of a provider that waits alone (#1255), whole-unit bills and unread figures (#1258), and the default billing
  configuration with its activation constraints (#1279);
- servers and storage: the content of LVM and LVM-thin stores (#1268) with a log line for each deleted disk (#1287), two Proxmox
  clusters in one project (#1288), the template's DNS servers (#1286), and the `409` for a snapshot delete that waits for replication (#1264);
- databases, Kubernetes and functions: whole numbers as sizes (#1262), the restore after a raised `max_connections` (#1274), autoscale
  refused on a platform's databases (#1292), the image of a node group (#1291), and a rollout settled on its own deployment (#1290);
- the rest: `make remove-node` (#1289), the reset mail (#1257), the operator session (#1266), messages that say what to do (#1256, #1270),
  lists, one replica and error pages in the consoles (#1275, #1281), and the `409` for a project that is being deleted (#1246).

The commit takes back the part of #1276 that gave hosted control planes and their etcd a CPU request: the chart source, its goldens and the
installer are those of `v0.17.0` in that point. The code that gives etcd its request stays and acts only under a BOM that pins cluster chart `0.2.2` or
later. The goldens that change are the three with the release's name. The app chart, the installer's ProxCloud pin and `DEFAULT_VERSION` move to `0.17.1` / `v0.17.1`; `PortalVersion` stays
`0.17.1-dev` (the tag gate checks its `0.17.1` core) and the catalog serial floor stays `20261216020216`. The release pull
request joins the fragments and keeps all 49 previous BOMs (through `0.17.0`).
Its images are the first whose portal signs the [update check](update-check.md): the images of `v0.17.0` had no key and sent nothing.

The push runs of the release commit `4e8dd82d` (#1310) were green (`docker.yml` 51661075792, `test.yml` 51661075826,
`security-scan.yml` 51661075789), and the hand-started twenty-fold run of `test.yml` on it (51661142614) was green on its
first attempt. Nine platforms on test sites moved from the BOM `0.17.0` to `0.17.1`, all under load:

- seven before CI's images of that commit existed, with a portal API built from its code: 386,299 records compared
  ([figures](releases/v0.17.1.md#the-code-of-the-release-commit-before-the-tag)), and an eighth in the same way afterwards:
  44,491 records. None was missing or changed;
- one on CI's images of that commit (`dev-4e8dd82`), before the tag: its portal (API, web and admin) and then its platform,
  to the end in about 100 seconds. No request of a customer failed. 28,066 records were compared and none was missing or
  changed.

The tag `v0.17.1` is on that commit and was pushed on 2026-12-24. Its Docker run (51675109889) and its Helm run
(51675109869) were both green; the Release was published at 22:19 UTC that day and is Latest. The run of `publish-update`
after them (51677452680) was green; after `v0.17.0` it had failed. The pull request after the tag (#1321) adds
`deploy/platform/previous/0.17.1.yaml` and sets the branch and `PortalVersion` to `0.17.2-dev`.

Not verified on a lab: anything on the published images of `v0.9.0` or `v0.9.1`, the move
of a platform from a candidate's BOM to that of `0.9.0`, and any move to that of `0.9.1`.
One production site moved its platform from the BOM of 0.8.0 to that of `0.9.0` on the
published images of `v0.9.0`
([managed-services.md](managed-services.md#upgrade-between-boms)). On the published images of
`v0.10.1` the lab moved its platform from the BOM `0.10.1-rc.2` to `0.10.1` (record only), and one
production site of one Proxmox node moved from `0.10.0` to `0.10.1`, both parts (2026-11-20). Not
verified either: the move to Kubernetes 1.36.6 from a BOM older than `0.10.0`, anything on the
published images of `v0.10.2`, any move to the BOM `0.10.2`, and the moves to it from `0.10.1-rc.1`
and `0.10.1-rc.2`; anything on the published images of `v0.11.0`, and any move to the BOM `0.11.0` (the
lab moved to `0.11.0-rc.1` and from it to `0.11.0-rc.2`, which have its pins); anything on the published
images of `v0.11.1`, and any move to the BOM `0.11.1` (the lab moved to `0.11.1-rc.1` and from each
candidate to the next up to `0.11.1-rc.5`, which have its pins); anything on the published images of `v0.12.0`,
and any move to the BOM `0.12.0` (the lab moved to `0.12.0-rc.1` and from each candidate to the next up to
`0.12.0-rc.3`, which has its pins), and `separate` beyond `register`; anything on the published images of
`v0.13.0`, and any move to the BOM `0.13.0` (the lab moved from `0.12.0` to `0.13.0-rc.1` and from it to
`0.13.0-rc.2`, which has its pins), and the upgrade from `v0.12.0` to the code of `v0.13.0-rc.2` on a lab; anything
on the published images of `v0.14.0`, and any move to the BOM `0.14.0` (the lab moved from `0.13.0` to `0.14.0-rc.1`,
which has its pins); anything on the published images of `v0.14.1`, and any move to the BOM `0.14.1` (the lab moved
from `0.14.0` to `0.14.1-rc.1`, which has its pins); anything on the published images of `v0.14.2`, and any move to
the BOM `0.14.2` when its pull request was opened; anything on the published images of `v0.14.3`, any move to the BOM
`0.14.3`, and image adoption on a platform with placement `shared` under sandbox chart 0.2.3, when its release commit
was prepared; anything of `v0.15.0-rc.1` and any move to the BOM `0.15.0-rc.1` when its pull request was opened; anything of `v0.16.0-rc.1` and any move to the BOM `0.16.0-rc.1` when its pull request was opened; anything of `v0.17.0-rc.1` and any move to the BOM `0.17.0-rc.1` when its pull request was opened (nine sites moved to it before its tag); anything on the images of `v0.17.0` and any move to the BOM `0.17.0` when its pull request was opened (six platforms moved to it before its tag, on CI's images of its commit); anything on the images of `v0.17.1` when its pull request was opened (one site moved its portal and its platform to it before its tag, on CI's images of its commit);
anything of `v0.15.0-rc.2` and any move to the BOM `0.15.0-rc.2` when its pull request was opened (the lab moved from
`0.14.3` to `0.15.0-rc.1`, which has its pins but the sandbox chart 0.2.4), a running sandbox through the move of the
sandbox chart to 0.2.4, and sandbox chart 0.2.5 on a cluster at that time; anything on the published images of
`v0.15.0`, a running sandbox through `node-setup`'s roll, and held requests through a `sandbox-proxy` roll made by a
BOM move. When the `v0.15.0` pull request opened, the move to BOM `0.15.0` had not run either. A lab later verified
that move from `0.15.0-rc.2` on CI's images of `a781b1f7`, with sandboxes off. Anything on the published images of
`v0.16.0`, and any move to the BOM `0.16.0` but the one from `0.16.0-rc.1` (on CI's images of `255db01d`), is not
verified either. The same holds for anything on the published images of `v0.16.1`, and for any move to the BOM `0.16.1`
but those of one site after its tag: its portal on the published images, and its platform from `0.16.0`. Anything on
the published images of `v0.17.0`, and any move to the BOM `0.17.0` but the six above and five more from `0.16.1` under load, is not verified either.
The same holds for anything on the published images of `v0.17.1`, and for any move to the BOM `0.17.1` but the nine above and
two from `0.16.1` with an earlier build of the branch.

## Previous BOMs

A platform records the BOM that installed it by the sha256 of the BOM file, and
an apply on it runs with that BOM. A release therefore carries, next to its own
BOM, the BOM of each earlier release back to `0.8.0`, as
`deploy/platform/previous/<release>.yaml` (`deploy/embed.go`,
`platformlife.Previous`). Without the file of a release, the next release
refuses every apply on the platforms that release installed
(`bom_unsupported`). A release's own `release:` line makes its BOM another file
than the one before it, so this holds for a patch release that changes no pin
too.

After each release tag `vX.Y.Z` (and each candidate tag, [Release candidates](#release-candidates)), in the pull request that sets the BOM of
the release branch back to `-dev` (up to `v0.14.0`: of `main`; `main` gets the file by the forward merge):

1. Copy the BOM of the tag, byte for byte:
   `git show vX.Y.Z:deploy/platform/platform-bom.yaml > deploy/platform/previous/X.Y.Z.yaml`.
   Do not edit it afterwards, comments included: the hash is the key.
2. Add its hash (`sha256sum deploy/platform/previous/X.Y.Z.yaml`) to
   `previousSHA256` in `internal/platformlife/bom_test.go`.
3. Write its goldens:
   `go test ./internal/platformlife -run TestRenderGoldenOfPreviousBOMs -update`.
   Each new file under `testdata/previous/X.Y.Z/` must equal the file of the
   same name under `internal/platformlife/testdata/` at the tag (`git show
   vX.Y.Z:internal/platformlife/testdata/<name> | cmp - <new file>`). A
   difference means a renderer changed since the tag and this build would
   change that platform at its next apply.

What holds the procedure:

- `TestEveryReleaseHasItsPreviousBOM` fails when `CHANGELOG.md` lists a release
  or a release candidate from 0.8.0 on, other than the one the current BOM names, without its file. It
  reads the changelog, not the tags: a release without a changelog section is
  not seen.
- `TestPreviousBOMsAreUnchanged` compares each file with its recorded hash and
  fails on a release it has no hash for, a `-dev` one included. The script test
  `test_the_previous_boms_parse_and_are_releases` checks that no previous BOM is
  a `-dev` one and that each file is named after its release.
- `bom-verify.yml` (pull requests that touch `deploy/platform/**`, weekly) and
  the `bom-verify` job of `docker.yml` on a `v*` tag run `bom_verify.py
  --release --bom` on each previous BOM: an apply on an installed platform pulls
  by these pins, so a release whose images carry a previous BOM with a pin that
  is no longer served is not built. `helm.yml` checks the current BOM only. A
  chart version that a previous BOM pins must stay in the
  [chart mirror](#chart-mirror) and a VM image it pins must stay published,
  also after `charts-mirror.yaml` and the current BOM moved on.

Only releases are kept. A `dev-<sha>` build of `main` installs with a `-dev` BOM
that no later build carries, so its platform is refused after an upgrade
([managed-services.md](managed-services.md#not-implemented-yet)). No file has
been removed yet; when one is, the platforms of that release are refused again,
so it needs a release note.

The previous BOMs are `0.8.0`, `0.8.1`, `0.8.2`, `0.9.0-rc.1`, `0.9.0-rc.2`, `0.9.0`, `0.9.1`, `0.10.0-rc.1`, `0.10.0`, `0.10.1-rc.1`, `0.10.1-rc.2`, `0.10.1`, `0.10.2-rc.1`, `0.10.2`, `0.11.0-rc.1`, `0.11.0-rc.2`, `0.11.0`, `0.11.1-rc.1`, `0.11.1-rc.2`, `0.11.1-rc.3`, `0.11.1-rc.4`, `0.11.1-rc.5`, `0.11.1`, `0.12.0-rc.1`, `0.12.0-rc.2`, `0.12.0-rc.3`, `0.12.0`, `0.13.0-rc.1`, `0.13.0-rc.2`, `0.13.0`, `0.14.0-rc.1`, `0.14.0`, `0.14.1-rc.1`, `0.14.1`, `0.14.2`, `0.14.3`, `0.15.0-rc.1`, `0.15.0-rc.2`, `0.15.0`, `0.15.1`, `0.15.2-rc.1`, `0.15.2`, `0.15.3-rc.1`, `0.15.3`, `0.16.0-rc.1`, `0.16.0`, `0.16.1`, `0.17.0-rc.1`, `0.17.0` and `0.17.1`. `0.8.0` was added by hand from its tag
(sha256 `8eb874987d3bbaf55f309295ee241ec320c0cf9e0805b3bd1812ef908b6600c6`, the
value a platform installed by v0.8.0 records). `0.8.1` is the first one the
procedure above added (sha256
`a635bd88d3c39baf5519344088a6fed8dad8cb2b3c2d324655753e8ec55719b3`): it was
copied from the release commit of `v0.8.1` (`aad9fb46`), which the tag is put
on, before the tag existed, and its goldens equal those of that commit and
differ from the 0.8.0 ones in the release label only. `bom_verify.py --release`
printed `all pins match` on both on 2026-11-18.

The tag `v0.8.1` is on that commit: `git show v0.8.1:deploy/platform/platform-bom.yaml | sha256sum`
gives the hash above (checked on 2026-11-18).

`0.8.2` was added the same way (sha256
`a10baf0bef4f33ebff26cb87315259a6cf886c8ffe00b79dc24e2bed4ed6540b`): it was
copied from the release commit of `v0.8.2` (`ed4b94ec`), which the tag is put
on, before the tag existed, and its goldens equal those of that commit and
differ from the 0.8.1 ones in the release label only. `bom_verify.py --release`
printed `all pins match` on the three previous BOMs on 2026-11-18. The tag
`v0.8.2` is on that commit: `git show v0.8.2:deploy/platform/platform-bom.yaml | sha256sum`
gives the hash above (checked on 2026-11-19).

`0.9.0-rc.1` is the first previous BOM of a release candidate, and the first
whose pins differ from those of `0.8.0`: cluster chart 0.1.14 and platform
chart 0.1.3 (sha256
`731ffb6217aefd5dcca55085d8de47f60968afa37ec951830b6d3eb50bc75af8`). It was
copied from the tag `v0.9.0-rc.1` (`eee7b3dc`), after the tag existed:
`git show v0.9.0-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.8.2 ones in the release label and in the versions of the
two charts. `bom_verify.py --release` printed `all pins match` on the four
previous BOMs on 2026-11-19.

`0.9.0-rc.2` has the pins of `0.9.0-rc.1` (sha256
`bd512541501290813d841c7ac0338ca59a41c86768b3856b51f90db20dcc7808`). It was
copied from the tag `v0.9.0-rc.2` (`8906fa93`), after the tag existed:
`git show v0.9.0-rc.2:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.9.0-rc.1 ones in the release label only.
`bom_verify.py --release` printed `all pins match` on the five previous BOMs on
2026-11-19.

`0.9.0` has the pins of the two candidates (sha256
`ca7140045f0bf3951b66a371b22a683ab54ec063ccf9b73562285f4238aa442d`). It was
copied from the tag `v0.9.0` (`ed82439a`), after the tag existed:
`git show v0.9.0:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.9.0-rc.2 ones in the release label only.
`bom_verify.py --release` printed `all pins match` on the six previous BOMs on
2026-11-19.

`0.9.1` has the pins of `0.9.0` (sha256
`a9bbf835402a2fd4e13992ff389856c5be527498588f8e0a6bb0760a664ca2cd`). It was
copied from the tag `v0.9.1` (`5ceca5e0`), after the tag existed:
`git show v0.9.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.9.0 ones in the release label only.
`bom_verify.py --release` printed `all pins match` on the seven previous BOMs on
2026-11-19.

`0.10.0-rc.1` is the first previous BOM whose pins are those of `main` and not of
an older release (sha256
`d43dc17287bebc9ea097acbcc4f3db9a37f1957eeed488ce071b6de5c1dd0412`): cluster
chart 0.1.15 and database chart 0.5.2, where `0.9.1` has 0.1.14 and 0.5.1. It was
copied from the tag `v0.10.0-rc.1` (`12492cb2`), after the tag existed:
`git show v0.10.0-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`).
`bom_verify.py --release` printed `all pins match` on the eight previous BOMs on
2026-11-20. The files under `previous/` are read in the order of their names, and
`0.10.0-rc.1` sorts before `0.8.0`: a test that needs the oldest BOM asks for
`0.8.0` by its release or its hash, not for the first file.

`0.10.0` has the pins of `0.10.0-rc.1` (sha256
`721b9992f2663c033cae4eed431511686c6178e3ea520c61ea3945aa07199817`). It was
copied from the tag `v0.10.0` (`8797f8ac`), after the tag existed:
`git show v0.10.0:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.10.0-rc.1 ones in the release label only.
`bom_verify.py --release` printed `all pins match` on the nine previous BOMs on
2026-11-20. It sorts before `0.8.0` too.

`0.10.1-rc.1` is the first previous BOM with other Kubernetes pins than the ones
before it: k3s `v1.36.6+k3s1`, Kubernetes 1.36.6 and its node image (sha256
`3065954af13509552321c91c693a07e45bfa767344f39a9c0b890d27297b0621`). It was
copied from the tag `v0.10.1-rc.1` (`dd14e17c`), after the tag existed:
`git show v0.10.1-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`).
`bom_verify.py --release` printed `all pins match` on the ten previous BOMs on
2026-11-20. It sorts before `0.8.0` too. It keeps cert-manager v1.20.2 and
Cilium 1.18.16 on Kubernetes 1.36, outside the versions their own documents
list: accepted as "to be proven by the lab drill", and not proven yet. The BOM
on `main` moves cert-manager to v1.21.3, which lists 1.36 (2026-11-21).

`0.10.1-rc.2` has the Kubernetes pins of `0.10.1-rc.1` and cluster chart 0.1.16
where that one has 0.1.15, for `pc-platform` and for `tenantCharts.kubernetes`
(sha256 `14acba7b0d7ae05bda488066eb2f1699f73139bc78ae44df824a758e587d17bd`). It was
copied from the tag `v0.10.1-rc.2` (`ef44cdaf`), after the tag existed:
`git show v0.10.1-rc.2:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`).
`bom_verify.py --release` printed `all pins match` on the eleven previous BOMs
on 2026-11-21. It sorts before `0.8.0` too. An installation whose machines are
being replaced toward `0.10.1-rc.1` records it as its target after a Retry on
the candidate's build, so a later build needs this file to go on with it.

`0.10.1` has the pins of `0.10.1-rc.2` (sha256
`aec05ea60e6bfd12d73bab3d45a6a2aae8a3f62f3a41d3f43737aa8ef1d74e3b`). It was
copied from the tag `v0.10.1` (`7cb4bee0`), after the tag existed:
`git show v0.10.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.10.1-rc.2 ones in the release label only.
`bom_verify.py --release` printed `all pins match` on the twelve previous BOMs
on 2026-11-21. It sorts before `0.8.0` too. An installation whose machines are
being replaced toward `0.10.1-rc.1` or `0.10.1-rc.2` records `0.10.1` as its
target after a Retry on the release's build, so a later build needs this file to
go on with it.

`0.10.2-rc.1` has the pins `main` had before its tag, those of `0.10.1` but
cert-manager v1.21.3 (sha256
`76140de70df83ee767c07b7b2e63893feaf2ef4bed95b4cbdf58ba8973e38a6a`). It was
copied from the tag `v0.10.2-rc.1` (`e0eb3b78`), after the tag existed:
`git show v0.10.2-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.10.1 ones in the release label and the seed's cert-manager
`targetRevision` (v1.21.3) only. `bom_verify.py --release` printed `all pins
match` on the thirteen previous BOMs on 2026-11-21. It sorts before `0.8.0` too.
A platform moved to it (the candidate's drill) records it, so a later build needs
this file to go on with that platform.

`0.10.2` has the pins of `0.10.2-rc.1` (sha256
`78dbc9a79150ea71d77d460e8679ba94d1d7484c82e6f6bdcbcbf4560cdf3dee`). It was
copied from the tag `v0.10.2` (`4d83e6be`), after the tag existed:
`git show v0.10.2:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.10.2-rc.1 ones in the release label only.
`bom_verify.py --release` printed `all pins match` on the fourteen previous BOMs
on 2026-11-21. It sorts before `0.8.0` too. A platform installed by `v0.10.2` or
moved to its BOM records it, so a later build needs this file to go on with that
platform.

`0.11.0-rc.1` has the pins `main` had before its tag, those of `0.10.2` but
`tenantCharts.kubernetes`, cluster chart 0.1.17 (sha256
`ca2313a651ccc9c99b37fd1c6d54d1ce09eb9220b3be74c4a70aa930f740a26d`). It was
copied from the tag `v0.11.0-rc.1` (`8164d6ee`), after the tag existed:
`git show v0.11.0-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.10.2 ones in the release label and the Kubernetes
provider's `chartVersion` (0.1.17) only. `bom_verify.py --release` printed `all
pins match` on the fifteen previous BOMs on 2026-11-21. It sorts before `0.8.0`
too. A platform moved to it (the candidate's drill) records it, so a later build
needs this file to go on with that platform.

`0.11.0-rc.2` has the pins of `0.11.0-rc.1` (sha256
`1c31634d18e5888d0974cf34e6b06c7bc6563c0d9035b326cc0e70ac41e72705`). It was
copied from the tag `v0.11.0-rc.2` (`82759e1a`), after the tag existed:
`git show v0.11.0-rc.2:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.11.0-rc.1 ones in the release label only.
`bom_verify.py --release` printed `all pins match` on the sixteen previous BOMs
on 2026-11-22. It sorts before `0.8.0` too. A platform moved to it (the second
drill of the candidate) records it, so a later build needs this file to go on
with that platform.

`0.11.0` has the pins of `0.11.0-rc.2` (sha256
`d8e37db2fd204a6a58a4d6357f4c54bb6dccc82de52430340f2c8c7ca0e0d7ff`). It was
copied from the tag `v0.11.0` (`a20575cb`), after the tag existed:
`git show v0.11.0:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.11.0-rc.2 ones in the release label only.
`bom_verify.py --release` printed `all pins match` on the seventeen previous BOMs
on 2026-11-22. It sorts before `0.8.0` too. A platform installed by `v0.11.0` or
moved to its BOM records it, so a later build needs this file to go on with that
platform.

`0.11.1-rc.1` has the pins of `0.11.0` but `tenantCharts.kubernetes`, 0.1.19
(sha256 `2d96e6c616ec26f0263e94b190f7d10936645fa6d184bb789d9870518b4248ee`). It was
copied from the tag `v0.11.1-rc.1` (`e799d655`), after the tag existed:
`git show v0.11.1-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.11.0 ones in the release label and, in the providers
golden, in the cluster chart's version.
`bom_verify.py --release` printed `all pins match` on the eighteen previous BOMs
on 2026-11-23.
It sorts before `0.8.0` too. A platform moved to it (the drill of the candidate)
records it, so a later build needs this file to go on with that platform.

`0.11.1-rc.2` has the pins of `0.11.1-rc.1`: the two files differ in the release
line alone (sha256 `b66f6e7f3f96efa724393abc2f070fedbf4c2fcf1ef79ce6411d933a38944073`). It was
copied from the tag `v0.11.1-rc.2` (`da92b501`), after the tag existed:
`git show v0.11.1-rc.2:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.11.1-rc.1 ones in the release alone: its label and, in the
seed golden, the one description that names it.
`bom_verify.py --release` printed `all pins match` on the nineteen previous BOMs
on 2026-11-24.
It sorts before `0.8.0` too. A platform moved to it (the drill of the candidate
moved one lab's platform to it from `0.11.1-rc.1`) records it, so a later build
needs this file to go on with that platform.

`0.11.1-rc.3` has the pins of `0.11.1-rc.1` and `0.11.1-rc.2`: the files differ in the release
line alone (sha256 `b9d119c59162ce75956bfb43a251915aaac6d8eee577944292be5434bbe3d581`). It was
copied from the tag `v0.11.1-rc.3` (`f8d30482`), after the tag existed:
`git show v0.11.1-rc.3:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.11.1-rc.2 ones in the release alone: its label and, in the
seed golden, the one description that names it.
`bom_verify.py --release` printed `all pins match` on the twenty previous BOMs
on 2026-11-24.
It sorts before `0.8.0` too. A platform moved to it (the drill of the candidate
moved one lab's platform to it from `0.11.1-rc.2`) records it, so a later build
needs this file to go on with that platform.

`0.11.1-rc.4` has the pins of `0.11.1-rc.1`, `0.11.1-rc.2` and `0.11.1-rc.3`: the files differ in
the release line alone (sha256 `60c0281bd9723cb15585e92cc9087e05680798943c538d95044af77257f51222`). It was
copied from the tag `v0.11.1-rc.4` (`a017132e`), after the tag existed:
`git show v0.11.1-rc.4:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.11.1-rc.3 ones in the release alone: its label and, in the
seed golden, the one description that names it.
`bom_verify.py --release` printed `all pins match` on the twenty-one previous BOMs
on 2026-11-25.
It sorts before `0.8.0` too. A platform moved to it (the drill of the candidate
moved one lab's platform to it from `0.11.1-rc.3`) records it, so a later build
needs this file to go on with that platform.

`0.11.1-rc.5` has the pins of `0.11.1-rc.1`, `0.11.1-rc.2`, `0.11.1-rc.3` and `0.11.1-rc.4`: the files
differ in the release line alone (sha256 `a28b54343f999674a2ca0e53b255312845cb190a78f5570dbaeaadcc7e8d9000`). It was
copied from the tag `v0.11.1-rc.5` (`a7e3c8df`), after the tag existed:
`git show v0.11.1-rc.5:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.11.1-rc.4 ones in the release alone: its label and, in the
seed golden, the one description that names it.
`bom_verify.py --release` printed `all pins match` on the twenty-two previous BOMs
on 2026-11-25.
It sorts before `0.8.0` too. A platform moved to it (the drill of the candidate
moved one lab's platform to it from `0.11.1-rc.4`) records it, so a later build
needs this file to go on with that platform.

`0.11.1` has the pins of `0.11.1-rc.5` (sha256
`b04cdabce8ffd004309fbb2e34ffe1a9871648db103553b4badc5bd17be69172`). It was
copied from the tag `v0.11.1` (`9968956a`), after the tag existed:
`git show v0.11.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.11.1-rc.5 ones in the release alone: its label and, in the
seed golden, the one description that names it.
`bom_verify.py --release` printed `all pins match` on the twenty-three previous BOMs
on 2026-11-26. It sorts before `0.8.0` too. No platform is on it yet: a platform
installed by `v0.11.1` or moved to its BOM records it, so a later build needs this
file to go on with that platform.

`0.12.0-rc.1` has the pins of `0.11.1` but two: the platform's own cluster chart,
0.1.19 where `0.11.1` has 0.1.16, and the component `sandbox`, the first kept BOM
that names it (sha256
`19671c44e78f4888cb06a277bfd1a655b7d3622bb7f8e640f9c6b256f47479a1`). It was
copied from the tag `v0.12.0-rc.1` (`18db7d78`), after the tag existed:
`git show v0.12.0-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.11.1 ones in the release (its label and, in the seed
golden, the one description that names it) and in the cluster chart's version in
the seed golden. They are the render of an installation without sandboxes, as
the goldens of the BOM on `main` are (`BOM.For`): no Application of the sandbox
chart is in them, and `TestRenderGoldenOfPreviousBOMs` renders every previous
BOM that way. No golden holds what this BOM renders with `spec.sandbox`.
`bom_verify.py --release` printed `all pins match` on the twenty-four previous BOMs
on 2026-11-26. It sorts before `0.8.0` too. A platform moved to it (the drill of
the candidate) records it, so a later build needs this file to go on with that
platform, and it was the one kept BOM on which `spec.sandbox` is taken
(`TestSandboxIsOffered`) until `0.12.0-rc.2` was kept.

`0.12.0-rc.2` has the pins of `0.12.0-rc.1`, the sandbox chart among them: the
two files differ in the `release` line alone (sha256
`f45d5dd6e516798a5d178b01f81dd74dea4ec6df409eab1ceae8b99fd72c48a5`). It was
copied from the tag `v0.12.0-rc.2` (`93a1aa40`), after the tag existed:
`git show v0.12.0-rc.2:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.12.0-rc.1 ones in the release alone (its label and, in the
seed golden, the one description that names it). They are the render of an
installation without sandboxes, as those are. `bom_verify.py --release` printed
`all pins match` on the twenty-five previous BOMs on 2026-11-27. It sorts before
`0.8.0` too. A platform moved to it (the second drill) records it, so a later
build needs this file to go on with that platform, and `spec.sandbox` is taken on
it as on `0.12.0-rc.1` (`TestSandboxIsOffered`).

`0.12.0-rc.3` has the pins of `0.12.0-rc.2` but one: `tenantCharts.kubernetes`,
cluster chart 0.1.20 where `0.12.0-rc.2` has 0.1.19 (sha256
`7aac11c48e3baa3336d602f873fd97ac77abc92f6237e484086265cdd081f7f3`). The two
files differ in the `release` line, that pin and the two comment lines that say
why `separate` needs it. It was copied from the tag `v0.12.0-rc.3` (`6c5af32c`),
after the tag existed: `git show v0.12.0-rc.3:deploy/platform/platform-bom.yaml |
sha256sum` gives that hash. Its goldens equal the current goldens at the tag,
file for file (`cmp`), and differ from the 0.12.0-rc.2 ones in the release (its
label and, in the seed golden, the one description that names it) and in the
tenant chart's version in the providers golden. They are the render of an
installation without sandboxes, as those are. `bom_verify.py --release` printed
`all pins match` on the twenty-six previous BOMs on 2026-11-29. It sorts before
`0.8.0` too. A platform moved to it (the third drill) records it, so a later
build needs this file to go on with that platform. `spec.sandbox` is taken on it
in both placements: it is the first kept BOM whose tenant chart lets the sandbox
cluster of `separate` come up, where `0.12.0-rc.1` and `0.12.0-rc.2` are refused
`separate` (`TestSandboxIsOffered`).

`0.12.0` has the pins of `0.12.0-rc.3` (sha256
`ef656edb1f3a719b8b7e3654b88d08320464f8e08c3b2ddd2c40141dcdefec21`). It was
copied from the tag `v0.12.0` (`4589db5b`), after the tag existed:
`git show v0.12.0:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.12.0-rc.3 ones in the release alone: its label and, in the
seed golden, the one description that names it. They are the render of an
installation without sandboxes, as those are. `bom_verify.py --release` printed
`all pins match` on the twenty-seven previous BOMs on 2026-11-29. It sorts before
`0.8.0` too. No platform is on it yet: a platform installed by `v0.12.0` or moved
to its BOM records it, so a later build needs this file to go on with that
platform. `spec.sandbox` is taken on it in both placements, as on `0.12.0-rc.3`
(`TestSandboxIsOffered`).

`0.13.0-rc.1` has the pins of `0.12.0` but the sandbox chart: `proxcloud-sandbox`
0.2.1 with `upgradeFrom: ["0.1.0"]`, where `0.12.0` has 0.1.0 (sha256
`8967c5a66f340c3ac17f0c99fb9f26133f2f33d3e723d599a757a6ee8470aa65`). The two
files differ in the `release` line, that chart line, the `upgradeFrom` line and
the comment lines that say what functions need. It was copied from the tag
`v0.13.0-rc.1` (`bae063bc`), after the tag existed:
`git show v0.13.0-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.12.0 ones in the release alone: its label and, in the
seed golden, the one description that names it. They are the render of an
installation without sandboxes, as those are, so no sandbox chart is in them.
`bom_verify.py --release` printed `all pins match` on the twenty-eight previous
BOMs on 2026-12-01. It sorts before `0.8.0` too. A platform moved to it (the
candidate's drill) records it, so a later build needs this file to go on with
that platform. `spec.sandbox` is taken on it in both placements, as on `0.12.0`
(`TestSandboxIsOffered`), and it is the one kept BOM under which
`spec.sandbox.functions` is taken (placement `shared`;
`TestFunctionsNeedTheChartThisBuildPins`).

`0.13.0-rc.2` has the pins of `0.13.0-rc.1` but the sandbox chart:
`proxcloud-sandbox` 0.2.2 with `upgradeFrom: ["0.1.0", "0.2.1"]`, where
`0.13.0-rc.1` has 0.2.1 with `upgradeFrom: ["0.1.0"]` (sha256
`4a79937bdb709bd4927ead6045c8574ee3f42de3f62123446a78200debf4d913`). The two
files differ in the `release` line, that chart line, the `upgradeFrom` line and
one comment line on what 0.2.2 adds. It was copied from the tag
`v0.13.0-rc.2` (`031a494f`), after the tag existed:
`git show v0.13.0-rc.2:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.13.0-rc.1 ones in the release alone: its label and, in the
seed golden, the one description that names it. They are the render of an
installation without sandboxes, as those are, so no sandbox chart is in them.
`bom_verify.py --release` printed `all pins match` on the twenty-nine previous
BOMs on 2026-12-02. It sorts before `0.8.0` too. A platform moved to it (the
candidate's drill) records it, so a later build needs this file to go on with
that platform. `spec.sandbox` is taken on it in both placements, as on
`0.13.0-rc.1` (`TestSandboxIsOffered`), and it and `0.13.0-rc.1` are the two
kept BOMs under which `spec.sandbox.functions` is taken (placement `shared`;
`TestFunctionsNeedTheChartThisBuildPins`).

`0.13.0` has the pins of `0.13.0-rc.2` (sha256
`f91f03580b9d6b881f13c90b468eb5026ac4c7badaa3f402dca2a8b5d6e69d88`). The two
files differ in the `release` line alone. It was copied from the tag `v0.13.0`
(`4171804d`), after the tag existed:
`git show v0.13.0:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.13.0-rc.2 ones in the release alone: its label and, in the
seed golden, the one description that names it. They are the render of an
installation without sandboxes, as those are, so no sandbox chart is in them.
`bom_verify.py --release` printed `all pins match` on the thirty previous BOMs on
2026-12-03. It sorts before `0.8.0` too. A platform installed by `v0.13.0` or
moved to its BOM records it, so a later build needs this file to go on with that
platform. `spec.sandbox` is taken on it in both placements, as on `0.13.0-rc.2`
(`TestSandboxIsOffered`), and it, `0.13.0-rc.2` and `0.13.0-rc.1` are the three
kept BOMs under which `spec.sandbox.functions` is taken (placement `shared`;
`TestFunctionsNeedTheChartThisBuildPins`).

`0.14.0-rc.1` has the pins of `0.13.0` (sha256
`9c4f1deed8d39da732cb6e1a519de633bd4fd3102d8c67bcd1622b86459e16bc`). The two
files differ in the `release` line alone. It was copied from the tag
`v0.14.0-rc.1` (`ea92e2df`; the BOM there is the blob of the candidate's commit
`24919de5`), after the tag existed:
`git show v0.14.0-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.13.0 ones in the release alone: its label and, in the
seed golden, the one description that names it. They are the render of an
installation without sandboxes, as those are, so no sandbox chart is in them.
`bom_verify.py --release` printed `all pins match` on the thirty-one previous
BOMs on 2026-12-04. It sorts before `0.8.0` too. A platform moved to it (the
candidate's drill) records it, so a later build needs this file to go on with
that platform. `spec.sandbox` is taken on it in both placements, as on `0.13.0`
(`TestSandboxIsOffered`), and it, `0.13.0`, `0.13.0-rc.2` and `0.13.0-rc.1` are
the four kept BOMs under which `spec.sandbox.functions` is taken (placement
`shared`; `TestFunctionsNeedTheChartThisBuildPins`).

`0.14.0` has the pins of `0.14.0-rc.1` (sha256
`1c63049c158fb370ff9a2312b6c3d75e3d585ae45c79406a5f7237b49fae1e75`). The two
files differ in the `release` line alone. It was copied from the tag `v0.14.0`
(`efe21fdc`), after the tag existed:
`git show v0.14.0:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.14.0-rc.1 ones in the release alone: its label and, in the
seed golden, the one description that names it. They are the render of an
installation without sandboxes, as those are, so no sandbox chart is in them.
`bom_verify.py --release` printed `all pins match` on it on 2026-12-04, as on the
thirty-one previous BOMs before it on the release commit. It sorts before `0.8.0`
too. A platform installed by `v0.14.0` or moved to its BOM records it, so a later
build needs this file to go on with that platform. `spec.sandbox` is taken on it
in both placements, as on `0.14.0-rc.1` (`TestSandboxIsOffered`), and it,
`0.14.0-rc.1`, `0.13.0`, `0.13.0-rc.2` and `0.13.0-rc.1` are the five kept BOMs
under which `spec.sandbox.functions` is taken (placement `shared`;
`TestFunctionsNeedTheChartThisBuildPins`).

`0.14.1-rc.1` has the pins of `0.14.0` but the platform chart, 0.1.4 on `capi`,
`capi-tenant` and `platform` (sha256
`32d9dcbe07439dc1462d91ea4f428a023efcf40a397e47e8bda96466647a0b4a`). The two
files differ in the `release` line and in those three chart lines with their
`upgradeFrom`. It was copied from the tag `v0.14.1-rc.1` (`56cdda11`, on
`release/v0.14`), after the tag existed:
`git show v0.14.1-rc.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.14.0 ones in the release (its label and, in the seed
golden, the one description that names it) and in the platform chart's
`targetRevision`, 0.1.4, on its three Applications. They are the render of an
installation without sandboxes, as those are, so no sandbox chart is in them.
`bom_verify.py --release` printed `all pins match` on it on 2026-12-06, as on the
thirty-two previous BOMs before it. It sorts before `0.8.0` too. A platform moved
to it (the candidate's drill) records it, so a later build needs this file to go
on with that platform. `spec.sandbox` is taken on it in both placements, as on
`0.14.0` (`TestSandboxIsOffered`), and it, `0.14.0`, `0.14.0-rc.1`, `0.13.0`,
`0.13.0-rc.2` and `0.13.0-rc.1` are the six kept BOMs under which
`spec.sandbox.functions` is taken (placement `shared`;
`TestFunctionsNeedTheChartThisBuildPins`).

`0.14.1` has the pins of `0.14.1-rc.1` (sha256
`13a219725c78ab644e3d24f6c5195dc1121db3d48a514a50157bfa76a3984ac5`). The two
files differ in the `release` line alone. It was copied from the tag `v0.14.1`
(`8e5c0c88`, on `release/v0.14`), after the tag existed:
`git show v0.14.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.14.1-rc.1 ones in the release alone: its label and, in the
seed golden, the one description that names it. They are the render of an
installation without sandboxes, as those are, so no sandbox chart is in them.
`bom_verify.py --release` printed `all pins match` on it on 2026-12-06, as on the
thirty-three previous BOMs before it. It sorts before `0.8.0` too. A platform
installed by `v0.14.1` or moved to its BOM records it, so a later build needs this
file to go on with that platform. `spec.sandbox` is taken on it in both
placements, as on `0.14.1-rc.1` (`TestSandboxIsOffered`), and it, `0.14.1-rc.1`,
`0.14.0`, `0.14.0-rc.1`, `0.13.0`, `0.13.0-rc.2` and `0.13.0-rc.1` are the seven
kept BOMs under which `spec.sandbox.functions` is taken (placement `shared`;
`TestFunctionsNeedTheChartThisBuildPins`).

`0.14.2` has the pins of `0.14.1` (sha256
`87c6a5e00e868c153697d1265f207117873b9f0d1ab03e0f8d01f4d06e552877`). The two
files differ in the `release` line alone. It was copied from the tag `v0.14.2`
(`76240416`, on `release/v0.14`), after the tag existed:
`git show v0.14.2:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.14.1 ones in the release alone: its label and, in the
seed golden, the one description that names it. They are the render of an
installation without sandboxes, as those are, so no sandbox chart is in them.
`bom_verify.py --release` printed `all pins match` on it on 2026-12-07, as on the
thirty-four previous BOMs before it. It sorts before `0.8.0` too. A platform
installed by `v0.14.2` or moved to its BOM records it, so a later build needs this
file to go on with that platform. `spec.sandbox` is taken on it in both
placements, as on `0.14.1` (`TestSandboxIsOffered`), and it, `0.14.1`,
`0.14.1-rc.1`, `0.14.0`, `0.14.0-rc.1`, `0.13.0`, `0.13.0-rc.2` and `0.13.0-rc.1`
are the eight kept BOMs under which `spec.sandbox.functions` is taken (placement
`shared`; `TestFunctionsNeedTheChartThisBuildPins`).

`0.14.3` has the pins of `0.14.2` but for the sandbox chart, 0.2.3 in place of
0.2.2 (sha256 `70979d664fb9ce8120365220c2048fcc2e77b354fb547d76d2a35efc65119f6e`).
The two files differ in the `release` line and the sandbox chart (its version,
digest, `upgradeFrom` and comment) alone. It was copied from the tag `v0.14.3`
(`a75c7b6a`, on `release/v0.14`), after the tag existed:
`git show v0.14.3:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the current goldens at the tag, file for file (`cmp`),
and differ from the 0.14.2 ones in the release alone: its label and, in the
seed golden, the one description that names it. They are the render of an
installation without sandboxes, as those are, so no sandbox chart is in them.
`bom_verify.py --release` printed `all pins match` on it on 2026-12-10, as on the
thirty-five previous BOMs before it. It sorts before `0.8.0` too. A platform
installed by `v0.14.3` or moved to its BOM records it, so a later build needs this
file to go on with that platform. `spec.sandbox` is taken on it in both
placements, as on `0.14.2` (`TestSandboxIsOffered`), and it, `0.14.2`, `0.14.1`,
`0.14.1-rc.1`, `0.14.0`, `0.14.0-rc.1`, `0.13.0`, `0.13.0-rc.2` and `0.13.0-rc.1`
are the nine kept BOMs under which `spec.sandbox.functions` is taken (placement
`shared`; `TestFunctionsNeedTheChartThisBuildPins`).

The next three files are the BOMs of `v0.15.0-rc.1`, `v0.15.0-rc.2` and `v0.15.0`. The second candidate kept
the first, the final kept the second, and the pull request after the final keeps `0.15.0` from `a781b1f7` on
`release/v0.15` (sha256 `328cffdcdd2eeb76b277dacff80f01dad309f52b8a00a4cc474e7f43a13d06a1`). Its eight goldens
equal the files at the tag. All three take `spec.sandbox` in both placements and `spec.sandbox.functions` with
placement `shared`, bringing the number of kept BOMs that take functions to twelve. On 2026-12-12 the pre-tag
`bom_verify.py --release` checks passed for the release BOM and the 38 then under `previous/`.

`0.15.1` has the pins of `0.15.0` but for the release line (sha256
`a862301ba59aab15cb10851c23635e74a54ac30537226311b51dabde4f1be7c1`). It was
copied from the tag `v0.15.1`
(`fb4498aa`, on `release/v0.15`), after the tag existed:
`git show v0.15.1:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the files at the tag and differ from the 0.15.0 ones in
the release label alone. It takes `spec.sandbox` in both placements and
`spec.sandbox.functions` with placement `shared`, as on `0.15.0`
(`TestSandboxIsOffered`, `TestFunctionsNeedTheChartThisBuildPins`), bringing the
number of kept BOMs that take functions to thirteen. `bom_verify.py --release`
printed `all pins match` on it and on the thirty-nine previous BOMs on
2026-12-15. A platform installed by `v0.15.1` or moved to its BOM records it,
so a later build needs this file to go on with that platform.

`0.15.2-rc.1` has the pins of `0.15.1` but for the release line (sha256
`926d9008c259195060cc269ec3b8f5fcb4fec31d583058094397573fec0a3e5f`). It was copied from the tag `v0.15.2-rc.1`
(`64db9ed8`, on `release/v0.15`), after the tag existed: `git show v0.15.2-rc.1:deploy/platform/platform-bom.yaml |
sha256sum` gives that hash. Its goldens equal the files at the tag and differ from the 0.15.1 ones in the release label
alone. It takes `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`, as on `0.15.1`
(`TestSandboxIsOffered`, `TestFunctionsNeedTheChartThisBuildPins`), bringing the number of kept BOMs that take functions
to fourteen. `bom_verify.py --release` printed `all pins match` on it before the tag, and on the forty previous BOMs, on
2026-12-16. A platform installed by `v0.15.2-rc.1` or moved to its BOM records it, so a later build needs this file to
go on with that platform (#990).

`0.15.2` has the pins of `0.15.2-rc.1` but for the release line (sha256
`0dc27420fe01bb3ff2b60ae013f5dc45d6e098520b5427afcf252334ec42f75d`). It was copied from the tag `v0.15.2` (`dbba52fe`,
on `release/v0.15`), after the tag existed: `git show v0.15.2:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the files at the tag and differ from the 0.15.2-rc.1 ones in the release label alone. It takes
`spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`, as on `0.15.2-rc.1`, bringing
the number of kept BOMs that take functions to fifteen. `bom_verify.py --release` printed `all pins match` on it before
the tag, and on the forty-one previous BOMs, on 2026-12-16. A platform installed by `v0.15.2` or moved to its BOM
records it, so a later build needs this file to go on with that platform (#993).

`0.15.3-rc.1` has the pins of `0.15.2` but for the release line (sha256
`991d6d62b908a3f98ee62739b7dbbbcfdc12298c41dc8e3880b29c7f20ee77b9`). It was copied from the tag `v0.15.3-rc.1`
(`7b018b1a`, on `release/v0.15`), after the tag existed: `git show v0.15.3-rc.1:deploy/platform/platform-bom.yaml |
sha256sum` gives that hash. Its goldens equal the files at the tag and differ from the 0.15.2 ones in the release
label alone. It takes `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`, as on
`0.15.2`, bringing the number of kept BOMs that take functions to sixteen. `bom_verify.py --release` printed
`all pins match` on it before the tag, and on the forty-two previous BOMs, on 2026-12-17. A platform installed by
`v0.15.3-rc.1` or moved to its BOM records it, so a later build needs this file to go on with that platform (#1008).

`0.15.3` has the pins of `0.15.3-rc.1` but for the release line (sha256
`900610710ac97a376d96c0f0d3075d36a27c419daf8718840d2b86cc18a04c91`). It was copied from the tag `v0.15.3` (`1509d295`,
on `release/v0.15`), after the tag existed: `git show v0.15.3:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the files at the tag and differ from the 0.15.3-rc.1 ones in the release label alone. It takes
`spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`, as on `0.15.3-rc.1`, bringing
the number of kept BOMs that take functions to seventeen. `bom_verify.py --release` printed `all pins match` on it before
the tag, and on the forty-three previous BOMs, on 2026-12-18. A platform installed by `v0.15.3` or moved to its BOM
records it, so a later build needs this file to go on with that platform (#1010).

`0.16.0-rc.1` has the pins of `0.16.0-dev` but for the release line (sha256
`44a6b31680d4fe1da038dde09f009e180935c31de23d854720d221242c232062`). It was copied from the tag `v0.16.0-rc.1`
(`0d3d6064`, on `release/v0.16`), after the tag existed: `git show v0.16.0-rc.1:deploy/platform/platform-bom.yaml |
sha256sum` gives that hash. Its goldens equal the files at the tag. It is the first kept BOM on Kubernetes 1.36.8, with
`spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`, as on `0.15.3` (its sandbox
chart 0.2.5), bringing the number of kept BOMs that take functions to eighteen. `bom_verify.py --release` printed
`all pins match` on it before the tag, and on the forty-four previous BOMs, on 2026-12-21. A platform installed by
`v0.16.0-rc.1` or moved to its BOM records it, so a later build needs this file to go on with that platform (#1076).

`0.16.0` has the pins of `0.16.0-rc.1` but for the release line (sha256
`035d9a234e1e8c66e283a393ad95c4282bd011832bcb8f8255bbcb45adda1fa0`). It was copied from the tag `v0.16.0` (`255db01d`,
on `release/v0.16`), after the tag existed: `git show v0.16.0:deploy/platform/platform-bom.yaml | sha256sum` gives that
hash. Its goldens equal the files at the tag and differ from the 0.16.0-rc.1 ones in the release's name alone. It takes
`spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`, as on `0.16.0-rc.1`, bringing
the number of kept BOMs that take functions to nineteen. `bom_verify.py --release` printed `all pins match` on it before
the tag, and on the forty-five previous BOMs, on 2026-12-22. A platform installed by `v0.16.0` or moved to its BOM
records it, so a later build needs this file to go on with that platform (#1100).

`0.16.1` has the pins of `0.16.0` but for the release line (sha256
`588aa001b698d978330e0c34f400a9b11e5d8f25d363cf659dae8df445b16fd0`). It is the file of the release commit `d69cf6e3`, on
`release/v0.16`, which the tag `v0.16.1` names: `git show v0.16.1:deploy/platform/platform-bom.yaml | sha256sum` gives
that hash. Its goldens equal the files at that commit and differ from the 0.16.0 ones in the release's name alone. It
takes `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`, as on `0.16.0`, bringing
the number of kept BOMs that take functions to twenty. `bom_verify.py --release` printed `all pins match` on it before
the tag, and on the forty-six previous BOMs, on 2026-12-22. A platform installed by `v0.16.1` or moved to its BOM
records it, so a later build needs this file to go on with that platform (#1165).

`0.17.0-rc.1` has the pins of `0.17.0-dev` but for the release line (sha256
`17fd72bdf17a341ffc1ad94b0ef4092d338ef633b31fb987a0898d3cbeea10ad`). It is the file of the candidate's commit `88a435ac`,
on `release/v0.17`, byte for byte (`git show v0.17.0-rc.1:deploy/platform/platform-bom.yaml | sha256sum`
gives that hash). Its goldens equal the files at that commit. It takes `spec.sandbox` in both placements and
`spec.sandbox.functions` with placement `shared`, as on `0.16.1`, bringing the number of kept BOMs that take functions to
twenty-one. `bom_verify.py --release` printed `all pins match` on it and on the forty-seven other previous BOMs on
2026-12-24. A platform installed by `v0.17.0-rc.1` or moved to its BOM records it, so a later build needs this file to go
on with that platform (#1241).

`0.17.0` has the pins of `0.17.0-rc.1` but for the release line (sha256
`ed917a3afb03882b815365eef8705d04fc29388060b0b3b1af66afd7155a71c3`). It is the file of the release commit `b9d6fe06`, on
`release/v0.17`, which the tag `v0.17.0` names: `git show v0.17.0:deploy/platform/platform-bom.yaml | sha256sum` gives
that hash. Its goldens equal the files at the tag (`cmp`) and differ from the 0.17.0-rc.1 ones in the release's name
alone. It takes `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`, as on
`0.17.0-rc.1`, bringing the number of kept BOMs that take functions to twenty-two. `bom_verify.py --release` printed `all
pins match` on it and on the forty-eight other previous BOMs on 2026-12-24. A platform installed by `v0.17.0` or moved to
its BOM records it, so a later build needs this file to go on with that platform (#1253).

`0.17.1` has the pins of `0.17.0` but for the release line (sha256
`2ba5c1745d4a7d2fa993987d8a83cc1f158b6d0de19987fd62edafd87bb12421`). It is the file of the release commit `4e8dd82d`, on
`release/v0.17`, which the tag `v0.17.1` names: `git show v0.17.1:deploy/platform/platform-bom.yaml | sha256sum` gives
that hash. Its goldens equal the files at the tag (`cmp`) and differ from the 0.17.0 ones in the release's name alone. It
takes `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`, as on `0.17.0`, bringing the
number of kept BOMs that take functions to twenty-three. `bom_verify.py --release` printed `all pins match` on it and on
the forty-nine other previous BOMs on 2026-12-24. A platform installed by `v0.17.1` or moved to its BOM records it, so a
later build needs this file to go on with that platform (#1321).

Not verified: an apply on a platform that `v0.8.1` or `v0.8.2`
installed, an install by `v0.8.1` or `v0.8.2`, and an apply on a platform that
is on the BOM `0.9.0-rc.1`, `0.9.0-rc.2`, `0.9.0`, `0.9.1`, `0.10.0-rc.1`, `0.10.0`, `0.10.1-rc.2`, `0.10.1`, `0.10.2-rc.1`, `0.10.2`, `0.11.0-rc.1`, `0.11.0-rc.2`, `0.11.0`, `0.11.1-rc.1`, `0.11.1-rc.2`, `0.11.1-rc.3`, `0.11.1-rc.4`, `0.11.1-rc.5`, `0.11.1`, `0.12.0-rc.1`, `0.12.0-rc.2`, `0.12.0-rc.3`, `0.12.0`, `0.13.0-rc.1`, `0.13.0-rc.2`, `0.13.0`, `0.14.0-rc.1`, `0.14.0`, `0.14.1-rc.1`, `0.14.1`, `0.14.2` or `0.14.3`, installed by that build or moved to it, and a whole move to `0.10.1-rc.1` (its drill on one lab, 2026-11-20, did part "seed" and stopped in part "platform").
One apply with a
previous BOM was run on a lab (2026-11-18, a platform installed by the released
`v0.8.0`, on the build `dev-751a190` of `main`): it succeeded and `status.bom`
stayed the 0.8.0 one. That build's own BOM pinned the same versions as 0.8.0, so
an apply that keeps older pins against a BOM with other pins is not shown.
The same platform was read on the build `dev-03bc9f3` of `main` the same day,
which carries two previous BOMs (`0.8.0`, `0.8.1`): the plan had no change and
named the build's own BOM as `newer`, `status.bom` stayed the 0.8.0 one, and
`GET /admin/platform/bom?sha256=` answered both previous BOMs by their hash. No
apply was run on that build.


## What a release checks about its BOM pairs

An installed platform can be moved from the BOM of an earlier release to this
one's ([managed-services.md](managed-services.md#upgrade-between-boms)). A BOM
pair is a previous BOM under `deploy/platform/previous/` and the BOM of the
commit. `platformlife.Classify` decides per pair whether the move is allowed:
the release line, the tenant charts and the versions of the product's own
charts may differ, and so may the seed's k3s and the Kubernetes version with
its node image, each by a patch or by one minor up; and the versions of the
allow-listed third-party charts (`thirdPartyMoves` in `plan.go`: cert-manager on
both clusters; `cilium`, `cnpg`, `barman-cloud`, `kamaji-crds`, `kamaji`,
`kamaji-etcd`, `proxmox-csi` and `mariadb-operator` on the platform cluster), in a pair that changes no k3s, Kubernetes version or node
image. `go test
./internal/platformlife` holds the rest:

- **`upgradeFrom` is a statement the release makes.** A component of the
  product's own charts whose version changes is moved only when its BOM entry
  lists the old version in `upgradeFrom`. Add the old version when, and only
  when, the checks below pass for it. Without it the pair is refused and the
  platforms of that release stay on their BOM, which is safe.
- **No machine rollout (`TestUpgradeRollsNoMachine`).** For every pair the
  classifier allows, the test renders the cluster chart of the previous BOM with
  the values that release rendered
  (`testdata/previous/<release>/render-cluster-values.golden.yaml`) and the
  cluster chart of this BOM with this build's values
  (`testdata/render-cluster-values.golden.yaml`), and compares the whole
  KubeadmControlPlane and every machine and bootstrap template as rendered,
  metadata included, and every MachineDeployment's machine template. It is as
  strict as the run's own check before the sync, which fails on any of these
  objects ArgoCD does not report Synced: a new label or annotation on the
  KubeadmControlPlane counts, though it replaces no machine. A difference means
  Cluster API would replace machines, or every upgrade run would fail
  `unexpected_rollout`: do not list
  the old version in `upgradeFrom` of `pc-platform`. The values come from Go
  (`ClusterValues`), so a renderer change is caught as well as a chart change. A
  chart version that is not the one in the tree comes from the registry by the
  BOM's digest, once (the test chart cache, below): the test needs `helm` and,
  for a chart that is not cached yet, the network; in CI it fails without them,
  elsewhere it is skipped.
  A pair that replaces machines by design (class `machines`: another Kubernetes
  version or node image) is compared where the comparison must hold: this
  build's chart is rendered with the values a run renders before the roll
  begins (step 0: the previous BOM's Kubernetes version, kube-vip and
  templates) and must equal what the previous release rendered. The run applies
  the new chart version with step 1 of the roll, whose check lets only that
  step's unit differ, so a chart or renderer that changed any other machine
  object would fail every such upgrade at step 1 (`unexpected_rollout`). The
  test also fails when step 0 already renders the target's machines. The steps
  after 0 are `TestRollRendersOneUnitAtATime`'s. The comparison of a pair that
  replaces no machine is unchanged.
- **A sandbox chart move replaces the proxy alone
  (`TestSandboxChartMoveReplacesOnlyTheProxy`, `sandbox_functions_test.go`).**
  The sandbox chart is a feature component: a pair that moves it has a row
  only for an installation whose sandboxes a run built
  (`TestSandboxChartMovePlansByPlacement`, with the three plans from the BOM
  `0.12.0` as files under `testdata/upgrade/0.12.0-to-0.13.0-sandbox-*`). For
  the pair `0.12.0` to this build the test takes both charts as published, by
  each BOM's digest (the test chart cache, below), and renders them with the
  values a run writes under each BOM. Placement `shared`: the values must be
  equal, and of everything the chart renders only the Deployment
  `sandbox-proxy` may differ, in its image and its drain; node-setup's
  DaemonSet must be the same bytes (a change there restarts containerd on
  every sandbox machine, which ends every sandbox), the chart must render no
  Cluster API object, and the platform's cluster chart must render the same
  machines with the sandbox group under both BOMs. Placement `separate`: the
  values of `pc-sandbox` may differ in the add-on's version alone, and its
  cluster chart then only in the add-on's HelmChartProxy. List a version in
  `upgradeFrom` of `sandbox` only for a pair this test compared: a new sandbox
  chart version needs the comparison from every version it lists.
- **A services gateway move changes the config alone
  (`TestServicesGatewayMoveChangesOnlyTheConfig`, `services_gateway_test.go`).** The test renders the gateway chart of
  every previous BOM, as published, and the chart in the tree with the values a run writes. Only the ConfigMap and the
  pods' `checksum/config` annotation may differ: the Services with the site's address, the certificates and the issuers
  stay. List a version in `upgradeFrom` of `services-gateway` only while this holds for it. Without the entry every
  platform of a release with that version is refused the move, also one without object storage.
- **A third-party chart move was read (`TestThirdPartyMoveRenders`).** Every
  row a pair allows for a third-party chart on the move allow-list
  (`thirdPartyMoves` in `plan.go`) must be a move listed in `thirdPartyReads`
  (`upgrade_chart_test.go`), where the release records what it read in
  upstream's upgrade notes for that pair and what the new chart stops and
  starts rendering. The test takes both chart versions
  (from the chart mirror by the BOM's digest; a version no BOM pins yet from
  upstream by its index digest; each once, the test chart cache, below),
  renders each with the values a run gives the component's Application at the
  BOM's Kubernetes version, requires every CRD that the chart renders at the
  one version `v1`, served and stored (cert-manager), no immutable field of an
  object to differ (a selector, a `roleRef`, a StorageClass), and
  the objects the new chart stops and starts rendering to be exactly the ones
  listed. A chart that stops rendering a CRD fails, listed or not: ArgoCD would
  prune the CRD and with it every object of its kind (it reads
  `helm.sh/resource-policy: keep` as "do not delete with the Application" only).
  List the old version in the chart's `upgradeFrom` only with such
  an entry, and add a sanctioned values delta to `thirdPartyDeltas` in the
  same pull request when the move changes a value.
- **The test chart cache (`chartcache_test.go`).** The three tests above read a
  published chart from the registry once per digest per machine, not once per
  call. The cache is `proxcloud-test-charts` under the user's cache directory
  (`~/.cache` on Linux), or the directory `PROXCLOUD_TEST_CHART_CACHE` names;
  CI restores and saves it with `actions/cache`, keyed by the hash of
  `deploy/platform/**/*.yaml`. Its files are named by the sha256 of their
  content: the OCI manifest a BOM pins by digest, and the chart archive that
  manifest names. Every use hashes both, so a cached file is trusted no more
  than a pulled one: a file that is not what its name says is pulled again, and
  a registry that answers other content than the BOM pins, or that it has no
  content of the pinned digest (404), fails the test, workstation or CI, and
  nothing of it is kept. The charts are read by digest,
  not by tag; that a tag still serves the pinned digest is `bom_verify.py`'s
  check, which reads the registry at every run for that reason. Deleting the
  directory is safe: the next run pulls again.
- **The plan as the operator reads it (`TestUpgradePlanGolden`).** Goldens under
  `testdata/upgrade/0.8.1-to-<case>/plan.golden.json`: 0.8.1 to a next release
  with the own charts bumped (allowed), with an allow-listed third-party chart
  (`cilium`; and every allow-listed one) bumped next to them (allowed), with a
  third-party chart not on the allow-list (`metallb`) or a node image bumped
  next to them (refused), with cert-manager alone (allowed), with an allow-listed
  third-party chart next to a k3s move (refused) and with cert-manager next to a
  k3s or a node image move (refused). They are fixtures, built from the 0.8.1 BOM, and
  do not move with the BOM on `main`. `TestClassifyRefuses` has one case per kind
  of refused entry; `TestThirdPartyMovesPlan`, `TestThirdPartyValuesDelta`,
  `TestThirdPartyFeatureAddition` and `TestThirdPartyMoveAllowList` hold the
  allow-list, the values delta and the feature-add path.
- **A `-dev` BOM is never a target.** The BOM on `main` is refused as a target
  until the release commit drops `-dev`.

What a release must do when it changes a pin, before its tag:

1. A change of `proxcloud-platform` or `proxmox-kamaji-cluster`: bump the chart,
   tag it, set the pin and its digest, and decide `upgradeFrom` by the checks
   above. A chart that changes a machine or bootstrap template must not list the
   old version: the release notes then say that installed platforms stay on
   their BOM.
2. The seed's k3s, the Kubernetes version or the node image: the move is allowed
   by a patch or one minor up and replaces the seed's k3s binary or every
   machine of the platform cluster. The release notes say what stops serving at
   each step, which pinned pieces do not list the new Kubernetes version in
   their own documents, and which starting BOMs were drilled. The installer's
   `pc_versions.k3s` and `pc_defaults.services.k8s_version` need not follow:
   `TestBOMMatchesInstallerVersions` lets them stay up to one minor behind the
   BOM and never ahead of it (the kubectl in the clusterctl image follows the
   second one and is supported one minor from the API server).
3. cert-manager: read upstream's upgrade notes for the pair (one minor at a
   time), add the move to `thirdPartyReads`, and list the old version in
   `upgradeFrom` of both entries. A release that also moves k3s, Kubernetes or
   the node image refuses it: move cert-manager in a release of its own.
4. Any other third-party chart: only one on the move allow-list (`thirdPartyMoves`: `cilium`, `cnpg`,
   `barman-cloud`, `kamaji-crds`, `kamaji`, `kamaji-etcd`, `proxmox-csi`, `mariadb-operator` on the platform cluster) moves in an upgrade.
   `kamaji` and `kamaji-crds` move together, at one version (`BOM.Validate`). Read upstream's upgrade notes
   for the pair, add it to `thirdPartyReads` in `upgrade_chart_test.go`, list the old version in its `upgradeFrom`,
   and add its sanctioned values delta to `thirdPartyDeltas` when the move changes a value. For `cnpg`, also try the pair on
   a cluster with databases that write: an operator that renders a pod differently restarts them all in spite of in-place
   updates. `barman-cloud` gets no `upgradeFrom` until its databases keep taking writes through the move. A release that also
   moves k3s, Kubernetes or the node image refuses it like cert-manager. A third-party chart not on the allow-list,
   and any other pin (an image, a provider): every platform of an earlier release is refused the move. Say so in
   the release notes; the platforms keep working on their BOM.
5. Read the plan the release gives a platform of each earlier release: on a
   build of the release commit, `GET …/plan` of such an installation, or
   `PlanFor` in a test.

On `release/v0.15` the `0.15.1` BOM has the same 39 pairs as `0.15.1-dev` after the `v0.15.0` tag. From `0.15.0`
only the release record changes. The other 38 plans are the ones below, with `0.15.1` in place of `0.15.0`. The lab move from
`0.15.0-rc.2` to `0.15.0` on 2026-12-12 changed just that record, with sandboxes off. This was on CI's images of
`a781b1f7`, not the published images.

The pairs of the BOM on `release/v0.17` after the release `v0.17.1` (the forty-nine below and 0.17.1 to it). The branch
has the pins of the release, so the pairs from 0.17.0-rc.1, 0.17.0 and 0.17.1 differ in the release line alone: `Classify`
gives one change, the release, record only, with no seed part and no machine replaced. While the settings enable object
storage and no apply has finished with it yet, the row `object-store` comes on top. The other forty-seven pairs have the
rows of the next paragraphs, with `0.17.2-dev` as the release. A `-dev` BOM is no target of an upgrade, so none of these
moves can be started; the pairs show what a release with these pins gives. `TestUpgradeRollsNoMachine` compares six pairs,
from 0.16.0-rc.1, 0.16.0, 0.16.1, 0.17.0-rc.1, 0.17.0 and 0.17.1, and passes, as do
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveWithTheKubernetesBump` (2026-12-25, #1321).

The pairs of the BOM of `v0.17.1`, on `release/v0.17` (49 kept BOMs, `0.8.0` to `0.17.0`). It has the pins of `0.17.0`.
From 0.17.0-rc.1 and 0.17.0 `Classify` gives one change, the release, record only. From 0.16.0-rc.1, 0.16.0 and 0.16.1 it gives the
twenty changes described below. None of the five has a seed part or replaces a machine.
The other 44 are refused, and go through 0.16.0 or 0.16.1. The phrase is `upgrade <name> to 0.17.1`. `TestUpgradeRollsNoMachine` compares the five pairs and passes,
as do `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveWithTheKubernetesBump` (2026-12-25). Nine moves to 0.17.1 ran from 0.17.0, and two from 0.16.1 with an earlier build of the branch.

The pairs of the BOM on `release/v0.17` after the release `v0.17.0` (the forty-eight below and 0.17.0 to it). The branch
has the pins of the release, so the pairs from 0.17.0-rc.1 and 0.17.0 differ in the release line alone: `Classify` gives
one change, the release, record only, with no seed part and no machine replaced. While the settings enable object storage
and no apply has finished with it yet, the row `object-store` comes on top. The other forty-seven pairs have the rows of
the next paragraphs, with `0.17.1-dev` as the release. A `-dev` BOM is no target of an upgrade, so none of these moves can
be started; the pairs show what a release with these pins gives. `TestUpgradeRollsNoMachine` compares five pairs, from
0.16.0-rc.1, 0.16.0, 0.16.1, 0.17.0-rc.1 and 0.17.0, and passes, as do `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveWithTheKubernetesBump` (2026-12-24, #1253).

The pairs of the BOM of `v0.17.0`, on `release/v0.17` (48 kept BOMs, `0.8.0` to `0.17.0-rc.1`). It has the pins of the
branch, so its pairs are those of the next paragraph with `0.17.0` as the release: from 0.17.0-rc.1 the release alone,
record only; allowed from 0.16.0-rc.1, 0.16.0 and 0.16.1 with no seed part and no machine replaced; and refused from the
other 44, which go through 0.16.0 or 0.16.1. The phrase is `upgrade <name> to 0.17.0`. No move to 0.17.0 had run when its
pull request was opened; four from 0.17.0-rc.1 and two from 0.16.1 ran before its tag.

The pairs of the BOM on `release/v0.17` after the candidate `v0.17.0-rc.1` (the forty-seven below and 0.17.0-rc.1 to it).
The branch has the pins of the candidate, so the pair from 0.17.0-rc.1 differs in the release line alone: `Classify`
gives one change, the release, record only, with no seed part and no machine replaced. The forty-seven older pairs have
the rows of the next paragraphs, with `0.17.0-dev` as the release. A `-dev` BOM is no target of an upgrade, so none of
these moves can be started; the pairs show what a release with these pins gives. `TestUpgradeRollsNoMachine` compares
four pairs, from 0.16.0-rc.1, 0.16.0, 0.16.1 and 0.17.0-rc.1, and passes, as do `TestPreviousBOMsMoveAsTheirPinsDiffer`
and `TestPreviousBOMsMoveWithTheKubernetesBump` (2026-12-24, #1241).

The pairs of the BOM of the candidate `v0.17.0-rc.1`, on `release/v0.17` (47 kept BOMs, `0.8.0` to `0.16.1`). It has
the pins of the branch, so its pairs are those of the next paragraph with `0.17.0-rc.1` as the release: allowed from
0.16.0-rc.1, 0.16.0 and 0.16.1 with no seed part and no machine replaced, and refused from the other 44, which go
through 0.16.0 or 0.16.1. The phrase is `upgrade <name> to 0.17.0-rc.1`. The upgrades from 0.16.1 that ran on test sites
had builds of `main` as their target, the last nine with the same pins; no move to 0.17.0-rc.1 had run when its
pull request was opened, and nine ran before its tag.

The pairs of the BOM of `main` before the cut, with cert-manager v1.21.4, `cilium` 1.19.12, `proxmox-csi` 0.5.17, `cnpg` 0.29.2,
`kamaji-crds` and `kamaji` 26.12.4-edge and `kamaji-etcd` 0.19.0 (the digests of
`charts-mirror-v5`), each with the version of the 0.16.0 BOM in `upgradeFrom`. Its k3s, Kubernetes, node image and
kube-vip are those of 0.16.0, so each pair from 0.16.0-rc.1, 0.16.0 and 0.16.1 has twenty
changes: the release and the two tenant charts (record only), `images.clusterctl` and `images.capmox` (the provider build
`-pc.2`), the eight third-party chart rows, `seed/pc-platform`,
`seed/capi`, `workload/capi-tenant` and `workload/platform` (`proxcloud-platform` 0.1.4 to 0.1.5),
`workload/services-gateway` (0.3.1 to 0.3.3), `workload/sandbox` (0.2.6 to 0.2.7) and `workload/mariadb-operator` (added), no seed
part and no machine replaced. Two of the rows change values, by their rows in `thirdPartyDeltas`: `kamaji` (resources and
telemetry) and `kamaji-etcd` (the etcd image and the defragmentation). The other 44 kept BOMs have no `barman-cloud`, which
is added, and are refused on exactly the eight third-party rows. `barman-cloud` stays at 0.8.1 with no `upgradeFrom`, on
purpose: a new plugin restarts every database with backups ([A database operator
move](managed-services.md#a-database-operator-move)). The 32 that pin
cert-manager v1.21.3 get the pair gate's sentence on all eight. The 12 that pin v1.20.2 get it on the six that are not
cert-manager's, and "version v1.20.2 is not in upgradeFrom of v1.21.4" on the two cert-manager rows. All of them reach
this BOM through 0.16.0 (`TestRefusedPreviousBOMsReachThisBOMThrough0160`), the 12 through 0.15.3 first.
`TestUpgradeRollsNoMachine` therefore compared these three pairs, and compares three more, from 0.17.0-rc.1, 0.17.0 and 0.17.1, since those BOMs are kept; `TestThirdPartyMoveRenders` takes both versions of each chart
from the mirror by digest and passes. The upgrade from 0.16.1 ran on test sites on 2026-12-23 and 2026-12-24 ([managed-services.md](managed-services.md#upgrade-between-boms)).

The pairs of the BOM of `main` (`0.17.0-dev`) after the Kubernetes bump and before those charts (k3s `v1.36.8+k3s1`, Kubernetes 1.36.8 with
its node image, kube-vip v1.3.2; the release `v0.15.3` is the last on 1.36.6). Every kept BOM before 0.16.0-rc.1
names 1.36.6 or 1.35.10, and 0.16.0-rc.1, 0.16.0 and 0.16.1 have this BOM's pins: from them the plan is the release line,
record only, and the added `workload/mariadb-operator`, which a run renders only when `spec.databases.engines` asks for
it; no machine is replaced. The 32 kept BOMs that pin cert-manager v1.21.3 (0.10.2-rc.1 to 0.15.3) form allowed
pairs: each has the `machines` and `seed.k3s` rows, and cert-manager stays where it is because the pair gate lets no third-party
chart move with a pair that replaces machines. The 12 kept BOMs that pin cert-manager v1.20.2 (0.8.0 to 0.10.1 and their
candidates) are refused by the pair gate on both cert-manager rows (`seed/cert-manager` and `workload/cert-manager`):
`PlanFor` gives `allowed` false and an apply answers `409 upgrade_refused`; they upgrade to a release that pins
v1.21.3 first, then to this one ([managed-services.md](managed-services.md#upgrade-to-kubernetes-1368) gives the
steps). `TestPreviousBOMsMoveWithTheKubernetesBump` (named `TestPreviousBOMsMoveCertManager` in the dated paragraphs
below, that describe the pins of their own BOM) held each pair's rows. A lab drill of 2026-12-18
moved a platform from the 0.15.3-rc.1 BOM to it; its gaps are in
[managed-services.md](managed-services.md#upgrade-to-kubernetes-1368).

The pairs of the BOM on `release/v0.16` after the release `v0.16.1` (the forty-six below and 0.16.1 to it). The branch
has the pins of the release, so the pair from 0.16.1 differs in the release line alone: `Classify` gives one change, the
release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no machine
replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.16.2-dev`. While the settings enable object
storage and no apply has finished with it yet, the row `object-store` comes on top. The forty-six older pairs are
the ones of the next paragraphs and below, with `0.16.2-dev` in place of the release. `TestUpgradeRollsNoMachine`,
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveWithTheKubernetesBump` pass with it (2026-12-22,
#1165).

The pairs of the BOM on `release/v0.16` after the release `v0.16.0` (the forty-five below and 0.16.0 to it). The branch
has the pins of the release, so the pair from 0.16.0 differs in the release line alone: `Classify` gives one change, the
release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no machine
replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.16.1-dev`. The forty-five older pairs are
the ones of the next paragraphs and below, with `0.16.1-dev` in place of the release. `TestUpgradeRollsNoMachine`,
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveWithTheKubernetesBump` pass with it (2026-12-22,
#1100).

The pairs of the BOM on `release/v0.16` after the candidate `v0.16.0-rc.1` (the forty-four below and 0.16.0-rc.1 to
it). The branch has the pins of the candidate, so the pair from 0.16.0-rc.1 differs in the release line alone:
`Classify` gives one change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes`
row, no seed part and no machine replaced, whether or not a run built sandboxes, phrase
`upgrade <name> to 0.16.0-dev`. The forty-four older pairs are the ones of the next paragraph and below, with
`0.16.0-dev` in place of the candidate's release. `TestUpgradeRollsNoMachine`,
`TestPreviousBOMsMoveAsTheirPinsDiffer`, `TestPreviousBOMsMoveWithTheKubernetesBump` and
`TestPreviousBOMsMoveCertManager` pass with it (2026-12-21, #1076).

The pairs of the BOM of the candidate `v0.16.0-rc.1`, on `release/v0.16` (the forty-four below and 0.15.3 to it).
It has the pins of the branch: the Kubernetes move (k3s `v1.36.8+k3s1`, Kubernetes 1.36.8 with its node image, kube-vip
v1.3.2), the sandbox chart move 0.2.5 to 0.2.6 (which updates the warming deny-all policy in place and rolls no pod
from 0.2.5), `images.capmox` (new), `images.clusterctl` (`v1.14.4-2`), `tenantCharts.database` `database-cluster` 0.5.3,
and the new components `workload/barman-cloud`, `workload/objectstore`, `workload/objectstore-internal` and
`workload/services-gateway`, added as class added rows and rendered only when the settings ask for them. From the 32
kept BOMs on Kubernetes 1.36.6 that pin cert-manager v1.21.3 (0.10.2-rc.1 to 0.15.3) the pair is allowed with the
`machines` and `seed.k3s` rows; from the 12 that pin v1.20.2 (0.8.0 to 0.10.1 and their candidates) it is refused by
the pair gate on both cert-manager rows. `TestPreviousBOMsMoveWithTheKubernetesBump` holds each pair to its answer.
No move to 0.16.0-rc.1 had run on a lab when its pull request was opened.

The pairs of the BOM on `release/v0.15` after the release `v0.15.3` (the forty-three below and 0.15.3 to it). The
branch has the pins of the release, so the pair from 0.15.3 differs in the release line alone: `Classify` gives one
change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no
machine replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.15.4-dev`. The forty-three older
pairs are the ones of the next paragraphs and below, with `0.15.4-dev` in place of the release.
`TestUpgradeRollsNoMachine`, `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` pass with it
(2026-12-18, #1010).

The pairs of the BOM of the candidate `v0.15.3-rc.1`, on `release/v0.15` (the forty-one below and 0.15.2 to it).
It has the pins of `0.15.2` but for the release line, so from 0.15.2 `Classify` gives one change, the release,
record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no machine replaced,
whether or not a run built sandboxes, phrase `upgrade <name> to 0.15.3-rc.1`. The forty-one older pairs are the
ones the release `v0.15.2` had, below, with `0.15.3-rc.1` in place of `0.15.2`. `TestUpgradeRollsNoMachine`,
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer (2026-12-17,
on the candidate's pull request). No move to 0.15.3-rc.1 had run on a lab when its pull request was opened.

The pairs of the BOM on `release/v0.15` after the candidate `v0.15.3-rc.1` (the forty-two below and 0.15.3-rc.1 to
it). The branch has the pins of the candidate, so the pair from 0.15.3-rc.1 differs in the release line alone:
`Classify` gives one change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes`
row, no seed part and no machine replaced, whether or not a run built sandboxes, phrase
`upgrade <name> to 0.15.3-dev`. The forty-two older pairs are the ones of the next paragraph and below, with
`0.15.3-dev` in place of the candidate's release. `TestUpgradeRollsNoMachine`,
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` pass with it (2026-12-17, #1008).

The pairs of the BOM on `release/v0.15` after the release `v0.15.2` (the forty-one below and 0.15.2 to it). The branch
has the pins of the release, so the pair from 0.15.2 differs in the release line alone: `Classify` gives one change, the
release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no machine
replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.15.3-dev`. The forty-one older pairs are the
ones of the next paragraphs and below, with `0.15.3-dev` in place of the release. `TestUpgradeRollsNoMachine`,
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` pass with it (2026-12-16, #993).

The pairs of the BOM on `release/v0.15` after the candidate `v0.15.2-rc.1` (the forty below and 0.15.2-rc.1 to it). The
branch has the pins of the candidate, so the pair from 0.15.2-rc.1 differs in the release line alone: `Classify` gives
one change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part
and no machine replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.15.2-dev`. The forty older
pairs are the ones of the next paragraph and below, with `0.15.2-dev` in place of the candidate's release.
`TestUpgradeRollsNoMachine`, `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` pass with it
(2026-12-16, #990).

The pairs of the BOM on `release/v0.15` after the release `v0.15.1` (the thirty-nine below and 0.15.1 to it). The
branch has the pins of the release `v0.15.1`, so the pair from 0.15.1 differs in the release line alone: `Classify`
gives one change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed
part and no machine replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.15.2-dev`. The
thirty-nine older pairs are the ones the release had, below, with `0.15.2-dev` in place of `0.15.1`.
`TestUpgradeRollsNoMachine` compares thirty-one of the forty and passes, none
of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold
each pair to its answer (2026-12-15). A development BOM carries nothing, and on the branch the release gate refuses
`-dev` alone.

The pairs of the BOM of the candidate `v0.15.2-rc.1`, on `release/v0.15` (the thirty-nine below and 0.15.1 to it).
It has the pins of `0.15.1` but for the release line, so from 0.15.1 `Classify` gives one change, the release,
record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no machine replaced,
whether or not a run built sandboxes, phrase `upgrade <name> to 0.15.2-rc.1`. The thirty-nine older pairs are the
ones the release had, below, with `0.15.2-rc.1` in place of `0.15.1`. `TestUpgradeRollsNoMachine`,
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer (2026-12-16,
on the candidate's pull request). No move to 0.15.2-rc.1 had run on a lab when its pull request was opened.

The pairs of the BOM of the release `v0.15.0`, on `release/v0.15` (the thirty-seven below and 0.15.0-rc.2 to it). It
has the pins of its second candidate, so the pair from 0.15.0-rc.2 differs in the release line alone: `Classify` gives
one change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part
and no machine replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.15.0`. The thirty-seven
older pairs are the ones the second candidate had, below, with the release `0.15.0` in place of the candidate's.
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer (2026-12-11,
on the release pull request). No move to 0.15.0 itself had run when its pull request was opened.

The pairs of the BOM of the candidate `v0.15.0-rc.2`, on `release/v0.15` (the thirty-six below and 0.15.0-rc.1 to
it). It has the pins of the first candidate but the sandbox chart 0.2.5, so from 0.15.0-rc.1 `Classify` gives the
release, record only, and `workload/sandbox` 0.2.4 to 0.2.5, class `chart`, a row an installation's plan keeps only
where a run built sandboxes; no `/tenantCharts.kubernetes` row, no seed part and no machine replaced, phrase `upgrade
<name> to 0.15.0-rc.2`. The thirty-six older pairs are the ones the first candidate had, below, with the release
`0.15.0-rc.2` in place of the first candidate's and the sandbox row ending at 0.2.5. `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold
each pair to its answer (2026-12-11, on the candidate's pull request). No move to 0.15.0-rc.2 had run on a lab when
its pull request was opened. The move from 0.15.0-rc.1 with sandboxes built then ran on one lab (2026-12-11: the two
rows, no machine replaced, containerd not restarted), and the move from 0.14.3 with sandboxes built on one site (the
three rows, no machine replaced); the others were read, not run.

The pairs of the BOM of the candidate `v0.15.0-rc.1`, on `release/v0.15` (the thirty-five below and 0.14.3 to it).
It has the pins of `0.14.3` but the sandbox chart 0.2.4 and the tenant cluster chart 0.1.21. From 0.14.3, 0.14.2,
0.14.1 and 0.14.1-rc.1 `Classify` gives the release and `/tenantCharts.kubernetes` 0.1.20 to 0.1.21, both record
only, and `workload/sandbox` to 0.2.4, class `chart`, a row an installation's plan keeps only where a run built
sandboxes (`testdata/upgrade/0.14.3-to-0.15.0-sandbox-*`); no seed part and no machine replaced, phrase `upgrade
<name> to 0.15.0-rc.1`. From 0.12.0-rc.1 to 0.14.0 the same rows and the three of the platform chart 0.1.3 to 0.1.4;
from older kept BOMs the rows `TestPreviousBOMsMoveCertManager` lists, with the tenant chart row ending at 0.1.21; the
nine BOMs on Kubernetes 1.35.10 are refused. `TestUpgradeRollsNoMachine`, `TestPreviousBOMsMoveAsTheirPinsDiffer`,
`TestPreviousBOMsMoveCertManager` and `TestSandboxChartMoveFrom022And023ChangesOnlyTheRuntime` hold each pair to its
answer. No move to 0.15.0-rc.1 had run on a lab when its pull request was opened. The move from 0.14.3 to
0.15.0-rc.1 with sandboxes built then ran on one lab (2026-12-10: the three rows, no machine replaced, containerd not
restarted); the others were read, not run.

The pairs of the BOM on `release/v0.14` after the release `v0.14.3` (the thirty-five below and 0.14.3 to it). The
branch has the pins of the release `v0.14.3`, so the pair from 0.14.3 differs in the release line alone: `Classify`
gives one change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed
part and no machine replaced, whether or not a run built sandboxes. The thirty-five older pairs are the ones the
release had, below: from 0.14.2, 0.14.1 and 0.14.1-rc.1 the release and, where a run built sandboxes,
`workload/sandbox` 0.2.2 to 0.2.3. `TestUpgradeRollsNoMachine` compares twenty-seven of the thirty-six and passes, none
of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold
each pair to its answer (2026-12-10). A development BOM carries nothing, and on the branch the release gate refuses
`-dev` alone.

The pairs of the BOM of the release `v0.14.3`, on `release/v0.14` (the thirty-four below and 0.14.2 to it). It has
the pins of `v0.14.2` but for the sandbox chart, 0.2.3 in place of 0.2.2 (`upgradeFrom` 0.1.0, 0.2.1 and 0.2.2). From
0.14.2, 0.14.1 and 0.14.1-rc.1 `Classify` gives the release, record only, and `workload/sandbox` 0.2.2 to 0.2.3,
class `chart`, a row an installation's plan keeps only where a run built sandboxes
(`testdata/upgrade/0.14.2-to-0.14.3-sandbox-*`), with no `/tenantCharts.kubernetes` row, no seed part and no machine
replaced, phrase `upgrade <name> to 0.14.3`. From every older kept BOM that names the sandbox chart its row ends at
0.2.3; the other rows are the ones `v0.14.2` gave (`PlanFor` on the thirty-five embedded BOMs, 2026-12-07, on the
release commit's tree: twenty-six allowed, nine refused, the nine on Kubernetes 1.35.10). `TestUpgradeRollsNoMachine`,
`TestPreviousBOMsMoveAsTheirPinsDiffer`, `TestPreviousBOMsMoveCertManager` and
`TestSandboxChartMoveFromTheReleaseAddsOnlyThePrepullRead` hold each pair to its answer. No move to 0.14.3 had run on
a lab when its release commit was prepared.

The pairs of the BOM on `release/v0.14` after the release `v0.14.2` (the thirty-four below and 0.14.2 to it). The
branch has the pins of the release `v0.14.2`, which are those of `v0.14.1`, so the pairs from 0.14.2, 0.14.1 and
0.14.1-rc.1 differ in the release line alone: `Classify` gives one change, the release, record only, with no
`workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no machine replaced, whether or not a run
built sandboxes. The thirty-two older pairs are the ones the release had, below. `TestUpgradeRollsNoMachine` compares
twenty-six of the thirty-five and passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer`
and `TestPreviousBOMsMoveCertManager` hold each pair to its answer (2026-12-07). A development BOM carries nothing, and
on the branch the release gate refuses `-dev` alone.

The pairs of the BOM of the release `v0.14.2`, on `release/v0.14` (the thirty-three below and 0.14.1 to it). It has
the pins of `v0.14.1`, so the pairs from 0.14.1 and 0.14.1-rc.1 differ in the release line alone: `Classify` gives one
change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and
no machine replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.14.2`. The thirty-two older
pairs are the ones `v0.14.1` had, below, with the release `0.14.2` in place of `0.14.1` (`PlanFor` on the thirty-four
embedded BOMs, 2026-12-07, on the release commit: twenty-five allowed, nine refused). `TestUpgradeRollsNoMachine`
compares twenty-five of the thirty-four and passes, none of them at step 0 of a roll, and
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer. No move to
0.14.2 had run on a lab when its pull request was opened.

The pairs of the BOM on `release/v0.14` after the release `v0.14.1` (the thirty-three below and 0.14.1 to it). The branch has
the pins of the release `v0.14.1`, which are those of `v0.14.1-rc.1`, so the pairs from 0.14.1 and 0.14.1-rc.1 differ
in the release line alone: `Classify` gives one change, the release, record only, with no `workload/sandbox` row, no
`/tenantCharts.kubernetes` row, no seed part and no machine replaced, whether or not a run built sandboxes. The
thirty-two older pairs are the ones the release had, below. `TestUpgradeRollsNoMachine` compares twenty-five of the
thirty-four and passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` hold each pair to its answer (2026-12-06). A development BOM carries nothing, and on
the branch the release gate refuses `-dev` alone.

The pairs of the BOM of the release `v0.14.1`, on `release/v0.14` (the thirty-two below and 0.14.1-rc.1 to it). It
has the pins of its candidate, so the pair from 0.14.1-rc.1 differs in the release line alone: `Classify` gives one
change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and
no machine replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.14.1`. The thirty-two older
pairs are the ones the candidate had, below, with the release `0.14.1` in place of the candidate's: from 0.14.0,
0.14.0-rc.1, 0.13.0 and 0.13.0-rc.2 the release and the three rows of the platform chart (`PlanFor` on the
thirty-three embedded BOMs, 2026-12-06, on the release commit: twenty-four allowed, nine refused).
`TestUpgradeRollsNoMachine` compares twenty-four of the thirty-three and passes, none of them at step 0 of a roll, and
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer. The move
from 0.14.0 to the pins of 0.14.1-rc.1 ran on a lab (four rows, no machine replaced, no tenant pod restarted); no move
to 0.14.1 itself was run.

The pairs of the BOM on `release/v0.14` after the candidate (the thirty-two below and 0.14.1-rc.1 to it). The branch
had the pins of the candidate `v0.14.1-rc.1`, so the pair from 0.14.1-rc.1 differed in the release line alone:
`Classify` gave one change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes`
row, no seed part and no machine replaced, whether or not a run built sandboxes. A development BOM carries nothing,
and on the branch the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.14.1-rc.1`, on `release/v0.14` (the thirty-one below and 0.14.0 to it). It
has the pins of `v0.14.0` but the platform chart, 0.1.4 where every BOM from 0.9.0 to 0.14.0 pins 0.1.3 and those of
0.8.0 to 0.8.2 pin 0.1.2 (`upgradeFrom` lists both). So every allowed pair has the three rows of that chart,
`seed/capi`, `workload/capi-tenant` and `workload/platform`, class chart, next to the rows the pair had to `0.14.0`:
from 0.14.0, 0.14.0-rc.1, 0.13.0 and 0.13.0-rc.2 `Classify` gives four changes, the release, record only, and those
three, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no machine replaced, whether
or not a run built sandboxes. The chart differs from 0.1.3 in one rule of a ClusterRole that only `platform` renders,
so ArgoCD has an object to sync for that Application alone. `TestUpgradeRollsNoMachine` passes, and
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer (2026-12-05,
on the candidate's commit; phrase `upgrade <name> to 0.14.1-rc.1`). No move to 0.14.1-rc.1 had run anywhere when its
pull request was opened. The move from 0.14.0 to 0.14.1-rc.1 then ran on one lab (2026-12-05: the four rows, refused
nothing, no machine replaced and no tenant pod restarted); the others were read, not run.

The pairs of the BOM on `main` today (the thirty-one below and 0.14.0 to it). `main` has the pins of the release
`v0.14.0`, which are those of `v0.14.0-rc.1` and `v0.13.0`, so the pair from 0.14.0 differs in the release line alone,
and so do the pairs from 0.14.0-rc.1, 0.13.0 and 0.13.0-rc.2: `Classify` gives one change, the release, record only,
with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no machine replaced, whether or not
a run built sandboxes. The twenty-eight older pairs are the ones the release had, below. `TestUpgradeRollsNoMachine`
compares twenty-three of the thirty-two and passes, none of them at step 0 of a roll, and
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer
(2026-12-04). A development BOM carries nothing, as before the candidates (below), and on `main` the release gate
refuses `-dev` alone.

The pairs of the BOM of the release `v0.14.0` (the thirty below and 0.14.0-rc.1 to it). It has the pins of its
candidate, which are those of `v0.13.0`, so the pair from 0.14.0-rc.1 differs in the release line alone, and so do
the pairs from 0.13.0 and 0.13.0-rc.2: `Classify` gives one change, the release, record only, with no
`workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no machine replaced, whether or not a run
built sandboxes, phrase `upgrade <name> to 0.14.0`. The twenty-eight older pairs are the ones the candidate had,
below, with the release `0.14.0` in place of the candidate's (`PlanFor` on the thirty-one embedded BOMs, four cases
each, 2026-12-04, on the release commit). `TestUpgradeRollsNoMachine` compares twenty-two of the thirty-one and
passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` hold each pair to its answer. The move from 0.13.0 to the pins of 0.14.0-rc.1 ran on
a lab (one record-only row, 41.6 s); no move to 0.14.0 itself was run.

The pairs of the BOM on `main` after the candidate (the thirty below and 0.14.0-rc.1 to it). `main` had the pins of
the candidate `v0.14.0-rc.1`, so the pair from 0.14.0-rc.1 differed in the release line alone, and so did the pairs
from 0.13.0 and 0.13.0-rc.2: `Classify` gave one change, the release, record only, with no `workload/sandbox` row, no
`/tenantCharts.kubernetes` row, no seed part and no machine replaced, whether or not a run built sandboxes. A
development BOM carries nothing, as before the candidates (below), and on `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.14.0-rc.1` (the twenty-nine below and 0.13.0 to it). It has the pins of
the release `v0.13.0`, so the pair from 0.13.0 differs in the release line alone, and so does the pair from 0.13.0-rc.2:
`Classify` gives one change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes`
row, no seed part and no machine replaced, whether or not a run built sandboxes. The twenty-eight older pairs are the
ones the release had, below. `TestUpgradeRollsNoMachine` compares twenty-one of the thirty and passes, none of them at
step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to
its answer (2026-12-04, on the candidate's commit; phrase `upgrade <name> to 0.14.0-rc.1`). The move from 0.13.0 to
0.14.0-rc.1 ran on one lab (2026-12-04: one record-only row, 41.6 s, nothing replaced or restarted); the others were
read, not run. A development BOM carries nothing, as before the candidates (below), and on `main` the release gate
refuses `-dev` alone.

The pairs of the BOM of the release `v0.13.0` (the twenty-eight below and 0.13.0-rc.2 to it). It has the pins of
its second candidate, so the pair from 0.13.0-rc.2 differs in the release line alone: `Classify` gives one change,
the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes` row, no seed part and no
machine replaced, whether or not a run built sandboxes, phrase `upgrade <name> to 0.13.0`. The twenty-eight older
pairs are the ones the second candidate had, below, with the release `0.13.0` in place of the candidate's: from
0.13.0-rc.1 the release and, where a run built sandboxes, `workload/sandbox` 0.2.1 to 0.2.2; from 0.12.0 and
0.12.0-rc.3 the release and, where a run built sandboxes, `workload/sandbox` 0.1.0 to 0.2.2 (class chart, stage
`workload-platform`, wave 4 with `shared`, no wave with `separate`); from 0.12.0-rc.2 and 0.12.0-rc.1 also
`tenantCharts.kubernetes` 0.1.19 to 0.1.20 (record only); from 0.11.1 and its five candidates four (the release and
the tenant chart, record only, `seed/pc-platform` 0.1.16 to 0.1.19, class chart, stage `cluster`, wave 3, and
`workload/sandbox` to 0.2.2, class added, stage `workload-platform`, wave 4); from 0.11.0, 0.11.0-rc.1,
0.11.0-rc.2, 0.10.2 and 0.10.2-rc.1 the same four (the tenant chart from 0.1.17 or 0.1.16); from 0.10.1,
0.10.1-rc.1 and 0.10.1-rc.2 six (those and `cert-manager` v1.20.2 to v1.21.3 on the seed and on the platform
cluster), all allowed with no part and no functions row; from the nine BOMs on Kubernetes 1.35.10 refused by the
pair gate (22, 23 and 26 changes by `PlanFor`; `PlanFor` on the twenty-nine embedded BOMs, one control plane
machine and one machine per group, four cases each, 2026-12-03, on the release commit). `TestUpgradeRollsNoMachine`
compares twenty of the twenty-nine and passes, none of them at step 0 of a roll, and
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer. Like
the candidates', this BOM carries no unfinished target (`TestRollTowardAKeptCandidateGoesOn`). The move from 0.12.0
to the pins of 0.13.0-rc.1 and from 0.13.0-rc.1 to 0.13.0-rc.2 ran on a lab; no move to 0.13.0 itself was run.

The pairs of the BOM on `main` after the second candidate (the twenty-eight below and 0.13.0-rc.2 to it). `main`
had the pins of the candidate `v0.13.0-rc.2`, so the pair from 0.13.0-rc.2 differed in the release line alone:
`Classify` gave one change, the release, record only, with no `workload/sandbox` row, no `/tenantCharts.kubernetes`
row, no seed part and no machine replaced, whether or not a run built sandboxes. The twenty-eight older pairs were
the ones the candidate had, below. A development BOM carries nothing, as before the candidates (below), and on
`main` the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.13.0-rc.2` (the twenty-seven below and 0.13.0-rc.1 to it). It has the
pins of the candidate `v0.13.0-rc.1` but the sandbox chart: 0.2.2 where the first candidate has 0.2.1, with
`upgradeFrom: ["0.1.0", "0.2.1"]`. So the pair from 0.13.0-rc.1 gives the release, record only, and, where a run built
sandboxes, the row `workload/sandbox` 0.2.1 to 0.2.2 (class chart, stage `workload-platform`), with no
`/tenantCharts.kubernetes` row, no seed part and no machine replaced (`TestSandboxChartMovePlansByPlacement`, plan
files `internal/platformlife/testdata/upgrade/0.13.0-rc.1-to-0.13.0-sandbox-*`); the move changes the image of
`sandbox-proxy` and nothing else (`TestSandboxChartMoveFromTheCandidateChangesOnlyTheProxyImage`). The twenty-seven
older pairs are the ones the first candidate had, below, with the sandbox chart's row to 0.2.2 where it was to 0.2.1.
`TestUpgradeRollsNoMachine` compares nineteen of the twenty-eight and passes, none of them at step 0 of a roll, and
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer
(2026-12-02, on the candidate's commit; phrase `upgrade <name> to 0.13.0-rc.2`). The move from 0.13.0-rc.1 to
0.13.0-rc.2 ran on one lab (2026-12-02 UTC: two rows with `shared` built, 43.5 s, only `sandbox-proxy` rolled); the
others were read, not run. A development BOM carries nothing, as before the candidates (below), and on `main` the
release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.13.0-rc.1` (the twenty-seven previous BOMs to it). It has the pins of
the release `v0.12.0` but the sandbox chart, 0.2.1 (#571). The sandbox chart is a feature component, so its row
depends on the installation (`TestSandboxChartMovePlansByPlacement`). `PlanFor` gives (2026-11-30, on the
candidate's commit, one control plane machine and one machine per group, phrase `upgrade <name> to 0.13.0-rc.1`, all
allowed with no seed part, no machines row and no functions row): from 0.12.0 and 0.12.0-rc.3 the release alone
(record only) for an installation without sandboxes or with sandboxes asked for and not built, and the release and
`workload/sandbox` 0.1.0 to 0.2.1 (class chart, stage `workload-platform`; wave 4 and the Application
`pc-platform-sandbox` with `shared`, no wave and the add-on of `pc-sandbox` with `separate`) where a run built them;
from 0.12.0-rc.2 and 0.12.0-rc.1 the same and `tenantCharts.kubernetes` 0.1.19 to 0.1.20 (record only); from 0.11.1
and its five candidates four changes, the release and the tenant chart (record only), `seed/pc-platform` 0.1.16 to
0.1.19 (class chart, stage `cluster`, wave 3) and `workload/sandbox` to 0.2.1 (class added, stage
`workload-platform`, wave 4); from 0.11.0, 0.11.0-rc.1, 0.11.0-rc.2, 0.10.2 and 0.10.2-rc.1 the same four (the tenant
chart from 0.1.17 or 0.1.16); from 0.10.1, 0.10.1-rc.1 and 0.10.1-rc.2 six (those and `cert-manager` v1.20.2 to
v1.21.3 on the seed and on the platform cluster); from the nine BOMs on Kubernetes 1.35.10 a refusal by the pair gate
(22, 23 and 26 changes). `TestUpgradeRollsNoMachine` compares eighteen of the twenty-seven and passes, none of them
at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair
to its answer. No move to 0.13.0-rc.1 was run anywhere.

The pairs of the BOM on `main` before that candidate (the twenty-six below and 0.12.0 to it). After the `v0.12.0`
tag `main` had the pins of that release, so the pair from 0.12.0 differed in the release line alone, and so did the
pair from 0.12.0-rc.3: `Classify` gave one change, the release, record only, with no seed part and no machine
replaced. #571 then moved the sandbox chart to 0.2.1, and every allowed pair gained the row `workload/sandbox` (class
chart from a BOM that names 0.1.0, class added at 0.2.1 from one that names no sandbox chart).
`TestUpgradeRollsNoMachine` compared eighteen of the twenty-seven and passed, none of them at step 0 of a roll
(2026-11-30). A development BOM carries nothing, as before the candidates (below), and on `main` the release gate
refuses `-dev` alone.

The pairs of the BOM of the release `v0.12.0` (the twenty-five below and 0.12.0-rc.3 to it). It has the pins of its
third candidate, so the pair from 0.12.0-rc.3 differs in the release line alone: `Classify` gives one change, the
release, record only, with no seed part and no machine replaced, phrase `upgrade <name> to 0.12.0`. The twenty-five
older pairs are the ones the third candidate had, below, with the release `0.12.0` in place of the candidate's:
from 0.12.0-rc.2 and 0.12.0-rc.1 two changes (the release and `tenantCharts.kubernetes` 0.1.19 to 0.1.20, both
record only); from 0.11.1 and its five candidates four (those, `seed/pc-platform` 0.1.16 to 0.1.19, class chart,
stage `cluster`, wave 3, and `workload/sandbox` to 0.1.0, class added, stage `workload-platform`, wave 4); from
0.11.0, 0.11.0-rc.1, 0.11.0-rc.2, 0.10.2 and 0.10.2-rc.1 the same four (the tenant chart from 0.1.17 or 0.1.16);
from 0.10.1, 0.10.1-rc.1 and 0.10.1-rc.2 six (those and `cert-manager` v1.20.2 to v1.21.3 on the seed and on the
platform cluster), all allowed with no part; from the nine BOMs on Kubernetes 1.35.10 refused by the pair gate (22,
23 and 26 changes by `PlanFor`; `Classify` and `PlanFor` on the embedded BOMs, 2026-11-29, on the release commit).
`TestUpgradeRollsNoMachine` compares seventeen of the twenty-six and passes, none of them at step 0 of a roll, and
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer. Like
the candidates', this BOM carries no unfinished target (`TestRollTowardAKeptCandidateGoesOn`). The move from 0.11.1
to the pins of 0.12.0-rc.1 and from each candidate to the next ran on a lab; no move to 0.12.0 itself was run.

The pairs of the BOM on `main` after the third candidate (the twenty-five below and 0.12.0-rc.3 to it). `main` had
the pins of the candidate `v0.12.0-rc.3`, so the pair from 0.12.0-rc.3 differed in the release line alone:
`Classify` gave one change, the release, record only, with no `/tenantCharts.kubernetes` row, no `seed/pc-platform`
row, no `workload/sandbox` row, no seed part and no machine replaced. The twenty-five older pairs were the ones the
third candidate had, below. A development BOM carries nothing, as before the candidates (below), and on `main` the
release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.12.0-rc.3` (the twenty-five previous BOMs to it). It moves one pin
against the second candidate: `tenantCharts.kubernetes`, cluster chart 0.1.19 to 0.1.20, record only (the run
writes it on the Kubernetes provider and touches no cluster). `PlanFor` gives (2026-11-29, on the candidate's commit,
one control plane machine and one machine per group): from 0.12.0-rc.2 and from 0.12.0-rc.1 two changes, the
release and the tenant chart, both record only, allowed, with no `seed/pc-platform` row, no `workload/sandbox` row,
no seed part and no machine replaced, phrase `upgrade <name> to 0.12.0-rc.3`, and the same two for an installation
that built `shared` or stored `separate` under either; from 0.11.1 and its five candidates four changes, the release
(record only), the tenant chart 0.1.19 to 0.1.20 (record only), `seed/pc-platform` 0.1.16 to 0.1.19 (class chart,
stage `cluster`, wave 3) and `workload/sandbox` to 0.1.0 (class added, stage `workload-platform`, wave 4), allowed,
with no seed part and no machines row; from 0.11.0, 0.11.0-rc.1, 0.11.0-rc.2, 0.10.2 and 0.10.2-rc.1 the same four
(the tenant chart from 0.1.17 or 0.1.16); from 0.10.1, 0.10.1-rc.1 and 0.10.1-rc.2 six; from the nine BOMs on
Kubernetes 1.35.10 a refusal by the pair gate (22, 23 and 26 changes). `TestUpgradeRollsNoMachine` compares sixteen
of the twenty-five and passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` hold each pair to its answer. The move from 0.12.0-rc.2 to 0.12.0-rc.3 ran on one
lab (2026-11-29 UTC: two record-only rows, 13.6 s, nothing rolled); the others were read, not run.

The pairs of the BOM on `main` before that candidate (the twenty-four below and 0.12.0-rc.2 to it). `main` had the
pins of the candidates `v0.12.0-rc.1` and `v0.12.0-rc.2`, so the pairs from 0.12.0-rc.1 and from 0.12.0-rc.2
differed in the release line alone: `Classify` gave one change, the release, record only, with no
`seed/pc-platform` row, no `workload/sandbox` row, no seed part and no machine replaced. The twenty-three older
pairs were the ones the second candidate had, below. `TestUpgradeRollsNoMachine` compared sixteen of the
twenty-five and passed, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` held each pair to its answer (2026-11-27). A development BOM carries nothing, as
before the candidates (below), and on `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.12.0-rc.2` (the twenty-four previous BOMs to it). It has the pins of the
candidate `v0.12.0-rc.1`. `PlanFor` gives (2026-11-27, on the candidate's commit, one control plane machine and one
machine per group): from 0.12.0-rc.1 one change, the release, record only, allowed, with no `seed/pc-platform` row,
no `workload/sandbox` row, no seed part and no machine replaced, phrase `upgrade <name> to 0.12.0-rc.2`, and the
same one change for an installation that built `shared` or `separate` under it; from 0.11.1 and its five
candidates three changes, the release (record only), `seed/pc-platform` 0.1.16 to 0.1.19 (class chart, stage
`cluster`, wave 3) and `workload/sandbox` to 0.1.0 (class added, stage `workload-platform`, wave 4), allowed, with
no seed part and no machines row; from 0.11.0, 0.11.0-rc.1, 0.11.0-rc.2, 0.10.2 and 0.10.2-rc.1 four; from 0.10.1,
0.10.1-rc.1 and 0.10.1-rc.2 six; from the nine BOMs on Kubernetes 1.35.10 a refusal by the pair gate (22, 23 and
26 changes), as for the first candidate below. `TestUpgradeRollsNoMachine` compares fifteen of the twenty-four and
passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` hold each pair to its answer. One move to the pins of this BOM ran on a lab,
under the first candidate's name (from 0.11.1 to 0.12.0-rc.1, 2026-11-26: the rollout check on a real ArgoCD, a
run of 56 s, no machine replaced); no move to 0.12.0-rc.2 was run anywhere.

The pairs of the BOM on `main` before that candidate (the twenty-three below and 0.12.0-rc.1 to it). `main` had the
pins of the candidate `v0.12.0-rc.1`, the sandbox chart and the platform's cluster chart 0.1.19 among them, so the
pair from 0.12.0-rc.1 differed in the release line alone: `Classify` gave one change, the release, record only,
with no `seed/pc-platform` row, no `workload/sandbox` row, no seed part and no machine replaced. The twenty-three
older pairs were the ones the candidate had, below. `TestUpgradeRollsNoMachine` compared fifteen of the twenty-four
and passed, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` held each pair to its answer (2026-11-26). A development BOM carries nothing, as
before the candidates (below), and on `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.12.0-rc.1` (the twenty-three previous BOMs to it). It has the pins of
the release `v0.11.1` but the platform's own cluster chart, 0.1.19, and the sandbox chart, 0.1.0 (#483). `PlanFor`
gives (2026-11-26, on the candidate's commit, one control plane machine and one machine per group): from 0.11.1 and
its five candidates three changes, the release (record only), `seed/pc-platform` 0.1.16 to 0.1.19 (class chart,
stage `cluster`, wave 3) and `workload/sandbox` to 0.1.0 (class added, stage `workload-platform`, wave 4), allowed,
with no seed part, no machines row and no machine replaced, phrase `upgrade <name> to 0.12.0-rc.1`; from 0.11.0,
0.11.0-rc.1 and 0.11.0-rc.2 four (those and `tenantCharts.kubernetes` 0.1.17 to 0.1.19, record only); from 0.10.2
and 0.10.2-rc.1 the same four (the tenant chart from 0.1.16); from 0.10.1, 0.10.1-rc.1 and 0.10.1-rc.2 six (those
and `cert-manager` v1.20.2 to v1.21.3 on the seed and on the platform cluster, class chart, wave 1; from
0.10.1-rc.1 the tenant chart and `pc-platform` move from 0.1.15); from the nine BOMs on Kubernetes 1.35.10 a
refusal by the pair gate (22 changes from 0.10.0 and 0.10.0-rc.1, 23 from the four of 0.9, 26 from the three of
0.8). `TestUpgradeRollsNoMachine` compares fourteen of the twenty-three and passes, none of them at step 0 of a
roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its
answer. This BOM carries no unfinished target (`TestRollTowardAKeptCandidateGoesOn`). No move to 0.12.0-rc.1 was
run anywhere.

The pairs of the BOM on `main` before that candidate (the twenty-two below and 0.11.1 to it). After the `v0.11.1`
tag `main` had the pins of that release, so the pair from 0.11.1 differed in the release line alone, and so did the
pairs from its five candidates: `Classify` gave one change, the release, record only, with no seed part and no
machine replaced. #483 then moved the platform's cluster chart to 0.1.19 and added the sandbox chart, and each of
those pairs had three changes; every older allowed pair gained the same two rows. `TestUpgradeRollsNoMachine`
compared fourteen of the twenty-three and passed, none of them at step 0 of a roll (2026-11-26). A development BOM
carries nothing, as before the candidates (below), and on `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the release `v0.11.1` (the twenty-one below and 0.11.1-rc.5 to it). It has the pins of its
five candidates, so the pairs from those five differ in the release line alone: `Classify` gives one change, the
release, record only, with no seed part and no machine replaced, phrase `upgrade <name> to 0.11.1`. The seventeen
older pairs are the ones the candidates had, below, with the release `0.11.1` in place of the candidate's: from
0.11.0, 0.11.0-rc.1 and 0.11.0-rc.2 two changes (the release and `tenantCharts.kubernetes` 0.1.17 to 0.1.19, both
record only), from 0.10.2 and 0.10.2-rc.1 the same two (the chart from 0.1.16), from 0.10.1 and 0.10.1-rc.2 four
(those and `cert-manager` v1.20.2 to v1.21.3 on the seed and on the platform cluster, class chart), from
0.10.1-rc.1 five (the tenant chart from 0.1.15, and also `pc-platform` 0.1.15 to 0.1.16), all allowed with no
part; from the nine BOMs on Kubernetes 1.35.10 refused by the pair gate on both cert-manager rows (`Classify` on
the embedded BOMs, 2026-11-26, on the release commit). `TestUpgradeRollsNoMachine` compares thirteen of the
twenty-two and passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` hold each pair to its answer. Like the candidates', this BOM carries no
unfinished target (`TestRollTowardAKeptCandidateGoesOn`). The moves from 0.11.0 to 0.11.1-rc.1 and from each
candidate to the next, with these pins, ran on a lab; no move to 0.11.1 itself was run.

The pairs of the BOM on `main` after the fifth candidate (the twenty-one below and 0.11.1-rc.5 to it). `main` had
the pins of the candidate `v0.11.1-rc.5`, so the pair from 0.11.1-rc.5 differed in the release line alone:
`Classify` gave one change, the release, record only, with no seed part and no machine replaced. The twenty-one
older pairs were the ones the candidate had, below. A development BOM carries nothing, as before the candidate
(below), and on `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.11.1-rc.5` (the twenty-one previous BOMs to it). It has the pins of the
candidates `v0.11.1-rc.1`, `v0.11.1-rc.2`, `v0.11.1-rc.3` and `v0.11.1-rc.4`: the files differ in the release line
alone. `PlanFor` gives (2026-11-25, on the candidate's commit): from 0.11.1-rc.4, 0.11.1-rc.3, 0.11.1-rc.2 and
0.11.1-rc.1 one change, the release, record only, allowed, with no seed part and no machine replaced, phrase
`upgrade <name> to 0.11.1-rc.5`; from 0.11.0, 0.11.0-rc.1 and 0.11.0-rc.2 two changes, the release and
`tenantCharts.kubernetes` 0.1.17 to 0.1.19, both record only, allowed; from 0.10.2 and 0.10.2-rc.1 the same two (the
chart from 0.1.16); from 0.10.1 and 0.10.1-rc.2 four (those and `cert-manager` v1.20.2 to v1.21.3 on the seed and on
the platform cluster, class chart, wave 1); from 0.10.1-rc.1 five (the tenant chart from 0.1.15, and also
`pc-platform` 0.1.15 to 0.1.16, stage `cluster`, wave 3); from the nine BOMs on Kubernetes 1.35.10 a refusal by the
pair gate, as for the candidates before it. `TestUpgradeRollsNoMachine` compares twelve of the twenty-one and
passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` hold each pair to its answer. This BOM carries no unfinished target
(`TestRollTowardAKeptCandidateGoesOn`). The move from 0.11.1-rc.4 to 0.11.1-rc.5 ran on one lab (2026-11-25 UTC:
one record-only row, 8.5 s, no VM restarted); the others were read, not run.

The pairs of the BOM on `main` before that candidate (the twenty below and 0.11.1-rc.4 to it). `main` had the pins
of the candidate `v0.11.1-rc.4`, so the pair from 0.11.1-rc.4 differed in the release line alone: `Classify` gave
one change, the release, record only, with no seed part and no machine replaced. The twenty older pairs were the
ones that candidate had, below. A development BOM carries nothing, as before the candidate (below), and on `main`
the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.11.1-rc.4` (the twenty previous BOMs to it). It has the pins of the
candidates `v0.11.1-rc.1`, `v0.11.1-rc.2` and `v0.11.1-rc.3`: the files differ in the release line alone. `PlanFor`
gives (2026-11-25, on the candidate's commit): from 0.11.1-rc.3, 0.11.1-rc.2 and 0.11.1-rc.1 one change, the
release, record only, allowed, with no seed part and no machine replaced, phrase `upgrade <name> to 0.11.1-rc.4`;
from 0.11.0, 0.11.0-rc.1 and 0.11.0-rc.2 two changes, the release and `tenantCharts.kubernetes` 0.1.17 to 0.1.19,
both record only, allowed; from 0.10.2 and 0.10.2-rc.1 the same two (the chart from 0.1.16); from 0.10.1 and
0.10.1-rc.2 four (those and `cert-manager` v1.20.2 to v1.21.3 on the seed and on the platform cluster, class chart,
wave 1); from 0.10.1-rc.1 five (the tenant chart from 0.1.15, and also `pc-platform` 0.1.15 to 0.1.16, stage
`cluster`, wave 3); from the nine BOMs on Kubernetes 1.35.10 a refusal by the pair gate, as for the candidates
before it. `TestUpgradeRollsNoMachine` compares eleven of the twenty and passes, none of them at step 0 of a roll,
and `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer.
This BOM carries no unfinished target (`TestRollTowardAKeptCandidateGoesOn`). One move to 0.11.1-rc.4 was run, on
one lab on 2026-11-24 (UTC), from 0.11.1-rc.3: the plan had that one row, and the run replaced no machine.

The pairs of the BOM on `main` before that candidate (the nineteen below and 0.11.1-rc.3 to it). `main` had the
pins of the candidate `v0.11.1-rc.3`, so the pair from 0.11.1-rc.3 differed in the release line alone: `Classify`
gave one change, the release, record only, with no seed part and no machine replaced. The nineteen older pairs
were the ones that candidate had, below. A development BOM carries nothing, as before the candidate (below), and
on `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.11.1-rc.3` (the nineteen previous BOMs to it). It has the pins of the
candidates `v0.11.1-rc.1` and `v0.11.1-rc.2`: the files differ in the release line alone. `PlanFor` gives
(2026-11-24, on the candidate's commit): from 0.11.1-rc.2 and from 0.11.1-rc.1 one change, the release, record
only, allowed, with no seed part and no machine replaced, phrase `upgrade <name> to 0.11.1-rc.3`; from 0.11.0,
0.11.0-rc.1 and 0.11.0-rc.2 two changes, the release and `tenantCharts.kubernetes` 0.1.17 to 0.1.19, both record
only, allowed; from 0.10.2 and 0.10.2-rc.1 the same two (the chart from 0.1.16); from 0.10.1 and 0.10.1-rc.2 four
(those and `cert-manager` v1.20.2 to v1.21.3 on the seed and on the platform cluster, class chart, wave 1); from
0.10.1-rc.1 five (also `pc-platform` 0.1.15 to 0.1.16, stage `cluster`, wave 3); from the nine BOMs on Kubernetes
1.35.10 a refusal by the pair gate, as for the candidates before it. `TestUpgradeRollsNoMachine` compares ten of
the nineteen and passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` hold each pair to its answer. This BOM carries no unfinished target
(`TestRollTowardAKeptCandidateGoesOn`). One move to 0.11.1-rc.3 was run, on one lab on 2026-11-24, from
0.11.1-rc.2: the plan had that one row, and the run replaced no machine.

The pairs of the BOM on `main` before that candidate (the eighteen below and 0.11.1-rc.2 to it). `main` had the
pins of the candidate `v0.11.1-rc.2`, so the pair from 0.11.1-rc.2 differed in the release line alone: `Classify`
gave one change, the release, record only, with no seed part and no machine replaced. The eighteen older pairs
were the ones that candidate had, below. A development BOM carries nothing, as before the candidate (below), and
on `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.11.1-rc.2` (the eighteen previous BOMs to it). It has the pins of the
candidate `v0.11.1-rc.1`: the two files differ in the release line alone. `PlanFor` gives (2026-11-24, on the
candidate's commit): from 0.11.1-rc.1 one change, the release, record only, allowed, with no seed part and no
machine replaced, phrase `upgrade <name> to 0.11.1-rc.2`; from 0.11.0, 0.11.0-rc.1 and 0.11.0-rc.2 two changes, the
release and `tenantCharts.kubernetes` 0.1.17 to 0.1.19, both record only, allowed; from 0.10.2 and 0.10.2-rc.1 the
same two (the chart from 0.1.16); from 0.10.1 and 0.10.1-rc.2 four (those and `cert-manager` v1.20.2 to v1.21.3 on
the seed and on the platform cluster, class chart, wave 1); from 0.10.1-rc.1 five (also `pc-platform` 0.1.15 to
0.1.16, stage `cluster`, wave 3); from the nine BOMs on Kubernetes 1.35.10 a refusal by the pair gate, as for the
candidate before it. `TestUpgradeRollsNoMachine` compares nine of the eighteen and passes, none of them at step 0
of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its
answer. This BOM carries no unfinished target (`TestRollTowardAKeptCandidateGoesOn`). One move to 0.11.1-rc.2 was
run, on one lab on 2026-11-23, from 0.11.1-rc.1: the plan had that one row, and the run replaced no machine.

The pairs of the BOM on `main` before that candidate (the seventeen below and 0.11.1-rc.1 to it). `main` had the
pins of the candidate `v0.11.1-rc.1`, so the pair from 0.11.1-rc.1 differed in the release line alone: `Classify`
gave one change, the release, record only, with no seed part and no machine replaced. The seventeen older pairs
were the ones that candidate had, below. A development BOM carries nothing: on a build of `main`, an installation
on 0.10.0 that stands in the replacement of its machines toward 0.10.1-rc.1, 0.10.1-rc.2 or 0.10.1 goes on to that
target with a Retry, by the kept file, with nothing to confirm (`TestRollTowardAKeptCandidateGoesOn`). On `main`
the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.11.1-rc.1` (the seventeen previous BOMs to it). It has the pins of the
release `v0.11.0` but `tenantCharts.kubernetes` 0.1.19. `PlanFor` gives (2026-11-23, on the candidate's commit, one
control plane machine and one machine per group): from 0.11.0, 0.11.0-rc.1 and 0.11.0-rc.2 two changes, the release
and `tenantCharts.kubernetes` 0.1.17 to 0.1.19, both record only, allowed, with no seed part and no machine
replaced, phrase `upgrade <name> to 0.11.1-rc.1`; from 0.10.2 and 0.10.2-rc.1 the same two (the chart from 0.1.16);
from 0.10.1 and 0.10.1-rc.2 four (those and `cert-manager` v1.20.2 to v1.21.3 on the seed and on the platform
cluster, class chart, wave 1); from 0.10.1-rc.1 five (also `pc-platform` 0.1.15 to 0.1.16, stage `cluster`, wave
3); from the nine BOMs on Kubernetes 1.35.10 a refusal by the pair gate (21 changes from 0.10.0 and 0.10.0-rc.1, 22
from the four of 0.9, 25 from the three of 0.8). `TestUpgradeRollsNoMachine` compares eight of the seventeen and
passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` hold each pair to its answer. This BOM carries no unfinished target
(`TestRollTowardAKeptCandidateGoesOn`). One move to 0.11.1-rc.1 was run, on one lab on 2026-11-23, from 0.11.0: the
plan had those two rows, and the run replaced no machine.

The pairs of the BOM on `main` before that candidate (the sixteen below and 0.11.0 to it). After the `v0.11.0` tag
`main` had the pins of that release, so the pair from 0.11.0 differed in the release line alone, and so did the
pairs from 0.11.0-rc.2 and 0.11.0-rc.1: `Classify` gave one change, the release, record only, with no seed part and
no machine replaced. #442 then moved `tenantCharts.kubernetes` to 0.1.19, and each of those pairs had two changes,
both record only. The fourteen older pairs were the ones the release had, below, with that chart at 0.1.19. A
development BOM carries nothing: on a build of `main`, an installation on 0.10.0 that stands in the replacement of
its machines toward 0.10.1-rc.1, 0.10.1-rc.2 or 0.10.1 goes on to that target with a Retry, by the kept file, with
nothing to confirm (`TestRollTowardAKeptCandidateGoesOn`). On `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the release `v0.11.0` (the fifteen below and 0.11.0-rc.2 to it). It has the pins of the
candidates `v0.11.0-rc.1` and `v0.11.0-rc.2`, so the pairs from those two differ in the release line alone:
`Classify` gives one change, the release, record only, with no seed part and no machine replaced, phrase
`upgrade <name> to 0.11.0`. The fourteen older pairs are the ones the candidates had, below, with the release
`0.11.0` in place of the candidate's: from 0.10.2 and 0.10.2-rc.1 two changes (the release and
`tenantCharts.kubernetes` 0.1.16 to 0.1.17, both record only), from 0.10.1 and 0.10.1-rc.2 four (those and the two
cert-manager rows), from 0.10.1-rc.1 five (also `pc-platform` 0.1.15 to 0.1.16), all allowed with no part; from the
nine BOMs on Kubernetes 1.35.10 refused by the pair gate on both cert-manager rows (`Classify` on the embedded BOMs,
2026-11-22, on the release commit). `TestUpgradeRollsNoMachine` compares seven of the sixteen and passes, none of
them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold
each pair to its answer. Like the candidates', this BOM carries no unfinished target: an installation on 0.10.0 that
stands in the replacement of its machines toward 0.10.1-rc.1, 0.10.1-rc.2 or 0.10.1 goes on to that target with a
Retry, by the kept file, because the move from 0.10.0 to 0.11.0 is refused by the pair gate
(`TestRollTowardAKeptCandidateGoesOn`). The moves from 0.10.2-rc.1 to 0.11.0-rc.1 and from 0.11.0-rc.1 to
0.11.0-rc.2, with these pins, ran on a lab; no move to 0.11.0 itself was run.

The pairs of the BOM on `main` after the second candidate (the fifteen below and 0.11.0-rc.2 to it). `main` had the
pins of the candidate `v0.11.0-rc.2`, so the pairs from 0.11.0-rc.2 and 0.11.0-rc.1 differed in the release line
alone: `Classify` gave one change, the release, record only. A development BOM carries nothing: on a build of
`main`, an installation on 0.10.0 that stands in the replacement of its machines toward 0.10.1-rc.1, 0.10.1-rc.2 or
0.10.1 goes on to that target with a Retry, by the kept file, with nothing to confirm
(`TestRollTowardAKeptCandidateGoesOn`). On `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.11.0-rc.2` (the fifteen previous BOMs to it). It has the pins of the
candidate `v0.11.0-rc.1`, so the pair from 0.11.0-rc.1 differs in the release line alone: `PlanFor` gives one change,
the release, record only, allowed, with no seed part and no machine replaced, phrase
`upgrade <name> to 0.11.0-rc.2` (2026-11-22, on the candidate's commit, one control plane machine and one machine per
group). The fourteen older pairs are the ones `v0.11.0-rc.1` had, below, with the release `0.11.0-rc.2` in place of
`0.11.0-rc.1`: two, four and five changes allowed, and 21, 22 or 25 refused by the pair gate.
`TestUpgradeRollsNoMachine` compares six of the fifteen and passes, none of them at step 0 of a roll, and
`TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold each pair to its answer. This BOM
carries no unfinished target (`TestRollTowardAKeptCandidateGoesOn`). The move from 0.11.0-rc.1 to 0.11.0-rc.2 ran on
one lab (2026-11-22: one record-only row, 8.5 s, no VM restarted); the others were read, not run.

The pairs of the BOM on `main` before that candidate (the fourteen below and 0.11.0-rc.1 to it). `main` had the pins
of the candidate `v0.11.0-rc.1`, so the pair from 0.11.0-rc.1 differed in the release line alone: `Classify` gave one
change, the release, record only, with no seed part and no machine replaced. A development BOM carries nothing: on a
build of `main`, an installation on 0.10.0 that stands in the replacement of its machines toward 0.10.1-rc.1,
0.10.1-rc.2 or 0.10.1 goes on to that target with a Retry, by the kept file, with nothing to confirm
(`TestRollTowardAKeptCandidateGoesOn`). On `main` the release gate refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.11.0-rc.1` (the fourteen previous BOMs to it). It has the pins `main`
had: those of the release `v0.10.2` but `tenantCharts.kubernetes` 0.1.17. `PlanFor` gives (2026-11-21, on the
candidate's commit, one control plane machine and one machine per group): from 0.10.2 and 0.10.2-rc.1 two changes,
the release and `tenantCharts.kubernetes` 0.1.16 to 0.1.17, both record only, allowed, no part, phrase
`upgrade <name> to 0.11.0-rc.1`; from 0.10.1 and 0.10.1-rc.2 four (those and the two cert-manager rows); from
0.10.1-rc.1 five (also `pc-platform` 0.1.15 to 0.1.16); from the nine BOMs on Kubernetes 1.35.10 21, 22 or 25,
refused by the pair gate on both cert-manager rows. `TestUpgradeRollsNoMachine` compares five of the fourteen and
passes, none of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and
`TestPreviousBOMsMoveCertManager` hold each pair to its answer. Like 0.10.2's, this BOM carries no unfinished target:
an installation on 0.10.0 that stands in the replacement of its machines toward 0.10.1-rc.1, 0.10.1-rc.2 or 0.10.1
goes on to that target with a Retry, by the kept file (`TestRollTowardAKeptCandidateGoesOn`). The move from
0.10.2-rc.1 to 0.11.0-rc.1 ran on one lab on 2026-11-21: two record-only rows, 39.6 s, no Proxmox write.

The pairs of the BOM on `main` before the candidate (the thirteen below and 0.10.2 to it). After the `v0.10.2` tag
`main` had the pins of that release, so the pair from 0.10.2 differed in the release line alone; #418 then moved
`tenantCharts.kubernetes` to 0.1.17, which added that record-only row to the pairs from 0.10.1-rc.2 to 0.10.2
(`TestPreviousBOMsMoveCertManager`, the test now named `TestPreviousBOMsMoveWithTheKubernetesBump`). A development BOM carries nothing: on a build of `main`, an installation on 0.10.0
that stands in the replacement of its machines toward 0.10.1-rc.1, 0.10.1-rc.2 or 0.10.1 goes on to that target with
a Retry, by the kept file, with nothing to confirm (`TestRollTowardAKeptCandidateGoesOn`). On `main` the release gate
refuses `-dev` alone.

The pairs of the BOM of the release `v0.10.2` (the twelve below and 0.10.2-rc.1 to it). It has the pins of the
candidate `v0.10.2-rc.1`, so the pair from 0.10.2-rc.1 differs in the release line alone: `PlanFor` gives one change,
the release, record only, with no part and no machine replaced. The twelve older pairs are the ones the candidate
had, below, with the release `0.10.2` in place of `0.10.2-rc.1`: from 0.10.1 and 0.10.1-rc.2 three changes, allowed,
no part, phrase `upgrade <name> to 0.10.2`; from 0.10.1-rc.1 five; from the nine BOMs on Kubernetes 1.35.10 21, 22 or
25, refused by the pair gate on both cert-manager rows (`PlanFor`, one control plane machine and one machine per
group, 2026-11-21, on the release commit). `TestUpgradeRollsNoMachine` compares four of the thirteen and passes, none
of them at step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` and `TestPreviousBOMsMoveCertManager` hold
each pair to its answer. Like the candidate's, this BOM carries no unfinished target: an installation on 0.10.0 that
stands in the replacement of its machines toward 0.10.1-rc.1, 0.10.1-rc.2, 0.10.1 or 0.10.2-rc.1 goes on to that
target with a Retry, by the kept file, because the move from 0.10.0 to 0.10.2 is refused by the pair gate
(`TestRollTowardAKeptCandidateGoesOn`). The move from 0.10.1 to 0.10.2-rc.1, with these pins, ran on a lab; no move
to 0.10.2 itself was run.

The pairs of the BOM on `main` after the candidate (the twelve below and 0.10.2-rc.1 to it). `main` had the pins of
the candidate `v0.10.2-rc.1`, so the pair from 0.10.2-rc.1 differed in the release line alone: `Classify` gave one
change, the release, record only. A development BOM carries nothing: on a build of `main`, an installation on 0.10.0
that stands in the replacement of its machines toward 0.10.1-rc.1, 0.10.1-rc.2 or 0.10.1 goes on to that target with
a Retry, by the kept file, with nothing to confirm (`TestRollTowardAKeptCandidateGoesOn`). On `main` the release gate
refuses `-dev` alone.

The pairs of the BOM of the candidate `v0.10.2-rc.1` (the twelve previous BOMs to it). It has the pins `main`
had, below, with the release `0.10.2-rc.1` in place of `0.11.0-dev`, so `Classify` gives the same answers, and
`PlanFor` gives them as plans (2026-11-21, on the candidate's commit): from 0.10.1 and 0.10.1-rc.2 three changes,
allowed, no part, phrase `upgrade <name> to 0.10.2-rc.1`; from 0.10.1-rc.1 five; from the nine BOMs on Kubernetes
1.35.10 21 (0.10.0, 0.10.0-rc.1), 22 (0.9.0, 0.9.1 and the candidates of 0.9.0) or 25 (the three 0.8.x BOMs),
refused by the pair gate on both cert-manager rows. A release BOM that moves cert-manager carries no unfinished
target: an installation on 0.10.0 that stands in the replacement of its machines toward 0.10.1-rc.1, 0.10.1-rc.2 or
0.10.1 goes on to that target with a Retry, by the kept file, and the plan offers 0.10.2-rc.1 as `replacement`,
refused by the pair gate (`TestRollTowardAKeptCandidateGoesOn`). The move from 0.10.1 to 0.10.2-rc.1 ran on one lab
(2026-11-21); the others were read, not run.

The pairs of the BOM on `main` before the candidate (the eleven below and 0.10.1 to it). `main` had the pins of the release
`v0.10.1` but cert-manager, v1.21.3 on both entries with `upgradeFrom: ["v1.20.2"]` (the chart mirror's
`charts-mirror-v2` run, digest `sha256:0f159f17f9ed152737a96aa113f042c43ce1b28061660d14aef7d5c6c2a88600`). So
`Classify` gives, with no seed part and no machine replaced: from 0.10.1 and 0.10.1-rc.2 three changes, the release
(record only) and `seed/cert-manager` and `workload/cert-manager` (chart, wave 1); from 0.10.1-rc.1 the same and
`tenantCharts.kubernetes` and `pc-platform` 0.1.15 to 0.1.16, five. The nine BOMs on Kubernetes 1.35.10 are refused:
the pair moves k3s, Kubernetes and the node image too, and both cert-manager rows carry the pair gate's sentence.
`TestPreviousBOMsMoveCertManager` states each answer by name; `TestUpgradeRollsNoMachine` compares the three allowed
pairs and passes, `TestThirdPartyMoveRenders` pulls both cert-manager versions from the mirror by digest and
passes, and `TestPreviousBOMsMoveAsTheirPinsDiffer` holds each allowed pair to its split (2026-11-21). A development BOM carries nothing:
on a build of `main`, an installation that stands in the replacement of its machines toward 0.10.1-rc.1,
0.10.1-rc.2 or 0.10.1 goes on to that target with a Retry, by the kept file, with nothing to confirm
(`TestRollTowardAKeptCandidateGoesOn`). Only `-dev` refuses the three allowed pairs on `main`.

The pairs of the BOM of the release `v0.10.1` (the ten below and 0.10.1-rc.2 to it). It has the pins of the
candidate `v0.10.1-rc.2`, so the pair from 0.10.1-rc.2 differs in the release line alone: `PlanFor` gives one change,
the release, record only, with no seed part and no machine replaced. The ten older pairs are the ones the candidate
had, below, with the release `0.10.1` in place of `0.10.1-rc.2`: 3 changes from 0.10.1-rc.1, 19 from 0.10.0-rc.1 and
0.10.0, 20 from 0.9.0, 0.9.1 and the candidates of 0.9.0, 23 from the three 0.8.x BOMs, each allowed, the nine
older ones in two parts, with no refusal. `TestUpgradeRollsNoMachine` compares all eleven and passes, nine of them at
step 0 of a roll, and `TestPreviousBOMsMoveAsTheirPinsDiffer` holds each pair to its split (2026-11-21, on the
release commit). A release BOM carries an unfinished target: an installation on 0.10.0 that stands in the
replacement of its machines toward 0.10.1-rc.1 or 0.10.1-rc.2 after a step goes on to 0.10.1 with a Retry,
`carried` the candidate, 19 changes, nothing to confirm (`TestRollTowardAKeptCandidateGoesOn`). One whose seed part
ran under a candidate and whose replacement has not begun goes on to that candidate with an apply without a target,
and the plan offers 0.10.1 as `replacement`, with the phrase `upgrade <name> to 0.10.1 and replace its machines`
(`PlanFor`, 2026-11-21). No move to 0.10.1 was run anywhere.

The pairs of the BOM of the candidate `v0.10.1-rc.2` (0.8.0, 0.8.1, 0.8.2, 0.9.0-rc.1, 0.9.0-rc.2, 0.9.0, 0.9.1, 0.10.0-rc.1, 0.10.0 and
0.10.1-rc.1 to it). It has the Kubernetes pins of the candidate `v0.10.1-rc.1` and cluster chart 0.1.16 where that one
has 0.1.15, so the pair from 0.10.1-rc.1 differs in the release line, in `tenantCharts.kubernetes` and in `pc-platform`,
0.1.15 to 0.1.16: `PlanFor` gives three changes, two record only and one of class chart (stage `cluster`, wave 3), with
no seed part and no machine replaced. The nine older pairs each carry the move to Kubernetes 1.36.6 below, with
`pc-platform` to 0.1.16: 19 changes from 0.10.0-rc.1 and 0.10.0 (the 17 of the first candidate, the tenant chart and
`pc-platform` 0.1.15 to 0.1.16), 20 from 0.9.0, 0.9.1 and the candidates of 0.9.0, 23 from the three 0.8.x BOMs, each
allowed, in two parts, with no refusal. `pc-platform` lists 0.1.13, 0.1.14 and 0.1.15 in `upgradeFrom`.
`TestUpgradeRollsNoMachine` compares all ten and passes, nine of them at step 0 of a roll (cluster charts 0.1.13,
0.1.14 and 0.1.15 pulled from the registry), and
`TestPreviousBOMsMoveAsTheirPinsDiffer` holds each pair to that split: no seed or machines row without another k3s or
Kubernetes pin, and no such pin without its row (2026-11-20). An installation that stands in the replacement of its
machines toward 0.10.1-rc.1 (installed 0.10.0, `roll.step` 1 to 4) gets, from `PlanFor` without a target, the move to
0.10.1-rc.2 as the upgrade in progress: `carried` 0.10.1-rc.1, 19 changes, nothing to confirm, part `seed` done, part
`platform` allowed; a Retry records 0.10.1-rc.2 as the target and keeps the step. Before the replacement has begun
(seed part done, no step) and after its last unit an apply without a target goes on to 0.10.1-rc.1, and the plan
offers the move to 0.10.1-rc.2 as `replacement` (before the replacement has begun with the phrase
`upgrade <name> to 0.10.1-rc.2 and replace its machines`). None of these moves was run anywhere.

The pairs of the BOM of the candidate `v0.10.1-rc.1` (the nine before it to
it). All nine differ from it in the seed's k3s (`v1.35.10+k3s1` to `v1.36.6+k3s1`), in the Kubernetes version (1.35.10 to
1.36.6) and in its node image, each one minor up: every pair replaces the seed's k3s and every machine of the platform
cluster, and `TestUpgradeRollsNoMachine` compares all nine at step 0 of the roll and passes (2026-11-20; cluster chart
0.1.13 and 0.1.14 pulled from the registry). On the candidate's commit, `PlanFor` on an installation of
one control plane machine and one machine per group gives, from each of the nine: allowed, no refusal, two parts (`seed`
with the phrase `upgrade <name> to <release>`, `platform` blocked by `seed_not_upgraded` until the seed's k3s has moved
and then with `upgrade <name> to <release> and replace its machines`), the row `roll`, `seed.k3s` with four `site` rows, two `machines`
rows, four `roll/<unit>` and four `roll-vm/<unit>` rows; 17 changes from 0.10.0-rc.1 and 0.10.0, 20 from 0.9.0, 0.9.1 and
the candidates of 0.9.0, 23 from the three 0.8.x BOMs (read again on 2026-11-20). None of these moves was run anywhere. The differences next to
those three entries are the ones the BOM of 0.10.0 had. From the three 0.8.x BOMs, the BOMs
differ in the release line, in `tenantCharts.kubernetes` and `tenantCharts.database` and in the four
components of the product's own charts, `pc-platform` 0.1.13 to 0.1.15 and
`capi`, `capi-tenant` and `platform` 0.1.2 to 0.1.3. Each of the four lists the
old version in `upgradeFrom`, and platform chart 0.1.3 differs from 0.1.2 in the provider's
ClusterRole alone. From 0.9.0-rc.1, 0.9.0-rc.2, 0.9.0 and 0.9.1 the BOMs differ in the release line, in the
two tenant charts and in `pc-platform`, 0.1.14 to 0.1.15. `pc-platform` lists both 0.1.13 and 0.1.14 in
`upgradeFrom`: a build takes only its own BOM as a target, so dropping 0.1.13 would leave a 0.8.x platform
no move without a 0.9 release in between. From 0.10.0-rc.1 and 0.10.0 the BOMs differ in the release line alone.
So the classifier allows all nine pairs. On the release commit of `v0.10.0` the plan from each
of the three 0.8.x BOMs is allowed with seven changes and no refusal, the plan from 0.9.0, 0.9.1
and each candidate of 0.9.0 with four changes, and the plan from 0.10.0-rc.1 with one change, the
release, record only (`Classify` on the eight pairs, 2026-11-20). No move to 0.10.0 was run
anywhere. On the commit of the candidate `v0.10.0-rc.1` the plan from each
of the three 0.8.x BOMs is allowed with seven changes and no refusal, and the plan from 0.9.0,
0.9.1 and each candidate of 0.9.0 with four changes: the release and the two tenant charts, record
only, and `pc-platform` 0.1.14 to 0.1.15, class chart, stage `cluster` (`PlanFor` on the seven
pairs, 2026-11-20). One of these moves was run on a lab: 0.9.1 to 0.10.0-rc.1, on 2026-11-20
(22.8 seconds, no machine replaced). On the release
commit of `v0.9.1` the plan from each of the three 0.8.x BOMs is allowed with six changes
and no refusal, and the plan from 0.9.0 and from each candidate's BOM with one change, the
release, record only (`Classify` on the six pairs, 2026-11-19). On the release
commit of `v0.9.0` the plan from each of the three 0.8.x BOMs is allowed with six changes
and no refusal, and the plan from each candidate's BOM with one change, the release,
record only. On the
commits of the candidates `v0.9.0-rc.1` and `v0.9.0-rc.2` the plan of each of the three
0.8.x BOMs is allowed, with six changes and no refusal; on that of `v0.9.0-rc.2` the plan
from 0.9.0-rc.1 is allowed with one change, the release, record only. One of these moves
was run on a lab: 0.8.0 to 0.9.0-rc.1, on 2026-11-19, on a platform without tenants (72.8
seconds, no machine replaced). The others were not; 0.8.0 to 0.9.0 was run on one
production site, and no move to 0.9.1 anywhere.

Not checked: that a chart of `proxcloud-platform` whose version changes is safe
to sync over the old one (its templates are RBAC, AppProjects, a MetalLB pool
and the clusterctl hook; review the diff). A chart version that changes its hook alone is recorded
as moved without the hook running: ArgoCD syncs only an Application whose rendered objects differ,
and a hook is not among them (seen on the lab on 2026-11-19). Such a version must also change a
rendered object, or the run must learn to ask for the sync.

### Upgrade drill builds

A lab drill of an upgrade needs two builds whose BOMs form an allowed pair, and
the second must carry the first's BOM. Development BOMs do not work for either
side: a platform installed by a `-dev` build is on a BOM no other build carries
(`bom_unsupported`), and a `-dev` BOM is refused as a target. So a drill build
is a release candidate cut from `main` ([Release candidates](#release-candidates)), or, for a
BOM change that `main` does not have, a build made like a release on a throwaway branch that is never merged:

1. Install the lab platform from a release (v0.8.0, v0.8.1 or v0.8.2), or from the
   drill build before this one.
2. On the branch, set `release:` in `deploy/platform/platform-bom.yaml` to a
   version without `-dev` that no release will use, for example
   `0.9.0-drill.1`, and make the BOM change to drill (none for a record-only
   move). Every digest must be real: a release BOM takes no `pending`.
3. For the build after it (`0.9.0-drill.2`), copy the BOM file of the first
   drill build byte for byte to `deploy/platform/previous/0.9.0-drill.1.yaml`,
   add its sha256 to `previousSHA256` in `internal/platformlife/bom_test.go` and
   write its goldens, as for a release ([Previous BOMs](#previous-boms)). A
   build that lacks the file refuses the platform with `bom_unsupported`.
4. Build the images from the branch and run them on the lab only.

Not determined: whether the image workflows publish a build for such a branch
(`docker.yml` publishes `dev-<sha>` for pushes to `main`), and whether
`bom-verify` accepts a `-drill` release name. Build the images by hand on the
lab if they do not.

## Chart mirror

The platform's third-party charts are republished, public, under
`oci://ghcr.io/mutex-solutions/charts-mirror/<chart>` (owner decision of
2026-11-16), so that ArgoCD can pull from one OCI registry what CI verified, and
so that Kamaji has an exact chart version. By rule only the `charts-mirror.yml`
workflow publishes there; the registry does not enforce that rule (see
[limits of the gate](#limits-of-the-gate)). Tag `charts-mirror-v1` published all nine charts on 2026-11-16, the
packages are public, and the BOM takes every third-party chart from the mirror.

`deploy/platform/charts-mirror.yaml` lists every third-party chart of the BOM
with its source. A test (`test_charts_mirror.py`) keeps it in step with the
BOM: the same charts, and no chart the BOM does not use. For a chart the BOM
takes from the mirror the manifest's version is the BOM's or a newer one
(MAJOR.MINOR.PATCH compared as numbers; with the same three numbers the whole
version must be equal), so that a new version is published before the BOM pins
it; an older one fails. The manifest's digests are those of the upstream
sources; the BOM holds the mirror's manifest digests, which the test does not
compare (`bom-verify` checks them against the registry).
[`charts_mirror.py`](../.github/scripts/charts_mirror.py) (standard library,
`helm` and `git`) handles each entry by its kind:

| Source | What is fetched and checked | What is published |
|---|---|---|
| `https://` repository | `helm pull` of the exact version; the sha256 of the `.tgz` must equal the pinned index digest. | The downloaded archive, unchanged. |
| OCI repository | `helm pull` by the pinned manifest digest. | The pulled archive, unchanged. |
| Upstream git tag (`kamaji`, `kamaji-crds`) | `git fetch` of the tag, which must still point at the pinned commit; no symlink in the chart directory; the chart's dependencies must be exactly the one the manifest pins by sha256, or none. | `helm package --version --app-version` of the chart directory, after `LICENSE` and `NOTICE` of the repository root were copied into it, one paragraph was added to `NOTICE` and one annotation to `Chart.yaml`. |

In all three cases the name and version inside the archive must be those of the
manifest. Fetching is anonymous: those `helm` calls get an empty registry
configuration and `git` runs without configuration. All charts are verified and
compared with the mirror before the first push.

Kamaji: upstream publishes its chart for edge releases only as the moving
version `0.0.0+latest`. The mirror packages `charts/kamaji` and
`charts/kamaji-crds` from the upstream tag `26.12.4-edge` (commit
`d0c56578b9d77f9dd3071a24f685d554dba5a6ba`), as chart version and `appVersion`
`26.12.4-edge`. That is a valid SemVer version without `+`, equal to the
upstream tag, which is also the image tag, so it makes the chart's default image
the one of that tag. The `kamaji` chart declares `kamaji-etcd` as a dependency
and locks `0.19.0`; that archive is vendored by sha256, as upstream's own
package does, although the platform installs `kamaji-etcd` separately and sets
`kamaji-etcd.deploy: false`. `charts-mirror-v5` published it, and the BOM pins it.
The BOMs up to 0.16.0 pin `26.11.2-edge`, which `charts-mirror-v1` published from commit
`31fed7a654b361ff8332a79184e6b0d2a05eb343` with `kamaji-etcd` 0.15.0 vendored.

Difference between a mirrored Kamaji chart and `charts/<chart>` of the upstream
commit, all of it:

- `Chart.yaml`: `version` and `appVersion` are `26.12.4-edge` (upstream:
  `0.0.0+latest` and `latest`); the annotation `charts-mirror/changes` is
  added (`Modified by oci://ghcr.io/mutex-solutions/charts-mirror: version set
  to 26.12.4-edge and appVersion set to 26.12.4-edge; see NOTICE`); and
  `helm package` rewrites the file (key order, no comments, long lines
  folded). Upstream's annotations are kept.
- `LICENSE`: added, a byte-for-byte copy of the `LICENSE` at the root of the
  upstream repository at that commit. The chart directories upstream hold
  none.
- `NOTICE`: added, the `NOTICE` at the root of the upstream repository at that
  commit, followed by one paragraph of ours that names the upstream
  repository, tag, commit and directory and lists these changes. The paragraph
  has no date, so it does not change the `content` digest between runs.
- `kamaji` only: `charts/kamaji-etcd/`, the dependency: the files of its
  publisher's 0.19.0 archive, unpacked by `helm package`, unchanged.
- Not included: `.helmignore`, `Makefile` and `README.md.gotmpl`, which the
  chart's own `.helmignore` excludes from any package.

The script fails when the repository has no `LICENSE`, when the chart directory
already holds a `LICENSE` or `NOTICE` (it does not overwrite upstream's), when
`Chart.yaml` does not have exactly one `annotations:` block or already has
that annotation, or when the packaged archive lacks either file or the
annotation. Checked on 2026-11-16 against commit `31fed7a654b3` with Helm
3.21.4: the root has both files (`LICENSE` 11344 bytes, `NOTICE` 913 bytes),
neither chart directory has one, and both packaged archives hold `LICENSE`
byte-equal to upstream's and a `NOTICE` that starts with upstream's 913 bytes.
`diff -r` of each upstream chart directory against the unpacked archive shows
exactly the differences listed above, and `charts/kamaji-etcd/` equals the
unpacked publisher archive (sha256 `b8e88d5f...f209`) file for file. Checked
again on 2026-12-22 against commit `d0c56578b9d7` with Helm 3.21.4, with the
same result: `LICENSE` and `NOTICE` of the root have the same sizes, and
`charts/kamaji-etcd/` equals the publisher's 0.19.0 archive (sha256
`dc0f2aa8...7da6`).

`helm package` is not byte-reproducible: it stamps the current time on every
file, so two runs give archives with different sha256 (measured with Helm
3.21.4). For the two Kamaji charts the digest pinned in the BOM therefore means
"the one archive CI pushed", not "what anyone can rebuild bit for bit". The
script prints a second digest, `content`, over the path and sha256 of every file
in the archive; that one is equal across runs and is what decides "same
content" below. For the charts that are not repackaged the published archive has the
sha256 of the upstream one.

The script does not push over a version the mirror serves. For each chart it
first pulls that version from the mirror, and all are compared before the
first push:

- The same files: the chart is skipped.
- Other files: the run fails.
- A definite "not found": the version is absent and is pushed. That is one
  answer only, as the last line of Helm's output, for exactly this chart and
  version:
  `Error: failed to perform "FetchReference" on source: ghcr.io/mutex-solutions/charts-mirror/<chart>:<version>: not found`.
  Helm 3.21.4, the release the workflow pins, prints this for a missing
  version and for a missing repository (measured anonymously on 2026-11-16:
  a missing version on ghcr.io and quay.io, a missing repository on
  registry.k8s.io, public.ecr.aws and mcr.microsoft.com). The words "not
  found" elsewhere in an answer do not count: a 404 of the token endpoint, a
  missing credential helper, a layer that cannot be read and a proxy error
  all contain them.
- With `--push`, anything else fails the run before the first push. That
  includes `denied`, `unauthorized`, 401 and 403: GHCR answers `denied` for a
  package that does not exist (anonymously; measured) and, as far as we know,
  for one the caller may not read, and it moves a tag on push instead of
  refusing, so a refusal must not count as "absent".
- Without `--push` (pull requests and the dry run) the read is anonymous and
  nothing is pushed. A refusal is then reported per chart as "not compared"
  and does not fail the run; any other unknown answer still fails. Before the
  packages existed and were public, every dry run reported "not compared".

After a push the chart is pulled back by the reported manifest digest and its
bytes are compared with the pushed archive.

Order of use:

0. Owner, once, before the first tag: the repository settings under
   [limits of the gate](#limits-of-the-gate). The workflow runs without them;
   they are what limits who can publish.
1. Merge the pull request that adds or changes `charts-mirror.yaml`. Its dry
   run already fetched, verified and packaged every chart.
2. Tag a commit of `main` `charts-mirror-v<n>` (`charts-mirror-v1` the first
   time). The tag only selects the commit; the manifest decides what is
   published. A tag and not a push to `main`: a published version is not meant
   to change, so publishing is an owner step on a chosen commit, as for the
   other packages, and not a side effect of every merge.
3. Make each new package public on GHCR (owner step, package settings). A
   package pushed by the workflow starts private, and `bom-verify` pulls
   anonymously.
4. Done in the follow-up change of 2026-11-16, after `charts-mirror-v1`: the
   BOM takes all nine third-party charts from
   `ghcr.io/mutex-solutions/charts-mirror`, with the versions of the manifest
   and the manifest digests of the run (the job summary and the
   `charts-mirror-digests-<sha>` artifact, `charts-mirror.json`), each compared
   with an anonymous manifest `HEAD` before it was written. `bom-verify` checks
   them like our own OCI charts; `bom_verify.py` did not change. A next mirror
   tag (a new chart version, see
   [a new version of a mirrored chart](#a-new-version-of-a-mirrored-chart))
   needs the same follow-up, and the same change must move what the tests tie
   to the BOM, or `test.yml` and `bom-verify.yml` fail:
   - `TestBOMMatchesStage40` (`internal/platformlife/bom_test.go`) requires
     `spec.chart` of `installer/playbooks/templates/argocd-helmchart.yml.j2`
     to be `oci://<BOM repo>/argo-cd`, and `repoURL` of the cert-manager
     Application in `installer/playbooks/templates/apps-operators.yml.j2` to
     be the BOM repo. Both templates now name the mirror. For cert-manager
     that turned the stage-40 Application from an `https://` Helm repository
     into an OCI one (`repoURL` without a scheme, `chart`, `targetRevision`),
     so the installer's management cluster needs the mirror packages to be
     public. `helm template` of both charts from the mirror with the values of
     the templates renders (Helm 3.21.4, anonymous); neither was run on a
     cluster.
   - `platformlife.Validate` (`internal/platformlife/bom.go`): `digest:
     pending` in a `-dev` BOM is for our own packages, the repositories under
     `ghcr.io/mutex-solutions/` that our own tags publish. The mirror is under
     that prefix and is excluded from it (`ownPackage`): its charts are
     third-party content that exists before the BOM names it, so a mirror
     chart without a digest is refused in every BOM, `-dev` included.
     `TestValidate` has both sides: `pending` on a mirror chart and on an
     upstream chart is refused, on one of our own charts in `-dev` it is
     accepted.
   - `TestValidate`, "a release keeps no pending digest and no 0.0.0+
     version": the BOM holds no `0.0.0+` version any more, so the case sets
     one.
   - `TestRenderGolden` (`internal/platformlife/render_test.go`):
     `testdata/render-seed-argocd.golden.yaml`, regenerated with `-update`.
     The renderers did not change: a bare repository was already rendered as
     an OCI source (`repoURL` without `oci://`, `chart`, `targetRevision`)
     with one ArgoCD repository entry (`enableOCI: "true"`) per repository.
     The project now allows two source repositories, the mirror and
     `ghcr.io/mutex-solutions/charts`, and has those two entries.
   - `test_the_repository_bom_parses`
     (`.github/scripts/tests/test_bom_verify.py`) required all three kinds of
     pin, `oci`, `index` and `url`. With every chart on OCI no `index` pin is
     left; it now requires `oci` and `url`, allows `index`, and requires every
     mirror chart to have a digest, no `0.0.0+` version and a valid OCI tag.
   - The `kamaji` component no longer sets `image.tag`: the mirrored chart's
     `appVersion` is `26.11.2-edge` and `helm template` gives the same output
     with and without the value (image `clastix/kamaji:26.11.2-edge`).
     `TestBOMMatchesInstallerVersions` now compares the installer's
     `kamaji_image` with the version of both Kamaji charts.
   - `deploy/platform/charts-mirror.yaml` did not change: it names the
     upstream sources, and its test compares name and version for a BOM chart
     that comes from the mirror.
   - Not tied to the BOM by a test, and still naming upstream:
     `installer/playbooks/files/services-platform.sh` (stage 50, Kamaji as
     chart `0.0.0+latest` with the image tag) and the add-on defaults in
     `deploy/charts/proxmox-kamaji-cluster/values.yaml`.
5. The release can then drop `-dev`.

The script writes `charts-mirror.md` and `charts-mirror.json` while it runs:
after every verified chart, before every push and after it. Until the run has
finished they are marked incomplete (`"complete": false`, an error text, and
per chart the result and the digest the run got). A run that fails after at
least one chart was verified, or that is killed (job timeout, cancel), so
leaves that record, and the job puts the table in its summary and in the
artifact. A chart whose push was started but not confirmed has the result
"push attempted, not confirmed" and no digest there; its digest, if the push
reached the registry, is in the error text, in the step log or in the next
run. When no record exists at all the summary says so and does not claim that
nothing was published. Tested with an exception raised inside a push (unit
test) and with `SIGKILL` of a local dry run after three verified charts; a
kill during a real push, and on a runner, was not tried. The run can be repeated
(re-run the job, or a next tag): what is served with the same content is
skipped and its digest is printed again.

### A new chart in the mirror

A third-party chart that no BOM took before and that the mirror does not serve
yet starts the same three steps from upstream (the first one:
`plugin-barman-cloud` 0.8.1, component `barman-cloud`):

1. **Manifest pull request.** Add the chart's entry to
   `deploy/platform/charts-mirror.yaml` with the upstream `digest` (the `https`
   source rules above: download the `.tgz` from the same repository and check
   that its sha256 is that value). In the same change the BOM pins the chart to
   its upstream repository and index digest, and points the chart's components
   at it: a mirror chart may never be `pending`, and BOM validation refuses a
   `pending` digest for a chart of the mirror and of any other upstream
   repository, so until the mirror serves the chart the BOM holds the real
   upstream pin. The tests keep the manifest and the BOM in step
   (`test_charts_mirror.py` matches name, version and digest for a BOM chart
   taken from upstream). The pull request's dry run fetches, verifies and
   packages the new chart and reports it as not published yet.
2. **Tag.** After the merge an owner tags the merge commit on `main`
   `charts-mirror-v<n>`, the next free number (`charts-mirror-v3` for
   `plugin-barman-cloud`: `v1` published the nine charts on 2026-11-16, `v2`
   cert-manager v1.21.3). The run pushes the new package once, and records its
   manifest digest in the job summary and the `charts-mirror-digests-<sha>`
   artifact. Make the new package public on GHCR (owner step, package
   settings) before the next step reads it anonymously.
3. **Pin pull request.** Take the manifest digest from the run's record,
   confirm it with an anonymous `helm pull
   oci://ghcr.io/mutex-solutions/charts-mirror/plugin-barman-cloud --version 0.8.1`,
   and point the BOM component at the mirror repository with that digest.
   `bom-verify` compares the digest with the registry.

### A new version of a mirrored chart

A chart the BOM already takes from the mirror moves in three steps, in this
order (the first one: cert-manager v1.20.2 to v1.21.3):

1. **Manifest pull request.** Change the chart's entry in
   `deploy/platform/charts-mirror.yaml`: the new version and its upstream
   digest. For an `https` entry that is the `digest` of the version in the
   repository's `index.yaml`; download the `.tgz` from the same repository and
   check that its sha256 is that value before writing it. For an OCI entry it is
   the manifest digest of the version. For the two Kamaji entries `version`,
   `tag`, `appVersion` and `commit` move together, and `vendorVersion` and
   `vendorDigest` follow the `Chart.lock` of that commit. The BOM is not
   changed: the test allows the manifest to be ahead of the BOM. The pull
   request's dry run fetches the new version, checks its digest and reports it
   as not published yet.
2. **Tag.** After the merge an owner tags the merge commit on `main`
   `charts-mirror-v<n>`, the next free number. The run pushes the new version
   only (every other entry is served with the same content and skipped) and
   records its manifest digest in the job summary and in the artifact
   `charts-mirror-digests-<sha>` (`charts-mirror.json`, kept 90 days). Package
   visibility on GHCR is a setting of the package, not of a version, so a new
   version of a package that is already public needs no owner step; the pin
   pull request's anonymous `bom-verify` shows whether it is readable.
3. **Pin pull request.** Take the manifest digest from the run's record,
   confirm it with an anonymous
   `helm pull oci://ghcr.io/mutex-solutions/charts-mirror/<chart> --version <version>`
   (Helm prints `Digest:`), and write version and digest into every BOM entry
   of that chart, with `upgradeFrom` where an upgrade is meant to move it, and
   whatever the tests tie to the BOM (step 4 of the order of use above).
   `bom-verify` compares the digest with the registry. The manifest and the BOM
   are then equal again.

For cert-manager v1.21.3: the manifest pull request was #409, the tag
`charts-mirror-v2` is on its merge commit `de2ef75d`, and the run's digest
`sha256:0f159f17f9ed152737a96aa113f042c43ce1b28061660d14aef7d5c6c2a88600` is
pinned in both BOM entries; `bom_verify.py` printed `all pins match` for it,
anonymously, on 2026-11-21.

The tag `charts-mirror-v5` published eight new versions on 2026-12-22:
cert-manager v1.21.4, cilium 1.19.12, proxmox-csi-plugin 0.5.17, cloudnative-pg
0.29.2, plugin-barman-cloud 0.9.0, kamaji-etcd 0.19.0, and kamaji and
kamaji-crds 26.12.4-edge. The BOM pins all of them but plugin-barman-cloud, which
stays at 0.8.1, so the manifest is ahead of the BOM for that chart; `bom_verify.py` printed `all pins match`, anonymously, on 2026-12-22.

The old version stays published. The script only pulls and pushes, the
workflow has no step that deletes a package version, and a version that
leaves the manifest is simply no longer fetched. Sites on an older BOM still
pull it, and the BOMs kept under `deploy/platform/previous/` pin it, which
`bom-verify` checks. Its source and upstream digest stay in the history of
the manifest (the commit the earlier tag points at). A version is removed from
GHCR only by hand, in the package settings; nothing in this repository does
it.

### Limits of the gate

What the workflow and the script do:

- The publish job runs only for a `charts-mirror-v<n>` tag in this repository
  and checks that the tagged commit is an ancestor of `main`.
- The script pushes only a version that the mirror definitely does not serve,
  and fails closed on every other answer.

What they cannot do, and what this document therefore does not claim:

- On a tag push GitHub runs the workflow file of the tagged commit. A tag on a
  commit that is not on `main` can carry a workflow without the ancestor step,
  and another script or manifest. The step stops a mistake, not a person with
  write access. `clusterctl.yml` has the same limit.
- More generally, any workflow file in any branch or tag that a person with
  write access pushes can ask for `packages: write`. As far as we know GHCR
  grants package access per repository, not per workflow, branch or tag; that
  was not tested. A GitHub Environment on the publish job would not change
  this: the job uses the built-in token, not a secret held by an environment,
  and the tagged commit can drop the `environment:` line. None is configured.
- GHCR does not refuse a push to an existing tag; it moves the tag. "A version
  is never replaced" is a rule of this script, which the commit that runs it
  controls.
- The check and the push are two steps. The concurrency group serialises this
  workflow's own runs only.

Owner actions (repository and organisation settings, not code; none of them was
checked from this repository):

1. A tag ruleset for `charts-mirror-v*` that restricts creation, update and
   deletion to the owner. This narrows the intended path. It does not stop
   another workflow file from pushing to the package.
2. Write access to the repository limited to the people who may publish
   packages, and `main` protected (reviews, no force push). This is the control
   that limits who can publish. Pull requests from forks get a read-only token.
3. After the first run: in each mirror package's settings, Actions access for
   this repository only.

What notices a replaced version: the BOM pins every mirror chart by manifest
digest, so `bom-verify` (pull requests that touch the BOM, weekly, and the release
gate) fails when the version resolves to another digest. ArgoCD still pulls by
version, so between two checks it would install the replaced chart.

Licences of the mirrored charts (the `LICENSE` file at the head of each upstream
repository, read on 2026-11-16; for Kamaji also at the pinned commit). Read
again on 2026-12-22 for the eight charts whose version moved, at the head of the
repository and at the tag of the new version, and for mariadb-operator at the
tag `26.10.2`. mariadb-operator is MIT, which allows redistribution when the
copyright and licence text are kept; the others are
Apache-2.0, which allows redistribution, also of a modified work when the
licence is given, the change is stated and a `NOTICE` is kept (section 4). The
script refuses a manifest entry whose `licence` is not Apache-2.0 or MIT; the
value is typed by a person, not detected.

| Chart | Upstream repository | Licence text in the mirrored archive |
|---|---|---|
| argo-cd | <https://github.com/argoproj/argo-helm> | None. Republished as upstream ships it. |
| cert-manager | <https://github.com/cert-manager/cert-manager> | None; `Chart.yaml` names Apache-2.0 in an annotation. Republished as upstream ships it. |
| cilium | <https://github.com/cilium/cilium> | `LICENSE`, from upstream. |
| metallb | <https://github.com/metallb/metallb> | None. Republished as upstream ships it. |
| cloudnative-pg | <https://github.com/cloudnative-pg/charts> | `LICENSE`, from upstream. |
| plugin-barman-cloud | <https://github.com/cloudnative-pg/charts> | `LICENSE`, from upstream. |
| proxmox-csi-plugin | <https://github.com/sergelogvinov/proxmox-csi-plugin> | None. Republished as upstream ships it. |
| kamaji-etcd | <https://github.com/clastix/kamaji-etcd> | `LICENSE`, from upstream. |
| kamaji-crds | <https://github.com/clastix/kamaji> | `LICENSE` and `NOTICE`, added by the mirror from the pinned commit. |
| kamaji | <https://github.com/clastix/kamaji> | `LICENSE` and `NOTICE`, added by the mirror from the pinned commit. |
| mariadb-operator | <https://github.com/mariadb-operator/mariadb-operator> | None. Republished as upstream ships it. |

Each upstream repository has a `LICENSE` file at its root; the link above is
where a recipient of an archive without one finds the licence. Of these
repositories only `clastix/kamaji` has a `NOTICE` file.

Open, for the owner to decide:

- Five archives (argo-cd, cert-manager, metallb, proxmox-csi-plugin, mariadb-operator) are
  republished byte for byte without a licence file, because adding one would
  change the archive and its sha256 would no longer equal upstream's.
  Section 4(a) asks that recipients get a copy of the licence. Whether this
  table is enough, or whether these five should be repackaged with a `LICENSE`
  like the Kamaji charts (and then pinned by the mirror's digest only), is not
  decided.

Section 4(b) asks that a modified file carries a notice of the change. The one
modified file is `Chart.yaml`. `helm package` drops comments and keeps
annotations, so the notice is the annotation `charts-mirror/changes` in that
file; the chart's `NOTICE`, the manifest and this document state the change
too.

This is not legal advice.

Not verified:

- Any push. `helm push`, the read-back, the skip of a served version and the
  workflow's publish job have only run against a fake `helm` in the unit tests.
  The dry run (fetch, verify, package, and the read of the still absent mirror)
  ran against the real registries.
- How GHCR answers a pull of a missing package for a logged-in workflow token.
  Anonymously it answers `denied` (403 from the token endpoint, measured on
  2026-11-16). The publish run needs a definite "not found". If the logged-in
  token also gets `denied` for a package that does not exist yet, the first
  publish run fails before any push; nothing is published and the script then
  needs another authoritative read (for example the registry's tag list with
  that token). This is the most likely reason for a first run to fail.
- That GHCR never answers "not found" for a version it serves but the token
  may not read. In that case the script would push; whether GHCR then accepts
  the push is not known.
- Helm's answer for a missing version of a mirror package that exists, with
  the workflow's token. The accepted line was measured anonymously against
  other public packages (see above), not against the mirror, which has no
  package yet. If GHCR or a later Helm release words it differently, the
  publish run fails before the first push.
- The owner settings under [limits of the gate](#limits-of-the-gate), and the
  statement there that package access is per repository.
- Signatures and provenance of the upstream charts and of the Kamaji source.
  The pins are the digests the BOM already held and one git commit.
- The Kamaji charts on a cluster. They render with `helm template`; the lab has
  not installed them from the mirror.
- That ArgoCD pulls by digest. It still pulls by version; a version stays the
  same by this workflow's rule, not by the registry.
- The workflow file on GitHub. It parses as YAML and its unit test passes;
  `actionlint` was not run and no run happened.
- The Helm download itself beyond its size and sha256, which were taken from
  `get.helm.sh` on 2026-11-16.

## Change log fragments

A pull request does not edit `CHANGELOG.md` or `docs/architecture/c4/CHANGELOG.md`.
It adds its entries as files of its own, and the release pull request of a final
joins them into the two change logs and deletes them. Two open pull requests then
never touch the same lines, so merging `main` into a branch no longer stops at a
change log conflict (78 rounds of CI in 13 days had nothing else to merge).

| File | Holds | Format |
|---|---|---|
| `docs/changelog.d/<slug>.md` | The entries of this change for `CHANGELOG.md` | One or more sections `### Upgrade notes`, `### Added`, `### Changed`, `### Fixed`, `### Security` (each at most once, in any order), each followed by its entries exactly as they will read in the change log: the usual bullets, hard-wrapped at 120 characters, with the pull request number and the files. Nothing before the first section, no other heading |
| `docs/architecture/c4/changelog.d/<slug>.md` | The entry of this change for the C4 change log | One entry in the format of [the C4 README](architecture/c4/README.md#changelog-entry-format): it starts with `## YYYY-MM-DD: <title>`, and holds no second `#` or `##` heading (`###` inside it is fine) |

The slug is lower-case letters, digits and `-`, for example the branch name with `/`
replaced by `-`: `fix-invoice-rounding.md`. One file per pull request in
`docs/changelog.d/`, and one file per entry in the C4 folder: a pull request with
several C4 entries names them in the order they read, top first, for example
`<slug>-a.md` and `<slug>-b.md` (within one merge and one date the join keeps the order
of the file names). A pull request that changes the architecture writes both kinds. An
entry not released yet is corrected in its fragment, by any later pull request. A
released section is corrected in the next release pull request.

### The check

`test.yml`, job `rebrand-gate` (it always runs), step "Check the change log fragments",
runs `.github/scripts/assemble_changelog.py check` and the script's tests. It fails when:

- a fragment does not parse: an unknown section (`### Fixes`), text before the first
  section, an empty section, a section twice, a C4 fragment that does not start with its
  dated title or holds two entries, a file name that is not a slug;
- a fragment holds an entry that a release already listed: a section of it stands, line for
  line, in the section of a final in `CHANGELOG.md`, or its C4 entry stands in the C4 change
  log. That is a fix of `main` picked into a release branch and released there: the forward
  merge brings the release's section while `main` still holds the fragment, and the next
  release would list the fix twice. Delete the fragment in the forward merge. `[Unreleased]`
  and the section of a candidate are not compared: a candidate keeps the fragments;
- a pull request edits `CHANGELOG.md` or the C4 change log and is not a release pull
  request (one that adds or changes a file under `docs/releases/`);
- a pull request changes the product and adds or changes no file under
  `docs/changelog.d/`. The product is every path that is not documentation (the `docs`
  rows of [What runs when](#what-runs-when)), not a test (`*_test.go`, `test/`, `tests/`,
  `testdata/`, `e2e*/`, `*.test.ts`, `*.spec.ts`) and not CI (`.github/`); a change to
  CI alone may still add one. A release pull request needs no fragment, and neither
  does a pull request opened by Dependabot: the pull request that batches the bumps
  writes the entry. Nor does the pull request of `sandbox-templates.yml` that pins the
  template images: opened by `github-actions[bot]` and changing
  `deploy/templates/images.yaml` alone, its entry is the one of the change that rebuilt
  the templates; a person's change to that file, or the bot's to any other, needs one.

The C4 fragment is not required by the check: the [maintenance
rule](architecture/c4/README.md#maintenance-rule) says when a change needs one, and
review checks it, as before.

### The release step

In the release pull request of a final, before the release notes, from a checkout of
the release branch `release/vX.Y` (the order below reads the Git history):

```sh
python3 .github/scripts/assemble_changelog.py join X.Y.Z YYYY-MM-DD
```

It refuses to run while a fragment fails the check, for a candidate's version, and when
`CHANGELOG.md` already has a section `X.Y.Z`. Otherwise it:

1. writes `## [X.Y.Z] - YYYY-MM-DD` under `## [Unreleased]` (which stays, empty), and
   under it the sections in the order Upgrade notes, Added, Changed, Fixed, Security;
   each holds the entries of every fragment that has it, in the order the fragments
   were merged (the commit that added each file; one not committed yet comes last;
   then by file name), separated by a blank line. Entries that were written into
   `[Unreleased]` by hand before the fragments came stay first in their section;
2. puts the C4 fragments on top of the C4 change log, newest date first, and within a
   date the newest merge first;
3. deletes the fragments it joined.

Every entry is copied byte for byte; only blank lines at the ends of a fragment are
dropped. Both change logs only gain lines, so the release pull request's diff of
`CHANGELOG.md` reads as it did when the entries were written by hand. With no fragment
and an empty `[Unreleased]` it changes nothing. Then, as before: write the summary of
the release under its heading, the sections the drills give (Verified on a lab, Not
verified, Known issues), and `docs/releases/vX.Y.Z.md`; `test_release_notes.py` runs on
the joined file in the `installer` job.

A candidate keeps the fragments: its release pull request adds the short
`## [X.Y.Z-rc.N]` section ([Release candidates](#release-candidates)) and writes it,
and `docs/releases/vX.Y.Z-rc.N.md`, from the fragments. To read them as the final will
show them, run the join on a scratch copy in a folder of its own:
`d=$(mktemp -d) && git worktree add --detach "$d/cl" origin/release/vX.Y`, then
`python3 "$d/cl/.github/scripts/assemble_changelog.py" join 9.9.9 2099-01-01` and read
`"$d/cl/CHANGELOG.md"`; remove the worktree after (`git worktree remove --force "$d/cl"`).

### A pull request opened before the fragments

A branch that still adds entries to `CHANGELOG.md` or the C4 change log fails the check
once `main` with this change is merged into it. Worse, a merge can be clean and put the
entry in the wrong place: when a release turned `[Unreleased]` into its section in
between, Git leaves an entry added at the end of `### Fixed` in the released section.
Convert it while merging `main`:

```sh
git fetch origin
# 1. What this branch added to the two change logs, and its CHANGELOG.md, before the merge,
#    in a folder of this run (two branches converted at once do not share it).
t=$(mktemp -d)
git diff origin/main...HEAD -- CHANGELOG.md docs/architecture/c4/CHANGELOG.md > "$t/entries.diff"
git show HEAD:CHANGELOG.md > "$t/CHANGELOG.branch.md"
# 2. Merge without committing, so a clean and a conflicted merge end the same way;
#    resolve conflicts in other files as usual.
git merge --no-commit origin/main
# 3. Take main's change logs, whether the merge conflicted on them or not.
git checkout origin/main -- CHANGELOG.md docs/architecture/c4/CHANGELOG.md
```

4. Move the `+` lines of `$t/entries.diff` into fragments: those of `CHANGELOG.md`
   into `docs/changelog.d/<slug>.md` under the `###` section they were added to (the
   nearest `###` line above them in `$t/CHANGELOG.branch.md`), those of the C4
   change log into `docs/architecture/c4/changelog.d/<slug>.md`, one whole
   `## YYYY-MM-DD: ...` entry per file: a branch that added several names them in their
   order in the log, top first (`<slug>-a.md`, `<slug>-b.md`, ...). Drop the leading `+`,
   keep everything else.
5. A `-` line is an edit of an entry that is already on `main`. If that entry is still
   unreleased, it is in a fragment now or in `[Unreleased]`: make the same edit in the
   fragment, or leave it to the next release pull request and say so in the pull request.
6. Check and conclude the merge:

```sh
git diff origin/main -- CHANGELOG.md docs/architecture/c4/CHANGELOG.md   # prints nothing
python3 .github/scripts/assemble_changelog.py check                      # change log fragments: ok
git add docs/changelog.d docs/architecture/c4/changelog.d CHANGELOG.md docs/architecture/c4/CHANGELOG.md
git commit   # one merge commit: main merged in, the entries moved to fragments
```

The check run locally lints only; in CI it also reads the pull request's diff.

### Why not `merge=union`

A `merge=union` attribute on the two change logs looks like the same fix and is not:

1. **GitHub does not apply it.** The mergeability check, the merge button, "Update
   branch" and the merge queue ignore `merge=` attributes. The rule was never committed
   (it lived in one clone's `.git/info/attributes`), which is why a merge was clean in
   that clone while the pull request conflicted on GitHub: 88 of the 93 merges where
   both sides touched the C4 change log.
2. **Where it works it is unsafe.** It keeps the lines of both sides without a marker
   and without a red check. An entry added under `[Unreleased]` lands inside a released
   section when a release pull request renamed the heading in between; a line edited on
   both sides is kept twice; a line deleted on one side and edited on the other comes
   back; two entries of several lines can interleave. The release notes are built from
   that file, so a bad union is a wrong public release note that no test sees.

A fragment is a new file, so two pull requests never change the same lines, and the
join is one reviewed step in one pull request, whose diff shows every entry it moved.

## Release notes

The body of a GitHub Release is `docs/releases/vX.Y.Z.md` when the tag has that
file (`docker.yml`, job `release`, step "Assemble release notes"). Without the
file the step prints a warning and falls back to the `## [X.Y.Z]` section of
`CHANGELOG.md`, as every release up to `v0.8.2` did; the script test below fails
when a changelog section of a release from `0.8.0` on has no file, so only an rc tag
without a file takes that path (`v0.9.0-rc.1`, `v0.9.0-rc.2`, `v0.10.0-rc.1`, `v0.10.1-rc.1`, `v0.10.1-rc.2`, `v0.10.2-rc.1`, `v0.11.0-rc.1`, `v0.11.0-rc.2`, `v0.11.1-rc.1`, `v0.11.1-rc.2`, `v0.11.1-rc.3`, `v0.11.1-rc.4`, `v0.11.1-rc.5`, `v0.12.0-rc.1`, `v0.12.0-rc.2`, `v0.12.0-rc.3`, `v0.13.0-rc.1`, `v0.13.0-rc.2`, `v0.14.0-rc.1`, `v0.14.1-rc.1`, `v0.15.0-rc.1`, `v0.15.0-rc.2`, `v0.15.2-rc.1`, `v0.15.3-rc.1`, `v0.16.0-rc.1` and `v0.17.0-rc.1` have one). An empty file, or one over 120000 characters, fails
the step, and no Release is created. GitHub's generated commit and pull request
list (`--generate-notes`) follows the body either way.

`CHANGELOG.md` stays the complete record: every entry, with its detail, its
file names and what was and was not verified. The release notes are the page a
person reads in five minutes, and must say nothing the changelog section does
not. Write the file in the release pull request, after the changelog section
([Change log fragments](#change-log-fragments)):

1. Start with one or two sentences that say what the release is. No `#` title: the Release page has one.
2. Then `##` sections, in this order, each only when it has content: Highlights, Upgrade, What changed, Verified on a lab, Not verified, Known issues. Highlights and Upgrade are required.
3. Highlights: three to seven bullets, a bold lead of two to five words, then the effect a user sees. No implementation detail.
4. Upgrade: numbered steps with the commands in fenced code blocks, and a table "If you run ... / Do ..." for steps that depend on the site.
5. What changed: `###` groups by area (Operator console, Customer console, Managed services, Kubernetes, Networking, Security, Installer), bullets of one or two short sentences, with a link to the guide for the detail.
6. Known issues: for each, what happens, who is affected and what to do.
7. Never drop an upgrade step, a known issue or a "not verified" statement to make the page shorter.
8. No hard line wraps: one paragraph or one list item is one source line. A Release body renders every newline as a line break, which is what made the changelog sections hard to read there.
9. Plain words, sentences of about 30 words at most, code and field names in backticks, no finding ids and no `file:line`.
10. Links are absolute and name the release's tag, since a Release body has no relative base: `https://github.com/mutex-solutions/proxcloud/blob/vX.Y.Z/docs/...`. End with a line that links the changelog section and the guides.

`.github/scripts/tests/test_release_notes.py` (in `test.yml`, job `installer`)
fails when a `## [X.Y.Z]` section of `CHANGELOG.md` from `0.8.0` on has no file,
and checks every `docs/releases/v*.md`: its version has a section in `CHANGELOG.md`,
it has Highlights and Upgrade, no line continues the paragraph or list item
before it, every link is absolute, a link into this repository is a `blob/` or a
`releases/tag/` one, and every `blob/<tag>/<path>` link names the file's own tag
and a path that exists in the tree. It does not check that an anchor exists, that the path
exists at the tag (the tag is cut later), or that the text agrees with the
changelog: review does.

To see what the Release page will show, render the file as GitHub renders a
Release body and read the HTML (no `<br>` inside a paragraph or a list item):

```sh
gh api -X POST /markdown -f mode=gfm -f context=mutex-solutions/proxcloud -F text=@docs/releases/vX.Y.Z.md
```

The Releases `v0.8.0`, `v0.8.1` and `v0.8.2` were created from their changelog
sections. Their files are in `docs/releases/`, written afterwards; a published
Release is changed by hand (`gh release edit vX.Y.Z --notes-file docs/releases/vX.Y.Z.md`
replaces the whole body, the generated list included), not by a workflow.

## What a release does to issues

A merge into a release branch closes no issue: GitHub reads `Closes #n` only at a merge
into the default branch. The release does it instead. When the tag of a release has
created its GitHub Release, the job `release-issues` of `docker.yml` runs
`.github/scripts/release_issue_comments.py`, which writes to the issues that the pull
requests of the release name:

| The pull request says | Candidate `vX.Y.Z-rc.N` | Stable release `vX.Y.Z` |
|---|---|---|
| `Closes #n`, `Fixes #n` or `Resolves #n`, or the issue is linked to it on GitHub | Comment: "The fix for this issue is in release candidate vX.Y.Z-rc.N" | Comment: "Fixed in release vX.Y.Z", and the issue is closed as completed |
| `Refs #n` or `Part of #n` | Comment: "A part of the fix for this issue is in release candidate vX.Y.Z-rc.N" | Comment: "Partly fixed in release vX.Y.Z"; the issue stays open |

Each comment links the Release page and lists the pull requests.

How to write a pull request so that the release picks it up:

- Name the issue in the pull request body: `Closes #n` when the change fixes it, `Refs #n`
  when it fixes a part of it. An issue that the change only belongs to is named without a
  keyword (`see #n`), or the release announces it as partly fixed. The squash commit
  message is read too.
  The script does not read Markdown itself: it reads both texts as GitHub renders them.
  An issue counts where GitHub shows the number as the link of an issue of this
  repository and the keyword is plain text directly before it, on the same line. So
  nothing is read in code, in an HTML comment or in the text of a link, and a number that
  is a pull request or names nothing is not read. `**Closes** #n` and `Closes **#n**` are
  not read either: write the keyword and the number plain.
- One closing keyword for each issue, as GitHub wants it: `Closes #1, closes #2`. `Refs`
  takes a list: `Refs #1, #2 and #3`.
- Merge it as a pull request. The script asks GitHub for the pull request of each commit
  of the release and keeps the merged one whose merge commit it is; the commit subject is
  not read. A commit that has none, pushed or picked onto the branch by hand, is listed in
  the job log (`commit <id>: no merged pull request, not read`) and what it names is not
  read.
- Write the keyword before the merge. When the pull request was edited after its merge
  and its author is not an owner, a member or a collaborator of the repository, the body
  and the issues GitHub links to it are not read: the commit message alone is, and the
  job log names the pull request.
- A pull request into `main` with `Closes #n` still closes its issue at the merge, as
  GitHub always did. The issue gets the comments of the releases all the same.

The rules of the script:

- **Which commits.** Those of the tag that the previous release did not hold, the commits
  a merge commit brought in included (a fix reaches `main` through the forward merge of a
  release branch). The previous release of a candidate is the candidate before it of the
  same version, and for the first one the newest stable release among its ancestors. The
  previous release of a stable release is the newest stable release among its ancestors,
  so a final names the fixes of its candidates again.
- **One comment for each issue and release.** A hidden marker in the comment names the tag
  and the pull requests. A second run for the same tag writes no second comment.
- **A fix is announced as fixed once.** A fix of `v0.14.1` reaches `v0.15.0` through the
  forward merge. When an earlier stable release already announced a pull request on an
  issue, a later release does not announce it again.
- **Only issues of this repository.** A number that is a pull request, or an issue of
  another repository, is skipped.
- **A reopened issue is not closed again.** When somebody reopened the issue, after a
  merge into `main` closed it or after a run for this release did, a stable release
  writes its comment and leaves the issue open, and the job log says "it was reopened and
  stays open". GitHub keeps an issue as reopened until it is closed again, so this also
  holds for an issue that was reopened long before the fix: close it by hand.
- **Reads first, writes after.** Every issue is read before the first comment is written,
  and an issue is commented before it is closed.

The job is not part of `docker-gate` and comes after it. When it fails, the run of the tag
is red, and the images, the chart and the Release stay as they are. The token of the job
can write issues and nothing else. To see what a release would write, or to finish the
work after a failed job, run the script from a clone that has every tag
(`git fetch origin --tags`). A run takes about a second for each pull request of the
release, because GitHub renders each commit message:

```sh
export GITHUB_REPOSITORY=mutex-solutions/proxcloud GH_TOKEN="$(gh auth token)"
python3 .github/scripts/release_issue_comments.py --dry-run vX.Y.Z   # prints, writes nothing
python3 .github/scripts/release_issue_comments.py vX.Y.Z             # comments and closes
```

A run closes an open issue that already has the "Fixed in" comment of its release: it
takes it for work a failed run left. `v0.14.0` and the releases before it were published
without this job, and their issues have no such comment.

## Current release-gate limitations

The workflows currently **do not** provide a single atomic release gate:

- Docker publication, `test.yml` and `security-scan.yml` are independent. Tag
  pushes run no tests and not `security-scan.yml`; the checks they run are the
  platform BOM gate above and [the nightly gate](#the-nightly-run), before the
  image builds and the chart, and the image scan of `docker.yml`, before each
  push. Choose an exact commit of the release branch whose push runs of the tests
  and the security gate completed successfully there
  ([The release procedure on a release branch](#the-release-procedure-on-a-release-branch)).
- GitHub Release creation waits for all five image builds, but not for the
  separate Helm publication workflow (which runs the platform BOM gate itself). Verify both before telling users to install.
- The Release job validates the tag from the environment with the stdlib
  [release policy](../.github/scripts/release_policy.py). Only `vX.Y.Z` and
  `vX.Y.Z-rc.N` (no leading zeroes) pass. RCs use `--prerelease --latest=false`;
  stable releases use `--latest`. The same policy validates tags before image
  build/push and app-chart publication; invalid tags fail before those effects or
  notes/release creation. Existing GitHub Releases are skipped, not silently
  reclassified.
- No workflow automatically installs/upgrades a production site. Publication is
  not deployment, acceptance, backup verification or rollback readiness.

The owner's stable `v0.5.x` decision does not replace exact-commit checks or
evidence, and it does not claim live installer or split/managed-service acceptance.
A `v*` tag triggers the app Docker and Helm workflows, not either PVE template
workflow, the sandbox template build or the VM image export (a manual dispatch). Keep later template
canaries on their separately reviewed branch/run path; do not change credentials,
secrets or runner routing as part of the app release. Routine docs updates must
not create tags. Use the checklist in
[release readiness](release-readiness.md#minimum-gate-for-a-release).
