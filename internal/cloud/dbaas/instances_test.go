package dbaas

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

// stuckDatabase is a database of three instances after a failover from <cluster>-1 to <cluster>-2: the old primary has an
// hour of no readiness behind it and says in its log that its history is another one.
func stuckDatabase(t *testing.T, engine string) (*fakeAPI, *Service, DatabaseSpec, map[string]any, string) {
	t.Helper()
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	spec := testSpec(engine, testConfig().Engines[engine].Default)
	if _, err := s.CreateDatabase(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	api.ops = nil
	name := cnpgClusterName(engine, spec.ID)
	ago := func(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }
	reported := map[string]any{}
	var names []any
	api.pvcs = map[string]map[string]any{}
	for i, timeline := range []float64{4, 5, 5} {
		n := fmt.Sprintf("%s-%d", name, i+1)
		names = append(names, n)
		reported[n] = map[string]any{"timeLineID": timeline}
		status := "True"
		if i == 0 {
			status = "False"
		}
		api.pods[key("pc-db-p1", n)] = map[string]any{"metadata": map[string]any{"name": n, "uid": "pod-" + n}, "status": map[string]any{"phase": "Running",
			"conditions": []any{map[string]any{"type": "Ready", "status": status, "lastTransitionTime": ago(time.Hour)}}}}
		api.pvcs[key("pc-db-p1", n)] = map[string]any{"metadata": map[string]any{"name": n, "uid": "pvc-" + n, "labels": map[string]any{"cnpg.io/cluster": name}}}
	}
	api.logs = map[string]string{key("pc-db-p1", name+"-1"): ago(2*time.Hour) + " started\n" + ago(5*time.Second) +
		` {"record":{"error_severity":"FATAL","message":"requested timeline 5 is not a child of this server's history"}}` + "\n" + ago(time.Second) + " retrying\n"}
	cluster := map[string]any{"metadata": map[string]any{"name": name}, "spec": map[string]any{"instances": 3.0},
		"status": map[string]any{"currentPrimary": name + "-2", "targetPrimary": name + "-2", "currentPrimaryTimestamp": ago(time.Hour),
			"readyInstances": 2.0, "instanceNames": names, "instancesReportedState": reported}}
	api.crs["clusters"] = map[string]map[string]any{key("pc-db-p1", name): cluster}
	return api, s, spec, cluster, name
}

func setReady(api *fakeAPI, name, status string, since time.Duration) {
	cond := readyCondition(api.pods[key("pc-db-p1", name)])
	cond["status"], cond["lastTransitionTime"] = status, time.Now().Add(-since).UTC().Format(time.RFC3339)
}

// The row names the instance that does not follow its primary, since when and why, whether its pod is Ready or not, and
// nothing while it may still catch up.
func TestInstanceThatDoesNotFollowIsNamed(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		for name, tc := range map[string]struct {
			change func(api *fakeAPI, c map[string]any, name string)
			why    string // "" = nothing is named
			manual bool   // named, and a rebuild is not offered
		}{
			"history went another way": {func(*fakeAPI, map[string]any, string) {}, "another way", false},
			"up, and on the old timeline": {func(api *fakeAPI, c map[string]any, name string) {
				setReady(api, name+"-1", "True", time.Hour)
				c["status"].(map[string]any)["readyInstances"] = 3.0
			}, "another way", false},
			"the primary dropped the changes": {func(api *fakeAPI, _ map[string]any, name string) {
				api.logs[key("pc-db-p1", name+"-1")] = time.Now().UTC().Format(time.RFC3339Nano) + " ERROR: requested WAL segment 0000 has already been removed"
			}, "no longer has the changes", false},
			"ahead of the primary on its timeline": {func(api *fakeAPI, _ map[string]any, name string) {
				api.logs[key("pc-db-p1", name+"-1")] = time.Now().UTC().Format(time.RFC3339) + " requested starting point 0/5000000 is ahead of the WAL flush position of this server 0/4000000"
			}, "another way", false},
			"pg_rewind could not reach the primary": {func(api *fakeAPI, _ map[string]any, name string) {
				api.logs[key("pc-db-p1", name+"-1")] = time.Now().UTC().Format(time.RFC3339) + ` pg_rewind: error: connection to server at "pc-d-1-rw", port 5432 failed: Connection refused`
			}, "does not say why", true},
			"no reason in the log": {func(api *fakeAPI, _ map[string]any, _ string) { api.logs = nil }, "does not say why", true},
			"no reason, and it may still be starting": {func(api *fakeAPI, _ map[string]any, name string) {
				api.logs = nil
				setReady(api, name+"-1", "False", 10*time.Minute)
			}, "", false},
			"just after the failover": {func(api *fakeAPI, _ map[string]any, name string) { setReady(api, name+"-1", "False", time.Minute) }, "", false},
			"the reason is old, it follows again": {func(api *fakeAPI, _ map[string]any, name string) {
				setReady(api, name+"-1", "True", time.Hour)
				api.logs[key("pc-db-p1", name+"-1")] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + " requested timeline 5 is not a child of this server's history"
			}, "", false},
			"handing over": {func(_ *fakeAPI, c map[string]any, name string) {
				c["status"].(map[string]any)["targetPrimary"] = name + "-3"
			}, "", false},
			"waits for a node": {func(api *fakeAPI, _ map[string]any, name string) {
				api.pods[key("pc-db-p1", name+"-1")]["status"].(map[string]any)["phase"] = "Pending"
			}, "", false},
			"the primary itself": {func(api *fakeAPI, c map[string]any, name string) {
				c["status"].(map[string]any)["currentPrimary"], c["status"].(map[string]any)["targetPrimary"] = name+"-1", name+"-1"
			}, "", false},
		} {
			api, s, _, c, cluster := stuckDatabase(t, engine)
			tc.change(api, c, cluster)
			rows, err := s.SyncProvider("RegionOne", "p1").List(t.Context())
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows %v, %v", rows, err)
			}
			got, _ := rows[0].Data["database"].(map[string]any)["stuck_instances"].([]any)
			if tc.why == "" {
				if got != nil {
					t.Errorf("%s, %s: %v", engine, name, got)
				}
				continue
			}
			if len(got) != 1 {
				t.Errorf("%s, %s: %v", engine, name, got)
				continue
			}
			one := got[0].(map[string]any)
			since, err := time.Parse(time.RFC3339, digStr(one, "since"))
			if one["name"] != cluster+"-1" || !strings.Contains(digStr(one, "reason"), tc.why) || one["rebuild"] != !tc.manual || err != nil || time.Since(since).Round(time.Minute) != time.Hour {
				t.Errorf("%s, %s: %v", engine, name, one)
			}
		}
	}
}

