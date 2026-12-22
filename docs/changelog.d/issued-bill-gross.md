### Fixed

- **Issued invoices round the adjusted net to cents before tax**, as collection does (#1153, refs #1129,
  `internal/platform/pricing/billagg.go`, `web/client/src/pages/billing/BillDetailPage.tsx`,
  `internal/platform/billing/billdto.go`, `internal/platform/billing/billpdf.go`,
  `internal/platform/billing/billpdf_test.go`, `test/integration/billdto_test.go`, `test/integration/sendbill_test.go`,
  `web/client/src/mocks/handlers/billing.ts`, `web/client/e2e/billing.spec.ts`, `docs/api.md`, `docs/billing.md`).
  A fractional discount could leave the PDF and API total a cent above or below the payment. Downloading an invoice
  issued before the upgrade shows the corrected total and tax, which can differ by a cent from a copy already sent.
  The bill page also corrects tax differences on open statements caused by rounding the net before tax.
  Existing copies, stored amounts and charges are unchanged.
