// What a resource's row says about its state reaches the operator, in the list and on its page, as it reaches its owner.
import { expect, test } from "@playwright/test"
import { navigate, recordCalls } from "../e2e/mock-calls.ts"

test("a database whose disk is full says so to the operator", async ({ page }) => {
  await page.goto("/clients/projects")
  await expect(page.getByRole("heading", { name: "Projects" })).toBeVisible()
  const full = "The disk is full. Grow the storage, and the database goes on by itself, usually within a few minutes."
  const database = { id: "db-1", type: "DATABASE_CLUSTER", externalId: "pc-d-1a2b3c4d", projectId: "p-1", project: { id: "p-1", name: "shop" }, data: { database: { name: "orders", status: "PROGRESSING", disk_full: true, status_message: full } } }
  await recordCalls(page, { "GET /admin/cloud-resource": [database], "GET /admin/cloud-resource/db-1": database })
  await navigate(page, "/clients/cloud-resources")
  await page.getByRole("combobox", { name: "Filter by type" }).click()
  await page.getByRole("option", { name: "database cluster" }).click()
  await expect(page.locator("table").getByText(full)).toBeVisible()
  await navigate(page, "/clients/cloud-resources/db-1")
  await expect(page.getByRole("status").filter({ hasText: full })).toBeVisible()
})
