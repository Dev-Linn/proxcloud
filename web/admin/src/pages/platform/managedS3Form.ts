// managedS3Form.ts — the form state and validation of the managed S3 settings (v0.16.0): a pair of stores enabled
// together by one switch (default off). The tenant store holds customers' buckets and objects; the internal store is
// for the platform's own backups. Pure and isolated: no API call, no credentials and no import from the rest of the page.
export const MIN_GIB = 1
export const MAX_GIB = 65536
export const SUPPORTED_PROFILE = "std" // the only storage profile the current render supports
export const DEFAULT_TENANT_GIB = "100"
// The gateway's certificate source (spec.objectStore.tls.mode). acme-http is not offered: the gateway address is a
// private pool address and the chart has no port 80 listener (platformlife.ObjectStoreTLSProblems).
export const TLS_MODES = ["internal", "upload", "acme-dns-cloudflare"] as const
export type S3TLSMode = typeof TLS_MODES[number]
export const TLS_MODE_LABEL: Record<S3TLSMode, string> = {
  internal: "internal",
  upload: "upload",
  "acme-dns-cloudflare": "acme-dns-cloudflare",
}
const ACME_EMAIL = /^[^@\s]+@[^@\s]+\.[^@\s]+$/

export type ManagedS3Form = {
  enabled: boolean
  stored?: Readonly<ManagedS3Spec> // keep absent and explicitly disabled blocks distinct from display defaults
  tenantSizeGiB: string // customers' buckets and objects
  internalCapacityGiB: string // the platform's backups; explicit, no default
  storageProfile: string
  gatewayIP: string // the address tenants reach s3.<site> on
  tlsSecret: string // the gateway's TLS Secret name; empty = the platform's fixed s3-gateway-tls
  tlsMode: S3TLSMode // the certificate source
  acmeEmail: string // ACME account contact email, acme-dns-cloudflare only
}
export type S3Problem = { field: string; message: string }

export type ManagedS3Spec = {
  enabled: boolean
  tenantSizeGiB?: number
  internalCapacityGiB?: number
  storageProfile?: string
  gatewayIP?: string
  tlsSecretRef?: string
  host?: string // s3.<site>, addressed by path
  pathStyle?: true
  tls?: { mode?: string; acmeEmail?: string }
}

export const NO_OFF_HOST_COPY = "Both stores are kept on this platform's own storage. There is no copy outside the host: if that storage is lost, so are they. Keep a copy elsewhere if you need one."
export const TENANT_STORE_NOTE = "The tenant store holds customers' buckets and objects. It is not a place for backups."
export const INTERNAL_STORE_NOTE = "The internal store is for the platform's own backups. This form gives it no gateway address, DNS name or certificate."
export const SWITCH_OFF_LOCKED = "A run built these stores, or may have, and they may hold data. Switching them off is a separate, approved lifecycle step and cannot be done here."
// The stores keep their root credentials in Secrets named after themselves (objectstore, objectstore-internal);
// the gateway must present a certificate from a separate Secret, never from one of these.
const RESERVED_TLS_SECRETS = new Set(["objectstore-root", "objectstore-internal-root"])

export const emptyManagedS3Form = (): ManagedS3Form => ({
  enabled: false, tenantSizeGiB: DEFAULT_TENANT_GIB, internalCapacityGiB: "", storageProfile: SUPPORTED_PROFILE, gatewayIP: "", tlsSecret: "",
  tlsMode: "internal", acmeEmail: "",
})

// The stored settings as a form. Disabled values are kept, so switching on again brings them back.
export function specToManagedS3Form(spec?: ManagedS3Spec): ManagedS3Form {
  if (!spec) return emptyManagedS3Form()
  return {
    enabled: spec.enabled === true,
    stored: { ...spec },
    tenantSizeGiB: spec.tenantSizeGiB === undefined ? DEFAULT_TENANT_GIB : String(spec.tenantSizeGiB),
    internalCapacityGiB: spec.internalCapacityGiB === undefined ? "" : String(spec.internalCapacityGiB),
    storageProfile: spec.storageProfile ?? SUPPORTED_PROFILE,
    gatewayIP: spec.gatewayIP ?? "",
    tlsSecret: spec.tlsSecretRef ?? "",
    tlsMode: (TLS_MODES as readonly string[]).includes(spec.tls?.mode ?? "") ? (spec.tls?.mode as S3TLSMode) : "internal",
    acmeEmail: spec.tls?.acmeEmail ?? "",
  }
}

