import { expect, test, type Page } from "@playwright/test"

// The daily update check in the operator console (docs/update-check.md), on the production build: the notice with the
// exact request, the switch, and the line for a newer version. The session and the API are answered here, at the
// addresses src/lib/config.ts defaults to.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = {
  "access-control-allow-origin": "*",
  "access-control-allow-headers": "authorization, content-type",
  "access-control-allow-methods": "GET, PUT, OPTIONS",
}
const ON = {
  state: "on",
  endpoint: "https://updates.mutex.solutions/v1/proxcloud/check?method=helm",
  headers: { "X-Client-Session": "3f2b8c1e-9d47-4a6b-8e21-5c0d7f9a1b34", "X-Client-Version": "0.17.0" },
  lastAt: "2026-12-23T09:04:00Z",
  lastResult: "ok",
  nextAt: "2026-12-24T09:12:00Z",
  noticeDismissed: false,
}

// Opens the platform page as an operator. The stub keeps what is PUT, like the API; the bodies are returned.
async function open(page: Page, start: Record<string, unknown>, permissions = ["admin:*"]) {
  await page.addInitScript((issuer) => {
    const user = { access_token: "at", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600,
      profile: { iss: issuer, sub: "op-1", email: "pat@example.com" } }
    sessionStorage.setItem(`oidc.user:${issuer}:proxcloud-admin`, JSON.stringify(user))
  }, ISSUER)
  const puts: unknown[] = []
  let check = start
  await page.route(`${API}/**`, (route) => {
    const req = route.request()
    if (req.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    const path = new URL(req.url()).pathname.replace("/api/v1", "")
    if (path === "/admin/update-check") {
      if (req.method() === "PUT") {
        const body = req.postDataJSON() as { enabled?: boolean }
        puts.push(body)
        const { enabled, ...rest } = body
        check = { ...check, ...rest, ...(enabled === undefined ? {} : { state: enabled ? "on" : "off" }) }
      }
      return route.fulfill({ headers: CORS, json: { data: check } })
    }
    if (path === "/admin/me") return route.fulfill({ headers: CORS, json: { data: { sub: "op-1", role: "SUPER_ADMIN", permissions, version: "0.17.0" } } })
    if (/\/(service|currencies)$/.test(path)) return route.fulfill({ headers: CORS, json: { data: [] } })
    return route.fulfill({ headers: CORS, json: { data: {} } })
  })
  await page.goto("/system/configuration")
  return puts
}

const notice = (page: Page) => page.getByRole("region", { name: "Update check" })
const toggle = (page: Page) => page.getByRole("switch", { name: "Ask for the newest version once a day" })

test("the notice shows the exact request, and Turn off stops it", async ({ page }) => {
  const puts = await open(page, ON)
  await expect(notice(page)).toContainText("updates.mutex.solutions")
  await expect(notice(page)).toContainText(/Last check: .*2026.*, answered\. The next check is due on /)
  await expect(notice(page)).toContainText("no domain, address, account or resource name")
  await expect(notice(page)).toContainText("under a pseudonymous id, a hash of the random one, and sends a copy to PostHog")
  await notice(page).getByText("Show the exact request").click()
  await expect(notice(page).locator("pre")).toHaveText(
    "GET https://updates.mutex.solutions/v1/proxcloud/check?method=helm\nX-Client-Session: 3f2b8c1e-9d47-4a6b-8e21-5c0d7f9a1b34\nX-Client-Version: 0.17.0")
  await expect(toggle(page)).toBeChecked()
  await notice(page).getByRole("button", { name: "Turn off" }).click()
  await expect(notice(page)).toHaveCount(0)
  await expect(toggle(page)).not.toBeChecked()
  expect(puts).toEqual([{ enabled: false, noticeDismissed: true }])
})

// lastAt is the hour of the attempt: whether a request got through is in the result, which is missing until there is one.
test("the notice does not claim a request that may not have left", async ({ page }) => {
  await open(page, { ...ON, lastResult: "unreachable" })
  await expect(notice(page)).toContainText(/Last check: .*2026.*, not reached\. The next check is due on /)
  await notice(page).getByText("Show the exact request").click()
  await expect(notice(page)).toContainText("This is the request as it would leave now.")
})

test("the notice while the first check is under way", async ({ page }) => {
  await open(page, { ...ON, lastResult: undefined })
  await expect(notice(page)).toContainText(/Last check: .*2026.*, no result\. The next check is due on /)
})

// A site that updated from v0.17.1 in its first day.
test("the notice before the first check", async ({ page }) => {
  await open(page, { ...ON, lastAt: undefined, lastResult: undefined })
  await expect(notice(page)).toContainText("The first check is due on ")
  await expect(notice(page)).not.toContainText("Last check")
})

test("Keep on closes the notice and leaves the check on", async ({ page }) => {
  const puts = await open(page, ON)
  await notice(page).getByRole("button", { name: "Keep on" }).click()
  await expect(notice(page)).toHaveCount(0)
  await expect(toggle(page)).toBeChecked()
  await toggle(page).click()
  await expect(toggle(page)).not.toBeChecked()
  expect(puts).toEqual([{ noticeDismissed: true }, { enabled: false }])
})

test("a newer version is one link to its release, next to the installed version", async ({ page }) => {
  await open(page, { ...ON, noticeDismissed: true, newerVersion: "0.17.1",
    newerUrl: "https://github.com/mutex-solutions/proxcloud/releases/tag/v0.17.1" })
  const link = page.getByRole("link", { name: /Version 0\.17\.1 is available/ })
  await expect(link).toHaveAttribute("href", "https://github.com/mutex-solutions/proxcloud/releases/tag/v0.17.1")
  await expect(link).toHaveAttribute("rel", "noopener noreferrer")
  await expect(page.getByText("ProxCloud version v0.17.0")).toBeVisible()
  await expect(notice(page)).toHaveCount(0)
})

test("a check the deployment turned off cannot be switched here", async ({ page }) => {
  await open(page, { state: "env_off", endpoint: ON.endpoint, noticeDismissed: false })
  await expect(toggle(page)).toBeDisabled()
  await expect(toggle(page)).not.toBeChecked()
  await expect(page.getByText("Turned off by the deployment")).toBeVisible()
  await expect(notice(page)).toHaveCount(0)
})

test("an operator who may only read gets the notice without buttons", async ({ page }) => {
  await open(page, ON, ["admin:platform_config:read"])
  await expect(notice(page)).toBeVisible()
  await expect(notice(page).getByRole("button")).toHaveCount(0)
  await expect(toggle(page)).toBeDisabled()
})
