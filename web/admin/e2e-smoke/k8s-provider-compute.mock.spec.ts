// A save of a Kubernetes provider's page does not send back the Proxmox provider the page was opened with: it has no field
// for it, and somebody may have chosen another one since. The other stored keys go back as they are.
import { expect, test } from "@playwright/test"
import { calls, navigate, recordCalls } from "../e2e/mock-calls.ts"

const path = "/admin/service/svc-k8s-01"
const provider = (cluster: Record<string, unknown>) => ({
  id: "svc-k8s-01", name: "Managed Kubernetes AZ1", type: "CLOUD", status: "PUBLIC",
  config: {
    provider: "kamaji", region: "az1", regions: { az1: { name: "az1" } }, services: { kubernetes: { az1: true } },
    argocd: { namespace: "argocd", project: "proxcloud-k8s", chartRepo: "ghcr.io/mutex-solutions/charts", chartName: "proxmox-kamaji-cluster", chartVersion: "0.2.0" },
    cluster: { versions: { "1.36.6": "pve1=9001" }, workerFirewall: true, ...cluster },
  },
})

for (const stored of ["svc-proxmox-01", ""]) {
  test(`a save leaves out the stored Proxmox provider "${stored}"`, async ({ page }) => {
    await expect(async () => { // a cold dev server can lose a module of the first load
      await page.goto("/system/cloud-providers")
      await page.getByRole("button", { name: "Add provider" }).waitFor({ timeout: 10_000 })
    }).toPass({ timeout: 25_000 })
    await recordCalls(page, { [`GET ${path}`]: provider({ proxmoxServiceId: stored }), [`GET ${path}/k8s-clusters`]: { providerChartVersion: "0.2.0", clusters: [] }, [`PUT ${path}`]: provider({}) })
    await navigate(page, "/system/cloud-providers/svc-k8s-01")
    await page.getByLabel("Display name").fill("Renamed")
    await page.getByRole("button", { name: /^Save/ }).first().click()
    await expect.poll(async () => (await calls(page, "PUT", path)).length).toBe(1)
    const [sent] = await calls(page, "PUT", path) as Array<{ body: { name: string; config: { cluster: Record<string, unknown> } } }>
    expect(sent.body.name).toBe("Renamed")
    expect(sent.body.config.cluster).not.toHaveProperty("proxmoxServiceId")
    expect(sent.body.config.cluster.workerFirewall).toBe(true)
  })
}
