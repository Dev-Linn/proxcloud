// GET /admin/billing-profile — shaped profile doc + computed financials
// (balance/accountCredit/promotionalCredit/currentMonth/lastMonth/forecastedMonthEnd as JSON numbers).
export type BpRow = Record<string, any>

// web/client/src/pages/MorePage.tsx mirrors this rule for the custom menu's {{billingProfile.name}}.
export function profileName(p: BpRow): string {
  const full = [p.firstName, p.lastName].filter(Boolean).join(" ")
  return (p.fullName as string) || full || (p.companyName as string) || (p.email as string) || (p.id as string)
}
