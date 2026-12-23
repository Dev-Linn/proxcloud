// node --test update-receiver/worker.test.mjs   (no package; D1 is SQLite, so node:sqlite stands in for it)
import assert from "node:assert/strict"
import { createHmac, createSign, generateKeyPairSync } from "node:crypto"
import { readFileSync } from "node:fs"
import { DatabaseSync } from "node:sqlite"
import { test } from "node:test"
import worker, * as receiver from "./worker.mjs"

// The worked example of the contract: internal/updatecheck/updatecheck_test.go signs the same one, and
// .github/scripts/tests/test_update_check_key.py derives the same key.
const MASTER = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
const ID = "3f2b8c1e-9d47-4a6b-8e21-5c0d7f9a1b34"
const T = 1798000000 // 2026-12-23, a Wednesday
const NONCE = "abcd1234".repeat(8)
const TOKEN = "2a46ef64adefc1921f07ff010bb1f6b1d17176112a4b7b26b7fca5dbec7f4901"
const ID_HASH = "27c6301214f9d25689b56e0b9d4b2dca64f98575416a1a11d9c55e6dcc03976a"
const HOUR = 3600, DAY = 86400
const APP = "proxcloud", OTHER_MASTER = "ff".repeat(32)

const { stats } = receiver
const check = (request, env, now, app = APP) => receiver.check(request, env, app, now)
// As in the hourly run: count, then delete.
const fold = async (env, now, app = APP) => {
  await receiver.fold(env, app, now)
  await receiver.sweep(env, now)
}
const refresh = (env, fetcher, now = T, app = APP) => receiver.refresh(env, app, now, fetcher)

const read = (name) => readFileSync(new URL(name, import.meta.url), "utf8")

function setup(over = {}) {
  const db = new DatabaseSync(":memory:")
  db.exec(read("schema.sql"))
  const statement = (sql, args = []) => ({
    bind: (...bound) => statement(sql, bound),
    run: async () => ({ meta: { changes: Number(db.prepare(sql).run(...args).changes) } }),
    all: async () => ({ results: db.prepare(sql).all(...args) }),
    first: async () => db.prepare(sql).get(...args) ?? null,
  })
  const batch = async (list) => {
    db.exec("BEGIN")
    for (const s of list) await s.run()
    db.exec("COMMIT")
  }
  const APPS = {
    proxcloud: { github: "mutex-solutions/proxcloud", methods: ["compose", "helm", "unknown"], blocked_versions: [] },
    other: { github: "mutex-solutions/other", methods: ["helm"], blocked_versions: [] },
  }
  const env = { DB: { prepare: (sql) => statement(sql), batch }, APPS, MASTERS: JSON.stringify({ proxcloud: MASTER, other: OTHER_MASTER }),
    ID_SECRET: "test-id-secret", STATS_TOKEN: "s", ...over }
  return { db, env, rows: () => db.prepare("SELECT * FROM installs ORDER BY id_hash").all().map((r) => ({ ...r })) }
}

const request = (headers = {}, query = "?method=helm", init = {}) => new Request("https://updates.mutex.solutions/v1/proxcloud/check" + query, {
  ...init,
  headers: { "X-Client-Session": ID, "X-Request-Time": String(T), "X-Request-Id": NONCE, "X-Request-Token": TOKEN, "X-Client-Version": "0.17.0", ...headers },
})
const releaseKey = (version, master = MASTER) => createHmac("sha256", master).update(version).digest()
const signed = (id, time, version = "0.17.0", method = "helm", master = MASTER) => request({
  "X-Client-Session": id, "X-Request-Time": String(time), "X-Client-Version": version,
  "X-Request-Token": createHmac("sha256", releaseKey(version, master)).update(`${id}:${time}:${NONCE}`).digest("hex"),
}, `?method=${method}`)
const install = (n) => `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`
const github = (...tags) => async () => Response.json(tags.map((t) => (typeof t === "string" ? { tag_name: t } : t)))
const statsRequest = (authorization = "Bearer s") => new Request("https://updates.mutex.solutions/v1/stats", { headers: authorization ? { authorization } : {} })
const readStats = async (env, now, app = APP) => (await (await stats(statsRequest(), env, now)).json())[app]
const status = async (...args) => (await check(...args)).status
// ask sends the daily request of each number in the list, of one version.
const ask = async (env, numbers, time, version, method) => {
  for (const n of numbers) assert.equal((await check(signed(install(n), time, version, method), env, time)).ok, true)
}
const range = (from, to) => Array.from({ length: to - from }, (_, i) => from + i)
const NOTHING = { seen_once: 0, full_hours: 0, jumps: [] }

test("the worked example is counted, under the hash of its id only", async () => {
  const { env, rows } = setup()
  const answer = await check(request(), env, T)
  assert.deepEqual([answer.status, await answer.text(), answer.headers.get("cache-control")], [204, "", "no-store"])
  assert.deepEqual(rows(), [{ app: APP, id_hash: ID_HASH, first_seen: T, last_seen: T, first_version: "0.17.0", version: "0.17.0", method: "helm" }])
})

test("a secret with a trailing newline works", async () => {
  const { env, rows } = setup({ MASTERS: JSON.stringify({ proxcloud: MASTER + "\n" }) + "\n", ID_SECRET: "test-id-secret\n" })
  assert.equal(await status(request(), env, T), 204)
  assert.equal(rows()[0].id_hash, ID_HASH)
})

test("a malformed field is refused with 400 and writes nothing", async () => {
  const { env, rows } = setup()
  const bad = {
    "X-Client-Session": ["", ID.toUpperCase(), "3f2b8c1e-9d47-1a6b-8e21-5c0d7f9a1b34", ID + "0", "portal.example.org"],
    "X-Request-Time": ["", "179800000", "17980000000", "1798000000.5", "-798000000"],
    "X-Request-Id": ["", NONCE.slice(1), NONCE.toUpperCase()],
    "X-Request-Token": ["", TOKEN.slice(1), TOKEN.toUpperCase()],
    "X-Client-Version": ["", "v0.17.0", "0.17", "0.17.0-dev", "0.17.0-dev+8b26e08", "0.017.0", "0.17.0-rc.01", "0.17.10000", "0.17.0 portal.example.org"],
  }
  for (const [name, values] of Object.entries(bad)) {
    for (const value of values) assert.equal(await status(request({ [name]: value }), env, T), 400, `${name}: ${value}`)
  }
  for (const query of ["", "?method=", "?method=docker", "?method=HELM"]) assert.equal(await status(request({}, query), env, T), 400, query)
  assert.deepEqual(rows(), [])
})

