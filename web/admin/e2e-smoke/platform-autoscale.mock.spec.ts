// Autoscaling the groups of the platform and of the sandboxes, from the settings to an apply and back to a count, against
// the mock API (src/mocks/handlers/platform.ts, which refuses what the API refuses).
import { expect, test, type Page } from "@playwright/test"
import { calls, navigate, recordCalls } from "../e2e/mock-calls.ts"

const RUN = 45_000, MODEL = "/src/pages/platform/model.ts"
test.describe.configure({ timeout: 120_000 })
const button = (page: Page, name: string) => page.getByRole("button", { name, exact: true })
const headerState = (page: Page, state: string) => expect(page.locator("[data-platform-state]")).toHaveAttribute("data-platform-state", state, { timeout: RUN })
const lastSave = async (page: Page) => (await calls(page, "PUT", /\/installations\/[^/]+$/)).at(-1)!.body.spec
const group = (page: Page, name: string) => {
  const box = page.getByRole("group", { name: `Group ${name}`, exact: true })
  return { box, on: box.getByRole("switch", { name: `Group ${name}: autoscale` }), min: box.getByLabel(`Group ${name}: minimum`), max: box.getByLabel(`Group ${name}: maximum`), count: box.getByLabel(`Group ${name}: machines`) }
}

// setup changes the mock's state before the page reads it.
async function open(page: Page, preset: string, setup = "") {
  await page.emulateMedia({ reducedMotion: "reduce" })
  await expect(async () => { // a cold dev server can lose a module: load again
    await page.goto(`/dashboard?mock-platform=${preset}`)
    await page.getByRole("link", { name: "Managed services", exact: true }).waitFor({ timeout: 10_000 })
  }).toPass({ timeout: 60_000 })
  await page.evaluate(async (src) => {
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    new Function("mockPlatform", src)(mockPlatform)
  }, setup)
  await recordCalls(page)
  await navigate(page, "/platform")
  await expect(button(page, "Save settings")).toBeVisible()
}
async function save(page: Page) {
  await button(page, "Save settings").click()
  await expect(page.getByText("Settings saved").first()).toBeVisible()
  await expect(page.getByText("Settings saved")).toHaveCount(0, { timeout: 15_000 })
}
async function apply(page: Page) {
  await button(page, "Apply this release").click()
  await headerState(page, "applying")
  await headerState(page, "ready")
}

test("a group is autoscaled, applied, and switched off again from the machines it has", async ({ page }) => {
  await open(page, "ready")
  const kamaji = group(page, "kamaji")
  await expect(kamaji.on).not.toBeChecked()
  // An untouched save names no autoscaling at all: what is stored stays.
  await save(page)
  for (const g of (await lastSave(page)).clusters[0].nodeGroups) expect(g).not.toHaveProperty("autoscale")

  await kamaji.on.click()
  await expect(kamaji.count).toHaveCount(0)
  await expect(kamaji.min).toHaveValue("1") // from the count: nothing is removed
  await expect(kamaji.box).toContainText("A machine is removed only when no tenant API server runs on it.")
  await button(page, "Save settings").click()
  await expect(kamaji.box).toContainText("Group kamaji: a maximum of at least the minimum, at most 64.")
  await expect(kamaji.max).toHaveAttribute("aria-invalid", "true")
  await kamaji.max.fill("4")
  await save(page)
  expect((await lastSave(page)).clusters[0].nodeGroups[1]).toEqual({ name: "kamaji", nodes: ["pve1"], count: 1, autoscale: { enabled: true, min: 1, max: 4 }, cores: 2, memoryMiB: 4096, diskGiB: 40 })
  await expect(page.getByText("The group runs between 1 and 4 machines.")).toBeVisible()
  await expect(page.getByText("3 worker machines, up to 6 with autoscaling, in the pool")).toBeVisible()
  await expect(page.getByRole("list", { name: "Cores and memory per node" })).toContainText("36 GiB with every autoscaled group at its maximum")
  await apply(page)

  // The autoscaler grew the group to three. Off starts there, and on again keeps the limits.
  await page.evaluate(async () => {
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    mockPlatform.machines.kamaji = 3
  })
  await save(page) // a save reads the live state again
  await expect(kamaji.on).toBeChecked()
  await kamaji.on.click()
  await expect(kamaji.count).toHaveValue("3")
  await expect(kamaji.box).toContainText("3 run now. Machines above the count are drained and removed; Cluster API chooses them")
  await kamaji.on.click()
  await expect(kamaji.max).toHaveValue("4")
  await kamaji.on.click()
  await save(page)
  expect((await lastSave(page)).clusters[0].nodeGroups[1]).toMatchObject({ count: 3, autoscale: { enabled: false } })
  await expect(page.getByText("The group becomes 3 machines, spread evenly over its nodes. 3 run now.")).toBeVisible()
})

