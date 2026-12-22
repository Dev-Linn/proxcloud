export type Node = { type: string; tagName?: string; value?: string; properties?: Record<string, unknown>; children?: Node[] }

const text = (node: Node): string => node.value ?? (node.children ?? []).map(text).join("")

// Rehype plugin: gives each heading the id GitHub gives it, so a guide's #links work here and in the repository.
// shortcut: ASCII headings only, as in the guides; a translated guide needs \p{L} here and a decoded hash in DocsPage.
export function headingIds() {
  return (root: Node) => {
    const seen = new Map<string, number>()
    for (const node of root.children ?? []) {
      if (!/^h[1-6]$/.test(node.tagName ?? "")) continue
      const slug = text(node).toLowerCase().replace(/[^\w\- ]/g, "").replaceAll(" ", "-")
      let id = slug
      let suffix = seen.get(slug) ?? 0
      while (seen.has(id)) id = `${slug}-${++suffix}`
      seen.set(slug, suffix)
      seen.set(id, seen.get(id) ?? 0)
      node.properties = { ...node.properties, id }
    }
  }
}
