// Managed S3 in the platform install settings (web/admin/src/pages/platform/InstallSteps.tsx SettingsStep, the
// ManagedS3Settings form). The form reads spec.objectStore and saves it through the existing PUT of the installation,
// with the site domain taken from the public URL the setup status names (https://api.helium.example.com in the mock,
// whose site domain is helium.example.com). Mock install settings come from src/mocks/handlers/platform.ts.
import { AxeBuilder } from "@axe-core/playwright"
import { expect, test, type Page } from "@playwright/test"
import { calls, navigate, recordCalls } from "./mock-calls.ts"

const form = (page: Page) => page.getByRole("form", { name: "Managed S3 settings" })
const switchName = "Enable the tenant and internal stores together"
const pair = {
  enabled: true, tenantSizeGiB: 212, internalCapacityGiB: 37, storageProfile: "std",
  host: "s3.helium.example.com", gatewayIP: "192.0.2.40", tlsSecretRef: "old-gateway-tls", pathStyle: true,
}

async function open(page: Page, preset = "draft", spec?: unknown) {
  await page.goto(`/dashboard?mock-platform=${preset}`)
  await page.getByRole("link", { name: "Managed services", exact: true }).waitFor()
  if (spec !== undefined) {
    await page.evaluate(async (next) => {
      const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
      mockPlatform.installations[0].spec.objectStore = next
    }, spec)
  }
  await recordCalls(page)
  await navigate(page, "/platform")
  await expect(form(page)).toBeVisible()
}

test("the platform install settings show the managed S3 form and send an enabled pair through the existing PUT", async ({ page }) => {
  await open(page, "draft")
  const ui = form(page)
  const box = ui.getByRole("checkbox", { name: switchName })
  await expect(box).not.toBeChecked()
  await expect(ui.getByLabel("Capacity (GiB)", { exact: true })).toBeDisabled()
  await box.check()
  await ui.getByLabel("Capacity (GiB)", { exact: true }).fill("50")
  await ui.getByLabel("Gateway address (IPv4)", { exact: true }).fill("192.0.2.40")
  await ui.getByLabel("TLS Secret", { exact: true }).fill("s3-tls")
  await expect(ui.getByRole("alert")).toHaveCount(0)
  await page.getByRole("button", { name: "Save settings" }).click()
  // This build cannot enable a pair: the API refuses with 409 object_store_preserved, shown in the page's save error.
  await expect(page.getByRole("alert").filter({ hasText: "The settings were not saved" })).toContainText("cannot manage or remove recorded object storage")
  const saves = await calls(page, "PUT", /\/admin\/platform\/installations\/pi-[0-9a-f]+$/)
  expect(saves).toHaveLength(1)
  expect(saves[0].body.spec.objectStore).toEqual({
    enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 50, storageProfile: "std",
    gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls", host: "s3.helium.example.com", pathStyle: true,
    tls: { mode: "internal" },
  })
})

