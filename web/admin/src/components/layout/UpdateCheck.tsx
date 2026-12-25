import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { apiFetch } from "@/lib/api"
import { useAdminMe } from "@/lib/auth"
import { fmtDateTime } from "@/lib/format"
import { useAdminGet } from "@/lib/hooks"
import { hasPermission } from "@/lib/permissions"

// The daily update check (docs/update-check.md): the notice from the first start on, the switch, and the quiet line
// that a newer version exists. Operators only; the customer console has none of it.

type UpdateCheck = {
  state?: "on" | "off" | "env_off" | "log" | "no_key"
  endpoint: string
  headers?: Record<string, string>
  nextAt?: string
  lastAt?: string
  lastResult?: string
  noticeDismissed: boolean
  newerVersion?: string
  newerUrl?: string
}

const PATH = "/admin/update-check"
const DOCS = "https://github.com/mutex-solutions/proxcloud/blob/main/docs/update-check.md"

// Why the console cannot switch the check.
const FIXED: Record<string, string> = {
  env_off: "Turned off by the deployment: PROXCLOUD_UPDATE_CHECK or DO_NOT_TRACK of the API. Nothing is sent.",
  log: "Log mode, set by the deployment: the API writes the request to its log when it starts and sends nothing.",
  no_key: "This build has no signing key, so it never asks. Only the published images of a release do.",
}

function useUpdateCheck() {
  const { data: me } = useAdminMe()
  const can = (permission: string) => !!me && hasPermission(me.permissions ?? [], permission)
  const { data } = useAdminGet<UpdateCheck>(PATH, can("admin:platform_config:read"))
  return { check: data?.state ? data : undefined, canUpdate: can("admin:platform_config:update") }
}

function useUpdateCheckPut() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (body: { enabled?: boolean; noticeDismissed?: boolean }) => apiFetch<UpdateCheck>(PATH, { method: "PUT", body }),
    onSuccess: (saved) => qc.setQueryData(["admin-get", PATH], saved),
    onError: (e) => toast.error((e as Error).message),
  })
}

function DocsLink() {
  return (
    <a className="underline underline-offset-2 hover:text-foreground" href={DOCS} target="_blank" rel="noopener noreferrer">
      Every field, the receiver and what it keeps
    </a>
  )
}

function Payload({ check }: { check: UpdateCheck }) {
  if (!check.headers) return null
  return (
    <details className="w-full text-sm">
      <summary className="w-fit cursor-pointer font-medium text-foreground">Show the exact request</summary>
      <pre className="mt-2 border bg-muted/60 p-3 font-mono text-xs break-all whitespace-pre-wrap text-foreground">
        {[`GET ${check.endpoint}`, ...Object.entries(check.headers).map(([k, v]) => `${k}: ${v}`)].join("\n")}
      </pre>
      <p className="mt-1 text-xs text-muted-foreground">
        This is the request as it would leave now. There is no body. The time, the request id and the token are new in every
        request; the token signs the first two and the installation id (X-Client-Session).
      </p>
    </details>
  )
}

export function UpdateCheckNotice() {
  const { check, canUpdate } = useUpdateCheck()
  const put = useUpdateCheckPut()
  if (check?.state !== "on" || check.noticeDismissed) return null
  return (
    <Alert role="region" aria-label="Update check" className="mb-6">
      <AlertTitle className="line-clamp-none">ProxCloud checks for a new version once a day</AlertTitle>
      <AlertDescription className="gap-3">
        <p>
          This portal asks {new URL(check.endpoint).host} for the newest version.{" "}
          {check.lastAt && `Last check: ${lastCheck(check)}. `}
          {check.lastAt ? "The next check" : "The first check"} is due on {fmtDateTime(check.nextAt)} or a few minutes
          later. The request carries a random installation id, the version and the install method, so that the project can count
          installations. It carries no domain, address, account or resource name. The project keeps it under a pseudonymous
          id, a hash of the random one, and sends a copy to PostHog, an analytics service in the US.
        </p>
        <Payload check={check} />
        <DocsLink />
        {canUpdate && (
          <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="outline" disabled={put.isPending} onClick={() => put.mutate({ enabled: false, noticeDismissed: true })}>
              Turn off
            </Button>
            <Button size="sm" variant="outline" disabled={put.isPending} onClick={() => put.mutate({ noticeDismissed: true })}>
              Keep on
            </Button>
          </div>
        )}
      </AlertDescription>
    </Alert>
  )
}

function lastCheck(check: UpdateCheck): string {
  if (!check.lastAt) return "none yet"
  const result =
    check.lastResult === "ok" ? "answered"
    : check.lastResult === "unreachable" ? "not reached"
    : check.lastResult === "bad_answer" ? "an answer that was refused"
    : check.lastResult?.startsWith("http_") ? `answered with HTTP ${check.lastResult.slice(5)}`
    : "no result"
  return `${fmtDateTime(check.lastAt)}, ${result}`
}

export function UpdateCheckCard() {
  const { check, canUpdate } = useUpdateCheck()
  const put = useUpdateCheckPut()
  if (!check?.state) return null
  const fixed = FIXED[check.state]
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">Update check</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="flex flex-wrap items-center gap-x-6 gap-y-3 border p-4">
          <div className="flex items-center gap-2">
            <Switch
              id="pc-update-check"
              aria-describedby="pc-update-check-help"
              checked={check.state === "on"}
              disabled={!!fixed || !canUpdate || put.isPending}
              onCheckedChange={(enabled) => put.mutate({ enabled })}
            />
            <Label htmlFor="pc-update-check" className="text-sm font-normal">Ask for the newest version once a day</Label>
          </div>
          <p id="pc-update-check-help" className="text-xs text-muted-foreground">
            {fixed ?? "Turning it off stops every request. Turning it on again keeps the same id."}
          </p>
        </div>
        {!fixed && (
          <p className="text-sm text-muted-foreground">
            Last check: {lastCheck(check)}.{check.state === "on" && ` Next check: ${fmtDateTime(check.nextAt)} or a few minutes later.`}
          </p>
        )}
        <Payload check={check} />
        <p className="text-sm text-muted-foreground"><DocsLink /></p>
      </CardContent>
    </Card>
  )
}

// One quiet line above the installed version at the foot of the sidebar; hidden on the collapsed rail.
export function NewerVersion() {
  const { check } = useUpdateCheck()
  if (!check?.newerVersion || !check.newerUrl) return null
  return (
    <a
      href={check.newerUrl}
      target="_blank"
      rel="noopener noreferrer"
      className="border-t border-sidebar-border px-4 py-2 text-xs text-muted-foreground underline-offset-2 outline-none group-data-[collapsible=icon]:hidden hover:text-sidebar-foreground hover:underline focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:ring-inset"
    >
      Version {check.newerVersion} is available<span className="sr-only"> (release notes, opens in a new tab)</span>
    </a>
  )
}
