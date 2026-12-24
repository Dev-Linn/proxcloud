import { expect, test } from "@playwright/test"

const project = "/p/prj-aurora"

test("gpuSameSocket is offered for two or more GPUs, sent, and checked against the free ones", async ({ page }) => {
  await page.goto(`${project}/servers/new`)
  await page.getByRole("button", { name: /Ubuntu 24\.04/ }).click()
  const choice = page.getByRole("checkbox", { name: "Only create the server if all its GPUs share one CPU socket" })
  const preview = page.locator("pre", { hasText: '"type": "SERVER"' })

  await page.getByRole("button", { name: /g1\.a10/ }).click()
  await expect(preview).toContainText('"flavorId"')
  await expect(choice).toHaveCount(0)

  await page.getByRole("button", { name: /g4\.a100/ }).click()
  await expect(choice).not.toBeChecked()
  await expect(preview).not.toContainText("gpuSameSocket")
  await choice.click()
  await expect(preview).toContainText('"gpuSameSocket": true')
  // Four are free on one host, three of them on one socket.
  await expect(page.getByText("no host has 4 free GPUs known to share a CPU socket (3 at most).").first()).toBeVisible()
  await choice.click()
  await expect(page.getByText("known to share a CPU socket (3 at most)")).toHaveCount(0)
})

for (const [groups, text] of [
  [[[0, 1, 2], [3]], "On 2 CPU sockets: GPUs 0-2 | GPU 3."],
  [[[0, 2], [1, 3]], "On 2 CPU sockets: GPUs 0, 2 | GPUs 1, 3."],
  [[[0, 1, 2, 3]], "All share one CPU socket."],
  [null, "Which of them share a CPU socket is not known."],
] as const) {
  test(`a server's page says: ${text}`, async ({ page }) => {
    await page.addInitScript((g) => Object.assign(globalThis, { __mockServerGpu: { model: "nvidia-3090", count: 4, sockets: 2, groups: g } }), groups)
    await page.goto(`${project}/servers`)
    await page.getByRole("link", { name: "web-01" }).first().click()
    await expect(page.getByText("4 × nvidia-3090")).toBeVisible()
    await expect(page.getByText(text)).toBeVisible()
  })
}
