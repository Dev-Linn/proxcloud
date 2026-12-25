# Contributing to ProxCloud

Thanks for your interest in improving ProxCloud. This guide covers local setup,
the build/test commands, and how changes flow from a branch to `main` or, for a
fix of the current release, to its release branch.

By participating you agree to abide by our [Code of Conduct](CODE_OF_CONDUCT.md).

## Prerequisites

- **Go 1.27.3 or newer** for the backend (the `go.mod` minimum). CI and the image
  builders use exactly Go 1.27.5; see the
  [supported Go build baseline](docs/supported-go-build-baseline.md).
- **Node.js 24** and npm — matches hosted frontend CI for both React consoles.
  The locked Vite toolchain requires at least Node 20.19 or 22.12 on those older
  release lines; arbitrary Node 20.x is not enough. The accessibility specs of the
  customer console (`@axe-core/playwright` 4.14) declare Node 22.12 or newer.
- **Docker** — required for the integration tests (they spin up a throwaway
  PostgreSQL via testcontainers) and for building images / running the local stack.
- Optional for a full run: an **OpenID Connect** issuer (Keycloak or other) and
  a **Proxmox VE** cluster. Auth-gated and cloud routes stay dark without them.

## Getting the app running locally

The fastest path is Docker Compose, which brings up the API, both SPAs,
PostgreSQL and a development Keycloak realm. RabbitMQ is absent by default and is
only retained behind the explicit `legacy-rabbitmq` migration profile:

```sh
docker compose up --build
```

- API: `http://localhost:8080` (management port `http://localhost:8081`)
- Customer console: `http://localhost:8082`
- Operator console: `http://localhost:8083`

The bundled realm supplies development logins (`demo`/`demo` and `admin`/`admin`).
Compose's OIDC/URL overrides are documented in `docker-compose.yml`; put local
values in an uncommitted `.env` file. Register PVE/S3 providers in the operator
console rather than assuming `.env` provisions them. Default credentials, plain
HTTP and open development ports are not production settings.

Scheduler/debug triggers are off by default, while primary PostgreSQL workers
continue accepted jobs. Existing deployments must follow the
[jobs migration runbook](docs/postgres-jobs-migration.md): never discard broker
volumes/backlogs with `down -v` or `--remove-orphans` as an upgrade shortcut.

### Running pieces individually

Backend:

```sh
go run ./cmd/api
```

Config is read from `application.yml` (if present at
`/opt/proxcloud/api/application.yml`) with environment-variable overlays — see
`internal/config/config.go` for the full contract.

Frontends:

```sh
cd web/client   # or web/admin
npm ci
npm run dev
```

## Build, test, and lint

Backend (via the `Makefile`):

```sh
make build             # go build ./...
make vet               # go vet ./...
make test              # go test ./...
make test-integration  # go test -tags=integration,guest ./test/integration/... (needs Docker)
make binary            # static binary -> bin/proxcloud-api
make image             # docker build -f deploy/Dockerfile
```

Before opening a PR, make sure the code is formatted and vetted:

```sh
gofmt -l .   # should print nothing
go vet ./...
go test ./...
```

Frontends:

```sh
npm run lint    # oxlint; a warning fails it, here and in CI
npm run build   # tsc type-check + production build
```

### Integration tests

