import { AxeBuilder } from "@axe-core/playwright"
import { expect, test, type Locator, type Page } from "@playwright/test"

const path = "/p/prj-aurora/registry"
const GIB = 1024 ** 3
type Hooks = {
  __mockCalls?: string[]
  __mockFail?: (call: string) => number | undefined
  __mockLatency?: (call: string) => number | undefined
  __mockRegistry?: object
  __mockNoImages?: boolean
  __mockTagDeleted?: object
}
const calls = (page: Page) => page.evaluate(() => (globalThis as Hooks).__mockCalls ?? [])
const fail = (page: Page, call: string) => page.addInitScript((c) => {
  ;(globalThis as Hooks).__mockFail = (made) => (made.includes(c) ? 503 : undefined)
}, call)
const answer = (page: Page) => page.evaluate(() => { (globalThis as Hooks).__mockFail = undefined })
const repository = (page: Page, name: string) => page.getByRole("button", { name, exact: true })

// The mock answers every call the page makes.
let unanswered: string[]
test.beforeEach(({ page }) => {
  unanswered = []
  page.on("console", (m) => { if (m.text().includes("[mock] no handler")) unanswered.push(m.text()) })
})
test.afterEach(() => expect(unanswered).toEqual([]))

test("is hidden where the site has no registry, also when the operator's menu has a link called Registry", async ({ page }) => {
  // The menu's answer is slow: the entry must not be there while it is on its way, and the page must ask for nothing.
  await page.addInitScript(() => {
    ;(globalThis as Hooks).__mockLatency = (call) => (call.startsWith("GET /init/") ? 1500 : undefined)
  })
  await page.goto("/p/prj-staging/registry")
  const entry = page.getByRole("link", { name: "Container registry", exact: true })
  await expect(page.getByRole("link", { name: "Servers", exact: true })).toBeVisible()
  expect(await entry.count()).toBe(0)
  await expect(page.getByText("Container registry is not available in this project", { exact: true })).toBeVisible()
  await expect(entry).toHaveCount(0)
  await expect(page.getByRole("link", { name: "Registry", exact: true })).toHaveAttribute("href", "/p/prj-staging/more/registry")
  expect((await calls(page)).filter((c) => c.includes("/registry"))).toEqual([])

  await page.goto(path)
  await expect(entry).toBeVisible()
  await expect(page.getByRole("heading", { level: 1, name: "Container registry" })).toBeVisible()
})

test("a project that is not attached to the site's registry is told so, once", async ({ page }) => {
  await page.goto("/p/prj-icarus/registry")
  await expect(page.getByText("Container registry is not available in this project", { exact: true })).toBeVisible()
  await expect(page.getByRole("alert")).toHaveCount(0)
  await expect(page.getByRole("tab")).toHaveCount(0)
  // Attached meanwhile by the operator: no reload is needed.
  const asked = async () => (await calls(page)).filter((c) => c === "GET /project/prj-icarus/registry").length
  const before = await asked()
  await page.getByRole("button", { name: "Check again" }).click()
  await expect.poll(asked).toBeGreaterThan(before)
  await expect(page.getByText("Container registry is not available in this project", { exact: true })).toBeVisible()
})

test("is hidden when the menu cannot be read", async ({ page }) => {
  await fail(page, "GET /init/")
  await page.goto(path)
  await expect(page.getByText("This project's menu could not be loaded", { exact: true })).toBeVisible()
  await expect(page.getByText(/Your operator/)).toHaveCount(0)
  await expect(page.getByRole("link", { name: "Servers", exact: true })).toBeVisible()
  await expect(page.getByRole("link", { name: "Container registry", exact: true })).toHaveCount(0)
})

test("repositories open with the keyboard, one at a time, and the list goes on", async ({ page }) => {
  await page.goto(path)
  const api = repository(page, "apps/api")
  await expect(api).toHaveAttribute("aria-expanded", "false")
  await api.press("Enter")
  await expect(api).toHaveAttribute("aria-expanded", "true")
  const tags = page.getByRole("list", { name: "Tags" })
  await expect(tags.getByRole("heading", { name: "stable" })).toBeVisible()
  await expect(tags.getByText(`sha256:${"0123456789abcdef".repeat(4)}`)).toBeVisible()
  await expect(tags.getByText("128 MiB").first()).toBeVisible()
  await expect(tags.getByText(/May 2026/).first()).toBeVisible()
  await repository(page, "jobs").press("Space")
  await expect(api).toHaveAttribute("aria-expanded", "false")
  await expect(tags).toHaveCount(0)
  await expect(page.getByText("No tags in this repository")).toBeVisible()

  const long = repository(page, `tools/${"x".repeat(120)}`)
  await expect(long).toHaveCount(0)
  await page.getByRole("button", { name: "Load more" }).click()
  await expect(long).toBeVisible()
  await expect(api).toBeVisible()
})

