package platformlife

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

const sandboxApp = appsPath + "pc-platform-sandbox"

// sandboxPlatform is newPlatform under a BOM that offers sandboxes, with one more machine of group sandbox on the
// fakes when shared is asked for. The fakes are Kubernetes and Proxmox as the run talks to them, not as they behave:
// ArgoCD here syncs at once and deletes an Application at once, Cluster API never builds or removes a machine, and the
// fake Proxmox accepts every ACL write unless told otherwise. What a real ArgoCD, CAPMOX and Proxmox do with these
// requests is the lab drill's to show.
func sandboxPlatform(t *testing.T, kind string, sb *SandboxSpec) *platform {
	t.Helper()
	sandboxBOM(t)
	p := newPlatform(t, kind)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Sandbox = sb })
	if sb != nil && sb.Placement == SandboxShared {
		p.sandboxMachine()
		p.sandboxIdentities(p.wl)
	}
	if sb != nil && sb.Placement == SandboxSeparate {
		separateChart(t)
		// pc-sandbox answers at an API of its own; Kamaji keeps its admin kubeconfig beside the control plane.
		p.sbx = newFakeSeed(t, staticCA(t), func() string { return "" })
		p.sbx.sa = "sbx-admin-0123456789"
		kc, err := kamajik8s.BuildKubeconfig(SandboxClusterName, p.sbx.url, []byte(p.sbx.caPEM()), p.sbx.sa)
		if err != nil {
			t.Fatal(err)
		}
		p.wl.put(seedNS+"pc-sandbox/secrets/pc-sandbox-kamaji-cp-admin-kubeconfig", map[string]any{"data": map[string]any{"admin.conf": b64(kc)}})
		p.sandboxIdentities(p.sbx)
	}
	return p
}

const (
	sandboxPortalSecret   = "sbx-portal-token-0123456789"
	sandboxFirewallSecret = "sbx-firewall-token-0123456789"
)

// sandboxIdentities are the token Secrets the sandbox chart's two identities get from the cluster that runs it.
func (p *platform) sandboxIdentities(on *fakeSeed) {
	for name, token := range map[string]string{sandboxPortalToken: sandboxPortalSecret, sandboxFirewallToken: sandboxFirewallSecret} {
		on.put(seedNS+"sandbox-system/secrets/"+name, map[string]any{"data": map[string]any{"token": b64(token), "ca.crt": b64(on.caPEM())}})
	}
}

func (p *platform) sandboxMachine() {
	name := "pc-platform-sandbox-pve1"
	m := meta(name+"-x", map[string]any{"cluster.x-k8s.io/cluster-name": ClusterName})
	m["spec"], m["status"] = map[string]any{"infrastructureRef": map[string]any{"name": name + "-infra"}}, map[string]any{"phase": "Running"}
	p.seed.put(capiNS+"machines/"+name+"-x", m)
	pm := meta(name+"-infra", nil)
	pm["spec"] = map[string]any{"virtualMachineID": 140}
	p.seed.put("/apis/infrastructure.cluster.x-k8s.io/v1alpha2/namespaces/pc-platform/proxmoxmachines/"+name+"-infra", pm)
	p.seed.put(capiNS+"machinedeployments/"+name, settledDeployment(name, SandboxGroup))
	n := meta(name, map[string]any{GroupLabel: SandboxGroup})
	n["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	p.wl.put("/api/v1/nodes/"+name, n)
}

// An apply with placement shared: the portal token makes the pool and writes the one ACL row before the cluster's
// Application names the pool, the group is in that Application's values, the proxy's certificate is on the platform
// cluster before the sandbox chart's Application, and the record says what was built.
func TestApplyBuildsTheSharedSandbox(t *testing.T) {
	p := sandboxPlatform(t, RunApply, sharedSandbox())
	p.upTo(stageSeedPlatform)
	var order []string // the first write of each kind, on Proxmox and on the seed
	p.pve.onWrite = func(w string) {
		if w == "POST /pools" || w == "PUT /access/acl" {
			order = append(order, w)
		}
	}
	if end := p.until(30); end != "complete" {
		t.Fatalf("end %s: %+v\n%+v\n%s", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform), p.logs)
	}
	_, in, sec := p.state.snapshot()
	if !slices.Equal(p.pve.pools, []string{pve.SandboxPool}) {
		t.Errorf("pools %v", p.pve.pools)
	}
	if got := slices.Compact(slices.Clone(p.pve.acl)); !slices.Equal(got, []string{"/pool/proxcloud-sbx ProxCloudCAPI capmox@pve!capi delete=0"}) {
		t.Errorf("ACL writes %v: one pool, one token", p.pve.acl)
	}
	for i, w := range p.pve.writes {
		if (w == "POST /pools" || w == "PUT /access/acl") && p.pve.writers[i] != "proxcloud@pve!platform" {
			t.Errorf("%s was written by %s, not by the portal token", w, p.pve.writers[i])
		}
	}
	if len(p.pve.tokens) != 0 {
		t.Errorf("shared mints no token: %v", p.pve.tokens)
	}
	app := p.seed.obj(appsPath + "pc-platform")
	groups, _ := dig(app, "spec", "source", "helm", "valuesObject", "nodeGroups").([]any)
	last, _ := groups[len(groups)-1].(map[string]any)
	if len(groups) != 4 || last["name"] != SandboxGroup || last["pool"] != pve.SandboxPool || len(order) == 0 || order[0] != "POST /pools" {
		t.Fatalf("the cluster's node groups: %v; Proxmox writes in order %v", groups, order)
	}
	// The pool and the row are there before the Application that names the pool.
	if i := slices.Index(p.seed.applied, "pc-platform@"+ClusterChartVersion(in2bom(t))); i < 0 {
		t.Fatalf("applied %v", p.seed.applied)
	}
	if sbx := p.seed.obj(sandboxApp); sbx == nil || str(sbx, "spec", "source", "helm", "valuesObject", "mode") != SandboxShared ||
		str(sbx, "spec", "source", "helm", "valuesObject", "proxy", "address") != "10.200.200.210" {
		t.Fatalf("the sandbox chart's Application: %v", sbx)
	}
	tls := p.wl.obj(seedNS + "sandbox-system/secrets/sandbox-proxy-tls")
	if tls == nil || tls["type"] != "kubernetes.io/tls" || certificateProblem(sec.SandboxTLSCert, "sbx.example.org", time.Now().AddDate(4, 0, 0)) != "" || sec.SandboxTLSKey == "" {
		t.Fatalf("the proxy's certificate: %v", tls)
	}
	st := in.Status.Sandbox
	if st == nil || st.Placement != SandboxShared || st.NodeRange != "10.200.200.64/28" || st.ProxyAddress != "10.200.200.210" || st.Count != 1 || st.BuiltAt == nil ||
		st.Certificate != sec.SandboxTLSCert || !slices.Equal(st.Nodes, []string{"pve1"}) {
		t.Fatalf("status %+v", st)
	}
	if !slices.ContainsFunc(in.Status.Components, func(c ComponentStatus) bool { return c.Name == "sandbox" && c.Cluster == ClusterWorkload }) {
		t.Errorf("the sandbox component is not recorded: %+v", in.Status.Components)
	}
	p.leaks(t, sec.SandboxTLSKey)

	// A second apply keeps the certificate (what it writes on Proxmox: TestSandboxAccessIsWrittenOnce).
	cert := sec.SandboxTLSCert
	for _, id := range []string{stageCluster, stageWorkloadPlatform} {
		p.again(id)
	}
	if end := p.until(30); end != "complete" {
		t.Fatalf("second apply: %s", end)
	}
	if _, _, sec := p.state.snapshot(); sec.SandboxTLSCert != cert {
		t.Error("second apply: a new certificate")
	}
	// The record holds what the last run handed to Cluster API, not the largest count ever: after an apply with fewer
	// machines, more machines are machines nothing has placed, and the capacity row fails for them again.
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.Sandbox.Count = 3 })
	p.again(stageCluster)
	if end := p.until(30); end != "complete" {
		t.Fatalf("third apply: %s", end)
	}
	_, in, _ = p.state.snapshot()
	if in.Status.Sandbox.Count != 1 {
		t.Fatalf("the record keeps a count no run asks for any more: %+v", in.Status.Sandbox)
	}
	in.Spec.Sandbox.Count = 3
	if got := in.sandboxGrowth(); !slices.Equal(got, []string{"pve1"}) {
		t.Errorf("growth after a smaller group: %v", got)
	}
}

