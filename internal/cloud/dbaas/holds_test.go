package dbaas

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// markApplied writes what ArgoCD reports once the cluster holds the database as its Application has it now, with the
// sync in its history. JSON on the wire: a copy, never the same map.
func markApplied(api *fakeAPI, id string) {
	app := api.apps[key("argocd", id)]
	source := plainJSON(dig(app, "spec", "source"))
	app["status"] = map[string]any{
		"sync":    map[string]any{"status": "Synced", "comparedTo": map[string]any{"source": source}},
		"history": []any{map[string]any{"source": source}},
	}
}

func isConflict(err error) bool {
	var refused *httpx.HTTPError
	return errors.As(err, &refused) && refused.Status == 409
}

// UPGRADE and SET_PARAMETERS wait for an earlier change; the others do not.
func TestActionsWaitForAnEarlierChange(t *testing.T) {
	ctx, id := t.Context(), "pc-d-aaaa1111"
	type change = func(values map[string]any)
	version := func(v map[string]any) { v["engineVersion"] = "18" }
	size := func(v map[string]any) { v["resources"] = map[string]any{"cpu": 4, "memoryGi": 8} }
	params := func(v map[string]any) {
		v["postgresql"] = map[string]any{"parameters": map[string]any{"max_connections": "200"}}
	}
	for _, tc := range []struct {
		name                  string
		pending               []change
		status                string // sync status, "" = Synced
		upgrade, params, size bool   // taken
	}{
		{"nothing waits", nil, "", true, true, true},
		{"written, not compared yet", []change{version}, "", false, false, true},
		{"parameters wait", []change{params}, "", false, false, true},
		{"parameters and a version wait", []change{params, version}, "", false, false, true},
		{"a size waits", []change{size}, "", false, false, true},
		{"compared, not on the cluster", nil, "OutOfSync", false, false, true},
		{"synced, then changed by an operator", nil, "OutOfSync, last sync succeeded", true, true, true},
	} {
		for action, taken := range map[string]bool{"UPGRADE": tc.upgrade, "SET_PARAMETERS": tc.params, "RESIZE": tc.size, "RESTART": true, "SCALE_REPLICAS": true} {
			api := newFakeAPI()
			s := NewWithAPI(api, testConfig(), "svc-dbaas")
			spec := testSpec(EnginePostgreSQL, "17")
			spec.ID = id
			if _, err := s.CreateDatabase(ctx, spec); err != nil {
				t.Fatal(err)
			}
			markApplied(api, id)
			app := api.apps[key("argocd", id)]
			for _, c := range tc.pending {
				c(dig(app, "spec", "source", "helm", "valuesObject").(map[string]any))
			}
			if tc.status != "" {
				var succeeded bool
				dig(app, "status", "sync").(map[string]any)["status"], _, succeeded = strings.Cut(tc.status, ", ")
				if succeeded {
					app["status"].(map[string]any)["operationState"] = map[string]any{"phase": "Succeeded",
						"syncResult": map[string]any{"source": plainJSON(dig(app, "spec", "source"))}}
				}
			}
			applies := len(api.ops)
			err := s.PatchDatabaseAction(ctx, id, action, func(values map[string]any) error {
				values["postgresql"] = map[string]any{"parameters": map[string]any{"work_mem": "8MB"}}
				return nil
			})
			if (len(api.ops) > applies) != taken || (err == nil) != taken || !taken && !isConflict(err) {
				t.Errorf("%s: %s: %v, want taken %t", tc.name, action, err, taken)
			}
		}
	}

}

