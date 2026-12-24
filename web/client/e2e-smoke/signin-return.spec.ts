import { expect, test, type Page } from "@playwright/test"

// The sign-in callback on the production build. The identity provider and the API are the defaults of
// src/lib/config.ts, answered here: the provider sends the browser back with a code, the token endpoint
// answers with an unsigned id token (the client does not check signatures, the API does).
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = {
  "access-control-allow-origin": "*",
  "access-control-allow-headers": "authorization, content-type",
  "access-control-allow-methods": "GET, POST, OPTIONS",
}

const b64 = (o: object) => Buffer.from(JSON.stringify(o)).toString("base64url")
const now = Math.floor(Date.now() / 1000)
const idToken = [
  b64({ alg: "none", typ: "JWT" }),
  b64({ iss: ISSUER, aud: "proxcloud-ui", sub: "u-1", email: "pat@example.com", iat: now, exp: now + 3600 }),
  "",
].join(".")

async function fakeProviderAndApi(page: Page) {
  await page.route(`${ISSUER}/**`, async (route) => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith("/.well-known/openid-configuration")) {
      return route.fulfill({
        headers: CORS,
        json: {
          issuer: ISSUER,
          authorization_endpoint: `${ISSUER}/protocol/openid-connect/auth`,
          token_endpoint: `${ISSUER}/protocol/openid-connect/token`,
          end_session_endpoint: `${ISSUER}/protocol/openid-connect/logout`,
          jwks_uri: `${ISSUER}/protocol/openid-connect/certs`,
        },
      })
    }
    if (url.pathname.endsWith("/auth")) {
      const back = new URL(url.searchParams.get("redirect_uri")!)
      back.searchParams.set("code", "good-code")
      back.searchParams.set("state", url.searchParams.get("state")!)
      return route.fulfill({ status: 302, headers: { location: back.toString() } })
    }
    if (url.pathname.endsWith("/token")) {
      if (route.request().method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
      return route.fulfill({
        headers: CORS,
        json: { access_token: "at", id_token: idToken, token_type: "Bearer", expires_in: 3600, scope: "openid profile email" },
      })
    }
    return route.fulfill({ status: 404, headers: CORS })
  })
  await page.route(`${API}/**`, async (route) => {
    if (route.request().method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    const path = new URL(route.request().url()).pathname
    if (path.endsWith("/auth/providers")) return route.fulfill({ headers: CORS, json: { data: [{ alias: "google", name: "Google", kind: "google" }] } })
    if (path.endsWith("/user")) return route.fulfill({ headers: CORS, json: { data: {} } })
    return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })
}

// The sign-in has finished when the console posts the user init of the new session. The address and the absent
// button do not say so: both already hold while the browser is still on its way to the provider and back.
const signedIn = (page: Page) =>
  page.waitForResponse((r) => r.url() === `${API}/user` && r.request().method() === "POST")

test("a sign-in from an invitation link comes back to the link", async ({ page }) => {
  await fakeProviderAndApi(page)
  await page.goto("/join-organization?invite-token=tok-org")
  const done = signedIn(page)
  await page.getByRole("button", { name: "Continue with Google" }).click()
  await done
  await expect(page).toHaveURL("/join-organization?invite-token=tok-org")
  await expect(page.getByRole("button", { name: "Continue with Google" })).toHaveCount(0)
})

test("a failed callback does not become the page to come back to", async ({ page }) => {
  await fakeProviderAndApi(page)
  await page.goto("/?error=access_denied&state=used-state")
  await expect(page.getByRole("alert")).toContainText("The sign-in did not finish.")
  const done = signedIn(page)
  await page.getByRole("button", { name: "Continue with Google" }).click()
  await done
  await expect(page).toHaveURL("/")
  await expect(page.getByRole("button", { name: "Continue with Google" })).toHaveCount(0)
  // A reload keeps the session: no callback runs again.
  await page.reload()
  await expect(page).toHaveURL("/")
  await expect(page.getByRole("button", { name: "Continue with Google" })).toHaveCount(0)
})

for (const { version, link } of [{ version: "1.2.3", link: true }, { version: "1.2.4-dev+abc1234", link: false }, { version: undefined, link: false }]) {
  test(`the sidebar shows the version /init sends: ${version ?? "none"}`, async ({ page }) => {
    await fakeProviderAndApi(page)
    await page.route(`${API}/project`, (route) => route.fulfill({ headers: CORS, json: { data: [{ id: "p1", name: "prod" }] } }))
    await page.route(`${API}/init/p1`, (route) => route.fulfill({ headers: CORS, json: { data: { id: "p1", menu: { items: {} }, features: {}, version } } }))
    const init = page.waitForResponse((r) => r.url() === `${API}/init/p1` && r.request().method() === "GET")
    await page.goto("/p/p1/dashboard") // the provider has a session: no button to press
    await init
    await expect(page.getByRole("link", { name: "Dashboard" })).toBeVisible()
    const text = page.getByText(version ? `ProxCloud version v${version}` : "ProxCloud version")
    const notes = page.getByRole("link", { name: "Release notes" })
    await expect(text).toHaveCount(version ? 1 : 0)
    await expect(notes).toHaveCount(link ? 1 : 0)
    if (link) {
      await expect(notes).toHaveAttribute("href", `https://github.com/mutex-solutions/proxcloud/releases/tag/v${version}`)
      await expect(notes).toHaveAttribute("rel", /noopener/)
      await expect(notes).toHaveAttribute("target", "_blank")
    }
    if (version) {
      // The collapsed rail and the phone's sheet show it too.
      await page.getByRole("button", { name: "Toggle Sidebar" }).first().click()
      await expect(text).toBeInViewport({ ratio: 1 })
      await page.setViewportSize({ width: 390, height: 844 })
      await page.getByRole("button", { name: "Toggle Sidebar" }).first().click()
      await expect(text).toBeInViewport({ ratio: 1 })
    }
  })
}

test("when the sign-in rules cannot be checked, Try again opens the console once they can", async ({ page }) => {
  let refuse = true
  await fakeProviderAndApi(page)
  await page.addInitScript(([key, user]) => { sessionStorage.setItem(key, user) }, [
    `oidc.user:${ISSUER}:proxcloud-ui`,
    JSON.stringify({ access_token: "at", id_token: idToken, token_type: "Bearer", scope: "openid", expires_at: now + 3600, profile: { sub: "u-1", email: "pat@example.com" } }),
  ])
  await page.route(`${API}/**`, (route) => refuse && route.request().method() !== "OPTIONS"
    ? route.fulfill({ status: 403, headers: CORS, json: { errors: { code: 403, message: "sso_unavailable" } } }) : route.fallback())
  await page.goto("/")
  const notice = page.getByRole("alert").filter({ hasText: "The sign-in rules could not be checked just now." })
  await expect(notice.getByRole("button", { name: "Sign out" })).toBeVisible()
  refuse = false
  const init = signedIn(page) // the user init that was refused is made again
  await notice.getByRole("button", { name: "Try again" }).click()
  await init
  await expect(notice).toHaveCount(0)
})
