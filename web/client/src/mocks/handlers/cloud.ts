// Cloud resource endpoints: generic list/create/delete + the action verbs.
import { ApiError } from "@/lib/api"
import { on } from "../router"
import { db } from "../db"
import {
  bucketSettings, flavorCategories, flavors, imageGrouping, publicImages,
  quotaUsage, s3Credentials, volumeTypes,
} from "../fixtures/cloud"
import { locations, publicNetworks } from "../fixtures/platform"

const ok = (result: unknown = null) => ({ data: { result } })

const dbPorts: Record<string, number> = { postgresql: 5432, mysql: 3306, mariadb: 3306, valkey: 6379, ferretdb: 27017, opensearch: 9200, kafka: 9094 }

// --- Listing ----------------------------------------------------------------

// Override only the mock location response for dashboard compatibility scenarios.
on("GET /project/:pid/resource-types", () => ({
  data: (globalThis as { __mockLocations?: typeof locations }).__mockLocations ?? locations,
}))
// prj-staging is a site that serves less (handlers/platform.ts): its operator gave the project no public network.
on("GET /project/:pid/public-networks", ({ params }) => ({ data: params.pid === "prj-staging" ? [] : publicNetworks }))
on("GET /project/:pid/quota-usage", ({ params, opts }) => {
  const projectQuota = params.pid === "prj-staging"
    ? {
        ...quotaUsage,
        gpu: {
          limits: { "nvidia-a10": 1, "*": 3 },
          usage: { "nvidia-a10": 1, "nvidia-l40s": 2 },
          usageAvailable: true,
        },
      }
    : quotaUsage
  return { data: { ...projectQuota, region: opts.cloud?.region ?? projectQuota.region } }
})
on("GET /project/:pid/gpu-capacity", ({ opts }) => ({
  data: {
    visible: true,
    region: opts.cloud?.region ?? "RegionOne",
    // A superset of the models the project uses/limits, so the merged Quota tiles show the full
    // region catalog: nvidia-a10 has a project limit (quota tile + region-free note); the rest
    // have no limit (region availability tiles), incl. a sold-out model.
    capacity: [
      { model: "nvidia-a10", available: 3, total: 4 },
      { model: "nvidia-a100-80gb", available: 7, total: 16, maxPerServer: 4, maxOnOneSocket: 3 },
      { model: "nvidia-l40s", available: 0, total: 24 },
    ],
    warnings: [],
  },
}))

on("POST /project/:pid/resource", ({ query }) => {
  const type = query.get("type")
  let items = db.cloud.filter((r) => r.type === type)
  const deviceId = query.get("deviceId")
  if (deviceId) items = items.filter((r) => r.data?.port?.device_id === deviceId)
  const associatedTo = query.get("dataAssociatedTo")
  if (associatedTo) items = items.filter((r) => r.data?.image?.instance_uuid === associatedTo)
  return { data: items }
})

// --- Price preview -------------------------------------------------------------
// The API rates a billing resource against the project's price plans and answers by the month
// (internal/platform/project/clientpricing.go). This rate card exists in mock mode only.
type BillingResource = { resourceId?: string; resourceType?: string; values?: Record<string, any> }
function mockPrice(r: BillingResource) {
  const v = r.values ?? {}
  // __mockPriceErrors: a spec's stand-in for a rule that cannot rate a resource (by its resourceId).
  const error = (globalThis as { __mockPriceErrors?: Record<string, string> }).__mockPriceErrors?.[r.resourceId ?? ""]
  if (error) return { resourceId: r.resourceId, billingCycles: [], error }
  // __mockPrices: an e2e spec's stand-in for a plan that rates a resource (by its resourceId) at another monthly value.
  const month =
    (globalThis as { __mockPrices?: Record<string, number> }).__mockPrices?.[r.resourceId ?? ""] ??
    (r.resourceType === "instance"
      ? Number(v.vcpus ?? 0) * 6 + (Number(v.ram_mb ?? 0) / 1024) * 2.5 + Number(v.gpu_count ?? 0) * 320
      : r.resourceType === "volume"
        ? Number(v.size ?? 0) * (v.type === "high-iops" ? 0.16 : 0.08)
        : 0)
  return { resourceId: r.resourceId, currency: "USD", billingCycles: [{ type: "month", value: month.toFixed(2) }] }
}
on("POST /pricing/:pid/service/:serviceId/types", ({ opts }) => ({
  data: ((opts.body as { billingResources?: BillingResource[] })?.billingResources ?? []).map(mockPrice),
}))

on("GET /project/:pid/cloud/:resourceId", ({ params }) => {
  const r = db.cloud.find((x) => x.id === params.resourceId)
  // __mockServerGpu: a spec's stand-in for data.server.gpu.
  const cards = (globalThis as { __mockServerGpu?: unknown }).__mockServerGpu
  if (cards && r?.type === "SERVER") return { data: { ...r, data: { ...r.data, server: { ...r.data?.server, gpu: cards } } } }
  // A server read carries its monthly price, as the API attaches it.
  const flavor = r?.type === "SERVER" ? r.data?.server?.flavor : undefined
  if (!r || !flavor) return { data: r }
  const gpu = /:(\d+)/.exec(String(flavor.extra_specs?.["pci_passthrough:alias"] ?? ""))
  return {
    data: {
      ...r,
      pricePlan: mockPrice({
        resourceId: r.externalId,
        resourceType: "instance",
        values: { vcpus: flavor.vcpus, ram_mb: flavor.ram, gpu_count: gpu ? Number(gpu[1]) : 0 },
      }),
    },
  }
})

