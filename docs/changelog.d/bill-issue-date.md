### Fixed

- **Only an issued bill shows an issue date** (#1120, refs #1108, `internal/platform/billing/billdto.go`,
  `web/client/src/pages/billing/BillDetailPage.tsx`). The bill page of the customer console printed the day the bill
  was created as "Issued", also on a bill that was still open. It now shows the day the bill was sent, in UTC as on the
  PDF, and no issue date on an open bill. `GET /api/v1/bill/{billingProfileId}` and
  `GET /api/v1/bill/{billingProfileId}/{billId}` answer the instant as `sentAt`, absent while the bill is open.
