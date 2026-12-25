import type { CloudResource } from "@/lib/types"

export function bucketName(r: CloudResource): string {
  return (r.data?.bucketName as string) || r.externalId || r.name || r.id
}
