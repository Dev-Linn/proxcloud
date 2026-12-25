package dbaas

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// fullDatabase is a database of three instances with 20 GiB each that waits with a full disk.
func fullDatabase(t *testing.T, engine string) (*fakeAPI, *Service, DatabaseSpec, map[string]any, string) {
	t.Helper()
	api, s, spec, c, name := stuckDatabase(t, engine)
	c["status"].(map[string]any)["phase"] = "Not enough disk space"
	storedValues(api, spec.ID)["storage"].(map[string]any)["sizeGi"] = 20.0
	for _, n := range instanceNames(c) {
		api.pvcs[key("pc-db-p1", n)] = sizedClaim(n, name, "20Gi", "7")
	}
	return api, s, spec, c, name
}

// refusalReason is what the console asks before it shows the sentence of a refusal.
func refusalReason(err error) any {
	var refused *httpx.HTTPError
	if !errors.As(err, &refused) {
		return nil
	}
	details, _ := refused.Details.(map[string]any)
	return details["reason"]
}

func storedValues(api *fakeAPI, id string) map[string]any {
	return appValues(api.apps[key("argocd", id)])
}

func claimSizes(api *fakeAPI, c map[string]any) string {
	var out []string
	for _, n := range instanceNames(c) {
		out = append(out, digStr(api.pvcs[key("pc-db-p1", n)], "spec", "resources", "requests", "storage"))
	}
	return strings.Join(out, " ")
}

// A growth of a database that waits with a full disk enlarges the volume claim of each instance, which its operator does
// not, and stores the size. Of any other database it only stores the size.
func TestGrowthReachesAFullDisk(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		api, s, spec, c, _ := fullDatabase(t, engine)
		size := func() int { return intAt(storedValues(api, spec.ID)["storage"].(map[string]any), "sizeGi") }
		if err := s.ResizeStorage(t.Context(), "p1", spec.ID, 40); err != nil || claimSizes(api, c) != "40Gi 40Gi 40Gi" || size() != 40 {
			t.Fatalf("%s: %v, claims %s, stored %d", engine, err, claimSizes(api, c), size())
		}
		if i := slices.Index(api.ops, "app:"+spec.ID); i != 0 { // what is on the volumes is billed
			t.Errorf("%s: a claim grew before the size was stored: %v", engine, api.ops)
		}
		// The same again: nothing left to do, and the answer says so.
		if err := s.ResizeStorage(t.Context(), "p1", spec.ID, 40); !isConflict(err) || !strings.Contains(err.Error(), "40 GiB already") {
			t.Errorf("%s: the same size again: %v", engine, err)
		}
		// A size that was stored and did not reach the volumes, as every release before did.
		cluster := cnpgClusterName(engine, spec.ID)
		api.pvcs[key("pc-db-p1", cluster+"-2")] = sizedClaim(cluster+"-2", cluster, "20Gi", "9")
		if err := s.ResizeStorage(t.Context(), "p1", spec.ID, 40); err != nil || claimSizes(api, c) != "40Gi 40Gi 40Gi" || size() != 40 {
			t.Errorf("%s: a claim left behind: %v, claims %s, stored %d", engine, err, claimSizes(api, c), size())
		}
		if err := s.ResizeStorage(t.Context(), "p1", spec.ID, 30); err == nil || !strings.Contains(err.Error(), "storage can only grow (currently 40 GiB)") || claimSizes(api, c) != "40Gi 40Gi 40Gi" {
			t.Errorf("%s: smaller: %v, claims %s", engine, err, claimSizes(api, c))
		}

		api, s, spec, c, _ = fullDatabase(t, engine)
		c["status"].(map[string]any)["phase"] = "Cluster in healthy state"
		if err := s.ResizeStorage(t.Context(), "p1", spec.ID, 40); err != nil || claimSizes(api, c) != "20Gi 20Gi 20Gi" || size() != 40 {
			t.Errorf("%s, not full: %v, claims %s, stored %d", engine, err, claimSizes(api, c), size())
		}
		if err := s.ResizeStorage(t.Context(), "p1", spec.ID, 40); err == nil || !strings.Contains(err.Error(), "storage can only grow") {
			t.Errorf("%s, not full, the same size: %v", engine, err)
		}
	}
}

