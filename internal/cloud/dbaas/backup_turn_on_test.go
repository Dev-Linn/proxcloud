package dbaas

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// Reads are copies, as from a real API server: a callback that fails or an
// apply that is refused must leave the stored Application as it was.
type copyReadAPI struct{ *fakeAPI }

func (a copyReadAPI) GetApplication(ctx context.Context, ns, name string) (map[string]any, error) {
	app, err := a.fakeAPI.GetApplication(ctx, ns, name)
	if app == nil || err != nil {
		return nil, err
	}
	wire, err := json.Marshal(app)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	return out, json.Unmarshal(wire, &out)
}

// olderDatabase creates databases while the platform has no object storage and
// then returns the service the same provider has once the store is there.
func olderDatabase(t *testing.T, api *fakeAPI, specs ...DatabaseSpec) *Service {
	t.Helper()
	before := platformRetentionFixture()
	before.EgressFence = true
	after := before
	before.Backup = BackupConfig{}
	for _, spec := range specs {
		if _, err := NewWithAPI(api, before, "svc").CreateDatabase(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		meta := api.apps[key(before.ArgoNamespace, spec.ID)]["metadata"].(map[string]any)
		meta["uid"], meta["resourceVersion"] = "fixture-private", "opaque-rv"
	}
	return NewWithAPI(copyReadAPI{api}, after, "svc")
}

func fenceAdmitsStore(t *testing.T, api *fakeAPI, projectID string) bool {
	t.Helper()
	fence := api.crs["ciliumnetworkpolicies"][key(NamespaceFor(projectID), EgressFencePolicyName)]
	if fence == nil {
		t.Fatal("the project namespace has no egress fence")
	}
	return strings.Contains(asJSON(t, fence), "platform-store-internal")
}

func TestPlatformBackupTurnedOnForOlderDatabase(t *testing.T) {
	ctx, api := t.Context(), newFakeAPI()
	spec, sibling, foreign := testSpec(EnginePostgreSQL, "17"), testSpec(EnginePostgreSQL, "17"), testSpec(EnginePostgreSQL, "17")
	sibling.ID = "pc-d-0abc1234"
	foreign.ID, foreign.ProjectID = "pc-d-0fee1234", "p2"
	svc := olderDatabase(t, api, spec, sibling, foreign)
	stored := func(id string) map[string]any { return api.apps[key(svc.cfg.ArgoNamespace, id)] }
	block := func() any { return dig(stored(spec.ID), "spec", "source", "helm", "valuesObject", "backup") }
	others := asJSON(t, stored(sibling.ID)) + asJSON(t, stored(foreign.ID))

	// Available, off, and nothing is written until the owner turns it on.
	api.ops = nil
	off := map[string]any{"policy": platformBackupPolicy, "enabled": false}
	rows, err := svc.SyncProvider("fixture", spec.ProjectID).List(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("sync: rows=%d, err=%v", len(rows), err)
	}
	for _, row := range rows {
		assertBackupProjectionPrivate(t, row.Data)
		if !reflect.DeepEqual(dig(row.Data, "database", "backup"), off) {
			t.Fatalf("an older database is not offered backups: %v", dig(row.Data, "database", "backup"))
		}
	}
	if svc.cfg.BackupPolicy() != off["policy"] {
		t.Fatal("the service and the database disagree on the policy")
	}
	if err := svc.TriggerProjectBackup(ctx, spec.ProjectID, spec.ID, "20261222-010203"); !errors.Is(err, ErrBackupOff) {
		t.Fatalf("a manual backup did not ask for backups to be turned on: %v", err)
	}
	if err := svc.SetBackup(ctx, spec.ProjectID, spec.ID, BackupSpec{Schedule: DefaultBackupSchedule}); !errors.Is(err, ErrBackupOff) {
		t.Fatalf("a schedule alone turned backups on: %v", err)
	}
	if err := svc.SetBackup(ctx, foreign.ProjectID, spec.ID, BackupSpec{Enabled: true}); !errors.Is(err, ErrBackupConflict) {
		t.Fatalf("another project reached the database: %v", err)
	}
	if len(api.ops) != 0 || fenceAdmitsStore(t, api, spec.ProjectID) {
		t.Fatalf("something was wired without the owner: %v", api.ops)
	}

	// Half done: the credentials are written, the patch is not. Trying again finishes it.
	on := BackupSpec{Enabled: true, Schedule: DefaultBackupSchedule}
	api.failApply = true
	if err := svc.SetBackup(ctx, spec.ProjectID, spec.ID, on); err == nil || block() != nil {
		t.Fatalf("a refused patch was reported as done, or changed the database: %v", err)
	}
	api.failApply = false
	if err := svc.SetBackup(ctx, spec.ProjectID, spec.ID, on); err != nil {
		t.Fatal(err)
	}
	fresh := BuildApplication(svc.cfg, spec, "svc", svc.cfg.ChartVersion, BuildValues(svc.cfg, spec))
	if got, want := asJSON(t, map[string]any{"b": block()}), asJSON(t, map[string]any{"b": dig(fresh, "spec", "source", "helm", "valuesObject", "backup")}); got != want {
		t.Fatalf("the block differs from a new database's:\n%s\n%s", got, want)
	}
	if !reflect.DeepEqual(dig(stored(spec.ID), "metadata", "annotations"), dig(fresh, "metadata", "annotations")) || !fenceAdmitsStore(t, api, spec.ProjectID) {
		t.Fatal("the marker is missing or the fence keeps the store out")
	}
	secret := api.secretData[key(NamespaceFor(spec.ProjectID), BackupSecretName(spec.ID))]
	if string(secret[BackupCredKeys.CNPGAccess]) != "cnpg-backup-p1" || string(secret[BackupCredKeys.CNPGSecret]) != "fixture-only-p1" {
		t.Fatal("the database does not hold its own project's credentials")
	}
	kinds := map[string]string{}
	for _, doc := range renderChart(t, dig(stored(spec.ID), "spec", "source", "helm", "valuesObject").(map[string]any)) {
		kinds[digStr(doc, "kind")] = asJSON(t, doc)
	}
	if !strings.Contains(kinds["Cluster"], `"isWALArchiver":true`) || !strings.Contains(kinds["ObjectStore"], "s3://cnpg-backups-p1/"+spec.ID) || !strings.Contains(kinds["ScheduledBackup"], `"immediate":true`) {
		t.Fatal("the chart does not archive to the project's bucket or takes no first backup")
	}

	// From here it is a wired database: the same request again and a manual run write the Application only.
	api.ops = nil
	if err := svc.SetBackup(ctx, spec.ProjectID, spec.ID, on); err != nil {
		t.Fatal(err)
	}
	if err := svc.TriggerProjectBackup(ctx, spec.ProjectID, spec.ID, "20261222-010203"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"app:" + spec.ID, "app:" + spec.ID}; !reflect.DeepEqual(api.ops, want) {
		t.Fatalf("a wired database was wired again: %v", api.ops)
	}
	if got := asJSON(t, stored(sibling.ID)) + asJSON(t, stored(foreign.ID)); got != others || fenceAdmitsStore(t, api, foreign.ProjectID) ||
		api.secretData[key(NamespaceFor(spec.ProjectID), BackupSecretName(sibling.ID))] != nil || api.secretData[key(NamespaceFor(foreign.ProjectID), BackupSecretName(foreign.ID))] != nil {
		t.Fatal("another database was touched")
	}
}

// Every engine the store takes is offered the same: turned on, an older database equals a new one of its engine.
func TestPlatformBackupTurnedOnEveryEngine(t *testing.T) {
	on := BackupSpec{Enabled: true}
	for _, item := range backupEngines {
		t.Run(item[0]+"/"+item[1], func(t *testing.T) {
			on.Schedule = defaultBackupSchedule(item[0])
			api, spec := newFakeAPI(), testSpec(item[0], item[1])
			svc := olderDatabase(t, api, spec)
			if block := syncedBackup(t, svc, spec); !reflect.DeepEqual(block, map[string]any{"policy": svc.cfg.BackupPolicy(), "enabled": false}) {
				t.Fatalf("not offered backups: %v", block)
			}
			if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, on); err != nil {
				t.Fatal(err)
			}
			got := api.apps[key(svc.cfg.ArgoNamespace, spec.ID)]
			want := BuildApplication(svc.cfg, spec, "svc", svc.cfg.ChartVersion, BuildValues(svc.cfg, spec))
			for _, path := range [][]string{{"metadata", "annotations"}, {"spec"}} {
				if g, w := asJSON(t, map[string]any{"v": dig(got, path...)}), asJSON(t, map[string]any{"v": dig(want, path...)}); g != w {
					t.Fatalf("%v differs from a new database's:\n%s\n%s", path, g, w)
				}
			}
			if api.secretData[key(NamespaceFor(spec.ProjectID), BackupSecretName(spec.ID))] == nil || !fenceAdmitsStore(t, api, spec.ProjectID) {
				t.Fatal("no credentials, or the fence keeps the store out")
			}
			if block := syncedBackup(t, svc, spec); block["policy"] != svc.cfg.BackupPolicy() || block["enabled"] != true {
				t.Fatalf("not reported as on: %v", block)
			}
		})
	}
	// An engine without a backup mechanism is never wired.
	api, spec := newFakeAPI(), testSpec(EngineOpenSearch, "3.3.0")
	svc := olderDatabase(t, api, spec)
	api.ops = nil
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, on); !errors.Is(err, ErrBackupConflict) || len(api.ops) != 0 {
		t.Fatalf("an engine without backups was wired: %v, %v", err, api.ops)
	}
}

