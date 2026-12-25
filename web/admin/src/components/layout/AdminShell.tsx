import { NavLink, Outlet, useLocation } from "react-router-dom"
import {
  Banknote, Blocks, BookOpen, Boxes, Building2, Check, CheckSquare, Cloud, CreditCard, FileClock, FileText,
  FolderKanban, Gauge, KeyRound, LayoutDashboard, ListChecks, LogIn, LogOut, Mail, Menu as MenuIcon,
  Monitor, Moon, PackageCheck, Percent, PiggyBank, Receipt, Search as SearchIcon, Server, Settings2, Shield, Sun, Tag, Users, Wallet,
} from "lucide-react"
import { useEffect, useState } from "react"
import { useAdminMe, useAuth } from "@/lib/auth"
import { useAdminGet } from "@/lib/hooks"
import { useTheme, type ThemePref } from "@/lib/theme"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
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
import { hasPermission } from "@/lib/permissions"
import { adminRoleLabel } from "@/lib/roles"
import { cn } from "@/lib/utils"
import SearchModal from "@/components/search-modal"
import { ConsoleVersion } from "./ConsoleVersion"
import { SETUP_READ_PERMS } from "@/pages/setup/shared"
import { NewerVersion, UpdateCheckNotice } from "./UpdateCheck"

// Mirrors the OLD admin's structure: Dashboard · Client Area (users → cloud
// resources, in the old sidebar order) · System (the old Settings areas).
// Every item carries the old app's requiredPermission and is hidden unless
// /admin/me grants it; Validations additionally needs the billing
// configuration's autoActivationFlow to enable billing-profile validation.
type Item = {
  to: string
  label: string
  icon: React.ComponentType<{ className?: string }>
  permission?: string | string[] // every one is needed
  special?: "validations"
}
type Group = { label: string; items: Item[] }

const groups: Group[] = [
  {
    label: "Overview",
    items: [{ to: "/dashboard", label: "Dashboard", icon: LayoutDashboard }],
  },
  {
    label: "Client area",
    items: [
      { to: "/clients/users", label: "Users", icon: Users, permission: "admin:user:read" },
      { to: "/clients/projects", label: "Projects", icon: FolderKanban, permission: "admin:project:read" },
      { to: "/clients/organizations", label: "Organizations", icon: Building2, permission: "admin:organization:read" },
      { to: "/clients/billing-profiles", label: "Billing profiles", icon: Wallet, permission: "admin:billing_profile:read" },
      { to: "/clients/validations", label: "Validations", icon: CheckSquare, permission: "admin:billing_profile:read", special: "validations" },
      { to: "/clients/bills", label: "Customer bills", icon: Receipt, permission: "admin:bill:read" },
      { to: "/clients/cloud-resources", label: "Cloud resources", icon: Server, permission: "admin:cloud_resource:read" },
      { to: "/clients/transactions", label: "Transactions", icon: CreditCard, permission: "admin:transaction:read" },
      { to: "/clients/bank-transfers", label: "Bank transfers", icon: Banknote, permission: "admin:transaction:read" },
    ],
  },
  {
    label: "System",
    items: [
      { to: "/setup", label: "Platform setup", icon: ListChecks, permission: SETUP_READ_PERMS },
      { to: "/system/configuration", label: "Platform", icon: FileText, permission: "admin:platform_config:read" },
      { to: "/system/price-plans", label: "Price plans", icon: Tag, permission: "admin:price_plan:read" },
      { to: "/system/billing-configuration", label: "Billing configuration", icon: Gauge, permission: "admin:billing_config:read" },
      { to: "/system/menu", label: "Custom menu", icon: MenuIcon, permission: "admin:menu:manage" },
      { to: "/system/taxes", label: "Taxes", icon: Percent, permission: "admin:tax:read" },
      { to: "/system/templates", label: "Message templates", icon: Mail, permission: "admin:message_template:read" },
      { to: "/system/catalog", label: "Instances", icon: Blocks, permission: "admin:flavor_category:manage" },
      { to: "/system/pve-flavors", label: "Flavors (Proxmox)", icon: Blocks, permission: "admin:service:read" },
      { to: "/system/cloud-providers", label: "Cloud providers", icon: Cloud, permission: "admin:service:read" },
      { to: "/system/template-updates", label: "Template updates", icon: PackageCheck, permission: "admin:service:read" },
      { to: "/platform", label: "Managed services", icon: Boxes, permission: "admin:service:read" },
      { to: "/system/savings-plans", label: "Savings plans", icon: PiggyBank, permission: "admin:savings_plan:read" },
      { to: "/system/promotions", label: "Promotion codes", icon: Gauge, permission: "admin:promotional_credit:manage" },
      { to: "/system/integrations", label: "Integrations", icon: Settings2, permission: "admin:integration:read" },
      { to: "/system/roles", label: "Admin permissions", icon: Shield, permission: "admin:permission:read" },
      { to: "/system/hmac-keys", label: "API keys", icon: KeyRound, permission: "admin:hmac_key:manage" },
      { to: "/system/sso", label: "Organization SSO", icon: Shield, permission: "admin:sso:manage" },
      { to: "/system/sign-in-providers", label: "Sign-in providers", icon: LogIn, permission: "admin:sso:manage" },
      { to: "/audit", label: "Audit log", icon: FileClock, permission: "admin:audit:read" },
    ],
  },
]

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

