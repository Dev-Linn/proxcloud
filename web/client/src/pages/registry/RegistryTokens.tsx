// Access tokens of the container registry. The secret of a token is in the answer to its create and nowhere else.
import { useId, useMemo, useState } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import type { ColumnDef } from "@tanstack/react-table"
import { toast } from "sonner"
import { Copy, KeyRound, Plus, Trash2, TriangleAlert } from "lucide-react"

import { DataTable, sortableHeader } from "@/components/data-table"
import { EmptyState } from "@/components/empty-state"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { apiFetch } from "@/lib/api"
import { fmtDate, timeAgo } from "@/lib/format"
import type { Registry, RegistryToken } from "@/lib/types"
import { copy, Snippet } from "@/pages/platform/SandboxApiKeys"
import { UseInCluster } from "./UseInCluster"

// The registry reads the token only. Docker wants a user name and asks for the password, so the token stays out of the
// shell's history.
export const loginCommand = (host: string) => `docker login ${host} --username token`

export function useRegistry(pid: string) {
  return useQuery({
    queryKey: ["registry", pid, "info"],
    queryFn: () => apiFetch<Registry>(`/project/${pid}/registry`),
    enabled: !!pid,
  })
}

export function LoadError({ subject, error, retry }: { subject: string; error: Error; retry: () => void }) {
  return (
    <Alert variant="destructive">
      <TriangleAlert aria-hidden="true" />
      <AlertDescription>
        <p>Could not load {subject}: {error.message}</p>
        <Button type="button" size="sm" variant="outline" onClick={retry}>Retry {subject}</Button>
      </AlertDescription>
    </Alert>
  )
}

const LIFETIMES = [["never", "Does not expire"], ["30", "30 days"], ["90", "90 days"], ["365", "1 year"]] as const
// Two clusters can have one name, and so their tokens.
const label = (t: RegistryToken) => (t.name || t.hint) + (t.refId ? ` (${t.refId})` : "")
const expired = (t: RegistryToken) => !!t.expiresAt && Date.parse(t.expiresAt) <= Date.now()

