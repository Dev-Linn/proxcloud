package admin

// setupstatus.go — GET /admin/setup/status?serviceId=&live=1: how far an install is from its first tenant, as one
// list of steps for the Dashboard card and the setup page. The rules are one pure function (setupStatus) over a
// snapshot, so they are tested as a table and exist once, not once per page.
//
// Without live the snapshot is read from the database only. With live=1 it also asks the Proxmox cluster: the
// connection test's checks, where an import store is active, the published OS images and the imported templates.
//
// It does not count rows. The Compose seed creates the billing and the platform configuration, so "a billing
// configuration exists" says nothing about whether the operator set anything up.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/platformconfig"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// The steps, in the order of the setup page. Preparing Proxmox (the script run by hand on a node) has no state of its
// own to read: the connect step shows whether it worked.
const (
	stepConnect   = "connect"
	stepNetwork   = "network"
	stepStorage   = "storage"
	stepTemplates = "templates"
	stepCatalog   = "catalog"
	stepGoLive    = "golive"
	stepManaged   = "managed" // optional, after go live: managed Kubernetes and databases (platform.go)
)

// setupStep is one step: its state, one sentence, and the checks behind it.
type setupStep struct {
	ID      string      `json:"id"`
	State   string      `json:"state"`
	Summary string      `json:"summary"`
	Items   []setupItem `json:"items"`
}

// setupSnapshot is everything the status is computed from.
type setupSnapshot struct {
	Provider      *externalservice.ExternalService // the Proxmox provider looked at (nil = none is saved)
	Flavors       int                              // flavors in the catalog
	Unpriced      []UnpricedFlavor                 // those no rule of an enabled public plan prices (needs Provider)
	UnpricedDBs   []string                         // unpricedDatabaseEngines; nil = not checked
	PublicPlans   int                              // enabled PUBLIC price plans that apply to Provider (all without one)
	InstanceRules int                              // their rules for resource type instance
	Regions       []platformconfig.RegionDisplayConfig
	Issuer        billing.IssuerInfo
	Scheduler     bool       // PROXCLOUD_JOBS_SCHEDULER_ENABLED: syncs and charges run on a timer
	APIBaseURL    string     // PROXCLOUD_SELF_API_BASE_URL: where a URL seed is fetched without config.metadata.url
	Live          *setupLive // nil = database only
	// PlatformOn is PROXCLOUD_PLATFORM_ENABLED; Installation is the provider's managed-services installation (nil =
	// none). Only stepManaged reads them.
	PlatformOn        bool
	Installation      *platformlife.Installation
	UnpricedProviders []setupProviderPrice
}

type setupProviderPrice struct {
	ID, Name, ResourceType, Region string
}

// setupLive is what only the cluster and the running API know.
type setupLive struct {
	Checks []PVECheck // the connection test's rows (pveConnectionTest with checks=all), placed by checkSteps
	// ImportNodes are the nodes with an active store that takes import content, of Nodes nodes; ImportErr says why
	// that could not be read.
	ImportNodes  []string
	Nodes        int
	ImportErr    string
	Images       int            // published OS images, as GET /admin/service/{id}/os-images lists them
	TemplateFlag bool           // PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED
	GitHubToken  bool           // a GitHub integration is saved
	Imports      map[string]int // the provider's imported templates by lifecycle state (nil = not read)
}

func stateRank(state string) int {
	switch state {
	case stateTodo, stateBlocked:
		return 3
	case stateAttention:
		return 2
	case stateUnknown:
		return 1
	}
	return 0
}

// newStep rolls items up into a step: the worst item decides the state (a blocked item makes the step todo, a step is
// blocked only when it cannot start), and its message is the summary. done is the summary when every item is done.
func newStep(id, done string, items ...setupItem) setupStep {
	st := setupStep{ID: id, State: stateDone, Summary: done, Items: items}
	worst := 0
	for _, it := range items {
		if r := stateRank(it.State); r > worst {
			worst, st.Summary = r, it.Message
		}
	}
	st.State = [...]string{stateDone, stateUnknown, stateAttention, stateTodo}[worst]
	return st
}

