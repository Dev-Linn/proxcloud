import { expect, test, type Page } from "@playwright/test"
import { calls, navigate, recordCalls } from "./mock-calls.ts"

const path = "/admin/billing-profile/automatic-suspension/bp-0002"
const put = (page: Page) => calls(page, "PUT", path)

async function open(page: Page, policy?: unknown) {
  await page.goto("/clients/billing-profiles")
  await expect(page.getByRole("heading", { name: "Billing profiles", exact: true })).toBeVisible()
  await recordCalls(page, policy ? {
    "GET /admin/billing-profile/search": [{ id: "bp-0002", overwriteSuspension: true, suspensionConfiguration: policy }],
  } : {})
  await navigate(page, "/clients/billing-profiles/bp-0002?tab=suspend")
  await expect(page.getByRole("heading", { name: "Automatic suspension override" })).toBeVisible()
  return page.getByRole("button", { name: "Save override" })
}

test("a blank or nonnegative balance cannot suspend; an explicit zero warning survives", async ({ page }) => {
  const save = await open(page)
  const cutoff = page.getByLabel("Suspend at balance (or below)")
  const warning = page.getByLabel("Warning threshold 1", { exact: true })
  await expect(cutoff).toHaveValue("-40")
  for (const bad of ["", "0", "10"]) {
    await cutoff.fill(bad)
    await expect(save).toBeDisabled()
    await expect(page.getByText("Enter a suspend balance below zero.")).toBeVisible()
  }
  await cutoff.fill("-0.01")
  await warning.fill("")
  await expect(save).toBeDisabled()
  await expect(page.getByText(/Warning threshold 1: enter a balance/)).toBeVisible()
  expect(await put(page)).toEqual([])
  await warning.fill("0")
  await save.click()
  await expect(page.getByText("Suspension override saved")).toBeVisible()
  expect((await put(page)).map((c) => c.body)).toEqual([{
    overwriteSuspension: true,
    suspensionConfiguration: { enabled: true, type: "BALANCE", suspendedAt: { balance: -0.01 }, notifications: [{ balance: 0 }] },
  }])
  await page.getByRole("tab", { name: "Dashboard" }).click()
  await expect(warning).not.toBeVisible()
  await page.getByRole("tab", { name: "Suspend", exact: true }).click()
  await expect(cutoff).toHaveValue("-0.01")
  await expect(warning).toHaveValue("0")
})

test("old zero days need correction; no truncation or blank warnings", async ({ page }) => {
  const save = await open(page, { enabled: true, type: "DUE_DATE", suspendedAt: { days: 0 } })
  const cutoff = page.getByLabel("Suspend after days overdue")
  await expect(cutoff).toHaveValue("0")
  await expect(save).toBeDisabled()
  for (const bad of ["", "-2", "1.5"]) {
    await cutoff.fill(bad)
    await expect(save).toBeDisabled()
    await expect(page.getByText("Enter a positive whole number of days overdue.")).toBeVisible()
  }
  await cutoff.fill("7")
  await page.getByRole("button", { name: "Add threshold" }).click()
  const warning = page.getByLabel("Warning threshold 1", { exact: true })
  for (const bad of ["", "1.5", "-1"]) {
    await warning.fill(bad)
    await expect(save).toBeDisabled()
  }
  expect(await put(page)).toEqual([])
  await warning.fill("0")
  await save.click()
  await expect(page.getByText("Suspension override saved")).toBeVisible()
  expect((await put(page))[0].body.suspensionConfiguration).toEqual({
    enabled: true, type: "DUE_DATE", suspendedAt: { days: 7 }, notifications: [{ days: 0 }],
  })
})

test("an incomplete policy can be disabled or cleared without manufacturing a zero", async ({ page }) => {
  const save = await open(page, { enabled: true, type: "BALANCE", suspendedAt: {}, notifications: [{}] })
  await expect(save).toBeDisabled()
  await page.getByText("Automatic suspension enabled", { exact: true }).click()
  await save.click()
  await expect(page.getByText("Suspension override saved")).toBeVisible()
  expect((await put(page))[0].body).toEqual({
    overwriteSuspension: true,
    suspensionConfiguration: { enabled: false, type: "BALANCE", notifications: [] },
  })
  await page.getByRole("button", { name: "Clear override (use platform default)" }).click()
  await expect(page.getByText(/Override cleared/)).toBeVisible()
  expect((await put(page))[1].body).toEqual({ overwriteSuspension: false, suspensionConfiguration: null })
})

test("a disabled due date override saves a zero warning but omits blank thresholds", async ({ page }) => {
  const save = await open(page)
  await page.getByText("Automatic suspension enabled", { exact: true }).click()
  await page.getByLabel("Suspend by").click()
  await page.getByRole("option", { name: "Due date" }).click()
  await page.getByLabel("Warning threshold 1", { exact: true }).fill("0")
  await page.getByRole("button", { name: "Add threshold" }).click()
  await save.click()
  await expect(page.getByText("Suspension override saved")).toBeVisible()
  expect((await put(page)).map((c) => c.body)).toEqual([{
    overwriteSuspension: true,
    suspensionConfiguration: { enabled: false, type: "DUE_DATE", notifications: [{ days: 0 }] },
  }])
  await page.getByRole("tab", { name: "Dashboard" }).click()
  await expect(page.getByLabel("Suspend after days overdue")).not.toBeVisible()
  await page.getByRole("tab", { name: "Suspend", exact: true }).click()
  await expect(page.getByLabel("Suspend after days overdue")).toHaveValue("")
  await expect(page.getByLabel("Warning threshold 1", { exact: true })).toHaveValue("0")
  await expect(page.getByLabel("Warning threshold 2", { exact: true })).not.toBeVisible()
})
