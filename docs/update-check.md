# The update check

Once a day a ProxCloud portal asks the project for the newest version. Two things come of it:

- the operator console shows one quiet line when a newer version exists. Nothing is ever downloaded or installed;
- the project learns how many installations run and how that number grows. Counting is all it is for. The project keeps the
  requests under a hash of a random id, and [a copy goes to PostHog](#what-the-receiver-does-with-it), an analytics service.

It is **on by default**, and the first request leaves when the portal first starts. It is easy to [turn off](#turn-it-off),
also [before the first start](#before-the-first-start): then there is no request at all. Customers see nothing of it.

## What is sent

One `GET` request, to `https://updates.mutex.solutions/v1/proxcloud/check`:

| Field | Example | What it is |
|---|---|---|
| `method` (query) | `helm` | How the portal was installed: `compose`, `helm` or `unknown` |
| `X-Client-Session` | `3f2b8c1e-9d47-4a6b-8e21-5c0d7f9a1b34` | The installation id: a random UUID, made once and kept in the portal's database. It is not derived from anything of the site |
| `X-Client-Version` | `0.17.0` | The version of the portal |
| `X-Request-Time` | `1798000000` | The time of the request, in Unix seconds |
| `X-Request-Id` | 64 hex characters | A random number, new in every request |
| `X-Request-Token` | 64 hex characters | A signature over the id, the time and the random number (HMAC-SHA256, with the key of the release) |
| `User-Agent`, `Accept` | `ProxCloud`, `application/json` | Constants |

HTTP itself adds `Host` (the receiver's name) and, on HTTP/1.1, `Connection: close`. There is no body and no cookie, and a
redirect is not followed. A test compares the whole request with this list (`test/integration/update_check_test.go`).

**Never sent:** your domain, host names or IP addresses; e-mail addresses; names of users, organizations, projects,
servers, pools or clusters; URLs; how many of anything you have; what anybody does in the portal.

The operator console shows the exact request of your portal, id included: **System → Platform → Update check**.

## When

- **At the first start**, so before anybody has signed in. From then on the operator console shows a notice with the last
  check and what came of it, the request as it would leave now and a "Turn off" button. The Compose script and the installer
  say it before they start a new installation. For no request at all, turn it off
  [before the first start](#before-the-first-start).
- **A site that updates** from a version before `v0.17.1` asks at the first start of the new version. One that has asked
  before, or that `v0.17.1` made wait for its first 24 hours, keeps its hour. One that is turned off stays off.
- Then **once every 24 hours**, plus up to 30 minutes at random and up to 10 minutes until a replica looks. It is one
  request per installation, whatever the number of API replicas.
- A request ends after 10 seconds at the latest. When it fails there is no retry before the next day, not for the first one
  either, and the API writes one log line, not one a day.
- It never delays the start of the API or a request of a user. Only the switch in the console waits for it, see
  [below](#changing-it-later).

## The installation id

The id is in the portal's database and nowhere else. A restart, a container that is replaced, a pod that moves to another
node, more or fewer replicas and an upgrade to another image all keep it, and all of them together send one request a day.
Only a new database makes a new id. A test holds this (`TestUpdateCheckIDOutlivesProcessesAndReleases`).

- Turning the check off and on again keeps the id, because a new one would count your installation twice.
- For a new id, delete the row and restart the API, which asks at once with the new id:

  ```sql
  DELETE FROM "updateCheck";
  ```

- A site that is off from its first start has no id.
- A copy of the database has the same id as the original, and the two count as one.

## Turn it off

Any one of these is enough:

| Where | How |
|---|---|
| Operator console | **System → Platform → Update check**, or "Turn off" in the notice |
| Docker Compose | `UPDATE_CHECK=off` in `.env`, then `docker compose up -d api` in the directory of that file |
| Helm | `updateCheck: "off"` under `api:` in the values file ([example](#before-the-first-start)), or `--set-string api.updateCheck=off` |
| Installer | `update_check: "off"` in the site's configuration |
| Environment of the API | `PROXCLOUD_UPDATE_CHECK=off` |
| Environment of the API | `DO_NOT_TRACK=1` (Compose: in `.env`, then the same command; Helm: `api.extraEnv`). It wins over every other setting |

### Before the first start

The switch in the console is there only after the first start, and the first request leaves with that start. To send none,
set one of these first, for a new installation and for a site that updates from a version before `v0.17.1`:

- **Compose**: `echo UPDATE_CHECK=off >> .env` in `deploy/compose`, then `./proxcloud-up.sh` or `./proxcloud-up.sh upgrade`.
  `DO_NOT_TRACK=1` in the shell that runs the script does the same: the script writes it to `.env`.
- **Helm**: `--set-string api.updateCheck=off` with every install and upgrade, or once in your values file:

  ```yaml
  api:
    updateCheck: "off"
  ```

- **Installer**: `update_check: "off"` under `proxcloud:` in the site's `group_vars`, then `make install` or `make upgrade`.

### Changing it later

With Compose, `docker compose restart api` is not enough: it starts the old container again, with the old setting. The
console shows what is in force.

A value of `PROXCLOUD_UPDATE_CHECK` that the API does not know also means off. When the environment turns the check off,
the console cannot turn it on. The switch in the console holds for all replicas at once: when a request is already on its way,
the switch waits for its end, about 10 seconds at most, and once it shows off no request leaves any more.

**Log mode.** `PROXCLOUD_UPDATE_CHECK=log` (`UPDATE_CHECK=log`, `--set-string api.updateCheck=log`) writes the request to the API's
log when the API starts, and sends nothing. It is set in the same places and takes effect in the same way.

## Builds that never ask

The request is signed with a key that only the published images of a release (`v*` tags) hold. A build of your own, a
fork and a development image have no key and send nothing. That includes the images the installer builds
(`images.build`, the default), which show the version of the release when the checkout is at its tag. The published images of
`v0.17.0` had no key either and sent nothing: the first that ask are those of `v0.17.1`.

`proxcloud-api update-check` prints the version, whether the build has a key (never the key) and an example of the request
it would send. It needs no database and no network.

## What the signature is worth

It makes false installations expensive, not impossible, so the count is an estimate:

- Every release has a key of its own, derived from a master key and the version. The master key is in no image.
- The build stores the key masked with random bytes and spread over the binary, so that a search of the image does not find
  it. The portal puts it together when it signs a request. The portal has to be able to do that, so somebody who takes the
  program apart can do it too. That key works for that one version, and the receiver can switch it off.
- The receiver counts a new id only when it comes back on another day, takes a limited number of new ids an hour, and keeps
  a sudden jump of new ids of one version out of the count until a person has looked at it.

### How the request is signed

```
key             = HMAC-SHA256(master key, X-Client-Version)                                 32 bytes, one key per version
X-Request-Token = HMAC-SHA256(key, X-Client-Session ":" X-Request-Time ":" X-Request-Id)     in hexadecimal
```

So the signature covers the id, the time and the random number, and through the key the version. The install method is
not signed. This signs the example of the table above by hand, with a master key made up for the tests:

```sh
master=00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff version=0.17.0
id=3f2b8c1e-9d47-4a6b-8e21-5c0d7f9a1b34 time=1798000000
random=abcd1234abcd1234abcd1234abcd1234abcd1234abcd1234abcd1234abcd1234
key=$(printf %s "$version" | openssl dgst -sha256 -hmac "$master" | sed 's/.* //')
printf %s "$id:$time:$random" | openssl dgst -sha256 -mac HMAC -macopt "hexkey:$key" | sed 's/.* //'
# 2a46ef64adefc1921f07ff010bb1f6b1d17176112a4b7b26b7fca5dbec7f4901
```

[`internal/updatecheck/testdata/request.json`](../internal/updatecheck/testdata/request.json) holds whole requests with
their keys and signatures; the tests of the portal use it.

## What the receiver does with it

The receiver is a service that the project runs on servers of its own, with one small database. **Its code is not public.**
This page is the project's promise of what it does. What leaves your portal you can check yourself: the code that sends the
request is in this repository, and there are [three ways to look at the request](#look-at-the-request-yourself).

For each request the receiver checks the form of the fields, the time and the signature, notes the installation in the rows
below, and answers with the newest version. This is all it keeps about installations:

| Kept by the receiver | Content | For how long |
|---|---|---|
| One row per installation | A hash of the id (with a secret of the receiver), first and last time seen, first and current version | Until 90 days after the last request |
| One row per installation and day (at most one in 20 hours) | The same hash, the time, the app (`proxcloud`), the channel (`stable`), the version, the version before if it changed, the install method, whether it was the first request, and whether the version was the newest | 90 days |
| One row per day | How many installations were active and how many were new | For good |
| One row per jump | The day, the version and how many new ids it had | For good |
| One row per hour | How many new ids came | A day or two |

- **A copy goes to PostHog**, an analytics service, in its cloud in the US. The project reads its statistics there. The copy
  is the row per installation and day, sent once the installation was seen on a second day. It goes under the hash, which is
  a pseudonymous id: PostHog can tell that two requests come from one installation, not which one. The receiver never sends
  the id itself or an address, asks PostHog to look up no location, and asks for no profile of a person.
- **The copy at PostHog is kept as long as the project's plan there keeps events** (one year on the free plan), not for
  the 90 days above.
- **Shared.** The service also serves other apps of the project. Each app has its own key, and its rows are kept apart.
- **No address.** The receiver's code does not read, store or log the address a request comes from, or a location,
  and it writes no log line per request. Cloudflare, which carries the traffic, sees the connecting address, as it does
  for every site it serves.
- **Backup.** The database is copied to private storage of the project at Cloudflare (R2). A deleted row can be in that copy
  for about 8 days more.
- Only the project can read the numbers. The receiver has no public page with them.

## Look at the request yourself

- **Operator console**: **System → Platform → Update check** shows the request of your portal, id included.
- **Log mode**: `PROXCLOUD_UPDATE_CHECK=log` writes the same to the API's log and sends nothing ([above](#turn-it-off)).
- **Without a portal**: `proxcloud-api update-check` prints an example ([above](#builds-that-never-ask)).

All three print what the sender itself uses (`headers` in `internal/updatecheck/updatecheck.go`).

## What the portal does with the answer

A 200 has a JSON body, `{"version":"0.17.0","url":"https://..."}`, and may have a text `notes`, which the portal ignores. A
204 has no body: no version is published yet.

The answer is treated as text from a stranger: at most 4 KB, a plain `X.Y.Z` version, and exactly the address of that
version under `https://github.com/mutex-solutions/proxcloud/releases/`. Anything else is dropped. The portal keeps the
version number only.

## When it does not get through

**System → Platform → Update check** shows the last check and its result.

- **No result**: the check is under way, or the API stopped, or somebody turned the check off, before there was one.
- **Not reached**: the API has no way to the internet. That is fine; nothing depends on the check. An API behind a proxy
  uses `HTTPS_PROXY` and `NO_PROXY` of its environment. Other outbound calls of the API read the same two variables, so
  list your Proxmox, Keycloak and services addresses in `NO_PROXY`.
- **HTTP 401**: the clock of the API is more than an hour off.
- **HTTP 409**: the clock of the API went back to before its last request, or another portal runs on a copy of this database.