test("deletes a tag after a warning; one a function needs is refused with its name", async ({ page }) => {
  await page.goto(path)
  await repository(page, "apps/api").click()
  const dialog = page.getByRole("dialog", { name: "Delete tag?" })

  await page.getByRole("button", { name: "Delete tag stable" }).click()
  await expect(dialog).toContainText("The portal does not know which clusters or servers use the image.")
  await expect(dialog).toContainText("Only space that no other tag or image uses comes back")
  await expect(dialog).toContainText("The images inside a multi-platform image are deleted with it")
  await dialog.getByRole("button", { name: "Delete tag" }).click()
  await expect(dialog.getByRole("alert")).toHaveText("Function hello-api needs this image")
  await dialog.getByRole("button", { name: "Cancel" }).click()
  await expect(page.getByRole("heading", { name: "stable" })).toBeVisible()

  await page.getByRole("button", { name: "Delete tag 1.4.0" }).click()
  await dialog.getByRole("button", { name: "Delete tag" }).click()
  await expect(dialog).toHaveCount(0)
  await expect(page.getByRole("heading", { name: "1.4.0" })).toHaveCount(0)
  expect(await calls(page)).toContain("DELETE /project/prj-aurora/registry/tags?repository=apps%2Fapi&tag=1.4.0")
  await expect(page.getByText("Tag and image deleted", { exact: true })).toBeVisible()
})

for (const [what, answer, title, text] of [
  ["the image stays", { imageDeleted: false }, "Tag deleted", "The image stays: another tag, another image or a function needs it."],
  ["the image is still to be deleted", { imageDeleted: false, cleanupPending: true }, "Tag deleted, its image is not yet", /goes on by itself.*Until then the image can still be pulled/],
  ["one inside it is still to be deleted", { cleanupPending: true }, "Tag and image deleted, one inside it is not yet", /goes on by itself.*Until then the image that was inside can still be pulled/],
] as const) {
  test(`deletes a tag and says what became of the image: ${what}`, async ({ page }) => {
    await page.addInitScript((a) => { (globalThis as Hooks).__mockTagDeleted = a }, answer)
    await page.goto(path)
    await repository(page, "apps/api").click()
    await page.getByRole("button", { name: "Delete tag 1.4.0" }).click()
    await page.getByRole("dialog", { name: "Delete tag?" }).getByRole("button", { name: "Delete tag" }).click()
    await expect(page.getByRole("dialog")).toHaveCount(0)
    await expect(page.getByText(title, { exact: true })).toBeVisible()
    await expect(page.getByText(text)).toBeVisible()
    await expect(page.getByText("Tag and image deleted", { exact: true })).toHaveCount(0)
  })
}

// Closed while its request runs, a dialog would close the next one or lose what the request answers.
async function staysOpen(page: Page, dialog: Locator) {
  await expect(dialog.getByRole("button", { name: "Cancel" })).toBeDisabled()
  await page.keyboard.press("Escape")
  await page.mouse.click(5, 5)
  await dialog.getByRole("button", { name: "Close" }).click()
  await expect(dialog).toBeVisible()
}
const slow = (page: Page, method: string) => page.evaluate((m) => {
  ;(globalThis as Hooks).__mockLatency = (call) => (call.startsWith(m) ? 3000 : undefined)
}, method)

