// TemplateUpdatesPage — newer VM and sandbox templates published on GitHub Packages (ghcr.io).
// Backed by /admin/template-updates (docs/template-updates.md). Every GitHub call uses the token of
// the GitHub integration; without it the page asks for one instead of listing anonymously.

import { Fragment, useEffect, useMemo, useRef, useState } from "react"
import { Link } from "react-router-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { PageHeader } from "@/components/layout/PageHeader"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Checkbox } from "@/components/ui/checkbox"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import { ApiError, apiFetch } from "@/lib/api"
import { TemplateCatalogPanel } from "@/components/TemplateCatalogPanel"
import { useTemplateCatalog, type CatalogStatus } from "@/lib/useTemplateCatalog"
import { hasPermission, useAdminMe } from "@/lib/auth"
import { fmtDateTime, timeAgo } from "@/lib/format"
import { useTabParam } from "@/lib/hooks"

type RateLimit = { limit: number; remaining: number; used: number; reset: string; resource?: string }
export type Status = {
  configured: boolean
  integrationId?: string
  login?: string
  scopes?: string[]
  rateLimit?: RateLimit
  error?: string
  vmUpdatesEnabled: boolean
  sandboxMirrorEnabled: boolean
}
type Skipped = { tag: string; digest: string; reason: string }
type VerifiedVM = {
  package: string
  tag: string
  digest: string
  createdAt: string
  diskDigest: string
  diskBytes: number
  manifestSha256: string
  manifest: { build_version: string; source_commit: string; disk: { virtual_size_bytes: number } }
}
type InstalledVM = { serviceId: string; serviceName: string; node: string; vmid: number; version: string; sourceDigest?: string; published: boolean; withdrawn?: boolean }
type Withdrawal = { id: string; package: string; tag: string; reason: string; actor: string; at: string; vmid?: number }
export type VMLine = {
  line: string
  package: string
  os: string
  variant: "os" | "kubernetes"
  kubernetesVersion?: string
  latest?: VerifiedVM
  skipped?: Skipped[]
  installed: InstalledVM[]
  updateAvailable: boolean
  latestWithdrawn?: Withdrawal
}
type SandboxCandidate = { name: string; package: string; tag: string; digest: string; createdAt: string; reference: string }
type PinnedSandbox = { serviceId: string; serviceName: string; template: string; image: string; digest: string }
type SandboxRow = { name: string; latest?: SandboxCandidate; skipped?: Skipped[]; pinned: PinnedSandbox[]; updateAvailable: boolean }
type Discovery = {
  vm: VMLine[]
  sandbox: SandboxRow[]
  checkedAt: string
  rateLimit?: RateLimit
  providers: { id: string; name: string; error?: string }[]
}
type Receipt = {
  id: string
  payload: { package: string; tag: string; digest: string; serviceId: string; node: string; importStorage: string; diskStorage: string }
  requestedBy: string
  createdAt: string
  updatedAt: string
  step: string
  vmid?: number
  code?: string
  message?: string
  warnings?: string[]
}
type History = { items: Receipt[]; jobs: Record<string, { state: string; attempts: number; maxAttempts: number; lastError?: string }> }
type SmokeSummary = { jobId: string; step?: string; result?: "PASS" | "FAIL"; code?: string; message?: string; startedAt?: string; finishedAt?: string }
export type TemplateState = {
  id: string
  package: string
  tag: string
  digest: string
  os: string
  variant: "os" | "kubernetes"
  kubernetesVersion?: string
  buildVersion: string
  slug: string
  serviceId: string
  node: string
  vmid?: number
  templateName?: string
  state: string
  smoke?: SmokeSummary
  withdrawal?: Withdrawal
  importedAt: string
  requestedBy: string
  publishedOnLine: number
  versionsMapLine?: string
  actions: { smoke: boolean; publish: boolean; withdraw: boolean; delete?: boolean; lastPublished: boolean; lastOnProviders?: string[]; nodesLosingLast?: string[] }
  warnings?: string[]
}
type SmokeReceipt = {
  id: string
  payload: { tag: string; digest: string; node: string; templateVmid: number }
  auto?: boolean
  requestedBy: string
  createdAt: string
  step: string
  vmid?: number
  result?: string
  code?: string
  message?: string
  startedAt?: string
  finishedAt?: string
  keyFingerprint?: string
  checks?: { osPrettyName?: string; cloudInitStatus?: string; rootFsBytes?: number; templateDiskBytes?: number; kubelet?: string }
  warnings?: string[]
}
export type Templates = { items: TemplateState[]; smokes: SmokeReceipt[]; vmUpdatesEnabled: boolean }
export type Placement = { configuredImportStorage: string; nodes: { node: string; importStorages: string[]; diskStorages: string[] }[] }
type SandboxPin = { id: string; template: string; registry: string; tag: string; digest: string; ref: string; action: string; previous?: string; serviceId: string; actor: string; at: string; mirrorJob: string }
type SandboxReceipt = {
  id: string
  payload: { action: "mirror" | "rollback"; serviceId: string; name: string; registry: string; tag: string; digest: string }
  requestedBy: string
  createdAt: string
  updatedAt: string
  step: string
  code?: string
  message?: string
  warnings?: string[]
}
type SandboxImageState = {
  serviceId: string
  serviceName: string
  name: string
  prepull: string[]
  pin?: SandboxPin
  pulled: number
  total: number
  templates: { template: string; image: string; switched: boolean }[]
  imagesYaml?: string
  error?: string
}
type SandboxState = { enabled: boolean; items: SandboxReceipt[]; jobs: History["jobs"]; pins: SandboxPin[]; states: SandboxImageState[] }
type Provider = { id: string; name: string; config?: { provider?: string }; status?: string }

const BASE = "/admin/template-updates"
const short = (d?: string) => (d ? d.replace("sha256:", "").slice(0, 12) : "")
const gib = (b: number) => `${(b / 2 ** 30).toFixed(b < 2 ** 30 ? 2 : 1)} GiB`

// A refusal in plain words: the server's message with its error code, and the
// publisher's withdrawal reason and advisory when the refusal names them
// (digest_withdrawn_upstream carries reason/since/advisory in details).
export function apiErrText(e: unknown): string {
  if (!(e instanceof ApiError)) return e instanceof Error ? e.message : String(e)
  const d = e.details ?? {}
  let text = d.code ? `${e.message} (${d.code})` : e.message
  if (d.code === "digest_withdrawn_upstream") {
    text += ` — withdrawn upstream${d.since ? ` since ${d.since}` : ""}${d.reason ? `: ${d.reason}` : ""}`
    if (typeof d.advisory === "string" && d.advisory) text += ` Advisory: ${d.advisory}`
  }
  return text
}

function RateLimitNote({ rl }: { rl?: RateLimit }) {
  if (!rl) return null
  return (
    <span className="text-xs text-muted-foreground">
      GitHub API: {rl.remaining}/{rl.limit} left, resets {fmtDateTime(rl.reset)}
    </span>
  )
}

