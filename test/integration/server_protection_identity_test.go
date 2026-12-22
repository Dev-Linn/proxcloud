//go:build integration

package integration

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// protectionHours is what the profile pays for protection, over all its lines.
func (f *addonFixture) protectionHours() (hours int64) {
	f.t.Helper()
	for _, b := range billsOf(f.t, f.db, f.profileID) {
		for _, it := range b.Items {
			if it.ResourceType == "server_protection" {
				hours += *it.TimeUnits.Hour
			}
		}
	}
	return hours
}

// putProtection puts a protection on the server's row as an earlier build left it.
func (f *addonFixture) putProtection(started time.Time) {
	f.t.Helper()
	row := f.row()
	row.Data["server"].(map[string]any)["protection"] = map[string]any{"state": "active", "diskGb": 8, "since": started.Format(time.RFC3339)}
	if _, err := f.db.C("cloudResource").SetByID(f.ctx, row.ID, pgdoc.M{"data": row.Data}, nil); err != nil {
		f.t.Fatal(err)
	}
}

func monthOf(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC) }

// protections checks that no protection is both on the row and in the archive, and returns how many are on the row.
func (f *addonFixture) protections(when string) (live int) {
	f.t.Helper()
	h, err := f.repo.FindArchivedSince(f.ctx, "p", "s", time.Time{})
	if err != nil {
		f.t.Fatal(err)
	}
	for _, a := range cloud.ServerAddons(f.row().Data) {
		if a.Kind != cloud.AddonProtection {
			continue
		}
		live++
		for i := range h {
			if h[i].CreatedAt.Equal(a.Started) {
				f.t.Errorf("%s: the protection from %s is live and ended", when, a.Started)
			}
		}
	}
	return live
}

