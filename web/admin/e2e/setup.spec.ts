// Platform setup page (/setup) against the mock API. Request bodies are read from the recorded mock calls.
import { AxeBuilder } from "@axe-core/playwright"
import { expect, test, type Page } from "@playwright/test"
import { calls, navigate, recordCalls } from "./mock-calls.ts"

// A status answer with the given step states (every other step done).
const statusWith = (states: Record<string, string>, items: Record<string, unknown[]> = {}) => ({
  serviceId: "svc-proxmox-01", live: true,
  steps: ["connect", "network", "storage", "templates", "catalog", "golive"].map((id) => ({
    id, state: states[id] ?? "done", summary: `${id}: ${states[id] ?? "done"}`, items: items[id] ?? [],
  })),
})

// The axe check of e2e/a11y.spec.ts, for a state only an override reaches.
async function expectAccessible(page: Page) {
  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze()
  expect(results.violations.map((v) => ({ id: v.id, nodes: v.nodes.slice(0, 5).map((n) => n.target.join(" ")) }))).toEqual([])
}

const noProvider = {
  serviceId: "", live: false,
  steps: [
    { id: "connect", state: "todo", summary: "No Proxmox provider is saved", items: [] },
    ...["network", "storage", "templates"].map((id) => ({ id, state: "blocked", summary: "Needs a saved Proxmox provider", items: [] })),
    { id: "catalog", state: "todo", summary: "No flavor in the catalog", items: [] },
    { id: "golive", state: "blocked", summary: "Needs a saved Proxmox provider", items: [] },
  ],
}

async function openStep(page: Page, step: string, overrides: Record<string, unknown> = {}) {
  await page.goto(`/setup?tab=${step}`)
  await expect(page.getByRole("heading", { name: "Platform setup" })).toBeVisible()
  await recordCalls(page, overrides)
  // Read the status again through the recorder, so overrides apply.
  await page.getByRole("button", { name: "Check again" }).click()
  await expect(page.getByRole("button", { name: "Check again" })).toBeEnabled()
}

test("the Dashboard card, the nav link and /onboarding lead to the setup page", async ({ page }) => {
  await page.goto("/dashboard")
  await expect(page.getByText("Go live", { exact: true })).toBeVisible()
  await expect(page.getByRole("link", { name: "Platform setup", exact: true })).toBeVisible()
  await page.getByRole("link", { name: "Open platform setup" }).click()
  await expect(page).toHaveURL(/\/setup$/)
  await page.goto("/onboarding")
  await expect(page).toHaveURL(/\/setup$/)
})

test("Platform setup is offered only to an admin who holds the four reads of its status", async ({ page }) => {
  // The mock signs in with admin:*; serve its identity with admin:service:read but not admin:billing_config:read.
  await page.route(/\/src\/mocks\/fixtures\/dashboard\.ts/, async (route) => {
    const resp = await route.fetch()
    const body = (await resp.text()).replace('permissions: ["admin:*"]', 'permissions: ["admin:service:read", "admin:price_plan:read", "admin:platform_config:read"]')
    await route.fulfill({ response: resp, body })
  })
  await page.goto("/dashboard")
  await expect(page.getByRole("link", { name: "Cloud providers" })).toBeVisible()
  await expect(page.getByRole("link", { name: "Billing configuration" })).toHaveCount(0)
  await expect(page.getByRole("link", { name: "Platform setup", exact: true })).toHaveCount(0)
  await expect(page.getByRole("link", { name: "Open platform setup" })).toHaveCount(0)
})

test("Connect shows that the status could not be read instead of loading forever", async ({ page }) => {
  await page.goto("/system/taxes")
  await expect(page.getByRole("heading", { name: "Taxes", level: 1 })).toBeVisible()
  await recordCalls(page, { "GET /admin/setup/status": { apiError: { status: 403, message: "You do not have the required permission: admin:billing_config:read" } } })
  await navigate(page, "/setup?tab=connect")
  const step = page.getByRole("tabpanel", { name: /2\. Connect/ })
  await expect(step).toContainText("Without the setup status the page cannot tell whether a provider is saved")
  await expect(step.getByRole("button", { name: "Save provider" })).toHaveCount(0)
})

