package platformlife

// preflight.go — POST …/preflight and, later, a run's first stage (design §7, §8.1 to §8.5): read-only checks of the
// flags, the two platform tokens, the portal token's fence and mint grant, the stores, the image placement and the
// platform network against layer 0. Every row has P2's shape, {id, status, message}; a row that cannot be read fails.

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
)

// Check statuses, as the Proxmox connection test's rows.
const (
	CheckOK   = "ok"
	CheckWarn = "warn"
	CheckFail = "fail"
)

// Check is one row of the preflight. The ids are part of the API (docs/api.md): flags, scheduler (a warning, present only while the job scheduler is off), spec, network, bridge (a failure before the
// first install, a warning after it), isolation (a warning when the rules in place differ from the provider's settings only in what names the installation's own sandbox range, which a run writes itself),
// tenant-network and tenant-path (a warning or ok, never a failure; absent when the provider names no zone), sandbox (present while spec.sandbox asks for sandboxes), csi-vmid (a warning or ok, never a failure), credentials,
// machines (a warning or ok, never a failure; absent while the installation has no VM), kamaji-cpu (a warning or ok, never a failure; absent until a machine of the group kamaji has run for half an hour), nodes (a warning or ok, never a failure; absent while the platform cluster cannot be read), certificates (a warning or ok, never a failure; absent while the seed or the platform cluster cannot be read), capacity (a failure before the first install; after it a warning, and a failure only where the settings make a control plane larger than the one a run built and it does not fit; a warning when it cannot be read; absent while the CAPI token is not stored), privileges:capi, privileges:csi, privileges:kubemint, mint-scope, pool-fence, token-scope, iso-store-visibility,
// boot-iso-grant, boot-iso, placement, argocd-access (present while spec.access.argocd is set: a failure on an address or networks Validate refuses, a warning when the operator networks contain a Proxmox node's address), boot-store (a failure when the store is missing or takes no disk image, a warning
// when it holds other VMs' disks), pve-api-rule (a warning or ok, never a failure), seed-backup (a warning or ok, never a failure; present once the installation has a seed VM), images, registry-* (present while spec.registry is enabled: registryChecks), block-volumes (a warning or ok, never a failure; the admin handler adds it, last). A run's first stage fails preflight_failed with the failed rows as its items, or
// isolation_not_enforced when isolation is the only one.
type Check struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

// Preflight is what one preflight reads.
type Preflight struct {
	Installation      *Installation
	Site              Site
	Allow             []string     // the provider's sandbox endpoints (es.PVESandboxEndpoints), part of the isolation rules
	MintStores        []string     // the stores a tenant cluster's token gets a row on (MintScopeOf)
	MintZones         []string     // the zones of the tenants' networks (MintScopeOf)
	Portal            *pve.Service // the portal token
	ProviderDisabled  bool         // the provider's status is DISABLED: a provider sync skips it, so none writes its isolation rules
	CAPI, CSI         *pve.Client  // the platform tokens; nil when not stored
	TemplateUpdatesVM bool         // PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED
	GitHub            bool         // a GitHub integration is saved
	// SchedulerOff: the job scheduler does not run (PROXCLOUD_JOBS_SCHEDULER_ENABLED): row scheduler, a warning.
	SchedulerOff bool
	// Seed and Workload are the seed's and the platform cluster's API (RollClients) for rows nodes and certificates; nil = no row.
	Seed, Workload *kamajik8s.Client
	// Blocked reports a digest on the template update blocklist (templateupdates.Receipts.Blocked).
	Blocked func(ctx context.Context, digest string) (bool, error)
	// Certificates are the operator's stored certificates (Secrets.Certificates), for the spec row.
	Certificates map[string]*OperatorCertificate
	// StoreACME is the sealed gateway ACME solver token (Secrets.StoreACME), for the spec and tls rows.
	StoreACME *StoreACME
	// Registry are the registry's keys and token (Secrets.Registry), for the spec row and to read how full its volume is.
	Registry *RegistrySecrets
}

// providerDisabled is what the isolation row adds for a disabled provider: its messages send the operator to a
// provider sync, and the sync leaves a disabled provider out without a log line.
const providerDisabled = "the provider is disabled, and a provider sync skips a disabled provider; enable it under Cloud providers, then run a provider sync"

// SiteOf is the site of a Proxmox provider, without the live management networks.
func SiteOf(es *externalservice.ExternalService) Site {
	n := es.PVENetworkConfig()
	site := Site{CIDRPool: n.CIDRPool, Blocked: n.BlockedCIDRs, Sandbox: n.SandboxCIDRs, PoolPrefix: es.PVEPoolPrefix()}
	if sb, ok := es.PVESandboxConfig(); ok {
		site.SandboxPool, site.SandboxOwner = sb.Pool, sb.Owner
	}
	for _, p := range n.PublicNetworks {
		site.Public = append(site.Public, p.CIDR)
	}
	if z, ok := n.Zones[n.DefaultZone]; ok {
		site.DefaultZone, site.DefaultZoneKind, site.DefaultZoneNoDHCP = n.DefaultZone, z.Type(), z.NoDHCP
		site.DefaultZoneExitNodes = z.ExitNodes
	}
	return site
}

// MintScopeOf names what pve.KubeMintPrivileges reads on a Proxmox provider beside the parents: the store of every
// storage profile that can hold a boot disk, on every node (a tenant cluster boots from one of them, by the node its
// image is on: kamajiStorage), the ISO store, the import store, and every zone the provider names. Sorted, each once.
func MintScopeOf(es *externalservice.ExternalService) (stores, zones []string) {
	stores = []string{es.PVEBootISOStorage(), es.PVEImportStorage()}
	for _, p := range es.PVEStorageProfiles() {
		if p.BootDisk() {
			for _, s := range p.Storages {
				stores = append(stores, s)
			}
		}
	}
	for z := range es.PVENetworkConfig().Zones {
		zones = append(zones, z)
	}
	slices.Sort(stores)
	slices.Sort(zones)
	stores = slices.DeleteFunc(slices.Compact(stores), func(s string) bool { return s == "" })
	return stores, zones
}

// TokenClient is the provider's PVE connection with tok in place of the portal token (as PVECSIGatewayConfig does).
func TokenClient(es *externalservice.ExternalService, tok *TokenCredential) (*pve.Client, error) {
	if tok == nil {
		return nil, nil
	}
	cfg := es.PVEConfig()
	cfg.TokenID, cfg.Secret = tok.TokenID, tok.Secret
	cfg.SeedInventoryTokenID, cfg.SeedInventorySecret = "", ""
	return pve.New(cfg)
}

