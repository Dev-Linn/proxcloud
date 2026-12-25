// TLS certificates of a project, which the tls and https listeners of its load balancers present (backend:
// internal/platform/project/cloud_lb_certs.go). A certificate is uploaded as a PEM chain and its PEM key; the
// key is stored encrypted and no call returns it. New content keeps the certificate's id, so no listener is edited; the
// page then says for each load balancer whether its appliances were seen with it.
import { useId, useMemo, useRef, useState } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import type { ColumnDef } from "@tanstack/react-table"
import { toast } from "sonner"
import { Plus, RefreshCw, Replace, ShieldCheck, Trash2 } from "lucide-react"
import { PageHeader } from "@/components/layout/PageHeader"
import { DataTable, sortableHeader } from "@/components/data-table"
import { EmptyState } from "@/components/empty-state"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Textarea } from "@/components/ui/textarea"
import { ApiError, apiFetch } from "@/lib/api"
import { fmtDate } from "@/lib/format"
import { useProjectId } from "@/lib/hooks"

// A load balancer that names the certificate, and what was seen of it there.
export type CertificatePlace = { kind: string; ref: string; name: string; state: "WAITING" | "UPDATING" | "CURRENT" | "PARTIAL" | "BEHIND"; reason?: string }

export type LBCertificate = {
  id: string; name: string; createdAt?: string
  subject: string; issuer: string; dnsNames: string[]; notBefore: string; notAfter: string
  fingerprint: string; keyType: string; chainLength: number
  usedBy: string[]; warnings?: string[]
  generation?: number
  places?: CertificatePlace[]
}

// Nothing is said of a load balancer that serves the certificate as it is now. A place says what was confirmed, not more:
// another change of the load balancer that waits holds it back too, and the reason names what it is.
const PLACE_TEXT: Record<CertificatePlace["state"], string> = {
  WAITING: "Waits for the certificate", UPDATING: "Being loaded", CURRENT: "", PARTIAL: "Confirmed on some appliances", BEHIND: "Not confirmed",
}

export const certificatesKey = (pid: string) => ["lb-certificates", pid]
export const fetchCertificates = (pid: string) => apiFetch<LBCertificate[]>(`/project/${pid}/certificates`)

// What a certificate's dates mean today: "" while it has more than 30 days left.
export function certificateExpiry(c: Pick<LBCertificate, "notAfter" | "notBefore">, now = Date.now()): { kind: "error" | "warn" | ""; text: string } {
  const days = Math.floor((new Date(c.notAfter).getTime() - now) / 86_400_000)
  if (days < 0) return { kind: "error", text: "Expired" }
  if (new Date(c.notBefore).getTime() > now) return { kind: "warn", text: "Not valid yet" }
  if (days <= 30) return { kind: "warn", text: days === 0 ? "Expires today" : `Expires in ${days} day${days === 1 ? "" : "s"}` }
  return { kind: "", text: "" }
}

export function ExpiryNote({ cert }: { cert: Pick<LBCertificate, "notAfter" | "notBefore"> }) {
  const e = certificateExpiry(cert)
  if (!e.kind) return null
  return <span className={e.kind === "error" ? "text-xs font-medium text-destructive" : "text-xs font-medium text-warning-text"}>{e.text}</span>
}

