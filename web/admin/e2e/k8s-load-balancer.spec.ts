import { expect, test } from "@playwright/test"
import { calls, navigate, recordCalls } from "./mock-calls.ts"

// The operator's side of a cluster's load balancer: the provider's config.cluster.loadBalancer fields, each cluster's
// mode in the list, and the Load balancer dialog with "Enable load balancer controller" and the controller's protocol.
// The provider pins chart 0.1.19 (v0.11.1); prod was made on it, staging before the controller existed.
const svc = {
  id: "svc-k8s-01", name: "Managed Kubernetes AZ1", type: "CLOUD", status: "ACTIVE",
  config: {
    provider: "kamaji", region: "az1", regions: { az1: { name: "az1" } }, services: { kubernetes: { az1: true } },
    argocd: { namespace: "argocd", project: "proxcloud-k8s", chartRepo: "ghcr.io/mutex-solutions/charts", chartName: "proxmox-kamaji-cluster", chartVersion: "0.1.19" },
    cluster: { versions: { "1.36.6": "pve1=9001" }, loadBalancer: { publicNetworkId: "vmbr1", flavorId: "lb-small" }, workerFirewall: true },
  },
}
const clusters = {
  providerChartVersion: "0.1.19",
  clusters: [
    { id: "pc-c-new", name: "prod", projectId: "prj-1", chartVersion: "0.1.19", loadBalancer: "default" },
    { id: "pc-c-old", name: "staging", projectId: "prj-1", chartVersion: "0.1.16" },
  ],
}
const view = {
  controllerSince: "2026-11-20T08:00:00Z", controllerLastSeen: new Date(Date.now() - 30000).toISOString(), controllerProtocol: 2, protocol: 2,
  balancerId: "res-lb-1",
  balancer: {
    status: "ACTIVE",
    appliances: [{ serverId: "311", node: "pve2", role: "MASTER", holdsVip: true, state: "up" }, { serverId: "312", node: "pve3", role: "BACKUP", state: "up" }],
    cluster: { services: [{ uid: "u1", namespace: "shop", name: "web", vip: "203.0.113.21", state: "ready" }], kept: ["203.0.113.30"] },
  },
}
const lbPath = (id: string) => `/admin/service/svc-k8s-01/k8s-clusters/${id}/load-balancer`

async function open(page: import("@playwright/test").Page, overrides: Record<string, unknown> = {}) {
  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-k8s-01": svc, "GET /admin/service/svc-k8s-01/k8s-clusters": clusters, ...overrides })
  await navigate(page, "/system/cloud-providers/svc-k8s-01")
}

test("the provider's load balancer fields round-trip and are sent as a pair", async ({ page }) => {
  await open(page, { "PUT /admin/service/svc-k8s-01": svc })
  await expect(page.getByLabel(/Load balancer public network/)).toHaveValue("vmbr1")
  await expect(page.getByLabel("Load balancer flavor id")).toHaveValue("lb-small")
  // One without the other cannot be saved.
  await page.getByLabel("Load balancer flavor id").fill("")
  await expect(page.getByText("Set both, or clear both.")).toBeVisible()
  await expect(page.getByRole("button", { name: "Save", exact: true })).toBeDisabled()
  await page.getByLabel("Load balancer flavor id").fill("lb-medium")
  await page.getByRole("button", { name: "Save", exact: true }).click()
  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-k8s-01")).toHaveLength(1)
  const [put] = await calls(page, "PUT", "/admin/service/svc-k8s-01")
  expect(put.body.config.cluster.loadBalancer).toEqual({ publicNetworkId: "vmbr1", flavorId: "lb-medium" })
  // A key the form does not edit rides along.
  expect(put.body.config.cluster.workerFirewall).toBe(true)

  // Both cleared: no load balancer.
  await page.getByLabel(/Load balancer public network/).fill("")
  await page.getByLabel("Load balancer flavor id").fill("")
  await page.getByRole("button", { name: "Save", exact: true }).click()
  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-k8s-01")).toHaveLength(2)
  const [, cleared] = await calls(page, "PUT", "/admin/service/svc-k8s-01")
  expect(cleared.body.config.cluster.loadBalancer).toBeUndefined()
})

