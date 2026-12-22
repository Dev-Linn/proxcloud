import { useEffect, useState } from "react"
import { useLocation } from "react-router-dom"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { BookOpen } from "lucide-react"
import { signinFailed, useAuth } from "@/lib/auth"
import { apiFetch } from "@/lib/api"
import { forgetReturnPath, isInvitationPath, rememberedReturnPath, safeReturnPath } from "@/lib/signin"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"

// GET /auth/providers: the sign-in providers for everybody that get a button here.
type Provider = { alias: string; name: string; kind: string }

// Kinds whose sign-in proves the address. A sign-in that started from an invitation link offers only these (and a
// password account, which only the operator makes on a site without mail).
const PROVING_KINDS = new Set(["google"])

// Public landing: one job — sign in. Split layout after the design-system product
// logins: a full-bleed brand visual on the left (space photography over the
// pixel-mosaic texture), a centered sign-in column on the right. Fully
// token-driven; works in both themes.
export function LoginPage() {
  const auth = useAuth()
  const location = useLocation()
  const [email, setEmail] = useState("")
  const [busy, setBusy] = useState(false)
  // The address of the email step when no organization SSO covers it: the page stays and offers the buttons for it.
  const [hinted, setHinted] = useState("")

  useEffect(() => {
    document.title = "ProxCloud Console"
  }, [])

  // Where the sign-in comes back to: the page that asked for it, or the invitation a "Switch account" left.
  const returnTo = rememberedReturnPath() ?? safeReturnPath(location.pathname + location.search + location.hash)
  const invitation = isInvitationPath(returnTo)

  // Aliases come from the API only, never from this page's URL. No answer (SSO off: 404) = no buttons.
  const queryClient = useQueryClient()
  const providersQuery = {
    queryKey: ["auth-providers"],
    queryFn: () => apiFetch<Provider[]>("/auth/providers").catch(() => []),
    retry: false,
    staleTime: 60_000,
  }
  const offered = (list: Provider[] | undefined) => (list ?? []).filter((p) => !invitation || PROVING_KINDS.has(p.kind))
  const providers = offered(useQuery(providersQuery).data)

  const signIn = (extraQueryParams: Record<string, string> = {}) => {
    forgetReturnPath()
    return auth.signinRedirect({ extraQueryParams, state: { returnTo } })
  }

  // Email first: an address in a domain with company SSO goes straight to that organization's identity provider.
  // Any other address stays on this page with the buttons for it, or goes to the password page when there are none.
  // A failed lookup is not fatal.
  const continueWithEmail = async () => {
    const address = email.trim()
    if (!address) return void signIn()
    setBusy(true)
    const found = await apiFetch<{ found: boolean; alias?: string }>("/auth/sso/discover", {
      method: "POST",
      body: { email: address },
    }).catch(() => ({ found: false, alias: undefined }))
    if (found.found && found.alias) return void signIn({ kc_idp_hint: found.alias, login_hint: address })
    // The list may still be on its way when the person is quick.
    if (offered(await queryClient.ensureQueryData(providersQuery)).length === 0) return void signIn({ login_hint: address })
    setBusy(false)
    setHinted(address)
  }

  const providerButtons = (loginHint?: string) =>
    providers.map((p) => (
      <Button
        key={p.alias}
        variant="outline"
        size="lg"
        className="w-full"
        disabled={auth.isLoading}
        onClick={() => void signIn({ kc_idp_hint: p.alias, ...(loginHint ? { login_hint: loginHint } : {}) })}
      >
        Continue with {p.name}
      </Button>
    ))

  return (
    <main className="flex min-h-screen w-full gap-3 bg-background p-3 text-foreground md:gap-5 md:p-5">
      {/* Brand visual — dropped below lg */}
      <div className="relative hidden overflow-hidden border lg:block lg:w-[55%] xl:w-[58%]">
        <div aria-hidden className="h-full w-full bg-muted" />
        <div className="absolute bottom-5 left-5 flex items-center gap-2 bg-black/70 px-3 py-1.5">
          <span className="status-dot status-dot-ok" />
          <span className="font-mono text-[11px] uppercase tracking-[0.05em] text-white/80">
            All regions operational
          </span>
        </div>
      </div>

      {/* Sign-in column */}
      <div className="flex flex-1 items-center justify-center px-4 py-8">
        <div className="flex w-full max-w-md flex-col items-center gap-10 text-center">
          <div className="flex items-center gap-2.5">
            <img src="/brand/logo.svg" alt="ProxCloud" className="h-7 w-auto dark:hidden" />
            <img src="/brand/logo-dark.svg" alt="ProxCloud" className="hidden h-7 w-auto dark:block" />
            <span className="text-eyebrow border px-1.5 py-0.5">console</span>
          </div>

          <div className="flex flex-col gap-4">
            <h1 className="font-display text-4xl font-medium tracking-tight md:text-5xl">
              ProxCloud<span className="text-primary">.</span>
            </h1>
            <p className="text-lg text-muted-foreground md:text-xl">
              {invitation
                ? "Sign in with the address the invitation was sent to."
                : "Compute, networking, storage and billing for your cloud — in one console."}
            </p>
          </div>

          {signinFailed(auth.error) ? (
            <p role="alert" className="w-full border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
              The sign-in did not finish. Try again, or choose another way to sign in.
            </p>
          ) : null}

          {hinted ? (
            <div className="flex w-full flex-col gap-3" data-testid="email-step">
              <p className="text-sm text-muted-foreground">
                Continue as <span className="font-medium text-foreground">{hinted}</span> with
              </p>
              {providerButtons(hinted)}
              <Button variant="ghost" size="lg" className="w-full" disabled={auth.isLoading} onClick={() => void signIn({ login_hint: hinted })}>
                Use a password
              </Button>
              <button
                type="button"
                className="text-xs text-muted-foreground underline underline-offset-4 hover:text-foreground"
                onClick={() => setHinted("")}
              >
                Use another address
              </button>
            </div>
          ) : (
            <div className="flex w-full flex-col gap-3">
              {providerButtons()}
              {providers.length > 0 ? (
                <div className="flex items-center gap-3 text-xs text-muted-foreground">
                  <span className="h-px flex-1 bg-border" />
                  or
                  <span className="h-px flex-1 bg-border" />
                </div>
              ) : null}
              <form
                className="flex flex-col gap-3 text-left"
                onSubmit={(e) => {
                  e.preventDefault()
                  void continueWithEmail()
                }}
              >
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="login-email">Email</Label>
                  <Input
                    id="login-email"
                    type="email"
                    autoComplete="email"
                    placeholder="you@example.com"
                    value={email}
                    onChange={(e) => setEmail(e.target.value)}
                  />
                </div>
                <Button type="submit" size="lg" className="w-full" disabled={auth.isLoading || busy}>
                  {auth.isLoading ? "Checking session…" : "Continue"}
                </Button>
              </form>
              <Button variant="ghost" size="lg" className="w-full" disabled={auth.isLoading} onClick={() => void signIn()}>
                Sign in with a password
              </Button>
              <Button asChild variant="outline" size="lg" className="w-full">
                <a href="/docs" target="_blank" rel="noopener noreferrer">
                  <BookOpen className="size-5" /> View docs
                </a>
              </Button>
              {/* An account made on the password page proves no address: not offered for an invitation. */}
              {invitation ? null : (
                <p className="mt-1 text-xs text-muted-foreground">New here? Create your account from the sign-in page.</p>
              )}
            </div>
          )}
        </div>
      </div>
    </main>
  )
}