function CreateDialog({ pid, onClose }: { pid: string; onClose: () => void }) {
  const qc = useQueryClient()
  const registry = useRegistry(pid)
  const host = registry.data?.host
  const id = useId()
  const [name, setName] = useState("")
  const [access, setAccess] = useState("pull")
  const [days, setDays] = useState("never")
  const create = useMutation({
    mutationFn: () => apiFetch<{ token: string }>(`/project/${pid}/registry/tokens`, {
      method: "POST",
      body: {
        name: name.trim(),
        push: access === "push",
        ...(days === "never" ? {} : { expiresAt: new Date(Date.now() + Number(days) * 86_400_000).toISOString() }),
      },
    }),
    gcTime: 0, // the answer holds the secret: dropped from the cache as soon as this dialog is gone
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["registry", pid, "tokens"] }),
    onError: (e: Error) => toast.error(e.message),
  })
  const secret = create.data?.token
  return (
    // Stays open while the request runs: closed then, the token would be made and never shown.
    <Dialog open onOpenChange={(o) => !o && !create.isPending && onClose()}>
      {/* Nor does a click beside it take the token away. */}
      <DialogContent onInteractOutside={(e) => { if (secret) e.preventDefault() }}>
        <DialogHeader>
          <DialogTitle>{secret ? "Access token created" : "New access token"}</DialogTitle>
          <DialogDescription>
            {secret ? "Copy it now. You won't see this token again." : "Name it after what will use it, so you can revoke the right one later."}
          </DialogDescription>
        </DialogHeader>
        {secret ? (
          <div className="grid min-w-0 grid-cols-1 gap-4">
            <div className="grid gap-2">
              <Label htmlFor={`${id}-token`}>Access token</Label>
              <div className="flex items-center gap-2">
                <Input id={`${id}-token`} readOnly value={secret} className="font-mono text-xs" onFocus={(e) => e.currentTarget.select()} />
                <Button variant="outline" size="icon-sm" onClick={() => void copy("Access token", secret)} aria-label="Copy access token">
                  <Copy className="size-4" aria-hidden="true" />
                </Button>
              </div>
            </div>
            {!host && registry.error && <LoadError subject="login command" error={registry.error} retry={() => void registry.refetch()} />}
            {host && (
              <div className="grid grid-cols-1 gap-2">
                <p className="text-sm">Log in with Docker, and paste the token as the password:</p>
                <Snippet label="login command" text={loginCommand(host)} />
              </div>
            )}
          </div>
        ) : (
          <form id={`${id}-form`} className="grid gap-4" onSubmit={(e) => { e.preventDefault(); create.mutate() }}>
            <div className="grid gap-2">
              <Label htmlFor={`${id}-name`}>Name</Label>
              <Input id={`${id}-name`} value={name} maxLength={100} onChange={(e) => setName(e.target.value)} placeholder="ci-runner" />
            </div>
            <div className="grid gap-2">
              <Label htmlFor={`${id}-access`}>Access</Label>
              <Select value={access} onValueChange={setAccess}>
                <SelectTrigger id={`${id}-access`} className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="pull">Pull only</SelectItem>
                  <SelectItem value="push">Pull and push</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="grid gap-2">
              <Label htmlFor={`${id}-expiry`}>Expires after</Label>
              <Select value={days} onValueChange={setDays}>
                <SelectTrigger id={`${id}-expiry`} className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>
                  {LIFETIMES.map(([value, label]) => <SelectItem key={value} value={value}>{label}</SelectItem>)}
                </SelectContent>
              </Select>
            </div>
          </form>
        )}
        <DialogFooter>
          {secret ? (
            <Button onClick={onClose}>Done</Button>
          ) : (
            <>
              <Button variant="outline" disabled={create.isPending} onClick={onClose}>Cancel</Button>
              <Button type="submit" form={`${id}-form`} disabled={!name.trim() || create.isPending}>
                {create.isPending ? "Creating…" : "Create token"}
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function RegistryTokens({ pid }: { pid: string }) {
  const qc = useQueryClient()
  const tokens = useQuery({
    queryKey: ["registry", pid, "tokens"],
    queryFn: () => apiFetch<RegistryToken[]>(`/project/${pid}/registry/tokens`),
    enabled: !!pid,
  })
  const [creating, setCreating] = useState(false)
  const [toRevoke, setToRevoke] = useState<RegistryToken | null>(null)
  const revoke = useMutation({
    mutationFn: (t: RegistryToken) => apiFetch(`/project/${pid}/registry/tokens/${t.id}`, { method: "DELETE" }),
    onSuccess: () => {
      toast.success("Access token revoked")
      setToRevoke(null)
      void qc.invalidateQueries({ queryKey: ["registry", pid, "tokens"] })
    },
    onError: (e: Error) => toast.error(e.message),
  })

  const columns = useMemo<ColumnDef<RegistryToken, any>[]>(
    () => [
      { id: "name", accessorFn: (t) => t.name, header: sortableHeader("Name"), cell: ({ getValue, row: { original: t } }) => (
        <>
          <span className="font-medium wrap-anywhere">{getValue() || "—"}</span>
          {t.refId && <span className="block font-mono text-xs text-muted-foreground wrap-anywhere">{t.refId}</span>}
        </>
      ) },
      { id: "hint", accessorFn: (t) => t.hint, header: "Token", cell: ({ getValue }) => <span className="font-mono text-xs wrap-anywhere">{getValue()}</span> },
      { id: "access", accessorFn: (t) => (t.push ? "Pull and push" : "Pull only"), header: sortableHeader("Access") },
      { id: "created", accessorFn: (t) => t.createdAt, header: sortableHeader("Created"), cell: ({ getValue }) => <span className="text-muted-foreground">{timeAgo(getValue())}</span> },
      {
        id: "expires", accessorFn: (t) => t.expiresAt ?? "", header: sortableHeader("Expires"),
        cell: ({ row: { original: t } }) => (
          <span className={expired(t) ? "text-destructive-text" : "text-muted-foreground"}>
            {expired(t) ? "Expired" : t.expiresAt ? fmtDate(t.expiresAt) : "Never"}
          </span>
        ),
      },
      { id: "lastUsed", accessorFn: (t) => t.lastUsedAt ?? "", header: sortableHeader("Last used"), cell: ({ getValue }) => <span className="text-muted-foreground">{getValue() ? timeAgo(getValue()) : "Never"}</span> },
      {
        id: "actions", header: () => null, enableSorting: false, meta: { width: "w-28" },
        cell: ({ row }) => (
          <div className="flex justify-end">
            <Button variant="ghost" size="sm" onClick={() => setToRevoke(row.original)} aria-label={`Revoke access token ${label(row.original)}`}>
              <Trash2 aria-hidden="true" /> Revoke
            </Button>
          </div>
        ),
      },
    ],
    [],
  )

  return (
    <div className="grid min-w-0 grid-cols-1 gap-4">
      <div className="flex items-center justify-between gap-4 max-sm:flex-wrap">
        <p className="text-sm text-muted-foreground">
          For docker login, CI and clusters. A token reaches the images of this project only and acts as the member who
          made it: it stops working when that member leaves the project. One made with Use in cluster stops when its
          cluster is deleted.
        </p>
        <div className="flex gap-2 max-sm:flex-wrap">
          <UseInCluster pid={pid} />
          <Button onClick={() => setCreating(true)}><Plus aria-hidden="true" /> New access token</Button>
        </div>
      </div>
      {/* The rows that were read stay when a refresh fails. "None" is said only of a list that was read just now. */}
      {tokens.error && <LoadError subject="access tokens" error={tokens.error} retry={() => void tokens.refetch()} />}
      {tokens.data?.length || tokens.isPending || (tokens.isFetching && !tokens.error) ? (
        <DataTable columns={columns} data={tokens.data} isLoading={!tokens.data?.length} />
      ) : !tokens.error && (
        <EmptyState icon={KeyRound} title="No access tokens" hint="To push your first image, create one with the access Pull and push." />
      )}

      {creating && <CreateDialog pid={pid} onClose={() => setCreating(false)} />}

      <Dialog open={!!toRevoke} onOpenChange={(o) => !o && !revoke.isPending && setToRevoke(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Revoke access token?</DialogTitle>
            <DialogDescription>
              {toRevoke ? `"${label(toRevoke)}" gets no new login from now on. A login it already has ends within 5 minutes, and a transfer that has begun is finished.` : ""}
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" disabled={revoke.isPending} onClick={() => setToRevoke(null)}>Cancel</Button>
            <Button variant="destructive" disabled={revoke.isPending} onClick={() => toRevoke && revoke.mutate(toRevoke)}>
              {revoke.isPending ? "Revoking…" : "Revoke"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
