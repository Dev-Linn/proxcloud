### Added

- **The update service takes versions from the CI of other apps** (`PUT /v1/<app>/release`,
  [update-receiver/README.md](update-receiver/README.md)). GitHub's short-lived identity token of one workflow proves the
  sender, so no key is stored. ProxCloud's own version still comes from its GitHub releases, and nothing changes for an
  installation.
