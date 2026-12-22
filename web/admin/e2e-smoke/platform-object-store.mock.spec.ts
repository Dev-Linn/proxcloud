// Managed services with object storage, from the settings to the removal, against the mock API
// (src/mocks/handlers/platform.ts, which refuses what the API refuses). The stages of a run take 1.5 seconds each.
import { expect, test, type Page } from "@playwright/test"
import { calls, navigate, recordCalls } from "../e2e/mock-calls.ts"

const RUN = 45_000
test.describe.configure({ timeout: 180_000 })
const headerState = (page: Page, state: string) => expect(page.locator("[data-platform-state]")).toHaveAttribute("data-platform-state", state, { timeout: RUN })
const button = (page: Page, name: string) => page.getByRole("button", { name, exact: true })
const runs = async (page: Page) => (await calls(page, "POST", /\/runs$/)).map((c) => c.body)

async function open(page: Page, preset: string, status?: object, objectStore?: object, lastRun?: object) {
  await page.emulateMedia({ reducedMotion: "reduce" })
  // A dev server serves the page as hundreds of modules, and one that is lost (the first load of a cold server, a
  // network change on the runner) leaves it blank: load again. Nothing of the test has happened yet.
  await expect(async () => {
    await page.goto(`/dashboard?mock-platform=${preset}`)
    await page.getByRole("link", { name: "Managed services", exact: true }).waitFor({ timeout: 10_000 })
  }).toPass({ timeout: 60_000 })
  await page.evaluate(async ([status, objectStore, lastRun]) => {
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    Object.assign(mockPlatform.installations[0].status, status)
    if (objectStore) mockPlatform.installations[0].spec.objectStore = objectStore
    if (lastRun) Object.assign(mockPlatform.runs[0], lastRun)
  }, [status, objectStore, lastRun] as const)
  await recordCalls(page)
  await navigate(page, "/platform")
  await expect(button(page, "Save settings")).toBeVisible()
  // The page shows while it still reads the installation once more. A test that changes the mock's state "meanwhile"
  // must come after that read, or the page knows: no read open, and none new since the look before.
  let seen = -1
  await expect.poll(async () => {
    const [reads, open] = await page.evaluate(() => {
      const all = (window as unknown as { __calls: object[] }).__calls
      return [all.length, all.filter((c) => !("response" in c)).length]
    })
    const settled = open === 0 && reads === seen
    seen = reads
    return settled
  }, { intervals: [300], timeout: 30_000 }).toBe(true)
}

const saves = async (page: Page) => (await calls(page, "PUT", /\/installations\/pi-[0-9a-f]+$/)).map((c) => c.body)

const PAIR = { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 50, storageProfile: "std", gatewayIP: "10.90.0.120", host: "s3.helium.example.com", pathStyle: true }
const box = (page: Page) => page.getByRole("checkbox", { name: "Enable the tenant and internal stores together" })

// Settings: the pair on, the two values without a default, saved.
async function enable(page: Page) {
  const form = page.getByRole("form", { name: "Managed S3 settings" })
  await box(page).check()
  await form.getByLabel("Capacity (GiB)", { exact: true }).fill("50")
  await form.getByLabel("Gateway address (IPv4)", { exact: true }).fill("10.90.0.120")
  await button(page, "Save settings").click()
  await expect(page.getByText("Settings saved").first()).toBeVisible() // an earlier save's may still be shown
}

async function upgrade(page: Page) {
  await button(page, "Upgrade to release 0.7.0").click()
  await page.getByRole("dialog").getByLabel("Type upgrade lab to 0.7.0 to confirm").fill("upgrade lab to 0.7.0")
  await button(page, "Upgrade").click()
  await headerState(page, "applying")
  await headerState(page, "ready")
  await expect(button(page, "Upgrade to release 0.7.0")).toHaveCount(0)
}

