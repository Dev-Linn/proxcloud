# Tax Rates

Tax rules tell ProxCloud what percentage to add on top of the net amount when it bills a customer. Each rule is matched against the country in the customer's billing address, so one deployment can charge different rates in different markets.

## Adding and editing taxes

Go to **System → Taxes** and use **Create tax rate**.

![Current Create tax rate dialog with synthetic example name, percentage and country](/docs-img/taxes-add-tax.png)

*Current UI captured locally with mock data; no tax rate was saved or live financial setting changed.*

| Field | Meaning |
|---|---|
| Name | Identifies the rate in the console, e.g. `VAT`. The invoice PDF labels each tax line with the name and the percentage, e.g. `VAT 19%`; a rate with no name prints `Tax 19%`. |
| Percentage | The percentage, a whole number, e.g. `19`. |
| Country | The country this rate applies to. Leave it empty for a fallback rate where no country-specific rate applies. |
| Applies to | Required. `ALL`, `BUSINESS_ONLY` (billing profiles of a company) or `CONSUMERS_ONLY` (the others). |
| Access mode | `PUBLIC` rates are selected automatically. A `SCOPED` rate is charged only to a billing profile that pins it ([one customer's tax](#one-customers-tax)). |

Two settings can be set only through the API (`/api/v1/admin/tax`): a start and end window (`startDate`/`startDateEnabled`, `endDate`/`endDateEnabled`) outside which the rate is not selected, and further `rateLevels`, which compound within the rate in ascending order: levels of 10% and 5% on 100 make 15.50 of tax. The edit form shows them and saving keeps them; an API update keeps the window fields and the `rateLevels` that its body leaves out, and an explicit `null` clears a date.

```
Name:       VAT
Percentage: 19
Country:    DE
Applies to: ALL     → 19% added for customers with a German billing address
```

## How the rates combine

When ProxCloud charges a bill or a deposit, it selects the `PUBLIC` rates of the billing profile's country that apply to the customer and are within their window. An all-countries rate applies only to customers whose country has no such rate of its own; a country rate replaces it rather than adding to it. Rates of the same country add up, each on the net amount: 10% and 5% on 100 make 15 of tax.

A deposit is charged its amount plus the tax selected this way; the account is credited the amount without the tax.

A customer with no rate of their country and no all-countries rate that applies to them is charged no tax at all.

## One customer's tax

The **Tax** tab of a billing profile changes the tax of that customer alone:

| Disable automatic tax calculation | Tax rule | The customer is charged |
|---|---|---|
| Off | (not used) | The rates selected automatically, as above. |
| On | No tax rule | No tax. |
| On | A rate | That rate and no other, also when it is `SCOPED`, of another country or for another audience. |
| On | A rate outside its start and end window, or one that no longer exists | The rates selected automatically. If none applies to the customer, their bills are not issued and their deposits and orders are refused. The tab says so. |

So only a customer marked as no-tax is charged none because of this tab. A bill that is not issued stays open and its page shows it without tax; the API log names the billing profile (`bills not issued`). Choose another rule or **No tax rule** on the tab, and the next daily run (00:30) issues it. A rate that a billing profile is pinned to cannot be deleted.

The settings apply everywhere at once: the running bill, the invoice, its mail and PDF, the card charge, deposits, orders and payments you record. A bill issued from v0.17 on keeps the tax rates it was issued with: a later change on the tab, of the customer's country or of a rate does not move it. A bill issued before v0.17 stores no rates: it uses the records whose window covers its issue date, so an edit of such a rate, or of the customer's country, moves it. While such bills are unpaid, end a rate and add a new one instead of editing it. If the tax rates cannot be read, ProxCloud issues and charges nothing until they can, instead of leaving the tax out.
