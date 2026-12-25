package billingjob

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// stopped.go is what the charge does with time that is not rated, and with the two moments a
// project's rating changes hands outside a pass.
//
// The policy (docs/billing.md, "What is rated, and what is not"): a project is rated while it is
// ENABLED and its profile ACTIVE, and at no other time. The bill item's watermark is what the next
// pass counts from, and it moves only when a pass moves it. So a project that stopped being rated
// was billed, on the first pass after it came back, for the whole time it was away; and the interval
// between its last pass and the moment it stopped was never billed at all, which for a project
// deleted before its first hourly pass was everything it ever ran.
//
// Three things close that, all with the engine as it is (a deletedAt bounds the last interval, a
// skipped interval moves the watermark without charging):
//   - every minute and hour pass also covers the projects that are not rated, and the SUSPENDED
//     profiles: their resources are fed as held (below);
//   - a project about to be deleted is charged once more before its rows go (ChargeStoppedProject);
//   - a project moving to another profile is charged on the one it leaves and started on the one it
//     joins, in the transaction of the move (MoveProject).

// chargedProject is one project a profile pays for, and what a pass does with it.
type chargedProject struct {
	project.Project
	// rated: the profile is ACTIVE and the project ENABLED, so its resources accrue. Otherwise they
	// are held: billed up to the moment the project stopped, then written off pass by pass.
	rated bool
}

// chargedProjects are the profile's projects with services, whatever their status.
func (s *Service) chargedProjects(ctx context.Context, profile *billing.BillingProfile) ([]chargedProject, error) {
	all, err := s.profileProjects(ctx, profile.ID)
	if err != nil {
		return nil, err
	}
	active := profile.Status == billing.StatusActive
	out := make([]chargedProject, 0, len(all))
	for i := range all {
		if all[i].HasServices() {
			out = append(out, chargedProject{Project: all[i], rated: active && all[i].IsEnabled()})
		}
	}
	return out, nil
}

// held turns the resources of a project that is not rated into what a minute or hour pass feeds:
//
//  1. When the project's stop is known and inside this cycle, a copy of each resource that ends at
//     the stop, rounded up to the unit: the interval it ran since its last charge is billed, a started
//     unit being a billed unit as everywhere else, and the watermark lands on the unit's end. Fed
//     again on later passes it counts nothing (the end is behind the watermark).
//  2. Each resource as not eligible with its interval skipped: nothing accrues and the watermark
//     moves to the pass, so the time the project is down is written off instead of being billed back
//     on the first pass after it comes up.
//
// The stop is rounded up, not used as is, because the resource may come back (an enable, a cancelled
// deletion): a watermark left inside a unit would count that unit a second time on the next pass.
func held(brs []*billingapi.BillingResource, stoppedAt *time.Time, timeUnit string, cycleStart time.Time) []*billingapi.BillingResource {
	out := make([]*billingapi.BillingResource, 0, 2*len(brs))
	if stoppedAt != nil && stoppedAt.After(cycleStart) {
		end := ceilForTimeUnit(*stoppedAt, timeUnit)
		for _, b := range brs {
			if b == nil {
				continue
			}
			last := *b
			last.DeletedAt = earlier(b.DeletedAt, &end)
			out = append(out, &last)
		}
	}
	for _, b := range brs {
		if b == nil {
			continue
		}
		b.NotEligibleForBilling, b.SkipInterval = true, true
		out = append(out, b)
	}
	return out
}

func earlier(a, b *time.Time) *time.Time {
	if a != nil && (b == nil || a.Before(*b)) {
		return a
	}
	return b
}

// ceilForTimeUnit is the end of the minute or hour `t` is in (t itself on a boundary).
func ceilForTimeUnit(t time.Time, timeUnit string) time.Time {
	floor := truncateForTimeUnit(t, timeUnit)
	if floor.Equal(t.UTC()) {
		return floor
	}
	switch timeUnit {
	case pricing.TimeUnitMinute:
		return floor.Add(time.Minute)
	case pricing.TimeUnitHour:
		return floor.Add(time.Hour)
	}
	return floor
}

// intervalUnits are the cadences that bill elapsed time. A month rule is paid up front.
var intervalUnits = []string{pricing.TimeUnitMinute, pricing.TimeUnitHour}

