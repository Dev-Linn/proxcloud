package platformlife

// objectstore_running_test.go — object storage on a platform that already runs: a Remove beside its data, the attach
// of its provider, the gateway address among the live Services, the volumes of others and the plan of the first enable.

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// storeRecords are the records a run can leave of the store pair, one at a time and as a completed pair leaves them.
func storeRecords() map[string]func(*Status) {
	complete := func(st *Status) {
		r := StoreClaimReceipt{Namespace: "ns", SizeGiB: 1, Sent: true, UID: "u", ResourceVersion: "1"}
		st.StoreClaims = &StoreClaimJournal{InstallationID: inID, RunID: "pr-0123456789abcdef", Tenant: r, Internal: r}
	}
	return map[string]func(*Status){
		"claim journal": complete,
		"component": func(st *Status) {
			st.Components = []ComponentStatus{{Name: objectStoreInternal, Cluster: ClusterWorkload}}
		},
		"volume": func(st *Status) {
			st.Volumes = []Volume{{Component: objectStoreTenant, Handle: "lab/pve1/local-lvm/vm-9999-pvc-store"}}
		},
		"bootstrap marker": func(st *Status) { st.StoreBootstrapDone = true },
		"store status":     func(st *Status) { st.ObjectStore = &ObjectStoreStatus{TLSMode: StoreTLSInternal} },
		"completed pair": func(st *Status) {
			complete(st)
			st.Components = []ComponentStatus{{Name: objectStoreTenant, Cluster: ClusterWorkload}, {Name: objectStoreInternal, Cluster: ClusterWorkload}}
			st.Volumes = []Volume{{Component: objectStoreTenant, Handle: "lab/pve1/local-lvm/vm-9999-pvc-store"}}
			st.StoreBootstrapDone, st.ObjectStore = true, &ObjectStoreStatus{TLSMode: StoreTLSInternal}
		},
	}
}

// A Remove deletes every recorded volume, so any store record refuses it without the approval, also the records of an
// enabled pair a run completed. The runner asks again: a Remove that an earlier portal started, which has no approval,
// ends before it disables a provider or writes anything. An apply of the completed pair goes on.
func TestRemoveKeepsStoresWithoutApproval(t *testing.T) {
	for name, record := range storeRecords() {
		for _, enabled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/enabled=%v", name, enabled), func(t *testing.T) {
				p := newPlatform(t, RunRemove)
				p.pve.disks = append(p.pve.disks, "vm-9999-pvc-store")
				p.mutate(func(r *Run, in *Installation, _ *Secrets) {
					in.Status.Clusters = []ClusterStatus{{Name: ClusterName}}
					if enabled {
						in.Spec.ObjectStore = storeRunInstallation(t).Spec.ObjectStore
					}
					record(&in.Status)
					r.Confirmed = true // the typed confirmation is no consent to lose data
				})
				_, in, _ := p.state.snapshot()
				if err := in.storeRefusal(RunRemove, false); !errors.Is(err, ErrObjectStorePreserved) || !strings.Contains(err.Error(), DeleteDataApproval) {
					t.Errorf("a new Remove: %v", err)
				}
				if err := in.storeRefusal(RunRemove, true); err != nil {
					t.Errorf("an approved Remove: %v", err)
				}
				if err := in.storeRefusal(RunApply, false); enabled && err != nil {
					t.Errorf("an ordinary apply: %v", err)
				}
				end := p.once()
				if end != "fail:"+CodeObjectStorePreserved || p.disabled != 0 || p.k8sWrites() != 0 || len(p.pve.writes) != 0 || !slices.Contains(p.pve.disks, "vm-9999-pvc-store") {
					t.Fatalf("end %s, disabled %d, writes %v %v %v, disks %v", end, p.disabled, p.seed.writes, p.wl.writes, p.pve.writes, p.pve.disks)
				}
				_, after, _ := p.state.snapshot()
				if !in.Status.storeInventory().matches(&after.Status) || after.Status.StoreBootstrapDone != in.Status.StoreBootstrapDone || !reflect.DeepEqual(after.Status.ObjectStore, in.Status.ObjectStore) {
					t.Fatalf("records lost: %+v", after.Status)
				}
			})
		}
	}
}