// The protection column of the interleaving table: what a protection's tag and job can go through while the server is
// read, by each kind of writer, before and after its read. The start on the VM is a tag that a rollback, a restore or an
// operator changes and changes back. A protection that runs on is billed on, one that does not run is not.
func TestServerProtectionIsBilledWhateverItsTagSays(t *testing.T) {
	const day = 24 * time.Hour
	type wireState func(w *vmInventoryWire, now time.Time)
	since := func(ago time.Duration) wireState {
		return func(w *vmInventoryWire, now time.Time) {
			w.protectedSince = now.Add(-ago).Unix()
			w.protectedUnstamped, w.protectedNoJob, w.protectedNoHA, w.protectedNeverSynced = false, false, false, false
		}
	}
	off := func(w *vmInventoryWire, now time.Time) { since(0)(w, now); w.protectedSince = 0 }
	unstamped := func(w *vmInventoryWire, _ time.Time) { w.protectedUnstamped = true }
	noJob := func(w *vmInventoryWire, _ time.Time) { w.protectedNoJob = true }
	noHA := func(w *vmInventoryWire, _ time.Time) { w.protectedNoHA = true }
	noHANoStart := func(w *vmInventoryWire, _ time.Time) { w.protectedNoHA, w.protectedUnstamped = true, true }
	noJobNoHA := func(w *vmInventoryWire, _ time.Time) { w.protectedNoJob, w.protectedNoHA = true, true }
	// The job is there, its tags too, and it has not synced: made again by hand (HA comes with the first sync).
	unsynced := func(w *vmInventoryWire, now time.Time) {
		since(0)(w, now)
		w.protectedNoHA, w.protectedNeverSynced = true, true
	}
	unsyncedHA := func(w *vmInventoryWire, now time.Time) { since(0)(w, now); w.protectedNeverSynced = true }
	running, recent := since(0), since(59*time.Minute)
	for _, tc := range []struct {
		name          string
		before        wireState // on the row when the writer loads it
		during, after wireState // what the writer may read, and what is there in the end
		live          int       // on the row in the end
		days          bool      // the one on the row has been running for three days: it keeps its line, to the hour
		least, most   int64     // hours billed by five hourly charges
		again         bool      // with days: that one ended, and the one on the row runs from then on
	}{
		{name: "days old, unchanged", days: true, before: since(3 * day), during: since(3 * day), after: since(3 * day), live: 1},
		{name: "days old, an older start and back", days: true, before: since(3 * day), during: since(5 * day), after: since(3 * day), live: 1},
		{name: "days old, no start and back", days: true, before: since(3 * day), during: unstamped, after: since(3 * day), live: 1},
		{name: "days old, a new start and back", days: true, before: since(3 * day), during: running, after: since(3 * day), live: 1},
		{name: "days old, a new start for good", days: true, before: since(3 * day), during: unstamped, after: running, live: 1},
		{name: "days old, a recent start, job removed and made again", days: true, again: true, before: recent, during: noJob, after: recent, live: 1},
		{"unchanged", running, running, running, 1, false, 5, 5, false},
		{"rollback brings back an older start, then the real one", running, since(2 * day), running, 1, false, 5, 5, false},
		{"rollback takes the start, then the real one", running, unstamped, running, 1, false, 5, 5, false},
		{"a start stamped during the rollback, then the real one", running, since(-time.Second), running, 1, false, 5, 5, false},
		{"a start stamped during the rollback stays", running, unstamped, since(-time.Second), 1, false, 5, 5, false},
		{"changed for good", running, since(2 * day), since(2 * day), 1, false, 5, 5, false},
		// Seen without its job it has ended; the job made again is a new one, as after a disable and an enable: the hour
		// both ran in is on two lines.
		{"job removed and made again", running, noJob, running, 1, false, 5, 6, false},
		{"job removed, made again under another start", running, noJob, since(2 * day), 1, false, 5, 6, false},
		{"job removed for good", running, noJob, noJob, 0, false, 1, 1, false},
		{"disabled", running, off, off, 0, false, 1, 1, false},
		{"HA removed by hand, then disabled", running, noHA, off, 0, false, 1, 1, false},
		{"job and HA removed, job made again, not synced yet", running, noJobNoHA, unsynced, 0, false, 1, 1, false},
		{"job removed and made again, not synced yet", running, noJob, unsyncedHA, 0, false, 1, 1, false},
		{"job and HA removed, job made again and synced", running, noJobNoHA, running, 1, false, 5, 6, false},
		{"off, an old tag on a job that never synced", off, unsynced, unsynced, 0, false, 0, 0, false},
		// Made again with no read in between: the job has its old id, and only its last sync, back at none, tells.
		{"job and HA made again unseen, then synced", running, unsynced, running, 1, false, 6, 6, false},
		{"job and HA made again unseen, then disabled", running, unsynced, off, 0, false, 1, 1, false},
		{"job and HA made again unseen, not synced yet", running, unsynced, unsynced, 0, false, 1, 1, false},
		// With HA left it reads as a server that HA has just moved to its other node, which is protected: billed.
		{"job made again unseen, HA left", running, unsyncedHA, unsyncedHA, 1, false, 5, 5, false},
		{"HA and the start removed, both put back", running, noHANoStart, running, 1, false, 5, 5, false},
		{"HA removed by hand and put back", running, noHA, running, 1, false, 5, 5, false},
		// Before the upgrade: disabled then, so nothing is on record of it, or running since then.
		// Seen, it is one started hour. Seen again by a sync that read it before and writes after it went, one more.
		{"off, an old start comes back and goes", off, since(2 * day), off, 0, false, 0, 2, false},
		{"off, an old start comes back and stays", off, since(2 * day), since(2 * day), 1, false, 5, 5, false},
		{"enabled", off, off, running, 1, false, 5, 5, false},
	} {
		for _, writer := range []string{"refresh", "rename", "full sync", "sampled sync"} {
			for _, order := range []string{"before the read", "after the read", "around the read"} {
				t.Run(tc.name+"/"+writer+"/"+order, func(t *testing.T) {
					f := newAddonFixture(t)
					a := addons[1]
					now := time.Now().UTC().Truncate(time.Second)
					hour := now.Truncate(time.Hour).Add(time.Hour)
					f.mustSync()
					tc.before(f.wire, now)
					started, least, most := now.Add(-3*day), tc.least, tc.most
					if tc.days {
						f.putProtection(started)
						from := started
						if month := monthOf(hour.Add(-time.Nanosecond)); from.Before(month) {
							from = month // the bill of the month before is not this test's
						}
						least = int64((hour.Add(4*time.Hour).Sub(from) + time.Hour - 1) / time.Hour)
						if tc.again { // its hours to now, and five of the new one
							least = int64((now.Add(time.Second).Sub(from)+time.Hour-1)/time.Hour) + 5
						}
						most = least
					}
					f.mustSync()
					// Another request sees each state too and writes it: the writer under test is the late one.
					during := func() { tc.during(f.wire, now); f.lateWrite(a, true, nothing, nothing) }
					after := func() { tc.after(f.wire, now); f.lateWrite(a, true, nothing, nothing) }
					loaded, read := func() { during(); after() }, nothing
					switch order {
					case "after the read":
						loaded, read = nothing, func() { during(); after() }
					case "around the read":
						loaded, read = during, after
					}
					switch writer {
					case "refresh":
						f.lateWrite(a, true, loaded, read)
					case "rename":
						f.lateWrite(a, false, loaded, read)
					default:
						f.syncBetween(a, writer == "sampled sync", loaded, read)
					}
					f.protections("after the write")
					f.mustSync()
					if live := f.protections("after the next sync"); live != tc.live {
						t.Errorf("%d protections on the row, want %d", live, tc.live)
					}
					if tc.days {
						if live, ended := f.where(a, started); live+ended != 1 || (live == 1) == tc.again {
							t.Errorf("the one from three days ago is %d times live, %d times ended", live, ended)
						}
					}
					for i := range 5 {
						f.charge(hour.Add(time.Duration(i) * time.Hour))
					}
					if got := f.protectionHours(); got < least || got > most {
						t.Errorf("%d hours billed, want %d to %d", got, least, most)
					}
				})
			}
		}
	}
}