// ChargeStoppedProject bills what a project ran up to the moment it left ENABLED
// (project.BillingStoppedAt), on the profile that pays for it. The deletion job calls it before the
// cascade: once the project's doc is gone no pass lists it, and its archived rows are never fed. It
// is the pass that would have closed the unit the project stopped in, run now for this one project,
// under the profile lock like every charge. Repeating it charges nothing: the watermarks are where
// it left them. Once the cycle's bill is sent it returns pricing.ErrChargeReconciliation only when that
// bill did not count the unit: a project stopped at 23:50 on the 31st whose cascade fails past the
// send was billed to 00:00 by the passes that held it, and is not an alert at every sweep.
//
// Nothing is charged for a project that was not being rated when it stopped (no stop recorded), when
// billing is off, or when its profile is not one a charge passes over.
func (s *Service) ChargeStoppedProject(ctx context.Context, p *project.Project) error {
	if p == nil || p.BillingStoppedAt == nil || !p.HasServices() {
		return nil
	}
	enabled, err := s.billingEnabled(ctx)
	if err != nil || !enabled {
		return err
	}
	profileID, err := s.payingProfileID(ctx, p)
	if err != nil || profileID == "" {
		return err
	}
	profile, err := s.d.Billing.FindByID(ctx, profileID)
	if err != nil || !passed(profile) {
		return err
	}
	if err := s.Prepare(ctx); err != nil {
		return err
	}
	return s.chargeProjectAt(ctx, profile, p, *p.BillingStoppedAt, false)
}

// payingProfileID is the profile that pays for the project: its own, else its organization's.
func (s *Service) payingProfileID(ctx context.Context, p *project.Project) (string, error) {
	if p.BillingProfileID != "" {
		return p.BillingProfileID, nil
	}
	if p.OrganizationID == "" {
		return "", nil
	}
	o, err := s.d.Orgs.FindByID(ctx, p.OrganizationID)
	if err != nil || o == nil {
		return "", err
	}
	return o.BillingProfileID, nil
}

// chargeProjectAt runs, for one project on one profile, the minute and the hour pass that close the
// unit `at` is in. start=false bills the project up to there (the profile it leaves, or its last
// charge before deletion). start=true charges nothing and puts the watermarks there (the profile it
// joins): the items exist from then on, so the next pass counts from the move and not from the start
// of the month. Both leave the watermark on the unit's end, so the unit the move or the stop falls in
// is billed once, by the side that had the project when it started.
func (s *Service) chargeProjectAt(ctx context.Context, profile *billing.BillingProfile, p *project.Project, at time.Time, start bool) error {
	externalServices, err := s.d.ExternalServices.List(ctx)
	if err != nil {
		return err
	}
	bc, err := s.billingContext(ctx)
	if err != nil {
		return err
	}
	planIDs, includePublic := pricePlanConfig(profile)
	for _, unit := range intervalUnits {
		cutoff := ceilForTimeUnit(at, unit)
		cycleStart, cycleEnd, _ := chargeCycle(cutoff, unit)
		pbc := pricing.ToAPIBillingContext(bc)
		pbc.CycleStart, pbc.At = cycleStart, cutoff
		for i := range externalServices {
			es := &externalServices[i]
			if !p.HasService(es.ID) {
				continue
			}
			resources, err := s.projectResources(ctx, pbc, p.ID, es.ID, unit, cycleStart)
			if err != nil {
				return err
			}
			if len(resources) == 0 {
				continue
			}
			for _, b := range resources {
				if start {
					b.NotEligibleForBilling, b.SkipInterval = true, true
				} else {
					b.DeletedAt = earlier(b.DeletedAt, &cutoff)
				}
			}
			if _, err := s.writeOffStale(ctx, es, resources, at); err != nil {
				return err
			}
			rated := pricing.FromAPIResources(resources)
			// An issued cycle that counted the unit already has nothing left to charge: the passes that
			// held a stopped project billed the unit it stopped in before the bill was sent. Only what is
			// left is ErrChargeReconciliation.
			if !start {
				issued, err := s.d.Pricing.IssuedBill(ctx, profile.ID, cycleStart, cycleEnd)
				if err != nil {
					return err
				}
				if issued != nil && pricing.ChargedUpTo(issued, rated, unit, cutoff) {
					continue
				}
			}
			plans, rules, err := s.d.Pricing.ChargeRules(ctx, planIDs, includePublic, es.ID, unit)
			if err != nil {
				return err
			}
			adjust, err := s.billAdjuster(ctx, profile, plans, cycleStart, cycleEnd)
			if err != nil {
				return err
			}
			rc := pricing.RatingContext{TimeUnit: unit, CycleTimestamp: cutoff}
			if _, err := pricing.ChargeBillingResources(ctx, s.d.Pricing, s.d.Engine, rc, bc, profile.ID, rules, rated, cycleStart, cycleEnd, cutoff, profile.Currency, adjust); err != nil {
				return err
			}
		}
	}
	return nil
}

