### Fixed

- The database restore form keeps the source location and engine version, rejects changed or ambiguous
  sources, and checks the chosen MySQL backup before creating a database
  (#948, `web/client/src/pages/platform/DatabasesPage.tsx`, `web/client/src/pages/platform/databaseRestore.ts`).