// What a run writes on Proxmox for the access of the sandbox machines, counted. A run looks at its stage many times
// while Cluster API builds machines (22 times on the lab), and each look used to create the pool again, which Proxmox
// answers with a 500, and write the row again; a first mint deleted a token that did not exist, a 500 too
// (v0120-reports/drill-D2.md Z2-c, drill-D4.md Z4-d). Now the first run writes each thing once, with no failed call,
// an apply that changes nothing writes nothing, and a row deleted by hand is written again.
//
// The fake answers as Proxmox does for a pool that exists and a token that does not; what it lists is what was written
// through it, where a real token sees only the rows it may modify.
func TestSandboxAccessIsWrittenOnce(t *testing.T) {
	for placement, sb := range map[string]*SandboxSpec{SandboxShared: sharedSandbox(), SandboxSeparate: separateSandbox()} {
		t.Run(placement, func(t *testing.T) {
			if placement == SandboxSeparate {
				sb.System.Nodes = []string{"pve1"}
			}
			p := sandboxPlatform(t, RunApply, sb)
			if placement == SandboxSeparate { // as TestApplyBuildsTheSeparateSandbox: a routed network, the cluster's machines Running
				p.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
				for _, name := range []string{"pc-sandbox-sandbox-pve1-x", "pc-sandbox-sandbox-system-pve1-x"} {
					m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": SandboxClusterName})
					m["status"] = map[string]any{"phase": "Running"}
					p.wl.put("/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/machines/"+name, m)
				}
			}
			p.upTo(stageSeedPlatform)
			// A machine of the platform cluster is still being built: the stage waits, look after look.
			slow := capiNS + "machines/pc-platform-system-pve1-x"
			p.seed.obj(slow)["status"] = map[string]any{"phase": "Provisioning"}
			for range 8 {
				if end := p.once(); !strings.HasPrefix(end, "defer:") {
					t.Fatalf("with a machine not Running: %s", end)
				}
			}
			if s := p.stage(stageCluster); s.State != StageWaiting {
				t.Fatalf("the stage cluster does not wait: %+v", s)
			}
			p.seed.obj(slow)["status"] = map[string]any{"phase": "Running"}
			if end := p.until(30); end != "complete" {
				t.Fatalf("first run: %s: %+v\n%+v", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform))
			}
			count := func() [4]int {
				return [4]int{p.pve.writeCount("POST /pools"), p.pve.writeCount("PUT /access/acl"), p.pve.writeCount("POST /access/users/"), p.pve.writeCount("DELETE /access/users/")}
			}
			want := [4]int{1, 1, 0, 0} // the pool and the one row
			if placement == SandboxSeparate {
				want = [4]int{1, 7, 1, 0} // the pool, the token and its rows (the six of a mint and the platform's vnet)
			}
			if got := count(); got != want || len(p.pve.failed) != 0 {
				t.Fatalf("first run: pool creates, ACL writes, token mints, token deletes %v, want %v; answered with a 500: %v", got, want, p.pve.failed)
			}

			// An apply that changes nothing writes nothing on Proxmox at all.
			writes := p.pve.writeCount("")
			for _, id := range []string{stageCluster, stageWorkloadPlatform, stageRegister} {
				p.again(id)
			}
			if end := p.until(30); end != "complete" {
				t.Fatalf("second run: %s", end)
			}
			if got := p.pve.writeCount(""); got != writes || len(p.pve.failed) != 0 {
				t.Fatalf("an apply with no change wrote %d times on Proxmox: %v; answered with a 500: %v", got-writes, p.pve.writes[writes:], p.pve.failed)
			}
			if placement != SandboxShared {
				return
			}
			// The row deleted by hand in Proxmox comes back with the next apply, in one write.
			p.pve.acl = nil
			p.again(stageCluster)
			if end := p.until(30); end != "complete" {
				t.Fatalf("third run: %s", end)
			}
			if !slices.Equal(p.pve.acl, []string{"/pool/proxcloud-sbx ProxCloudCAPI capmox@pve!capi delete=0"}) {
				t.Fatalf("the row deleted by hand: ACL writes %v", p.pve.acl)
			}
		})
	}
}

// A platform that a release before the offer installed, whose record holds the block all the same (the save refuses it
// until the upgrade, so only a record written past the save can): an apply runs with the installed BOM, which has no
// sandbox chart, builds nothing and asks nothing of Proxmox.
func TestSandboxRunRefusedOnABOMWithoutTheChart(t *testing.T) {
	old, ok := Lookup(previousSHA256["0.11.1"])
	if !ok || old.Feature(FeatureSandbox) != nil {
		t.Fatal("this build embeds the 0.11.1 BOM, which names no sandbox chart")
	}
	from := refOf(old)
	p := newPlatform(t, RunApply)
	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		run.BOM, in.Status.BOM = from, &from
		in.Spec.Sandbox = sharedSandbox()
	})
	p.upTo(stageCluster)
	if end := p.until(5); end != "fail:"+CodeSandboxRefused || len(p.pve.pools)+len(p.pve.acl)+len(p.pve.tokens) != 0 || p.seed.obj(appsPath+"pc-platform") != nil {
		t.Fatalf("end %s: %+v; pools %v, acl %v", end, p.stage(stageCluster), p.pve.pools, p.pve.acl)
	}
	if s := p.stage(stageCluster); !strings.Contains(s.Message, "release 0.11.1 has no sandbox chart") {
		t.Errorf("stage %+v", s)
	}
}

