### Security

- **The Kubernetes node image review accepts the cloud-init security update** (#982,
  `images/vm_export/baselines/ubuntu-2604-k8s.json`): `cloud-init` `26.2-0ubuntu1~26.04.3` (was `~26.04.2`), the
  resolute-security update of 2026-12-10 for CVE-2026-122155 (the `ds` key of `/run/cloud-init/instance-data.json`
  is redacted for non-root users). The export of the 1.35.12 node template refused only this package.
