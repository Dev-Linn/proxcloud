# The shared update service

It tells an app its newest version, and counts installations. ProxCloud's [update check](../docs/update-check.md) asks it;
other apps of the project can use it with one block of configuration.

It is one Go program with one SQLite file. It serves `/v1/*` of `updates.mutex.solutions` from the project's own cluster.
It imports nothing of ProxCloud. The people of the project read the numbers in PostHog.

| Path | Method | What |
|---|---|---|
| `/v1/<app>/check` | GET | Signed. The newest version, and the installation is counted |
| `/v1/<app>/latest` | GET | The same answer. No key, never counted, may be cached for 5 minutes |
| `/v1/<app>/release` | PUT | The CI of an app [publishes a version](#publish-a-version-from-an-apps-ci) |
| `/v1/healthz` | GET | 200, or 503 when the database does not answer or the hourly work has not succeeded for 2 hours |

| File | What it is |
|---|---|
| `main.go`, `http.go` | Start and stop; the public port and `check` |
| `publish.go` | `release` and GitHub's identity token |
| `store.go`, `schema.sql` | The database |
| `count.go` | The daily count and the hourly delete |
| `posthog.go`, `metrics.go` | The copy for PostHog; port 9090 |
| `config.go` | `apps.yaml` and the secrets |

## The requests it answers

A refusal has an empty body. There are no redirects. Any other path or method is 404.

An answer is `{"version":"0.17.0","url":"https://...","notes":"..."}`. `notes` is left out when there are none. Fields may
be added, never removed or changed. An answer has at most 4096 bytes.

`?channel=` chooses one of the app's channels, for `check` and `latest`. Without it the channel is `stable`.

### `check`

`GET /v1/proxcloud/check?method=helm`, with the five headers of [docs/update-check.md](../docs/update-check.md):

| Header | Value |
|---|---|
| `X-Client-Session` | The installation id, a random UUID (version 4, lower case) |
| `X-Client-Version` | `X.Y.Z`, with a semantic prerelease if there is one, at most 64 characters |
| `X-Request-Time` | Unix seconds, ten digits |
| `X-Request-Id` | 32 random bytes in hexadecimal |
| `X-Request-Token` | HMAC-SHA256(key, `<id>:<time>:<request id>`) in hexadecimal. key = the 32 bytes of HMAC-SHA256(master key of the app, version) |

The query has every dimension of the app with one of its values. Other query fields are ignored.

| Answer | When |
|---|---|
| 200 | The newest version |
| 204 | Nothing is published yet |
| 400 | A header, a dimension or the channel is not valid |
| 401 | The signature is wrong, or the clock is more than an hour off |
| 404 | The app is not known, or is not counted |
| 409 | Not later than the last request of this id that was written: a replay |
| 503 | The database did not answer |

200 and 204 do not say whether the request was [counted](#what-counts).

## Configuration

`/etc/app-updates/apps.yaml` (`-config` names another file). The deployment and this file are in the project's
infrastructure repository.

```yaml
apps:
  proxcloud:
    url: https://github.com/mutex-solutions/proxcloud/releases/tag/v{version}
    publish:
      repository_id: "1429848902"   # gh api repos/<owner>/<repo> --jq .id
      workflow_ref: mutex-solutions/proxcloud/.github/workflows/publish-update.yml@refs/heads/main
    count:                          # leave out: the app is not counted, and check answers 404
      dimensions:
        method: [compose, helm, unknown]
      blocked_versions: []
      jumps: []                     # - {day: "2027-01-05", version: 0.17.0, count: true}
      posthog: true
```

| Field | Rule |
|---|---|
| App id, `channels` | `^[a-z][a-z0-9-]{1,31}$`. At most 5 channels, one of them `stable`; the default is `[stable]` |
| `url` | `https://`, with one `{version}` in the path. The service makes every address from it, so a publisher cannot send one |
| `publish` | The one workflow file on one branch of one repository that may publish |
| `dimensions` | At most 4, with 1 to 12 values of `a-z`, `0-9`, `.`, `_`, `-`. The names `app`, `channel`, `version`, `previous_version`, `first` and `up_to_date` are taken |
| `blocked_versions` | [Versions whose key is switched off](#a-key-that-was-taken-out-of-an-image) |
| `jumps` | [Decisions about jumps](#a-jump). Removing a line changes nothing |

| Environment | What |
|---|---|
| `ID_SECRET` | The secret of the hash of an id. With another one every installation counts as new: keep a second copy |
| `MASTER_<APP>` | The master key of a counted app: the id in capitals, `-` as `_`. `openssl rand -hex 32`. For ProxCloud it is the Actions secret `UPDATE_CHECK_MASTER` |
| `POSTHOG_KEY` | The project token (`phc_...`). Needed when an app has `posthog: true` |
| `FIRST_START` | Today's date (UTC) allows a new database; see [Restore](#restore) |

A wrong field, a missing secret or two equal master keys stop the start with one line. It names the field or the line, never
a value.

Port 9090 is for the cluster only: `/livez`, `/readyz`, `/metrics`, and `/backup`, which Litestream calls while its copy is
current.

## Run it on your machine

Nothing leaves the machine with `posthog: false`.

```sh
cd update-receiver
cat > /tmp/apps.yaml <<'EOF'
apps:
  proxcloud:
    url: https://github.com/mutex-solutions/proxcloud/releases/tag/v{version}
    publish: {repository_id: "1", workflow_ref: none}
    count: {dimensions: {method: [compose, helm, unknown]}}
EOF
ID_SECRET=test MASTER_PROXCLOUD=test FIRST_START=$(date -u +%F) go run . -db /tmp/app-updates.db -config /tmp/apps.yaml
```

In another terminal, one signed request:

```sh
id=$(cat /proc/sys/kernel/random/uuid) time=$(date +%s) nonce=$(openssl rand -hex 32) version=0.17.0
key=$(printf %s "$version" | openssl dgst -sha256 -hmac test | sed 's/.* //')
token=$(printf %s "$id:$time:$nonce" | openssl dgst -sha256 -mac HMAC -macopt "hexkey:$key" | sed 's/.* //')
curl -i "http://localhost:8080/v1/proxcloud/check?method=helm" -H "X-Client-Session: $id" -H "X-Client-Version: $version" \
  -H "X-Request-Time: $time" -H "X-Request-Id: $nonce" -H "X-Request-Token: $token"   # 204; the same again: 409
curl -s http://localhost:9090/metrics
```

Tests: `go test ./...` in this directory.

## Add an app

1. A block in `apps.yaml`.
2. The workflow below, started as the last step of the app's release.
3. If its installations are counted: a master key in `MASTER_<APP>` and in the app's CI. In the app: the request, a random
   id, a switch, and a public page that says what is sent.
4. The dashboard, which the infrastructure repository makes from `apps.yaml`.

| App | Use |
|---|---|
| Server software | `check`, once a day |
| Desktop | Its own signed feed, a static file next to its binaries. `check` once a day if it is counted |
| Command line tool, open source or web | `latest`, at most once a day. It cannot hold a key, and containers and CI make new ids |
| Phone | The store, or `latest` for a notice of its own |

## Publish a version from an app's CI

No key is stored: GitHub signs a token for the job that lives for minutes, and the service checks it. Whoever can change the
branch in `workflow_ref` can publish, so protect it.

Copy this to `.github/workflows/publish-update.yml` and fill in `<app>`. ProxCloud uses the same file.

```yaml
name: publish-update
on:
  workflow_dispatch:
    inputs:
      version: {description: "1.4.0, without v", required: true}
      channel: {description: "a channel of the app", default: stable}
      rollback: {description: "go back to a lower version", type: boolean, default: false}
permissions: {}
jobs:
  publish:
    runs-on: ubuntu-latest
    timeout-minutes: 5
    permissions: {id-token: write}
    env:
      SERVICE: https://updates.mutex.solutions/v1/<app>
      VERSION: ${{ inputs.version }}
      CHANNEL: ${{ inputs.channel }}
      ROLLBACK: ${{ inputs.rollback }}
    steps:
      - shell: bash
        run: |
          set -euo pipefail
          token=$(curl -fsS -H "Authorization: bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
            "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=https://updates.mutex.solutions" | jq -er .value)
          echo "::add-mask::$token"
          status=$(jq -n --arg version "$VERSION" --arg channel "$CHANNEL" --argjson rollback "$ROLLBACK" '$ARGS.named' |
            curl -sS -o /dev/null -w '%{http_code}' -X PUT -H "Authorization: Bearer $token" --data-binary @- "$SERVICE/release")
          case "$status" in
            204) ;;
            409) echo "::notice::$CHANNEL already has a higher version than $VERSION: nothing changed"; exit 0 ;;
            *) echo "::error::the update service answered $status"; exit 1 ;;
          esac
          test "$(curl -fsS "$SERVICE/latest?channel=$CHANNEL&run=$GITHUB_RUN_ID" | jq -r .version)" = "$VERSION"
```

The release job starts it, with `actions: write`: `gh workflow run publish-update.yml --ref main -f version=1.4.0`.

The body of the `PUT` is JSON of at most 4096 bytes: `version`, and if wanted `channel`, `notes` (text) and `rollback`
(`true` allows a lower version). `stable` takes a plain `X.Y.Z`; another channel also takes a prerelease.

| Answer | When |
|---|---|
| 204 | Published. The same version again replaces its `notes` |
| 400 | The body is not as above, has another field, or its answer would be over 4096 bytes |
| 401 | The token is not one of this workflow, or has expired |
| 409 | Lower than the published version, without `rollback` |
| 503 | GitHub's keys could not be read, or the database did not answer. Run the workflow again |

To withdraw a release, run the workflow with the lower version and `rollback`.

## What counts

- **Two days.** An id counts when it was seen on two different UTC days. It is written once in 20 hours at most, so two
  requests around midnight are not two days. The installation is then added to the day it was new.
- **100 new ids an hour** for one app, from everybody together. One that comes after them gets its answer and is taken the
  next day. An installation that is known does not meet this limit.
- **20 signed requests a second** for one app, with a burst of 100. More are answered and not counted.
- **Jumps.** More than 50 new ids of one version on one day, and more than three times the usual day of the four weeks
  before, are kept apart until [the configuration decides](#a-jump).
- **One version.** A key signs for its own version only.

All of this is per app. The numbers are an estimate: somebody who takes a key out of an image and works for days, with
fewer than 50 ids a day, is counted. An installation that was silent for more than 90 days and comes back counts as new.

## What it keeps

| Table | Content | Kept |
|---|---|---|
| `installs` | A hash of the app and the installation id (HMAC with `ID_SECRET`), first and last time seen, first and current version | Until 90 days after the last request |
| `events` | One row per installation and day: the hash, the time and the properties below | 90 days |
| `daily` | One row a day: active installations in 24 hours, 7 and 30 days, new ones | For good |
| `jumps` | Day, version and number of ids of a jump, and the decision | For good |
| `arrivals` | How many new ids came in an hour | A day |
| `published` | The newest version of each channel, its notes, and when it was published | One row per channel |

The rows are deleted every hour, also those of an app that left the configuration. Litestream copies the database to a
private R2 bucket. With the deployment's setting of 7 days, the copy can hold a deleted row for about 8 days.

The code does not read, store or log an address. It writes no line per request; it logs its start, its stop and failures
of its tasks, and at most one line a minute about a request it could not answer. Cloudflare carries the traffic and sees the
address a request comes from.

## PostHog

For an app with `posthog: true`, a copy of `events` goes to PostHog Cloud in the US. The rows go after an installation is
[counted](#what-counts), so a new one appears there a day late, and a jump when it is accepted.

The event is `installation_checked`. Its `distinct_id` is the hash, never the id. It has no person profile, and
`$geoip_disable` tells PostHog to look up no location. PostHog sees the address of the service, not that of an installation.

| Property | Meaning |
|---|---|
| `app`, `channel`, `version`, and one per dimension | As in the request |
| `first` | The first event of this installation |
| `previous_version` | Only when the version changed since the last event |
| `up_to_date` | Not lower than the published version of the channel at that time. Left out when nothing was published |

The copy lives by the retention of the PostHog project, not by the 90 days here.

The task runs every 5 minutes. What PostHog did not take stays and is sent again with the same `uuid`, so PostHog can
remove a repeat; after a failure the service waits longer each time, an hour at most. When PostHog took nothing of the
last pages, 500 events together, a run leaves the older ones and goes on with those of the last two days. An event that
PostHog refused for good is not sent again; `app_updates_posthog_refused` counts them. PostHog never delays an answer.

A run sends about 10,000 events older than two days and as many newer ones at most, so that Litestream keeps up and the
disk does not fill. With another `POSTHOG_KEY` the events of the last 90 days that PostHog had taken are sent to the new
project in the same way, the newest first. After an outage up to about half of them can go there twice, with the same
`uuid`, and the few that turn 90 days old before their turn are deleted unsent. For 1,000 installations that
takes about 45 minutes, for 30,000 about a day. The same holds for the end of a long outage.

Set `posthog: true` before the first request of an app is counted. Events that were stored without it are never sent, and
an installation that is known by then has no event with `first`.

PostHog answers 200 to a well-formed key of no project, and stores nothing. Look at the first events by hand.

## Repairs

### Restore

Litestream runs beside the service and copies every change; an init container restores the copy before each start. The
restore needs no command: a new pod is one. So do not deploy or restart while the copy is old
(`app_updates_backup_last_success_timestamp_seconds`): what was not copied yet would be lost.

Without a database the service does not start. An empty bucket, or a wrong path in Litestream's configuration, must not
become a new history that replaces the backup. Correct the path, or wait for the bucket. Set `FIRST_START` only when there
never was a database, to today's date (UTC). It is worth nothing on another day.

To look at a copy on your machine, with the bucket's key in the environment:

```sh
litestream restore -config litestream.yml -o /tmp/copy.db /data/app-updates.db
```

The copy holds rows this service promises to delete: delete it when you are done.

### A jump

The first release with the update check can make one, because every installation is new then. Real installations come back:
a day or two later most of them are `seen="again"` in the metric `app_updates_jump_installations`. Decide in `apps.yaml`:

```yaml
jumps:
  - {day: "2027-01-05", version: 0.17.0, count: true}
```

`false` leaves the group out for good, also one the rule did not find. The active numbers follow at the next start, the new
installations of past days with the next daily count, and PostHog gets an accepted jump with its true times. What PostHog
already has stays there.

### A key that was taken out of an image

Add the version to `blocked_versions`. Its requests are then answered and not counted, the real ones included. An
installation is counted again after its next upgrade, with the same id.

The master key itself is in no image. If it leaked, set a new one here and in the app's CI. Every release before that gets
401: it is not counted any more and does not hear of a newer version.

## Release the image

Change `VERSION` in the `Dockerfile`, merge, and push the tag `app-updates-v<version>` on that commit of `main`.
`app-updates.yml` builds, tests and scans the image, pushes `ghcr.io/mutex-solutions/app-updates:v<version>` once, attests it
and prints the digest. The infrastructure repository pins the digest.
