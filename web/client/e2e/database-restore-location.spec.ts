import { expect, test, type Page } from "@playwright/test"

const base = "/p/prj-aurora/databases"
const historyLink = "?restore=pc-d-00000002&backup=copy-east"
const west = { serviceId: "svc-dbaas-1", region: "RegionOne" }
const east = { serviceId: "svc-dbaas-2", region: "RegionTwo" }

type Scenario = "normal" | "same-name" | "hold" | "duplicate-id" | "duplicate-location" | "duplicate-service" | "missing-service"
  | "missing-region" | "missing-project" | "wrong-project" | "unknown-region" | "no-type" | "disabled"
  | "missing-version" | "retired-version" | "out-of-support" | "bad-catalog" | "service-error" | "location-error" | "refused"
  | "mysql" | "mysql-error" | "mysql-duplicate" | "mysql-retired" | "mysql-scheduled" | "mariadb" | "ferretdb" | "bad-major" | "duplicate-row"
  | "bad-ack" | "hold-create" | "disappeared" | "missing-row-id" | "unknown-engine" | "mysql-expired"
type Trace = {
  writes: unknown[]; lists: unknown[]; release?: () => void; finishRefresh?: () => void; completed?: boolean; reads: number
  refresh?: "error" | "removed" | "moved" | "recreated" | "replaced" | "new-version" | "unique-again" | "hold" | "revoked" | "no-service"
}

