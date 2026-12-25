import { expect, test, type Page } from "@playwright/test"

// The page of a resource the API does not know, on the production build: it shows the API's error instead of loading
// for ever, also when a later refresh says that the resource is gone. Any other failed refresh leaves the loaded page, and
// a page without a connection waits. The session and the API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }
const REFUSAL: Record<number, string> = { 403: "Access denied", 404: "Resource not found", 500: "internal.error" }
const at = { serviceId: "svc", region: "r1" }

type Row = { type: string; data: object }
// rows: the resources by id; one that is not in it is a 404. After fail(status) every read of one is refused with it.
async function open(page: Page, url: string, rows: Record<string, Row> = {}, rules: object[] = []) {
  let failing = 0
  const row = (id: string) => ({ id, ...at, projectId: "p1", externalId: `ext-${id}`, ...rows[id] })
  await page.addInitScript(([key, user]) => { sessionStorage.setItem(key, user) }, [
    `oidc.user:${ISSUER}:proxcloud-ui`,
    JSON.stringify({ access_token: "at", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600, profile: { sub: "u-1", email: "pat@example.com" } }),
  ])
  await page.route(`${ISSUER}/**`, (route) => route.fulfill({ status: 404, headers: CORS }))
  await page.route(`${API}/**`, async (route) => {
    const request = route.request(), path = request.url().slice(API.length)
    const ok = (data: unknown) => route.fulfill({ headers: CORS, json: { data } })
    const refuse = (status: number, message: string) => route.fulfill({ status, headers: CORS, json: { errors: { code: status, message } } })
    if (request.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    if (path === "/user") return ok({ id: "u-1", sub: "u-1", email: "pat@example.com" })
    if (path === "/project") return ok([{ id: "p1", name: "p1", status: "ENABLED", services: [at] }])
    if (path === "/project/p1") return ok({ id: "p1", name: "p1", status: "ENABLED", services: [at] })
    if (path === "/init/p1") return ok({ id: "p1", menu: { items: { compute: { enabled: true }, network: { enabled: true } } }, features: {} })
    if (path === "/project/p1/resource-types") return ok([{ ...at, provider: "pve", resourceTypes: ["SERVER", "NETWORK", "SECURITY_GROUP"] }])
    if (path.startsWith("/project/p1/resource?")) {
      const type = new URLSearchParams(path.split("?")[1]).get("type")
      return ok(Object.keys(rows).filter((id) => rows[id].type === type).map(row))
    }
    const [, id, action] = path.match(/^\/project\/p1\/cloud\/(\w+)(\/action)?$/) ?? []
    if (rows[id] && action) return ok({ result: rules })
    if (rows[id]) return failing ? refuse(failing, REFUSAL[failing]) : ok(row(id))
    return refuse(404, "Resource not found")
  })
  await page.goto(`/p/p1/${url}`)
  return { fail: (status: number) => { failing = status } }
}

const title = (page: Page, name: string) => page.getByRole("heading", { level: 1, name, exact: true })

const refusal = (page: Page, status: number) => page.getByText(REFUSAL[status], { exact: true })
const skeleton = (page: Page) => page.locator('main [data-slot="skeleton"]')

// Until the page's own query is in this state. The query is found through the React tree, as in e2e/functions.spec.ts:
// a page that rightly stays as it was shows nothing to wait for.
async function queryIs(page: Page, id: string, status: string, fetchStatus: string) {
  await page.waitForFunction(([id, status, fetchStatus]) => {
    const root = document.getElementById("root") as unknown as Record<string, unknown>
    type Fiber = { memoizedProps?: { client?: any }; child?: Fiber; sibling?: Fiber }
    const find = (f?: Fiber): any => f && (f.memoizedProps?.client?.getQueryCache ? f.memoizedProps.client : find(f.child) ?? find(f.sibling))
    const client = find(root[Object.keys(root).find((k) => k.startsWith("__reactContainer$"))!] as Fiber)
    const state = client.getQueryState(["cloud-resource", "p1", id])
    return state?.status === status && state.fetchStatus === fetchStatus
  }, [id, status, fetchStatus], { timeout: 15_000 })
}

// Until the query has given up (it asks twice) and the page has rendered that.
async function refreshFailed(page: Page) {
  await queryIs(page, "r1", "error", "idle")
  // The query tells the page in a timeout of 0 set before this one.
  await page.evaluate(() => new Promise((done) => setTimeout(() => requestAnimationFrame(done))))
}

for (const [path, name] of [["networks", "Network"], ["servers", "Server"], ["security-groups", "Security group"]] as const) {
  test(`${path}: the page of an unknown id shows the API's error`, async ({ page }) => {
    await open(page, `${path}/r1`)
    await expect(title(page, name)).toBeVisible({ timeout: 15_000 })
    await expect(refusal(page, 404)).toBeVisible()
    await expect(skeleton(page)).toHaveCount(0)
  })
}

const server = (name: string, status: string): Row => ({ type: "SERVER", data: { server: { name, status } } })
const group = (name: string): Row => ({ type: "SECURITY_GROUP", data: { securityGroup: { name } } })
const rule = { id: "rule-1", direction: "ingress", protocol: "tcp", port_range: "22" }

// The page of a server that is being created reads it again by itself; the page of a group does after a change of its rules.
for (const [path, name, row, refresh] of [
  ["servers", "Server", server("web", "BUILD"), async () => {}],
  ["security-groups", "Security group", group("web"), async (page: Page) => {
    await page.getByRole("button", { name: "Delete rule" }).click()
    await page.getByRole("dialog").getByRole("button", { name: "Delete rule" }).click()
  }],
] as const) {
  test(`${path}: a loaded page shows the API's error once the resource is gone`, async ({ page }) => {
    const api = await open(page, `${path}/r1`, { r1: row }, [rule])
    await expect(title(page, "web")).toBeVisible({ timeout: 15_000 })
    api.fail(404)
    await refresh(page)
    await refreshFailed(page)
    await expect(refusal(page, 404)).toBeVisible()
    await expect(title(page, name)).toBeVisible()
  })

  for (const status of [403, 500]) {
    test(`${path}: a loaded page stays when a refresh answers ${status}`, async ({ page }) => {
      const api = await open(page, `${path}/r1`, { r1: row }, [rule])
      await expect(title(page, "web")).toBeVisible({ timeout: 15_000 })
      api.fail(status)
      await refresh(page)
      await refreshFailed(page)
      await expect(title(page, "web")).toBeVisible()
      await expect(refusal(page, status)).toHaveCount(0)
    })
  }
}

// 16 seconds hold three turns of the 5 second timer with which the page of a server that is being created asks again.
test("servers: a server that is gone does not come back when the API fails after that", async ({ page }) => {
  await page.clock.install()
  const api = await open(page, "servers/r1", { r1: server("web", "BUILD") })
  await expect(title(page, "web")).toBeVisible({ timeout: 15_000 })
  api.fail(404)
  await page.clock.runFor(16_000)
  await expect(refusal(page, 404)).toBeVisible()
  api.fail(500)
  await page.clock.runFor(16_000)
  await refreshFailed(page)
  await expect(title(page, "Server")).toBeVisible()
  await expect(refusal(page, 404)).toBeVisible()
})

test("servers: the page of a server that is being created goes on asking after another failure", async ({ page }) => {
  await page.clock.install()
  const rows = { r1: server("web", "BUILD") }
  const api = await open(page, "servers/r1", rows)
  await expect(title(page, "web")).toBeVisible({ timeout: 15_000 })
  api.fail(500)
  await page.clock.runFor(16_000)
  await refreshFailed(page)
  rows.r1 = server("web-ready", "ACTIVE")
  api.fail(0)
  await page.clock.runFor(16_000)
  await expect(title(page, "web-ready")).toBeVisible()
})

// The query library knows the connection only from the browser's events. On a machine without a network (a container
// with only a loopback interface) the browser is offline from its start, setOffline changes nothing and sends no event.
async function setConnection(page: Page, event: "online" | "offline") {
  await page.context().setOffline(event === "offline")
  await page.evaluate((name) => { window.dispatchEvent(new Event(name)) }, event)
}

// Without a connection the read has not started: no data and no error, which must not read as a resource that is gone.
test("servers: a page opened without a connection waits for it", async ({ page }) => {
  await open(page, "servers", { r1: server("web", "ACTIVE") })
  const link = page.getByRole("link", { name: "web", exact: true })
  await expect(link).toBeVisible({ timeout: 15_000 })
  await setConnection(page, "offline")
  await link.click()
  await queryIs(page, "r1", "pending", "paused")
  await expect(title(page, "Server")).toBeVisible()
  await expect(skeleton(page)).not.toHaveCount(0)
  await setConnection(page, "online")
  await expect(title(page, "web")).toBeVisible()
})

test("security-groups: a page opened without a connection waits for it", async ({ page }) => {
  await open(page, "security-groups/r1", { r1: group("web"), r2: group("db") }, [{ ...rule, remote_group_id: "ext-r2" }])
  const link = page.getByRole("link", { name: "servers of db", exact: true })
  await expect(link).toBeVisible({ timeout: 15_000 })
  await setConnection(page, "offline")
  await link.click()
  await queryIs(page, "r2", "pending", "paused")
  await expect(title(page, "Security group")).toBeVisible()
  await expect(skeleton(page)).not.toHaveCount(0)
  await setConnection(page, "online")
  await expect(title(page, "db")).toBeVisible()
})
