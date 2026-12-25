// A custom menu item's URL placeholders. The admin API offers the ones of src/lib/menu-url-placeholders.json
// (GET /admin/menu/placeholders; internal/platform/admin/custommenu_test.go holds the two together), and the
// portal fills each of them for the signed-in person and the current project.
import { readFileSync } from "node:fs"
import { expect, type Locator, type Page, test } from "@playwright/test"
import { routes } from "./routes.ts"

const names = Object.keys(
  JSON.parse(readFileSync(new URL("../src/lib/menu-url-placeholders.json", import.meta.url), "utf8")),
)
const page_ = routes.find((r) => r.name === "more-custom")!.path

type MenuPlaceholderHooks = {
  query?: string // the item's URL after `${origin}/docs?`
  url?: string // or the item's whole URL
  billing?: object // laid over the billing summary
  latency?: string // the calls (a regular expression) that never answer
  fail?: string // the calls (a regular expression) answered with 500
}

// Opens the custom item whose URL is /docs?<query> on the mock app; resolves to the item's frame.
async function menuPlaceholdersOpen(page: Page, hooks: MenuPlaceholderHooks) {
  await page.addInitScript((h) => {
    const g = globalThis as {
      __mockMenuUrl?: string
      __mockBillingSummary?: object
      __mockLatency?: (call: string) => number | undefined
      __mockFail?: (call: string) => number | undefined
    }
    g.__mockMenuUrl = h.url ?? `${window.location.origin}/docs?${h.query}`
    g.__mockBillingSummary = h.billing
    if (h.latency) g.__mockLatency = (call) => (new RegExp(h.latency!).test(call) ? 600_000 : undefined)
    if (h.fail) g.__mockFail = (call) => (new RegExp(h.fail!).test(call) ? 500 : undefined)
  }, hooks)
  await page.goto(page_)
  return page.locator("iframe")
}

const paramsOf = async (frame: Locator) => Object.fromEntries(new URL((await frame.getAttribute("src"))!).searchParams)

test("a custom menu item's URL gets every offered placeholder filled in", async ({ page }) => {
  const frame = await menuPlaceholdersOpen(page, {
    query: names.map((n) => `${n}={{${n}}}`).join("&"),
    billing: { email: "billing@example.com" },
  })
  // The frame's first address already holds every value.
  expect(await paramsOf(frame)).toEqual({
    "project.id": "prj-aurora",
    "project.name": "aurora-production",
    "user.id": "acct-1",
    "user.email": "dev@example.com",
    "user.firstName": "Dev",
    "user.lastName": "User",
    "billingProfile.id": "bp-acme-1",
    "billingProfile.name": "Dev User",
    "billingProfile.email": "billing@example.com",
  })
})

test("a billing profile's name is the admin console's: its holder's name, else its company, else its email", async ({ page }) => {
  // The summary's fullName is "first last": a blank for a profile without names.
  const frame = await menuPlaceholdersOpen(page, {
    query: "n={{billingProfile.name}}",
    billing: { fullName: " ", firstName: undefined, lastName: undefined, companyName: "Example Ltd", email: "b@example.com" },
  })
  expect(await paramsOf(frame)).toEqual({ n: "Example Ltd" })
  const other = await page.context().newPage()
  const frame2 = await menuPlaceholdersOpen(other, { query: "n={{billingProfile.name}}", billing: { fullName: " ", email: "b@example.com" } })
  expect(await paramsOf(frame2)).toEqual({ n: "b@example.com" })
})

// An item waits only for the reads its URL uses. A read that fails gives no value; one that never answers keeps
// back only an item that uses it. The mock answers every other read in about 0.1 s.
const billingRead = "^GET /project/[^/]+/billing$"
const accountRead = "^GET /account/details$"