// --- Security groups: the limits and refusals of a Proxmox provider ---------------
// The project's own groups and the rules in them count; the platform's (default, k8s-*) do not. A spec lowers the
// numbers with __mockSgLimits and makes a group's member sit on a network with DHCP with __mockDhcpMember.
const sgHooks = () => globalThis as { __mockSgLimits?: { groups?: number; rules?: number }; __mockDhcpMember?: string; __lastRuleData?: unknown }
const platformGroup = (name: string) => name === "default" || name.startsWith("k8s-")
const ownGroups = () => db.cloud.filter((x) => x.type === "SECURITY_GROUP" && !platformGroup(String(x.data?.securityGroup?.name ?? x.name)))
function sgQuota(key: "securityGroups" | "securityGroupRules", used: number, limit: number) {
  if (used + 1 > limit) throw new ApiError(409, 409, `Quota exceeded for ${key}: ${used} in use, 1 requested, limit ${limit}`)
}
const sgOf = (ref: unknown) => db.cloud.find((x) => x.type === "SECURITY_GROUP" && (x.id === ref || (x.data?.securityGroup?.id ?? x.externalId) === ref))
// The six ICMP types ADD_RULE takes, by the name Proxmox stores (docs/api.md "ICMP types").
const icmpNames: Record<string, string> = {
  "0": "echo-reply", "3": "destination-unreachable", "3/4": "fragmentation-needed", "8": "echo-request", "11": "time-exceeded", "13": "timestamp-request",
}

// --- Create / delete --------------------------------------------------------

// The backend's read of a sandbox's outbound rules; like it, a block that is not an object or has an unknown field
// is refused.
function sandboxNetworkView(n: unknown) {
  const known = ["allowInternet", "allowOut", "denyOut", "dnsServers"]
  if (!n || typeof n !== "object" || Array.isArray(n) || Object.keys(n).some((k) => !known.includes(k))) {
    throw new ApiError(400, 400, "network: unknown field (fields: allowInternet, allowOut, denyOut, dnsServers)")
  }
  const v = n as { allowInternet?: boolean; allowOut?: string[]; denyOut?: string[] }
  return { allowInternet: v.allowInternet !== false, allowOut: v.allowOut ?? [], denyOut: v.denyOut ?? [] }
}

// Idempotency-Key as the API keeps it (docs/api.md): the same key and body answer the resource the first create
// made, the key with another body 422. For e2e specs, __mockCreates lists what each create carried, and
// __mockCreateAnswers holds statuses the next creates answer instead of running (a proxy's 504, a 409 while the
// key's first request still runs).
const createdByKey = new Map<string, { body: string; resource: unknown }>()

on("POST /project/:pid/cloud", ({ params, opts }) => {
  const body = opts.body as { type: string; data?: Record<string, any> }
  const idempotencyKey = opts.headers?.["Idempotency-Key"]
  const hooks = globalThis as { __mockCreates?: { key?: string; name?: string }[]; __mockCreateAnswers?: number[] }
  ;(hooks.__mockCreates ??= []).push({ key: idempotencyKey, name: body.data?.name })
  const answer = hooks.__mockCreateAnswers?.shift()
  if (answer === 409) {
    throw new ApiError(409, 409, "A request with this Idempotency-Key is still in progress", undefined, new Headers({ "Retry-After": "10" }))
  }
  if (answer) throw new ApiError(answer, answer, "Gateway Timeout")
  const keyed = idempotencyKey ? `${params.pid} ${idempotencyKey}` : ""
  const seen = createdByKey.get(keyed)
  if (seen) {
    if (seen.body !== JSON.stringify(body)) throw new ApiError(422, 422, "This Idempotency-Key was used with a different request")
    return { data: seen.resource }
  }
  if (body.type === "SECURITY_GROUP") sgQuota("securityGroups", ownGroups().length, sgHooks().__mockSgLimits?.groups ?? 10)
  const id = db.nextId("res-new")
  const name = body.data?.name ?? body.data?.bucketName ?? id
  const kindKey: Record<string, string> = {
    SERVER: "server", SERVER_GROUP: "serverGroup", KEYPAIR: "keypair", IMAGE: "image",
    VOLUME: "volume", VOLUME_SNAPSHOT: "volumeSnapshot", NETWORK: "network", SUBNET: "subnet",
    PORT: "port", ROUTER: "router", SECURITY_GROUP: "securityGroup",
  }
  const key = kindKey[body.type]
  const resource = {
    id,
    type: body.type,
    name,
    status: "BUILD",
    externalId: `ext-${id}`,
    projectId: params.pid,
    createdAt: new Date().toISOString(),
    data: {
      ...(body.data ?? {}),
      ...(key ? { [key]: { id: `vm-${id}`, status: "BUILD", ...(body.data ?? {}) } } : {}),
    },
  }
  // Database clusters cache the snake_case sync shape under data.database (the request body is
  // camelCase); the endpoint stays "" so the list demos the "Endpoint pending" polling state.
  if (body.type === "DATABASE_CLUSTER") {
    const d = body.data ?? {}
    resource.data = {
      database: {
        id: `pc-d-${id}`, name, engine: d.engine, version: d.version, replicas: d.replicas ?? 1,
        cpu: d.cpu, memory_gib: d.memoryGiB, storage_gib: d.storageGiB,
        allowed_cidrs: d.allowedCidrs ?? [],
        status: "PROGRESSING", sync_status: "Progressing", chart_version: "0.1.0",
        created_at: new Date().toISOString(), endpoint: "", port: dbPorts[d.engine] ?? 5432,
      },
    }
  }
  // A sandbox row as the backend caches it: RUNNING at once here, and the outbound rules in their read form
  // (only when the create named some).
  if (body.type === "SANDBOX") {
    const d = body.data ?? {}
    resource.data = {
      ...d, status: "RUNNING", ready: true, egressBandwidth: "100M", startedAt: new Date().toISOString(),
      shutdownTime: new Date(Date.now() + (d.timeoutSeconds ?? 3600) * 1000).toISOString(),
      ...(d.network ? { network: sandboxNetworkView(d.network) } : {}),
    }
  }
  db.cloud.push(resource)
  if (keyed) createdByKey.set(keyed, { body: JSON.stringify(body), resource })
  return { data: resource }
})

