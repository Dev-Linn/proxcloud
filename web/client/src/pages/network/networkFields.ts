import type { CloudResource } from "@/lib/types"

export function networkName(r: CloudResource): string {
  return (r.data?.networkName as string) || (r.data?.network?.name as string) || r.name || r.id
}
export function networkStatus(r: CloudResource): string | undefined {
  return (r.data?.network?.status as string) ?? r.status
}
// A private (own) network — not a shared or router:external cloud network. When the external-network
// picker is hidden (publicNetworksVisible=false), the Networks page + create-server network step show
// only these; external/shared pools stay in the FIP/router pickers.
export function isPrivateNetwork(r: CloudResource): boolean {
  const net = (r.data?.network ?? {}) as Record<string, unknown>
  return !net.shared && !net["router:external"]
}
