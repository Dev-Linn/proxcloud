import { expect, test } from "@playwright/test"

for (const width of [1280, 1920]) {
  test(`long database sizes stay inside the desktop table at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 })
    await page.goto("/p/prj-staging/databases")
    await expect(page.getByRole("heading", { name: "Databases", exact: true })).toBeVisible()
    await page.evaluate(async () => {
      const apiPath = "/src/lib/api.ts", routerPath = "/src/mocks/router.ts"
      const { setMockHandler } = await import(/* @vite-ignore */ apiPath)
      const { dispatch } = await import(/* @vite-ignore */ routerPath)
      setMockHandler(async (path: string, options: Parameters<typeof dispatch>[1]) => {
        const response = await dispatch(path, options)
        if (path !== "/project/prj-aurora/resource?type=DATABASE_CLUSTER") return response
        const orders = response.data.find((resource: { data: { database: { name: string } } }) =>
          resource.data.database.name === "orders-db",
        )
        return { ...response, data: [{
          ...orders,
          data: { ...orders.data, database: {
            ...orders.data.database,
            cpu: 32, memory_gib: 128, replicas: 1, storage_gib: 2048,
          } },
        }] }
      })
      history.pushState({}, "", "/p/prj-aurora/databases")
      dispatchEvent(new PopStateEvent("popstate"))
    })

    const row = page.getByRole("row", { name: /orders-db/ })
    const size = row.getByRole("cell", { name: "32 vCPU · 128 GiB · 2048 GiB disk", exact: true })
    await expect(size).toBeVisible()
    await expect(row.getByRole("button", { name: "Database actions" })).toBeVisible()
    await page.evaluate(() => document.fonts.ready)
    const bounds = await size.evaluate((cell) => {
      const range = document.createRange()
      range.selectNodeContents(cell.querySelector("span")!)
      const fragments = Array.from(range.getClientRects())
      const { left, right } = cell.getBoundingClientRect()
      return { left, right, starts: fragments.map((r) => r.left), ends: fragments.map((r) => r.right) }
    })
    expect(Math.min(...bounds.starts)).toBeGreaterThanOrEqual(bounds.left - 1)
    expect(Math.max(...bounds.ends)).toBeLessThanOrEqual(bounds.right + 1)
  })
}
