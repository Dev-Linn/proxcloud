package dbaas

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Chart render checks: BuildValues feeds the REAL database-cluster chart through `helm template`,
// so the values contract (values.go) and the templates cannot drift apart unnoticed. Skipped when
// helm is not installed (CI runners have it).

const chartDir = "../../../deploy/charts/database-cluster"

// renderChart templates the chart with the given values and returns every rendered object.
func renderChart(t *testing.T, values map[string]any) []map[string]any {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	raw, err := yaml.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	vf := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(vf, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd := exec.Command(helm, "template", "t", chartDir, "-f", vf)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr.String())
	}
	var docs []map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(out))
	for {
		var d map[string]any
		if err := dec.Decode(&d); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decode rendered chart: %v", err)
		}
		if len(d) > 0 {
			docs = append(docs, d)
		}
	}
	return docs
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// chartVersion per engine: the oldest tag the chart's image map knows for it.
var chartVersion = map[string]string{
	EnginePostgreSQL: "17", EngineMySQL: "8.4", EngineMariaDB: "11.4", EngineValkey: "9.0",
	EngineFerretDB: "2.5", EngineOpenSearch: "3.3.0", EngineKafka: "4.3.0",
}

// podKind is the rendered object whose pods are the database's replicas, per engine.
var podKind = map[string]string{
	EnginePostgreSQL: "Cluster", EngineMySQL: "PerconaServerMySQL", EngineMariaDB: "MariaDB",
	EngineValkey: "ValkeyCluster", EngineFerretDB: "Cluster", EngineOpenSearch: "OpenSearchCluster",
	EngineKafka: "KafkaNodePool",
}

func chartSpec(engine string, replicas int) DatabaseSpec {
	s := testSpec(engine, chartVersion[engine])
	s.Replicas = replicas
	return s
}

// TestChartZoneSpread pins the hard zone anti-affinity of every engine's replicas: present with
// instances > 1 on scheduling.zoneKey (default topology.kubernetes.io/zone, overridable for a
// single-node site), absent on a single instance.
func TestChartZoneSpread(t *testing.T) {
	for engine := range podKind {
		t.Run(engine, func(t *testing.T) {
			find := func(docs []map[string]any) map[string]any {
				for _, d := range docs {
					if d["kind"] == podKind[engine] {
						return d
					}
				}
				t.Fatalf("no %s rendered", podKind[engine])
				return nil
			}
			// instances 3, chart default key and strictness.
			doc := asJSON(t, find(renderChart(t, BuildValues(testConfig(), chartSpec(engine, 3)))))
			if !strings.Contains(doc, `"topologyKey":"topology.kubernetes.io/zone"`) {
				t.Errorf("replicas must spread across topology.kubernetes.io/zone: %s", doc)
			}
			if engine == EnginePostgreSQL || engine == EngineFerretDB {
				if !strings.Contains(doc, `"podAntiAffinityType":"required"`) || !strings.Contains(doc, `"enablePodAntiAffinity":true`) {
					t.Errorf("CNPG anti-affinity must be required: %s", doc)
				}
			} else if !strings.Contains(doc, `"requiredDuringSchedulingIgnoredDuringExecution"`) {
				t.Errorf("anti-affinity must be a hard rule: %s", doc)
			}
			// One instance: nothing to spread.
			doc = asJSON(t, find(renderChart(t, BuildValues(testConfig(), chartSpec(engine, 1)))))
			if strings.Contains(doc, "topologyKey") {
				t.Errorf("a single instance must not carry an anti-affinity: %s", doc)
			}
			// A single-node site overrides the key.
			cfg := testConfig()
			cfg.ZoneKey = "kubernetes.io/hostname"
			doc = asJSON(t, find(renderChart(t, BuildValues(cfg, chartSpec(engine, 3)))))
			if !strings.Contains(doc, `"topologyKey":"kubernetes.io/hostname"`) || strings.Contains(doc, "topology.kubernetes.io/zone") {
				t.Errorf("zoneKey override not honoured: %s", doc)
			}
		})
	}
}

