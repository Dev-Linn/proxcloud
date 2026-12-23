// Block volumes of tenant Kubernetes clusters: whether a provider can give them (its CSI gateway token and the portal's
// gateway listener), the buttons that make or repair the token, and turning them on for one existing cluster.
import { useState } from "react"
import { Link } from "react-router-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Label } from "@/components/ui/label"
import { apiFetch } from "@/lib/api"
import { useAdminGet } from "@/lib/hooks"
import { cn } from "@/lib/utils"
import { CopyBlock, LINK, errMsg } from "@/pages/setup/common"

export const BLOCK_VOLUMES_DOCS = "/docs/platform-admin/cloud/kubernetes-clusters#block-volumes"

type ProviderState = { id: string; name: string; tokenId: string; available: boolean; code: string; message: string }
// GET and POST /admin/service/{id}/block-volumes. A Proxmox provider answers for itself; a Kubernetes provider for the
// Proxmox providers its clusters' workers can be on. leftToken: in the POST's answer only.
export type BlockVolumesState = {
  available: boolean; code: string; message: string; url?: string; providers?: ProviderState[]; leftToken?: string
}

export const useBlockVolumes = (serviceId?: string) =>
  useAdminGet<BlockVolumesState>(`/admin/service/${serviceId}/block-volumes`, !!serviceId)

// The Proxmox providers behind a Kubernetes provider's state, each a link to the page that has the buttons.
export function BlockVolumeProviders({ state }: { state: BlockVolumesState }) {
  if (!state.providers?.length) return null
  return (
    <ul aria-label="Proxmox providers" className="grid gap-1">
      {state.providers.map((p) => (
        <li key={p.id} className="break-words">
          <Link to={`/system/cloud-providers/${p.id}`} className={LINK}>{p.name || p.id}</Link>
          {p.message && p.message !== state.message ? <>: {p.message}</> : null}
        </li>
      ))}
    </ul>
  )
}

const TURNED_OFF = ["gateway_off", "no_token"]

function StateLine({ state }: { state: BlockVolumesState }) {
  const [label, dot] = TURNED_OFF.includes(state.code) ? ["Off", "status-dot-muted"]
    : state.available && (!state.code || state.code === "shared_workers") ? ["On", "status-dot-ok"]
      : ["Needs attention", "status-dot-warn"]
  return (
    <p className="break-words" data-testid="block-volumes-state" data-code={state.code}>
      <span className="mr-2 inline-flex items-center gap-1.5">
        <span className={cn("status-dot", dot)} aria-hidden="true" />
        <span className="text-muted-foreground">{label}</span>
      </span>
      {state.message}
    </p>
  )
}

