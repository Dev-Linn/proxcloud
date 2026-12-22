import type { ReactNode } from "react"
import { useLocation, useNavigate, useParams, useSearchParams } from "react-router-dom"
import { useMutation, useQuery } from "@tanstack/react-query"
import { toast } from "sonner"
import { CheckCircle2, MailX } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, apiFetch } from "@/lib/api"
import { useAuth } from "@/lib/auth"
import { rememberReturnPath } from "@/lib/signin"
import { fmtDateTime, roleLabel } from "@/lib/format"

// GET /project-invites/{token} or /organization-invites/{token} → the invite for the CALLER's
// email + token, or {} when there is no matching (or an expired) invite.
type Invite = {
  email?: string
  projectId?: string
  projectName?: string
  organizationId?: string
  organizationName?: string
  role?: string
  expiresAt?: string
}

// Deep-link brand moment: this page renders outside AppShell (email links land
// here before the user has any project context), so it opens like Login — the
// Brand logo + console chip over the warm background, one focused card.
function BrandShell({ children }: { children: ReactNode }) {
  return (
    <main className="flex min-h-screen items-center justify-center bg-background px-4 py-10 text-foreground">
      <div className="flex w-full max-w-md flex-col gap-8">
        <div className="flex items-center justify-center gap-2.5">
          <img src="/brand/logo.svg" alt="ProxCloud" className="h-7 w-auto dark:hidden" />
          <img src="/brand/logo-dark.svg" alt="ProxCloud" className="hidden h-7 w-auto dark:block" />
          <span className="text-eyebrow border px-1.5 py-0.5">console</span>
        </div>
        {children}
        <SignedInFooter />
      </div>
    </main>
  )
}

// "Sent to a different email address" is this page's most common dead end —
// show which account is signed in and give it an exit.
function SignedInFooter() {
  const auth = useAuth()
  const email = auth.user?.profile.email
  return (
    <p className="text-center text-xs text-muted-foreground">
      {email ? (
        <>
          Signed in as <span className="font-medium text-foreground">{email}</span>
          {" · "}
        </>
      ) : null}
      <button
        type="button"
        className="underline underline-offset-4 transition-colors hover:text-foreground"
        onClick={() => void auth.signoutRedirect()}
      >
        Sign out
      </button>
    </p>
  )
}

function BrandCardHeader({
  eyebrow,
  title,
  description,
}: {
  eyebrow: string
  title: string
  description?: ReactNode
}) {
  return (
    <CardHeader>
      <div className="text-eyebrow">{eyebrow}</div>
      <CardTitle className="font-display text-2xl font-semibold tracking-tight">{title}</CardTitle>
      {description ? <CardDescription>{description}</CardDescription> : null}
      <div className="horizon mt-2" />
    </CardHeader>
  )
}

