package platformlife

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// The delete-data approval: only the exact phrase confirms a stateful feature's data may be deleted.
func TestConfirmDeleteData(t *testing.T) {
	if ok, err := ConfirmDeleteData(""); ok || err != nil {
		t.Errorf("empty: %v %v", ok, err)
	}
	if ok, err := ConfirmDeleteData(DeleteDataApproval); !ok || err != nil {
		t.Errorf("the phrase: %v %v", ok, err)
	}
	for _, bad := range []string{"delete", "Delete the data", "delete the data ", "yes", "remove lab"} {
		if ok, err := ConfirmDeleteData(bad); ok || err != ErrBadDeleteData {
			t.Errorf("%q: %v %v", bad, ok, err)
		}
	}
}

// built is a StoreHeldBy of an installation whose stores a run built.
var built = []string{"the recorded component objectstore"}

// Settings: a store pair a run built is preserved on every save, and turning it off needs the deleteData approval. The
// approval accepts only a disabled block without extra data; it never enables or edits a pair.
func TestPreserveObjectStoreApproval(t *testing.T) {
	on := ObjectStoreSpec{Enabled: true, TenantSizeGiB: 100, InternalCapacityGiB: 50, Host: "s3.example.org"}
	off := ObjectStoreSpec{}
	stored := Spec{ObjectStore: &on}
	// Without the approval an off is refused, also to a bare disabled block.
	for _, req := range []*ObjectStoreSpec{&off, {Enabled: false, TenantSizeGiB: 100}, {Enabled: true}, {}} {
		s := Spec{ObjectStore: req}
		if err := s.PreserveObjectStore(&stored, built, false); !errors.Is(err, ErrObjectStorePreserved) {
			t.Errorf("without approval %+v: %v", req, err)
		}
	}
	// With the approval only a bare disabled block is accepted.
	for _, req := range []*ObjectStoreSpec{{Enabled: false, TenantSizeGiB: 100}, {Enabled: true}, {Enabled: true, TenantSizeGiB: 99}} {
		s := Spec{ObjectStore: req}
		if err := s.PreserveObjectStore(&stored, built, true); !errors.Is(err, ErrObjectStorePreserved) {
			t.Errorf("with approval, invalid %+v: %v", req, err)
		}
	}
	s := Spec{ObjectStore: &off}
	if err := s.PreserveObjectStore(&stored, built, true); err != nil || !s.ObjectStore.equal(&off) {
		t.Errorf("approved off: %v %+v", err, s.ObjectStore)
	}
	// The approval cannot create or change an enabled pair: over a disabled block it is refused, and over a missing
	// one only the BOM's own store declaration decides (this release's BOM declares the store components, so a new
	// installation may turn the pair on without any approval; a BOM without them refuses it whatever the approval).
	for _, prev := range []*ObjectStoreSpec{{}, &off} {
		st := Spec{ObjectStore: prev}
		req := Spec{ObjectStore: &on}
		if err := req.PreserveObjectStore(&st, built, true); !errors.Is(err, ErrObjectStorePreserved) {
			t.Errorf("approval enabled a pair over %+v: %v", prev, err)
		}
	}
	overrideCurrent(t, Embedded{SHA256: "no-store", BOM: withoutStores(t, embedded(t))})
	for _, prev := range []*ObjectStoreSpec{nil, {}, &off} {
		st := Spec{ObjectStore: prev}
		req := Spec{ObjectStore: &on}
		if err := req.PreserveObjectStore(&st, built, true); !errors.Is(err, ErrObjectStorePreserved) {
			t.Errorf("a BOM without the store components enabled a pair over %+v: %v", prev, err)
		}
	}
	// Missing never answers with the block kept: it is refused, naming what holds it, approval or not.
	for _, approved := range []bool{false, true} {
		for _, prev := range []*ObjectStoreSpec{&on, &off} {
			drop := Spec{}
			if err := drop.PreserveObjectStore(&Spec{ObjectStore: prev}, built, approved); !errors.Is(err, ErrObjectStorePreserved) || !strings.Contains(err.Error(), built[0]) {
				t.Errorf("missing over %+v, approval %v: %v", prev, approved, err)
			}
		}
	}
}

