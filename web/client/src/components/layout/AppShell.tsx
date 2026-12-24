import { matchRoutes, NavLink, Outlet, useLocation, useNavigate, useParams } from "react-router-dom"
import {
  Boxes, BarChart3, BookOpen, Camera, Check, ChevronsUpDown, Database, DatabaseZap, FileClock, FolderKanban, HardDrive,
  Image, KeyRound, LayoutDashboard, LogOut, Monitor, Moon, Network, Package, Scale,
  ExternalLink, Search as SearchIcon, Server, Settings, Shield, ShieldCheck, SquareFunction, SquareTerminal, Sun, UserCircle, Users, Wallet, FolderTree, Globe } from "lucide-react"
import { useEffect, useState } from "react"
import { useAuth } from "@/lib/auth"
import { useCloudFeatures, useFeatures, useLocations, useProjects, useProjectInit, useProjectServices, useUIMenu, type CloudFeature } from "@/lib/hooks"
import { EmptyState } from "@/components/empty-state"
import { useTheme, type ThemePref } from "@/lib/theme"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel,
  DropdownMenuSeparator, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Kbd } from "@/components/ui/kbd"
import {
  Sidebar, SidebarContent, SidebarGroup, SidebarGroupContent, SidebarGroupLabel,
  SidebarHeader, SidebarInset, SidebarMenu, SidebarMenuButton, SidebarMenuItem,
  SidebarProvider, SidebarTrigger,
} from "@/components/ui/sidebar"
import { cn } from "@/lib/utils"
import SearchModal from "@/components/search-modal"
import { ConsoleVersion } from "./ConsoleVersion"
import { ProjectStatusNotice } from "./ProjectStatusNotice"

type Item = {
  to: string
  label: string
  icon: React.ComponentType<{ className?: string }>
  // gating: hidden unless the /init menu carries the service enabled, and/or
  // the /features flag is present. No gate = always visible.
  service?: string
  feature?: string
  // hidden unless the compute provider serves it (/init features).
  cloudFeature?: CloudFeature
  // hidden unless a service of the project carries the `functions` block (GET /project/{id}/service).
  functions?: boolean
  // hidden also while /init loads or when it fails: an entry most sites do not have must not flash.
  waitForMenu?: boolean
}
type Group = { label: string; items: Item[] }

function navGroups(pid: string): Group[] {
  const p = `/p/${pid}`
  return [
    {
      label: "Overview",
      items: [{ to: `${p}/dashboard`, label: "Dashboard", icon: LayoutDashboard }],
    },
    {
      label: "Compute",
      items: [
        { to: `${p}/servers`, label: "Servers", icon: Server, service: "compute" },
        { to: `${p}/keypairs`, label: "Key pairs", icon: KeyRound, service: "compute" },
        { to: `${p}/images`, label: "Images", icon: Image, service: "image" },
      ],
    },
    {
      label: "Storage",
      items: [
        { to: `${p}/volumes`, label: "Volumes", icon: HardDrive, service: "volumev3" },
        { to: `${p}/snapshots`, label: "Snapshots", icon: Camera, service: "volumev3", cloudFeature: "volumeSnapshots" },
        { to: `${p}/object-storage`, label: "Object storage", icon: Database, service: "object-store" },
        { to: `${p}/s3-keys`, label: "S3 access keys", icon: KeyRound, service: "object-store" },
        { to: `${p}/file-shares`, label: "File shares", icon: FolderTree, service: "shares" },
        { to: `${p}/dns`, label: "DNS", icon: Globe, service: "dns" },
      ],
    },
    {
      label: "Network",
      items: [
        { to: `${p}/networks`, label: "Networks", icon: Network, service: "network" },
        { to: `${p}/load-balancers`, label: "Load balancers", icon: Scale, service: "network" },
        { to: `${p}/certificates`, label: "Certificates", icon: ShieldCheck, service: "network" },
        { to: `${p}/security-groups`, label: "Security groups", icon: Shield, service: "network" },
      ],
    },
    {
      label: "Platform",
      items: [
        { to: `${p}/kubernetes`, label: "Kubernetes", icon: Boxes, service: "kubernetes" },
        // DatabaseZap: plain Database is taken by object storage above.
        { to: `${p}/databases`, label: "Databases", icon: DatabaseZap, service: "database" },
        { to: `${p}/sandboxes`, label: "Sandboxes", icon: SquareTerminal, service: "sandbox" },
        { to: `${p}/functions`, label: "Functions", icon: SquareFunction, service: "sandbox", functions: true },
        { to: `${p}/registry`, label: "Container registry", icon: Package, service: "registry", waitForMenu: true },
      ],
    },
    {
      label: "Billing",
      items: [
        // One entry: Funds, Cards, History, Savings plans and Credits are tabs of the Billing page.
        { to: `${p}/billing`, label: "Billing", icon: Wallet, feature: "billing" },
      ],
    },
    {
      label: "Organization",
      items: [
        { to: `${p}/org/billing`, label: "Billing", icon: BarChart3 },
        { to: `${p}/org/members`, label: "Members", icon: Users },
        { to: `${p}/org/projects`, label: "Projects", icon: Boxes },
        { to: `${p}/org/audit`, label: "Audit log", icon: FileClock },
        { to: `${p}/org/roles`, label: "Roles", icon: Shield },
        { to: `${p}/org/sso`, label: "Single sign-on", icon: KeyRound },
        { to: `${p}/org/settings`, label: "Settings", icon: Settings },
      ],
    },
  ]
}

