import { useParams } from "react-router-dom"
import { ExternalLink, Unplug } from "lucide-react"
import { PageHeader } from "@/components/layout/PageHeader"
import { EmptyState } from "@/components/empty-state"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { useQuery } from "@tanstack/react-query"
import { apiFetchRaw } from "@/lib/api"
import { useAuth } from "@/lib/auth"
import { useBillingSummary, useProject, useProjectId, useUIMenu } from "@/lib/hooks"
import { originRe, substituteUrlVariables } from "@/lib/menu-url"

function NotConfigured() {
  return (
    <>
      <PageHeader title="Not available" eyebrow="More" description="This menu item is not configured." />
      <EmptyState
        icon={Unplug}
        title="Nothing to show here"
        hint="An administrator can configure custom menu items for this project in the admin console."
      />
    </>
  )
}

export default function MorePage() {
  const pid = useProjectId()
  const { slug = "" } = useParams()
  const auth = useAuth()
  const { data: init, isLoading } = useUIMenu(pid)

  const item = init?.menu?.items?.[slug] as
    | { displayName?: string; url?: string; renderMode?: string }
    | undefined
  const uses = (prefix: string) => (item?.url ?? "").replace(originRe, "").includes(`{{${prefix}`)

  const { data: summary, isPending: summaryPending } = useBillingSummary(pid)
  const { project, isPending: projectPending } = useProject(pid)
  // The person's own record (GET /account/details): user.id is the id the admin console shows.
  const needsMe = uses("user.id}}") || uses("user.firstName}}") || uses("user.lastName}}")
  const { data: me, isPending: mePending } = useQuery({
    queryKey: ["account-details"],
    queryFn: () => apiFetchRaw<{ id?: string; firstName?: string; lastName?: string }>("/account/details"),
    enabled: needsMe,
  })

  // The frame opens once, when every read its URL uses has answered or failed (a failed read gives no value).
  if (
    isLoading ||
    (uses("billingProfile.") && summaryPending) ||
    (uses("project.name}}") && projectPending) ||
    (needsMe && mePending)
  ) {
    return (
      <div className="space-y-6">
        <div className="space-y-2">
          <Skeleton className="h-3 w-16" />
          <Skeleton className="h-8 w-56" />
        </div>
        <Skeleton className="h-[420px] w-full" />
      </div>
    )
  }

  if (!item?.url) return <NotConfigured />

  const url = substituteUrlVariables(item.url, {
    "project.id": pid,
    "project.name": project?.name,
    "user.id": me?.id,
    "user.email": auth.user?.profile.email,
    "user.firstName": me?.firstName,
    "user.lastName": me?.lastName,
    "billingProfile.id": summary?.id,
    // Mirrors web/admin/src/pages/clients/profileName.ts; the summary's fullName is
    // "first last", a blank for a profile without names.
    "billingProfile.name":
      summary &&
      (summary.fullName?.trim() ||
        [summary.firstName, summary.lastName].filter(Boolean).join(" ") ||
        summary.companyName ||
        (summary.email as string | undefined) ||
        summary.id),
    "billingProfile.email": summary?.email as string | undefined,
  })

  // The URL is operator-configured, but only ever render web URLs — never javascript: etc. The configured URL must
  // start so too: else an empty value could join a scheme to a host that another value names.
  const web = (u: string) => u.startsWith("http://") || u.startsWith("https://")
  if (!web(item.url) || !web(url)) return <NotConfigured />

  const title = item.displayName ?? slug

  if ((item.renderMode ?? "IFRAME").toUpperCase() !== "IFRAME") {
    return (
      <>
        <PageHeader title={title} eyebrow="More" description="This item opens in a new browser tab." />
        <Button asChild variant="outline">
          <a href={url} target="_blank" rel="noreferrer">
            <ExternalLink className="size-4" /> Open {title}
          </a>
        </Button>
      </>
    )
  }

  // Embedded page: header keeps the console context; the iframe fills the rest
  // of the viewport inside a hairline-bordered card surface.
  return (
    <div className="flex h-[calc(100vh-var(--navbar-height)-3rem)] min-h-[420px] flex-col">
      <PageHeader title={title} eyebrow="More" />
      <div className="min-h-0 flex-1 overflow-hidden border bg-card shadow-card">
        {/* Operator-configured page from another site: scripts, forms and popups work, but it cannot
            navigate the console's own tab, and it is not told which console page embedded it. */}
        <iframe
          title={title}
          src={url}
          className="size-full border-0"
          sandbox="allow-scripts allow-forms allow-same-origin allow-popups"
          referrerPolicy="no-referrer"
        />
      </div>
    </div>
  )
}
