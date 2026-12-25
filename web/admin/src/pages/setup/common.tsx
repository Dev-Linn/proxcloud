// common.tsx — the components the steps of the Platform setup page share: the state badge, the item and check rows,
// and a copyable command block. What they read is in shared.ts.
import { Copy } from "lucide-react"
import { toast } from "sonner"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { cn } from "@/lib/utils"
import { type SetupItem, type SetupStep, type PVECheck, errMsg, stateView } from "./shared"

// A text link in the page's foreground color (the brand color fails contrast as text).
export const LINK = "justify-self-start text-sm underline underline-offset-4"

const CHECK_VIEW: Record<string, { label: string; dot: string }> = {
  ok: { label: "OK", dot: "status-dot-ok" },
  warn: { label: "Warning", dot: "status-dot-warn" },
  fail: { label: "Failed", dot: "status-dot-error" },
}

export function StateBadge({ state, className }: { state?: string; className?: string }) {
  const v = stateView(state)
  return (
    <span className={cn("inline-flex items-center gap-1.5 text-sm", className)}>
      <span className={cn("status-dot", v.dot)} aria-hidden="true" />
      <span className="text-muted-foreground">{v.label}</span>
    </span>
  )
}

function Row({ dot, label, title, message }: { dot: string; label: string; title?: string; message: string }) {
  return (
    <li className="flex flex-col gap-1 border-b py-2 text-sm last:border-b-0 sm:flex-row sm:gap-3">
      <span className="flex shrink-0 items-center gap-1.5 self-start pt-0.5 sm:w-36">
        <span className={cn("status-dot", dot)} aria-hidden="true" />
        <span className="text-muted-foreground">{label}</span>
      </span>
      <span className="min-w-0 flex-1 break-words whitespace-pre-line">
        {title ? <span className="mr-2 font-mono text-xs text-muted-foreground">{title}</span> : null}
        {message}
      </span>
    </li>
  )
}

export function ItemRows({ items }: { items?: SetupItem[] }) {
  if (!items?.length) return null
  return (
    <ul aria-label="Checks of this step">
      {items.map((it) => {
        const v = stateView(it.state)
        return <Row key={it.id} dot={v.dot} label={v.label} title={it.id} message={it.message} />
      })}
    </ul>
  )
}

export function CheckRows({ checks }: { checks?: PVECheck[] }) {
  if (!checks?.length) return null
  return (
    <ul aria-label="Connection checks">
      {checks.map((c) => {
        const v = CHECK_VIEW[c.status] ?? { label: c.status, dot: "status-dot-muted" }
        return <Row key={c.id} dot={v.dot} label={v.label} title={c.id} message={c.message} />
      })}
    </ul>
  )
}

export function CopyBlock({ text, label }: { text: string; label: string }) {
  return (
    <div className="relative min-w-0">
      <pre className="max-h-96 overflow-auto border bg-muted/40 p-3 pr-12 font-mono text-xs whitespace-pre" aria-label={label} tabIndex={0}>
        {text}
      </pre>
      <Button
        size="icon"
        variant="ghost"
        className="absolute top-1 right-1"
        aria-label={`Copy ${label}`}
        onClick={() => {
          void navigator.clipboard?.writeText(text)
          toast.success("Copied")
        }}
      >
        <Copy className="size-4" />
      </Button>
    </div>
  )
}

export function ErrorNote({ title, error }: { title: string; error: unknown }) {
  if (!error) return null
  return (
    <Alert variant="destructive">
      <AlertTitle>{title}</AlertTitle>
      <AlertDescription>{errMsg(error)}</AlertDescription>
    </Alert>
  )
}

// StepCard frames one step: its title and state, the API's summary and items, then the step's own content.
export function StepCard({ n, title, step, description, children }: {
  n: number
  title: string
  step?: SetupStep
  description?: React.ReactNode
  children?: React.ReactNode
}) {
  return (
    <Card>
      <CardHeader className="border-b">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <CardTitle className="text-base">{n}. {title}</CardTitle>
          {step ? <StateBadge state={step.state} /> : null}
        </div>
        {description ? <CardDescription>{description}</CardDescription> : null}
        {step?.summary ? <p className="text-sm">{step.summary}</p> : null}
      </CardHeader>
      <CardContent className="grid grid-cols-1 gap-4">
        <ItemRows items={step?.items} />
        {children}
      </CardContent>
    </Card>
  )
}
