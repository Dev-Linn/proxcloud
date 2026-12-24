### Added

- **The customer console has a page Container registry, under Platform** (`web/client/src/pages/registry`). It shows what
  the project's images take of its quota, the repositories with each tag's digest, size and date, and which functions need
  an image. A tag is deleted after a warning. Access tokens, pull only or pull and push, with or without an end, are
  made and revoked there; a token is shown once, with the `docker login` line for it.
- **The page is hidden on a site without a registry**: the menu has no entry, the address says that it is not available,
  and nothing is asked. No site has one yet, so an upgrade alone shows nothing new. A project that is not attached to the
  site's registry is told the same; a new project that is still being set up is not, and the page opens by itself then.

### Changed

- **A link of your own in the customer menu no longer opens a page of the console by its name.** A custom menu item called
  "DNS" or "Kubernetes", on a site that does not offer that service, also showed the console's page of that name, which
  could load nothing. Your link stays as it is. The operator guide to custom menu items says what a link with the name of
  a service does.

### Fixed

- **A page the customer menu hides stayed reachable by its address in other letters** (`/Snapshots`). The check now reads
  the address as the router does.
- **When the menu of a project could not be loaded**, a page that needs it said that the operator had not enabled it. It
  says now what happened, with a button **Retry**.
- **The customer console on a phone**: a screen reader reads the name of the link to the guides at the top of each page,
  and the keyboard reaches a command that is wider than the screen.
