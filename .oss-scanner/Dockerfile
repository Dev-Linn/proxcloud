# The build of Anthropic's OSS Scanner (https://github.com/anthropics/oss-scanner, projects/proxcloud), not a product
# image. It builds ProxCloud from the checkout at /src and keeps what is needed to build, run and test it offline: the Go
# module cache of both modules, the binaries, the consoles' node_modules, Helm with the charts the Go tests render, and
# a local PostgreSQL for the API. The context is the repository root; Dockerfile.dockerignore next to this file replaces
# the root .dockerignore.
FROM docker.io/library/golang:1.27.5-trixie

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl git jq procps postgresql \
    && rm -rf /var/lib/apt/lists/*

# Node.js for the two consoles, from the official image (web/Dockerfile builds them with Node 24.22.2).
COPY --from=docker.io/library/node:24.22.2-trixie-slim /usr/local/bin/node /usr/local/bin/node
COPY --from=docker.io/library/node:24.22.2-trixie-slim /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
    && node --version && npm --version

# The Helm the chart goldens are made with (goldenHelm in internal/cloud/kamaji/chart_golden_test.go, and test.yml).
RUN arch="$(dpkg --print-architecture)" \
    && curl -fsSL "https://get.helm.sh/helm-v3.21.4-linux-${arch}.tar.gz" \
       | tar -xz -C /usr/local/bin --strip-components=1 "linux-${arch}/helm" \
    && helm version --short

# scanner contract: the checkout lives inside the image, at /src
COPY . /src
WORKDIR /src

# Go dependencies of both modules: the repository root and test/policy.
RUN go mod download && (cd test/policy && go mod download)

# The binaries, with symbols: api, lb-controller, mcp-gateway, sandbox-import, sandbox-init, sandbox-netguard,
# sandbox-proxy and the e2e drivers, in /src/bin (git ignores it). Then every package once, so later builds are fast.
RUN go build -o bin/ ./cmd/... && go build ./...

# The consoles' dependencies, so that `npm run build` and `npm run lint` work offline in web/client and web/admin.
RUN npm --prefix web/client ci && npm --prefix web/admin ci

# A role and a database for the API (threat_model.md says how to start both). PostgreSQL is not left running.
RUN service postgresql start \
    && su postgres -c "psql -v ON_ERROR_STOP=1 -c \"CREATE ROLE proxcloud LOGIN SUPERUSER PASSWORD 'proxcloud'\" -c 'CREATE DATABASE proxcloud OWNER proxcloud'" \
    && service postgresql stop

# The unit tests, as `make test` runs them. They pull the published charts they render into the cache named here, so
# the same tests pass offline afterwards. A failing test must not abort the build.
ENV PROXCLOUD_TEST_CHART_CACHE=/var/cache/proxcloud-test-charts
RUN go test -timeout 20m ./... || echo 'WARNING: go test reported failures'

# Reproducers and patches must build with the network disabled.
ENV GOPROXY=off \
    GOSUMDB=off

CMD ["bash"]