// Parameters the operator refuses are taken back whatever else was changed since, and only by the ones applied last.
func TestRefusedParametersAreTakenBack(t *testing.T) {
	ctx := t.Context()
	for name, applied := range map[string]map[string]string{"some": {"max_connections": "200"}, "none": {}, "never synced": nil} {
		api := newFakeAPI()
		s := NewWithAPI(api, testConfig(), "svc-dbaas")
		spec := testSpec(EnginePostgreSQL, "17")
		if _, err := s.CreateDatabase(ctx, spec); err != nil {
			t.Fatal(err)
		}
		values := func() map[string]any { return appValues(api.apps[key("argocd", spec.ID)]) }
		set := func(params map[string]string) error { return s.SetParameters(ctx, spec.ID, EnginePostgreSQL, params) }
		if applied != nil {
			markApplied(api, spec.ID)
			if err := set(applied); err != nil {
				t.Fatal(name, err)
			}
			markApplied(api, spec.ID)
		}
		values()["postgresql"] = map[string]any{"parameters": map[string]any{"shared_buffers": "9999GB"}}
		if err := s.PatchDatabaseAction(ctx, spec.ID, "RESTART", func(v map[string]any) error { v["restartedAt"] = "2026-12-23T10:00:00Z"; return nil }); err != nil {
			t.Fatal(name, err)
		}
		if err := s.SetChartVersion(ctx, spec.ID, "0.6.2"); err != nil {
			t.Fatal(name, err)
		}
		want, _ := json.Marshal(applied)
		if applied == nil {
			want = []byte("{}")
		}
		if err := set(map[string]string{"max_connections": "300"}); !isConflict(err) || !strings.Contains(err.Error(), "applied last: "+string(want)) {
			t.Errorf("%s: other parameters: %v", name, err)
		}
		if err := set(applied); err != nil || digStr(values(), "postgresql", "parameters", "max_connections") != applied["max_connections"] || digStr(values(), "restartedAt") == "" {
			t.Errorf("%s: back: %v with %v", name, err, values())
		}
	}
}

// syncedOn is an Application pinned to the last of charts, after one successful sync with each.
func syncedOn(values map[string]any, charts ...string) map[string]any {
	source := func(chart string) map[string]any {
		return map[string]any{"targetRevision": chart, "helm": map[string]any{"valuesObject": values}}
	}
	history := []any{}
	for _, chart := range charts {
		history = append(history, map[string]any{"source": plainJSON(source(chart))})
	}
	spec := source(charts[len(charts)-1])
	return map[string]any{"spec": map[string]any{"source": spec}, "status": map[string]any{"history": history,
		"sync": map[string]any{"status": "Synced", "comparedTo": map[string]any{"source": plainJSON(spec)}}}}
}

