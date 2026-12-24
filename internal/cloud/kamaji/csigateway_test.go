package kamaji

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// The gateway's controller Secret is written next to the cloud secret, named in the values (with the Kamaji kubeconfig),
// never put in them, and removed with the cluster's other secrets.
func TestCSIGatewaySecretAndValues(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI()
	svc := NewWithAPI(api, testCfg(), "svc-1")
	spec := testSpec()
	spec.Infra.StorageClasses = []StorageClass{{Name: "std", Storage: "local-zfs"}}
	spec.Infra.CSIGateway = true
	sec := ClusterSecrets{Cloud: map[string]string{"token": "t"}, CSIManifest: "ns",
		CSIGateway: map[string]string{"config.yaml": "token_secret: s3cr3t", "ca.crt": "CA"}}
	if _, err := svc.CreateCluster(ctx, spec, sec); err != nil {
		t.Fatal(err)
	}
	key := "pc-p1/" + CSIGatewaySecretName(spec.ID)
	if got := api.secrets[key]; got["config.yaml"] != "token_secret: s3cr3t" || got["ca.crt"] != "CA" {
		t.Fatalf("gateway secret = %v", got)
	}
	v := BuildValues(testCfg(), spec)
	if got := dig(v, "proxmox", "csi", "gateway", "secretName"); got != CSIGatewaySecretName(spec.ID) {
		t.Errorf("gateway.secretName = %v", got)
	}
	if got := dig(v, "proxmox", "csi", "gateway", "kubeconfigSecretName"); got != AdminKubeconfigSecretName(spec.ID) {
		t.Errorf("gateway.kubeconfigSecretName = %v", got)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "s3cr3t") {
		t.Fatalf("values carry the credential: %s", raw)
	}
	spec.Infra.CSIGateway = false
	if got := dig(BuildValues(testCfg(), spec), "proxmox", "csi", "gateway"); got != nil {
		t.Errorf("without the gateway: gateway = %v", got)
	}

	if err := svc.AbandonCluster(ctx, "p1", spec.ID, "svc-pve"); err != nil {
		t.Fatal(err)
	}
	if _, ok := api.secrets[key]; ok {
		t.Fatal("abandon left the gateway secret")
	}
}

