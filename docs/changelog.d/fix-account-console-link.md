### Upgrade notes

- **Where the realm job does not set it, disable the required action yourself:** **Linking Identity Provider**
  (`idp_link`) of the customer realm, under **Authentication > Required actions**. That is a Keycloak the job does not
  manage (`keycloakConfigCli.enabled: false`), and a site without per-organization SSO (`auth.sso.enabled: false`, the
  chart's default) where you added identity providers in Keycloak by hand.

### Security

- **With SSO on, a customer can no longer link a provider in Keycloak's account console** (#923,
  `deploy/charts/proxcloud/files/keycloak-sso.json`, `internal/platform/sso/platform.go`). **Linked accounts** offered every
  provider with a **Link account** button, also for an identity with another email address. The realm job disables the action
  behind the button, and ProxCloud takes the providers an account is not linked to off that page. Links that exist stay.
