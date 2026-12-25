// Package billingjob is the charge cron driver: {minutely,hourly,
// monthly}Charge (load ACTIVE profiles + all externalServices + billingConfig, fan out per
// profile) folded together with the consumer + BillingJobService
// .charge{Minutely,Hourly,Monthly}BillingResource → chargeBillingResource. It runs
// in-process under a ShedLock (scheduler.RunLocked) instead of fanning a RabbitMQ message
// per profile — the per-profile unit of work is identical.
//
// The charge step reads the PostgreSQL CACHE (cloudResource + usageMetrics + pricePlan), NOT
// live cloud — so the whole driver is testcontainer-verifiable. Populating that cache is
// the SYNC providers + metrics job (live cloud, separate).
package billingjob

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// Deps are the collaborators the charge driver needs. Registry maps a CloudResourceType to
// its cloud→billing Provider (SERVER → billingresource.ServerProvider, etc.).
type Deps struct {
	Billing          *billing.Repo
	ExternalServices *externalservice.Service
	Projects         *project.Repo
	Orgs             *org.Repo
	Pricing          *pricing.Repo
	Engine           *pricing.Engine
	Cloud            *cloud.Repo
	Registry         map[string]billingresource.Provider
	// DB is the primary store. The durable worker requires it for preflight DDL;
	// tests/legacy direct callers may omit it and retain lazy table creation.
	DB  *pgdoc.DB
	Now func() time.Time
}

type Service struct {
	d        Deps
	prepare  sync.Mutex
	prepared bool
}

func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{d: d}
}