// The upgrade the offer arrives with, on the real pair: a platform that release 0.11.1, the last before the offer,
// installed moves to this build's BOM with no sandbox block. The plan has the cluster chart's row, the sandbox chart as added, the tenant cluster
// chart's record (0.1.19 to 0.1.21; separate needs 0.1.20 or newer), the three rows of the platform chart (0.1.3 to 0.1.4) and the eight of the
// third-party charts this BOM moves (0.11.1 pins what the 0.16.0 BOM does), and no machines row;
// the run passes the rollout check, moves the cluster's Application to the new chart and writes nothing of sandboxes:
// no pool, no ACL row, no token, no Application, no record, no third provider. The record lists every component but
// the sandbox chart. Only then is the block taken at the save, and its plan names the machines an apply would build.
func TestUpgradeFromTheLastReleaseBuildsNoSandbox(t *testing.T) {
	old, ok := Lookup(previousSHA256["0.11.1"])
	if !ok {
		t.Fatal("this build does not embed the 0.11.1 BOM")
	}
	cur := sandboxBOM(t)
	cur.Release = "0.12.0" // main's "-dev" BOM is no target of an upgrade; the pins are the ones under test
	// The pair gate: this build's BOM moves Kubernetes and kube-vip, so 0.11.1 takes them, or no pair of these tests
	// plans at all (bom0120 explains).
	cur.Kubernetes, cur.Seed.K3s, cur.Images.KubeVip = old.Kubernetes, old.Seed.K3s, old.Images.KubeVip
	from, to := refOf(old), refOf(cur)
	p := newPlatform(t, RunApply)
	p.mutate(func(run *Run, in *Installation, _ *Secrets) { run.BOM, in.Status.BOM = from, &from })
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("the installing run: %s", end)
	}
	_, in, _ := p.state.snapshot()
	in.Spec.Sandbox = sharedSandbox()
	if probs := in.SandboxProblems(); len(probs) != 1 || !strings.Contains(probs[0], "Upgrade the platform to release "+cur.Release+" first") {
		t.Fatalf("the block before the upgrade: %v", probs)
	}
	in.Spec.Sandbox = nil
	plan, err := PlanFor(in, to.SHA256)
	if err != nil || plan.Upgrade == nil || len(plan.Upgrade.Blocking) != 0 || hasMachines(plan.Upgrade.Changes) {
		t.Fatalf("the plan of the move: %+v %v", plan.Upgrade, err)
	}
	classes := map[string]string{}
	for _, c := range plan.Upgrade.Changes {
		classes[c.Cluster+"/"+c.Name] = c.Class
	}
	if classes["seed/"+ClusterName] != ClassChart || classes["workload/sandbox"] != ClassAdded ||
		classes["/tenantCharts.kubernetes"] != ClassRecordOnly || classes["seed/capi"] != ClassChart || classes["workload/capi-tenant"] != ClassChart ||
		classes["workload/platform"] != ClassChart || classes["/images.capmox"] != ClassProviderImage || classes["/images.clusterctl"] != ClassProviderImage ||
		classes["/tenantCharts.database"] != ClassRecordOnly || classes["workload/barman-cloud"] != ClassAdded ||
		classes["workload/objectstore"] != ClassAdded || classes["workload/objectstore-internal"] != ClassAdded || classes["workload/services-gateway"] != ClassAdded || classes["workload/mariadb-operator"] != ClassAdded ||
		classes["seed/cert-manager"] != ClassChart || classes["workload/cert-manager"] != ClassChart || classes["workload/cilium"] != ClassChart || classes["workload/proxmox-csi"] != ClassChart ||
		classes["workload/cnpg"] != ClassChart || classes["workload/kamaji-crds"] != ClassChart || classes["workload/kamaji-etcd"] != ClassChart || classes["workload/kamaji"] != ClassChart || len(classes) != 23 {
		t.Fatalf("the rows of the move: %v", classes)
	}

	p.start(t, to.SHA256, "upgrade lab to "+cur.Release)
	if end := p.until(30); end != "complete" {
		t.Fatalf("the upgrade: %s: %+v\n%+v", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform))
	}
	_, in, _ = p.state.snapshot()
	if *in.Status.BOM != to || !p.receipt(stageCluster).RolloutChecked || str(p.seed.obj(appsPath+ClusterName), "spec", "source", "targetRevision") != ClusterChartVersion(cur.BOM) {
		t.Fatalf("status %+v, cluster stage %+v", in.Status.BOM, p.stage(stageCluster))
	}
	if len(p.pve.pools)+len(p.pve.acl)+len(p.pve.tokens) != 0 || p.seed.obj(sandboxApp) != nil || in.Status.Sandbox != nil || len(p.sites) != 0 ||
		in.Status.Providers == nil || in.Status.Providers.Sandbox != "" || len(in.Status.Components) != len(cur.BOM.For(Spec{}).Components) {
		t.Fatalf("pools %v, acl %v, sandbox %+v, providers %+v, %d components", p.pve.pools, p.pve.acl, in.Status.Sandbox, in.Status.Providers, len(in.Status.Components))
	}
	for _, c := range in.Status.Components {
		if c.Name == "sandbox" {
			t.Errorf("the record names the sandbox chart: %+v", c)
		}
	}
	// Asking: the save takes the block now, and the plan of the apply names the group's machines.
	in.Spec.Sandbox = sharedSandbox()
	if probs := in.SandboxProblems(); probs != nil {
		t.Fatalf("the block after the upgrade: %v", probs)
	}
	plan, err = PlanFor(in, "")
	if err != nil || len(plan.Blocking) != 0 {
		t.Fatalf("the plan with the block: %+v %v", plan, err)
	}
	rows := map[string]PlanChange{}
	for _, c := range plan.Changes {
		rows[c.Name] = c
	}
	if c := rows["sandbox"]; !strings.HasPrefix(c.To, SandboxShared+" (sandbox: 1 x 2 cores") || c.Class != ClassMachines || rows["sandbox-pool"].To == "" || rows["sandbox-access"].To == "" || len(rows) != 3 {
		t.Errorf("the rows of the apply: %+v", plan.Changes)
	}
}

// in2bom is the BOM the run tests apply (this build's, under sandboxBOM).
func in2bom(t *testing.T) *BOM {
	t.Helper()
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	return cur.BOM
}

// Without the block nothing of a sandbox is asked of Proxmox or of the clusters, also under a BOM with the chart.
func TestApplyWithoutSandboxWritesNothingOfIt(t *testing.T) {
	p := sandboxPlatform(t, RunApply, nil)
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("end %s", end)
	}
	_, in, _ := p.state.snapshot()
	if len(p.pve.pools)+len(p.pve.acl)+len(p.pve.tokens) != 0 || p.seed.obj(sandboxApp) != nil || in.Status.Sandbox != nil ||
		p.wl.obj(seedNS+"sandbox-system/secrets/sandbox-proxy-tls") != nil || len(in.Status.Components) != len(in2bom(t).For(Spec{}).Components) {
		t.Fatalf("pools %v, acl %v, status %+v, %d components", p.pve.pools, p.pve.acl, in.Status.Sandbox, len(in.Status.Components))
	}
	// The provider side as well: no sandbox settings on the Proxmox provider, the two tenant providers and no third,
	// and no record of a sandbox provider or of an attach choice applied to one.
	if len(p.sites) != 0 || len(p.registers) != 2 || in.Status.Providers == nil || in.Status.Providers.Sandbox != "" || in.Status.SandboxAttach != "" {
		t.Fatalf("%d writes of sandbox settings, %d providers registered, providers %+v, sandbox attach %q", len(p.sites), len(p.registers), in.Status.Providers, in.Status.SandboxAttach)
	}
}

// Proxmox refuses the row (a site whose portal token lost its role on the pool): the run stops before the cluster's
// Application is touched and says which script to run again.
func TestSandboxAccessRefused(t *testing.T) {
	p := sandboxPlatform(t, RunApply, sharedSandbox())
	p.upTo(stageCluster)
	p.pve.refuseACL = true
	if end := p.until(5); end != "fail:"+CodeSandboxAccessFailed {
		t.Fatalf("end %s: %+v", end, p.stage(stageCluster))
	}
	if s := p.stage(stageCluster); !strings.Contains(s.Message, "Run the managed-services script again as root") || p.seed.obj(appsPath+"pc-platform") != nil {
		t.Fatalf("stage %+v", s)
	}
}

