// The database engines of the install settings, against the mock API (src/mocks/handlers/platform.ts). Presets: engines
// (nothing saved, a BOM that can sell MariaDB), enginesready (installed, with the operator and without the sale). The
// first test is the form's own rules, called in the page.
import { AxeBuilder } from "@axe-core/playwright"
import { expect, test, type Page } from "@playwright/test"
import { calls, navigate, recordCalls } from "./mock-calls.ts"

const MODEL = "/src/pages/platform/model.ts"
const sell = (page: Page) => page.getByRole("checkbox", { name: "Sell MariaDB" })
const needs = (page: Page) => page.getByRole("list", { name: "What MariaDB needs" })
const disk = (page: Page) => page.getByLabel("Group dbaas: Disk (GiB)")

async function open(page: Page, preset = "") {
  await page.emulateMedia({ reducedMotion: "reduce" })
  await page.goto(`/platform${preset ? `?mock-platform=${preset}` : ""}`)
  await expect(page.getByRole("heading", { name: "Managed services", exact: true })).toBeVisible()
}

async function expectAccessible(page: Page) {
  await expect(page.locator("[data-sonner-toast]")).toHaveCount(0, { timeout: 10_000 })
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze()
  expect(results.violations.map((v) => ({ id: v.id, nodes: v.nodes.slice(0, 5).map((n) => n.target.join(" ")) }))).toEqual([])
}

test("the form's rules: which release sells MariaDB, what is sent, the ceiling and the disk of a preset", async ({ page }) => {
  await open(page)
  const got = await page.evaluate(async (path) => {
    const m = await import(/* @vite-ignore */ path)
    const bom = (chart?: string, operator = true) => ({ components: operator ? [{ name: "mariadb-operator", feature: "db-mariadb" }] : [], ...(chart ? { tenantCharts: { database: { version: chart } } } : {}) })
    const sent = (mariadb: boolean, databases?: unknown) => m.formToSpec({ ...m.emptyForm, mariadb }, databases ? { databases } : undefined).databases
    const site = { nodes: [{ node: "pve1", maxMiB: 0, freeMiB: 0 }], three: true }
    const size = (f: { groups: { dbaas: { diskGiB: string } } }) => f.groups.dbaas.diskGiB
    const preset = (name: string, mariadb: boolean) => m.applyPreset(name, { ...m.emptyForm, mariadb }, site).form
    return {
      sells: ["0.6.3", "0.7.0", "0.10.0", "0.7.0-rc.1", ""].map((v) => m.bomSellsMariaDB(bom(v || undefined))),
      noOperator: m.bomSellsMariaDB(bom("0.7.0", false)),
      nothing: "databases" in m.formToSpec(m.emptyForm),
      on: sent(true), off: sent(false, { engines: ["mariadb"], offer: ["mariadb"] }),
      kept: [sent(false, { engines: ["mariadb"] }), sent(true, { engines: ["mariadb"], offer: ["mariadb"] })],
      onAgain: sent(true, { engines: ["mariadb", "later"], offer: ["later"] }),
      read: [undefined, { engines: ["mariadb"] }, { engines: ["mariadb"], offer: ["mariadb"] }].map((databases) => m.specToForm("lab", { databases }).mariadb),
      ceiling: ["40", "160", "320", ""].map(m.mariadbCeiling),
      presets: [["standard", true], ["standard", false], ["homelab", true]].map(([p, on]) => size(preset(p as string, on as boolean))),
      after: size(m.sellMariaDB(preset("standard", false), true, "standard")),
      back: size(m.sellMariaDB(preset("standard", true), false, "standard")),
      homelab: size(m.sellMariaDB(preset("homelab", false), true, "homelab")),
      custom: size(m.sellMariaDB(m.emptyForm, true, "custom")),
      own: size(m.sellMariaDB({ ...m.emptyForm, groups: { ...m.emptyForm.groups, dbaas: { ...m.emptyForm.groups.dbaas, diskGiB: "100" } } }, true, "standard")),
    }
  }, MODEL)
  expect(got).toEqual({
    sells: [false, true, true, true, false], noOperator: false, nothing: false,
    on: { engines: ["mariadb"], offer: ["mariadb"] }, off: { engines: ["mariadb"], offer: [] },
    kept: [{ engines: ["mariadb"] }, { engines: ["mariadb"], offer: ["mariadb"] }],
    onAgain: { engines: ["later", "mariadb"], offer: ["later", "mariadb"] },
    read: [false, false, true], ceiling: [4, 16, 32, 0], presets: ["160", "40", "40"], after: "160", back: "40", homelab: "40", custom: "40", own: "100",
  })
})