export function AdminShell() {
  const auth = useAuth()
  const location = useLocation()
  const { data: me } = useAdminMe()
  // Validations visibility follows the old app: hidden unless the billing
  // configuration enables billing-profile validation in its activation flow.
  const { data: billingCfg } = useAdminGet<Record<string, any>>("/admin/billing/configuration/current")
  const validationMode = billingCfg?.autoActivationFlow?.billingProfileValidation as string | undefined
  const validationsVisible = validationMode === "REQUIRED" || validationMode === "ALTERNATIVE"

  const visibleGroups = groups
    .map((g) => ({
      ...g,
      items: g.items.filter((it) => {
        if (![it.permission].flat().every((p) => hasPermission(me?.permissions, p))) return false
        if (it.special === "validations" && !validationsVisible) return false
        return true
      }),
    }))
    .filter((g) => g.items.length > 0)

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

  const email = me?.email ?? auth.user?.profile.preferred_username
  const initial = (email ?? "?").slice(0, 1).toUpperCase()

  return (
    <SidebarProvider style={{ "--sidebar-width": "16rem" } as React.CSSProperties}>
      <Sidebar collapsible="icon">
        <SidebarHeader className="gap-0 p-0">
          {/* Wordmark + admin chip; collapses to the dot mark on the icon rail. */}
          <div className="flex h-[var(--navbar-height)] shrink-0 items-center gap-2.5 border-b border-sidebar-border px-4 group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:px-0">
            <NavLink to="/dashboard" className="flex items-center gap-2">
              <span className="font-display text-[1.0625rem] font-semibold tracking-tight text-sidebar-foreground group-data-[collapsible=icon]:hidden">
                ProxCloud<span className="text-primary">.</span>
              </span>
              <span className="hidden size-6 items-center justify-center bg-primary font-display text-sm font-bold text-primary-foreground group-data-[collapsible=icon]:flex">
                S
              </span>
            </NavLink>
            <span className="border border-sidebar-border px-1.5 py-px font-mono text-[0.625rem] leading-4 font-medium tracking-[0.08em] text-sidebar-foreground uppercase group-data-[collapsible=icon]:hidden">
              admin
            </span>
          </div>
        </SidebarHeader>

        <SidebarContent>
          {visibleGroups.map((g) => (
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
        <NewerVersion />
        <ConsoleVersion version={me?.version} />
      </Sidebar>

      <SidebarInset>
        <header className="sticky top-0 z-20 flex h-[var(--navbar-height)] shrink-0 items-center gap-2 border-b border-border-strong bg-background px-4 md:px-6">
          <SidebarTrigger />

          {/* Page jump: full trigger ≥md, icon-only below. */}
          <button
            type="button"
            className="hidden h-8 w-60 cursor-pointer items-center gap-2 border border-input bg-card pr-1.5 pl-2.5 font-mono text-[0.8125rem] text-muted-foreground outline-none transition-colors hover:border-border-strong hover:text-foreground focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring md:flex"
            onClick={() => setSearchOpen(true)}
          >
            <SearchIcon className="size-4 shrink-0" aria-hidden="true" />
            <span className="truncate">Go to page…</span>
            <Kbd className="ml-auto">⌘K</Kbd>
          </button>
          <Button
            variant="ghost"
            size="icon"
            className="md:hidden"
            aria-label="Go to page"
            onClick={() => setSearchOpen(true)}
          >
            <SearchIcon className="size-4" />
          </Button>

          <div className="ml-auto flex items-center gap-1.5">
            <Button variant="ghost" size="sm" asChild>
              <NavLink to="/docs">
                <BookOpen className="size-4" />
                <span className="hidden md:inline">Docs</span>
              </NavLink>
            </Button>
            <ThemeMenu />
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="outline" size="sm" className="gap-2 px-1.5 font-sans text-sm font-normal tracking-normal normal-case has-[>svg]:px-1.5">
                  <span className={cn("flex size-5 items-center justify-center bg-foreground font-mono text-[11px] font-semibold text-background")}>
                    {initial}
                  </span>
                  <span className="hidden max-w-44 truncate pr-1 lg:inline">{email ?? adminRoleLabel(me?.role) ?? "Admin"}</span>
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuLabel className="font-mono text-xs">{email}</DropdownMenuLabel>
                {me?.role && (
                  <DropdownMenuLabel className="pt-0 text-eyebrow">{adminRoleLabel(me.role)}</DropdownMenuLabel>
                )}
                <DropdownMenuSeparator />
                <DropdownMenuItem onClick={() => void auth.signoutRedirect()}>
                  <LogOut className="mr-2 size-4" /> Sign out
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </header>
        <SearchModal groups={visibleGroups} open={searchOpen} onOpenChange={setSearchOpen} />
        <main className="flex-1 px-4 py-6 md:px-6">
          <div className="mx-auto w-full max-w-6xl">
            {me?.maintenanceOff && (
              <Alert variant="destructive" className="mb-6">
                <AlertTitle className="line-clamp-none">Maintenance jobs are off</AlertTitle>
                <AlertDescription>
                  <p>
                    The portal does no upkeep of its own, as after a restore that was started with <code>--no-maintenance</code>. When you
                    have checked the data, turn them on again: <code>./proxcloud-up.sh install --maintenance</code>,{" "}
                    <code>api.jobs.maintenanceEnabled: true</code> in the chart's values, or{" "}
                    <code>jobs.maintenance_enabled: true</code> in the installer's configuration. They charge nothing. The job scheduler
                    has a switch of its own: turn it on again too if it was on before.
                  </p>
                </AlertDescription>
              </Alert>
            )}
            <UpdateCheckNotice />
            <Outlet />
          </div>
        </main>
      </SidebarInset>
    </SidebarProvider>
  )
}
