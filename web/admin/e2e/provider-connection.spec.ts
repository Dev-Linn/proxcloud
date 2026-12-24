import { expect, test } from "@playwright/test"
import { calls, navigate, recordCalls } from "./mock-calls.ts"

test("provider Connection Save sends the failover URLs and the cluster CA", async ({ page }) => {
  await page.goto("/system/cloud-providers/svc-proxmox-01")
  await expect(page.getByLabel("API URL", { exact: true })).toBeVisible()
  await recordCalls(page)

  await page.getByLabel(/Other API URLs for failover/).fill("https://pve2.example:8006\nhttps://pve3.example:8006/")
  await page.getByLabel(/Cluster CA/).fill("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----")
  await page.getByRole("button", { name: "Save", exact: true }).click()

  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-proxmox-01")).toHaveLength(1)
  const [put] = await calls(page, "PUT", "/admin/service/svc-proxmox-01")
  expect(put.body.config.apiUrls).toEqual(["https://pve2.example:8006", "https://pve3.example:8006"])
  expect(put.body.config.caCert).toBe("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----")
  // The rest of the stored network block rides along.
  expect(put.body.config.network.publicNetworks).toHaveLength(1)
})

// The services cluster locks ArgoCD's `default` project (installer stage 50), so a Kubernetes provider must never
// fall back to it: a blank AppProject, or a stored provider without one, means the guardrail project proxcloud-k8s,
// as in kamaji.BuildApplication.
test("a new Kubernetes provider with a blank AppProject goes to proxcloud-k8s", async ({ page }) => {
  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page)
  await page.getByRole("button", { name: "Add provider" }).click()
  await page.getByRole("button", { name: "Kubernetes", exact: true }).click()
  await page.getByLabel("Display name").fill("Managed Kubernetes AZ1")
  await page.getByLabel(/Management-cluster kubeconfig/).fill("apiVersion: v1\nkind: Config")
  await page.getByLabel("Chart version (pinned)").fill("0.1.0")
  await page.getByLabel(/Kubernetes versions/).fill("1.35.4=9001")
  await page.getByLabel("ArgoCD AppProject").fill("")
  await page.getByRole("button", { name: "Create provider" }).click()

  await expect.poll(() => calls(page, "POST", "/admin/service")).toHaveLength(1)
  const [post] = await calls(page, "POST", "/admin/service")
  expect(post.body.config.argocd.project).toBe("proxcloud-k8s")
})

test("a stored Kubernetes provider without an AppProject saves proxcloud-k8s", async ({ page }) => {
  const svc = {
    id: "svc-k8s-01", name: "Managed Kubernetes AZ1", type: "CLOUD", status: "ACTIVE",
    config: {
      provider: "kamaji", region: "az1", regions: { az1: { name: "az1" } }, services: { kubernetes: { az1: true } },
      argocd: { namespace: "argocd", chartRepo: "ghcr.io/mutex-solutions/charts", chartName: "proxmox-kamaji-cluster", chartVersion: "0.1.0" },
      cluster: { versions: { "1.35.4": "9001" } },
    },
  }
  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-k8s-01": svc, "PUT /admin/service/svc-k8s-01": svc })
  await navigate(page, "/system/cloud-providers/svc-k8s-01")
  await expect(page.getByLabel("ArgoCD AppProject")).toHaveValue("proxcloud-k8s")
  await page.getByRole("button", { name: "Save", exact: true }).click()

  await expect.poll(() => calls(page, "PUT", "/admin/service/svc-k8s-01")).toHaveLength(1)
  const [put] = await calls(page, "PUT", "/admin/service/svc-k8s-01")
  expect(put.body.config.argocd.project).toBe("proxcloud-k8s")
})

// The services sync stores what it read about the site's firewall on the provider (config.firewallEnforced). A site
// that is not enforcing is a red row on the provider's page with the reason; an enforcing site, and one no sync has
// read yet, show nothing.
test("a provider whose site firewall is not enforcing says so, with the reason", async ({ page }) => {
  const reason = "the datacenter firewall is switched off (Datacenter > Firewall > Options): no security group, address filter or tenant isolation rule is enforced"
  const svc = (firewallEnforced?: object) => ({
    id: "svc-fw", name: "Site one", type: "CLOUD", status: "PUBLIC",
    config: { provider: "proxmox", apiUrl: "https://pve1.example:8006", region: "az1", regions: { az1: { name: "az1" } }, ...(firewallEnforced ? { firewallEnforced } : {}) },
  })
  const row = page.getByRole("alert").filter({ hasText: "The firewall of this site is not enforcing" })
  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()

  await recordCalls(page, { "GET /admin/service/svc-fw": svc({ ok: false, reason, at: "2026-11-30T10:00:00Z" }) })
  await navigate(page, "/system/cloud-providers/svc-fw")
  await expect(row).toContainText(reason)

  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-fw": svc({ ok: true, at: "2026-11-30T10:15:00Z" }) })
  await navigate(page, "/system/cloud-providers/svc-fw")
  await expect(page.getByLabel("API URL", { exact: true })).toBeVisible()
  await expect(row).toHaveCount(0)

  await navigate(page, "/system/cloud-providers/svc-proxmox-01") // the fixture: never read
  await expect(page.getByLabel("API URL", { exact: true })).toBeVisible()
  await expect(row).toHaveCount(0)
})