// A replication job away for days and made again by hand keeps its tag. The days between were not protected.
func TestServerProtectionGapIsNotBilled(t *testing.T) {
	f := newAddonFixture(t)
	a := addons[1]
	now := time.Now().UTC().Truncate(time.Second)
	started, ended := now.Add(-72*time.Hour), now.Add(-70*time.Hour)
	f.putProtection(started)
	f.lateWrite(a, true, nothing, nothing) // no job
	if ok, err := f.db.C("cloudResourceHistory").SetFieldsOne(f.ctx, pgdoc.M{"type": cloud.TypeServerAddon}, pgdoc.M{"deletedAt": ended}, nil); err != nil || !ok {
		t.Fatalf("age the end: %v %v", ok, err)
	}
	f.wire.protectedSince = started.Unix()
	f.mustSync()
	if live := f.protections("made again"); live != 1 {
		t.Errorf("%d protections on the row, want 1", live)
	}
	f.charge(now.Truncate(time.Hour).Add(time.Hour))
	if got := f.protectionHours(); got < 1 || got > 4 {
		t.Errorf("%d hours billed, want the 2 it ran, 70 hours ago, and the one it runs in now", got)
	}
}

// One start comes and goes many times over, by hand: every time it runs it is on the row and billed, and no hour is
// billed for a time before.
func TestServerProtectionComesBackAgainAndAgain(t *testing.T) {
	f := newAddonFixture(t)
	a := addons[1]
	now := time.Now().UTC().Truncate(time.Second)
	hour := now.Truncate(time.Hour).Add(time.Hour)
	for i := range 3 {
		a.set(f.wire, now)
		f.mustSync()
		if live := f.protections(fmt.Sprintf("time %d", i)); live != 1 {
			t.Fatalf("time %d: %d protections on the row, want 1", i, live)
		}
		a.unset(f.wire)
		f.mustSync()
	}
	a.set(f.wire, now)
	f.mustSync()
	f.charge(hour)
	f.charge(hour.Add(time.Hour))
	if got := f.protectionHours(); got != 5 {
		t.Errorf("%d hours billed, want 5: one for each of the three that ended, two for the one that runs", got)
	}
}

// The sync makes a new row for a server whose VM got another hardware UUID. Its protection is billed on the old row's
// line up to then, and from then on the new one's, not from the date on the tag again.
func TestServerProtectionOnANewRowOwesNoTimeBefore(t *testing.T) {
	for _, age := range []time.Duration{72 * time.Hour, 59 * time.Minute} {
		t.Run(age.String(), func(t *testing.T) { protectionOnANewRow(t, age) })
	}
}

func protectionOnANewRow(t *testing.T, age time.Duration) {
	f := newAddonFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	started := now.Add(-age)
	f.wire.protectedSince = started.Unix()
	f.putProtection(started)
	f.mustSync()
	f.wire.mode = "reuse" // the UUID changes
	f.mustSync()
	rows, err := f.repo.FindByServiceProjectAndType(f.ctx, "s", "p", cloud.TypeServer)
	if err != nil || len(rows) != 1 || rows[0].ID == f.server.ID {
		t.Fatalf("rows %v (%v), want one new one", rows, err)
	}
	f.charge(now.Truncate(time.Hour).Add(time.Hour))
	var hours int64
	for _, b := range billsOf(t, f.db, f.profileID) {
		for _, it := range b.Items {
			if strings.HasPrefix(it.ResourceID, "server_protection-"+rows[0].ID) {
				hours += *it.TimeUnits.Hour
			}
		}
	}
	if hours != 1 {
		t.Errorf("the new row's protection is billed %d hours, want 1", hours)
	}
}