// checkSteps places a row of the connection test (PVECheck.ID) in the step it is about, and names the database item
// it replaces there: the row asks that item's question and reads the cluster as well. A row not listed is connect's.
var checkSteps = map[string]struct{ step, replaces string }{
	"zone":            {stepNetwork, "zone"},
	"cidr-pool":       {stepNetwork, "cidrPool"},
	"frr":             {stepNetwork, ""},
	"other-clusters":  {stepNetwork, ""},
	"public-networks": {stepNetwork, ""},
	"store-reach":     {stepNetwork, ""},
	"tenant-dns":      {stepNetwork, ""},
	"storage-profile": {stepStorage, "defaultProfile"},
	"import-store":    {stepStorage, ""},
	"boot-iso":        {stepStorage, ""},
	"csi-vmid":        {stepStorage, ""},
}

var checkStates = map[string]string{checkOK: stateDone, checkWarn: stateAttention, checkFail: stateTodo}

// withChecks adds the live rows of step to its items. A row that replaces an item takes its place and its id, so an
// item has the same id with and without live.
func withChecks(step string, items []setupItem, l *setupLive) []setupItem {
	if l == nil {
		return items
	}
	for _, c := range l.Checks {
		place := checkSteps[c.ID]
		if place.step == "" {
			place.step = stepConnect
		}
		if place.step != step {
			continue
		}
		it := setupItem{ID: c.ID, State: checkStates[c.Status], Message: c.Message}
		if i := slices.IndexFunc(items, func(x setupItem) bool { return x.ID == place.replaces }); place.replaces != "" && i >= 0 {
			it.ID = place.replaces
			items[i] = it
			continue
		}
		items = append(items, it)
	}
	return items
}

func checkItem(id string, ok bool, done, todo string) setupItem {
	if ok {
		return setupItem{ID: id, State: stateDone, Message: done}
	}
	return setupItem{ID: id, State: stateTodo, Message: todo}
}

// setupStatus computes every step from the snapshot. It reads nothing else.
func setupStatus(s setupSnapshot) []setupStep {
	p := s.Provider
	if p == nil {
		blocked := func(id string) setupStep {
			return setupStep{ID: id, State: stateBlocked, Summary: "Needs a saved Proxmox provider", Items: []setupItem{}}
		}
		return []setupStep{
			{ID: stepConnect, State: stateTodo, Summary: "No Proxmox provider is saved", Items: []setupItem{}},
			blocked(stepNetwork), blocked(stepStorage), blocked(stepTemplates), catalogStep(s), blocked(stepGoLive),
			blocked(stepManaged),
		}
	}
	steps := []setupStep{connectStep(s), networkStep(s), storageStep(s), templatesStep(s), catalogStep(s)}
	// managedStep comes after goLiveStep and is never passed to it: go live does not wait for managed services.
	return append(steps, goLiveStep(s, steps), managedStep(s))
}

// managedStep is the optional step after go live: the phase of the provider's managed-services installation, from the
// database only (the Managed services page reads the live state).
func managedStep(s setupSnapshot) setupStep {
	it := setupItem{ID: "installation", State: stateTodo}
	switch in := s.Installation; {
	case !s.PlatformOn:
		it.Message = "Managed services are off on this install (optional): turn them on with ./proxcloud-up.sh install --managed-services"
	case in == nil:
		it.Message = "No managed-services installation yet (optional): Kubernetes and databases for tenants are set up on the Managed services page"
	default:
		switch in.Status.Phase {
		case platformlife.PhaseReady:
			it.State, it.Message = stateDone, "Managed services "+in.Name+" are installed"
		case platformlife.PhaseApplying:
			it.State, it.Message = stateAttention, "Managed services "+in.Name+" are being installed"
		case platformlife.PhaseRemoving:
			it.State, it.Message = stateAttention, "Managed services "+in.Name+" are being removed"
		case platformlife.PhaseFailed:
			it.State, it.Message = stateAttention, "The last run of managed services "+in.Name+" failed: open the Managed services page"
		case platformlife.PhaseRemoved:
			it.Message = "Managed services " + in.Name + " were removed"
		default:
			it.Message = "Managed services " + in.Name + " are a draft: finish and install them on the Managed services page"
		}
	}
	return newStep(stepManaged, it.Message, it)
}

