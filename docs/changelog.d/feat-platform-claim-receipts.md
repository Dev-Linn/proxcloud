### Added

- The Kubernetes client can now distinguish a confirmed new object store claim from an uncertain creation
  (#944, `internal/cloud/kamajik8s/store_claim.go`). It returns the server-assigned identity, not a disk binding.
  No installation or upgrade uses this operation yet.