// The rule for a snapshot, cell by cell. It is billed from its own date to its end. On a server's new row it has a line
// of its own, from when that row was made: the time before is on the old row's line, and only the hour of the change can
// be on both. The snapshot here is 72 hours old and already charged when things happen to it.
func TestServerSnapshotRule(t *testing.T) {
	for _, newRow := range []bool{false, true} {
		for _, tc := range []struct {
			event string
			after int64 // hours after the 73rd, which it is in
		}{{"still there", 1}, {"ended before the next charge", 0}, {"server deleted", 0}} {
			t.Run(fmt.Sprintf("%s/new row=%v", tc.event, newRow), func(t *testing.T) {
				f := newAddonFixture(t)
				a := addons[0]
				now := time.Now().UTC().Truncate(time.Second)
				last := now.Truncate(time.Hour)
				started := now.Add(-72 * time.Hour)
				if _, err := f.db.C("cloudResource").SetByID(f.ctx, f.server.ID, pgdoc.M{"createdAt": started.Add(-time.Hour)}, nil); err != nil {
					t.Fatal(err)
				}
				a.set(f.wire, started)
				f.mustSync()
				f.charge(last)
				current := f.server.ID
				if newRow {
					f.wire.mode = "reuse" // the VM gets another hardware UUID
					f.mustSync()
					rows, err := f.repo.FindByServiceProjectAndType(f.ctx, "s", "p", cloud.TypeServer)
					if err != nil || len(rows) != 1 || rows[0].ID == f.server.ID {
						t.Fatalf("rows %v (%v), want one new one", rows, err)
					}
					current = rows[0].ID
				}
				switch tc.event {
				case "ended before the next charge":
					a.unset(f.wire)
					f.mustSync()
				case "server deleted":
					row, err := f.repo.FindByID(f.ctx, current)
					if err != nil || row == nil {
						t.Fatalf("row: %v", err)
					}
					if err := f.repo.DeleteAndArchive(f.ctx, row, time.Now().UTC().Add(time.Second)); err != nil {
						t.Fatal(err)
					}
				}
				f.charge(last.Add(time.Hour))
				f.charge(last.Add(2 * time.Hour))

				hours := map[string]int64{}
				for _, b := range billsOf(t, f.db, f.profileID) {
					for _, it := range b.Items {
						if it.ResourceType == a.typ {
							hours[it.ResourceID] += *it.TimeUnits.Hour
						}
					}
				}
				before := int64(73)
				if month := monthOf(last.Add(-time.Nanosecond)); started.Before(month) {
					before = int64((now.Add(time.Second).Sub(month) + time.Hour - 1) / time.Hour) // the month before has no charge here
				}
				want := map[string]int64{a.lineID(f.server.ID, started): before + tc.after}
				if newRow {
					want = map[string]int64{a.lineID(f.server.ID, started): before, a.lineID(current, started): 1 + tc.after}
				}
				total := int64(0)
				for _, n := range hours {
					total += n
				}
				if !maps.Equal(hours, want) {
					t.Errorf("%d hours in total, by line %v; want %v", total, hours, want)
				}
			})
		}
	}
}

