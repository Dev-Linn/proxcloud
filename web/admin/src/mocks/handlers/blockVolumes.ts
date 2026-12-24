// Block volumes of tenant clusters: /admin/service/{id}/block-volumes and the Kubernetes provider's cluster list with
// its enable action. The token is the Proxmox row's config.csiGatewayTokenId, as in the API; `gateway` is the portal's
// listener, which only the install turns on, so a spec sets it (mockBlockVolumes.gateway = false).
import { ApiError } from "@/lib/api"
import { on } from "../router"
import { db } from "../db"

type Doc = Record<string, any>

export const mockBlockVolumes = {
  gateway: true,
  url: "https://10.90.0.2:8444",
  clusters: [
    { id: "pc-c-block", name: "shop", projectId: "prj-0001", chartVersion: "0.1.20", blockVolumes: "gateway", storageClasses: ["std"], rwx: false },
    { id: "pc-c-none", name: "tools", projectId: "prj-0001", chartVersion: "0.1.9", blockVolumes: "", storageClasses: [], rwx: false },
    { id: "pc-c-behind", name: "early", projectId: "prj-0001", chartVersion: "0.1.6", blockVolumes: "", storageClasses: [], rwx: false },
    { id: "pc-c-nfs", name: "media", projectId: "prj-0001", chartVersion: "0.1.20", blockVolumes: "", storageClasses: [], rwx: true },
    { id: "pc-c-older", name: "archive", projectId: "prj-0001", chartVersion: "0.1.4", blockVolumes: "tenant", storageClasses: ["std"], rwx: false },
    { id: "pc-c-shared", name: "lab", projectId: "prj-0001", chartVersion: "0.1.20", blockVolumes: "shared", storageClasses: ["std"], rwx: false },
    { id: "pc-c-closed", name: "vault", projectId: "prj-0001", chartVersion: "0.1.20", blockVolumes: "", storageClasses: [], rwx: false },
  ] as Doc[],
  // The clusters whose API allowlist leaves the portal out: they cannot be read.
  closed: ["pc-c-closed"],
}
const CHART = "0.1.20"

const fail = (status: number, message: string) => new ApiError(status, status, message)
const service = (id: string): Doc => {
  const s = db.services.find((x) => x.id === id)
  if (!s) throw fail(404, "Cloud provider not found.")
  return s
}
// The profiles that hold boot disks, by slug (the mock names no default profile).
const classes = (svc: Doc) => Object.entries((svc.config.storageProfiles ?? {}) as Record<string, Doc>).filter(([, p]) => p.bootDisk !== false).map(([slug]) => slug).sort()

// One Proxmox provider's state, with the operator texts of the API.
export function proxmoxBlockVolumes(svc: Doc): Doc {
  const tokenId = svc.config.csiGatewayTokenId ?? ""
  const at = (code: string, message: string) => ({ id: svc.id, name: svc.name, tokenId, available: !code, code, message })
  if (!mockBlockVolumes.gateway) return at("gateway_off", "The portal's gateway listener is off, so clusters get no block volumes. Turn it on at an address of the portal that the platform's nodes reach: with Docker Compose run ./proxcloud-up.sh install --cluster-gateway <address> on the portal's host; with Helm set api.csiGateway.enabled to true, api.csiGateway.service.loadBalancerIP to a free address of your load balancer and api.csiGateway.allowedCIDRs to the addresses of those nodes (needs cert-manager).")
  if (!tokenId) return at("no_token", `The gateway listener is on at ${mockBlockVolumes.url}. The Proxmox provider ${svc.name} has no gateway token yet: press Turn on block volumes on that provider's page.`)
  const names = classes(svc)
  return at("", `Block volumes are on: one StorageClass per storage profile that holds boot disks (${names.join(", ")}). Default: ${names[0]}.`)
}

function state(svc: Doc): Doc {
  const kind = svc.config?.provider
  if (kind !== "proxmox" && kind !== "kamaji") throw fail(400, "Block volumes belong to Proxmox and Kubernetes providers")
  const only = svc.config.cluster?.proxmoxServiceId
  const providers = (kind === "proxmox" ? [svc] : db.services.filter((s) => s.config?.provider === "proxmox" && s.status !== "DISABLED" && (!only || s.id === only))).map(proxmoxBlockVolumes)
  const { available, code, message } = providers.find((p) => p.available) ?? providers[0]
  return { available, code, message, url: mockBlockVolumes.gateway ? mockBlockVolumes.url : "", providers }
}

