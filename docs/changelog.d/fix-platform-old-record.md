### Fixed

- **A restored portal database can no longer put the platform back to an older release.** After a restore of a backup from
  before a platform upgrade, "Apply this release" wrote every chart of the old release over the newer ones, the tenants'
  etcd included. The apply now compares the running charts with the ones it would write, and ends with `record_outdated`
  before it writes any. The plan says so too. Compare the settings with what runs and save the differences, then start the
  upgrade to the current release again: it finds the charts in place and corrects the record ([details](docs/managed-services.md#when-the-record-is-older-than-the-platform)).
- **An upgrade no longer deletes machines that serve.** With settings that have fewer machines than the platform, as those of
  a restored record can, it deleted the others. The plan and the run now name them and stop (`unexpected_rollout`), also for
  the machines of a separate sandbox cluster. Make a group smaller with an apply of its own.
