package admin

import (
	"context"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/deploy/seed"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/platformconfig"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// setupProviderWith is a Proxmox provider held back from new projects, with cfg laid over the connection fields.
func setupProviderWith(cfg ...map[string]any) *externalservice.ExternalService {
	c := map[string]any{"provider": "proxmox", "region": "lab", "apiUrl": "https://pve.invalid:8006", "attachToNewProjects": false}
	for _, m := range cfg {
		maps.Copy(c, m)
	}
	return &externalservice.ExternalService{ID: "svc-1", Name: "lab", Type: externalservice.TypeCloud, Status: "PUBLIC", Config: c}
}

var (
	setupNetwork = map[string]any{"network": map[string]any{"defaultZone": "simple", "zones": map[string]any{"simple": map[string]any{"kind": "simple"}}, "cidrPool": "10.100.0.0/16"}}
	setupStorage = map[string]any{
		"storageProfiles":       map[string]any{"std": map[string]any{"storages": map[string]any{"*": "local-zfs"}}},
		"defaultStorageProfile": "std",
		"capabilities": map[string]any{"detectedAt": "2026-11-01T00:00:00Z", "storages": map[string]any{
			"local-zfs": map[string]any{"storage": "local-zfs", "type": "zfspool", "content": []any{"images"}},
			"local":     map[string]any{"storage": "local", "type": "dir", "content": []any{"iso", "import", "backup"}, "nodes": map[string]any{"pve1": map[string]any{"active": true}}},
			"nas":       map[string]any{"shared": true, "content": []any{"backup"}, "nodes": map[string]any{"pve1": map[string]any{"active": true}}},
			"nas-off":   map[string]any{"shared": true, "content": []any{"backup"}},
		}},
	}
	setupQuota = map[string]any{"provisioning": map[string]any{"quota": func() map[string]any {
		q := map[string]any{}
		for k, v := range seed.DefaultQuota {
			q[k] = float64(v)
		}
		return q
	}()}}
	setupOn = map[string]any{"attachToNewProjects": true}
	// setupSeeds is the operator's seed choice: by URL.
	setupSeeds = map[string]any{"metadata": map[string]any{"forceIso": false}}
	// setupPinned pins a template in the provider configuration, so the templates step is read without live.
	setupPinned = map[string]any{"templates": map[string]any{"debian-13": map[string]any{"vmid": float64(9000), "node": "pve1"}}}
)

// setupCatalogDone fills the provider-independent half of a finished catalog step.
func setupCatalogDone(s setupSnapshot) setupSnapshot {
	s.Flavors, s.PublicPlans, s.InstanceRules = 3, 1, 1
	s.Regions = []platformconfig.RegionDisplayConfig{{ServiceID: "svc-1", Region: "lab"}}
	s.Issuer = billing.IssuerInfo{BusinessName: "Example Pte Ltd", Address: "1 Street", Country: "SG", BaseCurrency: "USD"}
	return s
}

func TestSetupStatus(t *testing.T) {
	ready := func(cfg ...map[string]any) setupSnapshot {
		s := setupCatalogDone(setupSnapshot{Provider: setupProviderWith(append([]map[string]any{setupNetwork, setupStorage, setupQuota, setupSeeds}, cfg...)...)})
		s.Scheduler, s.APIBaseURL = true, "https://api.example.com"
		return s
	}
	liveOK := func() *setupLive {
		return &setupLive{Checks: []PVECheck{{ID: "connect", Status: checkOK, Message: "Reached Proxmox VE 9.2.1."}, {ID: "firewall-datacenter", Status: checkOK, Message: "The datacenter firewall is on."}}, ImportNodes: []string{"pve1"}, Nodes: 1, Images: 3}
	}
	withLive := func(s setupSnapshot, l *setupLive) setupSnapshot { s.Live = l; return s }
	tests := []struct {
		name  string
		s     setupSnapshot
		steps map[string]string // step → state
		items map[string]string // "step/item" → state
	}{
		// What `proxcloud-up.sh` leaves: the seed's billing (USD) and platform configuration, nothing else. A count of
		// those rows would call billing and branding configured.
		{"fresh compose install", setupSnapshot{Issuer: billing.IssuerInfo{BaseCurrency: "USD"}},
			map[string]string{stepConnect: stateTodo, stepNetwork: stateBlocked, stepStorage: stateBlocked, stepTemplates: stateBlocked, stepCatalog: stateTodo, stepGoLive: stateBlocked},
			map[string]string{"catalog/flavors": stateTodo, "catalog/pricePlan": stateTodo, "catalog/quota": stateBlocked, "catalog/region": stateBlocked, "catalog/billingDetails": stateAttention}},
		{"provider saved with its connection only", setupSnapshot{Provider: setupProviderWith(), Issuer: billing.IssuerInfo{BaseCurrency: "USD"}},
			map[string]string{stepConnect: stateDone, stepNetwork: stateTodo, stepStorage: stateTodo, stepTemplates: stateUnknown, stepCatalog: stateTodo, stepGoLive: stateBlocked},
			map[string]string{"network/cidrPool": stateTodo, "network/zone": stateTodo, "storage/detected": stateTodo, "storage/profiles": stateTodo, "storage/defaultProfile": stateTodo,
				"catalog/quota": stateTodo, "catalog/region": stateTodo, "golive/attachPolicy": stateTodo}},
		// Templates are not read without live, so go live cannot say it may start.
		{"configured, database only", ready(),
			map[string]string{stepConnect: stateDone, stepNetwork: stateDone, stepStorage: stateDone, stepTemplates: stateUnknown, stepCatalog: stateDone, stepGoLive: stateUnknown},
			map[string]string{"storage/importStore": stateDone, "templates/images": stateUnknown, "golive/attachPolicy": stateTodo}},
		{"configured and live", withLive(ready(), liveOK()),
			map[string]string{stepConnect: stateDone, stepNetwork: stateDone, stepStorage: stateDone, stepTemplates: stateDone, stepCatalog: stateDone, stepGoLive: stateTodo},
			map[string]string{"connect/firewall-datacenter": stateDone, "storage/importStore": stateDone, "templates/images": stateDone}},
		{"gone live", withLive(ready(setupOn), liveOK()),
			map[string]string{stepConnect: stateDone, stepNetwork: stateDone, stepStorage: stateDone, stepTemplates: stateDone, stepCatalog: stateDone, stepGoLive: stateDone},
			map[string]string{"golive/scheduler": stateDone}},
		// The owner's call: without the scheduler nothing syncs or charges on a timer, which go live says and allows.
		{"scheduler off warns and blocks nothing", func() setupSnapshot {
			s := withLive(ready(setupOn), liveOK())
			s.Scheduler = false
			return s
		}(), map[string]string{stepGoLive: stateAttention}, map[string]string{"golive/attachPolicy": stateDone, "golive/scheduler": stateAttention}},
		{"a template pinned in the configuration counts without live", ready(setupPinned),
			map[string]string{stepTemplates: stateDone, stepGoLive: stateTodo}, nil},
		{"non-shared backup store warns and blocks nothing", ready(setupPinned, map[string]any{"backupStorage": "local"}),
			map[string]string{stepStorage: stateAttention, stepGoLive: stateTodo}, map[string]string{"storage/backupStore": stateAttention}},
		{"inactive backup store warns and blocks nothing", ready(setupPinned, map[string]any{"backupStorage": "nas-off"}),
			map[string]string{stepStorage: stateAttention, stepGoLive: stateTodo}, map[string]string{"storage/backupStore": stateAttention}},
		{"active shared backup store is ready", ready(setupPinned, map[string]any{"backupStorage": "nas"}),
			map[string]string{stepStorage: stateDone, stepGoLive: stateTodo}, map[string]string{"storage/backupStore": stateDone}},
		{"live: a step that could not be read holds go live", withLive(ready(), &setupLive{Images: 1, ImportErr: "the cluster's storage could not be read"}),
			map[string]string{stepStorage: stateUnknown, stepGoLive: stateUnknown}, map[string]string{"golive/attachPolicy": stateTodo}},
		{"attached while a step could not be read", ready(setupOn),
			map[string]string{stepTemplates: stateUnknown, stepGoLive: stateDone}, map[string]string{"golive/attachPolicy": stateDone}},
		{"no image yet: the sub-steps show", withLive(ready(), &setupLive{ImportNodes: []string{"pve1"}, Nodes: 1, GitHubToken: true, Imports: map[string]int{"ready_to_publish": 2, "importing": 1}}),
			map[string]string{stepTemplates: stateTodo, stepGoLive: stateBlocked},
			map[string]string{"templates/images": stateTodo, "templates/flag": stateTodo, "templates/githubToken": stateDone, "templates/smokeNetwork": stateTodo, "templates/imports": stateTodo}},
		{"a failed connection check blocks go live", withLive(ready(), &setupLive{Checks: []PVECheck{{ID: "connect", Status: checkOK}, {ID: "firewall-datacenter", Status: checkFail, Message: "The datacenter firewall is disabled"}}, Images: 1, ImportNodes: []string{"pve1"}}),
			map[string]string{stepConnect: stateTodo, stepGoLive: stateBlocked}, map[string]string{"connect/firewall-datacenter": stateTodo}},
		{"a missing privilege is a warning and blocks nothing", withLive(ready(), &setupLive{Checks: []PVECheck{{ID: "privileges:/mapping/pci", Status: checkWarn, Message: "Token lacks Mapping.Use"}}, Images: 1, ImportNodes: []string{"pve1"}}),
			map[string]string{stepConnect: stateAttention, stepGoLive: stateTodo}, nil},
		// The connection test's setup rows go to the step they are about. One that asks a database item's question takes
		// that item's place and id; the version and the template pool are part of connecting.
		{"live: setup rows land in their own steps", withLive(ready(), &setupLive{Checks: []PVECheck{
			{ID: "connect", Status: checkOK}, {ID: "version", Status: checkOK}, {ID: "template-pool", Status: checkWarn, Message: "The pool pc-templates does not exist."},
			{ID: "zone", Status: checkOK}, {ID: "cidr-pool", Status: checkWarn, Message: "cidrPool 10.100.0.0/16 overlaps a management network of the nodes."}, {ID: "frr", Status: checkWarn, Message: "frr-pythontools is not installed on node pve1."},
			{ID: "storage-profile", Status: checkOK}, {ID: "import-store", Status: checkWarn, Message: "No storage takes import content."},
		}, Images: 1, ImportNodes: []string{"pve1"}, Nodes: 1}),
			map[string]string{stepConnect: stateAttention, stepNetwork: stateAttention, stepStorage: stateAttention, stepGoLive: stateTodo},
			map[string]string{"connect/version": stateDone, "connect/template-pool": stateAttention, "network/zone": stateDone, "network/cidrPool": stateAttention,
				"network/cidr-pool": "", "network/frr": stateAttention, "storage/defaultProfile": stateDone, "storage/storage-profile": "", "storage/import-store": stateAttention}},
		// The public network is chosen in the network step, so a public network on a management bridge is network's.
		{"live: a public network on a management bridge is a network problem", withLive(ready(), &setupLive{Checks: []PVECheck{
			{ID: "connect", Status: checkOK}, {ID: "public-networks", Status: checkFail, Message: `public network "vmbr0" is the management bridge on node pve1`},
		}, Images: 1, ImportNodes: []string{"pve1"}, Nodes: 1}),
			map[string]string{stepConnect: stateDone, stepNetwork: stateTodo, stepGoLive: stateBlocked},
			map[string]string{"network/public-networks": stateTodo, "connect/public-networks": ""}},
		// The network rows come only from a cluster that answered: without them the database items stay.
		{"live: an unreachable cluster keeps the database items", withLive(ready(), &setupLive{Checks: []PVECheck{{ID: "connect", Status: checkFail, Message: "Proxmox authentication failed: dial tcp: connection refused"}}, Images: 1, ImportNodes: []string{"pve1"}}),
			map[string]string{stepConnect: stateTodo, stepNetwork: stateDone, stepGoLive: stateBlocked}, map[string]string{"connect/connect": stateTodo, "network/cidrPool": stateDone}},
		{"a disabled provider", func() setupSnapshot {
			s := ready()
			s.Provider.Status = externalservice.StatusDisabled
			return s
		}(), map[string]string{stepConnect: stateAttention}, map[string]string{"connect/status": stateAttention}},
		// A provider made before the wizard has no attach policy key, which means on.
		{"attached to new projects while steps are open", setupCatalogDone(setupSnapshot{Provider: func() *externalservice.ExternalService {
			p := setupProviderWith(setupStorage, setupQuota)
			delete(p.Config, "attachToNewProjects")
			return p
		}()}), map[string]string{stepNetwork: stateTodo, stepGoLive: stateAttention}, map[string]string{"golive/attachPolicy": stateAttention}},
		{"an open catalog does not block go live", func() setupSnapshot {
			s := withLive(ready(), liveOK())
			s.Flavors = 0
			return s
		}(), map[string]string{stepCatalog: stateTodo, stepGoLive: stateTodo}, map[string]string{"golive/catalog": stateAttention, "golive/attachPolicy": stateTodo}},
		{"no rule for servers", func() setupSnapshot {
			s := ready()
			s.InstanceRules = 0
			s.Unpriced = []UnpricedFlavor{{ID: "s1-small"}}
			return s
		}(), map[string]string{stepCatalog: stateTodo}, map[string]string{"catalog/pricePlan": stateTodo}},
		{"two enabled public plans", func() setupSnapshot {
			s := ready()
			s.PublicPlans, s.InstanceRules = 2, 2
			return s
		}(), map[string]string{stepCatalog: stateAttention}, map[string]string{"catalog/pricePlan": stateAttention}},
		{"an unpriced flavor", func() setupSnapshot {
			s := ready()
			s.Unpriced = []UnpricedFlavor{{ID: "g1-4090", Reason: "no gpu rule"}}
			return s
		}(), map[string]string{stepCatalog: stateAttention}, map[string]string{"catalog/unpricedFlavors": stateAttention, "catalog/pricePlan": stateDone}},
		{"no default quota, no region row, no business details", func() setupSnapshot {
			s := setupCatalogDone(setupSnapshot{Provider: setupProviderWith(setupNetwork, setupStorage)})
			s.Regions, s.Issuer = nil, billing.IssuerInfo{BaseCurrency: "USD"}
			return s
		}(), map[string]string{stepCatalog: stateTodo}, map[string]string{"catalog/quota": stateTodo, "catalog/region": stateTodo, "catalog/billingDetails": stateAttention}},
		// The same rule as the defaults: a quota that leaves a limit unset leaves new projects unlimited there.
		{"only per-model GPU limits are set", ready(map[string]any{"provisioning": map[string]any{"quota": map[string]any{"gpu": map[string]any{"nvidia-4090": float64(2)}}}}),
			map[string]string{stepCatalog: stateTodo}, map[string]string{"catalog/quota": stateTodo}},
		{"one limit is unset", ready(map[string]any{"provisioning": map[string]any{"quota": map[string]any{"servers": float64(20)}}}),
			map[string]string{stepCatalog: stateTodo}, map[string]string{"catalog/quota": stateTodo}},
		{"the default profile names no saved profile", ready(map[string]any{"defaultStorageProfile": "gone"}),
			map[string]string{stepStorage: stateTodo}, map[string]string{"storage/defaultProfile": stateTodo, "storage/profiles": stateDone}},
		{"no store takes import content", func() setupSnapshot {
			s := ready(setupPinned)
			s.Provider.Config["capabilities"] = map[string]any{"detectedAt": "2026-11-01T00:00:00Z", "storages": map[string]any{
				"local-zfs": map[string]any{"storage": "local-zfs", "type": "zfspool", "content": []any{"images"}},
				"esx-1":     map[string]any{"storage": "esx-1", "type": "esxi", "content": []any{"import"}}}} // an attached ESXi host is read-only
			return s
		}(), map[string]string{stepStorage: stateAttention, stepGoLive: stateTodo}, map[string]string{"storage/importStore": stateAttention}},
		{"live: no node has an active import store", withLive(ready(), &setupLive{Images: 1, Nodes: 2}),
			map[string]string{stepStorage: stateAttention}, map[string]string{"storage/importStore": stateAttention}},
		{"live: the storages could not be read", withLive(ready(), &setupLive{Images: 1, ImportErr: "the cluster's storage could not be read"}),
			map[string]string{stepStorage: stateUnknown}, map[string]string{"storage/importStore": stateUnknown}},
		{"network changes are paused", ready(setupPinned, map[string]any{"networkChanges": map[string]any{"ok": false, "reason": "a leg", "at": "2026-12-22T10:00:00Z"}}),
			map[string]string{stepNetwork: stateAttention}, map[string]string{"network/networkChanges": stateAttention}},
		{"network changes go through", ready(setupPinned, map[string]any{"networkChanges": map[string]any{"ok": true, "at": "2026-12-22T10:00:00Z"}}),
			map[string]string{stepNetwork: stateDone}, map[string]string{"network/networkChanges": ""}},
		{"tenants lost the path", ready(setupPinned, map[string]any{"tenantPath": map[string]any{"ok": false, "nodes": []any{"pve1"}, "reason": "a leg", "at": "2026-12-24T10:00:00Z"}}),
			map[string]string{stepNetwork: stateAttention}, map[string]string{"network/tenantPath": stateAttention}},
		{"tenants reach the platform", ready(setupPinned, map[string]any{"tenantPath": map[string]any{"ok": true, "at": "2026-12-24T10:00:00Z"}}),
			map[string]string{stepNetwork: stateDone}, map[string]string{"network/tenantPath": ""}},
		// No seed choice is a warning in network and holds nothing back.
		{"no seed choice warns and blocks nothing", withLive(ready(map[string]any{"metadata": map[string]any{"vendorData": "#cloud-config\n"}}), liveOK()),
			map[string]string{stepNetwork: stateAttention, stepGoLive: stateTodo}, map[string]string{"network/seeds": stateAttention}},
	}
	order := []string{stepConnect, stepNetwork, stepStorage, stepTemplates, stepCatalog, stepGoLive, stepManaged}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := setupStatus(tt.s)
			got, items := map[string]string{}, map[string]string{}
			for i, st := range steps {
				if i >= len(order) || st.ID != order[i] {
					t.Fatalf("step %d is %q, want the order %v", i, st.ID, order)
				}
				if st.Summary == "" || st.Items == nil {
					t.Errorf("%s: empty summary or null items (%+v)", st.ID, st)
				}
				got[st.ID] = st.State
				for _, it := range st.Items {
					if it.Message == "" && it.State != stateDone {
						t.Errorf("%s/%s: %s without a message", st.ID, it.ID, it.State)
					}
					items[st.ID+"/"+it.ID] = it.State
				}
			}
			if len(steps) != len(order) {
				t.Fatalf("%d steps", len(steps))
			}
			for id, want := range tt.steps {
				if got[id] != want {
					t.Errorf("step %s: %s, want %s (%+v)", id, got[id], want, steps)
				}
			}
			for id, want := range tt.items {
				if items[id] != want {
					t.Errorf("item %s: %q, want %s", id, items[id], want)
				}
			}
		})
	}
	// The fresh install again, as the one rule: nothing is done before the operator did something.
	for _, st := range setupStatus(setupSnapshot{Issuer: billing.IssuerInfo{BaseCurrency: "USD"}}) {
		if st.State == stateDone {
			t.Errorf("fresh install: step %s is done", st.ID)
		}
		for _, it := range st.Items {
			if it.State == stateDone {
				t.Errorf("fresh install: %s/%s is done", st.ID, it.ID)
			}
		}
	}
}

