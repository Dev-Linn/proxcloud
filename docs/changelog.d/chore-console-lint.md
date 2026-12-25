### Changed

- **The two consoles have no lint warnings, and CI refuses a new one** (#597). The 55 warnings of the customer console and
  the 84 of the operator console are repaired in the code: what is not a component has its own file beside the page, and
  a form that follows a read sets its state in the same render, not one later. The rules are unchanged; the change adds
  one line per console that turns one off, in the table, with the reason beside it. `npm run lint` now fails on a
  warning, and the job `spa-smoke` runs it before the build.
