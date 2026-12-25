### Security

- **No CI secret is a repository secret any more** (`.github/workflows/`): every workflow of every branch pushed to the
  repository could read those. The Proxmox build settings are in the environment `pve-build-1`, which only `main` may
  use, and the image export keeps its own in `vm-artifact-export`, for `main` only as well. The master key of the
  update check is in the environment `release`, which only a tag `v*` may use, and only the API's image build of a tag
  names it. A template build without a build target now names `pve-build-1`, and a secret that a named target lacks is
  no longer taken from the first cluster. A test refuses a workflow that reads a secret in a job without an
  environment. The environments do not replace two settings of the owner: who may create a tag `v*`, and which
  workflows may use the self-hosted runners ([docs/ci-release.md](docs/ci-release.md#permissions-and-secrets)).
