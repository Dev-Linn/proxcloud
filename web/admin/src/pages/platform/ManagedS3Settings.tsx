// ManagedS3Settings.tsx — controlled form for the managed S3 settings (v0.16.0). Wired into the platform install settings
// (InstallSteps.tsx SettingsStep): the parent owns the value, shows the problems and decides when to save. No credentials
// and no API call here.
import { useState } from "react"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { fmtDate } from "@/lib/format"
import { INTERNAL_STORE_NOTE, NO_OFF_HOST_COPY, SWITCH_OFF_LOCKED, TENANT_STORE_NOTE, TLS_MODES, TLS_MODE_LABEL, s3Host, type ManagedS3Form, type OperatorCertView, type S3Problem, type S3TLSMode } from "./managedS3Form"

function Field({ id, label, hint, problems, value, onChange, readOnly, inputMode, placeholder }: {
  id: string; label: string; hint?: string; problems: S3Problem[]; value: string; onChange: (v: string) => void
  readOnly?: boolean; inputMode?: "numeric" | "text"; placeholder?: string
}) {
  const problem = problems.find((p) => p.field === id)
  const describedBy = [hint ? `${id}-hint` : "", problem ? `${id}-error` : ""].filter(Boolean).join(" ") || undefined
  return (
    <div className="grid content-start gap-1.5">
      <Label htmlFor={id}>{label}</Label>
      <Input id={id} className="font-mono" autoComplete="off" spellCheck={false} inputMode={inputMode} placeholder={placeholder} value={value} readOnly={readOnly}
        aria-readonly={readOnly || undefined} aria-invalid={problem ? true : undefined} aria-describedby={describedBy} onChange={(e) => onChange(e.target.value)} />
      {hint ? <p id={`${id}-hint`} className="text-xs text-muted-foreground">{hint}</p> : null}
      {problem ? <p id={`${id}-error`} role="alert" className="text-xs text-destructive">{problem.message}</p> : null}
    </div>
  )
}

