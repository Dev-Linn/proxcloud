package project

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// clientpricing.go implements the client price-preview (POST /pricing/{projectId}/service/{esId}
// and .../types): rate the BillingResource(s) the FE sends against the project's price plans →
// PricingResource{currency, billingCycles:[{type:"month", value}]}. The FE's server-detail Pricing
// tab + the create-server estimate read billingCycles[0].value. Reuses the pure rating layer
// (pricing.Engine + SelectPricePlansForService) and the billingresource catalog (attribute schemas).

// pricingResourceReq is the FE's BillingResource body (the fields the rating needs).
type pricingResourceReq struct {
	ResourceID   string         `json:"resourceId"`
	ResourceType string         `json:"resourceType"`
	Values       map[string]any `json:"values"`
}

type pricingTypesReq struct {
	BillingResources []pricingResourceReq `json:"billingResources"`
}

// pricingResourceDTO is the PricingResource response (resourceId/currency omitted when
// blank; billingCycles is present as [] in the not-priced case so the FE binds a stable array).
type pricingResourceDTO struct {
	ResourceID    string            `json:"resourceId,omitempty"`
	Currency      string            `json:"currency,omitempty"`
	BillingCycles []pricingCycleDTO `json:"billingCycles"`
	// Error says why the price plan cannot rate this resource of a list. BillingCycles is empty then.
	Error string `json:"error,omitempty"`
}

type pricingCycleDTO struct {
	Type  string      `json:"type"`
	Value json.Number `json:"value"`
}

// timeUnits is the iteration order (MINUTE/HOUR/MONTH).
var pricingTimeUnits = []string{"minute", "hour", "month"}

// pricingSingle handles POST /pricing/{projectId}/service/{esId}: rate one
// BillingResource (the request body) → single PricingResource.
func (h *Handler) pricingSingle(w http.ResponseWriter, r *http.Request) {
	profile, err := h.previewProfile(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	if profile == nil {
		httpx.OK(w, pricingResourceDTO{BillingCycles: []pricingCycleDTO{}})
		return
	}
	var req pricingResourceReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.fail(w, httpx.BadRequest("invalid request body"))
		return
	}
	esID := chi.URLParam(r, "externalServiceId")
	dto, err := h.priceResource(r.Context(), chi.URLParam(r, "projectId"), esID, profile, req)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.OK(w, dto)
}

// pricingTypes handles POST /pricing/{projectId}/service/{esId}/types: rate a
// list of BillingResources → a list of PricingResource (each carrying its resourceId). A resource that a rule cannot rate
// carries an error and leaves the others their price; a failed read fails the request.
func (h *Handler) pricingTypes(w http.ResponseWriter, r *http.Request) {
	profile, err := h.previewProfile(r)
	if err != nil {
		h.fail(w, err)
		return
	}
	if profile == nil {
		httpx.List(w, r, []pricingResourceDTO{})
		return
	}
	var req pricingTypesReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.fail(w, httpx.BadRequest("invalid request body"))
		return
	}
	esID := chi.URLParam(r, "externalServiceId")
	out := make([]pricingResourceDTO, 0, len(req.BillingResources))
	for _, br := range req.BillingResources {
		dto, err := h.priceResource(r.Context(), chi.URLParam(r, "projectId"), esID, profile, br)
		var refused *httpx.HTTPError
		if errors.As(err, &refused) && refused.Status == http.StatusUnprocessableEntity {
			dto = pricingResourceDTO{ResourceID: br.ResourceID, BillingCycles: []pricingCycleDTO{}, Error: refused.Msg}
		} else if err != nil {
			h.fail(w, err)
			return
		}
		out = append(out, dto)
	}
	httpx.List(w, r, out)
}

// previewProfile is pricingProfile for the project of a preview request.
func (h *Handler) previewProfile(r *http.Request) (*billing.BillingProfile, error) {
	u, err := h.users.Require(r.Context(), httpx.RC(r.Context()).Sub)
	if err != nil {
		return nil, err
	}
	proj, err := h.svc.GetProject(r.Context(), u.Sub, chi.URLParam(r, "projectId"))
	if err != nil {
		return nil, err
	}
	return h.pricingProfile(r.Context(), proj)
}

// pricingProfile resolves the project's BillingProfile: nil when nothing has a price here (billing is not set up, or the
// project has no profile). A failed read is an error, never "no price": a customer decides on the answer.
func (h *Handler) pricingProfile(ctx context.Context, proj *Project) (*billing.BillingProfile, error) {
	if _, _, created, err := h.billing.Configuration(ctx); err != nil || !created {
		return nil, err
	}
	bpID, err := h.resolveBillingProfileID(ctx, proj)
	if err != nil || bpID == "" {
		return nil, err
	}
	return h.billing.FindByID(ctx, bpID)
}

