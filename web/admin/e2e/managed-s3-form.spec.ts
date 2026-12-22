import { AxeBuilder } from "@axe-core/playwright"
import { expect, test, type Page } from "@playwright/test"
import {
  emptyManagedS3Form, gatewayIPv4, gibNumber, managedS3FormToSpec, s3Host, serverS3Problems, siteDomainFromUrl, specToManagedS3Form, validateManagedS3,
  type ManagedS3Form, type ManagedS3Spec, type S3Problem,
} from "../src/pages/platform/managedS3Form.ts"

type StoredS3 = Parameters<typeof specToManagedS3Form>[0]

// What the mounted parent holds right now: the form it owns, the spec it would save, and the problems it shows.
type MountedState = { form: ManagedS3Form; spec: ManagedS3Spec | undefined; problems: S3Problem[] }

async function state(page: Page): Promise<MountedState> {
  return JSON.parse((await page.getByTestId("settings-state").textContent())!)
}

// mount renders the component as a real page would: the parent owns the form, revalidates on every change, and keeps
// the spec it would save where the tests can read it. Without `stored` the form starts empty; with it, the stored
// settings are read back through specToManagedS3Form, so the tests start from what the API returns.
async function mount(page: Page, o: { stored?: StoredS3; site?: string; readOnly?: boolean; dark?: boolean }) {
  const params = new URLSearchParams()
  if (o.stored) params.set("stored", JSON.stringify(o.stored))
  if (o.site !== undefined) params.set("site", o.site)
  if (o.readOnly) params.set("readOnly", "1")
  if (o.dark) params.set("dark", "1")
  await page.goto(`/e2e/fixtures/managed-s3.html?${params}`)
  await expect(ui(page)).toBeVisible()
}

const ui = (page: Page) => page.getByRole("form", { name: "Managed S3 settings" })
const switchName = "Enable the tenant and internal stores together"
const fill = (page: Page, label: string, value: string) => ui(page).getByLabel(label, { exact: true }).fill(value)
const alerts = (page: Page) => ui(page).getByRole("alert")

test("the pair is off by default, the tenant store remembers 100 GiB and the internal store waits for a number", async ({ page }) => {
  await mount(page, {})
  const box = ui(page).getByRole("checkbox", { name: switchName })
  await expect(box).toBeVisible()
  await expect(box).not.toBeChecked()
  await expect(ui(page).getByRole("checkbox")).toHaveCount(1) // one switch for the pair, none per store
  await expect(ui(page).getByLabel("Size (GiB)", { exact: true })).toHaveValue("100")
  await expect(ui(page).getByLabel("Capacity (GiB)", { exact: true })).toHaveValue("")
  await expect(ui(page).getByLabel("Storage profile (both stores)", { exact: true })).toHaveValue("std")
  await expect(alerts(page)).toHaveCount(0)
  expect((await state(page)).spec).toBeUndefined()
  await expect(ui(page).getByLabel("Capacity (GiB)", { exact: true })).toBeDisabled()
  await expect(ui(page).getByText("It is not a place for backups.")).toBeVisible()
  await expect(ui(page).getByText("This form gives it no gateway address")).toBeVisible()
  await expect(ui(page).getByText("No copy outside the host", { exact: true })).toBeVisible()
})

test("turning the pair on asks for what the pair needs, and a complete form saves the pair with path-style s3.<site>", async ({ page }) => {
  await mount(page, {})
  await ui(page).getByRole("checkbox", { name: switchName }).check()
  // An empty internal capacity and gateway are asked for at once; the TLS Secret is optional (fixed s3-gateway-tls).
  await expect(alerts(page).filter({ hasText: "Internal store capacity:" })).toBeVisible()
  await expect(alerts(page).filter({ hasText: "Gateway address:" })).toBeVisible()
  await expect(alerts(page)).toHaveCount(2)
  const internal = ui(page).getByLabel("Capacity (GiB)", { exact: true })
  await expect(internal).toHaveAttribute("aria-invalid", "true")
  await expect(internal).toHaveAttribute("aria-describedby", "s3-internal-capacity-hint s3-internal-capacity-error")
  expect((await state(page))?.spec).toBeUndefined()
  await fill(page, "Capacity (GiB)", "50")
  await fill(page, "Gateway address (IPv4)", "192.0.2.40")
  await fill(page, "TLS Secret", "s3-tls")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({
    spec: {
      enabled: true,
      tenantSizeGiB: 100,
      internalCapacityGiB: 50,
      storageProfile: "std",
      gatewayIP: "192.0.2.40",
      tlsSecretRef: "s3-tls",
      host: "s3.example.org",
      pathStyle: true,
      tls: { mode: "internal" },
    },
  })
  // An empty TLS Secret is valid: the platform uses the fixed s3-gateway-tls.
  await fill(page, "TLS Secret", "")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { tlsSecretRef: "" } })
})