func connectStep(s setupSnapshot) setupStep {
	p := s.Provider
	items := []setupItem{{ID: "provider", State: stateDone, Message: "Provider " + p.Name + " is saved"}}
	if p.IsDisabled() {
		items = append(items, setupItem{ID: "status", State: stateAttention, Message: "The provider is disabled: nothing syncs and templates cannot be imported"})
	}
	return newStep(stepConnect, "Provider "+p.Name+" is saved", withChecks(stepConnect, items, s.Live)...)
}

func networkStep(s setupSnapshot) setupStep {
	n := s.Provider.PVENetworkConfig()
	zone, hasZone := n.Zones[n.DefaultZone]
	items := []setupItem{
		checkItem("cidrPool", n.CIDRPool != "", "Project networks are cut from "+n.CIDRPool, "No address pool for project networks (config.network.cidrPool): creating a network fails"),
		checkItem("zone", hasZone, "Default zone "+n.DefaultZone+" ("+zone.Kind+")", "No default zone (config.network.defaultZone and zones): creating a network fails"),
		seedsItem(s.Provider, s.APIBaseURL),
	}
	// As the services sync last found it; no item while changes go through.
	if st, known := s.Provider.PVENetworkChanges(); known && !st.OK {
		items = append(items, setupItem{ID: "networkChanges", State: stateAttention, Message: "Network changes are paused: " + st.Reason})
	}
	if st := s.Provider.PVETenantPath(); len(st.Nodes) > 0 {
		items = append(items, setupItem{ID: "tenantPath", State: stateAttention, Message: "Tenants may be cut off from the platform: " + st.Reason})
	}
	return newStep(stepNetwork, "Project networks use zone "+n.DefaultZone+" and "+n.CIDRPool, withChecks(stepNetwork, items, s.Live)...)
}

// seedBase is where a server on a DHCP vnet fetches its seed (project.pveSeedStep): config.metadata.url, else the
// API's own base URL; "" = nowhere, so every seed goes on an ISO.
func seedBase(p *externalservice.ExternalService, apiBase string) string {
	if u := p.PVEMetadataSettings().URL; u != "" {
		apiBase = u
	}
	return strings.TrimRight(apiBase, "/")
}

// seedsItem asks the operator how servers get their seed (pve/seed.go). Only the operator knows whether tenant servers
// reach the API and trust its certificate, so nothing is probed: a saved config.metadata.forceIso (either value) or
// config.metadata.url is the answer, and without one the item is a warning. A server that misses its URL seed boots
// with the template's hostname, no password and no guest agent, and nothing reports it.
func seedsItem(p *externalservice.ExternalService, apiBase string) setupItem {
	m, _ := p.Config["metadata"].(map[string]any)
	force, chosen := m["forceIso"].(bool)
	chosen = chosen || p.PVEMetadataSettings().URL != ""
	base := seedBase(p, apiBase)
	switch {
	case force:
		return setupItem{ID: "seeds", State: stateDone, Message: "Server seeds go on an ISO (config.metadata.forceIso)"}
	case base == "":
		return setupItem{ID: "seeds", State: stateAttention, Message: "Server seeds go on an ISO: the API has no base URL (PROXCLOUD_SELF_API_BASE_URL) and config.metadata.url is not set"}
	case chosen:
		return setupItem{ID: "seeds", State: stateDone, Message: "Servers on a DHCP network fetch their seed from " + base + "; the others get it on an ISO"}
	}
	return setupItem{ID: "seeds", State: stateAttention, Message: "Servers on a DHCP network fetch their seed from " + base + " unless ISO seeds are on (config.metadata.forceIso): " +
		"tenant servers must reach it and trust its certificate, or they boot without their hostname, password and guest agent. Choose how servers get their seed"}
}

