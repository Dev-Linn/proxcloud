const NUM = "(?:0|[1-9]\\d{0,3})"
const STABLE = new RegExp(`^${NUM}\\.${NUM}\\.${NUM}$`)
const VERSION = new RegExp(`^${NUM}\\.${NUM}\\.${NUM}(?:-rc\\.${NUM})?$`)
const UUID4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
const HEX64 = /^[0-9a-f]{64}$/
const HOUR = 3600, DAY = 86400
const WINDOW = HOUR // how far the clock of a portal may be off
const GAP = 20 * HOUR // a portal asks every 24 hours, and its clock may have moved by an hour or two
const NEW_PER_HOUR = 100 // new ids of one app, of everybody together
const JUMP = 50, TIMES = 3 // new ids of one version on one day: more than both is a jump, see fold()
const KEEP = 90 * DAY
const SMALL = 5

const text = new TextEncoder()
const hex = (buf) => [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, "0")).join("")
const hmacKey = (raw) => crypto.subtle.importKey("raw", raw, { name: "HMAC", hash: "SHA-256" }, false, ["sign", "verify"])
const sign = async (secret, message) => crypto.subtle.sign("HMAC", await hmacKey(text.encode(secret.trim())), text.encode(message))
const refuse = (status) => new Response(null, { status, headers: { "cache-control": "no-store" } })
const json = (body, cache = "no-store") => Response.json(body, { headers: { "cache-control": cache } })

export async function check(request, env, app, now) {
  const settings = env.APPS[app]
  const h = (name) => request.headers.get(name) ?? ""
  const id = h("x-client-session"), time = h("x-request-time"), nonce = h("x-request-id")
  const token = h("x-request-token"), version = h("x-client-version")
  const method = new URL(request.url).searchParams.get("method") ?? ""
  if (!UUID4.test(id) || !/^\d{10}$/.test(time) || !HEX64.test(nonce) || !HEX64.test(token) ||
    !VERSION.test(version) || !settings.methods.includes(method)) return refuse(400)
  if (Math.abs(now - Number(time)) > WINDOW) return refuse(401)
  const mac = Uint8Array.from(token.match(/../g), (b) => parseInt(b, 16))
  // Each release signs with a key of its own, which .github/scripts/update_check_key.py derives in the same way.
  const key = await hmacKey(await sign(JSON.parse(env.MASTERS)[app], version))
  if (!await crypto.subtle.verify("HMAC", key, mac, text.encode(`${id}:${time}:${nonce}`))) return refuse(401)
  // Below, a request that is not counted still gets its answer: the newest version is public, and a portal whose release
  // is blocked is the one that has to hear of it.
  if (!settings.blocked_versions.includes(version)) {
    const hash = hex(await sign(env.ID_SECRET, `${app}:${id}`)), at = Number(time)
    const row = await env.DB.prepare("SELECT last_seen FROM installs WHERE app = ?1 AND id_hash = ?2").bind(app, hash).first()
    // last_seen is a signed time, so no nonce is kept. First of all: a replay costs one read and uses up no limit.
    if (row && at <= row.last_seen) return refuse(409)
    if (!row && !await admit(env, app, now)) return answer(env, app)
    // Once a day at most. So a known id is seen "on another day" only when a day has passed, and cannot fill the database.
    if (!row || at >= row.last_seen + GAP) {
      await env.DB.prepare(`INSERT INTO installs (app, id_hash, first_seen, last_seen, first_version, version, method)
        VALUES (?1, ?2, ?3, ?3, ?4, ?4, ?5) ON CONFLICT (app, id_hash) DO UPDATE SET last_seen = excluded.last_seen,
        version = excluded.version, method = excluded.method WHERE excluded.last_seen > installs.last_seen`).bind(app, hash, at, version, method).run()
    }
  }
  return answer(env, app)
}

// One counter per app for the new ids of everybody, so that it needs no address. An installation it turns away comes back
// tomorrow; one that is known never meets it.
async function admit(env, app, now) {
  const { meta } = await env.DB.prepare(`INSERT INTO arrivals (app, hour, ids) VALUES (?1, ?2, 1)
    ON CONFLICT (app, hour) DO UPDATE SET ids = ids + 1 WHERE ids < ?3`).bind(app, Math.floor(now / HOUR), NEW_PER_HOUR).run()
  return meta.changes > 0
}

async function answer(env, app, cache) {
  const release = await env.DB.prepare("SELECT version FROM release WHERE app = ?1").bind(app).first()
  return release ? json({ version: release.version, url: `https://github.com/${env.APPS[app].github}/releases/tag/v${release.version}` }, cache) : refuse(204)
}