for (const [name, latency] of [["the account record", accountRead], ["the billing summary", billingRead]] as const) {
  test(`an item without a placeholder opens while ${name} has not answered`, async ({ page }) => {
    const frame = await menuPlaceholdersOpen(page, { query: "plain=1", latency })
    await expect(frame).toHaveAttribute("src", /\/docs\?plain=1$/, { timeout: 5_000 })
    // Nor does it ask for the account record.
    const calls = await page.evaluate(() => (globalThis as { __mockCalls?: string[] }).__mockCalls ?? [])
    expect(calls.filter((c) => new RegExp(accountRead).test(c))).toEqual([])
  })
}

test("an item that uses only the email opens while the account record and the billing summary have not answered", async ({ page }) => {
  const frame = await menuPlaceholdersOpen(page, { query: "e={{user.email}}", latency: `${accountRead}|${billingRead}` })
  await expect(frame).toHaveAttribute("src", /\/docs\?e=dev%40example\.com$/, { timeout: 5_000 })
})

test("an item whose billing read fails opens with no billing values", async ({ page }) => {
  const frame = await menuPlaceholdersOpen(page, {
    query: "p={{project.id}}&b={{billingProfile.id}}&n={{billingProfile.name}}",
    fail: billingRead,
  })
  await expect(frame).toHaveAttribute("src", /\/docs\?p=prj-aurora&b=&n=$/, { timeout: 5_000 })
})

test("a value arrives as itself and never changes the URL around it", async ({ page }) => {
  await page.goto(page_)
  const rows = [
    ["https://help.example.com/?who={{user.email}}&x=1", { "user.email": "a+b&c=d@example.com" }],
    ["https://help.example.com/u/{{user.lastName}}/x?q=1", { "user.lastName": `O'Brien "Zoë" a/b#c?d e` }],
    ["https://help.example.com/?n={{project.name}}&l={{user.lastName}}", {}],
    ["https://help.example.com/?a={{user.phone}}&b={{billingProfile.vatCode}}&c={{toString}}", { "user.phone": "1" }],
    ["https://help.example.com/?f={{user.firstName}}", { "user.firstName": "{{user.id}}", "user.id": "u1" }],
  ] as const
  const out = await page.evaluate(async (rows) => {
    // The portal's own module, as the dev server serves it to the page.
    const { substituteUrlVariables } = await import("/src/lib/menu-url.ts" as string)
    return rows.map(([url, vars]) => substituteUrlVariables(url, vars))
  }, rows)

  // Each row is its own rule: a run reports every row that fails.
  const email = new URL(out[0])
  expect.soft([...email.searchParams]).toEqual([["who", "a+b&c=d@example.com"], ["x", "1"]])

  const name = new URL(out[1])
  expect.soft(name.pathname.split("/").map(decodeURIComponent)).toEqual(["", "u", `O'Brien "Zoë" a/b#c?d e`, "x"])
  expect.soft([name.search, name.hash]).toEqual(["?q=1", ""])

  // No current value: nothing, never "undefined", "null" or the placeholder.
  expect.soft(out[2]).toBe("https://help.example.com/?n=&l=")
  // A placeholder the API does not offer is left as written.
  expect.soft(out[3]).toBe("https://help.example.com/?a={{user.phone}}&b={{billingProfile.vatCode}}&c={{toString}}")
  // A value holding a placeholder arrives as itself, encoded: it is not filled in.
  expect.soft(out[4]).toBe("https://help.example.com/?f=%7B%7Buser.id%7D%7D")
})

