package dbaas

import (
	"cmp"
	"errors"
	"maps"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// newPostgresImages are the images of a NEW database, frozenPostgresImages those of a database made before
// postgresql.osBase. The frozen strings are byte for byte what charts 0.5.1 to 0.5.3 render: CloudNativePG restarts a
// database for a changed name, and another Debian release can break its indexes on text.
var (
	newPostgresImages = map[string]string{
		"15": "ghcr.io/cloudnative-pg/postgresql:15.20-standard-trixie@sha256:d49d3aeeefb86de3a8ea68362122ba9f678922a341d310aedd7738a53077c22e",
		"16": "ghcr.io/cloudnative-pg/postgresql:16.16-standard-trixie@sha256:d113a4d06ea216c8a52a971f538f73008a94c5ddcc717617c5496b3ea6501264",
		"17": "ghcr.io/cloudnative-pg/postgresql:17.12-standard-trixie@sha256:dc2d793bc3dcadc6b956ebe666f0f16e56e8112feda6d3940b9f7d6f37cd7e8b",
		"18": "ghcr.io/cloudnative-pg/postgresql:18.7-standard-trixie@sha256:098d55e73d851849dc7eb0cc4d7f2c93c33c57696bcccccedbde746641e21b54",
	}
	frozenPostgresImages = map[string]string{
		"14": "ghcr.io/cloudnative-pg/postgresql:14.23",
		"15": "ghcr.io/cloudnative-pg/postgresql:15.19",
		"16": "ghcr.io/cloudnative-pg/postgresql:16.15",
		"17": "ghcr.io/cloudnative-pg/postgresql:17.11",
		"18": "ghcr.io/cloudnative-pg/postgresql:18.6",
	}
)

// postgresCluster renders the real chart and returns its one CNPG Cluster and the kinds beside it. The render must
// happen in CI, not silently skip there (renderChart skips without Helm).
func postgresCluster(t *testing.T, values map[string]any) (map[string]any, map[string]bool) {
	t.Helper()
	if os.Getenv("CI") != "" {
		if _, err := exec.LookPath("helm"); err != nil {
			t.Fatalf("PostgreSQL chart image checks require Helm in CI: %v", err)
		}
	}
	var cluster map[string]any
	names := map[string]bool{}
	for _, doc := range renderChart(t, values) {
		names[digStr(doc, "kind")+"/"+digStr(doc, "metadata", "name")] = true
		if doc["apiVersion"] == "postgresql.cnpg.io/v1" && doc["kind"] == "Cluster" {
			if cluster != nil {
				t.Fatal("more than one CNPG Cluster rendered")
			}
			cluster = doc
		}
	}
	if cluster == nil {
		t.Fatal("no CNPG Cluster rendered")
	}
	return cluster, names
}

// postgresTestConfig is a provider on the given chart, with a backup store and a catalog of 17 and 18.
func postgresTestConfig(chartVersion string) Config {
	cfg := platformRetentionFixture()
	cfg.ChartVersion = chartVersion
	return cfg
}

// applyLive stores an Application the way the API server answers it: a change on a platform-managed provider needs its
// uid and resourceVersion.
func applyLive(t *testing.T, api *fakeAPI, app map[string]any) {
	t.Helper()
	if err := api.ApplyApplication(t.Context(), app); err != nil {
		t.Fatal(err)
	}
	markLive(api, digStr(app, "metadata", "name"))
}

func markLive(api *fakeAPI, id string) {
	meta := api.apps[key("argocd", id)]["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"] = "fixture-id", "opaque-rv"
}

func TestPostgreSQLPatchImages(t *testing.T) {
	for major, image := range newPostgresImages {
		t.Run("new "+major, func(t *testing.T) {
			values := BuildValues(postgresTestConfig("0.6.0"), testSpec(EnginePostgreSQL, major))
			if values["engineVersion"] != major {
				t.Fatalf("engineVersion = %v, want the major %q", values["engineVersion"], major)
			}
			cluster, _ := postgresCluster(t, values)
			if got := digStr(cluster, "spec", "imageName"); got != image {
				t.Errorf("imageName = %q, want %q", got, image)
			}
		})
	}
	for major, image := range frozenPostgresImages {
		t.Run("existing "+major, func(t *testing.T) {
			// What a provider on the released chart wrote, now rendered by this chart: a bump-chart.
			values := BuildValues(postgresTestConfig("0.5.3"), testSpec(EnginePostgreSQL, major))
			if _, has := values["postgresql"]; has {
				t.Fatal("a chart that does not read osBase got it: its next bump would move the database")
			}
			cluster, names := postgresCluster(t, values)
			if got := digStr(cluster, "spec", "imageName"); got != image {
				t.Errorf("imageName = %q, want the unchanged %q", got, image)
			}
			if id := testSpec(EnginePostgreSQL, major).ID; !names["ObjectStore/"+id+"-store"] || !names["ScheduledBackup/"+id+"-schedule"] ||
				!strings.Contains(asJSON(t, dig(cluster, "spec", "plugins")), `"isWALArchiver":true`) {
				t.Errorf("the database lost its backups: %v", names)
			}
		})
	}
}

// A base the chart does not know, or a version it has no image for on that base, must fail the render, never fall back
// to the other Debian release.
func TestPostgreSQLUnknownBaseFailsTheRender(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	for base, version := range map[string]string{"trixie": "14", "bookworm": "17"} {
		out, err := exec.Command(helm, "template", "t", chartDir, "-f", chartDir+"/examples/values-postgresql.yaml",
			"--set-string", "engineVersion="+version, "--set", "postgresql.osBase="+base).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "postgresql") {
			t.Errorf("PostgreSQL %s on %s rendered: %v", version, base, err)
		}
	}
}