func storageStep(s setupSnapshot) setupStep {
	p := s.Provider
	caps, profiles, def := p.PVECapabilities(), p.PVEStorageProfiles(), p.PVEDefaultStorageProfile()
	slugs := make([]string, 0, len(profiles))
	for slug := range profiles {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)
	_, hasDefault := profiles[def]
	items := []setupItem{
		checkItem("detected", !caps.DetectedAt.IsZero(), "Storage was detected on "+caps.DetectedAt.Format("2006-01-02"), "Storage was never detected (POST /admin/service/{id}/storage/detect)"),
		checkItem("profiles", len(profiles) > 0, "Storage profiles: "+strings.Join(slugs, ", "), "No storage profile is saved: servers and volumes have nowhere to go"),
		checkItem("defaultProfile", hasDefault, "Default storage profile "+def, "No default storage profile (config.defaultStorageProfile)"),
	}
	// An import store is needed for template and image import only, so a missing one is a warning.
	const noImport = "No active store takes import content, so templates and images cannot be imported. Add it to a store: pvesm set <storage> --content <its content>,import"
	switch l := s.Live; {
	case l != nil && l.ImportErr != "":
		items = append(items, setupItem{ID: "importStore", State: stateUnknown, Message: "The import stores could not be read: " + l.ImportErr})
	case l != nil && len(l.ImportNodes) == 0:
		items = append(items, setupItem{ID: "importStore", State: stateAttention, Message: noImport})
	case l != nil:
		items = append(items, setupItem{ID: "importStore", State: stateDone, Message: fmt.Sprintf("An import store is active on %d of %d nodes: %s", len(l.ImportNodes), l.Nodes, strings.Join(l.ImportNodes, ", "))})
	case !caps.DetectedAt.IsZero():
		has := false
		for _, c := range caps.Storages {
			has = has || c.HasContent("import")
		}
		it := setupItem{ID: "importStore", State: stateAttention, Message: noImport}
		if has {
			it = setupItem{ID: "importStore", State: stateDone, Message: "A store takes import content (as last detected)"}
		}
		items = append(items, it)
	}
	if store := p.PVEBackupStorage(); store != "" {
		item := setupItem{ID: "backupStore", State: stateDone, Message: fmt.Sprintf("Backup storage %q is shared, allows backup content and is active on at least one node (as last detected)", store)}
		if !caps.Storages[store].SupportsServerBackups() {
			item.State = stateAttention
			item.Message = fmt.Sprintf("Backup storage %q must be shared, allow backup content and be active on at least one node. Check Datacenter → Storage in Proxmox, then run storage detection in Platform setup → Storage", store)
		}
		items = append(items, item)
	}
	return newStep(stepStorage, "Storage profiles are saved, default "+def, withChecks(stepStorage, items, s.Live)...)
}

// templatesStep is done as soon as one OS image is published, however it got there: a site that built its templates
// with images/build.py has nothing to do here. Only the cluster knows those templates, so without live the step is
// unknown unless the provider configuration pins one.
func templatesStep(s setupSnapshot) setupStep {
	p, l := s.Provider, s.Live
	images := len(p.PVEImageCatalog(nil))
	if l != nil {
		images = l.Images
	}
	if images > 0 {
		msg := fmt.Sprintf("%d OS images are published", images)
		return newStep(stepTemplates, msg, setupItem{ID: "images", State: stateDone, Message: msg})
	}
	if l == nil {
		return newStep(stepTemplates, "", setupItem{ID: "images", State: stateUnknown, Message: "No template is pinned in the provider configuration; the templates on the cluster are counted with live=1"})
	}
	items := []setupItem{
		{ID: "images", State: stateTodo, Message: "No OS image is published: tenants cannot create a server"},
		checkItem("flag", l.TemplateFlag, "Template updates are on", "Template updates are off: set PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED=true and restart the API"),
		checkItem("githubToken", l.GitHubToken, "A GitHub token is saved", "No GitHub token is saved (System → Integrations → GitHub): image versions cannot be listed"),
		checkItem("smokeNetwork", SmokeNetworkOf(p).Bridge != "", "The smoke-test network is set", "No smoke-test network (config.templateSmoke): imported templates cannot be tested"),
	}
	if l.Imports != nil {
		states := make([]string, 0, len(l.Imports))
		for state, n := range l.Imports {
			states = append(states, fmt.Sprintf("%d %s", n, state))
		}
		sort.Strings(states)
		it := setupItem{ID: "imports", State: stateTodo, Message: "No template import was started"}
		if len(states) > 0 {
			it.Message = "Imported templates, none published yet: " + strings.Join(states, ", ")
		}
		items = append(items, it)
	}
	return newStep(stepTemplates, "", items...)
}

