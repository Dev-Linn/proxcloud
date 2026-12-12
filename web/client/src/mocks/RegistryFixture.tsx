// Standalone Vite test entry, not part of the console router or mock API.
import { useState } from "react"
import { createRoot } from "react-dom/client"
import { RegistryView, type RegistryViewProps } from "@/pages/registry/RegistryView"
import "@/index.css"

const params = new URLSearchParams(location.search)
const scenario = params.get("state")
document.documentElement.classList.toggle("dark", params.get("theme") === "dark")

const gib = 1024 ** 3
const usage: Record<string, RegistryViewProps["usage"]> = {
  loading: { status: "loading" },
  error: { status: "error" },
  empty: { status: "ready", data: { usedBytes: 0, quotaBytes: 10 * gib } },
  full: { status: "ready", data: { usedBytes: gib, quotaBytes: gib } },
  over: { status: "ready", data: { usedBytes: 3 * gib, quotaBytes: 2 * gib } },
  zero: { status: "ready", data: { usedBytes: 0, quotaBytes: 0 } },
  unknown: { status: "ready", data: { usedBytes: gib, quotaBytes: null } },
}

export function RegistryFixture() {
  const [repository, select] = useState<string | null>(null)
  const [retry, setRetry] = useState(false)
  const repositories: RegistryViewProps["repositories"] = scenario === "loading"
    ? { status: "loading" }
    : scenario === "error" && !retry
      ? { status: "error", retry: () => setRetry(true) }
      : { status: "ready", data: scenario === "empty" ? [] : ["demo/apps/api", "demo/jobs", `demo/${"x".repeat(120)}`] }

  const tags: NonNullable<RegistryViewProps["selection"]>["tags"] = scenario === "loading-tags"
    ? { status: "loading" }
    : scenario === "error-tags" && !retry
      ? { status: "error", retry: () => setRetry(true) }
      : {
          status: "ready",
          data: repository === "demo/jobs" ? [] : [
            { name: "stable", digest: `sha256:${"0123456789abcdef".repeat(4)}`, sizeBytes: gib / 8, pushedAt: "2026-05-14T15:30:00Z" },
            { name: "v".repeat(128), digest: `sha512:${"a".repeat(128)}`, sizeBytes: null, pushedAt: null },
          ],
        }
  return (
    <RegistryView
      usage={usage[scenario ?? ""] ?? { status: "ready", data: { usedBytes: gib, quotaBytes: 4 * gib } }}
      repositories={repositories}
      selection={repository ? { repository, tags } : null}
      onSelectRepository={select}
    />
  )
}

createRoot(document.getElementById("root")!).render(<RegistryFixture />)
