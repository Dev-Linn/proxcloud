// GET /admin/cloud-resource (handler.go cloudResourcesAll) — single(list), NO paging:
// [{id, data, createdAt, externalId, info, region, type, serviceId, project:{id,name}}].
// The live object sits under data.<typeKey> (data.server / data.network / …).
export type CloudResourceRow = Record<string, any>

// The display name lives on the type-keyed object inside `data` (data.server.name, …);
// buckets are flat (data.bucketName).
export function resourceName(cr: CloudResourceRow): string {
  const d = (cr.data ?? {}) as Record<string, any>
  if (typeof d.bucketName === "string" && d.bucketName) return d.bucketName
  for (const v of Object.values(d)) {
    if (v && typeof v === "object" && typeof (v as any).name === "string" && (v as any).name) {
      return (v as any).name as string
    }
  }
  return (cr.externalId as string) || (cr.id as string) || "—"
}

export function resourceStatus(cr: CloudResourceRow): string | undefined {
  const d = (cr.data ?? {}) as Record<string, any>
  for (const v of Object.values(d)) {
    if (v && typeof v === "object" && typeof (v as any).status === "string" && (v as any).status) {
      return (v as any).status as string
    }
  }
  return undefined
}

// What the resource's row says about its state, as the customer's page shows it: a database whose disk is full, for example.
export function resourceMessage(cr: CloudResourceRow): string | undefined {
  for (const v of Object.values((cr.data ?? {}) as Record<string, any>)) {
    if (v && typeof v === "object" && typeof v.status_message === "string" && v.status_message) return v.status_message
  }
  return undefined
}

export function resourceCreatedAt(cr: CloudResourceRow): string | undefined {
  return (cr.info?.createdAt as string) ?? (cr.createdAt as string)
}
