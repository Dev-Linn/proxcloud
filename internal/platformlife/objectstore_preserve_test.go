package platformlife

import (
	"reflect"
	"strings"
	"testing"
)

func TestObjectStoreLifecycleRefusals(t *testing.T) {
	for name, mark := range map[string]func(*Installation){
		"desired pair only on a BOM without the store components": func(in *Installation) {
			in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true}
			overrideCurrent(t, Embedded{SHA256: "no-store", BOM: withoutStores(t, embedded(t))})
		},
		"unknown send outcome": func(in *Installation) {
			in.Status.StoreClaims = &StoreClaimJournal{Tenant: StoreClaimReceipt{Sent: true}}
		},
		"empty journal":  func(in *Installation) { in.Status.StoreClaims = &StoreClaimJournal{} },
		"partial tenant": func(in *Installation) { in.Status.Components = []ComponentStatus{{Name: "objectstore"}} },
		"internal claim": func(in *Installation) {
			in.Status.Volumes = []Volume{{Component: "objectstore-internal", PVC: "private/claim"}}
		},
		"off but retained": func(in *Installation) {
			in.Spec.ObjectStore = &ObjectStoreSpec{}
			in.Status.Volumes = []Volume{{Component: "objectstore"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := validInstallation(t)
			mark(in)
			if p, err := PlanFor(in, ""); err != nil || len(p.Blocking) == 0 || len(p.Changes) != 0 || p.Upgrade != nil || p.Replacement != nil {
				t.Errorf("unavailable pair was not blocked in plan: %v", err)
			}
			checks := (Preflight{Installation: in}).Run(t.Context())
			if len(checks) != 1 || OK(checks) || checks[0].ID != CodeObjectStorePreserved {
				t.Fatalf("preflight: %+v", checks)
			}
			for _, kind := range []string{RunApply, RunRemove} {
				p := newPlatform(t, kind)
				p.mutate(func(r *Run, in *Installation, _ *Secrets) { mark(in); r.Confirmed = true })
				if kind == RunRemove {
					p.upTo(StageRemoveSecrets)
				}
				_, before, creds := p.state.snapshot()
				if end := p.once(); end != "fail:object_store_preserved" || p.disabled != 0 || p.k8sWrites() != 0 || len(p.pve.writes) != 0 {
					t.Errorf("%s: %s, disabled=%d, Kubernetes=%d, PVE=%d", kind, end, p.disabled, p.k8sWrites(), len(p.pve.writes))
				}
				_, after, kept := p.state.snapshot()
				if !reflect.DeepEqual(before.Spec, after.Spec) || !reflect.DeepEqual(creds, kept) || !reflect.DeepEqual(before.Status.Components, after.Status.Components) ||
					!reflect.DeepEqual(before.Status.StoreClaims, after.Status.StoreClaims) || !reflect.DeepEqual(before.Status.Volumes, after.Status.Volumes) {
					t.Fatal("a failed resume discarded installation state")
				}
			}
		})
	}
}

func TestObjectStoreBlockedPlanKeepsInstalledBOM(t *testing.T) {
	current, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	previous := BOMRef{Release: "0.8.0", SHA256: previousSHA256["0.8.0"]}
	if previous.SHA256 == "" || previous.SHA256 == current.SHA256 {
		t.Fatal("expected a distinct previous BOM")
	}
	in := installed(&previous)
	in.Status.Volumes = []Volume{{Component: "objectstore-internal", PVC: "internal/data"}}
	for _, target := range []string{"", current.SHA256} {
		plan, err := PlanFor(in, target)
		if err != nil || plan.Installed == nil || *plan.Installed != previous || plan.Target != previous || plan.Newer != nil ||
			plan.Upgrade != nil || plan.Replacement != nil || len(plan.Changes) != 0 || len(plan.Blocking) != 1 ||
			!strings.HasPrefix(plan.Blocking[0], CodeObjectStorePreserved+":") {
			t.Fatalf("a retained claim must block the move and keep the installed target: %+v, %v", plan, err)
		}
	}
}

func TestObjectStoreCancelRetainsPartialPair(t *testing.T) {
	for _, kind := range []string{RunApply, RunRemove} {
		t.Run(kind, func(t *testing.T) {
			p := newPlatform(t, kind)
			p.mutate(func(run *Run, in *Installation, _ *Secrets) {
				run.CancelRequested = true
				in.Status.Volumes = []Volume{{Component: "objectstore", PVC: "tenant/data"}}
				in.Status.StoreClaims = &StoreClaimJournal{Internal: StoreClaimReceipt{Sent: true}}
			})
			if kind == RunRemove {
				p.upTo(StageRemoveSecrets)
			}
			_, before, secrets := p.state.snapshot()
			if end := p.once(); end != "complete" || p.disabled != 0 || p.k8sWrites() != 0 || len(p.pve.writes) != 0 {
				t.Fatalf("unexpected work while cancelling: %s", end)
			}
			run, after, kept := p.state.snapshot()
			if run.State != RunCancelled || run.FinishedAt == nil || !after.ObjectStoreBlocked() ||
				!reflect.DeepEqual(before.Status.StoreClaims, after.Status.StoreClaims) ||
				!reflect.DeepEqual(before.Status.Volumes, after.Status.Volumes) || !reflect.DeepEqual(secrets, kept) {
				t.Fatal("cancellation lost the retained claim or its installation state")
			}
		})
	}
}

func TestObjectStorePreserveSettings(t *testing.T) {
	on := ObjectStoreSpec{Enabled: true, TenantSizeGiB: 100, InternalCapacityGiB: 50, Host: "s3.example.org"}
	off := on
	off.Enabled = false
	for _, prev := range []*ObjectStoreSpec{nil, {}, &off, &on} {
		stored := Spec{ObjectStore: prev}
		for _, req := range []*ObjectStoreSpec{nil, prev} {
			s := Spec{ObjectStore: req}
			if err := s.PreserveObjectStore(&stored, false); err != nil || !reflect.DeepEqual(s.ObjectStore, prev) || (prev != nil && s.ObjectStore == prev) {
				t.Fatal("settings changed or aliased on PUT", err)
			}
			for _, preset := range []string{PresetHomelab, PresetStandard, PresetCustom} {
				in := Installation{Spec: Spec{ObjectStore: s.ObjectStore.clone()}}
				if err := ApplyPreset(preset, &in.Spec, true); err != nil {
					t.Fatal(err)
				}
				in.Normalize()
				if !reflect.DeepEqual(in.Spec.ObjectStore, prev) {
					t.Fatalf("preset %s changed the preserved settings", preset)
				}
			}
		}
		if prev == nil || !prev.Enabled {
			in := validInstallation(t)
			in.Spec.ObjectStore = prev
			if p, err := PlanFor(in, ""); err != nil || len(p.Blocking) != 0 || len(p.Changes) == 0 {
				t.Fatal("legacy plan changed", err)
			}
		}
	}
}