// The store records: the approval's cleanup drops both stores' component rows, volumes and claim journal, and
// nothing else.
func TestDropStoreRecords(t *testing.T) {
	st := Status{
		Components: []ComponentStatus{{Name: "cilium", Cluster: ClusterWorkload}, {Name: objectStoreTenant, Cluster: ClusterWorkload}, {Name: objectStoreInternal, Cluster: ClusterWorkload}},
		Volumes:    []Volume{{Component: "kamaji-etcd", Handle: "h1"}, {Component: objectStoreTenant, Handle: "h2"}, {Component: objectStoreInternal, Handle: "h3"}},
		StoreClaims: &StoreClaimJournal{
			InstallationID: "pi-01234567", RunID: "pr-0123456789abcdef",
		},
	}
	in := &Installation{Status: st}
	if !in.ObjectStoreBlocked() {
		t.Fatal("fixture is not blocked")
	}
	in.Status.dropStoreRecords()
	if in.ObjectStoreBlocked() || len(in.Status.Components) != 1 || in.Status.Components[0].Name != "cilium" ||
		len(in.Status.Volumes) != 1 || in.Status.Volumes[0].Component != "kamaji-etcd" || in.Status.StoreClaims != nil {
		t.Errorf("left behind: %+v", in.Status)
	}
}

// Feature selection from the settings: BOM.For selects the object store pair and the services gateway only when the
// store block is enabled, the sandbox chart only with shared sandboxes, and both together when both are on.
func TestFeatureSelectionFromSettings(t *testing.T) {
	base := withoutStores(t, embedded(t)) // a BOM of a release that does not declare the store components
	b := withStoreGateway(t, base)        // both stores, the gateway, and the shipped sandbox chart
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	names := func(bom *BOM) []string {
		var out []string
		for _, c := range bom.Components {
			if c.Cluster == ClusterWorkload && (c.Feature != "" || c.Name == servicesGateway) {
				out = append(out, c.Name)
			}
		}
		return out
	}
	store := &ObjectStoreSpec{Enabled: true}
	for name, tc := range map[string]struct {
		spec Spec
		want []string
	}{
		"none":                     {Spec{}, nil},
		"disabled store":           {Spec{ObjectStore: &ObjectStoreSpec{}}, nil},
		"store":                    {Spec{ObjectStore: store}, []string{objectStoreTenant, objectStoreInternal, servicesGateway}},
		"shared sandbox":           {Spec{Sandbox: sharedSandbox()}, []string{FeatureSandbox}},
		"separate sandbox":         {Spec{Sandbox: separateSandbox()}, nil},
		"store and shared sandbox": {Spec{ObjectStore: store, Sandbox: sharedSandbox()}, []string{FeatureSandbox, objectStoreTenant, objectStoreInternal, servicesGateway}},
		"store and separate":       {Spec{ObjectStore: store, Sandbox: separateSandbox()}, []string{objectStoreTenant, objectStoreInternal, servicesGateway}},
	} {
		t.Run(name, func(t *testing.T) {
			got := names(b.For(tc.spec))
			if !slices.Equal(got, tc.want) {
				t.Errorf("selected %v, want %v", got, tc.want)
			}
			// The embedded BOM is never edited.
			if len(b.Components) != len(base.Components)+3 {
				t.Fatalf("BOM changed: %d components", len(b.Components))
			}
		})
	}
	// A BOM without the sandbox chart still selects only the store components.
	if got := names(withStoreGateway(t, plain(t)).For(Spec{})); len(got) != 0 {
		t.Errorf("no store enabled: %v", got)
	}
}

// The capacity row counts the selected optional stateful components on the system group: the whole set on every
// system node (they may share a node), and nothing when the feature is not selected.
func TestStatefulSystemMemory(t *testing.T) {
	const gOneMachineMiB = 4096 // the system group machine's size in validInstallation
	in := validInstallation(t)
	g := &in.Spec.Clusters[0].NodeGroups[0]
	g.Nodes, g.Count = []string{"pve1", "pve2"}, 2
	before, _ := in.PlannedMemoryMiB()
	baseline := before

	// The shipped BOM has no stateful feature: nothing changes.
	if got := in.optionalMiB(GroupSystem); got != 0 {
		t.Fatalf("shipped BOM counts %d MiB", got)
	}
	// A BOM with the store pair selects it only when the settings enable the block.
	bom := Embedded{SHA256: "test", BOM: withStoreGateway(t, embedded(t))}
	overrideCurrent(t, bom)
	in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true}
	if got, want := in.optionalMiB(GroupSystem), 2*statefulComponentMiB; got != want {
		t.Fatalf("store pair: %d MiB, want %d", got, want)
	}
	need, _ := in.PlannedMemoryMiB()
	for _, node := range []string{"pve1", "pve2"} {
		if need[node]-before[node] != 2*statefulComponentMiB {
			t.Errorf("%s: need %d (was %d)", node, need[node], before[node])
		}
	}
	// A node with no system machine counts none of it.
	g.Nodes, g.Count = []string{"pve1"}, 1
	need, _ = in.PlannedMemoryMiB()
	// pve2 loses its system machine; pve1 holds both machines and the whole store pair's share.
	if need["pve1"]-baseline["pve1"] != 2*statefulComponentMiB || need["pve2"] != baseline["pve2"]-gOneMachineMiB {
		t.Errorf("one system node: %v, before %v", need, before)
	}
	// Disabled: not selected, nothing counted.
	in.Spec.ObjectStore = &ObjectStoreSpec{}
	if got := in.optionalMiB(GroupSystem); got != 0 {
		t.Errorf("disabled store counts %d MiB", got)
	}
}

