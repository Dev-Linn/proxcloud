import { useLayoutEffect, useRef, useState } from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useNavigate } from "react-router-dom"
import { toast } from "sonner"
import { StatusBadge } from "@/components/status-badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { ApiError, apiFetch, type CloudScope } from "@/lib/api"
import { fmtBytes, timeAgo } from "@/lib/format"
import type { CloudResource, Location, ProjectService } from "@/lib/types"
import { backupEdit, backupLocation, backupPolicy, closesConnections, firstBackupWaits, keepsChart, scheduleAllowed, type BackupEdit, type BackupPolicy } from "./backupPolicy"
import { isCompletedBackup, ownsMySQLBackup, restorableEngines, restoreIdentity } from "./databaseRestore"

const schedules = [
  { value: "0 2 * * 0", label: "Weekly (Sunday 02:00)" },
  { value: "0 2 * * *", label: "Daily at 02:00" },
  { value: "0 * * * *", label: "Hourly" },
]
const scheduleLabel = (cron: string) => schedules.find((s) => s.value === cron)?.label ?? (cron || "On demand only")

type BackupRun = { name: string; phase?: string; createdAt?: string; startedAt?: string; finishedAt?: string; error?: string; sizeBytes?: number }
// One run has one start, whatever its line is called: a mariadb run becomes a file.
const runKey = (b: BackupRun) => b.createdAt || b.name
type Props = { pid: string; resource: CloudResource; scope?: CloudScope; service?: ProjectService }

export function DatabaseBackups({ pid, resource, scope, service }: Props) {
  const policy = scope ? backupPolicy(resource, service, pid) : null
  const identity = JSON.stringify([pid, resource.id, resource.externalId, resource.serviceId, resource.region,
    scope?.serviceId, scope?.region, resource.data?.database?.engine, resource.data?.database?.version,
    resource.data?.database?.created_at, policy])
  // A new resource or a changed policy must discard the draft, even when
  // the detail route reuses a warm list without another loading screen.
  return <BackupPanel key={identity} pid={pid} resource={resource} scope={scope} service={service} policy={policy} />
}

