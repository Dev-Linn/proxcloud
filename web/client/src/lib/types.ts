// Core DTO shapes from the ProxCloud API (optional fields may
// be absent — keep everything optional unless proven always-present).

export type Project = {
  id: string
  name: string
  status?: string
  organizationId?: string
  billingProfileId?: string
  memberships?: Array<{ sub?: string; roles?: string[] }>
  services?: Array<{ serviceId?: string; config?: Record<string, unknown> }>
  // false/absent = the client gets no external-network picker (the server auto-picks the pool for
  // public NICs); true = the client chooses.
  publicNetworksVisible?: boolean
  // false/absent = the dashboard does not show the region GPU capacity; true = it does.
  gpuCapacityVisible?: boolean
}

// GET /project/{id}/gpu-capacity — the region's cluster GPU capacity (available/total per model),
// only populated when the operator enabled it for the project.
export type GpuCapacityUsage = {
  visible: boolean
  region?: string
  // maxPerServer: the most one new server can get, since free GPUs can be on several hosts. maxOnOneSocket: the same when
  // they must share a CPU socket (gpuSameSocket).
  capacity: Array<{ model: string; available: number; total: number; maxPerServer?: number; maxOnOneSocket?: number }>
  warnings: string[]
}

export type Organization = {
  id: string
  name?: string
  billingProfileId?: string
  members?: Array<{ sub?: string; roles?: string[]; email?: string }>
  // The caller's role patterns in this organization (rbac static roles), e.g. "project:*".
  currentUserPermissions?: string[]
}

export type BillingSummary = {
  id?: string
  status?: string
  currency?: string
  // The four figures below are left out when they could not be read: unknown, not zero.
  balance?: number
  accountCredit?: number
  promotionalCredit?: number
  currentMonthUsage?: number
  defaultCardId?: string
  hasBillingDetails?: boolean
  fullName?: string
  firstName?: string
  lastName?: string
  phone?: string
  address?: string
  city?: string
  county?: string
  country?: string
  zipCode?: string
  company?: boolean
  companyName?: string
  vatCode?: string
  // Extra invoice/billing e-mail recipients (every billing mail goes to `email` + these).
  contacts?: BillingContact[]
  // Payment settings: PREPAID (default; bills settle from credit) | POSTPAID (every issued bill
  // is charged to the saved card), and the preferred gateway preselected for deposits / new cards.
  paymentMode?: "PREPAID" | "POSTPAID"
  paymentGatewayId?: string
  [k: string]: unknown
}

export type BillingContact = { name?: string; email?: string }

// Payment gateway as listed by GET /payment/{bp}/gateway (no secrets): Stripe carries the
// Elements publicKey, Airwallex the SDK env ("demo" | "prod"), BankTransfer the operator-entered
// transfer instructions.
export type Gateway = {
  id?: string
  name?: string
  thirdParty?: string
  addCard?: boolean
  addFunds?: boolean
  minDeposit?: number | string
  metadata?: { publicKey?: string; env?: string; instructions?: string; minDeposit?: number }
}

export type CloudResource = {
  id: string
  type: string
  name?: string
  status?: string
  externalId?: string
  // Which cloud service/region the resource lives on — set on rows synced after the fields
  // were introduced; consumers must fall back to a project-level location when absent.
  serviceId?: string
  region?: string
  projectId?: string
  createdAt?: string
  info?: { createdAt?: string; updatedAt?: string }
  data?: Record<string, any>
  [k: string]: unknown
}

