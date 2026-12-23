### Fixed

- **A platform upgrade that ends in its first stage no longer counts as started.** Stage 1 changes nothing, but the record said that the upgrade
  was in progress as soon as the run began. Every apply then continued the upgrade, and stage 7 refused the machines that
  the first stage had asked for (for example `etcd.members`: too few `kamaji` machines). The plan refuses such an upgrade before it starts, so this needed a start by the API, or a change
  of the site in between. Now the installation has its old phase again, the run card says that the upgrade did not start, and an
  apply on the installed release adds the machines. A Retry of an upgrade that has passed stage 1 still continues it.