// Placement off on a platform with a built shared group: the sandbox chart's Application goes with a cascade, the
// group's MachineDeployment is deleted, and once the pool is empty the row, the pool and the record are gone.
func TestSandboxOff(t *testing.T) {
	p := sandboxPlatform(t, RunApply, &SandboxSpec{Placement: SandboxOff})
	now := time.Now().UTC()
	p.mutate(func(_ *Run, in *Installation, sec *Secrets) {
		in.Status.Sandbox = &SandboxStatus{Placement: SandboxShared, NodeRange: "10.200.200.64/28", ProxyAddress: "10.200.200.210", Count: 1, BuiltAt: &now}
		sec.SandboxTLSCert, sec.SandboxTLSKey = "cert", "key-0123456789"
	})
	p.pve.pools = []string{pve.SandboxPool}
	p.seed.put(sandboxApp, meta("pc-platform-sandbox", nil))
	p.seed.put(capiNS+"machinedeployments/pc-platform-sandbox-pve1", meta("pc-platform-sandbox-pve1", map[string]any{"cluster.x-k8s.io/cluster-name": ClusterName, "proxcloud.io/node-group": SandboxGroup}))
	p.wl.put("/api/v1/namespaces/sandbox-system", meta("sandbox-system", nil))
	p.upTo(stageCluster)
	// A sandbox VM is still in the pool: the row and the pool stay until it is gone.
	p.pve.templates = []pve.ClusterResource{{Type: "qemu", VMID: 140, Node: "pve1", Pool: pve.SandboxPool}}
	if end := p.until(6); !strings.HasPrefix(end, "defer:") {
		t.Fatalf("with a VM in the pool: %s %+v", end, p.stage(stageCluster))
	}
	if s := p.stage(stageCluster); s.Code != CodeMachineDeleteStuck || !strings.Contains(s.Message, "VM 140") || len(p.pve.acl) != 0 || len(p.pve.pools) != 1 {
		t.Fatalf("stage %+v, acl %v", s, p.pve.acl)
	}
	if i, j := slices.Index(p.seed.writes, "PATCH "+sandboxApp), slices.Index(p.seed.writes, "DELETE "+sandboxApp); i < 0 || j < i || p.seed.obj(sandboxApp) != nil {
		t.Fatalf("the Application is given the cascade's finalizer, then deleted: %v", p.seed.writes)
	}
	if p.seed.obj(capiNS+"machinedeployments/pc-platform-sandbox-pve1") != nil || p.wl.obj("/api/v1/namespaces/sandbox-system") != nil {
		t.Fatal("the group's MachineDeployment or the chart's namespace is left")
	}
	p.pve.templates = nil
	if end := p.until(30); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(stageCluster))
	}
	_, in, sec := p.state.snapshot()
	if in.Status.Sandbox != nil || sec.SandboxTLSKey != "" || len(p.pve.pools) != 0 || !slices.Equal(p.pve.acl, []string{"/pool/proxcloud-sbx ProxCloudCAPI capmox@pve!capi delete=1"}) {
		t.Fatalf("status %+v, pools %v, acl %v", in.Status.Sandbox, p.pve.pools, p.pve.acl)
	}
	app := p.seed.obj(appsPath + "pc-platform")
	if groups, _ := dig(app, "spec", "source", "helm", "valuesObject", "nodeGroups").([]any); len(groups) != 3 {
		t.Errorf("the cluster keeps %d groups", len(groups))
	}
}

// A run does not turn a built placement into the other one.
func TestSandboxSwitchRefused(t *testing.T) {
	p := sandboxPlatform(t, RunApply, separateSandbox())
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.Status.Sandbox = &SandboxStatus{Placement: SandboxShared}
	})
	p.upTo(stageCluster)
	if end := p.until(5); end != "fail:"+CodeSandboxRefused || len(p.pve.writes) != 0 {
		t.Fatalf("end %s, Proxmox writes %v", end, p.pve.writes)
	}
}

// An apply with placement separate, on a routed platform network (one node): the portal mints the cluster's token
// with a scope that names the platform's vnet, the token reaches the platform cluster as one Secret that does not
// look like a tenant cluster's, and the cluster's Application carries the cascade's finalizer and the tenant chart.
func TestApplyBuildsTheSeparateSandbox(t *testing.T) {
	sb := separateSandbox()
	sb.System.Nodes = []string{"pve1"}
	p := sandboxPlatform(t, RunApply, sb)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
	for _, name := range []string{"pc-sandbox-sandbox-pve1-x", "pc-sandbox-sandbox-system-pve1-x"} {
		m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": SandboxClusterName})
		m["status"] = map[string]any{"phase": "Running"}
		p.wl.put("/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/machines/"+name, m)
	}
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("end %s: %+v\n%+v\n%s", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform), p.logs)
	}
	_, in, sec := p.state.snapshot()
	if !slices.Equal(p.pve.tokens, []string{"capmox@pve!pc-sandbox"}) || sec.Sandbox == nil || sec.Sandbox.TokenID != "capmox@pve!pc-sandbox" {
		t.Fatalf("tokens %v, stored %+v", p.pve.tokens, sec.Sandbox)
	}
	want := []string{
		"/pool/proxcloud-sbx ProxCloudCAPI capmox@pve!pc-sandbox delete=0",
		"/storage/local-lvm ProxCloudCAPI capmox@pve!pc-sandbox delete=0",
		"/pool/pc-templates PVETemplateUser capmox@pve!pc-sandbox delete=0",
		"/nodes ProxCloudCAPI capmox@pve!pc-sandbox delete=0",
		"/sdn/zones/localnetwork ProxCloudCAPI capmox@pve!pc-sandbox delete=0",
		"/storage/local PVEDatastoreAdmin capmox@pve!pc-sandbox delete=0",
		"/sdn/zones/pcplat/pcplat0 ProxCloudCAPI capmox@pve!pc-sandbox delete=0",
	}
	if !slices.Equal(p.pve.acl, want) {
		t.Fatalf("the token's rows:\n%s\nwant\n%s", strings.Join(p.pve.acl, "\n"), strings.Join(want, "\n"))
	}
	// The platform's own Cluster API gets no row on the pool: the sandbox cluster's token alone builds there.
	if slices.ContainsFunc(p.pve.acl, func(a string) bool { return strings.Contains(a, pve.CAPITokenID) }) {
		t.Errorf("a row for %s: %v", pve.CAPITokenID, p.pve.acl)
	}
	app := p.seed.obj(appsPath + SandboxClusterName)
	fin, _ := dig(app, "metadata", "finalizers").([]any)
	if app == nil || len(fin) != 1 || str(app, "spec", "source", "chart") != "proxmox-kamaji-cluster" || str(app, "spec", "destination", "namespace") != SandboxClusterName ||
		str(app, "spec", "source", "helm", "valuesObject", "proxmox", "network", "bridge") != "pcplat0" {
		t.Fatalf("the cluster's Application: %v", app)
	}
	secret := p.wl.obj(seedNS + "pc-sandbox/secrets/" + SandboxCredentialsSecret)
	if secret == nil || str(secret, "metadata", "labels", "app.kubernetes.io/managed-by") != ManagedBy || dig(secret, "metadata", "labels", "proxcloud.io/service") != nil {
		t.Fatalf("the token's Secret: %v", secret)
	}
	ns := p.wl.obj("/api/v1/namespaces/pc-sandbox")
	if ns == nil || !strings.Contains(str(ns, "metadata", "annotations", "scheduler.alpha.kubernetes.io/node-selector"), "kamaji") {
		t.Errorf("the namespace's placement: %v", ns)
	}
	st := in.Status.Sandbox
	if st == nil || st.Placement != SandboxSeparate || st.Count != 1 || st.SystemCount != 1 || st.ChartVersion != in2bom(t).TenantCharts.Kubernetes.Version || st.BuiltAt == nil {
		t.Fatalf("status %+v", st)
	}
	// No Application of the sandbox chart on the platform cluster, and no sandbox group in it.
	if p.seed.obj(sandboxApp) != nil || len(in.Status.Components) != len(in2bom(t).For(Spec{}).Components) {
		t.Errorf("separate renders the sandbox chart on the platform cluster")
	}
	p.leaks(t, sec.Sandbox.Secret)
	// A second apply mints nothing again.
	for _, id := range []string{stageCluster, stageWorkloadPlatform} {
		p.again(id)
	}
	if end := p.until(30); end != "complete" || len(p.pve.acl) != len(want) || len(p.pve.tokens) != 1 {
		t.Fatalf("second apply: %s, %d rows, tokens %v", end, len(p.pve.acl), p.pve.tokens)
	}
}

