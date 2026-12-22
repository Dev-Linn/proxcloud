### Upgrade notes

- `GET /api/v1/project/{id}/cost-info` and the MCP tool `get_project_cost` leave out every figure that the caller may
  not read (no `billing_profile:read`) or that could not be read. They sent `0`, and empty breakdowns, in those cases
  (#1134, `docs/api.md`, `docs/auth.md`). A real zero is still `0`. The fields that can now be missing: `balance`,
  `accountCredit`, `promotionalCredits`, `currentMonthCosts`, `lastMonthCosts`, `proratedMonthEndCosts`,
  `forecastedMonthEndCosts`, `forecastApproximate`, `forecastApproximateReasons`, `forecastUnratedTypes`, `projects`
  and `billingProfileCostInfo` (`dueAmount` already could).
  - **API and MCP clients** that read these fields as numbers, or read inside `projects` or `billingProfileCostInfo`,
    must treat a missing field as unknown.
  - **A customer console from before this version** keeps working with the new API, but shows `$0.00` for "This month"
    and "Balance" where the figure is unknown. Upgrade the console together with the API.

### Added

- **The project dashboard shows the amount due with tax** (#1131). The new card is what is left to pay on issued bills,
  as the bill pages show it and as a card is charged for it. "Outstanding" stays the net amount of open and issued
  bills, which the balance uses. The API answers `payableAmount` and `payableCurrency`, and `currency` for every other
  amount. No bill, charge or stored amount changes. `internal/platform/billing/billdto.go`,
  `internal/platform/project/clientcloud.go`, `internal/platform/mcp/tools_client.go`,
  `web/client/src/pages/Dashboard.tsx`, `docs/billing.md`.

### Fixed

- The project dashboard shows a dash, not `$0.00`, for this month's costs, the balance and the credits when they could
  not be read or the user may not read them, and says that the breakdowns are not available (#1134). It takes the
  balance and the credits from the project cost overview; `GET /project/{id}/billing` is unchanged. `web/client/src/pages/Dashboard.tsx`.
- The project dashboard shows the net amounts in the base currency they are in, also when the billing profile is
  invoiced in another one. Without an exchange rate, the amount due is a dash and the card says why (#1131).
