// Container registry: the project's private images, what they take of its quota, and the tokens that push and pull them.
import { useId, useState } from "react"
import { useIsFetching, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { ChevronRight, Package, RefreshCw, Tags, Trash2, TriangleAlert } from "lucide-react"

import { EmptyState } from "@/components/empty-state"
import { PageHeader } from "@/components/layout/PageHeader"
import { LoadMore } from "@/components/load-more"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { Spinner } from "@/components/ui/spinner"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { ApiError, apiFetch } from "@/lib/api"
import { fmtBytes, fmtDateTime, timeAgo } from "@/lib/format"
import { useCursorList, useProjectId } from "@/lib/hooks"
import type { Registry, RegistryTag, RegistryTagDeleted } from "@/lib/types"
import { cn } from "@/lib/utils"
import { Snippet } from "@/pages/platform/SandboxApiKeys"
import { LoadError, RegistryTokens } from "./RegistryTokens"
import { loginCommand, useRegistry } from "./useRegistry"

function Loading({ subject }: { subject: string }) {
  return (
    <p role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
      <Spinner aria-hidden="true" /> Loading {subject}…
    </p>
  )
}

function Usage({ registry }: { registry: Registry }) {
  const { usedBytes, measuredAt } = registry
  const quotaBytes = registry.quotaGiB * 1024 ** 3
  const full = usedBytes >= quotaBytes
  const valueText = `${fmtBytes(usedBytes)} used of ${fmtBytes(quotaBytes)}`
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
        {full
          ? "Quota reached: a push is refused until there is space. Delete images; the space of broken uploads comes back by itself within about an hour. The quota does not stop pulls."
          : `${fmtBytes(quotaBytes - usedBytes)} remaining`}
        {measuredAt ? ` · counted ${timeAgo(measuredAt)}` : ""}
      </p>
    </div>
  )
}

// The portal writes these itself and refuses to delete them here: what builds push, and the tags that keep an image
// for a function's rollback.
const keptByPlatform = (repository: string, tag: string) => repository.startsWith("functions/") || tag.startsWith("proxcloud-")

function TagList({ pid, repository, onDelete }: { pid: string; repository: string; onDelete: (tag: RegistryTag) => void }) {
  const tags = useQuery({
    queryKey: ["registry", pid, "tags", repository],
    queryFn: () => apiFetch<RegistryTag[]>(`/project/${pid}/registry/tags?repository=${encodeURIComponent(repository)}`),
  })
  if (tags.error) return <LoadError subject="tags" error={tags.error} retry={() => void tags.refetch()} />
  if (!tags.data) return <Loading subject="tags" />
  if (!tags.data.length) return <EmptyState icon={Tags} title="No tags in this repository" />
  return (
    <ul aria-label="Tags" className="divide-y">
      {tags.data.map((tag) => {
        const kept = keptByPlatform(repository, tag.name)
        const functions = tag.usedBy?.length ? `for function ${tag.usedBy.join(", ")}` : ""
        return (
          <li key={tag.name} className="py-3 first:pt-0 last:pb-0">
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0">
                <h3 className="font-medium wrap-anywhere">{tag.name}</h3>
                {(kept || functions) && (
                  <p className="text-xs text-muted-foreground">{kept ? `Kept by the platform ${functions}` : `Needed ${functions}`}</p>
                )}
              </div>
              {!kept && (
                <Button variant="ghost" size="sm" onClick={() => onDelete(tag)} aria-label={`Delete tag ${tag.name}`}>
                  <Trash2 aria-hidden="true" /> Delete
                </Button>
              )}
            </div>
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
                <dt className="text-eyebrow">Created</dt>
                <dd>{fmtDateTime(tag.createdAt ?? undefined)}</dd>
              </div>
            </dl>
          </li>
        )
      })}
    </ul>
  )
}