// The machines of the separate cluster are cloned, booted and joined on the time of stage workload-platform, whose
// deadline is a wave's 20 minutes: 8.5 of them went to two machines on the lab (drill E4-C), and the sandbox chart the
// stage waits for next is tried again only once Cilium's CRDs exist. So the stage has two clocks of its own here, each
// started once:
//
//   - the machines get the time stage cluster gives a machine (60 minutes), from the first look that finds one
//     missing. A clone that takes 45 minutes does not end the stage; one that is not done at that deadline does, with
//     the count of machines;
//   - the wait for the sandbox chart gets a wave's 20 minutes from the moment every machine is Running, not what the
//     machines left of theirs.
func TestSeparateSandboxWaitStartsAgainWhenItsMachinesRun(t *testing.T) {
	if sandboxMachinesStall != stageDefs[stageCluster].deadline || sandboxMachinesStall <= waveStall {
		t.Fatalf("the sandbox cluster's machines get %s, stage cluster gives a machine %s and a wave has %s", sandboxMachinesStall, stageDefs[stageCluster].deadline, waveStall)
	}
	build := func(t *testing.T) (*platform, func(want string) Stage) {
		sb := separateSandbox()
		sb.System.Nodes = []string{"pve1"}
		p := sandboxPlatform(t, RunApply, sb)
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
		// The sandbox chart is not in yet: neither identity has a token.
		for _, name := range []string{sandboxPortalToken, sandboxFirewallToken} {
			delete(p.sbx.objs, seedNS+"sandbox-system/secrets/"+name)
		}
		p.upTo(stageSeedPlatform)
		return p, func(want string) Stage {
			t.Helper()
			for range 30 {
				end := p.once()
				if s := p.stage(stageWorkloadPlatform); strings.Contains(s.Message, want) {
					return s
				}
				if !strings.HasPrefix(end, "defer:") {
					t.Fatalf("end %s before the stage said %q: %+v\n%s", end, want, p.stage(stageWorkloadPlatform), p.logs)
				}
			}
			t.Fatalf("the stage never said %q: %+v", want, p.stage(stageWorkloadPlatform))
			return Stage{}
		}
	}
	// age moves the stage's clocks d into the past, as if the run had waited that long for the clones.
	age := func(p *platform, d time.Duration) {
		p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
			for i := range run.Stages {
				if s := &run.Stages[i]; s.ID == stageWorkloadPlatform {
					started, progress, deadline, seen := s.StartedAt.Add(-d), s.LastProgressAt.Add(-d), s.Deadline.Add(-d), s.Receipt.SandboxMachinesAt.Add(-d)
					s.StartedAt, s.LastProgressAt, s.Deadline, s.Receipt.SandboxMachinesAt = &started, &progress, &deadline, &seen
				}
			}
		})
	}
	run := func(p *platform) {
		for _, name := range []string{"pc-sandbox-sandbox-pve1-x", "pc-sandbox-sandbox-system-pve1-x"} {
			m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": SandboxClusterName})
			m["status"] = map[string]any{"phase": "Running"}
			p.wl.put("/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/machines/"+name, m)
		}
	}

	p, look := build(t)
	cloning := look("0 of 2 machines are Running")
	if _, in, _ := p.state.snapshot(); in.Status.Sandbox == nil || in.Status.Sandbox.BuiltAt != nil {
		t.Fatalf("before a machine runs: %+v", in.Status.Sandbox)
	}
	var seen *time.Time
	if cloning.Receipt != nil {
		seen = cloning.Receipt.SandboxMachinesAt
	}
	if seen == nil || cloning.Deadline == nil || !cloning.Deadline.Equal(seen.Add(sandboxMachinesStall)) || cloning.Deadline.Sub(*cloning.StartedAt) <= waveStall {
		t.Fatalf("while the machines are cloned the stage's deadline is %v (it started %v, saw them missing %v), want %s after that look", cloning.Deadline, cloning.StartedAt, seen, sandboxMachinesStall)
	}
	// Once: a stage that keeps waiting for them does not keep its deadline away.
	if again := look("0 of 2 machines are Running"); !again.Deadline.Equal(*cloning.Deadline) || !again.Receipt.SandboxMachinesAt.Equal(*seen) {
		t.Fatalf("the machines' deadline moved again: %v, was %v", again.Deadline, cloning.Deadline)
	}
	// A slow clone: 45 minutes on, well past a wave's time, the stage still waits.
	age(p, 45*time.Minute)
	if slow := look("0 of 2 machines are Running"); slow.State != StageWaiting || time.Since(*slow.StartedAt) < 2*waveStall || !slow.Deadline.After(time.Now()) {
		t.Fatalf("45 minutes into the clones: %+v", slow)
	}
	run(p)
	waiting := look("has not filled")
	_, in, _ := p.state.snapshot()
	built := in.Status.Sandbox.BuiltAt
	if built == nil || waiting.Deadline == nil || !waiting.Deadline.Equal(built.Add(waveStall)) {
		t.Fatalf("the machines run since %v: the stage's deadline is %v, want %s after they ran", built, waiting.Deadline, waveStall)
	}
	// Once: a stage that keeps waiting for the chart does not keep its deadline away.
	p.once()
	if again := p.stage(stageWorkloadPlatform); !again.Deadline.Equal(*waiting.Deadline) {
		t.Fatalf("the deadline moved again: %v, was %v", again.Deadline, waiting.Deadline)
	}
	p.sandboxIdentities(p.sbx)
	if end := p.until(10); end != "complete" {
		t.Fatalf("with the identities: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}

	// Machines that are not Running at their own deadline end the stage, and the run says how many are.
	p, look = build(t)
	look("0 of 2 machines are Running")
	age(p, sandboxMachinesStall+time.Minute)
	if end := p.once(); end != "fail:"+CodeControlPlaneTimeout || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "0 of 2 machines are Running") {
		t.Fatalf("machines that never ran: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
}

// A change of the machine size of a group of a fixed size on the separate sandbox cluster is waited for as on the platform
// cluster (#1198): for ArgoCD's sync of the settings, and for a machine of the new size in the place of each old one, each
// of which starts the stage's time again. A replacement Proxmox refuses fails the run with its reason.
func TestSeparateSandboxIsWaitedForAtANewSize(t *testing.T) {
	const ns, md, machine = "/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/", "pc-sandbox-sandbox-pve1", "pc-sandbox-sandbox-pve1-x"
	start := func(t *testing.T) (*platform, func(name, template, phase string, cond map[string]any)) {
		sb := separateSandbox()
		sb.System.Nodes = []string{"pve1"}
		p := sandboxPlatform(t, RunApply, sb)
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
		put := func(name, template, phase string, cond map[string]any) {
			m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": SandboxClusterName, nodeGroupLabel: SandboxGroup, "proxcloud.io/machine-deployment": strings.TrimSuffix(strings.TrimSuffix(name, "-x"), "-new")})
			m["spec"], m["status"] = map[string]any{"infrastructureRef": map[string]any{"name": name + "-infra"}}, map[string]any{"phase": phase}
			p.wl.put(ns+"machines/"+name, m)
			pm := meta(name+"-infra", nil)
			pm["metadata"].(map[string]any)["annotations"] = map[string]any{clonedFrom: template}
			pm["status"] = map[string]any{"conditions": []any{cond}}
			p.wl.put("/apis/infrastructure.cluster.x-k8s.io/v1alpha2/namespaces/pc-sandbox/proxmoxmachines/"+name+"-infra", pm)
		}
		up := map[string]any{"type": vmProvisioned, "status": "True"}
		put(machine, "small", "Running", up)
		put("pc-sandbox-sandbox-system-pve1-x", "small", "Running", up)
		p.asksOn(md, SandboxGroup, "small")
		p.asksOn("pc-sandbox-sandbox-system-pve1", SandboxSystemGroup, "small")
		p.upTo(stageSeedPlatform)
		if end := p.until(30); end != "complete" {
			t.Fatalf("the build: %s: %+v", end, p.stage(stageWorkloadPlatform))
		}
		p.again(stageWorkloadPlatform)
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Sandbox.Cores += 2 })
		return p, put
	}
	waits := func(t *testing.T, p *platform, want string) Stage {
		t.Helper()
		end := p.once()
		s := p.stage(stageWorkloadPlatform)
		if end != "defer:waiting_workload_platform" || !strings.Contains(s.Message, want) {
			t.Fatalf("want a wait with %q: %s: %q", want, end, s.Message)
		}
		return s
	}

	p, put := start(t)
	p.seed.unsynced[SandboxClusterName] = true
	waits(t, p, "Waiting for ArgoCD to sync pc-sandbox with its new settings")
	delete(p.seed.unsynced, SandboxClusterName)
	// ArgoCD syncs while the run looks, and Cluster API's counts still are those of the old machine.
	p.seed.onApply = func(app map[string]any) {
		if str(app, "metadata", "name") == SandboxClusterName {
			p.asksOn(md, SandboxGroup, "large")
		}
	}
	first := waits(t, p, "1 of 2 machines are of an earlier size")
	if first.Receipt.SandboxMachinesAt == nil || first.Receipt.SandboxMachinesLeft != 1 || !first.Deadline.Equal(first.Receipt.SandboxMachinesAt.Add(sandboxMachinesStall)) {
		t.Fatalf("the time for the replacement: %v, %+v", first.Deadline, first.Receipt)
	}
	if again := waits(t, p, "of an earlier size"); !again.Deadline.Equal(*first.Deadline) {
		t.Fatalf("nothing was replaced, and the deadline moved from %v to %v", first.Deadline, again.Deadline)
	}
	// The old machine is gone and the new one is being cloned: one more replaced starts the time again.
	p.wl.drop(ns + "machines/" + machine)
	put(md+"-new", "large", "Provisioning", map[string]any{"type": vmProvisioned, "status": "False", "reason": "CloningFailed", "message": "the clone is tried again"})
	if s := waits(t, p, "CloningFailed: the clone is tried again"); !s.Deadline.After(*first.Deadline) || s.Receipt.SandboxMachinesLeft != 0 {
		t.Fatalf("one machine was replaced: %v, was %v, %+v", s.Deadline, first.Deadline, s.Receipt)
	}
	put(md+"-new", "large", "Running", map[string]any{"type": vmProvisioned, "status": "True"})
	if end := p.until(10); end != "complete" {
		t.Fatalf("every machine has the new size: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}

	p, put = start(t)
	p.asksOn(md, SandboxGroup, "large")
	put(md+"-new", "large", "Provisioning", map[string]any{"type": vmProvisioned, "status": "False", "reason": "VMProvisionFailed", "message": "cannot reserve 4294967296B of memory on node pve1"})
	if end, s := p.once(), p.stage(stageWorkloadPlatform); end != "fail:"+CodeMachineFailed || !strings.Contains(s.Message, "cannot reserve 4294967296B of memory on node pve1") ||
		!strings.Contains(s.Message, "on the platform cluster, with the admin kubeconfig in Secret pc-platform/pc-platform-kubeconfig on the seed (kubectl -n pc-sandbox delete machine pc-sandbox-sandbox-pve1-new") {
		t.Fatalf("a replacement without room: %s: %+v", end, s)
	}

	// The cluster has a token of its own: the advice of capmox_auth_failed, to paste the one of the settings, is wrong for it.
	p, put = start(t)
	p.asksOn(md, SandboxGroup, "large")
	put(md+"-new", "large", "Provisioning", map[string]any{"type": vmProvisioned, "status": "False", "reason": "VMProvisionFailed", "message": "not authorized to access endpoint"})
	if end, s := p.once(), p.stage(stageWorkloadPlatform); end != "fail:"+CodeMachineFailed || !strings.Contains(s.Message, "Proxmox refuses capmox@pve!pc-sandbox, this cluster's own token") {
		t.Fatalf("a refused token: %s: %+v", end, s)
	}
}

// asksOn writes a settled MachineDeployment of the separate sandbox cluster whose machines are to be made from template.
func (p *platform) asksOn(name, group, template string) {
	md := settledDeployment(name, group)
	md["metadata"].(map[string]any)["labels"].(map[string]any)["cluster.x-k8s.io/cluster-name"] = SandboxClusterName
	md["spec"].(map[string]any)["template"] = map[string]any{"spec": map[string]any{"infrastructureRef": map[string]any{"name": template}}}
	p.wl.put("/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/machinedeployments/"+name, md)
}

// A site that tried placement separate with 0.12.0-rc.2, whose BOM names tenant cluster chart 0.1.19: the record holds
// separate, and a run began the cluster and failed (drill E4-A). The Check's spec row names the one order that works:
// off and apply, the upgrade, then separate. Both subtests walk it on the fakes, the off's run included (ArgoCD and
// Cluster API are the fakes' model: an off after the failed build of rc.2 on a real site is
// v0120-reports/rc2b-drill-E5.md). The second begins with the two shorter ways a reader might try first:
//
//   - the upgrade alone: it is an apply, nothing refuses its start, and its stage 1 fails on that same row while
//     separate is stored (the row is read against the BOM the platform is on, not the one it moves to). The upgrade
//     has then begun, so the apply that follows the off goes on to its target: it removes the cluster and moves the
//     BOM in one run;
//   - shared: a change of a placement a run began, which the save answers 409 fixed_fields (FixedChanges).
func TestFailedSeparateBuildOnAnOlderChartHasOneWayOut(t *testing.T) {
	old, ok := Lookup(previousSHA256["0.12.0-rc.2"])
	if !ok || kamaji.ChartHasOperatorTolerations(old.TenantCharts.Kubernetes.Version) {
		t.Fatalf("this build embeds the 0.12.0-rc.2 BOM, which names tenant cluster chart 0.1.19: %v %+v", ok, old.TenantCharts.Kubernetes)
	}
	sb := separateSandbox()
	// failed is a platform that 0.12.0-rc.2 installed, with what its failed build of separate left: the record, the
	// token, the pool and the cluster's Application.
	failed := func(t *testing.T) (p *platform, from, to BOMRef, confirm string) {
		cur := separateChart(t)
		cur.Release = "0.12.0" // main's "-dev" BOM is no target of an upgrade; the pins are the ones under test
		// The pair gate: this build's BOM moves Kubernetes and kube-vip, so 0.12.0-rc.2 takes them (bom0120).
		cur.Kubernetes, cur.Seed.K3s, cur.Images.KubeVip = old.Kubernetes, old.Seed.K3s, old.Images.KubeVip
		from, to = refOf(old), refOf(cur)
		p = newPlatform(t, RunApply)
		p.mutate(func(run *Run, in *Installation, _ *Secrets) { run.BOM, in.Status.BOM = from, &from })
		p.upTo(stageSeedPlatform)
		if end := p.until(30); end != "complete" {
			t.Fatalf("the installing run: %s", end)
		}
		p.mutate(func(_ *Run, in *Installation, sec *Secrets) {
			in.Spec.Sandbox = sb
			in.Status.Sandbox = &SandboxStatus{Placement: SandboxSeparate, NodeRange: sb.NodeRange, ProxyAddress: sb.ProxyAddress, Count: 1, Nodes: []string{"pve1"},
				SystemCount: 1, SystemNodes: []string{"pve2"}, ChartVersion: old.TenantCharts.Kubernetes.Version}
			sec.Sandbox = &TokenCredential{TokenID: "capmox@pve!" + SandboxClusterName, Secret: "sbx-token-0123456789"}
		})
		p.pve.pools, p.pve.tokens = []string{pve.SandboxPool}, []string{"capmox@pve!" + SandboxClusterName}
		p.seed.put(appsPath+SandboxClusterName, meta(SandboxClusterName, nil))
		// The Check's spec row, as Preflight.Run fills it (TestPreflight has the real row for this installation).
		p.r.Preflight = func(_ context.Context, in *Installation) ([]Check, error) {
			if why := in.SandboxProblems(); len(why) > 0 {
				return []Check{{ID: "spec", Status: CheckFail, Message: strings.Join(why, "\n")}}, nil
			}
			return []Check{{ID: "spec", Status: CheckOK}}, nil
		}
		return p, from, to, "upgrade lab to " + cur.Release
	}
	stored := func(p *platform) *Installation {
		_, in, _ := p.state.snapshot()
		return in
	}
	// off saves placement off, which the save takes, and applies it: stage 1 passes, and the run leaves nothing of the
	// cluster on Proxmox, on the seed or in the record.
	off := func(t *testing.T, p *platform) {
		t.Helper()
		in := stored(p)
		next := *in
		next.Spec.Sandbox = &SandboxSpec{Placement: SandboxOff}
		if fixed, probs := FixedChanges(in, &next), next.SandboxProblems(); len(fixed) != 0 || probs != nil || next.Validate() != nil {
			t.Fatalf("off: fixed fields %v, problems %v, %v", fixed, probs, next.Validate())
		}
		if checks, _ := p.r.Preflight(context.Background(), &next); !OK(checks) {
			t.Fatalf("the Check with off stored: %+v", checks)
		}
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Sandbox = next.Spec.Sandbox })
		p.start(t, "", "") // from the cluster's stage on: stage 1 passes (above), and the fakes hold no image import
		if end := p.until(40); end != "complete" {
			t.Fatalf("the off: %s: %+v", end, p.stage(stageCluster))
		}
		_, in, sec := p.state.snapshot()
		if in.Status.Sandbox != nil || sec.Sandbox != nil || len(p.pve.pools)+len(p.pve.tokens) != 0 || p.seed.obj(appsPath+SandboxClusterName) != nil {
			t.Fatalf("after the off: sandbox %+v, pools %v, tokens %v, Application %v", in.Status.Sandbox, p.pve.pools, p.pve.tokens, p.seed.obj(appsPath+SandboxClusterName) != nil)
		}
	}
	separate := func(p *platform) (fixed, problems []string) {
		in := stored(p)
		next := *in
		next.Spec.Sandbox = sb
		return FixedChanges(in, &next), next.SandboxProblems()
	}

	t.Run("the order the row names", func(t *testing.T) {
		p, from, to, confirm := failed(t)
		probs := stored(p).SandboxProblems()
		if len(probs) != 1 {
			t.Fatalf("the Check's spec row for the failed build: %v", probs)
		}
		at := func(part string) int { return strings.Index(probs[0], part) }
		first, upgrade, again := at("Set placement off and apply"), at("then upgrade the platform to a release whose BOM names chart "+kamaji.OperatorTolerationsChartVersion), at("then set placement separate")
		if first < 0 || upgrade < first || again < upgrade || at("names cluster chart 0.1.19") < 0 || at("every apply stops at this row while separate is stored") < 0 ||
			at("shared is refused once a run has begun a cluster") < 0 || strings.Contains(probs[0], "or set placement shared") {
			t.Fatalf("the row does not name off, the upgrade and separate in that order: %s", probs[0])
		}
		// Off and apply, on the BOM the platform is on.
		off(t, p)
		if in := stored(p); *in.Status.BOM != from || in.Status.TargetBOM != nil {
			t.Fatalf("the off moved the platform: %+v, target %+v", in.Status.BOM, in.Status.TargetBOM)
		}
		// Not yet separate: the platform is still on the older chart. With nothing begun the row offers shared too.
		if _, probs := separate(p); len(probs) != 1 || !strings.Contains(probs[0], "Set placement off, or shared, which") {
			t.Fatalf("separate before the upgrade: %v", probs)
		}
		// The upgrade.
		plan, err := PlanFor(stored(p), to.SHA256)
		if err != nil || plan.Upgrade == nil || len(plan.Upgrade.Blocking) != 0 || hasMachines(plan.Upgrade.Changes) {
			t.Fatalf("the plan of the upgrade with off stored: %+v %v", plan.Upgrade, err)
		}
		p.start(t, to.SHA256, confirm)
		if end := p.until(40); end != "complete" || *stored(p).Status.BOM != to {
			t.Fatalf("the upgrade with off stored: %s: %+v, BOM %+v", end, p.stage(stageCluster), stored(p).Status.BOM)
		}
		// Then separate.
		if fixed, probs := separate(p); len(fixed) != 0 || probs != nil {
			t.Fatalf("separate after the upgrade: fixed fields %v, problems %v", fixed, probs)
		}
	})

	t.Run("the upgrade or shared first", func(t *testing.T) {
		p, from, to, confirm := failed(t)
		// The upgrade while separate is stored: it starts, and stops at stage 1 on the row, with nothing asked of Proxmox.
		var err error
		p.mutate(func(run *Run, in *Installation, _ *Secrets) {
			*run = Run{ID: run.ID, InstallationID: in.ID, Kind: RunApply, State: RunQueued}
			for _, id := range stageIDs(RunApply, "") {
				run.Stages = append(run.Stages, Stage{ID: id, State: StagePending})
			}
			err = startApply(run, in, to.SHA256, confirm, "", SeedBackup{Taken: true}, RollRead{Read: true})
		})
		if err != nil {
			t.Fatalf("the upgrade is refused at its start, not at stage 1: %v", err)
		}
		p.jobs = &fakeJobs{}
		p.r.Jobs = p.jobs
		writes := len(p.pve.writes)
		if end := p.until(3); end != "fail:"+CodePreflightFailed || len(p.pve.writes) != writes {
			t.Fatalf("the upgrade with separate stored: %s, stage %+v, Proxmox writes %v", end, p.stage(StageValidate), p.pve.writes[writes:])
		}
		if items := p.stage(StageValidate).Items; len(items) != 1 || items[0].ID != "spec" || !strings.Contains(items[0].Message, "Set placement off and apply") {
			t.Fatalf("stage 1 of the upgrade: %+v", p.stage(StageValidate))
		}
		in := stored(p)
		if *in.Status.BOM != from || in.Status.TargetBOM == nil || *in.Status.TargetBOM != to || in.Status.Sandbox == nil {
			t.Fatalf("after the refused upgrade: BOM %+v, target %+v, sandbox %+v", in.Status.BOM, in.Status.TargetBOM, in.Status.Sandbox)
		}
		// Shared in its place: refused, the placement of a begun cluster only goes to off.
		next := *in
		next.Spec.Sandbox = sharedSandbox()
		if fixed := FixedChanges(in, &next); !slices.Contains(fixed, "spec.sandbox.placement") {
			t.Fatalf("shared after a run began the separate cluster: fixed fields %v", fixed)
		}
		// Off and apply: the upgrade has begun, so this apply goes on to its target and removes the cluster on the way.
		off(t, p)
		if in := stored(p); *in.Status.BOM != to || in.Status.TargetBOM != nil {
			t.Fatalf("the apply after the off did not finish the upgrade: %+v, target %+v", in.Status.BOM, in.Status.TargetBOM)
		}
		if fixed, probs := separate(p); len(fixed) != 0 || probs != nil {
			t.Fatalf("separate after the upgrade: fixed fields %v, problems %v", fixed, probs)
		}
	})
}