test("every release signs with a key of its own, which works for no other version", async () => {
  assert.equal(releaseKey("0.17.0").toString("hex"), "c144312423eed67980e1405f7b7544b00f58156297ba83dec63dc9e8b52909bb")
  const { env, rows } = setup()
  const other = signed(ID, T, "0.17.1")
  other.headers.set("X-Client-Version", "0.17.0")
  assert.equal(await status(other, env, T), 401)
  // The master key itself signs nothing.
  assert.equal(await status(request({ "X-Request-Token": createHmac("sha256", MASTER).update(`${ID}:${T}:${NONCE}`).digest("hex") }), env, T), 401)
  assert.deepEqual(rows(), [])
  assert.equal(await status(signed(ID, T, "0.17.1"), env, T), 204)
})

test("a blocked version is not counted and still hears of the newest one", async () => {
  const { env, rows } = setup()
  env.APPS.proxcloud.blocked_versions = ["0.16.4", "0.17.0"]
  await refresh(env, github("v0.17.1"))
  const blocked = await check(signed(ID, T), env, T)
  assert.deepEqual([blocked.status, (await blocked.json()).version, rows()], [200, "0.17.1", []])
  assert.equal(await status(request({ "X-Request-Token": "0".repeat(64) }), env, T), 401)
  // The same installation after its upgrade, and a version that only starts like a blocked one.
  await check(signed(ID, T + 60, "0.17.1"), env, T + 60)
  await check(signed(install(1), T, "0.17.0-rc.1"), env, T)
  assert.equal(rows().length, 2)
})

test("a release candidate and every install method are accepted", async () => {
  const { env, rows } = setup()
  for (const [n, method] of ["compose", "helm", "unknown"].entries()) assert.equal(await status(signed(install(n), T, "0.17.0-rc.1", method), env, T), 204)
  assert.deepEqual(rows().map((r) => r.version), Array(3).fill("0.17.0-rc.1"))
})

test("a wrong signature is refused before the database is asked", async () => {
  const { env, rows } = setup()
  const blind = { ...env, DB: { prepare() { throw new Error("asked") } } }
  // The last one is what a key written in hexadecimal gives: the key is the 32 bytes.
  const asText = createHmac("sha256", releaseKey("0.17.0").toString("hex")).update(`${ID}:${T}:${NONCE}`).digest("hex")
  for (const token of ["0".repeat(64), asText]) assert.equal(await status(request({ "X-Request-Token": token }), blind, T), 401)
  assert.equal(await status(request({ "X-Request-Time": String(T + 1) }), blind, T), 401)
  assert.equal(await status(request({ "X-Client-Session": install(1) }), blind, T), 401)
  assert.equal(await status(request({ "X-Request-Id": "0".repeat(64) }), blind, T), 401)
  assert.equal(await status(request({ "X-Client-Version": "0.17.1" }), blind, T), 401)
  assert.equal(await status(request(), env, T), 204)
  assert.equal(rows().length, 1)
})

test("a clock may be one hour off, either way, and no second more", async () => {
  for (const [off, want] of [[HOUR, 204], [-HOUR, 204], [HOUR + 1, 401], [-HOUR - 1, 401]]) {
    assert.equal(await status(request(), setup().env, T + off), want, String(off))
  }
})

test("a replayed or an older request changes nothing", async () => {
  const { env, rows } = setup()
  assert.equal(await status(request(), env, T), 204)
  const before = rows()
  assert.equal(await status(request(), env, T + 60), 409)
  // The method is not signed: a replay cannot change it either.
  assert.equal(await status(request({}, "?method=compose"), env, T + 60), 409)
  assert.equal(await status(signed(ID, T - 5), env, T), 409)
  assert.deepEqual(rows(), before)
  assert.equal(await status(signed(ID, T + DAY, "0.17.1"), env, T + DAY), 204)
  assert.deepEqual(rows(), [{ ...before[0], last_seen: T + DAY, version: "0.17.1" }])
})

test("an id is written once a day at most, and is not seen on two days within minutes around midnight", async () => {
  const { env, rows } = setup()
  const midnight = T - T % DAY + DAY
  // The holder of a key signs both ends of the window: an hour ago is yesterday, in an hour is today.
  assert.equal(await status(signed(ID, midnight - HOUR), env, midnight), 204)
  const before = rows()
  for (const at of [midnight - HOUR + 1, midnight, midnight + HOUR]) assert.equal(await status(signed(ID, at, "0.17.1"), env, midnight), 204)
  assert.deepEqual(rows(), before)
  assert.equal((await readStats(env, midnight + HOUR)).active_24h, 0)
  // Two portals on copies of one database both get their answer.
  assert.equal(await status(signed(ID, midnight + DAY), env, midnight + DAY), 204)
  assert.equal(await status(signed(ID, midnight + DAY + 60), env, midnight + DAY + 60), 204)
  assert.deepEqual(rows(), [{ ...before[0], last_seen: midnight + DAY }])
})

test("a flood of new ids stops at the limit of the hour, and a replay uses none of it", async () => {
  const { db, env, rows } = setup()
  await ask(env, range(0, 50), T - DAY)
  // One captured request, 150 times: one row, no write, nothing of the limit of 100.
  const captured = () => signed(install(9000), T)
  assert.equal(await status(captured(), env, T), 204)
  const writes = () => db.prepare("SELECT total_changes() AS n").get().n
  const before = writes()
  for (let i = 0; i < 150; i++) assert.equal(await status(captured(), env, T + i), 409)
  assert.equal(writes(), before)
  // Somebody with a key invents 150 installations: 100 rows in this hour with the one above.
  await ask(env, range(1000, 1150), T)
  assert.equal(rows().length, 50 + 100)
  assert.equal(await status(captured(), env, T + 60), 409)
  // The installations that are known are all counted, and the next hour takes new ones again.
  await ask(env, range(0, 50), T)
  assert.equal(rows().filter((r) => r.first_seen === T - DAY && r.last_seen === T).length, 50)
  await ask(env, range(2000, 2150), T + HOUR)
  assert.equal(rows().length, 50 + 200)
  assert.equal((await readStats(env, T + HOUR)).not_counted.full_hours, 2)
  await fold(env, T + 2 * DAY)
  assert.equal(db.prepare("SELECT count(*) AS n FROM arrivals").get().n, 0)
})