// Applies the admin-driven gates: /init menu.items (service keys, admin's cloud
// provider Services toggles) + /features flags. While either query is loading,
// nothing is filtered out (avoids a nav flash); once loaded, a service absent
// or disabled hides its items, an absent feature hides feature-gated items.
// The menu and the routes (pageHidden) share this one check, so a page the menu hides cannot be opened by its URL.
function useNavGate(pid: string) {
  const init = useUIMenu(pid)
  const locations = useLocations(pid)
  const { data: features } = useFeatures()
  const cloudFeatures = useCloudFeatures(pid)
  const services = useProjectServices(pid)
  const functionsOn = !!services.data?.some((s) => s.functions)
  const items = init.data?.menu?.items
  const featureSet = features ? new Set(features) : undefined
  const allows = (it: Item) => {
    if (it.waitForMenu && !items) return false
    // A link of the operator's custom menu sits under its own name in lower case: one called "Registry" is no registry.
    const service = it.service ? items?.[it.service] : undefined
    if (it.service && items && !(service?.enabled === true && service.newMenuItem !== true)) return false
    if (it.feature && featureSet && !featureSet.has(it.feature)) return false
    if (it.cloudFeature && !cloudFeatures.has(it.cloudFeature)) return false
    // Unlike the gates above, hidden also while the services load: an entry nobody offers must not flash.
    if (it.functions && !functionsOn) return false
    return true
  }
  // Until /init and the locations have answered, the provider's features are unknown: a route waits, the menu does not.
  return { items, allows, pending: init.isPending || locations.isPending, servicesPending: services.isPending }
}

function useGatedNavGroups(pid: string): Group[] {
  const { items, allows } = useNavGate(pid)
  // Admin Custom Menu items (newMenuItem:true) render as a trailing "More" group.
  const more: Group[] = []
  if (items) {
    const customs = Object.entries(items)
      .filter(([, v]) => (v as Record<string, unknown>)?.newMenuItem === true && (v as Record<string, unknown>)?.enabled === true)
      .sort((a, b) => Number((a[1] as Record<string, unknown>).order ?? 0) - Number((b[1] as Record<string, unknown>).order ?? 0))
    if (customs.length) {
      more.push({
        label: "More",
        items: customs.map(([slug, v]) => ({
          to: `/p/${pid}/more/${slug}`,
          label: ((v as Record<string, unknown>).displayName as string) ?? slug,
          icon: ExternalLink,
        })),
      })
    }
  }
  return navGroups(pid)
    .map((g) => ({ ...g, items: g.items.filter(allows) }))
    .filter((g) => g.items.length > 0)
    .concat(more)
}

// The menu item a path belongs to, the page itself or one below it (a bucket, a cluster), when the menu hides it.
// "pending" while the gates are still loading: the page must not start its requests before the answer.
function usePageHidden(pid: string, pathname: string): Item | "pending" | undefined {
  const { allows, pending, servicesPending } = useNavGate(pid)
  // Matched as the router matches: it opens /Registry too, and a check of the raw text would let that one through.
  const pages = navGroups(":pid").flatMap((g) => g.items).map((item) => ({ path: `${item.to}/*`, item }))
  const item = matchRoutes(pages, pathname)?.[0].route.item
  if (!item || !(item.service || item.feature || item.cloudFeature)) return undefined
  if (pending || (item.functions && servicesPending)) return "pending"
  return allows(item) ? undefined : item
}