// TestChartAddressPoolOnEveryLB pins the MetalLB pool annotation on EVERY tenant-facing
// LoadBalancer Service — chart-owned (<id>-lb, <id>-ro-lb, <id>-dash-lb) and Strimzi's
// (bootstrap + per-broker, through the listener annotations) — and that no other placement
// annotation is rendered.
func TestChartAddressPoolOnEveryLB(t *testing.T) {
	const pool = "metallb.universe.tf/address-pool"
	cfg := testConfig()
	cfg.LBAddressPool = "dbaas-services"
	for _, tc := range []struct {
		name    string
		engine  string
		mutate  func(*DatabaseSpec)
		wantLBs []string // chart-owned LoadBalancer Services expected
	}{
		{"postgresql", EnginePostgreSQL, nil, []string{"-lb"}},
		{"postgresql read endpoint", EnginePostgreSQL, func(s *DatabaseSpec) { s.ReadEndpoint = true }, []string{"-lb", "-ro-lb"}},
		{"mysql", EngineMySQL, nil, []string{"-lb"}},
		{"mariadb", EngineMariaDB, nil, []string{"-lb"}},
		{"valkey", EngineValkey, nil, []string{"-lb"}},
		{"ferretdb", EngineFerretDB, nil, []string{"-lb"}},
		{"opensearch", EngineOpenSearch, nil, []string{"-lb"}},
		{"opensearch dashboards", EngineOpenSearch, func(s *DatabaseSpec) { s.DashboardsEnabled = true }, []string{"-lb", "-dash-lb"}},
		{"kafka", EngineKafka, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := chartSpec(tc.engine, 3)
			if tc.mutate != nil {
				tc.mutate(&spec)
			}
			docs := renderChart(t, BuildValues(cfg, spec))
			seen := map[string]bool{}
			for _, d := range docs {
				if d["kind"] == "Service" && digStr(d, "spec", "type") == "LoadBalancer" {
					name := digStr(d, "metadata", "name")
					seen[strings.TrimPrefix(name, spec.ID)] = true
					if digStr(d, "metadata", "annotations", pool) != "dbaas-services" {
						t.Errorf("Service %s lacks the address-pool annotation", name)
					}
					// The pool (and the display name) are the ONLY annotations: nothing places
					// the endpoint on a tenant network.
					annotations, _ := dig(d, "metadata", "annotations").(map[string]any)
					for k := range annotations {
						if k != pool && k != "proxcloud.io/display-name" {
							t.Errorf("Service %s carries an unexpected annotation %q", name, k)
						}
					}
				}
				if d["kind"] == "Kafka" {
					listeners, _ := dig(d, "spec", "kafka", "listeners").([]any)
					for _, l := range listeners {
						lm, _ := l.(map[string]any)
						if lm["type"] != "loadbalancer" {
							continue
						}
						if digStr(lm, "configuration", "bootstrap", "annotations", pool) != "dbaas-services" {
							t.Errorf("kafka bootstrap LB lacks the address-pool annotation")
						}
						brokers, _ := dig(lm, "configuration", "brokers").([]any)
						if len(brokers) != 3 {
							t.Errorf("kafka brokers = %d, want 3", len(brokers))
						}
						for _, b := range brokers {
							bm, _ := b.(map[string]any)
							if digStr(bm, "annotations", pool) != "dbaas-services" {
								t.Errorf("kafka broker %v LB lacks the address-pool annotation", bm["broker"])
							}
						}
					}
				}
			}
			for _, want := range tc.wantLBs {
				if !seen[want] {
					t.Errorf("Service %s%s not rendered (saw %v)", spec.ID, want, seen)
				}
			}
			if len(seen) != len(tc.wantLBs) {
				t.Errorf("LoadBalancer Services = %v, want %v", seen, tc.wantLBs)
			}
		})
	}
	// No pool configured → no annotation at all (MetalLB then uses any auto-assign pool).
	for _, d := range renderChart(t, BuildValues(testConfig(), chartSpec(EnginePostgreSQL, 1))) {
		if d["kind"] == "Service" && digStr(d, "metadata", "annotations", pool) != "" {
			t.Errorf("unset pool must not render an annotation")
		}
	}
}