test("an id counts from its second day on", async () => {
  const { db, env } = setup()
  await ask(env, range(0, 20), T)
  await fold(env, T + DAY)
  assert.deepEqual(await readStats(env, T + DAY), { newest: null, active_24h: 0, active_7d: 0, active_30d: 0,
    new_per_week: [{ week: "2026-12-21", new: 0 }], by_version: {}, by_method: {}, not_counted: { ...NOTHING, seen_once: 20 } })
  await ask(env, range(0, 8), T + DAY + 1200)
  const now = T + 2 * DAY
  await fold(env, now)
  // New on the first day, and active; the twelve that never came back are nowhere.
  assert.equal(db.prepare("SELECT new FROM daily WHERE day = '2026-12-23'").get().new, 8)
  assert.deepEqual(await readStats(env, now), { newest: null, active_24h: 8, active_7d: 8, active_30d: 8,
    new_per_week: [{ week: "2026-12-21", new: 8 }], by_version: { "0.17.0": 8 }, by_method: { helm: 8 }, not_counted: { ...NOTHING, seen_once: 12 } })
})

test("a jump of one version is shown and not counted, until the project accepts it", async () => {
  const { db, env } = setup()
  const day = (d) => T + d * DAY
  // Three weeks with two new installations a day, all of which stay; then 60 of 0.17.1 and 50 of 0.16.4 on one day.
  for (let d = 0; d <= 23; d++) {
    if (d > 0) await fold(env, day(d) - T % DAY + 420)
    await ask(env, range(0, 2 * Math.min(d + 1, 21)), day(d) + d)
    if (d >= 21) await ask(env, range(100, 160), day(d) + d, "0.17.1")
    if (d >= 21) await ask(env, range(200, 240), day(d) + d + HOUR, "0.16.4")
  }
  await fold(env, day(24))
  const jump = { day: "2027-01-13", version: "0.17.1", ids: 60, came_back: 60, accepted: false }
  const held = await readStats(env, day(24))
  assert.deepEqual(held.not_counted.jumps, [jump])
  assert.deepEqual([held.active_24h, held.active_7d, held.active_30d, held.by_version], [82, 82, 82, { "0.17.0": 42, "0.16.4": 40 }])
  assert.equal(held.new_per_week.reduce((sum, w) => sum + w.new, 0), 82)
  assert.equal(db.prepare("SELECT active_24h FROM daily WHERE day = '2027-01-15'").get().active_24h, 82)
  // An upgrade does not bring them in.
  await ask(env, range(100, 160), day(24) + 60, "0.17.2")
  assert.equal((await readStats(env, day(24) + 60)).by_version["0.17.2"], undefined)

  db.exec("UPDATE jumps SET accepted = 1 WHERE day = '2027-01-13' AND version = '0.17.1'")
  const accepted = await readStats(env, day(24) + 60)
  assert.deepEqual([accepted.active_7d, accepted.not_counted.jumps], [142, [{ ...jump, accepted: true }]])
  await fold(env, day(25))
  assert.equal((await readStats(env, day(25))).new_per_week.reduce((sum, w) => sum + w.new, 0), 142)

  // By hand, for a group under the limit: the row of the README. The next run takes it out of the days too.
  db.exec("INSERT INTO jumps (app, day, version, ids) VALUES ('proxcloud', '2027-01-13', '0.16.4', 0)")
  await fold(env, day(26))
  const byHand = await readStats(env, day(26))
  assert.deepEqual([byHand.active_7d, byHand.new_per_week.reduce((sum, w) => sum + w.new, 0)], [102, 102])
  // A day that is left without any goes back to 0.
  db.exec("UPDATE jumps SET accepted = 0")
  await fold(env, day(27))
  assert.equal(db.prepare("SELECT new FROM daily WHERE day = '2027-01-13'").get().new, 0)
})

test("what is a jump follows the usual number of new installations", async () => {
  // 28 days with n new ones a day; 180 on the next day are a jump at 59 a day and none at 60.
  for (const [usual, jumps] of [[59, 1], [60, 0]]) {
    const { db, env } = setup()
    for (const d of range(0, 28)) db.prepare("INSERT INTO daily (app, day, new, active_24h) VALUES ('proxcloud', date(?, 'unixepoch'), ?, 0)").run(T + d * DAY, usual)
    for (const n of range(0, 180)) db.prepare("INSERT INTO installs VALUES ('proxcloud', ?, ?, 0, '0.17.0', '0.17.0', 'helm')").run(String(n), T + 28 * DAY)
    db.prepare("UPDATE installs SET last_seen = first_seen").run()
    await fold(env, T + 29 * DAY)
    assert.equal((await readStats(env, T + 29 * DAY)).not_counted.jumps.length, jumps, `${usual} a day`)
  }
})

test("any other path or method is 404, a database error is 503 without a word", async () => {
  const { env } = setup()
  const now = Math.floor(Date.now() / 1000)
  assert.equal((await worker.fetch(signed(ID, now), env)).status, 204)
  for (const [path, method] of [["/", "GET"], ["/v1/check?method=helm", "GET"], ["/v1/proxcloud/check/", "GET"],
    ["/v1/proxcloud/check?method=helm", "POST"], ["/v1/proxcloud/latest", "POST"], ["/v1/nobody/check", "GET"], ["/v1/nobody/latest", "GET"],
    ["/v1/constructor/check", "GET"], ["/v1/constructor/latest", "GET"], ["/v1/stats", "POST"], ["/v1/installs", "GET"]]) {
    const answer = await worker.fetch(new Request("https://updates.mutex.solutions" + path, { method, headers: { authorization: "Bearer s" } }), env)
    assert.deepEqual([answer.status, await answer.text()], [404, ""], `${method} ${path}`)
  }
  const broken = { ...env, DB: { prepare() { throw new Error("D1_ERROR: a detail") } } }
  for (const asked of [signed(ID, now + 1), statsRequest()]) {
    const answer = await worker.fetch(asked, broken)
    assert.deepEqual([answer.status, await answer.text()], [503, ""])
  }
  // Not deployed completely: no key never means "every signature is good".
  assert.equal((await worker.fetch(signed(ID, now + 2), { ...env, MASTERS: undefined })).status, 503)
  assert.equal((await worker.fetch(signed(ID, now + 2), { ...env, MASTERS: "{}" })).status, 503)
})