// growing is a full database on an API server that counts the revisions of its Application. beforeApply runs once, just
// before the first write of it.
type growing struct {
	revisionAPI
	beforeApply func()
}

func (g *growing) ApplyApplication(ctx context.Context, app map[string]any) error {
	if hook := g.beforeApply; hook != nil {
		g.beforeApply = nil
		hook()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return g.revisionAPI.ApplyApplication(ctx, app)
}

func growingDatabase(t *testing.T) (g *growing, s *Service, id string, state func() string) {
	t.Helper()
	api, _, spec, c, _ := fullDatabase(t, EnginePostgreSQL)
	meta := api.apps[key("argocd", spec.ID)]["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"] = "u", "7"
	g = &growing{revisionAPI: revisionAPI{copyReadAPI{api}}}
	return g, NewWithAPI(g, testConfig(), "svc-dbaas"), spec.ID, func() string {
		return fmt.Sprintf("%s, stored %d", claimSizes(api, c), intAt(storedValues(api, spec.ID)["storage"].(map[string]any), "sizeGi"))
	}
}

const forbiddenPatch = `persistentvolumeclaims "x" is forbidden: User "system:serviceaccount:a:b" cannot patch resource "persistentvolumeclaims" in API group ""`

// The size that is stored is what is billed, and no claim gets larger than it: not when another API replica grows the same
// database at any moment, and not when the caller goes away.
func TestGrowthOfAFullDiskByTwoReplicas(t *testing.T) {
	// The other replica is through just before this one stores its size, with a smaller and with a larger one.
	for other, want := range map[int]string{30: "30Gi 30Gi 30Gi, stored 30", 50: "50Gi 50Gi 50Gi, stored 50"} {
		g, s, id, state := growingDatabase(t)
		g.beforeApply = func() {
			if err := s.ResizeStorage(t.Context(), "p1", id, other); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.ResizeStorage(t.Context(), "p1", id, 40); !isConflict(err) || state() != want {
			t.Errorf("the other one stored %d first: %v, %s, want %s", other, err, state(), want)
		}
		if err := s.ResizeStorage(t.Context(), "p1", id, 60); err != nil || state() != "60Gi 60Gi 60Gi, stored 60" {
			t.Errorf("after %d, again: %v, %s", other, err, state())
		}
	}
	// The other replica is through just before this one enlarges its first claim.
	g, s, id, state := growingDatabase(t)
	g.onPatch = func(_ string, dryRun bool) error {
		if dryRun {
			return nil
		}
		g.onPatch = nil
		return s.ResizeStorage(t.Context(), "p1", id, 50)
	}
	if err := s.ResizeStorage(t.Context(), "p1", id, 40); err != nil || state() != "50Gi 50Gi 50Gi, stored 50" {
		t.Errorf("the other one grew it after this one stored its size: %v, %s", err, state())
	}
	// The caller goes away before the size is stored, and after.
	ctx, cancel := context.WithCancel(t.Context())
	g, s, id, state = growingDatabase(t)
	g.beforeApply = cancel
	if err := s.ResizeStorage(ctx, "p1", id, 40); err == nil || state() != "20Gi 20Gi 20Gi, stored 20" {
		t.Errorf("cancelled before the size was stored: %v, %s", err, state())
	}
	ctx, cancel = context.WithCancel(t.Context())
	g, s, id, state = growingDatabase(t)
	g.onPatch = func(_ string, dryRun bool) error {
		if !dryRun {
			cancel()
		}
		return nil
	}
	if err := s.ResizeStorage(ctx, "p1", id, 40); err != nil || state() != "40Gi 40Gi 40Gi, stored 40" {
		t.Errorf("cancelled after the size was stored: %v, %s", err, state())
	}
}

// Where the volumes of a full database cannot grow the answer says why, and nothing changes: a larger size would be
// billed and help nobody. Also when it is the last claim that is refused.
func TestGrowthOfAFullDiskThatIsRefused(t *testing.T) {
	for message, want := range map[string]string{
		forbiddenPatch: "access rules",
		`persistentvolumeclaims "x" is forbidden: only dynamically provisioned pvc can be resized and the storageclass that provisions the pvc must support resize`: "storage class does not allow it",
		`persistentvolumeclaims "x" is forbidden: exceeded quota: q`: "refused to enlarge",
	} {
		for _, last := range []bool{false, true} {
			api, s, spec, c, name := fullDatabase(t, EnginePostgreSQL)
			api.onPatch = func(claim string, _ bool) error {
				if last && claim != name+"-3" {
					return nil
				}
				return &kamajik8s.APIError{Status: http.StatusForbidden, Message: message}
			}
			err := s.ResizeStorage(t.Context(), "p1", spec.ID, 40)
			if !isConflict(err) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "persistentvolumeclaims") || len(api.ops) != 0 || claimSizes(api, c) != "20Gi 20Gi 20Gi" {
				t.Errorf("%s, last %t: %v, did %v", message, last, err, api.ops)
			}
		}
	}
	// A claim that is another database's, is gone or has no size, and a Cluster that names no instance: not all volumes
	// are known, so none is called grown.
	for what, change := range map[string]func(api *fakeAPI, c map[string]any, claim string){
		"another database's": func(api *fakeAPI, _ map[string]any, claim string) {
			api.pvcs[key("pc-db-p1", claim)] = sizedClaim(claim, "pc-d-other", "20Gi", "7")
		},
		"gone": func(api *fakeAPI, _ map[string]any, claim string) { delete(api.pvcs, key("pc-db-p1", claim)) },
		"no size": func(api *fakeAPI, c map[string]any, claim string) {
			api.pvcs[key("pc-db-p1", claim)] = sizedClaim(claim, digStr(c, "metadata", "name"), "", "7")
		},
		"no instance": func(_ *fakeAPI, c map[string]any, _ string) { delete(c["status"].(map[string]any), "instanceNames") },
	} {
		api, s, spec, c, name := fullDatabase(t, EnginePostgreSQL)
		change(api, c, name+"-3")
		for _, size := range []int{40, 20} {
			if err := s.ResizeStorage(t.Context(), "p1", spec.ID, size); !isConflict(err) || !strings.Contains(err.Error(), "cannot all be read right now") || len(api.ops) != 0 {
				t.Errorf("%s, to %d: %v, did %v", what, size, err, api.ops)
			}
		}
	}
}

// A growth that stops halfway says that the size is stored, enlarges what it can, and the same size again finishes it.
func TestGrowthOfAFullDiskThatStopsHalfway(t *testing.T) {
	g, s, id, state := growingDatabase(t)
	g.onPatch = func(claim string, dryRun bool) error {
		if !dryRun && strings.HasSuffix(claim, "-2") {
			return &kamajik8s.APIError{Status: http.StatusForbidden, Message: `persistentvolumeclaims "x" is forbidden: exceeded quota: q`}
		}
		return nil
	}
	if err := s.ResizeStorage(t.Context(), "p1", id, 40); !isConflict(err) || !strings.Contains(err.Error(), "40 GiB is stored") || state() != "40Gi 20Gi 40Gi, stored 40" {
		t.Errorf("halfway: %v, %s", err, state())
	}
	g.onPatch = nil
	if err := s.ResizeStorage(t.Context(), "p1", id, 40); err != nil || state() != "40Gi 40Gi 40Gi, stored 40" {
		t.Errorf("again: %v, %s", err, state())
	}
}

// The autoscale tick grows a full database the same way. It finishes an earlier growth that did not reach the volumes, also
// at the ceiling, before it stores a larger size, and it stores none that the volumes cannot get: every GiB is billed.
func TestAutoscaleReachesAFullDisk(t *testing.T) {
	setup := func(ceiling int) (*fakeAPI, func() string, string) {
		api, s, spec, c, name := fullDatabase(t, EnginePostgreSQL)
		storedValues(api, spec.ID)["autoscale"] = map[string]any{"enabled": true, "maxCpu": 8, "maxMemoryGi": 16, "maxStorageGi": ceiling}
		return api, func() string {
			n, err := s.AutoscaleTick(t.Context(), "p1", func(context.Context, string) (map[string]float64, error) {
				return map[string]float64{name + "-1": 1}, nil
			})
			values := storedValues(api, spec.ID)
			return fmt.Sprintf("%d changed, failed %t, %s, stored %v, %v CPU", n, err != nil, claimSizes(api, c), intAt(values["storage"].(map[string]any), "sizeGi"), intAt(values["resources"].(map[string]any), "cpu"))
		}, name
	}
	expect := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %s, want %s", what, got, want)
		}
	}
	api, tick, name := setup(100)
	expect("grows", tick(), "1 changed, failed false, 24Gi 24Gi 24Gi, stored 24, 2 CPU")
	for _, claim := range []string{name + "-1", name + "-2", name + "-3"} { // the storage has not enlarged the volumes yet
		api.pvcs[key("pc-db-p1", claim)]["status"] = map[string]any{"capacity": map[string]any{"storage": "20Gi"}}
	}
	expect("waits for the volumes", tick(), "0 changed, failed false, 24Gi 24Gi 24Gi, stored 24, 2 CPU")

	for _, ceiling := range []int{100, 20} {
		api, tick, name = setup(ceiling)
		api.pvcs[key("pc-db-p1", name+"-1")] = sizedClaim(name+"-1", name, "10Gi", "7")
		expect("finishes an earlier growth", tick(), "0 changed, failed false, 20Gi 20Gi 20Gi, stored 20, 2 CPU")
	}

	api, tick, _ = setup(100)
	api.refuse = &kamajik8s.APIError{Status: http.StatusForbidden, Message: forbiddenPatch}
	expect("refused", tick(), "0 changed, failed true, 20Gi 20Gi 20Gi, stored 20, 2 CPU")
	api.vpas[key("pc-db-p1", AutoscaleVPAName("pc-d-abc12345"))] = map[string]any{"status": map[string]any{"recommendation": map[string]any{
		"containerRecommendations": []any{map[string]any{"target": map[string]any{"cpu": "4", "memory": "8Gi"}}}}}}
	expect("refused, more CPU", tick(), "1 changed, failed true, 20Gi 20Gi 20Gi, stored 20, 4 CPU")
}