// A replicated MariaDB is not restarted, by nobody, before a sync with chart 0.6.2 succeeded: until then its app user may
// write on the old primary. From then on a database that is down is never held. The autoscale tick is such a restart too.
func TestReplicatedMariaDBIsNotRestarted(t *testing.T) {
	ctx := t.Context()
	pin := func(chart string) func(map[string]any) {
		return func(app map[string]any) { dig(app, "spec", "source").(map[string]any)["targetRevision"] = chart }
	}
	health := func(status string) func(map[string]any) {
		return func(app map[string]any) { app["status"].(map[string]any)["health"] = map[string]any{"status": status} }
	}
	for _, tc := range []struct {
		name, engine string
		charts       []string
		instances    any
		change       func(app map[string]any)
		held         bool
	}{
		{"old chart", EngineMariaDB, []string{"0.6.1"}, 3, nil, true},
		{"two instances", EngineMariaDB, []string{"0.6.1"}, float64(2), nil, true},
		{"chart not readable", EngineMariaDB, []string{"unknown"}, 3, nil, true},
		{"one instance", EngineMariaDB, []string{"0.6.1"}, 1, nil, false},
		{"another engine", EnginePostgreSQL, []string{"0.6.1"}, 3, nil, false},
		{"scale down waits", EngineMariaDB, []string{"0.6.1"}, 3, func(app map[string]any) { appValues(app)["instances"] = 1 }, true},
		{"new chart pinned, not applied", EngineMariaDB, []string{"0.6.1"}, 3, pin("0.6.2"), true},
		{"old chart pinned again", EngineMariaDB, []string{"0.6.2"}, 3, pin("0.6.1"), true},
		{"new chart applied", EngineMariaDB, []string{"0.6.1", "0.6.2"}, 3, health("Healthy"), false},
		{"new chart applied, its first change does not come up", EngineMariaDB, []string{"0.6.1", "0.6.2"}, 3, health("Progressing"), false},
		{"made on the new chart, down", EngineMariaDB, []string{"0.6.2"}, 3, health("Progressing"), false},
		{"never applied", EngineMariaDB, []string{"0.6.2"}, 3, func(app map[string]any) { delete(app, "status") }, true},
	} {
		setup := func() (*fakeAPI, *Service, DatabaseSpec) {
			api := newFakeAPI()
			s := NewWithAPI(api, testConfig(), "svc-dbaas")
			spec := testSpec(tc.engine, testConfig().Engines[tc.engine].Versions[0])
			if _, err := s.CreateDatabase(ctx, spec); err != nil {
				t.Fatal(err)
			}
			app := api.apps[key("argocd", spec.ID)]
			values := appValues(app)
			values["instances"], values["autoscale"] = tc.instances, map[string]any{"enabled": true, "maxCpu": 8, "maxMemoryGi": 16, "maxStorageGi": 500}
			synced := syncedOn(values, tc.charts...)
			dig(app, "spec", "source").(map[string]any)["targetRevision"] = digStr(synced, "spec", "source", "targetRevision")
			app["status"] = synced["status"]
			// The source ArgoCD applied is the whole one here.
			source := plainJSON(dig(app, "spec", "source"))
			dig(app, "status", "sync").(map[string]any)["comparedTo"] = map[string]any{"source": source}
			history := dig(app, "status", "history").([]any)
			history[len(history)-1] = map[string]any{"source": source}
			if tc.change != nil {
				tc.change(app)
			}
			return api, s, spec
		}
		for _, action := range []string{"RESTART", "RESIZE", "SET_PARAMETERS", "UPGRADE", "SCALE_REPLICAS"} {
			_, s, spec := setup()
			held := tc.held && action != "SCALE_REPLICAS"
			err := s.PatchDatabaseAction(ctx, spec.ID, action, func(map[string]any) error { return nil })
			if (isConflict(err) && strings.Contains(err.Error(), "can lose writes")) != held || !held && err != nil {
				t.Errorf("%s: %s: %v, want held %t", tc.name, action, err, held)
			}
		}
		// The tick leaves CPU and memory alone, and still grows the disk.
		api, s, spec := setup()
		api.vpas[key(NamespaceFor(spec.ProjectID), AutoscaleVPAName(spec.ID))] = map[string]any{"status": map[string]any{"recommendation": map[string]any{
			"containerRecommendations": []any{map[string]any{"target": map[string]any{"cpu": "4", "memory": "8Gi"}}}}}}
		full := func(context.Context, string) (map[string]float64, error) {
			return map[string]float64{spec.ID: 0.9}, nil
		}
		cpu := intAt(dig(appValues(api.apps[key("argocd", spec.ID)]), "resources").(map[string]any), "cpu")
		n, err := s.AutoscaleTick(ctx, spec.ProjectID, full)
		grown := intAt(dig(appValues(api.apps[key("argocd", spec.ID)]), "resources").(map[string]any), "cpu") > cpu
		if err != nil || n != 1 || grown == tc.held {
			t.Errorf("%s: autoscale: %d changed (%v), CPU grown %t, want %t", tc.name, n, err, grown, !tc.held)
		}
	}
}

