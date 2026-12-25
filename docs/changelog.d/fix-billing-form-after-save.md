### Fixed

- **System → Billing configuration shows the saved values after a save**
  (`web/admin/src/pages/system/BillingConfigurationPage.tsx`). The form went back to the values from before the save, and
  a second save could then store them again. It now shows what the API answered to the save. What you type while a save
  runs, or before one that fails, stays in the form. When the configuration cannot be read again, the page says so and
  keeps the form. See #1326.
- **The Services tab of a cloud provider no longer turns its switches back for a moment after a save**
  (`web/admin/src/pages/system/CloudProviderDetailPage.tsx`), and keeps a switch that you turn while the save runs.
  See #1326.