func catalogStep(s setupSnapshot) setupStep {
	p := s.Provider
	items := []setupItem{checkItem("flavors", s.Flavors > 0, fmt.Sprintf("%d flavors in the catalog", s.Flavors), "No flavor in the catalog: tenants cannot create a server")}
	switch {
	case s.PublicPlans == 0 && p != nil:
		items = append(items, setupItem{ID: "pricePlan", State: stateTodo, Message: "No enabled public price plan covers this provider: its usage is not billed"})
	case s.PublicPlans == 0:
		items = append(items, setupItem{ID: "pricePlan", State: stateTodo, Message: "No enabled public price plan: nothing is billed"})
	case s.InstanceRules == 0:
		items = append(items, setupItem{ID: "pricePlan", State: stateTodo, Message: "The enabled public price plan has no rule for servers: they are billed as zero"})
	case s.PublicPlans > 1:
		items = append(items, setupItem{ID: "pricePlan", State: stateAttention, Message: fmt.Sprintf("%d enabled public price plans: every one of them is billed, so a resource priced in two is charged twice", s.PublicPlans)})
	default:
		items = append(items, setupItem{ID: "pricePlan", State: stateDone, Message: fmt.Sprintf("An enabled public price plan with %d server rules", s.InstanceRules)})
	}
	// Without a plan that prices servers every flavor is unpriced, and the line above already says so.
	if s.PublicPlans > 0 && s.InstanceRules > 0 && len(s.Unpriced) > 0 {
		names := make([]string, len(s.Unpriced))
		for i, u := range s.Unpriced {
			names[i] = u.ID
		}
		items = append(items, setupItem{ID: "unpricedFlavors", State: stateAttention, Message: "Flavors that match no price rule (or no GPU rule) are billed as zero: " + strings.Join(names, ", ")})
	}
	for _, provider := range s.UnpricedProviders {
		later := "A paid rule added later also charges matching earlier usage in the open billing cycle."
		if provider.ResourceType == "registry" { // its watermark moves while it is free (pricing.updateBillItems)
			later = "A paid rule added later charges from then on."
		}
		items = append(items, setupItem{ID: "unpriced:" + provider.ID, State: stateAttention,
			Message: fmt.Sprintf("%s has no price rule for %s in an enabled public plan. Usage is free on public plans; private plans may already cover it. "+
				"In System → Price plans, add a rule at 0 if intentionally free. %s", provider.Name, provider.ResourceType, later)})
	}
	if p == nil {
		items = append(items, setupItem{ID: "quota", State: stateBlocked, Message: "Needs a saved Proxmox provider"}, setupItem{ID: "region", State: stateBlocked, Message: "Needs a saved Proxmox provider"})
	} else {
		_, unset := defaultQuotaFor(p)
		items = append(items,
			checkItem("quota", len(unset) == 0, "The provider's default project quota sets every limit", "The default project quota does not limit "+strings.Join(unset, ", ")+": new projects are unlimited there"),
			checkItem("region", slices.ContainsFunc(s.Regions, func(r platformconfig.RegionDisplayConfig) bool { return r.ServiceID == p.ID }),
				"The provider's region is listed in the platform configuration", "The provider's region is not listed in the platform configuration"))
	}
	// Recommended, not required: invoices are issued without them, they only look unfinished.
	if s.Issuer.BusinessName == "" || s.Issuer.Address == "" || s.Issuer.Country == "" {
		items = append(items, setupItem{ID: "billingDetails", State: stateAttention, Message: "The billing configuration lacks the business name, address or country that invoices carry"})
	} else {
		items = append(items, setupItem{ID: "billingDetails", State: stateDone, Message: "Invoices carry the details of " + s.Issuer.BusinessName})
	}
	return newStep(stepCatalog, "Flavors, prices, quota and region are set", items...)
}

