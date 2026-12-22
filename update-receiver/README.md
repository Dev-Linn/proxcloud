# Update receiver

The server side of ProxCloud's [update check](../docs/update-check.md): a Cloudflare Worker with a D1 database. Once a
day a portal asks it for the newest version, and it counts that the installation is alive. That is all it does.

| File | What it is |
|---|---|
| `worker.mjs` | The whole Worker, no package |
| `schema.sql` | The five tables, and `counted`, the view that says what counts as an installation |
| `wrangler.toml` | The deployment |
| `worker.test.mjs` | `node --test update-receiver/worker.test.mjs` (Node 24, no install; the job `update-receiver` of `test.yml`) |

## What it keeps

| Table | Content | Kept |
|---|---|---|
| `installs` | A hash of the installation id (HMAC with a secret of the server), first and last time seen, first and current version, install method | Until 90 days after the last request, then deleted by the next daily run |
| `daily` | One row a day: active installations in 24 hours, 7 and 30 days, new ones | For good |
| `jumps` | Day, version and number of new ids that came in a jump, and whether the project accepted it | For good |
| `arrivals` | How many new ids came in an hour | Deleted by the daily run when a day old |
| `release` | The newest stable version | One row |

The code reads no address, writes no log and answers every refusal with an empty body. Cloudflare runs the network, so it
sees the address a request comes from, as it does for any site. D1 can be restored to any minute of the last 7 days (30 on
the paid plan), so a deleted row can be recovered from Cloudflare for that long.

## The two requests it answers

`GET /v1/check?method=compose|helm|unknown`, with the five headers of [docs/update-check.md](../docs/update-check.md):

| Answer | When |
|---|---|
| 200 | `{"version":"0.17.0","url":"https://github.com/mutex-solutions/proxcloud/releases/tag/v0.17.0"}` |
| 204 | The same, when the newest version is not known yet |
| 400 | A field is malformed |
| 401 | The signature is wrong, or the clock is more than an hour off |
| 409 | Not later than the last request of this id: a replay. It is refused before any limit and writes nothing |
| 503 | The database did not answer, or a secret is missing |

200 and 204 do not say whether the request was counted (next section): a portal that is not counted hears of the newest
version all the same.

`GET /v1/stats`, with `Authorization: Bearer <STATS_TOKEN>`: totals only. A version or install method with fewer than
five installations is added to `other`. Without the token it answers 404, like every other path. No request returns a row.

## What counts

A portal signs with the key of its release: HMAC-SHA256(`UPDATE_CHECK_MASTER`, version). The key can be taken out of a
published image with some work, so the Worker makes a stolen one worth little:

