import { AxeBuilder } from "@axe-core/playwright"
import { expect, test, type Page } from "@playwright/test"
import { calls, navigate, recordCalls } from "./mock-calls.ts"
import type { ManagedS3Spec } from "../src/pages/platform/managedS3Form.ts"

const panel = (page: Page) => page.getByRole("region", { name: "Managed S3 records" })
const pair: ManagedS3Spec = {
  enabled: true, tenantSizeGiB: 212, internalCapacityGiB: 37, storageProfile: "std",
  host: "s3.previous.example.org", gatewayIP: "192.0.2.40", tlsSecretRef: "old-gateway-tls", pathStyle: true,
}

// Populate the existing mock installation before the first installations query.
// Use the normal router and strict PUT handler, not an overridden save response.
async function open(page: Page, spec?: ManagedS3Spec, inventory?: "component" | "volume", preset = "ready") {
  await page.goto(`/dashboard?mock-platform=${preset}`)
  await page.getByRole("link", { name: "Managed services", exact: true }).waitFor()
  await page.evaluate(async ({ spec, inventory }) => {
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    const row = mockPlatform.installations[0]
    if (spec) row.spec.objectStore = spec
    if (inventory === "component") row.status.components = [{ name: "objectstore", cluster: "workload", version: "1.0.0" }]
    if (inventory === "volume") row.status.volumes = [{ component: "objectstore-internal", pvc: "internal/data", handle: "private-handle" }]
  }, { spec, inventory })
  await recordCalls(page)
  await navigate(page, "/platform")
  if (preset !== "waiting") await expect(page.getByRole("button", { name: "Save settings" })).toBeVisible()
}