// goLiveStep is the last switch: attach new projects to the provider. It waits for connect, network, storage and
// templates; a warning there does not hold it back, but a state that was not read does: go live is then unknown, not
// todo. The catalog is the operator's call (usage without a rule is billed as zero), and so is running without the job
// scheduler: both are shown as warnings and block nothing.
func goLiveStep(s setupSnapshot, steps []setupStep) setupStep {
	p := s.Provider
	var open, unread []string
	catalog := stateDone
	for _, st := range steps {
		switch {
		case st.ID == stepCatalog:
			catalog = st.State
		case st.State == stateTodo || st.State == stateBlocked:
			open = append(open, st.ID)
		case st.State == stateUnknown:
			unread = append(unread, st.ID)
		}
	}
	attach := setupItem{ID: "attachPolicy", State: stateTodo, Message: "New projects are not attached to the provider yet (attach policy off)"}
	switch on := p.AttachToNewProjects(); {
	case on && len(open) > 0:
		attach = setupItem{ID: "attachPolicy", State: stateAttention, Message: "New projects are attached to the provider although these steps are open: " + strings.Join(open, ", ")}
	case on:
		attach = setupItem{ID: "attachPolicy", State: stateDone, Message: "New projects are attached to the provider"}
	case len(open) > 0:
		return setupStep{ID: stepGoLive, State: stateBlocked, Summary: "Finish these steps first: " + strings.Join(open, ", "), Items: []setupItem{attach}}
	case len(unread) > 0:
		msg := "These steps could not be checked: " + strings.Join(unread, ", ")
		if s.Live == nil {
			msg += "; ask again with live=1"
		}
		return setupStep{ID: stepGoLive, State: stateUnknown, Summary: msg, Items: []setupItem{attach}}
	}
	items := []setupItem{attach}
	if catalog == stateTodo {
		items = append(items, setupItem{ID: "catalog", State: stateAttention, Message: "Catalog and pricing is not complete: usage that matches no rule is billed as zero"})
	}
	sched := setupItem{ID: "scheduler", State: stateDone, Message: "The job scheduler runs: providers are synced and usage is charged on a timer"}
	if !s.Scheduler {
		sched = setupItem{ID: "scheduler", State: stateAttention, Message: "The job scheduler is off (PROXCLOUD_JOBS_SCHEDULER_ENABLED): nothing is synced or charged on a timer, so run one sync after going live"}
	}
	return newStep(stepGoLive, attach.Message, append(items, sched)...)
}

// ── reading the snapshot ────────────────────────────────────────────────────────────────────────

// setupProvider is the provider the status looks at: the one named, else the first Proxmox provider by name. A named
// provider that does not exist is a 404; none at all is not an error.
func (h *Handler) setupProvider(ctx context.Context, serviceID string, cloud []externalservice.ExternalService) (*externalservice.ExternalService, error) {
	if serviceID != "" {
		if h.esSvc == nil {
			return nil, serviceNotFoundErr(serviceID)
		}
		es, err := h.esSvc.Get(ctx, serviceID)
		if err != nil || es == nil {
			return nil, serviceNotFoundErr(serviceID)
		}
		if !es.IsProxmox() {
			return nil, httpx.BadRequest("The setup status needs a Proxmox VE provider")
		}
		return es, nil
	}
	for i := range cloud {
		if cloud[i].IsProxmox() {
			return &cloud[i], nil
		}
	}
	return nil, nil
}