test("the answer is the highest stable version, exactly", async () => {
  const { env } = setup()
  let sent
  await refresh(env, async (url, init) => (sent = { url, ...init }, github("v0.16.10", { tag_name: "v0.18.0-rc.1", prerelease: true },
    { tag_name: "v0.18.0", draft: true }, { tag_name: "v0.19.0", prerelease: true }, "v0.17.0", "v0.9.0", "proxcloud-platform-v1.0.0", "v1.0")()))
  assert.equal(sent.url, "https://api.github.com/repos/mutex-solutions/proxcloud/releases?per_page=10")
  assert.deepEqual(sent.headers, { accept: "application/vnd.github+json", "user-agent": "mutex-update-receiver" })
  const answer = await check(request(), env, T)
  assert.deepEqual([answer.status, answer.headers.get("cache-control"), await answer.text()],
    [200, "no-store", '{"version":"0.17.0","url":"https://github.com/mutex-solutions/proxcloud/releases/tag/v0.17.0"}'])
})

test("a patch of an older line, a prerelease or a GitHub failure keeps the stored version", async () => {
  const { db, env } = setup()
  const stored = () => db.prepare("SELECT version FROM release").get()?.version
  await refresh(env, github({ tag_name: "v0.18.0-rc.1", prerelease: true }))
  assert.equal(stored(), undefined)
  await refresh(env, github("v0.17.0"))
  await refresh(env, github("v0.16.11"))
  await refresh(env, github())
  await assert.rejects(refresh(env, async () => new Response("rate limit", { status: 403 })), { message: "GitHub answered 403" })
  assert.equal(stored(), "0.17.0")
  await refresh(env, github("v0.17.10", "v0.17.9"))
  assert.equal(stored(), "0.17.10")
})

test("the daily count gives the same result twice, repairs a missed day and outlives the installations", async () => {
  const { db, env, rows } = setup()
  const day = (d) => ({ ...db.prepare("SELECT day, active_24h, active_7d, active_30d, new FROM daily WHERE app = 'proxcloud' AND day = ?").get(d) })
  await ask(env, [1], T)
  await ask(env, [1, 2], T + DAY)
  // No run on 24 December: the run of the 25th counts the new installation of the 23rd too.
  await fold(env, T + 2 * DAY)
  assert.deepEqual(day("2026-12-23"), { day: "2026-12-23", active_24h: null, active_7d: null, active_30d: null, new: 1 })
  assert.deepEqual(day("2026-12-24"), { day: "2026-12-24", active_24h: 1, active_7d: 1, active_30d: 1, new: 0 })
  const once = await readStats(env, T + 2 * DAY)
  await fold(env, T + 2 * DAY + HOUR)
  assert.deepEqual(await readStats(env, T + 2 * DAY), once)
  // The hourly runs after it leave the day alone: its numbers are those of the first minutes after midnight.
  await ask(env, [2], T + 2 * DAY)
  await fold(env, T + 2 * DAY + 2 * HOUR)
  assert.equal(day("2026-12-24").active_24h, 1)
  await fold(env, T + 3 * DAY)
  assert.equal(day("2026-12-24").new, 1)
  assert.deepEqual((await readStats(env, T + 3 * DAY)).new_per_week, [{ week: "2026-12-21", new: 2 }])

  await fold(env, T + 91 * DAY) // exactly 90 days silent is kept
  assert.equal(rows().length, 2)
  await fold(env, T + 92 * DAY) // the first one is now 91 days silent, the second one 90
  assert.deepEqual(rows().map((r) => r.first_seen), [T + DAY])
  await fold(env, T + 200 * DAY)
  assert.deepEqual(rows(), [])
  const last = await readStats(env, T + 200 * DAY)
  assert.deepEqual(last, { newest: null, active_24h: 0, active_7d: 0, active_30d: 0, new_per_week: last.new_per_week, by_version: {}, by_method: {}, not_counted: NOTHING })
  assert.deepEqual(last.new_per_week.filter((w) => w.new), [{ week: "2026-12-21", new: 2 }])
})

test("a GitHub that does not answer does not undo the daily count", async (t) => {
  const { db, env } = setup()
  t.mock.method(globalThis, "fetch", async () => { throw new TypeError("fetch failed") })
  await check(request(), env, T)
  await assert.rejects(worker.scheduled({ scheduledTime: (T + DAY) * 1000 }, env))
  assert.equal(db.prepare("SELECT count(*) AS n FROM daily WHERE active_24h IS NOT NULL").get().n, 2) // one per app
})

test("two apps share no key, no hash and no limit", async () => {
  const { env, rows } = setup()
  const other = (id, time) => signed(id, time, "0.17.0", "helm", OTHER_MASTER)
  const mine = () => rows().filter((r) => r.app === APP)
  assert.equal(await status(request(), env, T, "other"), 401)
  assert.equal(await status(other(ID, T), env, T), 401)
  assert.deepEqual(rows(), [])
  // The same id in both: two rows, and the hashes do not show that it is one id.
  assert.equal(await status(request(), env, T), 204)
  assert.equal(await status(other(ID, T), env, T, "other"), 204)
  assert.equal(new Set(rows().map((r) => r.id_hash)).size, 2)
  // A flood of the other app stops at its own limit, and becomes a jump of that app only.
  const before = [mine(), await readStats(env, T)]
  for (const n of range(0, 150)) assert.equal(await status(other(install(n), T), env, T, "other"), 204)
  assert.equal(rows().length, 1 + 100)
  assert.deepEqual([mine(), await readStats(env, T)], before)
  await ask(env, [1], T)
  assert.equal(mine().length, 2)
  for (const app of [APP, "other"]) await fold(env, T + DAY, app)
  assert.deepEqual((await readStats(env, T + DAY)).not_counted.jumps, [])
  assert.deepEqual((await readStats(env, T + DAY, "other")).not_counted.jumps.map((j) => j.ids), [100])
})

