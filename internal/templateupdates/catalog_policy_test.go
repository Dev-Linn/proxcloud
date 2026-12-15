package templateupdates

import (
	"testing"
	"time"
)

func TestCatalogPolicySelection(t *testing.T) {
	const floor = "20261210000000"
	for _, c := range []struct {
		mode, pin, want string
		enabled         bool
	}{
		{"", "", "v1", true},
		{"follow", "", "v1", true},
		{"pinned", dg('a'), dg('a'), true},
		{"off", "", "", false},
	} {
		p, err := newCatalogPolicy(c.mode, c.pin, floor)
		if err != nil {
			t.Fatal(err)
		}
		if ref, enabled := p.reference(); ref != c.want || enabled != c.enabled {
			t.Errorf("mode %q: got %q, %v", c.mode, ref, enabled)
		}
	}
	for _, c := range []struct{ mode, pin, floor, code string }{
		{"follow", "", "", "catalog_invalid_floor"},
		{"follow", "", "20260229000000", "catalog_invalid_floor"},
		{"other", "", floor, "catalog_invalid_mode"},
		{"pinned", "", floor, "catalog_invalid_pin"},
		{"pinned", "latest", floor, "catalog_invalid_pin"},
		{"follow", dg('a'), floor, "catalog_unexpected_pin"},
		{"off", dg('a'), floor, "catalog_unexpected_pin"},
	} {
		p, err := newCatalogPolicy(c.mode, c.pin, c.floor)
		if err == nil || err.Error() != c.code {
			t.Errorf("%+v: %v", c, err)
		}
		if _, enabled := p.reference(); enabled {
			t.Error("invalid policy enabled")
		}
	}
}

func TestCatalogSerialWindow(t *testing.T) {
	nb := time.Date(2026, 12, 12, 10, 30, 0, 0, time.UTC)
	signed := nb.Add(2 * time.Minute)
	later := signed.Add(time.Minute)
	for _, c := range []struct {
		name      string
		before    time.Time
		observed  []time.Time
		generated time.Time
		want      string
	}{
		{"lower bound", nb, []time.Time{signed}, nb.Add(-time.Hour), ""},
		{"stale", nb, []time.Time{signed}, nb.Add(-time.Hour - time.Second), "catalog_serial_stale"},
		{"upper bound", nb, []time.Time{signed}, signed.Add(5 * time.Minute), ""},
		{"future", nb, []time.Time{signed}, signed.Add(5*time.Minute + time.Second), "catalog_serial_future"},
		{"earliest first", nb, []time.Time{signed, later}, signed.Add(301 * time.Second), "catalog_serial_future"},
		{"earliest last", nb, []time.Time{later, signed}, signed.Add(301 * time.Second), "catalog_serial_future"},
		{"no timestamps", nb, nil, nb, "catalog_missing_signing_time"},
		{"missing not before", time.Time{}, []time.Time{signed}, nb, "catalog_missing_signing_time"},
		{"zero timestamp", nb, []time.Time{signed, {}}, nb, "catalog_invalid_signing_time"},
		{"outside certificate", nb, []time.Time{nb.Add(-time.Second)}, nb, "catalog_invalid_signing_time"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := (catalogSigningTimes{c.before, c.observed}).check(c.generated)
			if err == nil && c.want != "" || err != nil && err.Error() != c.want {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
}

func TestCatalogPolicyHighWaterMark(t *testing.T) {
	const floor = "20261212100000"
	initial := catalogMark{Serial: floor}
	old := catalogMark{floor, dg('a')}
	latest := catalogMark{"20261212102000", dg('b')}
	below := catalogMark{"20261212095959", dg('c')}
	conflict := catalogMark{latest.Serial, dg('a')}
	fresh := catalogMark{"20261212102100", dg('c')}
	stamp, _ := catalogStamp(latest.Serial)
	times := catalogSigningTimes{stamp.Add(-time.Minute), []time.Time{stamp}}
	follow, _ := newCatalogPolicy("follow", "", floor)
	pinned, _ := newCatalogPolicy("pinned", old.Digest, floor)
	tooOld, _ := newCatalogPolicy("pinned", below.Digest, floor)
	off, _ := newCatalogPolicy("off", "", floor)
	for _, c := range []struct {
		name               string
		policy             catalogPolicy
		highest, candidate catalogMark
		want               catalogMark
		code               string
	}{
		{"fresh install at floor", follow, initial, old, old, ""},
		{"fresh install above floor", follow, initial, latest, latest, ""},
		{"idempotent refresh", follow, latest, latest, latest, ""},
		{"advance", follow, latest, fresh, fresh, ""},
		{"follow older", follow, latest, old, latest, "catalog_downgrade"},
		{"pin older retains high water", pinned, latest, old, latest, ""},
		{"pin advances", pinned, below, old, old, ""},
		{"wrong pin", pinned, latest, fresh, latest, "catalog_pin_mismatch"},
		{"below floor follow", follow, initial, below, initial, "catalog_below_floor"},
		{"below floor pin", tooOld, latest, below, latest, "catalog_below_floor"},
		{"equivocation", follow, latest, conflict, latest, "catalog_equivocation"},
		{"equivocation even pinned", pinned, latest, conflict, latest, "catalog_equivocation"},
		{"off", off, latest, fresh, latest, "catalog_disabled"},
		{"invalid floor", catalogPolicy{mode: catalogFollow}, latest, fresh, latest, "catalog_invalid_floor"},
		{"invalid serial", follow, latest, catalogMark{"20260230000000", dg('d')}, latest, "catalog_invalid_candidate"},
		{"missing digest", follow, latest, initial, latest, "catalog_invalid_candidate"},
		{"missing history", follow, catalogMark{}, fresh, catalogMark{}, "catalog_invalid_high_water_mark"},
		{"rollback with newer empty floor", follow, catalogMark{Serial: latest.Serial}, fresh, catalogMark{Serial: latest.Serial}, "catalog_invalid_high_water_mark"},
		{"rollback pin cannot lower newer empty floor", pinned, catalogMark{Serial: latest.Serial}, old, catalogMark{Serial: latest.Serial}, "catalog_invalid_high_water_mark"},
		{"invalid history", follow, catalogMark{Serial: latest.Serial, Digest: "invalid"}, fresh, catalogMark{Serial: latest.Serial, Digest: "invalid"}, "catalog_invalid_high_water_mark"},
		{"future", follow, latest, catalogMark{"20261212102501", dg('d')}, latest, "catalog_serial_future"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.policy.nextMark(c.highest, c.candidate, times)
			if got != c.want || err == nil && c.code != "" || err != nil && err.Error() != c.code {
				t.Fatalf("got %+v, %v; want %+v, %q", got, err, c.want, c.code)
			}
		})
	}
}
