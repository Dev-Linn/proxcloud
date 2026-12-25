import { apiFetch } from "@/lib/api"

export type LBCertificate = {
  id: string; name: string; createdAt?: string
  subject: string; issuer: string; dnsNames: string[]; notBefore: string; notAfter: string
  fingerprint: string; keyType: string; chainLength: number
  usedBy: string[]; warnings?: string[]
}

export const certificatesKey = (pid: string) => ["lb-certificates", pid]
export const fetchCertificates = (pid: string) => apiFetch<LBCertificate[]>(`/project/${pid}/certificates`)