async function open(page: Page, scenario: Scenario = "normal", search = historyLink) {
  // Install the project-local mock before the target project's queries populate the cache.
  await page.goto("/p/prj-staging/databases")
  await expect(page.getByRole("heading", { name: "Databases", exact: true }).first()).toBeVisible()
  await page.evaluate(async ({ west, east, scenario, url }) => {
    const apiPath = "/src/lib/api.ts", routerPath = "/src/mocks/router.ts"
    const { setMockHandler, ApiError } = await import(/* @vite-ignore */ apiPath)
    const { dispatch } = await import(/* @vite-ignore */ routerPath)
    const trace: Trace = { writes: [], lists: [], reads: 0 }
    ;(window as unknown as { dbRestore: Trace }).dbRestore = trace
    const project = "/project/prj-aurora"
    const location = { provider: "dbaas", resourceTypes: ["DATABASE_CLUSTER"] }
    const service = { provider: "dbaas", status: "PRIVATE", databaseBackupConfigured: true }
    const eastService = {
      ...service, id: east.serviceId, databaseEngines: {
        mysql: { versions: ["8.4"] }, mariadb: { versions: ["11.8"] }, ferretdb: { versions: ["2.5"], closed: true },
        unknown: { versions: ["17"] },
        postgresql: { ...(scenario === "out-of-support" ? { retiredVersions: ["14"] } : {}), versions: scenario === "retired-version" ? ["18"] : scenario === "bad-catalog" ? "17" : scenario === "bad-major" ? ["17.1"] : ["18", "17"], default: "18" },
      },
    }
    function row(id: string, scope: typeof east) {
      const externalId = id === "east" ? "pc-d-00000002" : id === "west" ? "pc-d-00000001" : `pc-d-${id}`
      return {
        id, ...scope, externalId, projectId: "prj-aurora", type: "DATABASE_CLUSTER",
        data: { database: {
          id: externalId, name: `orders-${id}`, engine: "postgresql", version: "17", status: "READY", backup: { enabled: true },
          created_at: trace.refresh === "recreated" ? "2026-12-03T01:00:00Z" : "2026-12-01T01:00:00Z",
        } },
      }
    }
    setMockHandler(async (path: string, opts: { method?: string; cloud?: unknown; body?: unknown }) => {
      if (path === `${project}/resource-types`) {
        if (scenario === "location-error") throw new ApiError(503, 503, "Locations unavailable")
        const res = await dispatch(path, opts)
        const second = { ...location, ...east, resourceTypes: [scenario === "no-type" || trace.refresh === "revoked" ? "SERVER" : "DATABASE_CLUSTER"] }
        return { data: [
          ...res.data.filter((l: { provider?: string }) => l.provider !== "dbaas"),
          { ...location, ...west }, second, ...(scenario === "duplicate-location" ? [second] : []),
        ] }
      }
      if (path === `${project}/service`) {
        if (scenario === "service-error") throw new ApiError(503, 503, "Catalog unavailable")
        return { data: [
          { ...service, id: west.serviceId, databaseEngines: { postgresql: { versions: scenario === "same-name" ? ["18", "17"] : ["16", "17"] } } },
          ...(trace.refresh === "no-service" ? [] : [eastService]), ...(scenario === "duplicate-service" ? [eastService] : []),
        ] }
      }
      if (path === `${project}/resource?type=DATABASE_CLUSTER`) {
        trace.reads++
        if (trace.refresh === "error") throw new ApiError(503, 503, "List unavailable")
        if (scenario === "hold" && !trace.release) await new Promise<void>((resolve) => { trace.release = resolve })
        if (trace.refresh === "hold") {
          if (!trace.release) {
            await new Promise<void>((resolve) => { trace.release = resolve })
            trace.completed = true
          } else if (!trace.finishRefresh) {
            await new Promise<void>((resolve) => { trace.finishRefresh = resolve })
          }
        }
        const first = row("west", west)
        const source = row("east", trace.refresh === "moved" ? west : east)
        if (scenario === "same-name") {
          Object.assign(first.data.database, { name: "orders", version: "18" })
          Object.assign(source.data.database, { name: "orders", status: "DEGRADED", backup: { enabled: true, schedule: "" } })
        }
        if (scenario.startsWith("mysql")) Object.assign(source.data.database, { engine: "mysql", version: "8.4" })
        if (scenario === "mariadb") Object.assign(source.data.database, { engine: "mariadb", version: "11.8" })
        if (scenario === "ferretdb") Object.assign(source.data.database, { engine: "ferretdb", version: "2.5" })
        if (scenario === "out-of-support") source.data.database.version = "14"
        if (scenario === "unknown-engine") source.data.database.engine = "unknown"
        if (scenario === "bad-major") source.data.database.version = "17.1"
        if (scenario === "missing-row-id") source.data.database.id = ""
        if (scenario === "duplicate-row") first.id = source.id
        if (trace.refresh === "new-version") source.data.database.version = "18"
        if (trace.refresh === "replaced") source.id = "replacement"
        if (scenario === "missing-service") source.serviceId = ""
        if (scenario === "missing-region") source.region = ""
        if (scenario === "missing-project") source.projectId = ""
        if (scenario === "wrong-project") source.projectId = "prj-staging"
        if (scenario === "unknown-region") source.region = west.region
        if (scenario === "missing-version") source.data.database.version = ""
        if (scenario === "disabled") source.data.database.backup.enabled = false
        if (scenario === "duplicate-id" && trace.refresh !== "unique-again") {
          first.externalId = first.data.database.id = source.externalId
          // A disabled duplicate is still ambiguous on the wire.
          first.data.database.backup.enabled = false
        }
        return { data: [first, ...(trace.refresh === "removed" || (scenario === "disappeared" && !trace.refresh) ? [] : [source]),
          row("wrong-region", { ...east, region: west.region }), row("wrong-service", { ...east, serviceId: west.serviceId }),
        ] }
      }
      if (path === `${project}/cloud/east/action` && (opts.body as { action?: string })?.action === "LIST_BACKUPS") {
        trace.lists.push({ path, cloud: opts.cloud })
        if (scenario === "mysql-error") throw new ApiError(503, 503, "History failed")
        const completed = { name: scenario === "mysql-scheduled" ? "cron-pc-d-00000002-proxcloud-20261220020000-abcde" : "pc-d-00000002-daily", phase: "Succeeded" }
        if (!scenario.startsWith("mysql")) return { data: { result: [{ name: "copy-east", phase: "completed" }] } }
        if (scenario === "mysql-expired" && trace.lists.length > 1) return { data: { result: [] } }
        return { data: { result: [
          { name: "pc-d-00000002-running", phase: "Running" }, { name: "pc-d-00000002-failed", phase: "Failed" },
          { name: "pc-d-00000001-other", phase: "Succeeded" },
          ...(scenario === "mysql-retired" ? [] : [completed]), ...(scenario === "mysql-duplicate" ? [completed] : []),
        ] } }
      }
      if (path === `${project}/cloud` && opts.method === "POST") {
        trace.writes.push({ path, cloud: opts.cloud, body: opts.body })
        if (scenario === "refused") throw new ApiError(409, 409, "Restore refused by server")
        if (scenario === "hold-create") await new Promise<void>((resolve) => { trace.release = resolve })
        trace.completed = true
        if (scenario === "bad-ack") return { data: {} }
        return { data: { id: "new-resource" } }
      }
      return dispatch(path, opts)
    })
    history.pushState({}, "", url)
    dispatchEvent(new PopStateEvent("popstate"))
  }, { west, east, scenario, url: base + search })
  if (search === "/east") {
    await page.getByRole("tab", { name: "Backups" }).click()
    if (scenario === "mysql") {
      const other = page.getByText("pc-d-00000001-other", { exact: true }).locator("..")
      await expect(other.getByRole("button", { name: "Restore" })).toBeDisabled()
    }
    await page.getByRole("button", { name: "Restore", exact: true, disabled: false }).click()
  } else if (!search) {
    await expect(page.getByText(scenario === "same-name" ? "orders" : "orders-east", { exact: true }).first()).toBeVisible()
    await page.getByRole("button", { name: "Create database", exact: true }).click()
  }
  const dialog = page.getByRole("dialog")
  await dialog.getByLabel("Name", { exact: true }).fill("orders-recovered")
  return {
    dialog,
    location: dialog.getByRole("combobox", { name: "Location" }),
    source: dialog.getByRole("combobox", { name: /Restore from a backup/ }),
    version: dialog.getByRole("combobox", { name: "Version" }),
    submit: dialog.getByRole("button", { name: "Create database", exact: true }),
  }
}

