import { useState, type ReactNode } from "react"
import { Link, NavLink, Outlet, useLocation } from "react-router-dom"
import { BarChart3, Plus } from "lucide-react"
import { InvoiceRoundingNote } from "@/components/invoice-rounding-note"
import { PageHeader } from "@/components/layout/PageHeader"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { fmtMoney, forecastExplanation } from "@/lib/format"
import { useBillingBills, useBillingSummary, useOrgCostInfo, useProjectId } from "@/lib/hooks"
import type { BillingSummary, CostInfo } from "@/lib/types"
import { cn } from "@/lib/utils"

// Billing is one page: this layout owns the title, the summary strip and the tabs, and each tab is
// a child route (/billing/funds, /billing/cards, …) rendered in the <Outlet/>. Tabs are links, so
// deep links, refresh and the back button land on the right tab without any tab state.
const TABS = [
  { to: "funds", label: "Funds" },
  { to: "cards", label: "Cards" },
  { to: "history", label: "History" },
  { to: "savings", label: "Savings plans" },
  { to: "credits", label: "Credits" },
] as const

const DAY_MS = 86_400_000

export default function BillingLayout() {
  const pid = useProjectId()
  const base = `/p/${pid}/billing`
  const { pathname } = useLocation()
  const onFunds = pathname.startsWith(`${base}/funds`)
  const { data: summary, isLoading } = useBillingSummary(pid)
  // Observe History's loaded pages without requesting bills on other tabs.
  const { rows: bills } = useBillingBills(summary?.id, false)
  const noteAboveHistory = pathname === `${base}/history` && bills.some((bill) => bill.status === "OPEN")

  return (
    <>
      <PageHeader
        title="Billing"
        description="Balance, payment methods, bills and discounts on this project's billing profile."
        actions={
          <>
            <Button asChild size="sm" variant="outline">
              <Link to={`/p/${pid}/org/billing`}>
                <BarChart3 className="size-4" /> Spend by project
              </Link>
            </Button>
            {/* The deposit form lives on the Funds tab; from any other tab this is the way there. */}
            {onFunds ? null : (
              <Button asChild size="sm">
                <Link to={`${base}/funds`}>
                  <Plus className="size-4" /> Add funds
                </Link>
              </Button>
            )}
          </>
        }
      />

      <SummaryStrip summary={summary} isLoading={isLoading} showRoundingNote={!noteAboveHistory} />

      <nav
        aria-label="Billing sections"
        className="mt-6 mb-6 flex gap-5 overflow-x-auto border-b border-border-strong sm:gap-6"
      >
        {TABS.map((t) => (
          <NavLink
            key={t.to}
            to={`${base}/${t.to}`}
            className={({ isActive }) =>
              cn(
                "-mb-px inline-flex h-10 shrink-0 items-center border-b-[3px] border-transparent font-mono text-xs font-medium tracking-[0.06em] whitespace-nowrap uppercase text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-inset focus-visible:ring-ring",
                isActive && "border-primary text-foreground",
              )
            }
          >
            {t.label}
          </NavLink>
        ))}
      </nav>

      {noteAboveHistory && <div className="mb-3"><InvoiceRoundingNote /></div>}
      <Outlet />
    </>
  )
}

// Every tab opens with the same quiet line: what the tab holds, and its own actions on the right.
// The title is a screen-reader heading — the visible name is the active tab just above.
export function BillingSection({
  title, description, actions, children,
}: { title: string; description?: string; actions?: ReactNode; children: ReactNode }) {
  return (
    <section aria-labelledby="billing-section-title">
      <h2 id="billing-section-title" className="sr-only">{title}</h2>
      {description || actions ? (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
          {description ? <p className="text-sm text-muted-foreground">{description}</p> : <span />}
          {actions ? <div className="flex shrink-0 items-center gap-2">{actions}</div> : null}
        </div>
      ) : null}
      {children}
    </section>
  )
}

// What the balance is being spent at, per day. The forecast is "cost so far + what the resources
// running now still add until the month ends (UTC)", so the part still to come over the days still
// to come is today's rate. Without a usable forecast (or in the month's last hours) it falls back to
// the month-to-date average.
function dailyBurn(cost: CostInfo | undefined, soFar: number | undefined, now: Date): number | undefined {
  if (soFar === undefined) return undefined
  const monthStart = Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 1)
  const monthEnd = Date.UTC(now.getUTCFullYear(), now.getUTCMonth() + 1, 1)
  const daysLeft = (monthEnd - now.getTime()) / DAY_MS
  const daysGone = (now.getTime() - monthStart) / DAY_MS
  const forecast = Number(cost?.forecastedMonthEndCosts)
  const usable = Number.isFinite(forecast) && !cost?.forecastApproximateReasons?.includes("unavailable")
  if (usable && daysLeft >= 0.5) return Math.max(forecast - soFar, 0) / daysLeft
  if (daysGone >= 0.5) return soFar / daysGone
  return undefined
}

