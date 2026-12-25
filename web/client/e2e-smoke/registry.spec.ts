import { expect, test, type Page } from "@playwright/test"

// The container registry's page on the production build: it is there only where /init says that the site has a registry,
// and the secret of a token is on the page once. The session and the API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }
const at = { serviceId: "svc", region: "r1" }
const SECRET = `pcr_${"0a".repeat(20)}`

// failing: the status of a call that is not to be answered. It may hold the call first.
type Failing = (call: string) => number | undefined | Promise<number | undefined>
async function open(page: Page, registry: object | undefined, path = "/p/p1/registry", failing: Failing = () => undefined, others: Record<string, unknown> = {}) {
  const asked: string[] = []
  await page.addInitScript(([key, user]) => { sessionStorage.setItem(key, user) }, [
    `oidc.user:${ISSUER}:proxcloud-ui`,
    JSON.stringify({ access_token: "at", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600, profile: { sub: "u-1", email: "pat@example.com" } }),
  ])
  await page.route(`${ISSUER}/**`, (route) => route.fulfill({ status: 404, headers: CORS }))
  const token = { id: "t1", name: "ci-runner-of-the-orders-team", hint: "pcr_0a0a…0a0a", push: true, createdAt: "2026-01-01T00:00:00Z", expiresAt: "2027-01-01T00:00:00Z", lastUsedAt: "2026-02-01T00:00:00Z" }
  const answers: Record<string, unknown> = {
    "GET /user": { id: "u-1", sub: "u-1", email: "pat@example.com" },
    "GET /project": [{ id: "p1", name: "p1", status: "ENABLED", services: [at] }],
    "GET /project/p1": { id: "p1", name: "p1", status: "ENABLED", services: [at] },
    "GET /project/p1/service": [{ id: "svc", type: "CLOUD", status: "PUBLIC", provider: "proxmox" }],
    "GET /project/p1/resource-types": [{ ...at, provider: "proxmox", resourceTypes: ["SERVER"] }],
    "POST /project/p1/init": {},
    "GET /init/p1": { id: "p1", menu: { items: { compute: { enabled: true, newMenuItem: false }, ...(registry ? { registry } : {}) } } },
    "GET /project/p1/registry": { host: "registry.example.com", prefix: "p1", state: "READY", usedBytes: 0, quotaGiB: 10 },
    "GET /project/p1/registry/repositories": [],
    "GET /project/p1/registry/tags": [{ name: "1.0", digest: `sha256:${"a".repeat(64)}`, sizeBytes: 1024, createdAt: "2026-01-01T00:00:00Z" }],
    "DELETE /project/p1/registry/tags": { imageDeleted: false, cleanupPending: true },
    "GET /project/p1/registry/tokens": [token],
    "POST /project/p1/registry/tokens": { ...token, token: SECRET },
    "POST /project/p1/resource": [{ id: "row-1", externalId: "pc-c-1", type: "KUBERNETES_CLUSTER", data: { cluster: { name: "prod" } } }],
    "POST /project/p1/registry/cluster-access": { namespace: "shop", secretName: "proxcloud-registry", tokenId: "t2", tokenName: "prod / shop" },
    ...others,
  }
  await page.route(`${API}/**`, async (route) => {
    const call = `${route.request().method()} ${route.request().url().slice(API.length).split("?")[0]}`
    if (call.startsWith("OPTIONS")) return route.fulfill({ status: 204, headers: CORS })
    asked.push(call)
    const status = await failing(call)
    if (status) return route.fulfill({ status, headers: CORS, json: { errors: { code: status, message: "try again" } } })
    const data = answers[call]
    return data ? route.fulfill({ headers: CORS, json: { data } }) : route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })
  await page.goto(path)
  return asked
}
const entry = (page: Page) => page.getByRole("link", { name: "Container registry", exact: true })

for (const [site, item, path] of [
  ["a site without a registry", undefined],
  ["a site without a registry, its address in other letters", undefined, "/p/p1/Registry"],
  ["a site without a registry, its address escaped", undefined, "/p/p1/%72egistry/"],
  ["a site whose own menu has a link called Registry", { enabled: true, newMenuItem: true, displayName: "Registry", url: "https://images.example.com" }],
] as const) {
  test(`${site}: no menu entry, no page, no call`, async ({ page }) => {
    const asked = await open(page, item, path)
    await expect(page.getByText("Container registry is not available in this project")).toBeVisible()
    await expect(page.getByRole("link", { name: "Servers", exact: true })).toBeVisible()
    await expect(entry(page)).toHaveCount(0)
    expect(asked).toContain("GET /init/p1")
    expect(asked.filter((c) => c.includes("/registry"))).toEqual([])
  })
}