// isolationRow is the row isolation: the platform's addresses are blocked networks, and the cluster firewall holds
// the provider's isolation rules (site.Mgmt and mgmt are the nodes' networks, read complete).
func (p Preflight) isolationRow(ctx context.Context, site Site, mgmt []string) Check {
	in := p.Installation
	fail := func(msg string) Check { return Check{ID: "isolation", Status: CheckFail, Message: msg} }
	ok := func(msg string) Check { return Check{ID: "isolation", Status: CheckOK, Message: msg} }
	// Layer 0 drops tenant traffic to the management and blocked networks only.
	if unf := in.Unfenced(append(slices.Clone(site.Blocked), mgmt...)); len(unf) > 0 {
		return fail("Tenants could reach the seed, the API VIP or the node range: " + strings.Join(unf, ", ") +
			" are not in the provider's blockedCidrs. Saving the settings adds them (step 1, Save settings; or by hand under Cloud providers, config.network.blockedCidrs); then run a provider sync so the cluster firewall drops them (with this installation saved it needs no project).")
	}
	switch err := p.Portal.CheckIsolation(ctx, site.CIDRPool, site.Blocked, site.Sandbox, p.Allow...); {
	case err != nil && p.ownSandboxOnly(ctx, site):
		// Never a failure: a run writes exactly these rules itself, in the step that adds or removes the range
		// (sandboxIsolation), so it must not be stopped at its first stage for their absence. On the lab that
		// stopped the apply that switches sandboxes off, when it was needed. The check's own words are left out:
		// they send the operator to a provider sync or to the datacenter firewall, and neither is needed here.
		return Check{ID: "isolation", Status: CheckWarn, Message: "The cluster firewall drops tenant traffic to the seed, the API VIP and the node range. " +
			"Its isolation rules differ from the provider's settings only in what names this installation's own sandbox range (" + strings.Join(in.ownSandboxCIDRs(), ", ") +
			"): the DROPs of that range and the ACCEPTs of its machines' own cluster are missing, or are left over. The next apply writes them itself in stage cluster, " +
			"or takes them away when sandboxes are switched off; no provider sync is needed, and until then no sandbox provider passes its isolation gate."}
	case errors.Is(err, pve.ErrIsolationPending) && p.ProviderDisabled:
		return ok("The platform addresses are blocked networks. No cluster firewall rule is written yet: " + providerDisabled + ".")
	case errors.Is(err, pve.ErrIsolationPending):
		return ok("The platform addresses are blocked networks; the cluster firewall rules are written by the next provider sync (with this installation saved it needs no project), or with the first tenant network.")
	case err != nil && p.ProviderDisabled:
		return fail("No provider sync writes or repairs these rules: " + providerDisabled + ". " + err.Error())
	case err != nil:
		return fail(err.Error())
	}
	return ok("The cluster firewall drops tenant traffic to the seed, the API VIP and the node range.")
}

// ownSandboxOnly reports that the isolation rules in place differ from the provider's settings in nothing but what
// names this installation's own sandbox range (pve.IsolationDiffersOnlyIn): the state between the run's write of
// the range on the provider and its write of the rules, or what a release that left the rules to a provider sync
// left behind. Any other difference (another pool, a blocked network missing, a disabled rule, no rule at all with
// tenant networks in place) is none of this, and the row fails as before.
func (p Preflight) ownSandboxOnly(ctx context.Context, site Site) bool {
	own := p.Installation.ownSandboxCIDRs()
	if len(own) == 0 {
		return false
	}
	only, err := p.Portal.IsolationDiffersOnlyIn(ctx, own, site.CIDRPool, site.Blocked, site.Sandbox, p.Allow...)
	return err == nil && only
}

// OK reports whether no check failed.
func OK(checks []Check) bool {
	return !slices.ContainsFunc(checks, func(c Check) bool { return c.Status == CheckFail })
}

