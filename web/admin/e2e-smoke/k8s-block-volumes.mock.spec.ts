// Block volumes of tenant Kubernetes clusters, against the mock API (src/mocks/handlers/blockVolumes.ts): the Proxmox
// provider's token, the Kubernetes provider's state and clusters, and what the Managed services page says.
import { expect, test, type Page } from "@playwright/test"
import { calls, navigate, recordCalls } from "../e2e/mock-calls.ts"

test.describe.configure({ timeout: 90_000 })
const PVE = "svc-proxmox-01"
const pvePath = `/admin/service/${PVE}/block-volumes`
const stateLine = (page: Page) => page.getByTestId("block-volumes-state")
const button = (page: Page, name: string) => page.getByRole("button", { name, exact: true })
const inDialog = (page: Page, name: string) => page.getByRole("dialog").getByRole("button", { name, exact: true })

// open loads the mock in a preset, changes its listener and token, and answers the Kubernetes provider's id.
async function open(page: Page, preset: string, set: { gateway?: boolean; token?: string } = {}) {
  await page.emulateMedia({ reducedMotion: "reduce" })
  await expect(async () => { // a cold dev server can lose a module of the first load
    await page.goto(`/dashboard?mock-platform=${preset}`)
    await page.getByRole("link", { name: "Managed services", exact: true }).waitFor({ timeout: 10_000 })
  }).toPass({ timeout: 60_000 })
  const kubernetes = await page.evaluate(async ([set, pve]) => {
    const { mockBlockVolumes } = await import(/* @vite-ignore */ "/src/mocks/handlers/blockVolumes.ts" as string)
    const { db } = await import(/* @vite-ignore */ "/src/mocks/db.ts" as string)
    if (set.gateway !== undefined) mockBlockVolumes.gateway = set.gateway
    if (set.token !== undefined) db.services.find((s: { id: string }) => s.id === pve).config.csiGatewayTokenId = set.token
    return db.services.find((s: { config: { provider: string } }) => s.config.provider === "kamaji")?.id as string
  }, [set, PVE] as const)
  await recordCalls(page)
  return kubernetes
}
const provider = (page: Page, id: string) => navigate(page, `/system/cloud-providers/${id}`)

test("the operator turns block volumes on, repairs and replaces the token", async ({ page }) => {
  await open(page, "ready", { token: "" }) // a site from before: installed, listener on, no token
  await provider(page, PVE)
  await expect(stateLine(page)).toContainText("press Turn on block volumes on that provider's page")
  await expect(page.getByText("give the profiles a store of their own")).toBeVisible()
  await expect(button(page, "New token")).toHaveCount(0)
  await button(page, "Turn on block volumes").click()
  await expect(stateLine(page)).toContainText("one StorageClass per storage profile that holds boot disks (std). Default: std.")
  await button(page, "Check and repair").click()
  await expect.poll(() => calls(page, "POST", pvePath)).toHaveLength(2)
  await expect(button(page, "New token")).toBeEnabled()
  await button(page, "New token").click()
  expect(await calls(page, "POST", pvePath)).toHaveLength(2) // the confirmation comes first
  await inDialog(page, "Make a new token").click()
  await expect(page.getByRole("dialog")).toHaveCount(0)
  expect((await calls(page, "POST", pvePath)).map((c) => c.body)).toEqual([{ rotate: false }, { rotate: false }, { rotate: true }])
  await expect(page.getByLabel("command that removes the replaced token", { exact: true })).toHaveCount(0)
})

test("a replaced token the portal did not make is named with the command that removes it", async ({ page }) => {
  await open(page, "ready", { token: "csi@pve!gateway" })
  await provider(page, PVE)
  await button(page, "New token").click()
  await inDialog(page, "Make a new token").click()
  await expect(page.getByLabel("command that removes the replaced token", { exact: true })).toHaveText("pveum user token remove csi@pve gateway")
})

test("with the listener off every page says how to turn it on, and no token is offered", async ({ page }) => {
  const kubernetes = await open(page, "ready", { gateway: false, token: "" })
  const how = "run ./proxcloud-up.sh install --cluster-gateway <address> on the portal's host"
  await navigate(page, "/platform")
  await expect(page.getByRole("alert").filter({ hasText: "Tenant Kubernetes clusters get no block volumes" })).toContainText(how)
  await button(page, "Check").click()
  await expect(page.getByRole("status").filter({ hasText: "No check failed" })).toBeVisible()
  const todo = page.getByRole("list", { name: "What to do", exact: true })
  await expect(todo).toContainText("Nothing stops the install")
  await expect(page.getByText("A new cluster also gets a load balancer controller when the Kubernetes provider has a load balancer network and flavor saved.").first()).toBeVisible()
  await expect(todo.getByRole("link", { name: "Open the Proxmox provider's page" })).toHaveAttribute("href", `/system/cloud-providers/${PVE}`)

  await provider(page, PVE)
  await expect(stateLine(page)).toContainText(how)
  await expect(button(page, "Turn on block volumes")).toHaveCount(0)
  await expect(button(page, "Check and repair")).toHaveCount(0)

  await provider(page, kubernetes)
  await expect(stateLine(page)).toContainText(how)
  await expect(page.getByRole("list", { name: "Proxmox providers" }).getByRole("link")).toHaveAttribute("href", `/system/cloud-providers/${PVE}`)
  await button(page, "Enable block volumes on tools").click()
  await expect(page.getByRole("dialog").getByRole("alert")).toContainText(how)
  await expect(inDialog(page, "Enable block volumes")).toBeDisabled()
})

