import { Suspense, lazy, useEffect } from "react"
import { BrowserRouter, Navigate, Route, Routes, useLocation, useNavigate } from "react-router-dom"
import { ErrorResponse } from "oidc-client-ts"
import { useAuth, useSigninWithoutInteraction } from "@/lib/auth"
import { hasPendingReturnPath, setReturnPath, takeReturnPath } from "@/lib/signin"
import { AppShell } from "@/components/layout/AppShell"
import { LoginPage } from "@/pages/Login"
import { HomePage } from "@/pages/Home"
import { DashboardPage } from "@/pages/Dashboard"
import { ServersPage } from "@/pages/servers/ServersPage"
import { ServerDetailPage } from "@/pages/servers/ServerDetailPage"

// Lazy page groups (built out under src/pages/**).
const lazyPage = (loader: () => Promise<{ default: React.ComponentType }>) => {
  const C = lazy(loader)
  return (
    <Suspense fallback={<div className="py-20 text-center text-muted-foreground">Loading…</div>}>
      <C />
    </Suspense>
  )
}

function Protected({ children }: { children: React.ReactNode }) {
  const auth = useAuth()
  const signingIn = useSigninWithoutInteraction()
  if (auth.isLoading || signingIn) {
    return <div className="flex min-h-screen items-center justify-center text-muted-foreground">Checking session…</div>
  }
  if (!auth.isAuthenticated) return <LoginPage />
  return <>{children}</>
}

// After a sign-in, back to the page that asked for it (an invitation link, a deep link). The sign-in callback keeps
// it only when it is a path of this console (lib/signin.ts); the router navigates to it. A callback that failed
// (login_required after a sign-in without interaction, or an error) goes back there too, which also takes its
// parameters out of the address bar: the login page shows on that page.
function ReturnAfterSignIn() {
  const auth = useAuth()
  const navigate = useNavigate()
  useEffect(() => {
    if (!auth.isAuthenticated) return
    const to = takeReturnPath()
    if (to && to !== "/") navigate(to, { replace: true })
  }, [auth.isAuthenticated, navigate])
  useEffect(() => {
    if (auth.error?.source !== "signinCallback") return
    const failed = auth.error.innerError
    setReturnPath(failed instanceof ErrorResponse ? failed.state : undefined)
    navigate(takeReturnPath(), { replace: true })
  }, [auth.error, navigate])
  return null
}

// Don't mount HomePage at the callback URL while a deep link is pending.
// A fast projects response can otherwise replace it with the first dashboard.
function HomeAfterSignIn() {
  // Returning to / with a query or fragment reuses this route. Recheck the
  // pending path after the router navigates, even when the pathname is unchanged.
  useLocation()
  return hasPendingReturnPath() ? null : <HomePage />
}

