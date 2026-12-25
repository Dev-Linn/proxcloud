// Managed Kubernetes (kamaji provider) — list/create/manage clusters. The cloud scope for
// cluster CRUD is a KAMAJI location (the create wizard offers a picker when the project has
// more than one); the flavor picker for node groups reads the project's Proxmox (compute)
// service and mirrors CreateServerPage's flavor gating:
// quota + region GPU capacity + no ephemeral/swap flavors + the admin's kubernetesFlavorIds
// allowlist. Actions map to Go cloud_kamaji.go: create/delete + GET_KUBECONFIG / UPGRADE /
// SET_NODE_GROUPS / SET_HA / SET_FIXED_NODES_ANNOUNCE / SET_OIDC / GET_LOAD_BALANCER / RELEASE_LOAD_BALANCER_ADDRESS / ENABLE_BLOCK_VOLUMES.
import { useCallback, useMemo, useState } from "react"
import { Link, useNavigate, useParams } from "react-router-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import type { ColumnDef } from "@tanstack/react-table"
import { toast } from "sonner"
import { AlertTriangle, ArrowLeft, Boxes, CheckCircle2, Circle, Download, Loader2, MoreHorizontal, Plus, RefreshCw, Settings2, Trash2 } from "lucide-react"
import { PageHeader } from "@/components/layout/PageHeader"
import { DataTable } from "@/components/data-table"
import { sortableHeader } from "@/components/data-table-headers"
import { EmptyState } from "@/components/empty-state"
import { StatusBadge } from "@/components/status-badge"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { ApiError, apiFetch, type CloudScope } from "@/lib/api"
import { fmtMiB, fmtMoney, timeAgo } from "@/lib/format"
import {
  useCloudList, useCloudScope, useLocations, useProject, useProjectGpuCapacity, useProjectId, useProjectQuota, useProjectServices,
} from "@/lib/hooks"
import { gpuCapacityViolations, serverQuotaViolations } from "@/lib/quota"
import type { CloudResource, Location, ProjectService, QuotaMetric } from "@/lib/types"
import { isPrivateNetwork, networkName } from "../network/networkFields"
import { ApplianceList, type ClusterCertificate, ClusterServices, type Health, type LB } from "../network/LoadBalancersPage"
import { type BillingResource, monthlyPrice, priceError, serverName, serverStatus, serverIPs, usePricePreview } from "../servers/serverFields"

type Cluster = Record<string, any>
type BlockVolumes = ProjectService["kubernetesBlockVolumes"]
type HAOffer = ProjectService["kubernetesHA"]
type NodeGroupRow = {
  name: string
  flavorId: string
  variant: string // curated image-variant name ("" = the version's default image)
  count: string
  autoscale: boolean
  min: string
  max: string
  rootDisk: string // GiB — nodes always boot from a volume, see DEFAULT_ROOT_DISK_GIB
  labels: string // "k=v,k2=v2"
  taints: string // "key=val:NoSchedule,…"
  // How many hosts run this group's workers now (existing groups only; never sent). For an autoscaled group the most
  // it can be: where its nodes above the minimum run is not in the row.
  hostsInUse?: number
}
// LIST_FLAVORS rows come back in the same shape CreateServerPage consumes: the Proxmox flavor
// catalog entry nested under `data`, with its id mirrored as `externalId`.
type Flavor = {
  externalId?: string
  data?: {
    id?: string
    name?: string
    vcpus?: number
    ram?: number
    disk?: number
    ephemeral?: number
    swap?: number
    extra_specs?: Record<string, unknown>
  }
}
// What the node-group flavor Select renders — precomputed at page level so the create wizard
// and the manage sheet share identical filtering/gating.
type FlavorOption = {
  id: string
  name: string
  spec?: string // "4 vCPU · 8 GiB RAM"
  blocked?: boolean // exceeds project quota or region GPU capacity — must not be picked
}
// A pickable cluster network: one of the project's own networks.
type NetworkOption = {
  id: string
  name: string
  // The network is listed with DHCP, and a cluster's nodes get fixed addresses. This is the form's guess from the stored
  // row (zone DHCP and a subnet range together, possibly stale); the server decides, on the zone alone.
  dhcp: boolean
}

type OidcDraft = {
  issuerUrl: string
  clientId: string
  usernameClaim: string
  usernamePrefix: string
  groupsClaim: string
  groupsPrefix: string
}
const emptyOidc: OidcDraft = {
  issuerUrl: "", clientId: "", usernameClaim: "", usernamePrefix: "", groupsClaim: "", groupsPrefix: "",
}

// Trimmed, empty-free OIDC payload — `{}` (absent issuerUrl) means "disable OIDC" server-side.
function oidcToBody(o: OidcDraft): Record<string, string> {
  return Object.fromEntries(
    Object.entries(o)
      .map(([k, v]) => [k, v.trim()])
      .filter(([, v]) => v !== ""),
  )
}

// Node images are bigger than most flavors' local disk, so a node group's root disk size is
// explicit. The backend applies the provider's own default when this is left empty;
// this is only the number the form starts on.
const DEFAULT_ROOT_DISK_GIB = "30"

const emptyGroup: NodeGroupRow = {
  name: "workers", flavorId: "", variant: "", count: "1", autoscale: false, min: "1", max: "5",
  rootDisk: DEFAULT_ROOT_DISK_GIB, labels: "", taints: "",
}

// Curated add-on menu — keys mirror the backend's kamaji.ClusterAddons (an unknown key is a 400).
// `on` is the default state, kept in line with the chart's own defaults.
const ADDONS = [
  { key: "metricsServer", label: "Metrics Server", hint: "kubectl top and autoscaling (HPA) metrics", on: true },
  { key: "certManager", label: "cert-manager", hint: "TLS certificates from Let's Encrypt or private CAs", on: false },
  { key: "nginxGatewayFabric", label: "NGINX Gateway Fabric", hint: "Gateway API controller and nginx GatewayClass; create Gateway/HTTPRoute and TLS listeners separately. Where the platform's load balancer serves the cluster, each Gateway takes a public address, billed", on: false },
] as const
const defaultAddons = () => Object.fromEntries(ADDONS.map((a) => [a.key, a.on])) as Record<string, boolean>
const chartAtLeast = (version: string, minMinor: number, minPatch: number) => {
  const match = /^v?(\d+)\.(\d+)\.(\d+)(?:[-+].*)?$/.exec(version)
  if (!match) return false
  const [, major, minor, patch] = match.map(Number)
  return major > 0 || minor > minMinor || (minor === minMinor && patch >= minPatch)
}
const gatewayFabricChartSupported = (pin: string) => chartAtLeast(pin, 1, 10)
const gatewayFabricKubernetesSupported = (version: string) => {
  const match = /^v?1\.(\d+)(?:\.\d+)?$/.exec(version)
  return !!match && Number(match[1]) >= 32
}

function cluster(r: CloudResource): Cluster {
  return (r.data?.cluster as Cluster) ?? {}
}

// clusterBusy — "the platform is actively working on it". Deliberately NOT status !== READY:
// a permanently DEGRADED/SUSPENDED cluster (dead node, stuck addon) is broken, not in
// progress — treating it as busy would poll the management cluster forever and show a
// "working on it" checklist over a cluster nobody is working on.
function clusterBusy(c: Cluster): boolean {
  const status = String(c.status ?? "")
  return status === "PENDING" || status === "PROGRESSING" || String(c.sync_status ?? "") === "Progressing"
}

// Why a node group or the control plane is not there yet: the reason codes the status sync stores
// (docs/managed-k8s.md, "Provisioning status"). The texts live here; the API carries codes only.
// machineNames: the machines of the group that need attention (at most five), the ones Replace is offered on.
type Progress = { code?: string; since?: string; machines?: number; attention?: boolean; machineNames?: string[] }
const PROGRESS_TEXT: Record<string, string> = {
  provider_access_refused: "The platform cannot reach the virtualization provider. Contact the operator.",
  no_capacity:
    "The host has no free capacity for this machine, and it is not retried. Reduce the count or pick a smaller flavor; to retry, reduce the count by one and raise it again.",
  vm_create_failed:
    "Creating the virtual machine failed and is not retried. Reduce the count by one and raise it again, or delete and recreate the cluster.",
  vm_create_retrying: "Creating the virtual machine failed; retrying automatically.",
  waiting_control_plane: "Waiting for the control plane.",
  creating_vm: "Creating the virtual machine.",
  starting_vm: "Starting the virtual machine.",
  not_joined: "The machine runs but has not joined the cluster yet.",
  node_not_ready: "The node joined but is not Ready. Check it with kubectl.",
  provisioning: "Preparing the machine.",
  control_plane_stalled: "The control plane is taking longer than expected. Wait, delete and recreate, or contact the operator.",
}
// After its bound a machine that has not joined will not join: kubeadm runs once. The cause is not read (the code is
// the Machine's phase), so the text names the likely one: the endpoint, on a path the tenant can neither see nor repair.
const NOT_JOINED_ATTENTION =
  "The machine runs but has not joined the cluster: most likely it could not reach the cluster's endpoint. Contact the operator, who can read the join error of the machine and check the path from your network to the endpoint. A machine that failed to join does not try again by itself: once the cause is repaired, use Replace on that machine, next to this node group's status in the table of node groups or in the list of instances below. It makes a new machine in its place and keeps the node count."
// An autoscaled group has no count to reduce: above its minimum the autoscaler takes a machine that failed away itself.
const AUTOSCALED_FAILED =
  "Above the group's minimum the autoscaler removes this machine within about 25 minutes and tries again later. If it stays, pick a smaller flavor or contact the operator."
const AUTOSCALED_TEXT: Record<string, string> = {
  no_capacity: `The host has no free capacity for this machine. ${AUTOSCALED_FAILED}`,
  vm_create_failed: `Creating the virtual machine failed. ${AUTOSCALED_FAILED}`,
}
const progressText = (p?: Progress, autoscale = false) =>
  p?.code === "not_joined" && p.attention ? NOT_JOINED_ATTENTION
    : ((autoscale && AUTOSCALED_TEXT[p?.code ?? ""]) || (PROGRESS_TEXT[p?.code ?? ""] ?? PROGRESS_TEXT.provisioning))
function sinceText(since?: string): string {
  const t = since ? Date.parse(since) : NaN
  if (Number.isNaN(t)) return ""
  const min = Math.max(0, Math.round((Date.now() - t) / 60000))
  return min < 120 ? `since ${min} min` : `since ${Math.round(min / 60)} h`
}
const groupProgress = (g: Cluster) => g.progress as Progress | undefined
// Needs attention: the control plane or a node group made no progress for a bounded time, or
// hit an error that is not retried. Not a terminal state: the sync clears it when it recovers.
function clusterAttention(c: Cluster): boolean {
  return !!c.attention || ((c.node_groups as Cluster[]) ?? []).some((g) => groupProgress(g)?.attention)
}
function AttentionBadge() {
  return (
    <Badge variant="outline" className="whitespace-nowrap border-warning/50 bg-warning/10 text-warning-text">
      <AlertTriangle className="size-3" /> Needs attention
    </Badge>
  )
}
// The control plane replicas asked for do not all exist yet: until they do, it still stops with one machine. A row from
// before the live count says nothing about it.
const replicasMissing = (c: Cluster) => Number(c.cp_replicas_live) < Number(c.cp_replicas)
// Poll while the platform works on a cluster. One that needs attention is waiting for a person,
// so it is read once a minute instead of every 15 s (see clusterBusy).
// An autoscaled group changes its size on its own, so its cluster is read once a minute as well.
function clusterPollMs(clusters: Cluster[]): number | false {
  if (clusters.some((c) => clusterBusy(c) && !clusterAttention(c))) return 15000
  // So is one whose control plane replicas do not all exist: ArgoCD can call it healthy before the change is on it.
  const autoscaled = (c: Cluster) => ((c.node_groups as Cluster[]) ?? []).some((g) => g.autoscale === true)
  return clusters.some((c) => clusterAttention(c) || autoscaled(c) || replicasMissing(c)) ? 60000 : false
}

// Stable key for a location picker — the API array order is not stable, so never key by index.
const locKeyOf = (l: Location) => `${l.serviceId ?? ""}::${l.region ?? ""}`

// Newest-first semver sort for the curated version list.
function sortVersions(vs: string[]): string[] {
  const parts = (v: string) => v.split(".").map((n) => Number(n) || 0)
  return [...vs].sort((a, b) => {
    const pa = parts(a), pb = parts(b)
    for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
      if ((pb[i] ?? 0) !== (pa[i] ?? 0)) return (pb[i] ?? 0) - (pa[i] ?? 0)
    }
    return 0
  })
}

function parseVersion(v: string): [number, number, number] {
  const p = v.trim().replace(/^v/i, "").split(".").map((n) => Number(n) || 0)
  return [p[0] ?? 0, p[1] ?? 0, p[2] ?? 0]
}

// Mirrors the server's UPGRADE validation: same major AND (same minor with a higher patch,
// OR exactly the next minor). Downgrades and jumps of two or more minors are rejected.
function isUpgradeTarget(current: string, target: string): boolean {
  if (!current.trim() || !target.trim() || current === target) return false
  const [cMaj, cMin, cPat] = parseVersion(current)
  const [tMaj, tMin, tPat] = parseVersion(target)
  if (tMaj !== cMaj) return false
  if (tMin === cMin) return tPat > cPat
  return tMin === cMin + 1
}

// Total desired worker capacity across node groups — fixed groups contribute `count`,
// autoscale groups their min–max range. Rendered as "n" when min === max, else "min–max (auto)":
// only an autoscaled group makes the two differ.
function desiredNodes(c: Cluster): { min: number; max: number } {
  let min = 0
  let max = 0
  for (const g of (c.node_groups as Cluster[]) ?? []) {
    if (g.autoscale === true) {
      min += Number(g.min) || 0
      max += Number(g.max) || 0
    } else {
      const n = Number(g.count ?? g.replicas) || 0
      min += n
      max += n
    }
  }
  return { min, max }
}