export function ManagedS3Settings({ value, onChange, site, free = false, heldBy, tooEarly, problems = [], readOnly = false, storedCert, caSum, tokenStored, onToken, onCert, onDownloadCA }: {
  value: ManagedS3Form; onChange: (v: ManagedS3Form) => void; site: string; problems?: S3Problem[]; readOnly?: boolean
  // free: no run built the stored pair, so it can be switched off and changed; else heldBy is what the server says holds it.
  free?: boolean; heldBy?: string[]
  tooEarly?: string // why the stores cannot be switched on yet: the installed release has none
  // The stored certificate for s3-gateway (what it says, never its key), the recorded internal CA sum and whether a
  // Cloudflare token is stored. None of them are form state: token and certificate upload are separate write-only
  // actions the parent supplies (onToken, onCert, onDownloadCA), never part of the settings save.
  storedCert?: OperatorCertView; caSum?: string; tokenStored?: boolean
  onToken?: (token: string) => Promise<void>; onCert?: (certificate: string, privateKey: string) => Promise<void>; onDownloadCA?: () => void
}) {
  const set = (p: Partial<ManagedS3Form>) => onChange({ ...value, ...p })
  const host = site.trim() ? s3Host(site) : "s3.<site>"
  // A stored pair that a run built, or may have, cannot be switched off here, and no box can stand in for the approval
  // it needs. One that no run built (free) can.
  const locked = value.stored?.enabled === true && !free
  const hint = locked ? [SWITCH_OFF_LOCKED, heldBy?.length ? `Recorded: ${heldBy.join("; ")}.` : ""].filter(Boolean).join(" ") : value.enabled ? undefined : tooEarly
  const enabledProblem = problems.find((p) => p.field === "s3-enabled")
  const siteProblem = problems.find((p) => p.field === "s3-site")
  const describedBy = [hint ? "s3-enabled-hint" : "", enabledProblem ? "s3-enabled-error" : ""].filter(Boolean).join(" ") || undefined
  return (
    <form className="grid gap-6" aria-label="Managed S3 settings" onSubmit={(e) => e.preventDefault()}>
      <fieldset className="grid gap-3" disabled={readOnly}>
        <legend className="border-b pb-1 text-sm font-semibold">Managed S3</legend>
        <span className="flex items-center gap-2">
          <Checkbox id="s3-enabled" checked={value.enabled} disabled={readOnly || !!hint} aria-describedby={describedBy} aria-invalid={enabledProblem ? true : undefined}
            onCheckedChange={(on) => set({ enabled: on === true })} />
          <Label htmlFor="s3-enabled" className="font-normal">Enable the tenant and internal stores together</Label>
        </span>
        {hint ? <p id="s3-enabled-hint" className="text-xs text-muted-foreground">{hint}</p> : null}
        {enabledProblem ? <p id="s3-enabled-error" role="alert" className="text-xs text-destructive">{enabledProblem.message}</p> : null}
      </fieldset>

      <Alert role="note" aria-label="No copy outside the host">
        <AlertTitle>No copy outside the host</AlertTitle>
        <AlertDescription>{NO_OFF_HOST_COPY}</AlertDescription>
      </Alert>

      <fieldset className="grid gap-3" disabled={readOnly || !value.enabled}>
        <legend className="border-b pb-1 text-sm font-semibold">Tenant store</legend>
        <p className="text-sm text-muted-foreground">{TENANT_STORE_NOTE}</p>
        <Field id="s3-tenant-size" label="Size (GiB)" inputMode="numeric" value={value.tenantSizeGiB} onChange={(v) => set({ tenantSizeGiB: v })} readOnly={readOnly} problems={problems}
          hint="Whole GiB, 1 to 65536. Defaults to 100." />
      </fieldset>

      <fieldset className="grid gap-3" disabled={readOnly || !value.enabled}>
        <legend className="border-b pb-1 text-sm font-semibold">Internal store</legend>
        <p className="text-sm text-muted-foreground">{INTERNAL_STORE_NOTE}</p>
        <Field id="s3-internal-capacity" label="Capacity (GiB)" inputMode="numeric" value={value.internalCapacityGiB} onChange={(v) => set({ internalCapacityGiB: v })} readOnly={readOnly} problems={problems}
          hint="Whole GiB, 1 to 65536. No default: choose it." />
      </fieldset>

      <fieldset className="grid min-w-0 gap-3" disabled={readOnly || !value.enabled}>
        <legend className="border-b pb-1 text-sm font-semibold">Storage and gateway</legend>
        <Field id="s3-profile" label="Storage profile (both stores)" value={value.storageProfile} onChange={(v) => set({ storageProfile: v })} readOnly={readOnly} problems={problems}
          hint='Only "std" is supported.' />
        {value.stored?.host && value.stored.host !== host ? (
          <p className="text-sm wrap-anywhere">Stored hostname: <span className="font-mono">{value.stored.host}</span>. Site hostname: <span className="font-mono">{host}</span>.</p>
        ) : (
          <p className="text-sm wrap-anywhere">Tenants use path-style URLs such as <span className="font-mono">https://{host}/&lt;bucket&gt;</span>. The site domain determines the hostname.</p>
        )}
        {siteProblem ? <p id="s3-site-error" role="alert" className="text-xs text-destructive-text">{siteProblem.message}</p> : null}
        <div className="grid gap-4 sm:grid-cols-2">
          <Field id="s3-gateway" label="Gateway address (IPv4)" placeholder="192.0.2.40" value={value.gatewayIP} onChange={(v) => set({ gatewayIP: v })} readOnly={readOnly} problems={problems}
            hint="The address the DNS name s3.<site> points to." />
          <Field id="s3-tls" label="TLS Secret" placeholder="s3-gateway-tls" value={value.tlsSecret} onChange={(v) => set({ tlsSecret: v })} readOnly={readOnly} problems={problems}
            hint="The gateway's TLS Secret name. Leave it empty for the platform's fixed s3-gateway-tls. Certificates and keys are never entered here." />
        </div>
      </fieldset>

      <fieldset className="grid min-w-0 gap-3" disabled={!value.enabled}>
        <legend className="border-b pb-1 text-sm font-semibold wrap-anywhere">Gateway certificate</legend>
        <CertificateSource value={value} set={set} host={host} readOnly={readOnly} problems={problems}
          storedCert={storedCert} caSum={caSum} tokenStored={tokenStored} onToken={onToken} onCert={onCert} onDownloadCA={onDownloadCA} />
      </fieldset>
    </form>
  )
}

