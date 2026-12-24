import { expect, test } from "@playwright/test"

// While the maintenance jobs are switched off, every page says so and how to turn them on; otherwise nothing is shown.
test("every page warns while the maintenance jobs are off", async ({ page }) => {
  const notice = page.getByRole("alert").filter({ hasText: "Maintenance jobs are off" })
  await page.goto("/system/integrations")
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible()
  await expect(notice).toHaveCount(0)

  // The answer of GET /admin/me with the switch off.
  await page.route("**/src/mocks/fixtures/dashboard.ts*", async (route) => {
    const res = await route.fetch()
    await route.fulfill({ response: res, body: `${await res.text()}\nadminMe.maintenanceOff = true\n` })
  })
  for (const path of ["/system/integrations", "/"]) {
    await page.goto(path)
    await expect(notice).toBeVisible()
    // One way for each kind of install.
    for (const way of ["./proxcloud-up.sh install --maintenance", "api.jobs.maintenanceEnabled: true", "jobs.maintenance_enabled: true"]) {
      await expect(notice.locator("code").getByText(way, { exact: true })).toBeVisible()
    }
  }
})
