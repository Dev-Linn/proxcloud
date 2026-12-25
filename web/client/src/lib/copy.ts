import { toast } from "sonner"

export async function copy(label: string, value: string) {
  try {
    await navigator.clipboard.writeText(value)
    toast.success(`${label} copied`)
  } catch {
    toast.error(`Couldn't copy ${label}. Select and copy it manually.`)
  }
}