// The restart that adds the sidecar brings postgresql and ferretdb to the provider's chart, whose first backup waits for
// that restart. The other engines keep their pin (a newer chart can restart them), and no pin goes back.
func TestPlatformBackupTurnOnChartPin(t *testing.T) {
	for _, tc := range []struct{ engine, version, pin, provider, want string }{
		{EnginePostgreSQL, "17", "0.5.3", "0.6.1", "0.6.1"},
		{EngineFerretDB, "2.7", "0.5.3", "0.6.1", "0.6.1"},
		{EnginePostgreSQL, "17", "0.6.2", "0.6.1", "0.6.2"},
		{EngineMariaDB, "11.8", "0.5.3", "0.6.1", "0.5.3"},
		{EngineMySQL, "8.4", "0.5.3", "0.6.1", "0.5.3"},
	} {
		api, spec := newFakeAPI(), testSpec(tc.engine, tc.version)
		svc := olderDatabase(t, api, spec)
		svc.cfg.ChartVersion = tc.provider
		pin := func() map[string]any {
			return dig(api.apps[key(svc.cfg.ArgoNamespace, spec.ID)], "spec", "source").(map[string]any)
		}
		pin()["targetRevision"] = tc.pin
		for range 2 { // turned on, then a schedule change of a wired database
			if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: DefaultBackupSchedule}); err != nil {
				t.Fatal(err)
			}
			if got := pin()["targetRevision"]; got != tc.want {
				t.Errorf("%s from %s with %s offered: %v, want %s", tc.engine, tc.pin, tc.provider, got, tc.want)
			}
			svc.cfg.ChartVersion = "0.9.0"
		}
	}
}