// Run runs every check it can and returns one row each.
func (p Preflight) Run(ctx context.Context) []Check {
	in := p.Installation
	if p.Portal == nil && in.ObjectStoreBlocked() {
		// With no Proxmox connection the other checks cannot run: the store row alone.
		return []Check{{ID: CodeObjectStorePreserved, Status: CheckFail, Message: ErrObjectStorePreserved.Error()}}
	}
	s := in.Spec
	var out []Check
	row := func(id string, problems []string, passed string) {
		if len(problems) == 0 {
			out = append(out, Check{ID: id, Status: CheckOK, Message: passed})
			return
		}
		out = append(out, Check{ID: id, Status: CheckFail, Message: strings.Join(problems, "\n")})
	}
	readErr := func(what string, err error) []string { return []string{"Could not read " + what + ": " + err.Error()} }

	var flags []string
	if !p.TemplateUpdatesVM {
		flags = append(flags, "PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED is off: the platform images are imported through Template updates (proxcloud-up.sh install --managed-services).")
	}
	if !p.GitHub {
		flags = append(flags, "No GitHub integration is saved: Template updates finds the platform images through it. Save one under Integrations, GitHub.")
	}
	row("flags", flags, "Managed services and VM template updates are on, and a GitHub integration is saved.")
	// The operator's call (it starts charging), so never a failure: a warning while it is off, and the row all the same
	// while it runs.
	scheduler := Check{ID: "scheduler", Status: CheckOK, Message: SchedulerOnNote}
	if p.SchedulerOff {
		scheduler.Status, scheduler.Message = CheckWarn, SchedulerOffNote
		if in.Spec.sandboxMode() != "" {
			scheduler.Message += SchedulerOffSandboxNote
		}
	}
	out = append(out, scheduler)

	var spec []string
	if err := in.Validate(); err != nil {
		spec = strings.Split(err.Error(), "\n")
	}
	// What the record alone cannot say: whether the cluster chart of this installation's BOM tags a NIC.
	if bom, err := bomOf(in); err == nil && s.Network.VLAN > 0 && !kamaji.ChartHasVLAN(ClusterChartVersion(bom)) {
		spec = append(spec, fmt.Sprintf("spec.network.vlan %d: the platform's BOM (release %s) names cluster chart %s, which cannot tag a NIC; a VLAN tag needs chart %s or newer, so use a bridge or vnet that carries the VLAN untagged",
			s.Network.VLAN, bom.Release, ClusterChartVersion(bom), kamaji.VLANChartVersion))
	}
	spec = append(spec, in.ControlPlaneCountProblems()...)
	spec = append(spec, in.SandboxProblems()...)
	spec = append(spec, in.DatabaseProblems()...)
	spec = append(spec, in.RegistryProblems()...)
	spec = append(spec, in.AutoscaleProblems()...)
	spec = append(spec, in.SandboxTLSProblems(p.Certificates, time.Now())...)
	stored := &Secrets{Certificates: p.Certificates, StoreACME: p.StoreACME, Registry: p.Registry}
	spec = append(spec, in.ObjectStoreTLSProblems(stored, time.Now())...)
	spec = append(spec, in.RegistryTLSProblems(stored, time.Now())...)
	row("spec", spec, "The installation is complete and consistent.")
	if note := in.controlPlaneNote(); note != "" {
		out = append(out, Check{ID: "control-plane-memory", Status: CheckWarn, Message: note})
	}

	mgmt, complete, err := p.Portal.C.ManagementCIDRs(ctx)
	site := p.Site
	site.Mgmt = mgmt
	if s.Network.Routed() && err == nil && complete {
		// A routed network is one the node itself routes: it must not be a network the node is already in.
		var all bool
		if site.NodeAddrs, all, err = p.Portal.C.NodeAddresses(ctx); err == nil {
			complete = all
		}
	}
	var unread []string
	switch {
	case err != nil:
		unread = readErr("the nodes' networks", err)
	case !complete:
		unread = []string{"A Proxmox node did not report its networks, so the platform network cannot be checked against them."}
	}
	if unread != nil {
		row("network", unread, "")
		row("isolation", unread, "")
	} else {
		passed := "The platform network is apart from every tenant, sandbox and public network, and tenants can reach the MetalLB range."
		if s.Network.Routed() {
			passed += " It is routed by the node " + s.Seed.Node + ": everything outside that node (the ProxCloud host, your workstation) needs the route \"" +
				s.Network.Prefix + " via the address of " + s.Seed.Node + "\" to reach the seed and the API address. No check reads that route."
		}
		row("network", in.SiteProblems(site), passed)
		out = append(out, p.isolationRow(ctx, site, mgmt))
	}

	out = append(out, p.bridge(ctx))

	// A warning, never a failure: the platform installs and databases run on any zone. But a tenant cluster's nodes get
	// fixed addresses, and a cluster create on a network whose zone has DHCP is refused. The create reads the live
	// zone (pve.VnetStaticPoolFor) and an existing zone is never changed (pve.EnsureZone), so this row reads it too;
	// a zone not made yet gets DHCP when its kind is simple and its config does not say dhcp: false (pve.ZoneDHCP).
	// Said here so the operator reads it before a tenant does.
	if site.DefaultZone != "" {
		const remedy = " A tenant Kubernetes cluster needs a network without DHCP, so a cluster create on a network of this zone is refused " +
			"(400, \"Worker nodes need a network without DHCP\") until the default zone is an EVPN or a VLAN zone, or a simple zone without DHCP " +
			"(config.network.zones and defaultZone, under Cloud providers; \"dhcp\": false on a simple zone that does not exist yet makes it without, and saving these settings writes that for a default zone whose config says nothing about DHCP). A zone that exists is never changed. A Kubernetes provider with shared workers (cluster.shared) uses no tenant network and is not affected. " +
			"The install and managed databases do not need it."
		zones, err := p.Portal.C.ListSDNZones(ctx)
		i := slices.IndexFunc(zones, func(z pve.SDNZone) bool { return z.Zone == site.DefaultZone })
		switch {
		case err != nil:
			out = append(out, Check{ID: "tenant-network", Status: CheckWarn, Message: "Could not read the SDN zones, so whether the provider's default zone " +
				site.DefaultZone + " has DHCP is not known: " + err.Error() + "." + remedy})
		case i >= 0 && zones[i].DHCP != "":
			out = append(out, Check{ID: "tenant-network", Status: CheckWarn, Message: "The provider's default zone " + site.DefaultZone + " has DHCP in Proxmox." + remedy})
		case i < 0 && site.DefaultZoneKind == "simple" && !site.DefaultZoneNoDHCP:
			out = append(out, Check{ID: "tenant-network", Status: CheckWarn, Message: "The provider's default zone " + site.DefaultZone +
				" is a simple zone that does not exist yet, and its config does not say \"dhcp\": false, so ProxCloud would create it with DHCP. Press Save settings in step 1: the save writes \"dhcp\": false for it." + remedy})
		case i >= 0:
			row("tenant-network", nil, "The provider's default zone "+site.DefaultZone+" has no DHCP in Proxmox: a tenant cluster can use its networks.")
		default:
			row("tenant-network", nil, "The provider's default zone "+site.DefaultZone+" ("+site.DefaultZoneKind+") does not exist yet and is created without DHCP: a tenant cluster can use its networks.")
		}
		out = append(out, p.tenantPath(ctx, site, zones, err))
	}

	if in.Spec.Access.ArgoCD != nil {
		// Every address the nodes hold, on every layout: the management networks alone do not name a node's address
		// (a /32 operator network of the node itself is inside none of their network addresses), nor its leg on the
		// platform bridge.
		addrs, all, aerr := p.Portal.C.NodeAddresses(ctx)
		if c, has := in.argoAccessCheck(addrs, aerr != nil || !all); has {
			out = append(out, c)
		}
	}

	// A warning, never a failure: see pve.CSIVMIDCheck.
	if msg, free, _ := p.Portal.C.CSIVMIDCheck(ctx); free {
		row("csi-vmid", nil, msg)
	} else {
		out = append(out, Check{ID: "csi-vmid", Status: CheckWarn, Message: msg})
	}

	var creds []string
	if p.CAPI == nil {
		creds = append(creds, "The token "+pve.CAPITokenID+" is not stored: "+enrollRemedy)
	}
	if p.CSI == nil {
		creds = append(creds, "The token "+pve.CSITokenID+" is not stored: "+enrollRemedy)
	}
	row("credentials", creds, "Both platform tokens are stored.")

	// A warning, never a failure, and absent before the first machine exists: after a node reboot Proxmox starts only
	// the VMs with onboot, and a stopped machine is started in Proxmox, not by a run.
	if p.CAPI != nil {
		vms, err := platformVMs(ctx, p.CAPI, in)
		var bad []string
		for _, vm := range vms {
			if vm.err != nil {
				bad = append(bad, fmt.Sprintf("VM %d on %s could not be read with %s, so whether it runs and starts when its node boots is not known: %v", vm.vmid, vm.node, pve.CAPITokenID, vm.err))
				continue
			}
			if !vm.running {
				bad = append(bad, fmt.Sprintf("VM %d (%s) on %s is stopped: start it in Proxmox, or as root on %s: qm start %d", vm.vmid, vm.name, vm.node, vm.node, vm.vmid))
			}
			if !vm.onboot {
				bad = append(bad, fmt.Sprintf("VM %d (%s) on %s does not start when its node boots (onboot is off): the next Apply sets it, or as root on %s: qm set %d --onboot 1",
					vm.vmid, vm.name, vm.node, vm.node, vm.vmid))
			}
		}
		switch {
		case err != nil:
			out = append(out, Check{ID: "machines", Status: CheckWarn, Message: "Could not read the platform's VMs with " + pve.CAPITokenID + ", so whether they run is not known: " + err.Error()})
		case len(bad) > 0:
			out = append(out, Check{ID: "machines", Status: CheckWarn, Message: strings.Join(bad, "\n")})
		case len(vms) > 0:
			row("machines", nil, fmt.Sprintf("The platform's %d VMs run and start when their node boots.", len(vms)))
		}
	}

	if c := kamajiCPUCheck(ctx, p.CAPI, in); c != nil {
		out = append(out, *c)
	}

	if c := NodesCheck(ctx, p.Seed, p.Workload); c != nil {
		out = append(out, *c)
	}
	if c := CertificatesCheck(ctx, p.Seed, p.Workload); c != nil {
		out = append(out, *c)
	}

	if p.CAPI != nil {
		out = append(out, p.capacity(ctx))
	}

	privs := func(id string, c *pve.Client, who string, checks []pve.PrivCheck) {
		if c == nil {
			return
		}
		missing, err := c.MissingPrivileges(ctx, checks)
		if err != nil {
			row(id, readErr("the permissions of "+who, err), "")
			return
		}
		for i := range missing {
			missing[i] = who + " lacks " + missing[i] + " (run the managed-services script again: GET /api/v1/admin/setup/proxmox-script?managedServices=true&bootStorage=" + s.Storage.Boot + ", or step 2 of the Managed services page)"
		}
		row(id, missing, who+" holds what it needs.")
	}
	capi := pve.CAPIPrivileges(s.Storage.Boot, s.Storage.ISO)
	// The path Proxmox checks for a NIC of this network, not /sdn/zones alone: a row of the token's own below it
	// replaces what /sdn/zones passes down.
	if path := p.nicPath(ctx); path != "" {
		capi = append(capi, pve.PrivCheck{Path: path, Privs: []string{"SDN.Use"}})
	}
	privs("privileges:capi", p.CAPI, pve.CAPITokenID, capi)
	privs("privileges:csi", p.CSI, pve.CSITokenID, pve.CSIPrivileges(s.Storage.Boot))
	// The paths a mint writes, not their parents alone: a store or zone with a row of its own reads complete on the
	// parent and refuses the cluster token's row (production, 2026-11-17: every tenant cluster create failed on it).
	privs("privileges:kubemint", p.Portal.C, "the portal token", pve.KubeMintPrivileges(p.MintStores, p.MintZones))
	// Once for the row, when a line names a single store or zone: why the parent's grant does not reach it, and which
	// of these lines the script does not fix.
	if c := &out[len(out)-1]; c.ID == "privileges:kubemint" && c.Status == CheckFail && (strings.Contains(c.Message, " on /storage/") || strings.Contains(c.Message, " on /sdn/zones/")) {
		c.Message += "\n" + pve.KubeMintShadowed
	}

	if c := p.sandboxCheck(ctx); c != nil {
		out = append(out, *c)
	}
	if bom, err := bomOf(in); err == nil {
		out = append(out, p.objectStoreChecks(ctx, bom, in)...)
	}
	out = append(out, p.registryChecks(ctx, in)...)
	if c, ok := s.FunctionsPortalCheck(ctx); ok {
		out = append(out, c)
	}

	// The mint grant reaches the users of pve.KubeMintGroup alone. On /access/groups itself (where sites set up before
	// the group hold it) PVE lets the token create an API token for every user of the cluster, root@pam included.
	// And only them: a service user outside the group fails every cluster create and release.
	if held, err := p.Portal.C.HeldPrivileges(ctx, pve.KubeMintForbidden); err != nil {
		row("mint-scope", readErr("the permissions of the portal token", err), "")
	} else if len(held) > 0 {
		row("mint-scope", []string{"the portal token holds " + strings.Join(held, "; ") + ": " + pve.KubeMintNarrowing}, "")
	} else if outside, err := p.Portal.C.KubeMintGroupProblems(ctx); err != nil {
		row("mint-scope", readErr("the users the portal token creates tokens for", err), "")
	} else {
		row("mint-scope", outside, "The portal token may create tokens for the users of the group "+pve.KubeMintGroup+" alone, and both are in it.")
	}

	// The fence: the portal token holds nothing on either platform pool, the CSI token nothing on the seed's.
	var fence []string
	for _, f := range []struct {
		c    *pve.Client
		who  string
		pool string
	}{{p.Portal.C, "the portal token", pve.SystemPool}, {p.Portal.C, "the portal token", pve.SeedPool}, {p.CSI, pve.CSITokenID, pve.SeedPool}} {
		if f.c == nil {
			continue
		}
		have, err := f.c.Permissions(ctx, "/pool/"+f.pool)
		if err != nil {
			fence = append(fence, readErr("the permissions of "+f.who, err)...)
		} else if len(have) > 0 {
			fence = append(fence, fmt.Sprintf("%s holds %d privileges on /pool/%s: it must hold none there (NoAccess)", f.who, len(have), f.pool))
		}
	}
	row("pool-fence", fence, "Neither the portal token nor "+pve.CSITokenID+" reaches the seed's pool, and the portal token does not reach "+pve.SystemPool+".")

	// The rows behind a grant that must go, as far as the portal token may read them (an unreadable list names none).
	acls, _ := p.Portal.C.ListACL(ctx)

	// The platform tokens hold rows on the platform pools and on single stores. A grant on /pool, /storage or /vms
	// (an older setup wrote some, and the script removes no row) would hand whoever reads the token's Secret on the
	// platform cluster every tenant VM and every disk.
	var scope []string
	for _, tk := range []struct {
		c   *pve.Client
		who string
	}{{p.CAPI, pve.CAPITokenID}, {p.CSI, pve.CSITokenID}} {
		if tk.c == nil {
			continue
		}
		for _, path := range []string{"/pool", "/storage", "/vms"} {
			have, err := tk.c.Permissions(ctx, path)
			if err != nil {
				scope = append(scope, readErr("the permissions of "+tk.who, err)...)
			} else if len(have) > 0 {
				scope = append(scope, fmt.Sprintf("%s holds %d privileges on %s, which reaches every tenant's VMs or disks: it must hold none there. Remove the row that grants them, %s. Its rows on the platform pools and stores stay",
					tk.who, len(have), path, pve.TokenACLRemoval(acls, tk.who, path)))
			}
		}
	}
	if p.CAPI != nil || p.CSI != nil {
		row("token-scope", scope, "Neither platform token holds anything on /pool, /storage or /vms as a whole.")
	}

	defs, err := p.Portal.C.ListStorage(ctx)
	defsErr := err
	if p.CAPI != nil {
		var vis []string
		if err != nil {
			vis = readErr("the storages", err)
		} else if msg, seen, err := p.CAPI.ISOVisibilityProblem(ctx, defs, s.Storage.ISO); err != nil {
			vis = readErr("the ISO stores "+pve.CAPITokenID+" sees", err)
		} else if msg != "" {
			// A row is to remove only for a store the token sees and has no use for. Its rows on the ISO and the boot
			// store are the script's: privileges:capi needs them.
			var others []string
			for _, st := range seen {
				if st != s.Storage.ISO && st != s.Storage.Boot {
					others = append(others, "/storage/"+st)
				}
			}
			if len(others) > 0 {
				msg += ". To take the others from " + pve.CAPITokenID + ", " + pve.TokenACLRemoval(acls, pve.CAPITokenID, others...) +
					". Then check again: privileges:capi must stay ok"
			}
			if s.Storage.Boot != s.Storage.ISO && slices.Contains(seen, s.Storage.Boot) {
				msg += ". The boot store " + s.Storage.Boot + " takes ISO images and the token needs its row there: do not remove it, name another boot store or take iso out of its content (boot-iso)"
			}
			vis = []string{msg}
		}
		row("iso-store-visibility", vis, pve.CAPITokenID+" sees one ISO store, "+s.Storage.ISO+".")
	}
	var grant []string
	if err := p.Portal.C.CheckBootISOGrant(ctx, s.Storage.ISO); err != nil {
		grant = []string{err.Error()}
	}
	row("boot-iso-grant", grant, "capmox@pve may upload and delete bootstrap ISOs on "+s.Storage.ISO+".")

	caps, err := p.Portal.C.DetectStorage(ctx)
	if err != nil {
		row("boot-iso", readErr("the storages", err), "")
		row("placement", readErr("the storages", err), "")
	} else {
		var iso []string
		if msg := pve.BootISOProblem(caps, s.Storage.ISO, s.Storage.Boot); msg != "" {
			iso = []string{msg}
		}
		row("boot-iso", iso, s.Storage.ISO+" is node-local, takes ISOs, and is the only ISO store of the boot storage.")
		opts := templateupdates.PlacementOptions(caps, s.Storage.Import)
		var nodes, place []string
		if s.Seed.Mode == SeedVM {
			nodes = append(nodes, s.Seed.Node)
		}
		if s.NodeImage.Mode == ImageBOM {
			for _, c := range s.Clusters {
				nodes = append(nodes, c.ControlPlane.Node)
				for _, g := range c.NodeGroups {
					nodes = append(nodes, g.Nodes...)
				}
			}
			for _, g := range s.sandboxGroups() {
				nodes = append(nodes, g.Nodes...)
			}
		}
		for _, n := range slices.Compact(slices.Sorted(slices.Values(nodes))) {
			if !templateupdates.PlacementAllowed(opts, n, s.Storage.Import, s.Storage.Boot) {
				place = append(place, fmt.Sprintf("Node %s needs %s active with import content and %s with images content.", n, s.Storage.Import, s.Storage.Boot))
			}
		}
		row("placement", place, "Every node an image goes to has the import and the boot store.")
	}
	out = append(out, p.bootStore(ctx, defs, defsErr), p.apiRule(ctx))
	if st := in.Status.Seed; st != nil && st.VMID != 0 && st.Node != "" {
		// A warning only while a move that replaces the seed's k3s waits to be started: no other change needs the backup.
		plan, _ := PlanFor(in, "")
		needed := slices.ContainsFunc([]*Upgrade{plan.Upgrade, plan.Replacement}, func(u *Upgrade) bool { return u.MovesSeed() && !u.InProgress })
		out = append(out, SeedBackupCheck(ctx, p.Portal.C, p.CAPI, in, time.Now(), needed))
	}

	if p.Blocked != nil {
		var blocked []string
		if bom, err := bomOf(p.Installation); err != nil {
			blocked = []string{err.Error()}
		} else {
			for _, im := range []struct {
				want bool
				what string
				d    string
			}{{s.Seed.Mode == SeedVM, "the seed image", bom.Seed.Image.Digest}, {s.NodeImage.Mode == ImageBOM, "the node image", bom.Kubernetes.NodeImage.Digest}} {
				if !im.want {
					continue
				}
				if b, err := p.Blocked(ctx, im.d); err != nil {
					blocked = append(blocked, readErr("the template update blocklist", err)...)
				} else if b {
					blocked = append(blocked, im.what+" "+im.d+" is on the blocklist: "+blockedAdvice(p.Installation))
				}
			}
		}
		row("images", blocked, "Neither BOM image is on the blocklist.")
	}
	if in.ObjectStoreBlocked() {
		// One row among the others: a run holding an approved deleteData drops it (stage validate) and the rest stay
		// in force.
		out = append(out, Check{ID: CodeObjectStorePreserved, Status: CheckFail, Message: ErrObjectStorePreserved.Error()})
	}
	return out
}