test("a refused action says the operator's role and who can change it", async ({ page }) => {
  await page.goto("/system/taxes")
  await expect(page.getByRole("heading", { name: "Taxes", level: 1 })).toBeVisible()
  // BILLING_ADMIN is the built-in role that does not read the providers (rolePermissions in internal/platform/admin/admin.go).
  const message = "You do not have the required permission: admin:service:read"
  const details = { code: "permission_missing", permission: "admin:service:read", description: "View external services", role: "BILLING_ADMIN", roleIn: "platform" }
  await recordCalls(page, { "GET /admin/setup/status": { apiError: { status: 403, message, details } } })
  await navigate(page, "/setup")
  await expect(page.getByText(`${message} (View external services). Your operator role is BILLING_ADMIN, which does not hold it. An operator who may manage admin permissions can change your role.`).first()).toBeVisible()
})

test("a refused download says the same, and an allowed one is the file", async ({ page }) => {
  await page.goto("/system/taxes")
  await expect(page.getByRole("heading", { name: "Taxes", level: 1 })).toBeVisible()
  const details = { code: "permission_missing", permission: "admin:bill:read", role: "HELPER", roleIn: "platform" }
  await page.route(/\/admin\/bill\/download\//, (route) => {
    const headers = { "access-control-allow-origin": "*" }
    return route.request().url().endsWith("refused")
      ? route.fulfill({ status: 403, headers, contentType: "application/json", body: JSON.stringify({ errors: { code: 403, message: "No", details } }) })
      : route.fulfill({ status: 200, headers, contentType: "application/pdf", body: "%PDF-1.4" })
  })
  // The console's real request code: the mock answers inside the page.
  const answers = await page.evaluate(async () => {
    const { apiFetch, setMockHandler } = await import(/* @vite-ignore */ ("/src/lib/" + "api.ts"))
    setMockHandler(undefined)
    const get = (id: string) => apiFetch(`/admin/bill/download/${id}`, { raw: true }).then((r: Response) => r.text(), (e: Error) => e.message)
    return [await get("refused"), await get("allowed")]
  })
  expect(answers).toEqual(["No. Your operator role is HELPER, which does not hold it. An operator who may manage admin permissions can change your role.", "%PDF-1.4"])
})

test("Prepare shows the script for the token, GPU and import store", async ({ page }) => {
  await page.goto("/setup")
  const script = page.getByLabel("setup script", { exact: true })
  await expect(script).toContainText("PC_TOKEN='proxcloud@pve!platform'")
  await expect(script).not.toContainText("/mapping/pci")
  await page.getByLabel("The cluster has GPUs to map").click()
  await page.getByLabel("Import store (optional)").fill("nas-templates")
  await expect(script).toContainText("'/mapping/pci'")
  await expect(script).toContainText("'/storage/nas-templates' 'PVEDatastoreAdmin'")
  await page.getByLabel("API token ID").fill("root@pam")
  await expect(page.getByText("tokenId must be user@realm!name")).toBeVisible()
})

test("Connect runs every check, pins the fingerprint on request and saves the provider held back", async ({ page }) => {
  await openStep(page, "connect", { "GET /admin/setup/status": noProvider })
  await page.getByLabel("API URL", { exact: true }).fill("https://192.0.2.11:8006")
  await page.getByLabel(/^Token secret/).fill("0b8e1f6c-secret")
  await page.getByRole("button", { name: "Run the checks" }).click()

  const rows = page.getByRole("list", { name: "Connection checks" })
  await expect(rows).toContainText("certificate signed by unknown authority")
  await expect(page.getByRole("alert").filter({ hasText: "The server presented this certificate" })).toContainText("pvenode cert info")
  await page.getByRole("button", { name: "It matches: pin this fingerprint" }).click()
  await expect(page.getByLabel(/TLS certificate fingerprint/)).toHaveValue(/^3A:9C:51/)
  await page.getByRole("button", { name: "Re-check" }).click()
  await expect(rows).toContainText("The datacenter firewall is on.")
  await expect(rows).toContainText("The pool pc-templates does not exist")

  const tests = await calls(page, "POST", "/admin/service/proxmox/auth")
  expect(tests.every((c) => c.path.includes("checks=all"))).toBe(true)
  expect(tests[0].body).toMatchObject({ apiUrl: "https://192.0.2.11:8006", tokenId: "proxcloud@pve!platform", apiUrls: [] })

  await page.getByRole("button", { name: "Save provider" }).click()
  await expect.poll(() => calls(page, "POST", "/admin/service")).toHaveLength(1)
  const [create] = await calls(page, "POST", "/admin/service")
  expect(create.body.config.attachToNewProjects).toBe(false)
  expect(create.body.config.fingerprint).toMatch(/^3A:9C:51/)
  expect(create.body.secret).toEqual({ tokenSecret: "0b8e1f6c-secret" })
})