export function BlockVolumesCard({ id }: { id: string }) {
  const qc = useQueryClient()
  const q = useBlockVolumes(id)
  const [rotating, setRotating] = useState(false)
  const save = useMutation({
    mutationFn: (rotate: boolean) => apiFetch<BlockVolumesState>(`/admin/service/${id}/block-volumes`, { method: "POST", body: { rotate } }),
    onSuccess: (d) => {
      if (d?.available) toast.success("Block volumes are on")
      else toast.warning(d?.message ?? "The gateway token was not confirmed")
    },
    // The provider's row and every Kubernetes provider's state change with the token; after a refusal they may have too.
    onSettled: () => {
      setRotating(false)
      void qc.invalidateQueries({ queryKey: ["admin-get"] })
    },
  })
  const state = q.data
  const own = state?.providers?.find((p) => p.id === id) // a Proxmox provider: this page has the buttons
  const listener = !!state && !["gateway_off", "gateway_certificate"].includes(state.code) // without it a token is of no use
  const left = save.data?.leftToken
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">Block volumes of tenant Kubernetes clusters</CardTitle>
      </CardHeader>
      <CardContent className="grid gap-4 text-sm">
        {q.isLoading ? <p className="text-muted-foreground">Asking Proxmox…</p>
          : q.isError ? <p role="alert" className="text-destructive">{errMsg(q.error)}</p>
            : state ? <StateLine state={state} /> : null}
        {state && !own ? <BlockVolumeProviders state={state} /> : null}
        {own ? (
          <p className="text-muted-foreground">
            The portal calls Proxmox with one gateway token; no Proxmox credential enters a cluster. The token can open
            every disk on a store it uses. When a storage profile of your customers is on the platform's own boot store,
            that includes the platform's disks: give the profiles a store of their own.
          </p>
        ) : null}
        {own && listener ? (
          <div className="flex flex-wrap items-center gap-2">
            <Button size="sm" variant={state.code === "no_token" ? "default" : "outline"} disabled={save.isPending} onClick={() => save.mutate(false)}>
              {save.isPending ? "Working…" : state.code === "no_token" ? "Turn on block volumes" : "Check and repair"}
            </Button>
            {state.code !== "no_token" ? (
              <Button size="sm" variant="outline" disabled={save.isPending} onClick={() => setRotating(true)}>New token</Button>
            ) : null}
            {own.tokenId ? <span className="font-mono text-xs text-muted-foreground">{own.tokenId}</span> : null}
          </div>
        ) : null}
        {save.isError ? <p role="alert" className="break-words text-destructive">{errMsg(save.error)}</p> : null}
        {left ? (
          <div role="status" className="grid gap-2 border border-warning/40 bg-warning/5 p-3">
            <p>
              The portal did not make the replaced token <span className="font-mono">{left}</span>, so it is still in Proxmox.
              When nothing else uses it, remove it as root on a node:
            </p>
            <CopyBlock text={`pveum user token remove ${left.replace("!", " ")}`} label="command that removes the replaced token" />
          </div>
        ) : null}
        <Link to={BLOCK_VOLUMES_DOCS} className={LINK}>How block volumes work, and what turning them on changes</Link>
      </CardContent>
      <Dialog open={rotating} onOpenChange={setRotating}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Make a new gateway token?</DialogTitle>
            <DialogDescription>
              The portal makes a new token in Proxmox and uses it from then on. A replaced token that the portal made is
              deleted. Volumes in use stay attached, and nothing changes in the clusters: they never hold this token.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setRotating(false)}>Cancel</Button>
            <Button disabled={save.isPending} onClick={() => save.mutate(true)}>{save.isPending ? "Working…" : "Make a new token"}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </Card>
  )
}

// What a cluster's row says about its storage (GET …/k8s-clusters). blockVolumes: "gateway", "tenant" (the older
// controller inside the cluster), "shared" (inside the cluster for good: the provider runs shared workers) or "" (none).
export type ClusterStorage = { blockVolumes?: string; storageClasses?: string[]; rwx?: boolean }

export function ClusterStorageCell({ c }: { c: ClusterStorage }) {
  if (c.blockVolumes === undefined) return <>—</>
  const classes = (c.storageClasses ?? []).join(", ")
  return (
    <div className="whitespace-normal">
      {c.blockVolumes ? <>Block: <span className="font-mono text-xs">{classes || "—"}</span></> : "No block volumes"}
      {c.rwx ? <div className="text-xs text-muted-foreground">NAS share (ReadWriteMany)</div> : null}
      {c.blockVolumes === "tenant" ? (
        <Link to="/docs/platform-admin/cloud/kubernetes-clusters#the-older-controller-inside-the-cluster" className="block text-xs text-warning-text underline underline-offset-4">
          Older controller: move it to the gateway
        </Link>
      ) : null}
    </div>
  )
}

type EnableAnswer = {
  clusterId: string; dryRun: boolean; chartVersion: string
  storageClasses?: string[]; defaultClass: string; previousDefault: string; clusterChecked: boolean
}