// enrollRemedy is the one action that stores a platform token.
const enrollRemedy = "run the root command of step 2 on a node and paste the PC-ENROLL line it prints (PUT …/credentials with enroll); a token that exists already is named by that command with what to do."

// bootStore is the boot-store row. A failure: Proxmox has no such store, or it takes no disk image. A warning: the
// store also holds disks of VMs that are not this platform's. proxmox-csi's token holds Datastore.Allocate on the
// whole boot store, and its secret is readable inside the platform cluster, so whoever reads it there reaches every
// disk on the store (docs/proxmox-permissions.md). The disks are listed with that token, the only one that sees them
// all: the portal token sees a disk only through its VM. Not counted: this installation's machines, the templates of
// the template pool (pve.TemplatePool), and CSI volumes (vm-<id>-pvc-*). A VM of that pool that is no template is
// counted like any other; that includes the VM of a template smoke test or of a tenant path test while it runs.
func (p Preflight) bootStore(ctx context.Context, defs []pve.StorageDef, defsErr error) Check {
	in := p.Installation
	boot := in.Spec.Storage.Boot
	c := Check{ID: "boot-store", Status: CheckOK}
	if defsErr != nil {
		c.Status, c.Message = CheckFail, "Could not read the storages: "+defsErr.Error()
		return c
	}
	i := slices.IndexFunc(defs, func(d pve.StorageDef) bool { return d.Storage == boot })
	switch {
	case i < 0:
		c.Status, c.Message = CheckFail, "Proxmox has no storage "+boot+": name an existing one as the boot store in step 1 (pvesm status lists them), or add it (Datacenter, Storage, Add)."
		return c
	case !slices.Contains(strings.Split(defs[i].Content, ","), "images"):
		c.Status, c.Message = CheckFail, "The boot store "+boot+" does not take disk images, as root on a node: pvesm set "+boot+" --content "+strings.Trim(defs[i].Content+",images", ",")
		return c
	}
	c.Message = "The boot store " + boot + " exists and takes disk images."
	if p.CSI == nil || p.CAPI == nil { // without the CAPI token the platform's own machines would count as others
		c.Message += " Whether it also holds other VMs' disks is read once the tokens " + pve.CAPITokenID + " and " + pve.CSITokenID + " are stored."
		return c
	}
	own := map[int]bool{}
	vms, _ := platformVMs(ctx, p.CAPI, in)
	for _, vm := range vms {
		own[vm.vmid] = true
	}
	if pool, err := p.Portal.C.GetPool(ctx, pve.TemplatePool); err == nil && pool != nil {
		// Only the templates: a VM that runs in the template pool (a clone that kept its template's pool, a VM put
		// there by hand) is as much another VM's disk as one outside it.
		for _, m := range pool.Members {
			if m.Template == 1 {
				own[m.VMID] = true
			}
		}
	}
	nodes := []string{in.Spec.Seed.Node}
	for _, cl := range in.Spec.Clusters {
		nodes = append(nodes, cl.ControlPlane.Node)
		for _, g := range cl.NodeGroups {
			nodes = append(nodes, g.Nodes...)
		}
	}
	for _, g := range in.Spec.sandboxGroups() {
		nodes = append(nodes, g.Nodes...)
	}
	var foreign []int
	for _, node := range slices.Compact(slices.Sorted(slices.Values(nodes))) {
		vols, err := p.CSI.StorageContents(ctx, node, boot, "images", 0)
		if err != nil {
			c.Status, c.Message = CheckWarn, c.Message+" Its content on "+node+" could not be listed with "+pve.CSITokenID+", so whether it also holds other VMs' disks is not known: "+err.Error()
			return c
		}
		for _, v := range vols {
			if v.VMID > 0 && !own[v.VMID] && !strings.Contains(v.VolID, "-pvc-") {
				foreign = append(foreign, v.VMID)
			}
		}
	}
	if foreign = slices.Compact(slices.Sorted(slices.Values(foreign))); len(foreign) == 0 {
		c.Message += " It holds no disk of a VM that is not the platform's."
		return c
	}
	// The ids are the volumes' names (vm-<id>-*), not guests: a volume outlives a VM that was deleted without it.
	// /cluster/nextid answers for every guest of the cluster, also one no token here may read (VMIDFree); an id that
	// cannot be asked is left unmarked.
	ids := make([]string, len(foreign))
	for i, id := range foreign {
		ids[i] = strconv.Itoa(id)
		if free, err := p.Portal.C.VMIDFree(ctx, id); err == nil && free {
			ids[i] += " (no VM has this id: a leftover volume)"
		}
	}
	c.Status = CheckWarn
	c.Message += " It also holds disks of " + strconv.Itoa(len(foreign)) + " other VM ids (" + strings.Join(ids, ", ") + "): tenant servers, VMs of your own, or volumes a deleted VM left. " +
		pve.CSITokenID + " holds Datastore.Allocate on the whole store and its secret is readable inside the platform cluster, so whoever reads it there can read and delete those disks. " +
		"A store of its own for the platform avoids that; on ZFS, as root on the node: zfs create <pool>/pcplat && pvesm add zfspool pcplat --pool <pool>/pcplat --content images,rootdir --sparse 1; " +
		"then name it as the boot store in step 1 and run the root command of step 2 again. The install works without it."
	return c
}