export default function JoinProjectPage() {
  const { token: tokenParam = "" } = useParams()
  const [searchParams] = useSearchParams()
  // email deep-link = /join-project?invite-token=…; direct route = /join/:token
  const token = tokenParam || searchParams.get("invite-token") || ""
  const navigate = useNavigate()
  // /join-organization?invite-token=… is the organization invitation's link; the rest is the same flow.
  const location = useLocation()
  const auth = useAuth()
  const isOrg = location.pathname.startsWith("/join-organization")
  const kind = isOrg ? "organization" : "project"

  const { data: invite, isLoading, error } = useQuery({
    queryKey: [`${kind}-invite`, token],
    queryFn: () => apiFetch<Invite>(`/${kind}-invites/${encodeURIComponent(token)}`),
    enabled: !!token,
    // A refusal (403) is an answer, not a failure: asking again counts against the lookup limit.
    retry: (n, e) => !(e instanceof ApiError && e.status < 500) && n < 1,
  })

  const accept = useMutation({
    mutationFn: () => apiFetch(`/${kind}-invites/accept/${encodeURIComponent(token)}`, { method: "POST" }),
    onSuccess: () => {
      toast.success(`Invite accepted — welcome to the ${kind}`)
      navigate("/")
    },
    onError: (e: Error) => toast.error(e.message),
  })

  const decline = useMutation({
    mutationFn: () => apiFetch(`/${kind}-invites/decline/${encodeURIComponent(token)}`, { method: "POST" }),
    onSuccess: () => {
      toast.success("Invite declined")
      navigate("/")
    },
    onError: (e: Error) => toast.error(e.message),
  })

  const valid = !!(invite?.projectId || invite?.organizationId)
  const name = isOrg ? invite?.organizationName : invite?.projectName

  if (isLoading) {
    return (
      <BrandShell>
        <Card>
          <CardHeader>
            <Skeleton className="h-3 w-20" />
            <Skeleton className="h-7 w-44" />
            <Skeleton className="h-4 w-full" />
          </CardHeader>
          <CardContent className="space-y-3">
            <Skeleton className="h-28 w-full" />
            <Skeleton className="h-9 w-full" />
          </CardContent>
        </Card>
      </BrandShell>
    )
  }

  // 403: the signed-in account may not take this invitation. The API's sentence names the invited address masked
  // (or says this account's address is not confirmed). "Switch account" ends the identity provider's session, so the
  // next sign-in can be another account, and comes back to this link.
  if (error instanceof ApiError && error.status === 403) {
    return (
      <BrandShell>
        <Card data-testid="wrong-account">
          <BrandCardHeader eyebrow="Invitation" title="Another account is needed" description={error.message} />
          <CardContent className="space-y-4">
            {auth.user?.profile.email ? (
              <p className="text-sm text-muted-foreground">
                You are signed in as <span className="font-medium text-foreground">{auth.user.profile.email}</span>.
              </p>
            ) : null}
            <Button
              className="w-full"
              onClick={() => {
                rememberReturnPath(location.pathname + location.search)
                sessionStorage.removeItem("proxcloud.userInit")
                void auth.signoutRedirect()
              }}
            >
              Switch account
            </Button>
            <Button variant="outline" className="w-full" onClick={() => navigate("/")}>
              Go to console
            </Button>
          </CardContent>
        </Card>
      </BrandShell>
    )
  }

  if (error) {
    return (
      <BrandShell>
        <Card>
          <BrandCardHeader
            eyebrow="Invitation"
            title="Couldn't load the invitation"
            description="Something went wrong while looking up this invite."
          />
          <CardContent className="space-y-4">
            <p className="border border-destructive/30 bg-destructive/5 px-3 py-2 text-sm text-destructive">
              {(error as Error).message}
            </p>
            <Button variant="outline" className="w-full" onClick={() => navigate("/")}>
              Go to console
            </Button>
          </CardContent>
        </Card>
      </BrandShell>
    )
  }

  if (!valid) {
    return (
      <BrandShell>
        <Card>
          <BrandCardHeader
            eyebrow="Invitation"
            title="Invite not found"
            description="This invitation is invalid, has expired, or was sent to a different email address than the account you are signed in with."
          />
          <CardContent className="flex flex-col items-center gap-6 pt-2">
            <div className="flex size-12 items-center justify-center rounded-full border bg-muted/50">
              <MailX className="size-6 text-muted-foreground" strokeWidth={1.5} />
            </div>
            <Button className="w-full" onClick={() => navigate("/")}>
              Go to console
            </Button>
          </CardContent>
        </Card>
      </BrandShell>
    )
  }

  return (
    <BrandShell>
      <Card>
        <BrandCardHeader
          eyebrow="Invitation"
          title={isOrg ? "Join organization" : "Join project"}
          description={
            isOrg
              ? "You have been invited to join an organization. Accepting adds you to it with the role below."
              : "You have been invited to join a project. Accepting adds you to the project and its organization."
          }
        />
        <CardContent>
          <dl className="divide-y border text-sm">
            <div className="flex items-center justify-between gap-4 px-4 py-2.5">
              <dt className="text-muted-foreground">Invited email</dt>
              <dd className="truncate font-medium">{invite?.email ?? "—"}</dd>
            </div>
            <div className="flex items-center justify-between gap-4 px-4 py-2.5">
              <dt className="text-muted-foreground">{isOrg ? "Organization" : "Project"}</dt>
              <dd className="truncate">
                {name ? (
                  <span className="font-medium">{name}</span>
                ) : (
                  <span className="font-mono text-xs">{invite?.projectId ?? invite?.organizationId}</span>
                )}
              </dd>
            </div>
            {isOrg ? (
              <div className="flex items-center justify-between gap-4 px-4 py-2.5">
                <dt className="text-muted-foreground">Role</dt>
                <dd>{roleLabel(invite?.role)}</dd>
              </div>
            ) : null}
            <div className="flex items-center justify-between gap-4 px-4 py-2.5">
              <dt className="text-muted-foreground">Expires</dt>
              <dd>{fmtDateTime(invite?.expiresAt)}</dd>
            </div>
          </dl>
          <div className="mt-6 grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Button
              variant="outline"
              onClick={() => decline.mutate()}
              disabled={decline.isPending || accept.isPending}
            >
              {decline.isPending ? "Declining…" : "Decline"}
            </Button>
            <Button onClick={() => accept.mutate()} disabled={accept.isPending || decline.isPending}>
              <CheckCircle2 className="size-4" />
              {accept.isPending ? "Accepting…" : "Accept invite"}
            </Button>
          </div>
        </CardContent>
      </Card>
    </BrandShell>
  )
}
