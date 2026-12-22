import { expect, test, type Page } from "@playwright/test"
import { sections } from "../src/docs/manifest.ts"
import { headingIds, type Node } from "../src/lib/heading-ids.ts"

// Once the fonts and screenshots are in, the heading is at the top of the page, below the sticky header and not under it.
// A heading too near the end of its guide to reach the top is lower down, with the page scrolled to its end.
async function expectLandedOn(page: Page, name: string) {
  await page.waitForLoadState("networkidle")
  const heading = page.getByRole("heading", { name, exact: true })
  await expect(heading).toBeInViewport()
  const header = (await page.locator("header").boundingBox())!
  await expect.poll(async () => (await heading.boundingBox())!.y).toBeGreaterThanOrEqual(header.height)
  const atEnd = await page.evaluate(() => window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1)
  if (!atEnd) await expect.poll(async () => (await heading.boundingBox())!.y).toBeLessThan(header.height + 100)
}

test("a guide URL with a fragment opens at its heading", async ({ page }) => {
  await page.goto("/docs/guides/kubernetes#replace-a-node")
  await expectLandedOn(page, "Replace a node")
  await page.goto("/docs/guides/kubernetes#kubernetes-clusters")
  await expectLandedOn(page, "Kubernetes clusters")

  // Another guide from the sidebar still opens at its top.
  await page.getByRole("link", { name: "Networking", exact: true }).click()
  await expect(page.getByRole("heading", { level: 1, name: "Networking" })).toBeVisible()
  await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0)
})

// Holds the web fonts and screenshots back until the returned function is called: their arrival moves the text.
// They then arrive in the order of a real load, the fonts first.
async function holdAssets(page: Page) {
  const hold = async (files: RegExp) => {
    let release = () => {}
    const held = new Promise<void>((resolve) => { release = resolve })
    await page.route(files, async (route) => {
      await held
      await route.continue()
    })
    return release
  }
  const releaseFonts = await hold(/\.woff2/)
  const releaseScreenshots = await hold(/\/docs-img\//)
  return async () => {
    releaseFonts()
    await page.evaluate(async () => { await document.fonts.ready })
    releaseScreenshots()
  }
}

for (const width of [1280, 390]) {
  test.describe(`${width} px wide`, () => {
    test.use({ viewport: { width, height: 800 } })

    for (const [url, name] of [
      ["/docs/guides/kubernetes#tls-from-a-secret", "TLS from a Secret"],
      ["/docs/guides/networks#reaching-the-internet", "Reaching the internet"],
      ["/docs/guides/volumes#snapshots", "Snapshots"],
      ["/docs/getting-started/first-server#step-4--reach-it-from-the-internet", "Step 4 — Reach it from the internet"],
    ]) {
      test(`fonts and screenshots that arrive late do not move ${name} away`, async ({ page }) => {
        const release = await holdAssets(page)
        await page.goto(url, { waitUntil: "commit" })
        await expect(page.getByRole("heading", { name, exact: true })).toBeInViewport()
        await release()
        await expectLandedOn(page, name)
      })
    }

    test("fonts that arrive after a click do not move the heading away", async ({ page }) => {
      const release = await holdAssets(page)
      await page.goto("/docs/guides/kubernetes", { waitUntil: "commit" })
      await page.getByRole("link", { name: "Replace a node" }).click()
      await expect(page.getByRole("heading", { name: "Replace a node" })).toBeInViewport()
      await release()
      await expectLandedOn(page, "Replace a node")
    })

    test("a reader who scrolled on is not pulled back", async ({ page }) => {
      const release = await holdAssets(page)
      await page.goto("/docs/guides/kubernetes#tls-from-a-secret", { waitUntil: "commit" })
      await expect(page.getByRole("heading", { name: "TLS from a Secret" })).toBeInViewport()
      // As the scrollbar or a search in the page does: no wheel, touch or key event comes with it.
      await page.evaluate(() => window.scrollTo(0, 0))
      await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))))
      await release()
      await page.waitForLoadState("networkidle")
      expect(await page.evaluate(() => window.scrollY)).toBeLessThan(1000)
    })

    for (const input of ["wheel", "touchmove", "PageUp"]) {
      test(`a first scroll by ${input} is kept when a screenshot arrives in the same frame`, async ({ page }) => {
        const release = await holdAssets(page)
        await page.goto("/docs/getting-started/first-server#step-4--reach-it-from-the-internet", { waitUntil: "commit" })
        const heading = page.getByRole("heading", { name: "Step 4 — Reach it from the internet" })
        await expect(heading).toBeInViewport()
        await release()
        await expectLandedOn(page, "Step 4 — Reach it from the internet")
        const before = (await heading.boundingBox())!.y
        // The browser sends the input before it scrolls. The screenshot below the heading then changes the page's height.
        await page.evaluate((input) => {
          window.dispatchEvent(input === "PageUp" ? new KeyboardEvent("keydown", { key: input }) : new Event(input))
          window.scrollBy(0, -200)
          document.querySelector<HTMLElement>('img[src$="server-detail.png"]')!.style.height = "900px"
        }, input)
        await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))))
        expect((await heading.boundingBox())!.y).toBeCloseTo(before + 200, 0)
      })
    }

    test("the link that Tab reached stays in place when the screenshots arrive", async ({ page }) => {
      const release = await holdAssets(page)
      await page.goto("/docs/guides/networks#reaching-the-internet", { waitUntil: "commit" })
      await expect(page.getByRole("heading", { name: "Reaching the internet" })).toBeFocused()
      await page.keyboard.press("Tab")
      const link = page.locator("main a:focus")
      await expect(link).toBeInViewport()
      const before = (await link.boundingBox())!.y
      await release()
      await page.waitForLoadState("networkidle")
      // The fonts can still move it by a line or two.
      expect(Math.abs((await link.boundingBox())!.y - before)).toBeLessThan(60)
    })
  })
}

