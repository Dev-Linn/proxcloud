### Fixed

- **The experimental build of MIT Kerberos takes a new signature of the same archive** (#1342). MIT signed krb5 1.22.3 again
  on 2026-12-10, and the build pinned the bytes of the signature. The archive and the signing key stay pinned. Nothing that
  ProxCloud ships uses this build.
