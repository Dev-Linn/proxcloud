// Lists are tables of fixed columns: the buttons at the end of a row, and a badge with a long text, are not drawn over
// the column beside theirs at the narrowest width that shows the table (narrower windows get cards).
import { expect, test, type Page } from "@playwright/test"
import { navigate, recordCalls } from "../e2e/mock-calls.ts"

// The cells of the table that draw outside of themselves, or whose text leaves its button or badge, on any side.
async function outside(page: Page, needed: string) {
  const table = page.locator('[data-slot="data-table-desktop"]')
  await expect(table.getByText(needed).first()).toBeVisible()
  await page.evaluate(() => document.fonts.ready)
  return table.locator("th, td").evaluateAll((all) => all.flatMap((cell) => {
    const leaves = (r: DOMRect, box: DOMRect) => r.left < box.left - 1 || r.right > box.right + 1 || r.top < box.top - 1 || r.bottom > box.bottom + 1
    const edge = cell.getBoundingClientRect(), marks = [...cell.querySelectorAll("button, a, svg, [data-slot=badge]")]
    const found = marks.some((e) => leaves(e.getBoundingClientRect(), edge)), nodes = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT)
    for (let n = nodes.nextNode(); n; n = nodes.nextNode()) {
      let cut = n.parentElement!
      if (cut.closest(".sr-only")) continue
      while (cut !== cell && getComputedStyle(cut).textOverflow !== "ellipsis") cut = cut.parentElement!
      const text = document.createRange()
      text.selectNodeContents(n)
      const box = n.parentElement!.closest("button, [data-slot=badge], td, th")!.getBoundingClientRect()
      // Text that ends in dots takes the room of the element that cuts it.
      if ((cut === cell ? [...text.getClientRects()] : [cut.getBoundingClientRect()]).some((r) => leaves(r, box))) return [cell.textContent]
    }
    return found ? [cell.textContent] : []
  }))
}

test("nothing in a list is drawn over the next column", async ({ page }) => {
  // A dev server can lose a module on its first load and leave the page blank: load again.
  await expect(async () => {
    await page.goto("/clients/validations")
    await page.getByRole("button", { name: "Approve" }).first().waitFor({ timeout: 10_000 })
  }).toPass({ timeout: 25_000 })
  expect(await outside(page, "Approve")).toEqual([])

  const region = "a-region-with-a-name-longer-than-its-column"
  const transfer = {
    id: "bt-1", billingProfileId: "bp-0002", status: "PENDING", currency: "EUR", grossAmount: 12345.67,
    referenceNumber: "PROXCLOUD-2026-12-0000000031", invoiceNumber: "INV-2026-12-000031", createdAt: "2026-12-09T11:20:00Z",
    submittedAt: "2026-12-10T11:20:00Z", transferredAt: "2026-12-10T00:00:00Z", bankReference: "FT26123456789012345678901234",
    note: "paid from the account of the holding company", proof: { fileName: "bank-transfer-confirmation-december-2026.pdf" },
  }
  await recordCalls(page, {
    "GET /admin/bank-transfer": [transfer],
    "GET /admin/service": [{ id: "svc-l", name: "Site one", type: "CLOUD", status: "PUBLIC", config: { provider: "proxmox", regions: { [region]: { name: region } } } }],
  })
  await navigate(page, "/clients/bank-transfers")
  expect(await outside(page, transfer.bankReference)).toEqual([])
  // The name ends in dots, and the button keeps all of it.
  await expect(page.getByRole("button", { name: transfer.proof.fileName })).toHaveAttribute("title", transfer.proof.fileName)
  await navigate(page, "/clients/bills") // a sent bill has the button Record payment
  expect(await outside(page, "Record payment")).toEqual([])
  await navigate(page, "/system/cloud-providers")
  expect(await outside(page, region)).toEqual([])
})