test("each path has the key, the methods and the blocked versions of its app", async (t) => {
  const { env, rows } = setup()
  t.mock.timers.enable({ apis: ["Date"], now: T * 1000 })
  env.APPS.proxcloud.blocked_versions = ["0.17.1"]
  const send = async (app, master, n, version = "0.17.0", method = "helm") => (await worker.fetch(new Request(
    `https://updates.mutex.solutions/v1/${app}/check?method=${method}`, { headers: signed(install(n), T, version, method, master).headers }), env)).status
  assert.deepEqual([await send(APP, MASTER, 1), await send("other", OTHER_MASTER, 1)], [204, 204])
  assert.deepEqual([await send(APP, OTHER_MASTER, 2), await send("other", MASTER, 2)], [401, 401])
  assert.deepEqual([await send(APP, MASTER, 3, "0.17.0", "compose"), await send("other", OTHER_MASTER, 3, "0.17.0", "compose")], [204, 400])
  assert.deepEqual([await send(APP, MASTER, 4, "0.17.1"), await send("other", OTHER_MASTER, 4, "0.17.1")], [204, 204])
  assert.deepEqual(rows().map((r) => `${r.app} ${r.version} ${r.method}`).sort(),
    ["other 0.17.0 helm", "other 0.17.1 helm", "proxcloud 0.17.0 compose", "proxcloud 0.17.0 helm"])
})

test("the numbers of an app are the same with a crowd in the other one, whose rows stay", async () => {
  const life = async (crowd) => {
    const { db, env } = setup()
    const all = (app) => ["installs", "arrivals", "jumps", "daily"].map((table) => db.prepare(`SELECT * FROM ${table} WHERE app = ?`).all(app).map((r) => ({ ...r })))
    if (crowd) {
      // Many usual days, then new ids on the same days and of the same version, and a jump.
      for (const d of range(1, 29)) db.prepare("INSERT INTO daily (app, day, new) VALUES ('other', date(?, 'unixepoch'), 1000)").run(T - d * DAY)
      for (const n of range(0, 160)) db.prepare("INSERT INTO installs VALUES ('other', ?, ?, ?, '0.17.0', '0.17.0', 'helm')").run(String(n), T + (n % 2) * DAY, T + 2 * DAY)
      db.exec("INSERT INTO jumps (app, day, version, ids) VALUES ('other', '2026-12-24', '0.17.0', 80)")
    }
    const before = all("other")
    // 60 new ones on the first day are a jump, 10 on the second day are not; all of them stay.
    for (const [d, n] of [[0, 60], [1, 70], [2, 70]]) {
      await ask(env, range(0, n), T + d * DAY)
      await fold(env, T + (d + 1) * DAY)
    }
    assert.deepEqual(all("other"), before)
    return [await readStats(env, T + 3 * DAY), all(APP)]
  }
  const alone = await life(false)
  assert.deepEqual([alone[0].active_7d, alone[0].not_counted.jumps.map((j) => [j.ids, j.came_back])], [10, [[60, 60]]])
  assert.deepEqual(await life(true), alone)
})

test("latest needs no header, writes nothing and may be cached", async () => {
  const { db, env } = setup()
  const latest = (app) => worker.fetch(new Request(`https://updates.mutex.solutions/v1/${app}/latest`), env)
  assert.equal((await latest(APP)).status, 204)
  await refresh(env, github("v0.17.0"))
  await refresh(env, github("v1.2.3"), T, "other")
  const before = db.prepare("SELECT total_changes() AS n").get().n
  const answer = await latest(APP)
  assert.deepEqual([answer.status, answer.headers.get("cache-control"), await answer.text()],
    [200, "public, max-age=300", '{"version":"0.17.0","url":"https://github.com/mutex-solutions/proxcloud/releases/tag/v0.17.0"}'])
  assert.deepEqual(await (await latest("other")).json(), { version: "1.2.3", url: "https://github.com/mutex-solutions/other/releases/tag/v1.2.3" })
  assert.equal(db.prepare("SELECT total_changes() AS n").get().n, before)
})

test("healthz is 503 when the releases of an app were not read for a day, or never", async () => {
  const { env } = setup()
  const now = Math.floor(Date.now() / 1000)
  const health = async () => (await worker.fetch(new Request("https://updates.mutex.solutions/v1/healthz"), env)).status
  assert.equal(await health(), 503)
  await refresh(env, github("v0.17.0"), now)
  assert.equal(await health(), 503)
  await refresh(env, github("v1.2.3"), now, "other")
  assert.equal(await health(), 200)
  await refresh(env, github("v0.17.0"), now - DAY - 1)
  // A read that fails does not make it fresh again.
  await assert.rejects(refresh(env, async () => new Response("rate limit", { status: 403 }), now))
  assert.equal(await health(), 503)
  assert.deepEqual((await readStats(env, now)).newest, { version: "0.17.0", checked_at: now - DAY - 1 })
})

test("an app that fails does not hold back the other, and the run still fails", async (t) => {
  for (const [failure, message] of [[() => { throw new TypeError("fetch failed") }, "fetch failed"],
    [() => new Response("rate limit", { status: 403 }), "GitHub answered 403"]]) {
    const { db, env } = setup()
    t.mock.method(globalThis, "fetch", async (url) => (url.includes("/proxcloud/") ? failure() : Response.json([{ tag_name: "v1.2.3" }])))
    await assert.rejects(worker.scheduled({ scheduledTime: T * 1000 }, env), { message })
    assert.deepEqual(db.prepare("SELECT * FROM release").all().map((r) => ({ ...r })), [{ app: "other", version: "1.2.3", checked_at: T }])
  }
})

test("the rows of an app that is no longer counted or served are deleted on time too", async (t) => {
  t.mock.method(globalThis, "fetch", github("v0.17.0"))
  const pushes = { publish: { repository_id: "42", workflow_ref: "w", url_prefix: "https://dl.example.org/" } }
  const counted = setup().env.APPS.other
  for (const [name, left] of Object.entries({ "another app is counted": { other: counted }, "no app is counted": { other: pushes },
    "it only publishes": { proxcloud: pushes }, "no app at all": {} })) {
    const { db, env, rows } = setup()
    const daily = (d) => worker.scheduled({ scheduledTime: (T + d * DAY) * 1000 }, env)
    await ask(env, [1], T)
    env.APPS = left
    await daily(2)
    assert.equal(db.prepare("SELECT count(*) AS n FROM arrivals").get().n, 0, name)
    await daily(90) // exactly 90 days silent is kept
    assert.equal(rows().length, 1, name)
    await daily(91)
    assert.deepEqual(rows(), [], name)
  }
})

