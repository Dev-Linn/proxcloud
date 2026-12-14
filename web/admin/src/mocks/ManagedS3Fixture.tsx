// Standalone Vite test entry. It has no console route, API client or sign-in flow.
import { useState } from "react"
import { createRoot } from "react-dom/client"
import { ManagedS3Settings } from "@/pages/platform/ManagedS3Settings"
import { managedS3FormToSpec, specToManagedS3Form, validateManagedS3 } from "@/pages/platform/managedS3Form"
import "@/index.css"

const params = new URLSearchParams(location.search)
const site = params.get("site") ?? "example.org"
document.documentElement.classList.toggle("dark", params.has("dark"))

export function ManagedS3Fixture() {
  const [form, setForm] = useState(() => specToManagedS3Form(JSON.parse(params.get("stored") ?? "null")))
  const problems = validateManagedS3(form, site)
  const spec = managedS3FormToSpec(form, site)
  return (
    <>
      <ManagedS3Settings value={form} onChange={setForm} site={site} problems={problems} readOnly={params.has("readOnly")} />
      <output hidden data-testid="settings-state">{JSON.stringify({ form, spec, problems })}</output>
    </>
  )
}

createRoot(document.getElementById("root")!).render(<ManagedS3Fixture />)
