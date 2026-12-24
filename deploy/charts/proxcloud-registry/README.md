# Container registry of the managed platform

Zot behind ProxCloud's own front, on a volume of its own. **Off by default**: `enabled: false` renders no object. The
chart is not published yet and no platform BOM pins it. A platform run installs it from `spec.registry`
([Container registry](../../../docs/managed-services.md#container-registry)); installing it by hand is not supported. An
enabled render also needs an image of the front (`images.front`), and no published build has the subcommand yet.

```
docker, CI, a cluster's node
      | https://<host>, one load balancer address, 443
+-----v------------------ pod `registry` ------------------+
| front :8443   ------------------->  Zot 127.0.0.1:5000   |
| logins, borders between projects,   checks each pass     |
| quotas                              again                |
+-----|----------------------------------------|-----------+
      v portal: signs passes of 5 minutes      v volume `registry-data`
```

## Values

The [schema](values.schema.json) checks every value; [values.yaml](values.yaml) has the defaults. These have none and are
required with `enabled: true`:

| Value | What |
|---|---|
| `host` | The registry's DNS name, `registry.<site domain>`. It is in the certificate, in every pass and in every image's name: a change breaks the image names customers have written down |
| `address` | One IPv4 address of the platform's MetalLB pool |
| `portalURL` | `https://host[:port]` of the portal's API as the pod reaches it, without a path and without a slash at the end, with `portalCA` when no public CA signed its certificate |
| `passPublicKey` | The public half of the portal's Ed25519 signing key, PEM. The private half never comes here |
| `images.front` | The `proxcloud-sandbox-proxy` image, by digest |
| `tls.acmeEmail` | Contact of the ACME account, with `tls.mode: acme-dns-cloudflare` |
| `storage.proxmoxStorage`, `storage.sizeGiB` | The Proxmox storage of the volume and its size |
| `storage.diskMBps`, `storage.diskIOPS` | The speed limit of the volume ([Volume](#volume)) |

The release runs in the namespace `registry`; another one fails the render. That name, the pod label
`app: proxcloud-registry` and the port 8443 are what a network policy elsewhere may count on.

## Certificate

It has to be publicly trusted: laptops, CI machines and the nodes of every cluster pull here. There is no mode with a CA of
the platform. One of two ways writes the Secret `tls.secretName`, never both:

- `acme-dns-cloudflare` (default): cert-manager gets the certificate over DNS-01 and renews it 30 days before its end. This
  works for a private address too. The platform writes the Cloudflare token into the Secret `registry-acme-cloudflare`, key
  `api-token`; it is never a value.
- `upload`: the platform writes the operator's own certificate, and the operator uploads each renewal.

Until the Secret exists the pod waits. The front takes a renewed certificate without a restart.

**From `acme-dns-cloudflare` to `upload`** the Certificate `registry` and the Issuer `registry-acme` have to be deleted.
Helm does that. The platform's Argo CD never prunes a component with a volume: there both would stay, cert-manager would
write over the uploaded certificate, and the component would not become `Synced`. The platform run deletes the two itself, once
the Application no longer renders them, and writes the uploaded certificate after that.

## Volume

The images are on `registry-data`, a claim of the chart's own storage class `std-registry`, and not on the platform's
object storage: that holds the database backups and the write-ahead log, and customers who fill it would stop the
databases.

- **The class is `std` with a speed limit** (`storage.diskMBps`, `storage.diskIOPS`), because the disks of the control planes
  are on the same Proxmox storage. Neither figure has a default, and none is measured under load yet; the platform run and
  the example have 100 and 1000. A StorageClass is immutable: the two figures and `proxmoxStorage` are fixed once it exists,
  and a sync that changes them fails, so the platform run records what it built with and keeps to it. On a volume that
  exists, the driver changes the two figures through a
  [VolumeAttributesClass](https://github.com/sergelogvinov/proxmox-csi-plugin/blob/v0.23.0/docs/options.md), which this
  chart does not render.
- **`sizeGiB` can grow, not shrink.** The pod's template does not change with it.
- **Neither Helm nor Argo CD deletes the claim.** Deleting it by hand deletes the Proxmox volume with all images.
- **There is no second copy.** One pod, one volume, and the claim admits one pod at a time (`ReadWriteOncePod`). While the
  pod is replaced or its machine is down, pushes and pulls fail; containers that run go on.

## What the clean-up removes

A pass starts 15 minutes after the last one ended.

| What | When | Value |
|---|---|---|
| An unfinished upload, and a layer that no image names | One hour after it was written | `cleanup.uploadDelaySeconds`, 3600 or more |
| An image without a tag | Seven days after its **push**, which can be minutes after it lost its tag | `cleanup.untaggedDelaySeconds`, 604800 or more |

- **A push has to finish within an hour of its first layer.** A client sends the manifest last; when a layer is gone by
  then, the push fails with `MANIFEST_BLOB_UNKNOWN`. A site whose customers have slow lines raises the first value.
- An image that has another tag stays, and so do the images below a multi-platform image that stays.
- Deleting the last tag does not free the space. Deleting the image by its digest does, once its layers are an hour old.
- `cleanup.testDelays: true` allows shorter times, for tests only.
- Zot waits a random time before each repository of a pass, up to 30 seconds by default: with 200 repositories a pass
  would last about 50 minutes. The chart sets one second (`gcMaxSchedulerDelay`, which Zot reads but does not document).

## The pod

- **Zot is a native sidecar**: it starts before the front and stops after it. It listens on 127.0.0.1 only, so no kubelet
  can probe it; the front is ready only while Zot answers.
- Both run as user 65532 with a read-only root and no capability. The front mounts the volume read-only: it counts what a
  project has stored.
- The network policy lets everybody in on 8443 and nothing else, and lets the pod out to DNS and to the portal.
- The two containers ask for 512 MiB together, on a machine of the group `system`, and an autoscaler does not remove that
  machine.
- A changed key, portal CA or clean-up time replaces the pod.

| Setting of the front (`registry-front`) | From |
|---|---|
| `REGISTRY_HOST` | `host` |
| `REGISTRY_PORTAL_URL` | `portalURL` |
| `SSL_CERT_FILE` | `portalCA`, when set |
| `REGISTRY_PUBLIC_KEY_FILE` | `passPublicKey` |
| `REGISTRY_TLS_DIR` | the Secret `tls.secretName` |
| `REGISTRY_UPLOADS_PER_PROJECT` | `uploadsPerProject` |
| `REGISTRY_DATA_DIR`, `REGISTRY_UPSTREAM` | fixed: the volume, and Zot in the same pod |

## Zot

The minimal build of 2.1.24, by digest, without any extension. Older versions do not check for whom a pass was made
([GHSA-273m-fcp3-wv39](https://github.com/project-zot/zot/security/advisories/GHSA-273m-fcp3-wv39)). It takes nothing but
the portal's passes: signed with its key, issued by `proxcloud`, for this host, with an end.

- `dedupe` is off. With it, one project's layer is a link to another's.
- `commit` is on: an upload is on the disk before it is answered. Without it, a machine that loses power can lose images
  that the client was told are stored.
- `compat` takes the Docker manifest format, which `docker push` still sends.

## Before the first tag

A published version is never replaced, and a claim's access mode and a class's parameters never change. So first:

- `images.front` has the digest of a published build. The publish job refuses a chart whose own images have none.
- The ruleset for release tags names `proxcloud-registry-v*`.

Checked by hand on a Proxmox VE 9.3 test site, because the tests below run on Docker only: a claim of `std-registry` binds
and mounts with `ReadWriteOncePod`, which no other chart here uses, the scheduler refuses a second pod, and the speed limit
is on the disk. Not measured yet: whether the two figures keep the control planes fast while many clients push.

## Local checks

From the repository root, with Helm 3, Python 3 and PyYAML:

```sh
helm lint --strict deploy/charts/proxcloud-registry -n registry -f deploy/charts/proxcloud-registry/examples/values-enabled.yaml
python3 -B deploy/charts/proxcloud-registry/tests/test_render.py -v
# With Docker and openssl 3 too, about four minutes:
python3 -B deploy/charts/proxcloud-registry/tests/test_runtime.py -v
```

`test_render.py` also runs the publish step of `helm.yml` on copies of the chart. `test_runtime.py` runs the rendered Zot
with stand-ins for the front and the portal. It pushes and pulls with the Docker client, tries passes that must be refused,
holds Zot's memory against its request after a push of 40 MiB, and holds the table of the clean-up with delays of minutes.
It takes the Docker client it finds. A new installation of Docker 29 pushes through containerd, which asks for its pass with
POST first and words its errors in another way than an older Docker: a change to the token service or to the tests has to
pass with both.
The stand-in for the front lets everything through, so what is refused there is refused by Zot alone.
