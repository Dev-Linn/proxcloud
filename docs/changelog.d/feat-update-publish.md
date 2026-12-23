### Added

- **The update service serves several apps** ([update-receiver/README.md](update-receiver/README.md)). An app is one block
  of configuration: its address, its channels, what is counted. Its CI publishes a version with
  `PUT /v1/<app>/release`; GitHub's short-lived identity token of one workflow proves the sender, so no key is stored.
- **A stable ProxCloud release publishes its version in the same way**: the last job of `docker.yml` starts
  `publish-update.yml`, which can also be started by hand, for example to go back to a lower version.