on("DELETE /project/:pid/cloud/:resourceId", ({ params }) => {
  db.cloud = db.cloud.filter((r) => r.id !== params.resourceId)
  return { data: {} }
})

// --- Collection-level actions ------------------------------------------------

on("POST /project/:pid/cloud/action", ({ params, opts }) => {
  const action = (opts.body as { action?: string })?.action
  switch (action) {
    // What the site lacks for a load balancer: nothing on prj-aurora, a public network and the image on prj-staging.
    case "LIST_LOAD_BALANCER_WARNINGS":
      return ok(params.pid === "prj-staging"
        ? [
            "No public network is available to this project, and a load balancer takes its public address from one. Ask your operator to add a public network to the provider and to allow it for this project.",
            "The image a load balancer runs on, debian-13, is not in this site's image catalog. Ask your operator to add it, or to name another Debian family image in the provider setting lbImage.",
          ]
        : [])
    case "LIST_FLAVORS": return ok(flavors)
    case "PUBLIC_IMAGES": return ok(publicImages)
    case "LIST_VOLUME_TYPES": return ok(volumeTypes)
    case "LIST_TYPES": return ok(volumeTypes)
    // The file server sits where this project's networks cannot reach it.
    case "LIST_SHARE_WARNINGS":
      return ok(["Servers on this project's private networks cannot reach the file server 192.0.2.100: it is on a network this site keeps tenant networks out of. A share made here can be mounted only from a server with a public IP that has a route to it. Ask your operator."])
    default:
      console.warn(`[mock] unknown collection action ${action}`)
      return ok([])
  }
})

// --- Per-resource actions ----------------------------------------------------

// Server detail fixtures: instance action log (LIST_EVENTS) + serial console output.
const serverEvents = [
  { date: "2026-07-10T08:12:00Z", action: "reboot", message: "", requestId: "req-6f2a1c", userId: "usr-dev-001" },
  { date: "2026-06-28T14:03:00Z", action: "stop", message: "", requestId: "req-b81d90", userId: "usr-dev-001" },
  { date: "2026-06-12T16:30:00Z", action: "create", message: "", requestId: "req-3c47ae", userId: "usr-dev-001" },
]

const consoleOutput = [
  "[    0.000000] Linux version 6.8.0-45-generic (buildd@lcy02) (gcc 13.2.0)",
  "[    0.004521] Command line: BOOT_IMAGE=/boot/vmlinuz root=LABEL=cloudimg-rootfs ro console=ttyS0",
  "[    1.284712] systemd[1]: Detected virtualization kvm.",
  "[    2.031870] cloud-init[812]: Cloud-init v. 24.1 running 'init' at Thu, 12 Jun 2026 16:30:41 +0000.",
  "[    2.845003] cloud-init[812]: ci-info: | eth0  | True | 10.0.0.11 | 255.255.255.0 | global |",
  "[    4.190338] cloud-init[1043]: Cloud-init v. 24.1 finished. Datasource DataSourceNoCloud. Up 4.18 seconds",
  "",
  "Ubuntu 24.04 LTS web-01 ttyS0",
  "",
  "web-01 login:",
].join("\n")