const THEME_OPTIONS: Array<{ value: ThemePref; label: string; icon: React.ComponentType<{ className?: string }> }> = [
  { value: "light", label: "Light", icon: Sun },
  { value: "dark", label: "Dark", icon: Moon },
  { value: "system", label: "System", icon: Monitor },
]

function ThemeMenu() {
  const { pref, dark, setPref } = useTheme()
  const Icon = dark ? Moon : Sun
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" aria-label="Theme">
          <Icon className="size-4" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {THEME_OPTIONS.map((opt) => (
          <DropdownMenuItem
            key={opt.value}
            onClick={(e) => setPref(opt.value, { x: e.clientX, y: e.clientY })}
          >
            <opt.icon className="mr-2 size-4" /> {opt.label}
            {pref === opt.value && <Check className="ml-auto size-4" />}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

export function AppShell() {
  const { pid = "" } = useParams()
  const auth = useAuth()
  const navigate = useNavigate()
  const location = useLocation()
  const { data: projects } = useProjects()
  const current = projects?.find((p) => p.id === pid)
  const gatedGroups = useGatedNavGroups(pid)
  const hidden = usePageHidden(pid, location.pathname)
  const [searchOpen, setSearchOpen] = useState(false)
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault()
        setSearchOpen((o) => !o)
      }
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [])
  // A project /init could not bring up (billing not active, suspended, operator's disable, deletion) gets a notice saying
  // why, instead of the pages carrying on as if it worked (#216).
  const { data: init } = useProjectInit(pid)
  const menu = useUIMenu(pid)

  const email = auth.user?.profile.email
  const initial = (email ?? "?").slice(0, 1).toUpperCase()

  return (
    <SidebarProvider style={{ "--sidebar-width": "16rem" } as React.CSSProperties}>
      <Sidebar collapsible="icon">
        <SidebarHeader className="gap-0 p-0">
          {/* Wordmark + console chip; collapses to the dot mark on the icon rail. */}
          <div className="flex h-[var(--navbar-height)] shrink-0 items-center gap-2.5 border-b border-sidebar-border px-4 group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:px-0">
            <NavLink to={pid ? `/p/${pid}/dashboard` : "/"} className="flex items-center gap-2">
              <span className="font-display text-[1.0625rem] font-semibold tracking-tight text-sidebar-foreground group-data-[collapsible=icon]:hidden">
                ProxCloud<span className="text-primary">.</span>
              </span>
              <span className="hidden size-6 items-center justify-center bg-primary font-display text-sm font-bold text-primary-foreground group-data-[collapsible=icon]:flex">
                S
              </span>
            </NavLink>
            <span className="border border-sidebar-border px-1.5 py-px font-mono text-[0.625rem] leading-4 font-medium tracking-[0.08em] text-sidebar-foreground uppercase group-data-[collapsible=icon]:hidden">
              console
            </span>
          </div>

          {/* Project switcher */}
          <SidebarMenu className="px-2 pt-3 pb-1">
            <SidebarMenuItem>
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <SidebarMenuButton tooltip={current?.name ?? "Select project"} className="h-9 border border-sidebar-border bg-card font-medium group-data-[collapsible=icon]:border-0 group-data-[collapsible=icon]:bg-transparent">
                    <Boxes className="size-4" />
                    <span className="truncate">{current?.name ?? "Select project"}</span>
                    <ChevronsUpDown className="ml-auto size-3.5 text-muted-foreground" />
                  </SidebarMenuButton>
                </DropdownMenuTrigger>
                <DropdownMenuContent className="w-56" align="start">
                  <DropdownMenuLabel className="text-eyebrow py-1">Projects</DropdownMenuLabel>
                  {(projects ?? []).map((p) => (
                    <DropdownMenuItem key={p.id} onClick={() => navigate(`/p/${p.id}/dashboard`)}>
                      <span className="truncate">{p.name}</span>
                      {p.id === pid && <Check className="ml-auto size-4" />}
                    </DropdownMenuItem>
                  ))}
                  <DropdownMenuSeparator />
                  <DropdownMenuItem onClick={() => navigate(`/p/${pid}/org/projects`)}>
                    <FolderKanban className="mr-2 size-4" /> All projects
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarHeader>

        <SidebarContent>
          {gatedGroups.map((g) => (
            <SidebarGroup key={g.label}>
              <SidebarGroupLabel>{g.label}</SidebarGroupLabel>
              <SidebarGroupContent>
                <SidebarMenu>
                  {g.items.map((it) => (
                    <SidebarMenuItem key={it.to}>
                      <SidebarMenuButton
                        asChild
                        tooltip={it.label}
                        isActive={location.pathname.startsWith(it.to)}
                      >
                        <NavLink to={it.to}>
                          <it.icon className="size-4" />
                          <span>{it.label}</span>
                        </NavLink>
                      </SidebarMenuButton>
                    </SidebarMenuItem>
                  ))}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          ))}
        </SidebarContent>
        <ConsoleVersion version={menu.data?.version} />
      </Sidebar>

      <SidebarInset>
        <header className="sticky top-0 z-20 flex h-[var(--navbar-height)] shrink-0 items-center gap-2 border-b border-border-strong bg-background px-4 md:px-6">
          <SidebarTrigger />

          {/* Search: full trigger ≥md, icon-only below. */}
          <button
            type="button"
            className="hidden h-8 w-60 cursor-pointer items-center gap-2 border border-input bg-card pr-1.5 pl-2.5 font-mono text-[0.8125rem] text-muted-foreground outline-none transition-colors hover:border-border-strong hover:text-foreground focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring md:flex"
            onClick={() => setSearchOpen(true)}
          >
            <SearchIcon className="size-4 shrink-0" aria-hidden="true" />
            <span className="truncate">Search…</span>
            <Kbd className="ml-auto">⌘K</Kbd>
          </button>
          <Button
            variant="ghost"
            size="icon"
            className="md:hidden"
            aria-label="Search"
            onClick={() => setSearchOpen(true)}
          >
            <SearchIcon className="size-4" />
          </Button>

          <div className="ml-auto flex items-center gap-1.5">
            <Button variant="ghost" size="sm" asChild>
              <NavLink to="/docs">
                <BookOpen className="size-4" />
                <span className="max-md:sr-only">Docs</span>
              </NavLink>
            </Button>
            <ThemeMenu />
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="outline" size="sm" className="gap-2 px-1.5 font-sans text-sm font-normal tracking-normal normal-case has-[>svg]:px-1.5">
                  <span className={cn("flex size-5 items-center justify-center bg-foreground font-mono text-[11px] font-semibold text-background")}>
                    {initial}
                  </span>
                  <span className="hidden max-w-44 truncate pr-1 lg:inline">{email ?? "Account"}</span>
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-60">
                {/* Identity first (the email people recognize); the opaque OIDC
                    subject stays visible but demoted to fine print. */}
                <DropdownMenuLabel className="flex flex-col gap-0.5">
                  <span className="truncate font-medium">{email ?? "Account"}</span>
                  <span className="truncate font-mono text-[11px] font-normal text-muted-foreground">
                    {auth.user?.profile.sub}
                  </span>
                </DropdownMenuLabel>
                <DropdownMenuSeparator />
                <DropdownMenuItem onClick={() => navigate(`/p/${pid}/account`)}>
                  <UserCircle className="mr-2 size-4" /> Account settings
                </DropdownMenuItem>
                <DropdownMenuItem onClick={() => void auth.signoutRedirect()}>
                  <LogOut className="mr-2 size-4" /> Sign out
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </header>
        <SearchModal pid={pid} open={searchOpen} onOpenChange={setSearchOpen} />
        <main className="flex-1 px-4 py-6 md:px-6">
          <div className="mx-auto w-full max-w-6xl">
            <ProjectStatusNotice pid={pid} init={init} />
            {hidden === "pending" ? null : hidden && menu.isLoadingError ? (
              // Not read is not the same as not offered: do not say that the operator left it out.
              <EmptyState
                title="This project's menu could not be loaded"
                hint={`It says whether this project has ${hidden.label}. Try again in a moment.`}
                action={<Button variant="outline" onClick={() => void menu.refetch()}>Retry</Button>}
              />
            ) : hidden ? (
              <EmptyState
                title={`${hidden.label} is not available in this project`}
                hint="Your operator has not enabled it for this project's location."
              />
            ) : (
              <Outlet />
            )}
          </div>
        </main>
      </SidebarInset>
    </SidebarProvider>
  )
}
