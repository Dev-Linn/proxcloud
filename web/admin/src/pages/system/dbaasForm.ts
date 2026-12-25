// dbaasForm.ts — the shape of the form in dbaasProvider.tsx: its empty state, its checks, and what it reads from and
// writes to the stored provider.

export type DbaasFormState = {
  name: string
  region: string
  kubeconfig: string
  chartRepo: string
  chartVersion: string
  argoNamespace: string
  argoProject: string
  // MetalLB address pool every tenant-facing database LoadBalancer draws its address from.
  lbAddressPool: string
  // Topology key the replicas of one database spread across (hard anti-affinity). Empty = the
  // chart default, topology.kubernetes.io/zone; a one-node site sets e.g. kubernetes.io/hostname.
  zoneKey: string
  // S3 object store every database's backups land in. Customers never choose it — they only
  // turn backups on. Empty bucket/endpoint = the whole backup surface stays hidden.
  backupEndpoint: string
  backupBucket: string
  backupRegion: string
  backupPrefix: string
  backupPathStyle: boolean
  backupCaSecret: string
  // Write-only, like the kubeconfig: blank on edit keeps the stored value.
  backupAccessKey: string
  backupSecretKey: string
  storageClasses: string // comma-separated
  engines: string // one "postgresql=16,17,18" line per engine
  valkeyEnabled: boolean // valkey is pre-GA — its line is rejected unless explicitly enabled
  // The stored config.database object as loaded from the service. The engines textarea only
  // round-trips versions, and the update route replaces top-level config keys wholesale — so
  // everything the form does not own (limits, per-engine default/replicas/beta, future keys)
  // must be carried here and merged back on save, or a plain Save would silently wipe it.
  storedDatabase: Record<string, any>
}

export const emptyDbaasForm: DbaasFormState = {
  name: "",
  region: "az1",
  kubeconfig: "",
  chartRepo: "ghcr.io/mutex-solutions/charts",
  chartVersion: "",
  argoNamespace: "argocd",
  argoProject: "proxcloud-dbaas",
  lbAddressPool: "",
  zoneKey: "",
  backupEndpoint: "",
  backupBucket: "",
  backupRegion: "",
  backupPrefix: "",
  backupPathStyle: true,
  backupCaSecret: "",
  backupAccessKey: "",
  backupSecretKey: "",
  storageClasses: "",
  engines: "",
  valkeyEnabled: false,
  storedDatabase: {},
}

export const DBAAS_ENGINES = ["postgresql", "mysql", "mariadb", "valkey", "ferretdb", "opensearch", "kafka"] as const

const splitCsv = (s: string) => s.split(",").map((v) => v.trim()).filter(Boolean)

// parseEngines turns the engines textarea into the config.database.engines map. Line grammar:
// `postgresql=16,17,18` with an optional replica-choice suffix `@1,3` (allowed instance counts
// 1..3; omitted = the server default of one instance). null = malformed (bad line shape,
// unknown engine, duplicate line, empty version list, replicas outside 1..3, or a valkey line
// while the beta switch is off).
export function parseEngines(raw: string, valkeyEnabled: boolean): Record<string, { versions: string[]; replicas?: number[] }> | null {
  const out: Record<string, { versions: string[]; replicas?: number[] }> = {}
  for (const line of raw.split("\n")) {
    const t = line.trim()
    if (!t) continue
    const eq = t.indexOf("=")
    if (eq <= 0 || eq === t.length - 1) return null
    const engine = t.slice(0, eq).trim()
    if (!(DBAAS_ENGINES as readonly string[]).includes(engine)) return null
    if (engine === "valkey" && !valkeyEnabled) return null
    if (out[engine]) return null
    const rest = t.slice(eq + 1)
    const at = rest.indexOf("@")
    const versions = splitCsv(at >= 0 ? rest.slice(0, at) : rest)
    if (versions.length === 0) return null
    let replicas: number[] | undefined
    if (at >= 0) {
      replicas = splitCsv(rest.slice(at + 1)).map(Number)
      if (replicas.length === 0 || replicas.some((n) => !Number.isInteger(n) || n < 1 || n > 3)) return null
      if (new Set(replicas).size !== replicas.length) return null
    }
    out[engine] = replicas ? { versions, replicas } : { versions }
  }
  return out
}

export const dbaasFormValid = (f: DbaasFormState, requireKubeconfig = true) => {
  const engines = parseEngines(f.engines, f.valkeyEnabled)
  const required = [f.name, f.region, f.chartRepo, f.chartVersion]
  if (requireKubeconfig) required.push(f.kubeconfig)
  return required.every((v) => v.trim() !== "") && engines !== null && Object.keys(engines).length > 0
}

// The database.* keys the form edits directly — everything else stored under config.database
// (limits, future keys) passes through dbaasConfigBlocks untouched.
const FORM_OWNED_DATABASE_KEYS = ["lbAddressPool", "storageClasses", "engines", "backup", "scheduling"]

