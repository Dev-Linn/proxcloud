import { expect, test, type Page } from "@playwright/test"

// The cost cards of the dashboard, on the production build: a figure the API leaves out is a dash and a zero is a
// zero, and each amount carries its own currency. The session and the API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }

const costs = (currentMonthCosts: number, byType: Record<string, number>) => ({
  currentMonthCosts, lastMonthCosts: 0, forecastedMonthEndCosts: currentMonthCosts, forecastApproximate: false,
  currentMonthCostsByType: byType, topResourcePrices: [],
})

async function openDashboard(page: Page, cost: object | undefined, summary: object | undefined) {
  await page.addInitScript(([key, user]) => { sessionStorage.setItem(key, user) }, [
    `oidc.user:${ISSUER}:proxcloud-ui`,
    JSON.stringify({ access_token: "at", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600, profile: { sub: "u-1", email: "pat@example.com" } }),
  ])
  await page.route(`${ISSUER}/**`, (route) => route.fulfill({ status: 404, headers: CORS }))
  await page.route(`${API}/**`, async (route) => {
    const request = route.request(), path = request.url().slice(API.length)
    const ok = (data: unknown) => route.fulfill({ headers: CORS, json: { data } })
    if (request.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    if (path === "/user") return ok({ id: "u-1", sub: "u-1", email: "pat@example.com" })
    if (path === "/project") return ok([{ id: "p1", name: "p1", status: "ENABLED", services: [] }])
    if (path === "/project/p1") return ok({ id: "p1", name: "p1", status: "ENABLED", services: [] })
    if (path === "/project/p1/cost-info" && cost) return ok(cost)
    if (path === "/project/p1/billing" && summary) return ok(summary)
    return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })
  await page.goto("/p/p1/dashboard")
}

const card = (page: Page, label: string) =>
  page.locator('[data-slot="card"]').filter({ has: page.getByText(label, { exact: true }) })

async function expectCards(page: Page, amounts: Record<string, string>) {
  for (const [label, amount] of Object.entries(amounts)) {
    const stat = card(page, label)
    const shown = amount === "—" ? stat.getByText("—", { exact: true }) : stat.getByRole("img", { name: amount, exact: true })
    await expect(shown, label).toBeVisible({ timeout: 15_000 })
  }
}

// The cards take their figures from the cost overview: a zero in the billing summary must not stand in for one it leaves out.
const zeroSummary = { id: "bp", currency: "USD", balance: 0, accountCredit: 0, promotionalCredit: 0 }

test("costs the API leaves out are dashes, not zeros", async ({ page }) => {
  await openDashboard(page, { currency: "USD" }, zeroSummary)
  await expectCards(page, { Balance: "—", "This month": "—", Outstanding: "—", "Amount due": "—" })
  await expect(card(page, "Balance").getByText("Account credit — · Promo —", { exact: true })).toBeVisible()
  await expect(card(page, "Cost by service").getByText("Costs are not available.")).toBeVisible()
  await expect(card(page, "Top resources").getByText("Costs are not available.")).toBeVisible()
  await expect(page.getByText("Running totals and forecasts are before")).toHaveCount(0)
})

test("a balance that was not read is a dash beside the credits that were", async ({ page }) => {
  await openDashboard(page, { currency: "USD", accountCredit: 12.5, promotionalCredits: 0 }, zeroSummary)
  await expectCards(page, { Balance: "—", "This month": "—", Outstanding: "—", "Amount due": "—" })
  await expect(card(page, "Balance").getByText("Account credit $12.50 · Promo $0.00", { exact: true })).toBeVisible()
})

test("every amount is a dash if the cost request fails", async ({ page }) => {
  await openDashboard(page, undefined, zeroSummary)
  await expectCards(page, { Balance: "—", "This month": "—", Outstanding: "—", "Amount due": "—" })
})

test("figures that are zero are zeros", async ({ page }) => {
  const zero = costs(0, {})
  await openDashboard(page, { ...zero, projects: { p1: zero }, currency: "USD", balance: 0, dueAmount: 0, payableAmount: 0, payableCurrency: "USD" },
    { id: "bp", currency: "USD", balance: 0 })
  await expectCards(page, { Balance: "$0.00", "This month": "$0.00", Outstanding: "$0.00", "Amount due": "$0.00" })
  await expect(page.getByText("No usage recorded yet this month.")).toBeVisible()
  await expect(page.getByText("Nothing billed yet.")).toBeVisible()
})

test("the amount due has its tax beside the outstanding net", async ({ page }) => {
  const month = costs(42.5, { Compute: 42.5 })
  await openDashboard(page, { ...month, projects: { p1: month }, currency: "USD", balance: -554.5, dueAmount: 554.5, payableAmount: 563.2, payableCurrency: "USD" },
    { id: "bp", currency: "USD", balance: -554.5 })
  await expectCards(page, { Balance: "-$554.50", "This month": "$42.50", Outstanding: "$554.50", "Amount due": "$563.20" })
  await expect(card(page, "Amount due").getByText("Billing profile · issued bills, with tax", { exact: true })).toBeVisible()
  await expect(card(page, "Outstanding").getByText("Billing profile · open and issued bills, before tax", { exact: true })).toBeVisible()
})

test("a profile invoiced in another currency: net amounts in the base currency, and why nothing is payable", async ({ page }) => {
  const month = costs(42.5, { Compute: 42.5 })
  const summary = { id: "bp", currency: "JPY", balance: -50 }
  const cost = { ...month, projects: { p1: month }, currency: "USD", balance: -50, dueAmount: 50, payableCurrency: "JPY" }
  await openDashboard(page, cost, summary)
  await expectCards(page, { Balance: "-$50.00", "This month": "$42.50", Outstanding: "$50.00", "Amount due": "—" })
  await expect(card(page, "Amount due").getByText("No exchange rate from USD to JPY", { exact: true })).toBeVisible()

  await page.unrouteAll()
  await openDashboard(page, { ...cost, payableAmount: 2713 }, summary)
  await expectCards(page, { Outstanding: "$50.00", "Amount due": "¥2,713" })
})
