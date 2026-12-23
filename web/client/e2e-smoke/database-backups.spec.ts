import { expect, test } from "@playwright/test"

// A PostgreSQL database made before its platform had object storage, on the production build: the console offers to
// turn backups on, says what that does to the database before the click, and sends nothing until then. The rest of
// the panel is in e2e/database-backups.spec.ts. The session and the API are answered here.
const ISSUER = "http://localhost:8090/realms/proxcloud"
const API = "http://localhost:8080/api/v1"
const CORS = { "access-control-allow-origin": "*", "access-control-allow-headers": "*", "access-control-allow-methods": "*" }
const policy = "platform-db-v1"
const at = { serviceId: "svc", region: "r1" }

for (const [replicas, effect] of [[1, "Open connections are closed after 5 seconds"], [3, "then the primary restarts in place. The database accepts no writes"]] as const) {
  test(`backups of an older database with ${replicas} instance(s) are turned on by the customer only`, async ({ page }) => {
    const writes: unknown[] = []
    let runs: unknown[] = []
    const database = {
      id: "db", type: "DATABASE_CLUSTER", ...at, projectId: "p1", externalId: "pc-d-1",
      data: { database: { id: "pc-d-1", name: "older", engine: "postgresql", version: "17", chart_version: "0.5.3", shutdown_wait_seconds: 180, replicas, status: "READY", backup: { policy, enabled: false } as object } },
    }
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
      if (path === "/project") return ok([{ id: "p1", name: "p1", status: "ENABLED", services: [at] }])
      if (path === "/project/p1") return ok({ id: "p1", name: "p1", status: "ENABLED", services: [at] })
      if (path === "/project/p1/service") {
        return ok([{ id: "svc", type: "CLOUD", provider: "dbaas", status: "PUBLIC", databaseBackupConfigured: true, databasePlatformVersion: "0.6.1", databaseBackupPolicy: policy, databaseEngines: { postgresql: { versions: ["17"] } } }])
      }
      if (path === "/project/p1/resource-types") return ok([{ ...at, provider: "dbaas", resourceTypes: ["DATABASE_CLUSTER"] }])
      if (path === "/project/p1/resource?type=DATABASE_CLUSTER") return ok([database])
      if (path === "/project/p1/cloud/db") return ok(database)
      if (path === "/project/p1/cloud/db/action") {
        const body = request.postDataJSON()
        if (body.action === "LIST_BACKUPS") return ok({ result: runs })
        writes.push(body)
        database.data.database.backup = { ...body.data, policy }
        database.data.database.chart_version = "0.6.1"
        return ok({ result: "UPDATING" })
      }
      return route.fulfill({ status: 404, headers: CORS, json: { errors: { code: 404, message: "not found" } } })
    })
    await page.goto("/p/p1/databases/db")
    await page.getByRole("tab", { name: "Backups" }).click()
    await expect(page.getByText("Backups are available but not turned on for this database.")).toBeVisible()
    await expect(page.getByRole("button", { name: "Back up now" })).toBeDisabled()
    await page.getByRole("button", { name: "Turn on backups" }).click()
    const dialog = page.getByRole("dialog", { name: "Turn on backups" })
    await expect(dialog.getByRole("note")).toContainText(effect)
    await expect(dialog.getByRole("note")).toContainText("Recovery reaches back to the first completed backup")
    await expect(dialog.getByRole("note")).toContainText("The first backup starts by itself once the database is ready again.")
    expect(writes).toEqual([])
    await dialog.getByRole("button", { name: "Turn on", exact: true }).click()
    await expect(dialog).toHaveCount(0)
    expect(writes).toEqual([{ action: "SET_BACKUP", data: { enabled: true, schedule: "0 2 * * 0", retentionDays: 7 } }])
    // The page waits for the first backup, and says why one failed.
    await expect(page.getByText("No backups yet. The first one starts by itself once the database is ready.")).toBeVisible()
    runs = [{ name: "pc-d-1-schedule-1", phase: "failed", error: "no space left on the store" }]
    // The panel's own button: it reads "Loading…" while the history is on its way, and the page has another Refresh.
    await page.getByRole("button", { name: "Back up now" }).locator("..").getByRole("button", { name: "Refresh", exact: true }).click()
    await expect(page.getByText("no space left on the store", { exact: true })).toBeVisible()
  })
}