export default function CertificatesPage() {
  const pid = useProjectId()
  const qc = useQueryClient()
  const nameId = useId(), chainId = useId(), keyId = useId()
  const certs = useQuery({ queryKey: certificatesKey(pid), queryFn: () => fetchCertificates(pid), enabled: !!pid,
    refetchInterval: (q) => { // often while something is on its way, seldom for what may stay as it is for long
      const states = q.state.data?.flatMap((c) => c.places?.map((p) => p.state) ?? []) ?? []
      return states.includes("UPDATING") ? 5000 : states.some((s) => s !== "CURRENT") ? 30_000 : false
    } })
  const invalidate = () => void qc.invalidateQueries({ queryKey: certificatesKey(pid) })

  const [open, setOpen] = useState(false)
  const [name, setName] = useState("")
  const [chain, setChain] = useState("")
  const [key, setKey] = useState("")
  const [toDelete, setToDelete] = useState<LBCertificate | null>(null)
  // The certificate that gets new content; the names the API said it would lose, of which generation, and the consent to that.
  const [toReplace, setToReplace] = useState<LBCertificate | null>(null)
  const [lost, setLost] = useState<{ names: string[]; generation?: number }>({ names: [] })
  const [acceptLost, setAcceptLost] = useState(false)
  // One turn is one dialog with one input: an answer to an earlier one changes nothing here.
  const turn = useRef(0)
  const forget = () => { turn.current++; setLost({ names: [] }); setAcceptLost(false) }
  const close = () => { setOpen(false); setToReplace(null); setName(""); setChain(""); setKey(""); forget() }

  const upload = useMutation({
    mutationFn: ({ target }: { turn: number; target: LBCertificate | null }) => target
      ? apiFetch<LBCertificate>(`/project/${pid}/certificates/${target.id}`, { method: "PUT", body: { certificate: chain, privateKey: key, ...(acceptLost ? { acceptLostNames: true, generation: lost.generation } : {}) } })
      : apiFetch<LBCertificate>(`/project/${pid}/certificates`, { method: "POST", body: { name: name.trim(), certificate: chain, privateKey: key } }),
    onSuccess: (c, asked) => {
      if (!asked.target) toast.success(`Certificate ${c.name} uploaded`)
      else if (c.generation && c.fingerprint === asked.target.fingerprint && c.generation === asked.target.generation)
        toast.success(`Certificate ${c.name} has these files already. Its load balancers are checked again`)
      else toast.success(`Certificate ${c.name} replaced`)
      for (const w of c.warnings ?? []) toast.warning(w)
      if (asked.turn === turn.current) close()
      invalidate()
    },
    onError: (e: Error, asked) => {
      const d = e instanceof ApiError ? (e.details as { lostNames?: string[]; generation?: number } | undefined) : undefined
      if (!d?.lostNames?.length) toast.error(e.message)
      else if (asked.turn === turn.current) { // also when the certificate changed meanwhile: the list is a new one to agree to
        setLost({ names: d.lostNames, generation: d.generation })
        setAcceptLost(false)
      }
    },
  })
  const del = useMutation({
    mutationFn: (c: LBCertificate) => apiFetch(`/project/${pid}/certificates/${c.id}`, { method: "DELETE" }),
    onSuccess: () => { toast.success("Certificate deleted"); setToDelete(null); invalidate() },
    onError: (e: Error) => { toast.error(e.message); setToDelete(null) },
  })
  const readFile = (e: React.ChangeEvent<HTMLInputElement>, set: (v: string) => void) => {
    const f = e.target.files?.[0]
    if (f) void f.text().then((v) => { set(v); forget() })
  }

  const columns = useMemo<ColumnDef<LBCertificate, any>[]>(
    () => [
      { id: "name", accessorFn: (c) => c.name, header: sortableHeader("Name"), cell: ({ getValue }) => <span className="font-medium">{getValue()}</span> },
      {
        id: "names", accessorFn: (c) => c.dnsNames.join(", "), header: "Valid for",
        cell: ({ row }) => <span className="text-sm">{row.original.dnsNames.length ? row.original.dnsNames.join(", ") : <span className="text-muted-foreground">No name ({row.original.subject})</span>}</span>,
      },
      {
        id: "expires", accessorFn: (c) => c.notAfter, header: sortableHeader("Expires"),
        cell: ({ row }) => <div className="grid"><span className="text-sm">{fmtDate(row.original.notAfter)}</span><ExpiryNote cert={row.original} /></div>,
      },
      { id: "key", accessorFn: (c) => c.keyType, header: "Key", cell: ({ getValue }) => <span className="text-sm text-muted-foreground">{getValue()}</span> },
      {
        id: "fingerprint", accessorFn: (c) => c.fingerprint, header: "SHA-256 fingerprint",
        cell: ({ getValue }) => <span className="font-mono text-xs" title={getValue()}>{String(getValue()).slice(0, 16)}…</span>,
      },
      {
        id: "usedBy", accessorFn: (c) => c.usedBy.join(", "), header: "Used by",
        cell: ({ row }) => {
          const { places, usedBy } = row.original
          if (!usedBy.length) return <span className="text-sm text-muted-foreground">No listener</span>
          return (
            <div className="grid gap-1 text-sm">
              {(places ?? usedBy.map((name): CertificatePlace => ({ kind: "load-balancer", ref: name, name, state: "CURRENT" }))).map((p) => (
                <div key={p.ref}>
                  <span className="text-muted-foreground">{p.name}</span>
                  {PLACE_TEXT[p.state] && <span className="ml-2 text-xs font-medium text-warning-text">{PLACE_TEXT[p.state]}</span>}
                  {p.reason && <p className="text-xs text-muted-foreground">{p.reason}</p>}
                </div>
              ))}
            </div>
          )
        },
      },
      {
        id: "actions", header: () => null, enableSorting: false, meta: { width: "w-52" },
        cell: ({ row }) => (
          <div className="flex justify-end">
            <Button variant="ghost" size="sm" onClick={() => setToReplace(row.original)} aria-label={`Replace certificate ${row.original.name}`}>
              <Replace aria-hidden="true" /> Replace
            </Button>
            <Button variant="ghost" size="sm" onClick={() => setToDelete(row.original)} aria-label={`Delete certificate ${row.original.name}`}>
              <Trash2 aria-hidden="true" /> Delete
            </Button>
          </div>
        ),
      },
    ],
    [],
  )

  return (
    <>
      <PageHeader
        title="Certificates"
        eyebrow="Network"
        description="TLS certificates for the TLS and HTTPS listeners of your load balancers."
        actions={
          <>
            <Button variant="outline" size="sm" onClick={() => void certs.refetch()} disabled={certs.isFetching} aria-label="Refresh">
              <RefreshCw className={certs.isFetching ? "size-4 animate-spin" : "size-4"} />
            </Button>
            <Button size="sm" onClick={() => setOpen(true)}><Plus className="size-4" /> Upload certificate</Button>
          </>
        }
      />
      {certs.data && certs.data.length === 0 ? (
        <EmptyState icon={ShieldCheck} title="No certificates" hint="Upload a certificate and its key, then name it on a TLS or HTTPS listener of a load balancer." />
      ) : (
        <DataTable columns={columns} data={certs.data ?? []} isLoading={certs.isLoading} error={certs.error as Error | null} pagination={false} />
      )}
      <p className="mt-4 text-xs text-muted-foreground" data-testid="cert-replace-note">
        Nothing renews an uploaded certificate for you. Before one expires, choose Replace and upload the new one: every listener that uses it
        gets it by itself, without closing open connections.
      </p>

      <Dialog open={open || !!toReplace} onOpenChange={(o) => !o && close()}>
        <DialogContent className="sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{toReplace ? `Replace certificate ${toReplace.name}` : "Upload certificate"}</DialogTitle>
            <DialogDescription>
              {toReplace && "The listeners that use it stay as they are and get the new one within a minute or two. "}
              PEM text. The private key is stored encrypted, goes only to your load balancers, and is never shown again: keep your own copy.
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-3">
            {!toReplace && (
              <div className="grid gap-1">
                <Label htmlFor={nameId}>Name</Label>
                <Input id={nameId} value={name} maxLength={32} onChange={(e) => setName(e.target.value)} placeholder="shop" />
                <p className="text-xs text-muted-foreground">Lowercase letters, digits and dashes.</p>
              </div>
            )}
            <div className="grid gap-1">
              <Label htmlFor={chainId}>Certificate chain</Label>
              <Textarea id={chainId} rows={6} className="font-mono text-xs" value={chain} onChange={(e) => { setChain(e.target.value); forget() }}
                placeholder={"-----BEGIN CERTIFICATE-----\n(your server's certificate)\n-----END CERTIFICATE-----\n-----BEGIN CERTIFICATE-----\n(the intermediate that signed it)\n-----END CERTIFICATE-----"} />
              <Input type="file" accept=".pem,.crt,.cer,.txt" aria-label="Certificate chain file" onChange={(e) => readFile(e, setChain)} />
              <p className="text-xs text-muted-foreground">Your server's certificate first, then each intermediate (fullchain.pem). At most 5 certificates.</p>
            </div>
            <div className="grid gap-1">
              <Label htmlFor={keyId}>Private key</Label>
              <Textarea id={keyId} rows={4} className="font-mono text-xs" value={key} onChange={(e) => { setKey(e.target.value); forget() }} placeholder={"-----BEGIN PRIVATE KEY-----\n…\n-----END PRIVATE KEY-----"} />
              <Input type="file" accept=".pem,.key,.txt" aria-label="Private key file" onChange={(e) => readFile(e, setKey)} />
              <p className="text-xs text-muted-foreground">RSA of 2048 bits or more, or ECDSA P-256 or P-384, without a passphrase.</p>
            </div>
            {lost.names.length > 0 && (
              <div className="grid gap-2 border border-warning bg-warning/10 p-3 text-sm text-warning-text" role="alert">
                <p>The new certificate is not valid for {lost.names.join(", ")}. Clients that ask for a name it does not have refuse the connection.</p>
                <Label className="flex items-center gap-2">
                  <Checkbox checked={acceptLost} onCheckedChange={(v) => setAcceptLost(v === true)} /> Replace it all the same
                </Label>
              </div>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={close}>Cancel</Button>
            <Button onClick={() => upload.mutate({ turn: turn.current, target: toReplace })} disabled={(!toReplace && !name.trim()) || !chain.trim() || !key.trim() || (lost.names.length > 0 && !acceptLost) || upload.isPending}>
              {upload.isPending ? "Uploading…" : toReplace ? "Replace" : "Upload"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={!!toDelete} onOpenChange={(o) => !o && setToDelete(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete certificate</DialogTitle>
            <DialogDescription>
              Delete "{toDelete?.name}" and its private key? A certificate that a listener still uses is not deleted.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setToDelete(null)}>Cancel</Button>
            <Button variant="destructive" onClick={() => toDelete && del.mutate(toDelete)} disabled={del.isPending}>{del.isPending ? "Deleting…" : "Delete"}</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
