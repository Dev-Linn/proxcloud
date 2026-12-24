import { expect, test, type Page } from "@playwright/test"

const dashboard = "/p/prj-aurora/dashboard"
const endpoints = (page: Page) => page.getByRole("region", { name: "Object storage connections" })

async function expectNoKeyRequests(page: Page) {
  const calls = await page.evaluate(() => (globalThis as { __mockCalls?: string[] }).__mockCalls ?? [])
  expect(calls.some((call) => call.endsWith("/resource-types"))).toBe(true)
  expect(calls.filter((call) => /\/s3-(credentials|keys)/.test(call))).toEqual([])
}

test("dashboard shows the S3 data endpoint and signing region without reading keys", async ({ page }) => {
  await page.goto(dashboard)
  await expect(endpoints(page)).toContainText("https://s3.example.com")
  await expect(endpoints(page)).toContainText("ProxCloud S3 · Region: RegionOne")
  await expect(endpoints(page)).not.toContainText("web.s3.example.com")
  await expectNoKeyRequests(page)
  await page.getByRole("link", { name: "S3 access keys" }).click()
  await expect(page.getByLabel("Endpoint", { exact: true })).toHaveValue("https://s3.example.com")
  await expect(page.getByLabel("Region", { exact: true })).toHaveValue("RegionOne")
})

test("dashboard pairs each RustFS and Ceph endpoint with its own signing region", async ({ page }) => {
  await page.addInitScript(() => {
    ;(globalThis as { __mockLocations?: unknown[] }).__mockLocations = [
      { serviceId: "a", serviceName: "Archive", provider: "ceph-s3", resourceTypes: ["BUCKET"], region: "west", s3Endpoint: "https://archive.example.test" },
      { serviceId: "b", serviceName: "Managed", provider: "rustfs", resourceTypes: ["BUCKET"], region: "east", s3Endpoint: "https://s3.example.test" },
      { serviceId: "c", serviceName: "Lab Object Storage", provider: "rustfs", resourceTypes: ["BUCKET"], region: "sg1", s3Region: "us-east-1", s3Endpoint: "https://s3.lab.example.test" },
    ]
  })
  await page.goto(dashboard)
  const stores = endpoints(page).locator(":scope > div")
  await expect(stores).toHaveCount(3)
  await expect(stores.filter({ hasText: "https://archive.example.test" })).toContainText("Archive · Region: west")
  await expect(stores.filter({ hasText: "https://s3.example.test" })).toContainText("Managed · Region: east")
  await expect(stores.filter({ hasText: "https://s3.lab.example.test" })).toContainText("Lab Object Storage · Region: us-east-1")
  await expectNoKeyRequests(page)
})

test("older location responses without an endpoint leave the dashboard usable", async ({ page }) => {
  await page.addInitScript(() => {
    ;(globalThis as { __mockLocations?: unknown[] }).__mockLocations = [
      { serviceId: "compute", provider: "proxmox", region: "west", displayName: "Compute West", resourceTypes: ["SERVER"] },
      { serviceId: "compute", provider: "proxmox", region: "east", displayName: "Compute East", resourceTypes: ["SERVER"] },
      { serviceId: "s3", provider: "rustfs", region: "east", resourceTypes: ["BUCKET"] },
    ]
  })
  await page.goto(dashboard)
  await expect(page.getByLabel("Quota location")).toContainText("Compute West")
  await expect(page.getByRole("link", { name: "S3 access keys" })).toBeVisible()
  await expect(endpoints(page)).toHaveCount(0)
  await expectNoKeyRequests(page)
})

test("a project with hidden object storage shows no connection details", async ({ page }) => {
  await page.goto("/p/prj-staging/dashboard")
  await expect(page.getByRole("heading", { name: "aurora-staging" })).toBeVisible()
  await expect(page.getByText("Hanoi (RegionOne)").first()).toBeVisible()
  await expect(endpoints(page)).toHaveCount(0)
  await expect(page.getByText("https://s3.example.com")).toHaveCount(0)
  await expectNoKeyRequests(page)
})
