# Managed-services gateway: S3

Chart 0.3.1 is **off by default**. `enabled: false` renders no objects. A tag `proxcloud-services-gateway-v0.1.0`
publishes it via `.github/workflows/helm.yml` to the same OCI repository as the other charts; no platform BOM entry,
run or installer selects it yet. This is an offline chart contract, not an instruction to expose a store.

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
  for larger objects. PUT and POST need a Content-Length, even for zero bytes. HTTP transfer coding, including chunked
  requests, and upgrades are refused. Use a client that knows part lengths. Timeouts are 10 s for headers and keep-alive,
  5 s for connection and queue, 60 s for client/server inactivity (not total upload duration).
- `s3.requestsPerSecond` (1–10,000; default 100) applies to all requests, not just signed ones. The source-IP table is
  per replica, not a global or per-tenant quota. Each pod allows 1,024 connections. Downloads are limited to 10 MiB/s
  per stream. JSON access logs to stdout record the validated host, bucket, method, status and bytes sent, never the
  object key, query or authorization headers. These are not billing records.

## Local checks

From the repository root, with Helm 3, Python 3 and PyYAML:

```sh
helm lint --strict deploy/charts/proxcloud-services-gateway
helm template review deploy/charts/proxcloud-services-gateway  # no manifests
python3 -B deploy/charts/proxcloud-services-gateway/tests/test_render.py -v
go test ./internal/platformlife -run '^TestServicesGatewayNamespaces$'
```

The tests lint and render the enabled chart with a synthetic digest and reserved `.invalid` name, check rejected
values and inspect the resulting manifests and ACLs, including a render from exactly the overrides the platform's
preview (`platformlife.storeGatewayValues`) sends, the cert-manager objects per `tls.mode`, and the reload sidecar. They do not pull an image, start HAProxy, send requests or
verify runtime interoperability, including multipart transfers or signatures.

## Image pin

The default image is the Docker Hub official `library/haproxy` 3.2.29 (the long-term 3.2 branch, the same branch the
product's balancer appliance runs on Ubuntu 26.04), pinned by its multi-arch index digest. Checked on 2026-12-19:

- **Licence**: HAProxy is GPL-2.0 with the OpenSSL linking exception (upstream `LICENSE`); the image ships it
  unmodified, as the product's balancer appliances do.
- **Advisories**: the two HAProxy CVEs of December 2026 (CVE-2026-155439, QUIC `mux-quic`; CVE-2026-155440, HTTP/2
  `mux-h2`) affect 3.2 before 3.2.29 and 3.4/3.5 before 3.4.10/3.5.1 respectively; 3.2.29 carries the fix. The
  chart enables neither QUIC (TLS over TCP only) nor HTTP/2 (`alpn http/1.1`), so neither path is reachable from
  the gateway. `haproxy -c` accepts the rendered config with that build.
- **Non-root**: the image's own user is `haproxy` (UID 99); the chart's `securityContext` runs the container as
  UID 10001 with `readOnlyRootFilesystem`, no capabilities, and no filesystem writes (the config sets no chroot,
  stats socket or chroot directory).
