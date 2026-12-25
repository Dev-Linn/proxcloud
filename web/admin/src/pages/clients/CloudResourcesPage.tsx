import { useMemo, useState } from "react"
import { Link, useNavigate } from "react-router-dom"
import type { ColumnDef } from "@tanstack/react-table"
import { Cloud, RefreshCw } from "lucide-react"
import { PageHeader } from "@/components/layout/PageHeader"
import { DataTable } from "@/components/data-table"
import { sortableHeader } from "@/components/data-table-headers"
import { EmptyState } from "@/components/empty-state"
import { StatusBadge } from "@/components/status-badge"
import { Button } from "@/components/ui/button"
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select"
import { useAdminList } from "@/lib/hooks"
import { timeAgo } from "@/lib/format"
import {
  type CloudResourceRow, resourceMessage, resourceName, resourceStatus, resourceCreatedAt,
} from "./resourceFields"

const PAGE_SIZE = 25

// The cloud-resource type facet is now server-side (?type=), so the dropdown options are a fixed
// enum (they can't be derived from a single server page). Mirror internal/cloud resource types.
const RESOURCE_TYPES = [
  "SERVER", "VOLUME", "VOLUME_SNAPSHOT", "IMAGE", "NETWORK", "PORT", "ROUTER", "FLOATING_IP",
  "SECURITY_GROUP", "KEYPAIR", "SERVER_GROUP", "LOAD_BALANCER", "DNS_ZONE",
  "STACK", "BUCKET", "SHARE", "DATABASE_CLUSTER",
]

export default function CloudResourcesPage() {
  const navigate = useNavigate()
  const [type, setType] = useState("ALL")
  const [pageIndex, setPageIndex] = useState(0)
  const listPath = `/admin/cloud-resource?limit=${PAGE_SIZE}&offset=${pageIndex * PAGE_SIZE}${
    type === "ALL" ? "" : `&type=${type}`
  }`
  const { data, isLoading, isError, error, refetch, isFetching } =
    useAdminList<CloudResourceRow>(listPath)
  const rows = data?.data ?? []
  const total = data?.paging?.total ?? rows.length

  const onTypeChange = (t: string) => {
    setType(t)
    setPageIndex(0) // a new facet resets to the first page
  }

  const columns = useMemo<ColumnDef<CloudResourceRow, any>[]>(
    () => [
      {
        id: "name",
        accessorFn: (r) => `${resourceName(r)} ${r.externalId ?? ""}`,
        header: sortableHeader("Name"),
        cell: ({ row }) => {
          const r = row.original
          return (
            <div>
              <Link
                className="inline-block py-1 font-medium hover:underline"
                to={`/clients/cloud-resources/${r.id}`}
                onClick={(e) => e.stopPropagation()}
              >
                {resourceName(r)}
              </Link>
              <p className="font-mono text-xs text-muted-foreground">{r.externalId ?? "—"}</p>
            </div>
          )
        },
      },
      {
        id: "type",
        accessorFn: (r) => (r.type as string) ?? "",
        header: sortableHeader("Type"),
        cell: ({ getValue }) => (
          <span className="text-sm capitalize text-muted-foreground">
            {(getValue() as string)?.toLowerCase().replace(/_/g, " ") || "—"}
          </span>
        ),
      },
      {
        id: "project",
        accessorFn: (r) => r.project?.name ?? r.project?.id ?? "",
        header: sortableHeader("Project"),
        cell: ({ row }) => {
          const r = row.original
          return r.project?.id ? (
            <Link
              className="inline-block py-1 text-sm hover:underline"
              to={`/clients/projects/${r.project.id}`}
              onClick={(e) => e.stopPropagation()}
            >
              {r.project?.name ?? r.project.id}
            </Link>
          ) : (
            <span className="text-sm text-muted-foreground">—</span>
          )
        },
      },
      {
        id: "status",
        accessorFn: (r) => resourceStatus(r) ?? "",
        header: sortableHeader("Status"),
        cell: ({ row, getValue }) => (
          <div>
            <StatusBadge status={getValue() || undefined} />
            {resourceMessage(row.original) && <p className="mt-1 line-clamp-2 text-xs text-warning-text" title={resourceMessage(row.original)}>{resourceMessage(row.original)}</p>}
          </div>
        ),
      },
      {
        id: "region",
        accessorFn: (r) => (r.region as string) ?? "",
        header: sortableHeader("Region"),
        cell: ({ getValue }) => <span className="text-sm text-muted-foreground">{getValue() || "—"}</span>,
      },
      {
        id: "created",
        accessorFn: (r) => resourceCreatedAt(r) ?? "",
        header: sortableHeader("Created"),
        cell: ({ getValue }) => <span className="text-sm text-muted-foreground">{timeAgo(getValue())}</span>,
      },
    ],
    // Helpers are module-scope.
    [],
  )

  return (
    <>
      <PageHeader
        title="Cloud resources"
        eyebrow="Clients"
        description="All cached cloud resources across every project."
        actions={
          <Button variant="outline" size="sm" onClick={() => void refetch()} disabled={isFetching} aria-label="Refresh">
            <RefreshCw className={isFetching ? "size-4 animate-spin" : "size-4"} />
          </Button>
        }
      />

      {!isLoading && !isError && total === 0 ? (
        <EmptyState
          icon={Cloud}
          title="No cloud resources"
          hint="Resources appear here as projects provision infrastructure."
        />
      ) : (
        <DataTable
          columns={columns}
          data={rows}
          isLoading={isLoading}
          error={isError ? (error as Error) : null}
          onRowClick={(r) => r.id && navigate(`/clients/cloud-resources/${r.id}`)}
          getRowId={(r) => (r.id as string) ?? (r.externalId as string) ?? ""}
          pageSize={PAGE_SIZE}
          server={{ pageIndex, pageSize: PAGE_SIZE, total, onPageChange: setPageIndex }}
          toolbar={
            <Select value={type} onValueChange={onTypeChange}>
              <SelectTrigger className="h-9 w-48" aria-label="Filter by type">
                <SelectValue placeholder="All types" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="ALL">All types</SelectItem>
                {RESOURCE_TYPES.map((t) => (
                  <SelectItem key={t} value={t}>
                    {t.toLowerCase().replace(/_/g, " ")}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          }
        />
      )}
    </>
  )
}
