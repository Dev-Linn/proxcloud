// TemplateCatalogPanel — the signed VM catalog (docs/template-updates.md §2a):
// mode, source, serial and age, verification or refusal reason, the entries with
// their approval state and the decisions (approve / reject / reset, the serial
// reset). Approve, reject and reset post the snapshot the panel displayed
// (serial + digest + the row's revision); nothing here imports or publishes.

import { useState } from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Textarea } from "@/components/ui/textarea"
import { ApiError, apiFetch } from "@/lib/api"
import { fmtDateTime, timeAgo } from "@/lib/format"
import type { CatalogEntry, CatalogStatus } from "@/lib/useTemplateCatalog"

const BASE = "/admin/template-updates"

const stateLabel: Record<string, string> = {
  builtin: "Built-in",
  new: "New (not importable yet)",
  approved: "Approved",
  changed: "Changed since approval (approve again)",
  rejected: "Rejected",
  unsupported: "Unsupported",
  gone: "No longer in the catalog",
}

// The decisions the backend accepts per state (catalog_action.go: builtin and
// unsupported entries take none; a reset needs a stored decision).
function decisionsFor(e: CatalogEntry): ("approve" | "reject" | "reset")[] {
  switch (e.state) {
    case "new":
    case "changed":
      return ["approve", "reject"]
    case "approved":
    case "rejected":
    case "gone": // an entry the catalog no longer lists keeps its stored decision: reset undoes it
      return ["reset"]
    default:
      return []
  }
}

const errText = (e: unknown) => (e instanceof ApiError ? `${e.message}${e.details?.code ? ` (${e.details.code})` : ""}` : e instanceof Error ? e.message : String(e))