Integration tests live in `test/integration` behind the `integration` build tag,
so `go test ./...` skips them by default. Run them explicitly with `make
test-integration` (or `go test -tags=integration,guest ./test/integration/...`). They
require Docker to be running; each run gets a fresh, disposable PostgreSQL. The
real-guest load balancer tests also carry the build tag `guest`: without it
(`-tags=integration`) they are left out. Their names start with `TestLB`, which CI
checks, because the CI job `go-guest` splits them into shards by name
([docs/ci-release.md](docs/ci-release.md#the-go-test-jobs)).

#### The guest images of the load balancer tests

The real-guest load balancer tests (`test/integration/lb_*_test.go`) run privileged
systemd containers of `debian:trixie` and `ubuntu:26.04`, with the distribution's own
HAProxy, keepalived and nftables. Without any setup each of them installs its packages
from the distribution's mirror while it runs, which works and is slow, and fails when
the mirror does. CI builds two images that already hold the packages
(`test/integration/images`) and names them to the tests. To do the same locally:

```sh
docker buildx build --load -t proxcloud-lb-test:debian-trixie \
  -f test/integration/images/debian-trixie.Dockerfile test/integration/images
docker buildx build --load -t proxcloud-lb-test:ubuntu-26.04 \
  -f test/integration/images/ubuntu-26.04.Dockerfile test/integration/images
docker buildx build --load --target install -t proxcloud-lb-test:debian-trixie-install \
  -f test/integration/images/debian-trixie.Dockerfile test/integration/images
docker buildx build --load --target install -t proxcloud-lb-test:ubuntu-26.04-install \
  -f test/integration/images/ubuntu-26.04.Dockerfile test/integration/images
export LB_TEST_IMAGE_DEBIAN=proxcloud-lb-test:debian-trixie
export LB_TEST_IMAGE_UBUNTU=proxcloud-lb-test:ubuntu-26.04
export LB_TEST_INSTALL_IMAGE_DEBIAN=proxcloud-lb-test:debian-trixie-install
export LB_TEST_INSTALL_IMAGE_UBUNTU=proxcloud-lb-test:ubuntu-26.04-install
make test-integration
```

- The packages are the ones the distribution ships on the day of the build; nothing is
  pinned to a version. To take the current ones, build again with
  `--build-arg REFRESH=$(date -u +%G-W%V)` (or `--no-cache`). CI passes the ISO week as
  `REFRESH`, which is part of the package layer's cache key: the first run of a week
  installs from the mirror, a later run takes the layer from the Actions cache, which
  only a push to `main` writes.
  The base image is pinned by digest and moved by Dependabot.
- A build that cannot install says `mirror` in its last line: that is the
  distribution's mirror, not a test.
- A test that needs a package the images lack fails and says so: add the package to
  both Dockerfiles (and to the test's own `lbInstall`/`lbInit` call, which is what a
  run without the images installs).
- `TestLBApplianceServesWhatIsRecorded` and `TestLBSingleApplianceInstalls` show the
  product's own install (the pair's install line and the UDP service's; the single
  appliance's), so they run on the target `install`: systemd, procps and sshd
  installed, and the packages of the install lines downloaded into apt's cache and not
  installed. The product's `apt-get` installs them from the mirror when it answers and
  from that cache when it does not. Without `LB_TEST_INSTALL_IMAGE_*` they run on the
  plain image and need the mirror.
- The UDP tests need the kernel's IPVS (`sudo modprobe ip_vs`); without it they skip,
  unless `LB_UDP_REQUIRE_IPVS` is set, as CI sets it.

## Project layout

See [Where things live](docs/development.md#where-things-live) in the development guide.
In short: HTTP entrypoint and job wiring in `cmd/api`, business domains in
`internal/platform/<domain>`, Proxmox VE integration in `internal/cloud`,
reusable libraries in `pkg`, deployment assets in `deploy`, and the two consoles
in `web/`.

### Adding a domain or endpoint

- A business domain is a package under `internal/platform/<domain>`, typically
  with its repository (Postgres access), a service (business logic), and HTTP
  handlers. Follow the shape of an existing domain such as `project` or
  `billing`.
- Cloud/Proxmox VE behavior belongs in `internal/cloud` (`pve`, providers,
  sync, metrics).
- Wire new routes into the appropriate surface in `cmd/api/main.go`:
  - `/api/v1` — the customer API,
  - `/admin-api/v1` — the operator API (SigV4-signed),
  - `/mcp` — the Model Context Protocol server.
- Add or extend tests. Prefer a fast unit test next to the code; use
  `test/integration` when behavior needs a real PostgreSQL.

## Branch & PR flow

1. Branch off `main` (e.g. `feat/savings-plan-rollover`, `fix/invoice-rounding`).
   The one exception: a change that goes into the release branch of the current
   release is branched from that branch, never from `main`
   ([Release branches](#release-branches) says which changes).
2. Keep commits focused. Commit subjects follow a
   [Conventional Commits](https://www.conventionalcommits.org/) style
   (`feat:`, `fix:`, `chore:`, `docs:`, …).
3. Ensure `gofmt`, `go vet`, `go test`, and (for UI changes) `npm run lint` and
   `npm run build` all pass.
4. Write the change log entry as a file of its own, `docs/changelog.d/<slug>.md`
   (sections `### Upgrade notes`, `### Added`, `### Changed`, `### Fixed`,
   `### Security`, entries as they will read in `CHANGELOG.md`), and for an
   architecture change the C4 entry as `docs/architecture/c4/changelog.d/<slug>.md`.
   Do not edit `CHANGELOG.md` or the C4 change log: the release joins the fragments.
   CI fails a pull request that changes the product without a fragment; tests,
   documentation and CI (`.github/`) alone need none.
   `python3 .github/scripts/assemble_changelog.py check`
   lints the fragments locally. Format and rules:
   [change log fragments](docs/ci-release.md#change-log-fragments).
5. Open a pull request against `main` (a fix for the current release: against its
   release branch, from the start) and fill in the
   [PR template](.github/pull_request_template.md). Chart-path PRs run Helm checks;
   version bumps are a review requirement, not an enforced universal CI gate.
   Releases are cut by tags, not commit prefixes: a `v*` tag publishes five images
   and the app chart at the tag's version in separate workflows;
   `database-cluster-v*` / `proxmox-kamaji-cluster-v*` / `proxcloud-platform-v*` / `proxcloud-sandbox-v*` / `proxcloud-services-gateway-v*` / `proxcloud-registry-v*` publish those charts and must
   match their `Chart.yaml` versions. No chart is published merely by merging.
   See [CI/release operations](docs/ci-release.md) and
   [chart publishing](deploy/charts/README.md). Do not create a tag as part of a
   routine documentation or code PR.
6. Address review feedback. A reviewer, never the author, arms the merge after the review
   (`gh pr merge <number> --auto --squash --match-head-commit <reviewed sha>`); GitHub's merge
   queue merges it once the required checks (`security-gate`, `test-gate`, `docker-gate`) are
   green on the tree that lands. A new commit takes the arm off. Until the queue is switched on,
   a maintainer merges once CI is green. See [the merge flow](docs/ci-release.md#the-merge-flow).
   Into a release branch the author never merges
   ([Release branches](#release-branches)).

### Pull requests from a fork

If you are not a member of the organisation, work in a fork: fork the repository, make a
branch from `main`, push it to your fork and open the pull request against `main` here.
The steps above apply as they are. What is different:

- **A maintainer starts the checks.** No workflow runs until a maintainer has read the
  diff and approved the run, and that is asked again after every push. Expect a wait,
  not a failure. A run that waits more than 30 days expires.
- **The checks run without rights.** GitHub gives a pull request from a fork a read-only
  token and no secret, and our workflows run its jobs on GitHub-hosted runners. That is enough: the required checks
  (`security-gate`, and `test-gate` and `docker-gate` where they are required) can be
  green for you. Images are built and scanned, never pushed.
- **Not held against you:** there is no security-scan comment on your pull request (the
  comment needs a token that can write); the same summary is on the run's page, job
  `security-summary`. The `disarm` check may turn red after a new commit if a maintainer
  had already armed the merge; the maintainer arms it again. A registry or download that
  refuses an anonymous request is ours to look at, not yours to fix.
- **Still yours:** the change log fragment of step 4, and the tests.
- **Leave `.github/` alone** unless the change is about CI. A pull request from a fork
  that changes a workflow's runner, triggers, permissions or environment is not run; a
  maintainer carries such a change in a pull request of his own.

The maintainers' side, with the reasons:
[Pull requests from outside the organisation](docs/ci-release.md#pull-requests-from-outside-the-organisation).

### Release branches

From `v0.14` on, each minor release has a branch, `release/vX.Y`. Every tag of that
minor (`vX.Y.0-rc.N`, `vX.Y.0`, `vX.Y.1`, ...) is on it, and a tag anywhere else
publishes nothing. The current one is `release/v0.17`; `main` holds the next minor.
The maintainers' steps, from the cut of a branch to each tag and the forward merge:
[the release procedure on a release branch](docs/ci-release.md#the-release-procedure-on-a-release-branch).

- **Which branch.** A bug or security fix that is to ship in a patch of the current
  release goes into its release branch first. So does a change of what a tag of that
  release runs or reads: a release gate, the scan policy, a tool pin (a tag runs the
  workflow files of its own commit). What ships in a patch is the owner's decision.
  The release's own pull requests (the release pull request of each tag and the one
  after the tag) go into the release branch too. Everything else goes to `main`.
- **Images that only `main` publishes.** A merge into a release branch publishes none
  of these: the VM, node and sandbox template images and the VM export tools image
  (their workflows publish from `main`), the `proxcloud-clusterctl` image and the
  chart mirror (their tags must be on a commit of `main`). So such a fix is two pull
  requests, in this order: the change of the recipe goes to `main` and is published
  there; then a pull request into the release branch pins the published version and
  digest, if the patch is to ship it. A recipe changed on the release branch is
  published only after the forward merge has brought it to `main`.
- **Which releases get fixes.** The newest minor only. A release branch ends when the
  final of the next minor is tagged; between the cut of the next branch and that final
  it takes only an emergency fix the owner names.
- **How to branch.** From the release branch, with the pull request against it from
  the start:

  ```sh
  git fetch origin
  git switch -c fix/<name> --no-track origin/release/v0.17
  # commit the fix, then:
  git push -u origin fix/<name>
  gh pr create --base release/v0.17
  ```

  Here `origin` is this repository. `--no-track` matters: without it the release
  branch is the upstream of the fix branch, and a plain `git push` aims at the release
  branch. In a clone of a fork, `origin` is the fork and may hold `main` only: fetch
  this repository's remote and branch from its `release/v0.17`; `git push -u origin`
  then puts the fix branch on the fork.

  Never from `main`, and never with `main` merged in: one squash would carry `main`'s
  commits into the release. Two checks refuse a pull request into a release branch
  whose head holds commits of `main` that the branch lacks: the job `base-check` of the
  required check `test-gate`, and the check `release-base-check` (`release-base.yml`).
  Each judges the base the pull request has when its run starts.

  `test-gate`, `docker-gate` and `security-gate` run when the pull request is opened,
  is reopened or gets a new commit. A change of the base starts none of them: the green
  results of the runs against `main` stay on the head. `release-base-check` runs then
  too (a change of the base, of the title or of the body starts it), and it never runs
  against `main`. So a head whose only pull request was the one against `main` has no
  `release-base-check` until that run reports, and a red one when its branch was made
  from `main`. The ruleset of the release branches requires it (a repository setting),
  so a missing or red result holds the merge.

  So a fix already written on `main`'s base, with a pull request against `main`: move
  it with `git rebase --onto origin/release/v0.17 <its base> <its branch>`, change the
  base (`gh pr edit <number> --base release/v0.17`), then push the moved branch
  (`git push --force-with-lease origin <its branch>`: the rebase rewrote it). That
  push starts every check against the release branch. When the head does not change
  after the change of the base, `release-base-check` alone has run against the release
  branch: close the pull request and reopen it about a minute later for the three
  others (a reopen within seconds of the close started no run).
- **Who merges.** A squash merge, after an independent review and with the checks green
  against the release branch, `release-base-check` among them: a check that started
  before the pull request got this base ran against the old one and does not count
  (`gh pr checks <number> --json name,state,startedAt`). A result of `release-base-check`
  is kept on the head commit, whichever pull request gave it: once a second release
  branch exists, read in the log of its run that it judged this pull request and this
  base ([what the check does not close](docs/ci-release.md#the-base-of-a-pull-request-into-a-release-branch)).
  Nobody merges their own pull request into a release branch: the reviewer or another
  maintainer does.
- **Issues stay open at the merge.** A merge into a branch that is not the default
  branch closes no issue, whatever the pull request says, and nobody closes one by hand
  at the merge: an issue is closed by the stable release that ships its fix, with a
  comment that names that release. A release candidate that holds the fix only comments
  ([what a release does to issues](docs/ci-release.md#what-a-release-does-to-issues)).
- **How the fix reaches `main`.** By the forward merge, not by a second pull request:
  the release chain ([the procedure](docs/ci-release.md#the-release-procedure-on-a-release-branch)
  that also cuts the tags) merges the release branch
  into `main` as a real merge commit, never a squash, the same day a fix lands and
  before every release pull request (a patch may still go out when `main` is red or the
  forward conflicts: [step 1](docs/ci-release.md#before-every-tag-candidate-final-or-patch)).
  Until then `main` lacks the fix. Before every
  release pull request, because that pull request joins the change log fragments: a
  fix picked from `main` would otherwise keep its fragment on `main` and be listed
  under the next minor too.
- **Never** open a pull request whose head is a release branch, and never push to a
  release branch or to `main`: the forward merge is the only direct push. The release
  chain makes it after `security-gate`, `test-gate` and `docker-gate` are green on
  that merge commit in a draft pull request against `main`, and after an independent
  review of what the merge resolved.

## Reporting bugs & requesting features

Use the [issue templates](.github/ISSUE_TEMPLATE). For anything security-related,
please follow [`SECURITY.md`](SECURITY.md): report it privately on the Security tab,
and never put the report, exploit steps or sensitive data in an issue.

An issue is answered by the release that ships its fix: a pull request that says
`Closes #n` gets it a comment that names the release, and the stable release closes it
(`Refs #n` only comments; see
[what a release does to issues](docs/ci-release.md#what-a-release-does-to-issues)).