// A run with the deleteData approval goes past the object_store_preserved refusal and deletes the store's data. Without
// it the run is refused exactly as before. The approval never lets a run that keeps or enables the stores proceed.
func TestDeleteDataApprovalGatesRuns(t *testing.T) {
	// A build whose BOM declares no store components keeps every recorded pair blocked; its BOM is the gate here.
	overrideCurrent(t, Embedded{SHA256: "no-store", BOM: withoutStores(t, embedded(t))})
	store := func(in *Installation) {
		in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true, TenantSizeGiB: 100, InternalCapacityGiB: 50}
		in.Status.Components = []ComponentStatus{{Name: "cilium", Cluster: ClusterWorkload}, {Name: objectStoreTenant, Cluster: ClusterWorkload}}
		in.Status.Volumes = []Volume{{Component: objectStoreTenant, Handle: "lab/pve1/local-lvm/vm-9999-pvc-store"}}
	}
	for _, kind := range []string{RunApply, RunRemove} {
		t.Run(kind+"/without approval", func(t *testing.T) {
			p := newPlatform(t, kind)
			p.mutate(func(r *Run, in *Installation, _ *Secrets) { store(in) })
			if kind == RunRemove {
				p.upTo(StageRemoveSecrets)
			}
			_, before, _ := p.state.snapshot()
			if end := p.once(); end != "fail:object_store_preserved" || p.disabled != 0 || len(p.pve.writes) != 0 {
				t.Fatalf("without approval: %s, disabled=%d, PVE writes=%d", end, p.disabled, len(p.pve.writes))
			}
			_, after, _ := p.state.snapshot()
			if !reflect.DeepEqual(before.Status.Volumes, after.Status.Volumes) || !after.ObjectStoreBlocked() {
				t.Fatal("refused run lost store records")
			}
		})
	}
	// A Remove with the approval deletes the recorded store volume with the CSI token and completes.
	p := newPlatform(t, RunRemove)
	p.mutate(func(r *Run, in *Installation, _ *Secrets) {
		store(in)
		in.Status.Clusters = []ClusterStatus{{Name: ClusterName}}
		in.Status.Providers = &ProviderIDs{Kubernetes: "svc-kamaji", Database: "svc-dbaas"}
		r.DeleteData = true
	})
	p.seed.put(appsPath+"pc-platform", meta("pc-platform", nil))
	p.pve.disks = append(p.pve.disks, "vm-9999-pvc-store")
	p.pve.vms[120].cfg["protection"] = "1"
	p.seed.mu.Lock()
	for k := range p.seed.objs {
		if strings.HasPrefix(k, capiNS+"machines/") {
			delete(p.seed.objs, k)
		}
	}
	p.seed.mu.Unlock()
	p.only(StageRemoveCluster)
	if end := p.until(8); end != "complete" {
		t.Fatalf("approved remove: %s: %+v", end, p.stage(StageRemoveCluster))
	}
	if slices.Contains(p.pve.disks, "vm-9999-pvc-store") || !slices.Contains(p.pve.disks, "vm-9999-pvc-tenant") {
		t.Fatalf("volumes after remove: %v", p.pve.disks)
	}
	// An apply with the approval that still enables the stores is refused before anything happens.
	p = newPlatform(t, RunApply)
	p.mutate(func(r *Run, in *Installation, _ *Secrets) { store(in); r.DeleteData = true })
	_, before, _ := p.state.snapshot()
	if end := p.once(); end != "fail:object_store_preserved" || len(p.pve.writes) != 0 || p.disabled != 0 {
		t.Fatalf("approved apply with stores still enabled: %s", end)
	}
	_, after, _ := p.state.snapshot()
	if !reflect.DeepEqual(before.Status.Volumes, after.Status.Volumes) {
		t.Fatal("refused apply lost store records")
	}
	// An apply whose settings turned the stores off with the approval reconciles normally: the store components are
	// not in the render, the store Application is deleted with the cascade, the recorded volume goes and the records
	// drop.
	p = newPlatform(t, RunApply)
	p.upTo(stageSeedPlatform)
	p.mutate(func(r *Run, in *Installation, _ *Secrets) {
		in.Spec.ObjectStore = &ObjectStoreSpec{}
		in.Status.Components = append(in.Status.Components, ComponentStatus{Name: objectStoreTenant, Cluster: ClusterWorkload})
		in.Status.Volumes = append(in.Status.Volumes, Volume{Component: objectStoreTenant, Handle: "lab/pve1/local-lvm/vm-9999-pvc-store"})
		r.DeleteData = true
	})
	p.seed.put(appsPath+ClusterName+"-"+objectStoreTenant, meta(ClusterName+"-"+objectStoreTenant, nil))
	p.seed.put(appsPath+ClusterName+"-"+servicesGateway, meta(ClusterName+"-"+servicesGateway, nil))
	p.pve.disks = append(p.pve.disks, "vm-9999-pvc-store")
	if end := p.until(30); end != "complete" {
		t.Fatalf("approved switch-off apply: %s: %+v", end, p.stage(stageCluster))
	}
	_, in, _ := p.state.snapshot()
	if in.ObjectStoreBlocked() || p.seed.obj(appsPath+ClusterName+"-"+objectStoreTenant) != nil || p.seed.obj(appsPath+ClusterName+"-"+servicesGateway) != nil ||
		slices.Contains(p.pve.disks, "vm-9999-pvc-store") {
		t.Fatalf("after switch-off: blocked=%v apps=%v/%v disks=%v", in.ObjectStoreBlocked(), p.seed.obj(appsPath+ClusterName+"-"+objectStoreTenant),
			p.seed.obj(appsPath+ClusterName+"-"+servicesGateway), p.pve.disks)
	}
	if slices.ContainsFunc(in.Status.Components, func(c ComponentStatus) bool { return isStoreComponent(c.Name) }) || slices.ContainsFunc(in.Status.Volumes, func(v Volume) bool { return isStoreComponent(v.Component) }) {
		t.Fatalf("store records left: %+v", in.Status)
	}
	// Without the approval the same settings are refused (409 at the save; the run gate keeps an already stored one).
	p = newPlatform(t, RunApply)
	p.upTo(stageSeedPlatform)
	p.mutate(func(r *Run, in *Installation, _ *Secrets) {
		in.Spec.ObjectStore = &ObjectStoreSpec{}
		in.Status.Components = append(in.Status.Components, ComponentStatus{Name: objectStoreTenant, Cluster: ClusterWorkload})
	})
	if end := p.until(3); end != "fail:object_store_preserved" || len(p.pve.writes) != 0 {
		t.Fatalf("unapproved switch-off apply: %s", end)
	}
}