const writes = (page: Page) => page.evaluate(() => (window as unknown as { dbRestore: Trace }).dbRestore.writes)
const expected = (backupName?: string, targetTime?: string) => [{
  path: "/project/prj-aurora/cloud", cloud: east,
  body: { type: "DATABASE_CLUSTER", data: {
    name: "orders-recovered", engine: "postgresql", version: "17", replicas: 1, cpu: 1, memoryGiB: 2, storageGiB: 20,
    restoreFrom: { sourceDatabaseId: "pc-d-00000002", ...(backupName ? { backupName } : {}), ...(targetTime ? { targetTime } : {}) },
  } },
}]

test("a late history source selects its own location, engine and version, never the first catalog", async ({ page }) => {
  const { dialog, location, source, version, submit } = await open(page, "hold")
  await expect(dialog.getByText("Checking restore source…")).toBeVisible()
  await expect(submit).toBeDisabled()
  await expect(location).not.toContainText(west.region)
  await expect.poll(() => page.evaluate(() => !!(window as unknown as { dbRestore: Trace }).dbRestore.release)).toBe(true)
  await page.evaluate(() => (window as unknown as { dbRestore: Trace }).dbRestore.release?.())
  await expect(page).toHaveURL(base)
  await expect(location).toContainText(east.region)
  await expect(location).toBeDisabled()
  await expect(source).toContainText("orders-east")
  await expect(source).toBeDisabled()
  await expect(dialog.getByRole("button", { name: "PostgreSQL" })).toHaveAttribute("aria-pressed", "true")
  await expect(dialog.getByRole("button", { name: "MySQL" })).toBeDisabled()
  await expect(version).toHaveText("17")
  await expect(version).toBeDisabled()
  await submit.click()
  await expect(dialog).toHaveCount(0)
  expect(await writes(page)).toEqual(expected("copy-east"))
  await page.getByRole("button", { name: "Create database", exact: true }).click()
  await expect(source).toContainText("Start empty")
  await expect(location).toBeEnabled()
})

