package project

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// Without a certificate store or the portal's key, a balancer with a listener that ends TLS is not pushed: the row
// says why and the appliances keep what they serve. A balancer without one is not asked anything.
func TestLBApplyWithoutCertificateStore(t *testing.T) {
	h := &Handler{}
	plain := &loadBalancer{LBSpec: pve.LBSpec{Listeners: []pve.LBListener{{Port: 80, Protocol: "http", Pool: "web"}}}}
	if files, ok := h.lbApplyCerts(context.Background(), &Project{ID: "p1"}, plain); !ok || files != nil || plain.StatusMessage != "" {
		t.Errorf("a balancer without TLS: %v %q", ok, plain.StatusMessage)
	}
	for name, lb := range map[string]*loadBalancer{
		"never applied": {Status: lbStatusBuild},
		"serving":       {Status: lbStatusActive, AppliedHash: "abc"},
	} {
		lb.LBSpec = pve.LBSpec{Listeners: []pve.LBListener{{Port: 443, Protocol: "https", Pool: "web", Certificates: []string{"c1"}, CertFiles: []string{strings.Repeat("a", 64)}}}}
		files, ok := h.lbApplyCerts(context.Background(), &Project{ID: "p1"}, lb)
		if ok || files != nil || !strings.Contains(lb.StatusMessage, "no encryption key") {
			t.Errorf("%s: %v %q", name, ok, lb.StatusMessage)
		}
		if want := map[string]string{"never applied": lbStatusError, "serving": lbStatusActive}[name]; lb.Status != want {
			t.Errorf("%s: status %s, want %s", name, lb.Status, want)
		}
	}
}

// Where the content of a certificate was seen, from the row alone: every appliance up, waiting for nothing and with the
// config rendered now. The hash of the whole balancer, or its status, is no proof for a pair.
func TestLBCertStateOn(t *testing.T) {
	spec := pve.LBSpec{Listeners: []pve.LBListener{{Port: 443, Protocol: "https", Pool: "web", Certificates: []string{"c1"}, CertFiles: []string{strings.Repeat("a", 64)}}},
		Pools: []pve.LBPool{{Name: "web", Protocol: "http"}}}
	now, before := lbHash(pve.RenderHAProxy(spec)), lbHash(pve.LBConfigBefore(pve.RenderHAProxy(spec)))
	app := func(state, hash string, holds bool, reason string) lbAppliance {
		return lbAppliance{ServerID: "301", State: state, HAProxyHash: hash, HoldsVIP: holds, Reason: reason}
	}
	seenAt := func(g int, a lbAppliance) lbAppliance { a.CertGenerations = map[string]int{"c1": g}; return a }
	pair := func(message string, apps ...lbAppliance) loadBalancer {
		return loadBalancer{HA: true, Status: lbStatusActive, AppliedHash: now, StatusMessage: message, Appliances: apps, LBSpec: spec}
	}
	const holder = "the one that holds the address does not"
	for name, c := range map[string]struct {
		lb             loadBalancer
		enabled, fresh bool
		state, reason  string
	}{
		"both, suspended since":        {pair("", app(lbAppUp, now, false, ""), app(lbAppUp, now, true, "")), false, true, lbPlaceBehind, "not active"},
		"both, seen before it came":    {pair("", seenAt(2, app(lbAppUp, now, false, "")), seenAt(1, app(lbAppUp, now, true, ""))), true, true, lbPlacePartial, holder},
		"both, seen with it":           {pair("", seenAt(2, app(lbAppUp, now, false, "")), seenAt(2, app(lbAppUp, now, true, ""))), true, true, lbPlaceCurrent, ""},
		"one VM, seen before it came":  {loadBalancer{Status: lbStatusActive, AppliedHash: now, CertGenerations: map[string]int{"c1": 1}, LBSpec: spec}, true, false, lbPlaceBehind, lbCertTryNow},
		"one gone":                     {pair("Replace appliances builds it", app(lbAppGone, "", false, ""), app(lbAppUp, now, true, "")), true, true, lbPlacePartial, "builds it"},
		"both":                         {pair("", app(lbAppUp, now, false, ""), app(lbAppUp, now, true, "")), true, true, lbPlaceCurrent, ""},
		"holder old, standby new":      {pair("", app(lbAppUp, now, false, ""), app(lbAppUp, "old", true, "")), true, true, lbPlacePartial, holder},
		"holder new, standby down":     {pair("One appliance", app(lbAppDown, now, false, "its node is down"), app(lbAppUp, now, true, "")), true, true, lbPlacePartial, "1 of 2 appliances. One appliance"},
		"one waits for another change": {pair("", app(lbAppUp, now, false, lbWaitsPrefix+"x"), app(lbAppUp, now, true, "")), true, true, lbPlacePartial, "1 of 2"},
		"none yet":                     {pair("", app(lbAppUp, "old", false, ""), app(lbAppUp, "old", true, "")), true, true, lbPlaceUpdating, ""},
		"none, long ago":               {pair("", app(lbAppUp, "old", false, ""), app(lbAppUp, "old", true, "")), true, false, lbPlaceBehind, lbCertTryNow},
		"none, with a reason":          {pair("refused", app(lbAppUp, "old", false, ""), app(lbAppUp, "old", true, "")), true, true, lbPlaceBehind, "refused"},
		"none, suspended":              {pair("", app(lbAppUp, "old", false, "")), false, true, lbPlaceBehind, "not active"},
		"no appliance":                 {pair(""), true, true, lbPlaceUpdating, ""},
		"one VM":                       {loadBalancer{Status: lbStatusActive, AppliedHash: now, LBSpec: spec}, true, true, lbPlaceCurrent, ""},
		"both, since v0.17":            {pair("", app(lbAppUp, before, false, ""), app(lbAppUp, before, true, "")), true, false, lbPlaceCurrent, ""}, // updated, and nothing pushed since
		"one VM, since v0.17":          {loadBalancer{Status: lbStatusActive, AppliedHash: before, LBSpec: spec}, true, false, lbPlaceCurrent, ""},
		"one VM, down":                 {loadBalancer{Status: lbStatusDown, StatusMessage: "stopped", AppliedHash: now, LBSpec: spec}, true, true, lbPlaceBehind, "stopped"},
		"one VM, old":                  {loadBalancer{Status: lbStatusActive, AppliedHash: "old", LBSpec: spec}, true, true, lbPlaceUpdating, ""},
	} {
		var gens map[string]int // a certificate from before generations has none
		if strings.Contains(name, "seen ") {
			gens = map[string]int{"c1": 2}
		}
		if state, reason := lbCertStateOn(&c.lb, gens, c.enabled, c.fresh); strings.Contains(reason, lbCertTryNow) == (name == "one gone" || !c.enabled || reason == "") || state != c.state || (c.reason == "") != (reason == "") || !strings.Contains(reason, c.reason) || (state == lbPlacePartial && c.reason != holder && strings.Contains(reason, holder)) {
			t.Errorf("%s: %s %q", name, state, reason)
		}
	}
	early, late := time.Unix(1, 0), time.Unix(2, 0)
	if got := lbLatest(nil, &late, &early); !got.Equal(late) {
		t.Errorf("latest: %v", got)
	}
}