// The offer table: which site takes three instances on which chart of the database, and the placement written.
func TestSetInstances(t *testing.T) {
	const zone, host = "topology.kubernetes.io/zone", "kubernetes.io/hostname"
	nodes3 := Config{ZoneKey: zone, AntiAffinity: AntiAffinityRequired, Machines: 1} // machines are not asked there
	machines3 := Config{ZoneKey: host, AntiAffinity: AntiAffinityPreferred, Machines: 3}
	small := Config{ZoneKey: host, AntiAffinity: AntiAffinityPreferred, Machines: 2}
	pool := map[string]any{"node-role": "database"}
	scale := func(cfg Config, values map[string]any, chart string, n int) (map[string]any, error) {
		api := newFakeAPI()
		app := syncedOn(values, chart)
		app["metadata"] = map[string]any{"name": "pc-d-1", "labels": map[string]any{LabelManagedBy: ManagedByValue}}
		api.apps[key("argocd", "pc-d-1")] = app
		cfg.ArgoNamespace = "argocd"
		err := NewWithAPI(api, cfg, "svc-dbaas").SetInstances(t.Context(), "pc-d-1", n, func(map[string]any) error { return nil })
		return appValues(api.apps[key("argocd", "pc-d-1")]), err
	}
	for _, tc := range []struct {
		name     string
		cfg      Config
		chart    string
		from, to int
		want     map[string]any // the scheduling block after it; nil = refused
	}{
		{"three nodes, older chart", nodes3, "0.5.3", 1, 3, map[string]any{"zoneKey": zone}},
		{"three nodes", nodes3, "0.6.2", 1, 3, map[string]any{"zoneKey": zone, "antiAffinity": "required"}},
		{"three machines, older chart", machines3, "0.5.3", 1, 3, map[string]any{"zoneKey": host}},
		{"three machines", machines3, "0.6.2", 1, 3, map[string]any{"zoneKey": host, "antiAffinity": "preferred"}},
		{"fewer of both, older chart", small, "0.6.1", 1, 3, nil},
		{"machines not known, older chart", Config{ZoneKey: host, AntiAffinity: AntiAffinityPreferred}, "0.5.3", 1, 3, nil},
		{"fewer of both", small, "0.6.2", 1, 3, map[string]any{"zoneKey": host, "antiAffinity": "preferred"}},
		{"back to one is never refused, nothing moves", small, "0.5.3", 3, 1, map[string]any{}},
		{"two on two machines", small, "0.5.3", 1, 2, map[string]any{"zoneKey": host}},
		{"no placement configured", Config{}, "0.5.3", 1, 3, map[string]any{}},
	} {
		values, err := scale(tc.cfg, map[string]any{"engine": EnginePostgreSQL, "instances": float64(tc.from), "scheduling": map[string]any{"nodeSelector": pool}}, tc.chart, tc.to)
		if tc.want == nil {
			if !isConflict(err) || values["instances"] != float64(tc.from) || len(values["scheduling"].(map[string]any)) != 1 {
				t.Errorf("%s: %v with %v, want 409 and nothing changed", tc.name, err, values)
			}
			continue
		}
		tc.want["nodeSelector"] = pool
		if err != nil || values["instances"] != tc.to || !reflect.DeepEqual(values["scheduling"], tc.want) {
			t.Errorf("%s: %v with %v, want %v", tc.name, err, values, tc.want)
		}
	}

	// A placement the provider no longer has goes: the chart's default is back, and so is what the customer is told.
	stale := func() map[string]any {
		return map[string]any{"engine": EnginePostgreSQL, "instances": 1, "scheduling": map[string]any{"zoneKey": host, "antiAffinity": "preferred", "nodeSelector": pool}}
	}
	if values, err := scale(Config{}, stale(), "0.6.2", 3); err != nil || !reflect.DeepEqual(values["scheduling"], map[string]any{"nodeSelector": pool}) {
		t.Errorf("placement no longer configured: %v with %v", err, values)
	}
	only := stale()
	delete(only["scheduling"].(map[string]any), "nodeSelector")
	if values, err := scale(Config{}, only, "0.6.2", 3); err != nil || values["scheduling"] != nil {
		t.Errorf("nothing configured: %v with %v", err, values)
	}

	// A database without a scheduling block gets one, and a replicated MariaDB that must not be restarted keeps its own.
	if values, err := scale(machines3, map[string]any{"engine": EngineMariaDB, "instances": 1}, "0.6.1", 3); err != nil || digStr(values, "scheduling", "zoneKey") != host {
		t.Errorf("no block before: %v with %v", err, values)
	}
	three := func() map[string]any {
		return map[string]any{"engine": EngineMariaDB, "instances": 3, "scheduling": map[string]any{"zoneKey": zone}}
	}
	if _, err := scale(machines3, three(), "0.6.1", 5); err == nil {
		t.Error("five instances on three machines were taken on an older chart")
	}
	if values, err := scale(Config{ZoneKey: host}, three(), "0.6.1", 5); err != nil || digStr(values, "scheduling", "zoneKey") != zone {
		t.Errorf("the placement of a replicated MariaDB changed: %v with %v", err, values)
	}
	if values, err := scale(Config{ZoneKey: host}, three(), "0.6.2", 5); err != nil || digStr(values, "scheduling", "zoneKey") != host {
		t.Errorf("replicated MariaDB on 0.6.2: %v with %v", err, values)
	}
}