function parseLabels(s: string): Record<string, string> | undefined {
  const out: Record<string, string> = {}
  for (const term of s.split(",")) {
    const t = term.trim()
    if (!t) continue
    const eq = t.indexOf("=")
    if (eq <= 0) continue
    out[t.slice(0, eq)] = t.slice(eq + 1)
  }
  return Object.keys(out).length ? out : undefined
}

function groupsToData(groups: NodeGroupRow[]) {
  return groups.map((g) => ({
    name: g.name.trim(),
    flavorId: g.flavorId,
    ...(g.variant ? { imageVariant: g.variant } : {}),
    ...(g.autoscale
      ? { autoscale: true, min: Number(g.min), max: Number(g.max) }
      : { count: Number(g.count) }),
    ...(Number(g.rootDisk) > 0 ? { rootVolumeGiB: Number(g.rootDisk) } : {}),
    ...(parseLabels(g.labels) ? { labels: parseLabels(g.labels) } : {}),
    ...(g.taints.trim() ? { taints: g.taints.split(",").map((t) => t.trim()).filter(Boolean) } : {}),
  }))
}

// rowsToSyncGroups mirrors the sync payload's snake_case node_groups shape for the optimistic
// cache patch after SET_NODE_GROUPS (phase/ready counts are unknown until the next sync and
// are intentionally left out).
function rowsToSyncGroups(rows: NodeGroupRow[]): Cluster[] {
  return rows.map((g) => ({
    name: g.name.trim(),
    flavor_id: g.flavorId,
    ...(g.variant ? { image_variant: g.variant } : {}),
    // dataGroupsToRows falls back to 120 when this is absent — the patch must carry it, or
    // re-opening the editor before the next sync silently resizes every pool's root disk.
    ...(Number(g.rootDisk) > 0 ? { root_volume_gib: Number(g.rootDisk) } : {}),
    // An autoscaled group's count is its minimum; its replicas stay the live count, which the editor starts from
    // when autoscaling is switched off again before the next sync.
    ...(g.autoscale
      ? { autoscale: true, min: Number(g.min), max: Number(g.max), count: Number(g.min), replicas: Math.max(Number(g.count) || 0, Number(g.min)) }
      : { count: Number(g.count) }),
    ...(parseLabels(g.labels) ? { labels: parseLabels(g.labels) } : {}),
    ...(g.taints.trim() ? { taints: g.taints.split(",").map((t) => t.trim()).filter(Boolean) } : {}),
  }))
}

// The SET_OIDC request body is camelCase; the sync payload's cluster.oidc is snake_case.
const oidcSnakeKeys: Record<string, string> = {
  issuerUrl: "issuer_url",
  clientId: "client_id",
  usernameClaim: "username_claim",
  usernamePrefix: "username_prefix",
  groupsClaim: "groups_claim",
  groupsPrefix: "groups_prefix",
}
function oidcToSyncShape(oidc: Record<string, string>): Record<string, string> {
  return Object.fromEntries(Object.entries(oidc).map(([k, v]) => [oidcSnakeKeys[k] ?? k, v]))
}

// Why an autoscaled group's limits would be refused, in the server's words; "" when they are fine.
function limitsProblem(g: NodeGroupRow): string {
  if (!g.autoscale) return ""
  const [min, max] = [Number(g.min), Number(g.max)]
  if (!Number.isInteger(min) || min < 1) return "Min must be 1 or more."
  return Number.isInteger(max) && max >= min ? "" : "Max must be min or more."
}

function groupValid(g: NodeGroupRow): boolean {
  if (!g.name.trim() || !g.flavorId) return false
  // Mirrors the backend/chart rule: the group name becomes a Kubernetes object name.
  if (!/^[a-z][a-z0-9-]+[a-z0-9]$/.test(g.name.trim())) return false
  if (Number(g.rootDisk) < 1) return false
  if (g.autoscale) return !limitsProblem(g)
  return Number(g.count) >= 1
}

// groupHostsInUse — on how many hosts a node group's workers run: its placement when the platform
// stored one, else the even split over the hosts that hold its image. The placement of an autoscaled
// group is that of its minimum, so its live nodes can be on more hosts.
function groupHostsInUse(g: Cluster): number {
  const placed = Object.values((g.placement as Record<string, number>) ?? {}).filter((n) => Number(n) > 0).length
  if (placed && !g.autoscale) return placed
  const hosts = String(g.image_id ?? "").split(",").filter((p) => p.includes("=")).length
  return Math.max(placed, Math.min(hosts, Number((g.autoscale ? g.replicas : g.count) ?? 0)))
}

// dataGroupsToRows prefills the edit dialog from the cached cluster payload (snake_case sync shape).
// Every field the editor can send has to come back here — SET_NODE_GROUPS is a full replace, so a
// field displayed empty but actually set would be silently wiped on save.
// The hidden half of each group is filled too, for the Autoscale switch: switched off, a group starts from its live
// count, so that applying it removes no node; switched on, from its count as the minimum, for the same reason.

function dataGroupsToRows(c: Cluster): NodeGroupRow[] {
  const groups = (c.node_groups as Cluster[]) ?? []
  if (!groups.length) return [{ ...emptyGroup }]
  return groups.map((g) => ({
    name: String(g.name ?? ""),
    flavorId: String(g.flavor_id ?? ""),
    variant: String(g.image_variant ?? ""),
    count: String((g.autoscale && Number(g.replicas)) || (g.count ?? 1)),
    autoscale: g.autoscale === true,
    min: String(Number(g.min) || (g.count ?? 1)),
    max: String(Number(g.max) || Math.max(5, Number(g.count ?? 1))),
    rootDisk: String(g.root_volume_gib ?? DEFAULT_ROOT_DISK_GIB),
    labels: Object.entries((g.labels as Record<string, string>) ?? {})
      .map(([k, v]) => `${k}=${v}`)
      .join(","),
    taints: ((g.taints as string[]) ?? []).map(String).join(","),
    hostsInUse: groupHostsInUse(g),
  }))
}

// useKubernetesData is the shared data layer of the cluster LIST page and the per-cluster
// DETAIL page: kamaji locations/scopes, the (live read-through) cluster list query, curated
// version/variant lookups, flavor options, and the optimistic cache patch.
function useKubernetesData(pid: string) {
  const qc = useQueryClient()
  const locations = useLocations(pid)
  const services = useProjectServices(pid)
  const project = useProject(pid).project

  // Cluster CRUD scope = a kamaji location; flavors come from the Proxmox service.
  const kLocs = useMemo(
    () => (locations.data ?? []).filter((l) => l.provider === "kamaji" && l.serviceId && l.region),
    [locations.data],
  )
  const kLoc = kLocs[0]
  const computeLoc = locations.data?.find((l) => l.provider === "proxmox")
  const kScope: CloudScope | undefined = kLoc?.serviceId && kLoc?.region ? { serviceId: kLoc.serviceId, region: kLoc.region } : undefined
  const computeScope: CloudScope | undefined = computeLoc?.serviceId && computeLoc?.region ? { serviceId: computeLoc.serviceId, region: computeLoc.region } : undefined

  // Curated versions live on the kamaji service DTO — per service, so per selected location.
  const versionsFor = useCallback(
    (serviceId?: string) =>
      sortVersions((services.data?.find((s) => s.id === serviceId)?.kubernetesVersions ?? []).filter(Boolean)),
    [services.data],
  )

  // Curated image-variant names for (service, version) — the node-group image picker feed.
  const variantsFor = useCallback(
    (serviceId: string | undefined, version: string) =>
      (services.data?.find((s) => s.id === serviceId)?.kubernetesImageVariants?.[version] ?? []).filter(Boolean),
    [services.data],
  )

  // The provider's pinned platform (chart) version — a cluster behind it gets the opt-in
  // "Apply platform update" offer on its detail page.
  const platformVersionFor = useCallback(
    (serviceId?: string) => String(services.data?.find((s) => s.id === serviceId)?.kubernetesPlatformVersion ?? ""),
    [services.data],
  )

  // Whether clusters of the location get block volumes (absent: the API does not say, and nothing is claimed).
  const blockVolumesFor = useCallback(
    (serviceId?: string) => services.data?.find((s) => s.id === serviceId)?.kubernetesBlockVolumes,
    [services.data],
  )

  // Whether clusters of the location may have three control plane replicas (absent: an API that does not take SET_HA).
  const haFor = useCallback(
    (serviceId?: string) => services.data?.find((s) => s.id === serviceId)?.kubernetesHA,
    [services.data],
  )

  // A cached cluster row records the kamaji service it lives on (serviceId/region on the
  // resource DTO). With several kamaji locations attached, the ROW's own service — not
  // whichever location happens to be first — must resolve the curated versions, the flavor
  // allowlist and the x-service-id scope for actions; rows synced before those fields
  // existed fall back to the first location.
  const rowServiceId = useCallback(
    (r: CloudResource) => r.serviceId || kLoc?.serviceId,
    [kLoc?.serviceId],
  )
  const rowScope = useCallback(
    (r: CloudResource): CloudScope | undefined => {
      const serviceId = r.serviceId || kLoc?.serviceId
      const region = r.region || kLocs.find((l) => l.serviceId === serviceId)?.region
      return serviceId && region ? { serviceId, region } : undefined
    },
    [kLoc?.serviceId, kLocs],
  )

  const clusters = useQuery({
    queryKey: ["cloud", pid, "KUBERNETES_CLUSTER"],
    queryFn: () =>
      apiFetch<CloudResource[]>(`/project/${pid}/resource?type=KUBERNETES_CLUSTER`, { method: "POST", cloud: kScope }),
    enabled: !!pid && !!kScope,
    // While anything is provisioning/rolling, poll — the list is a live read-through off the
    // management cluster, so each tick reflects real progress. Quiet (and broken-but-stable)
    // clusters stop the polling.
    refetchInterval: (query) => clusterPollMs((query.state.data ?? []).map(cluster)),
  })
  const flavors = useQuery({
    queryKey: ["bulk-action", pid, "LIST_FLAVORS", computeScope?.serviceId],
    queryFn: () =>
      apiFetch<{ result?: Flavor[] }>(`/project/${pid}/cloud/action`, {
        method: "POST",
        body: { action: "LIST_FLAVORS" },
        cloud: computeScope,
      }),
    enabled: !!pid && !!computeScope,
    // A flavor with local ephemeral/swap disk is not offered — same filter the server create
    // wizard applies.
    select: (d) => (d?.result ?? []).filter((f) => !(f.data?.ephemeral ?? 0) && !(f.data?.swap ?? 0)),
  })
  // Same gating inputs CreateServerPage uses: live compute/GPU quota + region GPU capacity
  // (capacity only fetched when the operator made it visible to the project).
  const projectQuota = useProjectQuota(pid, computeScope)
  const gpuCapacity = useProjectGpuCapacity(pid, computeScope, project?.gpuCapacityVisible === true)

  // Node-group flavor options, filtered and gated exactly like the create-server wizard:
  //  - no local ephemeral/swap disk,
  //  - only ids on the kamaji service's kubernetesFlavorIds allowlist when one is configured,
  //  - flavors that exceed the project quota or the region's GPU capacity cannot be picked.
  const flavorOptionsFor = useCallback(
    (kamajiServiceId?: string, editing = false): FlavorOption[] => {
      // What is reserved may be the edited cluster's own room up to its maximum: only the server can tell.
      const quota = projectQuota.data
      const used = (m?: QuotaMetric) => m && { ...m, reserved: 0 }
      const c = editing ? quota?.compute : undefined
      const free = quota && c ? { ...quota, compute: { instances: used(c.instances), cores: used(c.cores), ramMb: used(c.ramMb) } } : quota
      const allow = new Set(
        (services.data?.find((s) => s.id === kamajiServiceId)?.kubernetesFlavorIds ?? []).filter(Boolean),
      )
      return (flavors.data ?? [])
        .filter((f) => !(f.data?.ephemeral ?? 0) && !(f.data?.swap ?? 0))
        .filter((f) => allow.size === 0 || allow.has(f.externalId ?? "") || allow.has(f.data?.id ?? ""))
        .map((f) => {
          const id = f.externalId ?? f.data?.id ?? ""
          const blocked =
            serverQuotaViolations(free, f).length > 0 ||
            gpuCapacityViolations(gpuCapacity.data, f).length > 0
          const spec = [
            f.data?.vcpus != null ? `${f.data.vcpus} vCPU` : "",
            f.data?.ram ? `${fmtMiB(f.data.ram)} RAM` : "",
          ]
            .filter(Boolean)
            .join(" · ")
          return { id, name: f.data?.name ?? id, spec, blocked }
        })
        .filter((o) => !!o.id)
    },
    [services.data, flavors.data, projectQuota.data, gpuCapacity.data],
  )
  const invalidate = useCallback(
    () => void qc.invalidateQueries({ queryKey: ["cloud", pid, "KUBERNETES_CLUSTER"] }),
    [qc, pid],
  )

  // Optimistic patch of a cluster row after a successful action. The list query is the single
  // source both pages read, so patching it updates the detail view too — without the patch a
  // second SET_NODE_GROUPS/SET_OIDC full-replaces with the STALE payload and silently reverts
  // the first edit. The next (live read-through) refetch overwrites with truth, which is fine.
  const patchCluster = useCallback(
    (id: string, patch: Record<string, any>) => {
      qc.setQueryData<CloudResource[]>(["cloud", pid, "KUBERNETES_CLUSTER"], (rows) =>
        rows?.map((r) =>
          r.id === id ? { ...r, data: { ...r.data, cluster: { ...(r.data?.cluster ?? {}), ...patch } } } : r,
        ),
      )
    },
    [qc, pid],
  )

  return {
    kLocs, kScope, computeScope, clusters,
    versionsFor, variantsFor, platformVersionFor, blockVolumesFor, haFor, rowServiceId, rowScope, flavorOptionsFor,
    invalidate, patchCluster,
  }
}

