// kamajiForm.ts — the shape of the form in kamajiProvider.tsx: its empty state, its checks, and what it reads from and
// writes to the stored provider.

export type KamajiFormState = {
  name: string
  region: string
  kubeconfig: string
  chartRepo: string
  chartName: string
  chartVersion: string
  argoNamespace: string
  argoProject: string
  dataStoreName: string
  dnsZone: string
  rootVolumeGiB: string
  allowedCidrs: string // comma-separated
  versions: string // one "1.35.4=<node-image-id>" (or "1.35.4@variant=<id>") per line
  flavors: string // optional allowlist, one flavor id per line (empty = all flavors)
  pveApiUrl: string // the PVE API as CAPMOX on the services cluster reaches it
  removedKeys: string[] // stored config.cluster keys that no longer exist; a save drops them
  workerMtu: string // worker NIC MTU on a tenant vnet
  // config.cluster.loadBalancer: the public network and flavor of each cluster's load balancer; both empty = none.
  lbPublicNetworkId: string
  lbFlavorId: string
  clusterExtra: Record<string, unknown> // stored config.cluster keys this form does not edit
}

export const emptyKamajiForm: KamajiFormState = {
  name: "",
  region: "az1",
  kubeconfig: "",
  chartRepo: "ghcr.io/mutex-solutions/charts",
  chartName: "proxmox-kamaji-cluster",
  chartVersion: "",
  argoNamespace: "argocd",
  argoProject: "proxcloud-k8s",
  dataStoreName: "default",
  dnsZone: "",
  rootVolumeGiB: "120",
  allowedCidrs: "",
  versions: "",
  flavors: "",
  pveApiUrl: "",
  removedKeys: [],
  workerMtu: "1450",
  lbPublicNetworkId: "",
  lbFlavorId: "",
  clusterExtra: {},
}

// Keys of the tenant-side proxmox-csi controller, gone since block volumes go through the CSI gateway. The API refuses
// a cluster block that still has one, so the form never sends them back.
const REMOVED_CLUSTER_KEYS = ["csiSharedStores", "pveCsiUrl"]

// The Proxmox provider of the workers has no field here. The form does not send it, and the API then keeps the one that is
// stored: the page may have been opened before ProxCloud or another operator named it.
const COMPUTE_KEY = "proxmoxServiceId"

// The config.cluster keys the form owns or leaves to the API; anything else survives a save untouched.
const CLUSTER_FORM_KEYS = ["dataStoreName", "dnsZone", "rootVolumeGiB", "allowedCidrs", "flavors", "versions", "imageVariants", "pveApiUrl", "workerMtu", "loadBalancer", COMPUTE_KEY, ...REMOVED_CLUSTER_KEYS]

// splitLines is the shared reader for the one-per-line textarea fields.
const splitLines = (s: string) => s.split("\n").map((v) => v.trim()).filter(Boolean)

// parseVersions turns the versions textarea into the config.cluster {versions, imageVariants}
// maps. Line grammar: `1.35.4=<image-id>` (the version's default image) or
// `1.35.4@nvidia=<image-id>` (a named variant of that version — GPU builds etc.).
// null = malformed: bad line shape, a non-numeric version (the upgrade path parses
// major.minor[.patch] — a suffix like "1.35.4-nvidia" would brick upgrades, hence the variant
// syntax), a bad variant name, or a variant whose version has no default line.
export type ParsedVersions = {
  versions: Record<string, string>
  variants: Record<string, Record<string, string>> // variant → version → image id
}
const VERSION_RE = /^\d+\.\d+(\.\d+)?$/
const VARIANT_RE = /^[a-z0-9][a-z0-9-]*$/
export function parseVersions(raw: string): ParsedVersions | null {
  const versions: Record<string, string> = {}
  // Null-prototype: a variant named like an Object.prototype property ("constructor") must land
  // in the map, not resolve to the inherited value and silently vanish from the config.
  const variants: Record<string, Record<string, string>> = Object.create(null)
  for (const line of raw.split("\n")) {
    const t = line.trim()
    if (!t) continue
    const eq = t.indexOf("=")
    if (eq <= 0 || eq === t.length - 1) return null
    const key = t.slice(0, eq).trim()
    const img = t.slice(eq + 1).trim()
    const at = key.indexOf("@")
    if (at < 0) {
      if (!VERSION_RE.test(key)) return null
      versions[key] = img
    } else {
      const version = key.slice(0, at).trim()
      const variant = key.slice(at + 1).trim()
      if (!VERSION_RE.test(version) || !VARIANT_RE.test(variant)) return null
      ;(variants[variant] ??= {})[version] = img
    }
  }
  // A variant of an unlisted version would be unreachable (versions gate the offering).
  for (const byVersion of Object.values(variants)) {
    for (const version of Object.keys(byVersion)) {
      if (!versions[version]) return null
    }
  }
  return { versions, variants }
}

const splitCsv = (s: string) => s.split(",").map((v) => v.trim()).filter(Boolean)

export const kamajiFormValid = (f: KamajiFormState, requireKubeconfig = true) => {
  const parsed = parseVersions(f.versions)
  const required = [f.name, f.region, f.chartRepo, f.chartName, f.chartVersion]
  if (requireKubeconfig) required.push(f.kubeconfig)
  return (
    required.every((v) => v.trim() !== "") &&
    Number(f.rootVolumeGiB) >= 1 &&
    parsed !== null &&
    Object.keys(parsed.versions).length > 0 &&
    // A load balancer needs both, or neither is set.
    !f.lbPublicNetworkId.trim() === !f.lbFlavorId.trim()
  )
}

