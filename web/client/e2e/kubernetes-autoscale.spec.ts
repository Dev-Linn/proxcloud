import { expect, test } from "@playwright/test"

// Autoscaling a node group against the mock API, which refuses what the API refuses. The fields, their check and what
// is sent are in e2e-smoke/kubernetes-autoscale.spec.ts, on the production build.
test("a node group is autoscaled after the platform update, keeps its live nodes, and goes back to a count", async ({ page }) => {
  await page.goto("/p/prj-aurora/kubernetes/res-pc-c-healthy")
  const cell = (name: string) => page.getByRole("cell", { name, exact: true })
  const dialog = page.getByRole("dialog", { name: "Edit node groups" })
  const apply = dialog.getByRole("button", { name: "Apply changes" })
  await page.getByRole("button", { name: "Edit node groups" }).click()
  await dialog.getByRole("switch", { name: "Autoscale" }).click()
  await apply.click()
  await expect(page.getByText("Autoscaling needs a newer platform version of this cluster.")).toBeVisible()
  await page.evaluate(async () => {
    const { db } = await import(/* @vite-ignore */ "/src/mocks/db.ts" as string)
    db.cloud.find((r: { id: string }) => r.id === "res-pc-c-healthy").data.cluster.chart_version = "0.2.0"
  })

  await dialog.getByLabel("Max", { exact: true }).fill("16")
  await apply.click()
  await expect(page.getByText("A cluster holds at most 15 workers, with each autoscaled group counted at its maximum")).toBeVisible()
  await dialog.getByLabel("Min", { exact: true }).fill("1")
  await dialog.getByLabel("Max", { exact: true }).fill("6")
  await apply.click()
  await expect(cell("1–6 (auto)")).toBeVisible()

  await page.getByRole("button", { name: "Edit node groups" }).click()
  await dialog.getByRole("switch", { name: "Autoscale" }).click()
  await expect(dialog.getByLabel("Nodes", { exact: true })).toHaveValue("3")
  await apply.click()
  await expect(cell("1–6 (auto)")).toHaveCount(0)
})