test("Connect of a saved provider shows the live checks", async ({ page }) => {
  await page.goto("/setup?tab=connect")
  const items = page.getByRole("list", { name: "Checks of this step" })
  await expect(items).toContainText("Provider Helium Proxmox is saved")
  await expect(items).toContainText("The pool pc-templates does not exist")
  await expect(page.getByRole("tab", { name: /2\. Connect \(Needs attention\)/ })).toBeVisible()
  await expect(page.getByRole("link", { name: "Change the connection on the provider page" })).toHaveAttribute("href", "/system/cloud-providers/svc-proxmox-01")
})

const storedPublic = [{ id: "net-ext-01", name: "Internet", cidr: "203.0.113.0/24", gateway: "203.0.113.1", ranges: ["203.0.113.10-203.0.113.200"] }]

test("Network save sends the whole block and keeps the stored public networks", async ({ page }) => {
  await page.goto("/setup?tab=network")
  await expect(page.getByRole("button", { name: "Save network" })).toBeEnabled()
  await expect(page.getByLabel("Project range (cidrPool)")).toBeDisabled()
  await recordCalls(page)
  await page.getByLabel("Networks tenants must not reach").fill("198.51.100.0/24")
  await page.getByRole("button", { name: "Save network" }).click()

  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-proxmox-01")).toHaveLength(1)
  const [put] = await calls(page, "PUT", "/admin/service/svc-proxmox-01")
  const net = put.body.config.network
  expect(Object.keys(put.body.config)).toEqual(["network"])
  expect(net.publicNetworks).toEqual(storedPublic)
  expect(net).toMatchObject({ defaultZone: "overlay", cidrPool: "10.100.0.0/16", isolation: "shared", blockedCidrs: ["198.51.100.0/24"] })
  expect(net.zones.overlay).toMatchObject({ kind: "evpn", peers: ["10.0.0.1"], exitNodes: ["pve1"] })
})

test("Network adds a public network on a bridge that is not the management bridge", async ({ page }) => {
  await page.goto("/setup?tab=network")
  await expect(page.getByRole("button", { name: "Save network" })).toBeEnabled()
  await recordCalls(page)
  await page.getByRole("combobox", { name: "Bridge" }).click()
  await expect(page.getByRole("option")).toHaveText(["None", "vmbr1"])
  await page.getByRole("option", { name: "vmbr1" }).click()
  await page.getByLabel("Range (CIDR)").fill("198.51.100.0/24")
  await page.getByLabel("Gateway").fill("198.51.100.1")
  await page.getByRole("button", { name: "Save network" }).click()

  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-proxmox-01")).toHaveLength(1)
  const [put] = await calls(page, "PUT", "/admin/service/svc-proxmox-01")
  expect(put.body.config.network.publicNetworks).toEqual([
    ...storedPublic,
    { id: "vmbr1", name: "Internet", cidr: "198.51.100.0/24", gateway: "198.51.100.1" },
  ])
})

test("Network saves a VLAN zone only with a tag range of 1 to 4094, first not above last", async ({ page }) => {
  await page.goto("/setup?tab=network")
  const save = page.getByRole("button", { name: "Save network" })
  await expect(save).toBeEnabled()
  await page.getByRole("combobox", { name: "Zone kind" }).click()
  await page.getByRole("option", { name: "VLAN on a bridge" }).click()
  await page.locator("#net-bridge").fill("vmbr1") // the public network's Bridge select has the same name
  const first = page.getByLabel("First VLAN tag")
  const last = page.getByLabel("Last VLAN tag")
  await expect(save).toBeEnabled()
  for (const [lo, hi] of [["100", ""], ["100", "50"], ["0", "199"], ["100", "4095"]]) {
    await first.fill(lo)
    await last.fill(hi)
    await expect(save).toBeDisabled()
    await expect(last).toHaveAttribute("aria-invalid", "true")
  }
  await first.fill("100")
  await last.fill("199")
  await expect(save).toBeEnabled()
  await recordCalls(page)
  await save.click()
  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-proxmox-01")).toHaveLength(1)
  const [put] = await calls(page, "PUT", "/admin/service/svc-proxmox-01")
  expect(put.body.config.network.zones.overlay).toMatchObject({ kind: "vlan", bridge: "vmbr1", vlanMin: 100, vlanMax: 199 })
})