test("editing allowed CIDRs explains translated source addresses", async ({ page }) => {
  await page.goto(`${base}/res-database-cluster-001`)
  await page.getByRole("tab", { name: "Connection" }).click()
  await page.getByRole("button", { name: "Allowed CIDRs", exact: true }).click()
  const dialog = page.getByRole("dialog", { name: "Allowed CIDRs" })
  await expect(dialog).toContainText("the database sees the translated address, not your server's own")
})

test("manual restore only lists matching sources and requires an explicit Start empty to change location", async ({ page }) => {
  const { dialog, location, source, version, submit } = await open(page, "normal", "")
  await expect(dialog).toContainText("Outbound internet access (SNAT)")
  await expect(dialog).toContainText("the database sees the translated address, not your server's own")
  await expect(dialog).toContainText("Ask your operator which addresses reach the database")
  await source.click()
  await expect(page.getByRole("option")).toHaveText(["Start empty", "orders-west"])
  await page.getByRole("option", { name: "orders-west" }).click()
  await expect(location).toBeDisabled()
  await expect(version).toHaveText("17")
  await dialog.getByLabel(/Recover to/).fill("2026-08-01T09:00")
  await source.click()
  await page.getByRole("option", { name: "Start empty" }).click()
  await location.click()
  await page.getByRole("option", { name: east.region }).click()
  await dialog.getByRole("button", { name: "PostgreSQL" }).click()
  await source.click()
  await expect(page.getByRole("option")).toHaveText(["Start empty", "orders-east"])
  await page.getByRole("option", { name: "orders-east" }).click()
  await expect(dialog.getByRole("button", { name: "MySQL" })).toBeDisabled()
  await expect(dialog.getByLabel(/Recover to/)).toHaveValue("")
  await submit.click()
  await expect(dialog).toHaveCount(0)
  expect(await writes(page)).toEqual(expected())
})

test.describe("manual timed restore", () => {
  test.use({ timezoneId: "Asia/Tokyo" })

  test("keeps the selected location and converts local time for identically named sources", async ({ page }) => {
    const { dialog, location, source, version, submit } = await open(page, "same-name", "")
    await source.click()
    await expect(page.getByRole("option")).toHaveText(["Start empty", "orders"])
    await page.getByRole("option", { name: "orders" }).click()
    await expect(version).toHaveText("18")
    await source.click()
    await page.getByRole("option", { name: "Start empty" }).click()
    await location.click()
    await page.getByRole("option", { name: east.region }).click()
    await dialog.getByRole("button", { name: "PostgreSQL" }).click()
    await source.click()
    await expect(page.getByRole("option")).toHaveText(["Start empty", "orders"])
    await page.getByRole("option", { name: "orders" }).click()
    await expect(version).toHaveText("17")
    await dialog.getByLabel(/Recover to/).fill("2026-12-02T09:30")
    await submit.click()
    await expect(dialog).toHaveCount(0)
    expect(await writes(page)).toEqual(expected(undefined, "2026-12-02T00:30:00.000Z"))
  })
})

for (const scenario of ["duplicate-id", "duplicate-location", "duplicate-service", "missing-service", "missing-region",
  "unknown-region", "missing-project", "wrong-project", "no-type", "disabled", "retired-version", "missing-version",
  "bad-catalog", "service-error", "location-error", "duplicate-row", "unknown-engine", "bad-major", "missing-row-id"] as const) {
  test(`history cannot create an empty database: ${scenario}`, async ({ page }) => {
    const { dialog, submit } = await open(page, scenario)
    await expect(dialog.getByRole("alert")).toContainText("Restore unavailable")
    await expect(submit).toBeDisabled()
    expect(await writes(page)).toEqual([])
  })
}

