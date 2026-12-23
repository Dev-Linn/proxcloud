### Added

- **A stable release tells the update service its version**: the last job of `docker.yml` starts `publish-update.yml`,
  which can also be started by hand, for example to go back to a lower version. GitHub's short-lived identity token of
  that one workflow proves the sender, so no key is stored.
