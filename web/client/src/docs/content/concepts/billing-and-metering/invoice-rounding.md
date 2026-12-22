# Invoice rounding

Running totals and forecasts are before invoice rounding, so the total can differ when we issue your invoice and round each item to two decimal places.

An open statement shows charges accrued so far. A month-end estimate also includes expected usage; it is not a final invoice total.

For example, 10,000 sandbox runs at 0.0051 each accrue 51.00. Each item rounds to 0.01 on its own, so the invoice totals 100.00 before tax.

An item of 0.005 rounds up to 0.01. Sandbox items that round to zero are also added up by project, and that sum is rounded once. If the rounded sum is positive, it appears as a single line for those short runs.
