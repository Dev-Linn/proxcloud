import { useState } from "react"
import { Link, useParams } from "react-router-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { CopyButton } from "@/components/detail-list"
import { PageHeader } from "@/components/layout/PageHeader"
import {
  Breadcrumb, BreadcrumbItem, BreadcrumbLink, BreadcrumbList, BreadcrumbPage, BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { Button } from "@/components/ui/button"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { FirewallNotEnforcingBanner } from "@/components/firewall-banner"
import { ApiError, apiFetch } from "@/lib/api"
import { useCloudList, useCloudResource, useCloudScope, useProjectId } from "@/lib/hooks"
import type { CloudResource } from "@/lib/types"

// Raw rule shape (LIST_RULES returns the group's security_group_rules verbatim; docs/api.md "LIST_RULES").
type SgRule = {
  id?: string
  direction?: string // ingress, egress, or Proxmox's own word for a rule made there (forward)
  protocol?: string | null
  port_range?: string | null // "22" or "8000:8100"
  remote_ip_prefix?: string | null
  remote_group_id?: string | null // the remote is the servers of that group (its id)
  description?: string | null // the rule's comment on Proxmox
  icmp_type?: number // the type ADD_RULE took, with icmp_code when the rule names one
  icmp_code?: number
  icmp_type_name?: string // the name Proxmox stores; alone: a type ADD_RULE does not take
  // Only on a rule made in Proxmox, each present only when it applies.
  action?: string // DROP or REJECT; absent = allow
  enabled?: boolean // false = switched off, filters nothing
  macro?: string
  source_port?: string
  local_ip_prefix?: string
}

// The protocols the API takes (sgProtocols in internal/platform/project/cloud_writes_pve.go); true = it has ports.
const PROTOCOLS: Array<{ value: string; label: string; ports: boolean }> = [
  { value: "tcp", label: "TCP", ports: true },
  { value: "udp", label: "UDP", ports: true },
  { value: "sctp", label: "SCTP", ports: true },
  { value: "icmp", label: "ICMP", ports: false },
  { value: "gre", label: "GRE", ports: false },
  { value: "esp", label: "ESP", ports: false },
  { value: "ah", label: "AH", ports: false },
  { value: "ipencap", label: "IP in IP", ports: false },
  { value: "ospf", label: "OSPF", ports: false },
  { value: "udplite", label: "UDP-Lite", ports: false },
  { value: "any", label: "Any protocol", ports: false },
]
const protocolLabel = (p?: string | null) => (p ? PROTOCOLS.find((x) => x.value === p)?.label ?? p.toUpperCase() : "Any")

// The ICMP types ADD_RULE takes ("type" or "type/code"); "all" = every ICMP message.
const ICMP_TYPES: Array<{ value: string; label: string }> = [
  { value: "all", label: "Every ICMP type" },
  { value: "8", label: "Echo request (ping)" },
  { value: "0", label: "Echo reply" },
  { value: "3", label: "Destination unreachable" },
  { value: "3/4", label: "Fragmentation needed" },
  { value: "11", label: "Time exceeded" },
  { value: "13", label: "Timestamp request" },
]

type RuleForm = {
  direction: string
  protocol: string
  portMin: string
  portMax: string
  icmp: string
  remoteKind: "cidr" | "group"
  remoteIpPrefix: string
  remoteGroupId: string
  description: string
}
const EMPTY_RULE: RuleForm = {
  direction: "ingress", protocol: "tcp", portMin: "", portMax: "", icmp: "all",
  remoteKind: "cidr", remoteIpPrefix: "", remoteGroupId: "", description: "",
}

function formOf(rule: SgRule): RuleForm {
  const [portMin = "", portMax = ""] = (rule.port_range ?? "").split(":")
  const icmp = rule.icmp_type === undefined ? "all" : rule.icmp_code === undefined ? `${rule.icmp_type}` : `${rule.icmp_type}/${rule.icmp_code}`
  return {
    direction: rule.direction === "egress" ? "egress" : "ingress",
    protocol: rule.protocol || "any", portMin, portMax, icmp,
    remoteKind: rule.remote_group_id ? "group" : "cidr",
    remoteIpPrefix: rule.remote_ip_prefix ?? "", remoteGroupId: rule.remote_group_id ?? "",
    description: rule.description ?? "",
  }
}

// The request of ADD_RULE and UPDATE_RULE. UPDATE_RULE replaces the whole rule: every field of the rule goes back,
// or the edit stores a wider rule (an ICMP type left out allows every ICMP type; a group left out, any address).
function ruleData(form: RuleForm): Record<string, unknown> {
  const ports = PROTOCOLS.find((p) => p.value === form.protocol)?.ports ?? false
  const data: Record<string, unknown> = { direction: form.direction }
  if (form.protocol !== "any") data.protocol = form.protocol
  if (ports && form.portMin.trim()) data.portRangeMin = Number(form.portMin)
  if (ports && form.portMax.trim()) data.portRangeMax = Number(form.portMax)
  if (form.protocol === "icmp" && form.icmp !== "all") {
    const [type, code] = form.icmp.split("/")
    data.icmpType = Number(type)
    if (code !== undefined) data.icmpCode = Number(code)
  }
  if (form.remoteKind === "group") data.remoteGroupId = form.remoteGroupId
  else if (form.remoteIpPrefix.trim()) data.remoteIpPrefix = form.remoteIpPrefix.trim()
  if (form.description.trim()) data.description = form.description.trim()
  return data
}

// A rule made in Proxmox with settings the form does not have is deleted here, never edited: the edit would drop them
// (the API refuses most with 409). A protocol outside the form's list (a number such as "6") or a port list is one
// too: the form would open with no protocol and no ports, and the edit would store the protocol on every port.
function editable(rule: SgRule): boolean {
  return !!rule.id && !rule.action && rule.enabled !== false && !rule.macro && !rule.source_port && !rule.local_ip_prefix &&
    !(rule.icmp_type_name && rule.icmp_type === undefined) && (rule.direction === "ingress" || rule.direction === "egress" || !rule.direction) &&
    PROTOCOLS.some((p) => p.value === (rule.protocol || "any")) && /^(\d+(:\d+)?)?$/.test(rule.port_range ?? "")
}

const directionLabel = (d?: string) => (!d || d === "ingress" ? "Inbound" : d === "egress" ? "Outbound" : d)

function portRange(rule: SgRule): string {
  return rule.port_range ? rule.port_range.replace(":", " – ") : "any"
}

function SgBreadcrumb({ pid, name }: { pid: string; name?: string }) {
  return (
    <Breadcrumb>
      <BreadcrumbList>
        <BreadcrumbItem>
          <BreadcrumbLink asChild>
            <Link to={`/p/${pid}/security-groups`}>Security groups</Link>
          </BreadcrumbLink>
        </BreadcrumbItem>
        {name ? (
          <>
            <BreadcrumbSeparator />
            <BreadcrumbItem>
              <BreadcrumbPage>{name}</BreadcrumbPage>
            </BreadcrumbItem>
          </>
        ) : null}
      </BreadcrumbList>
    </Breadcrumb>
  )
}

export default function SecurityGroupDetailPage() {
  const pid = useProjectId()
  const { resourceId = "" } = useParams()
  const scope = useCloudScope(pid)
  const qc = useQueryClient()
  const { data: group, isLoading, error } = useCloudResource(pid, resourceId)
  // The project's groups: a rule's remote group by id, and the picker of the form.
  const groups = useCloudList(pid, "SECURITY_GROUP")
  const networks = useCloudList(pid, "NETWORK")

  const rules = useQuery({
    queryKey: ["sg-rules", pid, resourceId],
    queryFn: () =>
      apiFetch<{ result?: SgRule[] }>(`/project/${pid}/cloud/${resourceId}/action`, {
        method: "POST",
        body: { action: "LIST_RULES" },
        cloud: scope,
      }),
    enabled: !!pid && !!resourceId && !!scope,
  })

  // The rule dialog adds a rule, or edits the one in `editing`. It starts from the rule or from empty each time it
  // opens, so a cancelled or refused attempt leaves nothing behind.
  const [ruleOpen, setRuleOpen] = useState(false)
  const [editing, setEditing] = useState<SgRule | null>(null)
  const [form, setForm] = useState<RuleForm>(EMPTY_RULE)
  const [ruleError, setRuleError] = useState("")
  // The answer of the last outbound rule saved: on how many of the group's servers it is enforced. Kept with the
  // group it was about: a link to another group keeps this page mounted, and the number is not that group's.
  const [egressAnswer, setEgressAnswer] = useState({ group: "", text: "" })
  const egressWarning = egressAnswer.group === resourceId ? egressAnswer.text : ""
  const [ruleToDelete, setRuleToDelete] = useState<SgRule | null>(null)
  const openRule = (rule: SgRule | null) => {
    setEditing(rule)
    setForm(rule ? formOf(rule) : EMPTY_RULE)
    setRuleError("")
    setRuleOpen(true)
  }
  const hasPorts = PROTOCOLS.find((p) => p.value === form.protocol)?.ports ?? false
  const egress = form.direction === "egress"

  // A group by the id a rule names (the group's own id, as LIST_RULES lists it).
  const groupKey = (r: CloudResource) => String(r.data?.securityGroup?.id ?? r.externalId ?? r.id)
  const groupName = (r: CloudResource) => String(r.data?.securityGroup?.name ?? r.name ?? r.id)
  const groupById = new Map((groups.data ?? []).map((r) => [groupKey(r), r]))
  // Rules by group work only on networks whose addresses the platform assigns (data.network.dhcp false).
  const assigned = (networks.data ?? [])
    .filter((n) => n.data?.network?.dhcp === false && !n.data?.network?.["router:external"])
    .map((n) => String(n.data?.network?.name ?? n.name ?? n.id))

  const refreshRules = () => {
    void qc.invalidateQueries({ queryKey: ["sg-rules", pid, resourceId] })
    void qc.invalidateQueries({ queryKey: ["cloud-resource", pid, resourceId] })
  }

  const saveRule = useMutation({
    mutationFn: () => {
      const data = ruleData(form)
      // An edit is one action: the API adds the new rule and then deletes the old one (UPDATE_RULE).
      if (editing?.id) data.ruleId = editing.id
      return apiFetch<{ result?: { warning?: string } }>(`/project/${pid}/cloud/${resourceId}/action`, {
        method: "POST",
        body: { action: editing ? "UPDATE_RULE" : "ADD_RULE", data },
        cloud: scope,
      })
    },
    onSuccess: (d) => {
      toast.success(editing ? "Rule changed" : "Rule added")
      // Its first sentence ("Enforced on N of M servers that use this group."); the note above says the rest.
      setEgressAnswer({ group: resourceId, text: d?.result?.warning ? `${d.result.warning.split(". ")[0].replace(/\.$/, "")}.` : "" })
      setRuleOpen(false)
      refreshRules()
    },
    onError: (e: Error) => {
      const conflict = e instanceof ApiError && e.status === 409
      if (conflict) refreshRules()
      // An edit refused with 409: the rules changed since this page loaded them (the answer says whether the new
      // rule was added), so the form's rule may be gone. Show the list as it is.
      if (conflict && editing) {
        toast.error(e.message)
        setRuleOpen(false)
        return
      }
      // Anything else (the project's limit, a group with a member on a network with DHCP, a value the API refuses)
      // is said in the dialog, which keeps what was typed.
      setRuleError(e.message)
    },
  })

  const deleteRule = useMutation({
    mutationFn: (ruleId: string) =>
      apiFetch(`/project/${pid}/cloud/${resourceId}/action`, {
        method: "POST",
        body: { action: "DELETE_RULE", data: { ruleId } },
        cloud: scope,
      }),
    onSuccess: () => {
      toast.success("Rule deleted")
      setRuleToDelete(null)
      refreshRules()
    },
    onError: (e: Error) => {
      toast.error(e.message)
      // 409: the rule list changed since this page loaded it, so the id no longer names the rule. Show the current list.
      if (e instanceof ApiError && e.status === 409) {
        setRuleToDelete(null)
        refreshRules()
      }
    },
  })

  if (isLoading || (!group && !error)) {
    return (
      <>
        <PageHeader title="Security group" eyebrow="Network" breadcrumb={<SgBreadcrumb pid={pid} />} />
        <div className="grid gap-3">
          <Skeleton className="h-9 w-64" />
          <Skeleton className="h-64" />
        </div>
      </>
    )
  }

  // A loaded page gives way only to a 404: any other failed refresh must not take it, and what is typed on it, away.
  if (!group || (error instanceof ApiError && error.status === 404)) {
    return (
      <>
        <PageHeader title="Security group" eyebrow="Network" breadcrumb={<SgBreadcrumb pid={pid} />} />
        <div className="border bg-card p-6 text-sm text-muted-foreground">
          {error?.message}
        </div>
      </>
    )
  }

  const sg = group.data?.securityGroup ?? {}
  const name = (sg.name as string) ?? group.name ?? group.id
  const ruleList = rules.data?.result ?? []

  const remoteCell = (rule: SgRule) => {
    if (rule.remote_group_id) {
      const target = groupById.get(rule.remote_group_id)
      return target ? (
        <Link className="hover:underline" to={`/p/${pid}/security-groups/${target.id}`}>
          servers of {groupName(target)}
        </Link>
      ) : (
        <>servers of {rule.remote_group_id}</>
      )
    }
    return rule.remote_ip_prefix || "any"
  }

  return (
    <>
      <PageHeader
        title={name}
        eyebrow="Network"
        description={(sg.description as string) || "Security group rules."}
        breadcrumb={<SgBreadcrumb pid={pid} name={name} />}
        actions={
          <Button size="sm" onClick={() => openRule(null)}>
            <Plus className="size-4" /> Add rule
          </Button>
        }
      />

      <FirewallNotEnforcingBanner pid={pid} />

      <div className="mb-4 flex items-center gap-3">
        <span className="text-sm text-muted-foreground">Group ID</span>
        <span className="flex items-center gap-1.5 font-mono text-[0.8125rem]">
          {group.externalId}
          {group.externalId ? <CopyButton value={group.externalId} label="group ID" /> : null}
        </span>
      </div>

      <div className="mb-3 text-eyebrow">Rules</div>
      {rules.isLoading ? (
        <Skeleton className="h-40" />
      ) : rules.isError ? (
        <div className="border bg-card p-6 text-sm text-muted-foreground">
          {(rules.error as Error).message}
        </div>
      ) : !ruleList.length ? (
        <div className="border border-dashed p-8 text-center text-sm text-muted-foreground">
          No rules in this group yet — add one to allow traffic.
        </div>
      ) : (
        <div className="overflow-hidden border bg-card">
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead>Direction</TableHead>
                <TableHead>Action</TableHead>
                <TableHead>Protocol</TableHead>
                <TableHead>Port range</TableHead>
                <TableHead>Remote</TableHead>
                <TableHead>Description</TableHead>
                <TableHead className="w-24" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {ruleList.map((rule, i) => (
                <TableRow key={rule.id ?? i}>
                  <TableCell className="text-sm">{directionLabel(rule.direction)}</TableCell>
                  {/* A rule made in Proxmox can drop, or be switched off: listed as an allow it would read as an opening. */}
                  <TableCell className="text-sm">
                    {rule.action ? <span className="font-medium text-destructive">{rule.action === "REJECT" ? "Reject" : "Drop"}</span> : "Allow"}
                    {rule.enabled === false ? <span className="block text-xs text-muted-foreground">switched off, filters nothing</span> : null}
                  </TableCell>
                  <TableCell className="text-sm">
                    {rule.macro ? `${rule.macro} (macro)` : protocolLabel(rule.protocol)}
                    {rule.icmp_type_name ? <span className="block font-mono text-xs text-muted-foreground">{rule.icmp_type_name}</span> : null}
                  </TableCell>
                  <TableCell className="font-mono text-sm">
                    {portRange(rule)}
                    {rule.source_port ? <span className="block text-xs text-muted-foreground">from port {rule.source_port}</span> : null}
                  </TableCell>
                  <TableCell className="font-mono text-sm">
                    {remoteCell(rule)}
                    {rule.local_ip_prefix ? <span className="block text-xs text-muted-foreground">to {rule.local_ip_prefix} only</span> : null}
                  </TableCell>
                  <TableCell className="text-sm text-muted-foreground">{rule.description || "—"}</TableCell>
                  <TableCell className="text-right whitespace-nowrap">
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      onClick={() => openRule(rule)}
                      aria-label="Edit rule"
                      title={editable(rule) ? undefined : "Made in Proxmox with settings this form does not have: delete it and add a new rule"}
                      disabled={!editable(rule)}
                    >
                      <Pencil className="size-4 text-muted-foreground" />
                    </Button>
                    <Button variant="ghost" size="icon-sm" onClick={() => setRuleToDelete(rule)} aria-label="Delete rule">
                      <Trash2 className="size-4 text-muted-foreground" />
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          {ruleList.some((rule) => rule.direction === "egress") ? (
            <p className="border-t px-4 py-3 text-sm text-muted-foreground" data-testid="sg-egress-note">
              An outbound rule applies only on a server whose outbound traffic is filtered (the server's Security tab):
              such a server reaches only what the outbound rules of its groups name, plus DNS. Every other server
              of this group sends anywhere.
              {egressWarning ? (
                <span role="status" className="mt-1 block text-foreground" data-testid="sg-egress-enforced">
                  {egressWarning}
                </span>
              ) : null}
            </p>
          ) : null}
        </div>
      )}

      <Dialog open={ruleOpen} onOpenChange={setRuleOpen}>
        <DialogContent className="max-h-[90vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle>{editing ? "Edit rule" : "Add rule"}</DialogTitle>
            <DialogDescription>
              A rule allows the traffic that matches it: there is no deny rule and no rule order.
              {egress
                ? " An outbound rule lets this group's servers reach a destination, and limits only a server whose outbound traffic is filtered."
                : " An inbound rule lets traffic reach this group's servers."}
              {editing ? " Saving adds the changed rule and then removes the old one." : ""}
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-4 py-2">
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <div className="grid gap-2">
                <Label htmlFor="rule-direction">Direction</Label>
                <Select value={form.direction} onValueChange={(direction) => setForm({ ...form, direction })}>
                  <SelectTrigger id="rule-direction" className="w-full" aria-label="Direction">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="ingress">Inbound</SelectItem>
                    <SelectItem value="egress">Outbound</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="grid gap-2">
                <Label htmlFor="rule-proto">Protocol</Label>
                <Select value={form.protocol} onValueChange={(protocol) => setForm({ ...form, protocol })}>
                  <SelectTrigger id="rule-proto" className="w-full" aria-label="Protocol">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {PROTOCOLS.map((p) => (
                      <SelectItem key={p.value} value={p.value}>
                        {p.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>
            {form.protocol === "icmp" ? (
              <div className="grid gap-2">
                <Label htmlFor="rule-icmp">ICMP type</Label>
                <Select value={form.icmp} onValueChange={(icmp) => setForm({ ...form, icmp })}>
                  <SelectTrigger id="rule-icmp" className="w-full" aria-label="ICMP type">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {ICMP_TYPES.map((t) => (
                      <SelectItem key={t.value} value={t.value}>
                        {t.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <p className="text-xs text-muted-foreground">
                  Echo request alone allows ping and nothing else of ICMP. The list holds the types the firewall takes.
                </p>
              </div>
            ) : (
              <>
                <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                  <div className="grid gap-2">
                    <Label htmlFor="rule-port-min">Port from</Label>
                    <Input
                      id="rule-port-min"
                      type="number"
                      min={1}
                      max={65535}
                      value={hasPorts ? form.portMin : ""}
                      onChange={(e) => setForm({ ...form, portMin: e.target.value })}
                      placeholder={hasPorts ? "22" : "no ports"}
                      disabled={!hasPorts}
                    />
                  </div>
                  <div className="grid gap-2">
                    <Label htmlFor="rule-port-max">Port to</Label>
                    <Input
                      id="rule-port-max"
                      type="number"
                      min={1}
                      max={65535}
                      value={hasPorts ? form.portMax : ""}
                      onChange={(e) => setForm({ ...form, portMax: e.target.value })}
                      placeholder={hasPorts ? "22" : "no ports"}
                      disabled={!hasPorts}
                    />
                  </div>
                </div>
                <p className="-mt-2 text-xs text-muted-foreground">
                  {hasPorts
                    ? "Destination port. Leave both empty for every port; fill only the first for one port."
                    : "This protocol has no ports."}
                </p>
              </>
            )}
            <div className="grid gap-2">
              <Label htmlFor="rule-remote-kind">{egress ? "Destination" : "Source"}</Label>
              <Select value={form.remoteKind} onValueChange={(remoteKind) => setForm({ ...form, remoteKind: remoteKind as RuleForm["remoteKind"] })}>
                <SelectTrigger id="rule-remote-kind" className="w-full" aria-label={egress ? "Destination" : "Source"}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="cidr">An address range</SelectItem>
                  <SelectItem value="group">The servers of a security group</SelectItem>
                </SelectContent>
              </Select>
            </div>
            {form.remoteKind === "cidr" ? (
              <div className="grid gap-2">
                <Label htmlFor="rule-cidr">{egress ? "Destination" : "Source"} range (IPv4 CIDR, empty = anywhere)</Label>
                <Input
                  id="rule-cidr"
                  className="font-mono"
                  value={form.remoteIpPrefix}
                  onChange={(e) => setForm({ ...form, remoteIpPrefix: e.target.value })}
                  placeholder="203.0.113.0/24"
                />
              </div>
            ) : (
              <div className="grid gap-2">
                <Label htmlFor="rule-group">Security group</Label>
                <Select value={form.remoteGroupId} onValueChange={(remoteGroupId) => setForm({ ...form, remoteGroupId })}>
                  <SelectTrigger id="rule-group" className="w-full" aria-label="Security group">
                    <SelectValue placeholder="Select a security group" />
                  </SelectTrigger>
                  <SelectContent>
                    {(groups.data ?? []).map((g) => (
                      <SelectItem key={g.id} value={groupKey(g)}>
                        {groupName(g)}{g.id === resourceId ? " (this group)" : ""}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <p className="text-xs text-muted-foreground" data-testid="rule-group-networks">
                  The rule follows the group's servers as they join, leave or are replaced. It works only while every one
                  of them is on a network whose addresses the platform assigns (a network without DHCP):{" "}
                  {assigned.length ? `in this project, ${assigned.join(", ")}.` : "no network of this project is one yet."} On
                  a network with DHCP a neighbour can send from a member's address, so the rule is refused there.
                </p>
              </div>
            )}
            <div className="grid gap-2">
              <Label htmlFor="rule-description">Description (optional)</Label>
              <Input
                id="rule-description"
                value={form.description}
                onChange={(e) => setForm({ ...form, description: e.target.value })}
                placeholder="SSH from the office"
                maxLength={255}
              />
            </div>
            {ruleError ? (
              <p role="alert" className="text-sm text-destructive">
                {ruleError}
              </p>
            ) : null}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setRuleOpen(false)}>
              Cancel
            </Button>
            <Button
              onClick={() => saveRule.mutate()}
              disabled={saveRule.isPending || (form.remoteKind === "group" && !form.remoteGroupId)}
            >
              {saveRule.isPending ? "Saving…" : editing ? "Save rule" : "Add rule"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={!!ruleToDelete} onOpenChange={(o) => !o && setRuleToDelete(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete rule</DialogTitle>
            <DialogDescription>
              Delete this {directionLabel(ruleToDelete?.direction ?? undefined).toLowerCase()} rule ({protocolLabel(ruleToDelete?.protocol)},{" "}
              {ruleToDelete ? portRange(ruleToDelete) : ""})? This cannot be undone.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setRuleToDelete(null)}>
              Cancel
            </Button>
            <Button
              variant="destructive"
              onClick={() => ruleToDelete?.id && deleteRule.mutate(ruleToDelete.id)}
              disabled={deleteRule.isPending}
            >
              {deleteRule.isPending ? "Deleting…" : "Delete rule"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