// onStore is the backup block of a database on a store.
func onStore() map[string]any {
	return map[string]any{"enabled": true, "s3": map[string]any{"endpoint": "https://store.invalid", "bucket": "store"}}
}

// CloudNativePG refuses a new image together with new parameters, and the limit of the log is one that moves with the
// storage and with the second instance. So those wait until the cluster has the version stored before them: together they
// would never be applied.
func TestLimitOfTheLogWaitsForANewImage(t *testing.T) {
	const wait, noBackups = "A new version of this database is not applied yet", "no backups, and so no limit"
	type status func(app map[string]any, source any)
	pending := func(map[string]any, any) {}
	synced := func(app map[string]any, source any) { // the Cluster has it, and the sync waits for a healthy database
		app["status"].(map[string]any)["sync"] = map[string]any{"status": "OutOfSync", "comparedTo": map[string]any{"source": source}}
		app["status"].(map[string]any)["resources"] = []any{map[string]any{"group": "postgresql.cnpg.io", "kind": "Cluster", "status": "Synced"}}
	}
	refused := func(app map[string]any, source any) {
		app["status"].(map[string]any)["operationState"] = map[string]any{"phase": "Failed", "syncResult": map[string]any{"source": source}}
	}
	for _, tc := range []struct {
		name, chart string
		instances   int
		full        bool
		status      status
		grows       bool // the storage, by hand and by the tick
		scales      bool // to three instances
	}{
		{"not on the cluster yet", "0.6.4", 2, false, pending, false, true},
		{"on the cluster", "0.6.4", 2, false, synced, true, true},
		{"refused by the operator", "0.6.4", 2, false, refused, false, true},
		{"one instance", "0.6.4", 1, false, pending, true, false},
		{"one instance, on the cluster", "0.6.4", 1, false, synced, true, true},
		{"a chart without the limit", "0.6.3", 2, false, pending, true, true},
		{noBackups, "0.6.4", 2, false, pending, true, true},
		{"full, not on the cluster yet", "0.6.4", 2, true, pending, false, true},
		{"full, and the sync waits for a healthy database", "0.6.4", 2, true, synced, true, true},
		{"full, and the upgrade was refused before", "0.6.4", 2, true, refused, true, true},
	} {
		setup := func() (*fakeAPI, *Service, DatabaseSpec) {
			api, _, spec, c, _ := fullDatabase(t, EnginePostgreSQL)
			if !tc.full {
				c["status"].(map[string]any)["phase"] = "Cluster in healthy state"
			}
			app, values := api.apps[key("argocd", spec.ID)], storedValues(api, spec.ID)
			dig(app, "spec", "source").(map[string]any)["targetRevision"] = tc.chart
			values["instances"], values["engineVersion"] = tc.instances, "16"
			if tc.name != noBackups {
				values["backup"] = onStore()
			}
			values["autoscale"] = map[string]any{"enabled": true, "maxCpu": 2, "maxMemoryGi": 4, "maxStorageGi": 100}
			markApplied(api, spec.ID)
			s := NewWithAPI(copyReadAPI{api}, testConfig(), "svc-dbaas")
			if err := s.PatchDatabaseAction(t.Context(), spec.ID, "UPGRADE", func(v map[string]any) error { v["engineVersion"] = "17"; return nil }); err != nil {
				t.Fatal(tc.name, err)
			}
			app = api.apps[key("argocd", spec.ID)]
			tc.status(app, plainJSON(dig(app, "spec", "source")))
			return api, s, spec
		}
		size := func(api *fakeAPI, id string) int {
			return intAt(storedValues(api, id)["storage"].(map[string]any), "sizeGi")
		}
		api, s, spec := setup()
		if err := s.ResizeStorage(t.Context(), "p1", spec.ID, 40); (err == nil) != tc.grows || !tc.grows && (!isConflict(err) || !strings.Contains(err.Error(), wait)) || (size(api, spec.ID) == 40) != tc.grows {
			t.Errorf("%s: growth: %v, stored %d, want taken %t", tc.name, err, size(api, spec.ID), tc.grows)
		}
		api, s, spec = setup()
		n, err := s.AutoscaleTick(t.Context(), "p1", func(context.Context, string) (map[string]float64, error) {
			return map[string]float64{spec.ID + "-1": 1}, nil
		})
		if err != nil || (n == 1) != tc.grows || (size(api, spec.ID) == 24) != tc.grows {
			t.Errorf("%s: tick: %d changed (%v), stored %d, want grown %t", tc.name, n, err, size(api, spec.ID), tc.grows)
		}
		api, s, spec = setup()
		err = s.SetInstances(t.Context(), spec.ID, 3, func(map[string]any) error { return nil })
		if got := intAt(storedValues(api, spec.ID), "instances"); (err == nil) != tc.scales || !tc.scales && !isConflict(err) || (got == 3) != tc.scales {
			t.Errorf("%s: scale: %v, %d instances, want taken %t", tc.name, err, got, tc.scales)
		}
		api, s, spec = setup()
		if err := s.SetInstances(t.Context(), spec.ID, 1, func(map[string]any) error { return nil }); err != nil { // no switchover, nothing to refuse
			t.Errorf("%s: scale to one: %v", tc.name, err)
		}
	}
}

