### Added

- **OS templates: Ubuntu 24.04 and 26.04 with a desktop** (`images/build.py`,
  `images/packer/scripts/desktop-ubuntu.sh`, `.github/workflows/vm-templates.yml`). Two catalog slugs,
  `ubuntu-2404-desktop` and `ubuntu-2604-desktop`, built from the same Ubuntu cloud image and checksum as the server
  slug of the release, on a 20 GiB disk, and only when chosen by name. The build installs `ubuntu-desktop-minimal`
  with its recommends (GNOME, GDM) and boots to the greeter, with no snap: Firefox is Mozilla's deb from
  `packages.mozilla.org` (key checked by its documented fingerprint, pinned over Ubuntu's snap-backed `firefox`), and the
  build stops if any snap is installed or snapd registers a device. On 24.04 the display driver of a
  server's `vga: std` is in `linux-modules-extra`, which the cloud image's kernel lacks, so the build adds
  `linux-generic` and the running kernel's extra modules. The build stops on any swap unit, as the export refuses
  active swap. The login user is `ubuntu`; create the server with a password to pass the greeter. Neither slug has
  been built yet ([docs/template-os-baseline.md](docs/template-os-baseline.md)).
- **VM image export: the two Ubuntu desktops, and desktop checks at the cold boot**
  (`.github/workflows/vm-artifact-export.yml`, `images/vm_export/`, `internal/templateupdates`). The export offers
  both slugs. Once published to `ghcr.io/mutex-solutions/proxcloud-vm-ubuntu-2404-desktop` and
  `proxcloud-vm-ubuntu-2604-desktop`, the images can appear in Template updates. The import smoke test expects the Ubuntu
  release. A desktop has no Kubernetes line: the artifact contract and the tag parser refuse that variant for it. The
  cold boot of every desktop slug (also `debian-13-desktop` and `cachyos-desktop`) now also requires
  `graphical.target` as the default and active and `display-manager.service` active on both clones.