test("Network saves the server seed choice, keeps the other metadata keys and shows what is saved", async ({ page }) => {
  await page.goto("/setup?tab=network")
  const seeds = page.getByRole("group", { name: "Server seeds" })
  const byUrl = seeds.getByRole("radio", { name: /^By URL from https:\/\/api\.helium\.example\.com \(tenant servers reach it with a trusted certificate\)$/ })
  const onIso = seeds.getByRole("radio", { name: "On an ISO (LAN installs, self-signed certificates)" })
  const save = seeds.getByRole("button", { name: "Save server seeds" })
  await expect(seeds).toContainText("Not chosen yet: servers fetch it by URL.")
  await expect(page.getByRole("list", { name: "Checks of this step" })).toContainText(
    "fetch their seed from https://api.helium.example.com unless ISO seeds are on (config.metadata.forceIso): tenant servers must reach it and trust its certificate")
  await expect(page.getByRole("tab", { name: /3\. Network \(Needs attention\)/ })).toBeVisible()
  await expect(byUrl).not.toBeChecked()
  await expect(onIso).not.toBeChecked()
  await expect(save).toBeDisabled()
  await expectAccessible(page)

  const others = { isoStorage: "local", vendorData: "#cloud-config\npackage_update: true\n" }
  await recordCalls(page)
  await onIso.check()
  await save.click()
  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-proxmox-01")).toHaveLength(1)
  let [put] = await calls(page, "PUT", "/admin/service/svc-proxmox-01")
  // Only the metadata block, read fresh and sent whole: the network block is not in the body, so it stays as stored.
  expect(put.body).toEqual({ config: { metadata: { ...others, forceIso: true } } })
  await expect(seeds).toContainText("Saved: on an ISO.")
  await expect(onIso).toBeChecked()
  await expect(page.getByRole("tab", { name: /3\. Network \(Done\)/ })).toBeVisible()

  await recordCalls(page)
  await byUrl.check()
  await save.click()
  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-proxmox-01")).toHaveLength(1)
  ;[put] = await calls(page, "PUT", "/admin/service/svc-proxmox-01")
  expect(put.body).toEqual({ config: { metadata: { ...others, forceIso: false } } })
  await expect(seeds).toContainText("Saved: by URL.")
  await expect(byUrl).toBeChecked()
})

test("Network and Server seeds each keep the other's unsaved edits when one is saved", async ({ page }) => {
  await page.goto("/setup?tab=network")
  const seeds = page.getByRole("group", { name: "Server seeds" })
  const zone = page.getByLabel("Zone ID")
  // A save invalidates the stored provider; wait for its refetch (the save's own fresh read is the first GET) and
  // the 120 ms mock latency, since the mock store is shared with the cache and shows the save before the refetch.
  const refetched = async () => {
    await expect.poll(async () => (await calls(page, "GET", "/admin/service/svc-proxmox-01")).length).toBeGreaterThanOrEqual(2)
    await page.waitForTimeout(500)
  }
  await expect(zone).toHaveValue("overlay")
  await zone.fill("zedit1")
  await seeds.getByRole("radio", { name: /^On an ISO/ }).check()
  await recordCalls(page)
  await seeds.getByRole("button", { name: "Save server seeds" }).click()
  await refetched()
  await expect(seeds).toContainText("Saved: on an ISO.")
  await expect(zone).toHaveValue("zedit1")

  await zone.fill("overlay")
  await page.getByLabel("Networks tenants must not reach").fill("198.51.100.0/24")
  await seeds.getByRole("radio", { name: /^By URL/ }).check()
  await recordCalls(page)
  await page.getByRole("button", { name: "Save network" }).click()
  await refetched()
  await expect(seeds.getByRole("radio", { name: /^By URL/ })).toBeChecked()
  await expect(seeds).toContainText("Saved: on an ISO.")
})

test("Server seeds offers no URL when the API has none, and says a saved URL choice goes on an ISO", async ({ page }) => {
  await page.goto("/setup?tab=network")
  const seeds = page.getByRole("group", { name: "Server seeds" })
  await recordCalls(page)
  await seeds.getByRole("radio", { name: /^By URL/ }).check()
  await seeds.getByRole("button", { name: "Save server seeds" }).click()
  await expect(seeds).toContainText("Saved: by URL.")

  // The same install without PROXCLOUD_SELF_API_BASE_URL or config.metadata.url: the status has no seed URL.
  await recordCalls(page, { "GET /admin/setup/status": { ...statusWith({ network: "attention", golive: "todo" }), seedUrl: "" } })
  await page.getByRole("button", { name: "Check again" }).click()
  await expect(page.getByRole("button", { name: "Check again" })).toBeEnabled()
  const byUrl = seeds.getByRole("radio", { name: "By URL (not available: the API has no base URL and config.metadata.url is not set)" })
  await expect(byUrl).toBeDisabled()
  await expect(seeds).toContainText("Saved: by URL, but no URL is set, so seeds go on an ISO.")
  await expect(seeds.getByRole("button", { name: "Save server seeds" })).toBeDisabled()
  await seeds.getByRole("radio", { name: /^On an ISO/ }).check()
  await expect(seeds.getByRole("button", { name: "Save server seeds" })).toBeEnabled()
  await expect(page.getByText("Server seeds saved")).toBeHidden({ timeout: 10_000 }) // the toast fades in and out
  await expectAccessible(page)
})

