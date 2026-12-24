import { expect, test, type Page } from "@playwright/test"

// A 403 for a missing permission carries what is missing in errors.details (docs/api.md, "Error model"). The page says it
// next to the API's own sentence: the permission, where, the role the person has and who can give another one.
const message = "You do not have permission to perform this action on this project: Delete projects"

async function refuseDelete(page: Page, details?: Record<string, unknown>) {
  await page.goto("/p/prj-aurora/org/projects")
  await expect(page.getByRole("button", { name: "Actions for aurora-staging" })).toBeVisible()
  await page.evaluate(async ({ message, details }) => {
    const apiPath = "/src/lib/api.ts", routerPath = "/src/mocks/router.ts"
    const { ApiError, setMockHandler } = await import(/* @vite-ignore */ apiPath)
    const { dispatch } = await import(/* @vite-ignore */ routerPath)
    setMockHandler((path: string, opts: { method?: string }) =>
      opts.method === "DELETE" && /^\/project\/[^/]+(\/now)?$/.test(path)
        ? Promise.reject(new ApiError(403, 403, message, details))
        : dispatch(path, opts))
  }, { message, details })
  await page.getByRole("button", { name: "Actions for aurora-staging" }).click()
  await page.getByRole("menuitem", { name: /Delete/ }).click()
  await page.getByRole("dialog").getByRole("button", { name: "Schedule deletion" }).click()
}

test("a refusal says which permission is missing, where, and who can give it", async ({ page }) => {
  await refuseDelete(page, {
    code: "permission_missing", permission: "project:delete", description: "Delete projects",
    project: { id: "p1", name: "shop" }, organization: { id: "o1", name: "Example Ltd" },
    role: "MEMBER", roleIn: "organization", grantedBy: ["OWNER", "ADMIN"],
  })
  await expect(page.getByText(`${message}. It needs project:delete on the project shop. Your role in the organization Example Ltd is MEMBER, which does not hold it. An owner or admin of the organization can give you a role that does.`)).toBeVisible()
})

test("a refusal without a role to name stays the API's sentence", async ({ page }) => {
  await refuseDelete(page, { code: "not_a_member", permission: "project:delete", description: "Delete projects" })
  await expect(page.getByText(message, { exact: true })).toBeVisible()
})

// Calls that match go down with the API's 503 until the page calls __up().
const unchecked = "Your access could not be checked right now. Try again in a moment."
async function down(page: Page, calls: string) {
  await page.addInitScript(({ calls, unchecked }) => {
    const g = globalThis as { __mockFail?: (call: string) => number | undefined; __mockFailMessage?: string; __up?: () => void }
    g.__mockFail = (call) => (new RegExp(calls).test(call) ? 503 : undefined)
    g.__mockFailMessage = unchecked
    g.__up = () => { g.__mockFail = undefined }
  }, { calls, unchecked })
}
const up = (page: Page) => page.evaluate(() => (globalThis as { __up?: () => void }).__up?.())

for (const call of ["GET /organizations", "GET /project", "GET /project-invites/mine", "GET /organization-invites/mine"]) {
  test(`the start page does not take a failed ${call} for "nothing there"`, async ({ page }) => {
    await down(page, `^${call}$`)
    await page.goto("/?no-projects")
    await expect(page.getByText("Your projects could not be loaded")).toBeVisible()
    await expect(page.getByText(unchecked)).toBeVisible()
    await expect(page.getByRole("button", { name: "Create organization" })).toHaveCount(0)
    await up(page)
    await page.getByRole("button", { name: "Try again" }).click()
    await expect(page.getByText("Waiting for a project")).toBeVisible()
  })
}

test("the projects page says why Create is off when the organizations cannot be read, and comes back", async ({ page }) => {
  await down(page, "^GET /organizations$")
  await page.goto("/p/prj-aurora/org/projects")
  await expect(page.getByRole("alert")).toContainText(unchecked)
  await expect(page.getByRole("button", { name: "Create project" })).toBeDisabled()
  await up(page)
  await page.getByRole("button", { name: "Try again" }).click()
  await expect(page.getByRole("button", { name: "Create project" })).toBeEnabled()
  await expect(page.getByRole("alert")).toHaveCount(0)
})

test("the audit and the SSO page say that the organization could not be read", async ({ page }) => {
  await down(page, "^GET /organizations$")
  for (const path of ["audit", "sso"]) {
    await page.goto(`/p/prj-aurora/org/${path}`)
    await expect(page.getByText(unchecked)).toBeVisible()
  }
})

test("a refused download says which permission is missing, and an allowed one saves the file", async ({ page }) => {
  await page.goto("/p/prj-aurora/billing/history/bills/bill-2026-06")
  const button = page.getByRole("button", { name: "Download statement" })
  await expect(button).toBeVisible()
  // The mock answers inside the page; a download has to come through the console's real request code.
  await page.evaluate(async () => {
    const { setMockHandler } = await import(/* @vite-ignore */ ("/src/lib/" + "api.ts"))
    setMockHandler(undefined)
  })
  let refuse = true
  await page.route(/\/download\/bill-2026-06\/statement$/, (route) => route.fulfill(refuse
    ? {
        status: 403, headers: { "access-control-allow-origin": "*" }, contentType: "application/json",
        body: JSON.stringify({ errors: { code: 403, message: "You do not have permission to perform this action: Download invoice PDFs", details: {
          code: "permission_missing", permission: "billing_profile:download_invoices", description: "Download invoice PDFs",
          organization: { id: "o1", name: "Example Ltd" }, role: "VIEWER", roleIn: "organization", grantedBy: ["OWNER"],
        } } }),
      }
    : { status: 200, headers: { "access-control-allow-origin": "*" }, contentType: "application/pdf", body: "%PDF-1.4" }))
  await button.click()
  await expect(page.getByText("You do not have permission to perform this action: Download invoice PDFs. It needs billing_profile:download_invoices on the organization Example Ltd. Your role in the organization Example Ltd is VIEWER, which does not hold it. An owner of the organization can give you a role that does.")).toBeVisible()
  refuse = false
  const saved = page.waitForEvent("download")
  await button.click()
  expect((await saved).suggestedFilename()).toBe("bill-bill-2026-06-statement.pdf")
})
