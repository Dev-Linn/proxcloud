import { expect, test, type Page } from "@playwright/test"

// The page of a resource the API does not know, on the production build: it shows the API's error instead of loading
// for ever. A page that has loaded stays when a later refresh fails. The session and the API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }
const at = { serviceId: "svc", region: "r1" }

// row: what GET /project/p1/cloud/r1 answers first; it answers 502 after fail(), and 404 without a row.
async function open(page: Page, path: string, row?: object) {
  let failed = 0, failing = false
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
    if (path.startsWith("/project/p1/resource?")) return ok([])
    if (row && path === "/project/p1/cloud/r1/action") return ok({ result: [{ id: "rule-1", direction: "ingress", protocol: "tcp", port_range: "22" }] })
    if (row && path === "/project/p1/cloud/r1") {
      if (!failing) return ok({ id: "r1", ...at, projectId: "p1", externalId: "ext-1", ...row })
      failed++
      return refuse(502, "The compute backend is unavailable")
    }
    return refuse(404, "Resource not found")
  })
  await page.goto(`/p/p1/${path}/r1`)
  return { fail: () => { failing = true }, failed: () => failed }
}

const title = (page: Page, name: string) => page.getByRole("heading", { level: 1, name, exact: true })

for (const [path, name] of [["networks", "Network"], ["servers", "Server"], ["security-groups", "Security group"]] as const) {
  test(`${path}: the page of an unknown id shows the API's error`, async ({ page }) => {
    await open(page, path)
    await expect(title(page, name)).toBeVisible({ timeout: 15_000 })
    await expect(page.getByText("Resource not found", { exact: true })).toBeVisible()
    await expect(page.locator('main [data-slot="skeleton"]')).toHaveCount(0)
  })
}

// The query asks twice before it gives up, so the page has the error shortly after the second refusal.
test("servers: a loaded page stays when a refresh fails", async ({ page }) => {
  const api = await open(page, "servers", { type: "SERVER", data: { server: { name: "web-1", status: "BUILD" } } })
  await expect(title(page, "web-1")).toBeVisible({ timeout: 15_000 })
  api.fail()
  await expect.poll(api.failed, { timeout: 15_000 }).toBeGreaterThanOrEqual(2)
  await page.waitForTimeout(500)
  await expect(title(page, "web-1")).toBeVisible()
})

test("security-groups: a loaded page stays when a refresh fails", async ({ page }) => {
  const api = await open(page, "security-groups", { type: "SECURITY_GROUP", data: { securityGroup: { id: "ext-1", name: "web" } } })
  await expect(title(page, "web")).toBeVisible({ timeout: 15_000 })
  api.fail()
  await page.getByRole("button", { name: "Delete rule" }).click()
  await page.getByRole("dialog").getByRole("button", { name: "Delete rule" }).click()
  await expect.poll(api.failed, { timeout: 15_000 }).toBeGreaterThanOrEqual(2)
  await page.waitForTimeout(500)
  await expect(title(page, "web")).toBeVisible()
})
