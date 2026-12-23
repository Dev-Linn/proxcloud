//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/cloud/metrics"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/billingjob"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// addonFixture is one live 8 GB server ("101" of project "p" on provider "s") behind the provider's wire fake, and
// the charge job with hour rules for the server, its snapshots (0.000034 per GB) and its protection (0.00005 per GB).
type addonFixture struct {
	t         *testing.T
	ctx       context.Context
	db        *pgdoc.DB
	repo      *cloud.Repo
	wire      *vmInventoryWire
	server    *cloud.CloudResource
	profileID string
	driver    *billingjob.Service
}

func newAddonFixture(t *testing.T) *addonFixture {
	// The cases charge the hour that runs now for add-ons that begin within seconds: not over its end.
	if left := time.Until(time.Now().Truncate(time.Hour).Add(time.Hour)); left < 15*time.Second {
		time.Sleep(left)
	}
	t.Helper()
	db := freshPG(t)
	f := &addonFixture{t: t, ctx: context.Background(), db: db, repo: cloud.NewRepo(db), wire: &vmInventoryWire{full: true}}
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	f.profileID = mustInsertID(t, db, "billingProfile", pgdoc.M{
		"status": billing.StatusActive, "currency": "USD", "pricePlanConfig": pgdoc.M{"includePublicPricePlans": true},
	})
	orgID := mustInsertID(t, db, "organization", pgdoc.M{"name": "acme", "billingProfileId": f.profileID})
	mustInsert(t, db, "project", pgdoc.M{
		"_id": "p", "name": "p", "status": project.StatusEnabled, "organizationId": orgID,
		"memberships": []any{}, "services": []any{pgdoc.M{"serviceId": "s"}},
	})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "s", "type": externalservice.TypeCloud, "name": "pve", "config": pgdoc.M{"provider": "proxmox"}})
	mustInsert(t, db, "pricePlan", pricing.PricePlan{ID: "pp", Enabled: true, AccessMode: pricing.AccessPublic})
	for typ, price := range map[string][2]string{
		"instance": {"existence", "1"}, "server_snapshot": {"size_gb", "0.000034"}, "server_protection": {"size_gb", "0.00005"},
	} {
		mustInsert(t, db, "pricePlanRule", pricing.PricePlanRule{
			ID: "hour-" + typ, PricePlanID: "pp", TimeUnit: pricing.TimeUnitHour, ResourceType: typ,
			Prices: []pricing.PricePlanRulePrice{{AttributeName: price[0], Tiers: []pricing.PriceTier{{Value: dptr(price[1])}}}},
		})
	}
	f.server = vmCached(t, db, cloud.TypeServer)
	f.driver = billingjob.New(billingjob.Deps{
		Billing: billing.NewRepo(db), ExternalServices: externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k")),
		Projects: project.NewRepo(db), Orgs: org.NewRepo(db), Pricing: pricing.NewRepo(db),
		Engine: pricing.NewEngine(pricing.SystemClock()), Cloud: f.repo,
		Registry: map[string]billingresource.Provider{
			cloud.TypeServer: billingresource.NewServerProvider(metrics.NewRepo(db)), cloud.TypeVolume: billingresource.NewVolumeProvider(),
		},
	})
	return f
}

func (f *addonFixture) sync() error {
	f.t.Helper()
	_, err := providers.Reconcile(f.ctx, vmProvider(vmTestService(f.t, f.wire), cloud.TypeServer), f.repo, "s", time.Now().UTC())
	return err
}

func (f *addonFixture) mustSync() {
	f.t.Helper()
	if err := f.sync(); err != nil {
		f.t.Fatalf("sync: %v", err)
	}
}

func (f *addonFixture) charge(at time.Time) {
	f.t.Helper()
	if err := f.driver.Charge(f.ctx, pricing.TimeUnitHour, at); err != nil {
		f.t.Fatalf("charge at %s: %v", at.Format(time.RFC3339), err)
	}
}

