package project

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/csigw"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// A new cluster takes the gateway only when the portal has an endpoint, the workers are the project's, and the compute
// provider holds the gateway's PVE token. Anything else gets no block volumes (sharedWorkers: the operator's token).
func TestKamajiGatewayCSI(t *testing.T) {
	withToken := &externalservice.ExternalService{Config: map[string]any{"csiGatewayTokenId": "csi@pve!gateway",
		"storageProfiles": map[string]any{"std": map[string]any{"storages": map[string]any{"*": "a"}}}}, Secret: map[string]any{"csiGatewaySecret": "s"}}
	noToken := &externalservice.ExternalService{Config: map[string]any{}}
	noName := &externalservice.ExternalService{Config: map[string]any{"csiGatewayTokenId": withToken.Config["csiGatewayTokenId"],
		"storageProfiles": map[string]any{"Fast_NVMe": map[string]any{"storages": map[string]any{"*": "a"}}}}, Secret: withToken.Secret}
	noBoot := &externalservice.ExternalService{Config: map[string]any{"csiGatewayTokenId": withToken.Config["csiGatewayTokenId"],
		"storageProfiles": map[string]any{"nas": map[string]any{"storages": map[string]any{"*": "a"}, "bootDisk": false}}}, Secret: withToken.Secret}
	dir := t.TempDir()
	cert := filepath.Join(dir, "tls.crt")
	if err := csigw.EnsureSelfSigned(cert, filepath.Join(dir, "tls.key"), "https://other:8443"); err != nil {
		t.Fatal(err)
	}
	badCert := &CSIGateway{Endpoint: csigw.Endpoint{URL: "https://gw:8443", CA: "CA", CertFile: cert}}
	on := &CSIGateway{Endpoint: csigw.Endpoint{URL: "https://gw:8443", CA: "CA"}}
	cfg := func(version string, d kamaji.ClusterDefaults) kamaji.Config {
		return kamaji.Config{ChartVersion: version, Defaults: d}
	}
	for name, tc := range map[string]struct {
		gw      *CSIGateway
		cfg     kamaji.Config
		compute *externalservice.ExternalService
		want    bool
		refused bool
		code    string // csigw.State's
	}{
		"on":             {on, cfg("0.1.7", kamaji.ClusterDefaults{}), withToken, true, false, ""},
		"drill tag":      {on, cfg("0.1.7-csi.2", kamaji.ClusterDefaults{}), withToken, true, false, ""},
		"later chart":    {on, cfg("0.2.0", kamaji.ClusterDefaults{}), withToken, true, false, ""},
		"old chart":      {on, cfg("0.1.6", kamaji.ClusterDefaults{}), withToken, false, true, "chart_too_old"},
		"malformed pin":  {on, cfg("latest", kamaji.ClusterDefaults{}), withToken, false, true, "chart_too_old"},
		"no gateway":     {nil, cfg("0.1.5", kamaji.ClusterDefaults{}), withToken, false, false, "gateway_off"},
		"registry only":  {&CSIGateway{}, cfg("0.1.5", kamaji.ClusterDefaults{}), withToken, false, false, "gateway_off"},
		"class names":    {on, cfg("0.1.7", kamaji.ClusterDefaults{}), noName, false, false, "class_names"},
		"no boot disks":  {on, cfg("0.1.7", kamaji.ClusterDefaults{}), noBoot, false, false, "class_names"},
		"no token":       {on, cfg("0.1.5", kamaji.ClusterDefaults{}), noToken, false, false, "no_token"},
		"certificate":    {badCert, cfg("0.1.7", kamaji.ClusterDefaults{}), withToken, false, false, "gateway_certificate"},
		"shared workers": {on, cfg("0.1.5", kamaji.ClusterDefaults{Shared: &kamaji.SharedWorkers{Pool: "p"}}), withToken, false, false, "shared_workers"},
	} {
		h := &Handler{csiGW: tc.gw}
		got, err := h.kamajiGatewayCSI(tc.cfg, tc.compute)
		if got != tc.want || (err != nil) != tc.refused {
			t.Errorf("%s: %v %v, want %v (refused %v)", name, got, err, tc.want, tc.refused)
		}
		off := h.blockVolumesOff(tc.cfg.ChartVersion, tc.cfg.Defaults.Shared != nil, tc.compute)
		if off.Code != tc.code || off.Available() != (tc.want || tc.code == "shared_workers") || (off.Message == "") != tc.want {
			t.Errorf("%s: state %+v, want code %q", name, off, tc.code)
		}
	}
	// cert-manager replaces the file under a running API: the next create has block volumes, with no restart.
	if err := csigw.EnsureSelfSigned(cert, filepath.Join(dir, "tls.key"), "https://gw:8443"); err != nil {
		t.Fatal(err)
	}
	if got, err := (&Handler{csiGW: badCert}).kamajiGatewayCSI(cfg("0.1.7", kamaji.ClusterDefaults{}), withToken); !got || err != nil {
		t.Errorf("after the certificate was replaced: %v %v", got, err)
	}
}

