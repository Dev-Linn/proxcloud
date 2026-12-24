package platformlife

import (
	"slices"
	"strings"
	"testing"
)

// effectsFrom0161 is a valid installation on the BOM of 0.16.1, with the plan of the move to this build's.
func effectsFrom0161(t *testing.T, change func(*Installation)) *Upgrade {
	t.Helper()
	in := validInstallation(t)
	in.Status.BOM = &BOMRef{Release: "0.16.1", SHA256: previousSHA256["0.16.1"]}
	if change != nil {
		change(in)
	}
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	_, up, err := move(in, cur.SHA256)
	if err != nil || up == nil {
		t.Fatalf("no move from 0.16.1: %v", err)
	}
	return up
}

func effect(t *testing.T, up *Upgrade, service string) Effect {
	t.Helper()
	i := slices.IndexFunc(up.Effects, func(e Effect) bool { return e.Service == service })
	if i < 0 {
		t.Fatalf("no effect on %s: %+v", service, up.Effects)
	}
	return up.Effects[i]
}

func TestEffectsOfTheMoveFrom0161(t *testing.T) {
	sandbox := func(placement string) func(*Installation) {
		return func(in *Installation) {
			in.Spec.Sandbox = &SandboxSpec{Placement: placement}
			in.Status.Sandbox = &SandboxStatus{Placement: placement}
		}
	}
	t.Run("three members of etcd", func(t *testing.T) {
		up := effectsFrom0161(t, nil)
		if k := effect(t, up, "Kubernetes clusters"); k.Interrupts || !strings.Contains(k.What, "replaced once") {
			t.Errorf("%+v", k)
		}
		if d := effect(t, up, "Databases"); d.Interrupts || !strings.Contains(d.What, "no database restarts") {
			t.Errorf("%+v", d)
		}
		if s := effect(t, up, "Load balancers and servers"); s.Interrupts || !strings.Contains(s.What, "Not touched") {
			t.Errorf("%+v", s)
		}
		if len(up.Effects) != 3 { // neither object storage nor sandboxes run there
			t.Errorf("%+v", up.Effects)
		}
	})
	t.Run("one member of etcd", func(t *testing.T) {
		up := effectsFrom0161(t, func(in *Installation) {
			sandbox(SandboxSeparate)(in)
			in.Spec.Clusters[0].EtcdMembers = 1
		})
		if k := effect(t, up, "Kubernetes clusters"); !k.Interrupts || !strings.Contains(k.What, "10 to 16 seconds") {
			t.Errorf("%+v", k)
		}
		if s := effect(t, up, "Sandboxes and functions"); !s.Interrupts || !strings.Contains(s.What, "While etcd restarts") || strings.Contains(s.What, "DNS") {
			t.Errorf("%+v", s)
		}
	})
	t.Run("sandboxes on the platform, and object storage", func(t *testing.T) {
		up := effectsFrom0161(t, func(in *Installation) {
			sandbox(SandboxShared)(in)
			in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true}
		})
		if s := effect(t, up, "Sandboxes and functions"); !s.Interrupts || !strings.Contains(s.What, "DNS") || strings.Contains(s.What, "etcd") {
			t.Errorf("%+v", s)
		}
		if o := effect(t, up, "Object storage"); !o.Interrupts || !strings.Contains(o.What, "1.8 to 17 seconds") { // docs/managed-services.md, "What stops, and for how long"
			t.Errorf("%+v", o)
		}
	})
}

// A record-only move replaces nothing, and one that replaces machines says what stops in its own rows.
func TestEffectsWithoutAMove(t *testing.T) {
	in := validInstallation(t)
	got := in.effects([]PlanChange{{Name: "release", Class: ClassRecordOnly}})
	if len(got) != 3 || got[0].Interrupts || got[1].Interrupts || !strings.Contains(got[0].What, "no API server is replaced") {
		t.Errorf("%+v", got)
	}
	if got := in.effects([]PlanChange{{Name: "kubernetes.version", Class: ClassMachines}}); got != nil {
		t.Errorf("a move that replaces machines: %+v", got)
	}
	// The growth alone replaces the API servers too (NeedEtcd).
	if got := in.effects([]PlanChange{{Cluster: ClusterName, Name: "etcd.members", Class: ClassChart}}); !strings.Contains(got[0].What, "replaced once") {
		t.Errorf("%+v", got[0])
	}
	// No release moves the backup plugin. One that does interrupts databases.
	if got := in.effects([]PlanChange{{Cluster: ClusterWorkload, Name: "barman-cloud", Class: ClassChart}}); !got[1].Interrupts {
		t.Errorf("%+v", got[1])
	}
}

// The components of the platform cluster that move from the last release. A new one in this list needs a look at effects:
// does it stop something customers use?
func TestEffectsKnowEveryMove(t *testing.T) {
	up := effectsFrom0161(t, func(in *Installation) {
		in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true}
		in.Spec.Sandbox, in.Status.Sandbox = &SandboxSpec{Placement: SandboxShared}, &SandboxStatus{Placement: SandboxShared}
	})
	var got []string
	for _, c := range up.Changes {
		if c.Cluster == ClusterWorkload && c.Class == ClassChart {
			got = append(got, c.Name)
		}
	}
	slices.Sort(got)
	want := []string{"capi-tenant", "cert-manager", "cilium", "cnpg", "kamaji", "kamaji-crds", "kamaji-etcd", "platform", "proxmox-csi", "sandbox", "services-gateway"}
	if !slices.Equal(got, want) {
		t.Errorf("components that move: %v, effects.go was written for %v", got, want)
	}
}
