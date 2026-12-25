import { useMemo } from "react"
import type { ColumnDef } from "@tanstack/react-table"
import { Copy, LogIn, TriangleAlert } from "lucide-react"
import { toast } from "sonner"
import { PageHeader } from "@/components/layout/PageHeader"
import { DataTable } from "@/components/data-table"
import { sortableHeader } from "@/components/data-table-headers"
import { EmptyState } from "@/components/empty-state"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { useAdminGet } from "@/lib/hooks"

type Provider = {
  alias: string
  kind: string
  name: string
  state: "on" | "off" | "refused"
  pinned: boolean
  button: boolean
  redirectUri: string
  linkedAccounts: number
  warnings: string[]
}

type View = { providers: Provider[]; warnings: string[] }

const STATE: Record<Provider["state"], { label: string; variant: "default" | "outline" | "destructive" }> = {
  on: { label: "On", variant: "default" },
  off: { label: "Off", variant: "outline" },
  refused: { label: "Refused", variant: "destructive" },
}

// Read only: the providers live in Keycloak's customer realm, and ProxCloud pins their safety fields.
export default function SignInProvidersPage() {
  const { data, isLoading, error } = useAdminGet<View>("/admin/sso/platform")
  const items = data?.providers ?? []

  const columns = useMemo<ColumnDef<Provider, any>[]>(
    () => [
      {
        id: "provider",
        accessorFn: (r) => r.name || r.alias,
        header: sortableHeader("Provider"),
        cell: ({ row: { original: r } }) => (
          <span>
            {r.name || r.alias} <span className="font-mono text-xs text-muted-foreground">{r.alias}</span>
          </span>
        ),
      },
      {
        id: "kind",
        accessorFn: (r) => r.kind,
        header: sortableHeader("Kind"),
        cell: ({ row: { original: r } }) => (
          <span className="font-mono text-xs">
            {r.kind}
            {r.pinned ? "" : " (not pinned)"}
          </span>
        ),
      },
      {
        id: "state",
        accessorFn: (r) => r.state,
        header: "State",
        cell: ({ row: { original: r } }) => (
          <div className="flex flex-wrap gap-1">
            <Badge variant={STATE[r.state].variant}>{STATE[r.state].label}</Badge>
            {r.button && <Badge variant="outline">Portal button</Badge>}
          </div>
        ),
      },
      { id: "linked", accessorFn: (r) => r.linkedAccounts, header: sortableHeader("Linked accounts") },
      {
        id: "redirect",
        accessorFn: (r) => r.redirectUri,
        header: "Redirect URI",
        enableSorting: false,
        cell: ({ row: { original: r } }) => (
          <span className="inline-flex items-center gap-1">
            <span className="font-mono text-xs break-all">{r.redirectUri}</span>
            <Button
              size="icon"
              variant="ghost"
              aria-label={`Copy the redirect URI of ${r.alias}`}
              onClick={() => {
                void navigator.clipboard?.writeText(r.redirectUri)
                toast.success("Copied")
              }}
            >
              <Copy className="size-4" />
            </Button>
          </span>
        ),
      },
      {
        id: "warnings",
        accessorFn: (r) => r.warnings.join(" "),
        header: "Warnings",
        enableSorting: false,
        cell: ({ row: { original: r } }) => (
          <ul className="list-disc space-y-1 pl-4 text-xs">
            {r.warnings.map((w) => (
              <li key={w}>{w}</li>
            ))}
          </ul>
        ),
      },
    ],
    [],
  )

  return (
    <>
      <PageHeader
        title="Sign-in providers"
        eyebrow="System"
        description="Google, Microsoft, GitHub and other providers for everybody, added in Keycloak's customer realm. ProxCloud sets their safety fields back every 5 minutes. This page only reads."
      />
      {(data?.warnings ?? []).map((w) => (
        <Alert key={w} className="mb-3">
          <TriangleAlert />
          <AlertTitle>Realm</AlertTitle>
          <AlertDescription>{w}</AlertDescription>
        </Alert>
      ))}
      {!isLoading && !error && items.length === 0 ? (
        <EmptyState icon={LogIn} title="No provider for everybody" hint="Add one in Keycloak's admin console: customer realm, Identity providers." />
      ) : (
        <DataTable
          columns={columns}
          data={items}
          isLoading={isLoading}
          error={error as Error | null}
          searchPlaceholder="Search providers…"
          getRowId={(r) => r.alias}
        />
      )}
    </>
  )
}
