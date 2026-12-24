### Upgrade notes

- `GET /api/v1/project/{id}/billing`, `GET /api/v1/billing-profile`, `GET /api/v1/billing-profile/{billingProfileId}`,
  `GET /api/v1/admin/billing-profile/{id}` and the MCP tool `get_project_billing` leave out `balance`, `accountCredit`,
  `promotionalCredit` or `currentMonthUsage` when that figure could not be read. They sent `0` (#1169, `docs/api.md`).
  Treat a missing field as unknown. A real zero is still `0`. Upgrade the consoles together with the API: older ones
  still show `$0.00` for some of these figures.
- **An account credit can have at most 2 decimals** (#890). Granting or editing one with more, or editing the
  amount of a deposit to more, is refused with `400`. Round the amount in scripts that grant credits. Credits already
  stored do not change.

### Fixed

- **A manual payment in a currency without cents closes the bill at the amount the bill shows** (#1164,
  `internal/platform/billing/paybill.go`, `internal/platform/billing/notify.go`). A JPY bill of net 100.05 with 9% tax
  shows 109, but the mail asked for 109.05, and recording 109 left the bill unpaid. The mail now asks for 109, and
  recording 109, or no amount, closes the bill. A recorded amount is rounded to the currency's own decimals. A bill
  that was left unpaid this way shows 0 to pay: record a payment for it without an amount, or leave the 0 in the
  console's **Record payment** form. That closes the bill and gives no credit
  (`web/admin/src/pages/clients/RecordPaymentDialog.tsx`). The credit from a payment above what the bill owes does not
  change, except that a third decimal (KWD) is no longer rounded up into credit.
- **The billing pages show a dash for a figure that could not be read**, not `$0.00`: the totals above the tabs of the
  customer's **Billing** page and the operator's billing profile page (#1169, `internal/platform/billing/summary.go`,
  `web/client/src/pages/billing/BillingLayout.tsx`, `web/admin/src/pages/clients/BillingProfileDetailPage.tsx`).
- **A credit made from a payment has 2 decimals** (refs #890, `internal/platform/payment/addfunds.go`), also when an
  operator edited the deposit to more before this version: 10.005 gives a credit of 10.01.
- **A billing profile stored without a currency takes a credit** in the base currency, before it is activated too. The
  Admin API and the console answered `501` (refs #890, `internal/platform/adminapi/accountcredits.go`).