test("a dialog cannot be dismissed while its request runs", async ({ page }) => {
  await page.goto(path)
  await repository(page, "apps/api").click()
  await page.getByRole("button", { name: "Delete tag 1.4.0" }).click()
  const remove = page.getByRole("dialog", { name: "Delete tag?" })
  await slow(page, "DELETE")
  await remove.getByRole("button", { name: "Delete tag" }).click()
  await staysOpen(page, remove)
  await expect(remove).toHaveCount(0)

  await page.getByRole("tab", { name: "Access tokens" }).click()
  await page.getByRole("button", { name: "Revoke access token laptop" }).click()
  const revoke = page.getByRole("dialog", { name: "Revoke access token?" })
  await revoke.getByRole("button", { name: "Revoke" }).click()
  await staysOpen(page, revoke)
  await expect(revoke).toHaveCount(0)

  await page.getByRole("button", { name: "New access token" }).click()
  const create = page.getByRole("dialog", { name: "New access token" })
  await create.getByLabel("Name", { exact: true }).fill("deploy")
  await slow(page, "POST")
  await create.getByRole("button", { name: "Create token" }).click()
  await staysOpen(page, create)
  // The token arrives, and a click beside the dialog does not lose it.
  const created = page.getByRole("dialog", { name: "Access token created" })
  await expect(created.getByLabel("Access token", { exact: true })).toHaveValue(/^pcr_/)
  await page.mouse.click(5, 5)
  await expect(created).toBeVisible()
  await created.getByRole("button", { name: "Done" }).click()
  await expect(created).toHaveCount(0)
  await expect(page.getByRole("row").filter({ hasText: "deploy" })).toHaveCount(1)
})

test("the first token was made and the list cannot be read again: it does not say that there is none", async ({ page }) => {
  await page.goto(path)
  await page.getByRole("tab", { name: "Access tokens" }).click()
  for (const name of ["ci-runner", "laptop"]) {
    await page.getByRole("button", { name: `Revoke access token ${name}` }).click()
    await page.getByRole("dialog").getByRole("button", { name: "Revoke" }).click()
    await expect(page.getByRole("dialog")).toHaveCount(0)
  }
  await expect(page.getByText("No access tokens")).toBeVisible()
  await page.evaluate(() => {
    const list = (call: string) => call.startsWith("GET ") && call.endsWith("/registry/tokens")
    ;(globalThis as Hooks).__mockFail = (call) => (list(call) ? 503 : undefined)
    ;(globalThis as Hooks).__mockLatency = (call) => (list(call) ? 1500 : undefined)
  })
  await page.getByRole("button", { name: "New access token" }).click()
  await page.getByLabel("Name", { exact: true }).fill("deploy")
  await page.getByRole("button", { name: "Create token" }).click()
  await page.getByRole("button", { name: "Done" }).click()
  // Nor while it is still being read.
  expect(await page.getByText("No access tokens").count()).toBe(0)
  await expect(page.getByRole("alert")).toHaveCount(0)
  await expect(page.getByRole("alert")).toContainText("Could not load access tokens")
  await expect(page.getByText("No access tokens")).toHaveCount(0)
  await answer(page)
  await page.getByRole("button", { name: "Retry access tokens" }).click()
  await expect(page.getByRole("row").filter({ hasText: "deploy" })).toBeVisible()
  await expect(page.getByRole("alert")).toHaveCount(0)
})

test("the login line of a new token is tried again beside the token", async ({ page }) => {
  await page.addInitScript(() => { (globalThis as Hooks).__mockFail = (call) => (call === "GET /project/prj-aurora/registry" ? 503 : undefined) })
  await page.goto(path)
  await page.getByRole("tab", { name: "Access tokens" }).click()
  await page.getByRole("button", { name: "New access token" }).click()
  await page.getByLabel("Name", { exact: true }).fill("deploy")
  await page.getByRole("button", { name: "Create token" }).click()
  const created = page.getByRole("dialog", { name: "Access token created" })
  await expect(created.getByRole("alert")).toContainText("Could not load login command")
  const secret = await created.getByLabel("Access token", { exact: true }).inputValue()
  await answer(page)
  await created.getByRole("button", { name: "Retry login command" }).click()
  await expect(created.getByRole("region", { name: "login command" })).toBeVisible()
  await expect(created.getByLabel("Access token", { exact: true })).toHaveValue(secret)
})