// Charge is the cron entry point (one of minutely/hourly/monthly). It gates on
// isBillingEnabled, loads the ACTIVE and SUSPENDED profiles + every external service + the billing
// context, then charges each profile. Errors per profile are logged-and-skipped (the
// per-profile consumer isolates failures) so one bad profile can't stall the rest.
//
// A SUSPENDED profile is passed over too, and rated nothing: the pass moves its items' watermarks
// (chargedProject), so the time it was suspended is not billed when it resumes.
func (s *Service) Charge(ctx context.Context, timeUnit string, now time.Time) error {
	enabled, err := s.billingEnabled(ctx)
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	profiles, err := s.passedProfiles(ctx)
	if err != nil {
		return err
	}
	externalServices, err := s.d.ExternalServices.List(ctx)
	if err != nil {
		return err
	}
	bc, err := s.billingContext(ctx)
	if err != nil {
		return err
	}
	cycleStart, cycleEnd, cycleTimestamp := chargeCycle(now, timeUnit)
	var firstErr error
	for i := range profiles {
		if err := s.chargeBillingResource(ctx, &profiles[i], bc, externalServices, timeUnit, cycleTimestamp, cycleStart, cycleEnd); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ActiveProfileIDs returns the ids of every profile a charge passes over, ACTIVE and SUSPENDED: the
// work-list the durable producer enqueues (one job per id), gated on isBillingEnabled like Charge.
// The name is the producer's interface; a SUSPENDED profile is in it so its watermarks keep moving.
func (s *Service) ActiveProfileIDs(ctx context.Context) ([]string, error) {
	enabled, err := s.billingEnabled(ctx)
	if err != nil || !enabled {
		return nil, err
	}
	profiles, err := s.passedProfiles(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(profiles))
	for i := range profiles {
		ids = append(ids, profiles[i].ID)
	}
	return ids, nil
}

// passedProfiles are the profiles a charge passes over: ACTIVE ones are rated, SUSPENDED ones only
// have their watermarks moved. NEW and SKIP profiles are not charged at all.
func (s *Service) passedProfiles(ctx context.Context) ([]billing.BillingProfile, error) {
	profiles, err := s.d.Billing.FindByStatus(ctx, billing.StatusActive)
	if err != nil {
		return nil, err
	}
	suspended, err := s.d.Billing.FindByStatus(ctx, billing.StatusSuspended)
	if err != nil {
		return nil, err
	}
	return append(profiles, suspended...), nil
}

// passed reports a profile a charge passes over (passedProfiles).
func passed(p *billing.BillingProfile) bool {
	return p != nil && (p.Status == billing.StatusActive || p.Status == billing.StatusSuspended)
}

// ChargeProfileByID charges ONE profile — the fan-out consumer's unit of work, identical to
// the in-process Charge loop body (the per-profile consumer). A vanished profile, or one that is
// neither ACTIVE nor SUSPENDED, is a no-op (it may have changed since the job was published).
func (s *Service) ChargeProfileByID(ctx context.Context, profileID, timeUnit string, now time.Time) error {
	cycle, err := NewCycle(profileID, timeUnit, now)
	if err != nil {
		return err
	}
	if s.d.DB == nil {
		return s.chargeProfile(ctx, profileID, timeUnit, cycle.CycleAt)
	}
	if err := s.Prepare(ctx); err != nil {
		return err
	}
	return s.d.Pricing.WithChargeReceipt(ctx, profileID, timeUnit, cycle.CycleAt, func(ctx context.Context) error {
		return s.chargeProfile(ctx, profileID, timeUnit, cycle.CycleAt)
	})
}

// Prepare creates the finite set of native cache/config tables BEFORE the worker
// enters its billing transaction. Missing-table auto-create cannot run in an
// aborted PostgreSQL transaction. There are no cloud or payment calls here.
func (s *Service) Prepare(ctx context.Context) error {
	if s.d.DB == nil {
		return nil
	}
	s.prepare.Lock()
	defer s.prepare.Unlock()
	if s.prepared {
		return nil
	}
	for _, table := range []string{"billingConfiguration", "billingProfile", "externalService", "organization", "project", "pricePlan", "pricePlanRule", "priceAdjustmentRule", "savingsContract", "cloudResource", "cloudResourceHistory", "usageMetrics", "meterState"} {
		if err := s.d.DB.C(table).Ensure(ctx); err != nil {
			return err
		}
	}
	if err := s.d.Pricing.PrepareCharges(ctx); err != nil {
		return err
	}
	s.prepared = true
	return nil
}

func (s *Service) chargeProfile(ctx context.Context, profileID, timeUnit string, now time.Time) error {
	enabled, err := s.billingEnabled(ctx)
	if err != nil || !enabled {
		return err
	}
	profile, err := s.d.Billing.FindByID(ctx, profileID)
	if err != nil {
		return err
	}
	if !passed(profile) {
		return nil
	}
	externalServices, err := s.d.ExternalServices.List(ctx)
	if err != nil {
		return err
	}
	bc, err := s.billingContext(ctx)
	if err != nil {
		return err
	}
	cycleStart, cycleEnd, cycleTimestamp := chargeCycle(now, timeUnit)
	return s.chargeBillingResource(ctx, profile, bc, externalServices, timeUnit, cycleTimestamp, cycleStart, cycleEnd)
}

// chargeBillingResource charges the billing resources for one profile: for
// each external service, gather the project-scoped billing resources, select the applicable
// price-plan rules, and apply them onto the locked current bill.
func (s *Service) chargeBillingResource(
	ctx context.Context,
	profile *billing.BillingProfile,
	bc pricing.BillingContext,
	externalServices []externalservice.ExternalService,
	timeUnit string,
	cycleTimestamp, cycleStart, cycleEnd time.Time,
) error {
	active := profile.Status == billing.StatusActive
	// A month rule is paid up front by a profile that is being rated; a suspended one has nothing to pay
	// and no watermark of that cadence to move.
	if !active && timeUnit == pricing.TimeUnitMonth {
		return nil
	}
	projects, err := s.chargedProjects(ctx, profile)
	if err != nil {
		return err
	}
	planIDs, includePublic := pricePlanConfig(profile)
	for i := range externalServices {
		es := &externalServices[i]
		rc := pricing.RatingContext{TimeUnit: timeUnit, CycleTimestamp: cycleTimestamp}
		resources, _, err := s.billingResources(ctx, bc, projects, es, timeUnit, cycleStart, cycleTimestamp)
		if err != nil {
			return err
		}
		// An ACTIVE profile gets its bill opened even with nothing on it, as before. A suspended one
		// with nothing to move needs none.
		if !active && len(resources) == 0 {
			continue
		}
		plans, rules, err := s.d.Pricing.ChargeRules(ctx, planIDs, includePublic, es.ID, timeUnit)
		if err != nil {
			return err
		}
		adjust, err := s.billAdjuster(ctx, profile, plans, cycleStart, cycleEnd)
		if err != nil {
			return err
		}
		// THE CHARGE SEAM: everything above is resolution (cloud cache → billable units, in the
		// billingapi wire contract); everything below is rating (price them onto the bill). When
		// billing moves out, resolution stays here and the wire resources are POSTed to the billing
		// service, which performs exactly this FromAPIResources + ChargeBillingResources step.
		if _, err := pricing.ChargeBillingResources(ctx, s.d.Pricing, s.d.Engine, rc, bc, profile.ID, rules, pricing.FromAPIResources(resources), cycleStart, cycleEnd, cycleTimestamp, profile.Currency, adjust); err != nil {
			return err
		}
	}
	return nil
}

// billAdjuster builds the after-rating bill adjustment closure (the applyPricePlans tail):
// savings-contract discounts for contracts covering the billing cycle + the price-adjustment rules
// of the service's price plans. Returns nil if neither applies (cheap no-op for the common case).
func (s *Service) billAdjuster(ctx context.Context, profile *billing.BillingProfile, plans []pricing.PricePlan, cycleStart, cycleEnd time.Time) (func(*pricing.Bill), error) {
	contracts, err := s.d.Billing.SavingsContractsByBillingProfile(ctx, profile.ID)
	if err != nil {
		return nil, err
	}
	savings := savingsAdjOf(contracts, cycleStart, cycleEnd)
	planIDs := make([]string, 0, len(plans))
	for i := range plans {
		planIDs = append(planIDs, plans[i].ID)
	}
	rules, err := s.d.Billing.PriceAdjustmentRulesByPricePlanIDs(ctx, planIDs)
	if err != nil {
		return nil, err
	}
	if len(savings) == 0 && len(rules) == 0 {
		return nil, nil
	}
	// The catalog is produced by the resolution side in the billingapi wire contract; the engine
	// (rating side) takes its own types.
	catalog := pricing.FromAPIResourceTypes(billingresource.Catalog())
	return func(bill *pricing.Bill) {
		s.d.Engine.ApplySavingsContractDiscounts(bill, savings, catalog)
		s.d.Engine.ApplyPriceAdjustmentRules(bill, rules, catalog)
	}, nil
}

// availableSavingsAdj adapts the profile's ACTIVE savings contracts that cover the whole billing cycle
// (listAvailableContractsByBillingProfileId: startDate ≤ cycleStart AND endDate ≥ cycleEnd) into
// the pricing-native discount inputs. A cancelled, expired or unpaid contract discounts nothing.
func (s *Service) availableSavingsAdj(ctx context.Context, bpID string, cycleStart, cycleEnd time.Time) []pricing.SavingsContractAdj {
	contracts, err := s.d.Billing.SavingsContractsByBillingProfile(ctx, bpID)
	if err != nil {
		return nil
	}
	return savingsAdjOf(contracts, cycleStart, cycleEnd)
}

func savingsAdjOf(contracts []billing.SavingsContract, cycleStart, cycleEnd time.Time) []pricing.SavingsContractAdj {
	out := make([]pricing.SavingsContractAdj, 0, len(contracts))
	for i := range contracts {
		c := &contracts[i]
		if c.Status != billing.SavingsStatusActive || c.UpfrontUnpaid() || c.StartDate == nil || c.EndDate == nil || c.StartDate.After(cycleStart) || c.EndDate.Before(cycleEnd) {
			continue
		}
		committed, rate := decimal.Zero, decimal.Zero
		if c.MonthlyCommittedAmount != nil {
			committed = *c.MonthlyCommittedAmount
		}
		if c.DiscountRate != nil {
			rate = *c.DiscountRate
		}
		targets := make([]pricing.AdjustmentTarget, 0, len(c.Targets))
		for _, t := range c.Targets {
			targets = append(targets, pricing.AdjustmentTarget{ResourceType: t.ResourceType, Filters: t.Filters})
		}
		out = append(out, pricing.SavingsContractAdj{
			ID: c.ID, SavingsPlanName: c.SavingsPlanName, MonthlyCommittedAmount: committed, DiscountRate: rate,
			PaidUpfront: c.PaidUpfront, StartDate: c.StartDate, EndDate: c.EndDate, Targets: targets,
		})
	}
	return out
}

// activeProjectsWithServices returns the profile's active projects with services: the profile's projects
// (direct + via its orgs) filtered to ENABLED ones that have at least one service. It is the rated
// set and nothing else: the forecast and the external provider's resolution use it.
func (s *Service) activeProjectsWithServices(ctx context.Context, billingProfileID string) ([]chargedProject, error) {
	all, err := s.profileProjects(ctx, billingProfileID)
	if err != nil {
		return nil, err
	}
	out := make([]chargedProject, 0, len(all))
	for i := range all {
		if all[i].IsEnabled() && all[i].HasServices() {
			out = append(out, chargedProject{Project: all[i], rated: true})
		}
	}
	return out, nil
}

// profileProjects are the projects the profile pays for, whatever their status (direct + via its orgs).
func (s *Service) profileProjects(ctx context.Context, billingProfileID string) ([]project.Project, error) {
	orgs, err := s.d.Orgs.FindAllByBillingProfileID(ctx, billingProfileID)
	if err != nil {
		return nil, err
	}
	orgIDs := make([]string, 0, len(orgs))
	for i := range orgs {
		orgIDs = append(orgIDs, orgs[i].ID)
	}
	return s.d.Projects.AllByBillingProfile(ctx, billingProfileID, orgIDs)
}

// billingResources builds the billing resources (project-scoped): for each project attached to the
// external service, dispatch its cloud resources through the type→Provider registry into priced
// BillingResources, plus the rows archived this cycle (their final interval). A month rule is paid
// up front when first rated, so an archived row owes it nothing.
//
// A project that is not rated (chargedProject) is fed too on a minute or hour pass, as held resources:
// what it ran up to the moment it stopped is billed, and the time since is written off.
//
// While the provider's state is stale nothing it reports is billed and the elapsed time is written
// off: the resources behind that time could not be observed (plan decision 12). The same holds for one project
// whose own state is (cloud.MeterState.ProjectStale), and for no other project of the provider. For a sandbox
// provider that is its function rows only. A project that is not rated is judged at its stop, as its deletion judges it
// (chargeProjectAt): it is not sampled after that. stale reports that such a write-off was made.
func (s *Service) billingResources(ctx context.Context, bc pricing.BillingContext, projects []chargedProject, es *externalservice.ExternalService, timeUnit string, cycleStart, cycleTimestamp time.Time) (out []*billingapi.BillingResource, stale bool, err error) {
	out = []*billingapi.BillingResource{}
	pbc := pricing.ToAPIBillingContext(bc)
	pbc.CycleStart, pbc.At = cycleStart, cycleTimestamp
	serviceID := es.ID
	for i := range projects {
		p := &projects[i]
		if !p.HasService(serviceID) || (!p.rated && timeUnit == pricing.TimeUnitMonth) {
			continue
		}
		brs, err := s.projectResources(ctx, pbc, p.ID, serviceID, timeUnit, cycleStart)
		if err != nil {
			return nil, false, err
		}
		at := &cycleTimestamp
		if !p.rated {
			brs = held(brs, p.BillingStoppedAt, timeUnit, cycleStart)
			at = earlier(p.BillingStoppedAt, at)
		}
		wrote, err := s.writeOffStale(ctx, es, brs, *at)
		if err != nil {
			return nil, false, err
		}
		stale = stale || wrote
		out = append(out, brs...)
	}
	return out, stale, nil
}

// projectResources are one project's billing resources on one service: its live rows, and on a minute
// or hour pass the rows archived this cycle (their final interval). A month rule is paid up front
// when first rated, so an archived row owes it nothing.
func (s *Service) projectResources(ctx context.Context, pbc billingapi.BillingContext, projectID, serviceID, timeUnit string, cycleStart time.Time) ([]*billingapi.BillingResource, error) {
	brs, err := billingresource.GetBillingResources(ctx, s.d.Cloud, s.d.Registry, projectID, serviceID, pbc)
	if err != nil || timeUnit == pricing.TimeUnitMonth {
		return brs, err
	}
	archived, err := billingresource.GetArchivedBillingResources(ctx, s.d.Cloud, s.d.Registry, projectID, serviceID, cycleStart, pbc)
	if err != nil {
		return nil, err
	}
	return append(brs, archived...), nil
}

// writeOffStale marks what a provider with stale state reports as not billed, the time written off,
// and reports whether it marked anything. `at` is the moment the staleness is judged at.
func (s *Service) writeOffStale(ctx context.Context, es *externalservice.ExternalService, out []*billingapi.BillingResource, at time.Time) (bool, error) {
	serviceID := es.ID
	stale := false
	if es.IsProxmox() {
		state, err := s.d.Cloud.MeterState(ctx, serviceID)
		if err != nil {
			return false, err
		}
		for _, b := range out {
			// A time that began after `at` says nothing of what is judged at `at`: a project that stopped before it is
			// owed the unit it stopped in, also when that unit's pass runs after the time.
			b.Unobserved = slices.DeleteFunc(state.UnobservedOf(b.ProjectID), func(i billingapi.Interval) bool { return !i.From.Before(at) })
			if !es.IsDisabled() && state.ProjectStale(b.ProjectID, at) {
				b.NotEligibleForBilling, b.SkipInterval = true, true
				stale = true
			}
		}
	}
	// A sandbox provider's heartbeat is the function sync's: it is stamped after each good list of the provider's
	// function Deployments. Only its function rows rest on that list, so only they are written off while it is stale
	// (a function recorded running on a cluster nobody can see is billed for up to 30 minutes at its last count, then
	// not any more). Its status is not asked: a disabled provider's functions are at zero, and one that is not would
	// otherwise bill without end.
	if es.IsSandbox() {
		state, err := s.d.Cloud.MeterState(ctx, serviceID)
		if err != nil {
			return false, err
		}
		if state.Stale(at) {
			for _, b := range out {
				if b.ResourceType == "function" {
					b.NotEligibleForBilling, b.SkipInterval = true, true
					stale = true
				}
			}
		}
	}
	return stale, nil
}

// billingEnabled reports whether billing is enabled. Open-source build (no
// gate: reduces to whether a billingConfiguration document exists.
func (s *Service) billingEnabled(ctx context.Context) (bool, error) {
	_, _, found, err := s.d.Billing.Configuration(ctx)
	if err != nil {
		return false, err
	}
	return found, nil
}

// billingContext builds the per-charge BillingContext from billingConfiguration.settings.timeUnitLimits,
// the setting the price display reads (project.timeUnitSizeInMonth): a unit the operator did not set,
// or set to nothing, keeps pricing's default (minute 43200, hour 720, month 1). The charge used to
// ignore the setting, so a site showing a 744-hour month still stopped billing at 720 hours.
// A failed read fails the pass: rating with the defaults in its place would cap at the wrong month.
func (s *Service) billingContext(ctx context.Context) (pricing.BillingContext, error) {
	configured, err := s.d.Billing.TimeUnitLimits(ctx)
	if err != nil {
		return pricing.BillingContext{}, err
	}
	var limits map[string]int
	for unit, n := range configured {
		if n <= 0 {
			continue
		}
		if limits == nil {
			limits = map[string]int{}
		}
		limits[unit] = n
	}
	return pricing.BillingContext{TimeUnitLimits: limits}, nil
}

func pricePlanConfig(p *billing.BillingProfile) (ids []string, includePublic bool) {
	if p.PricePlanConfig == nil {
		return nil, false
	}
	return p.PricePlanConfig.PricePlanIDs, p.PricePlanConfig.IncludePublicPricePlans
}

// monthBounds returns [first-of-month 00:00, first-of-next-month 00:00) in UTC — the billing
// cycle window (cycleStart matches ServerProvider.firstDayOfCurrentMonth so the usage-metrics
// lookup lines up).
func monthBounds(now time.Time) (time.Time, time.Time) {
	y, m, _ := now.UTC().Date()
	start := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 1, 0)
}

// chargeCycle returns the billing cycle a charge belongs to and its timestamp. A minute or hour pass
// bills the interval ending at its timestamp, so the pass landing on the 1st at 00:00 closes the month
// before it: the bill of the month the time was used in. A month rule is paid up front, so its pass
// belongs to the month it starts.
func chargeCycle(now time.Time, timeUnit string) (cycleStart, cycleEnd, cycleTimestamp time.Time) {
	cycleTimestamp = truncateForTimeUnit(now, timeUnit)
	if timeUnit == pricing.TimeUnitMonth {
		cycleStart, cycleEnd = monthBounds(now)
		return cycleStart, cycleEnd, cycleTimestamp
	}
	cycleStart, cycleEnd = monthBounds(cycleTimestamp.Add(-time.Nanosecond))
	return cycleStart, cycleEnd, cycleTimestamp
}

// truncateForTimeUnit mirrors Instant.truncatedTo: MINUTE→minute, HOUR→hour, MONTH→day.
func truncateForTimeUnit(now time.Time, timeUnit string) time.Time {
	now = now.UTC()
	switch timeUnit {
	case pricing.TimeUnitMinute:
		return now.Truncate(time.Minute)
	case pricing.TimeUnitHour:
		return now.Truncate(time.Hour)
	case pricing.TimeUnitMonth:
		y, m, d := now.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	default:
		return now
	}
}
