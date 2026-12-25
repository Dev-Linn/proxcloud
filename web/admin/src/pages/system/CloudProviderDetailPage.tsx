import { useEffect, useRef, useState } from "react"
import { Link, useNavigate, useParams } from "react-router-dom"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Trash2 } from "lucide-react"
import { toast } from "sonner"
import { PageHeader } from "@/components/layout/PageHeader"
import { StatusBadge } from "@/components/status-badge"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { ApiError, apiFetch } from "@/lib/api"
import { timeAgo } from "@/lib/format"
import { useAdminGet } from "@/lib/hooks"
import { SNAT_SOURCES_HELP, type CloudProvider } from "./CloudProvidersPage"
import { parseSNATSources } from "./parseSNATSources"
import { ProviderProjectsTab } from "./ProviderProjectsTab"
import { BlockVolumesCard, ClusterStorageCell, EnableBlockVolumesDialog, type ClusterStorage } from "./BlockVolumes"
import { KamajiProviderForm } from "./kamajiProvider"
import {
  kamajiConfigBlocks,
  kamajiFormFromService,
  kamajiFormValid,
  type KamajiFormState,
} from "./kamajiForm"
import { ProxmoxProviderForm } from "./proxmoxProvider"
import {
  proxmoxNetworkConfig,
  proxmoxFormFromService,
  proxmoxFormToBody,
  proxmoxFormValid,
  type ProxmoxFormState,
} from "./proxmoxForm"
import { DbaasProviderForm } from "./dbaasProvider"
import {
  dbaasConfigBlocks,
  dbaasFormFromService,
  dbaasFormValid,
  type DbaasFormState,
} from "./dbaasForm"
import { SandboxProviderForm, SandboxReleaseGates } from "./sandboxProvider"
import {
  sandboxConfigBlocks,
  sandboxSecret,
  sandboxFormFromService,
  sandboxFormValid,
  type SandboxFormState,
} from "./sandboxForm"

// ── helpers ─────────────────────────────────────────────────────────────────
type Obj = Record<string, any>
const asObj = (v: unknown): Obj => (v && typeof v === "object" && !Array.isArray(v) ? (v as Obj) : {})
const str = (v: unknown) => (typeof v === "string" ? v : "")
const errMsg = (e: unknown) => (e instanceof Error ? e.message : String(e))

// The console types the PVE console endpoint serves (VNC ticket + serial terminal).
// Proxmox providers: the keys the PVE create paths enforce (externalservice.PVEQuotaKeys), seeded onto
// each new project; "gpu" edits quota.gpu["*"] (any model). The two security group limits
// (externalservice.SecurityGroupQuotaKeys) are never unlimited: blank means 10 groups and 100 rules.
const PVE_QUOTA_KEYS = [
  "servers",
  "vcpus",
  "ramMb",
  "diskGb",
  "networks",
  "floatingIps",
  "gpu",
  "securityGroups",
  "securityGroupRules",
]

// useEsSave — the shared PUT/DELETE mutation for every provider tab. On success it invalidates the
// provider doc (so all tabs re-read the merged config) plus any per-tab live query for this provider.
function useEsSave(id: string, onDone?: () => void) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (v: { path: string; body?: unknown; method?: string }) =>
      apiFetch<CloudProvider | undefined>(v.path, { method: v.method ?? "PUT", body: v.body }),
    onSuccess: (saved) => {
      // The answer is the stored provider: show it now, not after the next read, which adds what only a read has.
      if (saved?.id === id) {
        qc.setQueryData<CloudProvider>(["admin-get", `/admin/service/${id}`], (old) => ({ ...old, ...saved }))
      }
      qc.invalidateQueries({ queryKey: ["admin-get", `/admin/service/${id}`] })
      qc.invalidateQueries({ queryKey: ["es-live", id] })
      toast.success("Saved")
      onDone?.()
    },
    onError: (e) => toast.error(errMsg(e)),
  })
}

function Note({ children }: { children: React.ReactNode }) {
  return <div className="border bg-muted/40 p-4 text-sm text-muted-foreground">{children}</div>
}
function Row({ label, value }: { label: string; value?: string }) {
  return (
    <div className="flex items-center justify-between gap-4 border-b py-2 text-sm last:border-b-0">
      <span className="text-muted-foreground">{label}</span>
      <span className="font-mono text-xs">{value || "—"}</span>
    </div>
  )
}

type TabProps = { id: string; provider: CloudProvider }

// TrueNASSNATSources edits config.snatSources: an empty list turns the setting off, and the next sync takes the
// addresses off the exports.
function TrueNASSNATSources({ id, provider }: TabProps) {
  const stored = asObj(provider.config).snatSources
  const [value, setValue] = useState(Array.isArray(stored) ? stored.join(", ") : "")
  const save = useEsSave(id)
  return (
    <div className="mt-4 grid gap-2 border-t pt-4">
      <Label htmlFor="tn-snat-sources">NAT source addresses, comma separated (weakens isolation)</Label>
      <Input id="tn-snat-sources" value={value} onChange={(e) => setValue(e.target.value)} placeholder="none" />
      <p className="text-sm text-muted-foreground">{SNAT_SOURCES_HELP}</p>
      <div className="flex justify-end">
        <Button
          disabled={save.isPending}
          onClick={() => save.mutate({ path: `/admin/service/${id}`, body: { config: { snatSources: parseSNATSources(value) } } })}
        >
          {save.isPending ? "Saving…" : "Save"}
        </Button>
      </div>
    </div>
  )
}

// ── 1. Connection (per-provider connection form) ─────────────────────────────
// KamajiConnectionTab edits a Managed Kubernetes provider in place. PUT /admin/service/{id}
// replaces top-level config keys wholesale and leaves the stored secret alone when the body omits
// one — so `argocd` and `cluster` are always sent complete, and `secret` only when the operator
// pastes a new kubeconfig.
function KamajiConnectionTab({ id, provider }: TabProps) {
  const [form, setForm] = useState<KamajiFormState>(() => kamajiFormFromService(provider))
  const save = useEsSave(id)
  const submit = () => {
    const blocks = kamajiConfigBlocks(form)
    save.mutate({
      path: `/admin/service/${id}`,
      body: {
        name: form.name.trim(),
        config: blocks,
        ...(form.kubeconfig.trim() ? { secret: { kubeconfig: form.kubeconfig.trim() } } : {}),
      },
    })
  }
  return (
    <div className="grid grid-cols-1 gap-6">
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">Managed Kubernetes (Kamaji) connection</CardTitle>
      </CardHeader>
      <CardContent className="grid gap-4">
        <KamajiProviderForm form={form} setForm={setForm} mode="edit" />
        <Note>
          Changing the chart version here only affects clusters created from now on — an existing
          cluster keeps the version it was pinned to until it is explicitly moved. Removing a
          Kubernetes version stops it being offered; clusters already on it keep running.
        </Note>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <ManagementClusterTest id={id} path="k8s-clusters" noun="cluster" />
          <Button onClick={submit} disabled={!kamajiFormValid(form, false) || save.isPending}>
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        </div>
      </CardContent>
    </Card>
    <BlockVolumesCard id={id} />
    <KamajiClustersCard id={id} />
    </div>
  )
}

// DbaasConnectionTab edits a Managed Database provider in place — same wholesale-config,
// blank-kubeconfig-keeps semantics as the kamaji tab above.
function DbaasConnectionTab({ id, provider }: TabProps) {
  const [form, setForm] = useState<DbaasFormState>(() => dbaasFormFromService(provider))
  const save = useEsSave(id)
  const submit = () => {
    save.mutate({
      path: `/admin/service/${id}`,
      body: {
        name: form.name.trim(),
        config: dbaasConfigBlocks(form),
        ...(form.kubeconfig.trim() ? { secret: { kubeconfig: form.kubeconfig.trim() } } : {}),
      },
    })
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">Managed Databases (DBaaS) connection</CardTitle>
      </CardHeader>
      <CardContent className="grid gap-4">
        <DbaasProviderForm form={form} setForm={setForm} mode="edit" />
        <Note>
          Changing the chart version here only affects databases created from now on — an existing
          database keeps the version it was pinned to. Removing an engine or version stops it being
          offered; databases already on it keep running.
        </Note>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <ManagementClusterTest id={id} path="db-clusters" noun="database" />
          <Button onClick={submit} disabled={!dbaasFormValid(form, false) || save.isPending}>
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        </div>
      </CardContent>
    </Card>
  )
}

// SandboxConnectionTab edits a sandbox provider in place and runs its release check. A save that leaves it live is
// refused while a gate does not hold (the API answers 409 with the gates' reasons).
function SandboxConnectionTab({ id, provider }: TabProps) {
  const [form, setForm] = useState<SandboxFormState>(() => sandboxFormFromService(provider))
  const save = useEsSave(id)
  const submit = () => {
    save.mutate({
      path: `/admin/service/${id}`,
      body: {
        name: form.name.trim(),
        status: form.status,
        config: sandboxConfigBlocks(form),
        ...(Object.keys(sandboxSecret(form)).length ? { secret: sandboxSecret(form) } : {}),
      },
    })
  }
  return (
    <div className="grid gap-6">
      <Card>
        <CardHeader>
          <CardTitle className="text-eyebrow">Release gates</CardTitle>
        </CardHeader>
        <CardContent>
          <SandboxReleaseGates id={id} />
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle className="text-eyebrow">Sandbox cluster connection</CardTitle>
        </CardHeader>
        <CardContent className="grid gap-4">
          <SandboxProviderForm form={form} setForm={setForm} mode="edit" />
          <div className="flex justify-end">
            <Button onClick={submit} disabled={!sandboxFormValid(form, false) || save.isPending}>
              {save.isPending ? "Saving…" : "Save"}
            </Button>
          </div>
        </CardContent>
      </Card>
    </div>
  )
}

// ProxmoxConfigCard — the provider's resource-shaping config blocks (network zones,
// storage profiles, template catalog, GPU mappings) as validated raw-JSON editors.
// A dedicated form per block is an upgrade path; the JSON editor is complete and
// honest today (the doc shapes are documented in externalservice/proxmox.go).
function ProxmoxConfigCard({ id, provider }: TabProps) {
  const cfg = asObj(provider.config)
  const blocks: { key: string; label: string; hint: string }[] = [
    { key: "network", label: "Network", hint: '{"defaultZone":"overlay","zones":{"overlay":{"kind":"evpn","peers":["10.0.0.1"],"exitNodes":["pve1"]}},"cidrPool":"10.100.0.0/16","isolation":"shared","publicNetworks":[{"id":"vmbr1","name":"Internet","cidr":"203.0.113.0/24","gateway":"203.0.113.1","ranges":["203.0.113.10-203.0.113.200"]}]}' },
    { key: "storageProfiles", label: "Storage profiles", hint: '{"std":{"label":"Local NVMe (ZFS)","storages":{"*":"local-zfs"},"snapshots":true,"thin":true,"replication":true},"capacity":{"label":"Capacity HDD (NFS)","storages":{"*":"nas-capacity"},"shared":true,"liveMigrate":true}}' },
    { key: "templates", label: "OS templates (optional: tagged templates are discovered; vmid + node pins one, the rest overlays)", hint: '{"ubuntu-24.04":{"name":"Ubuntu 24.04","minDiskGb":10}}' },
    { key: "gpus", label: "GPU mappings", hint: '{"<pci-mapping-id>":{"alias":"nvidia-4090"}}' },
    { key: "metadata", label: "Server seeds (user-data delivery)", hint: '{"url":"https://api.example.com","isoStorage":"nas-templates","forceIso":false,"vendorData":"#cloud-config\\n..."}' },
  ]
  const [drafts, setDrafts] = useState<Record<string, string>>(() => {
    const out: Record<string, string> = {}
    for (const b of blocks) out[b.key] = JSON.stringify(cfg[b.key] ?? {}, null, 2)
    return out
  })
  const save = useEsSave(id)
  const submit = (key: string) => {
    let parsed: unknown
    try {
      parsed = JSON.parse(drafts[key] || "{}")
    } catch {
      toast.error("Not valid JSON")
      return
    }
    save.mutate({ path: `/admin/service/${id}`, body: { config: { [key]: parsed } } })
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">Proxmox resources</CardTitle>
      </CardHeader>
      <CardContent className="grid grid-cols-1 gap-6">
        {blocks.map((b) => (
          <div key={b.key} className="grid grid-cols-1 gap-2">
            <Label htmlFor={`pve-config-${b.key}`} className="font-medium">{b.label} <span className="font-mono text-xs text-muted-foreground">config.{b.key}</span></Label>
            <Textarea
              id={`pve-config-${b.key}`}
              className="min-h-28 font-mono text-xs"
              value={drafts[b.key]}
              onChange={(e) => setDrafts({ ...drafts, [b.key]: e.target.value })}
            />
            {b.key === "storageProfiles" ? <CapacityProfileNotes cfg={cfg} /> : null}
            <div className="flex items-center justify-between">
              <p className="truncate pr-4 font-mono text-[10px] text-muted-foreground" title={b.hint}>{b.hint}</p>
              <Button size="sm" variant="outline" className="h-auto min-h-8 max-w-full whitespace-normal py-1.5 text-left" onClick={() => submit(b.key)} disabled={save.isPending}>Save {b.label.toLowerCase()}</Button>
            </div>
          </div>
        ))}
      </CardContent>
    </Card>
  )
}