test("Refresh shows an image pushed from outside", async ({ page }) => {
  await page.addInitScript(() => { (globalThis as Hooks).__mockNoImages = true })
  await page.goto(path)
  await expect(page.getByText("No repositories yet")).toBeVisible()
  await page.evaluate(() => { (globalThis as Hooks).__mockNoImages = false })
  await page.getByRole("button", { name: "Refresh registry" }).click()
  await expect(repository(page, "apps/api")).toBeVisible()
  // A 404 once the page was read does not take it away: a new token may be on it.
  await page.evaluate(() => { (globalThis as Hooks).__mockFail = (call) => (call === "GET /project/prj-aurora/registry" ? 404 : undefined) })
  await page.getByRole("button", { name: "Refresh registry" }).click()
  await expect.poll(async () => (await calls(page)).filter((c) => c === "GET /project/prj-aurora/registry").length).toBeGreaterThanOrEqual(4)
  await expect(page.getByRole("button", { name: "Refresh registry" })).toBeEnabled()
  await expect(repository(page, "apps/api")).toBeVisible()
})

test("what the platform keeps has no delete button", async ({ page }) => {
  await page.goto(path)
  await repository(page, "apps/api").click()
  const kept = page.getByRole("listitem").filter({ has: page.getByRole("heading", { name: "proxcloud-fnd-0001" }) }).last()
  await expect(kept).toContainText("Kept by the platform for function hello-api")
  await expect(kept.getByRole("button")).toHaveCount(0)
  await repository(page, "functions/fn-00000000000000a1").click()
  await expect(page.getByRole("heading", { name: "build-7" })).toBeVisible()
  await expect(page.getByRole("button", { name: /^Delete tag/ })).toHaveCount(0)
})

test("usage: remaining, reached, over; the registry that does not answer says so", async ({ page }) => {
  const meter = page.getByRole("meter", { name: "Project registry storage" })
  await page.goto(path)
  await expect(meter).toHaveAttribute("aria-valuetext", "1 GiB used of 4 GiB")
  await expect(page.getByText("3 GiB remaining · counted 3m ago")).toBeVisible()
  await expect(page.getByText("The registry does not answer at the moment.")).toHaveCount(0)

  await page.addInitScript((usedBytes) => { (globalThis as Hooks).__mockRegistry = { usedBytes, state: "UNAVAILABLE" } }, 5 * GIB)
  await page.goto(path)
  await expect(page.getByText(/^Quota reached: a push is refused/)).toBeVisible()
  await expect(meter).toHaveAttribute("aria-valuetext", "5 GiB used of 4 GiB")
  await expect(meter).toHaveAttribute("aria-valuenow", String(4 * GIB))
  await expect(page.getByText("The registry does not answer at the moment.")).toBeVisible()
  // Full and away at once: the quota's line promises nothing about pulls that work.
  await expect(page.getByText(/The quota does not stop pulls\./)).toBeVisible()
  await expect(page.getByText(/Pulls go on/)).toHaveCount(0)
})

test("an empty registry says how to push", async ({ page }) => {
  await page.addInitScript(() => { (globalThis as Hooks).__mockNoImages = true })
  await page.goto(path)
  await expect(page.getByText("No repositories yet")).toBeVisible()
  await page.getByText("Push an image", { exact: true }).click()
  // The login is copied alone: it would read a command pasted after it as the password.
  await expect(page.getByRole("region", { name: "login command" })).toHaveText("docker login registry.example.com --username token")
  await expect(page.getByRole("region", { name: "push commands" })).toContainText("docker push registry.example.com/prj-aurora/my-app:1.0")
})

test("each part fails and is tried again by itself", async ({ page }) => {
  await fail(page, "GET /project/prj-aurora/registry/repositories")
  await page.goto(path)
  await expect(page.getByRole("alert")).toContainText("Could not load repositories: Mock failure")
  await expect(page.getByText("3 GiB remaining")).toBeVisible()
  await answer(page)
  await page.getByRole("button", { name: "Retry repositories" }).click()
  await expect(repository(page, "apps/api")).toBeVisible()

  await page.evaluate(() => { (globalThis as Hooks).__mockFail = (call) => (call.includes("/registry/tags") ? 503 : undefined) })
  await repository(page, "apps/api").click()
  await expect(page.getByRole("alert")).toContainText("Could not load tags")
  await answer(page)
  await page.getByRole("button", { name: "Retry tags" }).click()
  await expect(page.getByRole("heading", { name: "stable" })).toBeVisible()

  // The next page fails: the repositories that are there stay.
  await page.evaluate(() => { (globalThis as Hooks).__mockFail = (call) => (call.includes("&after=") ? 503 : undefined) })
  await page.getByRole("button", { name: "Load more" }).click()
  await expect(page.getByRole("alert")).toContainText("Could not load repositories")
  await expect(page.getByRole("heading", { name: "stable" })).toBeVisible()
  // The retry asks for the page that is missing.
  await answer(page)
  await page.getByRole("button", { name: "Retry repositories" }).click()
  await expect(repository(page, `tools/${"x".repeat(120)}`)).toBeVisible()
  await expect(page.getByRole("alert")).toHaveCount(0)
})