// The row says that the disk is full, and nothing else: an instance that does not follow has to wait for the primary.
func TestFullDiskIsOnTheRow(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		_, s, _, c, _ := fullDatabase(t, engine)
		row := func() map[string]any {
			rows, err := s.SyncProvider("RegionOne", "p1").List(t.Context())
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows %v, %v", rows, err)
			}
			return rows[0].Data["database"].(map[string]any)
		}
		if d := row(); d["disk_full"] != true || !strings.Contains(digStr(d, "status_message"), "The disk is full. Grow the storage") || d["stuck_instances"] != nil {
			t.Errorf("%s: %v", engine, d)
		}
		c["status"].(map[string]any)["phase"] = "Cluster in healthy state"
		if d := row(); d["disk_full"] != nil || d["status_message"] != nil || d["stuck_instances"] == nil {
			t.Errorf("%s, not full: %v", engine, d)
		}
	}
}

// An instance can lose its place at the primary and still be Ready, on the primary's timeline. The row
// names it, a rebuild takes it, and one that streams again is left alone.
func TestInstanceThatLostItsPlaceIsNamed(t *testing.T) {
	line := func(ago time.Duration, text string) string {
		return time.Now().Add(-ago).UTC().Format(time.RFC3339Nano) + ` {"record":{"message":"` + text + `"}}` + "\n"
	}
	const lost18 = `could not start WAL streaming: ERROR:  can no longer access replication slot \"_cnpg_x_3\"`
	const lost17 = `could not receive data from WAL stream: ERROR:  requested WAL segment 0000 has already been removed`
	for name, tc := range map[string]struct {
		log             string
		limit, backedUp bool
		why             string
	}{
		"postgresql 18":                    {line(4*time.Minute, lost18) + line(time.Minute, lost18) + line(time.Second, "restored log file"), true, false, "could lose every write since"},
		"postgresql 18, reads the backups": {line(4*time.Minute, lost18) + line(time.Minute, lost18), true, true, "reads them from the backups"},
		"postgresql 17":                    {line(4*time.Minute, lost17) + line(time.Minute, lost17), true, false, "could lose every write since"},
		"it streams again":                 {line(4*time.Minute, lost17) + line(time.Minute, "started streaming WAL from primary at 0/5000000 on timeline 5"), true, true, ""},
		"long ago":                         {line(time.Hour, lost18), true, true, ""},
		"a healthy one":                    {line(time.Minute, "restartpoint complete"), true, true, ""},
		"no limit, and its slot is gone":   {line(4*time.Minute, lost17) + line(time.Minute, lost17), false, false, "could lose every write since"},
	} {
		api, s, spec, c, cluster := stuckDatabase(t, EnginePostgreSQL)
		// All three are up on one timeline; the log of -3 is the question.
		c["status"].(map[string]any)["readyInstances"] = 3.0
		c["status"].(map[string]any)["instancesReportedState"].(map[string]any)[cluster+"-1"] = map[string]any{"timeLineID": 5.0}
		setReady(api, cluster+"-1", "True", time.Hour)
		api.logs = map[string]string{key("pc-db-p1", cluster+"-3"): tc.log}
		if tc.limit {
			c["spec"].(map[string]any)["postgresql"] = map[string]any{"parameters": map[string]any{slotLimitParam: "5120MB"}}
		}
		if tc.backedUp {
			c["spec"].(map[string]any)["plugins"] = []any{map[string]any{"name": "barman-cloud.cloudnative-pg.io", "isWALArchiver": true}}
		}
		rows, err := s.SyncProvider("RegionOne", "p1").List(t.Context())
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows %v, %v", rows, err)
		}
		got, _ := rows[0].Data["database"].(map[string]any)["stuck_instances"].([]any)
		rebuilt := s.RebuildInstance(t.Context(), "p1", spec.ID, EnginePostgreSQL, cluster+"-3")
		if tc.why == "" {
			if got != nil || !isConflict(rebuilt) || len(api.ops) != 0 {
				t.Errorf("%s: %v, rebuild: %v", name, got, rebuilt)
			}
			continue
		}
		if len(got) != 1 || rebuilt != nil {
			t.Errorf("%s: %v, rebuild: %v", name, got, rebuilt)
			continue
		}
		one := got[0].(map[string]any)
		since, err := time.Parse(time.RFC3339, digStr(one, "since"))
		if one["name"] != cluster+"-3" || one["rebuild"] != true || !strings.Contains(digStr(one, "reason"), tc.why) || err != nil || time.Since(since).Round(time.Minute) != 4*time.Minute {
			t.Errorf("%s: %v", name, one)
		}
	}
}