// The seed item is done only on the operator's choice; the message names where a URL seed is fetched from.
func TestSeedsItem(t *testing.T) {
	const api = "https://api.example.com/"
	for _, tt := range []struct {
		name     string
		metadata any // config.metadata (nil = not set)
		apiBase  string
		state    string
		says     string
	}{
		{"nothing chosen", nil, api, stateAttention, "fetch their seed from https://api.example.com unless ISO seeds are on (config.metadata.forceIso): tenant servers must reach it and trust its certificate"},
		{"other metadata keys only", map[string]any{"vendorData": "#cloud-config\n", "isoStorage": "local"}, api, stateAttention, "unless ISO seeds are on"},
		{"forceIso not a boolean is not a choice", map[string]any{"forceIso": "true"}, api, stateAttention, "unless ISO seeds are on"},
		{"ISO chosen", map[string]any{"forceIso": true}, api, stateDone, "on an ISO"},
		{"ISO wins over a URL", map[string]any{"forceIso": true, "url": "https://seeds.example.com"}, api, stateDone, "on an ISO"},
		{"URL chosen", map[string]any{"forceIso": false}, api, stateDone, "fetch their seed from https://api.example.com;"},
		{"own seed URL", map[string]any{"url": "https://seeds.example.com/"}, api, stateDone, "fetch their seed from https://seeds.example.com;"},
		{"own seed URL without an API base URL", map[string]any{"url": "https://seeds.example.com"}, "", stateDone, "https://seeds.example.com"},
		{"no URL anywhere", nil, "", stateAttention, "the API has no base URL"},
		{"URL chosen without any URL", map[string]any{"forceIso": false}, "", stateAttention, "the API has no base URL"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := map[string]any{}
			if tt.metadata != nil {
				cfg["metadata"] = tt.metadata
			}
			it := seedsItem(setupProviderWith(cfg), tt.apiBase)
			if it.ID != "seeds" || it.State != tt.state || !strings.Contains(it.Message, tt.says) {
				t.Errorf("%+v, want %s saying %q", it, tt.state, tt.says)
			}
		})
	}
}

