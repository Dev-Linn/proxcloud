import { Link } from "react-router-dom"

export function InvoiceRoundingNote() {
  return (
    <p className="mt-1 text-xs text-muted-foreground">
      Running totals and forecasts are before{" "}
      <Link
        to="/docs/concepts/billing-and-metering/invoice-rounding"
        className="text-primary-text underline underline-offset-4"
      >
        invoice rounding
      </Link>
      , so the total can differ when we issue your invoice and round each item to two decimal places.
    </p>
  )
}
