import { expect, test, type Page } from "@playwright/test"
import { AxeBuilder } from "@axe-core/playwright"
import { calls, navigate, recordCalls } from "./mock-calls.ts"

// The air-gapped catalog upload and the uploaded serial reset (docs/template-updates.md §2a,
// design 6.5): the upload posts the three files base64 and is refused with its code, the size
// bounds are checked client-side, the serial reset carries the same fields, and the header
// shows source "uploaded" with lastUpload and the mirror registry.

const tuOn = { configured: true, integrationId: "int-gh", login: "proxcloud-ops", scopes: ["read:packages"], vmUpdatesEnabled: true, sandboxMirrorEnabled: false }
const PROVIDERS = [{ id: "svc-proxmox-01", name: "Helium Proxmox", type: "CLOUD", status: "ACTIVE", config: { provider: "proxmox" } }]
const UPLOAD = "/admin/template-updates/catalog/upload"
const SERIAL_RESET = "/admin/template-updates/catalog/serial/reset"
const TARGET = `sha256:${"1".repeat(64)}`
const RECOVERY = { serial: "20261212093000", digest: "sha256:9999999999999999999999999999999999999999999999999999999999999999" }

// A test file: base64 of text, so the posted body is exactly its base64.
const file = (name: string, text: string) => ({ name, mimeType: "text/plain", buffer: Buffer.from(text) })
const b64 = (text: string) => Buffer.from(text).toString("base64")
const ARTIFACTS = { catalog: '{"format":"proxcloud-vm-catalog"}', manifest: '{"schemaVersion":2}', bundle: '{"mediaType":"application/dev.sigstore.bundle"}' }

async function open(page: Page, overrides: Record<string, unknown> = {}) {
  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page, { "GET /admin/template-updates/status": tuOn, "GET /admin/service": PROVIDERS, ...overrides })
  await navigate(page, "/system/template-updates")
  await expect(page.locator("[data-slot=card]").filter({ hasText: "VM catalog (follow)" })).toBeVisible()
}

async function choose(page: Page, files: Partial<Record<"catalog" | "manifest" | "bundle", string>>) {
  for (const [k, text] of Object.entries(files)) {
    await page.getByLabel(new RegExp(`^${k}\\.json \\(max \\d+ KiB\\) file$`)).setInputFiles(file(`${k}.json`, text))
  }
}

test("the upload posts exactly the three files base64; the refreshed header reports uploaded, lastUpload and the registry", async ({ page }) => {
  await open(page)
  // The header shows the mirror registry the status reports.
  await expect(page.getByText("registry mirror.internal:5000")).toBeVisible()
  // The upload is offered only outside mode off; the action sits behind admin:service:manage.
  const upload = page.getByRole("button", { name: "Upload catalog…" })
  await expect(upload).toBeVisible()
  await upload.click()
  const dialog = page.getByRole("dialog")
  // The labels name the oras command that produces each file (docs §2a).
  await expect(dialog).toContainText("oras manifest fetch")
  await expect(dialog).toContainText("v1-<serial>-bundle")
  const btn = dialog.getByRole("button", { name: "Upload catalog" })
  await expect(btn).toBeDisabled() // nothing chosen yet
  await choose(page, ARTIFACTS)
  await expect(btn).toBeEnabled()
  await btn.click()
  await expect.poll(async () => (await calls(page, "POST", UPLOAD)).length).toBe(1)
  const posted = await calls(page, "POST", UPLOAD)
  expect(posted).toHaveLength(1)
  expect(posted[0].body).toEqual({ catalog: b64(ARTIFACTS.catalog), manifest: b64(ARTIFACTS.manifest), bundle: b64(ARTIFACTS.bundle) })
  await expect(page.locator("[data-sonner-toast]")).toContainText("20261213120000")
  // The catalog query was refreshed and the mock now reports the upload as the origin.
  await expect(page.getByText(/Source: uploaded/)).toBeVisible()
  await expect(page.getByText(/uploaded .*admin@example\.com/)).toBeVisible()
})

test("a refusal shows the server's code and message and refreshes the catalog", async ({ page }) => {
  // __uploadRefuse arms the mock's upload handler to refuse the first call with the
  // fixed code; the toast keeps the code and the catalog query is re-read either way.
  await open(page, { __uploadRefuse: 1 })
  await page.getByRole("button", { name: "Upload catalog…" }).click()
  const dialog = page.getByRole("dialog")
  await choose(page, ARTIFACTS)
  await dialog.getByRole("button", { name: "Upload catalog" }).click()
  await expect(page.locator("[data-sonner-toast]")).toContainText("catalog_signature_invalid")
  await expect(page.locator("[data-sonner-toast]")).toContainText("did not pass verification")
  expect(await calls(page, "POST", UPLOAD)).toHaveLength(1)
})

