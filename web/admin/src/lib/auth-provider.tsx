// The components around the sign-in: the provider of its state, and the bridge that hands its token to the API client.
// The user manager and the hooks are in lib/auth.tsx.
import { AuthProvider } from "react-oidc-context"
import { ErrorResponse, type User } from "oidc-client-ts"
import { useEffect } from "react"
import { setReturnPath } from "./signin"
import { setTokenProvider } from "./api"
import { MOCK_ENABLED } from "@/mocks/enabled"
import { userManager, useAuth } from "./auth"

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
      if (error instanceof ErrorResponse) void userManager?.removeUser()
    })
  }, [])
}

export function AuthBridge({ children }: { children: React.ReactNode }) {
  const auth = useAuth()
  setTokenProvider(() => auth.user?.access_token)
  useEndSessionOnRefusedRenewal()
  return <>{children}</>
}
