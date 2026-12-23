# app-updates: the shared update service (README.md). Built, scanned, published and attested only by
# .github/workflows/app-updates.yml, on an app-updates-v* tag. The build context is this directory.

# The version of the image, of its tag and of the binary. A published version is never replaced: a change needs a new one.
ARG VERSION=v1.0.0

# The multi-platform index digest. The Go version is the one of go.mod's toolchain line and of deploy/Dockerfile.
FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS build
ENV CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOTOOLCHAIN=local GOFLAGS="-mod=readonly -trimpath"
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . ./
RUN go vet ./... && go test ./...
ARG VERSION
RUN go build -ldflags "-s -w -X main.version=$VERSION" -o /out/app-updates .

# The base of deploy/capmox/Dockerfile: CA certificates, no shell.
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/app-updates /app-updates
USER 65532:65532
EXPOSE 8080 9090
ENTRYPOINT ["/app-updates"]

ARG VERSION
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/mutex-solutions/proxcloud" \
      org.opencontainers.image.description="Shared update service: tells an app its newest version and counts installations" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$REVISION"
