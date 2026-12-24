import { expect, test, type Page } from "@playwright/test"

// Billing -> Funds of a profile that is not active yet, on the production build. The session and the API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }

async function openFunds(page: Page, summary: { status: string; hasBillingDetails: boolean; [k: string]: unknown }) {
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
    if (path === "/project") return ok([{ id: "p1", name: "p1", status: "DISABLED", services: [] }])
    if (path === "/project/p1") return ok({ id: "p1", name: "p1", status: "DISABLED", services: [] })
    if (path === "/project/p1/billing") return ok({ id: "bp", currency: "USD", balance: 0, accountCredit: 0, promotionalCredit: 0, ...summary })
    if (path === "/payment/bp/gateway" || path === "/card/bp") return ok([])
    return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })
  await page.goto("/p/p1/billing/funds")
}

const amount = (page: Page) => page.getByLabel("Amount", { exact: false })

test("a new profile fills in its billing details before it can deposit", async ({ page }) => {
  await openFunds(page, { status: "NEW", hasBillingDetails: false })
  await expect(page.getByText("Fill in your billing address to activate this billing profile")).toBeVisible({ timeout: 15_000 })
  await expect(amount(page)).toHaveCount(0)
})

test("a new profile with its details saved can deposit and correct them", async ({ page }) => {
  await openFunds(page, {
    status: "NEW", hasBillingDetails: true, firstName: "Pat", lastName: "Lee", phone: "+14155552671", address: "1 Main St",
    city: "Austin", zipCode: "78701", country: "US", county: "Travis", company: true, companyName: "Example Ltd", vatCode: "X1",
  })
  await expect(page.getByText("your billing profile is not active yet")).toBeVisible({ timeout: 15_000 })
  await expect(amount(page)).toBeVisible()
  // The form starts with what is saved, and the company, which it does not show, is not lost.
  await page.getByLabel("Street address").fill("2 Main St")
  const put = page.waitForRequest((r) => r.method() === "PUT" && r.url() === `${API}/billing-profile/bp`)
  await page.getByRole("button", { name: "Save billing details" }).click()
  expect((await put).postDataJSON()).toEqual({
    firstName: "Pat", lastName: "Lee", phone: "+14155552671", address: "2 Main St", city: "Austin", zipCode: "78701",
    country: "US", county: "Travis", company: true, companyName: "Example Ltd", vatCode: "X1",
  })
})