test("the menu cannot be read: no entry and no call, but nothing is said about the operator, and Retry brings the page", async ({ page }) => {
  let down = true
  const asked = await open(page, { enabled: true, newMenuItem: false }, undefined, (call) => (down && call === "GET /init/p1" ? 503 : undefined))
  await expect(page.getByText("This project's menu could not be loaded")).toBeVisible()
  await expect(page.getByText(/not available|your operator/)).toHaveCount(0)
  await expect(page.getByRole("link", { name: "Servers", exact: true })).toBeVisible()
  await expect(entry(page)).toHaveCount(0)
  expect(asked.filter((c) => c.includes("/registry"))).toEqual([])

  down = false
  await page.getByRole("button", { name: "Retry" }).click()
  await expect(entry(page)).toBeVisible()
  await expect(page.getByText("No repositories yet")).toBeVisible()
})

// POST /project/{id}/init attaches a new project, and the registry answers 404 until then.
for (const late of [false, true]) {
  test(`a new project, opened while it is being attached: nothing is said about the operator, and the page comes by itself${late ? ", also when the last 404 arrives after the attach" : ""}`, async ({ page }) => {
    let attached = false
    let attach = () => {}
    const init = new Promise<void>((done) => { attach = done })
    let release = () => {}
    const afterAttach = new Promise<void>((done) => { release = done })
    const asked = await open(page, { enabled: true, newMenuItem: false }, "/p/p1", async (call) => {
      if (call === "POST /project/p1/init") return void (await init)
      if (!call.includes("/registry") || attached) return undefined
      if (late && asks() > 1) await afterAttach
      return 404
    })
    const asks = () => asked.filter((c) => c === "GET /project/p1/registry").length
    await entry(page).click()
    await expect.poll(asks).toBe(2) // the call and its one retry
    if (!late) await expect(page.getByText("Loading container registry")).toBeVisible()
    await expect(page.getByText(/not available|your operator/)).toHaveCount(0)

    attached = true
    attach()
    if (late) {
      await expect.poll(() => asked.filter((c) => c === "GET /init/p1").length).toBeGreaterThan(1) // the init is done
      release()
    }
    await expect(page.getByText("No repositories yet")).toBeVisible()
    await expect(page.getByText(/not available|Could not load/)).toHaveCount(0)
  })
}

// Billing that is missing ends the call with 409, and the operator has nothing to do with it.
test("a new project whose set-up was refused: the page names no cause that a 404 does not prove", async ({ page }) => {
  await open(page, { enabled: true, newMenuItem: false }, undefined, (call) =>
    call === "POST /project/p1/init" ? 409 : call.includes("/registry") ? 404 : undefined)
  await expect(page.getByText("It is not set up for this project. If it should be, ask your operator.")).toBeVisible()
  await expect(page.getByText("has not enabled")).toHaveCount(0)
})

test("a site with a registry: the tokens fit their columns, and a new one is shown once", async ({ page }) => {
  await open(page, { enabled: true, newMenuItem: false })
  await expect(entry(page)).toBeVisible()
  await expect(page.getByText("No repositories yet")).toBeVisible()
  await page.getByRole("tab", { name: "Access tokens" }).click()
  const row = page.getByRole("row", { name: /ci-runner/ })
  await expect(row).toBeVisible()
  await page.evaluate(() => document.fonts.ready)
  expect(await row.getByRole("cell").evaluateAll((cells) => cells.filter((c) => c.scrollWidth > c.clientWidth + 1).map((c) => c.textContent))).toEqual([])

  await page.getByRole("button", { name: "New access token" }).click()
  await page.getByLabel("Name", { exact: true }).fill("laptop")
  await page.getByRole("button", { name: "Create token" }).click()
  await expect(page.getByLabel("Access token", { exact: true })).toHaveValue(SECRET)
  await page.getByRole("button", { name: "Done" }).click()
  await expect(page.getByRole("dialog")).toHaveCount(0)
  expect(await page.content()).not.toContain(SECRET)
})

