import { expect, test, type Page } from "@playwright/test"
import { calls, navigate, recordCalls } from "./mock-calls.ts"

async function open(page: Page, url: string, overrides: Record<string, unknown> = {}) {
  await page.goto("/clients/billing-profiles")
  await expect(page.getByRole("heading", { name: "Billing profiles", exact: true })).toBeVisible()
  await recordCalls(page, overrides)
  await navigate(page, url)
}
const bodies = async (page: Page, path: string) => (await calls(page, "PUT", path)).map((c) => c.body)

test("the tax edit form keeps the levels it does not show and names the window", async ({ page }) => {
  await open(page, "/system/taxes", {
    "GET /admin/tax": [{
      id: "tax-0001", name: "VAT", country: "DE", level: "ALL", accessMode: "PUBLIC",
      rateLevels: [{ level: 1, percentage: 10 }, { level: 2, percentage: 5 }],
      startDateEnabled: true, startDate: "2026-01-01T00:00:00Z",
    }],
  })
  await page.getByRole("button", { name: "Tax rate actions" }).click()
  await page.getByRole("menuitem", { name: "Edit" }).click()
  await expect(page.getByText(/kept when you save: level 2: 5%, starts 2026-01-01/)).toBeVisible()
  await page.getByLabel("Percentage").fill("12")
  await page.getByRole("button", { name: "Save changes" }).click()
  await expect(page.getByText("Tax rate updated")).toBeVisible()
  // The window is not in the body: the API keeps what a body leaves out.
  expect(await bodies(page, "/admin/tax/tax-0001")).toEqual([{
    name: "VAT", country: "DE", level: "ALL", accessMode: "PUBLIC",
    rateLevels: [{ level: 1, percentage: 12 }, { level: 2, percentage: 5 }],
  }])
})

test("the tax tab says when no tax or not the pinned rule is charged", async ({ page }) => {
  const rate = { country: "DE", level: "ALL", accessMode: "PUBLIC", rateLevels: [{ level: 1, percentage: 19 }] }
  await open(page, "/clients/billing-profiles/bp-0002?tab=tax", {
    "GET /admin/billing-profile/search": [{ id: "bp-0002", taxConfiguration: { disableAutomaticTaxCalculation: true, taxRuleId: "gone" } }],
    "GET /admin/tax": [
      { ...rate, id: "now", name: "VAT" },
      { ...rate, id: "ended", name: "Old VAT", endDateEnabled: true, endDate: "2020-01-01T00:00:00Z" },
    ],
  })
  await expect(page.getByText(/The pinned rule no longer exists/)).toBeVisible()
  const pick = async (name: RegExp) => {
    await page.getByLabel("Tax rule", { exact: true }).click()
    await page.getByRole("option", { name }).click()
  }
  await pick(/^Old VAT/)
  await expect(page.getByText(/outside its start and end window.*their bills are not issued/)).toBeVisible()
  await pick(/^VAT/)
  await expect(page.getByText(/bills are not issued/)).toHaveCount(0)
  await pick(/^No tax rule/)
  await expect(page.getByText("This customer is charged no tax.")).toBeVisible()
  await page.getByText("Disable automatic tax calculation").click()
  await expect(page.getByText("This customer is charged no tax.")).toHaveCount(0)
})