// A whole number of GiB from 1 to 65536, or NaN: "1e2", "10.5", "0", "-1", " 5", "007" and "" are all refused.
export function gibNumber(s: string): number {
  if (!/^[1-9][0-9]{0,4}$/.test(s)) return NaN
  const n = Number(s)
  return n <= MAX_GIB ? n : NaN
}

// A dotted IPv4 address that can be a gateway: no leading zeros, not 0.x, not multicast or above, not loopback.
export function gatewayIPv4(s: string): boolean {
  const m = /^(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})$/.exec(s)
  if (!m) return false
  const p = m.slice(1).map(Number)
  return p.every((n) => n <= 255) && p[0] !== 0 && p[0] !== 127 && p[0] < 224
}

const DNS1123 = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/
// One label of the site's domain: 1 to 63 characters, as a DNS name's label must be.
const DNS_LABEL = /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/
const domain = (site: string) => site.trim().replace(/\.$/, "")
export const s3Host = (site: string) => `s3.${domain(site)}`
// The site domain from a public URL of the site (the API's base URL): the host without its first label, or the host
// itself when it has two labels (as sso.ReservedFromURLs derives it). IP hosts and bare names yield nothing.
export function siteDomainFromUrl(raw?: string): string {
  if (!raw) return ""
  let host: string
  try { host = new URL(raw).hostname.toLowerCase() } catch { return "" }
  if (!host || /^[0-9.]+$/.test(host) || !host.includes(".")) return ""
  const labels = host.split(".")
  return labels.length > 2 ? labels.slice(1).join(".") : host
}
// s3.<site> is a hostname the gateway chart must accept: at least two DNS labels ("example.org", not "example"),
// every label at most 63 characters, and the whole name at most 253 characters (the site keeps 250 of them).
const siteOK = (site: string) => {
  const d = domain(site)
  return d.includes(".") && d.length <= 250 && DNS1123.test(d) && d.split(".").every((l) => DNS_LABEL.test(l))
}
const secretOK = (s: string) => s.length > 0 && s.length <= 253 && DNS1123.test(s)

// Off is always valid, also for a site without a domain; only an enabled pair is checked. A pair stored as enabled
// cannot be switched off here, and a pair with stored sizes cannot be shrunk, either store on its own — not even
// when it is switched on again from a disabled block. While off, nothing here rewrites the stored settings.
// free: the server says that no run built the stored pair (Installation.objectStoreHeldBy is absent), so it can be
// switched off and changed like a new one.
export function validateManagedS3(f: ManagedS3Form, site: string, free = false): S3Problem[] {
  const out: S3Problem[] = []
  const bad = (field: string, message: string) => out.push({ field, message })
  if (!f.enabled) {
    if (f.stored?.enabled && !free) bad("s3-enabled", SWITCH_OFF_LOCKED)
    return out
  }
  if (!siteOK(site)) bad("s3-site", "Site domain: use at least two DNS labels, each up to 63 characters, with at most 250 characters in total, such as example.org.")
  else if (!free && f.stored?.host && f.stored.host !== s3Host(site)) bad("s3-site", "The site domain no longer matches the stored S3 hostname. Check the gateway and certificate before changing it.")
  const tenant = gibNumber(f.tenantSizeGiB.trim())
  const internal = gibNumber(f.internalCapacityGiB.trim())
  if (Number.isNaN(tenant)) bad("s3-tenant-size", `Tenant store size: a whole number of GiB from ${MIN_GIB} to ${MAX_GIB}.`)
  else if (!free && f.stored?.tenantSizeGiB !== undefined && tenant < f.stored.tenantSizeGiB) bad("s3-tenant-size", `Tenant store size: shrinking below the stored ${f.stored.tenantSizeGiB} GiB is not supported.`)
  if (Number.isNaN(internal)) bad("s3-internal-capacity", `Internal store capacity: a whole number of GiB from ${MIN_GIB} to ${MAX_GIB}. There is no default.`)
  else if (!free && f.stored?.internalCapacityGiB !== undefined && internal < f.stored.internalCapacityGiB) bad("s3-internal-capacity", `Internal store capacity: shrinking below the stored ${f.stored.internalCapacityGiB} GiB is not supported.`)
  if (f.storageProfile.trim() !== SUPPORTED_PROFILE) bad("s3-profile", `Storage profile: only "${SUPPORTED_PROFILE}" is supported.`)
  if (!gatewayIPv4(f.gatewayIP.trim())) bad("s3-gateway", "Gateway address: one IPv4 address such as 192.0.2.40, not 0.x, loopback or multicast.")
  // Empty TLS Secret is valid: the platform uses the fixed name s3-gateway-tls.
  if (f.tlsSecret.trim() && !secretOK(f.tlsSecret.trim())) bad("s3-tls", "TLS Secret: the name of the gateway's TLS Secret (letters, digits, dots, dashes). Leave it empty for the platform's s3-gateway-tls. Paste no certificate or key here.")
  else if (f.tlsSecret.trim() && RESERVED_TLS_SECRETS.has(f.tlsSecret.trim())) bad("s3-tls", "TLS Secret: this name is reserved for the stores' own root credentials. Choose a separate Secret name.")
  if (!(TLS_MODES as readonly string[]).includes(f.tlsMode)) bad("s3-tls-mode", `Certificate source: choose ${TLS_MODES.join(", ")}.`)
  else if (f.tlsMode === "acme-dns-cloudflare" && !ACME_EMAIL.test(f.acmeEmail.trim())) bad("s3-acme-email", "Contact email: acme-dns-cloudflare needs a valid contact email address for the ACME account, such as ops@example.org.")
  return out
}