// A first install of 0.12.0-rc.2 that failed in its build of separate has no BOM on record yet, so nothing is upgraded:
// its Retry runs under this build's BOM. The cluster it began keeps chart 0.1.19 (SandboxStatus.ChartVersion), under
// which it never comes up: the run stops at stage workload-platform before it applies anything of that cluster, and
// says the way out, where the run of rc.2 waited the stage's 20 minutes and named a missing Secret.
func TestRetryOfASeparateBuildBegunOnAnOlderChartSaysTheWayOut(t *testing.T) {
	sb := separateSandbox()
	sb.System.Nodes = []string{"pve1"}
	p := sandboxPlatform(t, RunApply, sb)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		routed(in)
		in.Status.Sandbox = &SandboxStatus{Placement: SandboxSeparate, NodeRange: sb.NodeRange, ProxyAddress: sb.ProxyAddress, Count: 1, Nodes: []string{"pve1"},
			SystemCount: 1, SystemNodes: []string{"pve1"}, ChartVersion: "0.1.19"}
	})
	if _, in, _ := p.state.snapshot(); in.Status.BOM != nil || in.SandboxProblems() != nil {
		t.Fatalf("a platform that was never installed is held to this build's BOM: %+v %v", in.Status.BOM, in.SandboxProblems())
	}
	p.upTo(stageSeedPlatform)
	end := p.until(40)
	s := p.stage(stageWorkloadPlatform)
	if end != "fail:"+CodeComponentUnhealthy || !strings.Contains(s.Message, "under cluster chart 0.1.19 the sandbox cluster never comes up") ||
		!strings.Contains(s.Message, "set placement off, apply, then set separate again") {
		t.Fatalf("end %s, stage %+v", end, s)
	}
	if p.seed.obj(appsPath+SandboxClusterName) != nil {
		t.Error("the run applied the sandbox cluster's Application under a chart it refuses")
	}
}

