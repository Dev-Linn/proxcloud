// OIDC auth for the admin console — Keycloak master realm, client
// `proxcloud-admin`. Any master-realm user is auto-provisioned SUPER_ADMIN by
// the API; /admin/me returns role + granted permissions.
// The sign-in itself mirrors web/client/src/lib/auth.tsx (useSigninWithoutInteraction, signinFailed, the callback).
import { AuthProvider, useAuth as useOidcAuth } from "react-oidc-context"
import { ErrorResponse, UserManager, WebStorageStateStore, type User } from "oidc-client-ts"
import { useEffect } from "react"
import { useQuery } from "@tanstack/react-query"
import { config } from "./config"
import { markSigninTried, safeReturnPath, setReturnPath, signinTried } from "./signin"
import { apiFetch, setSessionRecovery, setTokenProvider } from "./api"
import { MOCK_ENABLED, mockAuthState } from "@/mocks/enabled"

// PKCE S256 needs crypto.subtle, which the browser only exposes in a SECURE CONTEXT (https, or
// http on localhost). Served over plain http from any other origin the console cannot do PKCE,
// so it refuses to sign in there, unless the deployment says it is served that way on purpose
// (allowInsecureAuth in /config.js, PROXCLOUD_ALLOW_INSECURE_AUTH=true on the container). Then,
// and only then, the code flow runs without PKCE.
const insecureContext = !window.isSecureContext
const insecureBlocked = !MOCK_ENABLED && insecureContext && !config.allowInsecureAuth

// The session (access, id and refresh token) lives in sessionStorage: it ends with the tab, and
// no other tab or later browser session can read it. A new tab signs in through the identity
// provider's own session: a redirect, no password.
const userManager =
  MOCK_ENABLED || insecureBlocked
    ? null
    : new UserManager({
        authority: config.authIssuer,
        client_id: config.authClientId,
        redirect_uri: window.location.origin + "/",
        post_logout_redirect_uri: window.location.origin + "/",
        scope: config.authScope,
        userStore: new WebStorageStateStore({ store: window.sessionStorage }),
        disablePKCE: insecureContext,
        // Renew 15 s before the token ends: the library's timer adds up to 5 s, which leaves about 10 s for the answer.
        // Its default of 60 s is the whole life of the operator realm's token: the console then renews every second.
        accessTokenExpiringNotificationTimeInSeconds: 15,
      })

if (userManager) {
  if (insecureContext) {
    console.warn(
      "proxcloud: insecure context (plain http on a non-localhost origin) and allowInsecureAuth is set: " +
        "signing in without PKCE. Serve the console over https for production.",
    )
  }
  // Earlier releases kept the session in localStorage: do not leave its tokens behind.
  try {
    window.localStorage.removeItem(`oidc.user:${config.authIssuer}:${config.authClientId}`)
  } catch {
    // storage blocked: nothing was kept there either
  }
  // What the API client does with a 401 (lib/api.ts). The user manager is called directly, not
  // through useAuth(): its signinSilent() flips isLoading and would unmount the whole console.
  setSessionRecovery({
    renew: async () => {
      // Refresh token only. The other way to renew is a hidden iframe, and the console refuses
      // to be framed (X-Frame-Options: DENY), by itself included.
      if (!(await userManager.getUser())?.refresh_token) return undefined
      return (await userManager.signinSilent())?.access_token
    },
    expire: () => void userManager.removeUser(),
  })
}

// strip ?code&state from the URL after the redirect completes; the page that asked for the sign-in is restored by
// the router (App.tsx), and only as a path of this console (lib/signin.ts).
const onSigninCallback = (user: User | undefined) => {
  setReturnPath(user?.state)
  window.history.replaceState({}, document.title, window.location.pathname)
}

