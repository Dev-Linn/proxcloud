import { AxeBuilder } from "@axe-core/playwright"
import { expect, test } from "@playwright/test"

const fixture = "/e2e/fixtures/registry.html"
const repository = { name: "demo/apps/api" }

test("repository disclosure supports the keyboard and never shows another repository's tags", async ({ page }) => {
  await page.goto(fixture)
  const api = page.getByRole("button", repository)
  await expect(api).toHaveAttribute("aria-expanded", "false")
  await page.keyboard.press("Tab")
  await expect(api).toBeFocused()
  await page.keyboard.press("Enter")
  await expect(api).toHaveAttribute("aria-expanded", "true")
  const tags = page.getByRole("list", { name: "Tags" })
  await expect(tags.getByText("stable")).toBeVisible()
  await expect(tags.getByText(`sha256:${"0123456789abcdef".repeat(4)}`)).toBeVisible()
  await expect(tags.getByText("128 MiB")).toBeVisible()
  await expect(tags.getByText(/May 2026/)).toBeVisible()
  await expect(tags.getByText("—", { exact: true })).toHaveCount(2)
  await page.getByRole("button", { name: "demo/jobs" }).press("Space")
  await expect(api).toHaveAttribute("aria-expanded", "false")
  await expect(tags).toHaveCount(0)
  const empty = page.getByText("No tags in this repository")
  await expect(empty).toBeVisible()
  await page.keyboard.press("Space")
  await expect(empty).toBeHidden()
})

test("loading, empty and failure states are independent of storage usage", async ({ page }) => {
  await page.goto(`${fixture}?state=loading`)
  await expect(page.getByRole("status")).toHaveText(["Loading storage usage…", "Loading repositories…"])
  await page.goto(`${fixture}?state=empty`)
  await expect(page.getByText("No repositories yet")).toBeVisible()
  await expect(page.getByRole("meter")).toHaveAttribute("aria-valuenow", "0")
  await page.goto(`${fixture}?state=error`)
  await expect(page.getByRole("alert")).toHaveCount(2)
  await page.getByRole("button", { name: "Retry repositories" }).click()
  await expect(page.getByRole("button", repository)).toBeVisible()
  await expect(page.getByRole("alert")).toHaveText("Could not load storage usage.")
})

test("tags can load and retry without replacing the repository list", async ({ page }) => {
  await page.goto(`${fixture}?state=loading-tags`)
  await page.getByRole("button", repository).click()
  await expect(page.getByRole("status")).toHaveText("Loading tags…")
  await page.goto(`${fixture}?state=error-tags`)
  await page.getByRole("button", repository).click()
  await expect(page.getByRole("alert")).toContainText("Could not load tags.")
  await page.getByRole("button", { name: "Retry tags" }).click()
  await expect(page.getByText("stable")).toBeVisible()
  await expect(page.getByRole("button", repository)).toHaveAttribute("aria-expanded", "true")
})

test("usage distinguishes remaining, full, over, zero and unknown quotas", async ({ page }) => {
  const meter = page.getByRole("meter", { name: "Project registry storage" })
  await page.goto(fixture)
  await expect(page.getByText("3 GiB remaining")).toBeVisible()
  await expect(meter).toHaveAttribute("aria-valuetext", "1 GiB used of 4 GiB")
  await page.goto(`${fixture}?state=full`)
  await expect(page.getByText("Quota reached")).toBeVisible()
  await page.goto(`${fixture}?state=over`)
  await expect(page.getByText(/1 GiB over quota/)).toBeVisible()
  await expect(meter).toHaveAttribute("aria-valuetext", "3 GiB used of 2 GiB")
  await expect(meter).toHaveAttribute("aria-valuenow", String(2 * 1024 ** 3))
  await expect(meter).toHaveAttribute("aria-valuemax", String(2 * 1024 ** 3))
  await page.goto(`${fixture}?state=zero`)
  await expect(page.getByText("0 B used of 0 B")).toBeVisible()
  await expect(meter).toHaveCount(0)
  await page.goto(`${fixture}?state=unknown`)
  await expect(page.getByText(/Quota unavailable/)).toBeVisible()
  await expect(meter).toHaveCount(0)
})

for (const theme of ["light", "dark"]) {
  test(`long names and digests fit a narrow screen; axe [${theme}]`, async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 800 })
    await page.goto(`${fixture}?theme=${theme}&state=over`)
    await page.getByRole("button", repository).click()
    await expect(page.getByText(`sha512:${"a".repeat(128)}`)).toBeVisible()
    await page.evaluate(() => document.fonts.ready)
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)
    const results = await new AxeBuilder({ page })
      .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
      .analyze()
    expect(results.violations).toEqual([])
  })
}
