import { apiFetch, type CloudScope } from "@/lib/api"
import type { CloudResource, Location, ProjectService } from "@/lib/types"

export type RestoreSource = {
  id: string
  resourceId: string
  name: string
  engine: string
  version: string
  createdAt: string
  location: CloudScope
}

// The engines whose backups come up as a new database. MariaDB's do not yet: the copy has the root password of its
// source and the operator expects another one, so the new database would be billed and never start.
export const restorableEngines = ["postgresql", "mysql", "ferretdb"]

// Both identifiers matter: LIST_BACKUPS takes the cache ID; the create body
// carries only the external ID. Reject duplicates before filtering by site.
export function restoreSourcesFor(pid: string, rows: CloudResource[], locations: Location[], services: ProjectService[]): RestoreSource[] {
  if (!Array.isArray(rows) || !Array.isArray(locations) || !Array.isArray(services)) return []
  const external = new Map<string, number>()
  const resources = new Map<string, number>()
  for (const { id, externalId } of rows) {
    if (externalId) external.set(externalId, (external.get(externalId) ?? 0) + 1)
    if (id) resources.set(id, (resources.get(id) ?? 0) + 1)
  }
  return rows.flatMap((row) => {
    const { id, externalId, serviceId, region } = row
    const db = row.data?.database
    if (!pid || row.type !== "DATABASE_CLUSTER" || row.projectId !== pid || !id || !externalId ||
      ![id, externalId, serviceId, region].every((key) => typeof key === "string" && key && key.trim() === key) ||
      resources.get(id) !== 1 || external.get(externalId) !== 1 || !serviceId || !region ||
      db?.id !== externalId || db.backup?.enabled !== true) return []

    // A missing location is not an invitation to use the first location.
    const matches = locations.filter((l) => l.serviceId === serviceId && l.region === region)
    const attached = services.filter((s) => s.id === serviceId)
    if (matches.length !== 1 || matches[0].provider !== "dbaas" || !Array.isArray(matches[0].resourceTypes) ||
      !matches[0].resourceTypes.includes("DATABASE_CLUSTER") || attached.length !== 1) return []
    const service = attached[0]
    if (service.databaseBackupConfigured !== true || service.status === "DISABLED" ||
      (service.provider !== undefined && service.provider !== "dbaas")) return []
    const { engine, version } = db
    if (!restorableEngines.includes(engine) || typeof version !== "string" || !version) return []
    const offer = service.databaseEngines?.[engine]
    if (!Array.isArray(offer?.versions) || !(offer.versions.includes(version) || offer.retiredVersions?.includes(version))) return []
    if (engine === "postgresql" && (!/^[1-9][0-9]+$/.test(version) || !/^(pc-d-|std-)[0-9a-f]{8}$/.test(externalId))) return []
    if (db.created_at !== undefined && typeof db.created_at !== "string") return []
    return [{ id: externalId, resourceId: id, name: typeof db.name === "string" && db.name || externalId, engine, version,
      createdAt: db.created_at ?? "", location: { serviceId, region } }]
  })
}

// Only the reference travels with an in-app history click, never the database DTO.
export function restoreIdentity(row: CloudResource) {
  const db = row.data?.database
  return JSON.stringify([row.projectId, row.id, row.externalId, row.serviceId, row.region, db?.engine, db?.version, db?.created_at ?? ""])
}

export function sameRestoreSource(a: RestoreSource, b: RestoreSource) {
  return a.id === b.id && a.resourceId === b.resourceId && a.engine === b.engine && a.version === b.version &&
    a.location.serviceId === b.location.serviceId && a.location.region === b.location.region && a.createdAt === b.createdAt
}

// The project list may be stale even on a settled database. Check all sites
// again just before create. This does not lock the source or replace the server check.
export async function confirmRestoreSource(pid: string, source: RestoreSource) {
  const [rows, services, locations] = await Promise.all([
    apiFetch<CloudResource[]>(`/project/${pid}/resource?type=DATABASE_CLUSTER`, { method: "POST", cloud: source.location }),
    apiFetch<ProjectService[]>(`/project/${pid}/service`),
    apiFetch<Location[]>(`/project/${pid}/resource-types`),
  ])
  return restoreSourcesFor(pid, rows, locations, services).some((s) => sameRestoreSource(s, source))
}

type NamedBackup = { name: string; phase?: string; finishedAt?: string }

// The Percona operator reports Succeeded. Also accept the completed phase
// used by the console history. The URL alone cannot pick a backup object.
export function isCompletedBackup(engine: string, phase?: string) {
  return typeof phase === "string" && (phase.toLowerCase() === "completed" || (engine === "mysql" && phase.toLowerCase() === "succeeded"))
}

// The Percona operator names its scheduled runs cron-<database>-….
export function ownsMySQLBackup(id: string, name: string) {
  return name.startsWith(`${id}-`) || name.startsWith(`cron-${id}-`)
}

export async function completedMySQLBackups(pid: string, source: RestoreSource) {
  const answer = await apiFetch<{ result: NamedBackup[] }>(`/project/${pid}/cloud/${source.resourceId}/action`, {
    method: "POST", body: { action: "LIST_BACKUPS", data: {} }, cloud: source.location,
  })
  const runs = answer?.result
  if (!Array.isArray(runs)) throw new Error("Backup history unavailable")
  const names = new Map<string, number>()
  for (const run of runs) {
    if (typeof run?.name !== "string" || !run.name) throw new Error("Backup history unavailable")
    names.set(run.name, (names.get(run.name) ?? 0) + 1)
  }
  return runs.filter((run) => names.get(run.name) === 1 && ownsMySQLBackup(source.id, run.name) &&
    isCompletedBackup(source.engine, run.phase))
}