function BackupPanel({ pid, resource, scope, service, policy }: Props & { policy: BackupPolicy | null }) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const [editing, setEditing] = useState(false)
  const mounted = useRef(false)
  const closed = useRef(false)
  useLayoutEffect(() => { mounted.current = true; return () => { mounted.current = false } }, [])
  const path = `/project/${pid}/cloud/${resource.id}`
  // Keep writes serialized for a reused ID, but never share backup history
  // between the old and new databases while the replacement list is loading.
  const mutationKey = ["database-backups", pid, resource.id, scope?.serviceId, scope?.region, resource.externalId]
  const key = [...mutationKey, resource.data?.database?.created_at]
  const db = resource.data?.database
  const engine = db?.engine
  const firstComes = !!policy?.enabled && !!policy.schedule && (engine === "mariadb" || firstBackupWaits(engine, db?.chart_version))
  const instances = Number(db?.replicas ?? 1)
  // Turning backups on also moves the database to the location's chart, if that is newer and the database takes it.
  const turnOnWaits = firstBackupWaits(engine, db?.chart_version) ||
    (!keepsChart(instances, db?.chart_version) && firstBackupWaits(engine, service?.databasePlatformVersion))
  // The runs that were there when a backup was asked for. The new one shows once the cluster took the request, so the
  // history is read until it does, for ten minutes at most.
  const asked = useRef<{ known: Set<string>; until: number } | null>(null)
  const history = useQuery({
    queryKey: key, enabled: !!scope, retry: false, staleTime: 0, gcTime: 0,
    // Until the first, the newest or the requested run has ended.
    refetchInterval: ({ state: { data } }) => {
      const { known, until } = asked.current ?? {}
      if (known && (Date.now() > until! || data?.some((b) => !known.has(runKey(b))))) asked.current = null
      return asked.current || (data && (data.length
        ? !/^(completed|succeeded|failed|error)$/i.test(data[0].phase ?? "") : firstComes)) ? 15_000 : false
    },
    queryFn: async () => {
      const data = await apiFetch<{ result: BackupRun[] }>(`${path}/action`, {
        method: "POST", body: { action: "LIST_BACKUPS", data: {} }, cloud: scope,
      })
      if (!Array.isArray(data?.result) || data.result.some((b) => typeof b?.name !== "string" || !b.name ||
        (b.phase !== undefined && typeof b.phase !== "string") || (b.error !== undefined && typeof b.error !== "string"))) throw new Error("Backup history unavailable")
      return data.result.slice(0, 10)
    },
  })
  const pending = useIsMutating({ mutationKey }) > 0
  const save = useMutation({
    mutationKey, retry: false,
    mutationFn: async (edit: BackupEdit | null) => {
      if (!policy || !scope) throw new Error("Backup settings unavailable")
      // These reads can detect a changed projection, not lock an Application.
      // The server must independently validate the write against live state.
      const [fresh, services, locations] = await Promise.all([
        apiFetch<CloudResource>(path, { cloud: scope }),
        apiFetch<ProjectService[]>(`/project/${pid}/service`),
        apiFetch<Location[]>(`/project/${pid}/resource-types`),
      ])
      const matches = services.filter((s) => s.id === scope.serviceId)
      const location = backupLocation(resource, locations)
      if (location?.serviceId !== scope.serviceId || location.region !== scope.region || matches.length !== 1 ||
        fresh?.id !== resource.id || fresh.projectId !== resource.projectId ||
        fresh.externalId !== resource.externalId || fresh.serviceId !== resource.serviceId || fresh.region !== resource.region ||
        fresh.data?.database?.engine !== resource.data?.database?.engine || fresh.data?.database?.version !== resource.data?.database?.version ||
        fresh.data?.database?.created_at !== resource.data?.database?.created_at ||
        JSON.stringify(backupPolicy(fresh, matches[0], pid)) !== JSON.stringify(policy)) {
        throw new ApiError(409, 409, "Backup settings changed")
      }
      if (!mounted.current || (edit && closed.current)) return
      const result = await apiFetch<{ result: string }>(`${path}/action`, {
        method: "POST", body: { action: edit ? "SET_BACKUP" : "CREATE_BACKUP", data: edit ?? {} }, cloud: scope,
      })
      if (result?.result !== (edit ? "UPDATING" : "BACKING_UP")) throw new Error("Unconfirmed update")
      return true
    },
    onSuccess: async (accepted, edit) => {
      if (!accepted) return
      if (mounted.current) {
        setEditing(false)
        toast.success(edit ? "Backup settings update requested" : "Backup requested")
      }
      // Never merge the old dialog snapshot into an updated cache row.
      void qc.invalidateQueries({ queryKey: ["cloud", pid, "DATABASE_CLUSTER"] })
      if (!edit) {
        // With no cached data, invalidation alone can reuse the initial
        // in-flight request and display history from before the ACK.
        await qc.cancelQueries({ queryKey: key, exact: true })
        const before = qc.getQueryData<BackupRun[]>(key)
        if (before) asked.current = { known: new Set(before.map(runKey)), until: Date.now() + 600_000 }
        void qc.invalidateQueries({ queryKey: key, exact: true })
      }
    },
    onError: (error) => {
      if (mounted.current) {
        setEditing(false)
        // A refusal with a reason has a sentence for the customer.
        toast.error(error instanceof ApiError && (error.details as { reason?: string } | undefined)?.reason
          ? error.message : error instanceof ApiError && error.status === 409
          ? "Backup settings changed. Refresh and review them before trying again."
          : "Could not confirm the request. Check the backup settings and history before trying again.")
      }
      void qc.invalidateQueries({ queryKey: ["project-services", pid] })
      void qc.invalidateQueries({ queryKey: ["locations", pid] })
      void qc.invalidateQueries({ queryKey: ["cloud", pid, "DATABASE_CLUSTER"] })
    },
  })
  function request(edit: BackupEdit | null) {
    if (!policy || !scope || qc.isMutating({ mutationKey })) return
    closed.current = false
    save.mutate(edit)
  }
  const blocked = !policy || !scope || pending
  const turnOn = !!policy?.managed && !policy.enabled
  // Retention may be read-only during a rollout. A completed backup can
  // still open the existing restore form if the source remains enabled.
  const canRestore = restorableEngines.includes(engine ?? "") && !!scope && !!resource.externalId && resource.data?.database?.backup?.enabled === true &&
    (!resource.projectId || resource.projectId === pid) && service?.status !== "DISABLED" &&
    (service?.provider === undefined || service.provider === "dbaas")
  const retention = policy?.enabled ? (policy.days ? `${policy.days} ${policy.days === 1 ? "day" : "days"}` : "Kept forever") : "—"
  return (
    <Card>
      <CardHeader><CardTitle className="text-base">Backups</CardTitle></CardHeader>
      <CardContent className="grid gap-3">
        <dl className="grid gap-x-8 gap-y-3 text-sm sm:grid-cols-2">
          <div><dt className="text-xs text-muted-foreground">Scheduled backups</dt><dd>{policy?.enabled ? scheduleLabel(policy.schedule) : "—"}</dd></div>
          <div><dt className="text-xs text-muted-foreground">Retention</dt><dd>{retention}</dd></div>
        </dl>
        {!policy || !scope ? (
          <p className="text-sm" role="alert">Backup settings unavailable. Refresh the database before making changes.</p>
        ) : (
          <p className="text-xs text-muted-foreground">
            {policy.enabled ? "The schedule controls automatic backups. Check the history for completed runs." : turnOn ? "Backups are available but not turned on for this database."
                : "Backups are not configured for this database."}
          </p>
        )}
        <div className="flex flex-wrap gap-2">
          <Button size="sm" disabled={blocked || !policy?.enabled} onClick={() => request(null)}>Back up now</Button>
          <Button size="sm" variant="outline" onClick={() => void history.refetch()} disabled={!scope || history.isFetching}>
            {history.isFetching ? "Loading…" : "Refresh"}
          </Button>
          <Button size="sm" variant="outline" onClick={() => setEditing(true)} disabled={blocked}>{turnOn ? "Turn on backups" : "Schedule"}</Button>
        </div>
        <div className="grid gap-1">
          <div className="text-xs text-muted-foreground">Backup history</div>
          {!scope || history.isError ? <p role="alert">Could not load backup history. Refresh to try again.</p>
            : history.isPending ? <p role="status">Loading…</p>
              : !history.data.length ? <p className="text-sm text-muted-foreground">
                {firstComes ? "No backups yet. The first one starts by itself once the database is ready." : "No backups found."}</p>
                : history.data.map((b) => (
                  <div key={b.name} className="flex flex-wrap items-center justify-between gap-3 border p-2 text-xs">
                    <span className="truncate font-mono">{b.name}</span>
                    <span className="flex items-center gap-3">
                      {typeof b.sizeBytes === "number" && <span className="text-muted-foreground">{fmtBytes(b.sizeBytes)}</span>}
                      <span className="text-muted-foreground">{timeAgo(b.finishedAt || b.startedAt || b.createdAt)}</span>
                      <StatusBadge status={b.phase} />
                      <Button size="sm" variant="outline" disabled={!canRestore || pending || !isCompletedBackup(engine, b.phase) ||
                        (engine === "mysql" && !ownsMySQLBackup(resource.externalId ?? "", b.name))}
                        onClick={() => {
                          const q = new URLSearchParams({ restore: resource.externalId ?? "", backup: b.name })
                          navigate(`/p/${pid}/databases?${q}`, { state: { restoreIdentity: restoreIdentity(resource) } })
                        }}>
                        Restore
                      </Button>
                    </span>
                    {b.error && !isCompletedBackup(engine, b.phase) && (
                      <p className="line-clamp-4 w-full break-words text-destructive" title={b.error}>{b.error}</p>
                    )}
                  </div>
                ))}
        </div>
        <p className="text-xs text-muted-foreground">{engine === "mariadb"
          ? "Restoring a MariaDB backup here is not possible yet. Ask your operator if you need one back."
          : "Restore creates a new database and leaves this one running."}</p>
        {editing && policy && (
          <BackupDialog policy={policy} turnOn={turnOn} engine={engine} instances={instances} firstWaits={turnOnWaits} shutdownWait={turnOnWaits ? 5 : db?.shutdown_wait_seconds} pending={pending} onClose={() => { closed.current = true; setEditing(false) }} onSubmit={request} />
        )}
      </CardContent>
    </Card>
  )
}

