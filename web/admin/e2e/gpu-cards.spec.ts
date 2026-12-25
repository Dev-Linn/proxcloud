import { expect, test } from "@playwright/test"

test("the GPU tab lists each card with its place, its holder and its problems, and sorts a server's GPUs", async ({ page }) => {
  await page.goto("/system/cloud-providers/svc-proxmox-01")
  await page.getByRole("tab", { name: "GPU" }).click()
  const scanned = page.getByRole("row", { name: /0000:86:00\.0/ })
  await expect(scanned).toContainText("5.0 GT/s x16")
  await expect(scanned).toContainText("train-1 (131)")
  const unknown = page.getByRole("row", { name: /0000:41:00\.0/ })
  await expect(unknown).toContainText("unknown")
  await expect(unknown).toContainText("free")
  await expect(unknown).toContainText("Run gpu-scan.py on the node")
  const pending = page.getByRole("row", { name: /0000:42:00\.0/ })
  await expect(pending).toContainText("train-2 (132)")
  await expect(pending).toContainText("in use until the server stops")
  await expect(pending).toContainText("stop the server or revert the pending change")
  // One button for the server, at its first card.
  await page.getByRole("button", { name: "Sort the GPUs of train-1" }).click()
  await expect(page.getByText("GPUs sorted.")).toBeVisible()
})
