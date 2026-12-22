import { expect, test, type Page } from "@playwright/test"

const project = "/p/prj-aurora"
const history = `${project}/billing/history`
const roundingGuide = "/docs/concepts/billing-and-metering/invoice-rounding"
const disclosure = "Running totals and forecasts are before invoice rounding, so the total can differ when we issue your invoice and round each item to two decimal places."

const guideLinks = (page: Page) => page.locator(`a[href="${roundingGuide}"]`)
const card = (page: Page, label: string) => page.locator('[data-slot="card"]')
  .filter({ has: page.getByText(label, { exact: true }) })

test("the dashboard explains all running amounts once below the cost cards", async ({ page }) => {
  await page.goto(`${project}/dashboard`)
  const month = card(page, "This month")
  await expect(month.getByRole("img", { name: "$342.18", exact: true })).toBeVisible()
  await expect(month.getByText(/Est\. month end \$941\.00/)).toBeVisible()
  await expect(card(page, "Outstanding").getByRole("img", { name: "$0.13", exact: true })).toBeVisible()
  await expect.soft(guideLinks(page)).toHaveCount(1, { timeout: 2_000 })
  await expect.soft(page.getByRole("region", { name: "Project cost totals" }).getByText(disclosure, { exact: true }))
    .toBeVisible({ timeout: 2_000 })

  await page.addInitScript(() => Object.assign(globalThis, {
    __mockFail: (call: string) => call === "GET /project/prj-aurora/cost-info" ? 500 : undefined,
  }))
  await page.reload()
  await expect(month.getByText("—", { exact: true })).toBeVisible({ timeout: 15_000 })
  await expect(guideLinks(page)).toHaveCount(0)
})

test("billing overviews explain running spend and forecasts once", async ({ page }) => {
  await page.goto(`${project}/billing/funds`)
  const billing = page.getByRole("region", { name: "Billing profile totals" })
  await expect(billing.getByText("Month-end estimate", { exact: true })).toBeVisible()
  await expect.soft(billing.getByText(disclosure, { exact: true })).toBeVisible({ timeout: 2_000 })
  await expect(guideLinks(page)).toHaveCount(1)

  await page.goto(`${project}/org/billing`)
  await expect(card(page, "Org this month").getByRole("img", { name: "$342.18", exact: true })).toBeVisible()
  const org = page.getByRole("region", { name: "Organization cost totals" })
  await expect.soft(org.getByText(disclosure, { exact: true })).toBeVisible({ timeout: 2_000 })
  await expect(guideLinks(page)).toHaveCount(1)

  await page.getByRole("button", { name: "Last month", exact: true }).click()
  await expect(card(page, "Org this month")).toBeVisible()
  await expect.soft(org.getByText(disclosure, { exact: true })).toBeVisible({ timeout: 2_000 })
  await expect(card(page, "Org last month").locator(`a[href="${roundingGuide}"]`)).toHaveCount(0)
  await expect(guideLinks(page)).toHaveCount(1)
})

test("History moves its one notice above the bill list only while the list holds an open bill", async ({ page }) => {
  await page.goto(history)
  await expect(page.getByRole("row", { name: /not due yet/ }).getByText("$46.75", { exact: true })).toBeVisible()
  await expect.soft(guideLinks(page)).toHaveCount(1, { timeout: 2_000 })
  await expect.soft(page.getByRole("region", { name: "Billing profile totals" }).locator(`a[href="${roundingGuide}"]`))
    .toHaveCount(0, { timeout: 2_000 })
  await expect.soft(page.getByText(disclosure, { exact: true })).toBeVisible({ timeout: 2_000 })
  await expect.soft(page.getByRole("table").locator(`a[href="${roundingGuide}"]`)).toHaveCount(0, { timeout: 2_000 })

  const billingTabs = page.getByRole("navigation", { name: "Billing sections" })
  await billingTabs.getByRole("link", { name: "Funds" }).click()
  await expect(page.getByRole("region", { name: "Billing profile totals" }).getByText(disclosure, { exact: true })).toBeVisible()
  await expect(guideLinks(page)).toHaveCount(1)

  await page.addInitScript(() => Object.assign(globalThis, { __mockOmitOpenBills: true }))
  await page.goto(history)
  await expect(page.getByRole("row", { name: /\$563\.20/ })).toBeVisible()
  await expect(page.getByRole("tabpanel", { name: "Bills" }).locator(`a[href="${roundingGuide}"]`)).toHaveCount(0)
  await expect.soft(page.getByRole("region", { name: "Billing profile totals" }).getByText(disclosure, { exact: true }))
    .toBeVisible({ timeout: 2_000 })
  await expect(guideLinks(page)).toHaveCount(1)
})

test("the open bill links to the guide example, while an issued bill has no notice", async ({ page }) => {
  await page.goto(`${history}/bills/bill-2026-07`)
  await expect(page.getByText("Accrued so far", { exact: true })).toBeVisible()
  await expect.soft(card(page, "Accrued so far").getByText(disclosure, { exact: true })).toBeVisible({ timeout: 2_000 })
  await expect(guideLinks(page)).toHaveCount(1)
  await guideLinks(page).click()
  await expect(page.getByRole("heading", { name: "Invoice rounding", exact: true })).toBeVisible()
  await expect.soft(page.getByText(disclosure, { exact: true })).toBeVisible({ timeout: 2_000 })
  await expect.soft(page.getByText(/10,000 sandbox runs at 0\.0051 each accrue 51\.00/)).toContainText("100.00 before tax", { timeout: 2_000 })

  await page.goto(`${history}/bills/bill-2026-05`)
  await expect(page.getByText("Amount due", { exact: true })).toBeVisible()
  await expect(guideLinks(page)).toHaveCount(0)
})