func TestChartReadsOSBase(t *testing.T) {
	for v, want := range map[string]bool{"0.6.0": true, "v0.6.0": true, "0.6.0-rc.1": true, "0.10.0": true, "1.0.0": true,
		"0.5.3": false, "0.5.99": false, "": false, "older-pin": false} {
		if chartReadsOSBase(v) != want {
			t.Errorf("chartReadsOSBase(%q) = %t", v, !want)
		}
	}
}

func TestRetiredPostgresIsRefusedForANewDatabase(t *testing.T) {
	api := newFakeAPI()
	cfg := postgresTestConfig("0.6.0")
	cfg.Engines[EnginePostgreSQL] = EngineOffer{Versions: []string{"14", "17"}, Default: "14", Replicas: []int{1}} // an old catalog
	if _, err := NewWithAPI(api, cfg, "svc").CreateDatabase(t.Context(), testSpec(EnginePostgreSQL, "14")); !errors.Is(err, ErrVersionRetired) {
		t.Fatalf("a new PostgreSQL 14 database: %v, want ErrVersionRetired", err)
	}
	if len(api.ops) != 0 {
		t.Errorf("a refused create wrote %v", api.ops)
	}
	if err := testSpec(EnginePostgreSQL, "17").Validate(cfg); err != nil {
		t.Errorf("a supported version was refused: %v", err)
	}
}

// An existing PostgreSQL 14 database keeps its schedule, its manual backups and its restore, on a provider whose
// catalog no longer lists 14, and keeps its image through a chart bump. The same with the backup marker of a database
// made before the platform store took other engines.
func TestRetiredPostgresStaysBackedUpAndRestorable(t *testing.T) {
	for _, marker := range []string{platformBackupPolicy, legacyPlatformBackupPolicy} {
		t.Run(marker, func(t *testing.T) { retiredPostgresStaysBackedUp(t, marker) })
	}
}