// The classes of a cluster are the profiles that hold boot disks, in one order whatever the map gives: the default
// first, and without a usable default the first slug. A profile without a store on the cluster's node is left out, and one
// whose slug cannot be the class's name.
func TestKamajiClasses(t *testing.T) {
	profile := func(store string) map[string]any { return map[string]any{"storages": map[string]any{"*": store}} }
	nodeOnly := map[string]any{"storages": map[string]any{"pve2": "far"}}
	noBoot := map[string]any{"storages": map[string]any{"*": "nas"}, "bootDisk": false}
	for _, tc := range []struct {
		name, def, want string
		profiles        map[string]any
		rwx             bool
	}{
		{"default first", "std", "std fast slow", map[string]any{"fast": profile("a"), "slow": profile("b"), "std": profile("c"), "other": nodeOnly}, false},
		{"no default", "", "fast slow std", map[string]any{"fast": profile("a"), "slow": profile("b"), "std": profile("c")}, false},
		{"the default holds no boot disk", "nas", "fast std", map[string]any{"nas": noBoot, "std": profile("c"), "fast": profile("a")}, false},
		{"none holds one", "", "", map[string]any{"nas": noBoot}, false},
		{"a slug that is no name", "Fast_NVMe", "a.b-1 std", map[string]any{"Fast_NVMe": profile("a"), "-x": profile("a"), "a..b": profile("a"), "a.b-1": profile("b"), "std": profile("c")}, false},
		{"the NFS class's name, with NFS", "shared-file", "std", map[string]any{"shared-file": profile("a"), "std": profile("c")}, true},
		{"the NFS class's name, without", "shared-file", "shared-file std", map[string]any{"shared-file": profile("a"), "std": profile("c")}, false},
	} {
		es := &externalservice.ExternalService{Config: map[string]any{"defaultStorageProfile": tc.def, "storageProfiles": tc.profiles}}
		for range 20 {
			var got []string
			for _, c := range kamajiClasses(es, "pve1", tc.rwx) {
				got = append(got, c.Name)
			}
			if strings.Join(got, " ") != tc.want {
				t.Fatalf("%s: %v, want %s", tc.name, got, tc.want)
			}
		}
	}
	// The boot disk stays on the default profile's store when that profile is left out.
	es := &externalservice.ExternalService{Config: map[string]any{"defaultStorageProfile": "shared-file",
		"storageProfiles": map[string]any{"shared-file": profile("a"), "std": profile("c")}}}
	d := kamaji.ClusterDefaults{Versions: map[string]string{"1": "pve1=9000"}}
	if boot, classes := kamajiStorage(es, d, &kamaji.ClusterSpec{Version: "1"}, true); boot != "a" || len(classes) != 1 || classes[0].Name != "std" {
		t.Errorf("boot store %q, classes %v", boot, classes)
	}
}

// The portal never deletes, resizes or moves a tenant cluster's disk itself: the cluster's PersistentVolume owns it.
func TestCSIVolumeGuard(t *testing.T) {
	csi := &cloud.CloudResource{Type: cloud.TypeVolume, Data: map[string]any{"volume": map[string]any{"k8sCluster": "pc-c-1"}}}
	if herr := csiVolumeGuard(csi); herr == nil || herr.Status != http.StatusConflict {
		t.Fatalf("cluster disk: %v", herr)
	}
	plain := &cloud.CloudResource{Type: cloud.TypeVolume, Data: map[string]any{"volume": map[string]any{"vmid": 101}}}
	if herr := csiVolumeGuard(plain); herr != nil {
		t.Fatalf("server disk: %v", herr)
	}
}
