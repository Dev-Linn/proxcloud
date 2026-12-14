// Hold the uncached page until we can tell a loading table from a jump back to page one.
import { expect, test, type Page } from "@playwright/test"
import { calls, navigate } from "./mock-calls.ts"

const footer = (page: Page) => page.locator('[data-slot="data-table-pagination"]')
const orgLinks = (page: Page) => page.getByRole("link", { name: /^Org \d+$/ })
const pageTwoGets = (page: Page) => calls(page, "GET", /^\/admin\/organizations\?limit=50&offset=50$/)

async function requestNext(page: Page) {
  await page.goto("/dashboard")
  await page.getByRole("heading", { name: "Dashboard", exact: true }).waitFor()
  await page.evaluate(async () => {
    const apiPath = "/src/lib/api.ts", routerPath = "/src/mocks/router.ts"
    const { setMockHandler } = await import(/* @vite-ignore */ apiPath)
    const { dispatch } = await import(/* @vite-ignore */ routerPath)
    const w = window as unknown as { __calls: unknown[]; __releasePage?: (total: number) => void }
    w.__calls = []
    const rows = Array.from({ length: 51 }, (_, i) => ({ id: `org-${i + 1}`, name: `Org ${i + 1}` }))
    setMockHandler(async (path: string, opts: { method?: string; body?: unknown }) => {
      const method = (opts.method ?? (opts.body !== undefined ? "POST" : "GET")).toUpperCase()
      w.__calls.push({ method, path, body: opts.body })
      if (method !== "GET" || path.split("?")[0] !== "/admin/organizations") return dispatch(path, opts)
      const q = new URLSearchParams(path.split("?")[1] ?? "")
      const limit = Number(q.get("limit") ?? 50)
      const offset = Number(q.get("offset") ?? 0)
      if (offset > 0) rows.length = await new Promise<number>((resolve) => { w.__releasePage = resolve })
      return { data: rows.slice(offset, offset + limit), paging: { limit, offset, total: rows.length } }
    })
  })
  await navigate(page, "/clients/organizations")
  await expect(orgLinks(page)).toHaveCount(50)
  await expect(footer(page)).toContainText("1–50 of 51")
  await page.getByRole("button", { name: "Next page" }).click()
  await expect.poll(() => pageTwoGets(page)).toHaveLength(1)
  await expect(footer(page)).toHaveCount(0)
  await expect(orgLinks(page)).toHaveCount(0)
}

// Resolves the held request from the page realm, where its resolver lives.
async function releasePage(page: Page, total: number) {
  await page.evaluate((nextTotal) => {
    const w = window as unknown as { __releasePage?: (total: number) => void }
    if (!w.__releasePage) throw new Error("no pending page request to release")
    w.__releasePage(nextTotal)
  }, total)
}

test("one click reaches an uncached page on a fixed-size list", async ({ page }) => {
  await requestNext(page)
  await releasePage(page, 51)
  await expect(orgLinks(page)).toHaveCount(1)
  await expect(orgLinks(page)).toHaveText("Org 51")
  await expect(footer(page)).toContainText("51–51 of 51")
  await expect(footer(page)).toContainText("Page 2 of 2")
  await expect(page.getByLabel("Rows per page", { exact: true })).toHaveCount(0)
  await expect(page.getByRole("button", { name: "Next page" })).toBeDisabled()
  await page.getByRole("button", { name: "Previous page" }).click()
  await expect(orgLinks(page)).toHaveCount(50)
  await expect(footer(page)).toContainText("1–50 of 51")
  await expect(footer(page)).toContainText("Page 1 of 2")
  expect(await pageTwoGets(page), "Previous never re-requests page 2").toHaveLength(1)
})

test("a page that answers empty with a smaller total is clamped back to page 1", async ({ page }) => {
  await requestNext(page)
  await releasePage(page, 50)
  await expect(orgLinks(page)).toHaveCount(50)
  await expect(orgLinks(page).first()).toHaveText("Org 1")
  expect(await pageTwoGets(page), "the vanished page is not requested again").toHaveLength(1)
})
