// ManagedS3Settings.tsx — controlled form for the managed S3 settings (v0.16.0). Wired into the platform install settings
// (InstallSteps.tsx SettingsStep): the parent owns the value, shows the problems and decides when to save. No credentials
// and no API call here.
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { INTERNAL_STORE_NOTE, NO_OFF_HOST_COPY, SWITCH_OFF_LOCKED, TENANT_STORE_NOTE, s3Host, type ManagedS3Form, type S3Problem } from "./managedS3Form"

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

export function ManagedS3Settings({ value, onChange, site, problems = [], readOnly = false }: {
  value: ManagedS3Form; onChange: (v: ManagedS3Form) => void; site: string; problems?: S3Problem[]; readOnly?: boolean
}) {
  const set = (p: Partial<ManagedS3Form>) => onChange({ ...value, ...p })
  const host = site.trim() ? s3Host(site) : "s3.<site>"
  // An enabled pair that is stored cannot be switched off here, and no box can stand in for the approval it needs.
  const locked = value.stored?.enabled === true
  const enabledProblem = problems.find((p) => p.field === "s3-enabled")
  const siteProblem = problems.find((p) => p.field === "s3-site")
  const describedBy = [locked ? "s3-enabled-hint" : "", enabledProblem ? "s3-enabled-error" : ""].filter(Boolean).join(" ") || undefined
  return (
    <form className="grid gap-6" aria-label="Managed S3 settings" onSubmit={(e) => e.preventDefault()}>
      <fieldset className="grid gap-3" disabled={readOnly}>
        <legend className="border-b pb-1 text-sm font-semibold">Managed S3</legend>
        <span className="flex items-center gap-2">
          <Checkbox id="s3-enabled" checked={value.enabled} disabled={readOnly || locked} aria-describedby={describedBy} aria-invalid={enabledProblem ? true : undefined}
            onCheckedChange={(on) => set({ enabled: on === true })} />
          <Label htmlFor="s3-enabled" className="font-normal">Enable the tenant and internal stores together</Label>
        </span>
        {locked ? <p id="s3-enabled-hint" className="text-xs text-muted-foreground">{SWITCH_OFF_LOCKED}</p> : null}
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
          <Field id="s3-tls" label="TLS Secret" value={value.tlsSecret} onChange={(v) => set({ tlsSecret: v })} readOnly={readOnly} problems={problems}
            hint="Name of an existing Secret. Certificates and keys are never entered here." />
        </div>
      </fieldset>
    </form>
  )
}