// wantLine checks what the profile pays for one line, at most once per bill (a run across a month's end has two), and
// that no bill holds the server itself twice.
func (f *addonFixture) wantLine(when, typ, resourceID string, hours int64, net string) {
	f.t.Helper()
	var gotHours int64
	gotNet, found := decimal.Zero, false
	for _, b := range billsOf(f.t, f.db, f.profileID) {
		lines, compute := 0, 0
		for _, it := range b.Items {
			if it.ResourceType == typ && it.ResourceID == resourceID {
				lines++
				gotHours, gotNet, found = gotHours+*it.TimeUnits.Hour, gotNet.Add(it.NetAmount), true
			}
			if it.ResourceType == "instance" {
				compute++
			}
		}
		if lines > 1 || compute > 1 {
			f.t.Fatalf("%s: one bill has %d lines of %s and %d of the server", when, lines, resourceID, compute)
		}
	}
	if !found {
		f.t.Fatalf("%s: no %s line %s on the bill", when, typ, resourceID)
	}
	if gotHours != hours || !gotNet.Equal(decimal.RequireFromString(net)) {
		f.t.Fatalf("%s: %s: %d h net %s, want %d h net %s", when, resourceID, gotHours, gotNet, hours, net)
	}
}

// addon is a snapshot or a protection of the fixture's server: how the provider shows it, and its line on the bill.
type addon struct {
	name, typ, net string
	set            func(w *vmInventoryWire, started time.Time)
	unset          func(w *vmInventoryWire)
	unread         string // the wire mode in which the provider cannot say whether it is there
	lineID         func(serverID string, started time.Time) string
}

var addons = []addon{{
	name: "snapshot", typ: "server_snapshot", net: "0.000272", unread: "snapshot-403",
	set: func(w *vmInventoryWire, at time.Time) {
		w.snaps = []any{map[string]any{"name": "before-upgrade", "snaptime": at.Unix()}}
	},
	unset: func(w *vmInventoryWire) { w.snaps = nil },
	lineID: func(id string, at time.Time) string {
		return fmt.Sprintf("server_snapshot-%s-before-upgrade-%d", id, at.Unix())
	},
}, {
	name: "protection", typ: "server_protection", net: "0.0004", unread: "protection-null",
	set:    func(w *vmInventoryWire, at time.Time) { w.protectedSince = at.Unix() },
	unset:  func(w *vmInventoryWire) { w.protectedSince = 0 },
	lineID: func(id string, at time.Time) string { return fmt.Sprintf("server_protection-%s-%d", id, at.Unix()) },
}}

// A snapshot (or a protection) that came and went between two hourly charges was on no row at the charge, so it was
// never billed. It owes the hour it started in, once: a retry, the next hour and the server's own delete add nothing.
func TestServerAddonGoneBeforeTheChargeOwesItsStartedHour(t *testing.T) {
	for _, a := range addons {
		t.Run(a.name, func(t *testing.T) {
			f := newAddonFixture(t)
			started := time.Now().UTC().Add(-56 * time.Second).Truncate(time.Second)
			hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
			line := a.lineID(f.server.ID, started)

			a.set(f.wire, started)
			f.mustSync()
			a.unset(f.wire)
			f.mustSync()
			f.charge(hour)
			f.wantLine("first charge", a.typ, line, 1, a.net)
			f.charge(hour)
			f.wantLine("retry", a.typ, line, 1, a.net)
			f.charge(hour.Add(time.Hour))
			f.wantLine("next hour", a.typ, line, 1, a.net)

			row, err := f.repo.FindByID(f.ctx, f.server.ID)
			if err != nil || row == nil {
				t.Fatalf("server row: %v", err)
			}
			if err := f.repo.DeleteAndArchive(f.ctx, row, hour.Add(90*time.Minute)); err != nil {
				t.Fatal(err)
			}
			f.charge(hour.Add(2 * time.Hour))
			f.wantLine("after the server's delete", a.typ, line, 1, a.net)
		})
	}
}

// A read that cannot say whether the snapshot or protection is there closes nothing and loses nothing: the row keeps
// it, and the first read that can tell ends it.
func TestServerAddonOutlivesAnUntrustedInventory(t *testing.T) {
	for _, a := range addons {
		t.Run(a.name, func(t *testing.T) {
			f := newAddonFixture(t)
			started := time.Now().UTC().Add(-56 * time.Second).Truncate(time.Second)
			hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
			ended := func() int {
				t.Helper()
				h, err := f.repo.FindArchivedSince(f.ctx, "p", "s", started)
				if err != nil {
					t.Fatal(err)
				}
				for i := range h {
					if h[i].Type == cloud.TypeServer { // a build before this one, still charging, would bill it as a server
						t.Fatalf("an ended %s is on record as a server", a.name)
					}
				}
				return len(h)
			}
			untrusted := func(when string, want int) {
				t.Helper()
				f.wire.mode = a.unread
				var unknown *cloud.InventoryUntrustedError
				if err := f.sync(); !errors.As(err, &unknown) {
					t.Fatalf("%s: sync error %v, want an untrusted inventory", when, err)
				}
				f.wire.mode = ""
				if got := ended(); got != want {
					t.Fatalf("%s: %d ended lifetimes on record, want %d", when, got, want)
				}
			}
			a.set(f.wire, started)
			f.mustSync()
			a.unset(f.wire)
			untrusted("before the end was seen", 0)
			f.mustSync()
			untrusted("after the end was seen", 1)
			f.charge(hour)
			f.wantLine("charge", a.typ, a.lineID(f.server.ID, started), 1, a.net)
		})
	}
}