// apiRule is the pve-api-rule row: a warning or ok, never a failure, since the next install or apply writes the rule
// (a failure would stop the run that repairs it). The seed and the platform machines open the Proxmox API; with the
// datacenter firewall on, a node drops them unless the cluster firewall holds this installation's rule (APIAccess).
func (p Preflight) apiRule(ctx context.Context) Check {
	in := p.Installation
	sources, dest, port := in.APIAccess()
	to := dest
	if to == "" {
		to = "the nodes"
	}
	rule := "ACCEPT tcp " + port + " from " + strings.Join(sources, ", ") + " to " + to + ", comment " + pve.APIAccessComment(in.ID)
	has, err := p.Portal.HasAPIAccess(ctx, in.ID, sources, dest, port)
	off := ""
	if on, err := p.Portal.C.DatacenterFirewallEnabled(ctx); err == nil && !on {
		off = " The datacenter firewall is off, so no rule is enforced now; the rule is for the day it is turned on."
	}
	// The row reads the rule, not the traffic: where a router translates the platform network on its way to the node,
	// the rule is in place and matches nothing (lab round of 2026-11-19: every call arrived from the router's address).
	const matches = " The rule matches the addresses of the seed and the platform machines as the node sees them. Where a router between the platform network and the node translates that traffic (NAT), " +
		"the node sees the router's address and this rule matches nothing: add a rule of your own for the translated address (Datacenter, Firewall). This row reads the rule, not whether traffic matches it."
	switch {
	case err != nil:
		return Check{ID: "pve-api-rule", Status: CheckWarn, Message: "Could not read the cluster firewall rules, so whether the platform network may reach the Proxmox API is not known: " + err.Error() +
			". The install and every apply write the rule (" + rule + ")."}
	case has:
		return Check{ID: "pve-api-rule", Status: CheckOK, Message: "The cluster firewall lets the seed and the node range reach the Proxmox API (" + rule + ")." + matches + off}
	case !in.Installed():
		return Check{ID: "pve-api-rule", Status: CheckOK, Message: "Install writes the cluster firewall rule that lets the seed and the node range reach the Proxmox API (" + rule + "), before the seed is made. Nothing to do by hand." + matches + off}
	}
	return Check{ID: "pve-api-rule", Status: CheckWarn, Message: "The cluster firewall rule that lets the seed and the node range reach the Proxmox API is missing or was changed (" + rule +
		"): the platform's machines may not reach Proxmox. Press Apply: it writes the rule again." + matches + off}
}

