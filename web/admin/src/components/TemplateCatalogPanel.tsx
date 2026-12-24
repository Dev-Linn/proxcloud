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

// The three air-gapped artifact files of the upload (design 6.5): each field is
// the file's exact bytes base64; the bounds match the backend's decoded limits
// (catalog_document.go / catalog_store.go) so a too-big file is refused here,
// before any POST.
const UPLOAD_FIELDS = [
  { key: "catalog", label: "catalog.json", limit: 256 * 1024, produce: "oras pull ghcr.io/mutex-solutions/proxcloud-vm-catalog:v1-<serial>" },
  { key: "manifest", label: "manifest.json", limit: 64 * 1024, produce: "oras manifest fetch ghcr.io/mutex-solutions/proxcloud-vm-catalog@sha256:<digest>" },
  { key: "bundle", label: "bundle.json", limit: 64 * 1024, produce: "oras pull ghcr.io/mutex-solutions/proxcloud-vm-catalog:v1-<serial>-bundle" },
] as const

type UploadChoice = { catalog: File; manifest: File; bundle: File }

const b64 = (f: File) =>
  new Promise<string>((resolve, reject) => {
    const r = new FileReader()
    r.onload = () => resolve(String(r.result).split(",")[1])
    r.onerror = () => reject(new Error(`Could not read ${f.name}`))
    r.readAsDataURL(f)
  })

// uploadBody base64-encodes the three files, refusing any over the backend's
// decoded bound (the same check the API runs after decoding).
async function uploadBody(c: UploadChoice): Promise<Record<string, string>> {
  for (const f of UPLOAD_FIELDS) {
    const file = c[f.key]
    if (file.size === 0 || file.size > f.limit) {
      throw new Error(`${f.label} must be between 1 byte and ${f.limit / 1024} KiB (the server refuses anything larger).`)
    }
  }
  const out: Record<string, string> = {}
  for (const f of UPLOAD_FIELDS) out[f.key] = await b64(c[f.key])
  return out
}

// UploadFileInputs — the three artifact files with the oras command that
// produces each (docs/template-updates.md §2a); shared by the upload dialog
// and the serial reset's "use uploaded files" section.
function UploadFileInputs({ id, files, onFiles, idPrefix }: {
  id: string
  files: Partial<Record<"catalog" | "manifest" | "bundle", File | undefined>>
  onFiles: (f: "catalog" | "manifest" | "bundle", file: File | undefined) => void
  idPrefix: string
}) {
  return (
    <div className="grid gap-2" role="group" aria-labelledby={id}>
      <p id={id} className="text-xs text-muted-foreground">
        On a connected machine, export the catalog the registry names <code>v1-&lt;serial&gt;</code>:
      </p>
      <ul className="space-y-1 text-xs text-muted-foreground">
        {UPLOAD_FIELDS.map((f) => (
          <li key={f.key}>
            <b>{f.label}</b>: <code className="break-all">{f.produce}</code>
          </li>
        ))}
      </ul>
      {UPLOAD_FIELDS.map((f) => (
        <div key={f.key} className="space-y-1">
          {/* The label alone does not name the input (its "Choose file" button does);
              the aria-label carries the visible label text (WCAG 2.5.3) and the bound. */}
          <Label htmlFor={`${idPrefix}-${f.key}`}>{f.label} (max {f.limit / 1024} KiB)</Label>
          <Input
            id={`${idPrefix}-${f.key}`}
            type="file"
            aria-label={`${f.label} (max ${f.limit / 1024} KiB) file`}
            className="h-auto py-1 text-xs"
            onChange={(e) => onFiles(f.key, e.target.files?.[0])}
          />
          {files[f.key] ? (
            <p className="text-xs text-muted-foreground">{files[f.key]!.name} · {(files[f.key]!.size / 1024).toFixed(1)} KiB</p>
          ) : null}
        </div>
      ))}
    </div>
  )
}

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

const errText = (e: unknown) => (e instanceof ApiError ? `${e.message}${e.details?.code && e.details.code !== "permission_missing" ? ` (${e.details.code})` : ""}` : e instanceof Error ? e.message : String(e))

