// TemplateCatalogPanel — the read-only view of the signed VM catalog
// (docs/template-updates.md "Catalog reader"): mode, source, serial and age,
// source commit and run, the verification result or the refusal reason, and
// the entries. No actions: nothing here approves, imports or changes the
// catalog (the approval flow of a later release adds them).

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { fmtDateTime, timeAgo } from "@/lib/format"
import type { CatalogStatus } from "@/lib/useTemplateCatalog"

const stateLabel: Record<string, string> = {
  builtin: "Built-in",
  new: "New (not importable yet)",
  unsupported: "Unsupported",
}

export function TemplateCatalogPanel({ data, loading, error }: { data?: CatalogStatus; loading: boolean; error: unknown }) {
  if (loading) return null
  if (error || !data) {
    return (
      <Alert variant="destructive" className="mt-4">
        <AlertTitle>The catalog could not be read</AlertTitle>
        <AlertDescription>{error instanceof Error ? error.message : String(error ?? "no response")}</AlertDescription>
      </Alert>
    )
  }
  const builtinNew = data.entries.filter((e) => e.state === "new")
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
        {builtinNew.length > 0 ? (
          <Alert>
            <AlertTitle>
              {builtinNew.length} new VM image{builtinNew.length > 1 ? "s" : ""} in the catalog
            </AlertTitle>
            <AlertDescription>
              Catalog-only entries are not importable in this release; the approval flow of a later one decides about them.
            </AlertDescription>
          </Alert>
        ) : null}
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Entry</TableHead>
              <TableHead>Family</TableHead>
              <TableHead>Variant</TableHead>
              <TableHead>Stability</TableHead>
              <TableHead>State</TableHead>
              <TableHead>Newest build</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {data.entries.map((e) => (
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
                </TableCell>
                <TableCell className="text-xs">{e.newest ?? `${e.images} image(s)`}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </CardContent>
    </Card>
  )
}