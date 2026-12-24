//go:build integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/cloud/metrics"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/billingjob"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// flatProvider bills one "flat_test" resource per FLAT_TEST row, one unit of it: with the fixture's
// rule (1.00 an hour) a bill's net is the number of hours it was charged.
type flatProvider struct{}

func (flatProvider) Type() string { return "FLAT_TEST" }
func (flatProvider) GetBillingInformation(_ context.Context, _ billingapi.BillingContext, cr *cloud.CloudResource) ([]*billingapi.BillingResource, error) {
	return []*billingapi.BillingResource{{
		ResourceID: cr.ID, ProjectID: cr.ProjectID, ResourceType: "flat_test", Values: map[string]any{"units": 1},
		BillingResourceType: &billingapi.BillingResourceType{ResourceType: "flat_test", Attributes: []billingapi.ResourceAttribute{{Name: "units", Type: "number"}}},
	}}, nil
}

// unratedFixture is one site: billing configured, a public plan with an hourly rule of 1.00 per
// flat_test unit (and 1.00 per vCPU of an instance), and a charge job whose clock the test sets.
type unratedFixture struct {
	t      *testing.T
	db     *pgdoc.DB
	cloud  *cloud.Repo
	driver *billingjob.Service
	now    time.Time
}

func newUnratedFixture(t *testing.T, config pgdoc.M) *unratedFixture {
	t.Helper()
	db := freshPG(t)
	f := &unratedFixture{t: t, db: db, cloud: cloud.NewRepo(db)}
	if config == nil {
		config = pgdoc.M{}
	}
	config["baseCurrency"] = "USD"
	mustInsert(t, db, "billingConfiguration", config)
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-x", "type": externalservice.TypeCloud, "name": "dev", "config": pgdoc.M{}})
	mustInsert(t, db, "pricePlan", pricing.PricePlan{ID: "pp", Enabled: true, AccessMode: pricing.AccessPublic})
	mustInsert(t, db, "pricePlanRule", pricing.PricePlanRule{
		ID: "flat-hour", PricePlanID: "pp", TimeUnit: pricing.TimeUnitHour, ResourceType: "flat_test",
		Prices: []pricing.PricePlanRulePrice{{AttributeName: "units", Tiers: []pricing.PriceTier{{Value: dptr("1")}}}},
	})
	mustInsert(t, db, "pricePlanRule", pricing.PricePlanRule{
		ID: "vcpu-hour", PricePlanID: "pp", TimeUnit: pricing.TimeUnitHour, ResourceType: "instance",
		Prices: []pricing.PricePlanRulePrice{{AttributeName: "vcpus", Tiers: []pricing.PriceTier{{Value: dptr("1")}}}},
	})
	f.driver = billingjob.New(billingjob.Deps{
		DB: db, Billing: billing.NewRepo(db), ExternalServices: externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("dev-key")),
		Projects: project.NewRepo(db), Orgs: org.NewRepo(db), Pricing: pricing.NewRepo(db), Engine: pricing.NewEngine(pricing.SystemClock()),
		Cloud: f.cloud,
		Registry: map[string]billingresource.Provider{
			"FLAT_TEST": flatProvider{}, cloud.TypeServer: billingresource.NewServerProvider(metrics.NewRepo(db)),
			cloud.TypeVolume: billingresource.NewVolumeProvider(),
		},
		Now: func() time.Time { return f.now },
	})
	return f
}

func (f *unratedFixture) profile(status string) string {
	f.t.Helper()
	return mustInsertID(f.t, f.db, "billingProfile", pgdoc.M{"status": status, "currency": "USD", "pricePlanConfig": pgdoc.M{"includePublicPricePlans": true}})
}

// project is a project on its own profile, with one FLAT_TEST row created at `created`.
func (f *unratedFixture) project(profileID, status string, created time.Time) string {
	f.t.Helper()
	orgID := mustInsertID(f.t, f.db, "organization", pgdoc.M{"name": "acme"})
	id := mustInsertID(f.t, f.db, "project", pgdoc.M{
		"name": "p", "status": status, "organizationId": orgID, "billingProfileId": profileID,
		"memberships": []any{}, "services": []any{pgdoc.M{"serviceId": "svc-x"}},
	})
	if _, err := f.cloud.Insert(context.Background(), &cloud.CloudResource{
		ExternalID: "flat-" + id, ServiceID: "svc-x", ProjectID: id, Type: "FLAT_TEST", CreatedAt: &created, UpdatedAt: &created,
	}); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *unratedFixture) set(col, id string, fields pgdoc.M) {
	f.t.Helper()
	if ok, err := f.db.C(col).SetByID(context.Background(), id, fields, nil); err != nil || !ok {
		f.t.Fatalf("set %s %s: %v %v", col, id, ok, err)
	}
}

