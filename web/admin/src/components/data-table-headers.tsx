import type { Column } from "@tanstack/react-table"
import { ArrowDown, ArrowUp, ArrowUpDown } from "lucide-react"
import { cn } from "@/lib/utils"

/** Sortable column header. It is the same label as a plain header (the cell's
 * mono caps are inherited, not restyled) plus a small direction mark; only the
 * sorted column darkens. Use as `header: sortableHeader("Name")` in a column def. */
export function sortableHeader<TData>(label: string) {
  function SortableHeader({ column }: { column: Column<TData, unknown> }) {
    const dir = column.getIsSorted()
    const Icon = dir === "asc" ? ArrowUp : dir === "desc" ? ArrowDown : ArrowUpDown
    return (
      <button
        type="button"
        className={cn(
          "-mx-1 inline-flex max-w-full cursor-pointer items-center gap-1 px-1 py-0.5 text-left uppercase outline-none transition-colors hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-ring",
          dir && "text-foreground",
        )}
        onClick={() => column.toggleSorting(column.getIsSorted() === "asc")}
      >
        {label}
        <Icon aria-hidden="true" className={cn("size-3 shrink-0", !dir && "opacity-60")} />
      </button>
    )
  }
  SortableHeader.displayName = label
  return SortableHeader
}

/** Right-aligned sortable header — numeric/money columns. */
export function sortableRightHeader<TData>(label: string) {
  const Header = sortableHeader<TData>(label)
  function SortableRightHeader(ctx: { column: Column<TData, unknown> }) {
    return (
      <div className="flex justify-end">
        <Header {...ctx} />
      </div>
    )
  }
  SortableRightHeader.displayName = label
  return SortableRightHeader
}