export default function App() {
  return (
    <BrowserRouter>
      <ReturnAfterSignIn />
      <Routes>
        <Route
          path="/"
          element={
            <Protected>
              <HomeAfterSignIn />
            </Protected>
          }
        />
        <Route
          path="/p/:pid"
          element={
            <Protected>
              <AppShell />
            </Protected>
          }
        >
          <Route index element={<Navigate to="dashboard" replace />} />
          <Route path="dashboard" element={<DashboardPage />} />

          {/* Compute */}
          <Route path="servers" element={<ServersPage />} />
          <Route path="servers/new" element={lazyPage(() => import("@/pages/servers/CreateServerPage"))} />
          <Route path="servers/:resourceId" element={<ServerDetailPage />} />
          <Route
            path="servers/:resourceId/console"
            element={lazyPage(() => import("@/pages/servers/ServerConsolePage"))}
          />
          <Route path="keypairs" element={lazyPage(() => import("@/pages/compute/KeypairsPage"))} />
          <Route path="images" element={lazyPage(() => import("@/pages/compute/ImagesPage"))} />

          {/* Storage */}
          <Route path="volumes" element={lazyPage(() => import("@/pages/storage/VolumesPage"))} />
          <Route path="snapshots" element={lazyPage(() => import("@/pages/storage/SnapshotsPage"))} />
          <Route path="object-storage" element={lazyPage(() => import("@/pages/storage/BucketsPage"))} />
          <Route path="object-storage/:resourceId" element={lazyPage(() => import("@/pages/storage/BucketExplorePage"))} />
          <Route path="s3-keys" element={lazyPage(() => import("@/pages/storage/S3KeysPage"))} />
          <Route path="file-shares" element={lazyPage(() => import("@/pages/storage/FileSharesPage"))} />
          <Route path="dns" element={lazyPage(() => import("@/pages/network/DnsZonesPage"))} />

          {/* Network */}
          <Route path="networks" element={lazyPage(() => import("@/pages/network/NetworksPage"))} />
          <Route path="networks/:resourceId" element={lazyPage(() => import("@/pages/network/NetworkDetailPage"))} />
          <Route path="load-balancers" element={lazyPage(() => import("@/pages/network/LoadBalancersPage"))} />
          <Route path="load-balancers/:resourceId" element={lazyPage(() => import("@/pages/network/LoadBalancersPage").then((m) => ({ default: m.LoadBalancerDetailPage })))} />
          <Route path="certificates" element={lazyPage(() => import("@/pages/network/CertificatesPage"))} />
          <Route path="security-groups" element={lazyPage(() => import("@/pages/network/SecurityGroupsPage"))} />
          <Route path="security-groups/:resourceId" element={lazyPage(() => import("@/pages/network/SecurityGroupDetailPage"))} />

          {/* Platform */}
          <Route path="kubernetes" element={lazyPage(() => import("@/pages/platform/KubernetesPage"))} />
          <Route path="kubernetes/:resourceId" element={lazyPage(() => import("@/pages/platform/KubernetesClusterDetailPage"))} />
          <Route path="databases" element={lazyPage(() => import("@/pages/platform/DatabasesPage"))} />
          <Route path="databases/:resourceId" element={lazyPage(() => import("@/pages/platform/DatabaseDetailPage"))} />
          <Route path="sandboxes" element={lazyPage(() => import("@/pages/platform/SandboxesPage"))} />
          <Route path="functions" element={lazyPage(() => import("@/pages/platform/FunctionsPage"))} />
          <Route path="registry" element={lazyPage(() => import("@/pages/registry/RegistryPage"))} />

          {/* Billing */}
          {/* One page: the layout holds the title, summary strip and tabs; each tab is a child route. */}
          <Route path="billing" element={lazyPage(() => import("@/pages/billing/BillingLayout"))}>
            <Route index element={<Navigate to="funds" replace />} />
            <Route path="funds" element={lazyPage(() => import("@/pages/billing/FundsPage"))} />
            <Route path="cards" element={lazyPage(() => import("@/pages/billing/CardsPage"))} />
            <Route path="history" element={lazyPage(() => import("@/pages/billing/HistoryPage"))} />
            <Route path="savings" element={lazyPage(() => import("@/pages/billing/SavingsPage"))} />
            <Route path="credits" element={lazyPage(() => import("@/pages/billing/CreditsPage"))} />
          </Route>
          {/* A bill is a sub-page of History, outside the tabs. */}
          <Route path="billing/history/bills/:billId" element={lazyPage(() => import("@/pages/billing/BillDetailPage"))} />

          {/* Custom menu ("More") */}
          <Route path="more/:slug" element={lazyPage(() => import("@/pages/MorePage"))} />

          {/* Organization */}
          <Route path="org/billing" element={lazyPage(() => import("@/pages/org/OrgBillingPage"))} />
          <Route path="org/members" element={lazyPage(() => import("@/pages/org/MembersPage"))} />
          <Route path="org/projects" element={lazyPage(() => import("@/pages/org/ProjectsPage"))} />
          <Route path="org/audit" element={lazyPage(() => import("@/pages/org/AuditPage"))} />
          <Route path="org/roles" element={lazyPage(() => import("@/pages/org/RolesPage"))} />
          <Route path="org/sso" element={lazyPage(() => import("@/pages/org/SsoPage"))} />
          <Route path="org/settings" element={lazyPage(() => import("@/pages/org/OrgSettingsPage"))} />
          <Route path="account" element={lazyPage(() => import("@/pages/account/AccountPage"))} />
        </Route>
        {/* Invite accept/decline (email deep-links: /join-project and /join-organization ?invite-token=…) */}
        <Route
          path="/join-project"
          element={
            <Protected>
              {lazyPage(() => import("@/pages/JoinProjectPage"))}
            </Protected>
          }
        />
        <Route
          path="/join-organization"
          element={
            <Protected>
              {lazyPage(() => import("@/pages/JoinProjectPage"))}
            </Protected>
          }
        />
        <Route
          path="/join/:token"
          element={
            <Protected>
              {lazyPage(() => import("@/pages/JoinProjectPage"))}
            </Protected>
          }
        />
        {/* Public documentation (no auth) — markdown-driven, see src/docs/. */}
        <Route path="/docs" element={lazyPage(() => import("@/pages/docs/DocsPage"))} />
        <Route path="/docs/*" element={lazyPage(() => import("@/pages/docs/DocsPage"))} />
        <Route path="*" element={<Navigate to="/" replace />} />
      </Routes>
    </BrowserRouter>
  )
}