test("Network never offers a bridge that is the management bridge on any node", async ({ page }) => {
  // pve1 manages through vmbr0, pve2 through vmbr1: each lists the other's management bridge without an address.
  const bridges = [
    { node: "pve1", iface: "vmbr0", type: "bridge", cidr: "192.0.2.11/24", management: true },
    { node: "pve1", iface: "vmbr1", type: "bridge", management: false },
    { node: "pve2", iface: "vmbr0", type: "bridge", management: false },
    { node: "pve2", iface: "vmbr1", type: "bridge", cidr: "192.0.2.12/24", management: true },
    { node: "pve2", iface: "vmbr2", type: "bridge", management: false },
  ]
  await page.goto("/system/taxes")
  await expect(page.getByRole("heading", { name: "Taxes", level: 1 })).toBeVisible()
  await recordCalls(page, { "POST /admin/service/proxmox/auth": { nodes: [{ node: "pve1" }, { node: "pve2" }], checks: [], bridges } })
  await navigate(page, "/setup?tab=network")
  await page.getByRole("combobox", { name: "Bridge" }).click()
  await expect(page.getByRole("option")).toHaveText(["None", "vmbr2"])
})

// Proxmox gives an attached ESXi host the content type "import", but only reads VMs from it.
test("Storage does not offer an ESXi host as the import store", async ({ page }) => {
  await page.goto("/setup?tab=storage")
  await expect(page.getByRole("button", { name: "Detect storage" })).toBeVisible()
  const nodes = { pve1: { active: true } }
  const esxi = { "esx-1": { type: "esxi", content: ["import"], shared: false, nodes } }
  const detected = (storages: object) => ({ "POST /admin/service/svc-proxmox-01/storage/detect": { detectedAt: "2026-12-01T00:00:00Z", proposedProfiles: {}, storages } })
  const importStore = page.getByRole("combobox", { name: "Import store (import content)" })

  await recordCalls(page, detected({ ...esxi, "local-zfs": { type: "zfspool", content: ["images"], shared: false, nodes } }))
  await page.getByRole("button", { name: "Detect storage" }).click()
  await expect(page.getByRole("table", { name: "Detected storage" })).toContainText("esx-1")
  // Neither store can take import content: a command for one of them would be refused.
  await expect(page.getByText("none of these stores holds files")).toBeVisible()
  await expect(page.getByLabel("pvesm set command", { exact: true })).toHaveCount(0)
  await importStore.click()
  await expect(page.getByRole("option")).toHaveText(["Leave unchanged"])
  await page.keyboard.press("Escape")

  // A store that holds files is named, whatever stands before it in the list.
  await recordCalls(page, detected({ ...esxi, "local-zfs": { type: "zfspool", content: ["images"], shared: false, nodes }, tank: { type: "dir", content: ["images"], shared: false, nodes } }))
  await page.getByRole("button", { name: "Detect again" }).click()
  await expect(page.getByLabel("pvesm set command", { exact: true })).toHaveText("pvesm set tank --content images,import")

  await recordCalls(page, detected({ ...esxi, local: { type: "dir", content: ["iso", "import"], shared: false, nodes } }))
  await page.getByRole("button", { name: "Detect again" }).click()
  await importStore.click()
  await expect(page.getByRole("option")).toHaveText(["Leave unchanged", "local"])
})