- **One version.** A key signs for its own version only, and [a version can be switched off](#a-key-that-was-taken-out-of-an-image).
- **Two days.** An id counts when it was seen on two different UTC days. A known id is written once in 20 hours at most, so
  two requests around midnight are not two days. The installation is then added to the day it was new.
- **100 new ids an hour**, from everybody together. No address is needed for that. An installation that comes after them
  gets its answer and is taken the next day. An installation that is known does not meet this limit.
- **Jumps.** More than 50 new ids of one version on one day, and more than three times the usual day of the four weeks
  before, are kept apart: `not_counted.jumps` shows them, and no other number has them until [you accept them](#a-jump).

The three numbers are constants at the top of `worker.mjs`.

## Deploy

You need Node, a Cloudflare account that holds the zone of the host, and about ten minutes. Use an account of its own if you
can: the free plan's 100,000 requests a day are shared by every Worker of an account.

The host is in two places, `routes` in `wrangler.toml` and `endpoint` in `internal/updatecheck/updatecheck.go`, and every
release has it compiled in. The name must have no DNS record yet: Cloudflare refuses a custom domain on a name that has a
CNAME.

```sh
cd update-receiver
export WRANGLER_SEND_METRICS=false
npx wrangler@4.172.1 login

# 1. The database. Put the id it prints into wrangler.toml, as database_id.
npx wrangler@4.172.1 d1 create proxcloud-updates

# 2. The tables
npx wrangler@4.172.1 d1 execute proxcloud-updates --remote --file schema.sql

# 3. The secrets, each from `openssl rand -hex 32`. The command asks for the value, and the first time whether to
#    create the Worker: yes.
npx wrangler@4.172.1 secret put UPDATE_CHECK_MASTER
npx wrangler@4.172.1 secret put ID_SECRET
npx wrangler@4.172.1 secret put STATS_TOKEN

# 4. The Worker, its host and its hourly run
npx wrangler@4.172.1 deploy

# 5. It answers zeros
read -rs STATS_TOKEN
curl -H "Authorization: Bearer $STATS_TOKEN" https://updates.mutex.solutions/v1/stats
```

- **`UPDATE_CHECK_MASTER`** is the value the key of every release is derived from. When step 5 answers, add the same value
  as the Actions secret `UPDATE_CHECK_MASTER`. That secret is what switches the check on for the next release, so it comes
  last. It never goes into an image; keep it out of every other place too.
- **`ID_SECRET` must never change.** With another one, every installation counts as new. Keep a copy outside Cloudflare.
- **`GITHUB_TOKEN`** is optional: a token without any scope. The hourly run asks GitHub for the releases, and the shared
  addresses of Workers can use up GitHub's 60 anonymous requests an hour. A failed run keeps the version it knows.
- **The newest version** appears after the first hourly run, at minute 7. Until then a request gets 204.

In the zone, for this host only:

- Turn off Browser Integrity Check and every bot challenge (a configuration rule). A portal is not a browser and cannot
  solve one.
- Do not add Logpush or a Tail Worker, and leave `[observability]` off: their records hold the request headers, with the id.

### Try it on your machine

It runs in Cloudflare's own runtime with a local database. Nothing is deployed.

```sh
npx wrangler@4.172.1 d1 execute proxcloud-updates --local --file schema.sql
npx wrangler@4.172.1 dev --local --test-scheduled --var UPDATE_CHECK_MASTER:test --var ID_SECRET:test --var STATS_TOKEN:test
curl -H "Authorization: Bearer test" http://localhost:8787/v1/stats
curl "http://localhost:8787/__scheduled?cron=7+*+*+*+*"   # the hourly run; it asks GitHub for the releases
```

## Read the numbers

```json
{"active_24h":0,"active_7d":0,"active_30d":0,"new_per_week":[],"by_version":{},"by_method":{},
 "not_counted":{"seen_once":0,"full_hours":0,"jumps":[]}}
```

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

Run the SQL with `npx wrangler@4.172.1 d1 execute proxcloud-updates --remote --command "..."`. Make a backup first:
`npx wrangler@4.172.1 d1 export proxcloud-updates --remote --output backup.sql`. Keep it private, and delete it within 90
days: it holds the rows this Worker promises to delete.

### A jump

The first release with the update check can make one, because every installation is new then; so can a day in the news. Real
installations come back: a day or two later `came_back` is close to `ids`. Then count them:

```sql
UPDATE jumps SET accepted = 1 WHERE day = '2026-12-20' AND version = '0.17.0';
```

The active numbers have them at once, `new_per_week` after the next daily run, and the past days of `daily` stay as they
are. Leave a jump you do not believe alone: its rows are deleted 90 days after their last request.

To take out a group that is no jump by the rule, add it by hand. The next daily run counts its day again:

```sql
INSERT INTO jumps (day, version, ids) VALUES ('2026-12-20', '0.17.0', 0);
```

### A key that was taken out of an image

Write the version to `BLOCKED_VERSIONS` in `wrangler.toml` (several are separated by spaces) and run `deploy` again.
Requests of that version are then answered and not counted, the real ones of that version included. An installation is
counted again after its next upgrade, with the same id.

The master key itself is in no image. If it leaked, set a new one here and as the Actions secret. Every release before that
gets 401: it is not counted any more and does not hear of a newer version.

### A withdrawn release

The Worker never goes back to a lower version by itself. First delete the release on GitHub or mark
it as a prerelease, or the next hourly run brings it back. Then:

```sql
UPDATE release SET version = '0.16.4';
```

A portal that has already stored the higher version drops it with its next daily request.