// Published services are site-wide, including object stores outside a managed installation.
func readSetupPrices(ctx context.Context, cloud []externalservice.ExternalService, prices *pricing.Repo, s *setupSnapshot) error {
	var candidates []setupProviderPrice
	for _, es := range cloud {
		if es.IsDisabled() {
			continue
		}
		var typ, region string
		switch {
		case es.IsKamaji():
			typ, region = "kubernetes_cluster", es.KamajiRegion()
		case es.IsDbaas():
			typ, region = "database_cluster", es.DbaasRegion()
		case es.IsObjectStore():
			typ, region = "bucket", es.CephRegion()
		case es.IsRegistry():
			typ, region = "registry", es.CephRegion()
		default:
			continue
		}
		candidates = append(candidates, setupProviderPrice{es.ID, es.Name, typ, region})
	}
	catalog := pricing.FromAPIResourceTypes(billingresource.Catalog())
	plans, err := prices.PublicPricePlans(ctx)
	if err != nil {
		return err
	}
	engine := pricing.NewEngine(nil)
	for _, plan := range plans {
		coversPVE := s.Provider == nil || plan.IsServiceProviderScoped(s.Provider.ID)
		if coversPVE {
			s.PublicPlans++
		} else if !slices.ContainsFunc(candidates, func(p setupProviderPrice) bool { return plan.IsServiceProviderScoped(p.ID) }) {
			continue
		}
		for _, tu := range pricePlanTimeUnits {
			rules, err := prices.RulesByPricePlanIDAndTimeUnit(ctx, plan.ID, tu)
			if err != nil {
				return err
			}
			for _, r := range rules {
				if coversPVE && strings.EqualFold(r.ResourceType, "instance") {
					s.InstanceRules++
				}
				candidates = slices.DeleteFunc(candidates, func(p setupProviderPrice) bool {
					return strings.EqualFold(r.ResourceType, p.ResourceType) && plan.IsServiceProviderScoped(p.ID) &&
						engine.HasServicePrice(r, p.ID, p.Region, catalog)
				})
			}
		}
	}
	s.UnpricedProviders = candidates
	return nil
}

// readSetupSnapshot reads the snapshot from the database, and from the cluster when live.
func (h *Handler) readSetupSnapshot(ctx context.Context, serviceID string, live bool) (setupSnapshot, error) {
	s := setupSnapshot{Scheduler: h.jobsScheduler, APIBaseURL: h.apiBaseURL}
	var err error
	var cloud []externalservice.ExternalService
	if h.esSvc != nil {
		cloud, err = h.esSvc.ListByType(ctx, externalservice.TypeCloud)
		if err != nil {
			return s, err
		}
		sort.Slice(cloud, func(i, j int) bool { return cloud[i].Name+"\x00"+cloud[i].ID < cloud[j].Name+"\x00"+cloud[j].ID })
	}
	if s.Provider, err = h.setupProvider(ctx, serviceID, cloud); err != nil {
		return s, err
	}
	if h.pveFlavors != nil {
		fls, err := h.pveFlavors.List(ctx, false)
		if err != nil {
			return s, err
		}
		s.Flavors = len(fls)
	}
	if h.pricing != nil {
		if err := readSetupPrices(ctx, cloud, h.pricing, &s); err != nil {
			return s, err
		}
		if s.Provider != nil {
			s.Unpriced = h.unpricedFlavorsOf(ctx, s.Provider)
		}
	}
	if _, s.Regions, err = h.repo.currentRegions(ctx); err != nil {
		return s, err
	}
	if h.billing != nil {
		if s.Issuer, err = h.billing.IssuerInfo(ctx); err != nil {
			return s, err
		}
	}
	if s.PlatformOn = h.platform != nil; s.PlatformOn && s.Provider != nil {
		all, err := h.platform.List(ctx)
		if err != nil {
			return s, err
		}
		for i := range all {
			if all[i].ServiceID == s.Provider.ID {
				s.Installation = &all[i]
			}
		}
	}
	databases := ""
	if s.Installation != nil && s.Installation.Status.Providers != nil {
		databases = s.Installation.Status.Providers.Database
	}
	if s.UnpricedDBs, err = h.unpricedDatabaseEngines(ctx, databases); err != nil {
		return s, err
	}
	if live && s.Provider != nil {
		s.Live = h.readSetupLive(ctx, s.Provider)
	}
	return s, nil
}