// The live status runs the connection test itself: a cluster with its firewall off still lists the privilege gaps and
// the setup rows, and the rows reach the steps through the pure function.
func TestReadSetupLive(t *testing.T) {
	cfg := fakeCluster(t, map[string]string{"/cluster/firewall/options": `{"data":{"enable":0}}`}, "Mapping.Use")
	es := setupProviderWith(setupNetwork, setupStorage, setupQuota, map[string]any{"apiUrl": cfg.APIURL, "tokenId": cfg.TokenID})
	es.Secret = map[string]any{"tokenSecret": cfg.Secret}
	h := &Handler{githubCountFn: func(context.Context) (int64, error) { return 1, nil }}
	l := h.readSetupLive(context.Background(), es)
	for id, want := range map[string]string{"firewall-datacenter": checkFail, "privileges:/mapping/pci": checkWarn, "zone": checkOK, "cidr-pool": checkOK} {
		if c := checkRow(l.Checks, id); c == nil || c.Status != want {
			t.Errorf("row %s: %+v, want %s", id, c, want)
		}
	}
	if !l.GitHubToken || l.ImportErr == "" {
		t.Errorf("live: %+v", l)
	}
	s := setupCatalogDone(setupSnapshot{Provider: es, Live: l, Scheduler: true})
	got := map[string]setupStep{}
	for _, st := range setupStatus(s) {
		got[st.ID] = st
	}
	if got[stepConnect].State != stateTodo || got[stepGoLive].State != stateBlocked || !strings.Contains(got[stepConnect].Summary, "datacenter firewall") {
		t.Fatalf("connect %+v, golive %+v", got[stepConnect], got[stepGoLive])
	}
	for _, it := range got[stepNetwork].Items {
		if it.ID == "cidrPool" && !strings.Contains(it.Message, "clear of the nodes' management networks") {
			t.Errorf("network/cidrPool is not the live row: %q", it.Message)
		}
	}
}