// TestChartBackupAndRestore renders the postgresql backup + recovery shape the live drill uses: a
// plain-http S3 endpoint through the barman-cloud plugin ObjectStore, the WAL archiver wired on
// the Cluster, and a recovery bootstrap that reads the SOURCE's folder from a separate store.
func TestChartBackupAndRestore(t *testing.T) {
	cfg := testConfig()
	cfg.Backup = BackupConfig{Endpoint: "http://s3.example.com:9000", Bucket: "dbaas-backups", Prefix: "backups", Region: "us-east-1", PathStyle: true, AccessKey: "a", SecretKey: "s"}
	spec := chartSpec(EnginePostgreSQL, 3)
	spec.RestoreFrom = &RestoreSource{SourceID: "pc-d-0abc1234", TargetTime: "2026-11-01T09:30:00Z"}
	docs := renderChart(t, BuildValues(cfg, spec))

	byKindName := map[string]map[string]any{}
	for _, d := range docs {
		byKindName[asJSON(t, d["kind"])+"/"+digStr(d, "metadata", "name")] = d
	}
	store := byKindName[`"ObjectStore"/`+spec.ID+"-store"]
	if store == nil {
		t.Fatalf("no backup ObjectStore rendered")
	}
	if got := digStr(store, "spec", "configuration", "endpointURL"); got != "http://s3.example.com:9000" {
		t.Errorf("endpointURL = %q (plain http must pass through untouched)", got)
	}
	if got := digStr(store, "spec", "configuration", "destinationPath"); got != "s3://dbaas-backups/backups/"+spec.ID {
		t.Errorf("destinationPath = %q", got)
	}
	if got := digStr(store, "spec", "configuration", "s3Credentials", "accessKeyId", "name"); got != BackupSecretName(spec.ID) {
		t.Errorf("credentials secret = %q, want %q", got, BackupSecretName(spec.ID))
	}
	restoreStore := byKindName[`"ObjectStore"/`+spec.ID+"-restore-store"]
	if restoreStore == nil {
		t.Fatalf("no recovery ObjectStore rendered")
	}
	if got := digStr(restoreStore, "spec", "configuration", "destinationPath"); got != "s3://dbaas-backups/backups/pc-d-0abc1234" {
		t.Errorf("recovery path = %q (must read the SOURCE's folder)", got)
	}
	cluster := byKindName[`"Cluster"/`+spec.ID]
	if cluster == nil {
		t.Fatalf("no Cluster rendered")
	}
	j := asJSON(t, cluster)
	for _, want := range []string{
		`"isWALArchiver":true`,
		`"barmanObjectName":"` + spec.ID + `-store"`,
		`"barmanObjectName":"` + spec.ID + `-restore-store"`,
		`"serverName":"pc-d-0abc1234"`,
		`"targetTime":"2026-11-01T09:30:00Z"`,
	} {
		if !strings.Contains(j, want) {
			t.Errorf("Cluster lacks %s: %s", want, j)
		}
	}
	// A scheduled backup is rendered with the SIX-field cron CNPG wants.
	sched := byKindName[`"ScheduledBackup"/`+spec.ID+"-schedule"]
	if sched == nil || digStr(sched, "spec", "schedule") != "0 "+DefaultBackupSchedule {
		t.Errorf("ScheduledBackup = %v", sched)
	}
}

