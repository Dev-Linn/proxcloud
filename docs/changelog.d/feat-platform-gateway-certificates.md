### Added

- **Managed services: certificate source for the S3 services gateway** (`spec.objectStore.tls`). The gateway's
  certificate is chosen by `tls.mode`: `internal` (default; a cert-manager chain SelfSigned Issuer, CA
  Certificate `s3-ca`, CA Issuer and serving Certificate `s3-gateway` in the gateway TLS Secret `tlsSecretRef` or
  the fixed `s3-gateway-tls`), `upload` (the operator's certificate for the exact host `s3.<site>`, uploaded through
  `PUT …/certificates/s3-gateway` and written into the gateway Secret on every apply), or `acme-dns-cloudflare`
  (Let's Encrypt by DNS-01 with an inline Cloudflare solver; the token is stored sealed, write-only, through
  `PUT …/store-acme-token` and written as Secret `s3-acme-cloudflare`). `acme-http` is refused (private address, no
  port 80). Changing only `tls` on an enabled store block is allowed; every other field diff stays
  `object_store_preserved`. The internal CA is exposed in `status.objectStore.tlsCa`/`tlsCaSum` and downloadable at
  `GET …/object-store-ca`; new Check rows `object-store-tls` and `object-store-tls-acme` are warn-only. The admin
  settings form gains the Certificate source selector, the ACME email, the write-only Cloudflare token input, the
  gateway certificate upload and the Download CA link. Gateway chart 0.3.0 renders the cert-manager objects per
  mode and adds a `cert-reload` sidecar (same digest-pinned HAProxy image, `shareProcessNamespace`, checksum polling
  and `SIGUSR2` to the master) so a renewed or replaced Secret is loaded without a restart.
