import { expect, test, type BrowserContext, type Page } from "@playwright/test"

// A page of the console opened in a new tab (Ctrl/Cmd-click, a bookmark, a pasted link) against a real
// Keycloak. Two pages of one browser context share Keycloak's session cookie and not sessionStorage,
// where the console keeps its own session: that is a new tab. The API is answered here, at the network.

const issuer = "http://localhost:8091/realms/clients"
const failedText = "The sign-in did not finish"

// refuse: the API answers 401 and Keycloak refuses the refresh token, as for a session revoked there.
async function serveConsole(context: BrowserContext, baseURL: string, api = { refuse: false }) {
  const settings = { apiUrl: `${baseURL}/api/v1`, authIssuer: issuer, authClientId: "proxcloud-admin" }
  await context.route(`${baseURL}/config.js`, (route) =>
    route.fulfill({ contentType: "application/javascript", body: `window.__PROXCLOUD__ = ${JSON.stringify(settings)}` }),
  )
  await context.route(`${baseURL}/api/v1/**`, (route) => {
    if (api.refuse) return route.fulfill({ status: 401, json: { errors: { code: 401, message: "refused" } } })
    const path = new URL(route.request().url()).pathname.replace(/^\/api\/v1/, "")
    if (path === "/admin/me") {
      return route.fulfill({ json: { data: { email: "pat@example.com", role: "SUPER_ADMIN", permissions: ["admin:*"] } } })
    }
    if (["/admin/hmac-keys", "/admin/admin-roles", "/admin/admin-permissions/available-permissions"].includes(path)) {
      return route.fulfill({ json: { data: [] } })
    }
    return route.fulfill({ status: 404, json: { errors: { code: 404, message: "not answered by this test" } } })
  })
  await context.route(`${issuer}/protocol/openid-connect/token`, (route) => {
    if (!api.refuse || !route.request().postData()?.includes("grant_type=refresh_token")) return route.continue()
    return route.fulfill({
      status: 400,
      headers: { "Access-Control-Allow-Origin": baseURL },
      json: { error: "invalid_grant", error_description: "Session not active" },
    })
  })
}

// Keycloak answers every authorization request of the context with this error, as it would to prompt=none.
async function answerSignIns(context: BrowserContext, error: string) {
  await context.route(`${issuer}/protocol/openid-connect/auth?**`, (route) => {
    const asked = new URL(route.request().url()).searchParams
    const back = new URL(asked.get("redirect_uri")!)
    back.search = new URLSearchParams({ error, state: asked.get("state")! }).toString()
    return route.fulfill({ status: 302, headers: { location: back.toString() } })
  })
}

async function enterPassword(page: Page) {
  await page.fill("#username", "pat@example.com")
  await page.fill("#password", "pat-password")
  await page.click("#kc-login")
}

async function signIn(context: BrowserContext) {
  const page = await context.newPage()
  await page.goto("/")
  await page.getByRole("button", { name: "Sign in" }).click()
  await enterPassword(page)
  await expect(page).toHaveURL(/\/dashboard$/)
  return page
}

// Every authorization request the context sends to Keycloak.
function countSignIns(context: BrowserContext) {
  const seen = { count: 0 }
  context.on("request", (r) => {
    if (r.url().startsWith(`${issuer}/protocol/openid-connect/auth`)) seen.count++
  })
  return seen
}

test("a new tab on a page of the console signs in by itself and shows that page", async ({ context, baseURL }) => {
  await serveConsole(context, baseURL!)
  await signIn(context)

  const second = await context.newPage()
  await second.goto("/system/hmac-keys?from=new-tab#keys")
  await expect(second.getByRole("heading", { name: "API keys" }), "the asked page, signed in, with no click").toBeVisible({
    timeout: 10_000,
  })
  await expect(second).toHaveURL(`${baseURL}/system/hmac-keys?from=new-tab#keys`)
  await expect(second.getByRole("button", { name: "Sign in" })).toHaveCount(0)
})

test("two tabs opened at once both sign in by themselves", async ({ context, baseURL }) => {
  await serveConsole(context, baseURL!)
  await signIn(context)
  const [keys, roles] = await Promise.all([context.newPage(), context.newPage()])
  await Promise.all([keys.goto("/system/hmac-keys"), roles.goto("/system/roles")])
  await expect(keys.getByRole("heading", { name: "API keys" })).toBeVisible({ timeout: 10_000 })
  await expect(roles.getByRole("heading", { name: "Admin roles" })).toBeVisible({ timeout: 10_000 })
})

test("a sign-in started on a page of the console ends on that page", async ({ context, baseURL }) => {
  await serveConsole(context, baseURL!)
  const page = await context.newPage()
  await page.goto("/system/roles?from=bookmark#grants")
  await page.getByRole("button", { name: "Sign in" }).click()
  await enterPassword(page)
  await expect(page).toHaveURL(`${baseURL}/system/roles?from=bookmark#grants`)
  await expect(page.getByRole("heading", { name: "Admin roles" })).toBeVisible()
})