// For a watcher outside: 503 when the newest version of an app was not read for a day, or never.
async function health(env, now) {
  const { results } = await env.DB.prepare("SELECT app, checked_at FROM release").all()
  const read = Object.fromEntries(results.map((r) => [r.app, r.checked_at]))
  return refuse(Object.keys(env.APPS).every((app) => read[app] > now - DAY) ? 200 : 503)
}

export async function stats(request, env, now) {
  const digest = async (s) => hex(await crypto.subtle.digest("SHA-256", text.encode(s)))
  if (!env.STATS_TOKEN || await digest(request.headers.get("authorization") ?? "") !== await digest(`Bearer ${env.STATS_TOKEN.trim()}`)) return refuse(404)
  const out = {}
  for (const app of Object.keys(env.APPS)) out[app] = await numbers(env, app, now)
  return json(out)
}

async function numbers(env, app, now) {
  const active = await env.DB.prepare(`SELECT coalesce(sum(last_seen >= ?1), 0) AS h24, coalesce(sum(last_seen >= ?2), 0) AS d7,
    coalesce(sum(last_seen >= ?3), 0) AS d30 FROM counted WHERE app = ?4`).bind(...since(now), app).first()
  const weeks = await env.DB.prepare(`SELECT date(day, '-' || ((strftime('%w', day) + 6) % 7) || ' days') AS week, sum(new) AS new
    FROM daily WHERE app = ?1 GROUP BY week ORDER BY week DESC LIMIT 104`).bind(app).all()
  const by = async (column) => {
    const { results } = await env.DB.prepare(`SELECT ${column} AS name, count(*) AS n FROM counted WHERE app = ?1 AND last_seen >= ?2
      GROUP BY ${column} ORDER BY n DESC, name`).bind(app, now - 30 * DAY).all()
    const out = {}
    let other = 0
    for (const { name, n } of results) n < SMALL ? (other += n) : (out[name] = n)
    return other ? { ...out, other } : out
  }
  const jumps = await env.DB.prepare(`SELECT day, jumps.version, ids, accepted, coalesce(again, 0) AS again FROM jumps
    LEFT JOIN (SELECT date(first_seen, 'unixepoch') AS d, first_version AS v, sum(last_seen / 86400 > first_seen / 86400) AS again
      FROM installs WHERE app = ?1 GROUP BY d, v) ON d = day AND v = jumps.version WHERE app = ?1 ORDER BY day DESC, jumps.version LIMIT 104`).bind(app).all()
  const waiting = await env.DB.prepare(`SELECT (SELECT count(*) FROM installs WHERE app = ?4 AND last_seen >= ?1 AND last_seen / 86400 = first_seen / 86400) AS once,
    (SELECT count(*) FROM arrivals WHERE app = ?4 AND hour > ?2 AND ids >= ?3) AS full`).bind(now - 2 * DAY, Math.floor((now - DAY) / HOUR), NEW_PER_HOUR, app).first()
  const newest = await env.DB.prepare("SELECT version, checked_at FROM release WHERE app = ?1").bind(app).first()
  return { newest, active_24h: active.h24, active_7d: active.d7, active_30d: active.d30,
    new_per_week: weeks.results, by_version: await by("version"), by_method: await by("method"),
    not_counted: { seen_once: waiting.once, full_hours: waiting.full,
      jumps: jumps.results.map(({ day, version, ids, accepted, again }) =>
        ({ day, version, ids, came_back: again < SMALL ? 0 : again, accepted: accepted === 1 })) } }
}

// A portal asks every 24 hours and up to 40 minutes, and its clock may be an hour late: 26 hours are "a day".
const since = (now) => [now - 26 * HOUR, now - 7 * DAY, now - 30 * DAY]