// #1167: the sync stores whether a network change would be refused (config.networkChanges). Paused is a red row with
// the reason and what to run; a site where changes go through shows nothing.
test("a provider whose network changes are paused says why and what to run", async ({ page }) => {
  const reason = 'Proxmox reports "error plat140" on node pve1: a leg added by hand. Run the node leg command on that node (Managed services, step 3)'
  const svc = (networkChanges: object) => ({
    id: "svc-net", name: "Site one", type: "CLOUD", status: "PUBLIC",
    config: { provider: "proxmox", apiUrl: "https://pve1.example:8006", region: "az1", regions: { az1: { name: "az1" } }, networkChanges },
  })
  const row = page.getByRole("alert").filter({ hasText: "Network changes are paused on this site" })
  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-net": svc({ ok: false, reason, at: "2026-12-22T10:00:00Z" }) })
  await navigate(page, "/system/cloud-providers/svc-net")
  await expect(row).toContainText(reason)
  await expect(row).toContainText('applyGuard: "off"')

  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-net": svc({ ok: true, at: "2026-12-22T10:15:00Z" }) })
  await navigate(page, "/system/cloud-providers/svc-net")
  await expect(page.getByLabel("API URL", { exact: true })).toBeVisible()
  await expect(row).toHaveCount(0)
})

// #1167: after a network apply the state sync looks whether tenant clusters' workers still reach their API servers
// (config.tenantPath). Lost is a red row with what to run; a path that works shows nothing.
test("a provider whose tenants lost the platform after a network change says what to run", async ({ page }) => {
  const reason = "after the network change of 2026-12-24 10:00 UTC the workers of tenant clusters on node pve1 stopped reporting to their API servers. Run the node leg command on that node (Managed services, step 3)"
  const svc = (tenantPath: object) => ({
    id: "svc-path", name: "Site one", type: "CLOUD", status: "PUBLIC",
    config: { provider: "proxmox", apiUrl: "https://pve1.example:8006", region: "az1", regions: { az1: { name: "az1" } }, tenantPath },
  })
  const row = page.getByRole("alert").filter({ hasText: "Tenants may be cut off from the platform" })
  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-path": svc({ ok: false, nodes: ["pve1"], reason, at: "2026-12-24T10:02:15Z" }) })
  await navigate(page, "/system/cloud-providers/svc-path")
  await expect(row).toContainText(reason)

  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-path": svc({ ok: true, at: "2026-12-24T10:09:15Z" }) })
  await navigate(page, "/system/cloud-providers/svc-path")
  await expect(page.getByLabel("API URL", { exact: true })).toBeVisible()
  await expect(row).toHaveCount(0)
})

// A rule of the product's that names an IP set that is gone is skipped by Proxmox alone: the site still enforces, so
// it is a note on the provider's page, not the red row.
test("a provider whose firewall skips a rule of the product says which, as a note", async ({ page }) => {
  const warning = "rule 1 of the security group g1abc names the IP set g1abc-m, which the cluster does not hold: Proxmox skips that rule"
  const svc = (firewallEnforced: object) => ({
    id: "svc-fw", name: "Site one", type: "CLOUD", status: "PUBLIC",
    config: { provider: "proxmox", apiUrl: "https://pve1.example:8006", region: "az1", regions: { az1: { name: "az1" } }, firewallEnforced },
  })
  const note = page.getByRole("status").filter({ hasText: "Proxmox skips a rule of this product" })
  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()

  await recordCalls(page, { "GET /admin/service/svc-fw": svc({ ok: true, warning, at: "2026-11-30T10:00:00Z" }) })
  await navigate(page, "/system/cloud-providers/svc-fw")
  await expect(note).toContainText(warning)
  await expect(page.getByRole("alert").filter({ hasText: "The firewall of this site is not enforcing" })).toHaveCount(0)

  await page.goto("/system/cloud-providers")
  await expect(page.getByRole("button", { name: "Add provider" })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-fw": svc({ ok: true, at: "2026-11-30T10:15:00Z" }) })
  await navigate(page, "/system/cloud-providers/svc-fw")
  await expect(page.getByLabel("API URL", { exact: true })).toBeVisible()
  await expect(note).toHaveCount(0)
})

// Spike V8: the size of the site's shared firewall file, not one project's limits, decides how fast a firewall change
// is enforced. The Quota tab shows it, and warns above the line the API sends.
test("the Quota tab shows the firewall file's size", async ({ page }) => {
  await page.goto("/system/cloud-providers/svc-proxmox-01")
  await expect(page.getByLabel("API URL", { exact: true })).toBeVisible()
  await page.getByRole("tab", { name: "Quota" }).click()
  await expect(page.getByText(/The shared firewall file of this site holds/)).toContainText("1,240 rules and set entries")
  await expect(page.getByRole("alert").filter({ hasText: "firewall change" })).toHaveCount(0)
})

test("the Quota tab warns when the firewall file is above the line", async ({ page }) => {
  await page.goto("/system/cloud-providers/svc-proxmox-01")
  await expect(page.getByLabel("API URL", { exact: true })).toBeVisible()
  await recordCalls(page, { "GET /admin/service/svc-proxmox-01/firewall-size": { lines: 6200, warnAbove: 5000 } })
  await page.getByRole("tab", { name: "Quota" }).click()
  await expect(page.getByText(/The shared firewall file of this site holds/)).toContainText("6,200 rules and set entries")
  await expect(page.getByRole("alert").filter({ hasText: "Above 5,000 a firewall change" })).toBeVisible()
})