test("what is said about MariaDB now comes from what a run recorded and the provider, not from the tick", async ({ page }) => {
  await open(page)
  const got = await page.evaluate(async (path) => {
    const m = await import(/* @vite-ignore */ path)
    const built = { components: [{ name: "mariadb-operator" }], databaseEngines: ["mariadb"] }
    const provider = (mariadb?: unknown) => ({ config: { database: { engines: { postgresql: { versions: ["17"] }, ...(mariadb ? { mariadb } : {}) } } } })
    const sold = provider({ versions: ["11.8"] }), closed = provider({ versions: ["11.8"], closed: true })
    return [
      m.mariadbNow(undefined, undefined, true), m.mariadbNow({ components: [] }, provider(), true),
      m.mariadbNow({ databaseEngines: ["mariadb"] }, provider(), true), // the first run failed after it wrote its note
      m.mariadbNow(built, undefined, false),
      m.mariadbNow(built, provider(), false), m.mariadbNow(built, closed, false), m.mariadbNow(built, closed, true),
      m.mariadbNow(built, sold, true), m.mariadbNow(built, sold, false),
    ]
  }, MODEL)
  const off = "Installed, not on sale: customers cannot create a MariaDB database.", on = "On sale now: customers can create MariaDB databases."
  const later = " The tick changes that once the settings are saved and an apply has succeeded."
  expect(got).toEqual(["", "", "Not installed yet: an apply began to install MariaDB's operator, and none has finished.",
    "MariaDB's operator is installed. Whether customers can create MariaDB databases was not read.", off, off, off + later, on, on + later])
})

test("the price rule stands beside the tick before the save: missing, there, not checked", async ({ page }) => {
  await open(page, "engines")
  const missing = page.getByText("No price rule matches MariaDB databases, so they would be billed as zero.")
  await expect(sell(page)).not.toBeChecked()
  await expect(missing).toBeVisible()
  await expectAccessible(page)
  for (const [answer, text] of [[{ unpricedDatabaseEngines: [] }, "A price rule matches MariaDB databases"], [{ unpricedDatabaseEngines: null }, "was not checked"],
    [{ apiError: { status: 403, message: "no" } }, "was not checked"]] as const) {
    await recordCalls(page, { "GET /admin/setup/status": "apiError" in answer ? answer : { serviceId: "", live: false, steps: [], ...answer } })
    await navigate(page, "/system/price-plans")
    await expect(page.getByRole("heading", { name: "Managed services", exact: true })).toHaveCount(0)
    await navigate(page, "/platform")
    await sell(page).check()
    await expect(needs(page)).toContainText(text)
    await expect(missing).toHaveCount(0)
  }
  // Where MariaDB cannot be sold and nobody asks for it, its price is no news.
  await open(page)
  await expect(sell(page)).toBeDisabled()
  await expect(missing).toHaveCount(0)
})

test("a new installation sells MariaDB: what it needs stands beside the tick, and Standard takes the larger disk", async ({ page }) => {
  await open(page, "engines")
  await expect(page.getByRole("checkbox", { name: "PostgreSQL, always there" })).toBeDisabled()
  await expect(needs(page)).toHaveCount(0)
  await page.getByRole("radio", { name: /^Standard/ }).check()
  await expect(disk(page)).toHaveValue("40")
  await sell(page).check()
  await expect(disk(page)).toHaveValue("160")
  await expect(needs(page)).toContainText("up to about 16 GiB of data")
  await expect(needs(page)).toContainText("Without object storage (Managed S3 below) MariaDB databases have no backups.")
  await expect(needs(page)).not.toContainText("tight")
  await disk(page).fill("80")
  await expect(needs(page)).toContainText("up to about 8 GiB of data")
  await page.getByRole("checkbox", { name: "Enable the tenant and internal stores together" }).check()
  await page.getByLabel("Capacity (GiB)").fill("500")
  await expect(needs(page)).toContainText("the internal store, which has 500 GiB")
  await page.getByLabel("Group dbaas: Memory (GiB)").fill("4")
  await expect(needs(page)).toContainText("less than 4 cores and 8 GiB of memory are tight")
  await expectAccessible(page)
})

