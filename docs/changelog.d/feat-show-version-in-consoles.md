### Upgrade notes

- **Signed-in customers see the installed ProxCloud version after the upgrade.** To hide it, turn off **Show the
  version to customers** in System → Platform of the admin console. Installations without the setting have it on.

### Added

- **Both consoles show the version that runs**, at the foot of the sidebar. A release links to its GitHub release
  page; a build that is not a release shows `X.Y.Z-dev+<commit>` and has no link. The images that the installer
  builds (`images.build`, the default) count as a release when the checkout is at its tag, unmodified.
  The operator console always shows it. In the customer console it follows the new switch (`branding.showVersion` of the platform configuration): when
  it is off, the API does not send the version to customers. An update of the platform configuration that does not
  name the switch keeps it. Pages and answers that need no sign-in do not show the version.
- **`proxcloud-api version`** prints the version of the API image, and the start line of the API's log has it.
