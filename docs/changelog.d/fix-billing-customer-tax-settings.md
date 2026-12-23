### Upgrade notes

- **Customers marked as no-tax are no longer taxed, from their next bill on** (#891). The **Tax** tab of a billing
  profile did nothing; now it takes effect. Before the upgrade, look at the profiles with **Disable automatic tax
  calculation** on: one with **No tax rule** is charged no tax, and one with a rule is charged that rule only. This
  covers the running bill, deposits and orders. Bills already issued do not follow the tab, also the unpaid ones. If the rule
  has ended or was deleted and no automatic rate applies either, the bill is not issued and deposits are refused until
  you choose on the tab. The setting could have been lost when the customer saved their billing details or changed the
  default card, or when the profile was activated or suspended: check it.
- **Orders** (API only, #891): an order keeps the tax it was made with, but its payment takes the customer's tax of
  now. Make the unpaid orders of a customer whose tax changes with the upgrade again **before** they are paid. If the
  tax is now lower, the payment does not cover the old order: the order stays unpaid and the payment, without its tax,
  becomes account credit. If the tax is now higher, as with a pinned rule above the automatic rate, the customer is
  charged more than the old order says: the order is marked as paid, and the excess is not credited.
- **An unpaid bill can ask for another amount** (#891) if a tax rate started or ended since the bill was issued: the
  bill page and the charge now follow its PDF.
- **Tax rates that cannot be read stop billing** (#891). A bill is not issued and a card is not charged until the rates
  can be read. They used to count as no tax.

### Fixed

- **A customer's tax settings are applied everywhere** (#891, `internal/platform/billing/taxrates.go`). The bill pages,
  the PDF, the mail, the card charge, deposits, orders and recorded payments show and take the same tax. A pinned rule
  that is deleted or outside its window falls back to the automatic rates. If none applies, nothing is issued or
  charged: the API log names the billing profile, and issuing the bill by hand answers why. Pinning a rule that does
  not exist is refused, and so is the delete of any rate that a profile is pinned to, not only of a `SCOPED` one.
- **A bill issued from this version on keeps the tax it was issued with** (#891). A later change of a rate, of the
  customer's country or of their tax settings no longer changes it. A bill issued before this version uses the rates whose window covers its issue
  date, on its page and in the charge as in its PDF, so an edit of such a rate, or of the customer's country, still moves it: while such bills are unpaid, end a
  rate and add a new one.
- **Saving a tax rate in the console keeps its start and end window and its further levels** (#891,
  `web/admin/src/pages/system/TaxesPage.tsx`, `internal/platform/admin/tax.go`). The form shows them.
  `PUT /api/v1/admin/tax/{id}` keeps the window fields and the `rateLevels` that the body leaves out; it removed them.
