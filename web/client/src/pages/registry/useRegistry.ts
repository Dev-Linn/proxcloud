import { useQuery } from "@tanstack/react-query"
import { apiFetch } from "@/lib/api"
import type { Registry } from "@/lib/types"

// The registry reads the token only. Docker wants a user name and asks for the password, so the token stays out of the
// shell's history.
export const loginCommand = (host: string) => `docker login ${host} --username token`

export function useRegistry(pid: string) {
  return useQuery({
    queryKey: ["registry", pid, "info"],
    queryFn: () => apiFetch<Registry>(`/project/${pid}/registry`),
    enabled: !!pid,
  })
}