const BUILT = `const i = mockPlatform.installations[0]
  i.spec.clusters[0].nodeGroups[0].autoscale = { enabled: true, min: 1, max: 5 }
  i.status.clusters[0].autoscale = { system: { min: 1, max: 5 } }; i.status.clusters[0].autoscaler = true
  mockPlatform.machines.system = 4;`

test("when the machines that run were not read, switching off asks for the count and saves nothing without it", async ({ page }) => {
  await open(page, "unread", BUILT)
  const system = group(page, "system")
  await expect(system.on).toBeChecked()
  await system.on.click()
  await expect(system.count).toHaveValue("")
  await expect(system.box).toContainText("How many machines run now was not read: enter the count yourself.")
  await button(page, "Save settings").click()
  await expect(system.box).toContainText("Group system: at least one machine per chosen node, at most 64.")
  expect(await calls(page, "PUT", /\/installations\/[^/]+$/)).toHaveLength(0)
})

test("a maximum below what runs blocks the apply, with the reason of the plan", async ({ page }) => {
  await open(page, "ready", BUILT)
  await group(page, "system").max.fill("2")
  await save(page)
  await expect(page.getByRole("alert").filter({ hasText: "This release cannot be applied to what is installed" }))
    .toContainText("autoscale/system: Node pve1 runs 4 machines of group system and its share of the new maximum is 2. Lower the minimum first")
  await expect(button(page, "Apply this release")).toBeDisabled()
})

test("the sandbox groups have the same switch, with what it means for a running sandbox", async ({ page }) => {
  await open(page, "sandboxready")
  const sandbox = group(page, "sandbox")
  await sandbox.on.click()
  await expect(sandbox.box).toContainText("A new machine takes sandboxes after about 25 to 45 minutes. A machine with a running sandbox is not removed.")
  await sandbox.max.fill("3")
  await save(page)
  expect((await lastSave(page)).sandbox).toMatchObject({ placement: "shared", count: 1, autoscale: { enabled: true, min: 1, max: 3 } })
  await apply(page)
  await sandbox.on.click()
  await expect(sandbox.box).toContainText("A running sandbox on a removed machine is lost.")
})

test("a platform on a release without the autoscaler does not offer the switch", async ({ page }) => {
  await open(page, "previous")
  const system = group(page, "system")
  await expect(system.on).toBeDisabled()
  await expect(system.box).toContainText("Needs a release whose cluster chart is 0.2.0 or newer.")
})

