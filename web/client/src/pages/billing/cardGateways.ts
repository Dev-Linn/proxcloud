import { useEffect, useRef, useState } from "react"
import { loadStripe } from "@stripe/stripe-js"
import { loadAirwallexCard, type AirwallexCard } from "@/lib/airwallex"
import type { Gateway } from "@/lib/types"
import { useOnChange } from "@/lib/use-on-change"

// Gateways whose card element can be mounted in the browser: Stripe (needs the Elements public
// key) and Airwallex. `use` is the capability needed: adding a card or depositing with a new one.
export function cardGateways(gateways: Gateway[] | undefined, use: "addCard" | "addFunds"): Gateway[] {
  return (gateways ?? []).filter(
    (g) => g[use] && (g.thirdParty === "Airwallex" || (g.thirdParty === "Stripe" && !!g.metadata?.publicKey)),
  )
}

// The profile's preferred gateway when it is one of `gateways`, else the first one.
export function defaultGatewayId(gateways: Gateway[], preferredId?: string): string {
  return (gateways.find((g) => g.id === preferredId) ?? gateways[0])?.id ?? ""
}

export const gatewayLabel = (g: Gateway) => (g.name ? `${g.name} · ${g.thirdParty}` : g.thirdParty ?? g.id ?? "")
// The {stripe|airwallex} segment of the confirm callbacks.
export const gatewaySlug = (g: Gateway | undefined) => (g?.thirdParty ?? "").toLowerCase()
// Airwallex rejects with a plain {code, message} object, not an Error.
export const errMsg = (e: unknown) =>
  e instanceof Error ? e.message : ((e as { message?: string } | null)?.message ?? String(e))

type AirwallexConfirm = Parameters<AirwallexCard["confirm"]>[0]
type ConfirmArgs = { clientSecret: string; intentId: string; airwallex?: Partial<AirwallexConfirm> }

// Mounts the gateway's hosted card input into `mountRef` while `active`, and confirms a
// PaymentIntent with it: Stripe → confirmCardPayment(client_secret), Airwallex → card.confirm
// ({intent_id, client_secret, ...airwallex}). Card data never touches ProxCloud either way.
export function useCardElement(gateway: Gateway | undefined, active: boolean) {
  const mountRef = useRef<HTMLDivElement>(null)
  const confirmRef = useRef<((a: ConfirmArgs) => Promise<void>) | null>(null)
  const [ready, setReady] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const kind = gateway?.thirdParty
  const publicKey = gateway?.metadata?.publicKey
  const env = gateway?.metadata?.env

  useOnChange(() => {
    setReady(false)
    setError(null)
  }, [active, kind, publicKey, env])
  useEffect(() => {
    confirmRef.current = null
    if (!active || !kind) return
    let cancelled = false
    let cleanup = () => {}
    // The dialog content mounts (portal + presence) a tick after `active` flips, so the container
    // may not exist yet when this effect runs: wait for it instead of silently bailing out.
    const container = async () => {
      for (let i = 0; i < 40 && !mountRef.current && !cancelled; i++) await new Promise((r) => setTimeout(r, 50))
      return mountRef.current
    }
    ;(async () => {
      try {
        if (kind === "Stripe") {
          const stripe = await loadStripe(publicKey ?? "")
          const el = await container()
          if (cancelled || !el) return
          if (!stripe) throw new Error("Stripe failed to load")
          const card = stripe.elements().create("card")
          card.mount(el)
          cleanup = () => card.unmount()
          confirmRef.current = async ({ clientSecret }) => {
            const res = await stripe.confirmCardPayment(clientSecret, { payment_method: { card } })
            if (res.error) throw new Error(res.error.message ?? "Card confirmation failed")
          }
        } else if (kind === "Airwallex") {
          const el = await container()
          if (cancelled || !el) return
          const { card, unmount } = await loadAirwallexCard(env === "prod" ? "prod" : "demo", el)
          if (cancelled) {
            unmount()
            return
          }
          cleanup = unmount
          confirmRef.current = async ({ clientSecret, intentId, airwallex }) => {
            await card.confirm({ ...airwallex, intent_id: intentId, client_secret: clientSecret })
          }
        } else {
          throw new Error(`Unsupported card gateway: ${kind}`)
        }
        setReady(true)
      } catch (e) {
        if (!cancelled) setError(errMsg(e))
      }
    })()
    return () => {
      cancelled = true
      cleanup()
      confirmRef.current = null
    }
  }, [active, kind, publicKey, env])

  const confirm = async (a: ConfirmArgs) => {
    if (!confirmRef.current) throw new Error("The card form is not ready yet")
    await confirmRef.current(a)
  }
  return { mountRef, ready, error, confirm }
}