export type ProjectService = {
  id: string
  // Sandbox services only: the template catalog, offered GPU models and size/lifetime limits.
  sandboxTemplates?: SandboxTemplate[]
  sandboxGpuModels?: string[]
  sandboxLimits?: SandboxLimits
  // true when the location offers the E2B-compatible API (envd and a sandbox domain).
  sandboxE2B?: boolean
  // Sandbox services only, present only when functions are enabled there: the console's gate for
  // the Functions page, and the limits its form checks against. `true` = enabled, default limits.
  functions?: true | Partial<FunctionLimits>
  name?: string
  type?: string
  status?: string
  // Managed-Kubernetes (kamaji) services only: curated cluster versions, plus an optional
  // admin allowlist of node-group flavor ids (present and non-empty only when configured).
  kubernetesVersions?: string[]
  kubernetesFlavorIds?: string[]
  // Curated node-image variant names per version (e.g. {"1.35.4": ["nvidia"]}) — a node group
  // may pick one instead of the version's default image. Present only when configured.
  kubernetesImageVariants?: Record<string, string[]>
  // The provider's pinned platform (chart) version — feeds the opt-in "platform update" offer.
  kubernetesPlatformVersion?: string
  // Whether new clusters of this location get block volumes; message says what that means for a claim when they do not.
  // existing: a cluster without them may get them, which ENABLE_BLOCK_VOLUMES decides on the cluster's own provider.
  kubernetesBlockVolumes?: { available: boolean; existing: boolean; message?: string }
  // Whether a cluster of this location may have three control plane replicas (SET_HA, and ha at create). message says why
  // not, or, when it is available, that the portal cannot tell what they protect from.
  kubernetesHA?: { available: boolean; message?: string }
  // Managed-database (dbaas) services only: the curated per-engine catalog the create
  // wizard offers, the provider's pinned platform (chart) version, the size limits the
  // create form validates against (0/absent = unbounded), and the optional StorageClass
  // allowlist (present only when configured; absent = the cluster default only).
  databaseEngines?: Record<string, DatabaseEngineOffer>
  databasePlatformVersion?: string
  databaseLimits?: DatabaseLimits
  databaseStorageClasses?: string[]
  // The most instances a new database can have here, below what databaseEngines offers; absent = no such limit. An
  // existing one is not held to it: it may be on a newer chart, and the API decides.
  databaseMaxNewReplicas?: number
  // What several instances of a database do not survive at this location; absent when each has a zone of its own.
  databasePlacementNote?: string
  // Why autoscale cannot be turned on for a database of this location; absent when it can.
  databaseAutoscaleRefusal?: string
  // Whether the location has an S3 backup store (the whole backup surface hides otherwise) and
  // the server-side tunable catalog per engine (the configuration form renders from it).
  databaseBackupConfigured?: boolean
  databaseParameters?: Record<string, unknown[]>
  // Proxmox services only, once the services sync has read the site: whether its firewall enforces any rule.
  firewallEnforced?: { ok: boolean; at?: string }
  [k: string]: unknown
}

export type DatabaseLimits = {
  maxCpu?: number
  maxMemoryGiB?: number
  maxStorageGiB?: number
}

export type DatabaseEngineOffer = {
  versions?: string[]
  // Not for a new database (out of support, or no longer offered), but an existing one still takes backups and restores
  // into a new one.
  retiredVersions?: string[]
  default?: string
  // Allowed replica counts (e.g. [1, 3]); absent = 1 or 3.
  replicas?: number[]
  beta?: boolean
  // Off sale: no new empty database. What an existing one takes goes on, a restore into a new one included.
  closed?: boolean
}

// Live quota values. `reserved` is capacity promised to in-flight
// operations, so consumers must include it when calculating current usage.
export type QuotaMetric = {
  used: number
  reserved: number
  // A negative limit means unlimited.
  limit: number
}

// One public address the floatingIps quota counts, with what holds it: a server's public NIC, a load balancer's
// own address, a Service of a Kubernetes cluster, an address a cluster keeps, or one on its way back to the pool.
export type QuotaAddress = {
  ip: string
  networkId?: string
  kind: "server" | "loadBalancer" | "service" | "kept" | "releasing"
  name?: string
  resourceId?: string
  cluster?: string
  clusterName?: string
  since?: string
}

