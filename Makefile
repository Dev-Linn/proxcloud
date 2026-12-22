REGISTRY ?= ghcr.io/mutex-solutions
# Default: dev-<7-char sha of HEAD>, the tag CI gives a main commit. CI publishes it only when that commit changed an
# image's sources (a docs/chart-only commit gets no image), and no release tag exists yet to fall back to. So for any
# other commit run `make image push` first, or pass a published tag: make deploy TAG=dev-<sha> (see ghcr.io packages).
TAG      ?= dev-$(shell git rev-parse --short=7 HEAD 2>/dev/null || echo local)
CHART    ?= deploy/charts/proxcloud
NS       ?= proxcloud
# kube context for `make deploy`; empty = kubectl's current context.
KUBECTX  ?=
# Optional env-specific values overlay (gitignored, bring your own): make deploy VALUES=deploy/my-values.yaml
VALUES   ?=
IMAGE    := $(REGISTRY)/proxcloud-api:$(TAG)

# One-line recipes (`target: ; cmd`) avoid Makefile tab pitfalls.
.PHONY: build vet test test-integration binary image push deploy print-image install

build:   ; go build ./...
vet:     ; go vet ./...
test:    ; go test ./...
# Hermetic integration tests against a throwaway PostgreSQL (testcontainers; needs Docker), with the
# real-guest load balancer tests (tag guest: privileged systemd containers, the kernel's IPVS for UDP).
test-integration: ; go test -tags=integration,guest ./test/integration/...
binary:  ; CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/proxcloud-api ./cmd/api
image:   ; docker build -f deploy/Dockerfile --build-arg REVISION=$(shell git rev-parse HEAD 2>/dev/null) -t $(IMAGE) .
push:    ; docker push $(IMAGE)
deploy:  ; helm upgrade --install proxcloud $(CHART) -n $(NS) --create-namespace $(if $(KUBECTX),--kube-context $(KUBECTX)) $(if $(VALUES),-f $(VALUES)) --set api.image.tag=$(TAG)
print-image: ; @echo $(IMAGE)
# The one-shot installer: make install INVENTORY=inventory/mysite (relative to installer/).
install: ; $(MAKE) -C installer install