on("POST /project/:pid/cloud/:resourceId/action", ({ params, opts }) => {
  const { action, data } = (opts.body ?? {}) as { action?: string; data?: Record<string, any> }
  const r = db.cloud.find((x) => x.id === params.resourceId)

  const setServerStatus = (status: string) => {
    if (!r) return
    r.status = status
    if (r.data?.server) r.data.server.status = status
  }

  // A new row object, not a change in place: the list hands these objects to the page's query cache, which would
  // read a row changed in place as "nothing changed".
  if (r?.type === "SANDBOX" && action === "SET_NETWORK") {
    const next = { ...r, data: { ...r.data, network: sandboxNetworkView(data?.network) } }
    db.cloud = db.cloud.map((x) => (x === r ? next : x))
    return ok(next)
  }

  // Managed databases first — their verbs (RESIZE) collide with the server ones, and the page
  // reads data.database, not the row status.
  if (r?.type === "DATABASE_CLUSTER") {
    const d = ((r.data ??= {}).database ??= {}) as Record<string, any>
    switch (action) {
      case "GET_CONNECTION_INFO": {
        // Override the connection response independently of the database list.
        const connection = (globalThis as { __mockDatabaseConnection?: unknown }).__mockDatabaseConnection
        if (connection) return ok(connection)
        const host = d.endpoint || "10.0.0.50"
        const port = d.port ?? 5432
        return ok({
          host, port, dbname: "app", username: "app", password: "mock-db-password-1",
          uri: `${d.engine ?? "postgresql"}://app:mock-db-password-1@${host}:${port}/app`,
          engine: d.engine,
        })
      }
      case "RESET_PASSWORD": return ok({ password: "mock-new-password-2" })
      case "RESIZE": d.cpu = data?.cpu; d.memory_gib = data?.memoryGiB; return ok()
      case "UPGRADE": d.version = data?.version; d.status = "PROGRESSING"; return ok("UPGRADING")
      case "RESIZE_STORAGE":
        d.storage_gib = data?.storageGiB
        if (d.disk_full) { delete d.disk_full; delete d.status_message }
        return ok()
      case "SCALE_REPLICAS": d.replicas = data?.replicas; return ok()
      case "REBUILD_INSTANCE":
        d.stuck_instances = (d.stuck_instances ?? []).filter((i: { name: string }) => i.name !== data?.instance)
        return ok("REBUILDING")
      case "SET_ALLOWED_CIDRS": d.allowed_cidrs = data?.allowedCidrs ?? []; return ok()
      case "SET_SSO": d.status = "UPDATING"; return ok("UPDATING")
      case "SET_AUTOSCALE":
        d.autoscale_enabled = data?.enabled ? 1 : 0
        d.autoscale_max_cpu = data?.maxCpu ?? 0
        d.autoscale_max_memory_gib = data?.maxMemoryGiB ?? 0
        d.autoscale_max_storage_gib = data?.maxStorageGiB ?? 0
        d.status = "UPDATING"
        return ok("UPDATING")
      case "RESTART": return ok()
    }
  }

  if (r?.type === "KUBERNETES_CLUSTER" && action === "SET_HA") {
    const next = { ...r, data: { ...r.data, cluster: { ...r.data?.cluster, cp_replicas: 3, cp_replicas_live: 1 } } }
    db.cloud = db.cloud.map((x) => (x === r ? next : x))
    return ok("UPDATING")
  }

  // Managed Kubernetes: a full replace of the node groups, with the API's refusals of an autoscaled one. A new row object,
  // as for SET_NETWORK above. Going to autoscale keeps the live nodes, raised to the minimum; a fixed count is applied.
  if (r?.type === "KUBERNETES_CLUSTER" && action === "SET_NODE_GROUPS") {
    const c = r.data?.cluster ?? {}
    const asked = (data?.nodeGroups ?? []) as Record<string, any>[]
    for (const g of asked.filter((g) => g.autoscale)) {
      if (!(g.min >= 1)) throw new ApiError(400, 400, `node group "${g.name}": min must be 1 or more`)
      if (!(g.max >= g.min)) throw new ApiError(400, 400, `node group "${g.name}": max must be min or more`)
      if (/^0\.[01]\./.test(c.chart_version ?? "")) throw new ApiError(409, 409, "Autoscaling needs a newer platform version of this cluster. Apply the platform update on the cluster page, then turn it on.")
    }
    if (asked.reduce((n, g) => n + (g.autoscale ? g.max : g.count), 0) > 15) {
      throw new ApiError(400, 400, "A cluster holds at most 15 workers, with each autoscaled group counted at its maximum")
    }
    const groups = asked.map((g) => {
      const old = (c.node_groups ?? []).find((o: Record<string, any>) => o.name === g.name) ?? {}
      const replicas = g.autoscale ? Math.max(old.replicas ?? 0, g.min) : g.count
      const { autoscale: _a, min: _n, max: _x, ...kept } = old
      return {
        ...kept, name: g.name, flavor_id: g.flavorId, root_volume_gib: g.rootVolumeGiB, labels: g.labels, taints: g.taints,
        count: g.autoscale ? g.min : g.count, replicas, ready_replicas: replicas, phase: "Running",
        ...(g.autoscale ? { autoscale: true, min: g.min, max: g.max } : {}),
      }
    })
    const next = { ...r, data: { ...r.data, cluster: { ...c, node_groups: groups } } }
    db.cloud = db.cloud.map((x) => (x === r ? next : x))
    return ok("UPDATING")
  }

  // Managed Kubernetes: the last Ready node of a group is only replaced when confirmed.
  if (r?.type === "KUBERNETES_CLUSTER" && action === "REPLACE_MACHINE") {
    if (String(data?.machine ?? "").endsWith("-ready") && !data?.confirm) {
      throw new ApiError(409, 409, "This machine is the last Ready node of its node group: its pods have nowhere to run in the group until the new node is Ready. Confirm to replace it anyway.", { reason: "last_ready_node" })
    }
    return ok("REPLACING")
  }

  // The opt-in platform update: the cluster's next read carries no offer for its controller.
  if (r?.type === "KUBERNETES_CLUSTER" && action === "APPLY_PLATFORM_UPDATE") {
    delete r.data?.cluster?.lb_controller_update
    return ok("UPDATING")
  }

  // Block volumes for a cluster without them: a cluster with a NAS share asks before its default class changes.
  if (r?.type === "KUBERNETES_CLUSTER" && action === "ENABLE_BLOCK_VOLUMES") {
    const c = r.data?.cluster ?? {}
    if (c.storage_classes?.length) throw new ApiError(409, 409, `The cluster has block volumes already (StorageClass ${c.storage_classes[0]}).`)
    if (c.rwx && !data?.makeDefault) throw new ApiError(409, 409, "The cluster's default StorageClass is shared-file. With block volumes the default becomes std. Existing volumes stay as they are, but a later claim that names no class lands on std, and one that asks for ReadWriteMany then stays Pending. Send makeDefault: true to go on.")
    c.storage_classes = ["std"]
    return ok({ storageClasses: ["std"], defaultClass: "std" })
  }

  // A cluster's load balancer: the controller's last call and the balancer its Services built (null: no controller).
  if (r?.type === "KUBERNETES_CLUSTER" && action === "GET_LOAD_BALANCER") {
    if (!r.data?.cluster?.load_balancer) return ok(null)
    const lb = db.cloud.find((x) => x.type === "LOAD_BALANCER" && x.data?.loadbalancer?.cluster?.id === r.externalId)
    // __mockLBControllerProtocol: an e2e spec's stand-in for a cluster whose controller is the one of v0.11.0.
    return ok({
      controllerSince: "2026-11-20T08:00:00Z", controllerLastSeen: new Date(Date.now() - 20000).toISOString(),
      controllerProtocol: (globalThis as { __mockLBControllerProtocol?: number }).__mockLBControllerProtocol ?? 2, protocol: 2,
      ...(lb ? { balancerId: lb.id, balancer: lb.data?.loadbalancer, certificates: [{
        id: "cert-shop", secret: "shop/shop-tls", subject: "CN=shop.example.com", dnsNames: ["shop.example.com"],
        notBefore: "2026-09-01T00:00:00Z", notAfter: new Date(Date.now() + 12 * 86_400_000).toISOString(), fingerprint: "9f".repeat(32),
      }] } : {}),
    })
  }

  // A kept address of the cluster's balancer is given back: one that is not kept is not found.
  if (r?.type === "KUBERNETES_CLUSTER" && action === "RELEASE_LOAD_BALANCER_ADDRESS") {
    const cluster = db.cloud.find((x) => x.type === "LOAD_BALANCER" && x.data?.loadbalancer?.cluster?.id === r.externalId)?.data?.loadbalancer?.cluster
    if (!cluster?.kept?.includes(data?.address)) throw new ApiError(404, 404, "Not an address this cluster keeps")
    cluster.kept = cluster.kept.filter((ip: string) => ip !== data?.address)
    return ok("RELEASING")
  }

  switch (action) {
    // Compute lifecycle
    case "START": setServerStatus("ACTIVE"); return ok()
    case "STOP": setServerStatus("SHUTOFF"); return ok()
    case "SOFTREBOOT": case "HARDREBOOT": setServerStatus("ACTIVE"); return ok()
    case "RESCUE": setServerStatus("RESCUE"); return ok("mock-rescue-password")
    case "UNRESCUE": setServerStatus("ACTIVE"); return ok()
    case "RESIZE": setServerStatus("VERIFY_RESIZE"); return ok()
    case "CONFIRMRESIZE": case "REVERTRESIZE": setServerStatus("ACTIVE"); return ok()
    case "REBUILD": setServerStatus("ACTIVE"); return ok()
    case "SET_PASSWORD": case "RENAME": return ok()
    case "REMOTECONTROL": return ok({ url: "about:blank" })
    case "SERIAL_CONSOLE": return ok({ url: "ws://localhost:5273/mock-serial" })
    // A cloud image: the display is the serial port. A spec restarts the server by setting __mockServerUptime.
    case "GET_CONSOLE_STATE":
      return ok({ status: "running", serialDisplay: true, uptime: (globalThis as { __mockServerUptime?: number }).__mockServerUptime ?? 86_400 })
    case "LIST_BACKUPS": return ok(globalThis.__mockIneligibleBackupStore
      ? [{ id: "local:backup/vzdump-qemu-101-mock.vma.zst", createdAt: 1781256600, sizeBytes: 1024 ** 3 }]
      : [])
    case "CREATE_BACKUP": return ok({ id: "nas-backup:backup/vzdump-qemu-101-mock.vma.zst" })
    case "ATTACH": case "DETACH": return ok()
    case "ATTACH_PORT": case "DETACH_PORT": return ok()
    case "LIST_SECURITY_GROUPS": return ok(db.cloud.filter((x) => x.type === "SECURITY_GROUP"))
    case "ADD_SECURITY_GROUP": case "REMOVE_SECURITY_GROUP": return ok()
    case "LIST_EVENTS": return ok(serverEvents)
    case "SHOW_CONSOLE_OUTPUT": return ok(consoleOutput)

    // Volumes
    case "RETYPE": case "EXTEND": return ok()

    // Buckets
    case "LIST_OBJECTS": {
      const folder = data?.folderName
      return ok(folder ? db.bucketObjects.filter((o) => !o.directory && o.name.startsWith(folder)) : db.bucketObjects)
    }
    case "IS_BUCKET_PUBLIC": return ok(false)
    case "MAKE_BUCKET_PUBLIC": case "MAKE_BUCKET_PRIVATE": return ok()
    case "CREATE_FOLDER":
      db.bucketObjects.push({ name: `${data?.folderName ?? "folder"}/`, displayName: data?.folderName ?? "folder", directory: true })
      return ok()
    case "DELETE_OBJECT":
      db.bucketObjects = db.bucketObjects.filter((o) => o.name !== data?.objectName)
      return ok()
    case "DOWNLOAD": return ok({ url: "about:blank" })
    case "GET_SETTINGS": return ok(bucketSettings)
    case "ENABLE_WEBSITE": return ok({ enabled: true, indexDocument: "index.html" })
    case "DISABLE_WEBSITE": return ok({ enabled: false })

    // Load balancers: the members as the appliance holding the address sees them, and a replace that starts.
    case "GET_HEALTH":
      return { data: {
        // A pool checked over HTTP on a cluster's health port (policy Local) has one worker with a pod; a cluster's UDP
        // pool with its own check has its last worker down.
        result: (r?.data?.loadbalancer?.pools ?? []).flatMap((p: any) => (p.members ?? []).map((m: any, i: number) => ({
          pool: p.name, serverId: m.serverId, address: m.address, port: m.port,
          status: p.healthCheck?.type === "none" ? "no check" : m.node && (p.healthCheck?.type === "http" ? i > 0 : p.protocol === "udp" && i === 2) ? "DOWN" : "UP",
        }))),
        appliances: r?.data?.loadbalancer?.appliances ?? [],
      } }
    case "REPLACE_APPLIANCES":
      if (r?.data?.loadbalancer) r.data.loadbalancer.replacing = new Date().toISOString()
      return { data: r }
    // The row then holds what was asked, as the API stores it.
    case "UPDATE_CONFIG":
      ;(globalThis as { __lbConfig?: unknown }).__lbConfig = data // what the page sent, for the e2e spec
      if (r?.data?.loadbalancer) Object.assign(r.data.loadbalancer, { listeners: data?.listeners ?? [], pools: data?.pools ?? [] })
      return { data: r }

    // Networks / routers / ports / security groups
    case "GET_SERVERS": return ok(db.cloud.filter((x) => x.type === "SERVER"))
    case "UPDATE": return ok()
    case "ADD_INTERFACE": case "DELETE_INTERFACE":
    case "ADD_EXTERNAL_GATEWAY": case "DELETE_EXTERNAL_GATEWAY": return ok()
    case "LIST_RULES": return ok(r?.data?.securityGroup?.security_group_rules ?? [])
    // Rules as Proxmox keeps them: a new rule lands first. UPDATE_RULE is the API's add-then-delete and replaces the
    // whole rule: what the page leaves out of it is gone.
    case "ADD_RULE": case "UPDATE_RULE": case "DELETE_RULE": {
      const sg = r?.data?.securityGroup
      if (!sg) return ok()
      if (action !== "DELETE_RULE") sgHooks().__lastRuleData = data
      const rules = ((sg.security_group_rules ?? []) as Array<Record<string, unknown>>).filter((x) => action === "ADD_RULE" || x.id !== data?.ruleId)
      if (action !== "DELETE_RULE") {
        const remote = data?.remoteGroupId ? sgOf(data.remoteGroupId) : undefined
        if (data?.remoteGroupId && !remote) throw new ApiError(404, 404, "Security group not found")
        const member = sgHooks().__mockDhcpMember
        if (remote && member) {
          throw new ApiError(409, 409, `Server ${member} uses security group ${remote.data?.securityGroup?.name} and is on a network with DHCP. A rule can allow the members of a group only while all of them are on networks whose addresses the platform assigns (networks without DHCP)`)
        }
        if (action === "ADD_RULE" && !platformGroup(String(sg.name ?? ""))) {
          const used = ownGroups().reduce((n, g) => n + (g.data?.securityGroup?.security_group_rules?.length ?? 0), 0)
          sgQuota("securityGroupRules", used, sgHooks().__mockSgLimits?.rules ?? 100)
        }
        const icmpKey = data?.icmpType === undefined ? "" : [data.icmpType, data.icmpCode].filter((v) => v !== undefined).join("/")
        rules.unshift({
          id: db.nextId("sgr"), direction: data?.direction ?? "ingress", protocol: data?.protocol ?? "",
          port_range: [data?.portRangeMin, data?.portRangeMax].filter(Boolean).join(":"),
          remote_ip_prefix: data?.remoteIpPrefix ?? "", description: data?.description ?? "",
          ...(remote ? { remote_group_id: remote.data?.securityGroup?.id ?? remote.externalId } : {}),
          ...(icmpKey ? { icmp_type: data?.icmpType, ...(data?.icmpCode !== undefined ? { icmp_code: data.icmpCode } : {}), icmp_type_name: icmpNames[icmpKey] } : {}),
        })
      }
      sg.security_group_rules = rules
      // An outbound rule's answer says on how many of the group's servers it is enforced (sgEgressNote).
      return ok(data?.direction === "egress" && action !== "DELETE_RULE"
        ? { warning: "Enforced on 1 of 2 servers that use this group. An outbound rule restricts a server's traffic only when the server's outbound policy is deny (SET_EGRESS_POLICY); DNS stays open on such a server and answers every name" }
        : {})
    }

    // A server's outbound filter: refused while the site's firewall is not enforcing; the answer is the row.
    case "SET_EGRESS_POLICY": {
      const policy = data?.egressPolicy
      if (policy !== "allow" && policy !== "deny") throw new ApiError(400, 400, "egressPolicy must be allow or deny")
      if (policy === "deny" && (globalThis as { __mockFirewallNotEnforcing?: boolean }).__mockFirewallNotEnforcing) {
        throw new ApiError(409, 409, "The firewall of this site is not enforcing, so an outbound filter would not hold. Nothing was changed: ask the operator")
      }
      const srv = r?.data?.server
      if (srv) {
        srv.egressPolicy = policy
        if (policy === "deny") srv.egressEnforced = true
        else delete srv.egressEnforced
      }
      return { data: { result: r } }
    }

    default:
      console.warn(`[mock] unknown resource action ${action}`)
      return ok(null)
  }
})