// Without the limit the primary keeps its log for an instance that does not follow, and the row says that the disk can
// fill and what helps. With it, and for one that the primary keeps nothing for, it does not.
func TestStuckInstanceThatFillsTheDisk(t *testing.T) {
	const fills = "the disk can fill"
	for name, tc := range map[string]struct {
		limit   any
		log     string // after the time; "" = the history went another way
		fills   bool
		rebuild bool
	}{
		"no limit":                    {nil, "", true, true},
		"limit turned off":            {"-1", "", true, true},
		"no limit, no reason":         {nil, "retrying", true, false},
		"with the limit":              {"5120MB", "", false, true},
		"no limit, its place is gone": {nil, "requested WAL segment 0000 has already been removed", false, true},
	} {
		for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
			api, s, _, c, cluster := stuckDatabase(t, engine)
			if tc.limit != nil {
				c["spec"].(map[string]any)["postgresql"] = map[string]any{"parameters": map[string]any{slotLimitParam: tc.limit}}
			}
			if tc.log != "" {
				api.logs[key("pc-db-p1", cluster+"-1")] = time.Now().UTC().Format(time.RFC3339) + " " + tc.log
			}
			rows, err := s.SyncProvider("RegionOne", "p1").List(t.Context())
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows %v, %v", rows, err)
			}
			stuck, _ := rows[0].Data["database"].(map[string]any)["stuck_instances"].([]any)
			if len(stuck) != 1 {
				t.Fatalf("%s, %s: %v", engine, name, stuck)
			}
			reason := digStr(stuck[0].(map[string]any), "reason")
			if strings.Contains(reason, fills) != tc.fills || tc.fills && (!strings.Contains(reason, "grow the storage") || strings.Contains(reason, "rebuild it") != tc.rebuild) {
				t.Errorf("%s, %s: %s", engine, name, reason)
			}
		}
	}
}