// dbaasConfigBlocks are the two config sub-objects proxcloud reads. The admin update route
// replaces top-level config keys wholesale, so each block must always be sent complete —
// deep-merged over the stored config.database, because the textarea grammar only carries
// versions: per engine the parsed versions replace the stored ones, `default` is kept if
// still offered (else the first parsed version), and `replicas`/`beta`/any other stored
// per-engine keys survive. Engines removed from the textarea are removed.
export function dbaasConfigBlocks(f: DbaasFormState) {
  const stored = f.storedDatabase ?? {}
  const storedEngines = (stored.engines as Record<string, Record<string, any>>) ?? {}
  const engines: Record<string, any> = {}
  for (const [name, { versions, replicas }] of Object.entries(parseEngines(f.engines, f.valkeyEnabled) ?? {})) {
    const prev = storedEngines[name] ?? {}
    engines[name] = {
      ...prev,
      versions,
      // An explicit @suffix replaces the stored replica choices; without one they survive.
      ...(replicas ? { replicas } : {}),
      default: prev.default && versions.includes(prev.default) ? prev.default : versions[0],
      // valkey only parses with the beta switch on; the server refuses a beta engine without
      // the customer acknowledgement, so its offer must always carry the beta flag.
      ...(name === "valkey" ? { beta: true } : {}),
    }
  }
  const passthrough = { ...stored }
  for (const k of FORM_OWNED_DATABASE_KEYS) delete passthrough[k]
  return {
    argocd: {
      namespace: f.argoNamespace.trim() || "argocd",
      project: f.argoProject.trim() || "proxcloud-dbaas",
      chartRepo: f.chartRepo.trim(),
      chartName: "database-cluster",
      chartVersion: f.chartVersion.trim(),
    },
    database: {
      ...passthrough,
      lbAddressPool: f.lbAddressPool.trim(),
      backup: {
        endpoint: f.backupEndpoint.trim(),
        bucket: f.backupBucket.trim(),
        region: f.backupRegion.trim(),
        prefix: f.backupPrefix.trim(),
        pathStyle: f.backupPathStyle,
        caCertSecret: f.backupCaSecret.trim(),
      },
      // nodeSelector / tolerations (a dedicated database node pool) are not edited here — they
      // ride along from the stored document; only the zone spread key is the form's.
      scheduling: { ...((stored.scheduling as Record<string, any>) ?? {}), zoneKey: f.zoneKey.trim() },
      storageClasses: splitCsv(f.storageClasses),
      engines,
    },
  }
}

export function dbaasFormToBody(f: DbaasFormState) {
  const region = f.region.trim()
  return {
    name: f.name.trim(),
    type: "CLOUD",
    status: "PUBLIC",
    config: {
      provider: "dbaas",
      region,
      regions: { [region]: { name: region, country: "", displayName: region } },
      // database is the ONLY service a dbaas provider serves — enabled directly, no discovery.
      services: { database: { [region]: true } },
      ...dbaasConfigBlocks(f),
    },
    secret: {
      kubeconfig: f.kubeconfig.trim(),
      // Backup credentials are provider secrets like the kubeconfig: encrypted at rest and
      // stripped from admin reads. Absent keys simply mean "no object store yet".
      ...(f.backupAccessKey.trim() ? { backupAccessKey: f.backupAccessKey.trim() } : {}),
      ...(f.backupSecretKey.trim() ? { backupSecretKey: f.backupSecretKey.trim() } : {}),
    },
  }
}

// dbaasFormFromService fills the form from a stored provider so the detail page can edit it.
// The kubeconfig is never returned by the API (secrets are stripped) — it stays blank and is
// only sent when the operator pastes a new one.
export function dbaasFormFromService(svc: {
  name?: string
  config?: Record<string, any>
}): DbaasFormState {
  const cfg = svc.config ?? {}
  const argo = (cfg.argocd as Record<string, any>) ?? {}
  const database = (cfg.database as Record<string, any>) ?? {}
  const backup = (database.backup as Record<string, any>) ?? {}
  const regions = Object.keys((cfg.regions as Record<string, unknown>) ?? {})
  const engines = (database.engines as Record<string, { versions?: string[]; replicas?: number[] }>) ?? {}
  const engineLines = Object.entries(engines).map(
    ([e, o]) => `${e}=${(o?.versions ?? []).join(",")}${o?.replicas?.length ? `@${o.replicas.join(",")}` : ""}`,
  )
  return {
    ...emptyDbaasForm,
    name: svc.name ?? "",
    region: String(cfg.region ?? regions[0] ?? ""),
    kubeconfig: "",
    chartRepo: String(argo.chartRepo ?? emptyDbaasForm.chartRepo),
    chartVersion: String(argo.chartVersion ?? ""),
    argoNamespace: String(argo.namespace ?? "argocd"),
    argoProject: String(argo.project ?? "proxcloud-dbaas"),
    lbAddressPool: String(database.lbAddressPool ?? ""),
    zoneKey: String((database.scheduling as Record<string, any> | undefined)?.zoneKey ?? ""),
    backupEndpoint: String(backup.endpoint ?? ""),
    backupBucket: String(backup.bucket ?? ""),
    backupRegion: String(backup.region ?? ""),
    backupPrefix: String(backup.prefix ?? ""),
    backupPathStyle: backup.pathStyle !== false,
    backupCaSecret: String(backup.caCertSecret ?? ""),
    storageClasses: ((database.storageClasses as string[]) ?? []).join(","),
    engines: engineLines.join("\n"),
    valkeyEnabled: !!engines.valkey,
    storedDatabase: database,
  }
}
