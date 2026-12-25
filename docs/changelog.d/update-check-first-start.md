### Upgrade notes

- **The daily update check now asks at the first start, not 24 hours after it** (#1335). A site that comes from a version
  before `v0.17.1` asks when this version first starts, before anybody can use the switch in the operator console. To send
  no request at all, turn it off **before** the upgrade: `UPDATE_CHECK=off` in the `.env` of a Compose install,
  `--set-string api.updateCheck=off` (or `updateCheck: "off"` under `api:` in the values file) with Helm, or
  `update_check: "off"` for the installer. A site on `v0.17.1` keeps the hour of its next request, also when it still waits
  for its first one, and a site that is turned off stays off. What is sent has not changed
  ([docs/update-check.md](docs/update-check.md)).

### Changed

- **A new installation asks for the newest version when it first starts, then once a day** (#1335,
  `internal/updatecheck/updatecheck.go`). It is one request, whatever the number of API replicas, and the start of the API does
  not wait for it, nor for its table. A first request that fails is tried again on the next day, as before. The notice in the
  operator console now says when the last check was and what came of it, and keeps the exact request and the "Turn off"
  button. `proxcloud-up.sh` and the installer say what the check does, and how to turn it off, before they start a new
  installation from published images. A deployment that turns the check on for the first time, or whose row was deleted for a
  new id, also asks at its next start. One that has asked before keeps its hour.
- **The switch of the update check in the operator console holds at once in every API replica** (#1335). It waits for a request
  that is already on its way, about 10 seconds at most: once it shows off, none leaves.
- **`DO_NOT_TRACK=1` in the shell that runs `proxcloud-up.sh` is written to `.env`** (#1335), so it also holds for a later run
  whose shell does not have it. An empty `DO_NOT_TRACK=` line in `.env` no longer hides it.