// --- Misc cloud endpoints -----------------------------------------------------

on("POST /project/:pid/cloud/:resourceId/upload-bucket-file", ({ query }) => {
  const name = query.get("objectName") ?? "upload.bin"
  db.bucketObjects.push({ name, displayName: name.split("/").pop() ?? name, sizeInBytes: 1024, mimeType: "application/octet-stream", directory: false, lastModified: new Date().toISOString() })
  return { data: {} }
})

// --- S3 credentials / keys -----------------------------------------------------

on("GET /project/:pid/s3-credentials", () => ({ data: s3Credentials }))
on("POST /project/:pid/s3-credentials/rotate", () => ({ data: {} }))
on("GET /project/:pid/s3-keys", () => ({ data: db.s3Keys }))
on("POST /project/:pid/s3-keys", ({ opts }) => {
  const key = {
    id: db.nextId("s3k"),
    name: (opts.body as { name?: string })?.name ?? "new-key",
    rgwUid: "prj-aurora$new",
    accessKey: `MOCK${Math.floor(Math.random() * 1e10).toString(36).toUpperCase()}`,
    secretKey: "mockSecretKeyGenerated0000000000000000",
    createdAt: new Date().toISOString(),
  }
  db.s3Keys.push(key)
  return { data: key }
})
on("POST /project/:pid/s3-keys/:id/rotate", () => ({ data: {} }))
on("DELETE /project/:pid/s3-keys/:id", ({ params }) => {
  db.s3Keys = db.s3Keys.filter((k) => k.id !== params.id)
  return { data: {} }
})