// The form's own arithmetic (model.ts): what is sent and read back, and which budgets count the maximum.
test("the settings: payload, read back, and the budgets at the maximum", async ({ page }) => {
  await open(page, "ready")
  const got = await page.evaluate(async (path) => {
    const m = await import(/* @vite-ignore */ path)
    const g = { ...m.emptyForm.groups.system, nodes: ["pve1", "pve2"], count: "2" }
    const auto = (min: string, max: string) => ({ ...g, autoscale: true, min, max })
    const form = (groups: object, more: object = {}) => ({ ...m.emptyForm, prefix: "10.90.0.0/24", gateway: "10.90.0.1", seedAddress: "10.90.0.5", endpoint: "10.90.0.10", nodeRange: "10.90.0.20-10.90.0.33",
      metallbRange: "10.90.0.100-10.90.0.150", groups: { system: g, kamaji: g, dbaas: g, ...groups }, ...more })
    const problems = (f: object, field: RegExp) => m.validate(f).filter((p: { field: string }) => field.test(p.field)).map((p: { message: string }) => p.message)
    const sent = (x: object) => m.formToSpec(form({ system: x })).clusters[0].nodeGroups[0]
    const back = (autoscale?: object) => {
      const f = m.specToForm("lab", { clusters: [{ nodeGroups: [{ name: "system", nodes: ["pve1"], count: 2, cores: 4, memoryMiB: 8192, diskGiB: 40, ...(autoscale ? { autoscale } : {}) }] }] }).groups.system
      return [f.autoscale, f.count, f.min, f.max, f.stored]
    }
    const sandbox = { ...m.emptyForm.sandbox, placement: "separate", nodeRange: "10.90.0.64/29", machines: auto("2", "6"), system: g }
    const site = (min: number, max: number) => ({ status: { clusters: [{ name: "pc-platform", autoscale: { system: { min, max } } }] } })
    return {
      // Off: a group no run autoscaled, one that has 5 machines, one whose machines were not read, one a run built with
      // equal limits or switched off again (its count is then on record), and the separate sandbox cluster's own record.
      off: [[undefined, undefined], [site(2, 6), { groups: { system: 5 } }], [site(2, 6), undefined], [site(3, 3), undefined], [{ status: { sandbox: { autoscale: { system: { min: 1, max: 4 } } } } }, { groups: { system: 4 } }]]
        .map(([installation, live]) => ({ ...auto("2", "6"), ...m.switchAutoscale(auto("2", "6"), false, "system", installation, live) }.count)),
      onAgain: [m.switchAutoscale(g, true, "system").min, m.switchAutoscale({ ...g, min: "3", max: "6" }, true, "system").min],
      fixed: sent(g).autoscale, storedOff: sent({ ...g, stored: true }).autoscale, on: sent(auto("2", "6")), blankCount: sent({ ...auto("2", "6"), count: "" }).count,
      sandboxSent: [m.formToSpec(form({}, { sandbox })).sandbox.autoscale, m.formToSpec(form({}, { sandbox: { ...sandbox, system: auto("2", "3") } })).sandbox.system.autoscale],
      back: [back(), back({ enabled: false, min: 2, max: 6 }), back({ enabled: true, min: 2, max: 6 })],
      limits: [["1", "6"], ["3", "2"], ["2", "65"], ["x", "6"], ["2", "2"]].map(([min, max]) => problems(form({ system: auto(min, max) }), /^system-/)),
      range: [problems(form({}), /nodeRange/), problems(form({ system: auto("2", "6") }), /nodeRange/)],
      sandboxRange: problems(form({}, { sandbox }), /sbxRange/).at(-1),
      memory: m.plannedMemory(form({ system: auto("2", "5") })),
      preset: m.applyPreset("homelab", form({ system: auto("2", "5") }), { nodes: [{ node: "pve1", maxMiB: 0, freeMiB: 0 }], three: false }).form.groups.system,
    }
  }, MODEL)
  expect(got.off).toEqual(["2", "5", "", "3", "4"])
  expect(got.onAgain).toEqual(["2", "3"])
  expect(got.fixed, "nothing stored: the body is the one of an earlier console").toBeUndefined()
  expect(got.storedOff, "off is said in words: a group without the block keeps the stored one").toEqual({ enabled: false })
  expect(got.on).toEqual({ nodes: ["pve1", "pve2"], name: "system", count: 2, autoscale: { enabled: true, min: 2, max: 6 }, cores: 4, memoryMiB: 8192, diskGiB: 40 })
  expect(got.blankCount).toBe(2)
  expect(got.sandboxSent).toEqual([{ enabled: true, min: 2, max: 6 }, { enabled: true, min: 2, max: 3 }])
  expect(got.back).toEqual([[false, "2", "", "", false], [false, "2", "2", "6", true], [true, "2", "2", "6", true]])
  const low = "Group system: a minimum of at least one machine per chosen node.", high = "Group system: a maximum of at least the minimum, at most 64."
  expect(got.limits).toEqual([[low], [high], [high], [low], []])
  // 2 control plane machines (one more during an update), 3 x 2 machines and 6 spares are 14; four more at the maximum.
  expect(got.range[0]).toEqual([])
  expect(got.range[1]).toEqual(["Node range: it holds 14 addresses; 12 machines (autoscaled groups at their maximum) and 6 spare for updates need 18."])
  expect(got.sandboxRange).toBe("Sandbox range: it holds 8 addresses; the sandbox machines (autoscaled groups at their maximum) and one spare per node need 12.")
  // Each node: one machine of each group at the minimum; at the maximum 5 split 3 and 2.
  expect(got.memory.pve1).toMatchObject({ need: 3 * 8192, max: 5 * 8192 })
  expect(got.memory.pve2).toMatchObject({ need: 3 * 8192, max: 4 * 8192 })
  expect(got.preset).toMatchObject({ autoscale: false, count: "1" })
})
