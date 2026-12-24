### Fixed

- **A new customer without billing details is no longer told that the project is suspended for an unpaid balance**
  (#1270, `internal/platform/project/cloud_writes.go`). Every project that was disabled, and not by an operator,
  refused a create or an action with that text, whatever the cause. It now says that the project is suspended or not
  active, and to open or reload the project in the console and check Billing for missing billing details, a missing
  payment method, unpaid bills or a low balance. The status stays `409`, and the text for an operator's suspension
  stays as it was.
