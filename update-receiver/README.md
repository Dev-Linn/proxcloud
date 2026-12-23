# The shared update service

The server side of ProxCloud's [update check](../docs/update-check.md): a Cloudflare Worker with a D1 database. Once a
day a portal asks it for the newest version, and it counts that the installation is alive. That is all it does.

It can serve several apps of the project. The name of the app is in the path, each app has a master key of its own, and
every row carries its app. It answers `/v1/*` of `updates.mutex.solutions`; the other paths of that host belong to another
service.

| Path | Method | What |
|---|---|---|
| `/v1/<app>/check` | GET | Signed. The newest version, and the installation is counted |
| `/v1/<app>/latest` | GET | The same answer. No key, never counted, may be cached for 5 minutes |
| `/v1/<app>/release` | PUT | The CI of an app publishes a version ([how](#publish-a-version-from-an-apps-own-ci)) |
| `/v1/stats` | GET | The numbers of all apps, with the project's token |
| `/v1/healthz` | GET | 200, or 503 when the releases of an app on GitHub were not read for a day |

The version of an app comes from one of two places, never both: the Worker reads the app's GitHub releases every hour, as
for ProxCloud, or the app's own CI publishes it.

| File | What it is |
|---|---|
| `worker.mjs` | The whole Worker, no package |
| `schema.sql` | The six tables, and `counted`, the view that says what counts as an installation |
| `wrangler.toml` | Settings for a run on your machine |
| `worker.test.mjs` | `node --test update-receiver/worker.test.mjs` (Node 24, no install; the job `update-receiver` of `test.yml`) |

## What it keeps

Every row has the name of its app.

| Table | Content | Kept |
|---|---|---|
| `installs` | A hash of the app and the installation id (HMAC with a secret of the server), first and last time seen, first and current version, install method | Until 90 days after the last request, then deleted by the next hourly run, also when the app is no longer counted or served |
| `daily` | One row a day: active installations in 24 hours, 7 and 30 days, new ones | For good |
| `jumps` | Day, version and number of new ids that came in a jump, and whether the project accepted it | For good |
| `arrivals` | How many new ids came in an hour | Deleted by the hourly run when a day old |
| `release` | The newest stable version, and when it was last read from GitHub | One row per app |
| `published` | The newest version of an app that publishes it, the answer it gets, and when it was published | One row per app |

The code reads no address, writes no log and answers every refusal with an empty body. Cloudflare runs the network, so it
sees the address a request comes from, as it does for any site. D1 can be restored to any minute of the last 7 days (30 on
the paid plan), so a deleted row can be recovered from Cloudflare for that long.

## The requests it answers

`GET /v1/proxcloud/check?method=compose|helm|unknown`, with the five headers of [docs/update-check.md](../docs/update-check.md):

| Answer | When |
|---|---|
| 200 | `{"version":"0.17.0","url":"https://github.com/mutex-solutions/proxcloud/releases/tag/v0.17.0"}` |
| 204 | The same, when the newest version is not known yet |
| 400 | A field is malformed |
| 401 | The signature is wrong, or the clock is more than an hour off |
| 404 | The app is not known, or is not counted |
| 409 | Not later than the last request of this id: a replay. It is refused before any limit and writes nothing |
| 503 | The database did not answer, or a secret is missing |

200 and 204 do not say whether the request was counted (next section): a portal that is not counted hears of the newest
version all the same.

`GET /v1/proxcloud/latest`: the same 200 or 204, for everybody. It needs no header and writes nothing.

An answer always has `version` and `url`, and `notes` when the app published some. Fields may be added, never removed or
changed. The service never redirects.

`GET /v1/healthz` is for a watcher outside. The body is empty. It answers 503 until the releases of every app that is read
from GitHub were read once.

`GET /v1/stats`, with `Authorization: Bearer <STATS_TOKEN>`: totals only, one block per app. A version or install method
with fewer than five installations is added to `other`. Without the token it answers 404, like every other path. No
request returns a row.

## Publish a version from an app's own CI

No key is stored anywhere: GitHub signs a short-lived token for the job (OIDC), and the Worker checks it. The app gets an
entry in the infrastructure repository:

```yaml
<app>:
  publish:
    repository_id: "123456789"   # gh api repos/<owner>/<repo> --jq .id
    workflow_ref: <owner>/<repo>/.github/workflows/publish-update.yml@refs/heads/main
    url_prefix: https://<public page or download host>/<app>/
```

So only this file on this branch can publish, and whoever can change that branch can publish: protect it. A private
repository needs a public page or download host, because its GitHub releases answer 404 to strangers. `methods`,
`blocked_versions` and a master key are needed only when the installations of the app are counted too; without them
`check` answers 404.

Copy this to `.github/workflows/publish-update.yml` of the app, and fill in `<app>` and `<prefix>`:

```yaml
name: publish-update
on:
  workflow_dispatch:
    inputs:
      version: {description: "1.4.0, without v", required: true}
      rollback: {description: "go back to a lower version", type: boolean, default: false}
permissions: {}
jobs:
  publish:
    runs-on: ubuntu-latest
    permissions: {id-token: write}
    env:
      SERVICE: https://updates.mutex.solutions/v1/<app>
      URL: https://<prefix>/${{ inputs.version }}
      VERSION: ${{ inputs.version }}
      ROLLBACK: ${{ inputs.rollback }}
    steps:
      - run: |
          set -euo pipefail
          token=$(curl -fsS -H "Authorization: bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
            "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=https://updates.mutex.solutions" | jq -er .value)
          echo "::add-mask::$token"
          jq -n --arg version "$VERSION" --arg url "$URL" --argjson rollback "$ROLLBACK" '$ARGS.named' |
            curl -fsS -X PUT -H "Authorization: Bearer $token" --data-binary @- "$SERVICE/release"
          test "$(curl -fsS "$SERVICE/latest?run=$GITHUB_RUN_ID" | jq -r .version)" = "$VERSION"
```

The release job starts it as its last step, with `actions: write`:
`gh workflow run publish-update.yml --ref main -f version=1.4.0`.

The body is JSON of at most 4096 bytes with `version` (a plain `X.Y.Z`), `url` (in normal form, under the app's
`url_prefix`) and, if wanted, `notes` (text) and `rollback` (`true` allows a lower version). `PUT /v1/<app>/release` answers:

| Answer | When |
|---|---|
| 204 | Published. The same version again replaces its `url` and `notes` |
| 400 | The body is not as above, or has another field |
| 401 | The token is not one of this workflow, or has expired |
| 404 | The app does not publish: it is not known, or is read from GitHub |
| 409 | Lower than the published version, without `rollback`; or another request came in between |
| 503 | GitHub's keys could not be read within 5 seconds, or the database did not answer. Run the workflow again |

The Worker keeps GitHub's keys for 10 minutes.

## What counts

A portal signs with the key of its release: HMAC-SHA256(master key of the app, version). The key can be taken out of a
published image with some work, so the Worker makes a stolen one worth little:

- **One version.** A key signs for its own version only, and [a version can be switched off](#a-key-that-was-taken-out-of-an-image).
- **Two days.** An id counts when it was seen on two different UTC days. A known id is written once in 20 hours at most, so
  two requests around midnight are not two days. The installation is then added to the day it was new.
- **100 new ids an hour** for one app, from everybody together. No address is needed for that. An installation that
  comes after them gets its answer and is taken the next day. An installation that is known does not meet this limit.
- **Jumps.** More than 50 new ids of one version on one day, and more than three times the usual day of the four weeks
  before, are kept apart: `not_counted.jumps` shows them, and no other number has them until [you accept them](#a-jump).

All of this is per app: a flood of one app changes nothing for another. The three numbers are constants at the top of
`worker.mjs`.

## Deploy

Deployed from the project's infrastructure repository, which pins a commit and the SHA-256 of `worker.mjs` and `schema.sql`.
The apps, the blocked versions, the route and the secrets are set there.

- **`MASTERS`** is JSON text with the master key of each app, `{"proxcloud": "<64 hexadecimal characters>"}`. The key of
  every release is derived from it. For ProxCloud, the Actions secret `UPDATE_CHECK_MASTER` holds the same value. That
  secret is what switches the check on for the next release, so it comes last. It never goes into an image; keep it out of
  every other place too.
- **`ID_SECRET` must never change.** With another one, every installation counts as new. Keep a copy outside Cloudflare.
- **`GITHUB_TOKEN`**: the Worker reads it, but the deployment does not set it. The hourly run asks GitHub for the releases
  without a token, and the shared addresses of Workers can use up GitHub's 60 anonymous requests an hour. A failed run
  keeps the version it knows and shows as failed at Cloudflare. If `/v1/healthz` shows stale reads, a token without any scope is the thing to add.
- **The newest version** appears after the first hourly run, at minute 7. Until then `check` and `latest` answer 204.
- **The host is compiled into every release** (`endpoint` in `internal/updatecheck/updatecheck.go`), so it must stay.
- For `/v1/` on this host, Browser Integrity Check and every bot challenge stay off. A portal is not a browser and cannot
  solve one.
- No Logpush and no Tail Worker, and `[observability]` stays off: their records hold the request headers, with the id.

### Try it on your machine

It runs in Cloudflare's own runtime with a local database. Nothing is deployed.

```sh
cd update-receiver
export WRANGLER_SEND_METRICS=false
npx wrangler@4.172.1 d1 execute app-updates --local --file schema.sql
npx wrangler@4.172.1 dev --local --test-scheduled --var 'MASTERS:{"proxcloud":"test"}' --var ID_SECRET:test --var STATS_TOKEN:test
curl -H "Authorization: Bearer test" http://localhost:8787/v1/stats
curl "http://localhost:8787/__scheduled?cron=7+*+*+*+*"   # the hourly run; it asks GitHub for the releases
curl http://localhost:8787/v1/proxcloud/latest
```

## Read the numbers

```json
{"proxcloud":{"newest":{"version":"0.17.0","checked_at":1798000000},
 "active_24h":0,"active_7d":0,"active_30d":0,"new_per_week":[],"by_version":{},"by_method":{},
 "not_counted":{"seen_once":0,"full_hours":0,"jumps":[]}}}
```

- `newest` is the version that is answered and when GitHub last gave the list (Unix seconds), or `null` before the first
  read. For an app that publishes, it has `set_at`, the time of the last publish, instead of `checked_at`.
- `active_24h` looks back 26 hours: a portal asks every 24 hours and up to 40 minutes, and its clock may be an hour late.
- `new_per_week` starts on Monday, UTC, newest first. A day is added shortly after midnight and is complete two
  days later, when its installations had the time to come back.
- `not_counted.seen_once`: ids of the last two days that were seen on one day only. Real new installations are among them.
- `not_counted.full_hours`: how many of the last 24 hours reached the limit of new ids.
- `not_counted.jumps`: day, version and number of ids of each jump. `came_back` is how many of them were seen on a second
  day (0 for fewer than five).
- An installation that was silent for more than 90 days and comes back counts as new. Two portals on copies of one database
  count as one. Sites that turned the check off, or have no way out to the internet, are not counted.
- **The numbers are an estimate, not proof.** Somebody who takes a key out of an image and works for days, with fewer than 50
  ids a day, is counted.

## Repairs

Run the SQL with `npx wrangler@4.172.1 d1 execute app-updates --remote --command "..."`, from a directory without a
`wrangler.toml`: the one here has no real database id. Keep `app` in every statement, or it changes the other apps too.
Make a backup first: `npx wrangler@4.172.1 d1 export app-updates --remote --output backup.sql`. Keep it private, and delete
it within 90 days: it holds the rows this Worker promises to delete.

### A jump

The first release with the update check can make one, because every installation is new then; so can a day in the news. Real
installations come back: a day or two later `came_back` is close to `ids`. Then count them:

```sql
UPDATE jumps SET accepted = 1 WHERE app = 'proxcloud' AND day = '2026-12-20' AND version = '0.17.0';
```

The active numbers have them at once, `new_per_week` after the next daily run, and the past days of `daily` stay as they
are. Leave a jump you do not believe alone: its rows are deleted 90 days after their last request.

To take out a group that is no jump by the rule, add it by hand. The next daily run counts its day again:

```sql
INSERT INTO jumps (app, day, version, ids) VALUES ('proxcloud', '2026-12-20', '0.17.0', 0);
```

### A key that was taken out of an image

Add the version to the app's `blocked_versions` in the infrastructure repository and apply it. Requests of that version
are then answered and not counted, the real ones of that version included. An installation is counted again after its next
upgrade, with the same id.

The master key itself is in no image. If it leaked, set a new one in the deployment and as the Actions secret. Every
release before that gets 401: it is not counted any more and does not hear of a newer version.

### A withdrawn release

The Worker never goes back to a lower version by itself. First delete the release on GitHub or mark
it as a prerelease, or the next hourly run brings it back. Then:

```sql
UPDATE release SET version = '0.16.4' WHERE app = 'proxcloud';
```

A portal that has already stored the higher version drops it with its next daily request.

An app that publishes needs no SQL: run its workflow with the lower version and `rollback`.