// Once per UTC day: count, then delete. Every statement gives the same result when it runs twice.
export async function fold(env, app, now) {
  const today = now - now % DAY
  const yesterday = new Date((today - DAY) * 1000).toISOString().slice(0, 10)
  if (await env.DB.prepare("SELECT 1 FROM daily WHERE app = ?1 AND day = ?2 AND active_24h IS NOT NULL").bind(app, yesterday).first()) return
  // No row younger than KEEP was ever deleted, so the days of the last 89 are judged and counted again in full: a missed
  // run repairs itself, and an installation is added to its first day when it is seen on a second one.
  const days = [today - KEEP + DAY, today]
  await env.DB.batch([
    // A jump: more new ids of one version on one day than JUMP and than TIMES the usual day, all versions together, of the
    // four weeks before. Ids count on their second day at the earliest, so this run comes before any of them did.
    env.DB.prepare(`INSERT INTO jumps (app, day, version, ids) SELECT app, date(first_seen, 'unixepoch') AS d, first_version, count(*) AS n FROM installs
      WHERE app = ?5 AND first_seen >= ?1 AND first_seen < ?2 GROUP BY d, first_version HAVING n > ?3 AND n * 28 > ?4 * (
        SELECT coalesce(sum(new), 0) FROM daily WHERE app = ?5 AND day >= date(d, '-28 days') AND day < d)
      ON CONFLICT (app, day, version) DO UPDATE SET ids = excluded.ids`).bind(...days, JUMP, TIMES, app),
    env.DB.prepare("UPDATE daily SET new = 0 WHERE app = ?3 AND day >= date(?1, 'unixepoch') AND day < date(?2, 'unixepoch')").bind(...days, app),
    env.DB.prepare(`INSERT INTO daily (app, day, new) SELECT app, date(first_seen, 'unixepoch') AS d, count(*) FROM counted
      WHERE app = ?3 AND first_seen >= ?1 AND first_seen < ?2 GROUP BY d ON CONFLICT (app, day) DO UPDATE SET new = excluded.new`).bind(...days, app),
    env.DB.prepare(`INSERT INTO daily (app, day, active_24h, active_7d, active_30d) SELECT ?5, ?1, coalesce(sum(last_seen >= ?2), 0),
      coalesce(sum(last_seen >= ?3), 0), coalesce(sum(last_seen >= ?4), 0) FROM counted WHERE app = ?5 ON CONFLICT (app, day) DO UPDATE
      SET active_24h = excluded.active_24h, active_7d = excluded.active_7d, active_30d = excluded.active_30d`).bind(yesterday, ...since(now), app),
    // Of every app, so that the rows of one that left APPS go too. No count above needs a row this old.
    env.DB.prepare("DELETE FROM installs WHERE last_seen < ?1").bind(now - KEEP),
    env.DB.prepare("DELETE FROM arrivals WHERE hour < ?1").bind(Math.floor(now / HOUR) - 24),
  ])
}

// The highest stable version of the list and of what is stored, not "latest": a patch of an older line is marked latest
// too. Ten releases, because the free plan gives a cron run 10 ms of CPU and 100 of them (1.9 MB) took 14 ms to parse.
export async function refresh(env, app, now, fetcher = fetch) {
  const headers = { accept: "application/vnd.github+json", "user-agent": "mutex-update-receiver" }
  if (env.GITHUB_TOKEN) headers.authorization = `Bearer ${env.GITHUB_TOKEN.trim()}`
  const answer = await fetcher(`https://api.github.com/repos/${env.APPS[app].github}/releases?per_page=10`, { headers })
  if (!answer.ok) throw new Error(`GitHub answered ${answer.status}`)
  const stable = (await answer.json()).filter((r) => !r.draft && !r.prerelease).map((r) => String(r.tag_name).replace(/^v/, "")).filter((v) => STABLE.test(v))
  const stored = await env.DB.prepare("SELECT version FROM release WHERE app = ?1").bind(app).first()
  if (stored) stable.push(stored.version)
  const newest = stable.sort((a, b) => a.localeCompare(b, "en", { numeric: true })).at(-1)
  if (newest) await env.DB.prepare(`INSERT INTO release (app, version, checked_at) VALUES (?1, ?2, ?3)
    ON CONFLICT (app) DO UPDATE SET version = excluded.version, checked_at = excluded.checked_at`).bind(app, newest, now).run()
}

export default {
  async fetch(request, env) {
    const now = Math.floor(Date.now() / 1000), { pathname } = new URL(request.url)
    try {
      if (request.method !== "GET") return refuse(404)
      if (pathname === "/v1/stats") return await stats(request, env, now)
      if (pathname === "/v1/healthz") return await health(env, now)
      const [, app, verb] = pathname.match(/^\/v1\/([a-z][a-z0-9-]{1,31})\/(check|latest)$/) ?? []
      if (!app || !Object.hasOwn(env.APPS, app)) return refuse(404)
      return await (verb === "check" ? check(request, env, app, now) : answer(env, app, "public, max-age=300"))
    } catch {
      return refuse(503) // nothing is written to a log
    }
  },
  async scheduled(event, env) {
    const now = Math.floor(event.scheduledTime / 1000), errors = []
    // The counts first, and each app by itself: one app that fails never holds back the rest.
    for (const step of [fold, refresh]) {
      for (const app of Object.keys(env.APPS)) await step(env, app, now).catch((error) => errors.push(error))
    }
    if (errors.length) throw errors[0] // the run shows as failed in the dashboard
  },
}