test("new stores accept 1 to 65536 GiB independently", async ({ page }) => {
  await mount(page, {}) // nothing is stored yet: both sizes are granted for the first time, so any of 1 to 65536 is allowed
  await ui(page).getByRole("checkbox", { name: switchName }).check()
  await fill(page, "Gateway address (IPv4)", "192.0.2.40")
  // The empty internal capacity is asked for at once; the tenant store still holds its 100 GiB default.
  await expect(alerts(page).filter({ hasText: "Internal store capacity:" })).toBeVisible()
  await fill(page, "Capacity (GiB)", "65537")
  await expect(alerts(page)).toHaveCount(1)
  await expect(alerts(page).filter({ hasText: "Internal store capacity:" })).toBeVisible()
  await fill(page, "Capacity (GiB)", "65536")
  await fill(page, "Size (GiB)", "0")
  await expect(alerts(page)).toHaveCount(1)
  await expect(alerts(page).filter({ hasText: "Tenant store size:" })).toBeVisible()
  await fill(page, "Size (GiB)", "1")
  await fill(page, "Capacity (GiB)", "1")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { enabled: true, tenantSizeGiB: 1, internalCapacityGiB: 1 } })
  await fill(page, "Size (GiB)", "65536")
  await fill(page, "Capacity (GiB)", "65536")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { enabled: true, tenantSizeGiB: 65536, internalCapacityGiB: 65536 } })
})

test("reactivating a pair preserves the minimum size of each store", async ({ page }) => {
  const stored = { enabled: false, tenantSizeGiB: 100, internalCapacityGiB: 40, gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls", host: "s3.example.org" }
  await mount(page, { stored })
  await ui(page).getByRole("checkbox", { name: switchName }).check()
  // Equal sizes are not a shrink: switching on again brings the stored pair back exactly as it was.
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 40, host: "s3.example.org", pathStyle: true } })
  const tenant = alerts(page).filter({ hasText: "Tenant store size:" })
  const internal = alerts(page).filter({ hasText: "Internal store capacity:" })
  await fill(page, "Size (GiB)", "99")
  await expect(tenant).toHaveCount(1)
  await expect(tenant).toContainText("shrinking")
  await expect(internal).toHaveCount(0)
  expect((await state(page))?.spec).toBeUndefined()
  await fill(page, "Size (GiB)", "100")
  await fill(page, "Capacity (GiB)", "39")
  await expect(tenant).toHaveCount(0)
  await expect(internal).toHaveCount(1)
  await expect(internal).toContainText("shrinking")
  expect((await state(page))?.spec).toBeUndefined()
  await fill(page, "Capacity (GiB)", "40")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 40, host: "s3.example.org" } })
  await fill(page, "Size (GiB)", "101")
  await fill(page, "Capacity (GiB)", "41")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { enabled: true, tenantSizeGiB: 101, internalCapacityGiB: 41 } })
})

test("a stored pair that is on cannot be shrunk here either", async ({ page }) => {
  await mount(page, { stored: { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 40, gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls" } })
  await fill(page, "Size (GiB)", "1")
  await expect(alerts(page).filter({ hasText: "Tenant store size:" })).toBeVisible()
  expect((await state(page))?.spec).toBeUndefined()
  await fill(page, "Capacity (GiB)", "1")
  await expect(alerts(page)).toHaveCount(2)
  await expect(alerts(page).filter({ hasText: "Internal store capacity:" })).toBeVisible()
  await fill(page, "Size (GiB)", "100")
  await fill(page, "Capacity (GiB)", "40")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 40 } })
})

