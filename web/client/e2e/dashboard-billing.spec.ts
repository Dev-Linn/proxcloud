import { expect, test, type Page } from "@playwright/test"

const projectId = "prj-aurora"
const dashboard = `/p/${projectId}/dashboard`
const card = (page: Page, label: string) =>
  page.locator('[data-slot="card"]').filter({ has: page.getByText(label, { exact: true }) })
const displayedAmount = (page: Page, label: string, amount: string) => {
  const stat = card(page, label)
  return stat.getByRole("img", { name: amount, exact: true }).or(stat.getByText(amount, { exact: true }))
}

test("dashboard shows the billing profile's outstanding amount", async ({ page }) => {
  await page.goto(dashboard)

  await expect(displayedAmount(page, "Outstanding", "$0.13")).toBeVisible()
  await expect(displayedAmount(page, "This month", "$342.18")).toBeVisible()
  await expect(page.getByRole("row", { name: /gpu-trainer/ })).toBeVisible()
  await expect(page.getByRole("row", { name: /staging-worker/ })).toHaveCount(0)
  await expect(card(page, "Outstanding").getByText("Billing profile · open and issued bills, before tax", { exact: true })).toBeVisible()
})

test("dashboard shows a dash when the cost response omits the outstanding amount", async ({ page }) => {
  await page.addInitScript(() => Object.assign(globalThis, { __mockOmitDueAmount: true }))
  await page.goto(dashboard)

  await expect(card(page, "Outstanding").getByText("—", { exact: true })).toBeVisible()
  await expect(displayedAmount(page, "This month", "$342.18")).toBeVisible()
})

test("dashboard shows dashes for both amounts if the cost request fails", async ({ page }) => {
  await page.addInitScript((pid) => {
    const hooks = globalThis as { __mockFail?: (call: string) => number | undefined }
    hooks.__mockFail = (call) => call === `GET /project/${pid}/cost-info` ? 500 : undefined
  }, projectId)
  await page.goto(dashboard)

  await expect(card(page, "Outstanding").getByText("—", { exact: true })).toBeVisible({ timeout: 15_000 })
  await expect(card(page, "This month").getByText("—", { exact: true })).toBeVisible()
})

test("dashboard shows the unpaid amount of the issued bills with tax, as the bill page does", async ({ page }) => {
  await page.goto(dashboard)
  await expect(displayedAmount(page, "Amount due", "$563.20")).toBeVisible()

  await page.goto(`/p/${projectId}/billing/history/bills/bill-2026-05`)
  await expect(displayedAmount(page, "Amount due", "$563.20").first()).toBeVisible()
})
