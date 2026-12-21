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
| Access mode | `PUBLIC` rates are selected automatically. A `SCOPED` rate is never selected when tax is calculated, so it taxes no one. |

Two settings can be set only through the API (`/api/v1/admin/tax`): a start and end window (`startDate`/`startDateEnabled`, `endDate`/`endDateEnabled`) outside which the rate is not selected, and further `rateLevels`, which compound within the rate in ascending order: levels of 10% and 5% on 100 make 15.50 of tax. Saving such a rate in the console removes its window and its extra levels.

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