export function TemplateCatalogPanel({ data, loading, error, canManage }: { data?: CatalogStatus; loading: boolean; error: unknown; canManage?: boolean }) {
  const [decision, setDecision] = useState<{ entry: CatalogEntry; action: "approve" | "reject" | "reset" } | null>(null)
  const [serialReset, setSerialReset] = useState(false)
  const [uploadOpen, setUploadOpen] = useState(false)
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
            {data.source === "uploaded" && data.lastUpload ? (
              <span className="text-muted-foreground">
                {" "}· uploaded {fmtDateTime(data.lastUpload.at)} by {data.lastUpload.actor}
              </span>
            ) : null}
            {data.registry ? <span className="text-muted-foreground"> · registry {data.registry}</span> : null}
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
          {canManage && data.mode !== "off" ? (
            <Button size="sm" variant="outline" onClick={() => setUploadOpen(true)} title="Upload the catalog files on an air-gapped site (verified offline)">
              Upload catalog…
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
        {data.refusedCandidate ? (
          <Alert variant="destructive">
            <AlertTitle>Refused catalog, possibly a rollback or tampering ({data.refusedCandidate.code})</AlertTitle>
            <AlertDescription>
              <p>
                {data.refusedCandidate.actor} supplied catalog serial {data.refusedCandidate.serial} (
                {data.refusedCandidate.digest.replace("sha256:", "").slice(0, 12)}) on {fmtDateTime(data.refusedCandidate.at)}. It{" "}
                {data.refusedCandidate.code === "catalog_equivocation"
                  ? "carries the serial of the stored catalog with other contents"
                  : "is older than the catalog this site already accepted"}
                , so nothing changed. Check where the files came from. This notice goes away when an upload or a serial reset is
                accepted, or a newer catalog arrives from the registry
                {data.mode === "pinned" ? "" : "; uploading the current catalog again is enough"}.
              </p>
            </AlertDescription>
          </Alert>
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
      {uploadOpen && <CatalogUploadDialog onClose={() => setUploadOpen(false)} />}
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

// The air-gapped upload (design 6.5, v0.15.3): the three artifact files are
// verified OFFLINE against the same policy as a fetch. A refusal closes the
// dialog like the entry decisions (the refusal's toast keeps the code) and the
// catalog query is refreshed either way. Double-submit is guarded by the
// mutation's pending state.
function CatalogUploadDialog({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const [files, setFiles] = useState<Partial<Record<"catalog" | "manifest" | "bundle", File>>>({})
  const [local, setLocal] = useState<string | null>(null)
  const run = useMutation({
    mutationFn: async () => {
      const missing = UPLOAD_FIELDS.filter((f) => !files[f.key])
      if (missing.length) throw new Error(`Choose ${missing.map((f) => f.label).join(", ")}.`)
      return apiFetch<{ serial: string; digest: string }>(`${BASE}/catalog/upload`, { method: "POST", body: await uploadBody(files as UploadChoice) })
    },
    onSuccess: (r) => {
      toast.success(`Catalog serial ${r.serial} accepted (verified offline)`)
      void qc.invalidateQueries({ queryKey: ["tu-catalog"] })
      onClose()
    },
    onError: (e) => {
      toast.error(errText(e))
      void qc.invalidateQueries({ queryKey: ["tu-catalog"] })
      if (e instanceof ApiError) onClose() // a server refusal: like the decisions, no stale retry
    },
  })
  const ready = UPLOAD_FIELDS.every((f) => files[f.key])
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>Upload a catalog</DialogTitle>
          <DialogDescription>
            For an air-gapped site: the three catalog artifact files, verified <b>offline</b> with the embedded
            trusted root (no registry request at all) under the same identity policy and serial rules as a fetched
            catalog, and audited. A refusal names its code and changes nothing; a signed catalog that reuses the
            stored serial, or in follow mode is older than the stored one, also leaves a notice on this panel. On a pinned site the upload must be the configured pin — moving a pinned site is
            the serial reset's job.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3 text-sm">
          <UploadFileInputs id="tu-upload-files" idPrefix="tu-upload" files={files} onFiles={(k, f) => { setLocal(null); setFiles((s) => ({ ...s, [k]: f })) }} />
          {(local ?? (run.error ? errText(run.error) : null)) && (
            <Alert variant="destructive">
              <AlertTitle>The upload was not sent</AlertTitle>
              <AlertDescription>{local ?? errText(run.error)}</AlertDescription>
            </Alert>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>Cancel</Button>
          <Button
            disabled={!ready || run.isPending}
            onClick={() => {
              setLocal(null)
              // Client-side bounds check before any POST (mirrors uploadBody).
              const big = UPLOAD_FIELDS.find((f) => files[f.key] && (files[f.key]!.size === 0 || files[f.key]!.size > f.limit))
              if (big) {
                setLocal(`${big.label} must be between 1 byte and ${big.limit / 1024} KiB (the server refuses anything larger).`)
                return
              }
              run.mutate()
            }}
          >
            {run.isPending ? "Verifying…" : "Upload catalog"}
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
  const [useUpload, setUseUpload] = useState(false)
  const [files, setFiles] = useState<Partial<Record<"catalog" | "manifest" | "bundle", File>>>({})
  const recovery = data.recovery!
  const run = useMutation({
    mutationFn: async () =>
      apiFetch(`${BASE}/catalog/serial/reset`, {
        method: "POST",
        body: {
          highest: { serial: recovery.serial, digest: recovery.digest },
          confirmSerial: recovery.serial,
          digest: target.trim(),
          reason: reason.trim(),
          // An uploaded target (design 6.5): the three files instead of a fetch;
          // the digest above must be the digest of the uploaded manifest.json.
          ...(useUpload ? { ...(await uploadBody(files as UploadChoice)) } : {}),
        },
      }),
    onSuccess: () => {
      toast.success("The serial was reset to the verified catalog")
      onClose()
      void qc.invalidateQueries({ queryKey: ["tu-catalog"] })
    },
    onError: (e) => {
      toast.error(errText(e))
      void qc.invalidateQueries({ queryKey: ["tu-catalog"] }) // the refusal can have raised the panel's alarm
    },
  })
  const ready =
    target.trim().startsWith("sha256:") && target.trim() !== recovery.digest && reason.trim().length > 0 && (!useUpload || UPLOAD_FIELDS.every((f) => files[f.key]))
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
        {/* The optional upload section makes this dialog tall: scroll the body, keep the footer in view. */}
        <div className="max-h-[60vh] space-y-3 overflow-y-auto pr-1 text-sm">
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
          <div className="flex items-start gap-2">
            <Checkbox id="tu-serial-use-upload" checked={useUpload} onCheckedChange={(v) => setUseUpload(v === true)} />
            <Label htmlFor="tu-serial-use-upload">
              Use uploaded files (air-gapped site): supply the target's catalog.json, manifest.json and bundle.json
              instead of fetching the digest. The target digest must equal the digest of the uploaded manifest.json.
            </Label>
          </div>
          {useUpload && <UploadFileInputs id="tu-reset-files" idPrefix="tu-reset" files={files} onFiles={(k, f) => setFiles((s) => ({ ...s, [k]: f }))} />}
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