// --- Catalog ---------------------------------------------------------------------

on("GET /flavor-categories", () => ({ data: flavorCategories }))
on("GET /groups/images", () => ({ data: imageGrouping }))

// --- TLS certificates of a project's load balancers --------------------------
// What each certificate says, and never its key. prj-aurora holds one with months left and one that expires in days.
type MockCert = {
  id: string; name: string; createdAt: string; subject: string; issuer: string; dnsNames: string[]
  notBefore: string; notAfter: string; fingerprint: string; keyType: string; chainLength: number
}
const inDays = (n: number) => new Date(Date.now() + n * 86_400_000).toISOString()
const certificates: Record<string, MockCert[]> = {
  "prj-aurora": [
    { id: "c0ffee00000000000000000000000001", name: "shop-2027", createdAt: inDays(-20), subject: "CN=shop.example.org", issuer: "CN=Example Issuing CA",
      dnsNames: ["shop.example.org", "www.shop.example.org"], notBefore: inDays(-20), notAfter: inDays(240), fingerprint: "9f".repeat(32), keyType: "ECDSA P-256", chainLength: 2 },
    { id: "c0ffee00000000000000000000000002", name: "api-2026", createdAt: inDays(-78), subject: "CN=api.example.org", issuer: "CN=Example Issuing CA",
      dnsNames: ["api.example.org"], notBefore: inDays(-78), notAfter: inDays(12.5), fingerprint: "3c".repeat(32), keyType: "RSA 2048", chainLength: 2 },
  ],
}
const certUsedBy = (pid: string, id: string): string[] => db.cloud
  .filter((x) => x.type === "LOAD_BALANCER" && pid === "prj-aurora" && (x.data?.loadbalancer?.listeners ?? []).some((l: any) => (l.certificates ?? []).includes(id)))
  .map((x) => x.data?.loadbalancer?.name as string)