// The DNS servers customer servers get are a question of the network step, and a warning there holds nothing back.
func TestReadSetupLiveTenantDNS(t *testing.T) {
	cfg := fakeCluster(t, map[string]string{"/nodes/pve1/dns": `{"data":{"dns1":"10.0.0.1"}}`})
	es := setupProviderWith(setupStorage, setupQuota, setupSeeds, map[string]any{"apiUrl": cfg.APIURL, "tokenId": cfg.TokenID,
		"network": map[string]any{"defaultZone": "lab", "zones": map[string]any{"lab": map[string]any{"kind": "simple", "dhcp": false}}, "cidrPool": "10.100.0.0/16"}})
	es.Secret = map[string]any{"tokenSecret": cfg.Secret}
	l := (&Handler{githubCountFn: func(context.Context) (int64, error) { return 1, nil }}).readSetupLive(context.Background(), es)
	l.ImportErr, l.ImportNodes, l.Images = "", []string{"pve1"}, 1 // the reads this handler is not wired for
	s := setupCatalogDone(setupSnapshot{Provider: es, Live: l, Scheduler: true, APIBaseURL: "https://api.example.com"})
	got := map[string]setupStep{}
	items := map[string]string{}
	for _, st := range setupStatus(s) {
		got[st.ID] = st
		for _, it := range st.Items {
			items[st.ID+"/"+it.ID] = it.State
		}
	}
	if items["network/tenant-dns"] != stateAttention || items["connect/tenant-dns"] != "" {
		t.Errorf("items = %v, want network/tenant-dns in attention and none in connect", items)
	}
	if n := got[stepNetwork]; n.State != stateAttention || !strings.Contains(n.Summary, "10.0.0.1 (node pve1)") {
		t.Errorf("network = %+v", n)
	}
	if g := got[stepGoLive]; g.State != stateTodo {
		t.Errorf("go live = %+v, want todo: a warning blocks nothing", g)
	}
}

