## 2026-12-23: charts whose planned stops are shorter (no new element)

**What changed**
- `proxmox-kamaji-cluster` 0.2.0: every hosted API server runs with `--shutdown-delay-duration=10s`, in one
  `apiServer.extraArgs` list with the sign-in arguments, because the control plane provider replaces the list on the
  TenantControlPlane and Kamaji adds it to its own flags. Several replicas get a soft spread over the machines and a
  PodDisruptionBudget (`maxUnavailable: 1`) on the pods Kamaji labels with the control plane's name.
- `database-cluster` 0.6.2: `primaryUpdateMethod: switchover` for several CloudNativePG instances,
  `scheduling.antiAffinity`, and a global grant for MariaDB's `app` without `READ ONLY ADMIN`. With several MariaDB
  instances the proxies are synced after that grant, and a last sync wave (an empty ConfigMap) makes ArgoCD wait for them:
  the portal reads from the successful sync that no connection keeps the old right.
- `proxcloud-services-gateway` 0.3.3: a `preStop` sleep of 5 s and a grace period of 300 s for the HAProxy pods.
- `proxcloud-sandbox` 0.2.7: a newer `sandbox-proxy` image. The publish job of that chart refuses an image without a digest.
- The platform BOM names the four versions as `pending` until their tags publish them.

**Why:** a platform upgrade replaces these pods, and each replacement refused requests, cut transfers or, on a replicated
MariaDB, lost writes that a client had been told were stored (#1179).

**Diagrams updated:** none; no container, call or credential changed.