export default function TemplateUpdatesPage() {
  const qc = useQueryClient()
  const { data: me } = useAdminMe()
  const canManage = hasPermission(me?.permissions, "admin:service:manage")
  const [tab, setTab] = useTabParam("vm")
  const [refresh, setRefresh] = useState(0)

  const status = useQuery({ queryKey: ["tu-status"], queryFn: () => apiFetch<Status>(`${BASE}/status`) })
  const configured = status.data?.configured && !status.data?.error
  const disc = useQuery({
    queryKey: ["tu-discovery", refresh],
    queryFn: () => apiFetch<Discovery>(refresh ? `${BASE}?refresh=1` : BASE),
    enabled: !!configured,
    retry: false,
  })
  // The signed catalog reader works without the GitHub integration.
  const catalog = useTemplateCatalog(refresh)
  const history = useQuery({
    queryKey: ["tu-history"],
    queryFn: () => apiFetch<History>(`${BASE}/history`),
    refetchInterval: (q) => (q.state.data?.items?.some((r) => !["succeeded", "failed"].includes(r.step)) ? 5000 : false),
  })

  const templates = useQuery({
    queryKey: ["tu-templates"],
    queryFn: () => apiFetch<Templates>(`${BASE}/templates`),
    refetchInterval: (q) => (q.state.data?.items?.some((t) => t.state === "smoke_running" || t.state === "importing") ? 5000 : false),
  })
  const [target, setTarget] = useState<VMLine | null>(null)
  const [action, setAction] = useState<{ kind: "smoke" | "publish" | "withdraw" | "delete"; t: TemplateState } | null>(null)
  const sbxEnabled = !!status.data?.sandboxMirrorEnabled
  const sbx = useQuery({
    queryKey: ["tu-sandbox"],
    queryFn: () => apiFetch<SandboxState>(`${BASE}/sandbox/state`),
    enabled: !!configured,
    refetchInterval: (q) =>
      q.state.data?.items?.some((r) => !["succeeded", "failed"].includes(r.step)) ||
      q.state.data?.states?.some((s) => s.total > 0 && (s.pulled < s.total || s.templates.some((t) => !t.switched)))
        ? 5000
        : false,
  })
  const [sbxTarget, setSbxTarget] = useState<{ row: SandboxRow; serviceId: string } | null>(null)
  const [sbxRollback, setSbxRollback] = useState<SandboxImageState | null>(null)
  const [publishAll, setPublishAll] = useState<VMLine | null>(null)

  return (
    <>
      <PageHeader
        title="Template updates"
        description="Newer VM templates and sandbox images published on GitHub Packages, compared with what this site runs."
        actions={
          <Button variant="outline" disabled={!configured || disc.isFetching} onClick={() => setRefresh((n) => n + 1)}>
            {disc.isFetching ? "Checking…" : "Check now"}
          </Button>
        }
      />

      <GitHubCard status={status.data} loading={status.isLoading} />

      <TemplateCatalogPanel data={catalog.data} loading={catalog.isLoading} error={catalog.error} canManage={canManage} />

      {configured && (
        <Tabs value={tab} onValueChange={setTab} className="mt-4">
          <TabsList>
            <TabsTrigger value="vm">VM templates</TabsTrigger>
            <TabsTrigger value="imported">Imported templates</TabsTrigger>
            <TabsTrigger value="sandbox">Sandbox templates</TabsTrigger>
            <TabsTrigger value="history">Jobs</TabsTrigger>
          </TabsList>
          {disc.error && (
            <Alert variant="destructive" className="mt-4">
              <AlertTitle>Could not check GitHub Packages</AlertTitle>
              <AlertDescription>{disc.error instanceof Error ? disc.error.message : String(disc.error)}</AlertDescription>
            </Alert>
          )}
          {disc.data?.providers.filter((p) => p.error).map((p) => (
            <Alert key={p.id} className="mt-4">
              <AlertTitle>{p.name}: installed state unknown</AlertTitle>
              <AlertDescription>{p.error} — its column shows nothing until the cluster can be read.</AlertDescription>
            </Alert>
          ))}
          <TabsContent value="vm">
            <VMTab rows={disc.data?.vm} loading={disc.isLoading} canManage={canManage} enabled={!!status.data?.vmUpdatesEnabled} onUpdate={setTarget} onPublishAll={setPublishAll} />
          </TabsContent>
          <TabsContent value="imported">
            <ImportedTab data={templates.data} loading={templates.isLoading} canManage={canManage} catalog={catalog.data} onAction={(kind, t) => setAction({ kind, t })} />
          </TabsContent>
          <TabsContent value="sandbox">
            <SandboxTab rows={disc.data?.sandbox} loading={disc.isLoading} state={sbx.data} enabled={sbxEnabled} canManage={canManage}
              onUpdate={(row, serviceId) => setSbxTarget({ row, serviceId })} onRollback={setSbxRollback} />
          </TabsContent>
          <TabsContent value="history">
            <HistoryTab data={history.data} loading={history.isLoading} />
            <SmokeHistory smokes={templates.data?.smokes} />
          </TabsContent>
          {disc.data && (
            <p className="mt-2 text-xs text-muted-foreground">
              Checked {timeAgo(disc.data.checkedAt)}. <RateLimitNote rl={disc.data.rateLimit} />
            </p>
          )}
        </Tabs>
      )}

      {sbxTarget && (
        <SandboxUpdateDialog row={sbxTarget.row} serviceId={sbxTarget.serviceId} onClose={() => setSbxTarget(null)}
          onQueued={() => { setSbxTarget(null); void qc.invalidateQueries({ queryKey: ["tu-sandbox"] }) }} />
      )}
      {sbxRollback && (
        <SandboxRollbackDialog state={sbxRollback} onClose={() => setSbxRollback(null)}
          onQueued={() => { setSbxRollback(null); void qc.invalidateQueries({ queryKey: ["tu-sandbox"] }) }} />
      )}
      {target && (
        <VMUpdateDialog
          line={target}
          onClose={() => setTarget(null)}
          onQueued={() => {
            setTarget(null)
            setTab("history")
            void qc.invalidateQueries({ queryKey: ["tu-history"] })
            void qc.invalidateQueries({ queryKey: ["tu-templates"] })
          }}
        />
      )}

      {publishAll && (
        <PublishAllDialog line={publishAll} catalog={catalog.data} onClose={() => {
          setPublishAll(null)
          void qc.invalidateQueries({ queryKey: ["tu-templates"] })
          void qc.invalidateQueries({ queryKey: ["tu-discovery"] })
          void qc.invalidateQueries({ queryKey: ["tu-history"] })
        }} />
      )}

      {action && (
        <LifecycleDialog
          kind={action.kind}
          t={action.t}
          catalog={catalog.data}
          onClose={() => setAction(null)}
          onDone={() => {
            setAction(null)
            void qc.invalidateQueries({ queryKey: ["tu-templates"] })
            void qc.invalidateQueries({ queryKey: ["tu-discovery"] })
          }}
        />
      )}
    </>
  )
}

function GitHubCard({ status, loading }: { status?: Status; loading: boolean }) {
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base">GitHub integration</CardTitle>
      </CardHeader>
      <CardContent className="space-y-2 text-sm">
        {loading ? (
          <span className="text-muted-foreground">Checking…</span>
        ) : !status?.configured ? (
          <Alert>
            <AlertTitle>Configure the GitHub integration</AlertTitle>
            <AlertDescription>
              Add a personal access token (classic) with <code>read:packages</code> under{" "}
              <Link to="/system/integrations" className="underline">System → Integrations → GitHub</Link>. Every GitHub
              call uses it, so checks are not rate-limited as anonymous; nothing is listed without it.
            </AlertDescription>
          </Alert>
        ) : status.error ? (
          <Alert variant="destructive">
            <AlertTitle>The GitHub token does not work</AlertTitle>
            <AlertDescription>
              {status.error}. Replace it under <Link to="/system/integrations" className="underline">Integrations</Link>.
            </AlertDescription>
          </Alert>
        ) : (
          <div className="flex flex-wrap items-center gap-3">
            <Badge variant="outline">Connected as {status.login}</Badge>
            {status.scopes?.map((s) => <Badge key={s} variant="secondary">{s}</Badge>)}
            <RateLimitNote rl={status.rateLimit} />
          </div>
        )}
        {status && !status.vmUpdatesEnabled && (
          <p className="text-xs text-muted-foreground">
            VM template imports are not enabled on this site (PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED); discovery still works.
          </p>
        )}
        {status && !status.sandboxMirrorEnabled && (
          <p className="text-xs text-muted-foreground">
            Sandbox image updates from the portal are not enabled on this site (PROXCLOUD_TEMPLATE_UPDATES_SANDBOX_ENABLED); use images.yaml and make upgrade.
          </p>
        )}
      </CardContent>
    </Card>
  )
}