// Where a certificate is in service: a replaced one is being loaded for the first two reads after it.
const certLoading: Record<string, number> = {}
const certGeneration: Record<string, number> = {}
const certAnswer = (pid: string, c: MockCert) => {
  const usedBy = certUsedBy(pid, c.id)
  const state = (certLoading[c.id] ?? 0) > 0 ? "UPDATING" : "CURRENT"
  if (state === "UPDATING") certLoading[c.id]--
  return { ...c, generation: certGeneration[c.id] ?? 1, usedBy, places: usedBy.map((name) => ({ kind: "load-balancer", ref: name, name, state })) }
}
on("PUT /project/:pid/certificates/:certId", ({ params, opts }) => {
  const body = (opts.body ?? {}) as { certificate?: string; privateKey?: string; acceptLostNames?: boolean; generation?: number }
  const c = (certificates[params.pid] ?? []).find((x) => x.id === params.certId)
  if (!c) throw new ApiError(404, 404, "Certificate not found")
  if (!body.privateKey?.includes("PRIVATE KEY")) throw new ApiError(400, 400, "The private key is not PEM text with one key in it")
  const generation = certGeneration[c.id] ?? 1
  if (c.fingerprint === "5b".repeat(32)) { // the same files again: the load balancers are asked once more
    certLoading[c.id] = 2
    return { data: certAnswer(params.pid, c) }
  }
  // MIIBOTHER is somebody else, who adds a name while the first question about lost names is open.
  if (body.certificate?.includes("MIIBOTHER") && generation === 1 && body.acceptLostNames) {
    c.dnsNames = [...c.dnsNames, "added.example.org"]
    certGeneration[c.id] = 2
  }
  const now = certGeneration[c.id] ?? 1
  const next = [c.dnsNames[0]]
  const lostNames = c.dnsNames.filter((n) => !next.includes(n))
  if (lostNames.length && !(body.acceptLostNames && body.generation === now))
    throw new ApiError(409, 409, `The new certificate is not valid for ${lostNames.join(", ")}, which the one in use is`, { lostNames, generation: now })
  certGeneration[c.id] = now + 1
  Object.assign(c, { dnsNames: next, notBefore: inDays(-1), notAfter: inDays(89), fingerprint: "5b".repeat(32) })
  certLoading[c.id] = 2
  return { data: certAnswer(params.pid, c) }
})
on("GET /project/:pid/certificates", ({ params }) => ({
  data: (certificates[params.pid] ?? []).map((c) => certAnswer(params.pid, c)),
}))
on("POST /project/:pid/certificates", ({ params, opts }) => {
  const body = (opts.body ?? {}) as { name?: string; certificate?: string; privateKey?: string }
  if (!/^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$/.test(body.name ?? "")) throw new ApiError(400, 400, "Certificate names use lowercase letters, digits and dashes, at most 32 characters")
  if (!body.certificate?.includes("BEGIN CERTIFICATE")) throw new ApiError(400, 400, "The certificate is not PEM text: no BEGIN CERTIFICATE line was found")
  if (!body.privateKey?.includes("PRIVATE KEY")) throw new ApiError(400, 400, "The private key is not PEM text with one key in it")
  const list = (certificates[params.pid] ??= [])
  if (list.some((c) => c.name === body.name)) throw new ApiError(409, 409, `This project already has a certificate named ${body.name}`)
  const made: MockCert = {
    id: db.nextId("cert"), name: body.name!, createdAt: inDays(0), subject: "CN=new.example.org", issuer: "CN=Example Issuing CA",
    dnsNames: ["new.example.org"], notBefore: inDays(-1), notAfter: inDays(89), fingerprint: "7a".repeat(32), keyType: "RSA 2048", chainLength: 2,
  }
  list.unshift(made)
  return { data: { ...made, usedBy: [], places: [] } } // the answer of an upload holds what the certificate says, and no key
})
on("DELETE /project/:pid/certificates/:certId", ({ params }) => {
  const used = certUsedBy(params.pid, params.certId)
  if (used.length) throw new ApiError(409, 409, `This certificate is used by a listener of load balancer ${used.join(", ")}. Take it off the listener first`)
  certificates[params.pid] = (certificates[params.pid] ?? []).filter((c) => c.id !== params.certId)
  return { data: {} }
})
