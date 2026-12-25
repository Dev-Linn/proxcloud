import { expect, test, type Page } from "@playwright/test"

// Forms and dialogs whose state follows a read or a prop (lib/use-on-change.ts), on the production build. The session
// and the API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }

async function open(page: Page, to: string) {
  const inits: string[] = []
  await page.addInitScript(([key, user]) => {
    sessionStorage.setItem(key, user)
    sessionStorage.setItem("proxcloud.userInit", "u-1:") // this sign-in was initialized before
  }, [
    `oidc.user:${ISSUER}:proxcloud-ui`,
    JSON.stringify({ access_token: "at", id_token: "it", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600, profile: { sub: "u-1", email: "pat@example.com" } }),
  ])
  await page.route(`${ISSUER}/**`, (route) => route.fulfill({ status: 404, headers: CORS }))
  await page.route(`${API}/**`, async (route) => {
    const request = route.request(), path = request.url().slice(API.length)
    const ok = (data: unknown) => route.fulfill({ headers: CORS, json: { data } })
    if (request.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    if (path === "/user") inits.push(request.method())
    if (path === "/project") return ok([{ id: "p1", name: "p1", status: "ENABLED", services: [], organizationId: "o1" }])
    if (path === "/project/p1") return ok({ id: "p1", name: "p1", status: "ENABLED", services: [], organizationId: "o1" })
    if (path === "/organizations") return ok([{ id: "o1", name: "Acme", description: "The first one" }])
    if (path === "/search/p1") return ok([{ type: "SERVER", data: { id: "s1", name: "web-1" } }])
    return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })
  await page.goto(to)
  return inits
}

test("the organization's form is filled from the read and keeps what is typed", async ({ page }) => {
  const inits = await open(page, "/p/p1/org/settings")
  const name = page.getByLabel("Name", { exact: true })
  await expect(name).toHaveValue("Acme", { timeout: 15_000 })
  await expect(page.getByLabel("Description")).toHaveValue("The first one")
  await name.fill("Acme 2")
  await page.getByLabel("Description").fill("")
  await expect(name).toHaveValue("Acme 2")
  // A sign-in that was initialized before opens the page without another POST /user.
  expect(inits).toEqual([])
})

test("the search opens empty each time", async ({ page }) => {
  await open(page, "/p/p1/org/settings")
  await expect(page.getByRole("heading", { name: "Organization settings" })).toBeVisible({ timeout: 15_000 })
  const search = page.getByPlaceholder("Search servers, networks, volumes, bills…")
  await page.keyboard.press("Control+k")
  await search.fill("nothing has this name")
  await expect(page.getByText("No matches.")).toBeVisible()
  await page.keyboard.press("Escape")
  await expect(search).toHaveCount(0)
  await page.keyboard.press("Control+k")
  await expect(search).toHaveValue("")
  await expect(page.getByText("web-1")).toBeVisible()
})
