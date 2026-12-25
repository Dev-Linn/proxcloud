// Container registry (/project/:pid/registry). prj-staging is a site without one; prj-icarus is a project that is not
// attached to the site's registry, so its menu has the entry (the menu is the site's). Every call of both is a 404.
// The secret of a token is in the answer to its create only.
import { ApiError } from "@/lib/api"
import type { Registry, RegistryTag, RegistryTagDeleted, RegistryToken } from "@/lib/types"
import { db } from "../db"
import { PID } from "../fixtures/platform"
import { on } from "../router"

const GIB = 1024 ** 3
const digest = (c: string) => `sha256:${c.repeat(64)}`
const repositories: Record<string, RegistryTag[]> = {
  "apps/api": [
    { name: "stable", digest: `sha256:${"0123456789abcdef".repeat(4)}`, sizeBytes: GIB / 8, createdAt: "2026-05-14T15:30:00Z", usedBy: ["hello-api"] },
    { name: "1.4.0", digest: digest("a"), sizeBytes: GIB / 8, createdAt: "2026-05-02T09:00:00Z" },
    { name: "proxcloud-fnd-0001", digest: digest("b"), sizeBytes: GIB / 8, createdAt: "2026-04-20T09:00:00Z", usedBy: ["hello-api"] },
  ],
  "functions/fn-00000000000000a1": [{ name: "build-7", digest: digest("c"), sizeBytes: null, createdAt: null }],
  jobs: [],
  [`tools/${"x".repeat(120)}`]: [{ name: "v".repeat(128), digest: `sha512:${"a".repeat(128)}`, sizeBytes: null, createdAt: null }],
}
let tokens: RegistryToken[] = [
  { id: "f".repeat(64), name: "ci-runner", hint: "pcr_12ab…9f0e", push: true, createdAt: "2026-11-02T09:00:00Z", lastUsedAt: "2026-11-15T16:20:00Z" },
  { id: "e".repeat(64), name: "laptop", hint: "pcr_77cd…01aa", push: false, createdAt: "2026-09-01T09:00:00Z", expiresAt: "2026-10-01T09:00:00Z" },
]

function offered(pid: string) {
  if (pid !== PID) throw new ApiError(404, 404, "This project has no container registry")
}
function tagsOf(pid: string, repository: string | null) {
  offered(pid)
  const tags = repositories[repository ?? ""]
  if (!tags) throw new ApiError(404, 404, "Repository not found")
  return tags
}

// __mockRegistry (a spec's hook): laid over the answer.
on("GET /project/:pid/registry", ({ params }) => {
  offered(params.pid)
  return {
    data: {
      host: "registry.example.com", prefix: params.pid, state: "READY", usedBytes: GIB,
      measuredAt: new Date(Date.now() - 3 * 60_000).toISOString(), quotaGiB: 4,
      ...(globalThis as { __mockRegistry?: Partial<Registry> }).__mockRegistry,
    } satisfies Registry,
  }
})
// Two pages, however large the limit is: the list has to follow nextMarker. __mockNoImages: a registry nobody pushed to.
on("GET /project/:pid/registry/repositories", ({ params, query }) => {
  offered(params.pid)
  if ((globalThis as { __mockNoImages?: boolean }).__mockNoImages) return { data: [] }
  const names = Object.keys(repositories).sort()
  const rest = names.filter((n) => n > (query.get("after") ?? ""))
  const page = rest.slice(0, 3)
  return { data: page, paging: { limit: 3, offset: 0, total: names.length, ...(rest.length > 3 ? { nextMarker: page[2] } : {}) } }
})
on("GET /project/:pid/registry/tags", ({ params, query }) => ({ data: structuredClone(tagsOf(params.pid, query.get("repository"))) }))
// __mockTagDeleted (a spec's hook): laid over the answer.
on("DELETE /project/:pid/registry/tags", ({ params, query }) => {
  const tags = tagsOf(params.pid, query.get("repository"))
  const i = tags.findIndex((t) => t.name === query.get("tag"))
  if (i < 0) throw new ApiError(404, 404, "Tag not found")
  if (tags[i].usedBy?.length) throw new ApiError(409, 409, `Function ${tags[i].usedBy[0]} needs this image`)
  tags.splice(i, 1)
  return {
    data: {
      imageDeleted: true, cleanupPending: false,
      ...(globalThis as { __mockTagDeleted?: Partial<RegistryTagDeleted> }).__mockTagDeleted,
    } satisfies RegistryTagDeleted,
  }
})

on("GET /project/:pid/registry/tokens", ({ params }) => {
  offered(params.pid)
  return { data: structuredClone(tokens) }
})
on("POST /project/:pid/registry/tokens", ({ params, opts }) => {
  offered(params.pid)
  const body = opts.body as { name?: string; push?: boolean; expiresAt?: string }
  if (!body.name) throw new ApiError(400, 400, "name is required")
  const hex = Array.from({ length: 40 }, () => Math.floor(Math.random() * 16).toString(16)).join("")
  const row: RegistryToken = {
    id: hex + hex.slice(0, 24), name: body.name, hint: `pcr_${hex.slice(0, 4)}…${hex.slice(-4)}`, push: body.push === true,
    createdAt: new Date().toISOString(), ...(body.expiresAt ? { expiresAt: body.expiresAt } : {}),
  }
  tokens = [row, ...tokens]
  return { data: { ...row, token: `pcr_${hex}` } }
})
on("POST /project/:pid/registry/cluster-access", ({ params, opts }) => {
  offered(params.pid)
  const { clusterId, namespace } = opts.body as { clusterId: string; namespace: string }
  const cluster = db.cloud.find((r) => r.id === clusterId && r.type === "KUBERNETES_CLUSTER")
  if (!cluster) throw new ApiError(404, 404, "Kubernetes cluster not found")
  if (namespace !== "default") throw new ApiError(409, 409, `The cluster has no namespace ${namespace}. Create it first`)
  const name = `${cluster.data?.cluster?.name} / ${namespace}`
  const id = "c".repeat(64)
  tokens = [{ id, name, hint: "pcr_5e5e…c1c1", push: false, refId: cluster.externalId, createdAt: new Date().toISOString() }, ...tokens.filter((t) => t.id !== id)]
  return { data: { namespace, secretName: "proxcloud-registry", tokenId: id, tokenName: name } }
})
on("DELETE /project/:pid/registry/tokens/:id", ({ params }) => {
  offered(params.pid)
  tokens = tokens.filter((t) => t.id !== params.id)
  return { data: {} }
})