// EnableBlockVolumesDialog reads what the change would do first (dryRun), then does it. The dry run asks with
// makeDefault, so that its answer names both classes; the change itself carries makeDefault only with the tick.
export function EnableBlockVolumesDialog({ serviceId, cluster, onClose, onChanged }: {
  serviceId: string; cluster: { id: string; name?: string }; onClose: () => void; onChanged: () => void
}) {
  const name = cluster.name || cluster.id
  const [skip, setSkip] = useState(false)
  const [makeDefault, setMakeDefault] = useState(false)
  const post = (params: Record<string, string>) => {
    const qs = new URLSearchParams({ ...params, ...(skip ? { skipClusterCheck: "true" } : {}) }).toString()
    return apiFetch<EnableAnswer>(`/admin/service/${serviceId}/k8s-clusters/${cluster.id}/block-volumes${qs ? `?${qs}` : ""}`, { method: "POST" })
  }
  const dry = useQuery({
    queryKey: ["block-volumes-dry-run", serviceId, cluster.id, skip],
    queryFn: () => post({ dryRun: "true", makeDefault: "true" }),
    retry: false, staleTime: 0, gcTime: 0,
  })
  const enable = useMutation({
    mutationFn: () => post(makeDefault ? { makeDefault: "true" } : {}),
    onSuccess: (d) => {
      toast.success(`Block volumes are being added to ${name}: StorageClass ${(d?.storageClasses ?? []).join(", ")}`)
      onChanged()
      onClose()
    },
  })
  const plan = dry.data
  const moved = !!plan?.previousDefault && plan.previousDefault !== plan.defaultClass
  const error = enable.error ?? (dry.isFetching ? null : dry.error)
  // The one refusal the operator can pass here: the portal could not read the cluster.
  const unread = skip || (!!error && errMsg(error).includes("skipClusterCheck=true"))
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>Enable block volumes on {name}</DialogTitle>
          <DialogDescription>
            Adds the proxmox-csi add-on, with one StorageClass per storage profile that can hold this cluster's volumes.
            A volume bills in the cluster's project like any other volume.
          </DialogDescription>
        </DialogHeader>
        <div className="grid gap-4 text-sm">
          {dry.isFetching ? <p className="text-muted-foreground">Reading the cluster…</p> : null}
          {plan ? (
            <>
              <p data-testid="block-volumes-plan">
                StorageClass <span className="font-mono">{(plan.storageClasses ?? []).join(", ")}</span>. Default:{" "}
                <span className="font-mono">{plan.defaultClass}</span>.
              </p>
              {moved ? (
                <div className="grid gap-3 border border-warning/40 bg-warning/5 p-3">
                  <p>
                    The cluster's default StorageClass is <span className="font-mono">{plan.previousDefault}</span>. With block
                    volumes the default becomes <span className="font-mono">{plan.defaultClass}</span>. Existing volumes stay as
                    they are, but a later claim that names no class lands on <span className="font-mono">{plan.defaultClass}</span>,
                    and one that asks for ReadWriteMany then stays Pending.
                  </p>
                  <Label className="flex items-start gap-2">
                    <Checkbox checked={makeDefault} onCheckedChange={(v) => setMakeDefault(v === true)} />
                    Make {plan.defaultClass} the default class
                  </Label>
                </div>
              ) : null}
              {!plan.clusterChecked ? <p className="text-muted-foreground">The cluster was not read: its own StorageClasses are not known.</p> : null}
            </>
          ) : null}
          {error ? <p role="alert" className="break-words text-destructive">{errMsg(error)}</p> : null}
          {unread ? (
            <Label className="flex items-start gap-2">
              <Checkbox checked={skip} onCheckedChange={(v) => { enable.reset(); setMakeDefault(false); setSkip(v === true) }} />
              Go on without the check
            </Label>
          ) : null}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button disabled={!plan || dry.isFetching || enable.isPending || (moved && !makeDefault)} onClick={() => enable.mutate()}>
            {enable.isPending ? "Working…" : "Enable block volumes"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