// The plugin reads separate argument lists for backup, base restore and WAL.
// A valid ObjectStore alone does not prove that the restore command receives a flag.
func TestChartBarmanPathStyle(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		for _, modes := range []struct{ backup, restore bool }{{true, true}, {false, false}, {true, false}, {false, true}} {
			cfg := testConfig()
			cfg.Backup = BackupConfig{Endpoint: "https://store.example", Bucket: "backups", PathStyle: modes.backup}
			spec := chartSpec(engine, 1)
			spec.RestoreFrom = &RestoreSource{SourceID: "pc-d-0abc1234"}
			values := BuildValues(cfg, spec)
			// Keep both provider-generated cases intact. Also render different
			// input settings to catch a template reading the wrong block.
			if modes.backup != modes.restore {
				source := values["restore"].(map[string]any)["s3"].(map[string]any)
				source["pathStyle"] = modes.restore
				source["caCertSecret"] = "source-ca"
			}
			stores := map[string]map[string]any{}
			for _, doc := range renderChart(t, values) {
				if doc["kind"] == "ObjectStore" {
					stores[digStr(doc, "metadata", "name")] = doc
				}
			}
			for name, fields := range map[string][]string{
				spec.ID + "-store":         {"data.additionalCommandArgs", "wal.archiveAdditionalCommandArgs", "wal.restoreAdditionalCommandArgs"},
				spec.ID + "-restore-store": {"data.restoreAdditionalCommandArgs", "wal.restoreAdditionalCommandArgs"},
			} {
				store := stores[name]
				if store == nil {
					t.Fatalf("%s: missing %s", engine, name)
				}
				wantPath := modes.backup
				if name == spec.ID+"-restore-store" {
					wantPath = modes.restore
				}
				ca := dig(store, "spec", "configuration", "endpointCA")
				if name == spec.ID+"-restore-store" && modes.backup != modes.restore {
					if asJSON(t, ca) != `{"key":"ca.crt","name":"source-ca"}` {
						t.Errorf("%s: wrong source CA: %v", engine, ca)
					}
				} else if ca != nil {
					t.Errorf("%s %s: unexpected CA reference", engine, name)
				}
				for _, field := range fields {
					group, key, _ := strings.Cut(field, ".")
					args := dig(store, "spec", "configuration", group, key)
					if (wantPath && asJSON(t, args) != `["--addressing-style=path"]`) || (!wantPath && args != nil) {
						t.Errorf("%s %s pathStyle=%t: %s = %v", engine, name, wantPath, field, args)
					}
				}
			}
			read := stores[spec.ID+"-restore-store"]
			if dig(read, "spec", "configuration", "data", "additionalCommandArgs") != nil ||
				dig(read, "spec", "configuration", "wal", "archiveAdditionalCommandArgs") != nil || dig(read, "spec", "retentionPolicy") != nil {
				t.Errorf("%s: restore store has backup-only arguments", engine)
			}
		}
	}
}

// Barman indexes backups by both the ObjectStore path and the source CNPG
// cluster name. FerretDB's PostgreSQL backend has a different name from its ID.
func TestChartBarmanRecoverySource(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		t.Run(engine, func(t *testing.T) {
			cfg := testConfig()
			cfg.Backup = BackupConfig{Endpoint: "https://store.example", Bucket: "backups", Prefix: "db"}
			render := func(spec DatabaseSpec) map[string]map[string]any {
				t.Helper()
				objects := map[string]map[string]any{}
				for _, doc := range renderChart(t, BuildValues(cfg, spec)) {
					switch doc["kind"] {
					case "Cluster", "ScheduledBackup":
						objects[doc["kind"].(string)] = doc
					case "ObjectStore":
						objects[digStr(doc, "metadata", "name")] = doc
					}
				}
				return objects
			}
			src := chartSpec(engine, 1)
			src.ID = "pc-d-0abc1234"
			dst := chartSpec(engine, 1)
			dst.ID = "pc-d-0abc5678"
			dst.RestoreFrom = &RestoreSource{SourceID: src.ID}
			backup, recovery := render(src), render(dst)
			cluster := backup["Cluster"]
			server := digStr(cluster, "metadata", "name")
			if server == "" || digStr(backup["ScheduledBackup"], "spec", "cluster", "name") != server {
				t.Fatalf("scheduled backup does not target the source cluster %q", server)
			}
			plugins, _ := dig(cluster, "spec", "plugins").([]any)
			if len(plugins) != 1 || dig(plugins[0].(map[string]any), "parameters", "serverName") != nil {
				t.Fatal("expected Barman to use the source cluster name by default")
			}
			origins, _ := dig(recovery["Cluster"], "spec", "externalClusters").([]any)
			if len(origins) != 1 {
				t.Fatalf("expected one restore origin, got %d", len(origins))
			}
			origin := origins[0].(map[string]any)
			if got := digStr(origin, "plugin", "parameters", "serverName"); got != server {
				t.Errorf("restore serverName = %q, source backs up as %q", got, server)
			}
			restored := digStr(recovery["Cluster"], "metadata", "name")
			if restored == "" || restored == server || digStr(recovery["ScheduledBackup"], "spec", "cluster", "name") != restored {
				t.Error("the restored database must schedule its own backups")
			}
			writers, _ := dig(recovery["Cluster"], "spec", "plugins").([]any)
			if len(writers) != 1 || dig(writers[0].(map[string]any), "isWALArchiver") != true ||
				digStr(writers[0].(map[string]any), "parameters", "barmanObjectName") != dst.ID+"-store" {
				t.Error("the restored cluster must archive its WAL to the destination store")
			}
			store := digStr(origin, "plugin", "parameters", "barmanObjectName")
			path := digStr(backup[src.ID+"-store"], "spec", "configuration", "destinationPath")
			if path != "s3://backups/db/"+src.ID || digStr(recovery[store], "spec", "configuration", "destinationPath") != path ||
				digStr(recovery[dst.ID+"-store"], "spec", "configuration", "destinationPath") != "s3://backups/db/"+dst.ID {
				t.Error("recovery must read the source folder and write to a separate destination")
			}
		})
	}
}