test("a refused rollback stays on the panel with who supplied it and when", async ({ page }) => {
  const refusedCandidate = { code: "catalog_downgrade", serial: "20261211080000", digest: TARGET, actor: "ops@example.com", at: "2026-12-15T08:00:00Z" }
  await open(page, {
    "GET /admin/template-updates/catalog": {
      mode: "follow", source: "last_good", serial: RECOVERY.serial, digest: RECOVERY.digest, verification: "verified", floor: "20261210000000",
      alert: refusedCandidate.code, refusedCandidate, recovery: RECOVERY, entries: [],
    },
  })
  const notice = page.getByRole("alert").filter({ hasText: "Refused catalog" })
  await expect(notice).toContainText("catalog_downgrade")
  await expect(notice).toContainText("ops@example.com supplied catalog serial 20261211080000 (111111111111)")
  await expect(notice).toContainText("is older than the catalog this site already accepted, so nothing changed")
  await expect(page.locator("[data-slot=badge]").filter({ hasText: "catalog_downgrade" })).toBeVisible()
})

test("an oversized file is refused client-side without a POST", async ({ page }) => {
  // The manifest bound is 64 KiB after decoding (the backend's catalogManifestLimit).
  await open(page)
  await page.getByRole("button", { name: "Upload catalog…" }).click()
  const dialog = page.getByRole("dialog")
  await choose(page, { ...ARTIFACTS, manifest: "x".repeat(64 * 1024 + 1) })
  await dialog.getByRole("button", { name: "Upload catalog" }).click()
  await expect(dialog.getByRole("alert")).toContainText("manifest.json must be between 1 byte and 64 KiB")
  expect(await calls(page, "POST", UPLOAD)).toHaveLength(0)
})

test("the serial reset with uploaded files posts the extra fields", async ({ page }) => {
  await open(page, { [`POST ${SERIAL_RESET}`]: { serial: "20261211080000", digest: TARGET } })
  await page.getByRole("button", { name: "Reset serial…" }).click()
  const dialog = page.getByRole("dialog")
  await expect(dialog).toContainText(RECOVERY.serial)
  const btn = dialog.getByRole("button", { name: "Reset the serial" })
  await dialog.getByLabel(/Target catalog digest/).fill(TARGET)
  await dialog.getByLabel(/Reason/).fill("the accepted catalog dropped a supported package")
  await dialog.getByLabel(/Use uploaded files/).click()
  await expect(btn).toBeDisabled() // the section is on but no file chosen yet
  // The dialog explains the digest must equal the uploaded manifest's digest.
  await expect(dialog).toContainText("must equal the digest of the uploaded manifest.json")
  await choose(page, ARTIFACTS)
  await expect(btn).toBeEnabled()
  await btn.click()
  await expect.poll(async () => (await calls(page, "POST", SERIAL_RESET)).length).toBe(1)
  const posted = await calls(page, "POST", SERIAL_RESET)
  expect(posted).toHaveLength(1)
  expect(posted[0].body).toEqual({
    highest: RECOVERY,
    confirmSerial: RECOVERY.serial,
    digest: TARGET,
    reason: "the accepted catalog dropped a supported package",
    catalog: b64(ARTIFACTS.catalog),
    manifest: b64(ARTIFACTS.manifest),
    bundle: b64(ARTIFACTS.bundle),
  })
})

test("the fetched serial reset posts no file fields", async ({ page }) => {
  await open(page, { [`POST ${SERIAL_RESET}`]: { serial: "20261211080000", digest: TARGET } })
  await page.getByRole("button", { name: "Reset serial…" }).click()
  const dialog = page.getByRole("dialog")
  await dialog.getByLabel(/Target catalog digest/).fill(TARGET)
  await dialog.getByLabel(/Reason/).fill("the accepted catalog dropped a supported package")
  await dialog.getByRole("button", { name: "Reset the serial" }).click()
  await expect.poll(async () => (await calls(page, "POST", SERIAL_RESET)).length).toBe(1)
  const posted = await calls(page, "POST", SERIAL_RESET)
  expect(posted).toHaveLength(1)
  expect(posted[0].body).not.toHaveProperty("catalog")
  expect(posted[0].body).not.toHaveProperty("manifest")
  expect(posted[0].body).not.toHaveProperty("bundle")
})

test("the upload dialog and the reset's uploaded files pass axe", async ({ page }) => {
  await open(page)
  await page.getByRole("button", { name: "Upload catalog…" }).click()
  const scan = async () => {
    const r = await new AxeBuilder({ page }).include("[role=dialog]").withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze()
    expect(r.violations.map((v) => v.id)).toEqual([])
    expect(r.incomplete.filter((v) => v.id === "aria-valid-attr-value").map((v) => v.id)).toEqual([])
  }
  await scan()
  await page.keyboard.press("Escape")
  await page.getByRole("button", { name: "Reset serial…" }).click()
  await page.getByRole("dialog").getByLabel(/Use uploaded files/).click()
  await scan()
})