// kamajiConfigBlocks are the two config sub-objects proxcloud reads. The admin update route replaces
// top-level config keys wholesale, so each block must always be sent complete.
export function kamajiConfigBlocks(f: KamajiFormState) {
  return {
    argocd: {
      namespace: f.argoNamespace.trim() || "argocd",
      project: f.argoProject.trim() || "proxcloud-k8s",
      chartRepo: f.chartRepo.trim(),
      chartName: f.chartName.trim(),
      chartVersion: f.chartVersion.trim(),
    },
    cluster: {
      ...f.clusterExtra,
      ...(f.pveApiUrl.trim() ? { pveApiUrl: f.pveApiUrl.trim() } : {}),
      ...(Number(f.workerMtu) > 0 ? { workerMtu: Number(f.workerMtu) } : {}),
      ...(f.dataStoreName.trim() ? { dataStoreName: f.dataStoreName.trim() } : {}),
      ...(f.dnsZone.trim() ? { dnsZone: f.dnsZone.trim() } : {}),
      ...(Number(f.rootVolumeGiB) > 0 ? { rootVolumeGiB: Number(f.rootVolumeGiB) } : {}),
      ...(splitCsv(f.allowedCidrs).length ? { allowedCidrs: splitCsv(f.allowedCidrs) } : {}),
      // Omitted entirely when empty — an absent key means "offer all flavors".
      ...(splitLines(f.flavors).length ? { flavors: splitLines(f.flavors) } : {}),
      // Absent = no cluster of this provider gets the product load balancer; the API checks the pair on save.
      ...(f.lbPublicNetworkId.trim() ? { loadBalancer: { publicNetworkId: f.lbPublicNetworkId.trim(), flavorId: f.lbFlavorId.trim() } } : {}),
      versions: parseVersions(f.versions)?.versions ?? {},
      // Sent complete on every save (the update route replaces whole blocks) — including the
      // empty {} so deleting the last variant line actually removes the stored variants.
      imageVariants: parseVersions(f.versions)?.variants ?? {},
    },
  }
}

export function kamajiFormToBody(f: KamajiFormState) {
  const region = f.region.trim()
  return {
    name: f.name.trim(),
    type: "CLOUD",
    status: "PUBLIC",
    config: {
      provider: "kamaji",
      regions: { [region]: { name: region, country: "", displayName: region } },
      // kubernetes is the ONLY service a kamaji provider serves — enabled directly, no discovery.
      services: { kubernetes: { [region]: true } },
      ...kamajiConfigBlocks(f),
    },
    secret: { kubeconfig: f.kubeconfig.trim() },
  }
}

// kamajiFormFromService fills the form from a stored provider so the detail page can edit it. The
// kubeconfig is never returned by the API (secrets are stripped) — it stays blank and is only sent
// when the operator types a new one.
export function kamajiFormFromService(svc: {
  name?: string
  config?: Record<string, any>
}): KamajiFormState {
  const cfg = svc.config ?? {}
  const argo = (cfg.argocd as Record<string, any>) ?? {}
  const cluster = (cfg.cluster as Record<string, any>) ?? {}
  const regions = Object.keys((cfg.regions as Record<string, unknown>) ?? {})
  const versions = (cluster.versions as Record<string, string>) ?? {}
  const imageVariants = (cluster.imageVariants as Record<string, Record<string, string>>) ?? {}
  const versionLines = [
    ...Object.entries(versions).map(([v, img]) => `${v}=${img}`),
    ...Object.entries(imageVariants).flatMap(([variant, byVersion]) =>
      Object.entries(byVersion).map(([v, img]) => `${v}@${variant}=${img}`)),
  ]
  return {
    ...emptyKamajiForm,
    name: svc.name ?? "",
    region: String(cfg.region ?? regions[0] ?? ""),
    kubeconfig: "",
    chartRepo: String(argo.chartRepo ?? emptyKamajiForm.chartRepo),
    chartName: String(argo.chartName ?? ""),
    chartVersion: String(argo.chartVersion ?? ""),
    argoNamespace: String(argo.namespace ?? "argocd"),
    argoProject: String(argo.project ?? "proxcloud-k8s"),
    dataStoreName: String(cluster.dataStoreName ?? ""),
    dnsZone: String(cluster.dnsZone ?? ""),
    rootVolumeGiB: String(cluster.rootVolumeGiB ?? emptyKamajiForm.rootVolumeGiB),
    allowedCidrs: ((cluster.allowedCidrs as string[]) ?? []).join(","),
    versions: versionLines.join("\n"),
    flavors: ((cluster.flavors as string[]) ?? []).join("\n"),
    pveApiUrl: String(cluster.pveApiUrl ?? ""),
    removedKeys: REMOVED_CLUSTER_KEYS.filter((k) => k in cluster),
    workerMtu: cluster.workerMtu ? String(cluster.workerMtu) : "",
    lbPublicNetworkId: String(cluster.loadBalancer?.publicNetworkId ?? ""),
    lbFlavorId: String(cluster.loadBalancer?.flavorId ?? ""),
    clusterExtra: Object.fromEntries(Object.entries(cluster).filter(([k]) => !CLUSTER_FORM_KEYS.includes(k))),
  }
}