// A postgresql or ferretdb database on an older chart takes the provider's when it gets more instances: with the old one its
// primary would restart in place (chart 0.6.2 renders the switchover), and instances could not share a machine. Every other
// database keeps its pin.
func TestSetInstancesTakesTheChart(t *testing.T) {
	for _, tc := range []struct {
		name, engine, pin, provider string
		from, to                    int
		want                        string
	}{
		{"postgresql", EnginePostgreSQL, "0.5.3", "0.6.2", 1, 3, "0.6.2"},
		{"ferretdb", EngineFerretDB, "0.5.3", "0.6.2", 1, 3, "0.6.2"},
		{"fewer instances", EnginePostgreSQL, "0.5.3", "0.6.2", 3, 1, "0.5.3"},
		{"the provider's chart has no switchover", EnginePostgreSQL, "0.5.3", "0.6.1", 1, 3, "0.5.3"},
		{"the first chart with the images of today", EnginePostgreSQL, "0.5.1", "0.6.2", 1, 3, "0.6.2"},
		{"a chart with older images: the operator refuses image and parameters in one change", EnginePostgreSQL, "0.5.0", "0.6.3", 1, 3, "0.5.0"},
		{"on a chart with it", EnginePostgreSQL, "0.6.2", "0.6.3", 1, 3, "0.6.2"},
		{"no backups, so the newer chart brings no limit of the log", EnginePostgreSQL, "0.6.2", "0.6.4", 1, 3, "0.6.2"},
		{"mariadb, whose pods a newer chart restarts", EngineMariaDB, "0.5.3", "0.6.2", 1, 3, "0.5.3"},
	} {
		api := newFakeAPI()
		values := map[string]any{"engine": tc.engine, "instances": float64(tc.from)}
		app := syncedOn(values, tc.pin)
		app["metadata"] = map[string]any{"name": "pc-d-1", "namespace": "argocd", "uid": "u", "resourceVersion": "7",
			"labels": map[string]any{LabelManagedBy: ManagedByValue, LabelService: "svc-dbaas"}}
		api.apps[key("argocd", "pc-d-1")] = app
		cfg := Config{ArgoNamespace: "argocd", ChartVersion: tc.provider, ZoneKey: "kubernetes.io/hostname", AntiAffinity: AntiAffinityPreferred, Machines: 1}
		if tc.want != "0.6.2" {
			cfg.Machines = 3 // an older chart needs them
		}
		err := NewWithAPI(api, cfg, "svc-dbaas").SetInstances(t.Context(), "pc-d-1", tc.to, func(map[string]any) error { return nil })
		after := api.apps[key("argocd", "pc-d-1")]
		if got := digStr(after, "spec", "source", "targetRevision"); err != nil || got != tc.want || appValues(after)["instances"] != tc.to {
			t.Errorf("%s: chart %s with %v (%v), want %s", tc.name, got, appValues(after), err, tc.want)
		}
		if soft := digStr(appValues(after), "scheduling", "antiAffinity"); tc.to > tc.from && (soft == AntiAffinityPreferred) != chartAtLeast(tc.want, haChart) {
			t.Errorf("%s: antiAffinity %q on chart %s", tc.name, soft, tc.want)
		}
	}
}