test("Storage saves the confirmed proposals with the default and the backup store", async ({ page }) => {
  await page.goto("/setup?tab=storage")
  await expect(page.getByRole("button", { name: "Detect storage" })).toBeVisible()
  await recordCalls(page)
  await page.getByRole("button", { name: "Detect storage" }).click()
  await expect(page.getByLabel("Add profile capacity")).toBeChecked()
  await expect(page.getByLabel("pvesm set command", { exact: true })).toHaveText("pvesm set local --content iso,vztmpl,backup,import")
  await page.getByRole("combobox", { name: "Default profile" }).click()
  await page.getByRole("option", { name: "std" }).click()
  const backupLabel = "Backup store (shared, active, backup content)"
  await expect(page.getByText(backupLabel, { exact: true })).toBeVisible()
  await page.getByRole("combobox", { name: backupLabel }).click()
  await expect(page.getByRole("option")).toHaveText(["Leave unchanged", "nas-backup"])
  await page.getByRole("option", { name: "nas-backup" }).click()
  await page.getByRole("button", { name: "Save storage" }).click()

  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-proxmox-01")).toHaveLength(1)
  const [put] = await calls(page, "PUT", "/admin/service/svc-proxmox-01")
  expect(put.body.config).toEqual({
    storageProfiles: {
      capacity: { storages: { "*": "nas-capacity" }, shared: true, liveMigrate: true, label: "Capacity HDD (NFS)" },
      std: { storages: { "*": "local-zfs" }, shared: false, snapshots: true, thin: true, liveMigrate: false, replication: false },
    },
    defaultStorageProfile: "std",
    backupStorage: "nas-backup",
  })
})