test("a GitHub that never answers holds back neither the delete nor the next app", async (t) => {
  const { db, env, rows } = setup()
  await ask(env, [1], T)
  const limit = new AbortController(), waits = []
  t.mock.method(AbortSignal, "timeout", (ms) => (waits.push(ms), limit.signal))
  let left
  t.mock.method(globalThis, "fetch", (url, init) => {
    if (!url.includes("/proxcloud/")) return Response.json([{ tag_name: "v1.2.3" }])
    left = [rows().length, db.prepare("SELECT count(*) AS n FROM arrivals").get().n]
    return new Promise((_, reject) => {
      init.signal?.addEventListener("abort", () => reject(init.signal.reason))
      setImmediate(() => limit.abort(new Error("too slow")))
    })
  })
  await assert.rejects(worker.scheduled({ scheduledTime: (T + 91 * DAY) * 1000 }, env), { message: "too slow" })
  assert.deepEqual(left, [0, 0]) // already while GitHub is asked
  assert.ok(waits.length && waits.every((ms) => ms > 0 && ms <= 5000), String(waits))
  assert.equal(db.prepare("SELECT version FROM release WHERE app = 'other'").get().version, "1.2.3")
})

test("the hourly delete does not read the whole table", () => {
  const plan = setup().db.prepare("EXPLAIN QUERY PLAN DELETE FROM installs WHERE last_seen < 1").all()
  assert.match(plan[0].detail, /^SEARCH installs USING .*INDEX installs_last_seen/)
})

test("the numbers need the token, and show no installation and no group under five", async () => {
  const { db, env } = setup()
  for (const time of [T - DAY, T]) {
    await ask(env, range(0, 5), time, "0.17.0", "helm")
    await ask(env, [5], time, "0.16.0", "compose")
    await ask(env, [6], time, "0.17.1", "compose")
  }
  // Last seen 3, 20 and 40 days ago.
  for (const [n, days] of [[7, 3], [8, 20], [9, 40]]) for (const d of [days + 1, days]) await ask(env, [n], T - d * DAY)
  db.exec("INSERT INTO jumps (app, day, version, ids) VALUES ('proxcloud', '2020-01-01', '0.17.0', 51)")
  for (const wrong of ["", "Bearer", "Bearer x", "s", "Bearer s2"]) {
    const answer = await stats(statsRequest(wrong), env, T)
    assert.deepEqual([answer.status, await answer.text()], [404, ""], wrong)
  }
  assert.equal((await stats(statsRequest("Bearer undefined"), { ...env, STATS_TOKEN: undefined }, T)).status, 404)
  assert.deepEqual(await readStats(env, T), { newest: null, active_24h: 7, active_7d: 8, active_30d: 9, new_per_week: [],
    by_version: { "0.17.0": 7, other: 2 }, by_method: { helm: 7, other: 2 },
    not_counted: { ...NOTHING, jumps: [{ day: "2020-01-01", version: "0.17.0", ids: 51, came_back: 0, accepted: false }] } })
  // Fewer than five that came back are not shown either.
  db.exec("INSERT INTO jumps (app, day, version, ids) VALUES ('proxcloud', '2026-12-22', '0.17.1', 51)")
  assert.equal((await readStats(env, T)).not_counted.jumps[0].came_back, 0)
})

test("no id is kept, and neither the code nor the settings touch an address or a log", async () => {
  const { db, env } = setup()
  await refresh(env, github("v0.17.0"))
  const answers = [await (await check(request(), env, T)).text()]
  await fold(env, T + DAY)
  answers.push(JSON.stringify(await readStats(env, T)))
  const kept = JSON.stringify(["installs", "arrivals", "jumps", "daily", "release"].map((table) => db.prepare(`SELECT * FROM ${table}`).all()))
  assert.ok(kept.includes(ID_HASH))
  assert.ok(!kept.includes(ID) && !kept.includes(NONCE) && !kept.includes(TOKEN), kept)
  for (const answer of answers) assert.ok(!answer.includes(ID) && !answer.includes(ID_HASH), answer)

  const code = read("worker.mjs").toLowerCase()
  for (const word of ["console.", "cf-connecting-ip", "x-forwarded-for", "x-real-ip", "request.cf", '("user-agent")']) assert.ok(!code.includes(word), word)
  const settings = read("wrangler.toml")
  assert.match(settings, /^\[observability\]\nenabled = false$/m)
  assert.match(settings, /^workers_dev = false$/m)
  assert.match(settings, /^preview_urls = false$/m)
  assert.doesNotMatch(settings, /logpush|tail_consumers/)
})

// Publishing: the token GitHub signs for a job, made here with a key of the test.
const [GITHUB, STRANGER] = [0, 1].map(() => generateKeyPairSync("rsa", { modulusLength: 2048 }))
const PREFIX = "https://dl.example.org/pushed/"
const WORKFLOW = "mutex-solutions/pushed/.github/workflows/publish-update.yml@refs/heads/main"
const CLAIMS = { iss: "https://token.actions.githubusercontent.com", aud: "https://updates.mutex.solutions", nbf: T, exp: T + 1,
  repository_id: "42", workflow_ref: WORKFLOW }
const part = (value) => Buffer.from(JSON.stringify(value)).toString("base64url")
const token = (claims = {}, header = {}, sign = (data) => createSign("RSA-SHA256").update(data).sign(GITHUB.privateKey)) => {
  const data = `${part({ alg: "RS256", typ: "JWT", kid: "k1", ...header })}.${part({ ...CLAIMS, ...claims })}`
  return `${data}.${Buffer.from(sign(data)).toString("base64url")}`
}
const keyList = (kid = "k1") => Response.json({ keys: [{ kid: "k0", kty: "EC" }, { ...GITHUB.publicKey.export({ format: "jwk" }), kid, alg: "RS256", use: "sig" }] })
const good = (version, more = {}) => ({ version, url: `${PREFIX}${version}`, ...more })
const put = (bearer, body, app = "pushed") => new Request(`https://updates.mutex.solutions/v1/${app}/release`,
  { method: "PUT", headers: bearer ? { authorization: `Bearer ${bearer}` } : {}, body: typeof body === "string" ? body : JSON.stringify(body) })