// CloudNativePG waits 180 seconds for open connections by default, and starts a backup before the restart that adds its
// sidecar unless the backup is applied after the Cluster is healthy again (chart 0.6.1).
func TestChartPlannedRestartAndFirstBackup(t *testing.T) {
	cfg := testConfig()
	cfg.Backup = BackupConfig{Endpoint: "https://s3.example", Bucket: "b", AccessKey: "a", SecretKey: "s"}
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		values := BuildValues(cfg, chartSpec(engine, 1))
		StampBackupRun(values, "20261222-010203")
		got := map[string]any{}
		for _, d := range renderChart(t, values) {
			switch kind := digStr(d, "kind"); kind {
			case "Cluster":
				got[kind] = dig(d, "spec", "smartShutdownTimeout")
			case "ObjectStore", "ScheduledBackup", "Backup":
				got[kind] = digStr(d, "metadata", "annotations", "argocd.argoproj.io/sync-wave")
			}
		}
		if want := (map[string]any{"Cluster": 5, "ObjectStore": "", "ScheduledBackup": "1", "Backup": "1"}); asJSON(t, got) != asJSON(t, want) {
			t.Errorf("%s: %v, want %v", engine, got, want)
		}
	}
}

// A CloudNativePG Cluster of one instance carries no disruption budget (chart 0.5.2): its budget allows no eviction,
// so a drain of its node would wait without limit. With more instances the budget stays (the key is absent).
func TestChartSingleInstanceHasNoPDB(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		for instances, want := range map[int]any{1: false, 3: nil} {
			found := false
			for _, d := range renderChart(t, BuildValues(testConfig(), chartSpec(engine, instances))) {
				if d["kind"] != "Cluster" {
					continue
				}
				found = true
				if got := d["spec"].(map[string]any)["enablePDB"]; got != want {
					t.Errorf("%s with %d instances: enablePDB %v, want %v", engine, instances, got, want)
				}
			}
			if !found {
				t.Fatalf("%s: no CloudNativePG Cluster rendered", engine)
			}
		}
	}
}

// A database that an eviction would stop keeps its machine when the node group shrinks (chart 0.6.2): one instance of
// any engine, and every size of an engine whose operator makes no disruption budget (Percona's makes one only when
// the CR asks for it, OpenSearch's only with nodePools[].pdb.enable). Each through the field the pinned operator copies
// onto the database's pods; valkey's CRD has none. With more instances the other operators' budgets do it.
func TestChartKeepsTheMachineOfAnUnprotectedDatabase(t *testing.T) {
	const key = "cluster-autoscaler.kubernetes.io/safe-to-evict"
	at := map[string][]string{ // the way to the pods' annotations in the object of podKind
		EnginePostgreSQL: {"spec", "inheritedMetadata", "annotations"},
		EngineFerretDB:   {"spec", "inheritedMetadata", "annotations"},
		EngineMariaDB:    {"spec", "podMetadata", "annotations"},
		EngineMySQL:      {"spec", "mysql", "annotations"},
		EngineKafka:      {"spec", "template", "pod", "metadata", "annotations"},
		EngineOpenSearch: {"spec", "nodePools", "annotations"},
	}
	always := map[string]bool{EngineMySQL: true, EngineOpenSearch: true}
	for engine, kind := range podKind {
		for _, instances := range []int{1, 3} {
			for _, restarted := range []bool{false, true} {
				values := BuildValues(testConfig(), chartSpec(engine, instances))
				if restarted {
					values["restartedAt"] = "2026-12-22T10:00:00Z"
				}
				docs := renderChart(t, values)
				want := 0
				if path := at[engine]; path != nil && (instances == 1 || always[engine]) {
					want = 1
					for _, d := range docs {
						if d["kind"] != kind {
							continue
						}
						var v any = d
						for _, k := range path {
							if l, ok := v.([]any); ok {
								v = l[0]
							}
							m, _ := v.(map[string]any)
							v = m[k]
						}
						annotations, _ := v.(map[string]any)
						if annotations[key] != "false" { // the string: a boolean is no annotation value
							t.Errorf("%s with %d instances: %v at %v", engine, instances, annotations, path)
						}
						if restarted && engine == EngineMariaDB && annotations["kubectl.kubernetes.io/restartedAt"] != "2026-12-22T10:00:00Z" {
							t.Errorf("mariadb with %d instances lost its restart annotation: %v", instances, annotations)
						}
					}
				}
				if got := strings.Count(asJSON(t, docs), key); got != want {
					t.Errorf("%s with %d instances: %d objects carry the annotation, want %d", engine, instances, got, want)
				}
			}
		}
	}
}

