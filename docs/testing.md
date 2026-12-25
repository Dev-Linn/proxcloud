# Testing

The backend has two main test layers: fast **unit tests** and a **hermetic
integration suite** against throwaway PostgreSQL started via testcontainers. Both
use `go test`; integration tests are build-tagged so the default run needs no
Docker. Hosted CI also builds/smokes both SPAs, checks installer syntax, and runs
offline image-pipeline/Packer validation. None of those replaces a separately
approved live installation, cloud lifecycle or template-build acceptance run.

## Unit tests

Pure-logic tests live next to the code they cover (`*_test.go`), especially in
the money and pricing paths — e.g. `pkg/money`, `internal/pgdoc`
(`codec_test.go`), and `internal/platform/pricing`
(`adjustments_test.go`, `bill_build_test.go`, `billagg_test.go`). They exercise
rating math, the DECIMAL128-precision rating math, adjustment tiers, and the SigV4 canonicalizer
(`pkg/auth/sigv4_test.go`) without any I/O.

Run them:

```sh
go test ./...      # or: make test
go vet ./...       # or: make vet
```

No Docker, no PostgreSQL, no network. This is the loop to run on every change.

## Integration suite

The integration tests live in `test/integration/` and are gated by the
`integration` build tag (the first line of each file is `//go:build
integration`), so they are excluded from `go test ./...` and only run when you
ask for them:

```sh
# Hosted CI runs these (its second line names more tests of the package: .github/workflows/test.yml):
go test -tags=integration ./test/integration/... ./cmd/api/...
go test -tags=integration ./internal/platform/project -run '^TestBuildArchiveSurvivesCleanupAndRestart$'
go test -race -tags=integration ./internal/platform/project -run '^TestFunction'
# make test-integration runs the test/integration package subset
```

### What it needs

A working Docker engine. `TestMain` (`test/integration/main_test.go`) starts a
`postgres:17-alpine` container with testcontainers-go, connects through `internal/pgdoc`,
and tears the container down at the end — you do **not** provide or seed a
database yourself. Each test gets an isolated, uniquely-named database via the
`freshPG(t)` helper (`it_<TestName>`), which drops it on cleanup, so tests don't
bleed into each other.

On **Windows with Docker Desktop**, point testcontainers at the Docker Desktop
Linux engine and disable the reaper sidecar:

```sh
DOCKER_HOST=npipe:////./pipe/dockerDesktopLinuxEngine \
TESTCONTAINERS_RYUK_DISABLED=true \
go test -tags=integration ./test/integration/...
```

### What it covers

The suite drives real repository and service behavior against real PostgreSQL — index
enforcement, JSON/JSONB round-tripping, and the multi-step flows that unit tests can't
reach. Representative areas (one file each, `test/integration/`):

- **Platform / identity** — org members and roles, custom-role unique index,
  project deletion (`platform_test.go`, `project_deletion_test.go`).
- **Billing & payments** — bill DTO shaping, pay-a-bill, add-funds, card collect,
  bank transfer, the collect job, the transaction scanner, and payment emails
  (`billdto_test.go`, `paybill_test.go`, `payment_*_test.go`).
- **Pricing** — rating and charge runs, bill build/aggregation
  (`pricing_test.go`, `pricing_bill_test.go`, `pricing_charge_test.go`).
- **Cloud** — resource sync, reconcile, billing-resource metering, the metrics
  and sync pipelines (`cloud_*_test.go`).
- **Jobs & lifecycle** — the distributed lock, the scheduler,
  activation/validation, suspension, savings expiry, reminders, and mail jobs
  (`lock_test.go`, `scheduler_test.go`, `activation*_test.go`,
  `suspension_test.go`, `savings_test.go`, `reminder_test.go`,
  `mail_jobs_test.go`, `metricsjob_test.go`, `billingjob_test.go`).

## Frontend, installer and image-pipeline checks

Each frontend has `npm run build`, `npm run lint` and Playwright scripts; use
`npm ci` with its lockfile. A lint warning fails `npm run lint`, in the hosted job too: repair its
cause, or turn the rule off for that one line with the reason beside it. Hosted `test:smoke` opens the built sign-in surface and
checks runtime errors; the admin console's also walks object storage on **Managed
services** (settings, Check, apply, upgrade, Remove) against the mock app, and counts the
token renewals of a signed-in page against a provider the test answers for. It does
**not** prove authenticated client/admin workflows, external IdP setup, payment delivery
or PVE resource lifecycle.

The local Playwright suites (`test:e2e`, `test:a11y`, `shots`) run against the mock
app (`npm run dev:mock`). The screenshot and axe matrices open every entry of
`e2e/routes.ts`, the route manifest of each console. `e2e/route-manifest.spec.ts`
holds that manifest to `src/App.tsx`: every `<Route path>` needs an entry (with mock
fixture ids for its parameters), every entry must end on the path it names, and no
page may show `data is undefined` (a query the mock does not answer). A route that
redirects on purpose gets an entry with `redirectsTo`, and the matrices skip it. Add
the entry, and a mock handler for any new endpoint, in the PR that adds the route:

```sh
npx playwright test e2e/route-manifest.spec.ts   # in web/client and web/admin
```

