import { expect, test, type Page } from "@playwright/test"

const hint = "PostgreSQL supports TLS; psql and common Go and Python drivers negotiate it by default with this URI. With Node.js pg, set ssl: { rejectUnauthorized: false } to encrypt the connection without verifying the server."

async function showConnection(page: Page) {
  await page.getByRole("row", { name: /orders-db/ }).click()
  await page.getByRole("tab", { name: "Connection" }).click()
  await page.getByRole("button", { name: "Show connection info" }).click()
  const copy = page.getByRole("button", { name: "Copy connection URI" })
  await expect(copy).toBeVisible()
  return copy
}

test("the PostgreSQL connection card explains TLS beside Copy connection URI", async ({ page }) => {
  await page.goto("/p/prj-aurora/databases")
  const copy = await showConnection(page)
  await expect(copy.locator("..").getByText(hint, { exact: true })).toBeVisible()
})

test("FerretDB offers Copy connection URI without PostgreSQL guidance", async ({ page }) => {
  await page.addInitScript(() => {
    ;(globalThis as { __mockDatabaseConnection?: unknown }).__mockDatabaseConnection = {
      engine: "ferretdb", port: 27017, uri: "mongodb://db.example.com:27017/app",
    }
  })
  await page.goto("/p/prj-aurora/databases")
  const copy = await showConnection(page)
  await expect(copy.locator("..").getByText("27017", { exact: true })).toBeVisible()
  await expect(page.getByText(/PostgreSQL supports TLS/)).toHaveCount(0)
})
