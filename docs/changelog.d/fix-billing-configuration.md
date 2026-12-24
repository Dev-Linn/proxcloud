### Upgrade notes

- **On a site with several billing configurations, the settings now come from the default one** (refs #891), which the
  console shows and saves. They came from the first one stored, whatever the console said. This can suspend customers,
  and change what they are charged: the suspension policy, the units per month (`settings.timeUnitLimits`), the
  sign-up credits, the activation constraints, the expiry reminders and the promotion codes switch are all affected.
  Before the upgrade, list the configurations with `GET /api/v1/admin/billing/configuration`. With one entry nothing
  changes. With more, open **System → Billing configuration** and check that every tab holds what should apply. The base
  currency does not change: it stays the first configuration's, because the stored prices, credits and bills are in it.
- **The Payment method and Billing profile validation constraints can now be met** (refs #891). Until now a customer who
  had to meet one stayed `NEW` until an operator activated the profile. New customers can now become active without you,
  get the sign-up credits and use resources. A card or a deposit counts only while **Auto-activation enabled** is on. To
  go on activating every customer by hand, leave it off with **Payment method** at `REQUIRED`. Customers who wait since
  before the upgrade are not activated by it. Activate them by hand: the **Validations** queue shows them only once they
  save their billing details again. A deposit or a new card activates them too, where one is asked for.
- **A list that ignored `limit` and `offset` now answers the page they ask for** (refs #891). A script that sent a
  `limit` and still counted on every row must leave it out or follow `paging.total`. A value that is not a number is a
  `400`.

### Fixed

- **A saved card, a deposit or an approved validation activates a customer who waited for it**
  (`internal/platform/billing/activation.go`). Deposits add up to the **Minimum deposit amount**; refunded ones and
  credits granted by an operator do not count. A new customer who saves the billing details enters the **Validations**
  queue, and again after a rejection when the details are saved again. The customer's **Billing → Funds** page offers the
  deposit while the profile waits (`web/client/src/pages/billing/FundsPage.tsx`).
- **A new profile keeps the currency its billing details gave it** while it waits for its activation
  (`internal/platform/billing/update.go`). It was dropped, and a deposit or a card was then refused. A customer who was
  stored that way gets the base currency when the profile is next read (`internal/platform/billing/repo.go`).
- **Saving the billing details or the default card no longer undoes what happened to the profile meanwhile**
  (`internal/platform/billing/update.go`, `internal/platform/billing/cards.go`). The save wrote the whole profile back,
  so an activation or a suspension at the same moment could be lost, and the sign-up credits given twice.
- **Billing jobs and reads use the default billing configuration** (`internal/platform/billing/repo.go`), and
  `PUT /api/v1/admin/billing/configuration/invoice-gateway` writes to it.
- **The offset lists of the API read `limit` and `offset`** and report the page they answer (`pkg/httpx/response.go`,
  `docs/api.md`). The operator's raw lists and the rules of a price plan are now in the order of their ids, so their
  rows can stand in another order than before. The billing profile search no longer takes `limit` and `offset` for
  fields to match.
- **The mail about a missing card carries the suspension limits of the profile's own policy** when it has one, and none
  for an exempt profile (`internal/platform/payment/collect.go`).
- **The promotion codes switch shows on when it was never saved**, as the redeem reads it
  (`internal/platform/billing/repo.go`). The console showed it off, and any save of the page then stored it off: check
  the switch if customers cannot redeem codes.
- **A price plan clone and a rule clone refuse a rule whose time unit or resource type ProxCloud does not know**
  (`internal/platform/admin/priceplan.go`). Such a rule never bills. The `400` names it, and nothing is written or
  overwritten. Stored rules do not change.
- **An unknown PDF template type is a `400`**, not a `500` (`internal/platform/admin/pdftemplate.go`), also when a
  template without a known type is reverted to its default.
- **The account activation page of the operator's docs says what the code does**
  (`web/admin/src/docs/content/platform-admin/account-activation.md`), and the Platform setup page and the quickstart no
  longer say that a customer needs auto-activation turned on.