let minted = 0
// mintGateway gives the row a token when it has none, or a new one; it answers a replaced token the portal did not make.
export function mintGateway(svc: Doc, rotate = false): string {
  const old = (svc.config.csiGatewayTokenId ?? "") as string
  if (old && !rotate) return ""
  svc.config.csiGatewayTokenId = `csi@pve!gateway-${(++minted).toString(16).padStart(8, "0")}`
  return old && !/^csi@pve!gateway-[0-9a-f]{8}$/.test(old) ? old : ""
}

// The preflight's row (docs/managed-services.md, step 3): never a failure.
export function blockVolumesCheck(installation: Doc): Doc {
  const s = proxmoxBlockVolumes(service(installation.serviceId))
  const row = (status: string, message: string) => ({ id: "block-volumes", status, message })
  const calls = ` The platform's nodes call it from ${installation.spec.network.prefix}. On a routed platform network the calls arrive from the Proxmox node's address.`
  if (s.available) return row("ok", s.message)
  if (s.code === "gateway_off") return row("warn", `${s.message}${calls} The install and databases do not need it. A new cluster also gets a load balancer controller when the Kubernetes provider has a load balancer network and flavor saved.`)
  if (!installation.status.bom) return row("ok", `The gateway listener is on at ${mockBlockVolumes.url}. The install makes its Proxmox token.${calls}`)
  return row("warn", s.message)
}

on("GET /admin/service/:id/block-volumes", ({ params }) => ({ data: state(service(params.id)) }))

on("POST /admin/service/:id/block-volumes", ({ params, opts }) => {
  const svc = service(params.id)
  if (svc.config?.provider !== "proxmox") throw fail(400, "The gateway token is made on a Proxmox provider")
  const before = proxmoxBlockVolumes(svc)
  if (before.code === "gateway_off") throw fail(409, before.message)
  const leftToken = mintGateway(svc, (opts.body as Doc | undefined)?.rotate === true)
  return { data: { ...state(svc), leftToken } }
})

// A copy of the rows: the query cache would read a row changed in place as "nothing changed".
on("GET /admin/service/:id/k8s-clusters", ({ params }) => {
  service(params.id)
  return { data: { providerChartVersion: CHART, clusters: structuredClone(mockBlockVolumes.clusters) } }
})

on("POST /admin/service/:id/k8s-clusters/:clusterId/block-volumes", ({ params, query }) => {
  const c = mockBlockVolumes.clusters.find((x) => x.id === params.clusterId)
  if (!c) throw fail(404, "Cluster not found")
  if (c.blockVolumes === "gateway" || c.blockVolumes === "shared") throw fail(409, `The cluster has block volumes already (StorageClass ${c.storageClasses[0]}).`)
  if (c.blockVolumes === "tenant") throw fail(409, "The cluster runs the older tenant-side controller: move it with POST …/csi-gateway.")
  const s = state(service(params.id))
  if (!s.available) throw fail(409, s.message)
  if (Number(c.chartVersion.split(".")[2]) < 7) throw fail(409, `The cluster runs platform chart ${c.chartVersion}; block volumes need 0.1.7 or later. Apply the platform update to ${CHART} first: it can replace the cluster's nodes one after another.`)
  const skip = query.get("skipClusterCheck") === "true"
  if (mockBlockVolumes.closed.includes(c.id) && !skip) throw fail(409, "The cluster's API did not answer the portal, so its StorageClasses could not be read. Its API allowlist may leave the portal out. Send skipClusterCheck=true to go on without this check; a StorageClass or CSI driver of the same name in the cluster then stops the add-on.")
  const provider = service(s.providers.find((p: Doc) => p.available).id)
  const storageClasses = classes(provider), defaultClass = storageClasses[0], previousDefault = c.rwx ? "shared-file" : ""
  if (previousDefault && query.get("makeDefault") !== "true") throw fail(409, `The cluster's default StorageClass is ${previousDefault}. With block volumes the default becomes ${defaultClass}. Existing volumes stay as they are, but a later claim that names no class lands on ${defaultClass}, and one that asks for ReadWriteMany then stays Pending. Send makeDefault=true to go on.`)
  const dryRun = query.get("dryRun") === "true"
  if (!dryRun) Object.assign(c, { blockVolumes: "gateway", storageClasses })
  return { data: { clusterId: c.id, dryRun, chartVersion: c.chartVersion, storageClasses, defaultClass, previousDefault, clusterChecked: !skip } }
})