// The order of a platform whose installed release has the stores already, as 0.16.0 has.
test("a platform with object storage is applied, upgraded and removed", async ({ page }) => {
  await open(page, "upgradestore")
  await enable(page)
  const records = page.getByRole("region", { name: "Managed S3 records" })
  await expect(records).toContainText("Enabled in saved settings")
  await expect(records).not.toContainText("blocked")

  // Check and plan: no refusal, the upgrade is on offer, Apply is there.
  await button(page, "Check").click()
  await expect(page.getByRole("status").filter({ hasText: "No check failed" })).toBeVisible()
  await expect(page.getByText("This release cannot be applied to what is installed")).toHaveCount(0)
  await expect(button(page, "Upgrade to release 0.7.0")).toBeEnabled()
  await button(page, "Apply this release").click()

  // Installed: the stores run, and an apply, the upgrade and the removal stay possible. The platform was ready before.
  await headerState(page, "applying")
  await headerState(page, "ready")
  await expect(page.getByRole("cell", { name: "objectstore-internal", exact: true })).toBeVisible()
  await expect(records).toContainText("Recorded storage resources")
  await expect(button(page, "Apply this release")).toBeEnabled()

  // Built: the pair is locked with what holds it, and a save of another setting sends it back as it is stored.
  await expect(box(page)).toBeDisabled()
  await expect(box(page)).toHaveAccessibleDescription(/cannot be done here\. Recorded: a run's claim journal .*the recorded volume objectstore\/data/)
  await page.getByRole("radio", { name: /^New projects only/ }).check()
  await button(page, "Save settings").click()
  await expect.poll(async () => (await saves(page)).length).toBe(2)
  expect((await saves(page))[1].spec.objectStore).toMatchObject(PAIR)
  await expect(page.getByText(/That is not applied yet: press “Apply this release”/)).toBeVisible()
  await upgrade(page)
  await expect(button(page, "Apply this release")).toBeEnabled()

  // Remove: the name alone does not delete the stores' data.
  await button(page, "Remove managed services").click()
  const dialog = page.getByRole("dialog")
  await expect(dialog).toContainText("Both managed S3 stores are deleted with all their data")
  await dialog.getByLabel("Type remove lab to confirm").fill("remove lab")
  await expect(button(page, "Remove")).toBeDisabled()
  await dialog.getByLabel("Type delete the data to approve it").fill("Delete the data")
  await expect(button(page, "Remove")).toBeDisabled()
  await dialog.getByLabel("Type delete the data to approve it").fill("delete the data")
  await button(page, "Remove").click()
  await headerState(page, "removed")
  const sent = await runs(page)
  expect(sent.map(({ targetBom, ...b }) => ({ ...b, upgrade: !!targetBom }))).toEqual([
    { kind: "apply", upgrade: false },
    { kind: "apply", confirm: "upgrade lab to 0.7.0", upgrade: true },
    { kind: "remove", deleteData: "delete the data", upgrade: false },
  ])
})

test("a platform on a release without object storage is upgraded before the stores can be enabled", async ({ page }) => {
  await open(page, "upgrade")
  await expect(box(page)).toBeDisabled()
  await expect(box(page)).toHaveAccessibleDescription(/runs release 0\.6\.0, which has no object storage\. Upgrade the platform in step 4 first/)
  await upgrade(page)
  await enable(page)
  await button(page, "Apply this release").click()
  await headerState(page, "applying")
  await headerState(page, "ready")
  await expect(page.getByRole("cell", { name: "objectstore-internal", exact: true })).toBeVisible()
})

test("stores saved as enabled on a release without them: no run that would fail is offered, and the page says why", async ({ page }) => {
  await open(page, "upgrade", {}, PAIR) // v0.16.0's form let it be saved
  const why = /runs release 0\.6\.0, which has none: the server's check \(row object-store\) fails every apply and upgrade/
  await expect(page.getByRole("region", { name: "Managed S3 records" })).toContainText(why)
  await expect(page.getByRole("alert").filter({ hasText: "This release cannot be applied" })).toContainText(why)
  await expect(button(page, "Apply this release")).toBeDisabled()
  await expect(button(page, "Apply this release")).toHaveAccessibleDescription(why)
  await expect(button(page, "Upgrade to release 0.7.0")).toBeDisabled()
  await button(page, "Check").click()
  await expect(page.getByText(/The BOM declares no object store route/)).toBeVisible()
  await expect(button(page, "Remove managed services")).toBeEnabled()
  // What the page keeps the operator from: the run fails in its first stage, on a platform that was ready.
  await page.evaluate(async () => {
    const { dispatch } = await import(/* @vite-ignore */ "/src/mocks/router.ts" as string)
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    await dispatch(`/admin/platform/installations/${mockPlatform.installations[0].id}/runs`, { method: "POST", body: { kind: "apply" } })
  })
  await expect.poll(() => page.evaluate(async () => {
    const { dispatch } = await import(/* @vite-ignore */ "/src/mocks/router.ts" as string)
    return (await dispatch("/admin/platform/installations", {})).data[0].status.phase
  })).toBe("failed")
})

test("stores saved too early are taken back, and the upgrade is on offer again", async ({ page }) => {
  await open(page, "upgrade", {}, PAIR)
  const records = page.getByRole("region", { name: "Managed S3 records" })
  await expect(records).toContainText("switch the stores off in step 1 and save, upgrade the platform in step 4, then enable them again")
  await box(page).uncheck()
  await button(page, "Save settings").click()
  await expect(page.getByText("Settings saved")).toBeVisible()
  await expect(records).toHaveCount(0)
  const [sent] = await saves(page)
  expect(sent.spec.objectStore).toBeUndefined() // no block: taken back
  expect(sent).not.toHaveProperty("deleteData")
  // From here the test above goes on: upgrade, then enable.
  await expect(button(page, "Upgrade to release 0.7.0")).toBeEnabled()
  await expect(button(page, "Apply this release")).toBeEnabled()
})

test("stores no run built: the Check names a volume in the way, the settings are corrected, taken back and enabled again", async ({ page }) => {
  await open(page, "ready", {}, PAIR)
  await page.evaluate(async () => {
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    mockPlatform.leftStoreVolume = "pvc-left of claim objectstore/data"
  })
  await button(page, "Check").click()
  await expect(page.getByText(/without a claim journal: volume pvc-left of claim objectstore\/data/)).toBeVisible()
  await expect(page.getByRole("list", { name: "What to do for each failed check" })).toContainText("switch the stores off in step 1 and save")

  // A wrong address and a size too large are corrected, also downwards.
  const form = page.getByRole("form", { name: "Managed S3 settings" })
  await form.getByLabel("Gateway address (IPv4)", { exact: true }).fill("10.90.0.121")
  await form.getByLabel("Size (GiB)", { exact: true }).fill("10")
  await button(page, "Save settings").click()
  const records = page.getByRole("region", { name: "Managed S3 records" })
  await expect(records).toContainText("10 GiB")
  await box(page).uncheck()
  await button(page, "Save settings").click()
  await expect(records).toHaveCount(0)
  await enable(page)
  await expect(records).toContainText("Enabled in saved settings")
  expect((await saves(page)).map((b) => b.spec.objectStore)).toMatchObject([{ ...PAIR, gatewayIP: "10.90.0.121", tenantSizeGiB: 10 }, undefined, PAIR])
})

test("a run that reached the stores' stage without a record keeps the pair, and the save says why", async ({ page }) => {
  await open(page, "ready", {}, PAIR)
  await box(page).uncheck()
  await page.evaluate(async () => { // another session's apply got that far after this page was loaded
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    mockPlatform.secrets[mockPlatform.installations[0].id].storeRoots = true
  })
  await button(page, "Save settings").click()
  await expect(page.getByRole("alert").filter({ hasText: "The settings were not saved" })).toContainText("their root credentials exist")
})

test("an apply the server refuses for its stores is off with the reason, and a removal takes the approval", async ({ page }) => {
  // A run sent the claim of the internal store and saw no answer: nothing but the journal is recorded.
  await open(page, "failed", { storeClaims: { tenant: { sent: true, uid: "u-1", resourceVersion: "1" }, internal: { sent: true } } },
    PAIR)
  for (const name of ["Retry", "Install"]) {
    await expect(button(page, name)).toBeDisabled()
    await expect(button(page, name)).toHaveAccessibleDescription(/Install, Apply and Retry are blocked/)
  }
  await expect(page.getByRole("alert").filter({ hasText: "This release cannot be applied" })).toContainText("a disk whose creation was not confirmed")
  await button(page, "Remove managed services").click()
  await page.getByRole("dialog").getByLabel("Type remove lab to confirm").fill("remove lab")
  await page.getByRole("dialog").getByLabel("Type delete the data to approve it").fill("delete the data")
  await button(page, "Remove").click()
  await expect(page.getByRole("dialog")).toHaveCount(0) // the run started
  expect(await runs(page)).toEqual([{ kind: "remove", deleteData: "delete the data" }])
})

test("a removal the server refuses for stores this page does not know of asks for the approval", async ({ page }) => {
  await open(page, "ready")
  await button(page, "Remove managed services").click()
  const dialog = page.getByRole("dialog")
  await dialog.getByLabel("Type remove lab to confirm").fill("remove lab")
  await expect(dialog.getByLabel(/to approve it/)).toHaveCount(0)
  await page.evaluate(async () => { // another session's apply recorded a store meanwhile
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    mockPlatform.installations[0].status.volumes = [{ component: "objectstore", pvc: "objectstore/data", handle: "h" }]
  })
  await button(page, "Remove").click()
  await expect(dialog.getByRole("alert")).toContainText("The removal did not start")
  await expect(button(page, "Remove")).toBeDisabled()
  await dialog.getByLabel("Type delete the data to approve it").fill("delete the data")
  await button(page, "Remove").click()
  await expect(page.getByRole("dialog")).toHaveCount(0) // the run started
  expect(await runs(page)).toEqual([{ kind: "remove" }, { kind: "remove", deleteData: "delete the data" }])
})

for (const kind of ["apply", "remove"]) {
  test(`a removal after a failed ${kind} that found a store disk no record names asks for the approval`, async ({ page }) => {
    const failed = { state: "failed", code: "object_store_preserved", message: "managed object storage was left as it is: existing stores must be preserved" }
    await open(page, "failed", {}, PAIR,
      { ...failed, kind, stages: [{ ...failed, id: kind === "remove" ? "remove-cluster" : "workload-platform" }] })
    await expect(page.getByText("object_store_preserved").first()).toBeVisible()
    await button(page, kind === "remove" ? "Remove again" : "Remove managed services").click()
    const dialog = page.getByRole("dialog")
    await dialog.getByLabel("Type remove lab to confirm").fill("remove lab")
    await expect(button(page, "Remove")).toBeDisabled()
    await dialog.getByLabel("Type delete the data to approve it").fill("delete the data")
    await button(page, "Remove").click()
    await expect(dialog).toHaveCount(0) // the run started
    expect(await runs(page)).toEqual([{ kind: "remove", deleteData: "delete the data" }])
  })
}
