import { expect, test, type Page } from "@playwright/test"

// Block volumes of a managed cluster, on the production build: what the create form and the cluster page say when the
// location has none, and turning them on for a cluster made without them. The session and the API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }
const at = { serviceId: "svc", region: "r1" }
const NONE = "Clusters at this location get no block volumes. A PersistentVolumeClaim stays Pending unless the cluster has another StorageClass. Ask your platform operator."
const CHANGE = "The cluster's default StorageClass is shared-file. With block volumes the default becomes std. Existing volumes stay as they are, but a later claim that names no class lands on std, and one that asks for ReadWriteMany then stays Pending."

type Answer = { status: number; message: string } | { result: unknown }
type Cluster = { storage_classes: string[]; rwx: boolean; status?: string }

// serve answers the console's calls; enable answers ENABLE_BLOCK_VOLUMES, and the returned list holds what was sent.
async function serve(page: Page, blockVolumes: object | undefined, cluster: Cluster, enable: (makeDefault: boolean) => Answer = () => ({ status: 500, message: "not expected" })) {
  const sent: unknown[] = []
  const row = () => ({
    id: "k1", type: "KUBERNETES_CLUSTER", ...at, projectId: "p1", externalId: "pc-c-1",
    data: { cluster: { id: "pc-c-1", name: "prod", version: "1.35.10", chart_version: "0.1.20", status: "READY", sync_status: "Synced", endpoint: "10.0.0.5:6443", cp_replicas: 1, node_groups: [], ...cluster } },
  })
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
    if (path === "/project/p1/service") {
      return ok([{ id: "svc", type: "CLOUD", provider: "kamaji", status: "PUBLIC", kubernetesVersions: ["1.35.10"], kubernetesPlatformVersion: "0.1.20", ...(blockVolumes ? { kubernetesBlockVolumes: blockVolumes } : {}) }])
    }
    if (path === "/project/p1/resource-types") return ok([{ ...at, provider: "kamaji", resourceTypes: ["KUBERNETES_CLUSTER"] }])
    if (path === "/project/p1/resource?type=KUBERNETES_CLUSTER") return ok([row()])
    if (path.startsWith("/project/p1/resource?")) return ok([])
    if (path === "/project/p1/cloud/k1/action") {
      const body = request.postDataJSON()
      if (body.action !== "ENABLE_BLOCK_VOLUMES") return ok({ result: null })
      sent.push(body)
      const answer = enable(body.data.makeDefault)
      return "result" in answer ? ok(answer) : refuse(answer.status, answer.message)
    }
    return refuse(404, "not found")
  })
  return sent
}
const box = (page: Page) => page.getByTestId("k8s-no-block-volumes")
const turnOn = (page: Page) => page.getByRole("button", { name: "Turn on block volumes" })

test("a location without block volumes: the create form and the cluster page say so, and offer nothing", async ({ page }) => {
  await serve(page, { available: false, existing: false, message: NONE }, { storage_classes: [], rwx: false })
  await page.goto("/p/p1/kubernetes/k1")
  await expect(box(page)).toContainText("No storage in this cluster")
  await expect(box(page)).toContainText(NONE)
  await expect(turnOn(page)).toHaveCount(0)
  await page.getByRole("button", { name: "All clusters" }).click()
  await page.getByRole("button", { name: "Create cluster" }).first().click()
  await expect(page.getByRole("dialog").getByRole("note")).toHaveText(NONE)
})

test("a location with block volumes: the create form is silent, and a cluster without storage gets them", async ({ page }) => {
  const cluster: Cluster = { storage_classes: [], rwx: false }
  const sent = await serve(page, { available: true, existing: true }, cluster, () => {
    cluster.storage_classes = ["std"]
    return { result: { storageClasses: ["std"], defaultClass: "std" } }
  })
  await page.goto("/p/p1/kubernetes")
  await page.getByRole("button", { name: "Create cluster" }).first().click()
  await expect(page.getByRole("dialog")).toContainText("Network")
  await expect(page.getByRole("dialog").getByRole("note")).toHaveCount(0)
  await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click()

  await page.getByRole("button", { name: "prod", exact: true }).click()
  await turnOn(page).click()
  const dialog = page.getByRole("dialog", { name: "Turn on block volumes for prod" })
  await expect(dialog).toContainText("billed like a volume of the project")
  await expect(dialog).toContainText("No node is replaced")
  expect(sent).toEqual([])
  await dialog.getByRole("button", { name: "Turn on", exact: true }).click()
  await expect(dialog).toHaveCount(0)
  expect(sent).toEqual([{ action: "ENABLE_BLOCK_VOLUMES", data: { makeDefault: false } }])
  await expect(box(page)).toHaveCount(0)
  await expect(page.getByText("StorageClass std (ReadWriteOnce)")).toBeVisible()
})

test("new clusters get none and this one may: the page still offers it", async ({ page }) => {
  const cluster: Cluster = { storage_classes: [], rwx: false }
  await serve(page, { available: false, existing: true, message: NONE }, cluster, () => {
    cluster.storage_classes = ["std"]
    return { result: { storageClasses: ["std"], defaultClass: "std" } }
  })
  await page.goto("/p/p1/kubernetes/k1")
  await turnOn(page).click()
  await page.getByRole("dialog").getByRole("button", { name: "Turn on", exact: true }).click()
  await expect(page.getByText("StorageClass std (ReadWriteOnce)")).toBeVisible()
  await page.getByRole("button", { name: "All clusters" }).click()
  await page.getByRole("button", { name: "Create cluster" }).first().click()
  await expect(page.getByRole("dialog").getByRole("note")).toHaveText(NONE)
})

test("a cluster with a NAS share: the default class changes only after a second press", async ({ page }) => {
  const sent = await serve(page, { available: true, existing: true }, { storage_classes: [], rwx: true }, (makeDefault) => makeDefault
    ? { result: { storageClasses: ["std"], defaultClass: "std" } }
    : { status: 409, message: `${CHANGE} Send makeDefault: true to go on.` })
  await page.goto("/p/p1/kubernetes/k1")
  await expect(box(page)).toContainText("Its only storage is a NAS share")
  await turnOn(page).click()
  const dialog = page.getByRole("dialog")
  await dialog.getByRole("button", { name: "Turn on", exact: true }).click()
  await expect(dialog.getByRole("alert")).toHaveText(CHANGE)
  expect(sent).toHaveLength(1)
  await dialog.getByRole("button", { name: "Turn on and change the default" }).click()
  await expect(dialog).toHaveCount(0)
  expect(sent).toEqual([false, true].map((makeDefault) => ({ action: "ENABLE_BLOCK_VOLUMES", data: { makeDefault } })))
})

test("a refusal stays in the dialog, and a cluster the platform works on waits", async ({ page }) => {
  const why = "The portal cannot read this cluster: its API allowlist may leave the portal out. Ask your platform operator."
  const cluster: Cluster = { storage_classes: [], rwx: false }
  await serve(page, { available: true, existing: true }, cluster, () => ({ status: 409, message: why }))
  await page.goto("/p/p1/kubernetes/k1")
  await turnOn(page).click()
  await page.getByRole("dialog").getByRole("button", { name: "Turn on", exact: true }).click()
  await expect(page.getByRole("dialog").getByRole("alert")).toHaveText(why)
  await expect(box(page)).toHaveCount(1)

  cluster.status = "PROGRESSING"
  await page.reload()
  await expect(turnOn(page)).toBeDisabled()
  await expect(box(page)).toContainText("Wait until the platform has finished its current work on the cluster.")
})