let copies = 0
// A Worker of its own for each test, because the key list is kept in memory. counted: also has a method and a master key.
async function pushing({ keys = async () => keyList(), counted = false } = {}) {
  const { publish } = await import(`./worker.mjs?copy=${++copies}`)
  const entry = (repository_id, url_prefix) => ({ publish: { repository_id, workflow_ref: WORKFLOW, url_prefix } })
  const box = setup()
  Object.assign(box.env.APPS, { pushed: { ...entry("42", PREFIX), ...(counted && { methods: ["helm"], blocked_versions: [] }) },
    second: entry("43", "https://dl.example.org/second/") })
  box.env.MASTERS = JSON.stringify({ proxcloud: MASTER, other: OTHER_MASTER, ...(counted && { pushed: "aa".repeat(32) }) })
  const send = async (bearer, body, app = "pushed", now = T) => (await publish(put(bearer, body, app), box.env, app, now, keys)).status
  const stored = () => box.db.prepare("SELECT * FROM published").all().map((r) => ({ ...r }))
  return { ...box, send, stored, publish }
}

test("only the token of the app's own workflow publishes", async () => {
  const { send, stored } = await pushing()
  const signature = token().split(".")[2]
  const refused = {
    "no token": "", "no token of this kind": "a.b.c", "no signature": token().replace(/[^.]+$/, ""), "a broken signature": token().replace(/[^.]+$/, "AAAAA"),
    "another audience": token({ aud: "https://github.com/mutex-solutions" }), "a list of audiences": token({ aud: [CLAIMS.aud] }),
    "another issuer": token({ iss: "https://token.actions.example.org" }),
    "expired": token({ exp: T }), "no expiry": token({ exp: undefined }), "not valid yet": token({ nbf: T + 1 }), "no start": token({ nbf: undefined }),
    "another repository": token({ repository_id: "43" }), "a repository id that is a number": token({ repository_id: 42 }),
    "another workflow": token({ workflow_ref: WORKFLOW.replace("publish-update", "test") }),
    "another branch": token({ workflow_ref: WORKFLOW.replace("main", "dev") }), "a tag": token({ workflow_ref: WORKFLOW.replace("heads", "tags") }),
    "a key GitHub does not have": token({}, { kid: "k2" }), "no key named": token({}, { kid: undefined }), "a key of another type": token({}, { kid: "k0" }),
    "signed by a stranger": token({}, {}, (data) => createSign("RSA-SHA256").update(data).sign(STRANGER.privateKey)),
    "alg none": token({}, { alg: "none" }), "alg none, not signed": token({}, { alg: "none" }, () => ""),
    "alg HS256 with the public key": token({}, { alg: "HS256" }, (data) => createHmac("sha256", GITHUB.publicKey.export({ type: "spki", format: "pem" })).update(data).digest()),
    "the claims of another token": `${part({ alg: "RS256", kid: "k1" })}.${part({ ...CLAIMS, exp: T + 9 })}.${signature}`,
  }
  for (const [name, bearer] of Object.entries(refused)) assert.equal(await send(bearer, good("1.4.0")), 401, name)
  // A good token of one app is worth nothing for another, and an app that is read from GitHub takes no push.
  assert.equal(await send(token(), { version: "1.4.0", url: "https://dl.example.org/second/1.4.0" }, "second"), 401)
  assert.equal(await send(token(), good("1.4.0"), "proxcloud"), 404)
  assert.deepEqual(stored(), [])
  assert.equal(await send(token(), good("1.4.0")), 204)
  assert.deepEqual(stored(), [{ app: "pushed", version: "1.4.0", body: JSON.stringify(good("1.4.0")), set_at: T }])
})

test("a published version has the four fields, and a url under the prefix of the app", async () => {
  const { send, stored } = await pushing()
  for (const body of ["", "null", "[]", "{", "1", '"1.4.0"', { version: "1.4.0" }, { url: `${PREFIX}1` }, good("v1.4.0"), good("1.4"), good("1.4.0-rc.1"), good("1.04.0"),
    good("1.4.0", { version: 1 }), good("1.4.0", { url: 1 }), good("1.4.0", { url: "" }), good("1.4.0", { url: "https://evil.example/pushed/1" }),
    good("1.4.0", { url: "http://dl.example.org/pushed/1" }), good("1.4.0", { url: "https://dl.example.org/pushed" }), good("1.4.0", { url: `${PREFIX}../second/1` }),
    good("1.4.0", { url: `${PREFIX}%2e%2e/second/1` }), good("1.4.0", { url: `${PREFIX}a b` }), good("1.4.0", { url: `${PREFIX}1\n` }),
    good("1.4.0", { notes: 1 }), good("1.4.0", { notes: null }), good("1.4.0", { rollback: "true" }), good("1.4.0", { min_version: "1.0.0" }),
    '{"version":"1.4.0","url":"https://dl.example.org/pushed/1","__proto__":{}}']) {
    assert.equal(await send(token(), body), 400, JSON.stringify(body))
  }
  // 4096 bytes, not letters.
  const rest = JSON.stringify(good("1.4.0", { notes: "" })).length
  assert.equal(await send(token(), good("1.4.0", { notes: "n".repeat(4097 - rest) })), 400)
  assert.equal(await send(token(), good("1.4.0", { notes: "\u00e9".repeat(2100) })), 400)
  assert.deepEqual(stored(), [])
  assert.equal(await send(token(), good("1.4.0", { notes: "n".repeat(4096 - rest) })), 204)
})

test("a lower version needs rollback", async () => {
  const { env, send, stored, publish } = await pushing()
  const put1 = async (version, more) => [await send(token(), good(version, more)), stored()[0].version]
  assert.deepEqual(await put1("1.4.0"), [204, "1.4.0"])
  assert.deepEqual(await put1("1.3.9"), [409, "1.4.0"])
  assert.deepEqual(await put1("1.3.9", { rollback: false }), [409, "1.4.0"])
  assert.deepEqual(await put1("1.4.0", { notes: "again" }), [204, "1.4.0"])
  assert.equal(stored()[0].body, JSON.stringify(good("1.4.0", { notes: "again" })))
  assert.deepEqual(await put1("1.10.0"), [204, "1.10.0"])
  assert.deepEqual(await put1("1.4.0", { rollback: true }), [204, "1.4.0"])
  assert.equal(stored()[0].body, JSON.stringify(good("1.4.0"))) // rollback is an order, not a part of the answer
  // Two at once: 1.6.0 is stored after 1.5.0 was compared with 1.4.0.
  const prepare = (sql) => {
    const statement = env.DB.prepare(sql)
    if (!sql.startsWith("SELECT version")) return statement
    return { bind: (...args) => ({ first: async () => {
      const row = await statement.bind(...args).first()
      await send(token(), good("1.6.0"))
      return row
    } }) }
  }
  const late = await publish(put(token(), good("1.5.0")), { ...env, DB: { prepare } }, "pushed", T, async () => keyList())
  assert.deepEqual([late.status, stored()[0].version], [409, "1.6.0"])
})