for (const search of ["?restore=pc-d-missing", "?backup=copy-east", "?restore=&backup=copy-east", "?restore=pc-d-00000002&restore=pc-d-00000001", `${historyLink}&backup=another`]) {
  test(`a broken link cannot fall back to an ordinary create: ${search}`, async ({ page }) => {
    const { dialog, submit } = await open(page, "normal", search)
    await expect(dialog.getByRole("alert")).toContainText("Restore unavailable")
    await expect(submit).toBeDisabled()
    expect(await writes(page)).toEqual([])
  })
}

for (const change of ["error", "removed", "moved", "recreated", "replaced", "new-version"] as const) {
  test(`a list refresh invalidates a selected source: ${change}`, async ({ page }) => {
    const { dialog, submit } = await open(page)
    await expect(submit).toBeEnabled()
    await page.evaluate((change) => { (window as unknown as { dbRestore: Trace }).dbRestore.refresh = change }, change)
    // Trigger the list's refetch behind the modal to simulate a background refresh.
    await page.locator('[data-slot="page-header"] button[aria-label="Refresh"]').dispatchEvent("click")
    await expect(dialog.getByRole("alert")).toContainText("Restore unavailable")
    await expect(submit).toBeDisabled()
    expect(await writes(page)).toEqual([])
  })
}

test("a server refusal leaves the restore draft open and never retries as an empty create", async ({ page }) => {
  const { dialog, submit, source } = await open(page, "refused")
  await submit.click()
  await expect(page.getByText("Restore refused by server", { exact: true })).toBeVisible()
  await expect(dialog).toBeVisible()
  await expect(source).toContainText("orders-east")
  expect(await writes(page)).toEqual(expected("copy-east"))
})

const refresh = async (page: Page, change: Trace["refresh"]) => {
  await page.evaluate((next) => { (window as unknown as { dbRestore: Trace }).dbRestore.refresh = next }, change)
  await page.locator('[data-slot="page-header"] button[aria-label="Refresh"]').dispatchEvent("click")
}

const setChange = (page: Page, change: Trace["refresh"]) => page.evaluate((next) => {
  (window as unknown as { dbRestore: Trace }).dbRestore.refresh = next
}, change)

for (const scenario of ["duplicate-id", "disappeared"] as const) {
  test(`an unresolved history source stays blocked after it becomes unique: ${scenario}`, async ({ page }) => {
    const { dialog, submit } = await open(page, scenario)
    await expect(dialog.getByRole("alert")).toContainText("Restore unavailable")
    await refresh(page, "unique-again")
    await expect.poll(() => page.evaluate(() => (window as unknown as { dbRestore: Trace }).dbRestore.reads)).toBeGreaterThan(1)
    await expect(page.getByText("orders-east", { exact: true }).first()).toBeAttached()
    await expect(page.locator('[data-slot="page-header"] button[aria-label="Refresh"]')).toBeEnabled()
    await expect(submit).toBeDisabled()
    await expect(dialog.getByRole("alert")).toContainText("Restore unavailable")
    expect(await writes(page)).toEqual([])
  })
}

test("a selected source cannot reattach to a new database using the same identifiers", async ({ page }) => {
  const { dialog, source, submit } = await open(page, "normal", "")
  await source.click()
  await page.getByRole("option", { name: "orders-west" }).click()
  await expect(submit).toBeEnabled()
  await refresh(page, "recreated")
  await expect(dialog.getByRole("alert")).toContainText("Restore unavailable")
  await expect(submit).toBeDisabled()
  expect(await writes(page)).toEqual([])
})

async function go(page: Page, path: string) {
  await page.evaluate((url) => {
    history.pushState({}, "", url)
    dispatchEvent(new PopStateEvent("popstate"))
  }, path)
}

