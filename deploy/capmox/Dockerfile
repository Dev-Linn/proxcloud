# proxcloud-capmox: the Cluster API provider for Proxmox (ionos-cloud/cluster-api-provider-proxmox) v0.9.2, built from
# the upstream source of its release tag with go-proxmox v0.12.0 (upstream pull request #978, two commits) and a check
# of the VM's identity before it is deleted.
# Built, scanned, published and attested only by .github/workflows/capmox.yml, on a proxcloud-capmox-v* tag.
#
# Why: the v0.9.2 release links go-proxmox v0.8.2, whose Cluster.CheckID reads a taken VM ID only from the message
# "VM <id> already exists". pve-manager 9.2.30 and later answer "guest ID <id> is already in use", which v0.8.2 returns
# as an error, so the provider never deletes a ProxmoxMachine there. go-proxmox v0.12.0 reads both messages. No upstream
# release carries it yet. The provider version stays v0.9.2 (the BOM's capi.*.infrastructure, the clusterctl inventory);
# only the image differs, and its version says so: v0.9.2-pc.N, N counted from 1 for each published build.
#
# patches/, each checked against the sha256 written here before it is applied:
#   capmox-v0.9.2-go-proxmox-v0.12.0.patch  upstream #978 as `git format-patch` wrote it, byte for byte (the file
#                                           github.com/ionos-cloud/cluster-api-provider-proxmox/pull/978.patch).
#                                           go.mod, go.sum, the adapter's deprecated Node constructor (NodeRef) and
#                                           the tests of the two packages.
#   capmox-v0.9.2-modules.patch             go.mod and go.sum only: golang.org/x/net and x/text at the versions of the
#                                           clusterctl image (X_NET, X_TEXT) and what they force. No Go source.
#   capmox-v0.9.2-delete-identity.patch     ours, from v0.9.2-pc.2: vmservice.DeleteVM, the client's DeleteVM (with its
#                                           interface and mock) and their tests. v0.9.2 deletes by VM ID alone and
#                                           repeats it until the VM is gone, so an ID that Proxmox gave to another VM
#                                           meanwhile destroyed that VM. The patch compares the SMBIOS UUID (or the
#                                           name) first and again on the last read before the delete, sends no delete
#                                           while Proxmox runs a task on the VM, and never deletes VM 9999, whose
#                                           number the CSI disks carry. The cases are in the head of the patch.
# -mod=readonly makes the build fail instead of editing go.mod or go.sum, so every module download is verified against
# the go.sum lines of upstream and of the patches. GitHub generates the source archive on request (the release has no
# source asset): if its bytes ever change, the build fails on the sha256 and the pin is recomputed from the tag's
# commit, 0691ffd179cef609cad6f26fc3beed82927f30a3 (git get-tar-commit-id prints it). A new upstream version or a new
# patch means new checksums, a new image version below and a new tag.

# golang:1.26.12-bookworm, multi-platform index digest: the builder of deploy/clusterctl/Dockerfile (a test keeps them
# equal). v0.9.2's go.mod asks for Go 1.26.10 and upstream builds with golang:1.26; GOTOOLCHAIN=local keeps go from
# fetching another.
FROM golang@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
ENV CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOTOOLCHAIN=local GOWORK=off GOFLAGS="-mod=readonly -trimpath" \
    GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= \
    GO_PROXMOX=v0.12.0 X_NET=v0.64.0 X_TEXT=v0.44.0

ADD --checksum=sha256:2cd6493a1f5c4eb17c50b203546bde60e72e3ecc6790697a1cbfeec4dccab006 \
    https://github.com/ionos-cloud/cluster-api-provider-proxmox/archive/refs/tags/v0.9.2.tar.gz /src/capmox.tar.gz
COPY patches/capmox-v0.9.2-go-proxmox-v0.12.0.patch patches/capmox-v0.9.2-modules.patch patches/capmox-v0.9.2-delete-identity.patch /src/
# The package and the flags are upstream's (Dockerfile of the tag: go build -o manager cmd/main.go, no -X); the tests
# are those of the packages the patches touch, the upstream regression test for both messages among them.
RUN set -eu; cd /src; \
    echo "a6cfa3380cfc3e8af74580383eed68608b82b6f8b9a28c7ddfbb3af209e79b7d  capmox-v0.9.2-go-proxmox-v0.12.0.patch" | sha256sum -c -; \
    echo "17f5629c256ccdc4e6154c7091a3bd012082c415c69e05a06b1be1304a319f8d  capmox-v0.9.2-modules.patch" | sha256sum -c -; \
    echo "b06890527a2d480419b4798336f684ae984eef4df3e39ede1d944b1402a654c6  capmox-v0.9.2-delete-identity.patch" | sha256sum -c -; \
    mkdir capmox; cd capmox; tar -xzf ../capmox.tar.gz --strip-components=1; \
    git apply ../capmox-v0.9.2-go-proxmox-v0.12.0.patch; git apply ../capmox-v0.9.2-modules.patch; \
    git apply ../capmox-v0.9.2-delete-identity.patch; \
    go test ./internal/inject/... ./internal/service/vmservice/... ./pkg/proxmox/...; \
    go build -o /out/manager -ldflags "-s -w" ./cmd/main.go; \
    go version -m /out/manager > /out/manager.modules; \
    grep -q "github.com/luthermonson/go-proxmox[[:space:]]$GO_PROXMOX[[:space:]]" /out/manager.modules; \
    grep -q "golang.org/x/net[[:space:]]$X_NET[[:space:]]" /out/manager.modules; \
    grep -q "golang.org/x/text[[:space:]]$X_TEXT[[:space:]]" /out/manager.modules
# Build-time proof that the binary starts with no network at all. The final image has no shell to run it in.
RUN --network=none /out/manager --help 2>&1 | grep -q -- --leader-elect

# gcr.io/distroless/static:nonroot, multi-platform index digest: the base of the upstream image, so the provider's
# Deployment (runAsNonRoot, no shell needed) runs it unchanged. A new base is a new image version below.
FROM gcr.io/distroless/static@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/manager /manager
USER 65532:65532
ENTRYPOINT ["/manager"]

ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/mutex-solutions/proxcloud" \
      org.opencontainers.image.description="ProxCloud CAPMOX: cluster-api-provider-proxmox v0.9.2 built from source with go-proxmox v0.12.0 (upstream pull request 978), deletes only the machine's own VM" \
      org.opencontainers.image.version="v0.9.2-pc.2" \
      org.opencontainers.image.revision="$REVISION"
