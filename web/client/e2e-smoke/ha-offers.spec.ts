import { expect, test, type Page } from "@playwright/test"

// Several replicas of a control plane and of a database, on the production build: what the console says before the
// click (price, no way back, what they do not protect from), and that nothing is sent until then. The session and the
// API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }
const at = { serviceId: "svc", region: "r1" }

type Sent = { action: string; data: unknown }

// serve answers the console's calls for one resource and one service; answer decides each action.
async function serve(page: Page, service: object, row: { type: string; data: object }, answer: (sent: Sent) => { status?: number; message?: string; warning?: string } = () => ({})) {
  const sent: Sent[] = [], priced: unknown[] = []
  const pricing: { answer: "rated" | "no price" | "unratable" | "failed" | Promise<void> } = { answer: "rated" }
  await page.addInitScript(([key, user]) => { sessionStorage.setItem(key, user) }, [
    `oidc.user:${ISSUER}:proxcloud-ui`,
    JSON.stringify({ access_token: "at", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600, profile: { sub: "u-1", email: "pat@example.com" } }),
  ])
  await page.route(`${ISSUER}/**`, (route) => route.fulfill({ status: 404, headers: CORS }))
  await page.route(`${API}/**`, async (route) => {
    const request = route.request(), path = request.url().slice(API.length)
    const ok = (data: unknown) => route.fulfill({ headers: CORS, json: { data } })
    const refuse = (status: number, message: string) => route.fulfill({ status, headers: CORS, json: { errors: { code: status, message } } })
    const resource = { id: "x1", ...at, projectId: "p1", externalId: "pc-x-1", ...row }
    if (request.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    if (path === "/user") return ok({ id: "u-1", sub: "u-1", email: "pat@example.com" })
    if (path === "/project") return ok([{ id: "p1", name: "p1", status: "ENABLED", services: [at] }])
    if (path === "/project/p1") return ok({ id: "p1", name: "p1", status: "ENABLED", services: [at] })
    if (path === "/project/p1/service") return ok([{ id: "svc", type: "CLOUD", status: "PUBLIC", ...service }])
    if (path === "/project/p1/resource-types") return ok([{ ...at, provider: (service as { provider: string }).provider, resourceTypes: [row.type] }])
    if (path === `/project/p1/resource?type=${row.type}`) return ok([resource])
    if (path.startsWith("/project/p1/resource?")) return ok([])
    if (path === "/project/p1/cloud/x1") return ok(resource)
    if (path === "/pricing/p1/service/svc/types") {
      const { billingResources } = request.postDataJSON()
      priced.push(...billingResources)
      if (pricing.answer === "failed") return refuse(500, "internal error")
      if (pricing.answer === "no price") return ok([])
      await pricing.answer
      return ok(billingResources.map((r: { resourceId: string; values: { cp_replicas: number } }) => pricing.answer === "unratable" && r.values.cp_replicas === 3 ? {
        resourceId: r.resourceId, billingCycles: [], error: "The price plan cannot rate this resource",
      } : ({
        resourceId: r.resourceId, currency: "USD", billingCycles: [{ type: "month", value: r.values.cp_replicas * 10 }],
      })))
    }
    if (path === "/project/p1/cloud/x1/action") {
      const body = request.postDataJSON() as Sent
      if (!["SET_HA", "SCALE_REPLICAS", "UPGRADE", "REBUILD_INSTANCE", "SET_AUTOSCALE", "RESIZE_STORAGE"].includes(body.action)) return ok({ result: null })
      sent.push(body)
      const { status, message, warning } = answer(body)
      return status ? refuse(status, message ?? "") : ok({ result: "UPDATING", warning })
    }
    return refuse(404, "not found")
  })
  return { sent, priced, pricing }
}

const cluster = (kubernetesHA: object | undefined, cp_replicas = 1) => [
  { provider: "kamaji", kubernetesVersions: ["1.35.10"], kubernetesPlatformVersion: "0.2.0", ...(kubernetesHA ? { kubernetesHA } : {}) },
  { type: "KUBERNETES_CLUSTER", data: { cluster: { id: "pc-x-1", name: "prod", version: "1.35.10", chart_version: "0.2.0", status: "READY", sync_status: "Synced", endpoint: "10.0.0.5:6443", cp_replicas, cp_replicas_live: cp_replicas, node_groups: [], storage_classes: ["std"] } } },
] as const
const turnOn = (page: Page) => page.getByRole("button", { name: "Turn on high availability" })
const NOT_HERE = "High availability is not offered at this location yet: the store that its Kubernetes clusters share (etcd) does not have three members in service."
const UNKNOWN = "The portal does not know how many members the store has that the Kubernetes clusters of this location share (etcd)."

test("a cluster with one control plane replica gets three, after its price was shown", async ({ page }) => {
  await page.clock.install()
  const [service, row] = cluster({ available: true })
  const { sent, priced } = await serve(page, service, row, () => { row.data.cluster.cp_replicas = 3; return {} })
  await page.goto("/p/p1/kubernetes/x1")
  await expect(page.getByText("1 replica", { exact: true })).toBeVisible()
  await expect(page.getByTestId("k8s-single-replica")).toContainText("For a cluster you depend on we recommend high availability.")
  await expect(page.getByTestId("k8s-single-replica").getByRole("link")).toHaveAttribute("href", /\/docs\/guides\/high-availability$/)
  await turnOn(page).click()
  const dialog = page.getByRole("dialog", { name: "Turn on high availability for prod" })
  await expect(dialog).toContainText("This cannot be turned off again")
  await expect(dialog).toContainText("API requests can fail for some seconds")
  await expect(dialog.getByTestId("k8s-ha-price")).toContainText(/\$30(\.00)? a month instead of \$10(\.00)?/)
  expect(priced).toContainEqual(expect.objectContaining({ resourceType: "kubernetes_cluster", values: expect.objectContaining({ cp_replicas: 3, endpoint: "10.0.0.5:6443" }) }))
  await expect(dialog.getByRole("note")).toHaveCount(0)
  expect(sent).toEqual([])
  await dialog.getByRole("button", { name: "Turn on", exact: true }).click()
  await expect(dialog).toHaveCount(0)
  expect(sent).toEqual([{ action: "SET_HA", data: { ha: true } }])
  // Asked for is not there yet: the page says so, also when ArgoCD calls the cluster healthy, and reads it again.
  await expect(page.getByText("1 of 3 replicas", { exact: true })).toBeVisible()
  await expect(turnOn(page)).toHaveCount(0)
  await page.clock.runFor(61_000)
  await expect(page.getByText("1 of 3 replicas", { exact: true })).toBeVisible()
  row.data.cluster.cp_replicas_live = 3
  await page.clock.runFor(61_000)
  await expect(page.getByText("3 replicas", { exact: true })).toBeVisible()
})

test("a location that does not offer it says why, on the cluster and in the create form", async ({ page }) => {
  await serve(page, ...cluster({ available: false, message: NOT_HERE }))
  await page.goto("/p/p1/kubernetes/x1")
  await expect(page.getByTestId("k8s-ha-message")).toHaveText(NOT_HERE)
  await expect(page.getByTestId("k8s-single-replica")).not.toContainText("recommend") // nothing to press here
  await expect(turnOn(page)).toHaveCount(0)
  await page.getByRole("button", { name: "All clusters" }).click()
  await page.getByRole("button", { name: "Create cluster" }).first().click()
  const dialog = page.getByRole("dialog")
  await expect(dialog.getByRole("switch", { name: "High availability" })).toBeDisabled()
  await expect(dialog.getByTestId("k8s-ha-message")).toHaveText(NOT_HERE)
})

test("what the portal cannot tell is said before the click, and a refusal stays in the dialog", async ({ page }) => {
  const why = "Another change of this cluster is running. Try again in a moment."
  await serve(page, ...cluster({ available: true, message: UNKNOWN }), () => ({ status: 409, message: why }))
  await page.goto("/p/p1/kubernetes/x1")
  await expect(page.getByTestId("k8s-ha-message")).toHaveText(UNKNOWN)
  await expect(page.getByTestId("k8s-single-replica")).not.toContainText("recommend")
  await turnOn(page).click()
  const dialog = page.getByRole("dialog")
  await expect(dialog.getByRole("note")).toHaveText(UNKNOWN)
  await dialog.getByRole("button", { name: "Turn on", exact: true }).click()
  await expect(dialog.getByRole("alert")).toHaveText(why)
  await dialog.getByRole("button", { name: "Cancel" }).click()

  await page.getByRole("button", { name: "All clusters" }).click()
  await page.getByRole("button", { name: "Create cluster" }).first().click()
  await expect(dialog.getByTestId("k8s-ha-message")).toHaveCount(0)
  // What the choice means is beside it, without a request, and the guide opens next to the filled form.
  const one = dialog.getByTestId("k8s-one-replica")
  await expect(one).toContainText("With 1 replica the cluster's API is away when its platform machine stops, and when a platform upgrade replaces that machine")
  await expect(one.getByRole("link", { name: "What stops when" })).toHaveAttribute("target", "_blank")
  await dialog.getByRole("switch", { name: "High availability" }).click()
  await expect(one).toHaveCount(0)
  await expect(dialog.getByTestId("k8s-ha-message")).toHaveText(UNKNOWN)
})

test("nothing can be sent before the price was read, and a failed read is not called free", async ({ page }) => {
  const { sent, pricing } = await serve(page, ...cluster({ available: true }))
  let rate = () => {}
  pricing.answer = new Promise<void>((resolve) => { rate = resolve })
  await page.goto("/p/p1/kubernetes/x1")
  await turnOn(page).click()
  const dialog = page.getByRole("dialog"), send = dialog.getByRole("button", { name: "Turn on", exact: true })
  await expect(dialog.getByTestId("k8s-ha-price")).toHaveText("Reading the price…")
  await expect(send).toBeDisabled()
  rate()
  await expect(dialog.getByTestId("k8s-ha-price")).toContainText("a month instead of")
  await expect(send).toBeEnabled()

  pricing.answer = "failed"
  await page.reload()
  await turnOn(page).click()
  await expect(dialog.getByRole("alert")).toContainText("The price could not be read")
  await expect(dialog).not.toContainText("No price is published")
  await expect(send).toBeDisabled()
  // An answer with no body and no status text (a proxy's 502 over HTTP/2) is a failed read too.
  await page.evaluate(() => {
    const real = window.fetch
    window.fetch = (...a) => {
      if (!String(a[0]).endsWith("/types")) return real(...a)
      window.fetch = real
      return Promise.resolve(new Response(null, { status: 502 }))
    }
  })
  await dialog.getByRole("button", { name: "Try again" }).click()
  await expect(dialog.getByRole("alert")).toContainText("The price could not be read: HTTP 502")
  await expect(send).toBeDisabled()
  pricing.answer = "unratable"
  await dialog.getByRole("button", { name: "Try again" }).click()
  await expect(dialog.getByRole("alert")).toContainText("The price plan cannot rate this resource")
  await expect(send).toBeDisabled()
  pricing.answer = "no price"
  await dialog.getByRole("button", { name: "Try again" }).click()
  await expect(dialog.getByTestId("k8s-ha-price")).toContainText("No price is published")
  await expect(send).toBeEnabled()
  expect(sent).toEqual([])
})

test("a warning the dialog did not have is shown after the click", async ({ page }) => {
  await serve(page, ...cluster({ available: true }), () => ({ warning: UNKNOWN }))
  await page.goto("/p/p1/kubernetes/x1")
  await turnOn(page).click()
  await page.getByRole("dialog").getByRole("button", { name: "Turn on", exact: true }).click()
  await expect(page.getByText(UNKNOWN)).toBeVisible()
})

test("no offer for a cluster that has three replicas, or from an API that does not know the action", async ({ page }) => {
  for (const [ha, replicas] of [[{ available: true }, 3], [undefined, 1]] as const) {
    await page.unrouteAll()
    await serve(page, ...cluster(ha, replicas))
    await page.goto("/p/p1/kubernetes/x1")
    await expect(page.getByRole("button", { name: "Configure OIDC" })).toBeVisible()
    await expect(turnOn(page)).toHaveCount(0)
    await expect(page.getByTestId("k8s-single-replica")).toHaveCount(0)
  }
})

test("a database that grows to three instances: the dialog says what they do not survive", async ({ page }) => {
  const NOTE = "This location has fewer than three physical nodes. Several instances of a database can run on the same node, and they stop together when that node does."
  const { sent } = await serve(page,
    { provider: "dbaas", databasePlatformVersion: "0.6.2", databasePlacementNote: NOTE, databaseEngines: { postgresql: { versions: ["17"], replicas: [1, 3] } } },
    { type: "DATABASE_CLUSTER", data: { database: { id: "pc-x-1", name: "orders", engine: "postgresql", version: "17", chart_version: "0.6.2", replicas: 1, status: "READY", sync_status: "Synced", shutdown_wait_seconds: 5 } } })
  await page.goto("/p/p1/databases/x1")
  await expect(page.getByTestId("db-single-instance")).toContainText("we recommend several instances (Scale replicas)")
  await page.getByRole("button", { name: "Scale replicas" }).click()
  const dialog = page.getByRole("dialog", { name: "Scale replicas" })
  await expect(dialog).toContainText("Open connections are closed after 5 seconds, and no new ones are accepted in the meantime.")
  await expect(dialog.getByRole("note")).toHaveCount(0) // one instance: nothing to say
  await dialog.getByRole("combobox").click()
  await page.getByRole("option", { name: "3 — high availability" }).click()
  await expect(dialog.getByRole("note")).toHaveText(NOTE)
  expect(sent).toEqual([])
  await dialog.getByRole("button", { name: "Apply" }).click()
  await expect(dialog).toHaveCount(0)
  expect(sent).toEqual([{ action: "SCALE_REPLICAS", data: { replicas: 3 } }])
  await expect(page.getByTestId("db-single-instance")).toHaveCount(0)

  await page.goto("/p/p1/databases")
  await page.getByRole("button", { name: "Create database" }).first().click()
  const one = page.getByRole("dialog").getByTestId("db-one-replica")
  await expect(one).toContainText("With 1 replica the database is away while it restarts, when its platform machine stops, and when a platform upgrade replaces that machine")
  await expect(one.getByRole("link", { name: "What stops when" })).toHaveAttribute("href", /\/docs\/guides\/high-availability$/)
  await page.getByRole("dialog").getByRole("combobox").filter({ hasText: "single node" }).click()
  await page.getByRole("option", { name: "3 — high availability" }).click()
  await expect(one).toHaveCount(0)
  await expect(page.getByRole("dialog").getByRole("note")).toHaveText(NOTE)
})

const grown = (extra: object = {}) => [
  { provider: "dbaas", databasePlatformVersion: "0.6.2", databaseEngines: { postgresql: { versions: ["17"], replicas: [1, 3, 5] } } },
  { type: "DATABASE_CLUSTER", data: { database: { id: "pc-x-1", name: "orders", engine: "postgresql", version: "17", chart_version: "0.6.2", replicas: 1, status: "READY", sync_status: "Synced", ...extra } as Record<string, unknown> } },
] as const

test("autoscale of a database: not offered where it cannot work, and one that has it on can only turn it off", async ({ page }) => {
  const WHY = "Autoscale is not offered at this location."
  const message = page.getByTestId("db-autoscale-message"), button = page.getByRole("button", { name: /autoscale/i })
  const [service, row] = grown({ cpu: 2, memory_gib: 4, storage_gib: 20 })
  const { sent } = await serve(page, { ...service, databaseAutoscaleRefusal: WHY }, row, () => { row.data.database.autoscale_enabled = 0; return {} })
  await page.goto("/p/p1/databases/x1")
  await expect(message).toHaveText(WHY)
  await expect(button).toHaveCount(0)

  Object.assign(row.data.database, { autoscale_enabled: 1, autoscale_max_cpu: 4, autoscale_max_memory_gib: 8 })
  await page.reload()
  await expect(message).toContainText("It is still on for this database")
  await expect(page.getByRole("button", { name: "Resize", exact: true })).toBeEnabled()
  await button.click()
  const dialog = page.getByRole("dialog", { name: "Turn off autoscale" })
  await expect(dialog.getByRole("switch")).toHaveCount(0)
  await expect(dialog).toContainText("Changes that waited, such as a new size, take effect now and can restart the database.")
  expect(sent).toEqual([])
  await dialog.getByRole("button", { name: "Turn off", exact: true }).click()
  await expect(dialog).toHaveCount(0)
  expect(sent).toEqual([{ action: "SET_AUTOSCALE", data: expect.objectContaining({ enabled: false }) }])
  await expect(message).toHaveText(WHY)
  await expect(button).toHaveCount(0)

  // Everywhere else the button and its switch are as before.
  await page.unrouteAll()
  await serve(page, service, row)
  await page.reload()
  await expect(message).toHaveCount(0)
  await button.click()
  await expect(page.getByRole("dialog", { name: "Autoscale" }).getByRole("switch", { name: "Enable autoscale" })).toBeEnabled()
})

test("autoscale of a database: a refusal that arrives while the dialog is open leaves only turning it off", async ({ page }) => {
  const [service, row] = grown({ cpu: 2, memory_gib: 4, storage_gib: 20, autoscale_enabled: 1, autoscale_max_cpu: 4, autoscale_max_memory_gib: 8 })
  const { sent } = await serve(page, { ...service, databaseAutoscaleRefusal: "Autoscale is not offered at this location." }, row)
  let arrive = () => {}
  const late = new Promise<void>((resolve) => { arrive = resolve })
  await page.route(`${API}/project/p1/service`, async (route) => { await late; await route.fallback() })
  await page.goto("/p/p1/databases/x1")
  await page.getByRole("button", { name: "Autoscale", exact: true }).click()
  await expect(page.getByRole("dialog", { name: "Autoscale", exact: true }).getByRole("switch")).toBeChecked()

  arrive()
  const dialog = page.getByRole("dialog", { name: "Turn off autoscale" })
  await expect(dialog.getByRole("switch")).toHaveCount(0)
  await expect(dialog.getByRole("spinbutton")).toHaveCount(0)
  await dialog.getByRole("button", { name: "Turn off", exact: true }).click()
  await expect(dialog).toHaveCount(0)
  expect(sent).toEqual([{ action: "SET_AUTOSCALE", data: expect.objectContaining({ enabled: false }) }])
})

const instances = (page: Page) => page.locator("dt", { hasText: /^Instances$/ }).locator("xpath=following-sibling::dd[1]")

test("a database that grows says how many instances are ready, also while its status reads READY", async ({ page }) => {
  await page.clock.install()
  const [service, row] = grown({ replicas_ready: 1 })
  await serve(page, service, row, () => { row.data.database.replicas = 3; return {} })
  await page.goto("/p/p1/databases/x1")
  await expect(instances(page)).toHaveText("1")
  await page.getByRole("button", { name: "Scale replicas" }).click()
  const dialog = page.getByRole("dialog", { name: "Scale replicas" })
  await dialog.getByRole("combobox").click()
  await page.getByRole("option", { name: "3 — high availability" }).click()
  await dialog.getByRole("button", { name: "Apply" }).click()
  await expect(dialog).toHaveCount(0)
  await page.clock.runFor(16_000) // the row is read again: READY, with one of three
  await expect(page.getByText("Working on it")).toHaveCount(0)
  await expect(instances(page)).toHaveText("1 of 3 ready")
  const note = page.getByTestId("db-single-instance")
  await expect(note).toContainText("one instance that is ready: it is away while it restarts")
  await expect(note).not.toContainText("recommend")
  await page.getByRole("button", { name: "Scale replicas" }).click()
  await dialog.getByRole("combobox").click()
  await expect(page.getByRole("option")).toHaveText(["1 — single node", "3 — high availability"]) // back, not further up
  await page.keyboard.press("Escape")
  await dialog.getByRole("button", { name: "Cancel" }).click()

  row.data.database.replicas_ready = 3
  await page.clock.runFor(16_000)
  await expect(instances(page)).toHaveText("3")
  await expect(note).toHaveCount(0)
})

test("an instance that does not follow is named with the reason, and rebuilt only after a confirmation", async ({ page }) => {
  const since = "2026-12-23T10:00:00Z"
  const [service, row] = grown({ replicas: 3, replicas_ready: 1, status: "PROGRESSING", stuck_instances: [
    { name: "pc-x-1-1", since, reason: "Its data went another way than the primary's.", rebuild: true },
    { name: "pc-x-1-3", since, reason: "It is not ready, and its log does not say why.", rebuild: false },
  ] })
  const { sent } = await serve(page, service, row, ({ data }) => {
    row.data.database.stuck_instances = (row.data.database.stuck_instances as { name: string }[]).filter((i) => i.name !== (data as { instance: string }).instance)
    return {}
  })
  await page.goto("/p/p1/databases/x1")
  const one = page.getByRole("status").filter({ hasText: "pc-x-1-1" })
  await expect(one).toContainText("has not followed the primary since")
  await expect(one).toContainText("Its data went another way than the primary's.")
  await expect(page.getByRole("status").filter({ hasText: "pc-x-1-3" })).toContainText("its log does not say why")
  await expect(page.getByRole("button", { name: /^Rebuild/ })).toHaveCount(1)
  const dialog = page.getByRole("dialog", { name: "Rebuild instance" })
  await page.getByRole("button", { name: "Rebuild pc-x-1-1" }).click()
  await expect(dialog).toContainText("The primary and the other instances keep serving.")
  await dialog.getByRole("button", { name: "Cancel" }).click()
  expect(sent).toEqual([])
  await page.getByRole("button", { name: "Rebuild pc-x-1-1" }).click()
  await dialog.getByRole("button", { name: "Rebuild" }).click()
  await expect(dialog).toHaveCount(0)
  expect(sent).toEqual([{ action: "REBUILD_INSTANCE", data: { instance: "pc-x-1-1" } }])
  await expect(one).toHaveCount(0)
})

test("a full disk is said on the page with the growth beside it, and the size it has can be sent again", async ({ page }) => {
  const [service, row] = grown({ storage_gib: 20, status: "PROGRESSING", disk_full: true, status_message: "The disk is full. Grow the storage, and the database goes on by itself, usually within a few minutes." })
  const why = "Choose a larger size. The volumes of this database have 20 GiB already, or are being enlarged to it"
  const { sent } = await serve(page, service, row, ({ data }) => (data as { storageGiB: number }).storageGiB === 20 ? { status: 409, message: why } : {})
  await page.goto("/p/p1/databases/x1")
  const full = page.getByRole("status").filter({ hasText: "The disk is full. Grow the storage" })
  await expect(page.getByText("Working on it")).toHaveCount(0) // nothing works on it until somebody grows the storage
  await full.getByRole("button", { name: "Grow storage" }).click()
  const dialog = page.getByRole("dialog", { name: "Resize storage" }), send = dialog.getByRole("button", { name: "Resize storage" })
  await expect(dialog).toContainText("The disk is full: enter a larger size. If you grew it to 20 GiB just now, wait a few minutes first.")
  await expect(dialog.getByRole("spinbutton")).toHaveValue("")
  await expect(send).toBeDisabled()
  await dialog.getByRole("spinbutton").fill("19")
  await expect(send).toBeDisabled()
  await dialog.getByRole("spinbutton").fill("20")
  await send.click()
  await expect(page.getByText(why)).toBeVisible()
  await dialog.getByRole("spinbutton").fill("40")
  await send.click()
  await expect(dialog).toHaveCount(0)
  expect(sent).toEqual([20, 40].map((storageGiB) => ({ action: "RESIZE_STORAGE", data: { storageGiB } })))
})

test("a database whose disk is not full has no such button, and takes only more storage", async ({ page }) => {
  await serve(page, ...grown({ storage_gib: 20 }))
  await page.goto("/p/p1/databases/x1")
  await page.getByRole("button", { name: "Resize storage" }).click()
  const dialog = page.getByRole("dialog", { name: "Resize storage" }), send = dialog.getByRole("button", { name: "Resize storage" })
  await expect(page.getByText("Grow storage")).toHaveCount(0)
  await dialog.getByRole("spinbutton").fill("20")
  await expect(send).toBeDisabled()
  await dialog.getByRole("spinbutton").fill("21")
  await expect(send).toBeEnabled()
})

test("a choice that the scale dialog stops offering while it is open is not sent", async ({ page }) => {
  await page.clock.install()
  const [service, row] = grown({ replicas: 3, status: "PROGRESSING" }) // no ready count yet
  await serve(page, service, row)
  await page.goto("/p/p1/databases/x1")
  await page.getByRole("button", { name: "Scale replicas" }).click()
  const dialog = page.getByRole("dialog", { name: "Scale replicas" })
  await dialog.getByRole("combobox").click()
  await page.getByRole("option", { name: "5 — high availability" }).click()
  await expect(dialog.getByRole("button", { name: "Apply" })).toBeEnabled()
  row.data.database.replicas_ready = 1
  await page.clock.runFor(16_000)
  await expect(page.locator("dd", { hasText: "1 of 3 ready" })).toHaveCount(1)
  await expect(dialog.getByRole("combobox")).toHaveText("3 — high availability")
  await expect(dialog.getByRole("button", { name: "Apply" })).toBeDisabled()
})

test("a database row without the ready count shows the instances asked for, and is not read again", async ({ page }) => {
  await page.clock.install()
  const [service, row] = grown({ replicas: 3 })
  await serve(page, service, row)
  await page.goto("/p/p1/databases/x1")
  await expect(instances(page)).toHaveText("3")
  await expect(page.getByTestId("db-single-instance")).toHaveCount(0)
  row.data.database.replicas = 5
  await page.clock.runFor(61_000)
  await expect(instances(page)).toHaveText("3")
})

test("a database of an older release: the scale dialog names its long shutdown, and a new database gets no more instances than fit", async ({ page }) => {
  const { sent } = await serve(page,
    { provider: "dbaas", databasePlatformVersion: "0.5.3", databaseMaxNewReplicas: 1, databaseEngines: { postgresql: { versions: ["17"], replicas: [1, 3] } } },
    { type: "DATABASE_CLUSTER", data: { database: { id: "pc-x-1", name: "orders", engine: "postgresql", version: "17", chart_version: "0.6.2", replicas: 1, status: "READY", sync_status: "Synced", shutdown_wait_seconds: 180 } } })
  await page.goto("/p/p1/databases/x1")
  await page.getByRole("button", { name: "Scale replicas" }).click()
  const dialog = page.getByRole("dialog")
  await expect(dialog).toContainText("Open connections are closed after 180 seconds")
  await expect(dialog).not.toContainText("some seconds")
  await dialog.getByRole("combobox").click()
  await page.getByRole("option", { name: "3 — high availability" }).click() // offered: the database's own chart decides
  await dialog.getByRole("button", { name: "Cancel" }).click()

  await page.goto("/p/p1/databases")
  await page.getByRole("button", { name: "Create database" }).first().click()
  await dialog.getByRole("combobox").filter({ hasText: "single node" }).click()
  await expect(page.getByRole("option")).toHaveText(["1 — single node"])
  expect(sent).toEqual([])
})

test("the guide both pages link to opens", async ({ page }) => {
  await page.goto("/docs/guides/high-availability")
  await expect(page.getByRole("heading", { level: 1, name: "What stops when" })).toBeVisible()
})