// Backups bring the limit of the log, on either kind of store. Together with a version the cluster has not got yet
// CloudNativePG would refuse it, so turning them on waits for that; without a replica there is no limit and no wait.
func TestBackupsBringTheLimitOfTheLog(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		for _, platform := range []bool{true, false} {
			for _, tc := range []struct {
				pin       string
				instances int
				waits     bool
				want      string // the limit after it, "409" = refused
				chart     string
			}{
				{"0.6.4", 3, false, "5120MB", "0.6.4"},
				{"0.6.4", 3, true, "409", "0.6.4"},
				{"0.6.4", 1, true, "", "0.6.4"},
				{"0.6.3", 3, false, "5120MB", "0.6.4"},
				{"0.5.0", 3, false, "", "0.5.0"}, // the newer chart would bring another image with the limit
				{"0.5.0", 1, false, "", "0.6.4"},
			} {
				api, spec := newFakeAPI(), testSpec(engine, chartVersion[engine])
				if engine == EngineFerretDB {
					spec.Version = "2.7"
				}
				spec.StorageGiB = 20
				svc := olderDatabase(t, api, spec)
				svc.cfg.ChartVersion = "0.6.4"
				if !platform {
					svc.cfg.Backup = BackupConfig{Endpoint: "https://operator.invalid", Bucket: "operator-store", AccessKey: "fixture-only", SecretKey: "fixture-only"}
					if tc.pin != "0.6.4" { // an operator's store changes no chart
						tc.chart, tc.want = tc.pin, ""
					}
				}
				app := api.apps[key(svc.cfg.ArgoNamespace, spec.ID)]
				dig(app, "spec", "source").(map[string]any)["targetRevision"] = tc.pin
				appValues(app)["instances"] = tc.instances
				version := appValues(app)["engineVersion"]
				if tc.waits {
					appValues(app)["engineVersion"] = "before"
				}
				markApplied(api, spec.ID)
				appValues(app)["engineVersion"] = version
				api.ops = nil
				err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: DefaultBackupSchedule})
				app = api.apps[key(svc.cfg.ArgoNamespace, spec.ID)]
				limit, on := chartSlotLimit(app), appValues(app)["backup"] != nil
				if tc.want == "409" {
					if !isConflict(err) || !strings.Contains(err.Error(), "A new version of this database is not applied yet") || refusalReason(err) != "version_waits" || on || len(api.ops) != 0 {
						t.Errorf("%s, platform's store %t, %+v: %v, backups on %t, written %v", engine, platform, tc, err, on, api.ops)
					}
				} else if err != nil || !on || limit != tc.want || digStr(app, "spec", "source", "targetRevision") != tc.chart {
					t.Errorf("%s, platform's store %t, %+v: %v, backups on %t, limit %q on chart %s", engine, platform, tc, err, on, limit, digStr(app, "spec", "source", "targetRevision"))
				}
			}
		}
	}
}

