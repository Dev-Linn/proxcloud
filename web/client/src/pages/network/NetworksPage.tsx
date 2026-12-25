import { useMemo, useState } from "react"
import { Link, useNavigate } from "react-router-dom"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import type { ColumnDef } from "@tanstack/react-table"
import { toast } from "sonner"
import { MoreHorizontal, Network, Plus, RefreshCw, Trash2 } from "lucide-react"
import { PageHeader } from "@/components/layout/PageHeader"
import { DataTable } from "@/components/data-table"
import { sortableHeader } from "@/components/data-table-headers"
import { EmptyState } from "@/components/empty-state"
import { LoadMore } from "@/components/load-more"
import { StatusBadge } from "@/components/status-badge"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { apiFetch } from "@/lib/api"
import { timeAgo } from "@/lib/format"
import { useCloudCursorList, useCloudScope, useProject, useProjectId } from "@/lib/hooks"
import type { CloudResource } from "@/lib/types"
import { networkName, networkStatus, isPrivateNetwork } from "./networkFields"

export default function NetworksPage() {
  const pid = useProjectId()
  const scope = useCloudScope(pid)
  const navigate = useNavigate()
  const qc = useQueryClient()
  const {
    rows: data, isLoading, refetch, isFetching, error, hasNextPage, fetchNextPage, isFetchingNextPage,
  } = useCloudCursorList(pid, "NETWORK")
  // Hidden external picker → show only the project's own private networks (drop shared/external infra).
  const netsVisible = useProject(pid).project?.publicNetworksVisible === true
  const rows = useMemo(
    () => (netsVisible ? data : data.filter(isPrivateNetwork)),
    [data, netsVisible],
  )
  const [createOpen, setCreateOpen] = useState(false)
  const [toDelete, setToDelete] = useState<CloudResource | null>(null)

  // create form
  const [name, setName] = useState("")
  const [cidr, setCidr] = useState("") // blank = the next free range of the provider's pool
  const [snat, setSnat] = useState(true)

  const invalidate = () => void qc.invalidateQueries({ queryKey: ["cloud", pid, "NETWORK"] })

  const create = useMutation({
    mutationFn: () =>
      apiFetch(`/project/${pid}/cloud`, {
        method: "POST",
        cloud: scope,
        // snat is sent only to turn it off: a ticked box takes the provider's default, which is off where the networks
        // are VLANs of the site (the API refuses snat: true there).
        body: { type: "NETWORK", data: { name, ...(snat ? {} : { snat: false }), ...(cidr.trim() ? { cidr: cidr.trim() } : {}) } },
      }),
    onSuccess: () => {
      toast.success(`Network "${name}" created`)
      setCreateOpen(false)
      setName("")
      setCidr("")
      setSnat(true)
      invalidate()
    },
    onError: (e: Error) => toast.error(e.message),
  })

  const del = useMutation({
    mutationFn: (r: CloudResource) =>
      apiFetch(`/project/${pid}/cloud/${r.id}`, { method: "DELETE", cloud: scope }),
    onSuccess: () => {
      toast.success("Network deletion requested")
      setToDelete(null)
      setTimeout(invalidate, 1500)
    },
    onError: (e: Error) => toast.error(e.message),
  })

  const columns = useMemo<ColumnDef<CloudResource, any>[]>(
    () => [
      {
        id: "name",
        accessorFn: (r) => networkName(r),
        header: sortableHeader("Name"),
        cell: ({ row, getValue }) => (
          <Link
            className="inline-block py-1 font-medium hover:underline"
            to={`/p/${pid}/networks/${row.original.id}`}
            onClick={(e) => e.stopPropagation()}
          >
            {getValue()}
          </Link>
        ),
      },
      {
        id: "status",
        accessorFn: (r) => networkStatus(r) ?? "",
        header: sortableHeader("Status"),
        cell: ({ getValue }) => <StatusBadge status={getValue()} />,
      },
      {
        id: "subnets",
        accessorFn: (r) => ((r.data?.network?.subnets as string[] | undefined) ?? []).length,
        header: sortableHeader("Subnets"),
        cell: ({ getValue }) => (
          <span className="text-sm tabular-nums text-muted-foreground">{getValue()}</span>
        ),
      },
      {
        id: "flags",
        accessorFn: (r) => {
          const net = (r.data?.network ?? {}) as Record<string, unknown>
          return [net.shared ? "shared" : "", net["router:external"] ? "external" : ""].filter(Boolean).join(" ")
        },
        header: "Flags",
        enableSorting: false,
        cell: ({ row }) => {
          const net = (row.original.data?.network ?? {}) as Record<string, unknown>
          return (
            <div className="flex gap-1">
              {net.shared ? <Badge variant="secondary">Shared</Badge> : null}
              {net["router:external"] ? <Badge variant="secondary">External</Badge> : null}
              {!net.shared && !net["router:external"] ? (
                <span className="text-sm text-muted-foreground">—</span>
              ) : null}
            </div>
          )
        },
      },
      {
        id: "created",
        accessorFn: (r) => r.info?.createdAt ?? r.createdAt ?? "",
        header: sortableHeader("Created"),
        cell: ({ getValue }) => (
          <span className="text-sm text-muted-foreground">{timeAgo(getValue())}</span>
        ),
      },
      {
        id: "actions",
        header: () => null,
        enableSorting: false,
        cell: ({ row }) => {
          const r = row.original
          return (
            <div className="text-right" onClick={(e) => e.stopPropagation()}>
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button variant="ghost" size="icon-sm" aria-label={`Actions for ${networkName(r)}`}>
                    <MoreHorizontal className="size-4" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  <DropdownMenuItem onClick={() => navigate(`/p/${pid}/networks/${r.id}`)}>
                    View details
                  </DropdownMenuItem>
                  <DropdownMenuItem variant="destructive" onClick={() => setToDelete(r)}>
                    <Trash2 className="size-4" /> Delete
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          )
        },
      },
    ],
    // pid is stable per mount; setters/navigate are stable.
    [pid, navigate],
  )

  return (
    <>
      <PageHeader
        title="Networks"
        eyebrow="Network"
        description="Private networks in this project."
        actions={
          <>
            <Button variant="outline" size="sm" onClick={() => void refetch()} disabled={isFetching} aria-label="Refresh">
              <RefreshCw className={isFetching ? "size-4 animate-spin" : "size-4"} />
            </Button>
            <Button size="sm" onClick={() => setCreateOpen(true)}>
              <Plus className="size-4" /> Create network
            </Button>
          </>
        }
      />

      {!isLoading && !error && !rows.length ? (
        <EmptyState
          icon={Network}
          title="No networks yet"
          hint="Create a private network to connect your servers."
          action={
            <Button onClick={() => setCreateOpen(true)}>
              <Plus className="size-4" /> Create network
            </Button>
          }
        />
      ) : (
        <>
          <DataTable
            columns={columns}
            data={rows}
            isLoading={isLoading}
            error={error as Error | null}
            pagination={false}
            onRowClick={(r) => navigate(`/p/${pid}/networks/${r.id}`)}
          />
          <LoadMore
            hasNextPage={hasNextPage}
            isFetching={isFetchingNextPage}
            onClick={() => void fetchNextPage()}
            count={rows.length}
            noun="network"
          />
        </>
      )}

      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Create network</DialogTitle>
            <DialogDescription>A private network with one IPv4 subnet, isolated from other projects.</DialogDescription>
          </DialogHeader>
          <div className="grid gap-4 py-2">
            <div className="grid gap-2">
              <Label htmlFor="net-name">Name</Label>
              <Input id="net-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="my-network" />
            </div>
            <div className="grid gap-2">
              <Label htmlFor="net-cidr">Subnet CIDR (optional)</Label>
              <Input id="net-cidr" className="font-mono" value={cidr} onChange={(e) => setCidr(e.target.value)} placeholder="Next free range" />
              <p className="text-xs text-muted-foreground">Must sit inside the range your operator set for networks.</p>
            </div>
            <div className="flex items-center gap-2">
              <Checkbox id="net-snat" checked={snat} onCheckedChange={(v) => setSnat(v === true)} />
              <Label htmlFor="net-snat">Outbound internet access (SNAT)</Label>
            </div>
            <p className="text-xs text-muted-foreground">
              Where your operator's own router serves the networks (VLANs), there is no SNAT and no DHCP: the router
              decides on outbound access, and the network's details show it as off.
            </p>
          </div>
          {create.isPending && (
            <p className="text-sm text-muted-foreground" role="status" data-testid="network-create-progress">
              Creating the network and applying it on every node of the site. This usually takes up to 20 seconds, and
              the network is usable as soon as it is done. Keep this dialog open.
            </p>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setCreateOpen(false)}>
              Cancel
            </Button>
            <Button onClick={() => create.mutate()} disabled={!name || create.isPending}>
              {create.isPending ? "Applying…" : "Create network"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={!!toDelete} onOpenChange={(o) => !o && setToDelete(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete network</DialogTitle>
            <DialogDescription>
              Delete network "{toDelete ? networkName(toDelete) : ""}"? Its subnets are deleted with it. This
              cannot be undone.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setToDelete(null)}>
              Cancel
            </Button>
            <Button variant="destructive" onClick={() => toDelete && del.mutate(toDelete)} disabled={del.isPending}>
              {del.isPending ? "Deleting…" : "Delete network"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
