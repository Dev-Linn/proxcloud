### Upgrade notes

- **Bills issued before 0.17 now keep their tax** (#1235). The first start of this version stores on each of them the
  tax rates it is shown and charged with at that moment; no amount changes. If you edited such a rate or the customer's
  country after the bill was issued, the bill already follows that edit: correct it before the upgrade. If the rates
  cannot be stored, the API log says so (`tax rates of bills issued before 0.17 not stored`) and the next start tries
  again: until then end a rate and add a new one instead of editing it. The API starts to answer when this is done: a
  few seconds for some thousand customers with such bills. With tens of thousands Kubernetes can restart the new pod
  before that. Each start goes on where the last one stopped, and the old pod serves until the new one is ready.
- **A payment for an order charges the total of the order** (API only, #1235). `orderId` on a deposit
  (`add-funds`) or a card charge of an unpaid order of the same billing profile now sets the amount: an `amount` sent
  with it is ignored and can be left out, and the minimum deposit does not apply. Before, the amount was charged with
  the tax of that moment. Look at scripts that send an `orderId` with an amount that is not the net of the order: the
  card is charged the order's total, also when that is more than the amount sent.

### Fixed

- **A payment pays its order** (#1235, `internal/platform/payment/addfunds.go`, `internal/platform/payment/collect.go`,
  `internal/platform/order/order.go`). An order rounds the tax of each item, and its payment taxed the sum again: two
  items of 10.10 with 5% make 21.22, the payment took 21.21, the order stayed unpaid and the money became credit. After
  a change of a rate or of the customer's tax settings the two differed by more. In a currency without cents the
  tax of an order is now a whole amount. A total that still has a fraction is charged the next whole amount. When two
  payments are opened for one order, the second still becomes account credit: at most what a deposit of the same money
  gives.
- **An order can no longer have a tax below zero** (#1235, `internal/platform/org/billing_handler.go`,
  `internal/platform/pricing/tax.go`). Items below half a cent each got one from the rounding, and the total fell below
  the net. An unpaid order that holds one is charged its net.
- **Suspending, resuming or activating a customer no longer undoes a change an operator saves at the same moment**
  (#1235, `internal/platform/billing/activationservice.go`, `internal/platform/billing/suspension_job.go`), such as the
  Tax or the Price plans tab. It wrote the whole profile back. That also removed the bank details and the message
  template settings of the profile, at any time.
- **The daily send of the bills uses the tax settings and the country of now** (#1235,
  `internal/platform/billing/sendbill.go`), not those of the start of the run.
- **Two saves of one tax rate at the same moment keep both changes, and a rule cannot be deleted while a billing profile
  is being pinned to it** (#1235, `internal/platform/admin/tax.go`, `internal/platform/admin/billingprofile.go`).
- **The account credit applied to a bill in a currency without cents shows whole units** (#1235, refs #1164,
  `internal/platform/pricing/settle.go`), as the bill does. Bills already paid keep what they show.
