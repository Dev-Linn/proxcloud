## 2026-12-24: the customer realm gets the portal's mail server

**What changed**
- In the Keycloak ProxCloud installs (Compose, the installer, chart with `keycloakx.enabled` and
  `auth.sso.enabled`), the API writes `smtpServer` and
  `resetPasswordAllowed` of the customer realm from the portal's mail settings (`internal/platform/sso/realmmail.go`;
  start, 5-minute reconcile, integration saved or deleted). The switch is `PROXCLOUD_SSO_KC_MANAGE_MAIL`.
- Trust boundary: the service account `proxcloud-idp-admin` gets `manage-realm` in that realm. The realm job adds it only
  where ProxCloud runs Keycloak; `files/keycloak-sso.json`, which an operator applies to a Keycloak of their own, does not.
- New collection `sso_realm_mail`: the mail server ProxCloud wrote last, the password encrypted with the API's key.
- The realm job no longer sets `resetPasswordAllowed` for the bundled Keycloak, also with `auth.sso.enabled` off, where
  nothing is synced and the realm keeps the value it has.
- New flow `proxcloud reset password` in the customer realm, in force where the API sets the mail server: the mail, the
  account's one-time code when it has one, then the new password.

**Why**
- #1207: "Forgot password?" was offered and no mail was sent. Keycloak has no narrower role for the mail server. The
  account could already set every customer's password, so the reach in the customer realm grows little; the operators'
  realm (`master`) is left out, because `manage-realm` there reaches all of Keycloak. The earlier objection to a realm mail
  server, the mail link of Keycloak's stock first-login flow, no longer holds: organizations' providers are on
  `proxcloud first login`, and no first server is set while one is not.
- Keycloak's own reset flow sets up a new one-time code without asking for the old one. Turned on by an upgrade, it would
  have made the mailbox enough to get past the second factor.

**Diagrams updated:** c1-context.md (Keycloak to SMTP relay), c2-containers.md (Keycloak row), c3-components.md (Per-org SSO row)