// Server problems of a save (errors.details.problems with the spec.objectStore prefix) on the form fields.
const S3_FIELD: Record<string, string> = {
  enabled: "s3-enabled", tenantSizeGiB: "s3-tenant-size", internalCapacityGiB: "s3-internal-capacity", storageProfile: "s3-profile",
  gatewayIP: "s3-gateway", tlsSecretRef: "s3-tls", host: "s3-site", pathStyle: "s3-site", tls: "s3-tls-mode",
}
export function serverS3Problems(problems: string[]): S3Problem[] {
  const out: S3Problem[] = []
  for (const p of problems) {
    const prefix = "spec.objectStore"
    if (!p.startsWith(prefix)) continue
    const key = p.slice(prefix.length).replace(/^\./, "").split(/[\s:.]/)[0]
    // The tls block names its own subfields: acmeEmail is the contact email field, else the mode field.
    const field = key === "tls" ? (p.includes("acmeEmail") ? "s3-acme-email" : "s3-tls-mode") : (S3_FIELD[key] ?? "s3-enabled")
    out.push({ field, message: p })
  }
  return out
}

// The parent must check problems before saving. With no problems, undefined means omit
// an absent block, or take back a stored one that is switched off (free). While off, preserve the exact previous
// settings, not draft values.
export function managedS3FormToSpec(f: ManagedS3Form, site: string, free = false): ManagedS3Spec | undefined {
  if (validateManagedS3(f, site, free).length) return undefined
  if (!f.enabled) return f.stored && !f.stored.enabled ? { ...f.stored } : undefined
  return {
    ...f.stored,
    enabled: true,
    tenantSizeGiB: gibNumber(f.tenantSizeGiB.trim()),
    internalCapacityGiB: gibNumber(f.internalCapacityGiB.trim()),
    storageProfile: SUPPORTED_PROFILE,
    gatewayIP: f.gatewayIP.trim(),
    tlsSecretRef: f.tlsSecret.trim(),
    host: s3Host(site),
    pathStyle: true,
    tls: { mode: f.tlsMode, ...(f.tlsMode === "acme-dns-cloudflare" ? { acmeEmail: f.acmeEmail.trim() } : {}) },
  }
}

// What a stored certificate says (the admin answer's certificates[use]): public info, never its key.
export type OperatorCertView = { subject: string; issuer: string; dnsNames: string[]; notBefore: string; notAfter: string; fingerprint: string; keyType: string; chainLength: number }