// A store volume that no run recorded is found while the cluster is read: the Remove stops before it disables,
// records or deletes anything. With the approval the volume is recorded and goes with the others.
func TestRemoveStopsAtAnUnrecordedStoreVolume(t *testing.T) {
	start := func(approved bool) *platform {
		p := removal(t)
		route, err := embedded(t).storeGateway()
		if err != nil {
			t.Fatal(err)
		}
		p.mutate(func(r *Run, in *Installation, _ *Secrets) {
			in.Spec.ObjectStore, r.DeleteData = storeRunInstallation(t).Spec.ObjectStore, approved
		})
		p.wl.put("/api/v1/persistentvolumes/pvc-store", map[string]any{"spec": map[string]any{"claimRef": map[string]any{"namespace": route.Tenant, "name": "objectstore-data"},
			"csi": map[string]any{"driver": csiDriver, "volumeHandle": "lab/pve1/local-lvm/vm-9999-pvc-store"}}})
		p.pve.disks = append(p.pve.disks, "vm-9999-pvc-store")
		return p
	}
	p := start(false)
	if end := p.once(); end != "fail:"+CodeObjectStorePreserved || p.disabled != 0 || p.k8sWrites() != 0 || len(p.pve.writes) != 0 || !slices.Contains(p.pve.disks, "vm-9999-pvc-store") {
		t.Fatalf("end %s, disabled %d, writes %v %v %v", end, p.disabled, p.seed.writes, p.wl.writes, p.pve.writes)
	}
	p = start(true)
	p.once()
	if _, in, _ := p.state.snapshot(); p.disabled == 0 || !slices.ContainsFunc(in.Status.Volumes, func(v Volume) bool { return v.Component == objectStoreTenant }) {
		t.Fatalf("approved: %+v, volumes %+v", p.stage(StageRemoveCluster), in.Status.Volumes)
	}
}

// The object storage provider has its own record of the attach choice (status.objectStoreAttach): the apply that
// registers it on a platform that runs applies the choice to it alone, once; a choice it could not take is tried again;
// v0.16.0 applied the choice to all three together on a first install, so its record is not applied a second time.
func TestObjectStoreProviderAttachesOnARunningPlatform(t *testing.T) {
	const k8s, db, s3 = "svc-kamaji", "svc-dbaas", "svc-rustfs"
	overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: storeRunFixture(t)})
	for name, tc := range map[string]struct {
		spec, tenants, store string
		registered, refused  bool // the provider is recorded already; it cannot take the choice
		calls                []string
		wantTenants, want    string
	}{
		"first enable, all":                  {AttachAll, AttachAll, "", false, false, []string{s3}, AttachAll, AttachAll},
		"first enable, new":                  {AttachNew, AttachNew, "", false, false, []string{s3}, AttachNew, AttachNew},
		"first enable, none":                 {AttachNone, "", "", false, false, nil, "", AttachNone},
		"first enable, not taken":            {AttachAll, AttachAll, "", false, true, []string{s3}, AttachAll, AttachNone},
		"tried again":                        {AttachAll, AttachAll, AttachNone, true, false, []string{s3}, AttachAll, AttachAll},
		"applied before":                     {AttachAll, AttachAll, AttachAll, true, false, nil, AttachAll, AttachAll},
		"first install":                      {AttachAll, "", "", false, false, []string{k8s, db, s3}, AttachAll, AttachAll},
		"first install, store not taken":     {AttachAll, "", "", false, true, []string{k8s, db, s3}, AttachAll, AttachNone},
		"v0.16.0 first install":              {AttachAll, AttachAll, "", true, false, nil, AttachAll, AttachAll},
		"v0.16.0 first install, taken back":  {AttachNone, AttachAll, "", true, false, []string{k8s, db, s3}, AttachNone, AttachNone},
		"v0.16.0 without a choice, then all": {AttachAll, "", "", true, false, []string{k8s, db, s3}, AttachAll, AttachAll},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(t, RunApply)
			p.only(stageRegister)
			var calls []string
			p.r.Attach = func(_ context.Context, _, service, choice, _ string) (bool, string, error) {
				if choice != tc.spec {
					t.Errorf("%s got %s", service, choice)
				}
				calls = append(calls, service)
				return !(tc.refused && service == s3), "note", nil
			}
			p.mutate(func(r *Run, in *Installation, sec *Secrets) {
				r.BOM.SHA256 = "store-bom"
				in.Spec.ObjectStore = storeRunInstallation(t).Spec.ObjectStore
				in.Spec.ObjectStore.CACert = "-----BEGIN CERTIFICATE-----\nCA\n"
				in.Spec.Tenants.Attach, in.Status.TenantsAttach, in.Status.ObjectStoreAttach = tc.spec, tc.tenants, tc.store
				in.Status.StoreBootstrapDone = true
				in.Status.Providers = &ProviderIDs{Kubernetes: k8s, Database: db}
				if tc.registered {
					in.Status.Providers.ObjectStorage = s3
				}
				sec.StoreRoots, _ = storeRoots(nil)
			})
			if end := p.once(); end != "complete" {
				t.Fatalf("end %s %+v", end, p.stage(stageRegister))
			}
			_, in, _ := p.state.snapshot()
			if !slices.Equal(calls, tc.calls) || in.Status.TenantsAttach != tc.wantTenants || in.Status.ObjectStoreAttach != tc.want {
				t.Fatalf("attached %v, recorded %q and %q", calls, in.Status.TenantsAttach, in.Status.ObjectStoreAttach)
			}
			// The next apply repeats only what was not taken.
			calls = nil
			p.again(stageRegister)
			if end := p.once(); end != "complete" || (len(calls) != 0) != tc.refused || slices.Contains(calls, k8s) {
				t.Fatalf("second apply: %s, attached %v", end, calls)
			}
		})
	}
}