test("an in-app project round trip cannot reopen a restore as an empty create", async ({ page }) => {
  const { dialog, source } = await open(page, "normal", "")
  await source.click()
  await page.getByRole("option", { name: "orders-west" }).click()
  await expect(source).toContainText("orders-west")
  await go(page, "/p/prj-staging/databases")
  await expect(dialog).toHaveCount(0)
  await go(page, base)
  await expect(page.getByText("orders-east", { exact: true })).toBeVisible()
  await expect(dialog).toHaveCount(0)
  expect(await writes(page)).toEqual([])
})

const mysqlLink = "?restore=pc-d-00000002&backup=pc-d-00000002-daily"
const mysqlRead = (page: Page) => page.evaluate(() => (window as unknown as { dbRestore: Trace }).dbRestore.lists)
for (const named of [true, false]) {
  test(`MySQL checks the selected service and completed backup: named=${named}`, async ({ page }) => {
    const { dialog, submit } = await open(page, "mysql", named ? mysqlLink : "?restore=pc-d-00000002")
    await expect.poll(() => mysqlRead(page)).toEqual([{ path: "/project/prj-aurora/cloud/east/action", cloud: east }])
    if (!named) {
      await expect(submit).toBeDisabled()
      await dialog.getByRole("combobox", { name: "Backup to restore" }).click()
      await expect(page.getByRole("option")).toHaveText(["pc-d-00000002-daily"])
      await page.getByRole("option", { name: "pc-d-00000002-daily" }).click()
    }
    await submit.click()
    await expect(dialog).toHaveCount(0)
    expect(await writes(page)).toMatchObject([{ cloud: east, body: { data: { engine: "mysql", version: "8.4", restoreFrom: { sourceDatabaseId: "pc-d-00000002", backupName: "pc-d-00000002-daily" } } } }])
  })
}

test("MySQL offers its scheduled runs and no recovery time", async ({ page }) => {
  const scheduled = "cron-pc-d-00000002-proxcloud-20261220020000-abcde"
  const { dialog, submit } = await open(page, "mysql-scheduled", "/east")
  await expect(dialog.getByText(scheduled)).toBeVisible()
  await expect(submit).toBeEnabled()
  await expect(dialog.getByLabel(/Recover to/)).toHaveCount(0)
  await submit.click()
  await expect.poll(() => writes(page)).toMatchObject([{ cloud: east, body: { data: { restoreFrom: { sourceDatabaseId: "pc-d-00000002", backupName: scheduled } } } }])
})

test("a version out of support restores, but is not offered for a new database", async ({ page }) => {
  const { dialog, version, submit } = await open(page, "out-of-support")
  await expect(version).toHaveText("14")
  await submit.click()
  await expect(dialog).toHaveCount(0)
  expect(await writes(page)).toMatchObject([{ cloud: east, body: { data: { engine: "postgresql", version: "14", restoreFrom: { sourceDatabaseId: "pc-d-00000002" } } } }])
  await page.getByRole("button", { name: "Create database", exact: true }).click()
  await dialog.getByRole("combobox", { name: "Location" }).click()
  await page.getByRole("option", { name: east.region }).click()
  await dialog.getByRole("button", { name: "PostgreSQL" }).click()
  await version.click()
  await expect(page.getByRole("option")).toHaveText(["18", "17"])
})

for (const [scenario, name] of [["mysql", "pc-d-00000002-running"], ["mysql", "pc-d-00000001-other"], ["mysql-duplicate", "pc-d-00000002-daily"], ["mysql-retired", "pc-d-00000002-daily"], ["mysql-error", "pc-d-00000002-daily"]] as const) {
  test(`MySQL refuses unconfirmed restore ${scenario}/${name}`, async ({ page }) => {
    const { dialog, submit } = await open(page, scenario, `?restore=pc-d-00000002&backup=${name}`)
    await expect(dialog.getByRole("alert")).toBeVisible()
    await expect(submit).toBeDisabled()
    expect(await writes(page)).toEqual([])
  })
}