test("without a Keycloak session a page of the console shows the login page, once", async ({ context, baseURL }) => {
  await serveConsole(context, baseURL!)
  const signIns = countSignIns(context)
  const page = await context.newPage()
  await page.goto("/system/hmac-keys?from=bookmark#keys")
  await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible()
  // A loop would show as more authorization requests or the page leaving the console: give it time to.
  await page.waitForTimeout(3_000)
  await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible()
  await expect(page).toHaveURL(`${baseURL}/system/hmac-keys?from=bookmark#keys`)
  await expect(page.getByText(failedText)).toHaveCount(0)
  expect(signIns.count).toBe(1)

  await page.reload()
  await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible()
  await page.waitForTimeout(1_000)
  expect(signIns.count).toBe(1)
})

for (const error of ["login_required", "interaction_required", "consent_required", "account_selection_required"]) {
  test(`${error} shows the login page on the asked page, without an error`, async ({ context, baseURL }) => {
    await serveConsole(context, baseURL!)
    await answerSignIns(context, error)
    const page = await context.newPage()
    await page.goto("/system/roles?from=bookmark#grants")
    await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible()
    await expect(page).toHaveURL(`${baseURL}/system/roles?from=bookmark#grants`)
    await expect(page.getByText(failedText)).toHaveCount(0)
  })
}

test("another sign-in error is shown on the login page of the asked page", async ({ context, baseURL }) => {
  await serveConsole(context, baseURL!)
  await answerSignIns(context, "temporarily_unavailable")
  const page = await context.newPage()
  await page.goto("/system/roles?from=bookmark#grants")
  await expect(page.getByText(failedText)).toBeVisible()
  await expect(page).toHaveURL(`${baseURL}/system/roles?from=bookmark#grants`)
  await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible()
})

test("after Sign out the tab shows the login page and stays there", async ({ context, baseURL }) => {
  await serveConsole(context, baseURL!)
  const page = await signIn(context)
  const signIns = countSignIns(context)
  await page.getByRole("button", { name: /pat@example\.com/ }).click()
  await page.getByRole("menuitem", { name: "Sign out" }).click()
  await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible()
  await page.waitForTimeout(2_000)
  await expect(page.getByRole("button", { name: "Sign in" })).toBeVisible()
  expect(signIns.count).toBe(0)
})

test("a session the API refuses ends on the login page, with no new sign-in", async ({ context, baseURL }) => {
  const api = { refuse: false }
  await serveConsole(context, baseURL!, api)
  await signIn(context)
  const second = await context.newPage()
  await second.goto("/system/hmac-keys")
  await expect(second.getByRole("heading", { name: "API keys" })).toBeVisible({ timeout: 10_000 })

  const signIns = countSignIns(context)
  api.refuse = true
  await second.reload()
  await expect(second.getByRole("button", { name: "Sign in" })).toBeVisible()
  await second.waitForTimeout(2_000)
  await expect(second.getByRole("button", { name: "Sign in" })).toBeVisible()
  expect(signIns.count).toBe(0)
})

test("the docs open without a sign-in", async ({ context, baseURL }) => {
  await serveConsole(context, baseURL!)
  const signIns = countSignIns(context)
  const page = await context.newPage()
  for (const path of ["/docs", "/docs/platform-admin/overview"]) {
    await page.goto(path)
    await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible()
    await page.waitForTimeout(1_000)
    await expect(page).toHaveURL(`${baseURL}${path}`)
  }
  expect(signIns.count).toBe(0)
})

test("a session ended by Sign out in another tab is not shown as a failed sign-in", async ({ context, baseURL }) => {
  await serveConsole(context, baseURL!)
  const first = await signIn(context)
  const second = await context.newPage()
  await second.clock.install()
  await second.goto("/system/hmac-keys")
  await expect(second.getByRole("heading", { name: "API keys" })).toBeVisible({ timeout: 10_000 })

  await first.getByRole("button", { name: /pat@example\.com/ }).click()
  await first.getByRole("menuitem", { name: "Sign out" }).click()
  await expect(first.getByRole("button", { name: "Sign in" })).toBeVisible()

  // The automatic renewal, shortly before the access token (5 minutes) expires: Keycloak refuses it.
  await second.clock.fastForward("04:50")
  await expect(second.getByRole("button", { name: "Sign in" })).toBeVisible({ timeout: 10_000 })
  await expect(second.getByText(failedText)).toHaveCount(0)
})

test("back from a tab that signed in by itself does not return to the page before the redirect", async ({ context, baseURL }) => {
  await serveConsole(context, baseURL!)
  await signIn(context)
  const second = await context.newPage()
  await second.goto("/docs")
  await second.goto("/system/hmac-keys")
  await expect(second.getByRole("heading", { name: "API keys" })).toBeVisible({ timeout: 10_000 })
  await second.goBack()
  await expect(second).toHaveURL(`${baseURL}/docs`)
})