func retiredPostgresStaysBackedUp(t *testing.T, marker string) {
	ctx, api, cfg := t.Context(), newFakeAPI(), postgresTestConfig("0.6.0")
	source := testSpec(EnginePostgreSQL, "14")
	source.ID = "pc-d-00000014"
	old := postgresTestConfig("0.5.3")
	made := BuildApplication(old, source, "svc", "", BuildValues(old, source))
	made["metadata"].(map[string]any)["annotations"].(map[string]any)[backupPolicyAnnotation] = marker
	applyLive(t, api, made)
	svc := NewWithAPI(api, cfg, "svc")
	if err := svc.SetBackup(ctx, source.ProjectID, source.ID, BackupSpec{Enabled: true, Schedule: "0 3 * * *", RetentionDays: 14}); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	if err := svc.TriggerProjectBackup(ctx, source.ProjectID, source.ID, "20261222-010203"); err != nil {
		t.Fatalf("back up now: %v", err)
	}
	if err := svc.SetChartVersion(ctx, source.ID, "0.6.0"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	app, _ := api.GetApplication(ctx, cfg.ArgoNamespace, source.ID)
	cluster, names := postgresCluster(t, dig(app, "spec", "source", "helm", "valuesObject").(map[string]any))
	if got := digStr(cluster, "spec", "imageName"); got != frozenPostgresImages["14"] {
		t.Errorf("after the bump imageName = %q", got)
	}
	if !names["Backup/"+source.ID+"-ondemand-20261222-010203"] {
		t.Errorf("the manual backup is not rendered: %v", names)
	}

	target := testSpec(EnginePostgreSQL, "14")
	target.RestoreFrom = &RestoreSource{SourceID: source.ID, TargetTime: "2026-12-20T09:30:00Z"}
	live, _ := api.GetApplication(ctx, cfg.ArgoNamespace, source.ID)
	live["status"] = map[string]any{"sync": map[string]any{"status": "Synced", "comparedTo": map[string]any{
		"source": dig(live, "spec", "source"), "destination": dig(live, "spec", "destination")}}}
	if ok, err := NewWithAPI(&restoreReadAPI{app: live}, cfg, "svc").CheckRestoreSource(ctx, "svc", target, ""); err != nil || !ok {
		t.Fatalf("the source was not accepted: %t, %v", ok, err)
	}
	if _, err := svc.CreateDatabase(ctx, target); err != nil {
		t.Fatalf("restore: %v", err)
	}
	app, _ = api.GetApplication(ctx, cfg.ArgoNamespace, target.ID)
	cluster, _ = postgresCluster(t, dig(app, "spec", "source", "helm", "valuesObject").(map[string]any))
	if got := digStr(cluster, "spec", "imageName"); got != frozenPostgresImages["14"] {
		t.Errorf("restored imageName = %q", got)
	}
	if digStr(cluster, "spec", "bootstrap", "recovery", "recoveryTarget", "targetTime") != target.RestoreFrom.TargetTime {
		t.Errorf("the restored database does not recover to the asked time: %v", dig(cluster, "spec", "bootstrap"))
	}
}

// A restore is a physical copy, so it must open on the Debian release that wrote the source.
func TestPostgresRestoreKeepsTheSourceBase(t *testing.T) {
	ctx, cfg := t.Context(), postgresTestConfig("0.6.0")
	for _, tc := range []struct{ name, sourceChart, image string }{
		{"debian 11 source", "0.5.3", frozenPostgresImages["17"]},
		{"debian 13 source", "0.6.0", newPostgresImages["17"]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI()
			was := postgresTestConfig(tc.sourceChart)
			source := testSpec(EnginePostgreSQL, "17")
			source.ID = "pc-d-00000001"
			if err := api.ApplyApplication(ctx, BuildApplication(was, source, "svc", "", BuildValues(was, source))); err != nil {
				t.Fatal(err)
			}
			target := testSpec(EnginePostgreSQL, "17")
			// A caller cannot choose the base.
			target.RestoreFrom = &RestoreSource{SourceID: source.ID, OSBase: "bookworm"}
			if _, err := NewWithAPI(api, cfg, "svc").CreateDatabase(ctx, target); err != nil {
				t.Fatal(err)
			}
			app, _ := api.GetApplication(ctx, cfg.ArgoNamespace, target.ID)
			cluster, _ := postgresCluster(t, dig(app, "spec", "source", "helm", "valuesObject").(map[string]any))
			if got := digStr(cluster, "spec", "imageName"); got != tc.image {
				t.Errorf("imageName = %q, want %q", got, tc.image)
			}

			// The provider pinned back to a chart without Debian 13 images.
			api.ops = nil
			target.ID = "pc-d-00000003"
			_, err := NewWithAPI(api, postgresTestConfig("0.5.3"), "svc").CreateDatabase(ctx, target)
			if refused := err != nil; refused != (tc.sourceChart == "0.6.0") || refused && len(api.ops) != 0 {
				t.Errorf("restore on the older chart: %v, wrote %v", err, api.ops)
			}
		})
	}

	// No source, no answer: nothing is written.
	api := newFakeAPI()
	target := testSpec(EnginePostgreSQL, "17")
	target.RestoreFrom = &RestoreSource{SourceID: "pc-d-00000001"}
	if _, err := NewWithAPI(api, cfg, "svc").CreateDatabase(ctx, target); err == nil || len(api.ops) != 0 {
		t.Errorf("restore from a missing source: %v, wrote %v", err, api.ops)
	}
}