test("use in cluster: the only cluster is chosen, its id and the namespace are sent, and the pod's lines are shown", async ({ page }) => {
  await open(page, { enabled: true, newMenuItem: false })
  await page.getByRole("tab", { name: "Access tokens" }).click()
  await page.getByRole("button", { name: "Use in cluster" }).click()
  await expect(page.getByLabel("Cluster", { exact: true })).toHaveText("prod (pc-c-1)")
  await page.getByLabel("Namespace", { exact: true }).fill(" shop ")
  const sent = page.waitForRequest((r) => r.method() === "POST" && r.url().endsWith("/registry/cluster-access"))
  await page.getByRole("button", { name: "Give access" }).click()
  expect((await sent).postDataJSON()).toEqual({ clusterId: "row-1", namespace: "shop" })
  const made = page.getByRole("dialog", { name: "The cluster can pull" })
  await expect(made.getByRole("region", { name: "pod settings" })).toContainText("imagePullSecrets")
  await expect(made).toContainText('"prod / shop" of pc-c-1')
})

test("use in cluster: of two clusters with one name, the id tells which gets a login and which loses it", async ({ page }) => {
  const twin = (n: number) => ({ id: `row-${n}`, externalId: `pc-c-${n}`, type: "KUBERNETES_CLUSTER", data: { cluster: { name: "prod" } } })
  const token = (n: number) => ({ id: `t-${n}`, name: "prod / shop", hint: "pcr_0a0a…0a0a", push: false, refId: `pc-c-${n}`, createdAt: "2026-01-01T00:00:00Z" })
  await open(page, { enabled: true, newMenuItem: false }, undefined, undefined, {
    "POST /project/p1/resource": [twin(1), twin(2)],
    "GET /project/p1/registry/tokens": [token(1), token(2)],
    "DELETE /project/p1/registry/tokens/t-2": {},
  })
  await page.getByRole("tab", { name: "Access tokens" }).click()
  await page.getByRole("button", { name: "Use in cluster" }).click()
  await page.getByLabel("Cluster", { exact: true }).click()
  await page.getByRole("option", { name: "prod (pc-c-2)", exact: true }).click()
  const sent = page.waitForRequest((r) => r.method() === "POST" && r.url().endsWith("/registry/cluster-access"))
  await page.getByRole("button", { name: "Give access" }).click()
  expect((await sent).postDataJSON()).toEqual({ clusterId: "row-2", namespace: "default" })
  await expect(page.getByRole("dialog")).toContainText('"prod / shop" of pc-c-2')
  await page.getByRole("button", { name: "Done" }).click()

  await expect(page.getByRole("row", { name: /pc-c-/ })).toHaveCount(2)
  await page.getByRole("button", { name: "Revoke access token prod / shop (pc-c-2)", exact: true }).click()
  await expect(page.getByRole("dialog")).toContainText('"prod / shop (pc-c-2)"')
  const gone = page.waitForRequest((r) => r.method() === "DELETE")
  await page.getByRole("button", { name: "Revoke", exact: true }).click()
  expect((await gone).url()).toMatch(/\/tokens\/t-2$/)
})

test("use in cluster: the locations cannot be read, and the dialog stays and lists the clusters", async ({ page }) => {
  const asked = await open(page, { enabled: true, newMenuItem: false }, undefined, (call) => (call === "GET /project/p1/resource-types" ? 503 : undefined))
  await page.getByRole("tab", { name: "Access tokens" }).click()
  const locations = asked.filter((c) => c === "GET /project/p1/resource-types").length
  await page.getByRole("button", { name: "Use in cluster" }).click()
  await expect(page.getByLabel("Cluster", { exact: true })).toHaveText("prod (pc-c-1)")
  await page.getByRole("button", { name: "Give access" }).click()
  await expect(page.getByRole("dialog", { name: "The cluster can pull" })).toBeVisible()
  expect(asked.filter((c) => c === "GET /project/p1/resource-types")).toHaveLength(locations)
})

test("the registry failed after a tag was deleted: the page says that the image is still there", async ({ page }) => {
  await open(page, { enabled: true, newMenuItem: false })
  await expect(page.getByText("No repositories yet")).toBeVisible()
  await page.route(`${API}/project/p1/registry/repositories?**`, (route) => route.fulfill({ headers: CORS, json: { data: ["apps/api"] } }))
  await page.getByRole("button", { name: "Refresh registry" }).click()
  await page.getByRole("button", { name: "apps/api", exact: true }).click()
  await page.getByRole("button", { name: "Delete tag 1.0" }).click()
  await page.getByRole("dialog").getByRole("button", { name: "Delete tag" }).click()
  await expect(page.getByText("Tag deleted, its image is not yet", { exact: true })).toBeVisible()
  await expect(page.getByText(/Until then the image can still be pulled by its digest/)).toBeVisible()
})