function InsecureContextScreen() {
  return (
    <main className="flex min-h-screen items-center justify-center bg-background p-6 text-foreground">
      <div className="flex max-w-md flex-col items-center gap-4 text-center" role="alert">
        <h1 className="font-display text-2xl font-medium">This console must be served over HTTPS</h1>
        <p className="text-muted-foreground">
          Signing in needs a secure connection, and this page was opened over plain HTTP. Open the console at its
          https:// address.
        </p>
        <p className="text-sm text-muted-foreground">
          For administrators: an installation that is meant to run on plain HTTP sets{" "}
          <span className="font-mono text-xs">PROXCLOUD_ALLOW_INSECURE_AUTH=true</span> on the console container.
        </p>
      </div>
    </main>
  )
}

export function ProxCloudAuthProvider({ children }: { children: React.ReactNode }) {
  if (MOCK_ENABLED) return <>{children}</>
  if (!userManager) return <InsecureContextScreen />
  return (
    <AuthProvider userManager={userManager} onSigninCallback={onSigninCallback}>
      {children}
    </AuthProvider>
  )
}

// The automatic renewal (shortly before the access token expires) was refused by the identity
// provider: the session is over there, so it ends here too and the login page shows. A network
// error is not a refusal; the next API call settles that one (a 401, see lib/api.ts).
function useEndSessionOnRefusedRenewal() {
  useEffect(() => {
    if (!userManager) return
    return userManager.events.addSilentRenewError((error) => {
      if (error instanceof ErrorResponse) void userManager.removeUser()
    })
  }, [])
}

// In mock mode there is no OIDC provider; useAuth resolves to a canned
// always-authenticated master-realm session (see src/mocks/).
export const useAuth: typeof useOidcAuth = MOCK_ENABLED
  ? (() => mockAuthState as unknown as ReturnType<typeof useOidcAuth>)
  : useOidcAuth

// A tab without a session of its own (a new tab, a bookmark) signs in once through the identity provider's session,
// with no page shown there (prompt=none): the provider answers with the user, or with login_required and the login
// page shows. True while that sign-in starts.
export function useSigninWithoutInteraction(): boolean {
  const auth = useAuth()
  const start = !!userManager && !auth.isLoading && !auth.isAuthenticated && !auth.error && !signinTried()
  useEffect(() => {
    if (!start || signinTried()) return
    markSigninTried()
    const { pathname, search, hash } = window.location
    void auth.signinRedirect({
      prompt: "none",
      redirectMethod: "replace",
      state: { returnTo: safeReturnPath(pathname + search + hash) },
    })
  }, [start, auth])
  return start
}

// What a provider answers to prompt=none when it has no session to use: not a failure, the login page shows alone.
const NO_SESSION = ["login_required", "interaction_required", "consent_required", "account_selection_required"]

// A refused token renewal is a session the provider ended (a sign-out elsewhere, a timeout), not a failed sign-in.
export function signinFailed(error: ReturnType<typeof useOidcAuth>["error"]): boolean {
  if (!error || error.source === "renewSilent") return false
  return !(error.innerError instanceof ErrorResponse && NO_SESSION.includes(error.innerError.error ?? ""))
}

export function AuthBridge({ children }: { children: React.ReactNode }) {
  const auth = useAuth()
  setTokenProvider(() => auth.user?.access_token)
  useEndSessionOnRefusedRenewal()
  return <>{children}</>
}

export type AdminMe = {
  sub?: string
  email?: string
  firstName?: string
  lastName?: string
  role?: string
  permissions?: string[]
  version?: string // of the portal
  maintenanceOff?: boolean // the portal's own upkeep is switched off (--no-maintenance)
}

// Permission match supports the wildcard grants /admin/me can carry
// (admin:* or admin:<area>:*), mirroring the API's ExpandPatterns.
export function hasPermission(granted: string[] | undefined, want?: string): boolean {
  if (!want) return true
  if (!granted) return true // still loading: do not flash-hide
  if (granted.includes(want) || granted.includes("admin:*")) return true
  const area = want.split(":").slice(0, 2).join(":")
  return granted.includes(`${area}:*`)
}

export function useAdminMe() {
  const auth = useAuth()
  return useQuery({
    queryKey: ["admin-me"],
    queryFn: () => apiFetch<AdminMe>("/admin/me"),
    enabled: auth.isAuthenticated,
  })
}
