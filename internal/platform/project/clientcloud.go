package project

// clientcloud.go holds the client-facing cloud read/glue endpoints the project dashboard needs
// (init, external-service list/details, search, project /{id}/init). These are READ/glue only —
// no cloud writes. The actual provisioning writes are the cloud-write endpoints in cloud_writes.go.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/feature"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/version"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// jsonNum renders a decimal string as an unquoted JSON number (BigDecimal money).
func jsonNum(s string) json.Number { return json.Number(s) }

// emptyCostInfo is the zero CostInfo envelope (every field present) used when a project or its
// billing profile has no bills yet — billing.CostInfoMap's shape.
func emptyCostInfo() map[string]any {
	return billing.CostInfoMap(decimal.Zero, decimal.Zero, map[string]any{}, map[string]any{}, []any{})
}

// SetForecaster wires the month-end forecast (the charge job's resolution and rating, read-only).
// nil keeps the forecast at the current cost, flagged approximate.
func (h *Handler) SetForecaster(f billing.Forecaster) { h.forecaster = f }

// initUI returns {id, menu, features, kycRequests}, and the portal's version unless the operator hides it. The menu = base
// provider items (admin Custom Menu) + the cloud service items derived from every non-disabled
// CLOUD externalService's config.services (keyed by serviceName, {newMenuItem:false, enabled}).
// KYC requests are empty (no KYC integration). Project-membership-gated.
func (h *Handler) initUI(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	p, ok := h.projectByID(w, r, u, chi.URLParam(r, "projectId"), rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	features := map[string][]string{}
	for _, id := range p.ServiceIDs() {
		if es, err := h.esSvc.Get(r.Context(), id); err == nil && es != nil && !es.IsDisabled() {
			features[es.ID] = cloudFeatures(es)
		}
	}
	out := map[string]any{
		"id":          p.ID,
		"menu":        map[string]any{"items": h.uiMenuItems(r)},
		"features":    features,
		"kycRequests": []any{},
	}
	if h.svc.ShowVersion(r.Context()) {
		out["version"] = version.String()
	}
	httpx.OK(w, out)
}

// cloudFeatures lists the optional client actions a provider's backend serves, keyed into
// /init features by service id. The client hides an action whose flag is absent, so a flag
// is added here only once the backend accepts the action. Vocabulary (web/client
// lib/hooks.ts CloudFeature): Proxmox serves those appended below; serverRescue,
// createDataVolumes, ports and volumeSnapshots have no backend yet.
func cloudFeatures(es *externalservice.ExternalService) []string {
	out := []string{}
	if !es.IsProxmox() {
		return out
	}
	// IMAGE create from a server (pveCreateImage).
	out = append(out, "serverSnapshots")
	// NoCloud seed (nocloud_pve.go), guest-agent password, boot-disk swap.
	out = append(out, "userData", "serverPassword", "serverRebuild")
	// PVE snapshots, several subnets on a vnet, placement groups.
	out = append(out, "serverDiskSnapshots", "subnets", "spreadGroups")
	if len(es.PVENetworkConfig().PublicNetworks) > 0 {
		out = append(out, "publicIp")
	}
	if store := es.PVEBackupStorage(); store != "" {
		out = append(out, "serverBackups")
		if es.PVECapabilities().Storages[store].SupportsServerBackups() {
			out = append(out, "serverBackupCreate")
		}
	}
	// An attached ESXi host is read-only (pve.StorageCapability.HasContent): each import to it would be refused.
	if store := es.PVEImportStorage(); store != "" && es.PVECapabilities().Storages[store].Type != pve.TypeESXi {
		out = append(out, "imageImport")
	}
	// RETYPE moves a disk to another storage profile, so it needs a second one.
	if len(es.PVEStorageProfiles()) > 1 {
		out = append(out, "volumeRetype")
	}
	return out
}

// uiMenuItems builds the service menu items: for each non-disabled CLOUD service, add a menu
// item per service-name that has at least one enabled region.
func (h *Handler) uiMenuItems(r *http.Request) map[string]any {
	// Base provider items first (admin Custom Menu docs, the "More" section);
	// service items are merged AFTER and overwrite colliding slugs.
	items := map[string]any{}
	if h.customMenu != nil {
		items = h.customMenu.Items(r.Context())
	}
	if h.esSvc == nil {
		return items
	}
	services, err := h.esSvc.ListByType(r.Context(), externalservice.TypeCloud)
	if err != nil {
		return items
	}
	for i := range services {
		es := &services[i]
		// Proxmox (compute/network/…), ceph-s3 (object-store only), kamaji (kubernetes only)
		// AND dbaas (database only) all contribute menu items — a ceph-only project must still
		// get its Object Storage entry, and the kamaji/dbaas slugs are what un-hide the client
		// Kubernetes/Databases nav (AppShell gates on menu.items).
		if es.IsDisabled() || (!es.IsObjectStore() && !es.IsKamaji() && !es.IsDbaas() && !es.IsProxmox() && !es.IsTrueNAS() && !es.IsPowerDNS() && !es.IsSandbox() && !es.IsRegistry()) {
			continue
		}
		svcMap, _ := es.Config["services"].(map[string]any)
		for name, regionsAny := range svcMap {
			regions, _ := regionsAny.(map[string]any)
			enabledRegion := false
			for _, v := range regions {
				if b, _ := v.(bool); b {
					enabledRegion = true
					break
				}
			}
			if !enabledRegion {
				continue
			}
			if v, exists := items[name]; exists {
				if m, ok := v.(map[string]any); !ok || m["newMenuItem"] != true {
					continue // first service wins; custom slugs get overwritten
				}
			}
			items[name] = map[string]any{"newMenuItem": false, "enabled": true}
		}
	}
	// Operator switch: a hidden service never reaches the client menu.
	for _, name := range h.svc.HiddenServices(r.Context()) {
		delete(items, name)
	}
	return items
}

// projectServices returns the CLOUD services attached to the project, as ExternalServiceDto.
// Empty until the project is bootstrapped.
func (h *Handler) projectServices(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	p, err := h.svc.GetProject(r.Context(), u.Sub, chi.URLParam(r, "projectId"))
	if err != nil {
		h.fail(w, err)
		return
	}
	out := []map[string]any{}
	for _, id := range p.ServiceIDs() {
		es, err := h.esSvc.Get(r.Context(), id)
		if err != nil || es == nil {
			continue
		}
		dto := externalServiceDto(es)
		if h.fnBillingExternal { // functions are offered nowhere (functionsOffered): the menu entry hides with the routes
			delete(dto, "functions")
		}
		if es.IsKamaji() {
			dto["kubernetesBlockVolumes"] = h.projectBlockVolumes(r.Context(), p, es)
			dto["kubernetesHA"] = h.kamajiHA(r.Context(), es)
		}
		out = append(out, dto)
	}
	httpx.List(w, r, out)
}

// serviceOfProject loads an external service that must be ATTACHED to the project: an unknown or
// unattached service → 404 "Service not found: {id}".
func (h *Handler) serviceOfProject(w http.ResponseWriter, r *http.Request, p *Project, svcID string) (*externalservice.ExternalService, bool) {
	if !p.HasService(svcID) {
		h.fail(w, httpx.NotFound("Service not found: "+svcID))
		return nil, false
	}
	es, err := h.esSvc.Get(r.Context(), svcID)
	if err != nil {
		h.fail(w, err)
		return nil, false
	}
	if es == nil {
		h.fail(w, httpx.NotFound("Service not found: "+svcID))
		return nil, false
	}
	return es, true
}

// projectServiceByID handles GET /{projectId}/service/{serviceId}. Only the entity's top-level
// id/name/type/status bind (config never flattens), so shared is always false and the
// config-derived DTO fields stay null → dropped as null. Note: this by-id read is THIN, unlike
// the list's config-derived DTO (externalServiceDto).
func (h *Handler) projectServiceByID(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	p, err := h.svc.GetProject(r.Context(), u.Sub, chi.URLParam(r, "projectId"))
	if err != nil {
		h.fail(w, err)
		return
	}
	es, ok := h.serviceOfProject(w, r, p, chi.URLParam(r, "serviceType"))
	if !ok {
		return
	}
	httpx.OK(w, map[string]any{
		"id": es.ID, "name": es.Name, "type": es.Type, "status": es.Status,
		"shared": false,
	})
}

// projectCostInfo handles GET /{id}/cost-info: the project's billing-usage overview.
// The paying billing profile is the project's, else the organization's. A figure nobody could read is left out, never
// sent as 0: all of them without billing_profile:read or when the paying profile is unknown, and each one whose own
// read failed. A project that nobody pays for owes nothing, so its figures are zeros.
func (h *Handler) projectCostInfo(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	p, ok := h.project(w, r, u, rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	ctx, now := r.Context(), time.Now().UTC()
	data := map[string]any{}
	// currency is the one of every net figure; payableAmount has its own (payableCurrency).
	baseCcy, err := h.billing.BaseCurrency(ctx)
	if err != nil {
		slog.Warn("project cost: read base currency", "project", p.ID, "err", err)
	} else if baseCcy != "" {
		data["currency"] = baseCcy
	}
	if may, err := h.policy.HasProjectPermission(ctx, u.Sub, p, rbac.BillingProfileRead); err != nil {
		h.fail(w, err)
		return
	} else if !may {
		httpx.OK(w, data)
		return
	}
	bpID := p.BillingProfileID
	if bpID == "" && p.OrganizationID != "" {
		o, err := h.orgSvc.GetOrganizationForUser(ctx, p.OrganizationID, u.Sub)
		// The membership could not be read: no answer. The organization's own row is one more figure that is left out.
		if he := (*httpx.HTTPError)(nil); errors.As(err, &he) && he.Status == http.StatusServiceUnavailable {
			h.fail(w, err)
			return
		}
		if err != nil {
			slog.Warn("project cost: read paying organization", "project", p.ID, "organization", p.OrganizationID, "err", err)
			httpx.OK(w, data)
			return
		}
		bpID = o.BillingProfileID
	}
	if bpID == "" {
		for _, k := range []string{"balance", "accountCredit", "promotionalCredits", "dueAmount", "payableAmount"} {
			data[k] = jsonNum("0")
		}
		if baseCcy != "" {
			data["payableCurrency"] = baseCcy
		}
		putCosts(data, p.ID, emptyCostInfo(), emptyCostInfo())
		httpx.OK(w, data)
		return
	}

	unread := func(what string, err error) {
		slog.Warn("project cost: read "+what, "project", p.ID, "billingProfile", bpID, "err", err)
	}
	put := func(key, what string, v decimal.Decimal, err error) {
		if err != nil {
			unread(what, err)
			return
		}
		data[key] = jsonNum(v.String())
	}
	// Balance, credits and due stay org-level: funds are pooled at the billing profile, not per project.
	bal := billing.NewBalanceService(h.billing)
	credit, err := h.billing.AccountCreditTotal(ctx, bpID)
	put("accountCredit", "account credit", credit, err)
	promo, err := h.billing.AvailablePromotionalTotal(ctx, bpID, now)
	put("promotionalCredits", "promotional credit", promo, err)
	balance, err := bal.CurrentBalance(ctx, bpID, now)
	put("balance", "balance", balance, err)
	due, err := bal.CurrentDue(ctx, bpID)
	put("dueAmount", "outstanding amount", due, err)

	bills, err := h.billing.BillsByBillingProfile(ctx, bpID)
	if err != nil {
		unread("bills", err)
		httpx.OK(w, data)
		return
	}
	payable, payableCcy, err := h.payableAmount(ctx, bpID, bills, baseCcy, now)
	put("payableAmount", "payable amount", payable, err)
	if payableCcy != "" {
		data["payableCurrency"] = payableCcy
	}
	// Cost overview from the profile's bills, split by scope so a project dashboard isn't shown the
	// whole org's cost:
	//   - projects[p.ID] + the top-level cost cards = THIS project's slice (bill items grouped by
	//     projectId), so only this project's cost + top resources show.
	//   - billingProfileCostInfo = the org (billing-profile) aggregate across every project.
	projCostInfo := emptyCostInfo()
	// Month-end forecast: current cost + what the charge job still adds this month for what
	// runs now (billing/forecast.go). Same projection for the profile and this project.
	fc := billing.MonthEndForecast(ctx, h.forecaster, bpID, bills, now)
	// resource-id → createdAt (this project's cache) so each topResourcePrices entry carries
	// the resource's real creation time. Absent = the resource is gone: the console shows
	// it as deleted and does not link to it.
	created := map[string]*time.Time{}
	if rs, e := h.cloud.FindAllByProjectID(ctx, p.ID); e == nil {
		for i := range rs {
			if rs[i].CreatedAt != nil {
				created[rs[i].ID] = rs[i].CreatedAt
			}
		}
	}
	createdFn := func(id string) *time.Time { return created[id] }
	bpCostInfo := billing.CostInfoMap(billing.BillCostBreakdown(bills, now, createdFn))
	billing.ApplyForecast(bpCostInfo, fc, "")
	if ci, ok := billing.ProjectCostInfoMap(bills, now, createdFn)[p.ID].(map[string]any); ok {
		projCostInfo = ci
	}
	billing.ApplyForecast(projCostInfo, fc, p.ID)
	putCosts(data, p.ID, projCostInfo, bpCostInfo)
	httpx.OK(w, data)
}

// putCosts adds the bill-derived costs. The FE dashboard reads the per-project cost from `projects[projectId]`
// (Top-Cost-Generators + the "from the current project" lines); billingProfileCostInfo is the org aggregate. The
// top-level cost fields repeat this project's.
func putCosts(data map[string]any, projectID string, proj, profile map[string]any) {
	data["projects"] = map[string]any{projectID: proj}
	data["billingProfileCostInfo"] = profile
	data["proratedMonthEndCosts"] = proj["forecastedMonthEndCosts"]
	for _, k := range []string{"currentMonthCosts", "lastMonthCosts", "forecastedMonthEndCosts",
		"forecastApproximate", "forecastApproximateReasons", "forecastUnratedTypes"} {
		data[k] = proj[k]
	}
}

// payableAmount is billing.PayableAmount with the paying profile and its tax rates, picked as the bill pages and the
// card charge pick them. The currency is the profile's, also when the amount is not known ("" = no profile read).
func (h *Handler) payableAmount(ctx context.Context, bpID string, bills []pricing.Bill, baseCcy string, now time.Time) (decimal.Decimal, string, error) {
	bp, err := h.billing.FindByIDReadOnly(ctx, bpID)
	if err != nil {
		return decimal.Zero, "", err
	}
	if bp == nil {
		return decimal.Zero, "", errors.New("billing profile not found")
	}
	taxes, taxesErr := billing.LoadTaxTable(ctx, h.pricing)
	amount, currency, err := billing.PayableAmount(bp, bills, taxes, baseCcy, pricing.NewExchanger(nil), now)
	return amount, currency, errors.Join(taxesErr, err)
}

// projectLocations handles GET /{projectId}/service/{serviceType}/location: one Location per
// (attached service × region) — the create-resource form's Location dropdown, which carries the
// serviceId + region the create then sends as x-service-id / x-region-id. (The per-resourceType
// region filter is simplified: every region of each attached service of the type is offered.)
func (h *Handler) projectLocations(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	p, err := h.svc.GetProject(r.Context(), u.Sub, chi.URLParam(r, "projectId"))
	if err != nil {
		h.fail(w, err)
		return
	}
	serviceType := chi.URLParam(r, "serviceType")
	out := []map[string]any{}
	for _, svcID := range p.ServiceIDs() {
		es, err := h.esSvc.Get(r.Context(), svcID)
		if err != nil || es == nil || es.Type != serviceType {
			continue
		}
		regions, _ := es.Config["regions"].(map[string]any)
		// A ceph-s3 provider is configured with a single config.region (its RGW zonegroup) rather than the
		// regions map. Without this the Location picker is empty and the create-bucket form can
		// never send the x-service-id / x-region-id the write path needs.
		if len(regions) == 0 && (es.IsObjectStore() || es.IsTrueNAS() || es.IsPowerDNS()) {
			if r := es.CephRegion(); r != "" {
				regions = map[string]any{r: map[string]any{}}
			}
		}
		for regionName, rcfgAny := range regions {
			rcfg, _ := rcfgAny.(map[string]any)
			country, _ := rcfg["country"].(string)
			displayName, _ := rcfg["displayName"].(string)
			out = append(out, map[string]any{
				"name": es.Name, "serviceId": es.ID, "region": regionName, "provider": es.Provider(),
				"country": country, "displayName": displayName, "order": 0,
			})
		}
	}
	httpx.List(w, r, out)
}

// instanceMetadataOptions returns the admin-configured metadata options the client create-form
// metadata panel renders, scoped by the x-service-id / x-region-id headers (global options apply
// regardless). Member-gated.
func (h *Handler) instanceMetadataOptions(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := h.resolveForMember(w, r); !ok {
		return
	}
	if h.metadata == nil {
		httpx.List(w, r, []any{})
		return
	}
	opts, err := h.metadata.AvailableOptions(r.Context(), r.Header.Get("x-service-id"), r.Header.Get("x-region-id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.List(w, r, opts)
}

// pricingSingle / pricingTypes live in clientpricing.go — they rate the FE's
// BillingResource(s) against the project's price plans.

// projectInit handles POST /{id}/init: entry into a project bootstraps it onto its attached
// services (idempotent) → OK (empty). A project the open leaves as it is answers 409 with
// errors.details {status, reason[, billingProfileStatus]} (errNotOpened), never the 200 of a
// working project (#216).
func (h *Handler) projectInit(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	p, err := h.svc.GetProject(r.Context(), u.Sub, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	// Entry into an ENABLED project provisions it on its services (PVE pool, RGW user, …): idempotent. A DISABLED one nothing
	// holds any more (no operator's disable, and billing allows it: an admin API project, or one moved to a paying profile)
	// comes up the same way, so a suspended profile or an operator is what keeps a project down, never a member's click. Any
	// other status stays as it is.
	switch {
	case p.IsEnabled():
	case p.IsDisabled() && p.DisabledByOperator:
		h.fail(w, errNotOpened(p, ReasonDisabledByOperator, ""))
		return
	case p.IsDisabled():
		reason, profileStatus, err := h.svc.BillingHold(r.Context(), p)
		if err != nil {
			h.fail(w, err)
			return
		}
		if reason != "" {
			h.fail(w, errNotOpened(p, reason, profileStatus))
			return
		}
	default:
		h.fail(w, errNotOpened(p, notOpenedReason(p.Status), ""))
		return
	}
	if err := h.enableAndBootstrap(r.Context(), p); err != nil {
		h.fail(w, err)
		return
	}
	// 200 only for a project that is up: an enable that did not happen (no provider wiring) is not a success either.
	if !p.IsEnabled() {
		h.fail(w, errNotOpened(p, ReasonNotEnabled, ""))
		return
	}
	httpx.Empty(w)
}

// search returns the prefilled search items the project header search box filters CLIENT-SIDE
// (there is no query param — the FE filters the full set). Aggregates three search sources, each
// gated on its feature: cloud-resource search (feature "search") groups the project's cloud
// resources by type → {type, data:{name,…,id,region}}; project search (feature "search") → every
// project the user can see as {type:"PROJECT", data:{id,name}}; bill search (feature
// "billing"&"search") → the billing profile's bills as {type:"BILL", data:{id,status}}.
func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	u, ok := h.principal(w, r)
	if !ok {
		return
	}
	p, ok := h.projectByID(w, r, u, chi.URLParam(r, "projectId"), rbac.ProjectCloudResourceRead)
	if !ok {
		return
	}
	items := []map[string]any{}

	if feature.IsEnabled("search") {
		// CloudResourceSearchService: list the project's cloud resources, group by type, flatten.
		if resources, err := h.cloud.FindAllByProjectID(r.Context(), p.ID); err == nil {
			for i := range resources {
				cr := &resources[i]
				vals := searchValuesForResource(cr)
				vals["id"] = cr.ID
				vals["region"] = cr.Region
				items = append(items, map[string]any{"type": cr.Type, "data": vals})
			}
		}
		// ProjectSearchService: every project the user can see.
		views, err := h.svc.ListForSub(r.Context(), u.Sub)
		if err != nil {
			h.fail(w, err)
			return
		}
		for _, v := range views {
			items = append(items, map[string]any{
				"type": "PROJECT",
				"data": map[string]any{"id": v.ID, "name": v.Name},
			})
		}
		// BillSearchProvider: the project's billing-profile bills (also feature-gated on "billing").
		bills := feature.IsEnabled("billing")
		if bills {
			if bills, err = h.policy.HasProjectPermission(r.Context(), u.Sub, p, rbac.BillingProfileReadInvoices); err != nil {
				h.fail(w, err)
				return
			}
		}
		if bills {
			bpID := p.BillingProfileID
			if bpID == "" {
				if o, err := h.orgSvc.FindOrganization(r.Context(), p.OrganizationID); err == nil && o != nil {
					bpID = o.BillingProfileID
				}
			}
			if bpID != "" {
				if bills, err := h.billing.BillsByBillingProfile(r.Context(), bpID); err == nil {
					for i := range bills {
						items = append(items, map[string]any{
							"type": "BILL",
							"data": map[string]any{"id": bills[i].ID, "status": bills[i].Status},
						})
					}
				}
			}
		}
	}
	httpx.List(w, r, items)
}

// searchValuesForResource returns the per-type searchable flat fields the FE Fuse.js filters on,
// dispatched per resource type:
//   - SERVER:           name, ipv4 (v4 addrs), flavor
//   - VOLUME:           name, type (volume_type)
//   - PORT:             name, device_id, device_owner, mac_address
//   - SECURITY_GROUP:   name, description
//   - IMAGE:            name, image_type, status
//   - FLOATING_IP:      name == floatingIpAddress (the address is stored under `name`)
//   - everything else:  name only (Network/Router/Subnet/Keypair/Zone/Stack/…)
//
// Without these, the FE could only match a resource by name — never a port by MAC, a volume by type,
// or an image by status. Each value lives under the per-type nested data key (data.server.name,
// data.floatingIp.floating_ip_address, …) — note FLOATING_IP's key is the camelCase `floatingIp`.
func searchValuesForResource(cr *cloud.CloudResource) map[string]any {
	vals := map[string]any{}
	if cr.Data == nil {
		return vals
	}
	if n, _ := cr.Data["name"].(string); n != "" {
		vals["name"] = n
	}
	nested := func(key string) map[string]any { m, _ := cr.Data[key].(map[string]any); return m }
	setName := func(m map[string]any) {
		if _, has := vals["name"]; has || m == nil {
			return
		}
		if n, _ := m["name"].(string); n != "" {
			vals["name"] = n
		}
	}
	setStr := func(dst string, m map[string]any, src string) {
		if m == nil {
			return
		}
		if v, _ := m[src].(string); v != "" {
			vals[dst] = v
		}
	}

	switch cr.Type {
	case cloud.TypeServer:
		s := nested("server")
		setName(s)
		if s != nil {
			if fl, ok := s["flavor"].(map[string]any); ok {
				setStr("flavor", fl, "name")
			}
			vals["ipv4"] = serverIPv4s(s)
		}
	case cloud.TypeVolume:
		v := nested("volume")
		setName(v)
		setStr("type", v, "volume_type")
	case cloud.TypePort:
		p := nested("port")
		setName(p)
		setStr("device_id", p, "device_id")
		setStr("device_owner", p, "device_owner")
		setStr("mac_address", p, "mac_address")
	case cloud.TypeSecurityGroup:
		sg := nested("securityGroup")
		setName(sg)
		setStr("description", sg, "description")
	case cloud.TypeImage:
		im := nested("image")
		setName(im)
		setStr("image_type", im, "image_type")
		setStr("status", im, "status")
	case cloud.TypeFloatingIP:
		// The floating-IP address itself is stored under the `name` key.
		setStr("name", nested("floatingIp"), "floating_ip_address")
	default:
		// name-only types (just name): pull it from whichever per-type object is present.
		for _, k := range []string{"network", "router", "zone", "keypair", "subnet", "snapshot",
			"cluster", "bucket", "loadbalancer", "share", "secret", "stack"} {
			setName(nested(k))
		}
	}
	return vals
}

// serverIPv4s extracts the v4 addresses from a cached server's addresses map (version==4)
// for the SERVER search values.
func serverIPv4s(server map[string]any) []string {
	out := []string{}
	addrs, ok := server["addresses"].(map[string]any)
	if !ok {
		return out
	}
	for _, netAny := range addrs {
		list, ok := netAny.([]any)
		if !ok {
			continue
		}
		for _, aAny := range list {
			a, ok := aAny.(map[string]any)
			if !ok {
				continue
			}
			if v, _ := a["version"].(float64); v == 4 {
				if ip, _ := a["addr"].(string); ip != "" {
					out = append(out, ip)
				}
			}
		}
	}
	return out
}

// externalServiceDto maps an ExternalService to the client ExternalServiceDto shape (secret-free):
// the cloud config the provisioning UI needs (regions/services), id/name/type/status.
func externalServiceDto(es *externalservice.ExternalService) map[string]any {
	cfg := es.Config
	get := func(k string) any { return cfg[k] }
	dto := map[string]any{
		"id":   es.ID,
		"name": es.Name,
		"type": es.Type,
		// provider ("proxmox" | "ceph-s3" | "kamaji" | "dbaas") lets the client UI label which
		// backend a service rides on — they run side by side and never mix.
		"provider":   es.Provider(),
		"status":     es.Status,
		"shared":     es.Shared(),
		"components": orEmptyList(get("features")),
		"groups":     orEmptyList(get("groups")),
		"regions":    orEmptyMap(get("regions")),
		"services":   orEmptyMap(get("services")),
	}
	// proxmox: whether the site applies firewall rules at all, as the services sync last read it (absent until it
	// has). The consoles warn on ok false; the reason names nodes and stays with the operator.
	if es.IsProxmox() {
		if st, known := es.PVEFirewallEnforced(); known {
			dto["firewallEnforced"] = map[string]any{"ok": st.OK, "at": st.At}
		}
	}
	// kamaji: the curated k8s VERSION list (keys only — image ids are operator detail) feeds the
	// client create/upgrade pickers. Config is not a secret; still expose the minimum needed.
	if es.IsKamaji() {
		defaults := es.KamajiConfig().Defaults
		versions := []any{}
		for v := range defaults.Versions {
			versions = append(versions, v)
		}
		dto["kubernetesVersions"] = versions
		// The provider's pinned platform (chart) version — the client compares it against a
		// cluster's own pin to offer the opt-in "platform update".
		if pin := es.KamajiConfig().ChartVersion; pin != "" {
			dto["kubernetesPlatformVersion"] = pin
		}
		// Per-version image-variant names (e.g. "nvidia") — the node-group image picker. Names
		// only; the ids stay operator detail like the version matrix above.
		variantsByVersion := map[string]any{}
		for v := range defaults.Versions {
			if names := defaults.VariantsForVersion(v); len(names) > 0 {
				variantsByVersion[v] = names
			}
		}
		if len(variantsByVersion) > 0 {
			dto["kubernetesImageVariants"] = variantsByVersion
		}
		// Optional node-flavor allowlist: when set, the client node-group picker offers only these.
		if len(defaults.Flavors) > 0 {
			dto["kubernetesFlavorIds"] = defaults.Flavors
		}
	}
	// sandbox: the template catalog, GPU models and limits feed the client create form.
	if es.IsSandbox() {
		scfg := es.SandboxConfig().WithDefaults()
		templates := []any{}
		for _, name := range scfg.TemplateNames() {
			t := scfg.Templates[name]
			templates = append(templates, map[string]any{
				"name": name, "image": t.Image, "description": t.Description, "cpu": t.CPU, "memoryGiB": t.MemoryGiB,
				"gpu": t.GPU, "egressMbps": func() int {
					if t.EgressMbps > 0 {
						return t.EgressMbps
					}
					return scfg.EgressMbps
				}(),
			})
		}
		dto["sandboxTemplates"] = templates
		dto["sandboxGpuModels"] = scfg.GPUModels
		dto["sandboxE2B"] = scfg.Envd && scfg.Domain != ""
		l := scfg.Limits
		dto["sandboxLimits"] = map[string]any{
			"maxCpu": l.MaxCPU, "maxMemoryGiB": l.MaxMemoryGiB, "maxGpus": l.MaxGPUs,
			"maxTimeoutSeconds": l.MaxTimeoutSeconds, "defaultTimeoutSeconds": l.DefaultTimeoutSeconds,
			"maxConcurrent": l.MaxConcurrent, "maxConcurrentGpus": l.MaxConcurrentGPUs, "egressMbps": scfg.EgressMbps,
		}
		// Serverless functions: present only when the location offers them (the console's gate for its menu entry
		// and its page, which hide together with the routes' 403), with the limits the create form checks against.
		if f := scfg.Functions; f.Enabled && scfg.ValidateFunctions() == nil && !es.IsDisabled() {
			dto["functions"] = map[string]any{
				"domain": scfg.Domain, "minInstances": f.MinInstances, "maxMinInstances": f.MaxMinInstances,
				"idleSeconds": f.IdleSeconds, "minIdleSeconds": f.MinIdleSeconds, "maxIdleSeconds": f.MaxIdleSeconds,
				"maxCpuMillis": f.MaxCPUMillis, "maxMemoryMi": f.MaxMemoryMi, "maxFunctions": f.MaxFunctions,
				"maxInstances": f.MaxInstances, "defaultConcurrency": function.DefaultConcurrency, "maxConcurrency": function.MaxConcurrency,
			}
		}
	}
	// dbaas: the curated engine catalog feeds the client create pickers (versions/replica choices
	// + the beta badge). Size limits and storage classes ride along for form validation.
	if es.IsDbaas() {
		dcfg := es.DbaasConfig()
		engines := map[string]any{}
		for name, offer := range dcfg.Engines {
			// versions is what a new database can have. A version it cannot have any more is listed apart: its existing
			// databases still take backups and restore into a new one.
			versions := slices.DeleteFunc(slices.Clone(offer.Versions), func(v string) bool { return dbaas.VersionRetired(name, v) })
			entry := map[string]any{"versions": versions}
			if slices.Contains(versions, offer.Default) {
				entry["default"] = offer.Default
			}
			if kept := dbaas.KeptVersions(name, offer.Versions); len(kept) > 0 {
				entry["retiredVersions"] = kept
			}
			replicas := []any{}
			for _, n := range offer.ReplicaChoices() {
				replicas = append(replicas, n)
			}
			entry["replicas"] = replicas
			if offer.Beta {
				entry["beta"] = true
			}
			if offer.Closed {
				entry["closed"] = true
			}
			engines[name] = entry
		}
		dto["databaseEngines"] = engines
		if pin := dcfg.ChartVersion; pin != "" {
			dto["databasePlatformVersion"] = pin
		}
		if len(dcfg.StorageClasses) > 0 {
			dto["databaseStorageClasses"] = dcfg.StorageClasses
		}
		// databaseEngines is also what an existing database may be scaled to, on its own chart; a new one gets the provider's.
		if limit := dcfg.PlacementLimit(dcfg.ChartVersion); limit > 0 {
			dto["databaseMaxNewReplicas"] = limit
		}
		if note := dcfg.PlacementNote(); note != "" {
			dto["databasePlacementNote"] = note
		}
		projectDatabaseBackup(dto, dcfg)
		// The tunable catalog per engine — the client renders the form from this rather than
		// carrying its own copy that would drift from the server's allowlist.
		paramCatalog := map[string]any{}
		for engine := range dcfg.Engines {
			list := dbaas.ParamsFor(engine)
			if len(list) == 0 {
				continue
			}
			out := make([]any, 0, len(list))
			for _, p := range list {
				entry := map[string]any{"name": p.Name, "kind": p.Kind, "help": p.Help}
				for k, v := range map[string]string{"min": p.Min, "max": p.Max} {
					if v != "" {
						entry[k] = v
					}
				}
				if len(p.Enum) > 0 {
					vals := make([]any, 0, len(p.Enum))
					for _, e := range p.Enum {
						vals = append(vals, e)
					}
					entry["enum"] = vals
				}
				if p.Restart {
					entry["restart"] = true
				}
				out = append(out, entry)
			}
			paramCatalog[engine] = out
		}
		dto["databaseParameters"] = paramCatalog
		dto["databaseLimits"] = map[string]any{
			"maxCpu": dcfg.Limits.MaxCPU, "maxMemoryGiB": dcfg.Limits.MaxMemoryGiB, "maxStorageGiB": dcfg.Limits.MaxStorageGiB,
		}
	}
	return dto
}

// The location's store switch is distinct from the optional, typed policy.
// Never copy provider configuration or infer management from the store.
func projectDatabaseBackup(dto map[string]any, cfg dbaas.Config) {
	dto["databaseBackupConfigured"] = cfg.Backup.Enabled()
	if policy := cfg.BackupPolicy(); policy != "" {
		dto["databaseBackupPolicy"] = policy
	}
}

func orEmptyMap(v any) any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func orEmptyList(v any) any {
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{}
}