// nicPath is the ACL path Proxmox checks SDN.Use on when a NIC is put on the platform network, where that is not
// /sdn/zones/<zone>/<bridge> of an existing bridge (which the row read before this field existed does not name): the
// vnet of a routed network, and the tag of a VLAN (/sdn/zones/localnetwork/<bridge>/<tag>, or the vnet's zone when
// the bridge is a vnet; a vnet list that cannot be read counts as none). "" otherwise.
func (p Preflight) nicPath(ctx context.Context) string {
	n := p.Installation.Spec.Network
	switch {
	case n.Routed():
		return "/sdn/zones/" + RoutedZone + "/" + n.Bridge
	case n.VLAN > 0:
		zone := "localnetwork"
		vnets, _ := p.Portal.C.ListSDNVnets(ctx)
		if i := slices.IndexFunc(vnets, func(v pve.SDNVnet) bool { return v.Vnet == n.Bridge }); i >= 0 {
			zone = vnets[i].Zone
		}
		return fmt.Sprintf("/sdn/zones/%s/%s/%d", zone, n.Bridge, n.VLAN)
	}
	return ""
}

// bridge is the bridge row. Mode bridge: every node a machine is placed on has the bridge (a Linux or OVS bridge, or
// an SDN vnet). Mode routed: the vnet's name is free, or the vnet is this installation's. Before the first install a
// miss fails; after it the network is fixed and the machines run on it, so a miss can only be a read that went wrong:
// a warning, so that no apply of an installed platform stops on it.
func (p Preflight) bridge(ctx context.Context) Check {
	in := p.Installation
	n := in.Spec.Network
	miss := func(msg string) Check {
		if in.Installed() {
			return Check{ID: "bridge", Status: CheckWarn, Message: msg}
		}
		return Check{ID: "bridge", Status: CheckFail, Message: msg}
	}
	ok := func(msg string) Check { return Check{ID: "bridge", Status: CheckOK, Message: msg} }
	if n.Routed() {
		vnets, err := p.Portal.C.ListSDNVnets(ctx)
		if err != nil {
			return miss("Could not read the SDN vnets: " + err.Error())
		}
		i := slices.IndexFunc(vnets, func(v pve.SDNVnet) bool { return v.Vnet == n.Bridge })
		switch {
		case i < 0:
			if taken, err := ifaceTaken(ctx, p.Portal.C, n.Bridge); err != nil {
				return miss("Could not read the nodes' interfaces, so whether the name " + n.Bridge + " is free is not known: " + err.Error())
			} else if taken != "" {
				return miss(taken)
			}
			return ok("No vnet " + n.Bridge + " exists yet: the install makes it in the simple zone " + RoutedZone + " on " + in.Spec.Seed.Node + ", with the subnet " + n.Prefix +
				", the gateway " + n.Gateway + " on the node and SNAT, and applies SDN.")
		case vnets[i].Alias != networkAlias(in.ID):
			return miss("Proxmox already has a vnet " + n.Bridge + " (zone " + vnets[i].Zone + ") that this installation did not make: name another vnet, or use mode bridge to install on it.")
		}
		return ok("The vnet " + n.Bridge + " of zone " + vnets[i].Zone + " is this installation's.")
	}
	nodes := []string{in.Spec.Seed.Node}
	for _, c := range in.Spec.Clusters {
		nodes = append(nodes, c.ControlPlane.Node)
		for _, g := range c.NodeGroups {
			nodes = append(nodes, g.Nodes...)
		}
	}
	for _, g := range in.Spec.sandboxGroups() {
		nodes = append(nodes, g.Nodes...)
	}
	nodes = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(nodes))), func(s string) bool { return s == "" })
	bridges, err := p.Portal.C.NodeBridges(ctx)
	if err != nil {
		return miss("Could not read the nodes' bridges: " + err.Error())
	}
	without := slices.DeleteFunc(slices.Clone(nodes), func(node string) bool {
		return slices.ContainsFunc(bridges, func(b pve.NodeBridge) bool { return b.Node == node && b.Iface == n.Bridge })
	})
	if len(without) > 0 {
		return miss("No bridge or vnet " + n.Bridge + " was found on " + strings.Join(without, ", ") +
			" (or the node did not report its networks): the settings place machines there. Correct the bridge or the nodes; an SDN vnet must be applied (Datacenter, SDN, Apply).")
	}
	msg := "The bridge " + n.Bridge + " exists on " + strings.Join(nodes, ", ") + "."
	if n.VLAN > 0 {
		msg += fmt.Sprintf(" Every NIC on it is tagged with VLAN %d: the site's switches and router must carry and route that VLAN, which no check reads.", n.VLAN)
	}
	return ok(msg)
}

