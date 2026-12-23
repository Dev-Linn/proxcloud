# Managed-services gateway: S3

Chart 0.3.3 is **off by default**. `enabled: false` renders no objects. A tag `proxcloud-services-gateway-v<version>`
publishes it via `.github/workflows/helm.yml` to the same OCI repository as the other charts. The platform BOM pins one
published version, and a run enables it with `spec.objectStore`. Installing the chart by hand is not supported.

## Inputs and integration boundary

With `enabled: true`, use a single DNS label as the Helm release name. Dotted names are rejected rather than
mapped to a name that might already exist. Supply the following inputs. Helm validates their shape, not their
provenance or availability:

- `image`: a reviewed HAProxy image by `registry/repository@sha256:<64 lowercase hex digits>`, no tag. The default is
  `docker.io/library/haproxy@sha256:64361e5b22f7cac2b38e991484233e8c25f38fa45075b660c1b0dba8af55df69` (HAProxy
  3.2.29, the Docker Hub official image's multi-arch index digest). The image must provide `haproxy` on `PATH`, TLS
  with separate key loading, the bandwidth filter and support for non-root UID 10001 (the chart runs it as UID
  10001, not the image's `haproxy` user). Validate the config with that build before use; Helm does not parse
  HAProxy syntax.
- `address`: one IPv4 address reserved in the MetalLB pool. Two Services share it through
  `metallb.io/allow-shared-ip` (same selector and traffic policy, different ports): the tenant Service on 443, and the
  admin Service `gateway-<release>-admin` on 9443 (tenant store admin) and 9444 (internal store admin). Both use
  local external traffic policy and no data NodePorts. The two replicas prefer distinct `system` nodes, but may share
  a node on a small site.
- `s3.hostname`: a single lower-case `s3.<site domain>` with DNS pointing at **that** address. No wildcard or bucket
  subdomain. Both TLS SNI and Host must match (Host may include `:443`). There is no default backend.
- `s3.tenantNamespace` and `s3.internalNamespace`: the namespaces of `objectstore` and `objectstore-internal`,
  respectively. Use the component names, not their order in the validated platform BOM. The gateway's release
  namespace and both store namespaces must be distinct DNS labels, excluding `default`, `openshift` and `kube-*`.
  The internal name is only compared, never rendered. The chart cannot verify ownership or detect swapped inputs;
  the platform must derive these values from the BOM, not an installation form.
- `tlsSecretName`: the `kubernetes.io/tls` Secret in the release namespace, with `tls.crt` covering the name and
  `tls.key`, mounted at `/etc/gateway/tls`. Who writes it depends on `tls.mode` (below). HAProxy reads the mounted pair
  at startup; the `cert-reload` sidecar reloads it in place when the Secret changes (renewal or an operator upload),
  so no pod restart is needed (a change to `s3.hostname` or the config still rolls the pods through the existing
  `checksum/config` annotation). Clients must trust the issuer.
- `tls.mode` (`internal` by default, `upload`, `acme-dns-cloudflare`): the certificate source. The chart renders
  cert-manager `cert-manager.io/v1` objects for `internal` and `acme-dns-cloudflare`; `upload` renders none and the
  platform writes the `tlsSecretName` Secret from the operator's stored certificate after the sync.
  - `internal`: `SelfSigned Issuer s3-selfsigned` → CA `Certificate s3-ca` (`isCA`, Secret `s3-ca`, 10 years, key
    rotation never) → CA `Issuer s3-ca-issuer` → serving `Certificate s3-gateway` (`secretName: tlsSecretName`,
    `dnsNames: [s3.hostname]`, renew 30 days before, server and client auth). Clients of `https://s3.<site>` trust the
    CA certificate from the `s3-ca` Secret (the platform exposes it as `status.objectStore.tlsCa`).
  - `acme-dns-cloudflare`: `Issuer s3-acme` with an inline `spec.acme.solvers` DNS-01 Cloudflare solver reading
    Secret `s3-acme-cloudflare` key `api-token`, `email: tls.acmeEmail` (required), Let's Encrypt v2 directory by
    default (`tls.acmeServer` overrides it for a test endpoint), account key Secret `s3-acme-account-key`, and the same
    serving `Certificate s3-gateway` issued by `s3-acme`. The solver token Secret is written by the platform, never
    rendered from Helm values. `acme-http` is not offered: the gateway address sits in the site's private load balancer
    pool, the chart has no port 80 listener and a LAN site has no public route; DNS-01 is the only ACME path that works
    for a private address.
  - `upload`: the operator's certificate and key, already validated for the exact `s3.hostname`, written into
    `tlsSecretName` by the platform on every apply.
- The `cert-reload` sidecar runs the same digest-pinned HAProxy image (it has `/bin/sh`, `sha256sum`, `sleep`, `pidof`
  and `kill`), in the same pod with `shareProcessNamespace: true`, same UID, read-only mounts: it checksums the mounted
  `server.pem`, `server.pem.key` and `haproxy.cfg` every 30 s and, on a change, sends `SIGUSR2` to the HAProxy master
  process (the container runs `haproxy -W`). No runtime socket and no extra capability.
- `s3.adminSources` (required when enabled): one to 16 CIDRs allowed to reach the admin ports. The admin Service puts
  them in `loadBalancerSourceRanges` and HAProxy denies every other source with a `src` ACL, at both layers. The
  admin frontends speak TLS with the same certificate and SNI host as the tenant frontend.

The tenant upstream is HTTP `objectstore-svc.<tenant namespace>.svc.cluster.local:9000`; the internal admin frontend
(9444) reaches `objectstore-internal-svc.<internal namespace>.svc.cluster.local:9000` and nothing else does. The
platform applies the Cilium ingress fence (`objectstore_run.go`, `StoreFencePolicy`) and the admin Services that
select these pods; the chart does not provision or verify them. The tenant frontend blocks the admin paths, the
console and every reserved first path component; the admin frontends keep the method, HTTP/1.1 and header limits.
The portal reaches the admin API over TLS at `https://<s3 host>:9443` (tenant store) and `https://<s3 host>:9444`
(internal store, bootstrap only). Do not put tenant buckets on the internal store. The gateway's TCP readiness probe
checks its listener, not S3 availability.

## Request contract

- Clients use path-style HTTP/1.1 over TLS 1.2 or newer. Host, path, query order, Authorization, `x-amz-*` and the
  payload are not rewritten. The store validates SigV4, presigned URLs and bucket policies. Do not sign forwarding
  headers: the gateway replaces client address and protocol headers and removes `X-Forwarded-Host`. Source addresses
  can be shared after NAT; do not rely on `aws:SourceIp` as tenant identity.
- Only GET and HEAD at `/`, or GET, HEAD, PUT, POST, DELETE and OPTIONS at a bucket or object. The first component
  must be a literal lower-case bucket name. The `reserved` ACLs in [the configuration](templates/haproxy.cfg.tpl)
  reserve whole first components, including `rustfs`, `minio`, `console`, `admin` and diagnostic paths. Keep these
  names out of bucket allocation. Recheck the list against the upstream routes at every pin. Dot segments, encoded
  separators, encoded percent signs, NUL, backslashes and raw fragments are refused rather than normalized. Other
  escapes and repeated slashes inside keys are kept. Some otherwise valid S3 keys are therefore not supported.
- `s3.maxBodyBytes` (1–1,073,741,824; default 64 MiB) bounds **each request**, including multipart parts. Use multipart
  for larger objects. Upgrades are refused. Timeouts are 10 s for headers and keep-alive, 5 s for connection and queue,
  60 s for client/server inactivity (not total upload duration).
- An upload states its size in one of two ways ([Chunked uploads](#chunked-uploads)): one Content-Length, even for
  zero bytes, or, for a PUT, `Transfer-Encoding: chunked` with a `STREAMING-*` payload and one
  `x-amz-decoded-content-length`. The second is what current AWS CLIs and SDKs send by default; chart 0.3.1 and older
  refuse it.
- What the gateway refuses is an S3 error (`application/xml`, `Code` and `Message`): 400 `InvalidRequest`, 403
  `AccessDenied`, 413 `EntityTooLarge`, 429 `SlowDown`, and 502, 503 and 504 `ServiceUnavailable`. HAProxy's parser
  refuses a malformed message before any rule, with its built-in HTML 400 or 422: `http-error` does not reach it.
- A PUT or POST that ends with an error closes its connection. A client that waited for `100 Continue` never sends the
  refused body, and HAProxy would take the next request on the connection for that body.
- `s3.requestsPerSecond` (1–10,000; default 100) applies to all requests, not just signed ones. The source-IP table is
  per replica, not a global or per-tenant quota. Each pod allows 1,024 connections. Downloads are limited to 10 MiB/s
  per stream. JSON access logs to stdout record the validated host, bucket, method, status and bytes sent, never the
  object key, query or authorization headers. These are not billing records.

## Stopping a pod

From chart 0.3.3 a replaced pod finishes what it holds. It takes new connections for 5 more seconds (`preStop`), while the
address moves to the other pod. Then Kubernetes sends the image's stop signal, `SIGUSR1`: HAProxy closes its listeners
and ends with its last request. What still runs 300 seconds after the pod was told to stop is cut
(`terminationGracePeriodSeconds`); up to 0.3.2 that was 30 seconds, and new connections could be refused. The pod exits as
soon as it holds nothing, so only a long upload makes a rollout or a drain wait. `preStop.sleep` is on by default from
Kubernetes 1.30; the platform runs a newer one. The pod that an update replaces stops by the rules of its own chart:
the move from 0.3.2 to 0.3.3 is the last one that cuts after 30 seconds.

## Chunked uploads

A chunked body has no length in its header, and HAProxy has no setting that counts one. So the limit has two halves:

- **HAProxy checks what is declared.** A chunked request must be a PUT with exactly one `x-amz-decoded-content-length`
  of at most `maxBodyBytes` and an `x-amz-content-sha256` that starts with `STREAMING-`. Everything else is refused.
- **RustFS checks that it is true.** For a `STREAMING-*` payload, RustFS 1.0.7 reads the declared size and compares. A
  body that is longer or shorter, or that never ends, gets 400 `IncompleteBody` (`EntityTooLarge` for an endless chunk
  header) as soon as it passes the declared size, and no object is stored. It also checks the checksum trailer: a
  wrong or missing one gets 400 `BadDigest`.

A client that lies can still send after the answer: HAProxy and RustFS read and drop it, at no more than 10 MiB/s
(`bwlim-in`), until it stops, closes, or is silent for one to two minutes. The memory of both stays flat and nothing
is written. What was written of a refused upload, at most its declared
size, stays in RustFS's trash for about a minute, as it does for a refused upload with a Content-Length.

The framing itself stays strict, in the parser or in the rules: any coding but `chunked`, a repeated
`Transfer-Encoding`, different Content-Lengths, HTTP/1.0 and malformed chunks are refused, and HTTP/2 cannot be
entered by its preface. One case is answered and not refused: a valid chunked upload that also has a Content-Length.
HAProxy removes the length before the rules run, so they cannot see it. As RFC 9112 (6.1) asks, the store gets
`chunked` alone and the connection closes after the answer, so bytes that follow are never read as a request.

The admin ports still refuse every transfer coding: the portal sends lengths.

## Local checks

From the repository root, with Helm 3, Python 3 and PyYAML:

```sh
helm lint --strict deploy/charts/proxcloud-services-gateway
helm template review deploy/charts/proxcloud-services-gateway  # no manifests
python3 -B deploy/charts/proxcloud-services-gateway/tests/test_render.py -v
go test ./internal/platformlife -run '^TestServicesGateway'
# With Docker and boto3: the rendered config on the pinned images, about 95 s.
python3 -B deploy/charts/proxcloud-services-gateway/tests/test_runtime.py -v
```

`test_render.py` and the Go tests lint and render the enabled chart with a synthetic digest and reserved `.invalid`
name, check rejected values and inspect the resulting manifests and ACLs, including a render from exactly the
overrides the platform's preview (`platformlife.storeGatewayValues`) sends, the cert-manager objects per `tls.mode`,
and the reload sidecar. They pull no image and send no request.

`test_runtime.py` starts the rendered config on the chart's HAProxy image in front of the RustFS image of the platform
BOM. It uploads with boto3 on its default settings (single, multipart, a pipe, zero bytes, the largest request), and
sends over raw sockets what no client does: ambiguous framing, wrong sizes, endless bodies and checksums that do not
match. It also stops a gateway in the middle of a slow upload, which must finish. CI runs both on a pull request that changes a chart or the BOM, so a new pin of either image is held to the
same checks.

## Image pin

The default image is the Docker Hub official `library/haproxy` 3.2.29 (the long-term 3.2 branch, the same branch the
product's balancer appliance runs on Ubuntu 26.04), pinned by its multi-arch index digest. Checked on 2026-12-19:

- **Licence**: HAProxy is GPL-2.0 with the OpenSSL linking exception (upstream `LICENSE`); the image ships it
  unmodified, as the product's balancer appliances do.
- **Advisories**: the two HAProxy CVEs of December 2026 (CVE-2026-155439, QUIC `mux-quic`; CVE-2026-155440, HTTP/2
  `mux-h2`) affect 3.2 before 3.2.29 and 3.4/3.5 before 3.4.10/3.5.1 respectively; 3.2.29 carries the fix. The
  chart enables neither QUIC (TLS over TCP only) nor HTTP/2 (`alpn http/1.1`, and from 0.3.2 `option
  disable-h2-upgrade`: up to 0.3.1 a client could still enter HTTP/2 by sending its preface), so neither path is
  reachable from the gateway. `haproxy -c` accepts the rendered config with that build.
- **Non-root**: the image's own user is `haproxy` (UID 99); the chart's `securityContext` runs the container as
  UID 10001 with `readOnlyRootFilesystem`, no capabilities, and no filesystem writes (the config sets no chroot,
  stats socket or chroot directory).