// hourly runs the hourly charge at each of the given times, in order.
func (f *unratedFixture) hourly(at ...time.Time) {
	f.t.Helper()
	for _, a := range at {
		f.now = a
		if err := f.driver.Charge(context.Background(), pricing.TimeUnitHour, a); err != nil {
			f.t.Fatalf("hourly charge at %s: %v", a.Format(time.RFC3339), err)
		}
	}
}

// billed is the net of the profile's bill for the month of `in`, and the hours counted on it.
func (f *unratedFixture) billed(profileID string, in time.Time) (decimal.Decimal, int64) {
	f.t.Helper()
	var bills []pricing.Bill
	if err := f.db.C("bill").Find(context.Background(), pgdoc.M{"billingProfileId": profileID}, &bills); err != nil {
		f.t.Fatal(err)
	}
	net, hours := decimal.Zero, int64(0)
	for _, b := range bills {
		if b.BillingCycle == nil || b.BillingCycle.StartDate == nil || b.BillingCycle.StartDate.Month() != in.Month() {
			continue
		}
		for _, it := range b.Items {
			net = net.Add(it.NetAmount)
			if it.TimeUnits != nil && it.TimeUnits.Hour != nil {
				hours += *it.TimeUnits.Hour
			}
		}
	}
	return net, hours
}

func (f *unratedFixture) wantBilled(what, profileID string, in time.Time, want string) {
	f.t.Helper()
	if net, hours := f.billed(profileID, in); !net.Equal(decimal.RequireFromString(want)) {
		f.t.Fatalf("%s: billed %s (%d hours), want %s", what, net, hours, want)
	}
}

func oct(day, h, m int) time.Time { return time.Date(2026, 10, day, h, m, 0, 0, time.UTC) }

// H1. A project created at 10:05 and scheduled for deletion at 10:20 is torn down at 10:26, before any
// hourly pass saw it. No later pass lists it, so the hour it ran was never charged. The deletion job
// now charges it before the cascade.
func TestProjectDeletedBetweenTwoPassesIsCharged(t *testing.T) {
	ctx := context.Background()
	f := newUnratedFixture(t, nil)
	bp := f.profile(billing.StatusActive)
	stopped := oct(10, 10, 20)
	id := f.project(bp, project.StatusEnabled, oct(10, 10, 5))
	f.set("project", id, pgdoc.M{"status": project.StatusScheduledForDeletion, "statusBeforeDeletion": project.StatusEnabled,
		"scheduledForDeletionAt": stopped, "billingStoppedAt": stopped})

	// The cascade archives the project's rows, as the real teardown does.
	job := project.NewDeletionJob(project.NewRepo(f.db), deleterFunc(func(ctx context.Context, projectID string) error {
		rows, err := f.cloud.FindByProjectAndService(ctx, projectID, "svc-x")
		if err != nil {
			return err
		}
		for i := range rows {
			if err := f.cloud.DeleteAndArchive(ctx, &rows[i], oct(10, 10, 26)); err != nil {
				return err
			}
		}
		return nil
	}), nil)
	job.SetFinalCharger(f.driver.ChargeStoppedProject)
	if n, err := job.ExecuteAll(ctx); err != nil || n != 1 {
		t.Fatalf("deleted = %d, %v; want 1", n, err)
	}
	f.wantBilled("after the deletion", bp, stopped, "1")

	// The passes that follow find nothing more to charge, and neither does a repeated final charge.
	f.hourly(oct(10, 11, 0), oct(10, 12, 0))
	f.wantBilled("after the next passes", bp, stopped, "1")
}

type deleterFunc func(ctx context.Context, projectID string) error

func (d deleterFunc) DeleteProjectResources(ctx context.Context, projectID string) error {
	return d(ctx, projectID)
}

// H1, the retry: a cascade that fails leaves the project for the next sweep, which charges again.
// The second final charge adds nothing.
func TestFinalChargeIsIdempotent(t *testing.T) {
	ctx := context.Background()
	f := newUnratedFixture(t, nil)
	bp := f.profile(billing.StatusActive)
	stopped := oct(10, 10, 20)
	id := f.project(bp, project.StatusEnabled, oct(10, 8, 30))
	f.hourly(oct(10, 9, 0), oct(10, 10, 0)) // hours 8 and 9
	f.set("project", id, pgdoc.M{"status": project.StatusDeleteInProgress, "billingStoppedAt": stopped})
	p, err := project.NewRepo(f.db).FindByID(ctx, id)
	if err != nil || p == nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := f.driver.ChargeStoppedProject(ctx, p); err != nil {
			t.Fatalf("final charge %d: %v", i, err)
		}
		f.wantBilled("final charge", bp, stopped, "3") // hours 8, 9 and the started hour 10
	}
	// The project is still there (the cascade failed): the passes that see it write the time off.
	f.hourly(oct(10, 11, 0), oct(10, 12, 0))
	f.wantBilled("while the deletion is retried", bp, stopped, "3")
}