// tenantPathGuide is where the tenant-path row sends the operator.
const tenantPathGuide = `docs/managed-services.md, "The path from tenants to the platform"`

// tenantPath is the tenant-path row: a warning or ok, never a failure, and no row when the installation names no
// platform machine. Tenants reach the platform network (the API address of their cluster, a managed database) from
// their own networks. When a Proxmox node translates that traffic (SNAT: a simple zone on the node of the tenant's VM,
// an EVPN zone on its exit nodes) and the translated packet enters the same node again through the platform bridge,
// the node's bridge connection tracking drops a TCP connection: a second flow with the reply tuple of the first
// (production acceptance of v0.8.0, 2026-11-18; stated from the kernel source, not reproduced on a lab). It does not
// happen when the node itself routes the platform network (it holds the gateway: the packet never leaves the node),
// when no node translates (a VLAN zone), or when the platform machines are on other nodes.
//
// The row reads the layout only: the default zone as Proxmox has it (as the provider's config names it when it does
// not exist yet), the nodes of the platform machines, and whether such a node holds the platform gateway on the
// platform bridge (a vnet of a simple zone with that gateway on a subnet, or the node's own interface). It opens no
// connection, so it cannot prove the path. Of what was added on a node by hand it sees one thing: a leg that Proxmox
// reports as "error <bridge>" (pve.Service.LegStates), which the next network reload removes. A leg the node keeps
// itself (the node leg command, or the file of the docs before v0.17) reads like none, so the row never turns ok.
func (p Preflight) tenantPath(ctx context.Context, site Site, zones []pve.SDNZone, zonesErr error) Check {
	const reads = " This row reads the configuration only: it opens no connection, and of what was added on a node by hand it sees only a leg that Proxmox itself reports. "
	// What opens a connection. In a VLAN zone the test is refused (tenantprobe.go, vlan_zone), so the row names what
	// applies there instead of a button that answers 409.
	limit := reads + "\"Test the tenant path\" opens one from a tenant network, once the platform is installed (POST …/tenant-path-probe)."
	n := p.Installation.Spec.Network
	ok := func(msg string) Check { return Check{ID: "tenant-path", Status: CheckOK, Message: msg + limit} }
	unknown := func(what string, err error) Check {
		return Check{ID: "tenant-path", Status: CheckWarn, Message: "Could not read " + what + ", so whether tenants can reach the platform network " + n.Prefix +
			" is not known: " + err.Error() + ". A node that translates tenant traffic (SNAT) and hosts a platform machine must route the platform network itself, or tenant Kubernetes workers never join and tenants cannot reach managed databases: " +
			tenantPathGuide + "."}
	}
	var plat []string
	for _, c := range p.Installation.Spec.Clusters {
		plat = append(plat, c.ControlPlane.Node)
		for _, g := range c.NodeGroups {
			plat = append(plat, g.Nodes...)
		}
	}
	plat = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(plat))), func(s string) bool { return s == "" })
	if zonesErr != nil {
		return unknown("the SDN zones", zonesErr)
	}
	nodeList := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
	}
	zoneType := func(zone string) string {
		if i := slices.IndexFunc(zones, func(z pve.SDNZone) bool { return z.Zone == zone }); i >= 0 {
			return zones[i].Type
		}
		return ""
	}
	kind, exit := site.DefaultZoneKind, site.DefaultZoneExitNodes
	var only []string // simple: the nodes the zone is limited to; none = every node
	if i := slices.IndexFunc(zones, func(z pve.SDNZone) bool { return z.Zone == site.DefaultZone }); i >= 0 {
		kind, only, exit = zones[i].Type, nodeList(zones[i].Nodes), nodeList(zones[i].ExitNodes)
	}
	if kind == "vlan" {
		limit = reads + "\"Test the tenant path\" does not run in a VLAN zone (409 vlan_zone): a test network would need its own VLAN and gateway on your router, which ProxCloud cannot make. " +
			"Open a connection from a tenant's server instead, once a tenant cluster exists: curl -k -m 5 https://<a tenant cluster's API address>:6443/healthz."
	}
	zone := "The provider's default zone " + site.DefaultZone
	var how string
	translates := func(string) bool { return true }
	switch {
	case kind == "simple":
		how = zone + " is a simple zone: Proxmox translates (SNAT) the traffic of a tenant network with outbound internet on the node its VM runs on"
		if len(only) > 0 {
			how += ", and the zone is limited to " + strings.Join(only, ", ")
			translates = func(node string) bool { return slices.Contains(only, node) }
		}
	case kind == "evpn" && len(exit) > 0:
		how = zone + " is an EVPN zone: its exit nodes (" + strings.Join(exit, ", ") + ") translate (SNAT) the traffic of a tenant network with outbound internet"
		translates = func(node string) bool { return slices.Contains(exit, node) }
	default:
		return ok(zone + " (" + kind + ") has no Proxmox node that translates tenant traffic: what routes tenant networks carries their traffic to the platform network " + n.Prefix + " unchanged.")
	}
	shared := slices.DeleteFunc(slices.Clone(plat), func(node string) bool { return !translates(node) })
	if len(shared) == 0 {
		return ok(how + ". The platform machines are on other nodes (" + strings.Join(plat, ", ") + "), so a translated packet does not enter the node that translated it.")
	}

	vnets, err := p.Portal.C.ListSDNVnets(ctx)
	if err != nil {
		return unknown("the SDN vnets", err)
	}
	// A routed network that the install has yet to make: the node will hold its gateway.
	if n.Routed() && !slices.ContainsFunc(vnets, func(v pve.SDNVnet) bool { return v.Vnet == n.Bridge }) {
		return ok("The platform network " + n.Prefix + " is of mode routed: the install makes it as a vnet whose gateway " + n.Gateway + " the node " +
			strings.Join(shared, ", ") + " holds, so tenant traffic to it never leaves the node. " + how + ".")
	}
	routed := "The platform network " + n.Prefix + " is routed by the node itself (it holds the gateway " + n.Gateway + " on " + n.Bridge + "), so tenant traffic to it never leaves the node. " + how + "."
	var bridge string // what the platform bridge is, when the node does not route it
	var cure string   // of a site that has the network already; only where the node leg command runs
	if i := slices.IndexFunc(vnets, func(v pve.SDNVnet) bool { return v.Vnet == n.Bridge }); i >= 0 {
		switch zt := zoneType(vnets[i].Zone); {
		case zt == "simple":
			subs, err := p.Portal.C.ListSDNSubnets(ctx, n.Bridge)
			if err != nil {
				return unknown("the subnets of the vnet "+n.Bridge, err)
			}
			if slices.ContainsFunc(subs, func(s pve.SDNSubnet) bool { return s.Gateway == n.Gateway }) {
				return ok(routed)
			}
			bridge = "a vnet of the simple zone " + vnets[i].Zone + " with no subnet whose gateway is " + n.Gateway
		case zt == "vlan" && n.VLAN == 0: // with a tag the leg command is refused (legZone)
			nodes, err := p.Portal.LegStates(ctx, n.Bridge, vnets[i].Zone)
			if err != nil {
				return unknown("the nodes", err)
			}
			if hand := nodes[pve.LegByHand]; len(hand) > 0 {
				return Check{ID: "tenant-path", Status: CheckWarn, Message: "Node " + strings.Join(hand, ", ") + " has a leg on the platform bridge " + n.Bridge +
					" that was added by hand (Proxmox reports \"error " + n.Bridge + "\"). The next network reload there removes it (a customer's new network, Apply in Proxmox, a reboot), and tenant Kubernetes clusters and managed databases then lose the platform. " +
					"Run the node leg command on that node (Managed services, step 3): it keeps the address and makes the leg stay. " +
					"An IPv6 address from a router advertisement on that VLAN (ip -6 addr show dev " + n.Bridge + ") and a connected address added with ip addr add read the same. " +
					"While ProxCloud sees such a leg, network changes are paused (config.network.applyGuard). More in " + tenantPathGuide + "." + limit}
			}
			cure = " On each such node without one, run the node leg command (Managed services, step 3). This row cannot see whether the rule or the command is in place."
			if dark := slices.Concat(nodes[pve.LegUnknown], nodes[pve.NodeUnread]); len(dark) > 0 {
				cure += " Whether a leg was added by hand could not be read on node " + strings.Join(dark, ", ") + ": it does not answer, or it has not loaded the current SDN configuration."
			}
			bridge = "a vnet of the VLAN zone " + vnets[i].Zone + ", on which Proxmox puts no address (a gateway the node holds on a VLAN interface of its own is not read)"
		default:
			bridge = "a vnet of the zone " + vnets[i].Zone + ", which this row cannot tell to be routed by the node"
		}
	} else {
		var without []string
		for _, node := range shared {
			addr, err := p.Portal.C.IfaceAddress(ctx, node, n.Bridge)
			if err != nil {
				return unknown("the networks of node "+node, err)
			}
			if addr != n.Gateway {
				without = append(without, node)
			}
		}
		if len(without) == 0 {
			return ok(routed)
		}
		shared = without
		bridge = "no vnet of a simple zone, and the node's saved network configuration does not hold the gateway " + n.Gateway + " on it"
	}
	nodes := strings.Join(shared, ", ")
	return Check{ID: "tenant-path", Status: CheckWarn, Message: "Tenants may not reach the platform network " + n.Prefix + " from " + nodes + ". " + how +
		". Platform machines are placed on " + nodes + " too, and this row finds nothing that makes the node itself route the platform network: its bridge " + n.Bridge + " is " + bridge +
		". A tenant's TCP connection to a platform address on the same node then leaves the node translated, comes back into it through " + n.Bridge +
		", and the node's connection tracking drops it. Tenant Kubernetes workers then never join their cluster (they stay \"not joined\") and tenants cannot reach managed databases. " +
		"The install and the platform's own machines are not affected.\n" +
		"A new one-node site: make the platform network one the node routes (mode routed, or a vnet of a simple zone whose subnet has the platform gateway). " +
		"An existing site: a node that has a connected address on the platform bridge already, and whose route for tenant traffic leaves on it directly, needs one SNAT rule only." +
		cure + " What to check first is in " + tenantPathGuide + "." + limit}
}

