// Billing is one page: a layout route with a summary strip and a tab per child route. The tabs are
// links, so the URL is the tab state — deep links, refresh and the back button must all agree.
import { expect, test } from "@playwright/test"
import { routes } from "./routes.ts"

const base = routes.find((r) => r.name === "billing-funds")!.path.replace(/\/funds$/, "")

test("billing tabs are routes, with one sidebar entry", async ({ page }) => {
  await page.goto(base)
  await expect(page).toHaveURL(new RegExp(`${base}/funds$`))
  const tabs = page.getByRole("navigation", { name: "Billing sections" })
  await expect(tabs.getByRole("link", { name: "Funds" })).toHaveAttribute("aria-current", "page")
  await expect(page.getByText("Days of credit left")).toBeVisible()
  // The header's "Add funds" leads to the Funds tab, so it is not offered there.
  await expect(page.getByRole("link", { name: "Add funds" })).toHaveCount(0)

  await tabs.getByRole("link", { name: "History" }).click()
  await expect(page).toHaveURL(new RegExp(`${base}/history$`))
  await expect(tabs.getByRole("link", { name: "History" })).toHaveAttribute("aria-current", "page")
  await expect(tabs.getByRole("link", { name: "Funds" })).not.toHaveAttribute("aria-current", "page")

  // A bill is a sub-page outside the tabs; its breadcrumb leads back to History.
  await page.getByRole("cell", { name: /\$/ }).first().click()
  await expect(page).toHaveURL(/\/billing\/history\/bills\//)
  await expect(tabs).toHaveCount(0)
  await page.getByRole("navigation", { name: /breadcrumb/i }).getByRole("link", { name: "History" }).click()
  await expect(page).toHaveURL(new RegExp(`${base}/history$`))

  // Back walks the tabs; the /billing redirect left no entry of its own behind.
  await page.goBack()
  await page.goBack()
  await page.goBack()
  await expect(page).toHaveURL(new RegExp(`${base}/funds$`))

  // A deep link survives a refresh, and the single sidebar entry stays current on every tab.
  await page.goto(`${base}/savings`)
  await page.reload()
  await expect(tabs.getByRole("link", { name: "Savings plans" })).toHaveAttribute("aria-current", "page")
  const entry = page.locator(`a[href="${base}"]`)
  await expect(entry).toHaveCount(1)
  await expect(entry).toHaveAttribute("aria-current", "page")

  // A tab keeps its own actions and dialogs.
  await tabs.getByRole("link", { name: "Cards" }).click()
  await page.getByRole("button", { name: "Add card" }).first().click()
  await expect(page.getByRole("dialog")).toBeVisible()
  await page.keyboard.press("Escape")
  await page.getByRole("link", { name: "Add funds" }).click()
  await expect(page).toHaveURL(new RegExp(`${base}/funds$`))
})

// The strip above the tabs on 2026-06-11 00:00 UTC: 20 days of June are left, so the day's rate is
// (estimate − so far) / 20 = (120 − 30) / 20 = $4.50, and a $125 balance lasts floor(125 / 4.5) = 27 days.
// The month-to-date average (30 / 10 days = $3.00, 41 days) gives other figures, so the strip must use the forecast.
// A postpaid profile charges its bills to the card, so its balance gives no days.
for (const paymentMode of ["PREPAID", "POSTPAID"] as const) {
  test(`the summary strip of a ${paymentMode.toLowerCase()} profile`, async ({ page }) => {
    await page.clock.setFixedTime(new Date("2026-06-11T00:00:00Z"))
    await page.addInitScript((mode) => {
      Object.assign(globalThis, {
        __mockBillingSummary: { paymentMode: mode, balance: 125, accountCredit: 100, promotionalCredit: 25 },
        __mockCostInfo: {
          currentMonthCosts: 30, forecastedMonthEndCosts: 120, lastMonthCosts: 75,
          forecastApproximate: false, forecastApproximateReasons: [],
        },
      })
    }, paymentMode)
    await page.goto(`${base}/funds`)

    const cell = (label: string) =>
      page.locator("dl > div").filter({ has: page.locator("dt", { hasText: new RegExp(`^${label}$`) }) }).locator("dd > div")
    await expect(cell("Balance")).toHaveText(["$125.00", "$100.00 account credit · $25.00 promotional"])
    await expect(cell("June so far")).toHaveText(["$30.00", "Last month $75.00"])
    await expect(cell("Month-end estimate")).toHaveText(["$120.00", "If nothing changes"])
    await expect(cell("Days of credit left")).toHaveText(
      paymentMode === "POSTPAID" ? ["—", "Bills are charged to your card"] : ["~27", "At $4.50 a day"],
    )
  })
}

// The API leaves out a figure it could not read: the strip says so instead of showing $0.00.
test("the summary strip shows a dash for figures that could not be read", async ({ page }) => {
  await page.addInitScript(() => {
    Object.assign(globalThis, {
      __mockBillingSummary: { balance: undefined, accountCredit: undefined, currentMonthUsage: undefined },
      __mockFail: (call: string) => (/^GET \/bill\/[^/]+\/cost-info$/.test(call) ? 500 : undefined),
    })
  })
  await page.goto(`${base}/funds`)
  const cell = (label: RegExp) =>
    page.locator("dl > div").filter({ has: page.locator("dt", { hasText: label }) }).locator("dd > div")
  await expect(cell(/^Balance$/)).toHaveText(["—", "Could not be read. Reload the page to try again."])
  await expect(cell(/ so far$/)).toHaveText(["—", "Could not be read. Reload the page to try again."], { timeout: 15_000 })
  await expect(cell(/^Days of credit left$/)).toHaveText(["—", "The balance could not be read"])
  // The form to add funds does not need the figures.
  await expect(page.getByRole("button", { name: "Deposit", exact: true })).toBeVisible()
})

for (const [status, net, gross, tax, rounding] of [
  [undefined, 9.405, 10.25, "$0.85", "-$0.005"],
  ["OPEN", 9.405, 10.25, "$0.85", "-$0.005"],
  ["OPEN", -9.405, -10.25, "-$0.85", "$0.005"],
  ["OPEN", 100.055, 109.06, "$9.01", "-$0.005"],
  ["OPEN", 9.405, 9.41, "$0.00", "$0.005"],
  ["SENT", 9.405, 10.26, "$0.85", "$0.005"],
  ["SENT", -9.405, -10.26, "-$0.85", "-$0.005"],
  ["PAID", 9.405, 10.26, "$0.85", "$0.005"],
  ["PAID", 9.404999999, 10.25, "$0.85", "-$0.005"],
  ["PAID", 100.055, 109.07, "$9.01", "$0.005"],
  ["PAID", -9.405, -10.26, "-$0.85", "-$0.005"],
] as const) {
  test(`${status ?? "Missing status"} bill tax and rounding match the PDF for ${net} net and ${gross} gross`, async ({ page }) => {
    await page.addInitScript((bill) => { Object.assign(globalThis, { __mockBill: bill }) }, {
      id: "discounted", status, invoiceCurrency: "USD", netAmount: net, grossAmount: gross,
      items: [{ name: "Server", netAmount: 10.45 }], adjustments: [{ amount: net - 10.45 }],
    })
    await page.goto(`${base}/history/bills/discounted`)
    await expect(page.getByText("Tax", { exact: true }).locator("..")).toHaveText(`Tax${tax}`)
    await expect(page.getByText("Rounding", { exact: true }).locator("..")).toHaveText(`Rounding${rounding}`)
  })
}

// The issue and due dates are UTC days, as on the bill's PDF: the fixtures send at 00:30 UTC and are due at 00:00 UTC,
// still the day before in Los Angeles, and create the bill on another day.
test.describe("the dates of a bill, west of UTC", () => {
  test.use({ timezoneId: "America/Los_Angeles" })

  for (const [id, what, issued, due] of [
    ["bill-2026-05", "a SENT bill", "02 Jun 2026", "15 Jun 2026"],
    ["bill-2026-06", "a PAID bill", "02 Jul 2026", "15 Jul 2026"],
    ["bill-2026-04", "a bill paid as it was sent", "02 May 2026", ""],
  ]) {
    test(`${what} shows the days it was sent and is due`, async ({ page }) => {
      await page.goto(`${base}/history/bills/${id}`)
      await expect(page.getByText("Issued", { exact: true }).locator("..")).toHaveText(`Issued${issued}`)
      const field = page.getByText("Due", { exact: true })
      if (due) await expect(field.locator("..")).toHaveText(`Due${due}`)
      else await expect(field).toHaveCount(0)
    })
  }

  test("an OPEN bill shows neither", async ({ page }) => {
    await page.goto(`${base}/history/bills/bill-2026-07`)
    await expect(page.getByText("Accrued so far")).toBeVisible()
    await expect(page.getByText("Issued", { exact: true })).toHaveCount(0)
    await expect(page.getByText("Due", { exact: true })).toHaveCount(0)
  })
})
