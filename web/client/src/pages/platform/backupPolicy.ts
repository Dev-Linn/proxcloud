import type { CloudResource, Location, ProjectService } from "@/lib/types"
import type { CloudScope } from "@/lib/api"

// A policy version describes the wire contract, not whether a backup finished.
// Both projections must agree. A seven-day operator setting is not a signal.
// PostgreSQL rows written before the policy covered every engine keep the first name.
const isPlatform = (policy: unknown, engine: string) =>
  policy === "platform-db-v1" || (policy === "platform-postgresql-v1" && engine === "postgresql")
// What the server applies when backups are turned on without a retention.
const managedDefaultDays = 7
// Every MariaDB backup is a full copy: on the platform store at most one a day by schedule, kept for at most 7 days.
const fullCopyMaxDays = 7
// maxDays: what a change may ask for; the stored days can be more.
export type BackupPolicy = { managed: boolean; enabled: boolean; days: number; schedule: string; maxDays: number }
export type BackupEdit = { enabled: true; schedule: string; retentionDays?: number }

// Whether a schedule is one the location takes: with a full copy per run, one fixed minute and hour.
export const scheduleAllowed = (engine: string | undefined, managed: boolean, cron: string) =>
  !managed || engine !== "mariadb" || /^\d+ \d+ /.test(cron)

const chartAtLeast = (chart: string | undefined, release: string) => (chart ?? "").localeCompare(release, undefined, { numeric: true }) >= 0
// From database chart 0.6.1 on, the first backup of an engine on CloudNativePG waits for the restart that adds the backup
// sidecar. On an older chart it starts before it and fails.
export const firstBackupWaits = (engine?: string, chart?: string) =>
  (engine === "postgresql" || engine === "ferretdb") && chartAtLeast(chart, "0.6.1")
// Whether turning backups on leaves the database on its chart although the location has a newer one: several instances
// before 0.5.1, where the newer chart changes the image (setPlatformBackup in internal/cloud/dbaas).
export const keepsChart = (instances: number, chart?: string) => instances > 1 && !chartAtLeast(chart, "0.5.1")
// How long a planned restart on CloudNativePG waits for open connections: the live value, or the operator's default.
export const closesConnections = (wait: unknown) =>
  `Open connections are closed after ${typeof wait === "number" ? wait : 180} seconds, and no new ones are accepted in the meantime.`

// Old rows can omit the service or region. Do not guess when more than
// one location fits, or when the service is no longer attached.
export function backupLocation(resource: CloudResource, locations: Location[]): CloudScope | undefined {
  const matches = locations.filter((l) => l.provider === "dbaas" && l.serviceId && l.region &&
    Array.isArray(l.resourceTypes) && l.resourceTypes.includes("DATABASE_CLUSTER") &&
    (!resource.serviceId || l.serviceId === resource.serviceId) && (!resource.region || l.region === resource.region))
  if (matches.length !== 1) return undefined
  const { serviceId, region } = matches[0]
  return serviceId && region ? { serviceId, region } : undefined
}

export function backupPolicy(resource: CloudResource, service: ProjectService | undefined, pid: string): BackupPolicy | null {
  const db = resource.data?.database
  const block = db?.backup
  if (service?.databaseBackupConfigured !== true || service.status === "DISABLED" || resource.type !== "DATABASE_CLUSTER" ||
    (service.provider !== undefined && service.provider !== "dbaas") ||
    (resource.projectId && resource.projectId !== pid) || (resource.serviceId && resource.serviceId !== service.id) ||
    !["postgresql", "mysql", "mariadb", "ferretdb"].includes(db?.engine)) return null

  const managed = service.databaseBackupPolicy !== undefined || block?.policy !== undefined
  const { versions, retiredVersions } = service.databaseEngines?.[db.engine] ?? {}
  if (managed && (!isPlatform(service.databaseBackupPolicy, db.engine) || !isPlatform(block?.policy, db.engine) ||
    !resource.serviceId || !resource.region ||
    !Array.isArray(versions) || typeof db.version !== "string" || !db.version || !(versions.includes(db.version) || retiredVersions?.includes(db.version)) ||
    resource.projectId !== pid || !resource.externalId || resource.externalId !== db.id)) return null

  // A store added to a legacy location can be configured for the first time.
  // An ALREADY enabled external store with no positive retention is unlimited.
  if (block === undefined) return { managed: false, enabled: false, days: 30, schedule: "", maxDays: 3650 }
  if (typeof block?.enabled !== "boolean" || (block.schedule !== undefined && typeof block.schedule !== "string")) return null
  if (block.schedule && !block.schedule.trim()) return null
  // Managed and not enabled: made before the location had the platform store.
  // Backups are available, and off until the customer turns them on.
  const days = managed && !block.enabled ? managedDefaultDays
    : block.retentionDays === undefined && !managed ? (block.enabled ? 0 : 30) : block.retentionDays
  if (!Number.isInteger(days) || days < (managed ? 1 : 0) || days > (managed ? 30 : 3650)) return null
  return { managed, enabled: block.enabled, days, schedule: block.schedule ?? "", maxDays: !managed ? 3650 : db.engine === "mariadb" ? fullCopyMaxDays : 30 }
}

export function backupEdit(policy: BackupPolicy, scheduled: boolean, cron: string, input: string): BackupEdit | null {
  // Never submit a hidden edit after the schedule is switched off. On the
  // operator path the old API treats omission as zero, so send the actual
  // window. On the managed path omit an unchanged window for a live read,
  // except when turning backups on: there is no window on the server yet.
  const value = scheduled ? input : String(policy.days)
  const days = Number(value)
  if (!/^\d{1,4}$/.test(value) || days < (policy.managed ? 1 : 0) || days > policy.maxDays) return null
  return {
    enabled: true, schedule: scheduled ? cron : "",
    ...(!policy.managed || !policy.enabled || days !== policy.days ? { retentionDays: days } : {}),
  }
}