// A save refuses a gateway address ArgoCD or sandbox-proxy has, in the settings or (for a new address) as a run
// recorded it, and the other way round. What v0.16.0 stored like that does not stop a save of other settings.
func TestStoreGatewayAddressTakenAtSave(t *testing.T) {
	const gw = "10.200.200.205"
	argo := func(ip string) *ArgoCDAccess { return &ArgoCDAccess{Address: ip, Sources: []string{"192.0.2.0/24"}} }
	proxy := func(ip string) *SandboxSpec { s := sharedSandbox(); s.ProxyAddress = ip; return s }
	noStore := func(s *Spec) { s.ObjectStore = nil }
	for name, tc := range map[string]struct {
		edit   func(*Installation)
		stored func(*Spec) // nil: the spec as edited is the stored one
		want   string
	}{
		"free":                          {func(*Installation) {}, noStore, ""},
		"ArgoCD's":                      {func(in *Installation) { in.Spec.Access.ArgoCD = argo(gw) }, noStore, "spec.access.argocd.address"},
		"sandbox-proxy's":               {func(in *Installation) { in.Spec.Sandbox = proxy(gw) }, noStore, "spec.sandbox.proxyAddress"},
		"sandboxes are off":             {func(in *Installation) { in.Spec.Sandbox = proxy(gw); in.Spec.Sandbox.Placement = SandboxOff }, noStore, ""},
		"ArgoCD still has it":           {func(in *Installation) { in.Status.ArgoCDURL = "https://" + gw }, noStore, "the address the platform's ArgoCD has"},
		"sandbox-proxy still has it":    {func(in *Installation) { in.Status.Sandbox = &SandboxStatus{ProxyAddress: gw} }, noStore, "the address sandbox-proxy has"},
		"ArgoCD moves onto the store's": {func(in *Installation) { in.Spec.Access.ArgoCD = argo(gw) }, func(s *Spec) { s.Access.ArgoCD = argo("10.200.200.206") }, "spec.access.argocd.address"},
		"stored by v0.16.0":             {func(in *Installation) { in.Spec.Access.ArgoCD = argo(gw) }, nil, ""},
		"stored by v0.16.0, ArgoCD moves away": {func(in *Installation) {
			in.Status.ArgoCDURL = "https://" + gw
			in.Spec.Access.ArgoCD = argo("10.200.200.206")
		},
			func(s *Spec) { s.Access.ArgoCD = argo(gw) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			in := storeRunInstallation(t)
			tc.edit(in)
			stored := in.Spec
			if tc.stored != nil {
				tc.stored(&stored)
			}
			msg := ""
			if err := in.ValidateForSave(&stored); err != nil {
				msg = err.Error()
			}
			if tc.want == "" && strings.Contains(msg, "spec.objectStore.gatewayIP") || tc.want != "" && !strings.Contains(msg, "spec.objectStore.gatewayIP "+gw+" is already "+tc.want) {
				t.Fatalf("save: %s", msg)
			}
		})
	}
	// The Check and a run read the settings as they are: the clash v0.16.0 stored fails there.
	in := storeRunInstallation(t)
	in.Spec.Access.ArgoCD = argo(gw)
	if err := in.Validate(); err == nil || !strings.Contains(err.Error(), "is already spec.access.argocd.address") {
		t.Fatalf("Validate: %v", err)
	}
}