// An approved deleteData run drops only the object_store_preserved row of the preflight: with another check failing
// (here every Proxmox read fails), stage validate still fails preflight_failed.
func TestApprovedDeleteDataKeepsOtherPreflightChecks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"errors":{"fake":"nothing here"}}`))
	}))
	defer srv.Close()
	f := &preflightPVE{}
	pf := Preflight{Installation: validInstallation(t), Site: Site{CIDRPool: "10.100.0.0/16"},
		Portal: &pve.Service{C: f.client(t, srv.URL, pve.DefaultPlatformTokenID), ServiceID: "svc-pve"}}
	e := newEnv(t, RunApply)
	e.r.Preflight = func(ctx context.Context, in *Installation) ([]Check, error) { return pf.Run(ctx), nil }
	e.mutate(func(r *Run, in *Installation, _ *Secrets) {
		in.Status.Volumes = []Volume{{Component: objectStoreTenant, PVC: "private/claim"}}
		r.DeleteData = true
	})
	// The store row is still one of the preflight rows, and the others are read and kept.
	pf.Installation.Status.Volumes = []Volume{{Component: objectStoreTenant, PVC: "private/claim"}}
	rows := checkMap(pf.Run(t.Context()))
	if rows[CodeObjectStorePreserved].Status != CheckFail || len(rows) < 3 {
		t.Fatalf("preflight rows: %+v", rows)
	}
	if end := e.once(); end != "fail:"+CodePreflightFailed {
		t.Fatalf("approved run with a failing check: %s", end)
	}
}
