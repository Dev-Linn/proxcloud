import { expect, test, type Page, type WebSocketRoute } from "@playwright/test"

const consolePath = "/p/prj-aurora/servers/res-server-001/console"
const banner = "starting serial terminal on interface serial0\r\n"

// Only the mock app is involved. Keep the terminal silent unless a test
// explicitly supplies output. Count user input separately from resizes/pings.
async function serialFixture(page: Page, answer = true) {
  const sockets: WebSocketRoute[] = []
  const input: string[] = []
  await page.routeWebSocket(/mock-serial/, (ws) => {
    sockets.push(ws)
    ws.onMessage((frame) => {
      const data = frame.toString()
      if (!data.startsWith("0:")) return
      input.push(data)
      if (answer && data === "0:1:\r") ws.send("\r\nfixture login: ")
    })
  })
  await page.goto(consolePath)
  await expect.poll(() => sockets.length).toBe(1)
  const connect = async (n: number) => {
    await expect.poll(() => sockets.length).toBe(n)
    sockets[n - 1].send("OK" + banner)
    await expect(page.getByText("Connected", { exact: true })).toBeVisible()
    await expect(page.locator(".xterm-rows")).toContainText("starting serial terminal")
  }
  return { sockets, input, connect, terminal: page.locator(".xterm-helper-textarea") }
}

test("Serial: Enter goes to the guest on arrival and after reconnect", async ({ page }) => {
  const { sockets, input, connect, terminal } = await serialFixture(page)
  for (const n of [1, 2]) {
    if (n === 2) await page.getByRole("button", { name: "Reconnect" }).click()
    await connect(n)
    await expect(terminal).toBeFocused()
    expect(input).toHaveLength(n - 1)
    await page.keyboard.press("Enter")
    await expect(page.locator(".xterm-rows")).toContainText("fixture login:")
    expect(input).toEqual(Array(n).fill("0:1:\r"))
    expect(sockets).toHaveLength(n)
  }
})

test("Serial: a slow connection does not steal focus or replay early input", async ({ page }) => {
  const { input, connect } = await serialFixture(page)
  await page.locator(".xterm-screen").click()
  await page.keyboard.press("Enter")
  const back = page.getByRole("link", { name: "Back", exact: true })
  await back.focus()
  await connect(1)
  await expect(back).toBeFocused()
  expect(input).toEqual([])
  await page.locator(".xterm-screen").click()
  await page.keyboard.press("Enter")
  await expect(page.locator(".xterm-rows")).toContainText("fixture login:")
  expect(input).toEqual(["0:1:\r"])
})

test("Serial: a pointer tab switch focuses the terminal and Ctrl+Shift+Space returns to the page", async ({ page }) => {
  const { sockets, input, connect, terminal } = await serialFixture(page)
  await connect(1)
  await page.getByRole("tab", { name: "Graphical (VNC)" }).click()
  await expect(page.getByTestId("serial-display-hint")).toBeVisible()
  await page.getByRole("tab", { name: "Serial" }).click()
  await connect(2)
  await expect(terminal).toBeFocused()
  await page.keyboard.press("Control+Shift+Space")
  await expect(page.getByRole("button", { name: "Reconnect" })).toBeFocused()
  expect(input).toEqual([])
  expect(sockets).toHaveLength(2)
})

test("Serial: keyboard tab navigation keeps its focus", async ({ page }) => {
  const { input, connect } = await serialFixture(page)
  await connect(1)
  const graphical = page.getByRole("tab", { name: "Graphical (VNC)" })
  await graphical.click()
  await graphical.press("ArrowRight")
  await connect(2)
  await expect(page.getByRole("tab", { name: "Serial" })).toBeFocused()
  expect(input).toEqual([])
})

test("Serial: the disconnected overlay reconnects without leaving Enter on the button", async ({ page }) => {
  const { sockets, input, connect, terminal } = await serialFixture(page)
  await connect(1)
  await sockets[0].close()
  await expect(page.getByText("Disconnected", { exact: true })).toBeVisible()
  await page.getByRole("button", { name: "Reconnect" }).last().click()
  await connect(2)
  await expect(terminal).toBeFocused()
  await page.keyboard.press("Enter")
  await expect(page.locator(".xterm-rows")).toContainText("fixture login:")
  expect(input).toEqual(["0:1:\r"])
  expect(sockets).toHaveLength(2)
})

test("Serial: a quiet connection stays open and late output clears the hint", async ({ page }) => {
  await page.clock.install()
  const { sockets, input, connect } = await serialFixture(page, false)
  await connect(1)
  const hint = page.getByText(/No new serial output/)
  await expect(hint).toHaveCount(0)
  await page.clock.fastForward(31_000)
  await expect(hint).toBeVisible()
  await expect(page.getByText("Connected", { exact: true })).toBeVisible()
  expect(input).toEqual([])
  expect(sockets).toHaveLength(1)
  await page.locator(".xterm-screen").click()
  await page.keyboard.press("Enter")
  await expect.poll(() => input).toEqual(["0:1:\r"])
  await page.clock.fastForward(31_000)
  await expect(hint).toBeVisible()
  sockets[0].send("fixture login: ")
  await expect(page.locator(".xterm-rows")).toContainText("fixture login:")
  await expect(hint).toHaveCount(0)
  expect(sockets).toHaveLength(1)
  expect(input).toHaveLength(1)
})