// The tag is gone in every case; what became of the image differs.
function deletedToast({ imageDeleted, cleanupPending }: RegistryTagDeleted) {
  if (cleanupPending) {
    toast.warning(imageDeleted ? "Tag and image deleted, one inside it is not yet" : "Tag deleted, its image is not yet", {
      description: `The registry failed on the way. The portal goes on by itself every few minutes. Until then the image${
        imageDeleted ? " that was inside" : ""} can still be pulled by its digest and takes space.`,
      duration: 30_000,
    })
  } else if (imageDeleted) {
    toast.success("Tag and image deleted")
  } else {
    toast.success("Tag deleted", { description: "The image stays: another tag, another image or a function needs it." })
  }
}

function DeleteTagDialog({ pid, repository, tag, onClose }: { pid: string; repository: string; tag: RegistryTag; onClose: () => void }) {
  const qc = useQueryClient()
  const remove = useMutation({
    mutationFn: () =>
      apiFetch<RegistryTagDeleted>(`/project/${pid}/registry/tags?repository=${encodeURIComponent(repository)}&tag=${encodeURIComponent(tag.name)}`, { method: "DELETE" }),
    onSuccess: (result) => {
      deletedToast(result)
      void qc.invalidateQueries({ queryKey: ["registry", pid] })
      onClose()
    },
  })
  return (
    // Stays open while the request runs: its success would close the dialog of the next tag.
    <Dialog open onOpenChange={(o) => !o && !remove.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete tag?</DialogTitle>
          <DialogDescription className="wrap-anywhere">
            {`"${repository}:${tag.name}" is deleted. When no other tag or image needs the image, it is deleted too and cannot be pulled again.`}
          </DialogDescription>
        </DialogHeader>
        <ul className="list-disc space-y-1 pl-5 text-sm text-muted-foreground">
          <li>The portal does not know which clusters or servers use the image. Check them first.</li>
          <li>Only space that no other tag or image uses comes back, within about an hour. Shared layers stay.</li>
          <li>
            The images inside a multi-platform image are deleted with it, also for pulls by digest, unless they have a tag of
            their own or belong to another image.
          </li>
          <li>A push to this repository at the same moment may have to be repeated.</li>
        </ul>
        {remove.error && (
          <Alert variant="destructive">
            <TriangleAlert aria-hidden="true" />
            <AlertDescription>{remove.error.message}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button variant="outline" disabled={remove.isPending} onClick={onClose}>Cancel</Button>
          <Button variant="destructive" disabled={remove.isPending} onClick={() => remove.mutate()}>
            {remove.isPending ? "Deleting…" : "Delete tag"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function Repositories({ pid }: { pid: string }) {
  const id = useId()
  const list = useCursorList<string>(["registry", pid, "repositories"], `/project/${pid}/registry/repositories`)
  const [selected, setSelected] = useState<string | null>(null)
  const [toDelete, setToDelete] = useState<{ repository: string; tag: RegistryTag } | null>(null)
  // Rows that are there stay when the next page or a refresh fails.
  const retry = () => void (list.isFetchNextPageError ? list.fetchNextPage() : list.refetch())
  const error = list.error && <LoadError subject="repositories" error={list.error} retry={retry} />
  if (list.isPending) return <Loading subject="repositories" />
  if (!list.rows.length) {
    return error || <EmptyState icon={Package} title="No repositories yet" hint="A repository appears here after its first image is pushed." />
  }
  return (
    <div className="space-y-3">
      {error}
      <ul aria-label="Repositories" className="divide-y border bg-card">
        {list.rows.map((name, index) => {
          const expanded = selected === name
          const panelId = `${id}-tags-${index}`
          return (
            <li key={name}>
              <Button
                type="button"
                variant="ghost"
                className="h-auto w-full justify-start py-3 text-left font-sans text-sm tracking-normal whitespace-normal normal-case"
                aria-expanded={expanded}
                aria-controls={panelId}
                onClick={() => setSelected(expanded ? null : name)}
              >
                <ChevronRight className={expanded ? "rotate-90" : undefined} aria-hidden="true" />
                <span className="wrap-anywhere">{name}</span>
              </Button>
              <div id={panelId} hidden={!expanded} className="border-t bg-background p-4">
                {expanded && <TagList pid={pid} repository={name} onDelete={(tag) => setToDelete({ repository: name, tag })} />}
              </div>
            </li>
          )
        })}
      </ul>
      <LoadMore
        hasNextPage={list.hasNextPage}
        isFetching={list.isFetchingNextPage}
        onClick={() => void list.fetchNextPage()}
        count={list.rows.length}
        noun="repo"
      />
      {toDelete && <DeleteTagDialog pid={pid} {...toDelete} onClose={() => setToDelete(null)} />}
    </div>
  )
}

export default function RegistryPage() {
  const pid = useProjectId()
  const qc = useQueryClient()
  const registry = useRegistry(pid)
  const fetching = useIsFetching({ queryKey: ["registry", pid] }) > 0
  // A new project is attached by the call the shell makes on entry, which may take minutes: until it is done a 404 says
  // nothing about the operator.
  const attaching = useIsFetching({ queryKey: ["project-init", pid] }) > 0
  const refresh = () => void qc.invalidateQueries({ queryKey: ["registry", pid] })
  const info = registry.data
  // The menu is the site's: it has the entry also for a project that is not attached to the registry. Not once the page
  // was there: a new token may be on it.
  if (!info && registry.error instanceof ApiError && registry.error.status === 404) {
    if (attaching) return <Loading subject="container registry" />
    return (
      <EmptyState
        title="Container registry is not available in this project"
        hint="It is not set up for this project. If it should be, ask your operator."
        action={<Button variant="outline" onClick={refresh}>Check again</Button>}
      />
    )
  }
  return (
    <div className="min-w-0">
      <PageHeader
        title="Container registry"
        eyebrow="Platform"
        description="Private container images of this project."
        actions={
          <Button variant="outline" size="sm" onClick={refresh} disabled={fetching} aria-label="Refresh registry">
            <RefreshCw className={fetching ? "size-4 animate-spin" : "size-4"} />
          </Button>
        }
      />
      {info?.state === "UNAVAILABLE" && (
        <Alert variant="destructive" className="mb-6">
          <TriangleAlert aria-hidden="true" />
          <AlertDescription>
            The registry does not answer at the moment. Pushes and pulls fail until it is back; containers that run go on.
          </AlertDescription>
        </Alert>
      )}
      <section className="mb-6 space-y-3 border bg-card p-4 text-sm">
        <h2 className="font-semibold">Project storage</h2>
        {info ? <Usage registry={info} />
          : registry.error ? <LoadError subject="storage usage" error={registry.error} retry={() => void registry.refetch()} />
          : <Loading subject="storage usage" />}
      </section>
      {/* Keyed by project: an open dialog, with a new token in it, must not stay for the next one. */}
      <Tabs key={pid} defaultValue="images">
        <TabsList>
          <TabsTrigger value="images">Images</TabsTrigger>
          <TabsTrigger value="tokens">Access tokens</TabsTrigger>
        </TabsList>
        <TabsContent value="images" className="grid min-w-0 grid-cols-1 gap-4">
          <h2 className="sr-only">Repositories</h2>
          <Repositories pid={pid} />
          {info && (
            <details className="min-w-0 border p-4">
              <summary className="cursor-pointer text-sm font-medium">Push an image</summary>
              <div className="mt-3 grid grid-cols-1 gap-3">
                <p className="text-sm text-muted-foreground">
                  Create an access token that may push. The login asks for a password: paste the token.
                </p>
                {/* Apart from the push: pasted together, the login would read the next command as the password. */}
                <Snippet label="login command" text={loginCommand(info.host)} />
                <Snippet
                  label="push commands"
                  text={`docker tag my-app:1.0 ${info.host}/${info.prefix}/my-app:1.0\ndocker push ${info.host}/${info.prefix}/my-app:1.0`}
                />
              </div>
            </details>
          )}
          <p className="text-xs text-muted-foreground">
            An image without a tag and pushed more than 7 days ago is deleted. The registry has no copy outside its host:
            do not keep the only copy of an image here.
          </p>
        </TabsContent>
        <TabsContent value="tokens" className="min-w-0">
          <RegistryTokens pid={pid} />
        </TabsContent>
      </Tabs>
    </div>
  )
}