test("the ferretdb backup link keeps the originating location", async ({ page }) => {
  // It is off sale here, which a restore does not mind.
  const { submit, dialog } = await open(page, "ferretdb")
  await expect(dialog).toContainText("Leave empty to recover everything")
  await submit.click()
  await expect(dialog).toHaveCount(0)
  expect(await writes(page)).toMatchObject([{ cloud: east, body: { data: { engine: "ferretdb", version: "2.5", restoreFrom: { sourceDatabaseId: "pc-d-00000002" } } } }])
})

// The new database would be billed and never start, so no way into the form leads to one.
test("the create form offers no MariaDB source", async ({ page }) => {
  const { dialog, location, source } = await open(page, "mariadb", "")
  await location.click()
  await page.getByRole("option", { name: east.region }).click()
  await dialog.getByRole("button", { name: "MariaDB" }).click()
  await expect(dialog.getByRole("button", { name: "MariaDB" })).toHaveAttribute("aria-pressed", "true")
  await expect(source).toHaveCount(0)
})

for (const search of ["?restore=pc-d-00000002", historyLink]) {
  test(`a link to a MariaDB backup starts no restore: ${search}`, async ({ page }) => {
    const { dialog, submit } = await open(page, "mariadb", search)
    await expect(dialog.getByRole("alert")).toContainText("Restore unavailable")
    await expect(submit).toBeDisabled()
    expect(await writes(page)).toEqual([])
  })
}

test("the create form leaves out an engine that is off sale", async ({ page }) => {
  await page.goto("/p/prj-staging/databases")
  await expect(page.getByRole("heading", { name: "Databases", exact: true }).first()).toBeVisible()
  await page.evaluate(async () => {
    const apiPath = "/src/lib/api.ts", routerPath = "/src/mocks/router.ts"
    const { setMockHandler } = await import(/* @vite-ignore */ apiPath)
    const { dispatch } = await import(/* @vite-ignore */ routerPath)
    setMockHandler(async (path: string, options: Parameters<typeof dispatch>[1]) => {
      const response = structuredClone(await dispatch(path, options))
      if (path === "/project/prj-aurora/service") {
        response.data.find((s: { id: string }) => s.id === "svc-dbaas-1").databaseEngines.mariadb.closed = true
      }
      return response
    })
    history.pushState({}, "", "/p/prj-aurora/databases")
    dispatchEvent(new PopStateEvent("popstate"))
  })
  await page.getByRole("button", { name: "Create database" }).first().click()
  const dialog = page.getByRole("dialog", { name: "Create database" })
  await expect(dialog.getByRole("button", { name: "MySQL" })).toBeVisible()
  await expect(dialog.getByRole("button", { name: "MariaDB" })).toHaveCount(0)
})

for (const change of ["revoked", "no-service", "moved", "replaced", "recreated", "removed", "new-version"] as const) {
  test(`submit checks the source again even with a settled list: ${change}`, async ({ page }) => {
    const { dialog, submit } = await open(page)
    await expect(submit).toBeEnabled()
    await setChange(page, change)
    await submit.click()
    await expect(dialog.getByRole("alert")).toContainText("Restore unavailable")
    await expect(submit).toBeDisabled()
    expect(await writes(page)).toEqual([])
  })
}

for (const [scenario, backup] of [["normal", "copy-east"], ["mysql", "pc-d-00000002-daily"]] as const) {
  test(`the real ${scenario} detail link restores the clicked backup at its own location`, async ({ page }) => {
    const { location, source, submit } = await open(page, scenario, "/east")
    await expect(location).toContainText(east.region)
    await expect(source).toContainText("orders-east")
    await expect(source).toBeDisabled()
    await submit.click()
    await expect.poll(() => writes(page)).toMatchObject([{ cloud: east, body: { data: { restoreFrom: { sourceDatabaseId: "pc-d-00000002", backupName: backup } } } }])
  })
}

