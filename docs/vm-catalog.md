# VM catalog

The VM catalog tells a portal which VM image packages exist and which of their published images it may offer, so a new image of a family the portal already supports needs no portal release. It is data only: no script, command, cloud-init, URL to fetch or hardware string. What a template is (slug grammar, os-release check, default user, hardware shape, smoke test) stays code in the portal, per family.

This page covers the producer side: the package, the document, the workflow that builds and signs it, and how to check it by hand. The portal's reader (verification, serial rules, approval) ships in a later release and is described in [template updates](template-updates.md) when it lands.

## Where it is

| Item | Value |
|---|---|
| Package | `ghcr.io/mutex-solutions/proxcloud-vm-catalog` (its own package: portals that do not read a catalog never list it) |
| Catalog artifact | OCI image manifest (image-spec v1.0 style), artifact type `application/vnd.proxcloud.vm-catalog.v1+json`, one layer titled `catalog.json` of media type `application/vnd.proxcloud.vm-catalog.catalog.v1+json`, at most 256 KiB |
| Immutable tag | `v1-<serial>`, serial = 14-digit UTC time of the run; never replaced |
| Bundle copy | `v1-<serial>-bundle`: one layer `bundle.json`, media type `application/vnd.dev.sigstore.bundle.v0.3+json`, the Sigstore bundle of the catalog's attestation. A plain tag, so `oras copy` carries it to a mirror |
| Moving pointer | `v1`, moved last, after the catalog is signed and verified |
| Signature | a GitHub build-provenance attestation (SLSA provenance v1, Sigstore keyless) for the **catalog manifest digest**, signed by `vm-catalog.yml` on `refs/heads/main` |

GHCR tags are mutable by any package writer: **no trust rests on a tag**. The pointer only says where to look; the signature decides.

## The document

```json
{
  "schema": 1,
  "serial": "20261211093000",
  "generated_at": "2026-12-11T09:30:00Z",
  "source": {"repository": "mutex-solutions/proxcloud", "commit": "<40 hex>", "run_ref": "https://github.com/mutex-solutions/proxcloud/actions/runs/<id>"},
  "entries": [
    {
      "package": "proxcloud-vm-cachyos", "slug": "cachyos", "family": "cachyos", "variant": "server",
      "display_name": "CachyOS",
      "os_release": {"id": "cachyos", "version_id": null, "build_id": "rolling"}, "rolling": true,
      "default_user": "cachyos", "min_resources": {"vcpu": 2, "memory_mib": 2048, "disk_gib": 5},
      "stability": "preview", "min_portal": "0.15.2", "deprecated": null,
      "images": [
        {"tag": "cachyos-os-20261210215350-6109cdead277", "digest": "sha256:<64 hex>", "build_version": "20261210215350",
         "manifest_sha256": "<64 hex>", "disk_sha256": "<64 hex>", "disk_bytes": 512229376,
         "virtual_size_bytes": 5368709120, "source_commit": "<40 hex>", "run_ref": "https://github.com/mutex-solutions/proxcloud/actions/runs/<id>"}
      ]
    }
  ],
  "withdrawn": [
    {"package": "proxcloud-vm-ubuntu-2604", "digest": "sha256:<64 hex>", "since": "2026-11-16", "reason": "...", "advisory": "https://github.com/mutex-solutions/proxcloud/..."}
  ]
}
```