The consoles' sign-in against a real Keycloak (Docker, `web/client/e2e-keycloak/compose.yaml`; a new tab,
the page a sign-in comes back to, sign-out) runs by hand, in no CI job: `npm run test:keycloak` in
`web/admin`, `npm run test:keycloak-theme` in `web/client` (with the login theme's tests). The two
suites share one Keycloak, which each script starts and stops: run them one after the other.

The hosted installer job runs its unit checks and Ansible `--syntax-check`, not an
installation against a real site. Image-network regressions are safe to run locally:

```sh
python3 -m unittest discover -s images/tests -v
bash images/packer/validate.sh
```

The Packer helper needs the pinned Packer/plugin toolchain and may download plugins,
but uses documentation-only inputs and performs full configuration validation, not
`packer build` or PVE writes. Offline/fake-API tests cover failure ordering and seed
cleanup refusal; they do not prove Ubuntu installer boot, reboot, Goss checks or
private ISO cleanup on a live Kubernetes-template build. Keep real PVE builds on
trusted self-hosted workflows, never public-PR runners with infrastructure secrets.

## Coding agents in gVisor

`test/agents` answers one question: does a real session of Claude Code, Codex, opencode, the DeepSeek harness (dsh) and
its terminal interface (dsh-tui) work in gVisor as our sandboxes run it? It runs each agent in runc and in runsc side by
side and prints a table. It is run by hand, in no CI job: it needs root and gVisor. CI only tests the scripted model
(`python3 -m unittest discover -s test/agents`).

```sh
sudo bash test/agents/run.sh --out /tmp/agents              # about 10 minutes, on a machine for tests
sudo bash test/agents/run.sh --out /tmp/agents --rounds 20  # each repair 20 times
bash test/agents/run.sh --out /tmp/agents --runc-only       # no root and no gVisor: checks the test itself
```

It wants an x86_64 Linux machine with systemd, Docker, python3 and Internet, and a checkout of this repository. No model
and no key are involved: `fakemodel.py` answers the Anthropic Messages, OpenAI Responses and OpenAI Chat Completions APIs
and plays fixed stories (repair a failing test in a small Node, Python or Go project, ask the human, install packages, run
a long command). An answer starts with `STORY-OK` only if the agent sent back what its tools really gave.

**What it changes on the machine**, and takes back at the end: the runsc package that the product pins, unpacked in
`/opt/proxcloud-test-agents`; one more entry under `runtimes` in `/etc/docker/daemon.json`, with a reload of Docker and no
restart; `vm.max_map_count` as on a sandbox machine; one image and its containers. Docker's build cache stays.
`--keep` leaves everything for a look inside, and `run.sh --undo` removes it later.

**The same as a sandbox:** the version and checksum of runsc are read from the sandbox chart, `platform=systrap` and
`allow-suid=true` as `node-setup` writes them, everything else runsc's default; the `base` template image by its digest; no
seccomp profile, the default capabilities, CPU and memory requests equal to limits (2 CPUs, 4 GiB), user `user` with sudo,
no mount, no disk limit.
**Not the same:** Docker instead of Kubernetes with containerd's own runsc shim, `tini` as the first process instead of
`sandbox-init`, Docker's bridge without the Cilium rules, and the newest Node 24 beside the base's Node 22.

**The agents** are the newest releases of their publishers from npm, unmodified. dsh-tui names the harness versions that
it accepts, so it gets the newest of those. `CLAUDE_VERSION=2.1.358` and the like (`CODEX_`, `OPENCODE_`, `DSH_`, `DSH_TUI_`)
pin one. Codex, dsh, opencode and dsh-tui are open source (Apache-2.0 and MIT). Claude Code is not: whoever runs the test
installs it from Anthropic under
[Anthropic's terms](https://code.claude.com/docs/en/legal-and-compliance), so the image is built where the test runs and
must not be pushed to a registry.

**Reading the result.** `table.txt` has the table, `results.json` the same for a program, `requests.jsonl` what the model
was asked, and `runc/` and `runsc/` the raw output of every turn, the screens of the terminal interfaces and the checks.
A cell that fails in both columns is a fault of the agent or of the test, one that fails under runsc alone is gVisor.
`no (*)` is a limit that the publisher documents. The memory is what is in use without the page cache; under runsc it
includes gVisor itself. The script ends with exit code 1 when a cell says `FAIL`.

## Adding a test

- **Unit test:** add `X_test.go` next to the code, no build tag, package `X`.
  Prefer this whenever the logic can be exercised without I/O (rating, DTO
  mapping, validation, encoding).
- **Integration test:** add a file to `test/integration/` starting with
  `//go:build integration`, package `integration`. Get a database with
  `db := freshPG(t)`, construct the repository/service under test with it (e.g.
  `org.NewRepo(db)`), call `EnsureIndexes` if the behavior depends on an index,
  and assert against real reads. The shared `postgres:17-alpine` container is already up;
  don't start your own.

Keep tests deterministic: pass an explicit `now time.Time` into anything
time-dependent (the scheduler and rating paths accept an injected clock for
exactly this) rather than reading the wall clock inside the assertion.