test("a stale detail click cannot switch to a new instance with the same ID", async ({ page }) => {
  const { dialog, submit } = await open(page)
  await dialog.getByRole("button", { name: "Cancel" }).click()
  await page.evaluate((path) => {
    const old = JSON.stringify(["prj-aurora", "east", "pc-d-00000002", "svc-dbaas-2", "RegionTwo", "postgresql", "17", "2025-01-01T00:00:00Z"])
    history.pushState({ usr: { restoreIdentity: old }, key: "detail" }, "", path)
    dispatchEvent(new PopStateEvent("popstate"))
  }, base + historyLink)
  await expect(dialog.getByRole("alert")).toContainText("Restore unavailable")
  await expect(submit).toBeDisabled()
  expect(await writes(page)).toEqual([])
})

test("cancel while checking the source prevents any late create", async ({ page }) => {
  const { dialog, submit } = await open(page)
  await setChange(page, "hold")
  await submit.click()
  await expect.poll(() => page.evaluate(() => !!(window as unknown as { dbRestore: Trace }).dbRestore.release)).toBe(true)
  await dialog.getByRole("button", { name: "Cancel" }).click()
  await expect(dialog).toHaveCount(0)
  await page.evaluate(() => (window as unknown as { dbRestore: Trace }).dbRestore.release?.())
  await expect.poll(() => page.evaluate(() => (window as unknown as { dbRestore: Trace }).dbRestore.completed)).toBe(true)
  expect(await writes(page)).toEqual([])
})

test("a background refresh interrupts a pending check visibly and leaves the draft intact", async ({ page }) => {
  const { dialog, submit } = await open(page)
  await setChange(page, "hold")
  await submit.click()
  await expect.poll(() => page.evaluate(() => !!(window as unknown as { dbRestore: Trace }).dbRestore.release)).toBe(true)
  await refresh(page, "hold")
  await expect(dialog.getByText("Checking restore source…")).toBeVisible()
  await page.evaluate(() => (window as unknown as { dbRestore: Trace }).dbRestore.finishRefresh?.())
  await expect(dialog.getByText("Checking restore source…")).toHaveCount(0)
  await page.evaluate(() => (window as unknown as { dbRestore: Trace }).dbRestore.release?.())
  await expect(dialog.getByRole("alert")).toContainText("No create request was sent")
  expect(await writes(page)).toEqual([])
  await submit.click()
  await expect(dialog).toHaveCount(0)
  expect(await writes(page)).toEqual(expected("copy-east"))
})

test("an expired MySQL backup is rechecked and cannot start a restore", async ({ page }) => {
  const { dialog, submit } = await open(page, "mysql-expired", mysqlLink)
  await submit.click()
  await expect(dialog.getByRole("alert")).toBeVisible()
  expect(await mysqlRead(page)).toHaveLength(2)
  expect(await writes(page)).toEqual([])
})

test("an unconfirmed creation does not dismiss or retry the restore", async ({ page }) => {
  const { dialog, submit } = await open(page, "bad-ack")
  await submit.click()
  await expect(page.getByText(/Creation could not be confirmed/)).toBeVisible()
  await expect(dialog).toBeVisible()
  expect(await writes(page)).toEqual(expected("copy-east"))
})

test("a late create response cannot close the next draft", async ({ page }) => {
  const { dialog, submit } = await open(page, "hold-create")
  await submit.click()
  await expect.poll(() => writes(page)).toEqual(expected("copy-east"))
  await dialog.getByRole("button", { name: "Cancel" }).click()
  await page.getByRole("button", { name: "Create database", exact: true }).click()
  await dialog.getByLabel("Name", { exact: true }).fill("second")
  await page.evaluate(() => (window as unknown as { dbRestore: Trace }).dbRestore.release?.())
  await expect(page.getByText(/orders-recovered.*being created/)).toBeVisible()
  await expect(dialog.getByLabel("Name", { exact: true })).toHaveValue("second")
  expect(await writes(page)).toEqual(expected("copy-east"))
})
