### Fixed

- **Admin API and operator console: the remaining checks from #889 and #890.** The Admin API folds a billing profile's
  `currency` to upper case and refuses a code the platform does not know (`400 BAD_REQUEST`), on create and on update.
  The operator console's deposit edit refuses an amount of zero or below, and a customer's deposit request refuses an
  amount that rounds to zero at two decimals. The stuck-transaction scanner guards each record on its own: one stored
  charge or deposit that cannot be settled (for example a blank currency left by a record edit) stays `PENDING` with the
  reason recorded and the pass goes on to the next record. The operator console's project create refuses a name of
  only spaces; its project update refuses a blank name, a blank organization for a project that has one, and an
  organization that does not exist; its member add and role change refuse a role the organization does not have; and
  its user create and edit refuse an email that is not an address, the edit storing a valid one in lower case. `413`
  and `429` under `/admin-api/v1` answer in the Admin API's `error` shape. See #889 and #890.
