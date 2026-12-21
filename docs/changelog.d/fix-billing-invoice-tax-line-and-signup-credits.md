### Fixed

- **The invoice prints the tax the card is charged, and names the rate** (`internal/platform/billing/billpdf.go`,
  `internal/platform/billing/billdto.go`, `internal/platform/pricing/currency.go`; refs #891). With tax rates set and
  **GST registered** off, the bill PDF printed no tax line and a total equal to the net, while the card collect for the
  same bill charged net plus tax: a bill of net 100 with one 10% rate printed 100.00 and charged 110.00. Every selected
  rate now prints a line labelled with the rate's name and percentage (`VAT 10%`; an unnamed rate prints `Tax 10%`),
  and the lines add up to the invoice total minus the net: with one rate it is the exact tax, with several the last
  line carries the rounding difference. The total and the bill overview's gross and unpaid amounts are rounded to the
  currency's charge precision (whole yen, two decimals of a dinar) as settlement rounds the card charge, so they equal
  what is charged. **GST registered** now controls only the title, the GST registration number and the excl./incl. GST
  wording. The bill record itself is unchanged, and the PDF is still drawn at download as before.
- **A profile activated automatically by saving its billing details gets the configured sign-up credits**
  (`internal/platform/billing/update.go`, `internal/platform/billing/activationservice.go`; refs #891). Only an
  operator, Admin API or validation activation minted the provisioning promotional credits, so a customer that
  activated itself on the billing form got none. Every activation now runs the same credit grant (and the affiliate
  sign-up bonus) once; the NEW→ACTIVE write is conditional, so a second activation cannot mint a second credit.