test("an installed platform: the tick puts MariaDB on sale and takes it off again, each with an apply that succeeds", async ({ page }) => {
  test.setTimeout(120_000)
  await open(page, "enginesready")
  const off = page.getByText("Installed, not on sale"), on = page.getByText("On sale now"), pending = page.getByText("The tick changes that once")
  const state = async (sold: boolean, waits: boolean) => {
    await expect(sold ? on : off).toBeVisible()
    await expect(sold ? off : on).toHaveCount(0)
    await expect(pending).toHaveCount(waits ? 1 : 0)
  }
  const apply = page.getByRole("button", { name: "Apply this release" })
  await state(false, false)
  await expect(sell(page)).not.toBeChecked()
  await sell(page).check()
  await state(false, true)
  await expect(needs(page)).toContainText("replaces the dbaas machines one by one")
  await expect(disk(page)).toHaveValue("40") // no preset resizes the machines of an installed platform
  await recordCalls(page)
  const saved = async (n: number) => {
    await page.getByRole("button", { name: "Save settings" }).click()
    await expect.poll(async () => (await calls(page, "PUT", /installations/)).length).toBe(n)
    return (await calls(page, "PUT", /installations/))[n - 1].body.spec.databases
  }
  expect(await saved(1)).toEqual({ engines: ["mariadb"], offer: ["mariadb"] })
  await expect(page.getByText("Settings saved").first()).toBeVisible()
  await expect(sell(page)).toBeChecked()
  await state(false, true) // saved is not applied
  await apply.click()
  await expect(on).toBeVisible({ timeout: 40_000 })
  await state(true, false)
  await sell(page).uncheck()
  await state(true, true)
  expect(await saved(2)).toEqual({ engines: ["mariadb"], offer: [] })
  await page.evaluate(async (path) => { (await import(/* @vite-ignore */ path)).mockPlatform.refuseNext = true }, "/src/mocks/handlers/platform.ts")
  await apply.click()
  await expect(page.getByText(/preflight_failed|Three members of etcd do not fit/).first()).toBeVisible({ timeout: 20_000 })
  await state(true, true) // that apply failed: customers can still create one
  await apply.click()
  await expect(off).toBeVisible({ timeout: 40_000 })
  await state(false, false)
})

test("a refusal of the server is shown, and a release that cannot sell MariaDB says so instead of offering the tick", async ({ page }) => {
  await open(page, "enginesready")
  await sell(page).check()
  const problem = "spec.databases.engines: the platform's BOM (release 0.6.0) has no operator for mariadb. Upgrade the platform to release 0.7.0 first, then add the engine"
  await recordCalls(page, { "PUT /admin/platform/installations/pi-00000001": { apiError: { status: 400, message: "The installation is not valid", details: { code: "invalid_installation", problems: [problem] } } } })
  await page.getByRole("button", { name: "Save settings" }).click()
  await expect(page.getByRole("alert").filter({ hasText: "The settings were not saved" })).toContainText(problem)
  await expect(sell(page)).toBeChecked()

  await open(page)
  await expect(sell(page)).toBeDisabled()
  await expect(page.getByText("Release 0.7.0, which this platform runs or installs, cannot sell MariaDB")).toBeVisible()
  await expectAccessible(page)

  await page.goto("/system/price-plans?mock-platform=engines")
  await expect(page.getByRole("heading", { name: "Price plans", exact: true })).toBeVisible()
  await recordCalls(page, { "GET /admin/platform/bom": { apiError: { status: 500, message: "no" } } })
  await navigate(page, "/platform")
  await expect(page.getByText("whether it can sell MariaDB is not known")).toBeVisible()
  await expect(sell(page)).toBeDisabled()
})
