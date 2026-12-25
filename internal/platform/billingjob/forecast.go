package billingjob

import (
	"context"
	"slices"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// forecastTimeUnits are the cadences the charge job runs (minutelyCharge / hourlyCharge /
// monthlyCharge). A resource is rated against each one's rules, as each pass would.
var forecastTimeUnits = []string{pricing.TimeUnitMinute, pricing.TimeUnitHour, pricing.TimeUnitMonth}

// ForecastInput resolves and rates a profile's billable resources for the month-end forecast with
// the charge job's own steps, read-only:
//   - billing enabled, the profile ACTIVE (otherwise nothing accrues: an empty input);
//   - its ENABLED projects with services, each external service's cloud resources through the
//     provider registry (billingResources: eligibility, the stale-provider write-off, the rows
//     archived this month whose last interval is still to bill);
//   - each resource rated by the Engine against the price-plan rules ChargeRules selects for its
//     service and time unit, at `now`.
//
// A resource the charge does not bill now (NotEligibleForBilling) is left out. One whose time is written off now (an empty
// container registry, Unobserved) has no minute or hour rate. One the rules fail to rate is reported unrated (the charge
// would fail on it too). Nothing is written. More than billing.ForecastMaxResources billable resources (ended snapshots and
// protections not counted) → billing.ErrForecastTooLarge. The request path wraps this in billing.CachedForecaster (cache,
// singleflight, timeout).
func (s *Service) ForecastInput(ctx context.Context, profileID string, now time.Time) (billing.ForecastInput, error) {
	in := billing.ForecastInput{}
	now = now.UTC()
	enabled, err := s.billingEnabled(ctx)
	if err != nil || !enabled {
		return in, err
	}
	// Read-only load: FindByID may backfill a blank currency, and a GET must not write.
	profile, err := s.d.Billing.FindByIDReadOnly(ctx, profileID)
	if err != nil || profile == nil || profile.Status != billing.StatusActive {
		return in, err
	}
	projects, err := s.activeProjectsWithServices(ctx, profileID)
	if err != nil || len(projects) == 0 {
		return in, err
	}
	externalServices, err := s.d.ExternalServices.List(ctx)
	if err != nil {
		return in, err
	}
	bc, err := s.billingContext(ctx)
	if err != nil {
		return in, err
	}
	in.Billing = bc
	cycleStart, _ := monthBounds(now)
	planIDs, includePublic := pricePlanConfig(profile)
	eng := s.d.Engine.At(now)
	seen := 0
	for i := range externalServices {
		if err := ctx.Err(); err != nil {
			return in, err
		}
		es := &externalServices[i]
		// The hour pass's resolution: the live rows plus those archived this month (a minute or hour
		// rule still bills their last interval; a month rule skips them, as its pass does, because
		// their end is behind `now`).
		resources, stale, err := s.billingResources(ctx, bc, projects, es, pricing.TimeUnitHour, cycleStart, now)
		if err != nil {
			return in, err
		}
		// Stale metering only: a server in ERROR is written off the same way and is not a stale meter.
		in.Stale = in.Stale || stale
		if len(resources) == 0 {
			continue
		}
		for _, r := range resources {
			// A server's ended snapshot or protection accrues nothing more: an hourly rotation must not end the forecast.
			if r.DeletedAt == nil || (r.ResourceType != "server_snapshot" && r.ResourceType != "server_protection") {
				seen++
			}
		}
		if seen > billing.ForecastMaxResources {
			return billing.ForecastInput{}, billing.ErrForecastTooLarge
		}
		rules := map[string][]pricing.PricePlanRule{}
		for _, tu := range forecastTimeUnits {
			_, rs, err := s.d.Pricing.ChargeRules(ctx, planIDs, includePublic, es.ID, tu)
			if err != nil {
				return in, err
			}
			rules[tu] = rs
		}
		for _, res := range pricing.FromAPIResources(resources) {
			if res.NotEligibleForBilling {
				continue
			}
			// An interval that ended is charged by the next minute pass. Commonly the function started again in the
			// minute it ended in, and the resource's own interval, projected from its start cut to the minute, holds
			// that minute already: projecting both would count it twice.
			// ponytail: the tail of an ended interval that no pass charged before the next start's minute (passes
			// missed) is not projected; a running watermark across the resources of one item would.
			if res.EarlierInterval {
				continue
			}
			fr := billing.ForecastResource{
				ResourceID: res.ResourceID, ResourceType: res.ResourceType, ProjectID: res.ProjectID,
				CreatedAt: res.CreatedAt, EndsAt: res.DeletedAt,
				ChargeFrom: res.ChargeFrom, VariableRate: res.VariableRate,
			}
			// The values now count from the last change on. ponytail: units before it that no pass has closed (at most
			// the time since the last charge) are left out until the next pass bills them at the values of that time.
			if n := len(res.Past); n > 0 && fr.ChargeFrom == nil {
				fr.ChargeFrom = &res.Past[n-1].Until
			}
			if fr.EndsAt == nil && res.ResourceType == "sandbox" {
				fr.EndsAt = s.sandboxPlannedEnd(ctx, res.ResourceID)
			}
			if fr.EndsAt == nil && res.ResourceType == "function" {
				fr.EndsAt = s.functionIdleEnd(ctx, es, res.ResourceID)
			}
			writtenOff := slices.ContainsFunc(res.Unobserved, func(u billingapi.Interval) bool { return u.Covers(now) })
			rated := true
			for _, tu := range forecastTimeUnits {
				if len(rules[tu]) == 0 {
					continue
				}
				results, err := eng.ApplyPricePlanRules(rules[tu], res, tu)
				if err != nil {
					rated = false
					break
				}
				if len(results) > 0 && (tu == pricing.TimeUnitMonth || !writtenOff) {
					fr.Rates = append(fr.Rates, billing.ForecastRate{TimeUnit: tu, Results: results})
				}
			}
			if !rated {
				in.Unrated = append(in.Unrated, billing.ForecastUnratedResource{ResourceType: res.ResourceType, ProjectID: res.ProjectID})
				continue
			}
			if len(fr.Rates) > 0 {
				in.Resources = append(in.Resources, fr)
			}
		}
	}
	return in, nil
}

// sandboxPlannedEnd reads a sandbox's planned end off its cloud row (nil when it has none or the
// row cannot be read: it is then projected to the end of the month, like any running resource).
func (s *Service) sandboxPlannedEnd(ctx context.Context, resourceID string) *time.Time {
	cr, err := s.d.Cloud.FindByID(ctx, resourceID)
	if err != nil || cr == nil || cr.Type != cloud.TypeSandbox {
		return nil
	}
	return billingresource.SandboxPlannedEnd(cr)
}

// functionIdleEnd is where a running function's charge stops on its own: when its idle time runs out after its last
// activity, for one the reaper takes to zero (its floor is zero), as the reaper decides it (project.functionIdleOut,
// function.EffectiveFloor), on the minute rounding of the charge. nil when it keeps an instance, has had no activity,
// or its record cannot be read: it is then projected to the end of the month, like any running resource. A request
// before that end moves it: the forecast holds what is known now.
func (s *Service) functionIdleEnd(ctx context.Context, es *externalservice.ExternalService, resourceID string) *time.Time {
	if s.d.DB == nil {
		return nil
	}
	cr, err := s.d.Cloud.FindByID(ctx, resourceID)
	if err != nil || cr == nil || cr.Type != cloud.TypeFunction {
		return nil
	}
	var rec struct {
		MinInstances int        `json:"minInstances"`
		IdleSeconds  int        `json:"idleSeconds"`
		LastActiveAt *time.Time `json:"lastActiveAt"`
	}
	if found, err := s.d.DB.C("functions").Get(ctx, cr.ExternalID, &rec); err != nil || !found || rec.LastActiveAt == nil {
		return nil
	}
	fc := es.SandboxConfig().Functions.WithDefaults()
	if function.EffectiveFloor(fc, rec.MinInstances) > 0 {
		return nil
	}
	idle := time.Duration(min(max(rec.IdleSeconds, fc.MinIdleSeconds), fc.MaxIdleSeconds)) * time.Second
	return billingresource.FunctionPlannedEnd(cr, rec.LastActiveAt.Add(idle))
}

var _ billing.Forecaster = (*Service)(nil)
