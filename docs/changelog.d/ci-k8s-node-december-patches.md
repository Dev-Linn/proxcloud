### Changed

- **VM image export: the three December Kubernetes node versions** (#968,
  `.github/workflows/vm-artifact-export.yml`, `images/vm_sanitize.py`, `images/vm_publish_stage.py`,
  `images/k8s_copy_policy.py`, [docs/vm-artifact-publishing.md](docs/vm-artifact-publishing.md)). The export workflow's
  `kubernetes_version` choice and the three allowlists that must stay equal (the copy policy's, the sanitizer's and the
  publisher's) offer 1.35.12, 1.36.8 and 1.37.4 beside the six they had, the patches upstream released on 2026-12-09,
  so a node template built with `k8s-node-templates.yml` at one of them can be exported, published and verified like
  the older ones. The image builder takes any `major.minor.patch` version, so no builder change is needed. None of the
  three has been exported yet: each export still needs its own template built first
  ([docs/public-vm-sanitization.md](docs/public-vm-sanitization.md)).