test("GitHub's keys are asked for once in ten minutes, and never for a stranger", async () => {
  let asked = [], kid = "k1"
  const { send } = await pushing({ keys: async (url) => (asked.push(url), keyList(kid)) })
  for (const bearer of ["", token({ repository_id: "43" }), token({ exp: T }), token({}, { alg: "none" })]) assert.equal(await send(bearer, good("1.4.0")), 401)
  assert.deepEqual(asked, [])
  for (const _ of range(0, 3)) assert.equal(await send(token({}, { kid: "k9" }), good("1.4.0")), 401)
  assert.equal(await send(token({ exp: T + 700 }), good("1.4.0"), "pushed", T + 599), 204)
  assert.deepEqual(asked, ["https://token.actions.githubusercontent.com/.well-known/jwks"])
  // GitHub changed its keys: the old one is refused, the new one works.
  kid = "k2"
  assert.equal(await send(token({ exp: T + 700 }), good("1.4.0"), "pushed", T + 600), 401)
  assert.equal(await send(token({ exp: T + 700 }, { kid }), good("1.4.0"), "pushed", T + 601), 204)
  assert.equal(asked.length, 2)
})

test("without a good key list nothing is published: 503, and the next request asks again", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: T * 1000 })
  let keys
  t.mock.method(globalThis, "fetch", (...args) => keys(...args))
  const { env, stored } = await pushing()
  const { default: fresh } = await import(`./worker.mjs?copy=${++copies}`)
  const send = async () => {
    const answer = await fresh.fetch(put(token(), good("1.4.0")), env)
    return [answer.status, await answer.text()]
  }
  // The first one answers only as long as nobody gives up; the Worker does so after five seconds at most.
  const waits = []
  t.mock.method(AbortSignal, "timeout", (ms) => (waits.push(ms), AbortSignal.abort()))
  for (const [name, failure] of Object.entries({
    "too slow": async (url, init) => (init?.signal?.throwIfAborted(), keyList()), "no answer": async () => { throw new TypeError("fetch failed") },
    "500 with a list": async () => new Response(keyList().body, { status: 500 }), "no JSON": async () => new Response("<html>"),
    "no list": async () => Response.json({}), "an empty list": async () => Response.json({ keys: [] }),
  })) {
    keys = failure
    assert.deepEqual(await send(), [503, ""], name)
  }
  assert.ok(waits.length && waits.every((ms) => ms > 0 && ms <= 5000), String(waits))
  assert.deepEqual(stored(), [])
  keys = async () => keyList()
  assert.deepEqual(await send(), [204, ""])
  // The list it has is ten minutes old, and GitHub does not answer: the old list is not good for longer.
  t.mock.timers.setTime((T + 600) * 1000)
  keys = async () => new Response(null, { status: 500 })
  const later = await fresh.fetch(put(token({ exp: T + 700 }), good("1.5.0")), env)
  assert.deepEqual([later.status, stored()[0].version], [503, "1.4.0"])
})

test("a published version is what latest, check and the numbers show", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: T * 1000 })
  t.mock.method(globalThis, "fetch", async () => keyList())
  const { env, rows } = await pushing({ counted: true })
  const get = (path) => worker.fetch(new Request(`https://updates.mutex.solutions/v1/${path}`), env)
  const daily = () => worker.fetch(new Request("https://updates.mutex.solutions/v1/pushed/check?method=helm",
    { headers: signed(install(1), T, "1.3.0", "helm", "aa".repeat(32)).headers }), env)
  assert.equal((await get("pushed/latest")).status, 204)
  const sent = good("1.4.0", { notes: "Faster." })
  assert.equal((await worker.fetch(put(token(), sent), env)).status, 204)
  const latest = await get("pushed/latest")
  assert.deepEqual([latest.status, latest.headers.get("cache-control"), latest.headers.get("content-type"), await latest.text()],
    [200, "public, max-age=300", "application/json", JSON.stringify(sent)])
  const answer = await daily()
  assert.deepEqual([answer.status, answer.headers.get("cache-control"), await answer.json()], [200, "no-store", sent])
  assert.deepEqual(rows().map((r) => r.app), ["pushed"])
  assert.deepEqual((await readStats(env, T, "pushed")).newest, { version: "1.4.0", set_at: T })
  // The workflow to copy reads it back past any cache, under an address of its own.
  assert.match(read("README.md"), /"\$SERVICE\/latest\?run=\$GITHUB_RUN_ID"/)
  assert.deepEqual(await (await get("pushed/latest?run=1")).json(), sent)
  assert.equal((await get("second/latest")).status, 204)
  // Nothing else takes a PUT, and release takes nothing else.
  for (const [path, method] of [["pushed/release", "GET"], ["pushed/release", "POST"], ["pushed/latest", "PUT"], ["pushed/check", "PUT"], ["stats", "PUT"],
    ["healthz", "PUT"], ["nobody/release", "PUT"], ["constructor/release", "PUT"], ["proxcloud/release", "PUT"]]) {
    const refused = await worker.fetch(new Request(`https://updates.mutex.solutions/v1/${path}`, { method, headers: { authorization: `Bearer ${token()}` } }), env)
    assert.equal(refused.status, 404, `${method} ${path}`)
  }
})

test("an app without methods is not counted, and one that pushes is not read from GitHub", async (t) => {
  const { db, env, rows } = await pushing()
  const asked = []
  t.mock.method(globalThis, "fetch", async (url) => (asked.push(url), Response.json([{ tag_name: "v1.2.3" }])))
  assert.equal(await status(signed(ID, T), env, T, "pushed"), 404)
  assert.deepEqual(rows(), [])
  const now = Math.floor(Date.now() / 1000)
  await worker.scheduled({ scheduledTime: now * 1000 }, env)
  assert.deepEqual(asked.map((url) => url.split("/")[5]), ["proxcloud", "other"])
  assert.deepEqual(db.prepare("SELECT DISTINCT app FROM daily ORDER BY app").all().map((r) => r.app), ["other", "proxcloud"])
  // The watcher waits for no app that pushes.
  assert.equal((await worker.fetch(new Request("https://updates.mutex.solutions/v1/healthz"), env)).status, 200)
})