// The start is the provider's clock and the end is ours: a provider a few seconds ahead must not make a short life
// end before it began, which would bill nothing.
func TestServerAddonOfAProviderWhoseClockIsAhead(t *testing.T) {
	a := addons[0]
	f := newAddonFixture(t)
	started := time.Now().UTC().Add(20 * time.Second).Truncate(time.Second)
	a.set(f.wire, started)
	f.mustSync()
	a.unset(f.wire)
	f.mustSync()
	f.charge(started.Truncate(time.Hour).Add(time.Hour))
	f.wantLine("charge", a.typ, a.lineID(f.server.ID, started), 1, a.net)
}

// A snapshot taken while a sync is under way is on the row (the portal's refresh wrote it) and not in what the sync
// read before. That is no end: the row keeps it, and nothing is put on record.
func TestServerAddonBegunDuringASyncIsNotEnded(t *testing.T) {
	for _, tc := range []struct {
		kind string
		skew time.Duration // the provider's clock less ours
	}{{"full", 0}, {"full", -5 * time.Second}, {"full", -10 * time.Minute}, {"full", 20 * time.Second}, {"sampled", 0}, {"sampled", -5 * time.Second}} {
		kind := tc.kind
		t.Run(fmt.Sprintf("%s/%s", kind, tc.skew), func(t *testing.T) {
			f := newAddonFixture(t)
			f.mustSync()
			s := vmTestService(t, f.wire)
			now := time.Now().UTC()
			var started time.Time
			portal := func() {
				row, err := f.repo.FindByID(f.ctx, f.server.ID)
				if err != nil || row == nil {
					t.Errorf("row: %v", err)
					return
				}
				started = time.Now().UTC().Add(tc.skew).Truncate(time.Second)
				row.Data["server"].(map[string]any)["snapshots"] = map[string]any{"diskGb": 8,
					"items": []any{map[string]any{"name": "before-upgrade", "createdAt": started.Format(time.RFC3339)}}}
				if _, err := f.repo.Insert(f.ctx, row); err != nil {
					t.Error(err)
				}
			}
			var p providers.Provider = s.ServerSyncProvider("r", "p", nil)
			if kind == "sampled" {
				page, err := s.C.ClusterResources(f.ctx, "vm")
				if err != nil {
					t.Fatal(err)
				}
				old, err := f.repo.FindByID(f.ctx, f.server.ID)
				if err != nil {
					t.Fatal(err)
				}
				p = s.SampledServerProvider("r", "p", page, map[string]*cloud.CloudResource{"101": old})
				portal()
			} else {
				f.wire.snapsRead = portal
			}
			if _, err := providers.Reconcile(f.ctx, p, f.repo, "s", now); err != nil {
				t.Fatal(err)
			}
			row, err := f.repo.FindByID(f.ctx, f.server.ID)
			if err != nil || row == nil {
				t.Fatalf("row: %v", err)
			}
			if row.Data["server"].(map[string]any)["snapshots"] == nil {
				t.Error("the sync dropped the snapshot it had not seen yet")
			}
			if h, err := f.repo.FindArchivedSince(f.ctx, "p", "s", now.Add(-time.Hour)); err != nil || len(h) != 0 {
				t.Fatalf("%d ended lifetimes on record (%v), want none", len(h), err)
			}
		})
	}
}

