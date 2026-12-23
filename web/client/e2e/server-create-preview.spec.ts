import { expect, test } from "@playwright/test"

// What Create server shows before anything is sent: the request body with the password masked, and a monthly price
// on each flavor the price preview rates.

test("the request preview and its Copy button mask the password", async ({ page }) => {
  // The page's own clipboard, so the copied text can be read back on any worker.
  await page.addInitScript(() => {
    const copied: string[] = []
    Object.assign(globalThis, { __copied: copied })
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText: async (text: string) => void copied.push(text) },
    })
  })
  const secret = "Hunter2-only-in-the-create"
  await page.goto("/p/prj-aurora/servers/new")
  await page.getByRole("button", { name: /Ubuntu 24\.04/ }).click()
  await page.getByRole("button", { name: /m1\.small/ }).click()
  await page.getByRole("button", { name: "Password", exact: true }).click()
  await page.getByLabel("Password", { exact: true }).fill(secret)

  const preview = page.locator("pre", { hasText: '"type": "SERVER"' })
  await expect(preview).toContainText('"adminPass": "••••••••"')
  await expect(preview).not.toContainText(secret)

  await page.getByRole("button", { name: "Copy request body" }).click()
  await expect.poll(() => page.evaluate(() => (globalThis as { __copied?: string[] }).__copied?.length)).toBe(1)
  const copied = await page.evaluate(() => (globalThis as { __copied?: string[] }).__copied?.[0] ?? "")
  expect(copied).toContain('"adminPass": "••••••••"')
  expect(copied).not.toContain(secret)
})

test("a flavor the plans rate at zero shows no price, not $0.00", async ({ page }) => {
  await page.addInitScript(() => Object.assign(globalThis, { __mockPrices: { "flavor:flv-medium": 0 } }))
  await page.goto("/p/prj-aurora/servers/new")
  await page.getByRole("button", { name: /Ubuntu 24\.04/ }).click()

  // One preview rates every flavor: once m1.small shows its price, m1.medium's answer is in too.
  await expect(page.getByRole("button", { name: /m1\.small/ })).toContainText("$11.00 /mo")
  const medium = page.getByRole("button", { name: /m1\.medium/ })
  await expect(medium).toContainText("2 vCPU")
  await expect(medium).not.toContainText("$")
  await expect(medium).not.toContainText("/mo")
})

// The page asks for the flavors in one price request and for the volumes of the selection in another. A total without
// one of them would read as the whole price, and a failed read as "no price".
test("a failed price request shows the error and no total, and Try again reads it", async ({ page }) => {
  await page.addInitScript(() => {
    const hooks = globalThis as { __pricesDown?: boolean; __mockFail?: (call: string) => number | undefined }
    hooks.__pricesDown = true
    hooks.__mockFail = (call) => (hooks.__pricesDown && call.startsWith("POST /pricing/") ? 500 : undefined)
  })
  const up = (on: boolean) => page.evaluate((v) => void Object.assign(globalThis, { __pricesDown: !v }), on)
  await page.goto("/p/prj-aurora/servers/new")
  const price = page.getByTestId("create-price")
  let failed = price.getByRole("alert").filter({ hasText: "The price could not be read: Mock failure" })

  // The flavors' request fails.
  await page.getByRole("button", { name: /m1\.small/ }).waitFor()
  await expect(failed).toBeVisible()
  await page.getByRole("button", { name: /m1\.small/ }).click()
  await expect(failed).toBeVisible()
  await expect(price).not.toContainText("$")
  await up(true)
  await price.getByRole("button", { name: "Try again" }).click()
  await expect(price).toContainText("Per month")
  await expect(failed).toHaveCount(0)

  // The volumes' request fails: the flavor's price alone is not the total. It fails without a text, as an empty 502 over
  // HTTP/2 does, and that is a failure too.
  await page.evaluate(() => void Object.assign(globalThis, { __mockFailMessage: "" }))
  failed = price.getByRole("alert").filter({ hasText: "The price could not be read: HTTP 500" })
  await up(false)
  await page.getByRole("button", { name: /Ubuntu 24\.04/ }).click()
  await page.getByLabel("Boot volume storage type").click()
  await page.getByRole("option").first().click()
  await expect(failed).toBeVisible()
  await expect(price).not.toContainText("$")
  await up(true)
  await price.getByRole("button", { name: "Try again" }).click()
  await expect(failed).toHaveCount(0)
  await expect(price).toContainText(/Per month\$1[2-9]\./) // 11.00 for the flavor, and the volume

  // A larger volume whose price fails and is read again: until that answer is there, the smaller one's price is not shown.
  await up(false)
  await page.getByLabel("Size (GiB)").first().fill("500")
  await expect(failed).toBeVisible()
  await up(true)
  await page.evaluate(() => void Object.assign(globalThis, { __mockLatency: (call: string) => (call.startsWith("POST /pricing/") ? 2000 : undefined) }))
  await price.getByRole("button", { name: "Try again" }).click()
  await expect(failed).toHaveCount(0)
  expect(await price.textContent()).not.toMatch(/Per month\$/)
  await expect(price).toContainText(/Per month\$[2-9]\d\./)
})

test("a flavor a rule cannot rate says so and leaves the other flavors their price", async ({ page }) => {
  await page.addInitScript(() => Object.assign(globalThis, { __mockPriceErrors: { "flavor:flv-medium": "The price plan cannot rate this resource" } }))
  await page.goto("/p/prj-aurora/servers/new")
  await page.getByRole("button", { name: /Ubuntu 24\.04/ }).click()
  const price = page.getByTestId("create-price")
  const medium = page.getByRole("button", { name: /m1\.medium/ })
  await expect(page.getByRole("button", { name: /m1\.small/ })).toContainText("$11.00 /mo")
  await expect(medium).toContainText("Price could not be read")

  await medium.click()
  await expect(price.getByRole("alert")).toContainText("The price could not be read: The price plan cannot rate this resource")
  await expect(price).not.toContainText("$")
  await page.getByRole("button", { name: /m1\.small/ }).click()
  await expect(price).toContainText("Per month")
  await expect(price.getByRole("alert")).toHaveCount(0)
})

test("password create warns for root and clears the warning for a normal username", async ({ page }) => {
  await page.goto("/docs")
  await page.getByRole("heading").first().waitFor()
  // Start outside the project so its first init read sees a provider that supports custom usernames.
  await page.evaluate(async () => {
    const apiPath = "/src/lib/api.ts", routerPath = "/src/mocks/router.ts"
    const { setMockHandler } = await import(/* @vite-ignore */ apiPath)
    const { dispatch } = await import(/* @vite-ignore */ routerPath)
    setMockHandler(async (path: string, opts: { method?: string }) => {
      const answer = await dispatch(path, opts)
      if (path === "/init/prj-aurora") {
        answer.data.features["svc-proxmox-1"].push("userData")
      }
      return answer
    })
    history.pushState({}, "", "/p/prj-aurora/servers/new")
    dispatchEvent(new PopStateEvent("popstate"))
  })
  await page.getByRole("button", { name: /Ubuntu 24\.04/ }).click()
  await page.getByRole("button", { name: /m1\.small/ }).click()
  await page.getByRole("button", { name: "Password", exact: true }).click()

  const username = page.getByLabel("Username (optional)")
  const warning = page.getByTestId("root-login-warning")
  await username.fill(" root ")
  await expect(warning).toBeVisible()
  await expect(warning).toContainText(/accept root's password over SSH/)

  await username.fill("rooty")
  await expect(warning).toHaveCount(0)
})
