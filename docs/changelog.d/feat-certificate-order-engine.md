### Added

- **The engine that will order certificates from Let's Encrypt** (`internal/acme`,
  [details](docs/durable-jobs.md#external-effect-kinds)). **Nobody sees anything of it yet:** no page, no route and no
  timed job uses it, a site that updates makes no tables and asks no authority, and certificates of load balancers are
  uploaded as before. It proves a domain with a DNS record, so it can do wildcards; it goes on after a stop of the portal
  without asking for one certificate more than it counts; and it stays below the authority's weekly limits for all projects
  together.
  Two new Go modules: `github.com/mholt/acmez/v3` 3.1.7 (Apache-2.0, with parts under BSD-3), which the engine
  uses and which gets into the API with the first caller, and `github.com/letsencrypt/pebble/v2` 2.10.3 (MPL-2.0), a test
  authority that only the tests use. It brings `github.com/letsencrypt/challtestsrv` (MPL-2.0) and `github.com/miekg/dns`
  (BSD-3), which get into no binary either.
