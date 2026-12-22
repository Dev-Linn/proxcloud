import { expect, test } from "@playwright/test"

// The portal's version in the operator's sidebar, and the switch that hides it from customers, on the production build.
// The session and the API are answered here, at the addresses src/lib/config.ts defaults to.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = {
  "access-control-allow-origin": "*",
  "access-control-allow-headers": "authorization, content-type",
  "access-control-allow-methods": "GET, PUT, OPTIONS",
}

test("the operator sees the version and can hide it from customers", async ({ page }) => {
  await page.addInitScript((issuer) => {
    const user = { access_token: "at", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600,
      profile: { iss: issuer, sub: "op-1", email: "pat@example.com" } }
    sessionStorage.setItem(`oidc.user:${issuer}:proxcloud-admin`, JSON.stringify(user))
  }, ISSUER)
  // A configuration stored before the switch existed: on.
  let config: Record<string, unknown> = { id: "cfg", defaultConfiguration: true, branding: { name: "Acme", emailLogo: "/mail.png" } }
  await page.route(`${API}/**`, (route) => {
    const req = route.request()
    if (req.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    const path = new URL(req.url()).pathname.replace("/api/v1", "")
    if (req.method() === "PUT" && path === "/admin/platform-configuration/cfg") config = { ...req.postDataJSON(), id: "cfg" }
    const answers: Record<string, unknown> = {
      "/admin/me": { sub: "op-1", role: "SUPER_ADMIN", permissions: ["admin:*"], version: "1.2.3" },
      "/admin/platform-configuration/current": config,
      "/admin/platform-configuration/cfg": config,
    }
    if (path in answers) return route.fulfill({ headers: CORS, json: { data: answers[path] } })
    return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })

  await page.goto("/system/configuration")
  await expect(page.getByText("ProxCloud version v1.2.3")).toBeVisible()
  await expect(page.getByRole("link", { name: "Release notes" })).toHaveAttribute(
    "href", "https://github.com/mutex-solutions/proxcloud/releases/tag/v1.2.3")

  const shown = page.getByRole("switch", { name: "Show the version to customers" })
  await expect(shown).toBeChecked()
  await shown.click()
  await page.getByRole("button", { name: /^Save/ }).first().click()
  await expect(page.getByText("Platform configuration saved")).toBeVisible()
  expect(config.branding).toMatchObject({ name: "Acme", emailLogo: "/mail.png", showVersion: false })
  await expect(shown).not.toBeChecked()
  await expect(page.getByText("ProxCloud version v1.2.3")).toBeVisible()
})
