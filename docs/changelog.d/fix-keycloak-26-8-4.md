### Upgrade notes

- **The upgrade recreates the bundled Keycloak on 26.8.4.** Sign-in is away while it restarts; sessions are kept in its
  database. What to look at before:
  - **A Keycloak tag of your own** (`keycloakx.image.tag` in your chart values) replaces the chart's: raise it to 26.8.3
    or newer, or remove it. An external Keycloak is yours to upgrade.
  - **A Helm install with `keycloakx.enabled` and no tag** ran the subchart's 26.6.2 and now moves to 26.8.4, with the
    database migrations of 26.7 and 26.8. Back up Keycloak's database first, and read Keycloak's
    [upgrading guide](https://www.keycloak.org/docs/latest/upgrading/) for those versions.
  - **An organization's OIDC provider that sends `email_verified: false` in the ID token** and nothing about it in
    UserInfo: Keycloak now believes it also with **Trust email from the provider** on, so ProxCloud refuses that sign-in
    (`sso_domain_not_allowed`) until the provider verifies the address. People who already sign in that way are
    affected too.

### Security

- **Keycloak moves to 26.8.4** (was 26.8.2), in the Compose install, the installer, the chart and the development
  stack. 26.8.3 fixes CVE-2026-127227 (critical): with a post login flow on an identity provider, which ProxCloud sets
  on the sign-in providers for everybody, a person who signs in through the provider could become another user of the
  realm. 26.8.3 and 26.8.4 fix further issues ([26.8.3](https://www.keycloak.org/2026/12/keycloak-2683-released),
  [26.8.4](https://www.keycloak.org/2026/12/keycloak-2684-released)).
- **The chart's bundled Keycloak runs that version by default.** `keycloakx.image.tag` was set only by
  `values-quickstart.yaml` and the installer; without it the chart ran the subchart's 26.6.2. A test keeps the tag equal
  in every install path (`deploy/tests/test_compose_production.py`).