async function saveUnrelated(page: Page, stored?: ManagedS3Spec) {
  await page.getByRole("radio", { name: /^New projects only/ }).check()
  await page.getByRole("button", { name: "Save settings" }).click()
  await expect(page.getByText("Settings saved")).toBeVisible()
  const saves = await calls(page, "PUT", /\/admin\/platform\/installations\/pi-[0-9a-f]+$/)
  expect(saves).toHaveLength(1)
  expect(saves[0].body.spec.tenants).toEqual({ attach: "new" })
  expect(saves[0].body.spec.objectStore).toEqual(stored) // as it is stored: a save without it takes it back
  const retained = await page.evaluate(async () => {
    const { dispatch } = await import(/* @vite-ignore */ "/src/mocks/router.ts" as string)
    return (await dispatch("/admin/platform/installations", {})).data[0].spec.objectStore
  })
  expect(retained).toEqual(stored)
  expect(await calls(page, "POST", /\/admin\/platform\//)).toHaveLength(0)
  expect(await calls(page, "DELETE", /\/admin\/platform\//)).toHaveLength(0)
}

test("an installation without storage records stays unchanged", async ({ page }) => {
  await open(page)
  await expect(panel(page)).toHaveCount(0)
  await expect(page.getByRole("button", { name: "Remove managed services" })).toBeEnabled()
  await saveUnrelated(page)
})

test("only actual stored values are shown and an unrelated save sends the pair as it is stored", async ({ page }) => {
  await open(page, pair)
  const saved = panel(page)
  await expect(saved).toContainText("Enabled in saved settings")
  for (const value of ["212 GiB", "37 GiB", "s3.previous.example.org", "std"]) await expect(saved).toContainText(value)
  await expect(saved.locator("input,button,select,textarea,a")).toHaveCount(0)
  await expect(saved).not.toContainText("old-gateway-tls")
  // An enabled pair is no refusal: the server applies and removes such an installation.
  await expect(saved).not.toContainText("blocked")
  await expect(page.getByRole("button", { name: "Apply this release" })).toBeEnabled()
  await expect(page.getByRole("button", { name: "Remove managed services" })).toBeEnabled()
  await saveUnrelated(page, pair)
  await expect(saved).toContainText("212 GiB")
  await expect(page.getByText(/That is not applied yet: press “Apply this release”/)).toBeVisible()
})

test("an explicitly disabled draft gets no display defaults", async ({ page }) => {
  const off = { enabled: false, internalCapacityGiB: 18 }
  await open(page, off, undefined, "draft")
  await expect(panel(page)).toContainText("Disabled in saved settings")
  await expect(panel(page)).toContainText("18 GiB")
  await expect(panel(page)).toContainText("Not recorded")
  await expect(panel(page)).not.toContainText(/100 GiB|std|s3\./)
  await expect(page.getByRole("button", { name: "Install", exact: true })).toBeEnabled()
  await saveUnrelated(page, off)
})

for (const source of ["component", "volume"] as const) {
  test(`a retained ${source} without an enabled pair blocks an apply and says why`, async ({ page }) => {
    const stored = source === "component" ? undefined : { enabled: false }
    await open(page, stored, source, "failed")
    await expect(panel(page)).toContainText("Recorded storage resources")
    await expect(panel(page)).not.toContainText(/private-handle|internal\/data|100 GiB/)
    await expect(page.getByRole("button", { name: "Retry", exact: true })).toBeDisabled()
    await expect(page.getByRole("button", { name: "Retry", exact: true })).toHaveAccessibleDescription(/Install, Apply and Retry are blocked.*Keep the saved settings/)
    await expect(page.getByRole("button", { name: "Remove managed services" })).toBeEnabled() // with the approval
    await expect(page.getByRole("button", { name: "Install", exact: true })).toBeDisabled()
    await saveUnrelated(page, stored)
  })
}

test("a partial record blocks an upgrade and explains a failed check without suggesting a retry", async ({ page }) => {
  await open(page, undefined, "volume", "upgrade")
  const refusal = page.getByRole("alert").filter({ hasText: "This release cannot be applied" })
  await expect(refusal).toContainText("Keep the saved settings and the records intact")
  await expect(page.getByRole("button", { name: /^Upgrade to release/ })).toHaveCount(0)
  await page.getByRole("button", { name: "Check", exact: true }).click()
  const advice = page.getByRole("list", { name: "What to do for each failed check" })
  await expect(advice.getByRole("listitem")).toHaveCount(1)
  await expect(advice).toContainText("Keep the saved settings and the records intact")
  expect(await calls(page, "POST", /\/runs$/)).toHaveLength(0)
})

test("cancellation remains available with a recorded volume", async ({ page }) => {
  await open(page, undefined, "volume", "waiting")
  await expect(panel(page)).toContainText("Recorded storage resources")
  await expect(page.getByRole("button", { name: "Cancel the run" })).toBeEnabled()
  await expect(page.getByRole("button", { name: "Remove managed services" })).toBeDisabled()
})

test("another session's saved pair appears on revision conflict without replaying the save", async ({ page }) => {
  await open(page, { enabled: false }, undefined, "draft")
  await page.getByRole("radio", { name: /^New projects only/ }).check()
  await page.evaluate(async (next) => {
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    const row = mockPlatform.installations[0]
    row.rev++
    row.spec = { ...row.spec, objectStore: next }
  }, pair)
  await page.getByRole("button", { name: "Save settings" }).click()
  await expect(page.getByText("Someone else changed these settings")).toBeVisible()
  await expect(panel(page)).toContainText("212 GiB")
  await expect(page.getByRole("button", { name: "Install", exact: true })).toBeEnabled()
  expect(await calls(page, "PUT", /\/admin\/platform\/installations\//)).toHaveLength(1)
})

test("the mock refuses to drop or edit a built pair, and a removal of recorded stores without the approval", async ({ page }) => {
  await open(page, pair)
  const result = await page.evaluate(async () => {
    const { dispatch } = await import(/* @vite-ignore */ "/src/mocks/router.ts" as string)
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    const row = mockPlatform.installations[0]
    const count = mockPlatform.runs.length
    const path = `/admin/platform/installations/${row.id}`
    const refusal = (e: { status: number; details?: { code?: string } }) => [e.status, e.details?.code]
    const put = (objectStore: unknown) => dispatch(path, { method: "PUT", body: { name: row.name, rev: row.rev, spec: { ...row.spec, objectStore } } })
    row.status.volumes = [{ component: "objectstore", pvc: "objectstore/data", handle: "private-handle" }]
    const drop = await put(null).then(() => "accepted", refusal)
    const edit = await put({ ...row.spec.objectStore, tenantSizeGiB: 400 }).then(() => "accepted", refusal)
    const remove = (deleteData?: string) => dispatch(`${path}/runs`, { method: "POST", body: { kind: "remove", confirm: `remove ${row.name}`, ...(deleteData ? { deleteData } : {}) } }).then(() => "accepted", refusal)
    const refused = [await remove(), await remove("yes")]
    return { stored: row.spec.objectStore, refused, newRuns: mockPlatform.runs.length - count, drop, edit, approved: await remove("delete the data") }
  })
  const blocked = [409, "object_store_preserved"]
  expect(result).toEqual({ stored: pair, refused: [blocked, [400, "invalid_delete_data"]], newRuns: 0, drop: blocked, edit: blocked, approved: "accepted" })
})

test("a long saved hostname wraps on a narrow screen without exposing a gateway or certificate reference", async ({ page }) => {
  const host = `s3.${"x".repeat(63)}.previous.example.org`
  await open(page, { ...pair, host })
  await page.setViewportSize({ width: 360, height: 800 })
  await expect(panel(page)).toContainText(host)
  await expect(panel(page)).not.toContainText(/old-gateway-tls|192\.0\.2\.40/)
  expect(await panel(page).evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true)
  const audit = await new AxeBuilder({ page }).include("section[aria-labelledby='stored-s3']").withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze()
  expect(audit.violations.map((v) => v.id)).toEqual([])
})