// The final charge after the month's bill is sent. A project stopped at 23:50 on the 31st whose
// cascade keeps failing past the send at 00:30: the deletion sweep retries every minute. The held
// passes at 00:00 billed the hour it stopped in, so the sweep has nothing left to charge. Each retry
// got ErrChargeReconciliation and logged alert=project_final_charge_unbilled. When the 00:00 passes
// did not run, the hour it stopped in is not on the sent bill, and the alert stays.
func TestFinalChargeAfterTheMonthIsSent(t *testing.T) {
	nov1 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name        string
		closingPass bool
		want        string
		wantAlert   bool
	}{
		{"the held passes at 00:00 billed the hour it stopped in", true, "4", false},
		{"no pass after the stop: the hour it stopped in is left", false, "3", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			f := newUnratedFixture(t, nil)
			bp := f.profile(billing.StatusActive)
			stopped := oct(31, 23, 50)
			id := f.project(bp, project.StatusEnabled, oct(31, 20, 0))
			f.hourly(oct(31, 21, 0), oct(31, 22, 0), oct(31, 23, 0))
			f.set("project", id, pgdoc.M{"status": project.StatusDeleteInProgress, "scheduledForDeletionAt": stopped, "billingStoppedAt": stopped})
			if c.closingPass {
				f.now = nov1
				for _, unit := range []string{pricing.TimeUnitMinute, pricing.TimeUnitHour} {
					if err := f.driver.Charge(ctx, unit, nov1); err != nil {
						t.Fatalf("%s pass at 00:00: %v", unit, err)
					}
				}
			}
			billingRepo := billing.NewRepo(f.db)
			profile, err := billingRepo.FindByID(ctx, bp)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := billing.NewBillSendService(billingRepo, pricing.NewRepo(f.db)).SendBillForProfile(ctx, profile, nov1.Add(30*time.Minute)); err != nil || !ok {
				t.Fatalf("send: ok=%v err=%v", ok, err)
			}

			// The sweep at 00:31: the cascade fails again.
			var logs bytes.Buffer
			job := project.NewDeletionJob(project.NewRepo(f.db), deleterFunc(func(context.Context, string) error {
				return errors.New("cloud unreachable")
			}), slog.New(slog.NewTextHandler(&logs, nil)))
			job.SetFinalCharger(f.driver.ChargeStoppedProject)
			if n, err := job.ExecuteAll(ctx); err != nil || n != 0 {
				t.Fatalf("deleted = %d, %v; want 0", n, err)
			}
			if alert := strings.Contains(logs.String(), "alert=project_final_charge_unbilled"); alert != c.wantAlert {
				t.Fatalf("alert logged = %v, want %v; log:\n%s", alert, c.wantAlert, logs.String())
			}
			p, err := project.NewRepo(f.db).FindByID(ctx, id)
			if err != nil || p == nil {
				t.Fatal(err)
			}
			err = f.driver.ChargeStoppedProject(ctx, p)
			if c.wantAlert != errors.Is(err, pricing.ErrChargeReconciliation) || (!c.wantAlert && err != nil) {
				t.Fatalf("final charge: %v", err)
			}
			f.wantBilled("October, sent", bp, stopped, c.want)
		})
	}
}

// H3. A DISABLED project is not rated (docs/billing.md). The hours it was down were billed in one go
// by the first pass after it came back, because no pass had moved its watermark meanwhile; and the
// hour it was disabled in was billed only as part of that.
func TestDisabledProjectIsNotBilledForTheTimeItWasDown(t *testing.T) {
	f := newUnratedFixture(t, nil)
	bp := f.profile(billing.StatusActive)
	id := f.project(bp, project.StatusEnabled, oct(10, 8, 0))
	f.hourly(oct(10, 9, 0), oct(10, 10, 0))
	f.wantBilled("two hours up", bp, oct(10, 0, 0), "2")

	// Disabled at 10:20: the hour it stopped in is billed, the hours after it are not.
	f.set("project", id, pgdoc.M{"status": project.StatusDisabled, "billingStoppedAt": oct(10, 10, 20)})
	f.hourly(oct(10, 11, 0), oct(10, 12, 0), oct(10, 13, 0))
	f.wantBilled("down since 10:20", bp, oct(10, 0, 0), "3")

	// Enabled at 13:30: billed again from the hour it came back in.
	f.set("project", id, pgdoc.M{"status": project.StatusEnabled})
	f.hourly(oct(10, 14, 0))
	f.wantBilled("back at 13:30", bp, oct(10, 0, 0), "4") // was 6: hours 10 to 13 billed back
	f.hourly(oct(10, 15, 0))
	f.wantBilled("an hour later", bp, oct(10, 0, 0), "5")
}