// readSetupLive asks the cluster. A cluster that does not answer is a failed check, not a failed request.
func (h *Handler) readSetupLive(ctx context.Context, es *externalservice.ExternalService) *setupLive {
	l := &setupLive{TemplateFlag: h.templateUpdates != nil && h.templateUpdates.VMEnabled}
	if n, err := h.githubCount(ctx); err == nil {
		l.GitHubToken = n > 0
	}
	// The connection test as POST /admin/service/proxmox/auth?checks=all&externalServiceId= runs it for a caller who
	// may only read: the stored connection, every check. With all, a failed check is a row, never an error.
	test, _ := pveConnectionTest(ctx, es.PVEConfig(), es, true, false)
	l.Checks = test.Checks
	if test.Version != "" {
		l.Checks = append(l.Checks, h.otherClustersCheck(ctx, es.PVEConfig(), es)...)
	}
	if h.pveFor == nil {
		l.ImportErr = "Proxmox access is not wired in this API"
		return l
	}
	ps, err := h.pveFor(es)
	if err != nil {
		l.ImportErr = "the provider configuration is incomplete"
		return l
	}
	if opts, err := h.placementOptions(ctx, es); err != nil {
		l.ImportErr = err.Error()
	} else {
		l.Nodes = len(opts)
		for _, o := range opts {
			if len(o.ImportStorages) > 0 {
				l.ImportNodes = append(l.ImportNodes, o.Node)
			}
		}
	}
	l.Images = len(h.pveTemplateImages(ctx, es))
	if h.templateUpdates != nil {
		if rows, err := ps.C.ClusterResources(ctx, "vm"); err == nil {
			if rows == nil {
				rows = []pve.ClusterResource{}
			}
			if states, err := h.templateUpdates.States(ctx, map[string]templateupdates.ProviderRows{es.ID: {Rows: rows}}); err == nil {
				l.Imports = map[string]int{}
				for _, st := range states {
					if st.ServiceID == es.ID {
						l.Imports[st.State]++
					}
				}
			}
		}
	}
	return l
}

// setupStatusResponse is the answer: the provider the steps were computed for ("" = none is saved), whether the
// cluster was asked, where a URL seed is fetched from ("" = nowhere: seeds go on an ISO), the steps, and the database
// engines the managed services can sell whose databases no price rule prices (null = not checked).
type setupStatusResponse struct {
	ServiceID string      `json:"serviceId"`
	Live      bool        `json:"live"`
	SeedURL   string      `json:"seedUrl"`
	Steps     []setupStep `json:"steps"`
	Unpriced  []string    `json:"unpricedDatabaseEngines"`
}

// SetJobsScheduler records whether the job scheduler runs (PROXCLOUD_JOBS_SCHEDULER_ENABLED); the go live step warns
// without it.
func (h *Handler) SetJobsScheduler(on bool) { h.jobsScheduler = on }

// SetAPIBaseURL records the API's own base URL (PROXCLOUD_SELF_API_BASE_URL), where servers fetch a URL seed unless
// the provider sets config.metadata.url.
func (h *Handler) SetAPIBaseURL(u string) { h.apiBaseURL = u }

// setupStatusGet handles GET /admin/setup/status. Like the defaults preview it shows providers, price plans, the
// platform and the billing configuration, so it needs the four reads.
func (h *Handler) setupStatusGet(w http.ResponseWriter, r *http.Request) {
	if !h.setupDefaultsGate(w, r, defaultsReadPerms) {
		return
	}
	q := r.URL.Query()
	live := q.Get("live") == "1" || q.Get("live") == "true"
	s, err := h.readSetupSnapshot(r.Context(), q.Get("serviceId"), live)
	if httpx.WriteError(w, err) {
		return
	}
	out := setupStatusResponse{Live: s.Live != nil, SeedURL: s.APIBaseURL, Steps: setupStatus(s), Unpriced: s.UnpricedDBs}
	if s.Provider != nil {
		out.ServiceID, out.SeedURL = s.Provider.ID, seedBase(s.Provider, s.APIBaseURL)
	}
	httpx.OK(w, out)
}
