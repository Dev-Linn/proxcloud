### Fixed

- **Issued bills show their due date, open bills no date** (#1150, refs #1132, #1133,
  `internal/platform/billing/billdto.go`, `internal/platform/billing/billpdf.go`,
  `internal/platform/billing/sendbill.go`, `web/client/src/pages/billing/BillDetailPage.tsx`). The bill page showed a
  dash as the due date of every bill. `GET /api/v1/bill/{billingProfileId}` and
  `GET /api/v1/bill/{billingProfileId}/{billId}` now answer the stored due date of a sent or paid bill as `dueAt`, and
  the page shows its UTC day, or no field when the bill has none. The PDF of a bill that an operator moved back to
  `OPEN` no longer prints the old issue and due dates. When such a bill is sent again and nothing is left to pay, the
  due date of the earlier send is no longer kept. Bills already stored are not changed; a stored due date before the
  issue date is not shown.