test("Tab continues from the heading a URL opened at", async ({ page }) => {
  await page.goto("/docs/guides/load-balancers")
  await page.getByRole("link", { name: "Options" }).click()
  const heading = page.getByRole("heading", { name: "Options", exact: true })
  await expect(heading).toBeFocused()
  await expect(heading).toHaveCSS("outline-style", "none")

  await page.goto("/docs/self-hosting/sso#the-two-sign-in-flows")
  await expect(page.getByRole("heading", { name: "The two sign-in flows" })).toBeFocused()
  await page.keyboard.press("Tab")
  await expect(page.locator("main a:focus")).toHaveText("the pinned value")
})

test("Back returns to where the reader was", async ({ page }) => {
  await page.goto("/docs/guides/kubernetes")
  await page.waitForLoadState("networkidle")
  await page.evaluate(async () => { await document.fonts.ready })
  const link = page.getByRole("link", { name: "Replace a node" })
  await link.scrollIntoViewIfNeeded()
  const before = await page.evaluate(() => window.scrollY)
  await link.click()
  await expectLandedOn(page, "Replace a node")
  await page.goBack()
  await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(before)
})

test("a link inside a guide goes to its heading on the same page and on another", async ({ page }) => {
  await page.goto("/docs/guides/kubernetes")
  await page.getByRole("link", { name: "Replace a node" }).click()
  await expect(page).toHaveURL(/\/docs\/guides\/kubernetes#replace-a-node$/)
  await expectLandedOn(page, "Replace a node")

  await page.goto("/docs/guides/load-balancers")
  await page.getByRole("link", { name: "TLS from a Secret" }).click()
  await expect(page).toHaveURL(/\/docs\/guides\/kubernetes#tls-from-a-secret$/)
  await expectLandedOn(page, "TLS from a Secret")
})

test("every fragment link in the guides has a heading to land on", async ({ page }) => {
  const ids = new Map<string, string[]>()
  const links: Array<{ from: string; path: string; id: string }> = []
  for (const { slug } of sections.flatMap((s) => s.pages)) {
    const from = `/docs/${slug}`
    await page.goto(from)
    await expect(page.locator("main h1")).toBeVisible()
    ids.set(from, await page.locator("main :is(h1, h2, h3, h4, h5, h6)[id]").evaluateAll((els) => els.map((el) => el.id)))
    const hrefs = await page.locator('main a[href*="#"]').evaluateAll((els) => els.map((el) => (el as HTMLAnchorElement).href))
    for (const href of hrefs) {
      const url = new URL(href)
      if (url.origin === new URL(page.url()).origin) links.push({ from, path: url.pathname, id: url.hash.slice(1) })
    }
  }
  expect(links.length).toBeGreaterThan(0)
  const broken = links.filter((l) => !ids.get(l.path)?.includes(l.id)).map((l) => `${l.from} -> ${l.path}#${l.id}`)
  expect(broken, `${broken.length} of ${links.length} fragment links are broken`).toEqual([])
})

test("heading ids follow GitHub's rule, repeated headings included", () => {
  const heading = (...children: Node[]): Node => ({ type: "element", tagName: "h2", children })
  const words = (value: string): Node => ({ type: "text", value })
  const headings: Node[] = [
    heading(words("Step 1 — What you'll need")),
    heading(words("The "), { type: "element", tagName: "code", children: [words("node_setup")] }, words(" row")),
    heading(words("Limits")),
    { type: "element", tagName: "p", children: [words("Limits")] },
    heading(words("Limits")),
    heading(words("Limits 1")),
    heading(words("Limits")),
  ]
  headingIds()({ type: "root", children: headings })
  expect(headings.map((n) => n.properties?.id)).toEqual([
    "step-1--what-youll-need", "the-node_setup-row", "limits", undefined, "limits-1", "limits-1-1", "limits-2",
  ])
})
