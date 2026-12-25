### Security

- **The VM export tool image builds without a fixable HIGH finding again** (`images/vm_export/tools/Containerfile` and
  `packages.lock`; no product code). The `check` job of `vm-export-tools.yml` failed at the scan gate on every pull
  request that touched the workflow or the recipe, with 21 findings, and so would the next publication of the image.
  - The Debian 12 base digest moves to the current `debian:bookworm-slim` (still 12.15), and the snapshot from
    `20261204T182445Z` to `20261224T154318Z`: util-linux 2.38.1-5+deb12u4 (CVE-2026-53613), glibc 2.36-9+deb12u15
    (CVE-2026-136270), `libexpat1` 2.5.0-1+deb12u6 (CVE-2026-113351, CVE-2026-115506, CVE-2026-117610, CVE-2026-118370,
    CVE-2026-137992), `login` and `passwd` 1:4.13.1+dfsg1-0+deb12u1 (CVE-2026-150246), and the appliance
    kernel 6.1.195-1 (`linux-image-6.1.0-59-amd64`). No other package of the 344 changes.
  - **The export keeps its image until a second change.** `images/vm_export/capsule.py` still pins the tool image of
    November; the push run on `main` publishes the new one under a tag of its own, and a reviewed change pins it. A site
    never runs this image: only the VM image export of this repository does.