// What was rated while the snapshot was there stays as it was rated; its end adds the hour it ended in. A new snapshot
// under the same name is another line, even when no read saw the time between the two.
func TestServerAddonEndedAfterAChargeOwesItsLastHour(t *testing.T) {
	a := addons[0]
	f := newAddonFixture(t)
	last := time.Now().UTC().Truncate(time.Hour)
	first, second := last.Add(-30*time.Minute), time.Now().UTC().Truncate(time.Second)
	a.set(f.wire, first)
	f.mustSync()
	f.charge(last)
	f.wantLine("while it is there", a.typ, a.lineID(f.server.ID, first), 1, a.net)
	a.set(f.wire, second)
	f.mustSync()
	f.charge(last.Add(time.Hour))
	f.wantLine("the first, ended", a.typ, a.lineID(f.server.ID, first), 2, "0.000544")
	f.wantLine("the second, there", a.typ, a.lineID(f.server.ID, second), 1, a.net)
}

// onRow is how a server's row holds what the wire shows of the add-on.
func (a addon) onRow(w *vmInventoryWire) (field string, value map[string]any) {
	if a.typ == "server_protection" {
		if w.protectedSince == 0 {
			return "protection", nil
		}
		if w.protectedNoJob { // HA is left, which reads as protection on shared storage
			return "protection", map[string]any{"state": "active", "mode": "shared", "diskGb": 8}
		}
		pr := map[string]any{"state": "active", "diskGb": 8, "lastSync": int64(1)}
		if w.protectedNeverSynced {
			pr["lastSync"] = int64(0)
		}
		if w.protectedNoHA {
			pr["state"] = "syncing"
		}
		if !w.protectedUnstamped {
			pr["since"] = time.Unix(w.protectedSince, 0).UTC().Format(time.RFC3339)
		}
		return "protection", pr
	}
	if len(w.snaps) == 0 {
		return "snapshots", nil
	}
	items := []any{}
	for _, s := range w.snaps {
		m := s.(map[string]any)
		items = append(items, map[string]any{"name": m["name"], "createdAt": time.Unix(m["snaptime"].(int64), 0).UTC().Format(time.RFC3339)})
	}
	return "snapshots", map[string]any{"diskGb": 8, "items": items}
}

func (f *addonFixture) row() *cloud.CloudResource {
	f.t.Helper()
	row, err := f.repo.FindByID(f.ctx, f.server.ID)
	if err != nil || row == nil {
		f.t.Fatalf("server row: %v", err)
	}
	return row
}

// lateWrite is a portal request that writes the server's row back (pveRefreshServerRow, RENAME): it loads the row, reads
// the provider unless reads is false (a rename, or a refresh whose read fails), and writes. loaded and read run in between.
func (f *addonFixture) lateWrite(a addon, reads bool, loaded, read func()) {
	f.t.Helper()
	row, before := f.row(), f.row().Data
	loaded()
	if reads {
		field, value := a.onRow(f.wire)
		server := row.Data["server"].(map[string]any)
		delete(server, field)
		if value != nil {
			server[field] = value
		}
	}
	read()
	if _, err := f.repo.Upsert(f.ctx, row, func(cur, fresh map[string]any) { cloud.MergeServerAddons(before, cur, fresh) }); err != nil {
		f.t.Fatal(err)
	}
}

func nothing() {}

// where says on how many places an add-on is: live on its server's row, ended in the archive.
func (f *addonFixture) where(a addon, started time.Time) (live, ended int) {
	f.t.Helper()
	for _, x := range cloud.ServerAddons(f.row().Data) {
		if x.Started.Equal(started) {
			live++
		}
	}
	h, err := f.repo.FindArchivedSince(f.ctx, "p", "s", started.Add(-time.Hour))
	if err != nil {
		f.t.Fatal(err)
	}
	for i := range h {
		if h[i].CreatedAt.Equal(started) {
			ended++
		}
	}
	return live, ended
}

// The reviewer's replay: a late write of the row must not end a snapshot that is still there. Charged before the next
// sync put it back, it was billed 3 hours for 2.
func TestServerAddonLateWriteBillsNoHourTwice(t *testing.T) {
	a := addons[0]
	f := newAddonFixture(t)
	hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	started := time.Now().UTC().Truncate(time.Second)
	f.mustSync()
	f.lateWrite(a, false, nothing, func() {
		a.set(f.wire, started)
		f.lateWrite(a, true, nothing, nothing)
	})
	f.charge(hour)
	f.mustSync()
	f.charge(hour.Add(time.Hour))
	f.wantLine("two hours", a.typ, a.lineID(f.server.ID, started), 2, "0.000544")
}

