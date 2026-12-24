### Fixed

- **The operator console renews its session once per access token, not every second** (#1266,
  `web/admin/src/lib/auth.tsx`). The operator realm's access tokens live 60 seconds, and the sign-in library renews
  60 seconds before the end unless told otherwise, so every open tab sent a token request about once a second and used
  up a refresh token each time. The console now renews 15 seconds before the end. The token's lifetime is unchanged.