test("a value never fills the scheme or the host of the URL", async ({ page }) => {
  await page.goto(page_)
  const values = ["evil.example", "a b", "x/y@z", "", "https"]
  const templates = [
    "https://{{project.name}}.example.com/x",
    "https://h.example{{project.name}}/x",
    "https://{{user.firstName}}:{{user.lastName}}@h.example/x",
    "{{project.name}}://h.example/x",
    // A browser skips more slashes, backslashes, tabs and newlines after "//" before it reads the host.
    "https:///{{project.name}}/x",
    "https://\\/{{project.name}}/x",
    "https://\t/{{project.name}}/x",
    "https://\n/{{project.name}}/x",
    // A backslash ends the host for a browser; what follows it is not filled either (the safe side).
    "https://example.com\\{{project.name}}",
    "https://example.com\\@{{project.name}}",
  ]
  const out: string[][] = await page.evaluate(
    async ([templates, values]) => {
      const { substituteUrlVariables } = await import("/src/lib/menu-url.ts" as string)
      return templates.map((t) =>
        values.map((v) => substituteUrlVariables(t, { "project.name": v, "user.firstName": v, "user.lastName": v })),
      )
    },
    [templates, values],
  )
  for (const [i, t] of templates.entries()) expect.soft(out[i], t).toEqual(values.map(() => t))
})

test("a value fills the path, the query and the fragment, URL-encoded", async ({ page }) => {
  await page.goto(page_)
  const out: string[] = await page.evaluate(async () => {
    const { substituteUrlVariables } = await import("/src/lib/menu-url.ts" as string)
    const vars = { "project.name": "a b/c?d#e", "project.id": "prj 1" }
    return [
      substituteUrlVariables("https://h.example/{{project.name}}?p={{project.name}}#{{project.name}}", vars),
      // No scheme: filled wherever it stands, as before; such an item is not opened.
      substituteUrlVariables("/docs?p={{project.id}}", vars),
      substituteUrlVariables("{{project.id}}", vars),
    ]
  })
  const enc = "a%20b%2Fc%3Fd%23e"
  expect.soft(out[0]).toBe(`https://h.example/${enc}?p=${enc}#${enc}`)
  expect.soft(out[1]).toBe("/docs?p=prj%201")
  expect.soft(out[2]).toBe("prj%201")
})

test("an item whose URL has no scheme is not opened, as before", async ({ page }) => {
  await menuPlaceholdersOpen(page, { url: "/docs?p={{project.id}}" })
  await expect(page.getByText("This menu item is not configured.")).toBeVisible()
  await expect(page.locator("iframe")).toHaveCount(0)
})

// The item the browser would open: a value in the host would be loaded from the network, not from the mock app.
for (const url of [
  "https:///{{billingProfile.email}}/x",
  "https://\\/{{billingProfile.email}}/x",
  "https://\t/{{billingProfile.email}}/x",
]) {
  test(`the item ${JSON.stringify(url)} does not open the site its value names`, async ({ page }) => {
    const hosts: string[] = []
    await page.route(/^https?:\/\/(?!localhost)/, (r) => {
      hosts.push(new URL(r.request().url()).host)
      return r.fulfill({ body: "<p>x</p>", contentType: "text/html" })
    })
    const frame = await menuPlaceholdersOpen(page, { url, billing: { email: "other.example" } })
    await expect(frame).toHaveCount(1)
    await page.waitForTimeout(1_000)
    expect(await frame.evaluate((f: HTMLIFrameElement) => new URL(f.src).host)).not.toBe("other.example")
    expect(hosts).not.toContain("other.example")
  })
}

test("an empty value does not join a scheme to a host that another value names", async ({ page }) => {
  await menuPlaceholdersOpen(page, {
    url: "https:{{billingProfile.id}}//{{billingProfile.email}}/x",
    billing: { id: "", email: "other.example" },
  })
  await expect(page.getByText("This menu item is not configured.")).toBeVisible()
  await expect(page.locator("iframe")).toHaveCount(0)
})

test("an item with a placeholder only in the host opens while its read has not answered", async ({ page }) => {
  await page.route(/^https?:\/\/(?!localhost)/, (r) => r.fulfill({ body: "x", contentType: "text/html" }))
  const frame = await menuPlaceholdersOpen(page, { url: "https://{{billingProfile.id}}.example.com/x", latency: billingRead })
  await expect(frame).toHaveAttribute("src", "https://{{billingProfile.id}}.example.com/x", { timeout: 5_000 })
})