// The API leaves out a figure it could not read: unknown, not zero.
const UNREAD = "Could not be read. Reload the page to try again."

function SummaryStrip({ summary, isLoading, showRoundingNote }: {
  summary?: BillingSummary; isLoading: boolean; showRoundingNote: boolean
}) {
  // The balance pays for every project on the profile, so the spend beside it is the profile's too.
  const { data: orgCost, isLoading: costLoading } = useOrgCostInfo(summary?.id)
  const cost = orgCost?.billingProfileCostInfo
  const currency = orgCost?.currency ?? summary?.currency ?? "USD"

  // Read the clock once per mount: the figures are day-grained, and render stays pure.
  const [now] = useState(() => new Date())

  if (isLoading || !summary) return <Skeleton className="h-[5.5rem]" />

  const month = now.toLocaleString("en-US", { month: "long", timeZone: "UTC" })
  const balance = summary.balance === undefined ? undefined : Number(summary.balance)
  const usage = cost?.currentMonthCosts ?? summary.currentMonthUsage
  const soFar = usage === undefined ? undefined : Number(usage)
  const hasForecast = cost?.forecastedMonthEndCosts !== undefined
    && !cost.forecastApproximateReasons?.includes("unavailable")
  const burn = dailyBurn(cost, soFar, now)

  return (
    <section aria-label="Billing profile totals">
      <dl className="grid grid-cols-2 border border-border-strong bg-card lg:grid-cols-4">
        <Cell
          label="Balance"
          value={fmtMoney(summary.balance, currency)}
          hint={balance === undefined
            ? UNREAD
            : `${fmtMoney(summary.accountCredit, currency)} account credit · ${fmtMoney(summary.promotionalCredit, currency)} promotional`}
          tone={balance !== undefined && balance < 0 ? "warn" : undefined}
        />
        <Cell
          label={`${month} so far`}
          loading={soFar === undefined && costLoading}
          value={fmtMoney(soFar, currency)}
          hint={soFar === undefined ? UNREAD : cost?.lastMonthCosts !== undefined ? `Last month ${fmtMoney(cost.lastMonthCosts, currency)}` : "Open bill, all projects"}
        />
        <Cell
          label="Month-end estimate"
          loading={costLoading}
          value={hasForecast ? fmtMoney(cost?.forecastedMonthEndCosts, currency) : "—"}
          hint={!hasForecast ? "No estimate available" : cost?.forecastApproximate ? "Approximate" : "If nothing changes"}
          hintTitle={hasForecast ? forecastExplanation(cost) : undefined}
        />
        <Cell
          label="Days of credit left"
          loading={costLoading}
          {...creditLeft(summary, balance, soFar, burn, currency)}
        />
      </dl>
      {showRoundingNote && <InvoiceRoundingNote />}
    </section>
  )
}

function creditLeft(
  summary: BillingSummary, balance: number | undefined, soFar: number | undefined, burn: number | undefined, currency: string,
): { value: string; hint: string; tone?: "warn" } {
  // A postpaid profile charges each bill to the card: the balance is not what keeps it running.
  if (summary.paymentMode === "POSTPAID") return { value: "—", hint: "Bills are charged to your card" }
  if (balance === undefined) return { value: "—", hint: "The balance could not be read" }
  if (balance <= 0) return { value: "0", hint: "Add funds to keep resources running", tone: "warn" }
  if (soFar === undefined) return { value: "—", hint: "This month's costs could not be read" }
  if (burn === undefined) return { value: "—", hint: "Not enough usage to estimate yet" }
  if (burn < 0.005) return { value: "—", hint: "Nothing is running up cost right now" }
  const days = Math.floor(balance / burn)
  return {
    value: days > 365 ? "365+" : `~${days}`,
    hint: `At ${fmtMoney(burn, currency)} a day`,
    tone: days < 7 ? "warn" : undefined,
  }
}

function Cell({
  label, value, hint, hintTitle, tone, loading,
}: { label: string; value: string; hint?: string; hintTitle?: string; tone?: "warn"; loading?: boolean }) {
  return (
    // Hard dividers between cells without doubling the panel's own edge: every cell draws its
    // right and bottom rule, the grid clips the outer ones.
    <div className="min-w-0 border-border px-4 py-3.5 max-lg:odd:border-r max-lg:[&:nth-child(-n+2)]:border-b lg:not-last:border-r sm:px-5">
      <dt className="text-eyebrow">{label}</dt>
      <dd className="mt-1.5">
        {loading ? (
          <Skeleton className="h-7 w-24" />
        ) : (
          <div className={cn("font-display text-xl font-semibold tracking-tight tabular-nums sm:text-2xl", tone === "warn" && "text-warning-text")}>
            {value}
          </div>
        )}
        {hint ? (
          <div className="mt-1 text-xs text-muted-foreground" title={hintTitle}>{hint}</div>
        ) : null}
      </dd>
    </div>
  )
}
