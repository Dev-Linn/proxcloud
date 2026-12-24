### Changed

- **The guides no longer name the ProxCloud chart version that a release pins as a fixed number** (#1249). Several were
  out of date, one of them in the operator console's guide to Kubernetes clusters. Where the version matters, they point
  to `deploy/platform/platform-bom.yaml`, which a running portal also serves at `GET /api/v1/admin/platform/bom`.
  Versions from which something works ("from chart 0.5.2") and the pins of a named release stay.

### Fixed

- **The API log names each block volume of a deleted cluster before it is deleted** (#1268,
  `internal/cloud/csigw/cluster.go`): `csi gateway: deleting a disk of a deleted cluster`, with `cluster`, `project`
  and `volume`. Until now nothing in the log said which disks a release had removed ([more](docs/managed-k8s.md)).