// CertificateSource is the certificate source of the gateway: the mode select and what it needs. The Cloudflare
// token and the certificate upload are separate write-only actions against their own endpoints: they go through the
// parent's actions (never the form state or the settings save).
function CertificateSource({ value, set, host, readOnly, problems, storedCert, caSum, tokenStored, onToken, onCert, onDownloadCA }: {
  value: ManagedS3Form; set: (p: Partial<ManagedS3Form>) => void; host: string; readOnly: boolean; problems: S3Problem[]
  storedCert?: OperatorCertView; caSum?: string; tokenStored?: boolean
  onToken?: (token: string) => Promise<void>; onCert?: (certificate: string, privateKey: string) => Promise<void>; onDownloadCA?: () => void
}) {
  const modeProblem = problems.find((p) => p.field === "s3-tls-mode")
  const describedBy = ["s3-tls-mode-hint", modeProblem ? "s3-tls-mode-error" : ""].filter(Boolean).join(" ")
  const emailProblem = problems.find((p) => p.field === "s3-acme-email")
  return (
    <>
      <div className="grid min-w-0 content-start gap-1.5">
        <Label htmlFor="s3-tls-mode">Certificate source</Label>
        <Select value={value.tlsMode} disabled={readOnly} onValueChange={(v) => set({ tlsMode: v as S3TLSMode })}>
          <SelectTrigger id="s3-tls-mode" className="w-full min-w-0 max-w-full" aria-invalid={modeProblem ? true : undefined} aria-describedby={describedBy}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {TLS_MODES.map((m) => <SelectItem key={m} value={m}>{TLS_MODE_LABEL[m]}</SelectItem>)}
          </SelectContent>
        </Select>
        <p id="s3-tls-mode-hint" className="text-xs wrap-anywhere text-muted-foreground">
          internal: the platform mints its own CA and serving certificate. upload: your own certificate for {host}. acme-dns-cloudflare: Let&apos;s Encrypt
          by DNS-01 (Cloudflare). acme-http is not offered: the gateway address is a private pool address and the gateway has no port 80, so only DNS-01 works for ACME.
        </p>
        {modeProblem ? <p id="s3-tls-mode-error" role="alert" className="text-xs text-destructive">{modeProblem.message}</p> : null}
      </div>
      {value.tlsMode === "acme-dns-cloudflare" ? (
        <>
          <div className="grid content-start gap-1.5">
            <Label htmlFor="s3-acme-email">Contact email</Label>
            <Input id="s3-acme-email" type="email" autoComplete="off" spellCheck={false} placeholder="ops@example.org" value={value.acmeEmail} readOnly={readOnly}
              aria-invalid={emailProblem ? true : undefined} aria-describedby={emailProblem ? "s3-acme-email-hint s3-acme-email-error" : "s3-acme-email-hint"}
              onChange={(e) => set({ acmeEmail: e.target.value })} />
            <p id="s3-acme-email-hint" className="text-xs text-muted-foreground">The ACME account&apos;s contact email address.</p>
            {emailProblem ? <p id="s3-acme-email-error" role="alert" className="text-xs text-destructive">{emailProblem.message}</p> : null}
          </div>
          <WriteOnlyToken stored={tokenStored} readOnly={readOnly} onToken={onToken} />
        </>
      ) : null}
      {value.tlsMode === "upload" ? (
        <div className="grid gap-2">
          <p className="text-sm wrap-anywhere">Upload the certificate and key for <span className="font-mono">{host}</span> under Certificates: the next apply writes them into the gateway&apos;s TLS Secret.</p>
          <p className="text-sm" aria-label="Stored gateway certificate">
            {storedCert
              ? <>Stored: <span className="font-mono">{storedCert.dnsNames.join(", ")}</span>, issued by {storedCert.issuer}, valid until {fmtDate(storedCert.notAfter)}. Fingerprint <span className="font-mono">{storedCert.fingerprint.slice(0, 16)}</span>.</>
              : "No gateway certificate is stored yet."}
          </p>
          <CertificateUpload readOnly={readOnly} onCert={onCert} />
        </div>
      ) : null}
      {value.tlsMode === "internal" ? (
        <div className="grid gap-2">
          <p className="text-sm wrap-anywhere">The platform mints a self-signed CA and a serving certificate for the gateway host. Every client of <span className="font-mono">https://{host}</span> must trust this CA.</p>
          <p className="text-sm wrap-anywhere" aria-label="Internal CA">CA certificate sha256: <span className="font-mono break-all">{caSum ? caSum.slice(0, 12) : "not recorded yet"}</span>. Returning to internal after another mode mints a new CA: clients that pinned the old one must re-import.</p>
          <div className="flex min-w-0 flex-wrap items-center gap-3">
            <Button type="button" variant="outline" disabled={!caSum || !onDownloadCA} onClick={() => onDownloadCA?.()}>Download CA</Button>
            <span className="min-w-0 text-xs wrap-anywhere text-muted-foreground">The CA certificate (PEM), public. Offer it to every client of https://{host}.</span>
          </div>
        </div>
      ) : null}
    </>
  )
}