// H3 across a month: a profile suspended on the 31st and resumed on the 1st. The new month's bill
// used to open at the first pass after the resume with every watermark at the start of the month.
func TestSuspendedProfileIsNotBilledAcrossTheMonthBoundary(t *testing.T) {
	f := newUnratedFixture(t, nil)
	bp := f.profile(billing.StatusActive)
	id := f.project(bp, project.StatusEnabled, oct(31, 20, 0))
	nov := func(h, m int) time.Time { return time.Date(2026, 11, 1, h, m, 0, 0, time.UTC) }
	f.hourly(oct(31, 21, 0), oct(31, 22, 0))
	f.wantBilled("two hours up", bp, oct(31, 0, 0), "2")

	// Suspended at 22:20: the suspension disables the project, then the profile.
	f.set("project", id, pgdoc.M{"status": project.StatusDisabled, "billingStoppedAt": oct(31, 22, 20)})
	f.set("billingProfile", bp, pgdoc.M{"status": billing.StatusSuspended})
	f.hourly(oct(31, 23, 0), nov(0, 0), nov(1, 0), nov(2, 0))
	f.wantBilled("October, suspended at 22:20", bp, oct(31, 0, 0), "3")
	f.wantBilled("November, suspended", bp, nov(0, 0), "0")

	// Resumed at 02:30.
	f.set("billingProfile", bp, pgdoc.M{"status": billing.StatusActive})
	f.set("project", id, pgdoc.M{"status": project.StatusEnabled})
	f.hourly(nov(3, 0))
	f.wantBilled("November, resumed at 02:30", bp, nov(0, 0), "1") // was 3: billed from the 1st at 00:00
	f.wantBilled("October, unchanged", bp, oct(31, 0, 0), "3")
}

// H3. A server in ERROR or UNKNOWN is not billed for compute, and was billed for all of that time once
// it recovered. BUILD stays billed back: that is the server's own creation.
func TestServerInErrorIsNotBilledBack(t *testing.T) {
	ctx := context.Background()
	f := newUnratedFixture(t, nil)
	bp := f.profile(billing.StatusActive)
	id := f.project(bp, project.StatusEnabled, oct(10, 8, 0))
	created := oct(10, 8, 0)
	server := func(status string) map[string]any {
		return map[string]any{"flavorName": "s1", "server": map[string]any{"name": "vm", "status": status,
			"flavor": map[string]any{"ram": int64(1024), "vcpus": int64(1), "disk": int64(10)}}}
	}
	srv, err := f.cloud.Insert(ctx, &cloud.CloudResource{ExternalID: "vm-1", ServiceID: "svc-x", ProjectID: id, Type: cloud.TypeServer,
		Data: server("ACTIVE"), CreatedAt: &created, UpdatedAt: &created})
	if err != nil {
		t.Fatal(err)
	}
	vmHours := func() int64 {
		var bill pricing.Bill
		if found, err := f.db.C("bill").FindOne(ctx, pgdoc.M{"billingProfileId": bp}, &bill); err != nil || !found {
			t.Fatalf("bill: %v %v", found, err)
		}
		for _, it := range bill.Items {
			if it.ResourceID == srv.ID && it.ResourceType == "instance" {
				return *it.TimeUnits.Hour
			}
		}
		t.Fatal("no instance item")
		return 0
	}
	f.hourly(oct(10, 9, 0), oct(10, 10, 0))
	if h := vmHours(); h != 2 {
		t.Fatalf("up: %d hours, want 2", h)
	}
	for _, status := range []string{"ERROR", "UNKNOWN"} {
		f.set("cloudResource", srv.ID, pgdoc.M{"data": server(status)})
		at := f.now
		f.hourly(at.Add(time.Hour), at.Add(2*time.Hour))
		if h := vmHours(); h != 2 {
			t.Fatalf("in %s: %d hours, want 2", status, h)
		}
	}
	f.set("cloudResource", srv.ID, pgdoc.M{"data": server("ACTIVE")})
	f.hourly(oct(10, 15, 0))
	if h := vmHours(); h != 3 { // was 7: the four hours in ERROR and UNKNOWN billed back
		t.Fatalf("recovered: %d hours, want 3", h)
	}
	// BUILD is billed back, as before.
	f.set("cloudResource", srv.ID, pgdoc.M{"data": server("BUILD")})
	f.hourly(oct(10, 16, 0), oct(10, 17, 0))
	f.set("cloudResource", srv.ID, pgdoc.M{"data": server("ACTIVE")})
	f.hourly(oct(10, 18, 0))
	if h := vmHours(); h != 6 {
		t.Fatalf("after BUILD: %d hours, want 6", h)
	}
}