// The status is an operator read of the same four families as the defaults preview: a tenant, and an operator
// without one of the reads, gets 403 and nothing is read; SUPPORT and VIEWER may read it.
func TestSetupStatusRouteGate(t *testing.T) {
	h := &Handler{adminIssuer: "operator-realm"}
	r := chi.NewRouter()
	r.Route("/admin", h.routeSetup)
	for _, path := range []string{"/admin/setup/status", "/admin/setup/status?serviceId=s&live=1"} {
		if w := tuDo(r, "GET", path, "", &httpx.RequestContext{Sub: "tenant", Issuer: "tenant-realm"}); w.Code != http.StatusForbidden {
			t.Errorf("%s as tenant: %d", path, w.Code)
		}
	}
	if m := missingPerm(rolePermissions("BILLING_ADMIN"), defaultsReadPerms); m != serviceReadPerm {
		t.Errorf("BILLING_ADMIN reads the setup status without admin:service:read (missing %q)", m)
	}
	for _, role := range []string{"SUPPORT", "VIEWER", "ADMIN"} {
		if m := missingPerm(rolePermissions(role), defaultsReadPerms); m != "" {
			t.Errorf("%s cannot read the setup status: %s", role, m)
		}
	}
}

// The managed step follows the installation's phase, and no state of it changes go live.
func TestSetupStatusManaged(t *testing.T) {
	base := func() setupSnapshot {
		s := setupCatalogDone(setupSnapshot{Provider: setupProviderWith(setupNetwork, setupStorage, setupQuota, setupSeeds, setupPinned)})
		s.Scheduler = true
		return s
	}
	in := func(phase string) *platformlife.Installation {
		return &platformlife.Installation{Name: "lab", Status: platformlife.Status{Phase: phase}}
	}
	goLive := func(steps []setupStep) setupStep { return steps[len(steps)-2] }
	want := goLive(setupStatus(base()))
	if want.ID != stepGoLive || want.State != stateTodo {
		t.Fatalf("go live without managed services: %+v", want)
	}
	tests := []struct {
		name  string
		on    bool
		in    *platformlife.Installation
		state string
		says  string
	}{
		{"the switch is off", false, nil, stateTodo, "--managed-services"},
		{"no installation", true, nil, stateTodo, "No managed-services installation yet"},
		{"draft", true, in(platformlife.PhaseDraft), stateTodo, "draft"},
		{"applying", true, in(platformlife.PhaseApplying), stateAttention, "being installed"},
		{"failed: Go-live not blocked", true, in(platformlife.PhaseFailed), stateAttention, "failed"},
		{"removing", true, in(platformlife.PhaseRemoving), stateAttention, "being removed"},
		{"removed", true, in(platformlife.PhaseRemoved), stateTodo, "removed"},
		{"ready", true, in(platformlife.PhaseReady), stateDone, "installed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := base()
			s.PlatformOn, s.Installation = tt.on, tt.in
			steps := setupStatus(s)
			m := steps[len(steps)-1]
			if m.ID != stepManaged || m.State != tt.state || !strings.Contains(m.Summary, tt.says) || len(m.Items) != 1 {
				t.Errorf("managed = %+v, want %s saying %q", m, tt.state, tt.says)
			}
			if got := goLive(steps); !reflect.DeepEqual(got, want) {
				t.Errorf("go live changed with the managed step:\n got %+v\nwant %+v", got, want)
			}
		})
	}
	// Gone live stays done whatever the managed step says, and without a provider the step cannot start.
	s := base()
	s.Provider.Config["attachToNewProjects"] = true
	s.PlatformOn, s.Installation = true, in(platformlife.PhaseFailed)
	if steps := setupStatus(s); goLive(steps).State != stateDone {
		t.Errorf("gone live with a failed installation: go live is %s", goLive(steps).State)
	}
	steps := setupStatus(setupSnapshot{PlatformOn: true})
	if m := steps[len(steps)-1]; m.ID != stepManaged || m.State != stateBlocked {
		t.Errorf("without a provider: %+v", m)
	}
}