export type ProjectQuotaUsage = {
  serviceId: string
  region: string
  compute?: {
    instances?: QuotaMetric
    cores?: QuotaMetric
    ramMb?: QuotaMetric
  }
  storage?: {
    volumes?: QuotaMetric
    gigabytes?: QuotaMetric
    snapshots?: QuotaMetric
    perVolumeGigabytes?: QuotaMetric
    volumeTypes?: Record<string, {
      volumes?: QuotaMetric
      gigabytes?: QuotaMetric
      snapshots?: QuotaMetric
    }>
  }
  // The network leg (a Proxmox project): the public addresses in use next to their limit, and which they are.
  network?: {
    networks?: QuotaMetric
    floatingIps?: QuotaMetric
    addresses?: QuotaAddress[]
  }
  gpu: {
    limits: Record<string, number>
    usage: Record<string, number>
    // False means the cache could not provide a trustworthy usage snapshot.
    // Limits remain useful for display, but the UI must not treat missing usage as zero.
    usageAvailable: boolean
  }
  // A partial provider response still returns the metrics that were available.
  warnings: string[]
}

export type Location = {
  /** Only supplied on an enabled S3 location for callers with API access. */
  s3Endpoint?: string
  /** The region S3 requests are signed with, sent with s3Endpoint. It can differ from `region`. */
  s3Region?: string
  serviceId?: string
  region?: string
  displayName?: string
  resourceTypes?: string[]
  /** Backing provider: "proxmox" | "ceph-s3" | "rustfs" | "kamaji" | "dbaas". */
  provider?: string
  serviceName?: string
  [k: string]: unknown
}

export type CostInfo = {
  currentMonthCosts?: number
  lastMonthCosts?: number
  /**
   * Estimate: this month's cost so far + what the resources running now will still accrue until the
   * end of the billing month (UTC), at their current price-plan rates.
   */
  forecastedMonthEndCosts?: number
  forecastedMonthEndCostsByType?: Record<string, number>
  /** True when part of the forecast could not be projected and is held at its current cost. */
  forecastApproximate?: boolean
  /** Why it is approximate: "unrated" | "usage" | "stale" | "unavailable" | "external_billing". */
  forecastApproximateReasons?: string[]
  /** Billing resource types the price plans could not rate (held at their current cost). */
  forecastUnratedTypes?: string[]
  currentMonthCostsByType?: Record<string, number>
  lastMonthCostsByType?: Record<string, number>
  topResourcePrices?: Array<{
    // Backend emits currentCost; price is a legacy alias some callers still read.
    currentCost?: number
    /** Estimated month-end cost of this resource (currentCost + what it still accrues). */
    forecastedCost?: number
    price?: number
    resource?: { id?: string; type?: string; name?: string; createdAt?: string; data?: Record<string, any> }
  }>
}

export type ProjectCostResponse = CostInfo & {
  projects?: Record<string, CostInfo>
  billingProfileCostInfo?: CostInfo
  proratedMonthEndCosts?: number
  /** The base currency: the one of every amount here but payableAmount. */
  currency?: string
  /** Unpaid net of open and issued bills, before tax. A field left out is unknown, not zero. */
  dueAmount?: number
  /** Left to pay on issued bills, with tax, in payableCurrency. */
  payableAmount?: number
  payableCurrency?: string
  balance?: number
  accountCredit?: number
  promotionalCredits?: number
}

export type Bill = {
  id: string
  status?: string
  invoiceNumber?: string
  netAmount?: number
  grossAmount?: number
  unpaidGrossAmount?: number
  invoiceCurrency?: string
  createdAt?: string
  /** When the bill was issued; absent while it is open. */
  sentAt?: string
  /** When an issued bill is due; absent while it is open, and when nothing was left to pay as it was issued. */
  dueAt?: string
  items?: Array<Record<string, any>>
  [k: string]: unknown
}

export type Transaction = {
  id: string
  status?: string
  amount?: number
  grossAmount?: number
  currency?: string
  createdAt?: string
  externalInvoiceId?: string
  [k: string]: unknown
}

export type CreditCard = {
  id: string
  panMasked?: string
  tokenExpirationDate?: string
  [k: string]: unknown
}

/** Providers that serve only storage products (no compute). */
export const isObjectProvider = (provider?: string) => provider === "ceph-s3" || provider === "rustfs" || provider === "truenas"