// CapacityProfileNotes flags the saved storage profiles whose storages are capacity class (the
// lowest class of a profile's storages wins, the Storage tab override over the detected class):
// the API refuses boot disks, databases and snapshots on them (plan S18).
function CapacityProfileNotes({ cfg }: { cfg: Record<string, any> }) {
  const detected = asObj(asObj(cfg.capabilities).storages) as Record<string, { class?: string }>
  const overrides = asObj(cfg.storageClasses) as Record<string, { class?: string }>
  const classOf = (s: string) => overrides[s]?.class || detected[s]?.class
  const capacity = Object.entries(asObj(cfg.storageProfiles) as Record<string, { label?: string; storages?: Record<string, string> }>)
    .filter(([, p]) => Object.values(p.storages ?? {}).some((s) => classOf(s) === "capacity"))
    .map(([slug, p]) => (p.label ? `${p.label} (${slug})` : slug))
  if (capacity.length === 0) return null
  return (
    <p className="text-xs text-warning-text">
      HDD — not for databases: {capacity.join(", ")}. Capacity-class profiles never take boot disks, managed databases
      or snapshots; tenants see this warning when they pick them. Set an optional "label", and "bootDisk": false or
      "dbaas": false to close other profiles too.
    </p>
  )
}

// ProxmoxConnectionTab edits a Proxmox VE provider in place. The update route overlays
// top-level config keys, so only the connection-owned keys are sent — the storageProfiles /
// templates / gpus blocks (their own tabs, later phases) survive a Save. config.network is
// sent whole: the stored block with the form's isolation keys merged in.
function ProxmoxConnectionTab({ id, provider }: TabProps) {
  const [form, setForm] = useState<ProxmoxFormState>(() => proxmoxFormFromService(provider))
  const save = useEsSave(id)
  const submit = () => {
    // The connection keys come from the same mapping as Add provider, so a field of the form is never left out.
    const { apiUrl, tokenId, fingerprint, apiUrls, caCert, insecureTls, poolPrefix } = proxmoxFormToBody(form).config
    save.mutate({
      path: `/admin/service/${id}`,
      body: {
        name: form.name.trim(),
        config: {
          apiUrl, tokenId, fingerprint, apiUrls, caCert, insecureTls, poolPrefix,
          // Merge into the CURRENT stored network (not the mount-time copy) so a Network-JSON
          // save made since this tab mounted is not reverted.
          network: proxmoxNetworkConfig({ ...form, storedConfig: asObj(provider.config) }),
        },
        ...(form.tokenSecret.trim() ? { secret: { tokenSecret: form.tokenSecret.trim() } } : {}),
      },
    })
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">Proxmox VE connection</CardTitle>
      </CardHeader>
      <CardContent className="grid gap-4">
        <ProxmoxProviderForm form={form} setForm={setForm} serviceId={id} mode="edit" />
        <div className="flex justify-end">
          <Button onClick={submit} disabled={!proxmoxFormValid(form, false) || save.isPending}>
            {save.isPending ? "Saving…" : "Save"}
          </Button>
        </div>
      </CardContent>
    </Card>
  )
}

