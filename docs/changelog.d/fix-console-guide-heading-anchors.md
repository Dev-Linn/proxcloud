### Fixed

- **Customer console: links to a section of a guide** (#1151). Fourteen links in the in-app guides named a heading that
  had no id, so they went nowhere. Every heading of a guide now has the id GitHub gives it, repeated headings included.
  A guide URL with a fragment opens at that heading, keeps it in place while fonts and screenshots load, and the Tab key
  continues from there. `web/client/src/pages/docs/DocsPage.tsx`, `web/client/src/lib/heading-ids.ts`.
