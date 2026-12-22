import { ExternalLink } from "lucide-react"
import { SidebarFooter } from "@/components/ui/sidebar"

// The version of the portal at the foot of the sidebar, as the API reports it; nothing when the API does not send it.
// A release has a link to its notes, a dev build has none. The link is next to the text and not around it, so the text
// can be selected and copied. On the collapsed rail the same content wraps.
export function ConsoleVersion({ version }: { version?: string }) {
  if (!version) return null
  return (
    <SidebarFooter className="flex-row flex-wrap items-center gap-1 border-t border-sidebar-border py-1 pr-2 pl-4 font-mono text-[0.625rem] leading-6 text-muted-foreground group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:gap-0 group-data-[collapsible=icon]:px-0.5 group-data-[collapsible=icon]:text-center group-data-[collapsible=icon]:leading-4 group-data-[collapsible=icon]:break-all">
      <p className="min-w-0 select-text">
        <span className="sr-only select-none">ProxCloud version </span>v{version}
      </p>
      {/^\d+\.\d+\.\d+(-rc\.\d+)?$/.test(version) && (
        <a
          href={`https://github.com/mutex-solutions/proxcloud/releases/tag/v${version}`}
          target="_blank"
          rel="noopener noreferrer"
          aria-label={`Release notes of ProxCloud ${version} (opens in a new tab)`}
          title="Release notes"
          className="flex size-6 items-center justify-center outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-sidebar-ring"
        >
          <ExternalLink className="size-3" aria-hidden="true" />
        </a>
      )}
    </SidebarFooter>
  )
}