// CloudNativePG recovers with the larger max_connections of the base backup and the new Cluster, and PostgreSQL pauses
// for good at a log record that asks for more. So the copy gets the source's value: the last one set, not the highest
// one the log may hold. The pause itself needs a real PostgreSQL and is not covered here.
func TestPostgresRestoreCarriesMaxConnections(t *testing.T) {
	ctx := t.Context()
	raised := map[string]string{"max_connections": "110"}
	for _, tc := range []struct {
		name, chart, targetTime string
		sourceChart             string // "" is chart
		replicas                int    // 0 is 1
		set                     []map[string]string
		stored                  any // put into the live values, for what SET_PARAMETERS refuses today
		want                    any
	}{
		{name: "never set", chart: "0.6.0"},
		{name: "never set older chart", chart: "0.5.3"},
		{name: "raised", chart: "0.6.0", set: []map[string]string{raised}, want: "110"},
		{name: "raised older chart", chart: "0.5.3", set: []map[string]string{raised}, want: "110"},
		{name: "raised to an earlier time", chart: "0.6.0", targetTime: "2026-12-20T09:30:00Z", set: []map[string]string{raised}, want: "110"},
		{name: "raised then lowered", chart: "0.6.0", set: []map[string]string{{"max_connections": "200"}, raised}, want: "110"},
		{name: "raised then cleared", chart: "0.6.0", set: []map[string]string{raised, {}}},
		{name: "the highest value into 1 GiB", chart: "0.6.0", set: []map[string]string{{"max_connections": "5000"}}, want: "5000"},
		{name: "only settings recovery does not compare", chart: "0.6.0", set: []map[string]string{{"shared_buffers": "1GB", "autovacuum_max_workers": "5"}}},
		{name: "below the default", chart: "0.6.0", set: []map[string]string{{"max_connections": "50"}}, want: "100"},
		{name: "below the default cleared and set again", chart: "0.6.0", set: []map[string]string{{"max_connections": "50"}, {}, {"max_connections": "50"}}, want: "100"},
		{name: "at the default", chart: "0.6.0", set: []map[string]string{{"max_connections": "100"}}, want: "100"},
		{name: "just above the default", chart: "0.6.0", set: []map[string]string{{"max_connections": "101"}}, want: "101"},
		{name: "among other settings", chart: "0.6.0", set: []map[string]string{{"max_connections": "110", "shared_buffers": "1GB"}}, want: "110"},
		{name: "raised on an older chart into three instances", chart: "0.6.0", sourceChart: "0.5.3", replicas: 3, set: []map[string]string{raised}, want: "110"},
		{name: "stored 200.0", chart: "0.6.0", stored: "200.0", want: "200"},
		{name: "stored 2e2", chart: "0.6.0", stored: "2e2", want: "200"},
		{name: "stored 150.5", chart: "0.6.0", stored: "150.5", want: "151"},
		{name: "stored 50.0", chart: "0.6.0", stored: "50.0", want: "100"},
		{name: "stored with spaces", chart: "0.6.0", stored: " 200 ", want: "200"},
		{name: "stored above the limit of the product", chart: "0.6.0", stored: "9000", want: "9000"},
		{name: "stored abc", chart: "0.6.0", stored: "abc"},
		{name: "stored empty", chart: "0.6.0", stored: ""},
		{name: "stored NaN", chart: "0.6.0", stored: "NaN"},
		{name: "stored above the limit of PostgreSQL", chart: "0.6.0", stored: "262144"},
		{name: "stored beyond int", chart: "0.6.0", stored: "99999999999999999999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, cfg := newFakeAPI(), postgresTestConfig(tc.chart)
			svc := NewWithAPI(api, cfg, "svc")
			source := testSpec(EnginePostgreSQL, "17")
			source.ID = "pc-d-00000001"
			was := postgresTestConfig(cmp.Or(tc.sourceChart, tc.chart))
			applyLive(t, api, BuildApplication(was, source, "svc", "", BuildValues(was, source)))
			for _, params := range tc.set {
				markApplied(api, source.ID)
				if err := svc.SetParameters(ctx, source.ID, EnginePostgreSQL, params); err != nil {
					t.Fatal(err)
				}
			}
			if tc.stored != nil {
				appValues(api.apps[key(cfg.ArgoNamespace, source.ID)])["postgresql"].(map[string]any)["parameters"] = map[string]any{"max_connections": tc.stored}
			}
			target := testSpec(EnginePostgreSQL, "17")
			target.MemoryGiB, target.Replicas = 1, cmp.Or(tc.replicas, 1)
			// A caller cannot choose the value.
			target.RestoreFrom = &RestoreSource{SourceID: source.ID, TargetTime: tc.targetTime, MaxConnections: "9"}
			if _, err := svc.CreateDatabase(ctx, target); err != nil {
				t.Fatal(err)
			}
			values := appValues(api.apps[key(cfg.ArgoNamespace, target.ID)])
			want := map[string]any{}
			if was.ChartVersion == "0.6.0" {
				want["osBase"] = PostgresOSBase
			}
			if tc.want != nil {
				want["parameters"] = map[string]any{"max_connections": tc.want}
			}
			if got, _ := values["postgresql"].(map[string]any); len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
				t.Errorf("values.postgresql = %v, want %v", got, want)
			}
			cluster, _ := postgresCluster(t, values)
			if got := dig(cluster, "spec", "postgresql", "parameters", "max_connections"); got != tc.want {
				t.Errorf("the Cluster has max_connections %v, want %v", got, tc.want)
			}
			pg, _ := dig(cluster, "spec", "postgresql").(map[string]any)
			params, _ := pg["parameters"].(map[string]any)
			// The chart's own, from 0.6.3 on.
			maps.DeleteFunc(params, func(k string, _ any) bool { return strings.HasPrefix(k, "tcp_keepalives_") })
			if len(params) == 0 {
				delete(pg, "parameters")
			}
			if tc.want == nil && len(pg) > 0 {
				t.Errorf("the Cluster has settings nobody chose: %v", pg)
			}
			if got := digStr(cluster, "spec", "bootstrap", "recovery", "recoveryTarget", "targetTime"); got != tc.targetTime {
				t.Errorf("targetTime = %q, want %q", got, tc.targetTime)
			}
		})
	}

	t.Run("source cannot be read", func(t *testing.T) {
		target := testSpec(EnginePostgreSQL, "17")
		target.RestoreFrom = &RestoreSource{SourceID: "pc-d-00000001"}
		// A write would panic.
		api := &restoreReadAPI{err: errors.New("the API server does not answer")}
		if _, err := NewWithAPI(api, postgresTestConfig("0.6.0"), "svc").CreateDatabase(ctx, target); !errors.Is(err, api.err) {
			t.Errorf("restore: %v, want the read error", err)
		}
	})

	// MariaDB and MySQL restore no PostgreSQL log, and FerretDB offers no settings.
	for engine, version := range map[string]string{EngineMariaDB: "11.8", EngineMySQL: "8.4", EngineFerretDB: "2.7"} {
		t.Run(engine, func(t *testing.T) {
			api, cfg := newFakeAPI(), postgresTestConfig("0.6.0")
			source := testSpec(engine, version)
			source.ID = "pc-d-00000001"
			values := BuildValues(cfg, source)
			if values["postgresql"] != nil {
				t.Errorf("a new database got PostgreSQL settings: %v", values["postgresql"])
			}
			values[engine] = map[string]any{"parameters": map[string]any{"max_connections": "300"}}
			applyLive(t, api, BuildApplication(cfg, source, "svc", "", values))
			target := testSpec(engine, version)
			target.RestoreFrom = &RestoreSource{SourceID: source.ID}
			if engine == EngineMySQL {
				target.RestoreFrom.BackupName = "chosen"
			}
			if _, err := NewWithAPI(api, cfg, "svc").CreateDatabase(ctx, target); err != nil {
				t.Fatal(err)
			}
			got := appValues(api.apps[key(cfg.ArgoNamespace, target.ID)])
			if got[engine] != nil || got["postgresql"] != nil {
				t.Errorf("the copy got settings: %v, %v", got[engine], got["postgresql"])
			}
		})
	}
}