func lbService(ns, name, ip string) map[string]any {
	return map[string]any{"metadata": map[string]any{"namespace": ns, "name": name}, "spec": map[string]any{"type": "LoadBalancer"},
		"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": ip}}}}}
}

// The live Services: any LoadBalancer Service but the gateway chart's own two that has the address, or asks for it,
// fails the Check row and ends the run for good before a namespace, claim or journal exists. A read that fails is said.
func TestStoreGatewayAddressAmongLiveServices(t *testing.T) {
	const gw = "10.200.200.205"
	asks := lbService("tenants", "api", "")
	delete(asks, "status")
	asks["metadata"].(map[string]any)["annotations"] = map[string]any{"metallb.io/loadBalancerIPs": gw}
	internal := lbService("tenants", "api", gw)
	internal["spec"] = map[string]any{"type": "ClusterIP"}
	for name, tc := range map[string]struct {
		svcs   []map[string]any
		status string
		kind   int // of the run's error; -1: the claims are created
		names  string
	}{
		"free":                        {[]map[string]any{lbService("tenants", "api", "10.200.200.206"), internal}, CheckOK, -1, ""},
		"the gateway's own":           {[]map[string]any{lbService("platform-edge", "gateway-services-gateway", gw), lbService("platform-edge", "gateway-services-gateway-admin", gw), asks}, CheckOK, -1, ""},
		"a database":                  {[]map[string]any{lbService("pc-db-p1", "pg-rw", gw)}, CheckFail, kindFail, "pc-db-p1/pg-rw"},
		"asked for":                   {[]map[string]any{asks}, CheckFail, kindFail, "tenants/api"},
		"sandbox-proxy":               {[]map[string]any{lbService(sandboxNamespace, "sandbox-proxy", gw)}, CheckWarn, kindWait, "sandbox-proxy"},
		"another of the namespace":    {[]map[string]any{lbService("platform-edge", "other", gw)}, CheckFail, kindFail, "platform-edge/other"},
		"ArgoCD, which moves away":    {[]map[string]any{lbService(argoNamespace, argoServer, gw)}, CheckWarn, kindWait, "argocd/argocd-server"},
		"the Services cannot be read": {nil, CheckWarn, kindFail, "Services"},
	} {
		t.Run(name, func(t *testing.T) {
			b := storeRunFixture(t)
			overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: b})
			x, wl, p := storeClaimsFixture(t)
			for i, s := range tc.svcs {
				p.wl.put(fmt.Sprintf("/api/v1/services/s%d", i), s)
			}
			if tc.svcs == nil {
				wl = refuseServices(t)
			}
			row := checkMap(Preflight{Installation: x.in, Workload: wl}.objectStoreChecks(t.Context(), b, x.in))["object-store-address"]
			if row.Status != tc.status || !strings.Contains(row.Message, tc.names) || !strings.Contains(row.Message, gw) {
				t.Errorf("row %+v", row)
			}
			writes := p.wl.writeCount()
			err := x.storeClaimsStep(t.Context(), wl)
			_, in, _ := p.state.snapshot()
			if tc.kind < 0 {
				if err != nil || !storeJournalComplete(in.Status.StoreClaims) {
					t.Fatalf("claims: %v %+v", err, in.Status.StoreClaims)
				}
				return
			}
			var se *stageErr
			if !errors.As(err, &se) || se.kind != tc.kind || !strings.Contains(se.msg, tc.names) || !strings.Contains(se.msg, gw) {
				t.Fatalf("run error %+v", err)
			}
			if in.Status.StoreClaims != nil || p.wl.writeCount() != writes {
				t.Fatalf("something was made: %+v %v", in.Status.StoreClaims, p.wl.writes)
			}
		})
	}
}

