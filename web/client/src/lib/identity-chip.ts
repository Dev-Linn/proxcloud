// Identity hues for actor chips — fixed per-actor assignment via a stable
// hash (design-system identity-* tokens; full literals so Tailwind emits them).
const IDENTITY_CHIP = [
  "bg-identity-1/15 text-identity-1",
  "bg-identity-2/15 text-identity-2",
  "bg-identity-3/15 text-identity-3",
  "bg-identity-4/15 text-identity-4",
  "bg-identity-5/15 text-identity-5",
  "bg-identity-6/15 text-identity-6",
  "bg-identity-7/15 text-identity-7",
  "bg-identity-8/15 text-identity-8",
  "bg-identity-9/15 text-identity-9",
]
export function identityChip(seed: string) {
  let h = 0
  for (let i = 0; i < seed.length; i++) h = (h * 31 + seed.charCodeAt(i)) | 0
  return IDENTITY_CHIP[Math.abs(h) % IDENTITY_CHIP.length]
}
