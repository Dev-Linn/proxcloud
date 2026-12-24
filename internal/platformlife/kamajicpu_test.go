package platformlife

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// The row kamaji-cpu and the plan's line go by what Proxmox recorded of the kamaji machines in the last hour: a machine that
// used more than half of its cores is named with its numbers. Another group's, another installation's, a stopped and a new
// machine do not count, and nothing is blocked.
func TestKamajiCPU(t *testing.T) {
	in := validInstallation(t)
	in.Status.BOM = &BOMRef{Release: "0.16.1", SHA256: previousSHA256["0.16.1"]}
	const short, spare = "pc-platform-kamaji-pve1-a used %s of its 2 cores", "CPU to spare"
	hour := func(minutes int, cpu string) string { // the rows of an hour; Proxmox leaves cpu out where it has none
		return "[" + strings.Repeat(`{"time":1,"maxcpu":2,"cpu":`+cpu+`},`, minutes) + `{"time":2}]`
	}
	for name, c := range map[string]struct{ rows, status, want string }{
		"busy":                {hour(60, "0.72"), CheckWarn, fmt.Sprintf(short, "72%")},
		"half":                {hour(60, "0.5"), CheckOK, spare},
		"time to spare":       {hour(60, "0.2"), CheckOK, fmt.Sprintf(short, "20%")},
		"new":                 {hour(29, "0.9"), "", ""},
		"cannot be read":      {"!", CheckWarn, "is not known"},
		"no figure at all":    {"[]", "", ""},
		"figures of 30 lines": {hour(30, "0.51"), CheckWarn, fmt.Sprintf(short, "51%")},
	} {
		t.Run(name, func(t *testing.T) {
			vm := func(id int, name, status, tag string) string {
				return fmt.Sprintf(`{"type":"qemu","vmid":%d,"node":"pve1","name":"%s","status":"%s","maxcpu":2,"tags":"proxcloud;%s"}`, id, name, status, tag)
			}
			own, busy := "pc-platform-"+in.ID, hour(60, "0.99")
			f := &preflightPVE{extra: map[string]string{
				"/cluster/resources": "[" + strings.Join([]string{vm(101, "pc-platform-kamaji-pve1-a", "running", own), vm(102, "pc-platform-kamaji-pve1-b", "stopped", own),
					vm(103, "pc-platform-system-pve1-a", "running", own), vm(104, "pc-platform-kamaji-pve1-c", "running", "pc-platform-pi-other")}, ",") + "]",
				"/nodes/pve1/qemu/101/rrddata": c.rows, "/nodes/pve1/qemu/102/rrddata": busy, "/nodes/pve1/qemu/103/rrddata": busy, "/nodes/pve1/qemu/104/rrddata": busy,
			}}
			srv := httptest.NewServer(http.HandlerFunc(f.serve))
			defer srv.Close()
			capi := f.client(t, srv.URL, pve.CAPITokenID)

			row := kamajiCPUCheck(t.Context(), capi, in)
			if (row == nil) != (c.status == "") {
				t.Fatalf("row %+v", row)
			}
			if row != nil && (row.Status != c.status || !strings.Contains(row.Message, c.want) || strings.Contains(row.Message, "%!") ||
				strings.Contains(row.Message, "99%")) {
				t.Errorf("row %+v", row)
			}
			plan := must(PlanFor(in, ""))
			blocking := len(plan.Upgrade.Blocking)
			plan.NeedKamajiCPU(t.Context(), in, capi)
			warns := c.status == CheckWarn && c.rows != "!"
			if e := effect(t, plan.Upgrade, "Kubernetes clusters"); e.Interrupts != warns || strings.Contains(e.What, "more machines") != warns {
				t.Errorf("effect %+v", e)
			}
			// The move that replaces the members of etcd alone too, and not one that only the record notes.
			for class, says := range map[string]bool{ClassChart: warns, ClassRecordOnly: false} {
				rows := []PlanChange{{Cluster: ClusterName, Name: etcdCPU, Class: class}}
				p := Plan{Upgrade: &Upgrade{Changes: rows, Effects: in.effects(rows)}}
				if p.NeedKamajiCPU(t.Context(), in, capi); p.Upgrade.Effects[0].Interrupts != says {
					t.Errorf("class %s: %+v", class, p.Upgrade.Effects[0])
				}
			}
			if len(plan.Upgrade.Blocking) != blocking {
				t.Errorf("blocked: %q", plan.Upgrade.Blocking)
			}
		})
	}
}

// Where tenant control planes request CPU by default, the members of their etcd do too, and only there: an apply of a release
// before it restarts no member. The plan of the move names it, and with one member that every API stops.
func TestEtcdRequestsCPUWithTheControlPlanes(t *testing.T) {
	old, next := copyBOM(plain(t)), copyBOM(plain(t))
	old.TenantCharts.Kubernetes.Version, next.TenantCharts.Kubernetes.Version = "0.2.1", "0.2.2"
	for members, memory := range map[int]any{1: nil, 3: "256Mi"} {
		for b, cpu := range map[*BOM]any{old: nil, next: "50m"} {
			in := renderInput()
			in.Etcd = RenderEtcd{Members: members, Endpoints: true}
			p, err := componentPart(b, *comp(t, b, ClusterWorkload, kamajiEtcd), in)
			if err != nil {
				t.Fatal(err)
			}
			if r := dig(p.values, "resources", "requests"); dig(r, "cpu") != cpu || dig(r, "memory") != memory {
				t.Errorf("chart %s, %d members: requests %v", b.TenantCharts.Kubernetes.Version, members, r)
			}
		}
		in := validInstallation(t)
		in.Spec.Clusters[0].EtcdMembers = members
		rows := Classify(old, next)
		if e := in.effects(rows)[0]; e.Interrupts != (members == 1) || strings.Contains(e.What, "10 to 16 seconds") != (members == 1) {
			t.Errorf("%d members: %+v", members, e)
		}
		if len(rows) != 2 || rows[1].Name != "etcd.cpu" || rows[1].Class != ClassChart || !strings.Contains(rows[1].Impact, "one at a time") {
			t.Errorf("rows %+v", rows)
		}
	}
	// A release whose move replaces etcd for its chart has that row alone.
	if from, _ := Lookup(previousSHA256["0.16.1"]); len(from.Release) > 0 {
		for _, c := range Classify(from.BOM, next) {
			if c.Name == "etcd.cpu" {
				t.Errorf("a second row for etcd: %+v", c)
			}
		}
	}
}