// KamajiClustersCard — every proxcloud-managed cluster's pinned chart version, with explicit
// re-pin controls. Clusters keep their pin when the provider's version moves (by design); this
// card is the operator override, one cluster or all at once.
function KamajiClustersCard({ id }: { id: string }) {
  const qc = useQueryClient()
  const q = useAdminGet<{
    providerChartVersion?: string
    clusters?: KamajiCluster[]
    spreadClusters?: Record<string, string[]> | null // cluster id → the Proxmox nodes of workers that cannot all reach each other
    spreadError?: string
  }>(`/admin/service/${id}/k8s-clusters`)
  const pin = q.data?.providerChartVersion ?? ""
  const clusters = q.data?.clusters ?? []
  // Behind the pin: by its chart, or by its load balancer controller's image alone (a release that changed only the
  // controller). "Bump all" moves both kinds.
  const behind = clusters.filter((c) => pin && (c.chartVersion !== pin || c.lbControllerBehind))
  const spread = q.data?.spreadClusters ?? {}
  const [machinesOf, setMachinesOf] = useState<{ id: string; name?: string } | null>(null)
  const [firewallOf, setFirewallOf] = useState<{ id: string; name?: string } | null>(null)
  const [lbOf, setLbOf] = useState<KamajiCluster | null>(null)
  const [blockOf, setBlockOf] = useState<KamajiCluster | null>(null)
  const invalidate = () => void qc.invalidateQueries({ queryKey: ["admin-get", `/admin/service/${id}/k8s-clusters`] })

  const bumpOne = useMutation({
    mutationFn: (clusterId: string) =>
      apiFetch(`/admin/service/${id}/k8s-clusters/${clusterId}/bump-chart`, { method: "POST" }),
    onSuccess: () => {
      toast.success(`Cluster re-pinned to ${pin}`)
      invalidate()
    },
    onError: (e: Error) => toast.error(e.message),
  })
  // Clusters move to a chart that replaces their API servers one after the other: the answer counts those that wait, and
  // the same call moves the next one once the one before has its new API servers. Each call names the version of the
  // click, so a pin changed meanwhile ends it (409), and so does leaving the page.
  const [waiting, setWaiting] = useState(0)
  const here = useRef(true)
  useEffect(() => {
    here.current = true
    return () => {
      here.current = false
    }
  }, [])
  const bumpAll = useMutation({
    mutationFn: async (chartVersion: string) => {
      for (let bumped = 0; ; ) {
        const d = await apiFetch<{ bumped?: number; waiting?: number; errors?: Record<string, string> }>(
          `/admin/service/${id}/k8s-clusters/bump-chart`, { method: "POST", body: { chartVersion } },
        )
        bumped += d?.bumped ?? 0
        const left = d?.waiting ?? 0
        setWaiting(left)
        if (!left) return { bumped, left, failed: Object.keys(d?.errors ?? {}).length }
        invalidate()
        await new Promise((next) => setTimeout(next, 15_000))
        if (!here.current) return { bumped, left, failed: 0 }
      }
    },
    onSuccess: ({ bumped, left, failed }, chartVersion) => {
      if (left) toast.warning(`${bumped} re-pinned to ${chartVersion}, ${left} not: the page was left`)
      else if (failed) toast.warning(`${bumped} re-pinned, ${failed} failed`)
      else toast.success(`${bumped} cluster(s) re-pinned to ${chartVersion}`)
    },
    onError: (e: Error) => toast.error(e.message),
    onSettled: () => {
      setWaiting(0)
      invalidate()
    },
  })

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between space-y-0">
        <CardTitle className="text-eyebrow">Managed clusters — platform (chart) versions</CardTitle>
        <Button
          size="sm"
          variant="outline"
          onClick={() => bumpAll.mutate(pin)}
          disabled={!pin || behind.length === 0 || bumpAll.isPending}
        >
          {bumpAll.isPending ? "Bumping…" : `Bump all to ${pin || "—"}`}
        </Button>
      </CardHeader>
      <CardContent className="grid gap-3">
        <p className="text-sm text-muted-foreground">
          Provider pin: <span className="font-mono">{pin || "—"}</span>.{" "}
          {pin && clusters.length > 0 ? `${behind.length} of ${clusters.length} cluster(s) behind the pin. ` : null}
          Re-pinning re-renders the
          chart for that cluster — platform components restart with a rolling update, and when the
          node template changed between chart versions the nodes rotate too (surge-first). The hosted API server can be
          replaced once: requests to it can then fail for some seconds.
          Customers can also apply this themselves from the cluster page. The provider's worker repair setting
          (startup timeout, guard, or off) is written into a cluster's values at every change of that cluster;
          Apply settings writes it now for a cluster that is already on the pin.
          A cluster on the pin whose load balancer controller is the one of an earlier portal release counts as behind:
          Update controller, or Bump all, sets its image to the portal's, which restarts the controller's pod and
          replaces no machine.
        </p>
        {waiting > 0 ? (
          <p role="status" className="text-sm">
            {waiting} cluster(s) wait for their turn. This chart replaces their API servers, and that goes one cluster at a
            time, so that the APIs of the others keep answering. Stay on this page: leaving it stops after the cluster under
            way. You can press Bump all again later.
          </p>
        ) : null}
        {Object.keys(spread).length > 0 ? (
          <div role="alert" className="grid gap-2 border border-warning/40 bg-warning/5 p-3 text-sm" data-testid="spread-clusters">
            <p className="font-medium">Clusters whose workers cannot all reach each other</p>
            <ul className="list-disc pl-5">
              {Object.entries(spread).map(([cid, nodes]) => (
                <li key={cid}>{clusters.find((c) => c.id === cid)?.name || cid}: workers or room for them on {nodes.join(", ")}</li>
              ))}
            </ul>
            <p>
              Their network is in a simple zone, which does not connect Proxmox nodes: pods, DNS and Services fail between
              workers on different nodes while the cluster reads READY. ProxCloud does not move these workers. With the
              cluster's owner, do one of these:
            </p>
            <ul className="list-disc pl-5">
              <li>
                Create a new cluster and move the workloads. It gets one node, or several on a network of an EVPN or VLAN zone.
              </li>
              <li>
                Bring this one to one node. Bump it first if its chart is before 0.1.13. Save the data of volumes on the nodes
                that lose their workers, give autoscaled groups a fixed size, lower the node groups until one Proxmox node
                has all workers, and raise them again.
              </li>
            </ul>
          </div>
        ) : null}
        {q.data?.spreadError ? <p className="text-sm text-warning-text">{q.data.spreadError}</p> : null}
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>Cluster</TableHead>
              <TableHead>Project</TableHead>
              <TableHead>Chart version</TableHead>
              <TableHead>Load balancer</TableHead>
              <TableHead>Storage</TableHead>
              <TableHead />
            </TableRow>
          </TableHeader>
          <TableBody>
            {q.isLoading ? (
              <TableRow><TableCell colSpan={6} className="text-center text-sm text-muted-foreground">Loading…</TableCell></TableRow>
            ) : clusters.length === 0 ? (
              <TableRow><TableCell colSpan={6} className="text-center text-sm text-muted-foreground">No managed clusters.</TableCell></TableRow>
            ) : (
              clusters.map((c) => (
                <TableRow key={c.id}>
                  <TableCell>
                    <span className="font-medium">{c.name || c.id}</span>{" "}
                    <span className="font-mono text-xs text-muted-foreground">{c.id}</span>
                    {spread[c.id] ? <span className="ml-2 text-xs text-warning-text">workers on {spread[c.id].length} unconnected nodes</span> : null}
                  </TableCell>
                  <TableCell className="font-mono text-xs">{c.projectId || "—"}</TableCell>
                  <TableCell className="font-mono text-sm">
                    {c.chartVersion || "—"}
                    {pin && c.chartVersion === pin ? <span className="ml-2 text-xs text-muted-foreground">current</span> : null}
                  </TableCell>
                  <TableCell className="text-sm">
                    {LB_MODES[c.loadBalancer ?? ""] ?? c.loadBalancer}
                    {c.lbControllerBehind ? <span className="ml-2 text-xs text-warning-text" data-testid="lb-controller-behind">controller image behind</span> : null}
                  </TableCell>
                  <TableCell className="text-sm">
                    <ClusterStorageCell c={c} />
                    {c.blockVolumes === "" ? (
                      <Button size="sm" variant="outline" className="mt-1" aria-label={`Enable block volumes on ${c.name || c.id}`} onClick={() => setBlockOf(c)}>Enable block volumes</Button>
                    ) : null}
                  </TableCell>
                  <TableCell className="space-x-2 text-right">
                    <Button size="sm" variant="ghost" onClick={() => setMachinesOf(c)}>Machines</Button>
                    <Button size="sm" variant="ghost" onClick={() => setFirewallOf(c)}>Firewall</Button>
                    <Button size="sm" variant="ghost" aria-label={`Load balancer of ${c.name || c.id}`} onClick={() => setLbOf(c)}>Load balancer</Button>
                    {pin && c.chartVersion !== pin ? (
                      <Button size="sm" variant="outline" onClick={() => bumpOne.mutate(c.id)} disabled={bumpOne.isPending}>
                        Bump to {pin}
                      </Button>
                    ) : pin && c.lbControllerBehind ? (
                      <Button size="sm" variant="outline" aria-label={`Update the load balancer controller of ${c.name || c.id}`} onClick={() => bumpOne.mutate(c.id)} disabled={bumpOne.isPending}>
                        Update controller
                      </Button>
                    ) : pin ? (
                      <Button size="sm" variant="ghost" aria-label={`Apply the provider's settings to ${c.name || c.id}`} onClick={() => bumpOne.mutate(c.id)} disabled={bumpOne.isPending}>
                        Apply settings
                      </Button>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </CardContent>
      {machinesOf && <ClusterMachinesDialog serviceId={id} cluster={machinesOf} onClose={() => setMachinesOf(null)} />}
      {firewallOf && <WorkerFirewallDialog serviceId={id} cluster={firewallOf} onClose={() => setFirewallOf(null)} />}
      {lbOf && <ClusterLoadBalancerDialog serviceId={id} cluster={lbOf} pin={pin} onClose={() => setLbOf(null)} onChanged={invalidate} />}
      {blockOf && <EnableBlockVolumesDialog serviceId={id} cluster={blockOf} onClose={() => setBlockOf(null)} onChanged={invalidate} />}
    </Card>
  )
}

type KamajiCluster = { id: string; name?: string; projectId?: string; chartVersion?: string; loadBalancer?: string; lbControllerBehind?: boolean } & ClusterStorage
// A cluster's load balancer mode, read off its values: which Services of type LoadBalancer get the product balancer.
const LB_MODES: Record<string, string> = { "": "MetalLB only", default: "Default", "class-only": "Class only" }

// controllerProtocol: the protocol of /lb/v1 the controller named at its last call (none before it); protocol: the
// portal's. A controller below the portal's is the image of an earlier release.
type ClusterLBView = {
  controllerSince?: string; controllerLastSeen?: string; controllerProtocol?: number; protocol?: number; balancerId?: string
  balancer?: {
    status?: string; statusMessage?: string
    appliances?: { serverId: string; node?: string; role?: string; holdsVip?: boolean; state?: string }[]
    cluster?: {
      services?: { uid: string; namespace?: string; name?: string; vip?: string; state: string; reason?: string; message?: string }[]
      kept?: string[] // addresses Services left behind with proxcloud.io/lb-keep-address: billed, on no Service
    }
  }
} | null

// ClusterLoadBalancerDialog — one cluster's load balancer: its mode, when the controller last called the gateway, the
// balancer its Services built, and "Enable load balancer controller" (class-only; again = a new credential).
function ClusterLoadBalancerDialog({ serviceId, cluster, pin, onClose, onChanged }: {
  serviceId: string; cluster: KamajiCluster; pin: string; onClose: () => void; onChanged: () => void
}) {
  const qc = useQueryClient()
  const path = `/admin/service/${serviceId}/k8s-clusters/${cluster.id}/load-balancer`
  const q = useAdminGet<ClusterLBView>(path)
  const mode = cluster.loadBalancer ?? ""
  const enable = useMutation({
    mutationFn: () => apiFetch(path, { method: "POST" }),
    onSuccess: () => {
      toast.success(mode ? "A new credential was minted: the old token stops now" : "The load balancer controller is being added, class-only")
      void qc.invalidateQueries({ queryKey: ["admin-get", path] })
      onChanged()
      onClose()
    },
  })
  const v = q.data
  const lb = v?.balancer
  const services = lb?.cluster?.services ?? []
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Load balancer of {cluster.name || cluster.id}</DialogTitle>
          <DialogDescription>
            {mode === "default"
              ? "Default mode: a Service of type LoadBalancer without a class gets a public address of the product balancer; MetalLB serves class proxcloud.io/internal."
              : mode === "class-only"
                ? "Class-only mode: Services of class proxcloud.io/lb get a public address of the product balancer; MetalLB keeps every Service without a class and its address."
                : "No controller: MetalLB gives every Service of type LoadBalancer a private address of the cluster's network."}
          </DialogDescription>
        </DialogHeader>
        {q.isLoading ? (
          <p className="text-sm text-muted-foreground">Loading…</p>
        ) : q.isError ? (
          <p role="alert" className="text-sm text-destructive">{(q.error as Error).message}</p>
        ) : (
          <div className="grid gap-4 text-sm">
            {v && (
              <p data-testid="lb-controller-seen">
                {v.controllerLastSeen
                  ? `The controller last called the gateway ${timeAgo(v.controllerLastSeen)}.`
                  : "The controller has not called the gateway yet."}
                {v.controllerSince ? ` Credential minted ${timeAgo(v.controllerSince)}.` : ""}
                {v.controllerProtocol ? ` It speaks protocol ${v.controllerProtocol}${v.protocol ? ` of ${v.protocol}` : ""}.` : ""}
              </p>
            )}
            {!!v?.controllerProtocol && !!v.protocol && v.controllerProtocol < v.protocol && (
              <p className="border border-warning/40 bg-warning/10 p-3" data-testid="lb-controller-old">
                This controller is the image of an earlier release. A Service with a UDP port is refused (<code>UDPNotSupported</code>),
                and its <code>proxcloud.io/lb-*</code> annotations other than <code>lb-proxy-protocol</code> are not read: no TLS
                from a Secret, no kept address. Bump the cluster to the provider's chart{pin ? <> (<span className="font-mono">{pin}</span>)</> : ""} on
                its row, or rotate the credential below: either sets the controller's image to the portal's. The tenant can do
                the same with the platform update on the cluster's page. Two kinds of Service change with it: one that
                carries <code>proxcloud.io/lb-internal</code> with a value other than <code>"false"</code> loses its public
                address, and one whose{" "}
                <code>proxcloud.io/lb-tls-secret</code> names no usable Secret stays as it is served and takes no change
                until the Secret is right. Nothing else that is served today changes.
              </p>
            )}
            {lb ? (
              <div className="grid gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium">Balancer</span>
                  <StatusBadge status={lb.status} />
                  {lb.statusMessage && <span className="text-muted-foreground">{lb.statusMessage}</span>}
                </div>
                {(lb.appliances ?? []).map((a) => (
                  <div key={a.serverId} className="text-muted-foreground">
                    VM <span className="font-mono">{a.serverId}</span> on node {a.node || "—"}, {a.state ?? "unknown"}
                    {a.holdsVip ? ", holds the addresses" : ", standby"}
                  </div>
                ))}
                <Table>
                  <TableHeader>
                    <TableRow className="hover:bg-transparent">
                      <TableHead>Service</TableHead>
                      <TableHead>Address</TableHead>
                      <TableHead>State</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {services.length === 0 ? (
                      <TableRow><TableCell colSpan={3} className="text-center text-muted-foreground">No Service on the balancer.</TableCell></TableRow>
                    ) : services.map((s) => (
                      <TableRow key={s.uid}>
                        <TableCell className="font-mono text-xs">{s.namespace}/{s.name}</TableCell>
                        <TableCell className="font-mono text-xs">{s.vip || "—"}</TableCell>
                        <TableCell className="whitespace-normal">{s.state}{s.reason ? ` (${s.reason}: ${s.message})` : ""}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
                {(lb.cluster?.kept ?? []).length > 0 && (
                  <div className="text-muted-foreground" data-testid="lb-kept">
                    Kept addresses, billed and on no Service (the tenant releases them on the cluster's page):{" "}
                    <span className="font-mono">{(lb.cluster?.kept ?? []).join(", ")}</span>
                  </div>
                )}
              </div>
            ) : v ? (
              <p className="text-muted-foreground">No balancer yet: the cluster's first Service with a public address builds it.</p>
            ) : null}
            <Note>
              {mode
                ? <>Run again to mint a new credential: the old token stops at once, the controller reads the new one from its Secret, and the cluster gets the portal's controller image and the provider's chart <span className="font-mono">{pin || "—"}</span>, as a bump does. The mode stays.</>
                : <>Adds the controller in class-only mode: Services of class <code>proxcloud.io/lb</code> get a public address, and no MetalLB address moves. The cluster is pinned to the provider's chart <span className="font-mono">{pin || "—"}</span> (0.1.17 or later) in the same apply, which re-renders its chart as a bump does. Refused, with the reason, when the site cannot serve the cluster: no gateway URL or controller image, shared workers, no load balancer on the provider, or a public network the project may not use.</>}
            </Note>
            {enable.isError && <p role="alert" className="text-destructive">{(enable.error as Error).message}</p>}
            <div className="flex justify-end">
              <Button size="sm" onClick={() => enable.mutate()} disabled={enable.isPending}>
                {enable.isPending ? "Working…" : mode ? "Rotate the controller's credential" : "Enable load balancer controller"}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

type WorkerFirewall = {
  clusterId: string; protected: boolean; group?: string; groupName: string; enforced: boolean; verified?: boolean
  workers?: { vmid: number; name: string; node: string; status: string; secured: boolean }[]
}

// WorkerFirewallDialog — the Proxmox VM firewall of one cluster's workers: whether the cluster is protected, each
// worker VM, and the two operator actions. Protect answers only after the portal has watched the nodes.
function WorkerFirewallDialog({ serviceId, cluster, onClose }: { serviceId: string; cluster: { id: string; name?: string }; onClose: () => void }) {
  const qc = useQueryClient()
  const path = `/admin/service/${serviceId}/k8s-clusters/${cluster.id}/worker-firewall`
  const q = useAdminGet<WorkerFirewall>(path)
  const change = useMutation({
    mutationFn: (method: "POST" | "DELETE") => apiFetch<WorkerFirewall>(path, { method }),
    onSuccess: (d) => {
      toast.success(d?.protected ? "The workers are behind the firewall" : "The worker firewall was removed")
      qc.setQueryData(["admin-get", path], d)
    },
    onError: () => void qc.invalidateQueries({ queryKey: ["admin-get", path] }),
  })
  const fw = q.data
  const workers = fw?.workers ?? []
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Worker firewall of {cluster.name || cluster.id}</DialogTitle>
          <DialogDescription>
            The Proxmox VM firewall on the worker VMs: inbound traffic is dropped except what the cluster's security
            group allows, and a worker can only send from the cluster's own addresses. Not verified on a lab yet.
          </DialogDescription>
        </DialogHeader>
        {q.isLoading ? (
          <p className="text-sm text-muted-foreground">Loading…</p>
        ) : q.isError ? (
          <p role="alert" className="text-sm text-destructive">{(q.error as Error).message}</p>
        ) : fw ? (
          <div className="grid gap-4">
            <p className="text-sm">
              {fw.protected ? (
                <>Protected. Security group <span className="font-mono">{fw.groupName}</span> in the cluster's project; the provider sync brings new workers behind it.</>
              ) : (
                <>Not protected: every port of a worker is open to the project's networks.</>
              )}
            </p>
            {!fw.enforced && (
              <p role="alert" className="border border-warning/50 bg-warning/5 p-3 text-sm">
                The datacenter firewall of this Proxmox cluster is off: no VM firewall is enforced.
              </p>
            )}
            {change.isError && <p role="alert" className="text-sm text-destructive">{(change.error as Error).message}</p>}
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>Worker VM</TableHead>
                  <TableHead>State</TableHead>
                  <TableHead>Firewall</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {workers.length === 0 ? (
                  <TableRow><TableCell colSpan={3} className="text-center text-sm text-muted-foreground">No worker VMs yet.</TableCell></TableRow>
                ) : (
                  workers.map((w) => (
                    <TableRow key={w.vmid}>
                      <TableCell>
                        <div className="font-mono text-xs">{w.name}</div>
                        <div className="text-xs text-muted-foreground">{w.vmid} @ {w.node}</div>
                      </TableCell>
                      <TableCell className="text-sm">{w.status}</TableCell>
                      <TableCell className="text-sm">{w.secured ? "In place" : fw.protected ? "Not yet" : "Off"}</TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
            <div className="flex flex-wrap items-center justify-end gap-2">
              {change.isPending && (
                <span className="mr-auto text-sm text-muted-foreground">
                  Working. Protect watches the nodes for up to a minute before it answers. If this ends in a timeout, open Firewall
                  again: a firewall left on without the check stays on, and Remove the worker firewall takes it off.
                </span>
              )}
              {fw.protected && (
                <Button size="sm" variant="outline" onClick={() => change.mutate("DELETE")} disabled={change.isPending}>
                  Remove the worker firewall
                </Button>
              )}
              <Button size="sm" onClick={() => change.mutate("POST")} disabled={change.isPending || !fw.enforced}>
                {fw.protected ? "Apply again" : "Protect this cluster's workers"}
              </Button>
            </div>
          </div>
        ) : null}
      </DialogContent>
    </Dialog>
  )
}

type MachineCondition = { type: string; status: string; reason?: string; message?: string; lastTransitionTime?: string }
type ClusterMachines = {
  proxmoxCluster?: { conditions?: MachineCondition[] }
  machines?: {
    name: string; nodeGroup?: string; phase?: string; lastUpdated?: string; nodeRef?: string; vmid?: number
    proxmoxNode?: string; addresses?: string[]; code?: string; attention?: boolean; deleting?: boolean; ready?: boolean
    failureMessage?: string; conditions?: MachineCondition[]
    // What cloud-init in the guest says about a join that failed: read live through the guest agent, masked.
    joinError?: { errors?: string[]; logTail?: string; readError?: string }
  }[]
  healthChecks?: {
    nodeGroup: string; nodeStartupTimeoutSeconds: number; maxUnhealthy: number
    expectedMachines: number; currentHealthy: number; remediationsAllowed: number
  }[]
}

// Cluster API conditions that say something is going on: False is their healthy state (Paused=False/NotPaused,
// Deleting=False/NotDeleting), so they are a finding only when True.
const NEGATIVE_CONDITIONS = new Set(["Paused", "Deleting", "Updating", "ScalingUp", "ScalingDown", "RollingOut", "Remediating"])

// conditionOpen: does this condition report something wrong or unfinished?
function conditionOpen(c: MachineCondition) {
  return NEGATIVE_CONDITIONS.has(c.type) ? c.status === "True" : c.status !== "True"
}

// The open conditions: what is wrong, with the upstream reason and message.
function OpenConditions({ conditions }: { conditions?: MachineCondition[] }) {
  const open = (conditions ?? []).filter((c) => conditionOpen(c) && (c.reason || c.message))
  if (open.length === 0) return <span className="text-muted-foreground">—</span>
  return (
    <ul className="grid gap-1">
      {open.map((c, i) => (
        <li key={i} className="text-xs">
          <span className="font-mono">{c.type}</span>
          {c.reason ? <span className="text-muted-foreground"> · {c.reason}</span> : null}
          {c.message ? <div className="break-words text-muted-foreground">{c.message}</div> : null}
        </li>
      ))}
    </ul>
  )
}

// ClusterMachinesDialog — the operator's view of what a tenant sees as "needs attention": every worker
// Machine of one cluster with what Cluster API and CAPMOX report, read live from the management cluster.
function ClusterMachinesDialog({ serviceId, cluster, onClose }: { serviceId: string; cluster: { id: string; name?: string }; onClose: () => void }) {
  const q = useAdminGet<ClusterMachines>(`/admin/service/${serviceId}/k8s-clusters/${cluster.id}/machines`)
  const machines = q.data?.machines ?? []
  const provider = (q.data?.proxmoxCluster?.conditions ?? []).filter(conditionOpen)
  const checks = q.data?.healthChecks ?? []
  // The machine to replace, and whether the server said it is the last Ready node of its group (then it asks again).
  const [replaceOf, setReplaceOf] = useState<{ name: string; lastReady: boolean } | null>(null)
  const replace = useMutation({
    mutationFn: (m: { name: string; lastReady: boolean }) =>
      apiFetch(`/admin/service/${serviceId}/k8s-clusters/${cluster.id}/machines/${encodeURIComponent(m.name)}/replace`, { method: "POST", body: { confirm: m.lastReady } }),
    onSuccess: () => {
      toast.success("Replacing the machine: Cluster API creates a new one in its place")
      setReplaceOf(null)
      void q.refetch()
    },
    onError: (e: Error, m) => {
      if (e instanceof ApiError && e.details?.reason === "last_ready_node") {
        setReplaceOf({ name: m.name, lastReady: true })
        return
      }
      toast.error(e.message)
    },
  })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-4xl">
        <DialogHeader>
          <DialogTitle>Machines of {cluster.name || cluster.id}</DialogTitle>
          <DialogDescription>
            What Cluster API and the Proxmox provider report for each worker. The tenant sees the reason code only.
          </DialogDescription>
        </DialogHeader>
        {q.isLoading ? (
          <p className="text-sm text-muted-foreground">Loading…</p>
        ) : q.isError ? (
          <p role="alert" className="text-sm text-destructive">{(q.error as Error).message}</p>
        ) : (
          <div className="grid gap-4">
            {provider.length > 0 && (
              <div className="border border-warning/50 bg-warning/5 p-3 text-sm">
                <div className="mb-1 font-medium">Proxmox access of this cluster</div>
                <OpenConditions conditions={provider} />
              </div>
            )}
            <div className="border p-3 text-sm">
              <div className="mb-1 font-medium">Automatic repair</div>
              {checks.length === 0 ? (
                <p className="text-muted-foreground">
                  No node group of this cluster has a health check: a worker that does not join stays until it is replaced
                  here. A group gets one from cluster chart 0.1.14, with two or more machines, unless the provider turned it off.
                </p>
              ) : (
                <ul className="grid gap-1">
                  {checks.map((hc) => (
                    <li key={hc.nodeGroup}>
                      <span className="font-mono text-xs">{hc.nodeGroup}</span>: {hc.currentHealthy} of {hc.expectedMachines} machines healthy.{" "}
                      <span className="text-muted-foreground">
                        A machine without a Node after {Math.round(hc.nodeStartupTimeoutSeconds / 60)} min is replaced while at most {hc.maxUnhealthy} of
                        the group {hc.maxUnhealthy === 1 ? "is" : "are"} not healthy.{" "}
                        {hc.expectedMachines - hc.currentHealthy > hc.maxUnhealthy
                          ? "More are not healthy now, so nothing is replaced: find the cause, then replace the machines here."
                          : null}
                      </span>
                    </li>
                  ))}
                </ul>
              )}
            </div>
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>Machine</TableHead>
                  <TableHead>Phase</TableHead>
                  <TableHead>VM</TableHead>
                  <TableHead>Reason</TableHead>
                  <TableHead>Detail</TableHead>
                  <TableHead><span className="sr-only">Actions</span></TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {machines.length === 0 ? (
                  <TableRow><TableCell colSpan={6} className="text-center text-sm text-muted-foreground">No machines yet.</TableCell></TableRow>
                ) : (
                  machines.map((m) => (
                    <TableRow key={m.name} className="align-top">
                      <TableCell>
                        <div className="font-mono text-xs">{m.name}</div>
                        <div className="text-xs text-muted-foreground">{m.nodeGroup || "—"}{m.nodeRef ? ` · node ${m.nodeRef}` : ""}</div>
                      </TableCell>
                      <TableCell className="text-sm">{m.deleting ? "Deleting" : m.phase || "—"}</TableCell>
                      <TableCell className="font-mono text-xs">
                        {m.vmid ? `${m.vmid}${m.proxmoxNode ? ` @ ${m.proxmoxNode}` : ""}` : "—"}
                        {(m.addresses ?? []).length > 0 ? <div className="text-muted-foreground">{m.addresses?.join(", ")}</div> : null}
                      </TableCell>
                      <TableCell className="text-sm">
                        {m.code ? <span className="font-mono text-xs">{m.code}</span> : "ready"}
                        {m.attention ? <Badge variant="outline" className="ml-2 border-warning/50 text-warning-text">Needs attention</Badge> : null}
                      </TableCell>
                      <TableCell className="max-w-sm">
                        {m.failureMessage ? <div className="break-words text-xs text-destructive">{m.failureMessage}</div> : null}
                        <OpenConditions conditions={m.conditions} />
                        {m.joinError ? (
                          <div className="mt-2 grid gap-1 text-xs">
                            <div className="font-medium">Join error, as the machine reports it</div>
                            {m.joinError.readError ? <div className="text-muted-foreground">{m.joinError.readError}</div> : null}
                            {(m.joinError.errors ?? []).map((e, i) => <div key={i} className="break-words text-destructive">{e}</div>)}
                            {m.joinError.logTail ? (
                              <pre aria-label={`End of the cloud-init log of ${m.name}`} tabIndex={0} className="max-h-48 overflow-auto whitespace-pre-wrap break-words bg-muted p-2 font-mono">{m.joinError.logTail}</pre>
                            ) : null}
                          </div>
                        ) : null}
                      </TableCell>
                      <TableCell className="text-right">
                        {m.deleting ? null : (
                          <Button size="sm" variant="outline" aria-label={`Replace ${m.name}`} onClick={() => setReplaceOf({ name: m.name, lastReady: false })}>
                            Replace
                          </Button>
                        )}
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
            {replaceOf ? (
              <div role="alertdialog" aria-label="Replace this machine" className="border border-warning/50 bg-warning/5 p-3 text-sm">
                <p>
                  Replace <span className="font-mono text-xs">{replaceOf.name}</span>? Cluster API deletes this machine and its VM and
                  creates a new one on the same Proxmox node, which joins again. The node group's count and the project's quota do not change.
                  A machine that has a Node is drained first.
                </p>
                {replaceOf.lastReady ? (
                  <p className="mt-2 font-medium">
                    This is the last Ready node of its node group: its pods have nowhere to run in the group until the new node is Ready.
                  </p>
                ) : null}
                <div className="mt-3 flex gap-2">
                  <Button size="sm" variant="destructive" onClick={() => replace.mutate(replaceOf)} disabled={replace.isPending}>
                    {replace.isPending ? "Replacing…" : replaceOf.lastReady ? "Replace anyway" : "Replace machine"}
                  </Button>
                  <Button size="sm" variant="outline" onClick={() => setReplaceOf(null)}>Cancel</Button>
                </div>
              </div>
            ) : null}
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

function ConnectionTab({ id, provider }: TabProps) {
  // kamaji: the delivery plane (chart pin, ArgoCD AppProject, DNS zone, version→image matrix) is
  // config an operator keeps current — so this tab is the editable form, not a read-only card.
  if (provider.config?.provider === "kamaji") {
    return <KamajiConnectionTab id={id} provider={provider} />
  }
  // dbaas: same delivery-config-heavy shape as kamaji — the tab IS the editable form.
  if (provider.config?.provider === "dbaas") {
    return <DbaasConnectionTab id={id} provider={provider} />
  }
  if (provider.config?.provider === "sandbox") {
    return <SandboxConnectionTab id={id} provider={provider} />
  }
  // proxmox: the editable connection form with its own Test button, plus the
  // resource-config blocks (zones/storage/templates/GPUs).
  if (provider.config?.provider === "proxmox") {
    return (
      <div className="grid gap-6">
        <ProxmoxConnectionTab id={id} provider={provider} />
        <BlockVolumesCard id={id} />
        <ProxmoxConfigCard id={id} provider={provider} />
      </div>
    )
  }
  // Object stores: show the S3/Admin Ops config. The API proves a row when it is stored or its connection changes;
  // the Test button proves it now, with the stored key.
  if (provider.config?.provider === "ceph-s3" || provider.config?.provider === "rustfs") {
    const c = asObj(provider.config)
    return (
      <Card>
        <CardHeader>
          <CardTitle className="text-eyebrow">{provider.config?.provider === "rustfs" ? "RustFS (S3) connection" : "Ceph RGW (S3) connection"}</CardTitle>
        </CardHeader>
        <CardContent>
          <Row label="S3 endpoint" value={str(c.s3Endpoint)} />
          <Row label="Admin URL" value={str(c.adminApiUrl)} />
          <Row label="Website endpoint" value={str(c.s3WebsiteEndpoint)} />
          <Row label="Region (zonegroup)" value={str(c.region)} />
          <Row label="RGW uid prefix" value={str(c.uidPrefix)} />
          <Row label="Default quota (GiB)" value={c.defaultQuotaGiB != null ? String(c.defaultQuotaGiB) : ""} />
          <p className="mt-4 text-sm text-muted-foreground">
            Projects are provisioned as dedicated object-store users on entry (or via the project's "attach external
            service" action). The admin keys are stored encrypted and never returned by the API.
          </p>
          <ObjectStoreTest id={id} />
        </CardContent>
      </Card>
    )
  }
  if (provider.config?.provider === "truenas") {
    const c = asObj(provider.config)
    return (
      <Card>
        <CardHeader>
          <CardTitle className="text-eyebrow">TrueNAS connection</CardTitle>
        </CardHeader>
        <CardContent>
          <Row label="URL" value={str(c.apiUrl)} />
          <Row label="API key owner" value={str(c.username)} />
          <Row label="Parent dataset" value={str(c.parentDataset)} />
          <Row label="Mount address" value={str(c.mountHost)} />
          <Row label="Region" value={str(c.region)} />
          <Row label="Quota per project (GiB)" value={c.defaultQuotaGiB != null ? String(c.defaultQuotaGiB) : ""} />
          <p className="mt-4 text-sm text-muted-foreground">
            The connection is exercised by the first share and by sync. The API key is stored encrypted and never
            returned by the API.
          </p>
          <TrueNASSNATSources id={id} provider={provider} />
        </CardContent>
      </Card>
    )
  }
  if (provider.config?.provider === "powerdns") {
    const c = asObj(provider.config)
    return (
      <Card>
        <CardHeader>
          <CardTitle className="text-eyebrow">PowerDNS connection</CardTitle>
        </CardHeader>
        <CardContent>
          <Row label="API URL" value={str(c.apiUrl)} />
          <Row label="Name servers of new zones" value={Array.isArray(c.nameservers) ? c.nameservers.join(", ") : ""} />
          <Row label="Ownership verification resolvers (TCP)" value={Array.isArray(c.ownershipResolvers) ? c.ownershipResolvers.join(", ") : "1.1.1.1:53, 8.8.8.8:53 (public defaults)"} />
          <Row label="Region" value={str(c.region)} />
          <p className="mt-4 text-sm text-muted-foreground">New tenant zones require a short-lived TXT ownership proof before creation. Existing zones remain manageable. Verification never uses the tenant's server or the API host's system DNS. Advanced config ownershipResolvers is an operator trust override: only use independent trusted recursive resolvers in production; a private authoritative lab resolver proves controlled drill data, not public ownership.</p>
        </CardContent>
      </Card>
    )
  }
  return <Note>Unknown provider type "{str(provider.config?.provider)}" — no connection settings to show.</Note>
}

// Test connection for a stored Kubernetes or database provider: the cluster list reads the provider's
// Applications on the management cluster with the stored kubeconfig, a real round trip. It tests what is
// saved, not unsaved edits.
function ManagementClusterTest({ id, path, noun }: { id: string; path: "k8s-clusters" | "db-clusters"; noun: string }) {
  const test = useMutation({
    mutationFn: () => apiFetch<{ clusters?: unknown[]; databases?: unknown[] }>(`/admin/service/${id}/${path}`),
  })
  const n = (test.data?.clusters ?? test.data?.databases)?.length ?? 0
  return (
    <div className="flex flex-wrap items-center gap-3">
      <Button variant="outline" onClick={() => test.mutate()} disabled={test.isPending}>
        {test.isPending ? "Testing…" : "Test connection"}
      </Button>
      {test.isSuccess ? (
        <span className="text-xs text-success-text">
          Connected: the management cluster answered, {n} {noun}{n === 1 ? "" : "s"}
        </span>
      ) : null}
      {test.isError ? <span className="text-xs text-destructive">{test.error.message}</span> : null}
    </div>
  )
}

// Test connection for a stored object-store row.
function ObjectStoreTest({ id }: { id: string }) {
  const test = useMutation({ mutationFn: () => apiFetch(`/admin/service/${id}/object-store/test`, { method: "POST" }) })
  return (
    <div className="mt-4 flex flex-wrap items-center gap-3">
      <Button variant="outline" size="sm" onClick={() => test.mutate()} disabled={test.isPending}>
        {test.isPending ? "Testing…" : "Test connection"}
      </Button>
      {test.isSuccess ? <span className="text-xs text-success-text">Connection OK</span> : null}
      {test.isError ? <span className="text-xs text-destructive">{test.error.message}</span> : null}
    </div>
  )
}

// ── 2. Services (per-region service toggle grid; Save sends the FULL map) ─────
type ServicesMap = Record<string, Record<string, boolean>>
function ServicesTab({ id, provider }: TabProps) {
  const stored: ServicesMap = (provider.config?.services as ServicesMap) ?? {}
  const [edits, setEdits] = useState<ServicesMap | null>(null)
  const services = edits ?? stored
  const save = useEsSave(id)

  const regionSet = new Set<string>(Object.keys(provider.config?.regions ?? {}))
  for (const perRegion of Object.values(services)) for (const r of Object.keys(perRegion ?? {})) regionSet.add(r)
  const regions = [...regionSet].sort()

  const toggle = (svc: string, region: string, on: boolean) => {
    const next: ServicesMap = Object.fromEntries(Object.entries(services).map(([k, v]) => [k, { ...(v ?? {}) }]))
    next[svc] = { ...(next[svc] ?? {}), [region]: on }
    setEdits(next)
  }
  return (
    <div className="space-y-4">
      {Object.keys(services).length === 0 ? (
        <Note>No services configured on this provider.</Note>
      ) : (
        <Card className="overflow-hidden py-0">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Service</TableHead>
                {regions.map((r) => (
                  <TableHead key={r}>{r}</TableHead>
                ))}
              </TableRow>
            </TableHeader>
            <TableBody>
              {Object.keys(services)
                .sort()
                .map((svc) => (
                  <TableRow key={svc}>
                    <TableCell className="font-mono text-xs">{svc}</TableCell>
                    {regions.map((r) => (
                      <TableCell key={r}>
                        <Switch
                          checked={services[svc]?.[r] === true}
                          onCheckedChange={(on) => toggle(svc, r, on)}
                          aria-label={`${svc} in ${r}`}
                        />
                      </TableCell>
                    ))}
                  </TableRow>
                ))}
            </TableBody>
          </Table>
        </Card>
      )}
      <div className="flex items-center gap-3">
        <Button
          // PUT /service/{id} merges config.services wholesale → must send the FULL map.
          // A switch turned while the save runs is a new map: it stays an unsaved change.
          onClick={() => edits && save.mutate(
            { path: `/admin/service/${id}?provisioning=false`, body: { config: { services: edits } } },
            { onSuccess: () => setEdits((now) => (now === edits ? null : now)) },
          )}
          disabled={!edits || save.isPending}
        >
          {save.isPending ? "Saving…" : "Save services"}
        </Button>
        {edits ? <span className="text-sm text-muted-foreground">Unsaved changes</span> : null}
      </div>
    </div>
  )
}

// ── 3. Configuration (name + status; /configuration only reads these) ─────────
function ConfigurationTab({ id, provider }: TabProps) {
  const [name, setName] = useState(provider.name ?? "")
  const [status, setStatus] = useState(provider.status ?? "PUBLIC")
  const save = useEsSave(id)
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">General configuration</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="grid max-w-md gap-2">
          <Label htmlFor="es-name">Display name</Label>
          <Input id="es-name" value={name} onChange={(e) => setName(e.target.value)} />
        </div>
        <div className="grid max-w-md gap-2">
          <Label htmlFor="es-status">Status</Label>
          <Select value={status} onValueChange={setStatus}>
            <SelectTrigger id="es-status" className="w-full sm:w-56">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="PUBLIC">Public</SelectItem>
              <SelectItem value="PRIVATE">Private</SelectItem>
              <SelectItem value="DISABLED">Disabled</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <Button
          // /configuration sets name and status only (the rest of the stored doc is preserved).
          onClick={() => save.mutate({ path: `/admin/service/${id}/configuration`, body: { name, status } })}
          disabled={save.isPending}
        >
          {save.isPending ? "Saving…" : "Save configuration"}
        </Button>
      </CardContent>
    </Card>
  )
}

// ── 6. Quota (config.provisioning.quota) ─────────────────────────────────────
function QuotaTab({ id, provider }: TabProps) {
  const quota = asObj(asObj((provider.config as Obj)?.provisioning).quota)
  const keys = PVE_QUOTA_KEYS
  // "gpu" is the any-model limit quota.gpu["*"]; every other key is a flat number.
  const read = (k: string) => (k === "gpu" ? asObj(quota.gpu)["*"] : quota[k])
  const [vals, setVals] = useState<Record<string, string>>(() => {
    const seed: Record<string, string> = {}
    for (const k of keys) seed[k] = read(k) != null ? String(read(k)) : ""
    return seed
  })
  const save = useEsSave(id)
  const submit = () => {
    // /quota replaces config.provisioning.quota wholesale → merge over the stored quota (keeps per-model gpu limits etc).
    // A blank field removes the key (unlimited).
    const next: Obj = { ...quota }
    for (const k of keys) {
      const v = vals[k].trim()
      let parsed: number | undefined
      if (v !== "") {
        parsed = Number(v)
        // NaN is dropped by JSON serialization — the key would silently keep its old value.
        if (!Number.isFinite(parsed) || parsed < 0 || !Number.isInteger(parsed)) {
          toast.error(`Invalid quota value for "${k}"`)
          return
        }
      }
      if (k === "gpu") {
        const gpu: Obj = { ...asObj(quota.gpu) }
        if (parsed === undefined) delete gpu["*"]
        else gpu["*"] = parsed
        if (Object.keys(gpu).length) next.gpu = gpu
        else delete next.gpu
      } else if (parsed === undefined) {
        delete next[k]
      } else {
        next[k] = parsed
      }
    }
    save.mutate({ path: `/admin/service/${id}/quota`, body: next })
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">Default quota</CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <p className="text-sm text-muted-foreground">
          Copied onto each new project and enforced for projects without their own quota. Blank = unlimited;
          ramMb in MiB, diskGb in GiB, gpu = devices of any model. securityGroups and securityGroupRules limit the
          groups a tenant makes and the rules in them: blank there means 10 and 100, never unlimited.
        </p>
        <div className="grid grid-cols-2 gap-4 sm:grid-cols-3">
          {keys.map((k) => (
            <div key={k} className="grid gap-1">
              <Label className="text-xs" htmlFor={`q-${k}`}>
                {k}
              </Label>
              <Input
                id={`q-${k}`}
                type="number"
                value={vals[k]}
                onChange={(e) => setVals((s) => ({ ...s, [k]: e.target.value }))}
              />
            </div>
          ))}
        </div>
        <Button onClick={submit} disabled={save.isPending}>
          {save.isPending ? "Saving…" : "Save quota"}
        </Button>
      </CardContent>
    </Card>
  )
}

// GET /admin/service/{id}/firewall-size (pveadmin.go proxmoxFirewallSize): the rules and set entries of the site's
// shared firewall file, read live. Every node renders the whole file on every firewall cycle, so its size, not one
// project's, decides how fast a change is enforced.
function FirewallFileCard({ id }: { id: string }) {
  const q = useAdminGet<{ lines: number; warnAbove: number }>(`/admin/service/${id}/firewall-size`)
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">Firewall file</CardTitle>
      </CardHeader>
      <CardContent className="space-y-2 text-sm">
        {q.isLoading ? (
          <Skeleton className="h-5 w-72" />
        ) : q.error || !q.data ? (
          <p className="text-muted-foreground">The firewall file could not be read: {errMsg(q.error)}</p>
        ) : (
          <>
            <p>
              The shared firewall file of this site holds{" "}
              <span className="font-medium tabular-nums">{q.data.lines.toLocaleString("en-US")}</span> rules and set
              entries: every project's, the platform's and any made in Proxmox.
            </p>
            {q.data.lines > q.data.warnAbove ? (
              <p role="alert" className="rounded-md border border-amber-500/50 bg-amber-500/5 p-2">
                Above {q.data.warnAbove.toLocaleString("en-US")} a firewall change is expected to take more than 10
                seconds to reach every node (the growth measured on a test cluster), and every write takes longer.
                Lower the security group limits of the projects that hold the most, or move projects to another
                provider.
              </p>
            ) : null}
          </>
        )}
      </CardContent>
    </Card>
  )
}

// ── 6b. GPU (PVE resource-mapping capacity + unpriced-flavor guard) ─────────────────────
type GpuCard = {
  node: string; address: string; mapping: string; model: string; socket: number | null; switch?: string; group?: string
  link?: string; free: boolean; holders: Array<{ vmid: number; name: string; untilStop?: boolean }>; problems: string[]
}
type GpuRegionCapacity = {
  region: string; gpus: Array<{ name: string; total: number; inUse: number }>; cards?: GpuCard[]; problems?: string[]
}
// ── Storage (detected capabilities + per-storage class override) ─────────────
// config.capabilities is written by detection (services sync / Re-detect / profile save);
// config.storageClasses.<id> holds the admin override (class, wins) and the installer's fio
// suggestion (suggestedClass, shown only — never applied on its own).
type StorageCap = {
  type?: string
  tier?: string
  class?: string
  content?: string[]
  nodes?: Record<string, { active?: boolean }>
} & Partial<Record<(typeof CAP_FLAGS)[number][0], boolean>>
const CAP_FLAGS = [
  ["shared", "shared"],
  ["snapshots", "snapshots"],
  ["thin", "thin"],
  ["liveMigrate", "live migrate"],
  ["replication", "replication"],
] as const
const STORAGE_CLASSES = ["performance", "standard", "capacity"]

function StorageTab({ id, provider }: TabProps) {
  const qc = useQueryClient()
  const cfg = asObj(provider.config)
  const caps = asObj(cfg.capabilities)
  const storages = asObj(caps.storages) as Record<string, StorageCap>
  const classes = asObj(cfg.storageClasses) as Record<string, { class?: string; suggestedClass?: string }>
  const save = useEsSave(id)
  const detect = useMutation({
    mutationFn: () => apiFetch(`/admin/service/${id}/storage/detect`, { method: "POST" }),
    onSuccess: () => {
      toast.success("Storage capabilities re-detected")
      void qc.invalidateQueries({ queryKey: ["admin-get", `/admin/service/${id}`] })
    },
    onError: (e: Error) => toast.error(e.message),
  })
  const setClass = (storage: string, v: string) =>
    save.mutate({ path: `/admin/service/${id}/storage-classes`, body: { [storage]: v === "auto" ? "" : v } })
  const ids = Object.keys(storages).sort()
  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between space-y-0">
        <CardTitle className="text-eyebrow">Storage capabilities</CardTitle>
        <Button size="sm" variant="outline" onClick={() => detect.mutate()} disabled={detect.isPending}>
          {detect.isPending ? "Detecting…" : "Re-detect capabilities"}
        </Button>
      </CardHeader>
      <CardContent className="grid gap-3">
        <p className="text-sm text-muted-foreground">
          Detected from the cluster{str(caps.detectedAt) ? ` at ${new Date(str(caps.detectedAt)).toLocaleString()}` : ""}; re-run
          every sync cycle. Storage profiles may only claim flags their storage has. The class override wins over the
          detected class; the installer benchmark only suggests one.
        </p>
        <div className="overflow-x-auto">
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead>Storage</TableHead>
                <TableHead>Tier</TableHead>
                <TableHead>Capabilities</TableHead>
                <TableHead>Active nodes</TableHead>
                <TableHead>Detected</TableHead>
                <TableHead>Suggested</TableHead>
                <TableHead>Class</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {ids.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={7} className="text-center text-sm text-muted-foreground">
                    Not detected yet. Use Re-detect capabilities.
                  </TableCell>
                </TableRow>
              ) : (
                ids.map((s) => {
                  const c = storages[s]
                  const active = Object.entries(c.nodes ?? {}).filter(([, n]) => n.active).map(([n]) => n).sort()
                  return (
                    <TableRow key={s}>
                      <TableCell>
                        <span className="font-medium">{s}</span>{" "}
                        <span className="font-mono text-xs text-muted-foreground">{c.type}</span>
                        <div className="font-mono text-[10px] text-muted-foreground">{(c.content ?? []).join(", ")}</div>
                      </TableCell>
                      <TableCell className="text-sm">{c.tier || "—"}</TableCell>
                      <TableCell>
                        <div className="flex flex-wrap gap-1">
                          {CAP_FLAGS.filter(([k]) => c[k]).map(([k, label]) => (
                            <Badge key={k} variant="secondary">{label}</Badge>
                          ))}
                        </div>
                      </TableCell>
                      <TableCell className="font-mono text-xs">{active.length ? active.join(", ") : "none"}</TableCell>
                      <TableCell className="text-sm">{c.class || "—"}</TableCell>
                      <TableCell className="text-sm">{classes[s]?.suggestedClass || "—"}</TableCell>
                      <TableCell>
                        <Select value={classes[s]?.class || "auto"} onValueChange={(v) => setClass(s, v)} disabled={save.isPending}>
                          <SelectTrigger className="h-8 w-40" aria-label={`Class for ${s}`}>
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectItem value="auto">Detected ({c.class || "—"})</SelectItem>
                            {STORAGE_CLASSES.map((k) => (
                              <SelectItem key={k} value={k}>{k}</SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      </TableCell>
                    </TableRow>
                  )
                })
              )}
            </TableBody>
          </Table>
        </div>
      </CardContent>
    </Card>
  )
}

// Every GPU card of the provider: where it sits, who has it, what is wrong with it. A server gets cards in this order.
function GpuCards({ id, regions }: { id: string; regions: GpuRegionCapacity[] }) {
  const qc = useQueryClient()
  const cards = regions.flatMap((r) => r.cards ?? [])
  const problems = regions.flatMap((r) => r.problems ?? [])
  const sort = useMutation({
    mutationFn: (vmid: number) => apiFetch<{ sorted: boolean }>(`/admin/service/${id}/server/${vmid}/sort-gpus`, { method: "POST" }),
    onSuccess: (d) => {
      toast.success(d?.sorted ? "GPUs sorted. The server sees the new order at its next start" : "The GPUs are in order already")
      void qc.invalidateQueries({ queryKey: ["admin-get", `/admin/service/${id}/gpu-info`] })
    },
    onError: (e) => toast.error(errMsg(e)),
  })
  if (cards.length + problems.length === 0) return null
  const cardsOf = (vmid: number) => cards.filter((c) => c.holders.some((h) => h.vmid === vmid))
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-eyebrow">GPU cards</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <p className="text-sm text-muted-foreground">
          The place of a card comes from <span className="font-mono text-xs">gpu-scan.py</span>, run as root on its node (see the
          guide "Connect a cloud"). Link is the most the card and its slot both take: equal cards in unequal slots are not equally fast.
        </p>
        {problems.map((p) => (
          <p key={p} className="text-sm text-destructive">{p}</p>
        ))}
        {cards.length > 0 && (
          <div className="overflow-x-auto">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Card</TableHead>
                  <TableHead>Model</TableHead>
                  <TableHead>Socket</TableHead>
                  <TableHead>Switch</TableHead>
                  <TableHead>Link</TableHead>
                  <TableHead>Held by</TableHead>
                  <TableHead>Problems</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {cards.map((c) => (
                  <TableRow key={`${c.node}/${c.mapping}`}>
                    <TableCell>
                      <span className="font-medium">{c.node}</span> <span className="font-mono text-xs">{c.address}</span>
                      <div className="font-mono text-[10px] text-muted-foreground">
                        {c.mapping}{c.group ? ` · IOMMU group ${c.group}` : ""}
                      </div>
                    </TableCell>
                    <TableCell className="font-mono text-xs">{c.model}</TableCell>
                    <TableCell className="tabular-nums">{c.socket ?? "unknown"}</TableCell>
                    <TableCell className="font-mono text-xs">{c.switch || "—"}</TableCell>
                    <TableCell className="text-xs">{c.link || "unknown"}</TableCell>
                    <TableCell className="text-sm">
                      {c.holders.length === 0 ? (c.free ? "free" : "—") : c.holders.map((h) => (
                        <div key={`${h.vmid}-${h.name}`} className="flex flex-wrap items-center gap-2">
                          <span>
                            {h.vmid ? `${h.name} (${h.vmid})` : h.name}
                            {h.untilStop ? (
                              <span className="ml-1.5 text-xs text-muted-foreground">in use until the server stops</span>
                            ) : null}
                          </span>
                          {h.vmid && cardsOf(h.vmid).length > 1 && cardsOf(h.vmid)[0] === c ? (
                            <Button
                              variant="outline" size="sm" disabled={sort.isPending} onClick={() => sort.mutate(h.vmid)}
                              title="Gives a stopped server the same GPUs in the order of this table"
                              aria-label={`Sort the GPUs of ${h.name}`}
                            >
                              Sort GPUs
                            </Button>
                          ) : null}
                        </div>
                      ))}
                    </TableCell>
                    <TableCell className="max-w-md whitespace-normal text-xs text-destructive">
                      {c.problems.map((p) => <div key={p}>{p}</div>)}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

type UnpricedFlavor = { region: string; id: string; name: string; gpuModel?: string; gpuCount?: number; reason?: string }

function GpuTab({ id }: { id: string }) {
  const capQ = useAdminGet<GpuRegionCapacity[]>(`/admin/service/${id}/gpu-info`)
  const unpricedQ = useAdminGet<UnpricedFlavor[]>(`/admin/service/${id}/unpriced-flavors`)
  return (
    <div className="space-y-4">
      <Card>
        <CardHeader>
          <CardTitle className="text-eyebrow">GPU capacity</CardTitle>
        </CardHeader>
        <CardContent>
          {capQ.isLoading ? (
            <Skeleton className="h-24" />
          ) : (capQ.data ?? []).flatMap((r) => r.gpus).length === 0 ? (
            <p className="text-sm text-muted-foreground">
              No GPU devices found (expects PVE PCI resource mappings declared in the provider's
              GPU mappings config).
            </p>
          ) : (
            <div className="space-y-6">
              {(capQ.data ?? []).map((r) => (
                <div key={r.region} className="space-y-2">
                  <p className="text-eyebrow">{r.region}</p>
                  <Table>
                    <TableHeader>
                      <TableRow>
                        <TableHead>GPU model</TableHead>
                        <TableHead className="text-right">In use</TableHead>
                        <TableHead className="text-right">Free</TableHead>
                        <TableHead className="text-right">Total</TableHead>
                        <TableHead className="w-48">Usage</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {r.gpus.map((g) => (
                        <TableRow key={g.name}>
                          <TableCell className="font-mono text-xs">{g.name}</TableCell>
                          <TableCell className="text-right tabular-nums">{g.inUse}</TableCell>
                          <TableCell className="text-right tabular-nums">{g.total - g.inUse}</TableCell>
                          <TableCell className="text-right tabular-nums">{g.total}</TableCell>
                          <TableCell>
                            <div className="h-2 w-full bg-muted">
                              <div
                                className="h-2 bg-primary"
                                style={{ width: `${g.total ? Math.round((g.inUse / g.total) * 100) : 0}%` }}
                              />
                            </div>
                          </TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>
      <GpuCards id={id} regions={capQ.data ?? []} />
      <Card>
        <CardHeader>
          <CardTitle className="text-eyebrow">Unpriced flavors</CardTitle>
        </CardHeader>
        <CardContent>
          {unpricedQ.isLoading ? (
            <Skeleton className="h-16" />
          ) : (unpricedQ.data ?? []).length === 0 ? (
            <p className="text-sm text-muted-foreground">Every live flavor matches at least one enabled public price rule.</p>
          ) : (
            <div className="space-y-3">
              <p className="text-sm text-destructive">
                These flavors have a pricing gap — "no rule" bills the whole server ZERO,
                "no gpu rule" bills the GPU devices ZERO (only CPU/RAM rules match).
              </p>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>Flavor</TableHead>
                    <TableHead>Region</TableHead>
                    <TableHead>GPU</TableHead>
                    <TableHead>Gap</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {(unpricedQ.data ?? []).map((f) => (
                    <TableRow key={`${f.region}-${f.id}`}>
                      <TableCell>{f.name}</TableCell>
                      <TableCell>{f.region}</TableCell>
                      <TableCell className="font-mono text-xs">
                        {f.gpuModel ? `${f.gpuModel} × ${f.gpuCount}` : "—"}
                      </TableCell>
                      <TableCell className="text-xs text-destructive">{f.reason ?? "no rule"}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  )
}

// ── 8. Advanced (delete provider) ───────────────────────────────────────────────
function AdvancedTab({ id }: { id: string }) {
  const navigate = useNavigate()
  const [confirm, setConfirm] = useState(false)
  const del = useMutation({
    mutationFn: () => apiFetch(`/admin/service/${id}`, { method: "DELETE" }),
    onSuccess: () => {
      toast.success("Cloud provider deleted")
      navigate("/system/cloud-providers")
    },
    onError: (e) => toast.error(errMsg(e)),
  })
  return (
    <div className="space-y-4">
      <Card className="border-destructive/40">
        <CardHeader>
          <CardTitle className="text-eyebrow text-destructive">Danger zone</CardTitle>
        </CardHeader>
        <CardContent className="space-y-3">
          <p className="text-sm text-muted-foreground">
            Delete this cloud provider. Fails if any project, user or cloud resource still uses it.
          </p>
          {confirm ? (
            <div className="flex items-center gap-3">
              <Button variant="destructive" onClick={() => del.mutate()} disabled={del.isPending}>
                <Trash2 className="size-4" />
                {del.isPending ? "Deleting…" : "Confirm delete"}
              </Button>
              <Button variant="outline" onClick={() => setConfirm(false)}>
                Cancel
              </Button>
            </div>
          ) : (
            <Button variant="destructive" onClick={() => setConfirm(true)}>
              <Trash2 className="size-4" />
              Delete cloud provider
            </Button>
          )}
        </CardContent>
      </Card>
    </div>
  )
}

// ── 8b. Metrics (usage source for traffic billing: pve | prometheus | none) ──────────
type MetricsTestResp = { ok: boolean; error?: string; trafficSeries?: number; monthStartSeries?: number; warnings?: string[] }
function MetricsTab({ id, provider }: TabProps) {
  const stored = asObj(asObj((provider.config as Obj)?.metrics))
  const prom = asObj(stored.prometheus)
  const [source, setSource] = useState(String(stored.source ?? (asObj(provider.config as Obj).provider === "proxmox" ? "pve" : "none")))
  const [url, setUrl] = useState(String(prom.url ?? ""))
  const [schema, setSchema] = useState(String(prom.schema ?? "libvirt-exporter"))
  const [headersText, setHeadersText] = useState(JSON.stringify(asObj(prom.headers), null, 2))
  const [basicUser, setBasicUser] = useState(String(prom.basicUser ?? ""))
  const [basicPassword, setBasicPassword] = useState("")
  const [bearerToken, setBearerToken] = useState("")
  const [insecureTls, setInsecureTls] = useState(prom.insecureTls === true)
  const [caCert, setCaCert] = useState(String(prom.caCert ?? ""))
  const [timeoutSeconds, setTimeoutSeconds] = useState(String(prom.timeoutSeconds ?? ""))
  const save = useEsSave(id, () => {
    setBasicPassword("")
    setBearerToken("")
  })
  const test = useMutation({
    mutationFn: () => apiFetch<MetricsTestResp>(`/admin/service/${id}/metrics-test`, { method: "POST" }),
    onError: (e) => toast.error(errMsg(e)),
  })
  const submit = () => {
    const body: Obj = { source }
    // Only send the prometheus block when prometheus is the selected source: the backend
    // merges config, so a source-only toggle must not re-validate (or clobber) the stored
    // connection config — a stale URL would otherwise block switching away.
    if (source === "prometheus") {
      let headers: Obj = {}
      if (headersText.trim() !== "" && headersText.trim() !== "{}") {
        let parsed: unknown
        try {
          parsed = JSON.parse(headersText)
        } catch {
          toast.error("Headers must be a JSON object, e.g. {\"X-Scope-OrgID\": \"tenant\"}")
          return
        }
        if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
          toast.error("Headers must be a JSON object, e.g. {\"X-Scope-OrgID\": \"tenant\"}")
          return
        }
        for (const v of Object.values(parsed)) {
          if (typeof v !== "string") {
            toast.error("Header values must all be strings")
            return
          }
        }
        headers = parsed as Obj
      }
      const timeout = timeoutSeconds.trim() === "" ? 0 : Number(timeoutSeconds)
      if (!Number.isInteger(timeout) || timeout < 0) {
        toast.error("Timeout must be a whole number of seconds (0 = default)")
        return
      }
      body.prometheus = {
        url,
        schema,
        headers,
        basicUser,
        insecureTls,
        caCert,
        timeoutSeconds: timeout,
      }
    }
    // Credential fields are only visible for the prometheus source — never apply leftover
    // typed-but-hidden values on a none save (invisible side effects on secrets).
    if (source === "prometheus" && (basicPassword || bearerToken)) {
      body.prometheusAuth = { basicPassword, bearerToken }
    }
    save.mutate({ path: `/admin/service/${id}/metrics-config`, body })
  }
  const r = test.data
  return (
    <div className="space-y-4">
      <Card>
        <CardHeader>
          <CardTitle className="text-eyebrow">Usage metrics source</CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          <p className="text-sm text-muted-foreground">
            Where the hourly traffic-billing job reads per-instance network usage from: a Prometheus-compatible
            endpoint (Prometheus, Mimir, VictoriaMetrics, Thanos), or &quot;None&quot; (the default) to disable usage
            ingestion for this provider.
          </p>
          <div className="grid max-w-xs gap-2">
            <Label htmlFor="mx-source">Source</Label>
            <Select value={source} onValueChange={setSource}>
              <SelectTrigger id="mx-source">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="pve">Proxmox NIC counters (public NICs, Proxmox default)</SelectItem>
                <SelectItem value="none">None (disable usage metrics)</SelectItem>
                <SelectItem value="prometheus">Prometheus-compatible</SelectItem>
              </SelectContent>
            </Select>
          </div>
          {source === "prometheus" && (
            <>
              <div className="grid gap-2">
                <Label htmlFor="mx-url">Endpoint URL (base up to /api/v1)</Label>
                <Input
                  id="mx-url"
                  className="font-mono"
                  value={url}
                  onChange={(e) => setUrl(e.target.value)}
                  placeholder="https://mimir.example/prometheus"
                />
                <p className="text-xs text-muted-foreground">
                  Mimir: append <code>/prometheus</code>. VictoriaMetrics cluster:{" "}
                  <code>/select/&lt;tenant&gt;/prometheus</code>. Vanilla Prometheus/Thanos: plain host:port.
                </p>
              </div>
              <div className="grid max-w-md gap-2">
                <Label htmlFor="mx-schema">Metric schema</Label>
                <Select value={schema} onValueChange={setSchema}>
                  <SelectTrigger id="mx-schema">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {/* TODO(P5): prometheus-pve-exporter schema — libvirt-exporter is a legacy layout that
                        cannot match a PVE VM yet. */}
                    <SelectItem value="libvirt-exporter">libvirt-exporter (legacy layout — no Proxmox schema yet)</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="grid gap-2">
                <Label htmlFor="mx-headers">Extra headers (JSON object; e.g. Mimir tenant)</Label>
                <Textarea
                  id="mx-headers"
                  rows={3}
                  value={headersText}
                  onChange={(e) => setHeadersText(e.target.value)}
                  className="font-mono text-xs"
                  placeholder='{"X-Scope-OrgID": "tenant-a"}'
                />
              </div>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                <div className="grid gap-1">
                  <Label htmlFor="mx-user" className="text-xs">Basic auth user</Label>
                  <Input id="mx-user" value={basicUser} onChange={(e) => setBasicUser(e.target.value)} autoComplete="off" />
                </div>
                <div className="grid gap-1">
                  <Label htmlFor="mx-pass" className="text-xs">Basic auth password (blank keeps, &quot;-&quot; clears)</Label>
                  <Input
                    id="mx-pass"
                    type="password"
                    value={basicPassword}
                    onChange={(e) => setBasicPassword(e.target.value)}
                    autoComplete="off"
                  />
                </div>
                <div className="grid gap-1">
                  <Label htmlFor="mx-token" className="text-xs">Bearer token (blank keeps, &quot;-&quot; clears)</Label>
                  <Input
                    id="mx-token"
                    type="password"
                    value={bearerToken}
                    onChange={(e) => setBearerToken(e.target.value)}
                    autoComplete="off"
                  />
                </div>
              </div>
              <div className="flex items-center gap-3">
                <Switch id="mx-insecure" checked={insecureTls} onCheckedChange={setInsecureTls} />
                <Label htmlFor="mx-insecure">Skip TLS verification (insecure)</Label>
              </div>
              <div className="grid grid-cols-1 gap-2">
                <Label htmlFor="mx-ca">Custom CA bundle (PEM, optional)</Label>
                <Textarea
                  id="mx-ca"
                  rows={3}
                  value={caCert}
                  onChange={(e) => setCaCert(e.target.value)}
                  className="font-mono text-xs"
                />
              </div>
              <div className="grid max-w-xs gap-2">
                <Label htmlFor="mx-timeout">Query timeout (seconds, 0 = default 30)</Label>
                <Input id="mx-timeout" type="number" value={timeoutSeconds} onChange={(e) => setTimeoutSeconds(e.target.value)} />
              </div>
            </>
          )}
          <div className="flex flex-wrap items-center gap-3">
            <Button onClick={submit} disabled={save.isPending}>
              {save.isPending ? "Saving…" : "Save metrics config"}
            </Button>
            {source === "prometheus" && (
              <Button
                variant="outline"
                onClick={() => test.mutate()}
                disabled={test.isPending || stored.source !== "prometheus"}
              >
                {test.isPending ? "Testing…" : "Test connection"}
              </Button>
            )}
            {source === "prometheus" && stored.source !== "prometheus" && (
              <span className="text-xs text-muted-foreground">Save the config first — the probe tests the stored settings.</span>
            )}
          </div>
          {r && (
            <div className="space-y-1 text-sm">
              {r.ok ? (
                <p>
                  Connected — {r.trafficSeries ?? 0} traffic series (last hour), {r.monthStartSeries ?? 0} at month
                  start.
                </p>
              ) : (
                <p className="text-destructive">Probe failed: {r.error}</p>
              )}
              {(r.warnings ?? []).map((w) => (
                <p key={w} className="text-destructive">
                  ⚠ {w}
                </p>
              ))}
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  )
}

// ── page ─────────────────────────────────────────────────────────────────────
const TAB_DEFS = [
  { v: "connection", label: "Connection" },
  { v: "storage", label: "Storage" },
  { v: "services", label: "Services" },
  { v: "configuration", label: "Configuration" },
  { v: "quota", label: "Quota" },
  { v: "gpu", label: "GPU" },
  { v: "metrics", label: "Metrics" },
  { v: "projects", label: "Projects" },
  { v: "advanced", label: "Advanced" },
]

// A Proxmox VE provider gets every tab (network/storage-profile/template/GPU config blocks live on
// Connection; Storage shows the detected capabilities).
const PROXMOX_TAB_KEYS = new Set(TAB_DEFS.map((t) => t.v))

// ceph-s3, kamaji and dbaas serve one service each (object store / managed Kubernetes / managed
// databases) — quota, features, GPUs and metrics have nothing to configure there, so they get the
// trimmed set (connection = endpoint/kubeconfig/chart pin, services = the toggle, configuration). Every provider
// gets Projects (attach policy for new projects + bulk attach to existing ones).
const BASE_TAB_KEYS = new Set(["connection", "services", "configuration", "projects"])

const crumbs = (label: string) => (
  <Breadcrumb>
    <BreadcrumbList>
      <BreadcrumbItem>
        <BreadcrumbLink asChild>
          <Link to="/system/cloud-providers">Cloud providers</Link>
        </BreadcrumbLink>
      </BreadcrumbItem>
      <BreadcrumbSeparator />
      <BreadcrumbItem>
        <BreadcrumbPage>{label}</BreadcrumbPage>
      </BreadcrumbItem>
    </BreadcrumbList>
  </Breadcrumb>
)

export default function CloudProviderDetailPage() {
  const { id = "" } = useParams()
  const { data, isLoading, error } = useAdminGet<CloudProvider>(`/admin/service/${id}`)

  if (isLoading) {
    return (
      <>
        <PageHeader title="Cloud provider" eyebrow="System" breadcrumb={crumbs(id)} />
        <Skeleton className="h-64" />
      </>
    )
  }
  if (error || !data) {
    return (
      <>
        <PageHeader title="Cloud provider" eyebrow="System" breadcrumb={crumbs(id)} />
        <Note>{(error as Error | undefined)?.message ?? "Failed to load cloud provider."}</Note>
      </>
    )
  }
  const p = data
  const tabKeys = p.config?.provider === "proxmox" ? PROXMOX_TAB_KEYS : BASE_TAB_KEYS
  const tabs = TAB_DEFS.filter((t) => tabKeys.has(t.v))

  return (
    <>
      <PageHeader
        title={p.name ?? id}
        eyebrow="System"
        breadcrumb={crumbs(p.name ?? id)}
        description={`${p.type ?? "CLOUD"} provider ${id}`}
        actions={<StatusBadge status={p.status} />}
      />
      {p.provisionError ? (
        <p role="alert" className="mb-4 border border-destructive/40 p-3 text-sm text-destructive">
          Project <span className="font-mono">{p.provisionError.projectId}</span> could not be provisioned on this
          provider: {p.provisionError.message}. It tries again when it is next opened, and this clears when one
          succeeds.
        </p>
      ) : null}
      {p.config?.firewallEnforced?.ok === false ? (
        <p role="alert" className="mb-4 rounded-md border border-destructive/40 p-3 text-sm text-destructive">
          The firewall of this site is not enforcing: {p.config.firewallEnforced.reason ?? "no reason was recorded"}.
          Tenants see a warning on their servers and security groups. Read by the services sync
          {p.config.firewallEnforced.at ? ` at ${new Date(p.config.firewallEnforced.at).toLocaleString()}` : ""}; this
          clears on the first sync after the site enforces again.
        </p>
      ) : null}
      {p.config?.networkChanges?.ok === false ? (
        <p role="alert" className="mb-4 rounded-md border border-destructive/40 p-3 text-sm break-words text-destructive">
          Network changes are paused on this site: {p.config.networkChanges.reason ?? "no reason was recorded"}. Tenants
          cannot create, change or delete networks until this is repaired; running servers, clusters and databases are not touched.
          Read by the services sync{p.config.networkChanges.at ? ` at ${new Date(p.config.networkChanges.at).toLocaleString()}` : ""}.
          After the repair the next network change goes through, and this clears on the next sync.{" "}
          <span className="font-mono">config.network.applyGuard: "off"</span> switches the pause off.
        </p>
      ) : null}
      {p.config?.tenantPath?.ok === false ? (
        <p role="alert" className="mb-4 rounded-md border border-destructive/40 p-3 text-sm break-words text-destructive">
          Tenants may be cut off from the platform: {p.config.tenantPath.reason ?? "no reason was recorded"}.
          {p.config.tenantPath.at ? ` Last looked at ${new Date(p.config.tenantPath.at).toLocaleString()}.` : ""} While this
          provider is enabled, ProxCloud looks every minute. This clears when a worker on each of these nodes reports again, or when no
          worker is left there.
        </p>
      ) : null}
      {p.config?.firewallEnforced?.warning ? (
        <p role="status" className="mb-4 rounded-md border border-amber-500/50 bg-amber-500/5 p-3 text-sm break-words">
          Proxmox skips a rule of this product: {p.config.firewallEnforced.warning}. Every such rule only allows
          traffic, so it allows nothing until the set is there again; this clears on the first sync after that.
        </p>
      ) : null}
      {p.meteringWaits?.length ? (
        <div role="status" className="mb-4 rounded-md border border-warning/50 bg-warning/5 p-3 text-sm">
          <p>
            The servers of these projects cannot be verified in Proxmox now. Each is billed at its last known state for 30
            minutes, then not billed until it can be verified again. Other projects are not affected. To end the wait,
            clear the cause named here: bring the node back, unlock a VM whose lock no running task holds, or end a
            pending change of a server: stop the server (start it if it is off) to apply it, or revert it in Proxmox.
          </p>
          <ul className="mt-2 space-y-1">
            {p.meteringWaits.map((w) => (
              <li key={w.projectId} className="break-words">
                {w.project || w.projectId} (<span className="font-mono">{w.projectId}</span>):{" "}
                {w.billingStopped ? "billing stopped" : "still billed"}, last verified {new Date(w.lastOkAt).toLocaleString()}. {w.reason}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      {p.configNotes?.length ? (
        <ul aria-label="Notes on this provider's settings" className="mb-4 space-y-1 border border-warning/50 bg-warning/5 p-3 text-sm">
          {p.configNotes.map((n) => <li key={n} className="break-words">{n}</li>)}
        </ul>
      ) : null}
      <Tabs defaultValue="connection">
        <div className="-mx-1 overflow-x-auto px-1 pb-1">
          <TabsList className="w-max">
            {tabs.map((t) => (
              <TabsTrigger key={t.v} value={t.v}>
                {t.label}
              </TabsTrigger>
            ))}
          </TabsList>
        </div>

        <TabsContent value="connection" className="mt-4">
          <ConnectionTab id={id} provider={p} />
        </TabsContent>
        <TabsContent value="storage" className="mt-4">
          <StorageTab id={id} provider={p} />
        </TabsContent>
        <TabsContent value="services" className="mt-4">
          <ServicesTab id={id} provider={p} />
        </TabsContent>
        <TabsContent value="configuration" className="mt-4">
          <ConfigurationTab id={id} provider={p} />
        </TabsContent>
        <TabsContent value="quota" className="mt-4 space-y-4">
          <QuotaTab id={id} provider={p} />
          <FirewallFileCard id={id} />
        </TabsContent>
        <TabsContent value="gpu" className="mt-4">
          <GpuTab id={id} />
        </TabsContent>
        <TabsContent value="metrics" className="mt-4">
          <MetricsTab id={id} provider={p} />
        </TabsContent>
        <TabsContent value="projects" className="mt-4">
          <ProviderProjectsTab id={id} provider={p} />
        </TabsContent>
        <TabsContent value="advanced" className="mt-4">
          <AdvancedTab id={id} />
        </TabsContent>
      </Tabs>
    </>
  )
}
