import { expect, test } from "@playwright/test"

// The dashboard on the production build shows the region S3 requests are signed with, which for a store installed by
// Managed services is not the key of its location. The session and the API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }

test("an S3 endpoint is shown with its signing region", async ({ page }) => {
  await page.addInitScript(([key, user]) => { sessionStorage.setItem(key, user) }, [
    `oidc.user:${ISSUER}:proxcloud-ui`,
    JSON.stringify({ access_token: "at", token_type: "Bearer", scope: "openid", expires_at: Math.floor(Date.now() / 1000) + 3600, profile: { sub: "u-1", email: "pat@example.com" } }),
  ])
  const store = { provider: "rustfs", resourceTypes: ["BUCKET"] }
  const answers: Record<string, unknown> = {
    "/user": { id: "u-1", sub: "u-1", email: "pat@example.com" },
    "/project": [{ id: "p1", name: "p1", status: "ENABLED", services: [] }],
    "/project/p1": { id: "p1", name: "p1", status: "ENABLED", services: [] },
    "/init/p1": { id: "p1", menu: { items: { "object-store": { enabled: true } } } },
    "/project/p1/resource-types": [
      { ...store, serviceId: "a", serviceName: "Lab", region: "sg1", s3Region: "us-east-1", s3Endpoint: "https://s3.lab.example.test" },
      { ...store, serviceId: "b", serviceName: "Older", region: "east", s3Endpoint: "https://s3.example.test" },
    ],
  }
  await page.route(`${ISSUER}/**`, (route) => route.fulfill({ status: 404, headers: CORS }))
  await page.route(`${API}/**`, (route) => {
    const request = route.request(), path = new URL(request.url()).pathname.slice("/api/v1".length)
    if (request.method() === "OPTIONS") return route.fulfill({ status: 204, headers: CORS })
    if (path in answers) return route.fulfill({ headers: CORS, json: { data: answers[path] } })
    return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
  })
  await page.goto("/p/p1/dashboard")
  const stores = page.getByRole("region", { name: "Object storage connections" })
  await expect(stores).toContainText("Lab · Region: us-east-1", { timeout: 15_000 })
  await expect(stores).toContainText("Older · Region: east")
})
