import { apiFetch } from "@/lib/api"

// Fetch an authed endpoint as a blob and trigger a browser download.
export async function downloadPdf(path: string, filename: string) {
  const resp = await apiFetch<Response>(path, { raw: true })
  if (!resp.ok) throw new Error(`Download failed (${resp.status})`)
  const blob = await resp.blob()
  const url = URL.createObjectURL(blob)
  const a = document.createElement("a")
  a.href = url
  a.download = filename
  a.click()
  URL.revokeObjectURL(url)
}
