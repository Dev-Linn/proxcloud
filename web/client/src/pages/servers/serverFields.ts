// Field readers for a SERVER cloud resource, shared by the server pages and the pages that list
// servers (Kubernetes nodes, server detail). Kept out of the page modules: a module that exports
// both components and plain functions cannot be React Fast Refreshed in place.
import { useQuery } from "@tanstack/react-query"
import { apiFetch, type CloudScope } from "@/lib/api"
import { fmtMiB } from "@/lib/format"
import type { CloudResource } from "@/lib/types"

export function serverName(r: CloudResource): string {
  return (r.data?.server?.name as string) ?? r.name ?? r.id
}
export function serverStatus(r: CloudResource): string | undefined {
  return (r.data?.server?.status as string) ?? r.status
}
// A server create answers before the server exists: its row reads BUILD until a job has built it (or ERROR, with
// data.server.fault.message, when the build failed).
export function serverBuilding(r: CloudResource): boolean {
  return serverStatus(r) === "BUILD"
}
export function serverFault(r: CloudResource): string | undefined {
  return (r.data?.server?.fault as { message?: string } | undefined)?.message
}
export function serverIPs(r: CloudResource): string[] {
  return serverAddresses(r).map((a) => a.addr)
}

// A server's addresses, private ones first. `addresses` is keyed by network; the key "public" holds
// the address on an operator's public network (the Public IP card attaches and detaches it).
export type ServerAddress = { addr: string; network: string; public: boolean; version?: number }
export function serverAddresses(r: CloudResource): ServerAddress[] {
  const addrs = r.data?.server?.addresses as Record<string, Array<{ addr?: string; version?: number }>> | undefined
  if (!addrs) return []
  return Object.entries(addrs)
    .flatMap(([network, list]) =>
      (Array.isArray(list) ? list : [])
        .filter((a) => !!a?.addr)
        .map((a) => ({ addr: a.addr as string, network, public: network === "public", version: a.version })),
    )
    .sort((a, b) => Number(a.public) - Number(b.public))
}

// The flavor as two parts, so a table can keep the name and the size on their own lines.
export function serverFlavorParts(r: CloudResource): { name: string; spec: string } {
  const f = r.data?.server?.flavor as Record<string, unknown> | undefined
  if (!f) return { name: "", spec: "" }
  const name = (f.original_name as string) ?? (f.name as string) ?? ""
  const vcpus = f.vcpus as number | undefined
  const ram = f.ram as number | undefined
  return { name, spec: vcpus && ram ? `${vcpus} vCPU · ${fmtMiB(ram)}` : "" }
}
export function serverFlavor(r: CloudResource): string {
  const { name, spec } = serverFlavorParts(r)
  if (!name) return "—"
  return spec ? `${name} · ${spec}` : name
}

// The GPUs of a server and which of them share a CPU socket (data.server.gpu). groups has one list per socket with the
// numbers the GPUs have in the guest; null: the host does not say where they are.
type ServerGpu = { model?: string; count?: number; groups?: number[][] | null }
export function serverGpu(r: CloudResource): { label: string; place: string } | undefined {
  const gpu = r.data?.server?.gpu as ServerGpu | undefined
  if (!gpu?.count) return undefined
  const label = `${gpu.count} × ${gpu.model}`
  if (gpu.count < 2) return { label, place: "" }
  if (!gpu.groups) return { label, place: "Which of them share a CPU socket is not known." }
  if (gpu.groups.length === 1) return { label, place: "All share one CPU socket." }
  const list = (g: number[]) => {
    const parts: string[] = []
    for (let i = 0; i < g.length; ) {
      let end = i
      while (g[end + 1] === g[end] + 1) end++
      parts.push(end > i ? `${g[i]}-${g[end]}` : `${g[i]}`)
      i = end + 1
    }
    return `${g.length > 1 ? "GPUs" : "GPU"} ${parts.join(", ")}`
  }
  return { label, place: `On ${gpu.groups.length} CPU sockets: ${gpu.groups.map(list).join(" | ")}.` }
}

// What the API says a resource costs a month at the project's price plans: `pricePlan` on a resource
// read, and each entry of the price preview. Undefined when billing is off, no plan applies or nothing
// rates it: the console then shows no price instead of a zero.
export type PricePreview = {
  resourceId?: string
  currency?: string
  billingCycles?: Array<{ type?: string; value?: number | string }>
  error?: string // a rule cannot rate this resource: that is not "no price"
}
export function monthlyPrice(p: PricePreview | undefined | null): number | undefined {
  const v = Number(p?.billingCycles?.find((c) => c.type === "month")?.value)
  return Number.isFinite(v) && v > 0 ? v : undefined
}
// The preview rates by the month; an hour of it, on the 720-hour month the API uses unless an
// operator changed it, so it is shown as an approximation.
export const HOURS_PER_MONTH = 720

// The price preview (POST /pricing/{pid}/service/{serviceId}/types) rates billing resources against
// the project's price plans, by the attributes billing itself reads off a server, a volume and a
// cluster's control plane (internal/cloud/billingresource): nothing here knows a price.
export type BillingResource = {
  resourceId: string; resourceType: "instance" | "volume" | "kubernetes_cluster"; values: Record<string, unknown>
}

export function usePricePreview(pid: string, scope: CloudScope | undefined, resources: BillingResource[]) {
  return useQuery({
    queryKey: ["price-preview", pid, scope?.serviceId, resources],
    queryFn: () =>
      apiFetch<PricePreview[]>(`/pricing/${pid}/service/${scope!.serviceId}/types`, {
        method: "POST",
        body: { billingResources: resources },
      }),
    enabled: !!pid && !!scope && resources.length > 0,
    staleTime: 60_000,
    retry: false,
    select: (rows) => new Map((rows ?? []).map((r) => [r.resourceId ?? "", r])),
  })
}

// Why the price of these resources is not known: the request failed, or a rule cannot rate one of them.
export function priceError(prices: ReturnType<typeof usePricePreview>, ids: string[]): string | undefined {
  return prices.isError ? prices.error.message : ids.map((id) => prices.data?.get(id)?.error).find(Boolean)
}
// No answer yet for these resources. The answer for another selection is never shown in its place: a volume keeps its
// id when its size changes, so the smaller size's price would read as this one's.
export function pricesPending(prices: ReturnType<typeof usePricePreview>, ids: string[]): boolean {
  return prices.isPending && ids.length > 0
}

// The project's own images (made from a server or imported) in the shape of the public catalog's entries: a server is
// created from one, and rebuilt from one, by its template id. Create and Rebuild offer the same images through this.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
export function projectImages(rows: CloudResource[] | undefined): Array<Record<string, any>> {
  return (rows ?? [])
    .filter((r) => r.externalId)
    .map((r) => ({ ...(r.data?.image as Record<string, unknown>), id: r.externalId }))
}
