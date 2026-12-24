import { expect, test, type Page } from "@playwright/test"

// A project on two Proxmox clusters, on the production build. Both number their VMs from 100, so the server 101 of one
// and the server 101 of the other are two servers: no page may join their rows by the number, or send it alone. The
// session and the API are answered here. Location a is the project's first one.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }

type Sent = { path: string; service: string; body: { type?: string; action?: string; data?: Record<string, unknown> } }

const row = (at: string, type: string, externalId: string, data: object) =>
  ({ id: `${type.toLowerCase()}-${at}-${externalId}`, type, externalId, serviceId: at, region: `r-${at}`, projectId: "p1", data })
const both = (make: (at: string) => object[]) => ["a", "b"].flatMap(make)
const volume = (at: string, slot: string, status: string) => row(at, "VOLUME", `z:vm-101-${slot}`, { volume: {
  name: `${slot}-of-${at}`, size: 5, status, vmid: 101, slot, attachments: status === "in-use" ? [{ server_id: "101", device: slot }] : [],
} })
const rows: Record<string, object[]> = {
  SERVER: both((at) => [row(at, "SERVER", "101", { server: { name: `web-${at}`, status: "ACTIVE" } })]),
  VOLUME: both((at) => [volume(at, "disk1", "in-use"), volume(at, "free1", "available")]),
  IMAGE: both((at) => [row(at, "IMAGE", "105", { image: { id: "105", name: `image-of-${at}`, status: "active" } })]),
  LOAD_BALANCER: [row("b", "LOAD_BALANCER", "lb-1", { loadbalancer: { id: "1", name: "lb-of-b", status: "ACTIVE", networkId: "v1", publicNetworkId: "vmbr1", listeners: [],
    pools: [{ name: "web", protocol: "tcp", algorithm: "roundrobin", members: [] }] } })],
}

