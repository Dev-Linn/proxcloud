### Added

- Prepared service and database backup policy fields for the console. For a future platform-managed
  PostgreSQL store, the console can distinguish a matching policy from an unavailable one without
  receiving connection details. Existing operator-configured stores keep their current response
  format. This does not enable a new provider or start a backup.