// MoveProject runs `write`, the change of the profile or organization that pays for a project, and in
// the same transaction, under both profiles' locks (taken in sorted order), settles the two sides:
//
//   - the profile the project leaves is charged up to the move, if the project was being rated: no
//     later pass of that profile lists the project;
//   - the profile it joins gets the project's items with their watermarks at the move. Without them
//     its first pass opened each item at the start of the month (or the resource's creation) and
//     billed the month to date a second time.
//
// write must use the context it is given. A write that does not change who pays, a profile no charge
// passes over (NEW, SKIP, none) and a site without billing need nothing more than the write. An
// error rolls the move back with it. The one exception is a cycle that needs an operator
// (pricing.ErrChargeReconciliation, its bill already issued): that side is logged for reconciliation
// and the move goes through.
func (s *Service) MoveProject(ctx context.Context, projectID string, write func(ctx context.Context) error) error {
	enabled, err := s.billingEnabled(ctx)
	if err != nil {
		return err
	}
	if !enabled || s.d.DB == nil {
		return write(ctx)
	}
	before, err := s.d.Projects.FindByID(ctx, projectID)
	if err != nil {
		return err
	}
	if before == nil {
		return write(ctx)
	}
	fromID, err := s.payingProfileID(ctx, before)
	if err != nil {
		return err
	}
	if err := s.Prepare(ctx); err != nil {
		return err
	}
	at := s.d.Now().UTC()
	return s.d.DB.WithTx(ctx, func(ctx context.Context) error {
		if err := write(ctx); err != nil {
			return err
		}
		after, err := s.d.Projects.FindByID(ctx, projectID)
		if err != nil || after == nil {
			return err
		}
		toID, err := s.payingProfileID(ctx, after)
		if err != nil || toID == fromID {
			return err
		}
		return s.settleMove(ctx, at, fromID, toID, []project.Project{*before})
	})
}

// MoveOrganization is MoveProject for a change of the profile an organization pays with. write re-points the organization,
// and every project of it with no profile of its own moves with it: each is settled as MoveProject settles one, in the same
// transaction, under the same two locks. Without it the profile joined opened each item at the start of the month (or the
// resource's creation) and billed the month to date a second time, and the profile left never billed the hour in progress.
func (s *Service) MoveOrganization(ctx context.Context, orgID string, write func(ctx context.Context) error) error {
	enabled, err := s.billingEnabled(ctx)
	if err != nil {
		return err
	}
	if !enabled || s.d.DB == nil {
		return write(ctx)
	}
	before, err := s.d.Orgs.FindByID(ctx, orgID)
	if err != nil {
		return err
	}
	if before == nil {
		return write(ctx)
	}
	if err := s.Prepare(ctx); err != nil {
		return err
	}
	at := s.d.Now().UTC()
	return s.d.DB.WithTx(ctx, func(ctx context.Context) error {
		// Read before the write, as MoveProject reads its project: a project the hold disables in the write was being rated
		// on the profile left until the move, and is charged there.
		all, err := s.d.Projects.ListByOrganizationID(ctx, orgID)
		if err != nil {
			return err
		}
		if err := write(ctx); err != nil {
			return err
		}
		after, err := s.d.Orgs.FindByID(ctx, orgID)
		if err != nil || after == nil || after.BillingProfileID == before.BillingProfileID {
			return err
		}
		moved := all[:0]
		for _, p := range all {
			if p.BillingProfileID == "" {
				moved = append(moved, p)
			}
		}
		return s.settleMove(ctx, at, before.BillingProfileID, after.BillingProfileID, moved)
	})
}

// settleMove settles projects that changed paying profile at `at`, inside the transaction of the write that moved them: it
// takes both profiles' locks (in sorted order), charges each project that was being rated on the profile it left up to the
// move, and starts each on the profile it joined at the move. A profile no charge passes over (NEW, SKIP, none) has nothing
// to settle.
func (s *Service) settleMove(ctx context.Context, at time.Time, fromID, toID string, moved []project.Project) error {
	ids := make([]string, 0, 2)
	for _, id := range []string{fromID, toID} {
		if id != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := s.d.DB.LockXact(ctx, pricing.ProfileLockKey(id)); err != nil {
			return err
		}
	}
	load := func(id string) (*billing.BillingProfile, error) {
		if id == "" {
			return nil, nil
		}
		profile, err := s.d.Billing.FindByID(ctx, id)
		if err != nil || !passed(profile) {
			return nil, err
		}
		return profile, nil
	}
	from, err := load(fromID)
	if err != nil {
		return err
	}
	to, err := load(toID)
	if err != nil {
		return err
	}
	side := func(profile *billing.BillingProfile, p *project.Project, start bool) error {
		if profile == nil {
			return nil
		}
		err := s.chargeProjectAt(ctx, profile, p, at, start)
		if errors.Is(err, pricing.ErrChargeReconciliation) {
			slog.Error("project move: a billing cycle needs reconciliation, this side of the move was not settled",
				"alert", "project_move_unsettled", "projectId", p.ID, "billingProfileId", profile.ID, "joining", start, "at", at)
			return nil
		}
		return err
	}
	for i := range moved {
		p := &moved[i]
		if p.IsEnabled() {
			if err := side(from, p, false); err != nil {
				return err
			}
		}
		if err := side(to, p, true); err != nil {
			return err
		}
	}
	return nil
}
