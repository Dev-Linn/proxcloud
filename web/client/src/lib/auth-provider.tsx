// The components around the sign-in: the provider of its state, and the bridge that hands its token to the API client.
// The user manager and the hooks are in lib/auth.tsx.
import { useEffect, useRef, useState } from "react"
import { AuthProvider } from "react-oidc-context"
import { ErrorResponse, type User } from "oidc-client-ts"
import { markSigninTried, setReturnPath } from "./signin"
import { apiFetchEnvelope, setSsoRefusalHandler, setTokenProvider } from "./api"
import { Button } from "@/components/ui/button"
import { MOCK_ENABLED } from "@/mocks/enabled"
import { userManager, useAuth } from "./auth"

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
      if (error instanceof ErrorResponse) void userManager?.removeUser()
    })
  }, [])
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

  // Nothing to wait for: this sign-in was initialized before, or it has nothing to initialize.
  if (auth.isAuthenticated && !initDone && (!auth.user?.id_token || sessionStorage.getItem("proxcloud.userInit") === initKey)) {
    setInitDone(true)
  }

  setTokenProvider(() => auth.user?.access_token)
  setSsoRefusalHandler(setRefusal)
  useEndSessionOnRefusedRenewal()

  useEffect(() => {
    if (!auth.isAuthenticated || started.current) return
    if (!auth.user?.id_token || sessionStorage.getItem("proxcloud.userInit") === initKey) return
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
