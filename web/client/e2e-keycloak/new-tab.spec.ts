import { expect, test, type BrowserContext, type Page } from "@playwright/test"

// A page of the console opened in a new tab (Ctrl/Cmd-click, a bookmark, a pasted link) against this
// Keycloak. Two pages of one browser context share Keycloak's session cookie and not sessionStorage,
// where the console keeps its own session: that is a new tab. The API is answered here, at the network.
// The same cases as web/admin/e2e-keycloak/new-tab.spec.ts, for the code mirrored there, and the invitation links.

const consoleURL = "http://localhost:5283"
const issuer = "http://localhost:8091/realms/clients"
const failedText = "The sign-in did not finish"

// refuse: the API answers 401 and Keycloak refuses the refresh token, as for a session revoked there.
async function serveConsole(context: BrowserContext, api = { refuse: false }) {
  const settings = { apiUrl: `${consoleURL}/api/v1`, authIssuer: issuer, authClientId: "proxcloud-ui" }
  await context.route(`${consoleURL}/config.js`, (route) =>
    route.fulfill({ contentType: "application/javascript", body: `window.__PROXCLOUD__ = ${JSON.stringify(settings)}` }),
  )
  await context.route(`${consoleURL}/api/v1/**`, (route) => {
    if (api.refuse) return route.fulfill({ status: 401, json: { errors: { code: 401, message: "refused" } } })
    const path = new URL(route.request().url()).pathname.replace(/^\/api\/v1/, "")
    if (path === "/user") return route.fulfill({ json: { data: {} } })
    return route.fulfill({ status: 404, json: { errors: { code: 404, message: "not answered by this test" } } })
  })
  await context.route(`${issuer}/protocol/openid-connect/token`, (route) => {
    if (!api.refuse || !route.request().postData()?.includes("grant_type=refresh_token")) return route.continue()
    return route.fulfill({
      status: 400,
      headers: { "Access-Control-Allow-Origin": consoleURL },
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
  await page.goto(`${consoleURL}/`)
  await page.getByRole("button", { name: "Sign in with a password" }).click()
  await enterPassword(page)
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible()
  await expect(page).toHaveURL(`${consoleURL}/`)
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

// The project's console (its sidebar), not the login page.
const projectConsole = (page: Page) => page.locator('a[href="/p/p1/dashboard"]').first()
const passwordButton = (page: Page) => page.getByRole("button", { name: "Sign in with a password" })

test("a new tab on a page of the console signs in by itself and shows that page", async ({ context }) => {
  await serveConsole(context)
  await signIn(context)

  const second = await context.newPage()
  await second.goto(`${consoleURL}/p/p1/servers?from=new-tab#list`)
  await expect(projectConsole(second), "the asked page, signed in, with no click").toBeVisible({ timeout: 10_000 })
  await expect(second).toHaveURL(`${consoleURL}/p/p1/servers?from=new-tab#list`)
})

// Project data must be present: a dashboard redirect from HomePage could otherwise go undetected.
async function serveServer(context: BrowserContext) {
  await serveConsole(context)
  const server = { id: "vm1", type: "SERVER", data: { server: { name: "web-01", status: "ACTIVE" } } }
  await context.route(`${consoleURL}/api/v1/project/p1/**`, (route) => {
    const req = route.request()
    const { pathname, searchParams } = new URL(req.url())
    const reply = (data: unknown) => route.fulfill({ json: { data } })
    switch (pathname.replace("/api/v1/project/p1/", "")) {
      case "init": return reply({})
      case "service":
      case "public-networks": return reply([])
      case "resource-types": return reply([{ serviceId: "compute", provider: "proxmox", region: "lab" }])
      case "resource": return reply(searchParams.get("type") === "SERVER" ? [server] : [])
      case "cloud/vm1": return reply(server)
      case "cloud/vm1/action": {
        const { action } = req.postDataJSON()
        if (action === "GET_CONSOLE_STATE") return reply({ result: { status: "running", serialDisplay: true } })
        if (action === "SERIAL_CONSOLE") return reply({ result: { url: "ws://localhost:5283/mock-serial" } })
      }
    }
    return route.fallback()
  })
  await context.routeWebSocket(/mock-serial/, (socket) => { socket.send("OK") })
  await context.route(`${consoleURL}/api/v1/init/p1`, (route) =>
    route.fulfill({ json: { data: { id: "p1", menu: { items: { compute: { enabled: true } } } } } }),
  )
  await context.route(`${consoleURL}/api/v1/project`, (route) =>
    route.fulfill({ json: { data: [{ id: "p1", name: "Test project" }] } }),
  )
  await context.route(`${consoleURL}/api/v1/features`, (route) => route.fulfill({ json: { data: [] } }))
}

const serverConsoleURL = `${consoleURL}/p/p1/servers/vm1/console`

async function expectServerConsole(page: Page) {
  await expect(page.getByRole("tab", { name: "Serial" })).toBeVisible({ timeout: 15_000 })
  await expect(page).toHaveURL(serverConsoleURL)
  await expect(page.getByText("Connected", { exact: true })).toBeVisible()
  await expect(passwordButton(page)).toHaveCount(0)
}

test("Servers > Console opens the selected server in a new tab without another sign-in click", async ({ context }) => {
  await serveServer(context)
  const first = await context.newPage()
  await first.goto(`${consoleURL}/`)
  await passwordButton(first).click()
  await enterPassword(first)
  await expect(first).toHaveURL(`${consoleURL}/p/p1/dashboard`)
  await first.getByRole("link", { name: "Servers", exact: true }).click()
  await first.getByRole("link", { name: "web-01", exact: true }).click()
  await expect(first).toHaveURL(`${consoleURL}/p/p1/servers/vm1`)
  const opened = context.waitForEvent("page")
  await first.getByRole("button", { name: "Console", exact: true }).click()
  await expectServerConsole(await opened)
  await expect(first).toHaveURL(`${consoleURL}/p/p1/servers/vm1`)
})

test("a signed-out server console link returns to the server after interactive sign-in", async ({ context }) => {
  await serveServer(context)
  const page = await context.newPage()
  await page.goto(serverConsoleURL)
  await passwordButton(page).click()
  await enterPassword(page)
  await expectServerConsole(page)
})

for (const suffix of ["?from=bookmark", "#section"]) {
  test(`a root bookmark ${suffix} shows the default project after sign-in`, async ({ context }) => {
    await serveServer(context)
    const page = await context.newPage()
    await page.goto(`${consoleURL}/${suffix}`)
    await passwordButton(page).click()
    await enterPassword(page)
    await expect(page).toHaveURL(`${consoleURL}/p/p1/dashboard`, { timeout: 10_000 })
    await expect(projectConsole(page)).toBeVisible()
  })
}

test("a root bookmark without a project keeps its query and fragment in a new tab", async ({ context }) => {
  await serveConsole(context)
  await signIn(context)
  const page = await context.newPage()
  const bookmark = `${consoleURL}/?from=bookmark#section`
  await page.goto(bookmark)
  await expect(page.getByRole("button", { name: "Sign out" })).toBeVisible({ timeout: 10_000 })
  await expect(page).toHaveURL(bookmark)
})

test("two tabs opened at once both sign in by themselves", async ({ context }) => {
  await serveConsole(context)
  await signIn(context)
  const [servers, volumes] = await Promise.all([context.newPage(), context.newPage()])
  await Promise.all([servers.goto(`${consoleURL}/p/p1/servers`), volumes.goto(`${consoleURL}/p/p2/volumes`)])
  await expect(projectConsole(servers)).toBeVisible({ timeout: 10_000 })
  await expect(volumes.locator('a[href="/p/p2/dashboard"]').first()).toBeVisible({ timeout: 10_000 })
})

test("back from a tab that signed in by itself does not return to the page before the redirect", async ({ context }) => {
  await serveConsole(context)
  await signIn(context)
  const second = await context.newPage()
  await second.goto(`${consoleURL}/docs`)
  await second.goto(`${consoleURL}/p/p1/servers`)
  await expect(projectConsole(second)).toBeVisible({ timeout: 10_000 })
  await second.goBack()
  await expect(second).toHaveURL(`${consoleURL}/docs`)
})

test("a sign-in started on a page of the console ends on that page, hash included", async ({ context }) => {
  await serveConsole(context)
  const page = await context.newPage()
  await page.goto(`${consoleURL}/p/p1/servers?from=bookmark#list`)
  await page.getByRole("button", { name: "Sign in with a password" }).click()
  await enterPassword(page)
  await expect(projectConsole(page)).toBeVisible()
  await expect(page).toHaveURL(`${consoleURL}/p/p1/servers?from=bookmark#list`)
})

test("without a Keycloak session a page of the console shows the login page, once", async ({ context }) => {
  await serveConsole(context)
  const signIns = countSignIns(context)
  const page = await context.newPage()
  await page.goto(`${consoleURL}/p/p1/servers?from=bookmark#list`)
  await expect(page.getByRole("button", { name: "Sign in with a password" })).toBeVisible()
  await page.waitForTimeout(3_000)
  await expect(page).toHaveURL(`${consoleURL}/p/p1/servers?from=bookmark#list`)
  await expect(page.getByText(failedText)).toHaveCount(0)
  expect(signIns.count).toBe(1)

  await page.reload()
  await expect(page.getByRole("button", { name: "Sign in with a password" })).toBeVisible()
  await page.waitForTimeout(1_000)
  expect(signIns.count).toBe(1)
})

for (const error of ["login_required", "interaction_required", "consent_required", "account_selection_required"]) {
  test(`${error} shows the login page on the asked page, without an error`, async ({ context }) => {
    await serveConsole(context)
    await answerSignIns(context, error)
    const page = await context.newPage()
    await page.goto(`${consoleURL}/p/p1/servers?from=bookmark#list`)
    await expect(passwordButton(page)).toBeVisible()
    await expect(page).toHaveURL(`${consoleURL}/p/p1/servers?from=bookmark#list`)
    await expect(page.getByText(failedText)).toHaveCount(0)
  })
}

test("another sign-in error is shown on the login page of the asked page", async ({ context }) => {
  await serveConsole(context)
  await answerSignIns(context, "temporarily_unavailable")
  const page = await context.newPage()
  await page.goto(`${consoleURL}/p/p1/servers?from=bookmark#list`)
  await expect(page.getByText(failedText)).toBeVisible()
  await expect(page).toHaveURL(`${consoleURL}/p/p1/servers?from=bookmark#list`)
  await expect(passwordButton(page)).toBeVisible()
})

test("a session the API refuses ends on the login page, with no new sign-in", async ({ context }) => {
  const api = { refuse: false }
  await serveConsole(context, api)
  await signIn(context)
  const second = await context.newPage()
  await second.goto(`${consoleURL}/p/p1/servers`)
  await expect(projectConsole(second)).toBeVisible({ timeout: 10_000 })

  const signIns = countSignIns(context)
  api.refuse = true
  await second.reload()
  await expect(passwordButton(second)).toBeVisible()
  await second.waitForTimeout(2_000)
  await expect(passwordButton(second)).toBeVisible()
  expect(signIns.count).toBe(0)
})

test("a session ended by Sign out in another tab is not shown as a failed sign-in", async ({ context }) => {
  await serveConsole(context)
  const first = await signIn(context)
  const second = await context.newPage()
  await second.clock.install()
  await second.goto(`${consoleURL}/p/p1/servers`)
  await expect(projectConsole(second)).toBeVisible({ timeout: 10_000 })

  await first.getByRole("button", { name: "Sign out" }).click()
  await expect(passwordButton(first)).toBeVisible()

  // The automatic renewal, shortly before the access token (5 minutes) expires: Keycloak refuses it.
  await second.clock.fastForward("04:10")
  await expect(passwordButton(second)).toBeVisible({ timeout: 10_000 })
  await expect(second.getByText(failedText)).toHaveCount(0)
})

test("the docs and the invitation links never start a sign-in", async ({ context }) => {
  await serveConsole(context)
  await signIn(context)
  const signIns = countSignIns(context)
  const page = await context.newPage()
  for (const path of ["/docs", "/docs/getting-started/overview"]) {
    await page.goto(`${consoleURL}${path}`)
    await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible()
    await page.waitForTimeout(1_000)
    await expect(page).toHaveURL(`${consoleURL}${path}`)
  }
  for (const path of ["/join-project?invite-token=tok", "/join-organization?invite-token=tok", "/join/tok"]) {
    await page.goto(`${consoleURL}${path}`)
    await expect(page.getByText("Sign in with the address the invitation was sent to.")).toBeVisible()
    await page.waitForTimeout(1_000)
    await expect(page).toHaveURL(`${consoleURL}${path}`)
  }
  expect(signIns.count).toBe(0)
})

test("after Sign out the tab shows the login page and stays there", async ({ context }) => {
  await serveConsole(context)
  const page = await signIn(context)
  const signIns = countSignIns(context)
  await page.getByRole("button", { name: "Sign out" }).click()
  await expect(page.getByRole("button", { name: "Sign in with a password" })).toBeVisible()
  await page.waitForTimeout(2_000)
  await expect(page.getByRole("button", { name: "Sign in with a password" })).toBeVisible()
  expect(signIns.count).toBe(0)
})

// An invitation link signs in from its own page, with no sign-in without interaction first: the tab is marked by the
// sign-in itself.
test("after Sign out in a tab signed in from an invitation link, the tab stays on the login page", async ({ context }) => {
  await serveConsole(context)
  const page = await context.newPage()
  await page.goto(`${consoleURL}/join-project?invite-token=tok`)
  await page.getByRole("button", { name: "Sign in with a password" }).click()
  await enterPassword(page)
  await expect(page).toHaveURL(`${consoleURL}/join-project?invite-token=tok`)
  await page.goto(`${consoleURL}/`)
  const signIns = countSignIns(context)
  await page.getByRole("button", { name: "Sign out" }).click()
  await expect(page.getByRole("button", { name: "Sign in with a password" })).toBeVisible()
  await page.waitForTimeout(2_000)
  await expect(page.getByRole("button", { name: "Sign in with a password" })).toBeVisible()
  expect(signIns.count).toBe(0)
})
