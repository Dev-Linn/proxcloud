### Fixed

- **A store pod restarts when its root credential changes.** RustFS reads the root Secret only at start, so a store
  whose Secret the run rewrote kept its old credential and refused the portal's signed requests with 403 (the internal
  backup bucket never came). The store charts now carry a short sum of the credential as a pod annotation, so a new
  credential rolls the pod; the credentials are generated before stage 9 renders its Applications, so a fresh install
  starts with the right sum. Found on a lab install of the v0.16.0-rc.1 candidate.