// Once an add-on is on its server's row it is on the row or in the archive, never on both and never on neither, whatever
// writes the row late: each kind of writer, with each thing the portal can do to the add-on, before and after the writer's
// read of the provider. One that is there is live, one that is gone has ended by the next sync at the latest, and the
// charge bills its hour once.
func TestServerAddonIsLiveOrEndedWhateverTheOrder(t *testing.T) {
	writers := map[string]func(f *addonFixture, a addon, loaded, read func()){
		"refresh":      func(f *addonFixture, a addon, loaded, read func()) { f.lateWrite(a, true, loaded, read) },
		"rename":       func(f *addonFixture, a addon, loaded, read func()) { f.lateWrite(a, false, loaded, read) },
		"full sync":    func(f *addonFixture, a addon, loaded, read func()) { f.syncBetween(a, false, loaded, read) },
		"sampled sync": func(f *addonFixture, a addon, loaded, read func()) { f.syncBetween(a, true, loaded, read) },
	}
	begin, end := "begins", "ends"
	for _, a := range addons {
		for writer, write := range writers {
			for _, there := range []bool{false, true} {
				for _, events := range [][2][]string{
					{nil, nil}, {{begin}, nil}, {nil, {begin}}, {{end}, nil}, {nil, {end}},
					{{begin, end}, nil}, {{begin}, {end}}, {nil, {begin, end}},
					{{end, begin}, nil}, {{end}, {begin}}, {nil, {end, begin}},
				} {
					if first := append(append([]string{}, events[0]...), events[1]...); len(first) > 0 && (first[0] == end) != there {
						continue
					}
					t.Run(fmt.Sprintf("%s/%s/there=%v/%v", a.name, writer, there, events), func(t *testing.T) {
						f := newAddonFixture(t)
						hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
						next := time.Now().UTC().Truncate(time.Second)
						var current time.Time
						var all []time.Time
						portal := func(what []string) func() {
							return func() {
								for _, e := range what {
									if e == begin {
										next = next.Add(time.Second)
										current, all = next, append(all, next)
										a.set(f.wire, current)
									} else {
										current = time.Time{}
										a.unset(f.wire)
									}
									f.lateWrite(a, true, nothing, nothing)
								}
							}
						}
						f.mustSync()
						if there {
							portal([]string{begin})()
						}
						check := func(when string, settled bool) {
							t.Helper()
							for i, started := range all {
								live, ended := f.where(a, started)
								if live+ended != 1 || (started.Equal(current) && live != 1) || (settled && !started.Equal(current) && ended != 1) {
									t.Errorf("%s: add-on %d (there: %v) is %d times live, %d times ended", when, i, started.Equal(current), live, ended)
								}
							}
						}
						write(f, a, portal(events[0]), portal(events[1]))
						check("after the write", false)
						f.mustSync()
						check("after the next sync", true)
						f.charge(hour)
						for _, started := range all {
							f.wantLine("charge", a.typ, a.lineID(f.server.ID, started), 1, a.net)
						}
					})
				}
			}
		}
	}
}

// syncBetween is a sync with loaded run before it lists the VMs and read after it read the add-ons.
func (f *addonFixture) syncBetween(a addon, sampled bool, loaded, read func()) {
	f.t.Helper()
	once := func(hook *func(), fn func()) func() { return func() { *hook = nil; fn() } }
	s := vmTestService(f.t, f.wire)
	now := time.Now().UTC()
	var p providers.Provider = s.ServerSyncProvider("r", "p", nil)
	if sampled { // reads no add-on: everything happens between its load of the rows and its write
		page, err := s.C.ClusterResources(f.ctx, "vm")
		if err != nil {
			f.t.Fatal(err)
		}
		p = s.SampledServerProvider("r", "p", page, map[string]*cloud.CloudResource{"101": f.row()})
		loaded()
		read()
	} else {
		f.wire.listing = once(&f.wire.listing, loaded)
		f.wire.snapsRead = once(&f.wire.snapsRead, read)
	}
	_, err := providers.Reconcile(f.ctx, p, f.repo, "s", now)
	var unknown *cloud.InventoryUntrustedError
	if err != nil && !errors.As(err, &unknown) { // a protection's tags changed under the read: refused, nothing written
		f.t.Fatal(err)
	}
}