async function open(page: Page, path: string) {
  const sent: Sent[] = []
  await page.addInitScript(([key, user]) => { sessionStorage.setItem(key, user) }, [
    `oidc.user:${ISSUER}:proxcloud-ui`,
    JSON.stringify({ access_token: "at", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600, profile: { sub: "u-1", email: "pat@example.com" } }),
  ])
  await page.route(`${ISSUER}/**`, (route) => route.fulfill({ status: 404, headers: CORS }))
  await page.route(`${API}/**`, (route) => {
    const request = route.request(), url = request.url().slice(API.length), service = request.headers()["x-service-id"] ?? ""
    const ok = (data: unknown) => route.fulfill({ headers: CORS, json: { data } })
    const services = ["a", "b"].map((at) => ({ serviceId: at, region: `r-${at}` }))
    const project = { id: "p1", name: "p1", status: "ENABLED", services }
    if (request.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    if (url === "/user") return ok({ id: "u-1", sub: "u-1", email: "pat@example.com" })
    if (url === "/project") return ok([project])
    if (url === "/project/p1") return ok(project)
    if (url === "/project/p1/service") return ok(["a", "b"].map((id) => ({ id, type: "CLOUD", status: "PUBLIC", provider: "proxmox" })))
    if (url === "/project/p1/resource-types") return ok(services.map((s) => ({ ...s, provider: "proxmox", displayName: `City ${s.serviceId}`, resourceTypes: ["SERVER", "VOLUME"] })))
    if (url === "/init/p1") return ok({ features: { a: ["serverRebuild", "serverSnapshots"], b: ["serverRebuild", "serverSnapshots"] } })
    if (url.startsWith("/project/p1/quota-usage")) return ok({ serviceId: service, storage: {}, gpu: { limits: {}, usage: {} }, warnings: [] })
    if (url.startsWith("/project/p1/resource?")) return ok(rows[/[?&]type=(\w+)/.exec(url)?.[1] ?? ""] ?? [])
    if (request.method() === "GET" && url.startsWith("/project/p1/cloud/")) return ok(Object.values(rows).flat().find((r) => url.endsWith(`/${(r as { id: string }).id}`)))
    if (request.method() === "POST" && url.startsWith("/project/p1/cloud")) {
      const body = request.postDataJSON()
      if (body.action === "LIST_VOLUME_TYPES") return ok({ result: [{ name: `type-of-${service}` }] })
      if (body.action === "PUBLIC_IMAGES") return ok({ result: [{ id: "os", name: `os-of-${service}` }] })
      if (body.type || /TACH$/.test(body.action)) sent.push({ path: url, service, body })
      return ok({ result: [] })
    }
    return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })
  await page.goto(path)
  return sent
}

test("a server's page shows and offers what is in its own location, and names the server by its id", async ({ page }) => {
  const sent = await open(page, "/p/p1/servers/server-b-101")
  await page.getByRole("tab", { name: "Volumes" }).click()
  await expect(page.getByRole("cell", { name: "disk1-of-b" })).toBeVisible()
  await expect(page.getByRole("cell", { name: "disk1-of-a" })).toHaveCount(0)
  await page.getByRole("combobox").click()
  await expect(page.getByRole("option")).toHaveText([/free1-of-b/])
  await page.getByRole("option").click()
  await page.getByRole("button", { name: "Attach volume" }).click()
  await expect.poll(() => sent.length).toBe(1)
  await page.getByRole("button", { name: "Detach" }).click()
  await expect.poll(() => sent).toEqual([
    { path: "/project/p1/cloud/volume-b-z:vm-101-free1/action", service: "b", body: { action: "ATTACH", data: { serverId: "server-b-101" } } },
    { path: "/project/p1/cloud/volume-b-z:vm-101-disk1/action", service: "b", body: { action: "DETACH", data: { serverId: "server-b-101" } } },
  ])
  // The image 105 of the other location is another image.
  await page.getByRole("button", { name: "More actions" }).click()
  await page.getByRole("menuitem", { name: "Rebuild" }).click()
  await page.getByRole("dialog").getByRole("combobox").click()
  await expect(page.getByRole("option")).toHaveText(["os-of-b", "image-of-b"])
})

test("the Volumes page names each volume's own server, and makes a volume where its server is", async ({ page }) => {
  const sent = await open(page, "/p/p1/volumes")
  for (const at of ["a", "b"]) await expect(page.getByRole("row", { name: new RegExp(`disk1-of-${at}`) })).toContainText(`web-${at}`)
  await page.getByRole("button", { name: "Create volume" }).first().click()
  const dialog = page.getByRole("dialog")
  await expect(dialog.getByText("type-of-a")).toBeVisible()
  await dialog.getByRole("combobox", { name: "Server" }).click()
  await page.getByRole("option", { name: "web-b" }).click()
  await expect(dialog.getByText("type-of-b")).toBeVisible()
  await dialog.getByRole("button", { name: "Create volume" }).click()
  await expect.poll(() => sent).toEqual([
    { path: "/project/p1/cloud", service: "b", body: { type: "VOLUME", data: { size: 10, type: "type-of-b", serverId: "server-b-101" } } },
  ])
})

test("a load balancer offers the servers of its own location", async ({ page }) => {
  await open(page, "/p/p1/load-balancers/load_balancer-b-lb-1")
  await page.getByRole("button", { name: "Add server" }).click()
  await page.getByRole("combobox", { name: "Server", exact: true }).click()
  await expect(page.getByRole("option")).toHaveText(["web-b"])
})

test("a new server is offered the project's images of the chosen location", async ({ page }) => {
  await open(page, "/p/p1/servers/new")
  await expect(page.getByRole("button", { name: /image-of-a/ })).toBeVisible()
  await expect(page.getByRole("button", { name: /image-of-b/ })).toHaveCount(0)
  await page.getByRole("button", { name: /City b/ }).click()
  await expect(page.getByRole("button", { name: /image-of-b/ })).toBeVisible()
  await expect(page.getByRole("button", { name: /image-of-a/ })).toHaveCount(0)
})