test("an invalid managed S3 field blocks the save and names the field", async ({ page }) => {
  await open(page, "draft")
  const ui = form(page)
  await ui.getByRole("checkbox", { name: switchName }).check()
  await ui.getByLabel("Gateway address (IPv4)", { exact: true }).fill("not-an-address")
  await ui.getByLabel("TLS Secret", { exact: true }).fill("objectstore-root")
  await page.getByRole("button", { name: "Save settings" }).click()
  await expect(ui.getByRole("alert").filter({ hasText: "Gateway address:" })).toBeVisible()
  await expect(ui.getByRole("alert").filter({ hasText: "reserved for the stores" })).toBeVisible()
  expect(await calls(page, "PUT", /\/admin\/platform\/installations\//)).toHaveLength(0)
  await expect(page.getByRole("alert").filter({ hasText: /managed S3 setting/ })).toHaveCount(0) // shown once, not twice
})

test("the certificate source, the write-only token and the gateway certificate upload are separate actions", async ({ page }) => {
  // A stored enabled pair with the internal CA recorded and no token or gateway certificate stored yet.
  await open(page, "ready", { ...pair, tls: { mode: "internal" } })
  // Without a recorded CA sum, Download CA stays disabled; with one, it is enabled.
  await expect(form(page).getByRole("button", { name: "Download CA" })).toBeDisabled()
  await page.evaluate(async () => {
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    mockPlatform.installations[0].status.objectStore = { tlsMode: "internal", tlsCa: "-----BEGIN CERTIFICATE-----\nPUBLIC\n-----END CERTIFICATE-----\n", tlsCaSum: "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789" }
  })
  await navigate(page, "/dashboard")
  await navigate(page, "/platform")
  await expect(form(page)).toBeVisible()
  await expect(form(page).getByRole("button", { name: "Download CA" })).toBeEnabled()
  await expect(form(page).getByLabel("Internal CA")).toContainText("abcdef012345")
  // "ready" is an installed platform: SettingsStep shows the stored form read-only, so the actions run on a draft.
  await page.evaluate(async () => {
    const { mockPlatform } = await import(/* @vite-ignore */ "/src/mocks/handlers/platform.ts" as string)
    mockPlatform.installations[0].status = { phase: "draft" }
  })
  await navigate(page, "/dashboard")
  await navigate(page, "/platform")
  await expect(form(page)).toBeVisible()
  const ui = form(page)
  // acme: the token posts to its own endpoint, never the settings save.
  await ui.getByRole("combobox", { name: "Certificate source" }).click()
  await page.getByRole("option", { name: "acme-dns-cloudflare", exact: true }).click()
  await ui.getByLabel("Contact email", { exact: true }).fill("ops@example.org")
  await ui.getByLabel("Cloudflare API token (write-only)", { exact: true }).fill("cf-api-token-0123456789abcdef0123456789abcdef")
  await ui.getByRole("button", { name: "Save token" }).click()
  await expect(ui.getByText("A Cloudflare token is stored (its value is never shown).")).toBeVisible()
  await expect(ui.getByLabel("Cloudflare API token (write-only)", { exact: true })).toHaveValue("")
  expect(await calls(page, "PUT", /\/store-acme-token$/)).toHaveLength(1)
  expect(await calls(page, "PUT", /\/admin\/platform\/installations\/pi-[0-9a-f]+$/)).toHaveLength(0) // not part of the save
  // upload: the certificate posts to certificates/s3-gateway.
  await ui.getByRole("combobox", { name: "Certificate source" }).click()
  await page.getByRole("option", { name: "upload", exact: true }).click()
  await ui.getByText("Upload a gateway certificate").click()
  await ui.getByLabel("Certificate chain (PEM)", { exact: true }).fill("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----")
  await ui.getByLabel("Private key (PEM, no passphrase)", { exact: true }).fill("-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----")
  await ui.getByRole("button", { name: "Upload certificate" }).click()
  await expect(ui.getByLabel("Stored gateway certificate")).toContainText("s3.helium.example.com")
  expect(await calls(page, "PUT", /\/certificates\/s3-gateway$/)).toHaveLength(1)
  expect(await calls(page, "PUT", /\/admin\/platform\/installations\/pi-[0-9a-f]+$/)).toHaveLength(0)
})

test("a stored enabled pair cannot be switched off here and unrelated saves leave it alone", async ({ page }) => {
  await open(page, "ready", pair)
  const ui = form(page)
  const box = ui.getByRole("checkbox", { name: switchName })
  await expect(box).toBeChecked()
  await expect(box).toBeDisabled()
  await expect(ui.getByText("cannot be done here")).toBeVisible()
  // Saving another setting sends no objectStore: the server keeps the stored pair untouched.
  await page.getByRole("radio", { name: /^New projects only/ }).check()
  await page.getByRole("button", { name: "Save settings" }).click()
  await expect(page.getByText("Settings saved")).toBeVisible()
  const [saved] = await calls(page, "PUT", /\/admin\/platform\/installations\/pi-[0-9a-f]+$/)
  expect(saved.body.spec).not.toHaveProperty("objectStore")
})

test("a stored disabled pair can be switched on again with its stored values and sent", async ({ page }) => {
  await open(page, "draft", { ...pair, enabled: false })
  const ui = form(page)
  await expect(ui.getByRole("checkbox", { name: switchName })).not.toBeChecked()
  await expect(ui.getByLabel("Size (GiB)", { exact: true })).toHaveValue("212")
  await ui.getByRole("checkbox", { name: switchName }).check()
  await expect(ui.getByText("Stored hostname:", { exact: false })).toHaveCount(0)
  await page.getByRole("button", { name: "Save settings" }).click()
  await expect(page.getByRole("alert").filter({ hasText: "The settings were not saved" })).toBeVisible()
  const [saved] = await calls(page, "PUT", /\/admin\/platform\/installations\/pi-[0-9a-f]+$/)
  expect(saved.body.spec.objectStore).toEqual({ ...pair, enabled: true, tls: { mode: "internal" } })
})

test("a read-only admin sees the managed S3 settings and cannot edit them", async ({ page }) => {
  await page.route(/\/src\/mocks\/fixtures\/dashboard\.ts/, async (route) => {
    const resp = await route.fetch()
    await route.fulfill({ response: resp, body: (await resp.text()).replace('permissions: ["admin:*"]', 'permissions: ["admin:service:read"]') })
  })
  await open(page, "draft")
  const ui = form(page)
  await expect(ui.getByRole("checkbox", { name: switchName })).toBeDisabled()
  await expect(ui.getByLabel("Size (GiB)", { exact: true })).toHaveAttribute("aria-readonly", "true")
})

test("the managed S3 section is accessible with a stored pair and an open validation error", async ({ page }) => {
  await open(page, "draft")
  await page.setViewportSize({ width: 360, height: 800 })
  const ui = form(page)
  await ui.getByRole("checkbox", { name: switchName }).check()
  await expect(ui.getByRole("alert")).toHaveCount(2)
  expect(await ui.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true)
  // Scoped to the S3 form: the page chrome's narrow-width toggle has its own a11y route test.
  const results = await new AxeBuilder({ page }).include("form[aria-label='Managed S3 settings']").withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze()
  expect(results.violations.map((v) => ({ id: v.id, nodes: v.nodes.map((n) => n.target) }))).toEqual([])
})