function BackupDialog({ policy, turnOn, engine, instances, firstWaits, shutdownWait, pending, onClose, onSubmit }: {
  policy: BackupPolicy; turnOn: boolean; engine?: string; instances: number; firstWaits: boolean; shutdownWait: unknown; pending: boolean; onClose: () => void; onSubmit: (edit: BackupEdit) => void
}) {
  const [scheduled, setScheduled] = useState(turnOn || !!policy.schedule)
  const offered = schedules.filter((s) => scheduleAllowed(engine, policy.managed, s.value))
  // MariaDB ships no log between two backups, so it starts with the daily one. A stored schedule that is no longer
  // offered stays: the location keeps it, and on an older database chart takes no other.
  const [schedule, setSchedule] = useState(policy.schedule || schedules[engine === "mariadb" ? 1 : 0].value)
  const [retention, setRetention] = useState(String(policy.days))
  const edit = backupEdit(policy, scheduled, schedule, retention)
  const custom = policy.schedule && !offered.some((s) => s.value === policy.schedule)
  const range = `${policy.managed ? 1 : 0}–${policy.maxDays}`
  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
      <DialogContent className="max-h-[85vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{turnOn ? "Turn on backups" : "Backup schedule"}</DialogTitle>
          <DialogDescription>Set when automatic backups run and how long to keep them.</DialogDescription>
        </DialogHeader>
        {turnOn && (
          <div role="note" className="grid gap-2 border p-3 text-sm">
            <p>{engine === "mysql" || engine === "mariadb"
              ? "The database can restart while backups are set up. It accepts no writes during a restart, and open connections are dropped."
              : instances > 1
              ? "The replicas restart first, then the primary restarts in place. The database accepts no writes while the primary restarts. " + closesConnections(shutdownWait) + " Your application must reconnect."
              : `The database restarts once. ${closesConnections(shutdownWait)} It is usually back about half a minute after that, longer the first time. Your application must reconnect.`}</p>
            <p>Recovery reaches back to the first completed backup, not to the time before it.
              {scheduled && firstWaits
                ? " The first backup starts by itself once the database is ready again. It then shows in the backup history."
                : scheduled ? " The first backup may fail while the database restarts. After the restart, check the backup history for a completed backup, and use Back up now if there is none."
                : " Without a schedule, take that backup yourself: after the restart use Back up now, then check the backup history for its completion."}</p>
          </div>
        )}
        <div className="flex items-center justify-between gap-4 border p-3">
          <Label htmlFor="bk-enabled">Scheduled backups</Label>
          <Switch id="bk-enabled" checked={scheduled} onCheckedChange={setScheduled} disabled={pending} />
        </div>
        {scheduled ? (
          <>
            <div className="grid gap-2">
              <Label htmlFor="bk-schedule">Schedule</Label>
              <Select value={schedule} onValueChange={setSchedule} disabled={pending}>
                <SelectTrigger id="bk-schedule" className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>
                  {custom && <SelectItem value={policy.schedule}>Custom ({policy.schedule})</SelectItem>}
                  {offered.map((s) => <SelectItem key={s.value} value={s.value}>{s.label}</SelectItem>)}
                </SelectContent>
              </Select>
              <p className="text-xs text-muted-foreground">
                {engine === "mariadb" ? "Each backup is a full copy. What is written after the last one is not in any backup." : "More frequent backups use more storage."}
              </p>
            </div>
            <div className="grid gap-2">
              <Label htmlFor="bk-ret">Keep for (days)</Label>
              <Input id="bk-ret" value={retention} onChange={(e) => setRetention(e.target.value)} inputMode="numeric"
                disabled={pending} aria-invalid={!edit} aria-describedby="bk-hint" />
              <p id="bk-hint" className="text-xs text-muted-foreground">
                {policy.managed ? `1–${policy.maxDays} days. New databases default to 7 days.` : "0 keeps backups forever. Maximum: 3650 days."}
              </p>
              {!edit && <p role="alert" className="text-sm text-destructive">Enter a whole number of days ({range}).</p>}
            </div>
          </>
        ) : (
          <p className="text-sm">On demand only. Retention: {policy.days ? `${policy.days} ${policy.days === 1 ? "day" : "days"}` : "kept forever"}.
            {!edit && ` At most ${policy.maxDays} days can be kept: set them with the schedule on first.`}</p>
        )}
        {pending && <p role="status" className="text-xs text-muted-foreground">Closing stops a pending check, not an update already sent.</p>}
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>{pending ? "Close" : "Cancel"}</Button>
          <Button disabled={!edit || pending} onClick={() => { if (edit) onSubmit(edit) }}>{pending ? "Applying…" : turnOn ? "Turn on" : "Apply"}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