// argoAccessCheck is the row argocd-access, present while spec.access.argocd is set: a failure on what Validate
// refuses of the block, a warning when a source range contains an address of a Proxmox node (nodeAddrs, each as a
// /32: pve.NodeAddresses), when those were not read or when a stored source has host bits (ArgoSourceProblems), ok otherwise. Where tenant traffic leaves under the
// node's address (SNAT), a tenant VM arrives from that address, and a source range cannot tell it from an operator.
func (in *Installation) argoAccessCheck(nodeAddrs []string, unread bool) (Check, bool) {
	a := in.Spec.Access.ArgoCD
	if a == nil {
		return Check{}, false
	}
	c := Check{ID: "argocd-access", Status: CheckOK}
	if err := in.Validate(); err != nil {
		var bad []string
		for _, line := range strings.Split(err.Error(), "\n") {
			if strings.Contains(line, "spec.access.argocd") {
				bad = append(bad, line)
			}
		}
		if len(bad) > 0 {
			c.Status, c.Message = CheckFail, strings.Join(bad, "\n")
			return c, true
		}
	}
	what := "The platform cluster's ArgoCD answers at " + a.URL() + " for " + strings.Join(a.Sources, ", ") +
		" only, with a self-signed certificate, after the next apply."
	var inside []string
	for _, n := range nodeAddrs {
		p, err := netip.ParsePrefix(strings.TrimSpace(n))
		if err != nil {
			continue
		}
		for _, src := range a.Sources {
			if sp, err := netip.ParsePrefix(src); err == nil && sp.Contains(p.Addr()) && !slices.Contains(inside, p.Addr().String()+" (in "+src+")") {
				inside = append(inside, p.Addr().String()+" (in "+src+")")
			}
		}
	}
	switch {
	case len(inside) > 0:
		c.Status, c.Message = CheckWarn, what+" The operator networks contain the address of a Proxmox node: "+strings.Join(inside, ", ")+
			". On a site where tenant traffic leaves under the node's address (SNAT), every tenant VM then reaches the ArgoCD login page: "+
			"a source range cannot tell tenants from operators there. Name networks no node is in, or leave the address out."
	case unread:
		c.Status, c.Message = CheckWarn, what+" The Proxmox nodes' networks could not be read, so whether the operator networks contain a node's address is not known."
	default:
		c.Message = what + " No Proxmox node's address is inside the operator networks."
	}
	// A stored entry the save refuses today (ArgoSourceProblems): kept as it is, and said here.
	if p := in.ArgoSourceProblems(nil); len(p) > 0 {
		c.Status, c.Message = CheckWarn, c.Message+" "+p[0]+". Kubernetes 1.36 refuses such a value when the ArgoCD Service is created or its list changes, "+
			"and keeps it on a Service that already holds it: save the settings with the network written that way."
	}
	return c, true
}
