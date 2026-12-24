### Added

- **A chart for a container registry on the managed platform**, `deploy/charts/proxcloud-registry` 0.1.0: Zot 2.1.24 behind
  ProxCloud's front, on a load balancer address and a volume of its own, with a certificate that cert-manager renews over
  Cloudflare or one that is uploaded ([README](deploy/charts/proxcloud-registry/README.md)). An unfinished upload is removed
  after an hour, an image without a tag seven days after its push.
- **Nothing changes on a site that updates.** The chart is off by default, not published, in no platform BOM, and no platform
  run installs it. The front's image has no digest yet, and the publish job refuses the chart until it has one.
