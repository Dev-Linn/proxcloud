import { expect, test, type Page } from "@playwright/test"

// The Autoscale switch of a node group, on the production build: the create form and the editor of an existing cluster.
// The session and the API are answered here; `cluster` is what the API returns at the next read.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }
const at = { serviceId: "svc", region: "r1" }, compute = { serviceId: "pve", region: "r1" }

// One group on three hosts, as a portal before this release stored it: no autoscale, no min, no max.
const fixed = (count: number) => ({
  name: "workers", flavor_id: "f1", root_volume_gib: 30, count, replicas: count, ready_replicas: count, phase: "Running",
  image_id: "pve1=9201,pve2=9202,pve3=9203", placement: { pve1: 1, pve2: 1, pve3: 1 },
})
const autoscaled = (min: number, max: number, live: number) => ({ ...fixed(live), autoscale: true, min, max, count: min, placement: { pve1: min } })

async function open(page: Page, group: object, path: string, refuse?: { status: number; message: string }) {
  const site = { cluster: { id: "k1", name: "prod", version: "1.35.10", chart_version: "0.2.0", status: "READY", sync_status: "Synced", endpoint: "10.0.0.5:6443", node_groups: [group] }, writes: [] as any[] }
  await page.addInitScript(([key, user]) => { sessionStorage.setItem(key, user) }, [
    `oidc.user:${ISSUER}:proxcloud-ui`,
    JSON.stringify({ access_token: "at", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600, profile: { sub: "u-1", email: "pat@example.com" } }),
  ])
  await page.route(`${ISSUER}/**`, (route) => route.fulfill({ status: 404, headers: CORS }))
  await page.route(`${API}/**`, async (route) => {
    const request = route.request(), url = request.url().slice(API.length)
    const ok = (data: unknown) => route.fulfill({ headers: CORS, json: { data } })
    if (request.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    if (url === "/user") return ok({ id: "u-1", sub: "u-1", email: "pat@example.com" })
    if (url === "/project") return ok([{ id: "p1", name: "p1", status: "ENABLED", services: [at, compute] }])
    if (url === "/project/p1") return ok({ id: "p1", name: "p1", status: "ENABLED", services: [at, compute] })
    if (url === "/project/p1/service") return ok([{ id: "svc", type: "CLOUD", provider: "kamaji", status: "PUBLIC", kubernetesVersions: ["1.35.10"], kubernetesPlatformVersion: "0.2.0" }, { id: "pve", type: "CLOUD", provider: "proxmox", status: "PUBLIC" }])
    if (url === "/project/p1/resource-types") return ok([{ ...at, provider: "kamaji", resourceTypes: ["KUBERNETES_CLUSTER"] }, { ...compute, provider: "proxmox", resourceTypes: ["SERVER", "NETWORK"] }])
    if (url === "/project/p1/resource?type=KUBERNETES_CLUSTER") return ok([{ id: "k", type: "KUBERNETES_CLUSTER", ...at, projectId: "p1", externalId: "k1", data: { cluster: site.cluster } }])
    if (url.startsWith("/project/p1/resource?")) return ok([])
    if (url === "/project/p1/cloud/action") return ok({ result: [{ externalId: "f1", data: { id: "f1", name: "medium", vcpus: 2, ram: 4096 } }] })
    if (url === "/project/p1/cloud" || url === "/project/p1/cloud/k/action") {
      const body = request.postDataJSON()
      if (body.action === "GET_LOAD_BALANCER") return ok({ result: null })
      site.writes.push(body)
      if (refuse) return route.fulfill({ status: refuse.status, headers: CORS, json: { errors: { code: refuse.status, message: refuse.message } } })
      return ok({ result: "UPDATING" })
    }
    return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })
  await page.goto(path)
  return site
}
const editor = async (page: Page) => {
  await page.getByRole("button", { name: "Edit node groups" }).click()
  return page.getByRole("dialog", { name: "Edit node groups" })
}
const DETAIL = "/p/p1/kubernetes/k"

test("a new cluster with an autoscaled group: the fields, their check and what is sent", async ({ page }) => {
  const site = await open(page, fixed(3), "/p/p1/kubernetes")
  await page.getByRole("button", { name: "Create cluster" }).click()
  const dialog = page.getByRole("dialog"), create = dialog.getByRole("button", { name: "Create cluster" })
  await dialog.getByLabel("Name", { exact: true }).first().fill("first")
  await dialog.getByRole("combobox").filter({ hasText: "Pick a flavor" }).click()
  await page.getByRole("option", { name: /medium/ }).click()

  const autoscale = dialog.getByRole("switch", { name: "Autoscale" })
  await expect(autoscale).not.toBeChecked()
  await expect(dialog.getByLabel("Nodes", { exact: true })).toHaveValue("1")
  await autoscale.click()
  await expect(dialog.getByLabel("Nodes", { exact: true })).toHaveCount(0)
  await expect(dialog.getByText("Up to 5 nodes. Each is billed as a server while it runs.")).toBeVisible()

  const min = dialog.getByLabel("Min", { exact: true }), max = dialog.getByLabel("Max", { exact: true })
  for (const [lo, hi, problem] of [["0", "5", "Min must be 1 or more."], ["1.5", "5", "Min must be 1 or more."], ["4", "3", "Max must be min or more."], ["2", "", "Max must be min or more."]]) {
    await min.fill(lo)
    await max.fill(hi)
    await expect(dialog.getByText(problem)).toBeVisible()
    await expect(max).toHaveAttribute("aria-invalid", "true")
    await expect(create).toBeDisabled()
  }
  await min.fill("2")
  await max.fill("4")
  await create.click()
  await expect(dialog).toHaveCount(0)
  expect(site.writes[0].data.nodeGroups).toEqual([{ name: "workers", flavorId: "f1", autoscale: true, min: 2, max: 4, rootVolumeGiB: 30 }])
})

test("a group from before this release: untouched it is sent as it was, switched on it starts from its count", async ({ page }) => {
  const site = await open(page, fixed(3), DETAIL)
  let dialog = await editor(page)
  await expect(dialog.getByRole("switch", { name: "Autoscale" })).not.toBeChecked()
  await dialog.getByRole("button", { name: "Apply changes" }).click()
  await expect(dialog).toHaveCount(0)
  expect(site.writes[0].data.nodeGroups).toEqual([{ name: "workers", flavorId: "f1", count: 3, rootVolumeGiB: 30 }])

  await page.reload() // what was applied is on the page without its hosts until the next read
  dialog = await editor(page)
  await dialog.getByRole("switch", { name: "Autoscale" }).click()
  await expect(dialog.getByLabel("Min", { exact: true })).toHaveValue("3")
  await expect(dialog.getByLabel("Max", { exact: true })).toHaveValue("5")
  await expect(dialog.getByRole("alert")).toHaveCount(0) // the limits allow what runs on every host
  // Below the number of hosts the warning says what each limit means for a volume on a host.
  await dialog.getByLabel("Min", { exact: true }).fill("1")
  await expect(dialog.getByRole("alert")).toContainText("runs on 3 hosts. With a minimum of 1, the last worker on a host can be removed when no running pod needs it")
  await expect(dialog.getByRole("alert")).toContainText("waits until a worker was added on that host again")
  await dialog.getByLabel("Max", { exact: true }).fill("2")
  await expect(dialog.getByRole("alert")).toContainText("with a maximum of 2 at least one host may get no worker again")
  await expect(dialog.getByRole("alert")).toContainText("Set both to 3 or more")
  await dialog.getByRole("button", { name: "Apply changes" }).click()
  await expect(dialog).toHaveCount(0)
  expect(site.writes[1].data.nodeGroups).toEqual([{ name: "workers", flavorId: "f1", autoscale: true, min: 1, max: 2, rootVolumeGiB: 30 }])

  // Before the next read the page has what was applied.
  await expect(page.getByRole("cell", { name: "1–2 (auto)" })).toBeVisible()
})

test("switched off, a group starts from its live count, read again when the editor opens", async ({ page }) => {
  const site = await open(page, autoscaled(1, 6, 2), DETAIL)
  await expect(page.getByRole("cell", { name: "1–6 (auto)" })).toBeVisible()
  site.cluster.node_groups = [autoscaled(1, 6, 4)] // the autoscaler added two since the page was read
  let dialog = await editor(page)
  await expect(dialog.getByLabel("Min", { exact: true })).toHaveValue("1")
  await expect(dialog.getByLabel("Max", { exact: true })).toHaveValue("6")
  await expect(dialog.getByRole("alert")).toHaveCount(0) // limits that are as they were are no change to warn about
  const autoscale = dialog.getByRole("switch", { name: "Autoscale" })
  await autoscale.click()
  await expect(dialog.getByLabel("Nodes", { exact: true })).toHaveValue("4")
  await autoscale.click() // on again: the limits are still there
  await expect(dialog.getByLabel("Min", { exact: true })).toHaveValue("1")
  await autoscale.click()
  // Fewer nodes than hosts: the most hosts the live nodes can be on.
  await dialog.getByLabel("Nodes", { exact: true }).fill("2")
  await expect(dialog.getByRole("alert")).toContainText("runs on up to 3 hosts. With 2 nodes, every worker on at least one host is removed")
  await dialog.getByLabel("Nodes", { exact: true }).fill("4")
  await dialog.getByRole("button", { name: "Apply changes" }).click()
  await expect(dialog).toHaveCount(0)
  expect(site.writes[0].data.nodeGroups).toEqual([{ name: "workers", flavorId: "f1", count: 4, rootVolumeGiB: 30 }])
})

test("a refusal of the server is shown and the editor keeps what was entered", async ({ page }) => {
  const message = "Autoscaling needs a newer platform version of this cluster. Apply the platform update on the cluster page, then turn it on."
  await open(page, fixed(1), DETAIL, { status: 409, message })
  const dialog = await editor(page)
  await dialog.getByRole("switch", { name: "Autoscale" }).click()
  await dialog.getByRole("button", { name: "Apply changes" }).click()
  await expect(page.getByText(message)).toBeVisible()
  await expect(dialog.getByRole("switch", { name: "Autoscale" })).toBeChecked()
})

test("while an autoscaled group grows, the page counts against the nodes asked for, not the minimum", async ({ page }) => {
  const site = await open(page, { ...autoscaled(1, 6, 4), ready_replicas: 2, phase: "ScalingUp", progress: { code: "no_capacity", machines: 1, attention: true } }, DETAIL)
  site.cluster.status = "PROGRESSING"
  await page.reload()
  const line = page.getByRole("listitem").filter({ hasText: "Node group “workers”" })
  await expect(line).toContainText("2/4 nodes ready")
  await expect(line).toContainText("the autoscaler removes this machine within about 25 minutes")
  await expect(line).not.toContainText("Reduce the count")
})

test("the room an autoscaled cluster holds keeps a flavor from a new cluster, not from an edit of that cluster", async ({ page }) => {
  await open(page, autoscaled(1, 5, 2), DETAIL)
  const metric = { used: 2, reserved: 3, limit: 5 }
  await page.route(`${API}/project/p1/quota-usage`, (route) => route.fulfill({
    headers: CORS, json: { data: { ...compute, limits: { servers: 5 }, compute: { instances: metric }, gpu: { limits: {}, usage: {}, usageAvailable: true }, warnings: [] } },
  }))
  await page.reload()
  const dialog = await editor(page)
  await dialog.getByRole("combobox").filter({ hasText: "medium" }).click()
  await expect(page.getByRole("option", { name: /medium/ })).toBeEnabled()
  await page.goto("/p/p1/kubernetes")
  await expect(page.getByRole("cell", { name: "1–5 (auto)" })).toBeVisible()
  await page.getByRole("button", { name: "Create cluster" }).click()
  await page.getByRole("dialog").getByRole("combobox").filter({ hasText: "Pick a flavor" }).click()
  await expect(page.getByRole("option", { name: /medium.*exceeds project quota/ })).toBeDisabled()
})

// #1206: a node that joins announces every MetalLB address for a moment, so the cluster's owner may leave it to the others.
test("only fixed node groups answer for the load balancer addresses", async ({ page }) => {
  const site = await open(page, autoscaled(1, 6, 2), DETAIL)
  site.cluster.node_groups.push({ ...fixed(2), name: "base" })
  const choice = page.getByRole("switch", { name: "Only fixed node groups answer for load balancer addresses" })
  await expect(page.getByRole("button", { name: "Edit node groups" })).toBeVisible()
  await expect(choice).toHaveCount(0) // the API refuses it on this chart
  site.cluster.chart_version = "0.3.0"
  await page.reload()
  await expect(choice).not.toBeChecked()
  await expect(page.getByTestId("k8s-announcing")).toHaveCount(0)
  Object.assign(site.cluster, { fixed_nodes_announce: true, announcing_groups: [] }) // no two of them are ready yet
  await choice.click()
  await expect(page.getByTestId("k8s-announcing")).toContainText("Not in effect yet, all nodes answer")
  await expect(choice).toBeChecked()
  Object.assign(site.cluster, { announcing_groups: ["base"] })
  await page.reload()
  await expect(page.getByTestId("k8s-announcing")).toHaveText("In effect: the nodes of base answer.")
  Object.assign(site.cluster, { fixed_nodes_announce: false })
  await choice.click()
  await expect(choice).not.toBeChecked()
  expect(site.writes).toEqual([true, false].map((enabled) => ({ action: "SET_FIXED_NODES_ANNOUNCE", data: { enabled } })))
})

test("a cluster without an autoscaled group is not asked which nodes answer", async ({ page }) => {
  const site = await open(page, fixed(3), DETAIL)
  site.cluster.chart_version = "0.3.0"
  await page.reload()
  await expect(page.getByRole("button", { name: "Edit node groups" })).toBeVisible()
  await expect(page.getByRole("switch", { name: "Only fixed node groups answer for load balancer addresses" })).toHaveCount(0)
})