test("a cluster with a controller shows its mode, last call and balancer; Run again rotates", async ({ page }) => {
  await open(page, { [`GET ${lbPath("pc-c-new")}`]: view, [`POST ${lbPath("pc-c-new")}`]: { clusterId: "pc-c-new" } })
  await expect(page.getByRole("row").filter({ hasText: "prod" })).toContainText("Default")
  await expect(page.getByRole("row").filter({ hasText: "staging" })).toContainText("MetalLB only")
  await page.getByRole("button", { name: "Load balancer of prod" }).click()
  const dialog = page.getByRole("dialog")
  await expect(dialog).toContainText("Default mode")
  await expect(dialog.getByTestId("lb-controller-seen")).toContainText("last called the gateway")
  // The controller speaks the portal's protocol: nothing to bump.
  await expect(dialog.getByTestId("lb-controller-seen")).toContainText("It speaks protocol 2 of 2.")
  await expect(dialog.getByTestId("lb-controller-old")).toHaveCount(0)
  await expect(dialog).toContainText("holds the addresses")
  await expect(dialog.getByRole("row").filter({ hasText: "shop/web" })).toContainText("203.0.113.21")
  // An address a Service left behind: shown, with no action here (the tenant releases it).
  await expect(dialog.getByTestId("lb-kept")).toContainText("203.0.113.30")
  await expect(dialog.getByTestId("lb-kept")).toContainText("billed")
  await dialog.getByRole("button", { name: "Rotate the controller's credential" }).click()
  await expect.poll(() => calls(page, "POST", lbPath("pc-c-new"))).toHaveLength(1)
  await expect(page.getByText("A new credential was minted")).toBeVisible()
})

test("a controller of an earlier release is named, with what it does not serve and the bump that replaces it", async ({ page }) => {
  // A cluster made by v0.11.0: chart 0.1.17, whose controller speaks protocol 1 until the cluster is bumped.
  const old = { ...clusters, clusters: [{ id: "pc-c-new", name: "prod", projectId: "prj-1", chartVersion: "0.1.17", loadBalancer: "default" }] }
  await open(page, { "GET /admin/service/svc-k8s-01/k8s-clusters": old, [`GET ${lbPath("pc-c-new")}`]: { ...view, controllerProtocol: 1 } })
  await expect(page.getByRole("row").filter({ hasText: "prod" }).getByRole("button", { name: "Bump to 0.1.19" })).toBeVisible()
  await page.getByRole("button", { name: "Load balancer of prod" }).click()
  const dialog = page.getByRole("dialog")
  await expect(dialog.getByTestId("lb-controller-seen")).toContainText("It speaks protocol 1 of 2.")
  const hint = dialog.getByTestId("lb-controller-old")
  await expect(hint).toContainText("UDPNotSupported")
  await expect(hint).toContainText("no TLS from a Secret")
  await expect(hint).toContainText("Bump the cluster to the provider's chart (0.1.19)")
  await expect(hint).toContainText("sets the controller's image to the portal's")
  // The move is not without effect on what is served (drill Q1-1 of v0.11.1-rc.1): the two cases are named.
  await expect(hint).toContainText('one that carries proxcloud.io/lb-internal with a value other than "false" loses its public address')
  await expect(hint).toContainText("one whose proxcloud.io/lb-tls-secret names no usable Secret stays as it is served")
  await expect(hint).toContainText("Nothing else that is served today changes")
  await expect(hint).not.toContainText("Nothing that is served today changes")
})

test("a controller that has not called yet names no protocol", async ({ page }) => {
  await open(page, { [`GET ${lbPath("pc-c-new")}`]: { ...view, controllerLastSeen: undefined, controllerProtocol: undefined } })
  await page.getByRole("button", { name: "Load balancer of prod" }).click()
  const dialog = page.getByRole("dialog")
  await expect(dialog.getByTestId("lb-controller-seen")).toContainText("has not called the gateway yet")
  await expect(dialog.getByTestId("lb-controller-seen")).not.toContainText("protocol")
  await expect(dialog.getByTestId("lb-controller-old")).toHaveCount(0)
})

test("Enable load balancer controller on an existing cluster, and a gate that does not hold", async ({ page }) => {
  const why = "No load balancer controller: the provider runs sharedWorkers: the controller needs the project's own workers"
  await open(page, { [`GET ${lbPath("pc-c-old")}`]: null, [`POST ${lbPath("pc-c-old")}`]: { apiError: { status: 409, message: why } } })
  await page.getByRole("button", { name: "Load balancer of staging" }).click()
  const dialog = page.getByRole("dialog")
  await expect(dialog).toContainText("No controller")
  await expect(dialog).toContainText("class-only mode")
  await expect(dialog.getByTestId("lb-controller-seen")).toHaveCount(0)
  await dialog.getByRole("button", { name: "Enable load balancer controller" }).click()
  await expect(dialog.getByRole("alert")).toContainText("sharedWorkers")
  expect(await calls(page, "POST", lbPath("pc-c-old"))).toHaveLength(1)
})