function VMTab({ rows, loading, canManage, enabled, onUpdate, onPublishAll }: {
  rows?: VMLine[]; loading: boolean; canManage: boolean; enabled: boolean; onUpdate: (l: VMLine) => void; onPublishAll: (l: VMLine) => void
}) {
  return (
    <Card>
      <CardContent className="pt-6">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Template</TableHead>
              <TableHead>Latest published</TableHead>
              <TableHead>Installed on this site</TableHead>
              <TableHead>Status</TableHead>
              <TableHead />
            </TableRow>
          </TableHeader>
          <TableBody>
            {loading ? (
              <TableRow><TableCell colSpan={5} className="text-center text-muted-foreground">Checking GitHub Packages…</TableCell></TableRow>
            ) : !rows?.length ? (
              <TableRow><TableCell colSpan={5} className="text-center text-muted-foreground">No published VM artifacts were found.</TableCell></TableRow>
            ) : (
              rows.map((r) => (
                <TableRow key={r.line}>
                  <TableCell>
                    <div className="font-medium">{r.os}{r.variant === "kubernetes" ? ` · Kubernetes ${r.kubernetesVersion}` : ""}</div>
                    <div className="font-mono text-xs text-muted-foreground">{r.package}</div>
                  </TableCell>
                  <TableCell>
                    {r.latest ? (
                      <>
                        <div className="font-mono text-xs">{r.latest.tag}</div>
                        <div className="font-mono text-xs text-muted-foreground" title={r.latest.digest}>@{short(r.latest.digest)} · {gib(r.latest.diskBytes)} · {timeAgo(r.latest.createdAt)}</div>
                      </>
                    ) : (
                      <span className="text-muted-foreground">none valid</span>
                    )}
                    {r.latestWithdrawn && (
                      <div className="text-xs text-destructive" title={r.latestWithdrawn.reason}>
                        Withdrawn {fmtDateTime(r.latestWithdrawn.at)}: {r.latestWithdrawn.reason}
                      </div>
                    )}
                    {!!r.skipped?.length && (
                      <div className="text-xs text-warning-text" title={r.skipped.map((s) => `${s.tag}: ${s.reason}`).join("\n")}>
                        {r.skipped.length} newer tag(s) refused by contract checks
                      </div>
                    )}
                  </TableCell>
                  <TableCell className="text-xs">
                    {r.installed.length === 0 ? (
                      <span className="text-muted-foreground">—</span>
                    ) : (
                      r.installed.map((i) => (
                        <div key={`${i.serviceId}/${i.vmid}`}>
                          {i.serviceName} · {i.node} · VM {i.vmid} · {i.version || "unversioned"}
                          {i.sourceDigest ? ` · @${i.sourceDigest}` : ""}{i.withdrawn ? " (withdrawn)" : i.published ? "" : " (staged)"}
                        </div>
                      ))
                    )}
                  </TableCell>
                  <TableCell>
                    {r.latestWithdrawn ? <Badge variant="destructive">Withdrawn</Badge> : r.updateAvailable ? <Badge>Update available</Badge> : r.latest ? <Badge variant="secondary">Up to date</Badge> : null}
                  </TableCell>
                  <TableCell className="space-x-1 whitespace-nowrap text-right">
                    {r.latest && (
                      <Button size="sm" variant={r.updateAvailable ? "default" : "outline"} disabled={!canManage || !enabled || !!r.latestWithdrawn}
                        title={r.latestWithdrawn ? "This digest was withdrawn and can never be imported again" : !enabled ? "Not enabled on this site" : !canManage ? "Needs admin:service:manage" : undefined}
                        onClick={() => onUpdate(r)}>
                        Import…
                      </Button>
                    )}
                    {r.latest && (
                      <Button size="sm" variant="outline" disabled={!canManage || !enabled || !!r.latestWithdrawn}
                        title={r.latestWithdrawn ? "This digest was withdrawn" : !enabled ? "Not enabled on this site" : !canManage ? "Needs admin:service:manage" : "Import, smoke-test and publish this version on every node, one node at a time"}
                        onClick={() => onPublishAll(r)}>
                        Publish on all nodes…
                      </Button>
                    )}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
        <p className="mt-3 text-xs text-muted-foreground">
          An import always creates a <b>new</b>, staged template VM in pool pc-templates; existing templates are never changed or deleted.
          Smoke-test, publish and withdraw it under <i>Imported templates</i>.
        </p>
      </CardContent>
    </Card>
  )
}

function VMUpdateDialog({ line, onClose, onQueued }: { line: VMLine; onClose: () => void; onQueued: () => void }) {
  const latest = line.latest!
  const providers = useQuery({ queryKey: ["tu-providers"], queryFn: () => apiFetch<Provider[]>("/admin/service") })
  const pve = useMemo(() => (providers.data ?? []).filter((p) => p.config?.provider === "proxmox" && p.status !== "DISABLED"), [providers.data])
  const [serviceId, setServiceId] = useState("")
  const placement = useQuery({
    queryKey: ["tu-placement", serviceId],
    queryFn: () => apiFetch<Placement>(`${BASE}/placement/${encodeURIComponent(serviceId)}`),
    enabled: !!serviceId,
  })
  const [node, setNode] = useState("")
  const [importStorage, setImportStorage] = useState("")
  const [diskStorage, setDiskStorage] = useState("")
  const [confirm, setConfirm] = useState("")
  const nodeOpt = placement.data?.nodes.find((n) => n.node === node)

  const submit = useMutation({
    mutationFn: () =>
      apiFetch(`${BASE}/vm`, {
        method: "POST",
        body: { package: latest.package, digest: latest.digest, confirmDigest: confirm.trim(), serviceId, node, importStorage, diskStorage },
      }),
    onSuccess: () => {
      toast.success("Import queued")
      onQueued()
    },
    onError: (e) => toast.error(apiErrText(e)),
  })
  const ready = serviceId && node && importStorage && diskStorage && confirm.trim() === latest.digest

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>Import {latest.tag}</DialogTitle>
          <DialogDescription>
            The API downloads the disk by digest, verifies it (manifest sha256, SHA256SUMS, and Proxmox's own sha256 check on
            upload) and imports it as a new template. Nothing existing is modified.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3 text-sm">
          <dl className="grid grid-cols-[10rem_1fr] gap-x-3 gap-y-1">
            <dt className="text-muted-foreground">Artifact</dt><dd className="font-mono text-xs break-all">ghcr.io/mutex-solutions/{latest.package}@{latest.digest}</dd>
            <dt className="text-muted-foreground">Disk sha256</dt><dd className="font-mono text-xs break-all">{latest.diskDigest.replace("sha256:", "")}</dd>
            <dt className="text-muted-foreground">Size</dt><dd>{gib(latest.diskBytes)} file, {gib(latest.manifest.disk.virtual_size_bytes)} virtual</dd>
            <dt className="text-muted-foreground">Source commit</dt><dd className="font-mono text-xs">{latest.manifest.source_commit}</dd>
          </dl>
          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1">
              <Label>Proxmox provider</Label>
              <Select value={serviceId} onValueChange={(v) => { setServiceId(v); setNode(""); setImportStorage(""); setDiskStorage("") }}>
                <SelectTrigger><SelectValue placeholder="Pick a provider" /></SelectTrigger>
                <SelectContent>{pve.map((p) => <SelectItem key={p.id} value={p.id}>{p.name}</SelectItem>)}</SelectContent>
              </Select>
            </div>
            <div className="space-y-1">
              <Label>Node</Label>
              <Select value={node} onValueChange={(v) => {
                setNode(v)
                const o = placement.data?.nodes.find((n) => n.node === v)
                setImportStorage(o?.importStorages[0] ?? "")
                setDiskStorage("")
              }} disabled={!placement.data}>
                <SelectTrigger><SelectValue placeholder={placement.isLoading ? "Loading…" : "Pick a node"} /></SelectTrigger>
                <SelectContent>{placement.data?.nodes.map((n) => <SelectItem key={n.node} value={n.node}>{n.node}</SelectItem>)}</SelectContent>
              </Select>
            </div>
            <div className="space-y-1">
              <Label>Import storage (import content)</Label>
              <Select value={importStorage} onValueChange={setImportStorage} disabled={!nodeOpt}>
                <SelectTrigger><SelectValue placeholder="Pick a storage" /></SelectTrigger>
                <SelectContent>{nodeOpt?.importStorages.map((s) => <SelectItem key={s} value={s}>{s}</SelectItem>)}</SelectContent>
              </Select>
            </div>
            <div className="space-y-1">
              <Label>Template disk storage (images content)</Label>
              <Select value={diskStorage} onValueChange={setDiskStorage} disabled={!nodeOpt}>
                <SelectTrigger><SelectValue placeholder="Pick a storage" /></SelectTrigger>
                <SelectContent>{nodeOpt?.diskStorages.map((s) => <SelectItem key={s} value={s}>{s}</SelectItem>)}</SelectContent>
              </Select>
            </div>
          </div>
          {placement.error && <p className="text-xs text-destructive">{String((placement.error as Error).message)}</p>}
          {nodeOpt && nodeOpt.importStorages.length === 0 && (
            <p className="text-xs text-destructive">This node has no active storage with import content: enable it on a storage first.</p>
          )}
          <Alert>
            <AlertTitle>The import lands staged</AlertTitle>
            <AlertDescription>
              Tenants do not see it. A smoke test (boot a throwaway clone, guest agent, cloud-init, root disk growth
              {line.variant === "kubernetes" ? ", kubelet + containerd" : ""}) starts automatically when the import finishes;
              after it passes you can <b>Publish</b> it under <i>Imported templates</i>.
              {line.variant === "kubernetes"
                ? " A Kubernetes node image never joins the OS catalog: publishing marks it ready and shows the version-map line for the Kubernetes provider."
                : " Once published, the newest version is the default for new servers; older versions stay."}
            </AlertDescription>
          </Alert>
          <div className="space-y-1">
            <Label htmlFor="tu-confirm">Type or paste the exact digest to confirm</Label>
            <Input id="tu-confirm" className="font-mono text-xs" placeholder={latest.digest} value={confirm} onChange={(e) => setConfirm(e.target.value)} />
          </div>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button disabled={!ready || submit.isPending} onClick={() => submit.mutate()}>
            {submit.isPending ? "Queuing…" : "Import as new template"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// ── Publish on all nodes ──────────────────────────────────────────────────────────────────────

type PublishAllNode = { node: string; state: string; vmid?: number; code?: string; message?: string }
export type PublishAllReport = {
  digest: string; kubernetesVersion?: string; nodes: PublishAllNode[]; versionsLine?: string
  complete: boolean; nodesMissing: string[]; next: "advance" | "wait" | "blocked" | "done"; actions?: string[]
  // An advance that acted and then could not start its next job.
  error?: { code: string; message: string }
}
export const NODE_STATE: Record<string, { label: string; variant: "default" | "secondary" | "outline" | "destructive" }> = {
  published: { label: "Published", variant: "default" },
  ready_to_publish: { label: "Smoke test passed", variant: "secondary" },
  publish_failed: { label: "Publish refused", variant: "destructive" },
  smoke_running: { label: "Smoke test running", variant: "outline" },
  smoke_queued: { label: "Smoke test queued", variant: "outline" },
  staged: { label: "Imported, waits its turn", variant: "outline" },
  smoke_not_started: { label: "Smoke test not started", variant: "destructive" },
  smoke_failed: { label: "Smoke test failed", variant: "destructive" },
  importing: { label: "Importing", variant: "outline" },
  import_queued: { label: "Import queued", variant: "outline" },
  import_failed: { label: "Import failed", variant: "destructive" },
  missing: { label: "Not imported, waits its turn", variant: "outline" },
  present_unmanaged: { label: "Copy not made by the portal", variant: "secondary" },
  skipped: { label: "Skipped", variant: "secondary" },
}

// PublishAllDialog drives one digest to published on every node of a provider. The server does one step per POST
// (publish what passed, then start at most one import or smoke test); the dialog reads the report every 15 s and
// posts again while the report says "advance". Closing it pauses: nothing runs in the background.
function PublishAllDialog({ line, catalog, onClose }: { line: VMLine; catalog?: CatalogStatus; onClose: () => void }) {
  const latest = line.latest!
  const providers = useQuery({ queryKey: ["tu-providers"], queryFn: () => apiFetch<Provider[]>("/admin/service") })
  const pve = useMemo(() => (providers.data ?? []).filter((p) => p.config?.provider === "proxmox" && p.status !== "DISABLED"), [providers.data])
  const [serviceId, setServiceId] = useState("")
  const [confirm, setConfirm] = useState("")
  const [started, setStarted] = useState(false)
  // halted: a publish was refused or an advance failed. It is not repeated every 15 s; the operator reads why and
  // tries again. stepError is the failure of an advance that had already published a node: the report came with it.
  const [halted, setHalted] = useState(false)
  const [stepError, setStepError] = useState("")
  // The current catalog lists this package as preview: every publish of the advance needs the
  // acknowledgement, which the operator gives here before the first advance (the gate reads
  // the catalog again at publish time; a 409 preview_not_acknowledged stops the advance readably).
  const preview = !!catalog?.entries.some((e) => e.package === line.package && e.stability === "preview")
  const [ackPreview, setAckPreview] = useState(false)
  const fromPost = useRef(false)
  const qc = useQueryClient()
  const key = ["tu-publish-all", serviceId, latest.digest]
  const report = useQuery({
    queryKey: key,
    queryFn: async () => {
      const r = await apiFetch<PublishAllReport>(`${BASE}/publish-all?serviceId=${encodeURIComponent(serviceId)}&digest=${encodeURIComponent(latest.digest)}`)
      fromPost.current = false
      return r
    },
    enabled: started,
    refetchInterval: 15_000,
    retry: false,
  })
  const advance = useMutation({
    mutationFn: () => apiFetch<PublishAllReport>(`${BASE}/publish-all`, {
      method: "POST", body: { serviceId, package: latest.package, digest: latest.digest, confirmDigest: confirm.trim(), ...(ackPreview ? { acknowledgePreview: true } : {}) },
    }),
    onSuccess: (r) => {
      fromPost.current = true
      qc.setQueryData(key, r)
      setStepError(r.error ? `${r.error.message} (${r.error.code})` : "")
      if (r.error || r.nodes.some((n) => n.state === "publish_failed")) setHalted(true)
    },
    onError: (e) => {
      setHalted(true)
      // A refusal that stopped the advance (for example digest_withdrawn_upstream)
      // is read in the dialog, not only in a toast. A preview gate the cached
      // catalog did not foresee (the entry flipped to preview, or the cache was
      // stale) refreshes the catalog so the checkbox and the rows go on.
      if (e instanceof ApiError && e.details?.code === "preview_not_acknowledged") void qc.invalidateQueries({ queryKey: ["tu-catalog"] })
      setStepError(apiErrText(e))
    },
  })
  const { mutate, isPending } = advance
  const next = report.data?.next
  const stamp = report.dataUpdatedAt
  useEffect(() => {
    if (started && !halted && !isPending && next === "advance" && !fromPost.current) mutate()
  }, [started, halted, isPending, next, stamp, mutate])

  const r = report.data
  // The API error of an advance is shown through apiErrText: its code and (for a
  // withdrawal) the publisher's reason, since and advisory ride along.
  const err = advance.error ? new Error(apiErrText(advance.error)) : report.error ?? (stepError ? new Error(stepError) : null)
  // A preview gate the cached catalog did not foresee: the halted state offers the
  // acknowledgement, and Try again carries it only once the operator ticked it.
  const previewAsked = preview || (advance.error instanceof ApiError && advance.error.details?.code === "preview_not_acknowledged")
  const down = (r?.nodes ?? []).filter((n) => n.code === "node_down").map((n) => n.node)
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>Publish {latest.tag} on all nodes</DialogTitle>
          <DialogDescription>
            Every node gets its own copy: imported, smoke-tested, then published. One import or one smoke test of the provider runs at
            a time. A failed import or smoke test is not repeated, and nothing is withdrawn. Keep this dialog open: closing it pauses.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3 text-sm">
          {!started ? (
            <>
              <div className="space-y-1">
                <Label>Proxmox provider</Label>
                <Select value={serviceId} onValueChange={setServiceId}>
                  <SelectTrigger aria-label="Proxmox provider"><SelectValue placeholder="Pick a provider" /></SelectTrigger>
                  <SelectContent>{pve.map((p) => <SelectItem key={p.id} value={p.id}>{p.name}</SelectItem>)}</SelectContent>
                </Select>
              </div>
              <p className="text-xs text-muted-foreground">
                Imports go to the provider's import storage and to the default storage profile's storage of each node. A node without both is skipped.
              </p>
              <div className="space-y-1">
                <Label htmlFor="tu-pa-confirm">Type or paste the exact digest to confirm</Label>
                <Input id="tu-pa-confirm" className="font-mono text-xs" placeholder={latest.digest} value={confirm} onChange={(e) => setConfirm(e.target.value)} />
              </div>
              {preview && (
                <div className="flex items-start gap-2">
                  <Checkbox id="tu-pa-ack" checked={ackPreview} onCheckedChange={(v) => setAckPreview(v === true)} />
                  <Label htmlFor="tu-pa-ack">
                    This entry is <b>preview</b> in the current catalog: runtime acceptance of its image is owed. I will smoke-test
                    before tenants see it; every publish of this advance carries the acknowledgement.
                  </Label>
                </div>
              )}
            </>
          ) : (
            <>
              {err && (
                <Alert variant="destructive">
                  <AlertTitle>Stopped</AlertTitle>
                  <AlertDescription>{err instanceof Error ? err.message : String(err)}</AlertDescription>
                </Alert>
              )}
              <Table aria-label="Nodes">
                <TableHeader>
                  <TableRow><TableHead>Node</TableHead><TableHead>State</TableHead><TableHead>Detail</TableHead></TableRow>
                </TableHeader>
                <TableBody>
                  {!r ? (
                    <TableRow><TableCell colSpan={3} className="text-center text-muted-foreground">{report.isLoading ? "Reading the provider…" : "No report"}</TableCell></TableRow>
                  ) : r.nodes.map((n) => {
                    const st = NODE_STATE[n.state] ?? { label: n.state, variant: "outline" as const }
                    return (
                      <TableRow key={n.node}>
                        <TableCell className="font-mono text-xs">{n.node}{n.vmid ? ` · VM ${n.vmid}` : ""}</TableCell>
                        <TableCell><Badge variant={st.variant}>{st.label}</Badge></TableCell>
                        <TableCell className="text-xs text-muted-foreground">{n.code ? <span className="font-mono">{n.code} </span> : null}{n.message}</TableCell>
                      </TableRow>
                    )
                  })}
                </TableBody>
              </Table>
              {r && (
                <p className="text-xs text-muted-foreground" role="status">
                  {halted ? (stepError || advance.error ? "Stopped: the next step could not be started." : "Stopped: a publish was refused.") : r.next === "blocked" ? "Blocked: a step failed on a node and is not repeated here. Its Detail says what to do; the state is read again every 15 s and the dialog goes on when it changed." : r.next === "done" ? "Nothing more to do." : r.next === "wait" ? "Waiting for the running job; checked every 15 s." : "Advancing…"}
                </p>
              )}
              {halted && previewAsked && (
                <div className="flex items-start gap-2">
                  <Checkbox id="tu-pa-ack2" checked={ackPreview} onCheckedChange={(v) => setAckPreview(v === true)} />
                  <Label htmlFor="tu-pa-ack2">
                    This entry is <b>preview</b>: runtime acceptance of its image is owed. I will smoke-test
                    before tenants see it; every publish of this advance carries the acknowledgement.
                  </Label>
                </div>
              )}
              {r && !r.complete && r.versionsLine && (
                <Alert>
                  <AlertTitle>This version does not cover every node yet</AlertTitle>
                  <AlertDescription>
                    {r.nodesMissing.length > 0 && <>Nodes {r.nodesMissing.join(", ")} publish another Kubernetes version and not this one. </>}
                    {down.length > 0 && <>Nodes {down.join(", ")} are down: a copy they hold cannot be read and is not in the line. </>}
                    A version line that covers fewer nodes moves a cluster's workers off the missing nodes at its next node group change or
                    upgrade: the workers on a missing node are deleted at once. Copy the line only when that is intended.
                  </AlertDescription>
                </Alert>
              )}
              {r?.versionsLine && (
                <div className="text-xs">
                  Kubernetes version map:{" "}
                  <Button size="sm" variant="link" className="h-auto p-0 font-mono text-xs" onClick={() => {
                    void navigator.clipboard?.writeText(r.versionsLine!)
                    toast.success("Version-map line copied")
                  }}>{r.versionsLine}</Button>
                  <div className="text-muted-foreground">Nothing is written to the Kubernetes provider: paste the line into its versions.</div>
                </div>
              )}
            </>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Close</Button>
          {!started ? (
            <Button disabled={!serviceId || confirm.trim() !== latest.digest || (preview && !ackPreview)} onClick={() => setStarted(true)}>Start</Button>
          ) : halted ? (
            <Button disabled={previewAsked && !ackPreview} onClick={() => { advance.reset(); setStepError(""); setHalted(false); void report.refetch() }}>Try again</Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const SBX_STEP: Record<string, string> = {
  queued: "Queued", mirroring: "Mirroring", mirrored: "Verifying digest", verified: "Verifying digest",
  prepull: "Updating prepull", pinned: "Prepull updated", succeeded: "Prepull updated", failed: "Failed",
}

// sandboxPhase is the one-line progress of a built-in image on a provider: the job's step while it runs, then
// "waiting for prepull on N/M nodes" until every Ready node pulled the pinned digest, then "switched" once the adoption
// job moved the templates.
function sandboxPhase(st: SandboxImageState | undefined, job: SandboxReceipt | undefined): { label: string; tone: "default" | "secondary" | "destructive" | "outline" } {
  if (job && !["succeeded", "failed"].includes(job.step)) return { label: SBX_STEP[job.step] ?? job.step, tone: "outline" }
  if (job?.step === "failed") return { label: `Failed: ${job.code ?? "error"}`, tone: "destructive" }
  if (!st?.pin) return { label: "", tone: "outline" }
  if (st.error) return { label: st.error, tone: "destructive" }
  if (st.total > 0 && st.pulled < st.total) return { label: `Waiting for prepull on ${st.pulled}/${st.total} nodes`, tone: "outline" }
  if (st.templates.length > 0 && st.templates.some((t) => !t.switched)) return { label: `Prepulled on ${st.pulled}/${st.total} nodes, switching templates`, tone: "outline" }
  return { label: "Switched", tone: "secondary" }
}

function SandboxTab({ rows, loading, state, enabled, canManage, onUpdate, onRollback }: {
  rows?: SandboxRow[]; loading: boolean; state?: SandboxState; enabled: boolean; canManage: boolean
  onUpdate: (r: SandboxRow, serviceId: string) => void; onRollback: (s: SandboxImageState) => void
}) {
  const qc = useQueryClient()
  const dropPin = useMutation({
    mutationFn: (id: string) => apiFetch(`${BASE}/sandbox/pins/${encodeURIComponent(id)}`, { method: "DELETE" }),
    onSuccess: () => { toast.success("Pin deleted: images.yaml wins again on the next make upgrade"); void qc.invalidateQueries({ queryKey: ["tu-sandbox"] }) },
    onError: (e) => toast.error(e instanceof ApiError || e instanceof Error ? e.message : String(e)),
  })
  const latestJob = (name: string, serviceId: string) =>
    state?.items.filter((r) => r.payload.name === name && r.payload.serviceId === serviceId).sort((a, b) => b.createdAt.localeCompare(a.createdAt))[0]
  const stateOf = (name: string, serviceId: string) => state?.states.find((s) => s.name === name && s.serviceId === serviceId)
  return (
    <Card>
      <CardContent className="space-y-4 pt-6">
        {enabled ? (
          <Alert>
            <AlertTitle>Updates are mirrored, pre-pulled, then switched</AlertTitle>
            <AlertDescription>
              <b>Update</b> copies the published image by digest into the sandbox registry (<code>library/</code>, same digest,
              verified), points the prepull DaemonSets at it, and the adoption job switches each template once every Ready node
              has pulled it — the previous image stays until then and is never deleted. <b>Rollback</b> points the prepull back at
              the previous pin. Commit the shown <code>images.yaml</code> line so the repository matches; <code>make upgrade</code>{" "}
              reads these pins and never renders an older image.
            </AlertDescription>
          </Alert>
        ) : (
          <Alert>
            <AlertTitle>Sandbox image updates from the portal are not enabled on this site</AlertTitle>
            <AlertDescription>
              To roll out a newer image: put its pin line into <code>deploy/templates/images.yaml</code>{" "}
              and run <code>make upgrade</code> — stage 55 copies it into the sandbox registry and pre-pulls it on every node,
              then the adoption job switches templates once every node has it (the previous pin stays until then). The operator
              can turn on portal updates with <code>PROXCLOUD_TEMPLATE_UPDATES_SANDBOX_ENABLED=true</code>.
            </AlertDescription>
          </Alert>
        )}
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Template image</TableHead>
              <TableHead>Latest published</TableHead>
              <TableHead>Pinned on this site</TableHead>
              <TableHead>Status</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {loading ? (
              <TableRow><TableCell colSpan={4} className="text-center text-muted-foreground">Checking GitHub Packages…</TableCell></TableRow>
            ) : !rows?.length ? (
              <TableRow><TableCell colSpan={4} className="text-center text-muted-foreground">No sandbox images found.</TableCell></TableRow>
            ) : (
              rows.map((r) => {
                const providers = Array.from(new Map(r.pinned.map((p) => [p.serviceId, p.serviceName])).entries())
                return (
                  <TableRow key={r.name}>
                    <TableCell className="font-mono text-xs">sandbox-{r.name}</TableCell>
                    <TableCell>
                      {r.latest ? (
                        <>
                          <div className="font-mono text-xs">{r.latest.tag} @{short(r.latest.digest)}</div>
                          <div className="text-xs text-muted-foreground">{timeAgo(r.latest.createdAt)}</div>
                          <Button size="sm" variant="link" className="h-auto p-0 text-xs" onClick={() => {
                            void navigator.clipboard?.writeText(`  ${r.name}: ${r.latest!.reference}`)
                            toast.success("images.yaml pin line copied")
                          }}>Copy images.yaml pin</Button>
                        </>
                      ) : (
                        <span className="text-muted-foreground">not published</span>
                      )}
                    </TableCell>
                    <TableCell className="text-xs">
                      {r.pinned.length === 0 ? <span className="text-muted-foreground">not used by a sandbox provider</span> : r.pinned.map((p) => (
                        <div key={`${p.serviceId}/${p.template}`} title={p.image}>{p.serviceName} · {p.template} · @{short(p.digest) || "tag only"}</div>
                      ))}
                    </TableCell>
                    <TableCell className="space-y-2">
                      {r.updateAvailable ? <Badge>Update available</Badge> : r.latest && r.pinned.length ? <Badge variant="secondary">Up to date</Badge> : null}
                      {providers.map(([serviceId, serviceName]) => {
                        const st = stateOf(r.name, serviceId)
                        const job = latestJob(r.name, serviceId)
                        const phase = sandboxPhase(st, job)
                        const busy = !!job && !["succeeded", "failed"].includes(job.step)
                        return (
                          <div key={serviceId} className="space-y-1 text-xs">
                            {providers.length > 1 && <div className="text-muted-foreground">{serviceName}</div>}
                            {phase.label && <Badge variant={phase.tone}>{phase.label}</Badge>}
                            {st?.imagesYaml && (
                              <Button size="sm" variant="link" className="h-auto p-0 text-xs" title={st.imagesYaml} onClick={() => {
                                void navigator.clipboard?.writeText(st.imagesYaml!)
                                toast.success("images.yaml line of the portal's pin copied: commit it")
                              }}>Copy the images.yaml line to commit</Button>
                            )}
                            <div className="flex gap-2">
                              {r.latest && (
                                <Button size="sm" variant={r.updateAvailable ? "default" : "outline"} disabled={!enabled || !canManage || busy}
                                  title={!enabled ? "Not enabled on this site" : !canManage ? "Needs admin:service:manage" : busy ? "An update of this image is running" : undefined}
                                  onClick={() => onUpdate(r, serviceId)}>Update…</Button>
                              )}
                              {st?.pin?.previous && (
                                <Button size="sm" variant="outline" disabled={!enabled || !canManage || busy}
                                  title={!enabled ? "Not enabled on this site" : !canManage ? "Needs admin:service:manage" : undefined}
                                  onClick={() => onRollback(st)}>Rollback…</Button>
                              )}
                              {st?.pin && (
                                <Button size="sm" variant="ghost" disabled={!canManage || busy || dropPin.isPending}
                                  title="Forget the portal's pin: the next make upgrade renders deploy/templates/images.yaml for this image (nothing on the cluster changes)"
                                  onClick={() => {
                                    if (window.confirm(`Delete the portal's pin of sandbox-${st.name}? The next make upgrade renders images.yaml for it.`)) dropPin.mutate(st.pin!.id)
                                  }}>Delete pin</Button>
                              )}
                            </div>
                          </div>
                        )
                      })}
                    </TableCell>
                  </TableRow>
                )
              })
            )}
          </TableBody>
        </Table>
        {!!state?.items.length && (
          <div className="space-y-1">
            <div className="text-sm font-medium">Sandbox update jobs</div>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Requested</TableHead>
                  <TableHead>Image</TableHead>
                  <TableHead>Progress</TableHead>
                  <TableHead>Result</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {state.items.map((j) => {
                  const dj = state.jobs[j.id]
                  return (
                    <TableRow key={j.id}>
                      <TableCell className="text-xs">{fmtDateTime(j.createdAt)}<div className="text-muted-foreground">{j.requestedBy}</div></TableCell>
                      <TableCell className="font-mono text-xs">{j.payload.action} sandbox-{j.payload.name}:{j.payload.tag} @{short(j.payload.digest)}</TableCell>
                      <TableCell>
                        <Badge variant={j.step === "failed" ? "destructive" : j.step === "succeeded" ? "secondary" : "outline"}>{SBX_STEP[j.step] ?? j.step}</Badge>
                        {dj && dj.state !== "succeeded" && <div className="text-xs text-muted-foreground">job {dj.state}, attempt {dj.attempts}/{dj.maxAttempts}</div>}
                      </TableCell>
                      <TableCell className="text-xs">
                        {j.code ? <code>{j.code}</code> : null} {j.message}
                        {j.warnings?.map((w) => <div key={w} className="text-warning-text">{w}</div>)}
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
        )}
      </CardContent>
    </Card>
  )
}

function SandboxUpdateDialog({ row, serviceId, onClose, onQueued }: { row: SandboxRow; serviceId: string; onClose: () => void; onQueued: () => void }) {
  const latest = row.latest!
  const [confirm, setConfirm] = useState("")
  const submit = useMutation({
    mutationFn: () => apiFetch(`${BASE}/sandbox`, { method: "POST", body: { serviceId, name: row.name, digest: latest.digest, confirmDigest: confirm.trim() } }),
    onSuccess: () => { toast.success("Mirror queued"); onQueued() },
    onError: (e) => toast.error(e instanceof ApiError || e instanceof Error ? e.message : String(e)),
  })
  const pinned = row.pinned.filter((p) => p.serviceId === serviceId)
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>Update sandbox-{row.name} to {latest.tag}</DialogTitle>
          <DialogDescription>
            The API re-verifies the digest on GitHub Packages, copies the image by digest into the sandbox registry (the same
            digest, checked after the copy), then points the prepull DaemonSets at it. Templates switch once every Ready node has
            pulled it; until then sandboxes keep starting from the current image.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3 text-sm">
          <dl className="grid grid-cols-[8rem_1fr] gap-x-3 gap-y-1">
            <dt className="text-muted-foreground">Source</dt><dd className="font-mono text-xs break-all">ghcr.io/mutex-solutions/{latest.package}@{latest.digest}</dd>
            <dt className="text-muted-foreground">Tag</dt><dd className="font-mono text-xs">{latest.tag}</dd>
            <dt className="text-muted-foreground">Runs now</dt>
            <dd className="font-mono text-xs break-all">{pinned.length ? pinned.map((p) => <div key={p.template}>{p.template}: {p.image}</div>) : "—"}</dd>
          </dl>
          <div className="space-y-1">
            <Label htmlFor="sbx-confirm">Type or paste the exact digest to confirm</Label>
            <Input id="sbx-confirm" className="font-mono text-xs" placeholder={latest.digest} value={confirm} onChange={(e) => setConfirm(e.target.value)} />
          </div>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button disabled={confirm.trim() !== latest.digest || submit.isPending} onClick={() => submit.mutate()}>
            {submit.isPending ? "Queuing…" : "Mirror and pre-pull"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function SandboxRollbackDialog({ state, onClose, onQueued }: { state: SandboxImageState; onClose: () => void; onQueued: () => void }) {
  const previous = state.pin?.previous ?? ""
  const digest = previous.includes("@") ? previous.slice(previous.indexOf("@") + 1) : ""
  const [confirm, setConfirm] = useState("")
  const submit = useMutation({
    mutationFn: () => apiFetch(`${BASE}/sandbox/rollback`, { method: "POST", body: { serviceId: state.serviceId, name: state.name, confirmDigest: confirm.trim() } }),
    onSuccess: () => { toast.success("Rollback queued"); onQueued() },
    onError: (e) => toast.error(e instanceof ApiError || e instanceof Error ? e.message : String(e)),
  })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>Roll back sandbox-{state.name}</DialogTitle>
          <DialogDescription>
            Points the prepull DaemonSets back at the previous image (still in the sandbox registry: images are never deleted).
            Templates switch back once every Ready node has it.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3 text-sm">
          <dl className="grid grid-cols-[8rem_1fr] gap-x-3 gap-y-1">
            <dt className="text-muted-foreground">Now</dt><dd className="font-mono text-xs break-all">{state.pin?.ref}</dd>
            <dt className="text-muted-foreground">Back to</dt><dd className="font-mono text-xs break-all">{previous}</dd>
          </dl>
          <div className="space-y-1">
            <Label htmlFor="sbx-rb-confirm">Type or paste the digest to roll back to</Label>
            <Input id="sbx-rb-confirm" className="font-mono text-xs" placeholder={digest} value={confirm} onChange={(e) => setConfirm(e.target.value)} />
          </div>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button variant="destructive" disabled={!digest || confirm.trim() !== digest || submit.isPending} onClick={() => submit.mutate()}>
            {submit.isPending ? "Queuing…" : "Roll back"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const STEP_LABEL: Record<string, string> = {
  queued: "Queued", uploading: "Downloading + uploading", uploaded: "Verified upload", creating: "Creating VM",
  imported: "Importing disk", templated: "Finalizing", succeeded: "Done", failed: "Failed",
}

function HistoryTab({ data, loading }: { data?: History; loading: boolean }) {
  return (
    <Card>
      <CardContent className="pt-6">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Requested</TableHead>
              <TableHead>Artifact</TableHead>
              <TableHead>Target</TableHead>
              <TableHead>Progress</TableHead>
              <TableHead>Result</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {loading ? (
              <TableRow><TableCell colSpan={5} className="text-center text-muted-foreground">Loading…</TableCell></TableRow>
            ) : !data?.items.length ? (
              <TableRow><TableCell colSpan={5} className="text-center text-muted-foreground">No template update jobs yet.</TableCell></TableRow>
            ) : (
              data.items.map((r) => {
                const job = data.jobs[r.id]
                return (
                  <TableRow key={r.id}>
                    <TableCell className="text-xs">{fmtDateTime(r.createdAt)}<div className="text-muted-foreground">{r.requestedBy}</div></TableCell>
                    <TableCell><div className="font-mono text-xs">{r.payload.tag}</div><div className="font-mono text-xs text-muted-foreground">@{short(r.payload.digest)}</div></TableCell>
                    <TableCell className="text-xs">{r.payload.node} · {r.payload.diskStorage}{r.vmid ? ` · VM ${r.vmid}` : ""}</TableCell>
                    <TableCell>
                      <Badge variant={r.step === "failed" ? "destructive" : r.step === "succeeded" ? "secondary" : "outline"}>{STEP_LABEL[r.step] ?? r.step}</Badge>
                      {job && job.state !== "succeeded" && <div className="text-xs text-muted-foreground">job {job.state}, attempt {job.attempts}/{job.maxAttempts}</div>}
                    </TableCell>
                    <TableCell className="text-xs">
                      {r.message}
                      {r.warnings?.map((w) => <div key={w} className="text-warning-text">{w}</div>)}
                    </TableCell>
                  </TableRow>
                )
              })
            )}
          </TableBody>
        </Table>
      </CardContent>
    </Card>
  )
}

// ── imported templates: lifecycle ─────────────────────────────────────────────────────────────

export const STATE: Record<string, { label: string; variant: "default" | "secondary" | "outline" | "destructive" }> = {
  importing: { label: "Importing", variant: "outline" },
  import_failed: { label: "Import failed", variant: "destructive" },
  staged: { label: "Staged", variant: "outline" },
  smoke_running: { label: "Smoke running", variant: "outline" },
  smoke_failed: { label: "Smoke failed", variant: "destructive" },
  ready_to_publish: { label: "Ready to publish", variant: "secondary" },
  published_default: { label: "Published (default)", variant: "default" },
  published_older: { label: "Published (older)", variant: "secondary" },
  withdrawn: { label: "Withdrawn", variant: "destructive" },
  withdraw_incomplete: { label: "Withdraw incomplete", variant: "destructive" },
  template_missing: { label: "Template missing", variant: "destructive" },
  unknown: { label: "Unknown (cluster unreadable)", variant: "outline" },
}

function ImportedTab({ data, loading, canManage, catalog, onAction }: {
  data?: Templates; loading: boolean; canManage: boolean; catalog?: CatalogStatus; onAction: (kind: "smoke" | "publish" | "withdraw" | "delete", t: TemplateState) => void
}) {
  const enabled = !!data?.vmUpdatesEnabled
  const why = !enabled ? "Not enabled on this site (PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED)" : !canManage ? "Needs admin:service:manage" : undefined
  // The publisher's withdrawal list of the current verified catalog (docs §2a, D5): a template
  // whose digest it names is never changed automatically, only flagged.
  const withdrawnByDigest = useMemo(() => new Map((catalog?.withdrawn ?? []).map((w) => [w.digest, w])), [catalog])
  return (
    <Card>
      <CardContent className="space-y-3 pt-6">
        <p className="text-xs text-muted-foreground">
          Lifecycle: <b>Staged</b> (hidden) → automatic <b>smoke test</b> → <b>Publish</b> (only after the smoke test passed) → the newest
          published version is the default for new servers; older versions stay. <b>Withdraw</b> takes a bad version out of the catalog (the
          previous published one takes over) on every provider that has a copy, keeps the templates for inspection and blocks its digest for good.
          A withdrawn template stays in Proxmox until you <b>Delete</b> it here. <b>Withdraw incomplete</b> means a copy could not be changed yet (provider unreachable): withdraw it again to finish. Running servers are never affected.
        </p>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Template</TableHead>
              <TableHead>Where</TableHead>
              <TableHead>State</TableHead>
              <TableHead>Smoke test</TableHead>
              <TableHead />
            </TableRow>
          </TableHeader>
          <TableBody>
            {loading ? (
              <TableRow><TableCell colSpan={5} className="text-center text-muted-foreground">Loading…</TableCell></TableRow>
            ) : !data?.items.length ? (
              <TableRow><TableCell colSpan={5} className="text-center text-muted-foreground">No imported templates yet.</TableCell></TableRow>
            ) : (
              data.items.map((t) => {
                const st = STATE[t.state] ?? { label: t.state, variant: "outline" as const }
                const up = withdrawnByDigest.get(t.digest)
                return (
                  <Fragment key={t.id}>
                  <TableRow>
                    <TableCell>
                      <div className="font-medium">{t.slug}</div>
                      <div className="font-mono text-xs">{t.tag}</div>
                      <div className="font-mono text-xs text-muted-foreground" title={t.digest}>@{short(t.digest)}</div>
                    </TableCell>
                    <TableCell className="text-xs">
                      <span className="font-mono">{t.serviceId}</span> · {t.node}{t.vmid ? ` · VM ${t.vmid}` : ""}
                      <div className="text-muted-foreground">imported {timeAgo(t.importedAt)} by {t.requestedBy}</div>
                    </TableCell>
                    <TableCell>
                      <Badge variant={st.variant}>{st.label}</Badge>
                      {t.withdrawal && (
                        <div className="mt-1 max-w-xs text-xs text-muted-foreground" title={t.withdrawal.reason}>
                          {fmtDateTime(t.withdrawal.at)} by {t.withdrawal.actor}: {t.withdrawal.reason}
                        </div>
                      )}
                      {t.versionsMapLine && (
                        <div className="mt-1 text-xs">
                          Kubernetes version map:{" "}
                          <Button size="sm" variant="link" className="h-auto p-0 font-mono text-xs" onClick={() => {
                            void navigator.clipboard?.writeText(t.versionsMapLine!)
                            toast.success("Version-map line copied")
                          }}>{t.versionsMapLine}</Button>
                        </div>
                      )}
                      {t.warnings?.map((w) => <div key={w} className="text-xs text-warning-text">{w}</div>)}
                    </TableCell>
                    <TableCell className="text-xs">
                      {!t.smoke ? (
                        <span className="text-muted-foreground">not run</span>
                      ) : !t.smoke.jobId ? (
                        <span className="text-warning-text" title={t.smoke.message}>not started: {t.smoke.code}</span>
                      ) : (
                        <>
                          <div>
                            {t.smoke.result === "PASS" ? <Badge variant="secondary">PASS</Badge> : t.smoke.result === "FAIL" ? <Badge variant="destructive">FAIL</Badge> : <Badge variant="outline">{t.smoke.step ?? "queued"}</Badge>}
                            {t.smoke.code ? <span className="ml-1 font-mono">{t.smoke.code}</span> : null}
                          </div>
                          {t.smoke.message && t.smoke.result === "FAIL" && <div className="max-w-xs text-muted-foreground">{t.smoke.message}</div>}
                          {t.smoke.finishedAt && <div className="text-muted-foreground">{fmtDateTime(t.smoke.finishedAt)}</div>}
                        </>
                      )}
                    </TableCell>
                    <TableCell className="space-x-1 whitespace-nowrap text-right">
                      <Button size="sm" variant="outline" disabled={!canManage || !t.actions.smoke} title={why} onClick={() => onAction("smoke", t)}>Run smoke</Button>
                      <Button size="sm" disabled={!canManage || !t.actions.publish} title={why ?? (!t.actions.publish ? "Publish needs a passing smoke test of this template" : undefined)} onClick={() => onAction("publish", t)}>Publish</Button>
                      <Button size="sm" variant="destructive" disabled={!canManage || !t.actions.withdraw} title={why} onClick={() => onAction("withdraw", t)}>{t.state === "withdraw_incomplete" ? "Finish withdraw…" : "Withdraw…"}</Button>
                      {t.actions.delete && <Button size="sm" variant="destructive" disabled={!canManage} title={why} onClick={() => onAction("delete", t)}>Delete…</Button>}
                    </TableCell>
                  </TableRow>
                  {up && (
                    <TableRow>
                      <TableCell colSpan={5} className="py-1 text-xs text-destructive">
                        {t.tag} was withdrawn upstream{up.since ? ` since ${up.since}` : ""}: {up.reason}
                        {up.advisory ? (
                          <> <a className="underline" href={up.advisory} target="_blank" rel="noreferrer">advisory</a></>
                        ) : null}
                        . Nothing here changes automatically: publish and import of this digest are refused; use <b>Withdraw</b> above to take this copy out of the catalog.
                      </TableCell>
                    </TableRow>
                  )}
                  </Fragment>
                )
              })
            )}
          </TableBody>
        </Table>
      </CardContent>
    </Card>
  )
}

type ProviderOutcome = { serviceId: string; status: string; changed: number[]; remaining: number[]; nodesLosingLast?: string[]; versionsMapLine?: string; warnings?: string[] }
type LifecycleResult = { complete?: boolean; warnings?: string[]; providers?: ProviderOutcome[]; unchanged?: boolean }

function LifecycleDialog({ kind, t, catalog, onClose, onDone }: { kind: "smoke" | "publish" | "withdraw" | "delete"; t: TemplateState; catalog?: CatalogStatus; onClose: () => void; onDone: () => void }) {
  const qc = useQueryClient()
  const [confirm, setConfirm] = useState("")
  const [reason, setReason] = useState("")
  const [force, setForce] = useState(false)
  const [confirmLast, setConfirmLast] = useState("")
  const [confirmNodeLoss, setConfirmNodeLoss] = useState(false)
  const [ackPreview, setAckPreview] = useState(false)
  // Whether the current catalog lists this package as preview (the publish gate reads the
  // catalog at Publish time, so a 409 preview_not_acknowledged may still come without it).
  const preview = kind === "publish" && !!catalog?.entries.some((e) => e.package === t.package && e.stability === "preview")
  // The cached catalog may be stale (the gate reads the catalog at Publish time): a
  // preview_not_acknowledged 409 sets this so the checkbox appears even when the read
  // said stable.
  const previewRef = useRef(preview)
  const [result, setResult] = useState<LifecycleResult | null>(null)
  const last = kind === "withdraw" && t.actions.lastPublished
  const nodeLoss = kind === "withdraw" ? t.actions.nodesLosingLast ?? [] : []
  const run = useMutation({
    mutationFn: () => {
      if (kind === "delete") return apiFetch<LifecycleResult>(`${BASE}/templates/${encodeURIComponent(t.id)}`, { method: "DELETE" })
      const path = `${BASE}/templates/${encodeURIComponent(t.id)}/${kind}`
      if (kind === "smoke") return apiFetch<LifecycleResult>(path, { method: "POST" })
      if (kind === "publish") return apiFetch<LifecycleResult>(path, { method: "POST", body: { confirmDigest: confirm.trim(), ...(ackPreview ? { acknowledgePreview: true } : {}) } })
      return apiFetch<LifecycleResult>(path, {
        method: "POST",
        body: { reason: reason.trim(), confirmDigest: confirm.trim(), force: last && force, confirmLast: last && force ? confirmLast.trim() : "", confirmNodeLoss: nodeLoss.length > 0 && confirmNodeLoss },
      })
    },
    onSuccess: (r) => {
      if (kind === "withdraw") {
        if (r && r.complete === false) toast.warning("Withdrawn where possible — some copies are not withdrawn yet; withdraw again to finish")
        else toast.success("Withdrawn")
        // Keep the dialog open to show the per-provider outcome (and the Kubernetes version-map line).
        setResult(r ?? {})
        return
      }
      toast.success(kind === "smoke" ? "Smoke test queued" : kind === "publish" ? "Published" : r?.unchanged ? "The template was already gone" : "Template deleted")
      onDone()
    },
    // A refused delete stays in the dialog: its message names what still uses the template.
    // Every other refusal reads with its code (and, for a withdrawal, the publisher's
    // reason, since and advisory) — including one the cached catalog cannot foresee: a
    // 409 preview_not_acknowledged below.
    onError: (e) => {
      if (kind === "publish" && e instanceof ApiError && e.details?.code === "preview_not_acknowledged") {
        // The catalog moved since it was cached: refresh it, the refreshed row then
        // lists the entry preview and offers the acknowledgement again.
        void qc.invalidateQueries({ queryKey: ["tu-catalog"] })
        previewRef.current = true
      }
      toast.error(apiErrText(e))
    },
  })
  const digestOK = kind === "smoke" || kind === "delete" || confirm.trim() === t.digest
  // A refusal for the preview acknowledgement also offers it again: tick the box and Publish
  // again; the body then carries acknowledgePreview.
  const previewAsked = preview || previewRef.current
  const previewOK = !previewAsked || ackPreview
  const reasonOK = kind !== "withdraw" || (reason.trim().length >= 8 && reason.trim().length <= 500)
  const lastOK = !last || (force && confirmLast.trim() === t.slug)
  const nodeLossOK = nodeLoss.length === 0 || confirmNodeLoss
  const title = kind === "smoke" ? "Run the smoke test" : kind === "publish" ? "Publish" : kind === "delete" ? "Delete template" : t.state === "withdraw_incomplete" ? "Finish the withdraw" : "Withdraw"
  if (result) {
    return (
      <Dialog open onOpenChange={(o) => !o && onDone()}>
        <DialogContent className="max-w-2xl">
          <DialogHeader>
            <DialogTitle>{result.complete === false ? "Withdraw incomplete" : "Withdrawn"}: {t.tag}</DialogTitle>
            <DialogDescription>
              {result.complete === false
                ? "The digest is blocked everywhere, but some copies could not be changed yet. Withdraw again (from the row marked Withdraw incomplete) once their provider is reachable."
                : "Every copy of this artifact left the catalog. The templates are kept for inspection."}
            </DialogDescription>
          </DialogHeader>
          <Table>
            <TableHeader>
              <TableRow><TableHead>Provider</TableHead><TableHead>Result</TableHead><TableHead>Details</TableHead></TableRow>
            </TableHeader>
            <TableBody>
              {(result.providers ?? []).map((p) => (
                <TableRow key={p.serviceId}>
                  <TableCell className="font-mono text-xs">{p.serviceId}</TableCell>
                  <TableCell><Badge variant={p.status === "withdrawn" ? "secondary" : "destructive"}>{p.status}</Badge></TableCell>
                  <TableCell className="text-xs">
                    {p.changed.length > 0 && <div>changed VM {p.changed.join(", ")}</div>}
                    {p.remaining.length > 0 ? <div>still published on the line: VM {p.remaining.join(", ")}</div> : <div className="text-warning-text">no published version of {t.slug} left</div>}
                    {p.versionsMapLine && (
                      <Button size="sm" variant="link" className="h-auto p-0 font-mono text-xs" onClick={() => {
                        void navigator.clipboard?.writeText(p.versionsMapLine!)
                        toast.success("Version-map line copied")
                      }}>{p.versionsMapLine}</Button>
                    )}
                    {p.warnings?.map((w) => <div key={w} className="text-warning-text">{w}</div>)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          <DialogFooter><Button onClick={onDone}>Close</Button></DialogFooter>
        </DialogContent>
      </Dialog>
    )
  }
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>{title}: {t.tag}</DialogTitle>
          <DialogDescription>
            {kind === "smoke" && "Clones the template into a throwaway VM in pool pc-templates on the provider's smoke network, boots it with a fresh cloud-init (an ephemeral SSH key, no password), checks the guest agent, cloud-init and the root disk, then destroys the VM."}
            {kind === "publish" && (t.variant === "kubernetes"
              ? "Marks this Kubernetes node image as published (pc-tu-k8s-public). It never joins the OS catalog: use the version-map line on the provider."
              : `Adds pc-public: the newest published ${t.slug} version on ${t.node} becomes the default for new servers. Older versions stay. Running servers are not affected.`)}
            {kind === "withdraw" && `Removes this artifact from the catalog on every provider that has a copy (the previous published ${t.slug} version takes over), keeps the template VMs for inspection, and blocks its digest so it can never be imported or published again. Running servers are not affected.`}
            {kind === "withdraw" && t.variant === "kubernetes" && " The Kubernetes provider's version map names template VMIDs explicitly: the result gives the line to put there instead."}
            {kind === "delete" && `Destroys template VM ${t.vmid} (${t.templateName ?? t.tag}) on ${t.node} in Proxmox, with the disks its configuration names. This cannot be undone. The digest stays blocked. It is refused while a Kubernetes cluster's node group or a provider's version map still names the template, or a linked clone uses its disk.`}
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3 text-sm">
          <dl className="grid grid-cols-[8rem_1fr] gap-x-3 gap-y-1">
            <dt className="text-muted-foreground">Digest</dt><dd className="break-all font-mono text-xs">{t.digest}</dd>
            <dt className="text-muted-foreground">Template</dt><dd>{t.serviceId} · {t.node}{t.vmid ? ` · VM ${t.vmid}` : ""}</dd>
          </dl>
          {kind === "withdraw" && (
            <div className="space-y-1">
              <Label htmlFor="tu-reason">Reason (required, recorded with the blocklist entry and in the audit log)</Label>
              <Textarea id="tu-reason" value={reason} onChange={(e) => setReason(e.target.value)} placeholder="e.g. no network after first boot on our hardware" />
            </div>
          )}
          {last && (
            <Alert variant="destructive">
              <AlertTitle>This is the only published version of {t.slug} on {t.actions.lastOnProviders?.join(", ") || "this provider"}</AlertTitle>
              <AlertDescription className="space-y-2">
                <p>After withdrawing it, no new server{t.variant === "kubernetes" ? " or Kubernetes worker" : ""} of {t.slug} can be created there until another version is published.</p>
                <div className="flex items-center gap-2">
                  <Checkbox id="tu-force" checked={force} onCheckedChange={(v) => setForce(v === true)} />
                  <Label htmlFor="tu-force">Withdraw anyway</Label>
                </div>
                {force && (
                  <Input className="font-mono text-xs" placeholder={`type ${t.slug} to confirm`} value={confirmLast} onChange={(e) => setConfirmLast(e.target.value)} />
                )}
              </AlertDescription>
            </Alert>
          )}
          {nodeLoss.length > 0 && (
            <Alert variant="destructive">
              <AlertTitle>Nodes losing their last copy of {t.slug}</AlertTitle>
              <AlertDescription className="space-y-2">
                <p>{nodeLoss.join(", ")} keep no published {t.slug} version: a new server placed on {nodeLoss.length === 1 ? "that node" : "those nodes"} cannot be created from it until another version is published there.</p>
                <div className="flex items-center gap-2">
                  <Checkbox id="tu-nodeloss" checked={confirmNodeLoss} onCheckedChange={(v) => setConfirmNodeLoss(v === true)} />
                  <Label htmlFor="tu-nodeloss">I understand</Label>
                </div>
              </AlertDescription>
            </Alert>
          )}
          {kind === "delete" && run.error && (
            <Alert variant="destructive">
              <AlertTitle>Not deleted</AlertTitle>
              <AlertDescription>{run.error.message}</AlertDescription>
            </Alert>
          )}
          {previewAsked && (
            <Alert>
              <AlertTitle>This entry is preview in the current catalog</AlertTitle>
              <AlertDescription className="space-y-2">
                <p>Runtime acceptance of its image is owed. Smoke-test it, then publish with the acknowledgement.</p>
                <div className="flex items-center gap-2">
                  <Checkbox id="tu-ack-preview" checked={ackPreview} onCheckedChange={(v) => setAckPreview(v === true)} />
                  <Label htmlFor="tu-ack-preview">I accept the preview state of this image and will smoke-test before tenants see it</Label>
                </div>
              </AlertDescription>
            </Alert>
          )}
          {kind !== "smoke" && kind !== "delete" && (
            <div className="space-y-1">
              <Label htmlFor="tu-lc-confirm">Type or paste the exact digest to confirm</Label>
              <Input id="tu-lc-confirm" className="font-mono text-xs" placeholder={t.digest} value={confirm} onChange={(e) => setConfirm(e.target.value)} />
            </div>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button variant={kind === "withdraw" || kind === "delete" ? "destructive" : "default"} disabled={!digestOK || !reasonOK || !lastOK || !nodeLossOK || !previewOK || run.isPending} onClick={() => run.mutate()}>
            {run.isPending ? "Working…" : title}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function SmokeHistory({ smokes }: { smokes?: SmokeReceipt[] }) {
  if (!smokes?.length) return null
  return (
    <Card className="mt-4">
      <CardHeader><CardTitle className="text-base">Smoke tests</CardTitle></CardHeader>
      <CardContent>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Started</TableHead>
              <TableHead>Template</TableHead>
              <TableHead>Result</TableHead>
              <TableHead>Checks</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {smokes.map((s) => (
              <TableRow key={s.id}>
                <TableCell className="text-xs">{fmtDateTime(s.createdAt)}<div className="text-muted-foreground">{s.auto ? "automatic" : s.requestedBy}</div></TableCell>
                <TableCell className="text-xs"><div className="font-mono">{s.payload.tag}</div>{s.payload.node} · VM {s.payload.templateVmid}{s.vmid ? ` → test VM ${s.vmid}` : ""}</TableCell>
                <TableCell className="text-xs">
                  {s.result ? <Badge variant={s.result === "PASS" ? "secondary" : "destructive"}>{s.result}</Badge> : <Badge variant="outline">{s.step}</Badge>}
                  {s.code && <span className="ml-1 font-mono">{s.code}</span>}
                  {s.result === "FAIL" && s.message && <div className="text-muted-foreground">{s.message}</div>}
                  {s.warnings?.map((w) => <div key={w} className="text-warning-text">{w}</div>)}
                </TableCell>
                <TableCell className="text-xs text-muted-foreground">
                  {s.checks?.osPrettyName && <div>{s.checks.osPrettyName}</div>}
                  {s.checks?.cloudInitStatus && <div>cloud-init {s.checks.cloudInitStatus}</div>}
                  {!!s.checks?.rootFsBytes && <div>root fs {gib(s.checks.rootFsBytes)} (template disk {gib(s.checks.templateDiskBytes ?? 0)})</div>}
                  {s.checks?.kubelet && <div>{s.checks.kubelet}</div>}
                  {s.keyFingerprint && <div className="font-mono" title="ephemeral SSH key (never stored)">{s.keyFingerprint.slice(0, 20)}…</div>}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </CardContent>
    </Card>
  )
}