// Remove on a platform with sandboxes. Separate: the sandbox cluster's Application is deleted before anything of the
// platform cluster is touched (its machines need the platform cluster's Cluster API and Kamaji). Both: once the
// platform cluster is gone, the token or the ACL row, the pool and the record go, with the portal token.
func TestRemoveWithSandboxes(t *testing.T) {
	for placement, row := range map[string]string{SandboxShared: "/pool/proxcloud-sbx ProxCloudCAPI capmox@pve!capi delete=1", SandboxSeparate: ""} {
		t.Run(placement, func(t *testing.T) {
			sandboxBOM(t)
			p := removal(t)
			p.mutate(func(_ *Run, in *Installation, sec *Secrets) {
				in.Status.Sandbox = &SandboxStatus{Placement: placement, Count: 1}
				if placement == SandboxSeparate {
					sec.Sandbox = &TokenCredential{TokenID: "capmox@pve!pc-sandbox", Secret: "minted-0123456789"}
				}
			})
			p.pve.pools = []string{pve.SandboxPool}
			if placement == SandboxSeparate {
				p.pve.tokens = []string{"capmox@pve!pc-sandbox"}
				app := meta(SandboxClusterName, nil)
				app["metadata"].(map[string]any)["finalizers"] = []any{resourcesFinalizer}
				p.seed.put(appsPath+SandboxClusterName, app)
				if end := p.once(); end != "defer:waiting_remove_cluster" {
					t.Fatalf("end %s: %+v", end, p.stage(StageRemoveCluster))
				}
				if s := p.stage(StageRemoveCluster); !strings.Contains(s.Message, "The sandbox cluster pc-sandbox is deleted first") || p.seed.obj(appsPath+"pc-platform") == nil ||
					slices.Contains(p.seed.writes, "DELETE "+capiNS+"clusters/pc-platform") || !slices.Contains(p.seed.writes, "DELETE "+appsPath+SandboxClusterName) {
					t.Fatalf("the platform cluster was touched before the sandbox cluster is gone: %+v %v", s, p.seed.writes)
				}
			}
			if end := p.once(); end != "defer:waiting_remove_cluster" {
				t.Fatalf("end %s: %+v", end, p.stage(StageRemoveCluster))
			}
			// Nothing of the sandbox access goes while the platform cluster's machines are left.
			if len(p.pve.pools) != 1 || len(p.pve.acl) != 0 {
				t.Fatalf("pools %v, acl %v", p.pve.pools, p.pve.acl)
			}
			p.seed.mu.Lock()
			for k := range p.seed.objs {
				if strings.HasPrefix(k, capiNS+"machines/") {
					delete(p.seed.objs, k)
				}
			}
			p.seed.mu.Unlock()
			if end := p.until(8); end != "complete" {
				t.Fatalf("end %s: %+v\n%s", end, p.stage(StageRemoveCluster), p.logs)
			}
			_, in, sec := p.state.snapshot()
			if in.Status.Sandbox != nil || sec.Sandbox != nil || len(p.pve.pools) != 0 || len(p.pve.tokens) != 0 {
				t.Fatalf("status %+v, pools %v, tokens %v", in.Status.Sandbox, p.pve.pools, p.pve.tokens)
			}
			// The sandbox provider's identity goes with the machines, or no project attached to it could be deleted.
			if !slices.Equal(p.offs, []string{in.ID}) {
				t.Errorf("the sandbox provider was marked as having no placement for %v", p.offs)
			}
			if row != "" && !slices.Equal(p.pve.acl, []string{row}) {
				t.Errorf("acl %v", p.pve.acl)
			}
			for i, w := range p.pve.writes {
				if (strings.HasPrefix(w, "DELETE /pools") || w == "PUT /access/acl" || strings.Contains(w, "/token/")) && p.pve.writers[i] != "proxcloud@pve!platform" {
					t.Errorf("%s came with %s", w, p.pve.writers[i])
				}
			}
			p.leaks(t, "minted-0123456789")
		})
	}
}

