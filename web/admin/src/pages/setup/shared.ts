// shared.ts — what the steps of the Platform setup page share: the status answer of GET /admin/setup/status
// (docs/api.md "Platform setup"), the state labels, and the reads.
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { apiFetch } from "@/lib/api"

export type SetupState = "done" | "attention" | "todo" | "blocked" | "unknown"
export type SetupItem = { id: string; state: SetupState; message: string }
export type SetupStep = { id: string; state: SetupState; summary: string; items: SetupItem[] }
// seedUrl: where a URL seed is fetched from (config.metadata.url, else the API's own base URL; "" = none).
// unpricedDatabaseEngines: the engines managed services can sell whose databases no price rule prices; null = not checked.
export type SetupStatus = { serviceId: string; live: boolean; seedUrl?: string; steps: SetupStep[]; unpricedDatabaseEngines?: string[] | null }

// One row of POST /admin/service/proxmox/auth?checks=all.
export type PVECheck = { id: string; status: "ok" | "warn" | "fail"; message: string }
export type NodeBridge = { node: string; iface: string; type: string; cidr?: string; management: boolean }
export type PVEAuthResult = {
  version?: string
  nodes?: { node: string; status: string; maxmem?: number; mem?: number }[] // maxmem, mem: bytes in the node and in use
  storages?: { storage: string; type: string; content?: string }[]
  warnings?: string[]
  checks?: PVECheck[]
  bridges?: NodeBridge[]
  presentedFingerprint?: string
}

export const errMsg = (e: unknown) => (e instanceof Error ? e.message : String(e))

// The steps of the page in order. prepare has no state of its own: the API reports the others. managed is optional and
// comes after go live, which does not wait for it.
export const SETUP_STEPS = [
  { id: "prepare", title: "Prepare Proxmox" },
  { id: "connect", title: "Connect" },
  { id: "network", title: "Network" },
  { id: "storage", title: "Storage" },
  { id: "templates", title: "OS templates" },
  { id: "catalog", title: "Catalog and pricing" },
  { id: "golive", title: "Go live" },
  { id: "managed", title: "Managed services (optional)" },
] as const

// Literal classes so Tailwind emits them. Anything the API did not call done is never shown as done: an unknown or
// missing state reads "Unknown".
const STATE_VIEW: Record<string, { label: string; dot: string }> = {
  done: { label: "Done", dot: "status-dot-ok" },
  attention: { label: "Needs attention", dot: "status-dot-warn" },
  todo: { label: "To do", dot: "status-dot-muted" },
  blocked: { label: "Blocked", dot: "status-dot-muted" },
  unknown: { label: "Unknown", dot: "status-dot-muted" },
}
export const stateView = (state?: string) => STATE_VIEW[state ?? ""] ?? STATE_VIEW.unknown

// GET /admin/setup/status needs all four reads (defaultsReadPerms in internal/platform/admin/setupdefaults.go): the
// nav link and the Dashboard card are shown only with every one of them.
export const SETUP_READ_PERMS = ["admin:service:read", "admin:price_plan:read", "admin:platform_config:read", "admin:billing_config:read"]

// The status of the install. live=false reads the database only (the Dashboard card); live=true also asks the cluster.
export function setupStatusQuery(serviceId: string, live: boolean) {
  const q = new URLSearchParams()
  if (live) q.set("live", "1")
  if (serviceId) q.set("serviceId", serviceId)
  const qs = q.toString()
  return {
    queryKey: ["setup-status", live, serviceId],
    queryFn: () => apiFetch<SetupStatus>(`/admin/setup/status${qs ? `?${qs}` : ""}`),
    retry: false,
  }
}

// useSetupStatus shows the database answer at once and the live one when the cluster has answered. An answer whose
// last read failed is not current (react-query keeps the data of the read before), so it is not shown: a failed live
// read falls back to the database answer, and with both failed there is none.
export function useSetupStatus(serviceId: string) {
  const db = useQuery(setupStatusQuery(serviceId, false))
  const live = useQuery(setupStatusQuery(serviceId, true))
  const current = (q: typeof db) => (q.error ? undefined : q.data)
  return { data: current(live) ?? current(db), db, live }
}

// useClusterInfo reads the nodes and bridges of a saved provider: the connection test on its stored connection. The
// bridges come only for a caller with admin:service:manage; without them the forms take names as text.
export function useClusterInfo(serviceId: string) {
  return useQuery({
    queryKey: ["setup-cluster", serviceId],
    queryFn: () => apiFetch<PVEAuthResult>(`/admin/service/proxmox/auth?checks=all&externalServiceId=${encodeURIComponent(serviceId)}`, { method: "POST", body: {} }),
    enabled: !!serviceId,
    retry: false,
    staleTime: 60_000,
  })
}

// The provider document, read fresh before a save: the update route replaces each top-level config key, so a block is
// sent whole, built on what is stored now rather than on what the form was opened with.
export const readProvider = (serviceId: string) => apiFetch<{ name?: string; config?: Record<string, any> }>(`/admin/service/${serviceId}`)

export function useInvalidateSetup() {
  const qc = useQueryClient()
  return (serviceId?: string) => {
    void qc.invalidateQueries({ queryKey: ["setup-status"] })
    if (serviceId) void qc.invalidateQueries({ queryKey: ["admin-get", `/admin/service/${serviceId}`] })
  }
}

// fetchText reads a text/plain answer (the setup script); an error answer carries the usual envelope.
export async function fetchText(path: string): Promise<string> {
  const r = await apiFetch<Response>(path, { raw: true })
  const text = await r.text()
  if (!r.ok) {
    let msg = text
    try {
      msg = JSON.parse(text).errors?.message ?? text
    } catch {
      // not JSON: the text is the message
    }
    throw new Error(msg || r.statusText)
  }
  return text
}