// resolveBillingProfileID returns the project's own billingProfileId, falling back to the owning
// org's billing profile id.
func (h *Handler) resolveBillingProfileID(ctx context.Context, proj *Project) (string, error) {
	if proj.BillingProfileID != "" || proj.OrganizationID == "" {
		return proj.BillingProfileID, nil
	}
	o, err := h.orgSvc.FindOrganization(ctx, proj.OrganizationID)
	if err != nil || o == nil {
		return "", err
	}
	return o.BillingProfileID, nil
}

// priceResource rates one BillingResource → PricingResource:
// select the profile's price plans (public + scoped to the external service), apply every plan's rules
// per time unit, sum the net amounts converted to a monthly figure. A server, plan or rule that cannot be read, or a rule that
// cannot rate the resource, is an error: a sum without it would show a price that is too low.
func (h *Handler) priceResource(ctx context.Context, projectID, esID string, profile *billing.BillingProfile, req pricingResourceReq) (pricingResourceDTO, error) {
	values, err := h.resourceValues(ctx, projectID, req)
	if err != nil {
		return pricingResourceDTO{}, err
	}
	res := &pricing.BillingResource{
		ResourceID:          req.ResourceID,
		ResourceType:        req.ResourceType,
		Values:              values,
		DisplayPrice:        true,
		BillingResourceType: billingResourceTypeFor(req.ResourceType),
	}

	var planIDs []string
	includePublic := true
	if profile.PricePlanConfig != nil {
		planIDs = profile.PricePlanConfig.PricePlanIDs
		includePublic = profile.PricePlanConfig.IncludePublicPricePlans
	}
	source := h.pricing.PlanSource(ctx)
	plans := pricing.SelectPricePlansForService(source, planIDs, includePublic, esID)
	if source.Err != nil {
		return pricingResourceDTO{}, source.Err
	}

	// billingConfiguration.settings.timeUnitLimits — the per-unit month-size override (threaded
	// into toMonthlyPrice); nil → the per-unit defaults apply.
	limits, err := h.billing.TimeUnitLimits(ctx)
	if err != nil {
		return pricingResourceDTO{}, err
	}
	total := decimal.Zero
	for _, plan := range plans {
		for _, tu := range pricingTimeUnits {
			rules, err := h.pricing.RulesByPricePlanIDAndTimeUnit(ctx, plan.ID, tu)
			if err != nil {
				return pricingResourceDTO{}, err
			}
			results, err := h.engine.ApplyPricePlanRules(rules, res, tu)
			if err != nil {
				return pricingResourceDTO{}, httpx.NewError(http.StatusUnprocessableEntity, http.StatusUnprocessableEntity, "The price plan cannot rate this resource: "+err.Error())
			}
			for _, rr := range results {
				for _, a := range rr.Amounts {
					total = total.Add(toMonthlyPrice(rr.PricePlanRule, a.NetAmount, tu, limits))
				}
			}
		}
	}

	dto := pricingResourceDTO{ResourceID: req.ResourceID, Currency: profile.Currency, BillingCycles: []pricingCycleDTO{}}
	if len(plans) > 0 {
		dto.BillingCycles = []pricingCycleDTO{{Type: "month", Value: json.Number(total.String())}}
	}
	return dto, nil
}

// resourceValues returns the request's values, or — when the FE sends an instance resource with no
// values — derives them from the cached server's flavor (vcpus/ram/disk) so the per-vCPU/RAM rules
// still rate. Non-instance types fall back to whatever the request carried. The server must be the
// project's own: a resource id of another project is rated as if no server were named, so the
// preview cannot be used to read what another tenant runs. A failed read is an error, not "no server".
func (h *Handler) resourceValues(ctx context.Context, projectID string, req pricingResourceReq) (map[string]any, error) {
	if len(req.Values) > 0 || req.ResourceID == "" || (req.ResourceType != "instance" && req.ResourceType != "") {
		return req.Values, nil
	}
	cr, err := h.cloud.FindByID(ctx, req.ResourceID)
	if err != nil {
		return nil, err
	}
	if resourceOwnedBy(cr, projectID) {
		if vals := instanceValuesFromServer(cr); vals != nil {
			return vals, nil
		}
	}
	return req.Values, nil
}