// scheduling.antiAffinity preferred (chart 0.6.2) lets the instances of every engine share a domain when there is no
// other; required and a values document without the key keep them apart; anything else renders nothing.
func TestChartAntiAffinityPreferred(t *testing.T) {
	const required, preferred = `"requiredDuringSchedulingIgnoredDuringExecution"`, `"preferredDuringSchedulingIgnoredDuringExecution"`
	for engine, kind := range podKind {
		render := func(antiAffinity any) string {
			values := BuildValues(testConfig(), chartSpec(engine, 3))
			// Without a node selector: Strimzi's is a required nodeAffinity of its own.
			values["scheduling"] = map[string]any{"zoneKey": "kubernetes.io/hostname", "antiAffinity": antiAffinity}
			for _, d := range renderChart(t, values) {
				if d["kind"] == kind {
					return asJSON(t, d["spec"])
				}
			}
			t.Fatalf("no %s rendered", kind)
			return ""
		}
		want, never := preferred, required
		if engine == EnginePostgreSQL || engine == EngineFerretDB {
			want, never = `"podAntiAffinityType":"preferred"`, `"podAntiAffinityType":"required"`
		}
		doc := render("preferred")
		if !strings.Contains(doc, want) || strings.Contains(doc, never) || !strings.Contains(doc, `"topologyKey":"kubernetes.io/hostname"`) {
			t.Errorf("%s: preferred is not a soft spread over the machines: %s", engine, doc)
		}
		if a, b := render("required"), render(nil); a != b || !strings.Contains(a, never) {
			t.Errorf("%s: required is not the default:\n%s\n%s", engine, a, b)
		}
	}
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	out, err := exec.Command(helm, "template", "t", chartDir, "-f", chartDir+"/examples/values-postgresql.yaml",
		"--set", "instances=3", "--set", "scheduling.antiAffinity=soft").CombinedOutput()
	if err == nil || !strings.Contains(string(out), `unknown scheduling.antiAffinity "soft"`) {
		t.Errorf("antiAffinity soft: %v %s", err, out)
	}
}

// A planned restart of several CloudNativePG instances goes through a switchover (chart 0.6.2): the operator's default
// stops the primary where it is. One instance has nothing to switch to and keeps the default.
func TestChartSeveralInstancesSwitchOver(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		for instances, want := range map[int]any{1: nil, 3: "switchover"} {
			for _, d := range renderChart(t, BuildValues(testConfig(), chartSpec(engine, instances))) {
				if d["kind"] == "Cluster" && dig(d, "spec", "primaryUpdateMethod") != want {
					t.Errorf("%s with %d instances: primaryUpdateMethod %v, want %v", engine, instances, dig(d, "spec", "primaryUpdateMethod"), want)
				}
			}
		}
	}
}

