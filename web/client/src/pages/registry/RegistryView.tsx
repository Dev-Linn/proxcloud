import { useId } from "react"
import { ChevronRight, Package, Tags, TriangleAlert } from "lucide-react"

import { EmptyState } from "@/components/empty-state"
import { PageHeader } from "@/components/layout/PageHeader"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { fmtBytes, fmtDateTime } from "@/lib/format"
import { cn } from "@/lib/utils"

// View data only. Usage, repository names and the expanded repository's tags
// can arrive independently; the parent owns selection and any data fetching.
type Pending = { status: "loading" } | { status: "error"; retry?: () => void }
type Result<T> = Pending | { status: "ready"; data: T }

export type RegistryTag = {
  name: string
  digest: string
  sizeBytes: number | null
  pushedAt: string | null
}

export type RegistryViewProps = {
  usage: Result<{ usedBytes: number; quotaBytes: number | null }>
  repositories: Result<readonly string[]>
  selection: { repository: string; tags: Result<readonly RegistryTag[]> } | null
  onSelectRepository: (repository: string | null) => void
}

function RequestStatus({ subject, state }: { subject: string; state: Pending }) {
  if (state.status === "loading") {
    return (
      <p role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
        <Spinner aria-hidden="true" /> Loading {subject}…
      </p>
    )
  }
  return (
    <Alert variant="destructive">
      <TriangleAlert aria-hidden="true" />
      <AlertDescription>
        <p>Could not load {subject}.</p>
        {state.retry && (
          <Button type="button" size="sm" variant="outline" onClick={state.retry}>
            Retry {subject}
          </Button>
        )}
      </AlertDescription>
    </Alert>
  )
}

function RegistryUsage({ usage }: Pick<RegistryViewProps, "usage">) {
  if (usage.status !== "ready") return <RequestStatus subject="storage usage" state={usage} />
  const { usedBytes, quotaBytes } = usage.data
  if (!Number.isFinite(usedBytes) || usedBytes < 0) return <p>Storage usage unavailable</p>
  const used = fmtBytes(usedBytes)
  if (quotaBytes === null || !Number.isFinite(quotaBytes) || quotaBytes < 0) {
    return <p>{used} used · Quota unavailable</p>
  }

  const full = usedBytes >= quotaBytes
  const valueText = `${used} used of ${fmtBytes(quotaBytes)}`
  return (
    <div className="space-y-2">
      <p className="font-mono tabular-nums">{valueText}</p>
      {quotaBytes > 0 && (
        <div
          role="meter"
          aria-label="Project registry storage"
          aria-valuemin={0}
          aria-valuemax={quotaBytes}
          aria-valuenow={Math.min(usedBytes, quotaBytes)}
          aria-valuetext={valueText}
          className="h-2 bg-muted"
        >
          <div
            className={cn("h-full", full ? "bg-destructive" : "bg-primary")}
            style={{ width: `${Math.min(usedBytes / quotaBytes, 1) * 100}%` }}
          />
        </div>
      )}
      <p className={full ? "text-destructive-text" : "text-muted-foreground"}>
        {usedBytes > quotaBytes
          ? `${fmtBytes(usedBytes - quotaBytes)} over quota. Pulls remain available.`
          : full ? "Quota reached" : `${fmtBytes(quotaBytes - usedBytes)} remaining`}
      </p>
    </div>
  )
}

function RegistryTags({ tags }: { tags: Result<readonly RegistryTag[]> }) {
  if (tags.status !== "ready") return <RequestStatus subject="tags" state={tags} />
  if (!tags.data.length) return <EmptyState icon={Tags} title="No tags in this repository" />
  return (
    <ul aria-label="Tags" className="divide-y">
      {tags.data.map((tag) => (
        <li key={tag.name} className="py-3 first:pt-0 last:pb-0">
          <h3 className="font-medium wrap-anywhere">{tag.name}</h3>
          <dl className="mt-2 grid grid-cols-2 gap-3 text-sm sm:grid-cols-[1fr_auto_auto] sm:gap-6">
            <div className="max-sm:col-span-2">
              <dt className="text-eyebrow">Digest</dt>
              <dd><code className="text-xs wrap-anywhere select-all">{tag.digest || "—"}</code></dd>
            </div>
            <div>
              <dt className="text-eyebrow">Size</dt>
              <dd>{fmtBytes(tag.sizeBytes)}</dd>
            </div>
            <div>
              <dt className="text-eyebrow">Pushed at</dt>
              <dd>{fmtDateTime(tag.pushedAt ?? undefined)}</dd>
            </div>
          </dl>
        </li>
      ))}
    </ul>
  )
}

function Repositories({ repositories, selection, onSelectRepository }: Omit<RegistryViewProps, "usage">) {
  const id = useId()
  if (repositories.status !== "ready") return <RequestStatus subject="repositories" state={repositories} />
  if (!repositories.data.length) {
    return <EmptyState icon={Package} title="No repositories yet" hint="Repositories appear here after the first image is pushed." />
  }
  return (
    <ul className="divide-y border bg-card">
      {repositories.data.map((name, index) => {
        const expanded = selection?.repository === name
        const panelId = `${id}-tags-${index}`
        return (
          <li key={name}>
            <Button
              type="button"
              variant="ghost"
              className="h-auto w-full justify-start py-3 text-left font-sans text-sm tracking-normal whitespace-normal normal-case"
              aria-expanded={expanded}
              aria-controls={panelId}
              onClick={() => onSelectRepository(expanded ? null : name)}
            >
              <ChevronRight className={expanded ? "rotate-90" : undefined} aria-hidden="true" />
              <span className="wrap-anywhere">{name}</span>
            </Button>
            <div id={panelId} hidden={!expanded} className="border-t bg-background p-4">
              {expanded && <RegistryTags tags={selection.tags} />}
            </div>
          </li>
        )
      })}
    </ul>
  )
}

export function RegistryView({ usage, ...repositories }: RegistryViewProps) {
  return (
    <div className="min-w-0">
      <PageHeader title="Container registry" />
      <section className="mb-6 space-y-3 border bg-card p-4 text-sm">
        <h2 className="font-semibold">Project storage</h2>
        <RegistryUsage usage={usage} />
      </section>
      <section>
        <h2 className="mb-3 font-semibold">Repositories</h2>
        <Repositories {...repositories} />
      </section>
    </div>
  )
}