// Every value of the query and the mutation cache and of the browser's storage. The client is found through the React
// tree, so the app exposes nothing for this.
const kept = (page: Page) => page.evaluate(() => {
  const root = document.getElementById("root") as unknown as Record<string, unknown>
  type Fiber = { memoizedProps?: { client?: any }; child?: Fiber; sibling?: Fiber }
  let client: any
  const walk = (f?: Fiber) => {
    for (; f && !client; f = f.sibling) {
      if (f.memoizedProps?.client?.getQueryCache) client = f.memoizedProps.client
      else walk(f.child)
    }
  }
  walk(root[Object.keys(root).find((k) => k.startsWith("__reactContainer$"))!] as Fiber)
  const queries = client.getQueryCache().getAll().map((q: any) => [q.queryKey, q.state.data])
  const mutations = client.getMutationCache().getAll().map((m: any) => [m.state.variables, m.state.data])
  if (!queries.some(([key]: [unknown[]]) => key[0] === "registry")) throw new Error("the query cache was not found")
  return JSON.stringify([queries, mutations, { ...localStorage }, { ...sessionStorage }])
})

test("a new token is shown once, with its login line, and kept nowhere", async ({ page }) => {
  await page.goto(path)
  await page.getByRole("tab", { name: "Access tokens" }).click()
  await page.getByRole("button", { name: "New access token" }).click()
  const form = page.getByRole("dialog", { name: "New access token" })
  await expect(form.getByRole("button", { name: "Create token" })).toBeDisabled()
  await expect(form.getByLabel("Access", { exact: true })).toHaveText("Pull only")
  await form.getByLabel("Name", { exact: true }).fill("deploy")
  await form.getByLabel("Access", { exact: true }).click()
  await page.getByRole("option", { name: "Pull and push" }).click()
  await form.getByLabel("Expires after").click()
  await page.getByRole("option", { name: "30 days" }).click()
  await form.getByRole("button", { name: "Create token" }).click()

  const created = page.getByRole("dialog", { name: "Access token created" })
  const secret = await created.getByLabel("Access token", { exact: true }).inputValue()
  expect(secret).toMatch(/^pcr_[0-9a-f]{40}$/)
  const login = created.getByText("docker login registry.example.com --username token", { exact: true })
  await expect(login).toBeVisible()
  expect(await created.innerText()).not.toContain(secret) // in its field, never in a command
  expect(await kept(page)).toContain(secret) // the control of the check below
  await created.getByRole("button", { name: "Done" }).click()
  await expect(created).toHaveCount(0)

  const row = page.getByRole("row").filter({ hasText: "deploy" })
  await expect(row).toContainText("Pull and push")
  await expect(row).toContainText(new Intl.DateTimeFormat("en-GB", { day: "2-digit", month: "short", year: "numeric" }).format(Date.now() + 30 * 86_400_000))
  await expect.poll(() => kept(page)).not.toContain(secret)
  expect(await page.content()).not.toContain(secret)
  // The next one starts from the narrow default, without the last one's answer.
  await page.getByRole("button", { name: "New access token" }).click()
  await expect(form.getByLabel("Name", { exact: true })).toHaveValue("")
  await expect(form.getByLabel("Access", { exact: true })).toHaveText("Pull only")
})