export function TemplateCatalogPanel({ data, loading, error, canManage }: { data?: CatalogStatus; loading: boolean; error: unknown; canManage?: boolean }) {
  const [decision, setDecision] = useState<{ entry: CatalogEntry; action: "approve" | "reject" | "reset" } | null>(null)
  const [serialReset, setSerialReset] = useState(false)
  if (loading) return null
  if (error || !data) {
    return (
      <Alert variant="destructive" className="mt-4">
        <AlertTitle>The catalog could not be read</AlertTitle>
        <AlertDescription>{error instanceof Error ? error.message : String(error ?? "no response")}</AlertDescription>
      </Alert>
    )
  }
  const newCount = data.entries.filter((e) => e.state === "new").length
  return (
    <Card className="mt-4">
      <CardHeader className="pb-2">
        <CardTitle className="text-base">VM catalog ({data.mode})</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
          <span>
            Source: <strong>{data.source}</strong>
            {data.serial ? <> · serial {data.serial}</> : null}
            {data.generatedAt ? <> · signed {fmtDateTime(data.signedAt ?? data.generatedAt)} ({timeAgo(data.generatedAt)})</> : null}
            {data.digest ? <span className="text-muted-foreground"> · {data.digest.replace("sha256:", "").slice(0, 12)}</span> : null}
          </span>
          {data.verification === "verified" ? (
            <Badge>{data.verificationNote ?? "Verified"}</Badge>
          ) : data.refusal ? (
            <Badge variant="destructive">{data.refusal}</Badge>
          ) : (
            <Badge variant="secondary">{data.verification}</Badge>
          )}
          {data.alert ? <Badge variant="destructive">{data.alert}</Badge> : null}
          {data.trustedRoot ? (
            <Badge variant="destructive" title="The trusted-root refresh has failed; the embedded Sigstore snapshot is in use and a key rotation may make new catalogs unverifiable.">
              {data.trustedRoot}
            </Badge>
          ) : null}
          {data.mode === "follow" && (data.catalogAgeDays ?? 0) > 30 ? (
            <Badge variant="destructive">Catalog is {Math.round(data.catalogAgeDays ?? 0)} days old</Badge>
          ) : null}
          {data.mode === "pinned" ? <span className="text-xs text-muted-foreground">pinned: withdrawals published after this catalog are not seen</span> : null}
          {data.recovery ? (
            <Button size="sm" variant="outline" disabled={!canManage} title={canManage ? "Return the site to an older verified catalog" : "Needs admin:service:manage"} onClick={() => setSerialReset(true)}>
              Reset serial…
            </Button>
          ) : null}
        </div>
        {(data.sourceCommit || data.runRef) && (
          <div className="text-xs text-muted-foreground">
            {data.sourceCommit ? (
              <>
                Commit{" "}
                <a className="underline" href={`https://github.com/mutex-solutions/proxcloud/commit/${data.sourceCommit}`} target="_blank" rel="noreferrer">
                  {data.sourceCommit.slice(0, 12)}
                </a>
              </>
            ) : null}
            {data.runRef ? (
              <>
                {" "}· Run{" "}
                <a className="underline" href={data.runRef} target="_blank" rel="noreferrer">
                  {data.runRef.replace("https://github.com/mutex-solutions/proxcloud/actions/runs/", "#")}
                </a>
              </>
            ) : null}
          </div>
        )}
        {data.refusal && data.verification === "verified" ? (
          <p className="text-xs text-muted-foreground">The last refresh failed ({data.refusal}); the last verified catalog is shown.</p>
        ) : null}
        {newCount > 0 ? (
          <Alert>
            <AlertTitle>
              {newCount} new VM image{newCount > 1 ? "s" : ""} in the catalog
            </AlertTitle>
            <AlertDescription>
              Catalog-only entries are importable only after an admin approves them. Approve, reject or reset each entry in the table
              below{canManage ? "" : " (the decisions need admin:service:manage)"}.
            </AlertDescription>
          </Alert>
        ) : null}
        {!!data.withdrawn?.length && (
          <Alert>
            <AlertTitle>Upstream withdrawals</AlertTitle>
            <AlertDescription>
              <ul className="list-disc pl-4">
                {data.withdrawn.map((w) => (
                  <li key={`${w.package}/${w.digest}`} className="break-all text-xs">
                    <code>{w.package}</code>@{w.digest.replace("sha256:", "").slice(0, 12)} — since {w.since}: {w.reason}
                    {w.advisory ? (
                      <>
                        {" "}
                        <a className="underline" href={w.advisory} target="_blank" rel="noreferrer">
                          advisory
                        </a>
                      </>
                    ) : null}
                  </li>
                ))}
              </ul>
              Import, smoke test and publish of these digests are refused; templates already published from one are never changed
              automatically — withdraw them under <i>Imported templates</i>.
            </AlertDescription>
          </Alert>
        )}
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Entry</TableHead>
              <TableHead>Family</TableHead>
              <TableHead>Variant</TableHead>
              <TableHead>Stability</TableHead>
              <TableHead>State</TableHead>
              <TableHead>Newest build</TableHead>
              {canManage ? <TableHead /> : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {data.entries.map((e) => {
              const decisions = decisionsFor(e)
              return (
                <TableRow key={e.package}>
                  <TableCell>
                    {e.displayName} <span className="text-muted-foreground">({e.package})</span>
                    {e.deprecated ? <Badge variant="secondary" className="ml-2">deprecated</Badge> : null}
                  </TableCell>
                  <TableCell>{e.family}</TableCell>
                  <TableCell>{e.variant}</TableCell>
                  <TableCell>
                    <Badge variant={e.stability === "preview" ? "secondary" : "outline"}>{e.stability}</Badge>
                  </TableCell>
                  <TableCell>
                    {stateLabel[e.state] ?? e.state}
                    {e.reason ? <span className="text-muted-foreground"> — {e.reason}</span> : null}
                    {e.approvedBy ? <div className="text-xs text-muted-foreground">approved {fmtDateTime(e.approvedAt)} by {e.approvedBy}</div> : null}
                  </TableCell>
                  <TableCell className="text-xs">{e.newest ?? `${e.images} image(s)`}</TableCell>
                  {canManage ? (
                    <TableCell className="space-x-1 whitespace-nowrap text-right">
                      {decisions.map((d) => (
                        <Button key={d} size="sm" variant={d === "approve" ? "default" : "outline"} onClick={() => setDecision({ entry: e, action: d })}>
                          {d === "approve" ? "Approve…" : d === "reject" ? "Reject…" : "Reset decision…"}
                        </Button>
                      ))}
                    </TableCell>
                  ) : null}
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </CardContent>
      {decision && <CatalogDecisionDialog entry={decision.entry} action={decision.action} status={data} onClose={() => setDecision(null)} />}
      {serialReset && <SerialResetDialog data={data} onClose={() => setSerialReset(false)} />}
    </Card>
  )
}

// The decision posts the snapshot the panel displayed: serial + the shown
// catalog's digest bind it, the row's revision keeps two open dialogs from
// overwriting one another. A `gone` entry has no current trust hash: its reset
// posts none (the stored row is reset).
function CatalogDecisionDialog({ entry, action, status, onClose }: { entry: CatalogEntry; action: "approve" | "reject" | "reset"; status: CatalogStatus; onClose: () => void }) {
  const qc = useQueryClient()
  const [ack, setAck] = useState(false)
  const preview = entry.stability === "preview"
  const isReset = action === "reset"
  const run = useMutation({
    mutationFn: () =>
      apiFetch(`${BASE}/catalog/entries/${encodeURIComponent(entry.package)}/${action}`, {
        method: "POST",
        body: {
          serial: status.serial,
          digest: status.digest,
          ...(entry.revision ? { revision: entry.revision } : {}),
          ...(!isReset ? { trustHash: entry.trustHash } : {}),
          ...(!isReset && action === "approve" && preview ? { acknowledgePreview: true } : {}),
        },
      }),
    onSuccess: () => {
      toast.success(isReset ? "Decision reset" : action === "approve" ? "Entry approved" : "Entry rejected")
      onClose()
      void qc.invalidateQueries({ queryKey: ["tu-catalog"] })
    },
    // A refusal closes the dialog: the row it was opened from is stale now (the
    // refresh below re-reads the catalog), and reopening it shows and posts one
    // consistent snapshot. The toast keeps the server's message and code.
    onError: (e) => {
      toast.error(errText(e))
      void qc.invalidateQueries({ queryKey: ["tu-catalog"] })
      onClose()
    },
  })
  const title = isReset ? "Reset the decision" : action === "approve" ? "Approve catalog entry" : "Reject catalog entry"
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>{title}: {entry.displayName}</DialogTitle>
          <DialogDescription>
            {isReset
              ? "Undoes the stored decision so the entry can be decided again. Nothing is imported or published."
              : action === "approve"
                ? "Approves this catalog entry: its images become importable (then import, smoke test and Publish as usual). The approval is bound to the fields below and audited with the catalog serial."
                : "Marks this catalog entry as not to import. An admin can reset the decision later. Nothing is imported or published."}
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3 text-sm">
          <dl className="grid grid-cols-[9rem_1fr] gap-x-3 gap-y-1">
            <dt className="text-muted-foreground">Package</dt><dd className="font-mono text-xs break-all">{entry.package}</dd>
            <dt className="text-muted-foreground">Slug</dt><dd className="font-mono text-xs">{entry.slug}</dd>
            <dt className="text-muted-foreground">Family</dt><dd>{entry.family}</dd>
            <dt className="text-muted-foreground">Variant</dt><dd>{entry.variant}</dd>
            <dt className="text-muted-foreground">Stability</dt>
            <dd><Badge variant={preview ? "secondary" : "outline"}>{entry.stability}</Badge>{entry.deprecated ? <Badge variant="secondary" className="ml-2">deprecated</Badge> : null}</dd>
            <dt className="text-muted-foreground">Catalog serial</dt><dd className="font-mono text-xs">{status.serial}</dd>
            <dt className="text-muted-foreground">Trust hash</dt>
            <dd className="font-mono text-xs break-all" title="SHA-256 of the fields that decide what is imported: package, slug, family, variant, os-release, default user, rolling, minimum resources">{entry.trustHash}</dd>
          </dl>
          {!isReset && action === "approve" && preview && (
            <div className="flex items-start gap-2">
              <Checkbox id="tu-preview-ack" checked={ack} onCheckedChange={(v) => setAck(v === true)} />
              <Label htmlFor="tu-preview-ack">
                This entry is <b>preview</b>: runtime acceptance of its image is owed. I will smoke-test it before publishing.
              </Label>
            </div>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button variant={action === "approve" ? "default" : "destructive"} disabled={(!isReset && action === "approve" && preview && !ack) || run.isPending} onClick={() => run.mutate()}>
            {run.isPending ? "Working…" : title}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// The serial reset (design 6.3): return the site to an older verified catalog.
// The dialog confirms the stored high-water mark, names the target digest and
// takes a reason; the API fetches exactly that digest and re-verifies it.
function SerialResetDialog({ data, onClose }: { data: CatalogStatus; onClose: () => void }) {
  const qc = useQueryClient()
  const [target, setTarget] = useState("")
  const [reason, setReason] = useState("")
  const recovery = data.recovery!
  const run = useMutation({
    mutationFn: () =>
      apiFetch(`${BASE}/catalog/serial/reset`, {
        method: "POST",
        body: {
          highest: { serial: recovery.serial, digest: recovery.digest },
          confirmSerial: recovery.serial,
          digest: target.trim(),
          reason: reason.trim(),
        },
      }),
    onSuccess: () => {
      toast.success("The serial was reset to the verified catalog")
      onClose()
      void qc.invalidateQueries({ queryKey: ["tu-catalog"] })
    },
    onError: (e) => toast.error(errText(e)),
  })
  const ready = target.trim().startsWith("sha256:") && target.trim() !== recovery.digest && reason.trim().length > 0
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>Reset the catalog serial</DialogTitle>
          <DialogDescription>
            The site accepted the catalog serial {recovery.serial} ({recovery.digest.replace("sha256:", "").slice(0, 12)}). Return it
            to an older, immutable catalog: the API fetches exactly the digest you name, verifies it with the full policy (every rule
            except the downgrade refusal — that is the point) and retires the current digest, which is then refused from the pointer,
            a pin and a mirror. Approvals survive when their trust hash is unchanged. There is no way to raise the serial by hand.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3 text-sm">
          <dl className="grid grid-cols-[9rem_1fr] gap-x-3 gap-y-1">
            <dt className="text-muted-foreground">Stored serial</dt><dd className="font-mono text-xs">{recovery.serial}</dd>
            <dt className="text-muted-foreground">Stored digest</dt><dd className="font-mono text-xs break-all">{recovery.digest}</dd>
          </dl>
          <div className="space-y-1">
            <Label htmlFor="tu-serial-target">Target catalog digest (the immutable v1-&lt;serial&gt; to return to)</Label>
            <Input id="tu-serial-target" className="font-mono text-xs" placeholder="sha256:…" value={target} onChange={(e) => setTarget(e.target.value)} />
          </div>
          <div className="space-y-1">
            <Label htmlFor="tu-serial-reason">Reason (required, recorded with the reset and in the audit log)</Label>
            <Textarea id="tu-serial-reason" value={reason} onChange={(e) => setReason(e.target.value)} placeholder="e.g. the accepted catalog dropped a supported package" />
          </div>
          {run.error && (
            <Alert variant="destructive">
              <AlertTitle>The reset was refused</AlertTitle>
              <AlertDescription>{errText(run.error)}</AlertDescription>
            </Alert>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button variant="destructive" disabled={!ready || run.isPending} onClick={() => run.mutate()}>
            {run.isPending ? "Verifying…" : "Reset the serial"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}