package externalservice

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
)

func TestDbaasConfig(t *testing.T) {
	es := &ExternalService{
		ID: "svc-dbaas", Type: TypeCloud,
		Config: map[string]any{
			"provider": "dbaas",
			"region":   "RegionOne",
			"regions":  map[string]any{"RegionOne": map[string]any{}},
			"services": map[string]any{"database": map[string]any{"RegionOne": true}},
			"argocd": map[string]any{
				"project":      "proxcloud-dbaas",
				"chartRepo":    "ghcr.io/mutex-solutions/charts",
				"chartVersion": "0.1.0",
			},
			"database": map[string]any{
				"storageClasses": []any{"nvme"},
				"limits":         map[string]any{"maxCpu": float64(32), "maxMemoryGiB": float64(128), "maxStorageGiB": float64(2048)},
				"engines": map[string]any{
					"postgresql": map[string]any{"versions": []any{"16", "17"}, "default": "17", "replicas": []any{float64(1), float64(3)}},
					"valkey":     map[string]any{"versions": []any{"9"}, "default": "9", "beta": true},
					"broken":     map[string]any{"default": "1"}, // no versions → dropped
				},
			},
		},
		Secret: map[string]any{"kubeconfig": "kc-yaml"},
	}
	if !es.IsDbaas() {
		t.Fatal("IsDbaas")
	}
	if es.DbaasRegion() != "RegionOne" {
		t.Fatal("DbaasRegion")
	}
	cfg := es.DbaasConfig()
	if cfg.Kubeconfig != "kc-yaml" || len(cfg.StorageClasses) != 1 || cfg.StorageClasses[0] != "nvme" {
		t.Fatalf("cfg = %+v", cfg)
	}
	// Defaults fill in.
	if cfg.ArgoNamespace != "argocd" || cfg.ChartName != "database-cluster" {
		t.Fatalf("defaults: ns=%q chart=%q", cfg.ArgoNamespace, cfg.ChartName)
	}
	if cfg.Limits != (dbaas.Limits{MaxCPU: 32, MaxMemoryGiB: 128, MaxStorageGiB: 2048}) {
		t.Fatalf("limits = %+v", cfg.Limits)
	}
	pg, ok := cfg.Engines["postgresql"]
	if !ok || len(pg.Versions) != 2 || pg.Default != "17" || len(pg.Replicas) != 2 || pg.Beta {
		t.Fatalf("postgresql offer = %+v", pg)
	}
	if vk := cfg.Engines["valkey"]; !vk.Beta {
		t.Fatal("valkey beta flag lost")
	}
	if _, has := cfg.Engines["broken"]; has {
		t.Fatal("version-less engine must be dropped")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	// A kamaji doc is not dbaas.
	other := &ExternalService{Config: map[string]any{"provider": "kamaji"}}
	if other.IsDbaas() {
		t.Fatal("kamaji doc must not be dbaas")
	}
}

// A limit left out of config.database.limits, or 0, takes the default maximum, so a provider registered without the
// block does not let a tenant ask for any size (#661). A limit the operator sets is kept.
func TestDbaasConfigDefaultLimits(t *testing.T) {
	db := map[string]any{"engines": map[string]any{"postgresql": map[string]any{"versions": []any{"17"}}}}
	es := &ExternalService{Config: map[string]any{"provider": "dbaas", "database": db}}
	cfg := es.DbaasConfig()
	if cfg.Limits != (dbaas.Limits{MaxCPU: 32, MaxMemoryGiB: 128, MaxStorageGiB: 2048}) {
		t.Fatalf("no limits: %+v", cfg.Limits)
	}
	spec := dbaas.DatabaseSpec{ID: "pc-d-1", ProjectID: "p1", Engine: "postgresql", Version: "17", Replicas: 1,
		CPU: 1, MemoryGiB: 1, StorageGiB: 100000}
	if err := spec.Validate(cfg); err == nil || err.Error() != "database: storageGiB must be a whole number from 1 to 2048" {
		t.Fatalf("storageGiB 100000: %v", err)
	}
	db["limits"] = map[string]any{"maxCpu": float64(64), "maxStorageGiB": float64(0)}
	if got := es.DbaasConfig().Limits; got != (dbaas.Limits{MaxCPU: 64, MaxMemoryGiB: 128, MaxStorageGiB: 2048}) {
		t.Fatalf("maxCpu 64, maxStorageGiB 0: %+v", got)
	}
}

// TestDbaasConfigNetworkBackupScheduling pins the provider document shape for the MetalLB pool,
// the S3 backup store (credentials ride the provider SECRET), the zone spread key and the
// storage-class allowlist — which never offers the capacity tier.
func TestDbaasConfigNetworkBackupScheduling(t *testing.T) {
	es := &ExternalService{
		ID: "svc-dbaas", Type: TypeCloud,
		Config: map[string]any{
			"provider": "dbaas",
			"argocd":   map[string]any{"chartRepo": "registry.example.com/charts", "chartVersion": "0.5.0"},
			"database": map[string]any{
				"lbAddressPool":  "dbaas-services",
				"storageClasses": []any{"nvme", "capacity", "capacity-nfs", "ssd"},
				"scheduling": map[string]any{
					"antiAffinity": "preferred", "machines": float64(2),
					"zoneKey":      "kubernetes.io/hostname",
					"nodeSelector": map[string]any{"node-role": "database"},
					"tolerations":  []any{map[string]any{"key": "dedicated", "operator": "Exists"}},
				},
				"backup": map[string]any{
					"endpoint": "http://s3.example.com:9000", "bucket": "dbaas-backups", "prefix": "backups",
					"region": "us-east-1", "caCertSecret": "s3-ca",
				},
				"engines": map[string]any{"postgresql": map[string]any{"versions": []any{"17"}}},
			},
		},
		Secret: map[string]any{"kubeconfig": "kc", "backupAccessKey": "AK", "backupSecretKey": "SK"},
	}
	cfg := es.DbaasConfig()
	if cfg.LBAddressPool != "dbaas-services" {
		t.Errorf("LBAddressPool = %q", cfg.LBAddressPool)
	}
	if got := cfg.StorageClasses; len(got) != 2 || got[0] != "nvme" || got[1] != "ssd" {
		t.Errorf("StorageClasses = %v, want the capacity tier filtered out", got)
	}
	if cfg.AntiAffinity != "preferred" || cfg.Machines != 2 {
		t.Errorf("antiAffinity %q on %d machines", cfg.AntiAffinity, cfg.Machines)
	}
	if cfg.ZoneKey != "kubernetes.io/hostname" || cfg.NodeSelector["node-role"] != "database" || len(cfg.Tolerations) != 1 {
		t.Errorf("scheduling = %q %v %v", cfg.ZoneKey, cfg.NodeSelector, cfg.Tolerations)
	}
	want := dbaas.BackupConfig{
		Endpoint: "http://s3.example.com:9000", Bucket: "dbaas-backups", Prefix: "backups", Region: "us-east-1",
		PathStyle: true, CACertSecret: "s3-ca", AccessKey: "AK", SecretKey: "SK",
	}
	if cfg.Backup != want || !cfg.Backup.Enabled() {
		t.Errorf("Backup = %+v", cfg.Backup)
	}
	// pathStyle:false is honoured; no backup block = backups off.
	es.Config["database"].(map[string]any)["backup"].(map[string]any)["pathStyle"] = false
	if es.DbaasConfig().Backup.PathStyle {
		t.Error("explicit pathStyle:false lost")
	}
	delete(es.Config["database"].(map[string]any), "backup")
	if es.DbaasConfig().Backup.Enabled() {
		t.Error("no backup block must leave backups off")
	}
}

// The platform-managed backup policy needs both the installation marker and the backup block's own ask: raw JSON on
// an operator row never opts in, and the fence beside an operator-configured store is named as a config note.
func TestDbaasPlatformManagedBackupNeedsPlatformOwner(t *testing.T) {
	backup := func() map[string]any {
		return map[string]any{"endpoint": "http://objectstore-internal-svc.objectstore-internal.svc.cluster.local:9000",
			"bucket": "cnpg-backups", "prefix": "projects", "region": "us-east-1", "pathStyle": true, "platformManaged": true,
			"storeNamespace": "objectstore-internal", "adminApiUrl": "https://s3.example.invalid:9444"}
	}
	db := map[string]any{"egressFence": true, "backup": backup(),
		"engines": map[string]any{"postgresql": map[string]any{"versions": []any{"17", "18"}}}}
	es := &ExternalService{Config: map[string]any{"provider": "dbaas", "platformInstallationId": "pi-0123abcd",
		"argocd": map[string]any{"chartRepo": "ghcr.io/mutex-solutions/charts", "chartVersion": "0.5.3"}, "database": db},
		Secret: map[string]any{"kubeconfig": "kc", "backupAdminAccessKey": "pcintrAK", "backupAdminSecretKey": "sk"}}
	if cfg := es.DbaasConfig(); !cfg.Backup.PlatformManaged || cfg.Validate() != nil || cfg.Backup.InternalStoreNamespace != "objectstore-internal" ||
		cfg.Backup.AdminAccessKey != "pcintrAK" || cfg.Backup.AdminSecretKey != "sk" || cfg.Backup.AccessKey != "" {
		t.Fatalf("platform-owned provider: %+v (%v)", cfg.Backup, cfg.Validate())
	}
	// Without the marker the same JSON is an ordinary operator store, and the fence refuses it.
	es.Config["platformInstallationId"] = ""
	cfg := es.DbaasConfig()
	if err := cfg.Validate(); cfg.Backup.PlatformManaged || err == nil || !strings.Contains(err.Error(), "allows the platform's internal backup store only") {
		t.Fatalf("unmarked provider opted in or was not refused: %+v (%v)", cfg.Backup, err)
	}
	if probs := cfg.BackupFenceProblem(); probs == "" {
		t.Fatal("the fence beside an operator-configured store must be named")
	}
	if notes := DbaasConfigNotes(es.Config); len(notes) != 1 || !strings.Contains(notes[0], "allows the platform's internal backup store only") {
		t.Fatalf("config notes = %v", notes)
	}
	if notes := DbaasConfigNotes(map[string]any{"database": db}); len(notes) != 1 || strings.Contains(fmt.Sprint(notes), "cnpg-backupAK") {
		t.Fatalf("notes without a marker: %v", notes)
	}
	es.Config["platformInstallationId"] = "pi-0123abcd"
	if notes := DbaasConfigNotes(es.Config); len(notes) != 0 {
		t.Fatalf("notes of the platform-owned provider: %v", notes)
	}
}

// config.namespacePlacement reads the same for both providers, and config.database.egressFence only as a JSON bool.
// A document without either key gives the zero values, which stamp nothing.
func TestNamespacePlacementAndEgressFence(t *testing.T) {
	placement := map[string]any{
		"nodeSelector": map[string]any{"node-restriction.kubernetes.io/proxcloud-node-group": "dbaas", "blank": ""},
		"tolerations":  []any{map[string]any{"key": "proxcloud.io/node-group", "operator": "Exists"}, map[string]any{}},
	}
	for name, tc := range map[string]struct {
		config    map[string]any
		selectors int
		fence     bool
	}{
		"absent":         {map[string]any{"database": map[string]any{}}, 0, false},
		"configured":     {map[string]any{"namespacePlacement": placement, "database": map[string]any{"egressFence": true}}, 1, true},
		"fence not bool": {map[string]any{"database": map[string]any{"egressFence": "true"}}, 0, false},
	} {
		es := &ExternalService{Config: tc.config}
		d, k := es.DbaasConfig(), es.KamajiConfig()
		if len(d.NamespacePlacement.NodeSelector) != tc.selectors || len(k.NamespacePlacement.NodeSelector) != tc.selectors {
			t.Errorf("%s: selectors %v %v", name, d.NamespacePlacement, k.NamespacePlacement)
		}
		if tc.selectors == 0 && (d.NamespacePlacement.Annotations() != nil || k.NamespacePlacement.Annotations() != nil) {
			t.Errorf("%s: an absent block must stamp nothing", name)
		}
		if tc.selectors > 0 && (len(d.NamespacePlacement.Tolerations) != 1 || len(k.NamespacePlacement.Tolerations) != 1) {
			t.Errorf("%s: tolerations %v %v", name, d.NamespacePlacement.Tolerations, k.NamespacePlacement.Tolerations)
		}
		if d.EgressFence != tc.fence {
			t.Errorf("%s: EgressFence = %v", name, d.EgressFence)
		}
	}
}

// The service of a platform-managed store lists a project's backup folder at the store's admin address, with its root key
// and in that project's bucket; an operator's own store is not listed.
func TestDbaasServiceListsTheBackupStore(t *testing.T) {
	asked := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = strings.TrimSuffix(r.URL.Path, "/") + " " + r.URL.Query().Get("prefix") + " " + strconv.FormatBool(strings.Contains(r.Header.Get("Authorization"), "Credential=pcintrAK/"))
		_, _ = w.Write([]byte("<ListBucketResult><Contents><Key>proxcloud/pc-d-1/f</Key></Contents></ListBucketResult>"))
	}))
	defer srv.Close()
	service := func(backup map[string]any) *dbaas.Service {
		t.Helper()
		s, err := (&ExternalService{ID: "svc", Type: TypeCloud, Config: map[string]any{"provider": "dbaas", "platformInstallationId": "pi-1",
			"argocd": map[string]any{"chartRepo": "registry.example/charts", "chartVersion": "0.7.0"}, "database": map[string]any{"backup": backup}},
			Secret: map[string]any{"backupAdminAccessKey": "pcintrAK", "backupAdminSecretKey": "sk", "kubeconfig": "apiVersion: v1\nkind: Config\ncurrent-context: x\n" +
				"clusters:\n- name: x\n  cluster: {server: \"https://192.0.2.1:6443\"}\ncontexts:\n- name: x\n  context: {cluster: x, user: x}\nusers:\n- name: x\n  user: {token: fixture}\n"}}).DbaasService(nil)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	backup := map[string]any{"endpoint": "http://store.invalid:9000", "bucket": "cnpg-backups", "adminApiUrl": srv.URL, "storeNamespace": "store", "platformManaged": true}
	if got, err := service(backup).Config().BackupFiles(t.Context(), "p1", "proxcloud/pc-d-1/"); err != nil || len(got) != 1 || asked != "/cnpg-backups-p1 proxcloud/pc-d-1/ true" {
		t.Errorf("listed %v, %v, asked %q", got, err, asked)
	}
	delete(backup, "platformManaged")
	if service(backup).Config().BackupFiles != nil {
		t.Error("an operator's own store is listed")
	}
}
