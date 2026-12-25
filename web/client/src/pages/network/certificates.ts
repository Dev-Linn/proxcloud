import { apiFetch } from "@/lib/api"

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

export const certificatesKey = (pid: string) => ["lb-certificates", pid]
export const fetchCertificates = (pid: string) => apiFetch<LBCertificate[]>(`/project/${pid}/certificates`)
