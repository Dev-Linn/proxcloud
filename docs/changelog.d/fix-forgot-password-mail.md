### Upgrade notes

- **The customer realm of the Keycloak that ProxCloud installs now follows the portal's mail settings** (#1207): the
  Compose install, the installer, and the chart with `keycloakx.enabled` and `auth.sso.enabled`. An SMTP integration you
  already have (or the `PROXCLOUD_MAIL_*` settings) reaches it with the upgrade, without typing the password again, and
  "Forgot password?" then works. To keep it off, turn "Forgot password" off in Keycloak after the upgrade (Realm settings,
  Login): it stays off. Without mail settings the link goes from the customers' sign-in page. A mail server you set in
  Keycloak by hand stays as it is, with its "Forgot password" setting. ProxCloud's service account `proxcloud-idp-admin`
  gets the role `manage-realm` in the customer realm for this.
- **The chart with `keycloakx.enabled` and `auth.sso.enabled: false`** (the default of that value) gets no mail server in
  Keycloak, and "Forgot password?" of an earlier version stays on the sign-in page (#1207). Turn `auth.sso.enabled` on
  with `keycloakConfigCli.enabled`, or set a mail server in Keycloak, or turn "Forgot password" off there. The steps are in
  the self-hosting guide, Single Sign-On, Password reset mail. The same holds for a Keycloak of your own: it is not changed.
- **A password reset by mail asks for the one-time code of an account that has one** (#1207), where ProxCloud sets the mail
  server. The realm job puts the customer realm on the new flow `proxcloud reset password`; Keycloak's own flow let the
  person set up a new authenticator with the mail alone. Someone who lost the authenticator asks you to remove it
  (Keycloak, Users, Credentials). A reset flow you chose yourself in that realm is replaced: choose it again after the
  upgrade.
- **If you limit Keycloak's outgoing connections**, as the Single Sign-On guide asks, allow your mail server's address and
  port (#1207). Otherwise the link is there and no mail arrives.

### Fixed

- **"Forgot password?" on the customers' sign-in page sends its mail** (#1207), in the Compose install and in the Helm
  chart with the bundled Keycloak and `auth.sso.enabled`. The customer realm gets the SMTP integration of the operator
  console when it is saved, changed or removed, and the link is shown only while there is a mail server.
  **System, Sign-in providers** says when a mail server set in Keycloak by hand keeps the portal's out, or when the
  portal's could not be written. The Single Sign-On page of the self-hosting guide has a new section, Password reset
  mail, also for a Keycloak of your own.