// A cluster made with the tenant-side controller moves onto the gateway in one Application apply: the chart pin and the
// gateway values change, nothing else in the values does, and the resource set loses the token-carrying config.
func TestSwitchCSIGateway(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI()
	cfg := testCfg()
	cfg.ChartVersion = "0.1.6"
	svc := NewWithAPI(api, cfg, "svc-1")
	spec := testSpec()
	spec.Infra.StorageClasses = []StorageClass{{Name: "std", Storage: "local-zfs"}, {Name: "fast", Storage: "nas"}}
	if _, err := svc.CreateCluster(ctx, spec, ClusterSecrets{Cloud: map[string]string{"token": "t"}, CSIManifest: "old token_secret"}); err != nil {
		t.Fatal(err)
	}
	before, err := svc.ClusterCSI(ctx, spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if before.Gateway || before.ProjectID != "p1" || before.ChartVersion != "0.1.6" || len(before.Classes) != 2 || before.Classes[1].Storage != "nas" {
		t.Fatalf("before = %+v", before)
	}
	if err := svc.SwitchCSIGateway(ctx, "p1", spec.ID, "0.1.6", nil, map[string]string{"config.yaml": "c"}, "ns only"); err == nil {
		t.Fatal("a chart without the services-side controller is refused")
	}
	appKey := cfg.ArgoNamespace + "/" + spec.ID
	oldValues, _ := json.Marshal(dig(api.apps[appKey], "spec", "source", "helm", "valuesObject"))
	if err := svc.SwitchCSIGateway(ctx, "p1", spec.ID, "0.1.7", nil, map[string]string{"config.yaml": "c", "ca.crt": "CA"}, "ns only"); err != nil {
		t.Fatal(err)
	}
	after, err := svc.ClusterCSI(ctx, spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Gateway || after.ChartVersion != "0.1.7" || len(after.Classes) != 2 {
		t.Fatalf("after = %+v", after)
	}
	// A chart without the services-side controller would take it from the cluster.
	if err := svc.SetChartVersion(ctx, spec.ID, "0.1.6"); !refusedChart(err, "its block volumes need chart 0.1.7 or later") {
		t.Fatalf("a move below the gateway's chart: %v", err)
	}
	if got := digStr(api.apps[appKey], "spec", "source", "targetRevision"); got != "0.1.7" {
		t.Fatalf("the refused move changed the chart to %s", got)
	}
	if got := api.secrets["pc-p1/"+CSIGatewaySecretName(spec.ID)]; got["ca.crt"] != "CA" {
		t.Fatalf("controller secret = %v", got)
	}
	if got := api.secrets["pc-p1/"+CSISecretName(spec.ID)]; got["csi.yaml"] != "ns only" {
		t.Fatalf("resource set = %v", got)
	}
	values := dig(api.apps[appKey], "spec", "source", "helm", "valuesObject").(map[string]any)
	csi := dig(values, "proxmox", "csi").(map[string]any)
	if dig(csi, "gateway", "kubeconfigSecretName") != AdminKubeconfigSecretName(spec.ID) {
		t.Fatalf("gateway values = %v", csi["gateway"])
	}
	delete(csi, "gateway")
	if newValues, _ := json.Marshal(values); string(newValues) != string(oldValues) {
		t.Fatalf("other values changed:\n%s\n%s", oldValues, newValues)
	}
	if dig(api.apps[appKey], "spec", "destination") == nil {
		t.Fatal("the re-apply dropped the destination")
	}
	if _, err := svc.ClusterCSI(ctx, "pc-c-nothere"); !errors.Is(err, ErrNoCluster) {
		t.Fatalf("an unknown cluster: %v", err)
	}
	if err := svc.SwitchCSIGateway(ctx, "p1", "pc-c-nothere", "0.1.7", nil, nil, "ns only"); !errors.Is(err, ErrNoCluster) {
		t.Fatalf("the switch of an unknown cluster: %v", err)
	}
	// Deleted between the read and the apply: the API server answers the uid with a conflict, and no cluster is made.
	api.beforeApply = func() { delete(api.apps, appKey) }
	app := api.apps[appKey]
	if err := svc.SwitchCSIGateway(ctx, "p1", spec.ID, "0.1.7", nil, nil, "ns only"); !errors.Is(err, ErrNoCluster) || api.apps[appKey] != nil {
		t.Fatalf("a cluster deleted meanwhile: %v, application %v", err, api.apps[appKey])
	}
	api.apps[appKey] = app
	// The delete only starts then, and ArgoCD takes the cluster's objects first: the Application is still there with its uid.
	api.beforeApply = func() {
		api.apps[appKey] = jsonCopy(app)
		api.apps[appKey]["metadata"].(map[string]any)["deletionTimestamp"] = "2026-11-07T00:00:00Z"
	}
	if err := svc.PatchClusterValues(ctx, spec.ID, func(map[string]any) error { return nil }); !errors.Is(err, ErrNoCluster) {
		t.Fatalf("a cluster whose delete starts meanwhile: %v", err)
	}
	api.apps[appKey] = app
	// The apply is taken and the Application cannot be read again, or the caller goes away: the change is made, and its
	// caller must go on to clean up after it.
	api.beforeApply = func() { api.getAppErr = errors.New("i/o timeout") }
	if err := svc.PatchClusterValues(ctx, spec.ID, func(map[string]any) error { return nil }); err != nil {
		t.Fatalf("a change that cannot be read back: %v", err)
	}
	api.getAppErr = nil
	cctx, cancel := context.WithCancel(ctx)
	api.beforeApply = cancel
	if err := svc.PatchClusterValues(cctx, spec.ID, func(map[string]any) error { return nil }); err != nil {
		t.Fatalf("a change whose caller went away: %v", err)
	}
	cctx, cancel = context.WithCancel(ctx)
	api.beforeApply = func() { cancel(); delete(api.apps, appKey) }
	if err := svc.PatchClusterValues(cctx, spec.ID, func(map[string]any) error { return nil }); !errors.Is(err, ErrNoCluster) {
		t.Fatalf("a cluster deleted meanwhile, for a caller that went away: %v", err)
	}
	api.apps[appKey] = app
	// A cluster being deleted is not migrated: its release may have run, so new credentials or disk rows would stay.
	api.apps[appKey]["metadata"].(map[string]any)["deletionTimestamp"] = "2026-11-07T00:00:00Z"
	if _, err := svc.ClusterCSI(ctx, spec.ID); !errors.Is(err, ErrNoCluster) || !strings.Contains(err.Error(), "being deleted") {
		t.Fatalf("a cluster being deleted: err = %v", err)
	}
	delete(api.secrets, "pc-p1/"+CSIGatewaySecretName(spec.ID))
	if err := svc.SwitchCSIGateway(ctx, "p1", spec.ID, "0.1.7", nil, nil, "ns only"); !errors.Is(err, ErrNoCluster) || api.secrets["pc-p1/"+CSIGatewaySecretName(spec.ID)] != nil {
		t.Fatalf("the switch of a cluster being deleted: %v", err)
	}
	if err := svc.PatchClusterValues(ctx, spec.ID, func(map[string]any) error { return nil }); !errors.Is(err, ErrNoCluster) {
		t.Fatalf("a change of a cluster being deleted: %v", err)
	}
}

// The classes name the stores of the first node that has a worker of the first group: a node of the image without one
// may have another store. Without a worker anywhere it is the image's first node.
func TestClusterCSIFirstNode(t *testing.T) {
	ctx := context.Background()
	for want, placement := range map[string]map[string]any{"b": {"a": 0, "b": 1}, "a": nil} {
		api := newFakeAPI()
		svc := NewWithAPI(api, testCfg(), "svc-1")
		spec := testSpec()
		if _, err := svc.CreateCluster(ctx, spec, ClusterSecrets{Cloud: map[string]string{"token": "t"}}); err != nil {
			t.Fatal(err)
		}
		values := dig(api.apps["argocd/"+spec.ID], "spec", "source", "helm", "valuesObject").(map[string]any)
		group := map[string]any{"name": "w", "machineCount": 0, "machineImageId": "a=1,b=2"}
		if placement != nil {
			group["machineCount"], group["machinePlacement"] = 1, placement
		}
		values["nodeGroups"] = []any{group}
		if got, err := svc.ClusterCSI(ctx, spec.ID); err != nil || got.FirstNode != want {
			t.Errorf("placement %v: first node %q (%v), want %q", placement, got.FirstNode, err, want)
		}
	}
}

// Where a cluster's controller runs: "tenant" is the older controller, which can be moved to the gateway. On a provider
// with shared workers it is where it belongs, so the list says "shared".
func TestClusterPinBlockVolumes(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI()
	spec := testSpec()
	spec.Infra.StorageClasses = []StorageClass{{Name: "std", Storage: "local-zfs"}}
	if _, err := NewWithAPI(api, testCfg(), "svc-1").CreateCluster(ctx, spec, ClusterSecrets{Cloud: map[string]string{"token": "t"}}); err != nil {
		t.Fatal(err)
	}
	shared := testCfg()
	shared.Defaults.Shared = &SharedWorkers{Pool: "p"}
	for want, cfg := range map[string]Config{"tenant": testCfg(), "shared": shared} {
		if pins, err := NewWithAPI(api, cfg, "svc-1").ListClusterPins(ctx); err != nil || len(pins) != 1 || pins[0].BlockVolumes != want {
			t.Errorf("pins %+v (%v), want %s", pins, err, want)
		}
	}
}

// Both reads of a cluster answer with the Proxmox provider recorded at its create, on the cloud secret and on the marker.
// One of the two is enough, two that differ and one that cannot be read are errors: taken for none, a change of the cluster
// would go to another Proxmox.
func TestClusterReadsCarryTheComputeRecord(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI()
	svc := NewWithAPI(api, testCfg(), "svc-1")
	spec := testSpec()
	if _, err := svc.CreateCluster(ctx, spec, ClusterSecrets{Cloud: map[string]string{"token": "t"}, ComputeServiceID: "pve-b"}); err != nil {
		t.Fatal(err)
	}
	record := func(name, compute string) { // "" for a Secret that is gone
		delete(api.secretObjs, "pc-p1/"+name)
		if compute != "" {
			_ = api.ApplySecret(ctx, "pc-p1", name, nil, nil, map[string]string{annotationComputeService: compute})
		}
	}
	for _, c := range []struct{ cloud, marker, want string }{{"pve-b", "pve-b", "pve-b"}, {"", "pve-b", "pve-b"}, {"pve-b", "", "pve-b"}, {"", "", ""}, {"pve-a", "pve-b", "409"}} {
		record(CloudSecretName(spec.ID), c.cloud)
		record(MarkerSecretName(spec.ID), c.marker)
		csi, err := svc.ClusterCSI(ctx, spec.ID)
		network, nerr := svc.ClusterNetwork(ctx, spec.ID)
		if c.want == "409" {
			var he *httpx.HTTPError
			if !errors.As(err, &he) || he.Status != 409 || !errors.As(nerr, &he) || he.Status != 409 {
				t.Errorf("records %+v: %v, %v, want 409", c, err, nerr)
			}
			continue
		}
		if err != nil || nerr != nil || csi.ComputeServiceID != c.want || network.ComputeServiceID != c.want || network.ProjectID != "p1" {
			t.Errorf("records %+v: %+v %v, %+v %v", c, csi, err, network, nerr)
		}
	}
	broken := NewWithAPI(noSecrets{api}, testCfg(), "svc-1")
	if _, err := broken.ClusterCSI(ctx, spec.ID); err == nil {
		t.Error("ClusterCSI took a record it cannot read for none")
	}
	if _, err := broken.ClusterNetwork(ctx, spec.ID); err == nil {
		t.Error("ClusterNetwork took a record it cannot read for none")
	}
}

type noSecrets struct{ *fakeAPI }

func (noSecrets) SecretAnnotations(context.Context, string, string) (map[string]string, error) {
	return nil, errors.New("the API server does not answer")
}

// The record is read by the names of its Secrets: a namespace whose Secrets make a longer list than the client reads
// (8 MiB) does not stop the changes of its clusters.
func TestComputeRecordInALargeNamespace(t *testing.T) {
	const id = "pc-c-abcd1234"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/applications/"+id):
			fmt.Fprintf(w, `{"metadata":{"name":%q,"labels":{%q:"p1",%q:"svc-1",%q:%q}}}`, id, LabelProject, LabelService, LabelManagedBy, ManagedByValue)
		case strings.HasSuffix(r.URL.Path, "/secrets/"+CloudSecretName(id)):
			fmt.Fprintf(w, `{"metadata":{"annotations":{%q:"pve-b"}}}`, annotationComputeService)
		case strings.HasSuffix(r.URL.Path, "/secrets"):
			fmt.Fprintf(w, `{"items":[{"data":{"x":%q}}]}`, strings.Repeat("A", 9<<20))
		default:
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client, err := kamajik8s.New(fmt.Sprintf("{current-context: c, clusters: [{name: c, cluster: {server: %q}}], contexts: [{name: c, context: {cluster: c, user: c}}], users: [{name: c, user: {token: t}}]}", srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := NewWithAPI(client, testCfg(), "svc-1").ClusterNetwork(context.Background(), id); err != nil || got.ComputeServiceID != "pve-b" {
		t.Errorf("the record beside 9 MiB of other Secrets: %+v %v", got, err)
	}
}
