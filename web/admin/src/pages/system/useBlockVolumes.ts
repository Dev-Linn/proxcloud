import { useAdminGet } from "@/lib/hooks"

type ProviderState = { id: string; name: string; tokenId: string; available: boolean; code: string; message: string }
// GET and POST /admin/service/{id}/block-volumes. A Proxmox provider answers for itself; a Kubernetes provider for the
// Proxmox providers its clusters' workers can be on. leftToken: in the POST's answer only.
export type BlockVolumesState = {
  available: boolean; code: string; message: string; url?: string; providers?: ProviderState[]; leftToken?: string
}

export const useBlockVolumes = (serviceId?: string) =>
  useAdminGet<BlockVolumesState>(`/admin/service/${serviceId}/block-volumes`, !!serviceId)