// Both holds of a backup change run on every engine, and each speaks only for its own: the schedule and the store of a
// MariaDB before chart 0.6.4, and the limit of the log of a PostgreSQL. Here both have a new version that the cluster has
// not got yet, and backups already.
func TestEachEngineHasItsOwnBackupHold(t *testing.T) {
	const later = "0 3 * * *"
	for _, platform := range []bool{true, false} {
		for _, tc := range []struct{ engine, version, chart, refusal string }{
			{EngineMariaDB, "11.8", "0.6.3", "The backup schedule of this database cannot change"},
			{EngineMariaDB, "11.8", "0.6.4", ""},
			{EnginePostgreSQL, "17", "0.6.3", ""},
			{EnginePostgreSQL, "17", "0.6.4", ""},
		} {
			api, cfg, spec := newFakeAPI(), platformRetentionFixture(), testSpec(tc.engine, tc.version)
			cfg.ChartVersion, cfg.Backup.PlatformManaged = tc.chart, platform
			svc := NewWithAPI(copyReadAPI{api}, cfg, "svc")
			if _, err := svc.CreateDatabase(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			app := api.apps[key(cfg.ArgoNamespace, spec.ID)]
			meta := app["metadata"].(map[string]any)
			meta["uid"], meta["resourceVersion"] = "fixture-private", "opaque-rv"
			values := appValues(app)
			values["instances"], values["engineVersion"] = 3, "before"
			markApplied(api, spec.ID)
			values["engineVersion"] = tc.version
			api.ops = nil
			err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: later, RetentionDays: 5})
			took := digStr(storedValues(api, spec.ID), "backup", "schedule") == later
			if tc.refusal == "" && (err != nil || !took) ||
				tc.refusal != "" && (!isConflict(err) || !strings.Contains(err.Error(), tc.refusal) || took || len(api.ops) != 0) {
				t.Errorf("%s on chart %s, platform's store %t: %v, taken %t, written %v", tc.engine, tc.chart, platform, err, took, api.ops)
			}
			grown := svc.ResizeStorage(t.Context(), spec.ProjectID, spec.ID, 500)
			if waits := tc.engine == EnginePostgreSQL && tc.chart == "0.6.4"; waits != isConflict(grown) || !waits && grown != nil {
				t.Errorf("%s on chart %s, platform's store %t: more storage: %v", tc.engine, tc.chart, platform, grown)
			}
		}
	}
}