export type SandboxTemplate = { egressMbps?: number; name: string; image: string; description?: string; cpu?: number; memoryGiB?: number; gpu?: { model: string; count: number } }

export type SandboxLimits = {
  egressMbps?: number
  maxCpu?: number
  maxMemoryGiB?: number
  maxGpus?: number
  maxTimeoutSeconds?: number
  defaultTimeoutSeconds?: number
  maxConcurrent?: number
  maxConcurrentGpus?: number
}

// A sandbox API key as listed: the key itself is shown once, at create.
export type SandboxApiKey = { id: string; name: string; hint: string; createdAt: string; lastUsedAt?: string }

// The project's container registry (GET /project/{id}/registry). prefix is the project's part of every image name:
// <host>/<prefix>/<repository>. usedBytes is the last count of the stored bytes, taken at measuredAt.
export type Registry = {
  host: string
  prefix: string
  state: "READY" | "UNAVAILABLE"
  usedBytes: number
  measuredAt?: string
  quotaGiB: number
}
// GET /project/{id}/registry/repositories answers pages of repository names without the prefix.
// GET /project/{id}/registry/tags?repository= answers these. createdAt is the date in the image, not that of the push.
// usedBy: the functions that keep the image.
export type RegistryTag = { name: string; digest: string; sizeBytes: number | null; createdAt: string | null; usedBy?: string[] }
// The DELETE of a tag. imageDeleted false: the image stays, or, with cleanupPending, it is still to be deleted because the
// registry failed on the way. Both true: the image is gone, one that was inside it is still to go.
export type RegistryTagDeleted = { imageDeleted: boolean; cleanupPending: boolean }
// A registry token as listed. The secret comes once, as `token` in the answer to the create.
export type RegistryToken = {
  id: string
  name: string
  hint: string
  push: boolean
  refId?: string // the id of the cluster it was made for; two clusters can have one name
  createdAt: string
  expiresAt?: string
  lastUsedAt?: string
}

// Session-authenticated console defaults and limits, selected by the project location.
export type SandboxTemplateCapabilities = {
  importEnabled: boolean
  trustedWorkerAvailable?: boolean
  warmingEnabled: boolean
  runtime: { cpu: number; memoryGiB: number; maxCpu: number; maxMemoryGiB: number }
  build: { cpu: number; memoryGiB: number; diskGiB: number; maxCpu: number; maxMemoryGiB: number; maxDiskGiB: number; maxConcurrent: number }
}
export type SandboxBuildResources = { buildCpu: number; buildMemoryGiB: number; buildDiskGiB: number }
export type SandboxBuildDiagnostics = {
  revision?: number
  stages?: Array<{ phase: string; state: string; reason?: string; message?: string; exitCode?: number; signal?: number; cpu?: string; memory?: string; disk?: string }>
  podReason?: string
  podMessage?: string
  warnings?: string[]
  logsUnavailable?: boolean
  truncated?: boolean
  archivedAt?: string
  cleanedAt?: string
  lastCaptureAt?: string
  terminalCaptureAt?: string
  lossReason?: string
  terminalTail?: string[]
}
export type SandboxBuildLogs = {
  status: string
  reason?: string
  step?: string
  logs: string[]
  diagnostics?: SandboxBuildDiagnostics
  buildResources?: SandboxBuildResources
  nextLogsOffset?: number
}
export type SandboxTemplateCoverage = {
  enabled: boolean
  image: string
  pool: string
  pulled: number
  total: number
  ready: boolean
  expiresAt?: string
}
export type SandboxTemplateActionResult = { templateID: string; buildID: string; status: string; aliases?: string[]; reused?: boolean }

// Safe console build metadata only; no upload/fetch credentials or internal worker IDs.
export type SandboxTemplateBuild = {
  buildID: string
  mode?: "build" | "import" | "snapshot"
  source?: string
  image?: string
  digest?: string
  step?: string
  buildResources?: SandboxBuildResources
  diagnostics?: SandboxBuildDiagnostics
  status: string
  reason?: string
  tags: string[]
  from?: string
  startCmd?: string
  readyCmd?: string
  createdAt?: string
  finishedAt?: string
}

