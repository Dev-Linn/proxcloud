import { useQuery } from "@tanstack/react-query"
import { apiFetch } from "@/lib/api"

// POST /payment/deposit/{bp} response. For a BankTransfer gateway `metadata` is
// {referenceNumber} and externalPaymentId is the bankTransfer id; for Stripe `metadata` is the
// PaymentIntent client secret (a string).
export type DepositResponse = {
  transactionId?: string
  externalPaymentId?: string
  thirdParty?: string
  grossAmount?: number | string
  invoiceCurrency?: string
  metadata?: unknown
}

// A bank transfer as listed by GET /payment/{bp}/bank-transfers (proof reduced to its metadata).
export type BankTransfer = {
  id: string
  status?: string
  referenceNumber?: number | string
  grossAmount?: number | string
  currency?: string
  createdAt?: string
  billId?: string
  invoiceNumber?: string
  submittedAt?: string
  transferredAt?: string
  bankReference?: string
  note?: string
  proof?: { fileName?: string; contentType?: string; size?: number }
}

// The transfer a fresh deposit response describes (the list will carry the same doc later).
export function transferFromDeposit(resp: DepositResponse): BankTransfer {
  const md = resp.metadata
  const ref = md && typeof md === "object" ? (md as { referenceNumber?: unknown }).referenceNumber : undefined
  return {
    id: resp.externalPaymentId ?? "",
    status: "PENDING",
    referenceNumber: ref === undefined || ref === null ? undefined : String(ref),
    grossAmount: resp.grossAmount,
    currency: resp.invoiceCurrency,
  }
}

// The profile's bank transfers (GET /payment/{bp}/bank-transfers), newest first.
export function useBankTransfers(bp: string | undefined) {
  return useQuery({
    queryKey: ["bank-transfers", bp],
    queryFn: () => apiFetch<BankTransfer[]>(`/payment/${bp}/bank-transfers`),
    enabled: !!bp,
  })
}