// The portal's delete of a server archives the row it loaded before the provider's delete. What the row held of
// add-ons by then is what counts, and a refresh that comes after it brings nothing back.
func TestServerAddonOfAServerDeletedFromAnOldRead(t *testing.T) {
	for _, a := range addons {
		for _, ends := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/ends=%v", a.name, ends), func(t *testing.T) {
				f := newAddonFixture(t)
				hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
				started := time.Now().UTC().Truncate(time.Second)
				f.mustSync()
				if ends {
					a.set(f.wire, started)
					f.lateWrite(a, true, nothing, nothing)
				}
				old := f.row()
				if ends {
					a.unset(f.wire)
				} else {
					a.set(f.wire, started)
				}
				f.lateWrite(a, true, nothing, nothing)
				late := f.row()
				f.charge(hour)
				f.charge(hour.Add(time.Hour))
				if err := f.repo.DeleteAndArchive(f.ctx, old, hour.Add(90*time.Minute)); err != nil {
					t.Fatal(err)
				}
				if _, err := f.repo.Upsert(f.ctx, late, func(cur, fresh map[string]any) { cloud.MergeServerAddons(late.Data, cur, fresh) }); !errors.Is(err, cloud.ErrRowGone) {
					t.Errorf("a refresh after the delete: %v, want ErrRowGone", err)
				}
				f.charge(hour.Add(2 * time.Hour))
				hours, net := int64(3), map[string]string{"snapshot": "0.000816", "protection": "0.0012"}[a.name]
				if ends {
					hours, net = 1, a.net
				}
				f.wantLine("charge", a.typ, a.lineID(f.server.ID, started), hours, net)
			})
		}
	}
}

// One snapshot dated ahead of our clock must not hide another one that the same read found.
func TestServerAddonAheadOfTheClockHidesNoOther(t *testing.T) {
	f := newAddonFixture(t)
	hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	ahead, other := time.Now().UTC().Add(20*time.Second).Truncate(time.Second), time.Now().UTC().Truncate(time.Second)
	a := map[string]any{"name": "ahead", "snaptime": ahead.Unix()}
	f.wire.snaps = []any{a}
	f.mustSync()
	f.wire.snaps = []any{a, map[string]any{"name": "other", "snaptime": other.Unix()}}
	f.mustSync()
	f.wire.snaps = []any{a}
	f.mustSync()
	f.charge(hour)
	f.wantLine("the other", "server_snapshot", fmt.Sprintf("server_snapshot-%s-other-%d", f.server.ID, other.Unix()), 1, "0.000272")
}

// A refresh whose answers are 200 and hold nothing usable (no config, a snapshot without its time) changes nothing the
// bill is made of: same line, same size, and no lifetime that never was.
func TestServerAddonSurvivesAMalformedRefresh(t *testing.T) {
	for _, tc := range []struct {
		addon addon
		mode  string
	}{{addons[0], "config-null"}, {addons[0], "snapshot-no-time"}, {addons[1], "config-null"}, {addons[1], "job-no-guest"}, {addons[1], "status-403"}, {addons[1], "status-empty"}} {
		t.Run(tc.addon.name+"/"+tc.mode, func(t *testing.T) {
			f := newAddonFixture(t)
			hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
			started := time.Now().UTC().Truncate(time.Second)
			tc.addon.set(f.wire, started)
			f.mustSync()
			s := vmTestService(t, f.wire)
			page, err := s.C.ClusterResources(f.ctx, "vm")
			if err != nil {
				t.Fatal(err)
			}
			f.wire.mode = tc.mode
			f.wire.protectedNoHA = strings.HasPrefix(tc.mode, "status-") // nothing else says that it had synced
			row := f.row()
			if tc.addon.typ == "server_protection" {
				s.StampProtection(f.ctx, page[0], row.Data)
			} else {
				s.StampSnapshots(f.ctx, page[0], row.Data)
			}
			before := f.row().Data
			if _, err := f.repo.Upsert(f.ctx, row, func(cur, fresh map[string]any) { cloud.MergeServerAddons(before, cur, fresh) }); err != nil {
				t.Fatal(err)
			}
			if live, ended := f.where(tc.addon, started); live != 1 || ended != 0 {
				t.Errorf("after the refresh: %d times live, %d times ended", live, ended)
			}
			f.wire.mode = ""
			tc.addon.unset(f.wire)
			f.mustSync()
			f.charge(hour)
			f.wantLine("charge", tc.addon.typ, tc.addon.lineID(f.server.ID, started), 1, tc.addon.net)
			if h, err := f.repo.FindArchivedSince(f.ctx, "p", "s", time.Time{}); err != nil || len(h) != 1 {
				t.Errorf("%d ended lifetimes on record (%v), want 1", len(h), err)
			}
		})
	}
}