// The volumes of a MySQL database grow only from the chart on that lets its operator enlarge them. Before it neither the
// action nor the tick stores a size, because it is billed.
func TestMySQLStorageGrowsOnlyWhereTheVolumesDo(t *testing.T) {
	for chart, grows := range map[string]bool{"0.6.3": false, "0.6.4": true, "unknown": false} {
		setup := func() (*fakeAPI, *Service, string, func() int) {
			api := newFakeAPI()
			s, spec := NewWithAPI(api, testConfig(), "svc-dbaas"), testSpec(EngineMySQL, "8.4")
			spec.StorageGiB = 20
			if _, err := s.CreateDatabase(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			dig(api.apps[key("argocd", spec.ID)], "spec", "source").(map[string]any)["targetRevision"] = chart
			storedValues(api, spec.ID)["autoscale"] = map[string]any{"enabled": true, "maxCpu": 2, "maxMemoryGi": 4, "maxStorageGi": 100}
			api.ops = nil
			return api, s, spec.ID, func() int { return intAt(storedValues(api, spec.ID)["storage"].(map[string]any), "sizeGi") }
		}
		api, s, id, size := setup()
		err := s.ResizeStorage(t.Context(), "p1", id, 40)
		if grows && (err != nil || size() != 40) || !grows && (!isConflict(err) || !strings.Contains(err.Error(), "chart 0.6.4 or later") || size() != 20 || len(api.ops) != 0) {
			t.Errorf("chart %s: %v, stored %d, did %v", chart, err, size(), api.ops)
		}
		_, s, id, size = setup()
		n, err := s.AutoscaleTick(t.Context(), "p1", func(context.Context, string) (map[string]float64, error) {
			return map[string]float64{"datadir-" + id + "-mysql-0": 0.9}, nil
		})
		if err != nil || (n == 1) != grows || (size() == 24) != grows {
			t.Errorf("chart %s: tick: %d changed (%v), stored %d, want grown %t", chart, n, err, size(), grows)
		}
	}
}