// Three CloudNativePG instances confirm a write once a replica has it too (chart 0.6.2), and go on writing when no replica
// is there. Not two: a single replica that is Ready and cannot follow would stop every write. The customer's parameters
// stay next to it.
func TestChartThreeInstancesConfirmOnAReplica(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		for instances, want := range map[int]string{
			1: "null",
			2: "null",
			3: `{"dataDurability":"preferred","method":"any","number":1}`,
		} {
			for _, params := range []map[string]any{nil, {"work_mem": "8MB"}} {
				values := BuildValues(testConfig(), chartSpec(engine, instances))
				values["postgresql"] = map[string]any{"parameters": params}
				found := false
				for _, d := range renderChart(t, values) {
					if d["kind"] != "Cluster" {
						continue
					}
					found = true
					if got := asJSON(t, dig(d, "spec", "postgresql", "synchronous")); got != want {
						t.Errorf("%s with %d instances: synchronous %s, want %s", engine, instances, got, want)
					}
					if params != nil && dig(d, "spec", "postgresql", "parameters", "work_mem") != "8MB" {
						t.Errorf("%s with %d instances: the customer's parameters are gone", engine, instances)
					}
				}
				if !found {
					t.Errorf("%s with %d instances: no Cluster rendered", engine, instances)
				}
			}
		}
	}
}

// The global grant of mariadb's `app` holds nothing that writes past read_only (chart 0.6.2): no ALL PRIVILEGES, no READ
// ONLY ADMIN, and no SUPER on 10.6, where SUPER contains it. The object keeps its name, or ArgoCD's prune of the old
// one would revoke everything after the new one was granted.
func TestChartMariaDBAppCannotWriteOnAReadOnlyServer(t *testing.T) {
	for version, want := range map[string]struct{ super, showCreateRoutine bool }{
		"10.6": {false, false}, "10.11": {true, false}, "11.4": {true, true}, "11.8": {true, true},
	} {
		spec := chartSpec(EngineMariaDB, 3)
		spec.Version = version
		var got []string
		waves := map[string][]string{}
		for _, d := range renderChart(t, BuildValues(testConfig(), spec)) {
			if wave := digStr(d, "metadata", "annotations", "argocd.argoproj.io/sync-wave"); wave != "" {
				waves[wave] = append(waves[wave], digStr(d, "kind"))
			}
			if d["kind"] == "Grant" && digStr(d, "metadata", "name") == spec.ID+"-g-app-global" {
				privileges, _ := dig(d, "spec", "privileges").([]any)
				for _, p := range privileges {
					got = append(got, p.(string))
				}
			}
		}
		// The proxies are replaced after the grant (wave 1), which ends the connections with the old privileges. The last
		// wave is what makes ArgoCD wait for them before it calls the sync a success (dbaas.mariaDBHeld).
		if !slices.Contains(waves["1"], "Grant") || !slices.Equal(waves["2"], []string{"Deployment"}) || !slices.Equal(waves["3"], []string{"ConfigMap"}) || len(waves) != 3 {
			t.Errorf("mariadb %s: sync waves %v", version, waves)
		}
		for p, want := range map[string]bool{
			"ALL PRIVILEGES": false, "ALL": false, "READ ONLY ADMIN": false, "READ_ONLY ADMIN": false,
			"SUPER": want.super, "SHOW CREATE ROUTINE": want.showCreateRoutine, "CREATE": true, "CREATE USER": true, "INSERT": true,
		} {
			if slices.Contains(got, p) != want {
				t.Errorf("mariadb %s: %s in the grant is %t: %v", version, p, !want, got)
			}
		}
	}
}

// TCP keepalive (chart 0.6.3): a silent connection of which one side is gone ends after 90 seconds. A value of the
// database's own stays, and so do its other parameters.
func TestChartKeepsConnectionsHonest(t *testing.T) {
	want := map[string]string{"tcp_keepalives_idle": "60", "tcp_keepalives_interval": "10", "tcp_keepalives_count": "3"}
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		for _, own := range []map[string]any{nil, {"work_mem": "8MB", "tcp_keepalives_idle": "300"}} {
			values := BuildValues(testConfig(), chartSpec(engine, 1))
			values["postgresql"] = map[string]any{"parameters": own}
			for _, d := range renderChart(t, values) {
				if d["kind"] != "Cluster" {
					continue
				}
				params, _ := dig(d, "spec", "postgresql", "parameters").(map[string]any)
				for k, v := range want {
					if o, ok := own[k]; ok {
						v = o.(string)
					}
					if params[k] != v {
						t.Errorf("%s with %v: %s is %v, want %s", engine, own, k, params[k], v)
					}
				}
				if own != nil && params["work_mem"] != "8MB" {
					t.Errorf("%s: the database's own parameters are gone: %v", engine, params)
				}
			}
		}
	}
	for _, d := range renderChart(t, BuildValues(testConfig(), chartSpec(EngineMariaDB, 1))) {
		if cfg := digStr(d, "data", "haproxy.cfg"); cfg != "" {
			for _, line := range []string{"option clitcpka", "option srvtcpka", "clitcpka-idle 60s", "srvtcpka-idle 60s", "clitcpka-cnt 3", "srvtcpka-cnt 3"} {
				if !strings.Contains(cfg, "\n  "+line+"\n") {
					t.Errorf("the MariaDB proxy has no %q:\n%s", line, cfg)
				}
			}
			return
		}
	}
	t.Error("no proxy configuration rendered")
}

