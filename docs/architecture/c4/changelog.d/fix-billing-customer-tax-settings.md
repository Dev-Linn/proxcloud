## 2026-12-23: one place picks a customer's tax rates, and a bill keeps them

**What changed**
- Billing component, behaviour change, no new element: `billing.TaxTable` picks the tax rates for every bill, document,
  mail, charge, deposit, order and payment. It applies the billing profile's `taxConfiguration`.
- The send stores the rates on the bill (`bill.taxRates`); an issued bill no longer reads the current ones.

**Why**
- Twelve callers selected rates by country alone, so the Tax tab did nothing (#891). An amount that follows a setting
  has to stay on a bill that was issued before the setting changed.

**Diagrams updated:** c4-code.md (rating table)