test("use in cluster: a refusal stays in the dialog, then the pod's lines and the token of the cluster in the list", async ({ page }) => {
  await page.goto(path)
  await page.getByRole("tab", { name: "Access tokens" }).click()
  await page.getByRole("button", { name: "Use in cluster" }).click()
  const form = page.getByRole("dialog", { name: "Use in cluster" })
  const give = form.getByRole("button", { name: "Give access" })
  await expect(give).toBeDisabled() // several clusters: none is chosen for the member
  await form.getByLabel("Cluster", { exact: true }).click()
  await page.getByRole("option", { name: "prod (pc-c-healthy)", exact: true }).click()
  await form.getByLabel("Namespace", { exact: true }).fill("shop")
  await give.click()
  await expect(form.getByRole("alert")).toHaveText("The cluster has no namespace shop. Create it first")

  await form.getByLabel("Namespace", { exact: true }).fill("default")
  await slow(page, "POST")
  await give.click()
  await staysOpen(page, form)
  const made = page.getByRole("dialog", { name: "The cluster can pull" })
  await expect(made.getByRole("region", { name: "pod settings" })).toHaveText("spec:\n  imagePullSecrets:\n    - name: proxcloud-registry")
  await made.getByRole("button", { name: "Done" }).click()
  await expect(made).toHaveCount(0)
  const row = page.getByRole("row").filter({ hasText: "prod / default" })
  await expect(row).toContainText("Pull only")
  await expect(row.getByRole("button", { name: "Revoke access token prod / default (pc-c-healthy)" })).toBeVisible()
})

test("use in cluster: the clusters cannot be read", async ({ page }) => {
  await page.goto(path)
  await page.getByRole("tab", { name: "Access tokens" }).click()
  await page.evaluate(() => { (globalThis as Hooks).__mockFail = (call) => (call.includes("type=KUBERNETES_CLUSTER") ? 503 : undefined) })
  await page.getByRole("button", { name: "Use in cluster" }).click()
  await expect(page.getByRole("alert")).toContainText("Could not load clusters")
  await answer(page)
  await page.getByRole("button", { name: "Retry clusters" }).click()
  await expect(page.getByRole("alert")).toHaveCount(0)
  await expect(page.getByLabel("Cluster", { exact: true })).toBeEnabled()
})

test("revokes a token after a warning, and marks an expired one", async ({ page }) => {
  await page.goto(path)
  await page.getByRole("tab", { name: "Access tokens" }).click()
  await expect(page.getByRole("row").filter({ hasText: "laptop" })).toContainText("Expired")
  await page.getByRole("button", { name: "Revoke access token ci-runner" }).click()
  const dialog = page.getByRole("dialog", { name: "Revoke access token?" })
  await expect(dialog).toContainText("within 5 minutes")
  await dialog.getByRole("button", { name: "Revoke" }).click()
  await expect(dialog).toHaveCount(0)
  await expect(page.getByRole("row").filter({ hasText: "ci-runner" })).toHaveCount(0)
  await expect(page.getByRole("row").filter({ hasText: "laptop" })).toBeVisible()
})

for (const theme of ["light", "dark"]) {
  test(`narrow screen, open repository and dialogs: no overflow, axe [${theme}]`, async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 800 })
    await page.emulateMedia({ reducedMotion: "reduce" })
    await page.addInitScript((t) => localStorage.setItem("proxcloud.theme", t), theme)
    await page.goto(path)
    const check = async () => {
      await page.evaluate(() => document.fonts.ready)
      expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)
      const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"]).analyze()
      expect(results.violations.map((v) => [v.id, v.nodes.map((n) => n.target.join(" "))])).toEqual([])
    }
    await page.getByRole("button", { name: "Load more" }).click()
    await page.getByText("Push an image", { exact: true }).click()
    await repository(page, `tools/${"x".repeat(120)}`).click()
    await expect(page.getByText(`sha512:${"a".repeat(128)}`)).toBeVisible()
    await check()
    await page.getByRole("button", { name: /^Delete tag v/ }).click()
    await expect(page.getByRole("dialog")).toBeVisible()
    await check()
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click()
    await page.getByRole("tab", { name: "Access tokens" }).click()
    await expect(page.getByRole("button", { name: /^Revoke access token/ }).first()).toBeVisible()
    await check()
    await page.getByRole("button", { name: "New access token" }).click()
    await page.getByLabel("Name", { exact: true }).fill("deploy")
    await check()
    await page.getByRole("button", { name: "Create token" }).click()
    await expect(page.getByRole("dialog", { name: "Access token created" })).toBeVisible()
    await check()
    await page.getByRole("button", { name: "Done" }).click()
    await page.getByRole("button", { name: "Use in cluster" }).click()
    await page.getByLabel("Cluster", { exact: true }).click()
    await page.getByRole("option", { name: "prod (pc-c-healthy)", exact: true }).click()
    await check()
    await page.getByRole("button", { name: "Give access" }).click()
    await expect(page.getByRole("dialog", { name: "The cluster can pull" })).toBeVisible()
    await check()
  })
}