The schema is closed: an unknown or missing field anywhere refuses the whole document, and a new field means schema 2, published under `v2` beside `v1`. The rules that `images/vm_catalog.py` applies (the portal's parser applies the same):

| Field | Rule |
|---|---|
| `serial`, `generated_at` | 14 digits that are a real UTC time; `generated_at` is the same time in RFC 3339 |
| `source` | this repository, the commit and the run of the `vm-catalog.yml` run that signed it |
| `entries` | 1 to 64, sorted by `package`, unique |
| `package` | `proxcloud-vm-<slug>`, or `proxcloud-vm-<slug>-k8s` for `variant: kubernetes` |
| `family`, `slug` | the slug matches the family's pattern (table below) |
| `variant` | `server`, `desktop` (exactly when the slug ends in `-desktop`) or `kubernetes` (only where the family allows it) |
| `display_name` | 1 to 48 characters of `A-Z a-z 0-9 space . ( ) + -`; plain text. It is not part of the approval hash, so the portal always shows `package` and `family` beside it |
| `os_release`, `rolling`, `default_user` | exactly what the family derives from the slug |
| `min_resources` | `vcpu` 1..8, `memory_mib` 512..16384, `disk_gib` 1..100 and not above any listed image's virtual size |
| `stability` | `stable` or `preview` (runtime acceptance owed, see [template OS baseline](template-os-baseline.md)) |
| `min_portal` | a core version `X.Y.Z` only, no pre-release |
| `deprecated` | `null` or `{since, reason, replacement}`; shown, not enforced |
| `images` | per update line (the OS line, or each Kubernetes version) the newest 5 published images, newest first; each one's tag is the one the artifact contract derives from its `manifest.json` |
| `withdrawn` | 0 to 512, unique digests; `advisory` only links into this repository |

| Family | Slug pattern | os-release | Default user | Kubernetes line |
|---|---|---|---|---|
| `ubuntu` | `ubuntu-YYMM` with MM `04` or `10`, optional `-desktop` | `ID=ubuntu`, `VERSION_ID=YY.MM` | `ubuntu` | yes (server slug only) |
| `debian` | `debian-N`, optional `-desktop` | `ID=debian`, `VERSION_ID=N` | `debian` | no |
| `cachyos` | `cachyos`, optional `-desktop` | `ID=cachyos`, no `VERSION_ID`, `BUILD_ID=rolling` | `cachyos` | no |

A new member of a known family (`ubuntu-2804`, `debian-14`, `ubuntu-2404-desktop`) is a catalog change; a new family is a portal release. The approval hash a portal keeps per entry covers `package`, `slug`, `family`, `variant`, `os_release`, `default_user`, `rolling` and `min_resources`; `python3 images/vm_catalog.py trust-hash` prints it for each entry of `entries.json`.

## Sources in this repository

- [`images/vm_catalog/entries.json`](../images/vm_catalog/entries.json): one object per package, everything but `images`. Every slug must be an OS the export can produce (`vm_sanitize.OS`), with that OS's cloud-init user.
- [`images/vm_catalog/withdrawn.json`](../images/vm_catalog/withdrawn.json): digests that must not be offered any more. It lists the ten Ubuntu 26.04 digests of the [stale orphan-file inode known issue](public-vm-sanitization.md#known-issue-stale-orphan-file-inode-in-ubuntu-2604-images-published-before-the-fix). A withdrawal is never a deletion of the package version (that would break BOM pins and evidence).
- [`images/vm_catalog.py`](../images/vm_catalog.py): validates both files and builds the catalog (stdlib only).

To add a package: export its first image with `vm-artifact-export.yml`, add its entry (`stability: preview` until its canary in the [template OS baseline](template-os-baseline.md) passes), merge, and dispatch `vm-catalog.yml` (or wait for its schedule). The export workflow already dispatches it after every successful publication.

## How it is produced

[`vm-catalog.yml`](../.github/workflows/vm-catalog.yml) is a separate workflow file on purpose. A Sigstore certificate names the workflow file, not the job, and the `attest` job of `vm-artifact-export.yml` signs an evidence digest that the self-hosted export job reports. So the catalog has its own file, every job of which runs on a GitHub-hosted runner, and portals trust that file only: any attestation by `vm-artifact-export.yml` is refused as a catalog.

- **Triggers:** `workflow_dispatch` with no inputs, a schedule every six hours (`17 */6 * * *`), and the hosted `catalog-refresh` job at the end of `vm-artifact-export.yml`, which only runs `gh workflow run vm-catalog.yml --ref main` after `verify` succeeded. It passes nothing: no checkout, no job output, no input.
- **No input in any form:** no `inputs`, `workflow_call`, `workflow_run`, `download-artifact`, `github.event` expression, environment or secret but the job token. Its inputs are the repository at the run's commit and registry reads it verifies itself. `images/tests/test_vm_catalog_workflow.py` and `.github/scripts/tests/test_ci_outside.py` hold the file to this.
- **Fresh-run guard:** the first step, before the checkout, refuses a run attempt other than 1 and a commit that is no longer the head of `main` (`git ls-remote`). The same check (`vm_catalog.py guard`) runs again right before the signature. A GitHub re-run would sign the old commit with a new serial: **a failed run is dispatched again, never re-run.**
- **Rebuild from scratch** (`vm_catalog.py build`): for each entry it lists the package's tags (anonymous read), takes the newest 5 contract tags per update line that are not withdrawn, and for each digest checks the image's own attestation (exact check below, signer `vm-artifact-export.yml`, subject `ghcr.io/mutex-solutions/<package>` and that digest: the subject name rules out the export workflow's evidence attestations), then `manifest.json` against the artifact contract (`vm_artifact.validate`), the disk layer digest, `SHA256SUMS`, and the tag against the tag the contract derives. An image that fails is left out and named in the job summary. The previous catalog is never an input to the content.
- **Previous catalog:** the current `v1` is read and its attestation checked with the `vm-catalog.yml` identity. If it verifies, its `source.commit` must be an ancestor of (or equal to) this run's commit, else the run refuses (this tree is older than what is published); if its entries and withdrawals equal the rebuilt ones, the run stops green without a new serial; and the new serial must be above it. A `v1` that does not verify is ignored for these checks and reported.
- **Reproducible manifest:** the pinned ORAS 1.3.0 push sets `org.opencontainers.image.created` to `generated_at`, not the push time. The producer checks the tag serial against the document and compares the exported manifest byte for byte with the encoding an offline reader can reconstruct from `catalog.json`. A mismatch stops the job before signing. Keep the original file bytes, including the final newline: the bundle attests the manifest digest, not just the JSON content.
- **Publish:** `oras push` to `v1-<serial>` (an existing tag is refused), digest taken from the manifest that push sent; guard again; `actions/attest-build-provenance` with `push-to-registry`; the exact check on that attestation and on the bundle file; push of the bundle as `v1-<serial>-bundle`; **last**, `v1` moved to the digest; an anonymous read of `v1` and the summary with the verify command.

**Exact attestation check** (`vm_catalog.py attested`). `gh attestation verify --signer-workflow` builds an unescaped prefix regular expression, so it is never used. The check is `gh attestation verify --repo mutex-solutions/proxcloud --cert-oidc-issuer https://token.actions.githubusercontent.com --cert-identity <exact SAN> --source-ref refs/heads/main --deny-self-hosted-runners --format json`, and then, over the JSON, one result whose certificate SAN, Build Signer URI and Build Config URI all equal that identity, whose repository and owner ids are this repository's (`1429848902`, `341487370`), runner hosted, trigger `workflow_dispatch` (images) or `workflow_dispatch`/`schedule` (catalog, also first run attempt only), and whose statement has exactly one subject with the expected name and digest.

## Check it by hand

```sh
digest="$(oras resolve ghcr.io/mutex-solutions/proxcloud-vm-catalog:v1)"
gh attestation verify "oci://ghcr.io/mutex-solutions/proxcloud-vm-catalog@$digest" --repo mutex-solutions/proxcloud \
  --cert-oidc-issuer https://token.actions.githubusercontent.com \
  --cert-identity https://github.com/mutex-solutions/proxcloud/.github/workflows/vm-catalog.yml@refs/heads/main \
  --source-ref refs/heads/main --deny-self-hosted-runners
oras pull --output catalog "ghcr.io/mutex-solutions/proxcloud-vm-catalog@$digest"
```

Never `--signer-workflow` alone. Then check that `source.commit` and `source.run_ref` of `catalog/catalog.json` are the commit and run of the attestation you just verified. Offline, pass the bundle: `oras pull` the tag `v1-<serial>-bundle` and add `--bundle bundle.json` to the command.

`python3 images/vm_catalog.py floor` (with `GH_TOKEN` set) prints the serial of the verified current `v1`: the value a portal release compiles in as its floor.

## What a tag does not tell you

- **Orphan unsigned `v1-<serial>` tags carry no trust.** A run that stops after its push and before its signature (the second guard found `main` moved, or the attestation step failed) leaves a `v1-<serial>` tag with no attestation. It is inert: `v1` was not moved, and no portal accepts a catalog without its attestation. Nobody needs to delete it; the next run publishes a higher serial.
- Deleting or replacing a `v1-<serial>-bundle` tag, or pointing `v1` at something else, is denial of service only: the attestation stays in GitHub's attestation store, and a portal that cannot verify keeps the catalog it has.
- An image attestation proves only that the hosted `attest` job of a `vm-artifact-export.yml` run on `main` pushed that digest under that package name. The bytes come from the self-hosted lab runner; the catalog builder is the only place image attestations are checked, and a site still runs the contract verification, the smoke test and the Publish click on every image.

## Root of trust

Anyone who can land a change on `main` can change `vm-catalog.yml`, `vm_catalog.py`, `entries.json` or `withdrawn.json` and get a validly signed catalog, the same as for `vm-artifact-export.yml` and the images. The owner decided (2026-12-11) to require a pull request with an approving review by a code owner for these paths; until that ruleset is applied, the root of trust is every account that can push to `main`, and the second pair of eyes is the operator's approval, the smoke test and the Publish click on each site.

## Owner actions (once, outside the repository)

1. After the first run: make the package `proxcloud-vm-catalog` **public** (a new package is private; until then the run's last anonymous read of `v1` fails), and in its settings give **Actions** write access to this repository only ([trust model item 5](vm-artifact-publishing.md#trust-model)).
2. Dispatch `vm-catalog.yml` once more: it finds the catalog unchanged and stops green, or publishes a newer one.