// cpuMove is a platform of release 0.17.0 with so many etcd members and a tenant cluster of three control planes, on a build
// that moves the tenant cluster chart to 0.2.2 and nothing else: the start of its upgrade.
func cpuMove(t *testing.T, members int) (*platform, *etcdWorld) {
	t.Helper()
	kept, ok := Lookup(previousSHA256["0.17.0"])
	if !ok {
		t.Fatal("this build does not embed the 0.17.0 BOM")
	}
	next := copyBOM(kept.BOM)
	next.Release, next.TenantCharts.Kubernetes.Version = "0.17.1", kamaji.ControlPlaneCPUChartVersion
	overrideCurrent(t, Embedded{SHA256: "this-release", BOM: next})
	p := newPlatform(t, RunApply)
	p.seed.put(capmoxPath, capmoxDeployment(next.Images.CAPMOX))
	p.wl.put(capmoxPath, capmoxDeployment(next.Images.CAPMOX))
	old := refOf(kept)
	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		run.BOM, in.Status.BOM, in.Spec.Clusters[0].EtcdMembers = old, &old, members
		in.group(groupKamaji).MemoryMiB, in.group(groupKamaji).Cores = 32768, 8
	})
	p.only(stageWorkloadPlatform)
	if end := p.until(30); end != "complete" || len(p.etcd.members) != members {
		t.Fatalf("the platform on 0.17.0: %s, %d members: %+v", end, len(p.etcd.members), p.stage(stageWorkloadPlatform))
	}
	p.etcd.tenant("pc-a", "a-kamaji-cp", 3, 3)
	p.start(t, "this-release", "upgrade lab to 0.17.1")
	p.upTo(stageWorkloadPlatform)
	p.etcd.parts, p.etcd.asked, p.etcd.broken = nil, nil, nil
	return p, p.etcd
}

// The move that only gives three members their CPU request replaces them one at a time, and no client feels it. The next
// apply has nothing to do and asks etcd nothing.
func TestEtcdCPUMoveReplacesMembersOneByOne(t *testing.T) {
	p, w := cpuMove(t, 3)
	if end := p.until(40); end != "complete" || len(w.broken) != 0 || !slices.Equal(w.parts, []int{3, 2, 1, 0, 3}) {
		t.Fatalf("%s, felt %v, partitions %v: %+v", end, w.broken, w.parts, p.stage(stageWorkloadPlatform))
	}
	for i := range 3 {
		if got := jsonOf(p.wl.obj(etcdPods + etcdPod(i))["spec"]); !strings.Contains(got, `"cpu":"50m"`) {
			t.Errorf("%s runs %s", etcdPod(i), got)
		}
	}
	p.apply(t)
	if end := p.until(40); end != "complete" || len(w.asked) != 0 || len(w.broken) != 0 {
		t.Errorf("an apply after it: %s, asked %v, felt %v", end, w.asked, w.broken)
	}
}

// That move restarts a single member too: with a tenant cluster of several control planes the plan and stage 1 refuse it, and
// not stage 9 in the middle of the upgrade. An apply of the installed release restarts nothing and is only warned.
func TestEtcdCPUMoveIsRefusedWithOneMemberUnderAnHACluster(t *testing.T) {
	const want = "etcdMembers is 1, and 1 tenant clusters have several control planes"
	p, w := cpuMove(t, 1)
	p.only(StageValidate)
	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		run.Stages[0].State, run.Began, run.FromPhase, in.Status.Phase = StagePending, true, PhaseReady, PhaseApplying
	})
	if end, s := p.once(), p.stage(StageValidate); end != "fail:"+CodePreflightFailed || !strings.Contains(s.Message, want) || len(w.broken) != 0 {
		t.Errorf("stage 1: %s, felt %v: %+v", end, w.broken, s)
	}
	_, in, sec := p.state.snapshot()
	seed, wl := RollClients(t.Context(), in, sec)
	read := func(b *BOM) EtcdRead { return ReadEtcd(t.Context(), in, b, RollSite{Seed: seed, Workload: wl}) }
	in.Status.TargetBOM = nil
	plan := must(PlanFor(in, ""))
	plan.NeedEtcd(in, read)
	if u := plan.Upgrade; u.Allowed || u.Confirm != "" || !strings.Contains(strings.Join(u.Blocking, " "), want) || len(plan.Blocking) != 0 {
		t.Errorf("the plan allows the upgrade (%v, %q), or refuses an apply of 0.17.0 with %q", u.Allowed, u.Blocking, plan.Blocking)
	}
	kept, _ := Lookup(previousSHA256["0.17.0"])
	if r := read(kept.BOM); r.err != nil || len(r.Blocking) != 0 || len(r.Warnings) != 1 {
		t.Errorf("an apply of 0.17.0: %+v", r)
	}
}