// The chart that brings the CPU requests moves one cluster at a time: "Bump all" says who waits and asks again until nobody does.
test("bump all goes on until no cluster waits for its turn", async ({ page }) => {
  await page.clock.install()
  const path = "/admin/service/svc-k8s-01/k8s-clusters/bump-chart"
  const old = { ...clusters, clusters: clusters.clusters.map((c) => ({ ...c, chartVersion: "0.1.18" })) }
  await open(page, {
    "GET /admin/service/svc-k8s-01/k8s-clusters": old,
    [`POST ${path}`]: { chartVersion: "0.1.19", bumped: 1, waiting: 1, errors: {} },
  })
  await page.getByRole("button", { name: "Bump all to 0.1.19" }).click()
  await expect(page.getByRole("status").filter({ hasText: "1 cluster(s) wait for their turn" })).toBeVisible()
  await expect(page.getByRole("button", { name: "Bumping…" })).toBeDisabled()
  expect(await calls(page, "POST", path)).toHaveLength(1)
  await page.clock.fastForward(15_000)
  await expect.poll(() => calls(page, "POST", path)).toHaveLength(2)
  // Every call names the version of the click: the portal refuses it once the provider's is another one.
  for (const c of await calls(page, "POST", path)) expect(c.body).toEqual({ chartVersion: "0.1.19" })
  // Leaving the page ends it.
  await page.getByRole("link", { name: "Cloud providers" }).first().click()
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await page.clock.fastForward(60_000)
  expect(await calls(page, "POST", path)).toHaveLength(2)
})

// A release that changes only the load balancer controller (v0.11.1's candidates did): prod is on the provider's
// chart and its controller is the earlier release's. It counts as behind the pin, "Bump all" is there for it, and
// its row says what is behind and has the action. Before, the card read 1 of 2 and "Bump all" left prod out.
test("a cluster on the pin whose controller image is behind counts as behind and is bumped", async ({ page }) => {
  const behind = { ...clusters, clusters: [{ ...clusters.clusters[0], lbControllerBehind: true }, { id: "pc-c-cur", name: "tools", projectId: "prj-1", chartVersion: "0.1.19", loadBalancer: "class-only" }] }
  await open(page, {
    "GET /admin/service/svc-k8s-01/k8s-clusters": behind,
    "POST /admin/service/svc-k8s-01/k8s-clusters/bump-chart": { chartVersion: "0.1.19", bumped: 1, errors: {} },
    "POST /admin/service/svc-k8s-01/k8s-clusters/pc-c-new/bump-chart": { chartVersion: "0.1.19" },
  })
  await expect(page.getByText("1 of 2 cluster(s) behind the pin.")).toBeVisible()
  const prod = page.getByRole("row").filter({ hasText: "prod" })
  await expect(prod).toContainText("current")
  await expect(prod.getByTestId("lb-controller-behind")).toContainText("controller image behind")
  // A cluster on the pin with the portal's controller keeps "Apply settings" and says nothing.
  const tools = page.getByRole("row").filter({ hasText: "tools" })
  await expect(tools.getByTestId("lb-controller-behind")).toHaveCount(0)
  await expect(tools.getByRole("button", { name: "Apply the provider's settings to tools" })).toBeVisible()
  await expect(page.getByText("restarts the controller's pod and replaces no machine")).toBeVisible()

  await prod.getByRole("button", { name: "Update the load balancer controller of prod" }).click()
  await expect.poll(() => calls(page, "POST", "/admin/service/svc-k8s-01/k8s-clusters/pc-c-new/bump-chart")).toHaveLength(1)
  const all = page.getByRole("button", { name: "Bump all to 0.1.19" })
  await expect(all).toBeEnabled()
  await all.click()
  await expect.poll(() => calls(page, "POST", "/admin/service/svc-k8s-01/k8s-clusters/bump-chart")).toHaveLength(1)
  await expect(page.getByText("1 cluster(s) re-pinned to 0.1.19")).toBeVisible()
})