test("the stores' own root Secret names are refused for the gateway's certificate", async ({ page }) => {
  await mount(page, { stored: { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 50, gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls" } })
  for (const name of ["objectstore-root", "objectstore-internal-root"]) {
    await fill(page, "TLS Secret", name)
    await expect(alerts(page).filter({ hasText: "reserved for the stores" })).toBeVisible()
    expect((await state(page))?.spec).toBeUndefined()
  }
  await fill(page, "TLS Secret", "gateway-tls")
  await expect(alerts(page)).toHaveCount(0)
})

test("only the std storage profile can be saved", async ({ page }) => {
  await mount(page, { stored: { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 50, gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls" } })
  await fill(page, "Storage profile (both stores)", "fast")
  await expect(alerts(page).filter({ hasText: 'only "std" is supported' })).toBeVisible()
  expect((await state(page)).spec).toBeUndefined()
  await fill(page, "Storage profile (both stores)", "std")
  await expect(alerts(page)).toHaveCount(0)
  expect((await state(page)).spec?.storageProfile).toBe("std")
})

test("a pair that is stored on cannot be switched off here, by click or by anything else", async ({ page }) => {
  await mount(page, { stored: { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 40, gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls" } })
  const box = ui(page).getByRole("checkbox", { name: switchName })
  await expect(box).toBeChecked()
  await expect(box).toBeDisabled()
  await expect(ui(page).getByText("cannot be done here")).toBeVisible()
  await expect(ui(page).getByRole("checkbox")).toHaveCount(1) // no confirmation box stands in for the approval it needs
  await box.click({ force: true }) // even a forced click must leave the stored pair on
  await expect.poll(() => state(page)).toMatchObject({ form: { enabled: true }, spec: { enabled: true, host: "s3.example.org" } })
  await expect(box).toBeChecked()
})

test("turning off a draft keeps stored settings intact while retaining edits in the form", async ({ page }) => {
  const stored = { enabled: false, tenantSizeGiB: 100, internalCapacityGiB: 40, gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls" }
  await mount(page, { stored })
  const box = ui(page).getByRole("checkbox", { name: switchName })
  await expect(box).not.toBeChecked()
  await expect(box).toBeEnabled() // stored off can be switched on again
  await box.check()
  await fill(page, "Capacity (GiB)", "1e3")
  await expect(alerts(page)).toHaveCount(1)
  await box.uncheck()
  await expect(alerts(page)).toHaveCount(0) // off is always valid
  expect((await state(page)).spec).toEqual(stored)
  await box.check() // switching on makes the stored typo the form's problem again
  await expect(alerts(page).filter({ hasText: "Internal store capacity:" })).toBeVisible()
  expect((await state(page))?.spec).toBeUndefined()
  await fill(page, "Capacity (GiB)", "40")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { enabled: true, internalCapacityGiB: 40, host: "s3.example.org" } })
})

test("absent, disabled and legacy settings survive a round trip without display defaults", () => {
  for (const stored of [undefined, { enabled: false }, { enabled: false, storageProfile: "fast", internalCapacityGiB: 40 }]) {
    const form = specToManagedS3Form(stored)
    expect(validateManagedS3(form, "")).toEqual([])
    expect(managedS3FormToSpec(form, "")).toStrictEqual(stored)
  }
  const enabled = specToManagedS3Form({ enabled: true, host: "s3.old.example", gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls", internalCapacityGiB: 40 })
  expect(validateManagedS3(enabled, "new.example").map((p) => p.field)).toEqual(["s3-site"])
  expect(managedS3FormToSpec(enabled, "new.example")).toBeUndefined()
  const off = { ...enabled, enabled: false }
  expect(validateManagedS3(off, "old.example").map((p) => p.field)).toEqual(["s3-enabled"])
  expect(managedS3FormToSpec(off, "old.example")).toBeUndefined()
})

test("a stored pair no run built is switched off, moved and shrunk", () => {
  const stored = { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 40, gatewayIP: "192.0.2.40", host: "s3.old.example" }
  const form = specToManagedS3Form(stored)
  expect(managedS3FormToSpec({ ...form, tenantSizeGiB: "1", gatewayIP: "192.0.2.41" }, "new.example", true)).toMatchObject({ tenantSizeGiB: 1, gatewayIP: "192.0.2.41", host: "s3.new.example" })
  expect(validateManagedS3({ ...form, enabled: false }, "new.example", true)).toEqual([])
  expect(managedS3FormToSpec({ ...form, enabled: false }, "new.example", true)).toBeUndefined() // no block: taken back
  expect(validateManagedS3({ ...form, enabled: false }, "new.example").map((p) => p.field)).toEqual(["s3-enabled"])
})

test("enabling a stored pair cannot reuse the old gateway for a different site", async ({ page }) => {
  const stored = { enabled: false, host: "s3.old.example", gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls", internalCapacityGiB: 40 }
  await mount(page, { site: "new.example", stored })
  expect((await state(page)).spec).toEqual(stored)
  await ui(page).getByRole("checkbox", { name: switchName }).check()
  await expect(ui(page).getByText("s3.old.example", { exact: true })).toBeVisible()
  await expect(ui(page).getByText("s3.new.example", { exact: true })).toBeVisible()
  await expect(alerts(page)).toHaveText(/no longer matches/)
  expect((await state(page)).spec).toBeUndefined()
})

test("a read-only disabled pair cannot be enabled with the label or keyboard", async ({ page }) => {
  await mount(page, { readOnly: true, stored: { enabled: false } })
  const box = ui(page).getByRole("checkbox", { name: switchName })
  await expect(box).toBeDisabled()
  await ui(page).getByText(switchName, { exact: true }).click({ force: true })
  await page.keyboard.press("Space")
  await expect(box).not.toBeChecked()
  expect((await state(page)).spec).toEqual({ enabled: false })
})

test("read-only shows the settings whole and takes nothing, not even a forced keystroke", async ({ page }) => {
  await mount(page, { readOnly: true, stored: { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 40, gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls" } })
  await expect(ui(page).locator("fieldset[disabled]")).toHaveCount(4)
  await expect(ui(page).locator("input[aria-readonly='true']")).toHaveCount(5) // tenant size, internal capacity, storage profile, gateway, TLS Secret
  await expect(ui(page).getByRole("combobox", { name: "Certificate source" })).toBeDisabled()
  await expect(ui(page).getByRole("checkbox", { name: switchName })).toBeDisabled()
  const tenant = ui(page).getByLabel("Size (GiB)", { exact: true })
  await expect(tenant).not.toBeEditable()
  await expect(tenant).toHaveValue("100")
  await tenant.click({ force: true })
  await page.keyboard.press("5")
  await expect(tenant).toHaveValue("100") // the keystroke went nowhere
  expect(await state(page)).toMatchObject({ form: { tenantSizeGiB: "100" }, spec: { enabled: true, host: "s3.example.org" } })
})

test("s3.<site> is a hostname the gateway chart accepts: two labels or more, each up to 63, the whole name up to 253", async ({ page }) => {
  await mount(page, { site: "example" }) // one label is not a host the chart takes
  await ui(page).getByRole("checkbox", { name: switchName }).check()
  await fill(page, "Capacity (GiB)", "50")
  await fill(page, "Gateway address (IPv4)", "192.0.2.40")
  await fill(page, "TLS Secret", "s3-tls")
  await expect(alerts(page).filter({ hasText: "at least two DNS labels" })).toBeVisible()
  expect((await state(page))?.spec).toBeUndefined()
  const long = "a".repeat(63)
  const tooLong = "a".repeat(64)
  // Four labels of at most 63 characters can reach exactly 250 characters: s3. before them makes the 253rd.
  const wide = `${long}.${long}.${long}.${"d".repeat(58)}` // 250 characters, s3.<site> exactly 253: still taken
  const over = `${long}.${long}.${long}.${"d".repeat(59)}` // one character more: s3.<site> 254, refused
  for (const [site, ok] of [["example.org", true], ["example.org.", true], ["example", false], [`${tooLong}.org`, false], [wide, true], [over, false]] as const) {
    const form = (await state(page)).form
    const spec = managedS3FormToSpec(form, site)
    expect(validateManagedS3(form, site).some((p) => p.field === "s3-site"), site).toBe(!ok)
    if (ok) expect(spec?.host).toBe(s3Host(site))
    else expect(spec).toBeUndefined()
  }
})

test("reject invalid sizes, addresses, certificate material and a programmatic switch-off", () => {
  for (const s of ["", "0", "-1", "1.5", "1e2", " 5", "0x10", "007", "65537", "99999999999"]) expect(gibNumber(s)).toBeNaN()
  for (const s of ["1", "100", "65536"]) expect(gibNumber(s)).toBe(Number(s))
  for (const s of ["", "256.1.1.1", "010.0.0.1", "0.0.0.0", "127.0.0.1", "224.0.0.1", "1.2.3", "192.0.2.256"]) expect(gatewayIPv4(s)).toBe(false)
  for (const s of ["192.0.2.40", "10.90.0.1"]) expect(gatewayIPv4(s)).toBe(true)
  const f = { ...emptyManagedS3Form(), enabled: true, gatewayIP: "10.0.0.1", internalCapacityGiB: "50", tlsSecret: "-----BEGIN CERTIFICATE-----" }
  expect(validateManagedS3(f, "example.org").map((p) => p.field)).toEqual(["s3-tls"])
  expect(managedS3FormToSpec({ ...f, enabled: false, stored: { enabled: true } }, "example.org")).toBeUndefined()
})

test("the site domain comes from the site's public URL and server problems map onto the form fields", () => {
  for (const [url, want] of [["https://api.helium.example.com", "helium.example.com"], ["https://app.example.org:8443/x", "example.org"], ["https://example.org", "example.org"],
    ["https://10.90.0.10/api", ""], ["http://localhost:8080", ""], ["", ""], ["not a url", ""]] as const) expect(siteDomainFromUrl(url), url).toBe(want)
  expect(serverS3Problems(["name \"x\": bad", "spec.objectStore.gatewayIP \"no\" is not an IPv4 address in the load balancer range",
    "spec.objectStore.tlsSecretRef: reserved", "spec.objectStore.tenantSizeGiB: too small", "spec.objectStore.enabled: no"])).toEqual([
    { field: "s3-gateway", message: "spec.objectStore.gatewayIP \"no\" is not an IPv4 address in the load balancer range" },
    { field: "s3-tls", message: "spec.objectStore.tlsSecretRef: reserved" },
    { field: "s3-tenant-size", message: "spec.objectStore.tenantSizeGiB: too small" },
    { field: "s3-enabled", message: "spec.objectStore.enabled: no" },
  ])
})

test("the certificate source selects per-mode fields and validates like the server", async ({ page }) => {
  await mount(page, { stored: { enabled: true, tenantSizeGiB: 100, internalCapacityGiB: 50, gatewayIP: "192.0.2.40", tlsSecretRef: "s3-tls" } })
  const trigger = ui(page).getByRole("combobox", { name: "Certificate source" })
  await expect(trigger).toHaveText(/internal/)
  // internal: the CA sum line and the warning (no CA recorded in this fixture: "not recorded yet").
  await expect(ui(page).getByLabel("Internal CA")).toContainText("not recorded yet")
  await expect(ui(page).getByText(/must trust this CA/)).toBeVisible()
  // acme-dns-cloudflare: the contact email is required and must look valid.
  await trigger.click()
  await page.getByRole("option", { name: "acme-dns-cloudflare", exact: true }).click()
  await expect(alerts(page).filter({ hasText: "Contact email:" })).toBeVisible()
  expect((await state(page))?.spec).toBeUndefined()
  await fill(page, "Contact email", "not-an-email")
  await expect(alerts(page).filter({ hasText: "Contact email:" })).toBeVisible()
  await fill(page, "Contact email", "ops@example.org")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { tls: { mode: "acme-dns-cloudflare", acmeEmail: "ops@example.org" } } })
  // upload: notes the stored certificate (none here) and the certificate upload section.
  await trigger.click()
  await page.getByRole("option", { name: "upload", exact: true }).click()
  await expect(ui(page).getByText(/Upload the certificate and key for/)).toBeVisible()
  await expect(ui(page).getByLabel("Stored gateway certificate")).toContainText("No gateway certificate is stored yet.")
  await expect(alerts(page)).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { tls: { mode: "upload" } } })
  expect((await state(page)).spec?.tls).not.toHaveProperty("acmeEmail")
  // back to internal: no email in the sent spec.
  await trigger.click()
  await page.getByRole("option", { name: "internal", exact: true }).click()
  await expect(ui(page).getByLabel("Contact email")).toHaveCount(0)
  await expect.poll(() => state(page)).toMatchObject({ spec: { tls: { mode: "internal" } } })
})

test("serverS3Problems maps tls problems onto the source and email fields", () => {
  expect(serverS3Problems([
    "spec.objectStore.tls.mode acme-http: the gateway address is inside the site's private load balancer pool and the gateway chart has no port 80 listener",
    "spec.objectStore.tls.acmeEmail: mode acme-dns-cloudflare needs a contact email address",
    "spec.objectStore.tls.mode upload: no certificate of yours is stored for the gateway",
  ]).map((p) => p.field)).toEqual(["s3-tls-mode", "s3-acme-email", "s3-tls-mode"])
})

for (const dark of [false, true]) {
  test(`narrow layout, validation and accessibility (${dark ? "dark" : "light"})`, async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 800 })
    await mount(page, { dark, site: `${"a".repeat(63)}.example.org` })
    await ui(page).getByRole("checkbox", { name: switchName }).check()
    await expect(alerts(page)).toHaveCount(2)
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360)
    const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze()
    expect(results.violations.map((v) => ({ id: v.id, nodes: v.nodes.map((n) => n.target) }))).toEqual([])
  })
}
