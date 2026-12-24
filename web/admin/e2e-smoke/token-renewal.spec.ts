import { expect, test } from "@playwright/test"

// When the console renews its session, on the production build. The operator realm's access tokens live 60 seconds
// (deploy/compose/keycloak-config/master.json). The provider and the API are answered here, at the addresses
// src/lib/config.ts defaults to, and the page's clock is moved by hand.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const LIFETIME = 60
const CORS = {
  "access-control-allow-origin": "*",
  "access-control-allow-headers": "authorization, content-type",
  "access-control-allow-methods": "GET, POST, OPTIONS",
}

test("a 60 second token is renewed once, shortly before it ends", async ({ page }) => {
  const start = Math.floor(Date.now() / 1000) * 1000
  await page.clock.install({ time: start })
  await page.addInitScript(([issuer, expiresAt]) => {
    const user = { access_token: "at-0", refresh_token: "rt-0", token_type: "Bearer", scope: "openid", expires_at: expiresAt,
      profile: { iss: issuer, sub: "op-1", email: "pat@example.com" } }
    sessionStorage.setItem(`oidc.user:${issuer}:proxcloud-admin`, JSON.stringify(user))
  }, [ISSUER, start / 1000 + LIFETIME] as const)

  const renewedWith: (string | null)[] = []
  await page.route(`${ISSUER}/**`, (route) => {
    const req = route.request()
    if (req.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    if (req.url().endsWith("/.well-known/openid-configuration")) {
      return route.fulfill({ headers: CORS, json: { issuer: ISSUER, token_endpoint: `${ISSUER}/protocol/openid-connect/token` } })
    }
    renewedWith.push(new URLSearchParams(req.postData() ?? "").get("refresh_token"))
    const n = renewedWith.length
    return route.fulfill({ headers: CORS, json: { access_token: `at-${n}`, refresh_token: `rt-${n}`, token_type: "Bearer", expires_in: LIFETIME } })
  })
  await page.route(`${API}/**`, (route) => {
    if (route.request().method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    if (route.request().url().endsWith("/admin/me")) {
      return route.fulfill({ headers: CORS, json: { data: { sub: "op-1", role: "SUPER_ADMIN", permissions: ["admin:*"], version: "1.2.3" } } })
    }
    return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })

  // A second at a time, with a moment for the answers: they come over the network, which the page's clock does not move.
  const advance = async (seconds: number) => {
    for (let i = 0; i < seconds; i++) {
      await page.clock.runFor(1000)
      await page.waitForTimeout(30)
    }
  }
  const token = () => page.evaluate((key) => JSON.parse(sessionStorage.getItem(key)!).access_token, `oidc.user:${ISSUER}:proxcloud-admin`)

  await page.goto("/")
  await expect(page.getByText("ProxCloud version v1.2.3")).toBeVisible()
  await page.clock.pauseAt(start + 30_000)

  await advance(14) // 16 seconds left
  expect(renewedWith, "no renewal while the token is good for a while").toEqual([])
  await advance(10) // 6 seconds left
  await expect.poll(token).toBe("at-1")
  expect(renewedWith).toEqual(["rt-0"])

  // The renewed token is used as long. The library's timer looks every 5 seconds, so it came between second 45 and 50:
  // the next renewal is due between second 90 and 100.
  await advance(34) // second 88
  expect(renewedWith).toEqual(["rt-0"])
  await advance(16) // second 104
  await expect.poll(token).toBe("at-2")
  expect(renewedWith).toEqual(["rt-0", "rt-1"])
})
