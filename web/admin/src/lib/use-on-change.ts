import { useState } from "react"

// useOnChange runs reset in the first render and in each later one where a value of deps is another than before: how a
// component sets its own state again when a prop or a read changes. useEffect would do it one render too late, with the
// old state on the page in between. reset may only set state of the calling component, and deps must keep their identity
// between renders (a value or a query's data, not an object made in the render), or it never ends.
export function useOnChange(reset: () => void, deps: readonly unknown[]) {
  const [seen, setSeen] = useState<readonly unknown[] | null>(null)
  if (seen && seen.length === deps.length && seen.every((v, i) => Object.is(v, deps[i]))) return
  setSeen(deps)
  reset()
}
