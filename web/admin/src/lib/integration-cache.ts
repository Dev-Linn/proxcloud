import type { QueryClient } from "@tanstack/react-query"

// Both Integrations and Platform setup can change GitHub. Discard the old list (including
// Check now variants) rather than displaying it while the new status is being fetched.
export function integrationChanged(qc: QueryClient, vendor?: string) {
  void qc.invalidateQueries({ queryKey: ["admin-list", "/admin/integrations"] })
  void qc.invalidateQueries({ queryKey: ["admin-list", "/admin/integrations/stats"] })
  if (vendor !== "GitHub") return
  qc.removeQueries({ queryKey: ["tu-discovery"] })
  void qc.resetQueries({ queryKey: ["tu-status"] })
  void qc.resetQueries({ queryKey: ["admin-get", "/admin/template-updates/status"] })
  void qc.invalidateQueries({ queryKey: ["setup-status"] })
}