// Day-2 changes keep the base, and a database on Debian 13 cannot go back to a chart that has Debian 11 images only.
func TestPostgresBaseSurvivesChanges(t *testing.T) {
	ctx, api, cfg := t.Context(), newFakeAPI(), postgresTestConfig("0.6.0")
	svc := NewWithAPI(api, cfg, "svc")
	spec := testSpec(EnginePostgreSQL, "17")
	if _, err := svc.CreateDatabase(ctx, spec); err != nil {
		t.Fatal(err)
	}
	markLive(api, spec.ID)
	markApplied(api, spec.ID)
	if err := svc.SetParameters(ctx, spec.ID, EnginePostgreSQL, map[string]string{"max_connections": "200"}); err != nil {
		t.Fatal(err)
	}
	var refused *httpx.HTTPError
	if err := svc.SetChartVersion(ctx, spec.ID, "0.5.3"); !errors.As(err, &refused) || refused.Status != 409 {
		t.Errorf("chart 0.5.3 on a Debian 13 database: %v, want 409", err)
	}
	app, _ := api.GetApplication(ctx, cfg.ArgoNamespace, spec.ID)
	cluster, _ := postgresCluster(t, dig(app, "spec", "source", "helm", "valuesObject").(map[string]any))
	if got := digStr(cluster, "spec", "imageName"); got != newPostgresImages["17"] || digStr(app, "spec", "source", "targetRevision") != "0.6.0" {
		t.Errorf("imageName = %q on chart %q", got, digStr(app, "spec", "source", "targetRevision"))
	}
}