// H2. A project moved from one ACTIVE profile to another at 10:20. The profile it left was never
// charged the hour in progress, and the one it joined opened its items at the resource's creation
// and billed the hours the first profile had already paid.
func TestProjectMoveBetweenActiveProfiles(t *testing.T) {
	ctx := context.Background()
	f := newUnratedFixture(t, nil)
	a, b := f.profile(billing.StatusActive), f.profile(billing.StatusActive)
	id := f.project(a, project.StatusEnabled, oct(10, 8, 0))
	f.hourly(oct(10, 9, 0), oct(10, 10, 0))
	f.wantBilled("the first profile, two hours", a, oct(10, 0, 0), "2")

	f.now = oct(10, 10, 20)
	move := func(to string) {
		t.Helper()
		if err := f.driver.MoveProject(ctx, id, func(ctx context.Context) error {
			_, err := f.db.C("project").SetByID(ctx, id, pgdoc.M{"billingProfileId": to}, nil)
			return err
		}); err != nil {
			t.Fatalf("move: %v", err)
		}
	}
	move(b)
	f.wantBilled("the profile it left, charged up to the move", a, oct(10, 0, 0), "3")
	f.wantBilled("the profile it joined, at the move", b, oct(10, 0, 0), "0")

	f.hourly(oct(10, 11, 0))
	f.wantBilled("the profile it joined, the hour of the move", b, oct(10, 0, 0), "0") // was 3: hours 8, 9 and 10 again
	f.hourly(oct(10, 12, 0))
	f.wantBilled("the profile it joined, its first whole hour", b, oct(10, 0, 0), "1")
	f.wantBilled("the profile it left, nothing more", a, oct(10, 0, 0), "3")

	// And back within the same hour: neither profile is charged that hour twice.
	f.now = oct(10, 12, 10)
	move(a)
	f.hourly(oct(10, 13, 0), oct(10, 14, 0))
	f.wantBilled("the second profile, after the move back", b, oct(10, 0, 0), "2") // hours 11 and 12
	f.wantBilled("the first profile, after the move back", a, oct(10, 0, 0), "4")  // hours 8, 9, 10 and 13

	// A write that fails takes the charge of the move with it.
	f.now = oct(10, 14, 30)
	if err := f.driver.MoveProject(ctx, id, func(context.Context) error { return context.Canceled }); err == nil {
		t.Fatal("a failed write must fail the move")
	}
	f.wantBilled("the first profile, after a failed move", a, oct(10, 0, 0), "4")
}

// M6. The hours charged in a month stop at billingConfiguration.settings.timeUnitLimits, the setting
// the price display multiplies by. The charge ignored it: a site that set a 744-hour month showed
// 744 × the hourly price and billed 720.
func TestChargeHonoursTheConfiguredTimeUnitLimit(t *testing.T) {
	for _, c := range []struct {
		name   string
		config pgdoc.M
		want   string
	}{
		{"unset: the 30-day month", nil, "720"},
		{"744 hours", pgdoc.M{"settings": pgdoc.M{"timeUnitLimits": pgdoc.M{"hour": 744}}}, "744"},
		{"730 hours", pgdoc.M{"settings": pgdoc.M{"timeUnitLimits": pgdoc.M{"hour": 730}}}, "730"},
		{"a limit of nothing is no limit set", pgdoc.M{"settings": pgdoc.M{"timeUnitLimits": pgdoc.M{"hour": 0}}}, "720"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newUnratedFixture(t, c.config)
			bp := f.profile(billing.StatusActive)
			f.project(bp, project.StatusEnabled, oct(1, 0, 0))
			// The whole of October, 31 days: the first hour, the last pass inside it, and the closing one.
			f.hourly(oct(1, 1, 0), oct(31, 23, 0), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
			f.wantBilled("October", bp, oct(1, 0, 0), c.want)
		})
	}
}
