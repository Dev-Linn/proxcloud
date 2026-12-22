### Fixed

- **Statement and invoice PDF lines add up to the total** (#1121, `internal/platform/billing/billpdf.go`,
  `internal/platform/billing/billpdf_test.go`, `docs/billing.md`). Open statements group short sandbox runs by project.
  **Usage so far minus the rounded items above: this statement only** explains gaps over one cent on open statements.
  A $0.11 server and ten disks at $0.0049 show $0.11 in items, a $0.05 difference and a $0.16 total before tax.
  If each disk reaches $0.10, those rows bring the total to $1.11 with the same server cost.
  **Total after adjustments minus the rounded lines above** explains gaps over one cent on open statements and
  issued invoices (sent or paid). Three discounts of −$1.0045 print as −$1.00 each with a −$0.01 difference.
  On both statements and invoices, **Rounding** covers only a remaining gap after tax.