// A rebuild deletes the volume and the pod of the one instance that cannot follow, by their uids, and nothing in every
// other case: the primary, one that follows, a primary that is not ready, a handover, a volume that is another's.
func TestRebuildInstance(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		for name, tc := range map[string]struct {
			instance string
			change   func(api *fakeAPI, c map[string]any, name string)
			err      string
		}{
			"the one that cannot follow": {"-1", nil, ""},
			"the primary":                {"-2", nil, "is the primary"},
			"one that follows":           {"-3", nil, "Nothing says now"},
			"another database's":         {"-9", nil, "no instance"},
			"the primary is not ready":   {"-1", func(api *fakeAPI, _ map[string]any, name string) { setReady(api, name+"-2", "False", time.Second) }, "last good copy"},
			"the primary has no pod":     {"-1", func(api *fakeAPI, _ map[string]any, name string) { delete(api.pods, key("pc-db-p1", name+"-2")) }, "last good copy"},
			"no reason in the log":       {"-1", func(api *fakeAPI, _ map[string]any, _ string) { api.logs = nil }, "Nothing says now"},
			"about to be the primary": {"-1", func(_ *fakeAPI, c map[string]any, name string) {
				c["status"].(map[string]any)["targetPrimary"] = name + "-1"
			}, "is the primary"},
			"handing over": {"-1", func(_ *fakeAPI, c map[string]any, name string) {
				c["status"].(map[string]any)["targetPrimary"] = name + "-3"
			}, "handing over"},
			"a volume of another database": {"-1", func(api *fakeAPI, _ map[string]any, name string) {
				api.pvcs[key("pc-db-p1", name+"-1")]["metadata"].(map[string]any)["labels"] = map[string]any{"cnpg.io/cluster": "pc-d-other"}
			}, "nothing was deleted"},
			"an older role of the provider": {"-1", func(api *fakeAPI, _ map[string]any, _ string) {
				api.refuse = &kamajik8s.APIError{Status: http.StatusForbidden}
			}, "no permission"},
		} {
			api, s, spec, c, cluster := stuckDatabase(t, engine)
			if tc.change != nil {
				tc.change(api, c, cluster)
			}
			err := s.RebuildInstance(t.Context(), "p1", spec.ID, engine, cluster+tc.instance)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || len(api.ops) != 0 {
					t.Errorf("%s, %s: %v, did %v", engine, name, err, api.ops)
				}
				continue
			}
			one := cluster + "-1"
			if want := []string{"del:persistentvolumeclaims/" + one + "@pvc-" + one, "del:pods/" + one + "@pod-" + one}; err != nil || !slices.Equal(api.ops, want) {
				t.Errorf("%s, %s: %v, did %v, want %v", engine, name, err, api.ops, want)
			}
		}
		api, s, spec, _, cluster := stuckDatabase(t, engine)
		if err := s.RebuildInstance(t.Context(), "p2", spec.ID, engine, cluster+"-1"); err == nil || len(api.ops) != 0 {
			t.Errorf("%s: another project's database: %v, did %v", engine, err, api.ops)
		}
	}
}
