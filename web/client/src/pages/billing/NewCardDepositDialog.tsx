import { useEffect, useState } from "react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog"
import { Label } from "@/components/ui/label"
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select"
import { apiFetch } from "@/lib/api"
import { fmtMoney } from "@/lib/format"
import type { Gateway } from "@/lib/types"
import { useOnChange } from "@/lib/use-on-change"
import type { DepositResponse } from "./bankTransfers"
import { defaultGatewayId, gatewayLabel, gatewaySlug, errMsg, useCardElement } from "./cardGateways"

export function GatewaySelect({
  gateways, value, onChange, disabled,
}: { gateways: Gateway[]; value: string; onChange: (id: string) => void; disabled?: boolean }) {
  if (gateways.length < 2) return null
  return (
    <div>
      <Label className="mb-2 block">Payment gateway</Label>
      <Select value={value} onValueChange={onChange} disabled={disabled}>
        <SelectTrigger className="w-full" aria-label="Payment gateway">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {gateways.map((g) => (
            <SelectItem key={g.id} value={g.id ?? ""}>
              {gatewayLabel(g)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}

// Card-less deposit: POST /payment/deposit/{bp} {amount, paymentGatewayId, billId?} → the
// response `metadata` IS the PaymentIntent client secret (a string) → confirm it with the
// gateway's card element → GET the whitelisted funds-confirm callback so the API retrieves the
// intent and mints the account credit (which settles `billId` when given).
export function NewCardDepositDialog({
  open, onOpenChange, bp, amount, currency, gateways, preferredGatewayId, billId, savingsContractId, onDone,
}: {
  open: boolean
  onOpenChange: (o: boolean) => void
  bp: string
  amount: number
  currency: string
  gateways: Gateway[]
  preferredGatewayId?: string
  billId?: string
  savingsContractId?: string
  onDone: () => void
}) {
  const [gwId, setGwId] = useState(() => defaultGatewayId(gateways, preferredGatewayId))
  const gateway = gateways.find((g) => g.id === gwId)
  const el = useCardElement(gateway, open)
  const [intent, setIntent] = useState<{ txnId: string; intentId: string; clientSecret: string } | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [paying, setPaying] = useState(false)

  useOnChange(() => {
    setIntent(null)
    setError(null)
    if (!open) setGwId(defaultGatewayId(gateways, preferredGatewayId))
  }, [open, bp, gwId, amount, billId, savingsContractId])
  useEffect(() => {
    if (!open || !gwId) return
    let cancelled = false
    ;(async () => {
      try {
        const resp = await apiFetch<DepositResponse>(`/payment/deposit/${bp}`, {
          method: "POST",
          body: { amount, paymentGatewayId: gwId, ...(billId ? { billId } : {}), ...(savingsContractId ? { savingsContractId } : {}) },
        })
        const clientSecret = typeof resp?.metadata === "string" ? resp.metadata : undefined
        if (!resp?.transactionId || !clientSecret) throw new Error("Gateway did not return a payment secret")
        if (!cancelled) setIntent({ txnId: resp.transactionId, intentId: resp.externalPaymentId ?? "", clientSecret })
      } catch (e) {
        if (!cancelled) setError(errMsg(e))
      }
    })()
    return () => {
      cancelled = true
    }
  }, [open, bp, gwId, amount, billId, savingsContractId])

  const pay = async () => {
    if (!intent) return
    setPaying(true)
    setError(null)
    try {
      await el.confirm({ clientSecret: intent.clientSecret, intentId: intent.intentId })
      await apiFetch(`/callbacks/payment/${gatewaySlug(gateway)}/funds/confirm/${intent.txnId}`)
      toast.success(billId ? "Bill paid" : savingsContractId ? "Savings contract activated" : `Deposit of ${fmtMoney(amount, currency)} succeeded`)
      onDone()
      onOpenChange(false)
    } catch (e) {
      setError(errMsg(e))
    } finally {
      setPaying(false)
    }
  }

  const shownError = error ?? el.error
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {billId ? "Pay" : "Deposit"} <span className="font-mono tabular-nums">{fmtMoney(amount, currency)}</span> with a new card
          </DialogTitle>
          <DialogDescription>
            Card details go directly to {gateway?.thirdParty ?? "the payment gateway"} — they never touch ProxCloud.
          </DialogDescription>
        </DialogHeader>
        <GatewaySelect gateways={gateways} value={gwId} onChange={setGwId} disabled={paying} />
        <div className="border bg-muted/30 p-3">
          <div ref={el.mountRef} />
        </div>
        {shownError ? <p className="text-sm text-destructive">{shownError}</p> : null}
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            Cancel
          </Button>
          <Button onClick={() => void pay()} disabled={!intent || !el.ready || paying}>
            {paying ? "Paying…" : "Pay"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