// WriteOnlyToken is the Cloudflare API token (PUT …/store-acme-token): sent once, cleared after, never in form state.
function WriteOnlyToken({ stored, readOnly, onToken }: { stored?: boolean; readOnly: boolean; onToken?: (token: string) => Promise<void> }) {
  const [token, setToken] = useState("")
  const [sending, setSending] = useState(false)
  const send = async () => {
    if (!onToken || !token.trim()) return
    setSending(true)
    try {
      await onToken(token.trim())
      setToken("")
    } catch {
      // The caller reported the refusal; keep the input for a correction.
    } finally {
      setSending(false)
    }
  }
  return (
    <div className="grid gap-1.5">
      <Label htmlFor="s3-acme-token">Cloudflare API token (write-only)</Label>
      <div className="flex flex-wrap gap-2">
        <Input id="s3-acme-token" className="min-w-0 flex-1 font-mono" type="password" autoComplete="off" spellCheck={false} readOnly={readOnly}
          placeholder={stored ? "Stored: enter a new token to replace it" : "Cloudflare API token with DNS edit"} value={token}
          onChange={(e) => setToken(e.target.value)} aria-describedby="s3-acme-token-hint" />
        <Button type="button" variant="outline" disabled={readOnly || sending || !onToken || !token.trim()} onClick={() => void send()}>Save token</Button>
      </div>
      <p id="s3-acme-token-hint" className="text-xs text-muted-foreground">
        {stored ? "A Cloudflare token is stored (its value is never shown)." : "No Cloudflare token is stored yet."} Sent once to its own endpoint, sealed, and never returned.
      </p>
    </div>
  )
}

// CertificateUpload is the operator's certificate for the gateway (PUT …/certificates/s3-gateway), sent once.
function CertificateUpload({ readOnly, onCert }: { readOnly: boolean; onCert?: (certificate: string, privateKey: string) => Promise<void> }) {
  const [certificate, setCertificate] = useState("")
  const [privateKey, setPrivateKey] = useState("")
  const [sending, setSending] = useState(false)
  const send = async () => {
    if (!onCert || !certificate.trim() || !privateKey.trim()) return
    setSending(true)
    try {
      await onCert(certificate, privateKey)
      setCertificate("")
      setPrivateKey("")
    } catch {
      // The caller reported the refusal; keep the input for a correction.
    } finally {
      setSending(false)
    }
  }
  return (
    <details className="text-sm">
      <summary className="cursor-pointer">Upload a gateway certificate</summary>
      <div className="mt-2 grid gap-3">
        <div className="grid content-start gap-1.5">
          <Label htmlFor="s3-cert-chain">Certificate chain (PEM)</Label>
          <textarea id="s3-cert-chain" rows={4} spellCheck={false} value={certificate} readOnly={readOnly} onChange={(e) => setCertificate(e.target.value)}
            className="min-h-16 rounded-md border border-input bg-transparent p-2 font-mono text-xs" placeholder="-----BEGIN CERTIFICATE-----" />
        </div>
        <div className="grid content-start gap-1.5">
          <Label htmlFor="s3-cert-key">Private key (PEM, no passphrase)</Label>
          <textarea id="s3-cert-key" rows={4} spellCheck={false} autoComplete="off" data-1p-ignore data-lpignore="true" value={privateKey} readOnly={readOnly}
            onChange={(e) => setPrivateKey(e.target.value)} className="min-h-16 rounded-md border border-input bg-transparent p-2 font-mono text-xs" placeholder="-----BEGIN PRIVATE KEY-----" />
        </div>
        <div>
          <Button type="button" variant="outline" disabled={readOnly || sending || !onCert || !certificate.trim() || !privateKey.trim()} onClick={() => void send()}>Upload certificate</Button>
        </div>
      </div>
    </details>
  )
}