test("an install makes the token, and existing clusters get block volumes one at a time", async ({ page }) => {
  const kubernetes = await open(page, "ready")
  await navigate(page, "/platform")
  await expect(page.getByText("What this release does not do")).toBeVisible()
  await expect(page.getByText("Tenant Kubernetes clusters get no block volumes")).toHaveCount(0)

  await provider(page, kubernetes)
  await expect(stateLine(page)).toContainText("Block volumes are on")
  const row = (name: string) => page.getByRole("row").filter({ hasText: name })
  await expect(row("shop")).toContainText("Block: std")
  await expect(row("shop").getByRole("button", { name: /Enable block volumes/ })).toHaveCount(0)
  // Shared workers: the operator's own controller stays, so there is nothing to move and nothing to enable.
  await expect(row("lab")).toContainText("Block: std")
  await expect(row("lab").getByRole("link", { name: /Older controller/ })).toHaveCount(0)
  await expect(row("lab").getByRole("button", { name: /Enable block volumes/ })).toHaveCount(0)
  await expect(row("archive").getByRole("link", { name: "Older controller: move it to the gateway" })).toHaveAttribute("href", /kubernetes-clusters#the-older-controller-inside-the-cluster$/)
  const path = (id: string) => `/admin/service/${kubernetes}/k8s-clusters/${id}/block-volumes`
  const sent = async (id: string) => (await calls(page, "POST", path(id))).map((c) => c.path.split("?")[1] ?? "")

  // An old chart: refused with what to do first.
  await button(page, "Enable block volumes on early").click()
  await expect(page.getByRole("dialog").getByRole("alert")).toContainText("Apply the platform update to 0.1.20 first")
  await expect(inDialog(page, "Enable block volumes")).toBeDisabled()
  await inDialog(page, "Cancel").click()

  // No storage: no default class is taken from anyone.
  await button(page, "Enable block volumes on tools").click()
  await expect(page.getByTestId("block-volumes-plan")).toContainText("Default: std.")
  await expect(page.getByRole("dialog").getByRole("checkbox")).toHaveCount(0)
  await inDialog(page, "Enable block volumes").click()
  await expect(page.getByRole("dialog")).toHaveCount(0)
  await expect(row("tools")).toContainText("Block: std")
  expect(await sent("pc-c-none")).toEqual(["dryRun=true&makeDefault=true", ""])

  // A NAS share is the default class: nothing is sent before the tick.
  await expect(row("media")).toContainText("No block volumes")
  await button(page, "Enable block volumes on media").click()
  await expect(page.getByRole("dialog")).toContainText("The cluster's default StorageClass is shared-file. With block volumes the default becomes std.")
  await expect(inDialog(page, "Enable block volumes")).toBeDisabled()
  await page.getByRole("dialog").getByRole("checkbox", { name: "Make std the default class" }).check()
  await inDialog(page, "Enable block volumes").click()
  await expect(page.getByRole("dialog")).toHaveCount(0)
  expect(await sent("pc-c-nfs")).toEqual(["dryRun=true&makeDefault=true", "makeDefault=true"])

  // A cluster the portal cannot read: the operator may go on without the check.
  await button(page, "Enable block volumes on vault").click()
  await expect(page.getByRole("dialog").getByRole("alert")).toContainText("Its API allowlist may leave the portal out")
  await expect(inDialog(page, "Enable block volumes")).toBeDisabled()
  await page.getByRole("dialog").getByRole("checkbox", { name: "Go on without the check" }).check()
  await expect(page.getByRole("dialog")).toContainText("The cluster was not read")
  await inDialog(page, "Enable block volumes").click()
  await expect(page.getByRole("dialog")).toHaveCount(0)
  expect(await sent("pc-c-closed")).toEqual(["dryRun=true&makeDefault=true", "dryRun=true&makeDefault=true&skipClusterCheck=true", "skipClusterCheck=true"])
})

test("the page for an install without managed services says that the command asks for the gateway address", async ({ page }) => {
  await open(page, "disabled")
  await navigate(page, "/platform")
  await expect(page.getByLabel("install command", { exact: true })).toBeVisible()
  await expect(page.getByText(/It asks for the gateway address/)).toContainText("The answer none leaves them off")
})