test("Storage keeps the saved backup store visible when it was not detected", async ({ page }) => {
  await page.goto("/system/taxes")
  await expect(page.getByRole("heading", { name: "Taxes", level: 1 })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-proxmox-01": { config: { backupStorage: "old-backups" } } })
  await navigate(page, "/setup?tab=storage")
  const backup = page.getByRole("combobox", { name: "Backup store (shared, active, backup content)" })
  await backup.click()
  await expect(page.getByRole("option", { name: "old-backups" })).toHaveAttribute("aria-selected", "true")
})

const templatesTodo = statusWith({ templates: "todo", golive: "blocked" }, {
  templates: [{ id: "images", state: "todo", message: "No OS image is published: tenants cannot create a server" }],
})
const tuOn = { configured: true, login: "proxcloud-ops", scopes: ["read:packages"], vmUpdatesEnabled: true, sandboxMirrorEnabled: false }

test("Templates with the flag off show the installer command", async ({ page }) => {
  await openStep(page, "templates", {
    "GET /admin/setup/status": templatesTodo,
    "GET /admin/template-updates/status": { configured: false, vmUpdatesEnabled: false, sandboxMirrorEnabled: false },
  })
  await expect(page.getByLabel("installer command", { exact: true })).toHaveText("./proxcloud-up.sh install --template-updates")
  await expect(page.getByText("Needs template updates turned on and a GitHub token.")).toBeVisible()
  await expect(page.getByLabel("Personal access token (classic)")).toBeVisible()
})

test("Templates import every picked image on every picked node, then publish all that passed once each", async ({ page }) => {
  await openStep(page, "templates", { "GET /admin/setup/status": templatesTodo, "GET /admin/template-updates/status": tuOn })
  await expect(page.getByRole("checkbox", { name: /Kubernetes|k8s/ })).toHaveCount(0)
  await page.getByRole("checkbox", { name: /Ubuntu 24\.04/ }).click()
  await page.getByRole("checkbox", { name: /Debian 13/ }).click()
  await page.getByRole("checkbox", { name: "pve1" }).click()
  await page.getByRole("checkbox", { name: "pve2" }).click()
  await page.getByRole("combobox", { name: "Template disk storage" }).click()
  await expect(page.getByRole("option")).toHaveText(["local-zfs"])
  await page.getByRole("option", { name: "local-zfs" }).click()
  await expectAccessible(page)
  await page.getByRole("button", { name: "Import 4 templates" }).click()

  await expect.poll(() => calls(page, "POST", "/admin/template-updates/vm")).toHaveLength(4)
  const imports = await calls(page, "POST", "/admin/template-updates/vm")
  for (const c of imports) {
    expect(c.body.confirmDigest).toBe(c.body.digest)
    expect(c.body).toMatchObject({ serviceId: "svc-proxmox-01", importStorage: "nas-templates", diskStorage: "local-zfs" })
  }
  expect(imports.map((c) => `${c.body.package}@${c.body.node}`).sort()).toEqual([
    "proxcloud-vm-debian-13@pve1", "proxcloud-vm-debian-13@pve2", "proxcloud-vm-ubuntu-2404@pve1", "proxcloud-vm-ubuntu-2404@pve2",
  ])
  await expect(page.getByRole("table", { name: "Imported templates" })).toContainText("Importing")

  await page.getByRole("button", { name: "Publish all that passed (2)" }).click()
  const publishPath = /\/admin\/template-updates\/templates\/.+\/publish$/
  await expect(page.getByRole("button", { name: "Publish all that passed (0)" })).toBeDisabled()
  const published = await calls(page, "POST", publishPath)
  expect(published.map((c) => c.path).sort()).toEqual([
    "/admin/template-updates/templates/tpl-debian/publish", "/admin/template-updates/templates/tpl-ubuntu/publish",
  ])
  expect(published.map((c) => c.body.confirmDigest).sort()).toEqual([`sha256:${"a".repeat(64)}`, `sha256:${"b".repeat(64)}`])
})

test("Templates save the smoke-test network", async ({ page }) => {
  await openStep(page, "templates", { "GET /admin/setup/status": templatesTodo, "GET /admin/template-updates/status": tuOn })
  await page.getByLabel("Bridge", { exact: true }).fill("vmbr0")
  await page.getByLabel("VLAN tag").fill("29")
  await page.getByRole("button", { name: "Save smoke-test network" }).click()
  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-proxmox-01/update")).toHaveLength(1)
  const [put] = await calls(page, "PUT", "/admin/service/svc-proxmox-01/update")
  expect(put.body).toEqual({ config: { templateSmoke: { bridge: "vmbr0", vlan: 29 } } })
})

test("Catalog shows the rates before Apply, and Apply sends the rate confirmation", async ({ page }) => {
  await page.goto("/setup?tab=catalog")
  const rates = page.getByRole("table", { name: "Rates" })
  await expect(rates).toContainText("Compute: CPU + RAM components")
  await expect(rates).toContainText("vcpus: 0.008")
  await expect(page.getByText("g1.h200.8 in eu-west-1: no gpu rule")).toBeVisible()
  const apply = page.getByRole("button", { name: "Apply 4 items" })
  await expect(apply).toBeDisabled()
  await recordCalls(page)
  await page.getByText("I reviewed these rates.").click()
  await apply.click()

  await expect.poll(() => calls(page, "POST", "/admin/setup/defaults")).toHaveLength(1)
  const [post] = await calls(page, "POST", "/admin/setup/defaults")
  expect(post.body).toEqual({ serviceId: "svc-proxmox-01", items: ["flavors", "pricePlan", "quota", "region"], confirmRates: true })
  await expect(page.getByRole("list", { name: "Applied" })).toContainText("created")
})

test("Catalog without the price plan needs no rate confirmation", async ({ page }) => {
  await page.goto("/setup?tab=catalog")
  await expect(page.getByRole("table", { name: "Rates" })).toBeVisible()
  await recordCalls(page)
  await page.getByRole("checkbox", { name: "Apply: Public price plan" }).click()
  await expect(page.getByText("I reviewed these rates.")).toHaveCount(0)
  await page.getByRole("button", { name: "Apply 3 items" }).click()
  await expect.poll(() => calls(page, "POST", "/admin/setup/defaults")).toHaveLength(1)
  const [post] = await calls(page, "POST", "/admin/setup/defaults")
  expect(post.body).toEqual({ serviceId: "svc-proxmox-01", items: ["flavors", "quota", "region"], confirmRates: false })
})

const goLiveItems = [
  { id: "attachPolicy", state: "todo", message: "New projects are not attached to the provider yet (attach policy off)" },
  { id: "catalog", state: "attention", message: "Catalog and pricing is not complete: usage that matches no rule is billed as zero" },
  { id: "scheduler", state: "attention", message: "The job scheduler is off (PROXCLOUD_JOBS_SCHEDULER_ENABLED)" },
]

test("Go live waits for steps 2 to 5, warns without blocking when the scheduler is off, then attaches and syncs", async ({ page }) => {
  await page.goto("/setup?tab=golive")
  await expect(page.getByRole("button", { name: "Check again" })).toBeEnabled() // the live answer is in
  const goLive = page.getByRole("button", { name: "Go live", exact: true })
  // The mock install has storage open.
  await expect(page.getByText("Finish first: 4. Storage.")).toBeVisible()
  await expect(goLive).toBeDisabled()

  // A step the cluster could not answer for keeps it disabled too.
  await recordCalls(page, { "GET /admin/setup/status": statusWith({ templates: "unknown", golive: "unknown" }) })
  await page.getByRole("button", { name: "Check again" }).click()
  await expect(page.getByText("Some steps could not be checked: use Check again.")).toBeVisible()
  await expect(goLive).toBeDisabled()

  await recordCalls(page, { "GET /admin/setup/status": statusWith({ connect: "attention", catalog: "todo", golive: "todo" }, { golive: goLiveItems }) })
  await page.getByRole("button", { name: "Check again" }).click()
  await expect(page.getByText("Finish the catalog, or go live without it.")).toBeVisible()
  await expect(goLive).toBeDisabled()
  await page.getByText("Go live without a complete catalog").click()
  await expect(goLive).toBeEnabled()
  await expect(page.getByLabel("scheduler command", { exact: true })).toHaveText("./proxcloud-up.sh install --scheduler")
  await expectAccessible(page)

  await goLive.click()
  await expect(page.getByRole("list", { name: "Go live results" })).toContainText("Existing projects")
  const all = await page.evaluate(() => (window as unknown as { __calls: { method: string; path: string; body?: any }[] }).__calls)
  const writes = all.filter((c) => c.method !== "GET").map((c) => `${c.method} ${c.path}`)
  expect(writes.slice(0, 3)).toEqual([
    "PUT /admin/service/svc-proxmox-01/attach-policy",
    "POST /admin/job/external-service/sync",
    "POST /admin/service/svc-proxmox-01/bulk-attach/preview",
  ])
  expect(all.find((c) => c.path.endsWith("/attach-policy"))?.body).toEqual({ attachToNewProjects: true })
  expect(all.find((c) => c.path.endsWith("/bulk-attach/preview"))?.body).toEqual({ scope: { mode: "all" } })
})

test("Go live needs a current live answer: a database-only status or a failed live read keeps it disabled", async ({ page }) => {
  const live = statusWith({ golive: "todo" })
  // Without live=1 a pinned template makes templates done and a saved provider makes connect done.
  const liveDown = {
    "GET /admin/setup/status": { ...live, live: false },
    "GET /admin/setup/status?live=1": { apiError: { status: 502, message: "Bad gateway" } },
  }
  const goLive = page.getByRole("button", { name: "Go live", exact: true })
  // Start on a page that reads no setup status, so both reads of the setup page go through the recorder.
  await page.goto("/system/taxes")
  await expect(page.getByRole("heading", { name: "Taxes", level: 1 })).toBeVisible()
  await recordCalls(page, liveDown)
  await navigate(page, "/setup?tab=golive")
  await expect(page.getByText("The cluster was not asked")).toBeVisible()
  await expect(page.getByText("The cluster has not answered: Go live waits for its checks. Use Check again.")).toBeVisible()
  await expect(goLive).toBeDisabled()

  await recordCalls(page, { "GET /admin/setup/status": live })
  await page.getByRole("button", { name: "Check again" }).click()
  await expect(goLive).toBeEnabled()

  // A later live read that fails does not leave the earlier answer on the page as current.
  await recordCalls(page, liveDown)
  await page.getByRole("button", { name: "Check again" }).click()
  await expect(page.getByText("The cluster was not asked")).toBeVisible()
  await expect(goLive).toBeDisabled()
})

test("Managed services is an optional step after Go live that shows the installation and links to its page", async ({ page }) => {
  await page.goto("/setup?tab=managed")
  const tab = page.getByRole("tab", { name: /8\. Managed services \(optional\)/ })
  await expect(tab).toContainText("(To do)")
  await expect(page.getByText(/No managed-services installation yet \(optional\)/).first()).toBeVisible()
  await page.getByRole("link", { name: "Open Managed services" }).click()
  await expect(page).toHaveURL(/\/platform$/)

  // With a failed installation the step asks for attention, and Go live reads as it does without one.
  await page.goto("/setup?tab=golive")
  await expect(page.getByRole("button", { name: "Check again" })).toBeEnabled() // the live answer is in
  const goLive = await page.getByRole("tab", { name: /7\. Go live/ }).innerText()
  await page.goto("/setup?tab=managed&mock-platform=failed")
  await expect(page.getByRole("button", { name: "Check again" })).toBeEnabled() // the live answer is in
  await expect(page.getByRole("tab", { name: /8\. Managed services/ })).toContainText("(Needs attention)")
  await expect(page.getByText(/The last run of managed services lab failed/).first()).toBeVisible()
  expect(await page.getByRole("tab", { name: /7\. Go live/ }).innerText()).toBe(goLive)

  // An API without the step (an older one) leaves the tab without a state.
  await openStep(page, "managed", { "GET /admin/setup/status": statusWith({}) })
  await expect(page.getByRole("tab", { name: /8\. Managed services/ })).toContainText("(Unknown)")
})