// A project's custom sandbox template (the E2B API's records), as the console lists them.
export type ProjectSandboxTemplate = {
  id: string
  name: string
  kind?: "template" | "snapshot"
  mode?: "build" | "import" | "snapshot"
  aliases?: string[]
  cpu: number
  memoryGiB: number
  gpu?: { model: string; count: number }
  sizeBytes?: number
  sourceSandbox?: string
  status: string
  ready: boolean
  builds: SandboxTemplateBuild[]
  createdAt?: string
  updatedAt?: string
}

// A sandbox's outbound rules as the row shows them (data.network; absent = none set, the open internet). The same
// block a create and SET_NETWORK take. allowInternet false: only allowOut is reachable.
export type SandboxNetwork = { allowInternet: boolean; allowOut: string[]; denyOut: string[] }
export type SandboxExecResult = { stdout: string; stderr: string; exitCode: number; truncated?: boolean }

// Functions (/project/{id}/functions): a container image behind a stable internal HTTPS URL that
// stops when idle and starts again on the next request. FunctionLimits is the `functions` block
// of the location's service.
export type FunctionLimits = {
  /** The parent domain of every function's host. "" = not stated. */
  domain: string
  /** The platform's floor for every function (0 = may stop when idle) and the highest floor a function may ask for (0 or 1). */
  minInstances: number
  maxMinInstances: number
  idleSeconds: number
  minIdleSeconds: number
  maxIdleSeconds: number
  maxCpuMillis: number
  maxMemoryMi: number
  /** Functions per project. */
  maxFunctions: number
  /** The highest maxInstances a function may set. */
  maxInstances: number
  defaultConcurrency: number
  maxConcurrency: number
}
export type FunctionStatus = "DEPLOYING" | "READY" | "IDLE" | "SUSPENDED" | "FAILED"
export type CloudFunction = {
  id: string
  name: string
  image: string
  port: number
  cpuMillis: number
  memoryMi: number
  /** Values are blank for callers who may not manage the project's resources. */
  env?: Record<string, string>
  /** Secrets are write-only: the API returns their names, and when each was last set, never a value. */
  secretNames?: string[]
  secretsSetAt?: Record<string, string>
  /** Credentials of the private registry the image is pulled from. The password is write-only: never returned. */
  registryAuth?: { server: string; username: string; setAt?: string }
  /** The tag the function follows: it is deployed again when the tag names another image. A rollback pauses it. */
  imageFollow?: { tag: string; paused: boolean }
  minInstances: number
  idleSeconds: number
  /** The most instances the function is scaled to on load. */
  maxInstances: number
  /** Requests in flight one instance is meant to take: the scaling target, not a limit. */
  concurrency: number
  host: string
  url: string
  status: FunctionStatus
  /** What an unfinished rollout is waiting for (single-function reads only). */
  reason?: string
  /** Ready instances, live. */
  instances: number
  suspended: boolean
  /** Why the newest deployment failed: one of a fixed set of reasons, never the registry's own text. */
  lastError?: string
  currentDeployment?: { id: string; seq: number; image: string; deployedAt?: string }
  lastActiveAt?: string
  createdAt?: string
  updatedAt?: string
}
export type FunctionDeployment = {
  id: string
  functionId: string
  seq: number
  image: string
  /** The digest its first ready instance ran: what a rollback to it deploys. */
  imageDigest?: string
  port: number
  cpuMillis: number
  memoryMi: number
  env?: Record<string, string>
  secretNames?: string[]
  /** The registry credentials it pulled with, never the password. */
  registryAuth?: { server: string; username: string; version?: string }
  /** seq of the deployment this one re-applies. */
  rollbackOf?: number
  state: "DEPLOYING" | "ACTIVE" | "SUPERSEDED" | "FAILED"
  message?: string
  createdAt?: string
  finishedAt?: string
}