// A month rule is paid once per line, up front. A server, a volume and a protection that end and come back are new
// lines, so each pays it again, and as often as the others.
func TestServerProtectionPaysAMonthRuleAsAVolumeDoes(t *testing.T) {
	f := newAddonFixture(t)
	a := addons[1]
	for _, typ := range []string{"instance", "volume", "server_protection"} {
		mustInsert(t, f.db, "pricePlanRule", pricing.PricePlanRule{
			ID: "month-" + typ, PricePlanID: "pp", TimeUnit: pricing.TimeUnitMonth, ResourceType: typ,
			Prices: []pricing.PricePlanRulePrice{{AttributeName: "existence", Tiers: []pricing.PriceTier{{Value: dptr("10")}}}},
		})
	}
	now := time.Now().UTC().Truncate(time.Second)
	put := func(typ string, data map[string]any) *cloud.CloudResource {
		t.Helper()
		row, err := f.repo.Insert(f.ctx, &cloud.CloudResource{ServiceID: "s", ProjectID: "p", Type: typ, ExternalID: "again-" + typ, Data: data, CreatedAt: &now, UpdatedAt: &now})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	start := func() []*cloud.CloudResource {
		f.wire.protectedSince = now.Unix()
		f.lateWrite(a, true, nothing, nothing)
		return []*cloud.CloudResource{
			put(cloud.TypeServer, map[string]any{"server": map[string]any{"name": "again", "status": "ACTIVE"}}),
			put(cloud.TypeVolume, map[string]any{"volume": map[string]any{"name": "again", "size": 8, "status": "in-use"}}),
		}
	}
	month := func(day int) {
		t.Helper()
		if err := f.driver.Charge(f.ctx, pricing.TimeUnitMonth, now.AddDate(0, 0, day)); err != nil {
			t.Fatal(err)
		}
	}
	rows := start()
	month(1)
	for _, row := range rows {
		if err := f.repo.DeleteAndArchive(f.ctx, row, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	f.wire.protectedSince = 0
	f.lateWrite(a, true, nothing, nothing)
	start()
	month(1)
	month(1)
	// Lines and amounts, not the month counter: a pass over a line that is paid up can count once more when the prorated
	// price does not come out even, and adds nothing.
	lines, paid := map[string]int{}, map[string]decimal.Decimal{}
	for _, b := range billsOf(t, f.db, f.profileID) {
		for _, it := range b.Items {
			if !strings.HasSuffix(it.ResourceID, f.server.ID) && it.NetAmount.IsPositive() {
				lines[it.ResourceType]++
				paid[it.ResourceType] = paid[it.ResourceType].Add(it.NetAmount)
			}
		}
	}
	for _, typ := range []string{"instance", "volume", "server_protection"} {
		// The two servers and volumes were made in the same second; the protection made again starts when it is seen.
		if lines[typ] < 2 || lines[typ] != lines["volume"] || paid[typ].Sub(paid["volume"]).Abs().GreaterThan(decimal.RequireFromString("0.05")) {
			t.Errorf("%s: %d lines for %s, a volume %d for %s: want one for the one that ended and one for the one that runs", typ, lines[typ], paid[typ], lines["volume"], paid["volume"])
		}
	}
}

// A server deleted while its protection reads as syncing (its HA resource is gone) owes that protection's hour too.
func TestServerProtectionOfAServerDeletedWithoutHA(t *testing.T) {
	f := newAddonFixture(t)
	a := addons[1]
	now := time.Now().UTC().Truncate(time.Second)
	f.mustSync()
	a.set(f.wire, now)
	f.mustSync()
	f.wire.protectedNoHA = true
	f.mustSync()
	if err := f.repo.DeleteAndArchive(f.ctx, f.row(), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.charge(now.Truncate(time.Hour).Add(time.Hour))
	f.wantLine("charge", a.typ, a.lineID(f.server.ID, now), 1, a.net)
}

// An earlier build kept the start of an old tag on the row of a protection that never synced, and did not bill it. The
// upgrade does not either. Once it has synced it is billed from then on.
func TestServerProtectionThatNeverSyncedBeforeTheUpgrade(t *testing.T) {
	f := newAddonFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	hour := now.Truncate(time.Hour).Add(time.Hour)
	f.wire.protectedSince = now.Add(-72 * time.Hour).Unix()
	f.wire.protectedNoHA, f.wire.protectedNeverSynced = true, true
	row := f.row()
	row.Data["server"].(map[string]any)["protection"] = map[string]any{"state": "syncing", "diskGb": 8, "lastSync": 0, "since": now.Add(-72 * time.Hour).Format(time.RFC3339)}
	if _, err := f.db.C("cloudResource").SetByID(f.ctx, row.ID, pgdoc.M{"data": row.Data}, nil); err != nil {
		t.Fatal(err)
	}
	f.charge(hour)
	f.mustSync()
	f.lateWrite(addons[1], true, nothing, nothing)
	f.charge(hour)
	if got := f.protectionHours(); got != 0 {
		t.Errorf("%d hours billed for a protection that never synced", got)
	}
	f.wire.protectedNoHA, f.wire.protectedNeverSynced = false, false
	f.mustSync()
	f.charge(hour)
	if got := f.protectionHours(); got != 1 {
		t.Errorf("%d hours billed after its first sync, want 1", got)
	}
}

// The replication job and the HA resource are removed and the job is made again between two syncs. Its first sync never
// completes: nothing is billed after the hour the one before it ended in. Once it completes, billing starts.
func TestServerProtectionMadeAgainUnseenIsBilledFromItsFirstSync(t *testing.T) {
	f := newAddonFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	hour := now.Truncate(time.Hour).Add(time.Hour)
	f.wire.protectedSince = now.Unix()
	f.mustSync()
	f.wire.protectedNoHA, f.wire.protectedNeverSynced = true, true
	for i := range 24 {
		f.mustSync()
		f.charge(hour.Add(time.Duration(i) * time.Hour))
	}
	if got := f.protectionHours(); got != 1 {
		t.Errorf("%d hours billed for a job that never synced, want the 1 of the one before it", got)
	}
	f.wire.protectedNoHA, f.wire.protectedNeverSynced = false, false
	f.mustSync()
	if live := f.protections("synced"); live != 1 {
		t.Errorf("%d protections on the row after the first sync, want 1", live)
	}
}

// One unbroken protection pays a month rule once, also when its HA resource and its start are gone for a pass.
func TestServerProtectionWithoutHAAndStartPaysTheMonthOnce(t *testing.T) {
	f := newAddonFixture(t)
	mustInsert(t, f.db, "pricePlanRule", pricing.PricePlanRule{
		ID: "month-protection", PricePlanID: "pp", TimeUnit: pricing.TimeUnitMonth, ResourceType: "server_protection",
		Prices: []pricing.PricePlanRulePrice{{AttributeName: "existence", Tiers: []pricing.PriceTier{{Value: dptr("10")}}}},
	})
	now := time.Now().UTC().Truncate(time.Second)
	month := func(day int) {
		t.Helper()
		if err := f.driver.Charge(f.ctx, pricing.TimeUnitMonth, now.AddDate(0, 0, day)); err != nil {
			t.Fatal(err)
		}
	}
	f.wire.protectedSince = now.Unix()
	f.mustSync()
	month(1)
	f.wire.protectedNoHA, f.wire.protectedUnstamped = true, true
	f.mustSync()
	f.wire.protectedNoHA, f.wire.protectedUnstamped = false, false
	f.mustSync()
	month(1)
	if live, ended := f.where(addons[1], now); live != 1 || ended != 0 {
		t.Errorf("the protection is %d times live, %d times ended", live, ended)
	}
	paid := 0
	for _, b := range billsOf(t, f.db, f.profileID) {
		for _, it := range b.Items {
			if it.ResourceType == "server_protection" && it.NetAmount.IsPositive() {
				paid++
			}
		}
	}
	if paid != 1 {
		t.Errorf("%d lines paid for the month, want 1", paid)
	}
}

// TestServerProtectionRule is the rule, cell by cell: what a read can say of a protection, against what the row held.
// It goes through both readers, the full sync with its repair pass and the refresh, and charges the outcome.
//
//	keep:  the line goes on under its start
//	end:   the line ends now
//	start: a new line runs from now (the tag's start is 72 hours old)
//	none:  no line
func TestServerProtectionRule(t *testing.T) {
	type wire = vmInventoryWire
	const keep, end, start, none = "keep", "end", "start", "none"
	for _, read := range []struct {
		name string
		set  func(w *wire)
		// by what the row held: nothing, one that never completed a sync, one that completed a sync and has no start
		// (only a build before this one wrote that), one that completed a sync
		nothing, never, noStart, completed string
	}{
		{"HA, start, synced", func(w *wire) {}, start, start, start, keep},
		{"HA, no start, synced", func(w *wire) { w.protectedUnstamped = true }, start, start, start, keep},
		{"no HA, start, synced", func(w *wire) { w.protectedNoHA = true }, start, start, start, keep},
		{"no HA, no start, synced", func(w *wire) { w.protectedNoHA, w.protectedUnstamped = true, true }, start, start, start, keep},
		{"HA, start, no sync", func(w *wire) { w.protectedNeverSynced = true }, none, none, none, keep},
		{"HA, no start, no sync", func(w *wire) { w.protectedNeverSynced, w.protectedUnstamped = true, true }, none, none, none, keep},
		{"no HA, start, no sync", func(w *wire) { w.protectedNeverSynced, w.protectedNoHA = true, true }, none, none, none, end},
		{"no HA, no start, no sync", func(w *wire) { w.protectedNeverSynced, w.protectedNoHA, w.protectedUnstamped = true, true, true }, none, none, none, end},
		{"read failed", func(w *wire) { w.mode = "status-403" }, none, none, none, keep},
		{"read failed, no HA", func(w *wire) { w.mode, w.protectedNoHA = "status-403", true }, none, none, none, keep},
		{"no job", func(w *wire) { w.protectedNoJob, w.protectedNoHA = true, true }, none, none, none, end},
	} {
		for held, want := range map[string]string{"nothing": read.nothing, "never synced": read.never, "synced, no start": read.noStart, "synced": read.completed} {
			for _, reader := range []string{"full sync", "refresh"} {
				t.Run(read.name+"/row held "+held+"/"+reader, func(t *testing.T) {
					want := want
					if held == "synced, no start" && reader == "refresh" && strings.HasPrefix(read.name, "read failed") {
						want = start // the refresh writes the row all the same, and any write gives such a row its start
					}
					f := newAddonFixture(t)
					now := time.Now().UTC().Truncate(time.Second)
					hour := now.Truncate(time.Hour).Add(time.Hour)
					started, tag := now.Add(-2*time.Hour), now.Add(-72*time.Hour)
					f.mustSync()
					switch held {
					case "synced":
						f.putProtection(started)
					case "never synced", "synced, no start":
						row := f.row()
						pr := map[string]any{"state": "syncing", "diskGb": 8, "lastSync": 0, "since": tag.Format(time.RFC3339)}
						if held == "synced, no start" {
							pr = map[string]any{"state": "syncing", "diskGb": 8, "lastSync": 1}
						}
						row.Data["server"].(map[string]any)["protection"] = pr
						if _, err := f.db.C("cloudResource").SetByID(f.ctx, row.ID, pgdoc.M{"data": row.Data}, nil); err != nil {
							t.Fatal(err)
						}
					}
					f.wire.heals, f.wire.protectedSince = true, tag.Unix()
					read.set(f.wire)
					s := vmTestService(t, f.wire)
					if reader == "refresh" {
						page, err := s.C.ClusterResources(f.ctx, "vm")
						if err != nil || len(page) != 1 {
							t.Fatalf("page: %v %v", page, err)
						}
						row, before := f.row(), f.row().Data
						s.StampProtection(f.ctx, page[0], row.Data)
						if _, err := f.repo.Upsert(f.ctx, row, func(cur, fresh map[string]any) { cloud.MergeServerAddons(before, cur, fresh) }); err != nil {
							t.Fatal(err)
						}
					} else {
						for range 2 { // the first pass repairs, the second reads what it repaired
							p := s.ServerSyncProvider("r", "p", nil)
							_, err := providers.Reconcile(f.ctx, p, f.repo, "s", time.Now().UTC())
							if f.wire.mode != "" {
								if err == nil {
									t.Fatal("the sync took an answer it cannot read")
								}
								continue
							}
							if err == nil {
								err = p.ReconcileVerifiedProtection(f.ctx)
							}
							if err != nil {
								t.Fatal(err)
							}
						}
					}

					var got []cloud.ServerAddon
					for _, a := range cloud.ServerAddons(f.row().Data) {
						if a.Kind == cloud.AddonProtection {
							got = append(got, a)
						}
					}
					h, err := f.repo.FindArchivedSince(f.ctx, "p", "s", time.Time{})
					if err != nil {
						t.Fatal(err)
					}
					outcome := none
					switch {
					case len(got) == 1 && got[0].Started.Equal(started) && len(h) == 0:
						outcome = keep
					case len(got) == 1 && !got[0].Started.Before(now) && len(h) == 0:
						outcome = start
					case len(got) == 0 && len(h) == 1:
						outcome = end
					case len(got) != 0 || len(h) != 0:
						outcome = fmt.Sprintf("%d live, %d ended", len(got), len(h))
					}
					if outcome != want {
						t.Fatalf("%s, want %s", outcome, want)
					}

					from := started
					if month := monthOf(hour.Add(-time.Nanosecond)); from.Before(month) {
						from = month // the bill of the month before is not this test's
					}
					hours := func(to time.Time) int64 { return int64((to.Sub(from) + time.Hour - 1) / time.Hour) }
					first := map[string]int64{keep: hours(hour), end: hours(now.Add(time.Second)), start: 1}[want]
					next := map[string]int64{keep: 1, start: 1}[want]
					f.charge(hour)
					if got := f.protectionHours(); got != first {
						t.Errorf("first charge: %d hours, want %d", got, first)
					}
					f.charge(hour.Add(time.Hour))
					if got := f.protectionHours(); got != first+next {
						t.Errorf("second charge: %d hours, want %d", got, first+next)
					}
				})
			}
		}
	}
}

// pass is one full sync of the server as the sync job runs it: read, write the row, then repair protection on the VM.
// between runs after the row's write.
func (f *addonFixture) pass(between func()) (repair error) {
	f.t.Helper()
	p := vmTestService(f.t, f.wire).ServerSyncProvider("r", "p", nil)
	if _, err := providers.Reconcile(f.ctx, p, f.repo, "s", time.Now().UTC()); err != nil {
		f.t.Fatal(err)
	}
	between()
	return p.ReconcileVerifiedProtection(f.ctx)
}

// enabled is what the portal's enable leaves on the VM: a job and the tag, no start, no HA, the first sync running.
func (f *addonFixture) enabled() {
	f.wire.heals, f.wire.protectedSince = true, time.Now().Unix()
	f.wire.protectedNoHA, f.wire.protectedUnstamped, f.wire.protectedNeverSynced = true, true, true
}

// end disables the protection or deletes the server.
func (f *addonFixture) end(how string) {
	f.t.Helper()
	if how == "disabled" {
		f.wire.protectedSince, f.wire.protectedUnstamped = 0, false
		f.lateWrite(addons[1], true, nothing, nothing)
	} else if err := f.repo.DeleteAndArchive(f.ctx, f.row(), time.Now().UTC().Add(time.Second)); err != nil {
		f.t.Fatal(err)
	}
}

// A full sync that first sees a completed first sync writes several things, one after the other: the server's row, then
// on the VM the start tag, then the HA resource. Whatever lands in a gap between two of them, the protection was seen
// and is billed: by a charge that runs there, when it is disabled there, and when the server is deleted there.
func TestServerProtectionIsBilledInEveryGapOfTheSync(t *testing.T) {
	for _, gap := range []struct {
		after               string
		refuseTag, refuseHA bool // the repair stops there
	}{{"the row", true, true}, {"the start tag", false, true}, {"the HA resource", false, false}} {
		for _, event := range []string{"charge", "disabled", "server deleted"} {
			t.Run("after "+gap.after+"/"+event, func(t *testing.T) {
				f := newAddonFixture(t)
				hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
				f.enabled()
				if err := f.pass(nothing); err != nil {
					t.Fatal(err)
				}
				if live := f.protections("first sync running"); live != 0 {
					t.Fatal("billed before its first sync")
				}
				f.wire.protectedNeverSynced = false
				f.wire.refuseTag, f.wire.refuseHA = gap.refuseTag, gap.refuseHA
				_ = f.pass(nothing)
				if tag, ha := !f.wire.protectedUnstamped, !f.wire.protectedNoHA; tag == gap.refuseTag || ha == gap.refuseHA {
					t.Fatalf("the repair left tag %v, HA %v", tag, ha)
				}
				want := int64(1)
				if event == "charge" {
					f.charge(hour)
					if got := f.protectionHours(); got != 1 {
						t.Errorf("%d hours billed by the charge in the gap, want 1", got)
					}
					f.wire.refuseTag, f.wire.refuseHA = false, false
					if err := f.pass(nothing); err != nil {
						t.Fatal(err)
					}
					want = 2
					if live := f.protections("the next pass"); live != 1 {
						t.Errorf("%d protections on the row, want 1", live)
					}
				} else {
					f.end(event)
				}
				f.charge(hour)
				f.charge(hour.Add(time.Hour))
				if got := f.protectionHours(); got != want {
					t.Errorf("%d hours billed, want %d", got, want)
				}
			})
		}
	}
}

// The first sync completes after the pass has read the server and before it repairs. The repair must not get ahead of the
// row: a server that the portal has put under HA has its bill line. The next pass does both.
func TestServerProtectionRepairNeverGetsAheadOfTheRow(t *testing.T) {
	for _, passes := range []int{1, 2} {
		for _, event := range []string{"disabled", "server deleted"} {
			t.Run(fmt.Sprintf("%d passes/%s", passes, event), func(t *testing.T) {
				f := newAddonFixture(t)
				hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
				f.enabled()
				if err := f.pass(func() { f.wire.protectedNeverSynced = false }); err != nil {
					t.Fatal(err)
				}
				want := int64(0) // the row's read did not see the sync, so nothing is on the VM or on the bill
				if passes == 2 {
					want = 1
					if err := f.pass(nothing); err != nil {
						t.Fatal(err)
					}
				}
				tag, ha := !f.wire.protectedUnstamped, !f.wire.protectedNoHA
				if live := f.protections("after the passes"); int64(live) != want || tag != (want == 1) || ha != (want == 1) {
					t.Errorf("tag %v, HA %v, %d lines on the row; want all or none, %d", tag, ha, live, want)
				}
				f.end(event)
				f.charge(hour)
				f.charge(hour.Add(time.Hour))
				if got := f.protectionHours(); got != want {
					t.Errorf("%d hours billed, want %d", got, want)
				}
			})
		}
	}
}

// A refresh puts the tag and HA on the VM before it writes the row. A disable that lands in between has its hour billed:
// the late write starts a line that the next full sync ends. A known limit of docs/billing.md: a server deleted there
// is not billed for that protection.
func TestServerProtectionEndedWhileARefreshRepairs(t *testing.T) {
	for _, event := range []string{"disabled", "server deleted"} {
		t.Run(event, func(t *testing.T) {
			f := newAddonFixture(t)
			a := addons[1]
			hour := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
			f.enabled()
			if err := f.pass(nothing); err != nil {
				t.Fatal(err)
			}
			f.wire.protectedNeverSynced = false
			page, err := vmTestService(t, f.wire).C.ClusterResources(f.ctx, "vm")
			if err != nil {
				t.Fatal(err)
			}
			row, before := f.row(), f.row().Data
			vmTestService(t, f.wire).StampProtection(f.ctx, page[0], row.Data)
			if f.wire.protectedUnstamped || f.wire.protectedNoHA {
				t.Fatal("the refresh repaired nothing")
			}
			f.end(event)
			_, err = f.repo.Upsert(f.ctx, row, func(cur, fresh map[string]any) { cloud.MergeServerAddons(before, cur, fresh) })
			want := int64(1)
			if event == "server deleted" {
				want = 0
				if !errors.Is(err, cloud.ErrRowGone) {
					t.Fatalf("the late write: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				f.lateWrite(a, false, nothing, nothing)
				f.mustSync()
			}
			f.charge(hour)
			f.charge(hour.Add(time.Hour))
			if got := f.protectionHours(); got != want {
				t.Errorf("%d hours billed, want %d", got, want)
			}
		})
	}
}