// With backups the chart moves only while the database's own block is on the platform's store. The marker alone does not say
// it: it stays when the provider goes to an operator's store and back. On one machine the kept chart is a refusal.
func TestSetInstancesTakesTheChartWithBackups(t *testing.T) {
	config := func(platform bool) Config {
		cfg := platformRetentionFixture()
		cfg.ChartVersion, cfg.AntiAffinity, cfg.Machines = "0.5.3", AntiAffinityPreferred, 1
		if !platform {
			cfg.Backup = BackupConfig{Endpoint: "https://operator.invalid", Bucket: "operator-store", AccessKey: "fixture-only", SecretKey: "fixture-only"}
		}
		return cfg
	}
	for _, tc := range []struct {
		name           string
		pin, provider  string
		created        bool // on the platform's store, else on the operator's
		marker         string
		operatorBackup bool // SET_BACKUP while the provider has the operator's store
		now            bool // the provider has the platform's store
		moves          bool
	}{
		{"platform's store", "0.5.3", "0.6.2", true, platformBackupPolicy, false, true, true},
		{"platform's store, marked by an older release", "0.5.3", "0.6.2", true, legacyPlatformBackupPolicy, false, true, true},
		{"operator's store", "0.5.3", "0.6.2", false, "", false, false, false},
		{"operator's store, the platform's came later", "0.5.3", "0.6.2", false, "", false, true, false},
		{"platform's store, the operator's came later", "0.5.3", "0.6.2", true, platformBackupPolicy, true, false, false},
		{"platform's store, moved to the operator's, the platform's is back", "0.5.3", "0.6.2", true, platformBackupPolicy, true, true, false},
		// One instance at the platform upgrade, which writes the limit of the log only where there are several.
		{"a chart without the limit of the log", "0.6.3", "0.6.4", true, platformBackupPolicy, false, true, true},
		{"a chart with the limit", "0.6.4", "0.7.0", true, platformBackupPolicy, false, true, false},
	} {
		api, spec := newFakeAPI(), testSpec(EnginePostgreSQL, "17")
		made := config(tc.created)
		made.ChartVersion = tc.pin
		if _, err := NewWithAPI(api, made, "svc").CreateDatabase(t.Context(), spec); err != nil {
			t.Fatal(tc.name, err)
		}
		if tc.marker != "" {
			api.apps[key("argocd", spec.ID)]["metadata"].(map[string]any)["annotations"].(map[string]any)[backupPolicyAnnotation] = tc.marker
		}
		if tc.operatorBackup {
			if err := NewWithAPI(api, config(false), "svc").SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{RetentionDays: 7}); err != nil {
				t.Fatal(tc.name, err)
			}
		}
		meta := api.apps[key("argocd", spec.ID)]["metadata"].(map[string]any)
		meta["uid"], meta["resourceVersion"] = "u", "7"
		cfg := config(tc.now)
		cfg.ChartVersion = tc.provider
		err := NewWithAPI(api, cfg, "svc").SetInstances(t.Context(), spec.ID, 3, func(map[string]any) error { return nil })
		after := api.apps[key("argocd", spec.ID)]
		pin, n := digStr(after, "spec", "source", "targetRevision"), intAt(appValues(after), "instances")
		refused := !tc.moves && !chartAtLeast(tc.pin, haChart) // the kept chart takes no three instances on one machine
		if tc.moves && pin != tc.provider || !tc.moves && pin != tc.pin || refused != isConflict(err) || (err == nil) != (n == 3) {
			t.Errorf("%s: chart %s, %d instances (%v), want the chart to move: %t", tc.name, pin, n, err, tc.moves)
		}
	}
}

// A create carries the placement of the provider's chart, and a value the chart would refuse never leaves the provider.
func TestCreatePlacement(t *testing.T) {
	cfg := testConfig()
	cfg.ZoneKey, cfg.AntiAffinity, cfg.Machines = "kubernetes.io/hostname", AntiAffinityPreferred, 1
	spec := testSpec(EnginePostgreSQL, "17")
	spec.Replicas = 3
	cfg.ChartVersion = "0.6.1"
	if _, has := BuildValues(cfg, spec)["scheduling"].(map[string]any)["antiAffinity"]; has {
		t.Error("antiAffinity went to a chart that does not read it")
	}
	if err := spec.Validate(cfg); err == nil || !strings.Contains(err.Error(), "need 3 database machines") {
		t.Errorf("three instances on one machine, chart 0.6.1: %v", err)
	}
	cfg.ChartVersion = "0.6.2"
	if got := digStr(BuildValues(cfg, spec), "scheduling", "antiAffinity"); got != AntiAffinityPreferred {
		t.Errorf("antiAffinity = %q", got)
	}
	if err := spec.Validate(cfg); err != nil {
		t.Errorf("three instances on one machine, chart 0.6.2: %v", err)
	}
	if note := cfg.PlacementNote(); !strings.Contains(note, "stop together") {
		t.Errorf("note = %q", note)
	}
	cfg.AntiAffinity = "soft"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "antiAffinity") {
		t.Errorf("antiAffinity soft: %v", err)
	}
}