// refuseServices is a client of a cluster that refuses to list its Services (404, which the reader does not repeat).
func refuseServices(t *testing.T) *kamajik8s.Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"kind":"Status","message":"not served"}`))
	}))
	t.Cleanup(srv.Close)
	kc, err := kamajik8s.BuildKubeconfig("wl", srv.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), wlAdmin)
	if err != nil {
		t.Fatal(err)
	}
	wl, err := kamajik8s.New(kc)
	if err != nil {
		t.Fatal(err)
	}
	return wl
}

// storeClaimsFixture is an apply that stands before the claims of an enabled pair on a platform that runs.
func storeClaimsFixture(t *testing.T, volumes ...any) (*acq, *kamajik8s.Client, *platform) {
	t.Helper()
	p := newPlatform(t, RunApply)
	p.mutate(func(r *Run, in *Installation, _ *Secrets) {
		in.Spec.ObjectStore = storeRunInstallation(t).Spec.ObjectStore
		r.ID, in.LastRunID = "pr-0123456789abcdef", "pr-0123456789abcdef"
	})
	p.wl.put("/apis/storage.k8s.io/v1/storageclasses/std", map[string]any{
		"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
		"metadata":    map[string]any{"name": "std", "uid": "33333333-3333-4333-8333-333333333333", "resourceVersion": "rv-1"},
		"provisioner": csiDriver, "volumeBindingMode": "WaitForFirstConsumer", "reclaimPolicy": "Delete", "allowVolumeExpansion": true,
		"parameters": map[string]any{"storage": "local-lvm", "csi.storage.k8s.io/fstype": "ext4"}})
	storeVolumeLists(p, volumes...)
	run, in, sec := p.state.snapshot()
	x := &acq{r: p.r, j: p.job, run: run, in: in, sec: sec, bom: storeRunFixture(t), lost: func() bool { return false }, runID: run.ID}
	seed, err := x.seed()
	if err != nil {
		t.Fatal(err)
	}
	wl, err := x.workload(t.Context(), seed)
	if err != nil {
		t.Fatal(err)
	}
	return x, wl, p
}

// A volume that is not CSI does not stop the run when it is another namespace's or of another class; one that is a
// store namespace's, or that a claim of the class std could bind, does.
func TestStoreClaimsBesideNonCSIVolumes(t *testing.T) {
	for name, tc := range map[string]struct {
		ns, class  string
		annotation string
		free       bool
	}{
		"another namespace's":             {"media", "std", "", true},
		"no owner, another class":         {"", "nfs", "", true},
		"no owner, no class":              {"", "", "", true},
		"no owner, the class std":         {"", "std", "", false},
		"no owner, std by the annotation": {"", "", "std", false},
		"the tenant store's":              {"store-green", "nfs", "", false},
		"the internal store's":            {"store-blue", "", "", false},
	} {
		for source, v := range map[string]any{"nfs": map[string]any{"server": "nas.example", "path": "/x"}, "hostPath": map[string]any{"path": "/x"}} {
			t.Run(name+"/"+source, func(t *testing.T) {
				overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: storeRunFixture(t)})
				pv := storeTestVolume("x", tc.ns)
				spec := pv["spec"].(map[string]any)
				delete(spec, "csi")
				delete(spec, "storageClassName")
				spec[source] = v
				if tc.class != "" {
					spec["storageClassName"] = tc.class
				}
				if tc.annotation != "" {
					pv["metadata"].(map[string]any)["annotations"] = map[string]any{"volume.beta.kubernetes.io/storage-class": tc.annotation}
				}
				x, wl, p := storeClaimsFixture(t, pv)
				row := checkMap(Preflight{Installation: x.in, Workload: wl}.objectStoreChecks(t.Context(), x.bom, x.in))["object-store-claims"]
				if (row.Status == CheckOK) != tc.free || !tc.free && (row.Status != CheckFail || !strings.Contains(row.Message, "pvc-x")) {
					t.Errorf("the Check does not predict it: %+v", row)
				}
				err := x.storeClaimsStep(t.Context(), wl)
				_, in, _ := p.state.snapshot()
				var se *stageErr
				if tc.free && (err != nil || !storeJournalComplete(in.Status.StoreClaims)) {
					t.Fatalf("stopped: %v", err)
				}
				if !tc.free && (!errors.As(err, &se) || se.code != CodeObjectStorePreserved || in.Status.StoreClaims != nil) {
					t.Fatalf("not refused: %v", err)
				}
			})
		}
	}
}

// The plan of an installed platform shows the first enable of the pair as a change until an apply finished with it.
func TestPlanShowsTheFirstEnable(t *testing.T) {
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	row := func(in *Installation) *PlanChange {
		t.Helper()
		p, err := PlanFor(in, "")
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(p.Changes, func(c PlanChange) bool { return c.Name == "object-store" }); i >= 0 {
			return &p.Changes[i]
		}
		return nil
	}
	in := storeRunInstallation(t)
	in.Status.BOM = &BOMRef{Release: cur.Release, SHA256: cur.SHA256}
	in.Status.Components = []ComponentStatus{{Name: "cilium", Cluster: ClusterWorkload}}
	c := row(in)
	if c == nil || c.Class != ClassAdded || c.Stage != stageWorkloadPlatform || !strings.Contains(c.To, "tenant store 100 GiB, internal store 50 GiB, gateway 10.200.200.205") || c.Blocking != "" {
		t.Fatalf("first enable: %+v", c)
	}
	storeRecords()["claim journal"](&in.Status) // an apply that failed after the claims: still to be done
	if row(in) == nil {
		t.Error("the row went before an apply finished")
	}
	storeRecords()["completed pair"](&in.Status)
	if c := row(in); c != nil {
		t.Errorf("a completed pair: %+v", c)
	}
	in.Status.Components, in.Status.Volumes, in.Status.StoreClaims, in.Spec.ObjectStore = nil, nil, nil, nil
	if c := row(in); c != nil {
		t.Errorf("no store asked for: %+v", c)
	}
}

// The Check row object-store-claims says what the claim step would, writes nothing, is there only before the first
// enable, and is never ok on volumes nobody read: a failure once the platform is installed, a warning before that.
func TestStoreClaimsCheckRow(t *testing.T) {
	left := map[string]any{"metadata": map[string]any{"name": "objectstore-data", "namespace": "store-green", "uid": "u-left", "resourceVersion": "rv-1"}}
	for name, tc := range map[string]struct {
		edit      func(*Installation, *platform)
		installed bool
		noAPI     bool
		status    string // "" = no row
		says      string
	}{
		"nothing of a store": {status: CheckOK},
		"a left claim": {edit: func(_ *Installation, p *platform) {
			p.wl.put(recoveryTenantClaims, map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaimList", "metadata": map[string]any{"resourceVersion": "rv-1"}, "items": []any{left}})
		}, status: CheckFail, says: "claim store-green/objectstore-data"},
		"another boot storage":           {edit: func(in *Installation, _ *platform) { in.Spec.Storage.Boot = "other" }, status: CheckFail, says: "boot storage other"},
		"unread, installed":              {edit: func(_ *Installation, p *platform) { p.wl.drop(recoveryVolumes) }, installed: true, status: CheckFail, says: "not established"},
		"unread, a first install":        {edit: func(_ *Installation, p *platform) { p.wl.drop(recoveryClass) }, status: CheckWarn, says: "not established"},
		"no connection, installed":       {noAPI: true, installed: true, status: CheckFail, says: "not established"},
		"no connection, a first install": {noAPI: true},
		"off":                            {edit: func(in *Installation, _ *platform) { in.Spec.ObjectStore.Enabled = false }, installed: true},
		"a journal":                      {edit: func(in *Installation, _ *platform) { in.Status.StoreClaims = &StoreClaimJournal{} }, installed: true},
		"a journal, no connection":       {edit: func(in *Installation, _ *platform) { in.Status.StoreClaims = &StoreClaimJournal{} }, noAPI: true, installed: true},
	} {
		t.Run(name, func(t *testing.T) {
			overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: storeRunFixture(t)})
			x, wl, p := storeClaimsFixture(t, storeTestVolume("etcd", "kamaji-system"), storeTestVolume("db", "pc-db-p1"))
			if tc.edit != nil {
				tc.edit(x.in, p)
			}
			x.in.Status.BOM = nil
			if tc.installed {
				x.in.Status.BOM = &BOMRef{Release: "x"}
			}
			if tc.noAPI {
				wl = nil
			}
			writes := p.wl.writeCount()
			rows := Preflight{Installation: x.in, Workload: wl}.objectStoreChecks(t.Context(), x.bom, x.in)
			row, has := checkMap(rows)["object-store-claims"]
			if has != (tc.status != "") || row.Status != tc.status || !strings.Contains(row.Message, tc.says) {
				t.Errorf("row %v %+v", has, row)
			}
			if i := slices.IndexFunc(rows, func(c Check) bool { return c.ID == "object-store-claims" }); i > 0 && rows[i-1].ID != "object-store-address" {
				t.Errorf("the row stands after %s", rows[i-1].ID)
			}
			if p.wl.writeCount() != writes {
				t.Errorf("the Check wrote: %v", p.wl.writes)
			}
		})
	}
}

// The whole Check of a set-up site with the pair saved and not built: a left store volume alone turns it to not ok, the
// volumes of others do not.
func TestPreflightDecidesOnStoreVolumes(t *testing.T) {
	for name, tc := range map[string]struct {
		ns     string
		failed []string
	}{"others' volumes": {"pc-db-p1", nil}, "a store's volume": {"store-blue", []string{"object-store-claims"}}} {
		t.Run(name, func(t *testing.T) {
			b := storeRunFixture(t)
			overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: b})
			_, wl, _ := storeClaimsFixture(t, storeTestVolume("etcd", "kamaji-system"), storeTestVolume("x", tc.ns))
			in := storeRunInstallation(t)
			in.Spec.Storage.Import = "local"
			for i := range in.Spec.Clusters[0].NodeGroups {
				in.Spec.Clusters[0].NodeGroups[i].Nodes = []string{"pve1"}
			}
			grant := func(checks []pve.PrivCheck) map[string][]string {
				out := map[string][]string{}
				for _, c := range checks {
					out[c.Path] = append(out[c.Path], c.Privs...)
				}
				return out
			}
			f := &preflightPVE{
				perms: map[string]map[string][]string{
					pve.CAPITokenID:            grant(pve.CAPIPrivileges(in.Spec.Storage.Boot, in.Spec.Storage.ISO)),
					pve.CSITokenID:             grant(pve.CSIPrivileges(in.Spec.Storage.Boot)),
					pve.DefaultPlatformTokenID: grant(pve.KubeMintPrivileges(nil, nil)),
				},
				extra: map[string]string{"/nodes/pve1/storage": `[{"storage":"local-lvm","type":"lvmthin","content":"images","active":1,"enabled":1,"total":4000000000000,"used":0,"avail":4000000000000}]`},
			}
			srv := httptest.NewServer(http.HandlerFunc(f.serve))
			t.Cleanup(srv.Close)
			checks := Preflight{
				Installation: in, Site: Site{CIDRPool: "10.100.0.0/16", Blocked: []string{"10.200.200.0/25"}}, Workload: wl,
				Portal: &pve.Service{C: f.client(t, srv.URL, pve.DefaultPlatformTokenID), ServiceID: "svc-pve"},
				CAPI:   f.client(t, srv.URL, pve.CAPITokenID), CSI: f.client(t, srv.URL, pve.CSITokenID),
				TemplateUpdatesVM: true, GitHub: true,
			}.Run(t.Context())
			var failed []string
			for _, c := range checks {
				if c.Status == CheckFail {
					failed = append(failed, c.ID)
				}
			}
			if !slices.Equal(failed, tc.failed) || OK(checks) != (tc.failed == nil) {
				t.Errorf("failed %v, want %v: %+v", failed, tc.failed, checks)
			}
		})
	}
}