export default function KubernetesPage() {
  const pid = useProjectId()
  const navigate = useNavigate()
  const {
    kLocs, kScope, clusters, versionsFor, variantsFor, platformVersionFor, blockVolumesFor, haFor, rowServiceId, rowScope, flavorOptionsFor, invalidate,
  } = useKubernetesData(pid)
  const { data, isLoading, isError, error, refetch, isFetching } = clusters

  // The create wizard's chosen kamaji location (auto-selects the sole one; picker when several).
  const [createLocKey, setCreateLocKey] = useState("")
  const createLoc = kLocs.find((l) => locKeyOf(l) === createLocKey) ?? kLocs[0]
  const createScope: CloudScope | undefined =
    createLoc?.serviceId && createLoc?.region ? { serviceId: createLoc.serviceId, region: createLoc.region } : undefined
  const createVersions = useMemo(() => versionsFor(createLoc?.serviceId), [versionsFor, createLoc?.serviceId])
  const createFlavorOptions = useMemo(
    () => flavorOptionsFor(createLoc?.serviceId),
    [flavorOptionsFor, createLoc?.serviceId],
  )

  // The project's own networks (cached NETWORK resources, default cloud scope = the compute service)
  // feed the network picker. Only private ones: shared networks are no place for worker nodes.
  const networksQ = useCloudList(pid, "NETWORK")
  const networkOptions = useMemo<NetworkOption[]>(() => {
    return (networksQ.data ?? [])
      .filter(isPrivateNetwork)
      .map((r): NetworkOption => {
        const id = ((r.data?.network as Record<string, unknown> | undefined)?.id as string) || r.externalId || ""
        return { id, name: networkName(r), dhcp: (r.data?.network as Record<string, unknown> | undefined)?.dhcp === true }
      })
      .filter((n) => !!n.id)
  }, [networksQ.data])

  // A project that has no network yet gets one from inside the form, made as the Networks page makes it with its
  // defaults (the next free range, the provider's default for outbound internet).
  const qc = useQueryClient()
  const networkScope = useCloudScope(pid)
  const createNetwork = async (name: string) => {
    await apiFetch(`/project/${pid}/cloud`, { method: "POST", cloud: networkScope, body: { type: "NETWORK", data: { name } } })
    await qc.invalidateQueries({ queryKey: ["cloud", pid, "NETWORK"] })
  }

  const [createOpen, setCreateOpen] = useState(false)
  const [toDelete, setToDelete] = useState<CloudResource | null>(null)

  const del = useMutation({
    mutationFn: (r: CloudResource) =>
      apiFetch(`/project/${pid}/cloud/${r.id}`, { method: "DELETE", cloud: rowScope(r) }),
    onSuccess: () => {
      toast.success("Cluster deletion requested")
      setToDelete(null)
      setTimeout(invalidate, 1500)
    },
    onError: (e: Error) => toast.error(e.message),
  })

  const columns = useMemo<ColumnDef<CloudResource, any>[]>(
    () => [
      {
        id: "name",
        accessorFn: (r) => (cluster(r).name as string) || r.externalId || r.id,
        header: sortableHeader("Name"),
        cell: ({ row, getValue }) => (
          <button
            className="inline-block py-1 font-medium hover:underline"
            onClick={(e) => {
              e.stopPropagation()
              navigate(row.original.id)
            }}
          >
            {getValue()}
          </button>
        ),
      },
      {
        id: "version",
        accessorFn: (r) => (cluster(r).version as string) ?? "",
        header: sortableHeader("Version"),
        cell: ({ row, getValue }) => {
          const current = (getValue() as string) || ""
          const upgradable =
            !!current && versionsFor(rowServiceId(row.original)).some((v) => isUpgradeTarget(current, v))
          return (
            <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
              <span className="font-mono text-sm">{current || "—"}</span>
              {upgradable ? <Badge variant="outline">Upgrade available</Badge> : null}
            </span>
          )
        },
      },
      {
        id: "status",
        accessorFn: (r) => (cluster(r).status as string) ?? "",
        header: sortableHeader("Status"),
        cell: ({ getValue, row }) => (
          <span className="flex flex-wrap items-center gap-1.5">
            <StatusBadge status={getValue() || undefined} />
            {clusterAttention(cluster(row.original)) ? <AttentionBadge /> : null}
          </span>
        ),
      },
      {
        id: "endpoint",
        accessorFn: (r) => (cluster(r).endpoint as string) ?? "",
        header: "API endpoint",
        cell: ({ getValue }) => <span className="font-mono text-xs">{getValue() || "—"}</span>,
      },
      {
        id: "nodes",
        accessorFn: (r) => desiredNodes(cluster(r)).min,
        header: sortableHeader("Nodes"),
        cell: ({ row }) => {
          const { min, max } = desiredNodes(cluster(row.original))
          return <span className="text-sm tabular-nums">{max > min ? `${min}–${max} (auto)` : min}</span>
        },
      },
      {
        id: "created",
        accessorFn: (r) => (cluster(r).created_at as string) ?? r.createdAt ?? "",
        header: sortableHeader("Created"),
        cell: ({ getValue }) => <span className="text-sm text-muted-foreground">{timeAgo(getValue())}</span>,
      },
      {
        id: "actions",
        header: () => null,
        enableSorting: false,
        cell: ({ row }) => (
          <div className="text-right" onClick={(e) => e.stopPropagation()}>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="ghost" size="icon-sm" aria-label="Cluster actions">
                  <MoreHorizontal className="size-4" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onClick={() => navigate(row.original.id)}>
                  <Settings2 className="size-4" /> Manage
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                <DropdownMenuItem variant="destructive" onClick={() => setToDelete(row.original)}>
                  <Trash2 className="size-4" /> Delete
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        ),
      },
    ],
    [versionsFor, rowServiceId, navigate],
  )

  return (
    <>
      <PageHeader
        title="Kubernetes"
        eyebrow="Platform"
        description="Managed Kubernetes clusters — the control plane is hosted for you; worker nodes run in this project."
        actions={
          <>
            <Button variant="outline" size="sm" onClick={() => void refetch()} disabled={isFetching} aria-label="Refresh">
              <RefreshCw className={isFetching ? "size-4 animate-spin" : "size-4"} />
            </Button>
            <Button size="sm" onClick={() => setCreateOpen(true)} disabled={!kScope}>
              <Plus className="size-4" /> Create cluster
            </Button>
          </>
        }
      />

      {!isLoading && !isError && !data?.length ? (
        <EmptyState
          icon={Boxes}
          title="No Kubernetes clusters yet"
          hint="Create a managed cluster — pick a version and node groups; the control plane is provisioned for you."
          action={
            <Button onClick={() => setCreateOpen(true)} disabled={!kScope}>
              <Plus className="size-4" /> Create cluster
            </Button>
          }
        />
      ) : (
        <DataTable
          columns={columns}
          data={data}
          isLoading={isLoading}
          error={isError ? (error as Error) : null}
          searchPlaceholder="Search clusters…"
          onRowClick={(r) => navigate(r.id)}
        />
      )}

      {createOpen && (
        <ClusterFormDialog
          title="Create Kubernetes cluster"
          submitLabel="Create cluster"
          versions={createVersions}
          platformVersion={platformVersionFor(createLoc?.serviceId)}
          blockVolumes={blockVolumesFor(createLoc?.serviceId)}
          haOffer={haFor(createLoc?.serviceId)}
          variantsForVersion={(v) => variantsFor(createLoc?.serviceId, v)}
          flavors={createFlavorOptions}
         
          networks={networkOptions}
          networksLoading={networksQ.isLoading}
          onCreateNetwork={createNetwork}
          locations={kLocs}
          locKey={createLoc ? locKeyOf(createLoc) : ""}
          onLocKey={setCreateLocKey}
          onClose={() => setCreateOpen(false)}
          onSubmit={async (body) => {
            // Target the CHOSEN location explicitly — with several kamaji locations the first
            // one in the API array is not necessarily the one the user picked.
            if (!createScope) throw new Error("Select a location first")
            await apiFetch(`/project/${pid}/cloud`, {
              method: "POST",
              body: { type: "KUBERNETES_CLUSTER", data: body },
              cloud: createScope,
            })
            toast.success(`Cluster "${body.name}" is being created`)
            setCreateOpen(false)
            invalidate()
          }}
        />
      )}

      <Dialog open={!!toDelete} onOpenChange={(o) => !o && setToDelete(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete cluster</DialogTitle>
            <DialogDescription>
              Delete "{toDelete ? (cluster(toDelete).name as string) || toDelete.externalId : ""}"? The control
              plane and ALL worker nodes are deleted. Workloads and data on the cluster are lost. This cannot be undone.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setToDelete(null)}>Cancel</Button>
            <Button variant="destructive" onClick={() => toDelete && del.mutate(toDelete)} disabled={del.isPending}>
              {del.isPending ? "Deleting…" : "Delete"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

    </>
  )
}

// ── cluster detail page (/p/:pid/kubernetes/:resourceId) ────────────────────
export function KubernetesClusterDetailPage() {
  const pid = useProjectId()
  const navigate = useNavigate()
  const { resourceId = "" } = useParams()
  const {
    clusters, versionsFor, variantsFor, platformVersionFor, blockVolumesFor, haFor, rowServiceId, rowScope, flavorOptionsFor, invalidate, patchCluster,
  } = useKubernetesData(pid)
  // A load balancer's page links to its cluster by the cluster's id.
  const resource = (clusters.data ?? []).find((r) => r.id === resourceId || r.externalId === resourceId)
  const [deleteOpen, setDeleteOpen] = useState(false)

  const del = useMutation({
    mutationFn: () =>
      apiFetch(`/project/${pid}/cloud/${resource?.id ?? resourceId}`, { method: "DELETE", cloud: resource ? rowScope(resource) : undefined }),
    onSuccess: () => {
      toast.success("Cluster deletion requested")
      setTimeout(invalidate, 1500)
      navigate(`/p/${pid}/kubernetes`)
    },
    onError: (e: Error) => toast.error(e.message),
  })

  const name = resource ? (cluster(resource).name as string) || resource.externalId || resource.id : ""

  return (
    <>
      <PageHeader
        title={name || "Kubernetes cluster"}
        eyebrow="Kubernetes cluster"
        description={
          resource ? ((cluster(resource).endpoint as string) || "endpoint pending…") : undefined
        }
        actions={
          <>
            <Button variant="outline" size="sm" onClick={() => navigate(`/p/${pid}/kubernetes`)}>
              <ArrowLeft className="size-4" /> All clusters
            </Button>
            <Button
              variant="outline"
              size="sm"
              onClick={() => void clusters.refetch()}
              disabled={clusters.isFetching}
              aria-label="Refresh"
            >
              <RefreshCw className={clusters.isFetching ? "size-4 animate-spin" : "size-4"} />
            </Button>
          </>
        }
      />

      {clusters.isLoading ? (
        <div className="py-20 text-center text-muted-foreground">Loading…</div>
      ) : !resource ? (
        <EmptyState
          icon={Boxes}
          title="Cluster not found"
          hint="It may have been deleted, or the link is stale."
          action={
            <Button variant="outline" onClick={() => navigate(`/p/${pid}/kubernetes`)}>
              <ArrowLeft className="size-4" /> Back to clusters
            </Button>
          }
        />
      ) : (
        <ClusterDetail
          pid={pid}
          scope={rowScope(resource)}
          resource={resource}
          versions={versionsFor(rowServiceId(resource))}
          variantsForVersion={(v) => variantsFor(rowServiceId(resource), v)}
          platformVersion={platformVersionFor(rowServiceId(resource))}
          blockVolumes={blockVolumesFor(rowServiceId(resource))}
          haOffer={haFor(rowServiceId(resource))}
          flavors={flavorOptionsFor(rowServiceId(resource), true)}
         
          onDeleted={() => setDeleteOpen(true)}
          onPatch={(patch) => patchCluster(resource.id, patch)}
        />
      )}

      <Dialog open={deleteOpen} onOpenChange={setDeleteOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete cluster</DialogTitle>
            <DialogDescription>
              Deletes “{name}” — its control plane and every worker node. Workloads and data on the
              cluster are destroyed. This cannot be undone.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDeleteOpen(false)}>Cancel</Button>
            <Button variant="destructive" onClick={() => del.mutate()} disabled={del.isPending}>
              {del.isPending ? "Deleting…" : "Delete"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

// What GET_LOAD_BALANCER answers: the controller's last call and the balancer the cluster's first Service built.
// controllerProtocol: the protocol the cluster's controller named at its last call, protocol the platform's own. A
// controller below the platform's is the one of an earlier release. certificates: what the Services end TLS with.
type ClusterLBView = {
  controllerSince?: string; controllerLastSeen?: string; controllerProtocol?: number; protocol?: number
  balancerId?: string; balancer?: LB; certificates?: ClusterCertificate[] | null
} | null

// ClusterLoadBalancer — which Services of type LoadBalancer get a public address (the cluster's mode, read off its
// values), what that costs, and the cluster's load balancer once a Service built it. The balancer is a row of the
// project's compute service, so its health is read in that scope, as on the load balancer page.
function ClusterLoadBalancer({ pid, mode, gatewayFabric, view, release, resourceId }: {
  pid: string; mode: string; gatewayFabric: boolean; view: () => Promise<{ result?: any }>
  release: (address: string) => Promise<unknown>; resourceId: string
}) {
  const navigate = useNavigate()
  // The kept address the user is about to give back, and the ones already given back: the balancer lists one until
  // its next pass.
  const [toRelease, setToRelease] = useState("")
  const [released, setReleased] = useState<string[]>([])
  const giveBack = useMutation({
    mutationFn: (address: string) => release(address),
    onSuccess: (_r, address) => {
      toast.success(`${address} is being released`)
      setReleased((r) => [...r, address])
      setToRelease("")
    },
    onError: (e: Error) => toast.error(e.message),
  })
  const computeScope = useCloudScope(pid)
  const q = useQuery({
    queryKey: ["k8s-lb", pid, resourceId],
    queryFn: async () => ((await view()).result ?? null) as ClusterLBView,
    enabled: !!mode,
    refetchInterval: 15000,
  })
  const v = q.data
  const lb = v?.balancer
  const kept = (lb?.cluster?.kept ?? []).filter((ip) => !released.includes(ip))
  const health = useQuery({
    queryKey: ["lb-health", pid, v?.balancerId],
    queryFn: async () =>
      ((await apiFetch<{ result?: Health[] }>(`/project/${pid}/cloud/${v?.balancerId}/action`, {
        method: "POST", body: { action: "GET_HEALTH", data: {} }, cloud: computeScope,
      })).result ?? []),
    enabled: !!v?.balancerId && lb?.status === "ACTIVE",
    refetchInterval: 15000,
    retry: false,
  })
  return (
    <div className="grid gap-3 border bg-card p-4 text-sm" data-testid="k8s-lb">
      <div className="font-medium">Load balancer</div>
      <p className="text-muted-foreground" data-testid="k8s-lb-mode">
        {mode === "default"
          ? "Services of type LoadBalancer get a public address of the platform's load balancer. A Service of class proxcloud.io/internal gets a private address of the cluster's network instead."
          : mode === "class-only"
            ? "Services of type LoadBalancer keep a private address of the cluster's network. A Service of class proxcloud.io/lb gets a public address of the platform's load balancer. A Service's class cannot change: to move one, delete it and create it again, with a new address."
            : "Services of type LoadBalancer get a private address of the cluster's network, up to 8 of them. The platform's public load balancer is not offered on this cluster: your operator can enable it."}
      </p>
      {mode && (
        <p className="text-muted-foreground" data-testid="k8s-lb-cost">
          The first Service with a public address builds the load balancer: two appliance VMs, billed as servers with their
          disks and kept until the cluster is deleted. Each such Service takes one public address, billed and counted in your
          quota.{mode === "default" && gatewayFabric ? " NGINX Gateway Fabric is on: it makes one Service per Gateway, so each Gateway takes a public address." : ""}
        </p>
      )}
      {mode && v !== undefined && (
        <p className="text-muted-foreground" data-testid="k8s-lb-controller">
          {v?.controllerLastSeen
            ? `The cluster's load balancer controller last reported ${timeAgo(v.controllerLastSeen)}.`
            : "The cluster's load balancer controller has not reported yet."}
        </p>
      )}
      {mode && !!v?.controllerProtocol && !!v.protocol && v.controllerProtocol < v.protocol && (
        <p className="border border-warning/40 bg-warning/10 p-3" data-testid="k8s-lb-old-controller">
          This cluster's load balancer controller is older than the platform (protocol {v.controllerProtocol} of {v.protocol}). A
          Service with a UDP port is refused, and the <code>proxcloud.io/lb-*</code> annotations other than{" "}
          <code>proxcloud.io/lb-proxy-protocol</code> are not read, so no TLS from a Secret and no kept address. Apply the
          platform update on this page to get them: it moves the cluster to chart 0.1.19 or later. Two kinds of Service
          change with it: one that carries <code>proxcloud.io/lb-internal</code> with a value other than{" "}
          <code>"false"</code> loses its public address (set it to <code>"false"</code> or remove it first where the
          address must stay), and one whose{" "}
          <code>proxcloud.io/lb-tls-secret</code> names no usable Secret stays as it is served and takes no change until
          the Secret is right. Every other Service that is served today stays as it is. If the page offers no update, ask
          your operator.
        </p>
      )}
      {lb ? (
        <>
          <div className="flex flex-wrap items-center gap-3">
            <StatusBadge status={lb.status} />
            {lb.statusMessage && <span className="text-muted-foreground">{lb.statusMessage}</span>}
            <Button variant="link" className="h-auto p-0" onClick={() => navigate(`/p/${pid}/load-balancers/${v?.balancerId}`)}>
              Open the load balancer
            </Button>
          </div>
          <ApplianceList appliances={lb.appliances ?? []} />
          <ClusterServices lb={lb} health={health.data} certificates={v?.certificates ?? []} />
          {kept.length > 0 && (
            <div className="grid gap-2" data-testid="k8s-lb-kept">
              <div className="font-medium">Kept addresses</div>
              <p className="text-muted-foreground">
                Left by Services that were deleted with the annotation <code>proxcloud.io/lb-keep-address: "true"</code>. No
                Service is on them, and each is still billed and counted in your quota. A Service of this cluster gets one
                by naming it in <code>spec.loadBalancerIP</code>. A cluster keeps 5 at most; they are released with the cluster.
              </p>
              {kept.map((ip) => (
                <div key={ip} className="flex flex-wrap items-center gap-3">
                  <span className="font-mono">{ip}</span>
                  <Button size="sm" variant="outline" aria-label={`Release ${ip}`} onClick={() => setToRelease(ip)}>Release</Button>
                </div>
              ))}
            </div>
          )}
          <Dialog open={!!toRelease} onOpenChange={(o) => !o && setToRelease("")}>
            <DialogContent>
              <DialogHeader>
                <DialogTitle>Release {toRelease}</DialogTitle>
                <DialogDescription>
                  The address goes back to the pool and stops being billed. It cannot be asked for again: another project may
                  get it, and a Service that names it afterwards gets another address.
                </DialogDescription>
              </DialogHeader>
              <DialogFooter>
                <Button variant="outline" onClick={() => setToRelease("")}>Cancel</Button>
                <Button variant="destructive" onClick={() => giveBack.mutate(toRelease)} disabled={giveBack.isPending}>
                  {giveBack.isPending ? "Releasing…" : "Release address"}
                </Button>
              </DialogFooter>
            </DialogContent>
          </Dialog>
        </>
      ) : mode && v !== undefined ? (
        <p className="text-muted-foreground">No Service has asked for a public address yet: the load balancer is built with the first one.</p>
      ) : null}
    </div>
  )
}

// ── create/edit form ─────────────────────────────────────────────────────────
function ClusterFormDialog({
  title, submitLabel, versions, platformVersion, blockVolumes, haOffer, variantsForVersion, flavors, networks, networksLoading, onCreateNetwork, locations, locKey, onLocKey, onClose, onSubmit,
}: {
  title: string
  submitLabel: string
  versions: string[]
  platformVersion: string
  blockVolumes?: BlockVolumes
  haOffer?: HAOffer
  variantsForVersion: (version: string) => string[]
  flavors: FlavorOption[]
  networks: NetworkOption[]
  networksLoading?: boolean
  onCreateNetwork?: (name: string) => Promise<void>
  locations: Location[]
  locKey: string
  onLocKey: (key: string) => void
  onClose: () => void
  onSubmit: (body: Record<string, any>) => Promise<void>
}) {
  const [name, setName] = useState("")
  // Derived, not effect-reset: switching location swaps the curated list, and a stale pick
  // that is no longer offered falls back to the default.
  // The default is the LOWEST offered version (the list is newest first). A provider record lists its versions and
  // marks none as the default, and the newest one offered may never have run on the site; the lowest is the one a site
  // has had longest. High availability is the tenant's choice, so it is off until asked for.
  const [versionSel, setVersionSel] = useState("")
  const version = versions.includes(versionSel) ? versionSel : versions[versions.length - 1] ?? ""
  const variants = variantsForVersion(version)
  const [haAsked, setHa] = useState(false)
  const ha = haAsked && haOffer?.available !== false // the location may change after the switch was set
  const [groups, setGroups] = useState<NodeGroupRow[]>([{ ...emptyGroup }])
  const [addons, setAddons] = useState<Record<string, boolean>>(defaultAddons)
  const gatewayAvailable = gatewayFabricChartSupported(platformVersion) && gatewayFabricKubernetesSupported(version)
  const [oidcOpen, setOidcOpen] = useState(false)
  const [oidc, setOidc] = useState<OidcDraft>({ ...emptyOidc })
  const [allowedCidrs, setAllowedCidrs] = useState("")
  // The one network not listed with DHCP is the default, so a project with a single network needs no pick. A network
  // listed with DHCP is marked, not disabled: the flag is the form's guess and the server decides.
  const usable = networks.filter((n) => !n.dhcp)
  const [networkSel, setNetworkId] = useState("")
  const networkId = networks.some((n) => n.id === networkSel) ? networkSel : usable.length === 1 ? usable[0].id : ""
  const [madeNetwork, setMadeNetwork] = useState("")
  const [pending, setPending] = useState(false)
  const [makingNetwork, setMakingNetwork] = useState(false)
  const makeNetwork = async () => {
    setMakingNetwork(true)
    try {
      const made = `${name.trim() || "kubernetes"}-net`
      await onCreateNetwork?.(made)
      setMadeNetwork(made)
    } catch (e) {
      toast.error((e as Error).message)
    } finally {
      setMakingNetwork(false)
    }
  }

  const valid =
    !!name.trim() && !!version && groups.length > 0 && groups.every(groupValid) && (!addons.nginxGatewayFabric || gatewayAvailable)

  const submit = async () => {
    setPending(true)
    try {
      await onSubmit({
        name: name.trim(),
        version,
        ha,
        addons,
        nodeGroups: groupsToData(groups),
        ...(networkId ? { networkId } : {}),
        ...(oidc.issuerUrl.trim() ? { oidc: oidcToBody(oidc) } : {}),
        ...(allowedCidrs.trim()
          ? { allowedCidrs: allowedCidrs.split(",").map((c) => c.trim()).filter(Boolean) }
          : {}),
      })
    } catch (e) {
      toast.error((e as Error).message)
    } finally {
      setPending(false)
    }
  }

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>
            The control plane is hosted by the platform; worker nodes are servers in this project and are billed
            like regular instances.
          </DialogDescription>
        </DialogHeader>
        <div className="grid gap-4 py-2">
          {locations.length === 1 && (
            <p className="text-xs text-muted-foreground">
              Availability zone: <span className="font-medium">{locations[0].displayName || locations[0].region}</span>
              {locations[0].displayName && locations[0].displayName !== locations[0].region
                ? <> (<span className="font-mono">{locations[0].region}</span>)</>
                : null}{" "}
              — the entire cluster (control plane and every worker node) lives in this zone. A
              cluster never spans zones; for another zone, create a cluster there.
            </p>
          )}
          {locations.length > 1 && (
            <div className="grid gap-2">
              <Label>Location</Label>
              <Select
                value={locKey}
                onValueChange={(k) => {
                  if (k === locKey) return
                  onLocKey(k)
                  // Offered flavors and image variants can differ per location — clear picks so
                  // a stale one from the previous location can't be submitted here.
                  setGroups(groups.map((g) => ({ ...g, flavorId: "", variant: "" })))
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {locations.map((l) => (
                    <SelectItem key={locKeyOf(l)} value={locKeyOf(l)}>
                      {l.displayName || l.region}
                      {l.serviceName ? ` — ${l.serviceName}` : ""}
                      {l.displayName && l.displayName !== l.region ? ` (${l.region})` : ""}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <p className="text-xs text-muted-foreground">
                A cluster lives entirely in ONE zone (it never spans zones) — offered versions
                and flavors may differ per zone.
              </p>
            </div>
          )}
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div className="grid gap-2">
              <Label htmlFor="k8s-name">Name</Label>
              <Input id="k8s-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="prod-cluster" />
            </div>
            <div className="grid gap-2">
              <Label>Version</Label>
              <Select
                value={version}
                onValueChange={(v) => {
                  setVersionSel(v)
                  // A variant the target version doesn't offer falls back to the default image.
                  const offered = variantsForVersion(v)
                  setGroups(groups.map((g) => (offered.includes(g.variant) ? g : { ...g, variant: "" })))
                }}
              >
                <SelectTrigger>
                  <SelectValue placeholder={versions.length ? "Pick a version" : "No versions offered"} />
                </SelectTrigger>
                <SelectContent>
                  {versions.map((v) => (
                    <SelectItem key={v} value={v}>{v}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>
          <div className="flex items-center justify-between border p-3">
            <div>
              <Label className="text-sm font-medium">High availability</Label>
              <div className="text-xs text-muted-foreground">3 control-plane replicas instead of 1.</div>
              {!ha ? (
                <p className="mt-1 text-xs text-muted-foreground" data-testid="k8s-one-replica">
                  With 1 replica the cluster's API is away when its platform machine stops, and when a platform upgrade replaces
                  that machine (104 seconds and about 7 minutes in two tests). Nodes and workloads keep running.{" "}
                  <Link to="/docs/guides/high-availability" target="_blank" rel="noopener noreferrer" className="underline underline-offset-4">What stops when</Link>
                </p>
              ) : null}
              {haOffer?.message && (ha || !haOffer.available) ? (
                <p className="mt-1 text-xs text-muted-foreground" data-testid="k8s-ha-message">{haOffer.message}</p>
              ) : null}
            </div>
            <Switch checked={ha} onCheckedChange={setHa} disabled={haOffer?.available === false} aria-label="High availability" />
          </div>

          <NodeGroupsEditor groups={groups} setGroups={setGroups} flavors={flavors} variants={variants} />

          <div className="grid gap-3 border p-3">
            <div>
              <Label>Add-ons</Label>
              <p className="text-xs text-muted-foreground">
                Installed into the cluster and managed for you. Gateway API application routes and listener TLS remain yours to configure.
              </p>
              {!gatewayAvailable && <p className="text-xs text-muted-foreground">Gateway Fabric needs platform chart 0.1.10+ and Kubernetes 1.32+. The backend rechecks the selected provider before provisioning.</p>}
            </div>
            {ADDONS.map((a) => (
              <div key={a.key} className="flex items-center justify-between gap-3">
                <div>
                  <Label htmlFor={`addon-${a.key}`} className="text-sm">{a.label}</Label>
                  <p className="text-xs text-muted-foreground">{a.hint}</p>
                </div>
                <Switch
                  id={`addon-${a.key}`}
                  disabled={a.key === "nginxGatewayFabric" && !gatewayAvailable && !addons[a.key]}
                  checked={addons[a.key] ?? false}
                  onCheckedChange={(on) => setAddons({ ...addons, [a.key]: on })}
                />
              </div>
            ))}
          </div>

          {blockVolumes?.available === false ? (
            <p role="note" className="border border-warning/40 bg-warning/5 p-3 text-sm">{blockVolumes.message}</p>
          ) : null}

          <div className="grid gap-2">
            <Label htmlFor="k8s-network">Network</Label>
            <Select value={networkId} onValueChange={setNetworkId}>
              <SelectTrigger id="k8s-network">
                <SelectValue placeholder="Pick a network" />
              </SelectTrigger>
              <SelectContent>
                {networks.map((n) => (
                  <SelectItem key={n.id} value={n.id}>{n.name}{n.dhcp ? " (has DHCP: the create may be refused)" : ""}</SelectItem>
                ))}
              </SelectContent>
            </Select>
            <p className="text-xs text-muted-foreground">
              Worker nodes run on this network and reserve 24 of its addresses. It needs a way to the internet, and it must
              not hand out addresses by DHCP: the create is refused when it does.
            </p>
            {!networksLoading && networks.length === 0 && onCreateNetwork ? (
              <div className="flex flex-wrap items-center gap-3 text-sm">
                <span>This project has no network yet.</span>
                <Button type="button" variant="outline" size="sm" disabled={makingNetwork} onClick={() => void makeNetwork()}>
                  {makingNetwork ? "Creating…" : "Create a network for this cluster"}
                </Button>
              </div>
            ) : null}
            {networks.length > 0 && usable.length === 0 ? (
              <p className="text-sm" role="status">
                Every network of this project hands out addresses by DHCP, and a cluster's nodes need fixed ones.{" "}
                {networks.some((n) => n.dhcp && n.name === madeNetwork)
                  ? `That includes ${madeNetwork}, made just now: this site gives new networks DHCP. Delete it under Network → Networks if you do not need it. `
                  : ""}
                A new network would be the same here: ask the operator of this site for networks without DHCP.
              </p>
            ) : null}
          </div>

          <div className="grid gap-2">
            <Label htmlFor="k8s-cidrs">Allowed API CIDRs (optional, comma-separated)</Label>
            <Input
              id="k8s-cidrs"
              className="font-mono"
              value={allowedCidrs}
              onChange={(e) => setAllowedCidrs(e.target.value)}
              placeholder="203.0.113.0/24, 198.51.100.7/32"
            />
          </div>

          <button type="button" className="text-left text-sm font-medium text-primary hover:underline" onClick={() => setOidcOpen(!oidcOpen)}>
            {oidcOpen ? "Hide" : "Configure"} OIDC authentication (optional)
          </button>
          {oidcOpen && (
            <div className="grid gap-4 border p-3">
              <OidcFields value={oidc} onChange={setOidc} idPrefix="oidc" />
              <p className="text-xs text-muted-foreground">
                Point the cluster's API server at your own identity provider. You manage RBAC bindings for OIDC users.
              </p>
            </div>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button onClick={() => void submit()} disabled={!valid || pending}>
            {pending ? "Working…" : submitLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// Shared OIDC field set — used by the create wizard and the manage sheet's SET_OIDC dialog.
function OidcFields({
  value, onChange, idPrefix,
}: {
  value: OidcDraft
  onChange: (v: OidcDraft) => void
  idPrefix: string
}) {
  const set = (patch: Partial<OidcDraft>) => onChange({ ...value, ...patch })
  return (
    <>
      <div className="grid gap-2">
        <Label htmlFor={`${idPrefix}-issuer`}>Issuer URL</Label>
        <Input id={`${idPrefix}-issuer`} className="font-mono" value={value.issuerUrl} onChange={(e) => set({ issuerUrl: e.target.value })} placeholder="https://auth.example.com" />
      </div>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor={`${idPrefix}-client`}>Client ID</Label>
          <Input id={`${idPrefix}-client`} value={value.clientId} onChange={(e) => set({ clientId: e.target.value })} placeholder="kubernetes" />
        </div>
        <div />
        <div className="grid gap-2">
          <Label htmlFor={`${idPrefix}-user`}>Username claim</Label>
          <Input id={`${idPrefix}-user`} value={value.usernameClaim} onChange={(e) => set({ usernameClaim: e.target.value })} placeholder="email" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor={`${idPrefix}-user-prefix`}>Username prefix</Label>
          <Input id={`${idPrefix}-user-prefix`} value={value.usernamePrefix} onChange={(e) => set({ usernamePrefix: e.target.value })} placeholder="oidc:" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor={`${idPrefix}-groups`}>Groups claim</Label>
          <Input id={`${idPrefix}-groups`} value={value.groupsClaim} onChange={(e) => set({ groupsClaim: e.target.value })} placeholder="groups" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor={`${idPrefix}-groups-prefix`}>Groups prefix</Label>
          <Input id={`${idPrefix}-groups-prefix`} value={value.groupsPrefix} onChange={(e) => set({ groupsPrefix: e.target.value })} placeholder="oidc:" />
        </div>
      </div>
    </>
  )
}

function NodeGroupsEditor({
  groups, setGroups, flavors, variants,
}: {
  groups: NodeGroupRow[]
  setGroups: (g: NodeGroupRow[]) => void
  flavors: FlavorOption[]
  // Image-variant names offered for the cluster's version ("" = default is always offered).
  variants: string[]
}) {
  const set = (i: number, patch: Partial<NodeGroupRow>) =>
    setGroups(groups.map((g, j) => (j === i ? { ...g, ...patch } : g)))
  return (
    <div className="grid gap-3">
      <div className="flex items-center justify-between">
        <Label>Node groups</Label>
        <Button variant="outline" size="sm" onClick={() => setGroups([...groups, { ...emptyGroup, name: `pool-${groups.length + 1}` }])}>
          <Plus className="size-4" /> Add group
        </Button>
      </div>
      {groups.map((g, i) => (
        <div key={i} className="grid gap-3 border p-3">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="grid gap-2">
              <Label htmlFor={`ng-name-${i}`}>Name</Label>
              <Input id={`ng-name-${i}`} value={g.name} onChange={(e) => set(i, { name: e.target.value })} placeholder="workers" />
            </div>
            <div className="grid gap-2">
              <Label>Flavor</Label>
              <Select value={g.flavorId} onValueChange={(v) => set(i, { flavorId: v })}>
                <SelectTrigger>
                  <SelectValue placeholder={flavors.length ? "Pick a flavor" : "No flavors available"} />
                </SelectTrigger>
                <SelectContent>
                  {/* An existing group's flavor that is no longer offered (allowlist change,
                      catalog drift) stays visible and submittable — SET_NODE_GROUPS is a full
                      replace and must not silently drop untouched groups. */}
                  {g.flavorId && !flavors.some((o) => o.id === g.flavorId) ? (
                    <SelectItem value={g.flavorId}>
                      <span className="font-mono text-xs">{g.flavorId}</span>
                    </SelectItem>
                  ) : null}
                  {flavors.map((o) => (
                    <SelectItem key={o.id} value={o.id} disabled={o.blocked}>
                      {o.name}
                      {o.spec ? <span className="text-xs text-muted-foreground"> {o.spec}</span> : null}
                      {o.blocked ? <span className="text-xs text-destructive"> exceeds project quota</span> : null}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>
          {(variants.length > 0 || g.variant) && (
            <div className="grid gap-2">
              <Label>Node image</Label>
              {/* "default" is a sentinel — a Radix SelectItem value can't be the empty string. */}
              <Select value={g.variant || "default"} onValueChange={(v) => set(i, { variant: v === "default" ? "" : v })}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="default">Default</SelectItem>
                  {/* An existing group's variant that is no longer offered for this version stays
                      visible and submittable — full-replace edits must not silently drop it. */}
                  {g.variant && !variants.includes(g.variant) ? (
                    <SelectItem value={g.variant}>{g.variant}</SelectItem>
                  ) : null}
                  {variants.map((v) => (
                    <SelectItem key={v} value={v}>{v}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <p className="text-xs text-muted-foreground">
                Alternative node image builds for this version (GPU drivers etc.). Upgrades keep the
                pool on its selected image line.
              </p>
            </div>
          )}
          <div className="flex items-center justify-between gap-3">
            <div>
              <Label htmlFor={`ng-autoscale-${i}`} className="text-sm">Autoscale</Label>
              <p id={`ng-autoscale-hint-${i}`} className="text-xs text-muted-foreground">
                {g.autoscale && !limitsProblem(g)
                  ? `Up to ${g.max} ${Number(g.max) === 1 ? "node" : "nodes"}. Each is billed as a server while it runs.`
                  : "Adds nodes when pods do not fit and removes them when they are not needed."}
              </p>
            </div>
            <Switch id={`ng-autoscale-${i}`} checked={g.autoscale} aria-describedby={`ng-autoscale-hint-${i}`} onCheckedChange={(on) => set(i, { autoscale: on })} />
          </div>
          <div className={`grid items-end gap-3 ${g.autoscale ? "grid-cols-3 sm:grid-cols-[1fr_1fr_1fr_auto]" : "grid-cols-2 sm:grid-cols-[1fr_1fr_auto]"}`}>
            {(g.autoscale ? (["min", "max"] as const) : (["count"] as const)).map((k) => (
              <div key={k} className="grid gap-2">
                <Label htmlFor={`ng-${k}-${i}`}>{{ min: "Min", max: "Max", count: "Nodes" }[k]}</Label>
                <Input id={`ng-${k}-${i}`} type="number" min={1} value={g[k]} onChange={(e) => set(i, { [k]: e.target.value })}
                  aria-invalid={(k !== "count" && !!limitsProblem(g)) || undefined} aria-describedby={k !== "count" && limitsProblem(g) ? `ng-limits-${i}` : undefined} />
              </div>
            ))}
            <div className="grid gap-2">
              <Label htmlFor={`ng-disk-${i}`}>Disk (GiB)</Label>
              <Input id={`ng-disk-${i}`} type="number" min={1} value={g.rootDisk} onChange={(e) => set(i, { rootDisk: e.target.value })} />
            </div>
            <div className="flex justify-end pb-1">
              {groups.length > 1 && (
                <Button variant="ghost" size="icon-sm" aria-label="Remove group" onClick={() => setGroups(groups.filter((_, j) => j !== i))}>
                  <Trash2 className="size-4 text-muted-foreground" />
                </Button>
              )}
            </div>
          </div>
          {limitsProblem(g) ? <p id={`ng-limits-${i}`} className="text-xs text-destructive">{limitsProblem(g)}</p> : null}
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="grid gap-2">
              <Label htmlFor={`ng-labels-${i}`}>Node labels (k=v, comma-separated)</Label>
              <Input id={`ng-labels-${i}`} className="font-mono text-xs" value={g.labels} onChange={(e) => set(i, { labels: e.target.value })} placeholder="tier=app,env=prod" />
            </div>
            <div className="grid gap-2">
              <Label htmlFor={`ng-taints-${i}`}>Taints (key=val:Effect, comma-separated)</Label>
              <Input id={`ng-taints-${i}`} className="font-mono text-xs" value={g.taints} onChange={(e) => set(i, { taints: e.target.value })} placeholder="gpu=true:NoSchedule" />
            </div>
          </div>
        </div>
      ))}
    </div>
  )
}

// ── cluster detail body (the manage surface, rendered by the detail page) ────
function ClusterDetail({
  pid, scope, resource, versions, variantsForVersion, platformVersion, blockVolumes, haOffer, flavors, onDeleted, onPatch,
}: {
  pid: string
  scope: CloudScope | undefined
  resource: CloudResource
  versions: string[]
  variantsForVersion: (version: string) => string[]
  // The provider's pinned platform (chart) version; "" = unknown, no offer shown.
  platformVersion: string
  blockVolumes?: BlockVolumes
  haOffer?: HAOffer
  flavors: FlavorOption[]
  onDeleted: () => void
  // Optimistically applies a partial data.cluster patch to the cached row (and this sheet's
  // resource prop) — MUST be called after every successful mutating action, or the next
  // full-replace action would be built from stale data.
  onPatch: (patch: Record<string, any>) => void
}) {
  const navigate = useNavigate()
  const c = cluster(resource)
  const name = (c.name as string) || resource.externalId || resource.id
  const groups = (c.node_groups as Cluster[]) ?? []
  const syncStatus = (c.sync_status as string) || ""
  const busy = clusterBusy(c)
  const attention = clusterAttention(c)
  const cpAttention = c.attention as Progress | undefined

  // The cluster's worker VMs — regular SERVER resources whose names are prefixed with the
  // cluster id (CAPI machine names: <clusterID>-<group>-<hash>-<suffix>). AWS-style: list them
  // right here, click through to the server's own page.
  // The security group of the workers, when the operator put them behind the Proxmox firewall: an ordinary group of
  // the project named k8s-<cluster id>.
  const groupsQ = useCloudList(pid, "SECURITY_GROUP")
  const workerGroup = (groupsQ.data ?? []).find((g) => resource.externalId && g.data?.securityGroup?.name === `k8s-${resource.externalId}`)
  const serversQ = useCloudList(pid, "SERVER", "", clusterPollMs([c]))
  const instances = useMemo(() => {
    const prefix = (resource.externalId || "") + "-"
    if (prefix === "-") return []
    return (serversQ.data ?? [])
      .filter((r) => serverName(r).startsWith(prefix))
      .map((r) => {
        // <clusterID>-<group>-<machineset-hash>-<rand> → the group is everything between the
        // cluster id and the last two dash segments.
        const rest = serverName(r).slice(prefix.length)
        const parts = rest.split("-")
        const group = parts.length > 2 ? parts.slice(0, -2).join("-") : rest
        return { r, name: serverName(r), group, status: serverStatus(r), ips: serverIPs(r).join(", ") }
      })
      .sort((a, b) => a.name.localeCompare(b.name))
  }, [serversQ.data, resource.externalId])

  // Provisioning/rollout progress — a plain-language checklist of what the platform is doing,
  // derived from the synced state (which the page polls live while anything is in flight).
  // Recomputed per render on purpose — the inputs are tiny and re-derived from the query row.
  const progressSteps = (() => {
    const endpointUp = !!(c.endpoint as string)
    const steps: { label: string; detail: string; done: boolean; attention?: boolean }[] = [
      {
        label: "Control plane",
        detail: cpAttention
          ? `${progressText(cpAttention)} (${sinceText(cpAttention.since)})`
          : endpointUp ? "API server is up" : "starting the hosted API server (~2 min)",
        done: endpointUp && !cpAttention,
        attention: !!cpAttention,
      },
    ]
    for (const g of groups) {
      const desired = g.autoscale ? Number(g.replicas ?? g.min ?? 1) : Number(g.count ?? g.replicas ?? 1)
      const ready = Number(g.ready_replicas ?? 0)
      const phase = String(g.phase ?? "")
      const p = groupProgress(g)
      const settled = phase === "Running" && ready >= desired && !p
      // With a reason from the sync, say it; a sync that cannot read the machines keeps the old line.
      const why = p
        ? `${(p.machines ?? 0) > 1 ? `${p.machines} machines: ` : ""}${progressText(p, g.autoscale === true)} (${sinceText(p.since)})`
        : "building VMs, joining the cluster"
      steps.push({
        label: `Node group “${(g.name as string) || "?"}”`,
        detail: settled
          ? `${ready} node${ready === 1 ? "" : "s"} ready`
          : `${ready}/${desired} nodes ready${phase ? ` · ${phase}` : ""} — ${why}`,
        done: settled,
        attention: !!p?.attention,
      })
    }
    steps.push({
      label: "Configuration sync",
      detail: syncStatus === "Synced" ? "everything applied" : `applying the desired state (${syncStatus || "pending"})`,
      done: syncStatus === "Synced",
    })
    return steps
  })()

  // Add-on picks stamped at create (absent = the platform defaults).
  const addonStates = (c.addons as Record<string, boolean>) ?? null

  // Opt-in platform update: offered when the provider's pinned platform version is known and this cluster sits on
  // another one, or when its load balancer controller is the one of an earlier release (lb_controller_update: the
  // server compares the image the cluster carries with the one it would pin now). Applying is the customer's call,
  // never automatic.
  const chartVersion = (c.chart_version as string) || ""
  const legacyIngress = addonStates?.ingress === true
  const gatewayFabricAvailable = gatewayFabricChartSupported(chartVersion) && gatewayFabricKubernetesSupported(String(c.version ?? ""))
  const chartUpdate = !!platformVersion && !!chartVersion && chartVersion !== platformVersion
  const controllerUpdate = c.lb_controller_update === true
  const updateAvailable = chartUpdate || controllerUpdate
  const [platformOpen, setPlatformOpen] = useState(false)
  const [upgradeOpen, setUpgradeOpen] = useState(false)
  const [rotateOpen, setRotateOpen] = useState(false)
  // The worker to replace, and whether the server said it is the last Ready node of its group (then it asks again).
  const [replaceOf, setReplaceOf] = useState<{ name: string; lastReady: boolean } | null>(null)
  const [editOpen, setEditOpen] = useState(false)
  // The editor offers an autoscaled group's live count when autoscaling is switched off, and a count read long ago would
  // remove the nodes added since: read the cluster again first.
  const qc = useQueryClient()
  const [reading, setReading] = useState(false)
  const openEdit = async () => {
    if (groups.some((g) => g.autoscale)) {
      setReading(true)
      await qc.refetchQueries({ queryKey: ["cloud", pid, "KUBERNETES_CLUSTER"] })
      setReading(false)
    }
    setEditOpen(true)
  }
  const [oidcEditOpen, setOidcEditOpen] = useState(false)
  const [addonsOpen, setAddonsOpen] = useState(false)
  const [blockOpen, setBlockOpen] = useState(false)
  const [haOpen, setHaOpen] = useState(false)
  const cpReplicas = Number(c.cp_replicas) || 0
  const singleReplica = cpReplicas > 0 && cpReplicas < 3
  // Prefill from the synced picks, menu keys only; a cluster created before the addons menu
  // existed starts on the defaults (which mirror the chart's own).
  const [addonsDraft, setAddonsDraft] = useState<Record<string, boolean>>(() => {
    const synced = (c.addons as Record<string, boolean>) ?? {}
    return Object.fromEntries(ADDONS.map((a) => [a.key, synced[a.key] ?? a.on]))
  })
  const current = (c.version as string) ?? ""
  // Only versions the server would accept (same major; same minor higher patch, or minor+1) —
  // never offer downgrades or multi-minor jumps that would just 400. A target must also carry
  // every image variant the cluster's pools use, or the upgrade would 400 on the variant check.
  const usedVariants = [...new Set(groups.map((g) => String(g.image_variant ?? "")).filter(Boolean))]
  const upgradeTargets = versions.filter(
    (v) => isUpgradeTarget(current, v) && usedVariants.every((va) => variantsForVersion(v).includes(va)),
  )
  const [target, setTarget] = useState("")

  // Prefill the SET_OIDC form from the sync payload's oidc object (fields present only when
  // set); the legacy oidc_issuer string covers clusters synced before the object existed.
  const oidcData = (c.oidc as Record<string, unknown>) ?? {}
  const oidcInitial: OidcDraft = {
    issuerUrl: String(oidcData.issuer_url ?? c.oidc_issuer ?? ""),
    clientId: String(oidcData.client_id ?? ""),
    usernameClaim: String(oidcData.username_claim ?? ""),
    usernamePrefix: String(oidcData.username_prefix ?? ""),
    groupsClaim: String(oidcData.groups_claim ?? ""),
    groupsPrefix: String(oidcData.groups_prefix ?? ""),
  }

  const act = (action: string, data?: Record<string, any>) =>
    apiFetch<{ result?: any; warning?: string }>(`/project/${pid}/cloud/${resource.id}/action`, {
      method: "POST",
      body: data ? { action, data } : { action },
      cloud: scope,
    })

  const kubeconfig = useMutation({
    mutationFn: () => act("GET_KUBECONFIG"),
    onSuccess: (d) => {
      const kc = d?.result?.kubeconfig as string | undefined
      if (!kc) {
        toast.error("Kubeconfig is not ready yet")
        return
      }
      const blob = new Blob([kc], { type: "application/yaml" })
      const url = URL.createObjectURL(blob)
      const a = document.createElement("a")
      a.href = url
      a.download = `${name}-kubeconfig.yaml`
      a.click()
      URL.revokeObjectURL(url)
    },
    onError: (e: Error) => toast.error(e.message),
  })

  const rotate = useMutation({
    mutationFn: () => act("ROTATE_KUBECONFIG"),
    onSuccess: () => {
      // Nothing in the cached cluster payload changes — the control plane just re-issues its
      // certificates — so there is no optimistic patch to apply here.
      toast.success("Rotating — download a fresh kubeconfig in a minute")
      setRotateOpen(false)
    },
    onError: (e: Error) => toast.error(e.message),
  })

  const replace = useMutation({
    mutationFn: (m: { name: string; lastReady: boolean }) => act("REPLACE_MACHINE", { machine: m.name, confirm: m.lastReady }),
    onSuccess: () => {
      toast.success("Replacing the node: a new machine is being created in its place")
      setReplaceOf(null)
      void serversQ.refetch()
    },
    onError: (e: Error, m) => {
      // The last Ready node of a group: the server asks first. The dialog stays open with the warning.
      if (e instanceof ApiError && (e.details as { reason?: string } | undefined)?.reason === "last_ready_node") {
        setReplaceOf({ name: m.name, lastReady: true })
        return
      }
      toast.error(e.message)
    },
  })

  const upgrade = useMutation({
    mutationFn: () => act("UPGRADE", { version: target }),
    onSuccess: () => {
      toast.success(`Upgrade to ${target} started — control plane first, then node groups roll`)
      setUpgradeOpen(false)
      onPatch({ version: target })
    },
    onError: (e: Error) => toast.error(e.message),
  })

  return (
    <>
        <div className="space-y-6">
          <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
            <div className="border bg-card p-3">
              <div className="text-xs text-muted-foreground">Status</div>
              <div className="flex flex-wrap items-center gap-1.5">
                <StatusBadge status={(c.status as string) || undefined} />
                {attention ? <AttentionBadge /> : null}
              </div>
            </div>
            <div className="border bg-card p-3">
              <div className="text-xs text-muted-foreground">Version</div>
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="font-mono text-sm">{current || "—"}</span>
                {upgradeTargets.length > 0 ? <Badge variant="outline">Upgrade available</Badge> : null}
              </div>
            </div>
            <div className="border bg-card p-3">
              <div className="text-xs text-muted-foreground">Control plane</div>
              <div className="text-sm">
                {!cpReplicas ? "—"
                  : replicasMissing(c) ? `${String(c.cp_replicas_live)} of ${cpReplicas} replicas`
                    : `${cpReplicas} ${cpReplicas === 1 ? "replica" : "replicas"}`}
              </div>
            </div>
            <div className="border bg-card p-3">
              <div className="text-xs text-muted-foreground">Sync</div>
              <div className="text-sm">{(c.sync_status as string) || "—"}</div>
            </div>
          </div>

          <p className="text-xs text-muted-foreground">
            {resource.region ? (
              <>Availability zone: <span className="font-medium">{resource.region}</span> (the whole cluster lives here)</>
            ) : null}
            {(c.network_id as string) ? (
              <>
                {resource.region ? " · " : ""}Network: <span className="font-mono">{c.network_id as string}</span>
              </>
            ) : null}
          </p>

          <div className="flex flex-wrap gap-2">
            <Button size="sm" onClick={() => kubeconfig.mutate()} disabled={kubeconfig.isPending}>
              <Download className="size-4" /> {kubeconfig.isPending ? "Fetching…" : "Download kubeconfig"}
            </Button>
            <Button size="sm" variant="outline" onClick={() => setRotateOpen(true)}>
              Rotate kubeconfig
            </Button>
            <Button size="sm" variant="outline" onClick={() => setUpgradeOpen(true)}>
              Upgrade
            </Button>
            <Button size="sm" variant="outline" onClick={() => void openEdit()} disabled={reading}>
              Edit node groups
            </Button>
            {singleReplica && haOffer?.available ? (
              <Button size="sm" variant="outline" onClick={() => setHaOpen(true)}>
                Turn on high availability
              </Button>
            ) : null}
            <Button size="sm" variant="outline" onClick={() => setOidcEditOpen(true)}>
              Configure OIDC
            </Button>
            <Button size="sm" variant="outline" onClick={() => {
              const latest = (c.addons as Record<string, boolean>) ?? {}
              setAddonsDraft(Object.fromEntries(ADDONS.map((a) => [a.key, latest[a.key] ?? a.on])))
              setAddonsOpen(true)
            }}>
              Manage add-ons
            </Button>
            <Button size="sm" variant="destructive" onClick={onDeleted}>
              <Trash2 className="size-4" /> Delete
            </Button>
          </div>

          {singleReplica && haOffer ? (
            <p className="text-sm text-muted-foreground" data-testid="k8s-single-replica">
              The control plane has one replica: the cluster's API does not answer while the machine that runs it restarts. Your
              nodes and workloads keep running.{haOffer.available && !haOffer.message ? " For a cluster you depend on we recommend high availability." : ""}{" "}
              <Link to="/docs/guides/high-availability" className="underline underline-offset-4">What stops when</Link>
            </p>
          ) : null}
          {singleReplica && haOffer?.message ? (
            <p className="text-xs text-muted-foreground" data-testid="k8s-ha-message">{haOffer.message}</p>
          ) : null}

          {oidcInitial.issuerUrl && (
            <p className="text-xs text-muted-foreground">
              OIDC issuer: <span className="font-mono">{oidcInitial.issuerUrl}</span>
            </p>
          )}

          {updateAvailable && (
            <div className="flex flex-wrap items-center justify-between gap-3 border bg-card p-4" data-testid="k8s-platform-update">
              <div>
                <div className="text-sm font-medium">Platform update available</div>
                {chartUpdate ? (
                  <p className="text-xs text-muted-foreground">
                    A newer version of the managed platform components is available
                    (<span className="font-mono">{chartVersion}</span> → <span className="font-mono">{platformVersion}</span>).
                    Your Kubernetes version, workloads and data are not changed.
                  </p>
                ) : (
                  <p className="text-xs text-muted-foreground">
                    This cluster's load balancer controller is not the one of the platform's current release. The update
                    changes the load balancer controller only: no machine is replaced.
                  </p>
                )}
              </div>
              <Button size="sm" variant="outline" onClick={() => setPlatformOpen(true)}>
                Apply platform update
              </Button>
            </div>
          )}

          {(busy || attention) && (
            <div className={attention ? "border border-warning/50 bg-warning/5 p-4" : "border bg-card p-4"}>
              {/* A live region: the background poll turns "Working on it" into "Needs attention", and back. */}
              <div role="status" className="mb-3 flex items-center gap-2">
                {attention ? (
                  <AlertTriangle className="size-4 text-warning-text" />
                ) : (
                  <Loader2 className="size-4 animate-spin text-muted-foreground" />
                )}
                <span className="text-sm font-medium">
                  {attention ? "Needs attention — provisioning is not making progress" : "Working on it — this page refreshes itself"}
                </span>
              </div>
              {attention && (
                <p className="mb-3 text-sm text-muted-foreground">
                  This clears by itself when the cluster recovers. You can wait, change the node group as its line says,
                  delete and recreate the cluster, or contact the operator.
                </p>
              )}
              <ul className="grid gap-2">
                {progressSteps.map((s, i) => {
                  const firstPending = progressSteps.findIndex((x) => !x.done)
                  return (
                    <li key={i} className="flex items-start gap-2 text-sm">
                      {s.done ? (
                        <CheckCircle2 className="mt-0.5 size-4 text-success-text" />
                      ) : s.attention ? (
                        <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning-text" />
                      ) : i === firstPending ? (
                        <Loader2 className="mt-0.5 size-4 animate-spin text-muted-foreground" />
                      ) : (
                        <Circle className="mt-0.5 size-4 text-muted-foreground/40" />
                      )}
                      <span>
                        {s.attention && <span className="sr-only">Needs attention: </span>}
                        {s.label}
                        <span className="text-muted-foreground"> — {s.detail}</span>
                      </span>
                    </li>
                  )
                })}
              </ul>
            </div>
          )}

          {addonStates && (
            <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
              <span>Add-ons:</span>
              {ADDONS.filter((a) => addonStates[a.key]).map((a) => (
                <Badge key={a.key} variant="outline">{a.label}</Badge>
              ))}
              {legacyIngress && <Badge variant="outline">Legacy ingress-nginx — migration required</Badge>}
              {ADDONS.every((a) => !addonStates[a.key]) && !legacyIngress ? <span>none</span> : null}
            </div>
          )}

          {/* Why a PersistentVolumeClaim can sit Pending: what storage this cluster was given. */}
          {Array.isArray(c.storage_classes) && (
            (c.storage_classes as string[]).length === 0 ? (
              <div className="flex flex-wrap items-center justify-between gap-3 border border-warning/40 bg-warning/5 p-4 text-sm" data-testid="k8s-no-block-volumes">
                <div className="min-w-0 flex-1 basis-64">
                  <div className="font-medium">{c.rwx ? "No block volumes in this cluster" : "No storage in this cluster"}</div>
                  <p className="text-muted-foreground">
                    {c.rwx
                      ? "Its only storage is a NAS share (ReadWriteMany). "
                      : "The cluster has no StorageClass, so a PersistentVolumeClaim stays Pending. "}
                    {blockVolumes?.existing
                      ? "This location has block volumes: turning them on checks whether this cluster can use them."
                      : blockVolumes?.message ?? "Your platform operator decides whether Kubernetes clusters get block volumes."}
                  </p>
                  {blockVolumes?.existing && busy ? <p className="text-muted-foreground">Wait until the platform has finished its current work on the cluster.</p> : null}
                </div>
                {blockVolumes?.existing ? (
                  <Button size="sm" variant="outline" disabled={busy} onClick={() => setBlockOpen(true)}>Turn on block volumes</Button>
                ) : null}
              </div>
            ) : (
              <p className="text-xs text-muted-foreground">
                Storage: StorageClass <span className="font-mono">{(c.storage_classes as string[]).join(", ")}</span> (ReadWriteOnce)
                {c.rwx ? " · ReadWriteMany from a NAS share" : " · no ReadWriteMany: a RWX claim stays Pending"}
              </p>
            )
          )}

          <ClusterLoadBalancer
            pid={pid}
            mode={(c.load_balancer as string) || ""}
            gatewayFabric={addonStates?.nginxGatewayFabric === true}
            view={() => act("GET_LOAD_BALANCER")}
            release={(address) => act("RELEASE_LOAD_BALANCER_ADDRESS", { address })}
            resourceId={resource.id}
          />

          {workerGroup && (
            <p className="text-xs text-muted-foreground">
              Worker firewall: inbound traffic to the nodes is dropped except what security group{" "}
              <Button variant="link" className="h-auto p-0 font-mono text-xs" onClick={() => navigate(`/p/${pid}/security-groups/${workerGroup.id}`)}>
                {workerGroup.data?.securityGroup?.name as string}
              </Button>{" "}
              allows. Its rules are yours to change; removing one the cluster needs breaks the cluster.
            </p>
          )}

          <div className="overflow-hidden border bg-card">
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>Node group</TableHead>
                  <TableHead>Flavor</TableHead>
                  <TableHead>Desired</TableHead>
                  <TableHead>Ready</TableHead>
                  <TableHead>Phase</TableHead>
                  <TableHead>Status</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {groups.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={6} className="text-center text-sm text-muted-foreground">
                      No node groups reported yet.
                    </TableCell>
                  </TableRow>
                ) : (
                  groups.map((g, i) => (
                    <TableRow key={(g.name as string) ?? i}>
                      <TableCell className="font-medium">{(g.name as string) || "—"}</TableCell>
                      <TableCell className="font-mono text-xs">{(g.flavor_id as string) || "—"}</TableCell>
                      <TableCell className="font-mono text-sm">
                        {g.autoscale ? `${g.min}–${g.max} (auto)` : (g.count ?? g.replicas ?? "—")}
                      </TableCell>
                      <TableCell className="font-mono text-sm">{g.ready_replicas ?? "—"}</TableCell>
                      <TableCell className="text-sm">{(g.phase as string) || "—"}</TableCell>
                      <TableCell className="max-w-md whitespace-normal text-sm">
                        {groupProgress(g) ? (
                          <span className="flex flex-col items-start gap-1">
                            {groupProgress(g)?.attention ? <AttentionBadge /> : null}
                            <span className="text-muted-foreground">{progressText(groupProgress(g), g.autoscale === true)}</span>
                            {/* The machines that need attention, by name: a worker that never joined may have no row
                                in the instance list below (it is built from the project's synced servers). */}
                            {(groupProgress(g)?.machineNames ?? []).map((name) => (
                              <span key={name} className="flex flex-wrap items-center gap-2">
                                <span className="font-mono text-xs">{name}</span>
                                <Button size="sm" variant="outline" aria-label={`Replace machine ${name}`} onClick={() => setReplaceOf({ name, lastReady: false })}>
                                  Replace
                                </Button>
                              </span>
                            ))}
                          </span>
                        ) : (
                          "—"
                        )}
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </div>

          {/* An older chart does not read the choice and the API refuses it (kamaji.AnnouncersChartVersion). */}
          {(groups.some((g) => g.autoscale) && chartAtLeast(chartVersion, 3, 0)) || c.fixed_nodes_announce ? (
            <FixedNodesAnnounce
              c={c}
              onSet={async (enabled) => {
                await act("SET_FIXED_NODES_ANNOUNCE", { enabled })
                onPatch({ fixed_nodes_announce: enabled, announcing_groups: [] })
                await qc.invalidateQueries({ queryKey: ["cloud", pid, "KUBERNETES_CLUSTER"] })
              }}
            />
          ) : null}

          {/* The pool's actual VMs — click through to the server page (console, metrics, volumes). */}
          <div className="overflow-hidden border bg-card">
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead>Instance</TableHead>
                  <TableHead>Node group</TableHead>
                  <TableHead>Status</TableHead>
                  <TableHead>IPs</TableHead>
                  <TableHead><span className="sr-only">Actions</span></TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {instances.length === 0 ? (
                  <TableRow>
                    <TableCell colSpan={5} className="text-center text-sm text-muted-foreground">
                      {serversQ.isLoading ? "Loading instances…" : "No worker instances yet."}
                    </TableCell>
                  </TableRow>
                ) : (
                  instances.map((it) => (
                    <TableRow
                      key={it.r.id}
                      className="cursor-pointer"
                      onClick={() => navigate(`/p/${pid}/servers/${it.r.id}`)}
                    >
                      <TableCell className="font-mono text-xs font-medium hover:underline">{it.name}</TableCell>
                      <TableCell className="text-sm">{it.group}</TableCell>
                      <TableCell><StatusBadge status={it.status || undefined} /></TableCell>
                      <TableCell className="font-mono text-xs">{it.ips || "—"}</TableCell>
                      <TableCell className="text-right">
                        <Button
                          size="sm"
                          variant="ghost"
                          aria-label={`Replace ${it.name}`}
                          onClick={(e) => {
                            e.stopPropagation()
                            setReplaceOf({ name: it.name, lastReady: false })
                          }}
                        >
                          Replace
                        </Button>
                      </TableCell>
                    </TableRow>
                  ))
                )}
              </TableBody>
            </Table>
          </div>
        </div>

        {/* Modern curated menu; the server preserves legacy ingress and omitted newer picks. */}
        <Dialog open={addonsOpen} onOpenChange={setAddonsOpen}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Manage add-ons</DialogTitle>
              <DialogDescription>
                Controller changes are explicit. Disabling a controller can stop application traffic.
                Gateway API schemas are retained; applications own Gateway, HTTPRoute and listener TLS.
                Legacy ingress-nginx is preserved and needs a separate operator traffic migration.
              </DialogDescription>
            </DialogHeader>
            <div className="grid gap-3 py-2">
              {ADDONS.map((a) => (
                <div key={a.key} className="flex items-center justify-between gap-3">
                  <div>
                    <Label htmlFor={`m-addon-${a.key}`} className="text-sm">{a.label}</Label>
                    <p className="text-xs text-muted-foreground">{a.hint}</p>
                  </div>
                  <Switch
                    id={`m-addon-${a.key}`}
                    disabled={a.key === "nginxGatewayFabric" && (legacyIngress || !gatewayFabricAvailable)}
                    checked={addonsDraft[a.key] ?? false}
                    onCheckedChange={(on) => setAddonsDraft({ ...addonsDraft, [a.key]: on })}
                  />
                </div>
              ))}
            </div>
            {c.load_balancer === "default" && (
              <p className="text-sm text-muted-foreground" data-testid="ngf-public-address">
                Services of type LoadBalancer get a public address on this cluster, and NGINX Gateway Fabric makes one per
                Gateway: each Gateway takes a public address, billed and counted in your quota.
              </p>
            )}
            {(legacyIngress || !gatewayFabricAvailable) && (
              <p className="text-sm text-muted-foreground">
                {legacyIngress ? "Existing ingress traffic is not automatically migrated. Contact your operator before changing controllers." : "Gateway Fabric requires platform chart 0.1.10 or later. Apply an offered platform update first."}
              </p>
            )}
            <DialogFooter>
              <Button variant="outline" onClick={() => setAddonsOpen(false)}>Cancel</Button>
              <Button
                onClick={() => {
                  act("SET_ADDONS", { addons: addonsDraft })
                    .then(() => {
                      onPatch({ addons: { ...(addonStates ?? {}), ...addonsDraft } })
                      toast.success("Add-on changes are being applied")
                      setAddonsOpen(false)
                    })
                    .catch((e: Error) => toast.error(e.message))
                }}
              >
                Apply
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>

        {/* Platform update — opt-in re-pin onto the provider's current platform version. */}
        <Dialog open={platformOpen} onOpenChange={setPlatformOpen}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Apply platform update</DialogTitle>
              {chartUpdate ? (
                <DialogDescription>
                  Updates the cluster's managed platform components from{" "}
                  <span className="font-mono">{chartVersion}</span> to{" "}
                  <span className="font-mono">{platformVersion}</span>. This does not migrate existing ingress traffic or convert Ingress resources to Gateway API. Components restart with a
                  rolling update; if the node template changed, worker nodes are replaced one at a
                  time (a new node comes up and is drained into before the old one is removed).
                  The hosted API server can be replaced once: requests to it can then fail for some seconds. If another
                  cluster at this location is being updated just now, you are asked to try again in a few minutes.
                  Your Kubernetes version, workloads and data are untouched.
                </DialogDescription>
              ) : (
                <DialogDescription>
                  Updates the load balancer controller only: no machine is replaced. The controller runs on the
                  platform, beside the cluster's control plane, and its one pod is restarted on the platform's current
                  release: for that moment a change to a Service of type LoadBalancer waits, and the addresses that are served
                  keep answering. The platform version stays <span className="font-mono">{chartVersion}</span>; your
                  Kubernetes version, nodes, workloads and data are untouched.
                </DialogDescription>
              )}
            </DialogHeader>
            <DialogFooter>
              <Button variant="outline" onClick={() => setPlatformOpen(false)}>Cancel</Button>
              <Button
                onClick={() => {
                  act("APPLY_PLATFORM_UPDATE")
                    .then(() => {
                      onPatch({ chart_version: platformVersion || chartVersion, lb_controller_update: false, sync_status: "OutOfSync" })
                      toast.success("Platform update started")
                      setPlatformOpen(false)
                    })
                    .catch((e: Error) => toast.error(e.message))
                }}
              >
                Apply update
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>

        {/* Upgrade */}
        <Dialog open={upgradeOpen} onOpenChange={setUpgradeOpen}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Upgrade cluster</DialogTitle>
              <DialogDescription>
                The control plane upgrades first: its new API servers start before the old ones stop, and requests to
                the API can fail for some seconds. Then node groups rotate to the new version's image — a new node comes up and is drained into before the old one is removed.
                All groups roll at once, so the project needs temporary capacity for one extra instance per
                node group; at the quota ceiling the rollout waits until room frees up, then continues.
              </DialogDescription>
            </DialogHeader>
            {upgradeTargets.length === 0 ? (
              <p className="py-2 text-sm text-muted-foreground">
                This cluster is up to date — none of the offered versions is a valid upgrade
                from <span className="font-mono">{current || "the current version"}</span>. Upgrades go one minor
                version at a time (or to a newer patch of the same minor).
              </p>
            ) : (
              <div className="grid gap-2 py-2">
                <Label>Target version (current: {current || "—"})</Label>
                <Select value={target} onValueChange={setTarget}>
                  <SelectTrigger>
                    <SelectValue placeholder="Pick a version" />
                  </SelectTrigger>
                  <SelectContent>
                    {upgradeTargets.map((v) => (
                      <SelectItem key={v} value={v}>{v}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            )}
            <DialogFooter>
              <Button variant="outline" onClick={() => setUpgradeOpen(false)}>
                {upgradeTargets.length === 0 ? "Close" : "Cancel"}
              </Button>
              {upgradeTargets.length > 0 && (
                <Button onClick={() => upgrade.mutate()} disabled={!upgradeTargets.includes(target) || upgrade.isPending}>
                  {upgrade.isPending ? "Starting…" : "Upgrade"}
                </Button>
              )}
            </DialogFooter>
          </DialogContent>
        </Dialog>

        {/* Replace one worker: the way out for a machine that failed its one join */}
        <Dialog open={!!replaceOf} onOpenChange={(o) => !o && setReplaceOf(null)}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Replace this node</DialogTitle>
              <DialogDescription>
                Deletes the machine <span className="font-mono">{replaceOf?.name}</span> and creates a new one in its
                place, on the same host. The node count and your quota stay as they are. A node that joined is drained
                first; what is on its own disk is lost, persistent volumes are kept.
              </DialogDescription>
            </DialogHeader>
            {replaceOf?.lastReady ? (
              <p role="alert" className="border border-warning/50 bg-warning/5 p-3 text-sm">
                This is the last Ready node of its node group. Its pods have nowhere to run in the group until the new
                node is Ready, which takes several minutes.
              </p>
            ) : null}
            <DialogFooter>
              <Button variant="outline" onClick={() => setReplaceOf(null)}>Cancel</Button>
              <Button variant="destructive" onClick={() => replaceOf && replace.mutate(replaceOf)} disabled={replace.isPending}>
                {replace.isPending ? "Replacing…" : replaceOf?.lastReady ? "Replace anyway" : "Replace"}
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>

        {/* Rotate kubeconfig — destructive for anyone holding the old one, so confirm */}
        <Dialog open={rotateOpen} onOpenChange={setRotateOpen}>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Rotate kubeconfig</DialogTitle>
              <DialogDescription>
                Issues fresh cluster credentials and restarts the control plane. Every kubeconfig
                downloaded before now stops working, including any in CI. Download a new one
                afterwards.
              </DialogDescription>
            </DialogHeader>
            <DialogFooter>
              <Button variant="outline" onClick={() => setRotateOpen(false)}>Cancel</Button>
              <Button variant="destructive" onClick={() => rotate.mutate()} disabled={rotate.isPending}>
                {rotate.isPending ? "Rotating…" : "Rotate"}
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>

        {blockOpen && (
          <BlockVolumesDialog
            name={name}
            onClose={() => setBlockOpen(false)}
            onEnable={async (makeDefault) => {
              const d = await act("ENABLE_BLOCK_VOLUMES", { makeDefault })
              const classes = (d?.result?.storageClasses as string[] | undefined) ?? []
              toast.success(`Block volumes are being added: StorageClass ${classes.join(", ")}`)
              onPatch({ storage_classes: classes })
              setBlockOpen(false)
            }}
          />
        )}

        {haOpen && (
          <HighAvailabilityDialog
            pid={pid}
            scope={scope}
            c={c}
            message={haOffer?.message}
            onClose={() => setHaOpen(false)}
            onEnable={async () => {
              const done = await act("SET_HA", { ha: true })
              onPatch({ cp_replicas: 3, cp_replicas_live: c.cp_replicas_live ?? c.cp_replicas, sync_status: "OutOfSync" })
              toast.success("The control plane is growing to three replicas")
              // Not what the dialog said: the location's answer changed since the page read it.
              if (done?.warning && done.warning !== haOffer?.message) toast.warning(done.warning, { duration: 30_000 })
              setHaOpen(false)
            }}
          />
        )}

        {/* Edit node groups: prefilled rows → SET_NODE_GROUPS */}
        {editOpen && (
          <EditNodeGroupsDialog
            initial={dataGroupsToRows(c)}
            flavors={flavors}
            variants={variantsForVersion(current)}
           
            onClose={() => setEditOpen(false)}
            onSubmit={async (rows) => {
              await act("SET_NODE_GROUPS", { nodeGroups: groupsToData(rows) })
              onPatch({ node_groups: rowsToSyncGroups(rows) })
              toast.success("Node groups update started")
              setEditOpen(false)
            }}
          />
        )}

        {/* OIDC: prefilled form → SET_OIDC (empty issuer = disable) */}
        {oidcEditOpen && (
          <OidcEditDialog
            initial={oidcInitial}
            onClose={() => setOidcEditOpen(false)}
            onSubmit={async (oidc) => {
              await act("SET_OIDC", { oidc })
              onPatch({ oidc: oidcToSyncShape(oidc), oidc_issuer: oidc.issuerUrl ?? "" })
              toast.success(oidc.issuerUrl ? "OIDC update started" : "OIDC is being disabled")
              setOidcEditOpen(false)
            }}
          />
        )}
    </>
  )
}

// Which nodes announce the addresses of the cluster's own MetalLB. Off by default: with it on, a Service with
// externalTrafficPolicy Local whose pods are on autoscaled nodes alone is not answered, and while all fixed nodes are down
// nothing is, until the portal notices.
function FixedNodesAnnounce({ c, onSet }: { c: Cluster; onSet: (enabled: boolean) => Promise<void> }) {
  const on = c.fixed_nodes_announce === true
  const named = (c.announcing_groups as string[] | undefined) ?? []
  const set = useMutation({ mutationFn: onSet, onError: (e: Error) => toast.error(e.message) })
  return (
    <div className="flex items-start justify-between gap-4 border bg-card p-4">
      <div>
        <Label htmlFor="k8s-fixed-announce" className="text-sm">Only fixed node groups answer for load balancer addresses</Label>
        <div id="k8s-fixed-announce-hint" className="mt-1 grid gap-1 text-xs text-muted-foreground">
          <p>
            For Services on the cluster's own MetalLB, not on the ProxCloud load balancer. A node that joins answers for all
            their addresses for a moment, which cuts connections. With this on, a node the autoscaler adds does not. Turning
            it on or off can move addresses once.
          </p>
          <p>
            With it on, the address of a Service with <code>externalTrafficPolicy: Local</code> whose pods run only on
            autoscaled nodes does not answer. And when all nodes of the fixed groups are down, no address answers for up to
            about 15 minutes, until the autoscaled nodes take over. Opening this page makes that sooner.
          </p>
        </div>
        {on ? (
          <p className="mt-1 text-xs" data-testid="k8s-announcing">
            {named.length > 0
              ? `In effect: the nodes of ${named.join(", ")} answer.`
              : "Not in effect yet, all nodes answer: one node group must autoscale, and those with a fixed size need two ready nodes together that no NoSchedule or NoExecute taint keeps pods off."}
          </p>
        ) : null}
      </div>
      <Switch id="k8s-fixed-announce" checked={on} disabled={set.isPending} aria-describedby="k8s-fixed-announce-hint" onCheckedChange={(v) => set.mutate(v)} />
    </div>
  )
}

// Turning block volumes on. A cluster that has a default StorageClass already is refused first, in a text that names both
// classes and asks for makeDefault: the dialog shows it, and the second press confirms the change.
function BlockVolumesDialog({ name, onClose, onEnable }: {
  name: string
  onClose: () => void
  onEnable: (makeDefault: boolean) => Promise<void>
}) {
  const [change, setChange] = useState("")
  const enable = useMutation({
    mutationFn: () => onEnable(!!change),
    onError: (e: Error) => {
      if (e.message.includes("makeDefault")) setChange(e.message.replace(/ *Send makeDefault.*$/, ""))
    },
  })
  const refused = enable.isError && !enable.error.message.includes("makeDefault")
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Turn on block volumes for {name}</DialogTitle>
          <DialogDescription>
            Adds the storage add-on with a StorageClass for ReadWriteOnce volumes. Each volume your claims make is billed
            like a volume of the project until it is deleted. No node is replaced.
          </DialogDescription>
        </DialogHeader>
        {change ? <p role="alert" className="border border-warning/40 bg-warning/5 p-3 text-sm">{change}</p> : null}
        {refused ? <p role="alert" className="text-sm text-destructive">{enable.error.message}</p> : null}
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button onClick={() => enable.mutate()} disabled={enable.isPending}>
            {enable.isPending ? "Working…" : change ? "Turn on and change the default" : "Turn on"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// Three control plane replicas for a cluster that has one: what it does, what it costs, and that there is no way back.
function HighAvailabilityDialog({ pid, scope, c, message, onClose, onEnable }: {
  pid: string
  scope: CloudScope | undefined
  c: Cluster
  message?: string
  onClose: () => void
  onEnable: () => Promise<void>
}) {
  // The attributes billing reads off a cluster (internal/cloud/billingresource/kubernetescluster.go), now and after.
  const resources = [Number(c.cp_replicas), 3].map((n): BillingResource => ({
    resourceId: `replicas:${n}`,
    resourceType: "kubernetes_cluster",
    values: {
      display_name: c.name, version: c.version, status: c.status, endpoint: c.endpoint ?? "", cp_replicas: n,
      node_groups: ((c.node_groups as unknown[]) ?? []).length,
    },
  }))
  const prices = usePricePreview(pid, scope, resources)
  const [now, then] = resources.map((r) => prices.data?.get(r.resourceId))
  const [before, after] = [monthlyPrice(now), monthlyPrice(then)]
  const currency = then?.currency || "USD"
  const failed = priceError(prices, resources.map((r) => r.resourceId))
  const priced = prices.isSuccess && !failed // no way back: nothing is sent before its price was read
  const enable = useMutation({ mutationFn: onEnable })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Turn on high availability for {String(c.name ?? "")}</DialogTitle>
          <DialogDescription>
            The control plane gets three replicas instead of {String(c.cp_replicas)}. This cannot be turned off again.
            While it is applied the replica you have now is replaced once, and API requests can fail for some seconds.
            Your nodes and workloads keep running.
          </DialogDescription>
        </DialogHeader>
        {failed ? (
          <div role="alert" className="flex items-center justify-between gap-3 text-sm text-destructive">
            The price could not be read: {failed}
            <Button size="sm" variant="outline" onClick={() => void prices.refetch()} disabled={prices.isFetching}>Try again</Button>
          </div>
        ) : <p className="text-sm" data-testid="k8s-ha-price">
          {after !== undefined
            ? `Control plane: ${fmtMoney(after, currency)} a month instead of ${before !== undefined ? fmtMoney(before, currency) : "nothing"}. An estimate at your project's price plan, before tax. Your quota does not change.`
            : priced ? "No price is published for the control plane. Your quota does not change." : "Reading the price…"}
        </p>}
        {message ? <p role="note" className="border border-warning/40 bg-warning/5 p-3 text-sm">{message}</p> : null}
        {enable.isError ? <p role="alert" className="text-sm text-destructive">{enable.error.message}</p> : null}
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button onClick={() => enable.mutate()} disabled={enable.isPending || !priced}>
            {enable.isPending ? "Working…" : "Turn on"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function OidcEditDialog({
  initial, onClose, onSubmit,
}: {
  initial: OidcDraft
  onClose: () => void
  onSubmit: (oidc: Record<string, string>) => Promise<void>
}) {
  const [oidc, setOidc] = useState<OidcDraft>(initial)
  const [pending, setPending] = useState(false)
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>OIDC authentication</DialogTitle>
          <DialogDescription>
            Point the cluster's API server at your own identity provider. You manage RBAC bindings for OIDC users.
          </DialogDescription>
        </DialogHeader>
        <div className="grid gap-4 py-2">
          <OidcFields value={oidc} onChange={setOidc} idPrefix="oidc-edit" />
          <p className="text-xs text-muted-foreground">
            Leave the issuer URL empty to disable OIDC authentication on this cluster.
          </p>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button
            onClick={() => {
              setPending(true)
              onSubmit(oidcToBody(oidc))
                .catch((e: Error) => toast.error(e.message))
                .finally(() => setPending(false))
            }}
            disabled={pending}
          >
            {pending ? "Applying…" : "Apply"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function EditNodeGroupsDialog({
  initial, flavors, variants, onClose, onSubmit,
}: {
  initial: NodeGroupRow[]
  flavors: FlavorOption[]
  variants: string[]
  onClose: () => void
  onSubmit: (rows: NodeGroupRow[]) => Promise<void>
}) {
  const [groups, setGroups] = useState<NodeGroupRow[]>(initial)
  const [pending, setPending] = useState(false)
  const valid = groups.length > 0 && groups.every(groupValid)
  // A group scaled below the number of hosts it runs on loses every worker on at least one of
  // them, and a volume on a host's local storage cannot follow its pod to another host. An
  // autoscaled group can go down to its minimum; one whose limits are as they were is not news.
  const emptied = groups.filter((g) => {
    const before = initial.find((x) => x.name === g.name)
    const was = before?.hostsInUse ?? 0
    const now = Number(g.autoscale ? g.min : g.count)
    const same = g.autoscale && before?.autoscale && g.min === before.min && g.max === before.max
    return was > 1 && !same && Number.isFinite(now) && now >= 1 && now < was && !limitsProblem(g)
  })
  const hostsText = (g: NodeGroupRow) => {
    const before = initial.find((x) => x.name === g.name)
    const was = before?.hostsInUse ?? 0
    const runs = `Node group “${g.name}” runs on ${before?.autoscale ? "up to " : ""}${was} hosts.`
    if (!g.autoscale) {
      return `${runs} With ${g.count} ${Number(g.count) === 1 ? "node" : "nodes"}, every worker on at least one host is removed. A volume on that host's local storage stays there, and a pod that uses it cannot start on another host.`
    }
    const low = `${runs} With a minimum of ${g.min}, the last worker on a host can be removed when no running pod needs it. A volume on that host's local storage stays there`
    return Number(g.max) < was
      ? `${low}, and with a maximum of ${g.max} at least one host may get no worker again: a pod that uses such a volume then cannot start. Set both to ${was} or more if your pods keep volumes on every host.`
      : `${low}, and a pod that uses it waits until a worker was added on that host again.`
  }
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>Edit node groups</DialogTitle>
          <DialogDescription>
            Add, remove or resize node groups. Removing a group deletes its nodes; workloads reschedule onto the
            remaining groups.
          </DialogDescription>
        </DialogHeader>
        <NodeGroupsEditor groups={groups} setGroups={setGroups} flavors={flavors} variants={variants} />
        {emptied.map((g) => (
          <p key={g.name} role="alert" className="border border-warning/50 bg-warning/5 p-3 text-sm">
            {hostsText(g)}
          </p>
        ))}
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button
            onClick={() => {
              setPending(true)
              onSubmit(groups)
                .catch((e: Error) => toast.error(e.message))
                .finally(() => setPending(false))
            }}
            disabled={!valid || pending}
          >
            {pending ? "Applying…" : "Apply changes"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