// Turning backups on never moves a database from another store and never wires another Application.
func TestPlatformBackupTurnOnRefusesOthers(t *testing.T) {
	for _, fault := range []string{"operator store", "disabled block", "null block", "unknown marker", "other engine", "other chart", "other version"} {
		t.Run(fault, func(t *testing.T) {
			api, spec := newFakeAPI(), testSpec(EnginePostgreSQL, "17")
			svc := olderDatabase(t, api, spec)
			app := api.apps[key(svc.cfg.ArgoNamespace, spec.ID)]
			values := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
			switch fault {
			case "operator store":
				operator := testConfig()
				operator.Backup = BackupConfig{Endpoint: "https://store.invalid", Bucket: "operator-bucket"}
				values["backup"] = BuildValues(operator, spec)["backup"]
			case "disabled block":
				values["backup"] = map[string]any{"enabled": false}
			case "null block":
				values["backup"] = nil
			case "unknown marker":
				dig(app, "metadata", "annotations").(map[string]any)[backupPolicyAnnotation] = "another-policy"
			case "other engine":
				values["engine"] = EngineMariaDB
			case "other chart":
				dig(app, "spec", "source").(map[string]any)["chart"] = "other"
			case "other version":
				values["engineVersion"] = "unknown"
			}
			if block := syncedBackup(t, svc, spec); block["policy"] != backupUnavailable || block["enabled"] != false {
				t.Fatalf("offered backups: %v", block)
			}
			before := asJSON(t, app)
			api.ops = nil
			for _, err := range []error{
				svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: DefaultBackupSchedule}),
				svc.TriggerProjectBackup(t.Context(), spec.ProjectID, spec.ID, "20261222-010203"),
			} {
				if !errors.Is(err, ErrBackupConflict) {
					t.Fatalf("not refused: %v", err)
				}
			}
			if len(api.ops) != 0 || asJSON(t, api.apps[key(svc.cfg.ArgoNamespace, spec.ID)]) != before {
				t.Fatalf("a refused request wrote: %v", api.ops)
			}
		})
	}
}

// A provider that offers other engines keeps working when the platform's
// backup block arrives; the store takes every engine that has backups.
func TestPlatformBackupMixedProvider(t *testing.T) {
	cfg, api := platformRetentionFixture(), newFakeAPI()
	if err := cfg.Validate(); err != nil || cfg.BackupPolicy() != platformBackupPolicy {
		t.Fatalf("another engine disabled the provider: policy=%q err=%v", cfg.BackupPolicy(), err)
	}
	svc := NewWithAPI(api, cfg, "svc")
	for _, tc := range []struct {
		engine, version, id string
		backed              bool
	}{{EnginePostgreSQL, "17", "pc-d-0000000a", true}, {EngineMariaDB, "11.8", "pc-d-0000000b", true}, {EngineOpenSearch, "3.3.0", "pc-d-0000000d", false}} {
		spec := testSpec(tc.engine, tc.version)
		spec.ID = tc.id
		if _, err := svc.CreateDatabase(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		app := api.apps[key(cfg.ArgoNamespace, spec.ID)]
		_, secret := api.secretData[key(NamespaceFor(spec.ProjectID), BackupSecretName(spec.ID))]
		if wired := dig(app, "spec", "source", "helm", "valuesObject", "backup") != nil; wired != tc.backed || secret != tc.backed {
			t.Errorf("%s: backup block %v, credentials %v, want %v", tc.engine, wired, secret, tc.backed)
		}
		spec.ID, spec.RestoreFrom = "pc-d-0000000c", &RestoreSource{SourceID: tc.id}
		if err := spec.Validate(cfg); (err == nil) != tc.backed {
			t.Errorf("%s: restore from the platform store: %v", tc.engine, err)
		}
	}
}
