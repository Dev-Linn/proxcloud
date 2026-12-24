// OIDC auth (Keycloak, authorization code + PKCE) via react-oidc-context.
// After the first sign-in the platform user is initialized with
// POST /user (form field init, a marker) — idempotent get-or-create.
// The sign-in itself mirrors web/admin/src/lib/auth.tsx (useSigninWithoutInteraction, signinFailed, the callback).
import { useEffect, useRef, useState } from "react"
import { AuthProvider, useAuth as useOidcAuth } from "react-oidc-context"
import { ErrorResponse, UserManager, WebStorageStateStore, type User } from "oidc-client-ts"
import { config } from "./config"
import { isInvitationPath, markSigninTried, safeReturnPath, setReturnPath, signinTried } from "./signin"
import { apiFetchEnvelope, setSessionRecovery, setSsoRefusalHandler, setTokenProvider } from "./api"
import { Button } from "@/components/ui/button"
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
  // An invitation link signs in without the attempt; the admin console has none, so its callback marks nothing.
  markSigninTried()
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
// always-authenticated session (see src/mocks/).
export const useAuth: typeof useOidcAuth = MOCK_ENABLED
  ? (() => mockAuthState as unknown as ReturnType<typeof useOidcAuth>)
  : useOidcAuth

// A tab without a session of its own (a new tab, a bookmark) signs in once through the identity provider's session,
// with no page shown there (prompt=none): the provider answers with the user, or with login_required and the login
// page shows. An invitation link keeps its own sign-in page. True while that sign-in starts.
export function useSigninWithoutInteraction(): boolean {
  const auth = useAuth()
  const start =
    !!userManager &&
    !auth.isLoading &&
    !auth.isAuthenticated &&
    !auth.error &&
    !isInvitationPath(window.location.pathname) &&
    !signinTried()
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

const SSO_REFUSALS: Record<string, string> = {
  sso_required: "Your organization asks you to sign in with its own provider. Sign out, then enter your work email.",
  sso_domain_not_allowed: "Your identity provider cannot sign in this email address. Ask your administrator to verify the domain.",
  sso_idp_mismatch: "This account belongs to a different identity provider. Sign in through your organization's provider.",
  sso_idp_disabled: "The identity provider you signed in with is turned off. Contact your administrator.",
  sso_unavailable: "The sign-in rules could not be checked just now. Try again in a minute.",
  sso_operator_refused: "Single sign-on accounts cannot use this console.",
}

// The user init runs once per sign-in: the key holds the Keycloak session (sid, else auth_time), so a
// new sign-in in the same tab posts /user again, while a reload or a token renewal does not.
function userInitKey(profile?: { sub?: string; sid?: string; auth_time?: number }) {
  return profile?.sub ? `${profile.sub}:${profile.sid ?? profile.auth_time ?? ""}` : undefined
}

// Wires the bearer token into the API client + runs the user init of each sign-in. The first render waits
// for the init: on a first SSO sign-in it is what adds the person to their organization.
export function AuthBridge({ children }: { children: React.ReactNode }) {
  const auth = useAuth()
  const started = useRef(false)
  const initKey = userInitKey(auth.user?.profile)
  const [initDone, setInitDone] = useState(() => MOCK_ENABLED || sessionStorage.getItem("proxcloud.userInit") === initKey)
  const [refusal, setRefusal] = useState("")

  setTokenProvider(() => auth.user?.access_token)
  setSsoRefusalHandler(setRefusal)
  useEndSessionOnRefusedRenewal()

  useEffect(() => {
    if (!auth.isAuthenticated || started.current) return
    if (!auth.user?.id_token || sessionStorage.getItem("proxcloud.userInit") === initKey) {
      setInitDone(true)
      return
    }
    started.current = true
    // A marker only: the API takes everything from the access token it already checked.
    apiFetchEnvelope("/user", { method: "POST", form: { init: "1" } })
      .then(() => sessionStorage.setItem("proxcloud.userInit", initKey ?? ""))
      .catch((e) => console.warn("user init failed", e))
      .finally(() => setInitDone(true))
  }, [auth.isAuthenticated, auth.user, initKey])

  if (refusal) {
    return (
      <main className="flex min-h-screen items-center justify-center bg-background p-6 text-foreground">
        <div className="flex max-w-md flex-col items-center gap-5 text-center" role="alert">
          <h1 className="font-display text-2xl font-medium">{refusal === "sso_unavailable" ? "Sign-in rules not available" : "Single sign-on required"}</h1>
          <p className="text-muted-foreground">{SSO_REFUSALS[refusal] ?? "Your session is not allowed by your organization's sign-in rules."}</p>
          {/* A reload, so that the user init runs again as well: it may be what was refused. */}
          {refusal === "sso_unavailable" ? <Button onClick={() => window.location.reload()}>Try again</Button> : null}
          <Button
            variant={refusal === "sso_unavailable" ? "outline" : "default"}
            onClick={() => {
              sessionStorage.removeItem("proxcloud.userInit")
              void auth.signoutRedirect()
            }}
          >
            Sign out
          </Button>
        </div>
      </main>
    )
  }
  if (auth.isAuthenticated && !initDone) {
    return <div className="flex min-h-screen items-center justify-center text-muted-foreground">Signing in…</div>
  }
  return <>{children}</>
}