// instanceValuesFromServer builds the "instance" billing-resource attribute values (instance_type/
// vcpus/ram_mb/ram_gb/root_disk_gb) from a cached SERVER cloud resource's flavor. nil if not a server.
func instanceValuesFromServer(cr *cloud.CloudResource) map[string]any {
	srv, ok := cr.Data["server"].(map[string]any)
	if !ok {
		return nil
	}
	fl, ok := srv["flavor"].(map[string]any)
	if !ok {
		return nil
	}
	vals := map[string]any{
		"instance_type": strAny(cr.Data["flavorName"]),
		"vcpus":         fl["vcpus"], "ram_mb": fl["ram"], "root_disk_gb": fl["disk"],
	}
	if cloud.ServerIsVolumeBacked(cr.Data) {
		vals["root_disk_gb"] = 0
	}
	if name, ok := fl["name"].(string); ok && vals["instance_type"] == "" {
		vals["instance_type"] = name
	}
	if ram, ok := toDecAny(fl["ram"]); ok {
		vals["ram_gb"] = ram.DivRound(decimal.NewFromInt(1024), 2)
	}
	// Mirror the billing cron's GPU attributes so the client price preview rates GPUs too.
	gpuModel, gpuCount := cloud.GPUFromFlavor(fl["extra_specs"])
	vals["gpu_model"] = gpuModel
	vals["gpu_count"] = gpuCount
	return vals
}

// billingResourceTypeName maps a cloud resource Type to its billing-resource type (the FE's
// pricingservice.billingResourceTypes mapping) — the key the price-plan rules + catalog use.
func billingResourceTypeName(cloudType string) string {
	switch cloudType {
	case cloud.TypeServer, cloud.TypeBaremetalServer:
		return "instance"
	case cloud.TypeVolume:
		return "volume"
	case cloud.TypeFloatingIP:
		return "floating_ip"
	case cloud.TypeLoadBalancer:
		return "load_balancer"
	}
	return ""
}

// attachPricePlan computes a cloud resource's monthly price and sets cr.PricePlan (the FE's
// server-detail Pricing tab reads model.vps.pricePlan.{currency,billingCycles}). No-op when billing
// isn't created, the project has no profile, or the type isn't billed. Best-effort (never fails the read).
func (h *Handler) attachPricePlan(ctx context.Context, proj *Project, cr *cloud.CloudResource) {
	if cr == nil {
		return
	}
	rt := billingResourceTypeName(cr.Type)
	if rt == "" {
		return
	}
	profile, err := h.pricingProfile(ctx, proj)
	if err != nil || profile == nil {
		return
	}
	req := pricingResourceReq{ResourceID: cr.ExternalID, ResourceType: rt}
	if rt == "instance" {
		req.Values = instanceValuesFromServer(cr)
	}
	if dto, err := h.priceResource(ctx, proj.ID, cr.ServiceID, profile, req); err == nil {
		cr.PricePlan = dto
	}
}

// billingResourceTypeFor looks up a resource type's attribute schema in the catalog (nil when the
// type isn't billed — the engine then treats every attribute reference as not-found and skips).
func billingResourceTypeFor(resourceType string) *pricing.BillingResourceType {
	for _, t := range billingresource.Catalog() {
		if t.ResourceType == resourceType {
			// The catalog speaks the billingapi wire contract (resolution side); the engine wants
			// its own type.
			return pricing.FromAPIResourceType(t)
		}
	}
	return nil
}

// toMonthlyPrice: OVERWRITE_TOTAL keeps the amount; otherwise the
// per-unit amount is multiplied by the unit's size-in-a-month.
func toMonthlyPrice(rule pricing.PricePlanRule, amount decimal.Decimal, timeUnit string, limits map[string]int) decimal.Decimal {
	if rule.ApplyMethod == "OVERWRITE_TOTAL" {
		return amount
	}
	return amount.Mul(decimal.NewFromInt(int64(timeUnitSizeInMonth(timeUnit, limits))))
}

// timeUnitSizeInMonth: the billingConfiguration.settings
// .timeUnitLimits override for the time unit if present and above 0, else the per-unit default (MINUTE
// 43200 / HOUR 720 / MONTH 1), as the charge reads it (billingjob.billingContext). Honouring the config
// lets a deployment customise the month size (e.g. a 730-hr month).
func timeUnitSizeInMonth(timeUnit string, limits map[string]int) int {
	if v := limits[timeUnit]; v > 0 {
		return v
	}
	switch timeUnit {
	case "minute":
		return 43200
	case "hour":
		return 720
	default:
		return 1
	}
}

// toDecAny coerces a free-form numeric value to a decimal.
func toDecAny(v any) (decimal.Decimal, bool) {
	switch n := v.(type) {
	case int:
		return decimal.NewFromInt(int64(n)), true
	case int64:
		return decimal.NewFromInt(n), true
	case float64:
		return decimal.NewFromFloat(n), true
	case decimal.Decimal:
		return n, true
	}
	return decimal.Zero, false
}