// The primary of a CloudNativePG database with replicas and backups keeps at most a quarter of the disk of its log for one
// that does not read it, and never less than the 512 MB the operator keeps anyway. A database without a replica gets no
// limit, and none without backups, where a replica that lost its place could not catch up. A value of its own stays, and the platform upgrade, which computes it in Go, writes the very same text: with another one
// CloudNativePG would refuse the next chart that also changes the image.
func TestChartLimitsTheLogKeptForAReplica(t *testing.T) {
	for _, engine := range []string{EnginePostgreSQL, EngineFerretDB} {
		for _, tc := range []struct {
			instances, gi int
			backups       bool
			own, want     any
		}{
			{3, 1, true, nil, "512MB"}, {3, 2, true, nil, "512MB"}, {3, 5, true, nil, "1280MB"}, {2, 20, true, nil, "5120MB"}, {3, 2048, true, nil, "524288MB"},
			{1, 20, true, nil, nil}, {3, 20, true, "8GB", "8GB"}, {3, 20, false, nil, nil}, {3, 20, false, "8GB", "8GB"},
		} {
			spec, cfg := chartSpec(engine, tc.instances), testConfig()
			spec.StorageGiB, cfg.Backup = tc.gi, BackupConfig{Endpoint: "https://store.invalid", Bucket: "store"}
			values := BuildValues(cfg, spec)
			if !tc.backups {
				values["backup"].(map[string]any)["enabled"] = false
			}
			app := BuildApplication(cfg, spec, "svc", "0.6.4", values)
			if tc.own != nil {
				values["postgresql"] = map[string]any{"parameters": map[string]any{slotLimitParam: tc.own}}
			}
			found := false
			for _, d := range renderChart(t, values) {
				if d["kind"] != "Cluster" {
					continue
				}
				found = true
				if got := dig(d, "spec", "postgresql", "parameters", slotLimitParam); got != tc.want {
					t.Errorf("%s, %d instances of %d GiB: %v, want %v", engine, tc.instances, tc.gi, got, tc.want)
				}
				limit, _ := tc.want.(string)
				if tc.own == nil && (chartSlotLimit(app) != limit || limit != "" && SlotWALLimit(digStr(d, "spec", "storage", "size")) != limit) {
					t.Errorf("%s, %d instances of %d GiB: the chart says %q, chartSlotLimit %q, SlotWALLimit %q", engine, tc.instances, tc.gi, limit, chartSlotLimit(app), SlotWALLimit(digStr(d, "spec", "storage", "size")))
				}
				if ArchivesWAL(d) != tc.backups {
					t.Errorf("%s: ArchivesWAL %t, backups %t", engine, ArchivesWAL(d), tc.backups)
				}
			}
			if !found {
				t.Fatalf("%s: no Cluster rendered", engine)
			}
		}
	}
	for _, size := range []string{"", "20", "500Mi", "xGi", "0Gi"} {
		if got := SlotWALLimit(size); got != "" {
			t.Errorf("SlotWALLimit(%q) = %q", size, got)
		}
	}
}

// Percona's operator enlarges the volumes of a MySQL database only with this switch.
func TestChartLetsMySQLVolumesGrow(t *testing.T) {
	for _, d := range renderChart(t, BuildValues(testConfig(), chartSpec(EngineMySQL, 3))) {
		if d["kind"] == "PerconaServerMySQL" {
			if dig(d, "spec", "enableVolumeExpansion") != true {
				t.Errorf("spec: %v", d["spec"])
			}
			return
		}
	}
	t.Fatal("no PerconaServerMySQL rendered")
}
