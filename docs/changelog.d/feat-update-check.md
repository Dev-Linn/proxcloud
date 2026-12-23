### Upgrade notes

- **The portal asks for the newest version once a day, and the request lets the project count installations. It is on by
  default** ([docs/update-check.md](docs/update-check.md)). The first request leaves 24 hours after the first start of
  this version at the earliest, on new and upgraded installations alike; until then the operator console shows a notice
  with the exact request and a "Turn off" button.
  - **What is sent**, to `https://updates.mutex.solutions/v1/proxcloud/check`: a random installation id
    (`X-Client-Session`), the version (`X-Client-Version`), the install method (`compose`, `helm` or `unknown`), and the
    time, a random number and a signature (`X-Request-Time`, `X-Request-Id`, `X-Request-Token`). No domain, host name,
    address, e-mail, name of a resource or number of anything.
  - **What is kept:** a hash of the id, first and last time seen and the versions, until 90 days after the last request; one
    row per installation and day, with the version and the method, for 90 days; daily totals for good. The receiver does
    not read or store an IP address. It also serves other apps of the project; each has its own key, and its rows are kept
    apart.
  - **A copy goes to PostHog**, an analytics service, in its cloud in the US: the row per installation and day, under the
    hash and never under the id. It stays there as long as the project's plan at PostHog keeps events (one year on the
    free plan), not for 90 days.
  - **To turn it off:** the switch in System → Platform; `UPDATE_CHECK=off` in the `.env` of a Compose install, then
    `docker compose up -d api` (a `restart` keeps the old setting);
    `api.updateCheck: "off"` in the Helm chart; `update_check: "off"` for the installer; or `DO_NOT_TRACK=1` in the API's
    environment. Off means no request at all. `log` instead of `off` prints the request and sends nothing.
  - Only the published images of a release have a signing key. Forks, local builds, `dev` images and the images the
    installer builds (`images.build`, the default) have none and send nothing.
  - The id stays the same across restarts, moved or replaced containers and upgrades. Only a new database makes a new one.

### Added

- **The operator console says when a newer version exists** (`internal/updatecheck`): one line at the foot of the sidebar
  with a link to the release on GitHub. Nothing is downloaded or installed, and customers do not see it.
- **`GET` and `PUT /api/v1/admin/update-check`**: the state, the exact request and the switch
  (`admin:platform_config:read` and `:update`). `proxcloud-api update-check` prints what a build would send.
- **The service that answers is a separate project, and its code is not public.** [docs/update-check.md](docs/update-check.md)
  says what it gets, what it does with that and what it keeps, how the request is signed, and how to look at the request of
  your own portal.