// An upgrade to the first release whose BOM has the sandbox chart, with the settings asking for the shared group in
// the same apply: the added component is let through (class added), and the gate that refuses every new machine
// template on an upgrade lets through the templates of the group no run has built, and only those. Once the group
// stood, a new template of it is a machine replaced, as for every other group.
func TestUpgradeGateLetsTheNewSandboxGroupThrough(t *testing.T) {
	res := func(kind, name string) map[string]any {
		return map[string]any{"kind": kind, "name": name, "status": "OutOfSync", "requiresPruning": false}
	}
	kcp := map[string]any{"kind": "KubeadmControlPlane", "name": "pc-platform-cp", "status": "Synced"}
	group := []any{kcp, res("ProxmoxMachineTemplate", "pc-platform-sandbox-pve1-ffffffff"), res("KubeadmConfigTemplate", "pc-platform-sandbox-pve1-ffffffff")}
	now := time.Now().UTC()
	for name, c := range map[string]struct {
		resources []any
		built     *SandboxStatus
		want      string
	}{
		"the group is new":               {group, nil, ""},
		"recorded and not built yet":     {group, &SandboxStatus{Placement: SandboxShared, Count: 1}, ""},
		"the group stood already":        {group, &SandboxStatus{Placement: SandboxShared, Count: 1, BuiltAt: &now}, "ProxmoxMachineTemplate pc-platform-sandbox-pve1-ffffffff is new or would change"},
		"another group's template too":   {append(slices.Clone(group), res("KubeadmConfigTemplate", "pc-platform-system-pve1-ffffffff")), nil, "KubeadmConfigTemplate pc-platform-system-pve1-ffffffff is new or would change"},
		"a sandbox node not in settings": {append(slices.Clone(group), res("ProxmoxMachineTemplate", "pc-platform-sandbox-pve2-ffffffff")), nil, "pc-platform-sandbox-pve2-ffffffff is new or would change"},
		"the control plane would change": {[]any{map[string]any{"kind": "KubeadmControlPlane", "name": "pc-platform-cp", "status": "OutOfSync"}}, nil, "KubeadmControlPlane pc-platform-cp would change"},
	} {
		t.Run(name, func(t *testing.T) {
			old := nextRelease(t, func(b *BOM) { ownCharts(b); addSandbox(b) })
			cur, _ := Current()
			from, to := refOf(old), refOf(cur)
			p := newPlatform(t, RunApply)
			p.mutate(func(run *Run, in *Installation, _ *Secrets) { run.BOM, in.Status.BOM = from, &from })
			p.upTo(stageSeedPlatform)
			if end := p.until(30); end != "complete" {
				t.Fatalf("the installing run: %s", end)
			}
			p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
				in.Spec.Sandbox, in.Status.Sandbox = sharedSandbox(), c.built
			})
			p.sandboxMachine()
			p.sandboxIdentities(p.wl)
			p.start(t, to.SHA256, "upgrade lab to 0.9.0")
			p.seed.resources[ClusterName] = c.resources
			end := p.until(30)
			_, in, _ := p.state.snapshot()
			if c.want != "" {
				if end != "fail:"+CodeUnexpectedRollout || !strings.Contains(p.stage(stageCluster).Message, c.want) {
					t.Fatalf("end %s: %+v", end, p.stage(stageCluster))
				}
				return
			}
			if end != "complete" || *in.Status.BOM != to || in.Status.Sandbox == nil || in.Status.Sandbox.BuiltAt == nil || p.seed.obj(sandboxApp) == nil {
				t.Fatalf("end %s: %+v\n%+v\nstatus %+v", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform), in.Status.Sandbox)
			}
		})
	}
}