func TestPostgresNotice(t *testing.T) {
	app := func(engine, version, chart string) map[string]any {
		cfg := testConfig()
		cfg.ChartVersion = chart
		spec := testSpec(engine, version)
		return BuildApplication(cfg, spec, "svc", "", BuildValues(cfg, spec))
	}
	for _, tc := range []struct{ name, engine, version, chart, provider, want string }{
		{"new", EnginePostgreSQL, "17", "0.6.0", "0.6.0", ""},
		{"old image", EnginePostgreSQL, "17", "0.5.3", "0.6.0", "older system image"},
		{"old image, nothing newer to offer", EnginePostgreSQL, "17", "0.5.3", "0.5.3", ""},
		{"retired", EnginePostgreSQL, "14", "0.5.3", "0.5.3", "PostgreSQL 14 is out of support"},
		{"another engine", EngineMariaDB, "11.8", "0.5.3", "0.6.0", ""},
	} {
		if got := postgresNotice(app(tc.engine, tc.version, tc.chart), tc.provider); (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// The customer's row and the operator's pin list both carry it.
	api := newFakeAPI()
	old := app(EnginePostgreSQL, "17", "0.5.3")
	if err := api.ApplyApplication(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.ChartVersion = "0.6.0"
	svc := NewWithAPI(api, cfg, "svc")
	pins, err := svc.ListDatabasePins(t.Context())
	if err != nil || len(pins) != 1 || pins[0].Notice == "" {
		t.Errorf("pins = %+v, %v", pins, err)
	}
	if digStr(databaseData(old, &databaseSource{svc: svc}), "database", "notice") == "" {
		t.Error("the database row has no notice")
	}
}

// The portal's own database moves to Debian 13 with the app chart, which ArgoCD renders without a look at the live
// Cluster. That is safe only while the chart leaves the locale to CloudNativePG, whose default is the C collation:
// byte order, the same on every Debian release.
func TestPortalDatabaseImage(t *testing.T) {
	const chart = "../../../deploy/charts/proxcloud/"
	raw, err := os.ReadFile(chart + "values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if got := digStr(values, "cnpg", "imageName"); got != newPostgresImages["18"] {
		t.Errorf("cnpg.imageName = %q, want %q", got, newPostgresImages["18"])
	}
	raw, err = os.ReadFile(chart + "templates/cnpg/cluster.yaml")
	if err != nil {
		t.Fatal(err)
	}
	initdb := strings.Split(strings.SplitN(string(raw), "initdb:\n", 2)[1], "\n  storage:")[0]
	var keys []string
	for _, line := range strings.Split(strings.TrimRight(initdb, "\n"), "\n") {
		if strings.HasPrefix(line, "      ") && !strings.HasPrefix(line, "       ") {
			keys = append(keys, strings.SplitN(strings.TrimSpace(line), ":", 2)[0])
		}
	}
	if want := []string{"database", "owner", "secret"}; !reflect.DeepEqual(keys, want) || strings.Contains(strings.ToLower(string(raw)), "locale") {
		t.Errorf("initdb sets %v, want %v and no locale", keys, want)
	}
}
