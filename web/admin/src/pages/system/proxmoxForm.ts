// proxmoxForm.ts — the shape of the form in proxmoxProvider.tsx: its empty state, its checks, and what it reads from and
// writes to the stored provider.

export type ProxmoxFormState = {
  name: string
  region: string
  apiUrl: string
  tokenId: string
  tokenSecret: string
  fingerprint: string
  // Failover: other nodes or a VIP, comma or newline separated, with the cluster CA they all chain to
  apiUrls: string
  caCert: string
  insecureTls: boolean
  poolPrefix: string
  // config.network.isolation / .evpnController — the tenant network isolation model.
  isolation: PVEIsolation
  evpnController: string
  // config.network.blockedCidrs: extra networks tenants must not reach, one CIDR per line.
  blockedCidrs: string
  // Stored config carried through so Save never wipes keys this form does not own
  // (network, storageProfiles, templates, gpus, overcommit, metrics — later phases' tabs).
  storedConfig: Record<string, any>
}

// "shared": one SDN zone, cluster firewall rules DROP cross-tenant traffic (default, simplest).
// "evpn-per-project": every project gets its own EVPN zone (VRF) on top of the same DROP rules.
export type PVEIsolation = "shared" | "evpn-per-project"

export const emptyProxmoxForm: ProxmoxFormState = {
  name: "",
  region: "pve",
  apiUrl: "",
  tokenId: "",
  tokenSecret: "",
  fingerprint: "",
  apiUrls: "",
  caCert: "",
  insecureTls: false,
  poolPrefix: "pc-",
  isolation: "shared",
  evpnController: "",
  blockedCidrs: "",
  storedConfig: {},
}

// proxmoxNetworkConfig merges the form-owned isolation keys into the stored config.network
// (the update route replaces top-level config keys wholesale, so the rest must ride along).
export function proxmoxNetworkConfig(f: ProxmoxFormState) {
  const network: Record<string, any> = { ...((f.storedConfig?.network as Record<string, any>) ?? {}), isolation: f.isolation }
  if (f.isolation === "evpn-per-project" && f.evpnController.trim()) network.evpnController = f.evpnController.trim()
  else delete network.evpnController
  const blocked = f.blockedCidrs.split(/[\s,]+/).filter(Boolean)
  if (blocked.length) network.blockedCidrs = blocked
  else delete network.blockedCidrs
  return network
}

export const proxmoxFormValid = (f: ProxmoxFormState, requireSecret = true) => {
  const required = [f.name, f.region, f.apiUrl, f.tokenId]
  if (requireSecret) required.push(f.tokenSecret)
  return required.every((v) => v.trim() !== "")
}

// Keys this form owns; everything else under config passes through untouched.
const FORM_OWNED_KEYS = ["provider", "region", "regions", "services", "apiUrl", "apiUrls", "caCert", "tokenId", "fingerprint", "insecureTls", "poolPrefix"]

export function proxmoxFormToBody(f: ProxmoxFormState) {
  const region = f.region.trim()
  const passthrough = { ...(f.storedConfig ?? {}) }
  for (const k of FORM_OWNED_KEYS) delete passthrough[k]
  const enabled = { [region]: true }
  return {
    name: f.name.trim(),
    type: "CLOUD",
    status: "PUBLIC",
    config: {
      ...passthrough,
      provider: "proxmox",
      region,
      regions: { [region]: { name: region, country: "", displayName: region } },
      // The families a Proxmox cluster serves — enabled directly, no discovery round-trip.
      services: { compute: enabled, network: enabled, volumev3: enabled, image: enabled },
      apiUrl: f.apiUrl.trim().replace(/\/+$/, ""),
      tokenId: f.tokenId.trim(),
      fingerprint: f.fingerprint.trim(),
      apiUrls: f.apiUrls.split(/[\s,]+/).map((u) => u.trim().replace(/\/+$/, "")).filter(Boolean),
      caCert: f.caCert.trim(),
      insecureTls: f.insecureTls,
      poolPrefix: f.poolPrefix.trim() || "pc-",
      network: proxmoxNetworkConfig(f),
      metrics: (f.storedConfig?.metrics as Record<string, any>) ?? { source: "pve" },
    },
    // Secret merge skips blank values server-side, so an empty tokenSecret keeps the stored one.
    secret: f.tokenSecret.trim() ? { tokenSecret: f.tokenSecret.trim() } : {},
  }
}

export function proxmoxFormFromService(svc: { name?: string; config?: Record<string, any> }): ProxmoxFormState {
  const cfg = svc.config ?? {}
  const regions = Object.keys((cfg.regions as Record<string, unknown>) ?? {})
  return {
    ...emptyProxmoxForm,
    name: svc.name ?? "",
    region: String(cfg.region ?? regions[0] ?? "pve"),
    apiUrl: String(cfg.apiUrl ?? ""),
    tokenId: String(cfg.tokenId ?? ""),
    tokenSecret: "", // never returned by the API; blank = keep
    fingerprint: String(cfg.fingerprint ?? ""),
    apiUrls: ((cfg.apiUrls as string[]) ?? []).join("\n"),
    caCert: String(cfg.caCert ?? ""),
    insecureTls: !!cfg.insecureTls,
    poolPrefix: String(cfg.poolPrefix ?? "pc-"),
    isolation: cfg.network?.isolation === "evpn-per-project" ? "evpn-per-project" : "shared",
    evpnController: String(cfg.network?.evpnController ?? ""),
    blockedCidrs: ((cfg.network?.blockedCidrs as string[]) ?? []).join("\n"),
    storedConfig: cfg,
  }
}
