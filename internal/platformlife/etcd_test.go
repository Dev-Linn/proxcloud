package platformlife

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// oneMember is a platform of release 0.16.1 with one etcd member, on a build of release 0.17.0 whose upgrade has reached
// stage 9.
func oneMember(t *testing.T) (*platform, *etcdWorld) {
	t.Helper()
	kept, ok := Lookup(previousSHA256["0.16.1"])
	if !ok {
		t.Fatal("this build does not embed the 0.16.1 BOM")
	}
	b := withCurrentBOM(t, func(b *BOM) { b.Release = "0.17.0" })
	p := newPlatform(t, RunApply)
	provider := func(b *BOM) { // the restart with the image of b is capmox_test.go's affair
		p.seed.put(capmoxPath, capmoxDeployment(b.Images.CAPMOX))
		p.wl.put(capmoxPath, capmoxDeployment(b.Images.CAPMOX))
	}
	provider(kept.BOM)
	old := refOf(kept)
	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		run.BOM, in.Status.BOM = old, &old
		in.group(groupKamaji).MemoryMiB, in.group(groupKamaji).Cores = 32768, 8
	})
	p.only(stageWorkloadPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("the platform on 0.16.1: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	if _, in, _ := p.state.snapshot(); in.Status.Etcd != nil || len(p.etcd.members) != 1 {
		t.Fatalf("0.16.1 has a record %+v and %d members", in.Status.Etcd, len(p.etcd.members))
	}
	provider(b.BOM)
	p.start(t, refOf(b).SHA256, "upgrade lab to 0.17.0")
	p.upTo(stageWorkloadPlatform)
	p.etcd.parts, p.etcd.asked = nil, nil
	return p, p.etcd
}

// record is the etcd record of the installation.
func (p *platform) record() EtcdStatus {
	_, in, _ := p.state.snapshot()
	if in.Status.Etcd == nil {
		return EtcdStatus{}
	}
	return *in.Status.Etcd
}

// grown fails unless the store has three voting members at the new version, every tenant knows all of them, and no
// client felt it.
func (w *etcdWorld) grown(t *testing.T, end string) {
	t.Helper()
	p := w.p
	if end != "complete" {
		t.Fatalf("end %s: %+v\n%v\npartitions %v", end, p.stage(stageWorkloadPlatform), w.asked, w.parts)
	}
	e := p.record()
	if all, up := w.voters(); all != 3 || up != 3 || e.Members != 3 || !e.Existing || e.Critical || len(e.MemberIDs) != 3 || e.ClusterID != hexID(w.cluster) || len(e.Paused) != 0 || e.CertsEnd == nil ||
		e.Machines == 0 {
		t.Errorf("%d voters, %d run, record %+v", all, up, e)
	}
	if len(w.broken) != 0 {
		t.Errorf("a client felt: %v", w.broken)
	}
	want := str(p.wl.obj(etcdSts), "status", "updateRevision")
	for i := range 3 {
		pod := p.wl.obj(etcdPods + etcdPod(i))
		if str(pod, "metadata", "labels", "controller-revision-hash") != want || !strings.Contains(jsonOf(pod["spec"]), "v3.6.18") || !strings.Contains(jsonOf(pod["spec"]), etcdStateFlag) {
			t.Errorf("%s runs %v", etcdPod(i), pod)
		}
	}
	if n := number(dig(p.wl.obj(etcdSts), "spec", "updateStrategy", "rollingUpdate", "partition")); n != 3 {
		t.Errorf("at rest the partition is %v", n)
	}
	p.wl.mu.Lock()
	defer p.wl.mu.Unlock()
	if w.get(etcdPods+etcdToolPod) != nil {
		t.Error("the tool pod is left")
	}
	for path, o := range w.p.wl.objs {
		if strings.Contains(path, "/tenantcontrolplanes/") && (annotated(o, kamajiPaused) || annotated(o, etcdPausedMark)) {
			t.Errorf("%s stays paused", path)
		}
		if strings.Contains(path, "/pods/") && str(o, "metadata", "labels", kamajiPods) != "" && len(etcdServers(o["spec"])) != 3 {
			t.Errorf("%s runs with %v", path, etcdServers(o["spec"]))
		}
		if strings.Contains(path, "/deployments/") && (dig(o, "spec", "paused") != nil || minReady(o) != 0 || dig(o, "spec", "progressDeadlineSeconds") != nil) {
			t.Errorf("%s stays held: %v", path, o["spec"])
		}
		if strings.Contains(path, "/services/") && dig(o, "spec", "selector", podHash) != nil {
			t.Errorf("%s names one set of pods", path)
		}
	}
}

// The upgrade of 0.16.1 takes the one etcd to three members and replaces every one, and no tenant feels it: neither one
// with three API servers nor one with a single one. The snapshot comes first, the third member's pod is there before the second
// votes, and the first member goes last.
func TestUpgradeGrowsEtcd(t *testing.T) {
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 3, 3)
	w.tenant("pc-b", "b-kamaji-cp", 1, 1, "--oidc-issuer-url=https://id.example")
	w.grown(t, p.until(40))
	var changes []string
	for _, a := range w.asked {
		if f := strings.Fields(a); f[1] == "snapshot" || f[2] == "add" || f[2] == "promote" {
			changes = append(changes, strings.Join(f[1:min(len(f), 4)], " "))
		}
	}
	id := func(i uint64) string { return hexID(1<<60 + i) }
	if want := []string{"snapshot save /snapshot/etcd.db", "snapshot status /snapshot/etcd.db", "member add kamaji-etcd-1", "member promote " + id(1), "member add kamaji-etcd-2", "member promote " + id(2)}; !slices.Equal(changes, want) {
		t.Errorf("the order: %v, want %v", changes, want)
	}
	if want := []int{0, 1, 2, 3, 1, 0, 3}; !slices.Equal(w.parts, want) {
		t.Errorf("partitions %v, want %v", w.parts, want)
	}
	if s := p.record().Snapshot; s == nil || s.Revision != 4711 || s.Hash != "c2529a6c" {
		t.Errorf("the snapshot's record: %+v", s)
	}
	for cluster, want := range map[string]string{"pc-a/kamajicontrolplanes/a-kamaji-cp": shutdownFlag, "pc-b/kamajicontrolplanes/b-kamaji-cp": "--oidc-issuer-url=https://id.example"} {
		if got := jsonOf(dig(p.wl.obj("/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/"+cluster), "spec", "apiServer", "extraArgs")); got != `["`+want+`"]` {
			t.Errorf("%s has the arguments %s", cluster, got)
		}
	}
	policy := p.wl.obj("/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies/" + etcdPolicy)
	if binding := p.wl.obj("/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings/" + etcdPolicy); policy == nil || str(binding, "spec", "policyName") != etcdPolicy {
		t.Error("nothing keeps an older portal from taking members away")
	}
}

// lease gives the run a new lease, as after a process that died.
func (p *platform) lease() *fakeJobs {
	p.jobs = &fakeJobs{}
	p.r.Jobs = p.jobs
	return p.jobs
}

// The process dies at every write of the record, so once right after each effect and once right before it. Whatever it
// left, the next look goes on, and no tenant feels it.
func TestEtcdGrowthSurvivesACrashAnywhere(t *testing.T) {
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 3, 3)
	w.grown(t, p.until(40))
	all := p.jobs.checkpoints
	first := 0
	for n := 1; n <= all; n++ {
		p, w := oneMember(t)
		w.tenant("pc-a", "a-kamaji-cp", 3, 3)
		p.jobs.loseAt = n
		p.until(3)
		if len(w.asked) == 0 { // before etcd's turn, or at its very start
			first = n
			continue
		}
		p.lease()
		w.grown(t, p.until(40))
		if t.Failed() {
			t.Fatalf("stopped at write %d of %d, after %v", n, all, w.asked)
		}
	}
	t.Logf("%d places to stop", all-first)
}

// An add or a promotion whose answer is lost has happened: the run finds it in the next list and does not repeat it.
func TestEtcdAdoptsWhatItsAnswerDidNotReport(t *testing.T) {
	for _, lost := range []string{"add kamaji-etcd-1", "promote " + hexID(1<<60+1), "add kamaji-etcd-2", "promote " + hexID(1<<60+2)} {
		p, w := oneMember(t)
		w.lose[lost] = true
		w.grown(t, p.until(40))
		if n := len(slices.DeleteFunc(slices.Clone(w.asked), func(a string) bool { return !strings.Contains(a, " member "+lost) })); n != 1 || len(w.lose) != 0 {
			t.Errorf("%s was sent %d times", lost, n)
		}
	}
}

func (p *platform) cancel() {
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.CancelRequested = true })
}

// A Cancel between two voting members and three waits until there are three; then the run ends, and nothing is paused. A lease
// that is lost there resumes in the vote, whatever an earlier wave says meanwhile.
func TestEtcdVoteIsNotLeftHalfWay(t *testing.T) {
	first := "etcdctl member promote " + hexID(1<<60+1)
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 3, 3)
	w.cut = func(what string) {
		if what == first {
			w.cut = nil
			p.cancel()
		}
	}
	end := p.until(40)
	run, in, _ := p.state.snapshot()
	if all, _ := w.voters(); end != "complete" || run.State != RunCancelled || all != 3 || in.Status.Etcd.Critical || len(in.Status.Etcd.Paused) != 0 || len(w.broken) != 0 {
		t.Fatalf("cancelled in the vote: %s, run %s, %d voters, record %+v, felt %v", end, run.State, all, in.Status.Etcd, w.broken)
	}
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
	w.grown(t, p.until(40))

	p, w = oneMember(t)
	w.cut = func(what string) {
		if what == first {
			w.cut, p.jobs.loseAt = nil, 1
		}
	}
	p.until(3)
	if all, _ := w.voters(); all != 2 || !p.record().Critical {
		t.Fatalf("the lease was not lost in the vote: %d voters, %+v", all, p.record())
	}
	p.lease()
	p.seed.unsynced["pc-platform-cilium"] = true
	p.seed.objs[appsPath+"pc-platform-cilium"]["status"] = map[string]any{"health": map[string]any{"status": "Degraded"}}
	if end := p.until(3); end != "defer:waiting_workload_platform" || p.record().Critical {
		t.Fatalf("an earlier wave holds the vote back: %s, %+v", end, p.record())
	}
	if all, _ := w.voters(); all != 3 {
		t.Fatalf("%d voters", all)
	}
}

// overdue lets the stage's time run out.
func (p *platform) overdue(id string) string {
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
		past := time.Now().Add(-time.Second)
		run.Stages[slices.IndexFunc(run.Stages, func(s Stage) bool { return s.ID == id })].Deadline = &past
	})
	return p.once()
}

// A third member whose pod never starts holds the second one back: it stays a learner, and the store has the one voter it had.
func TestEtcdWaitsForTheThirdPodBeforeTheSecondVotes(t *testing.T) {
	p, w := oneMember(t)
	w.starts[2] = false
	p.until(5)
	if s := p.stage(stageWorkloadPlatform); s.Code != CodeEtcdStopped || !strings.Contains(s.Message, "Waiting for the volume and the image of kamaji-etcd-2 before kamaji-etcd-1 votes") ||
		item(s, etcdItem) == nil || item(s, etcdItem).State != "running" || !strings.HasPrefix(item(s, etcdItem).Message, "kamaji-etcd-1 has joined") {
		t.Fatalf("%+v", s)
	}
	end := p.overdue(stageWorkloadPlatform)
	if all, _ := w.voters(); end != "fail:"+CodeEtcdStopped || all != 1 || !w.member(1).IsLearner || p.record().Critical {
		t.Fatalf("%s: %d voters, %+v", end, all, p.record())
	}
	if e := p.record(); e.Members != 3 || e.Machines != 0 || e.Nodes != 0 {
		t.Errorf("three members are asked for and one votes, which the portal must not take for three: %+v", e)
	}
	w.starts[2] = true
	delete(p.wl.objs, etcdPods+etcdPod(2))
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
	w.grown(t, p.until(40))
}

// three is a platform whose store has grown, with the next apply about to start stage 9.
func three(t *testing.T) (*platform, *etcdWorld) {
	t.Helper()
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 3, 3)
	w.grown(t, p.until(40))
	p.only(stageRegister)
	p.until(5)
	return p, w
}

// apply starts an ordinary apply at stage 9.
func (p *platform) apply(t *testing.T) {
	t.Helper()
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		cur, _ := Current()
		ref := refOf(cur)
		in.Status.BOM, in.Status.TargetBOM = &ref, nil
	})
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
	p.etcd.parts, p.etcd.asked = nil, nil
}

// nextEtcd gives the BOM of this build another etcd image, as a later release does: every member has to be replaced.
func nextEtcd(t *testing.T) {
	t.Helper()
	withCurrentBOM(t, func(b *BOM) {
		image := etcdComponent(b).Values["image"].(map[string]any)
		image["tag"] = strings.Replace(image["tag"].(string), "@", "-next@", 1)
	})
}

// A store of three is never made smaller by a record that is missing, or behind. An apply with nothing to do asks etcd
// nothing.
func TestEtcdKeepsThreeWithoutItsRecord(t *testing.T) {
	p, w := three(t)
	full := p.record()
	for name, e := range map[string]*EtcdStatus{"missing": nil, "behind": {Members: 1}, "between": {Members: 2, Existing: true, ClusterID: full.ClusterID, MemberIDs: full.MemberIDs[:2]}} {
		p.apply(t)
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.Etcd = e })
		w.grown(t, p.until(40))
		if !slices.Equal(w.parts, []int{3}) {
			t.Errorf("%s: partitions %v", name, w.parts)
		}
	}
	p.apply(t)
	w.dead[1] = true
	if end := p.until(40); end != "complete" || len(w.asked) != 0 {
		t.Errorf("an apply with nothing to do, one member away: %s, asked %v", end, w.asked)
	}
}

// A later change of etcd's pods, such as a new image: the partition holds all three, then lets one go at a
// time, from the last to the first, and none while another is away.
func TestEtcdMembersAreReplacedOneByOne(t *testing.T) {
	p, w := three(t)
	p.apply(t)
	nextEtcd(t)
	was := map[int]string{}
	for i := range 3 {
		was[i] = str(p.wl.obj(etcdPods+etcdPod(i)), "metadata", "uid")
	}
	w.dead[1] = true
	if p.until(3); !slices.Equal(w.parts, []int{3}) || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "kamaji-etcd-2 is replaced when every member is healthy: kamaji-etcd-1 does not answer") {
		t.Fatalf("with a member away: partitions %v, %+v", w.parts, p.stage(stageWorkloadPlatform))
	}
	w.dead[1] = false
	w.grown(t, p.until(40))
	if want := []int{3, 2, 1, 0, 3}; !slices.Equal(w.parts, want) {
		t.Errorf("partitions %v, want %v", w.parts, want)
	}
	for i := range 3 {
		pod := p.wl.obj(etcdPods + etcdPod(i))
		if str(pod, "metadata", "uid") == was[i] {
			t.Errorf("%s was not replaced", etcdPod(i))
		}
	}
	// A run that was cut off after the second member goes on with the first, and touches no other.
	p.apply(t)
	nextEtcd(t)
	w.cut = func(string) {
		if len(w.parts) > 0 && w.parts[len(w.parts)-1] == 1 {
			w.cut, p.jobs.loseAt = nil, 1
		}
	}
	p.until(3)
	p.lease()
	w.grown(t, p.until(40))
	if want := []int{3, 2, 1, 0, 3}; !slices.Equal(w.parts, want) {
		t.Errorf("cut off in between: partitions %v, want %v", w.parts, want)
	}
}

// A member that is on its way out still answers for a moment, and the chart has no readiness probe. The controller asks nobody:
// no other member is let go beside it, whether it was deleted before the health was asked or right after.
func TestEtcdNoMemberGoesBesideAnother(t *testing.T) {
	for name, when := range map[string]string{"before": "etcdctl member list", "after the health": "etcdctl endpoint health"} {
		t.Run(name, func(t *testing.T) {
			p, w := three(t)
			p.apply(t)
			nextEtcd(t)
			w.cut = func(what string) {
				if what == when {
					w.cut = nil
					w.get(etcdPods + etcdPod(1))["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-23T10:00:00Z"
				}
			}
			if p.until(3); !slices.Equal(w.parts, []int{3}) || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "kamaji-etcd-2 is replaced when every member stays: kamaji-etcd-1") {
				t.Fatalf("partitions %v, %+v", w.parts, p.stage(stageWorkloadPlatform))
			}
			p.wl.drop(etcdPods + etcdPod(1))
			if w.grown(t, p.until(40)); !slices.Equal(w.parts, []int{3, 2, 1, 0, 3}) {
				t.Errorf("partitions %v", w.parts)
			}
		})
	}
}

// The addresses the tenant API servers were given say how many members the store had, also when the record was restored from
// before the growth. What contradicts them ends the run before it writes to the store.
func TestEtcdBelievesThePublishedAddresses(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*platform, *etcdWorld)
		want string
	}{
		"a member that etcd does not list": {func(_ *platform, w *etcdWorld) { w.members = w.members[:2] }, "etcd does not list kamaji-etcd-2 any more"},
		"scaled down": {func(p *platform, _ *etcdWorld) {
			p.wl.obj(etcdSts)["spec"].(map[string]any)["replicas"] = 2
		}, "has 2 replicas, and Kamaji's DataStore or its Application names 3 members"},
		"a volume": {func(p *platform, _ *etcdWorld) { p.wl.drop(etcdClaims + etcdPod(2)) }, "The volume claim kamaji-system/data-kamaji-etcd-2 of an etcd member is gone"},
		"a volume in deletion": {func(p *platform, _ *etcdWorld) {
			p.wl.obj(etcdClaims + etcdPod(2))["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-23T10:00:00Z"
		}, "The volume claim kamaji-system/data-kamaji-etcd-2 of an etcd member is being deleted"},
		"the StatefulSet and a volume, before the addresses were published": {func(p *platform, _ *etcdWorld) {
			dig(p.seed.obj(etcdApp), "spec", "source", "helm", "valuesObject", "datastore").(map[string]any)["enabled"] = false
			p.wl.obj(dataStore)["spec"] = map[string]any{"endpoints": []any{etcdClient(etcdNS, 0)}}
			p.wl.drop(etcdSts)
			p.wl.drop(etcdPods + etcdPod(2))
			p.wl.drop(etcdClaims + etcdPod(2))
		}, "so is the volume claim data-kamaji-etcd-2: that member would start empty"},
		"the StatefulSet and a volume": {func(p *platform, _ *etcdWorld) {
			p.wl.drop(etcdSts)
			p.wl.drop(etcdPods + etcdPod(2))
			p.wl.drop(etcdClaims + etcdPod(2))
		}, "so is the volume claim data-kamaji-etcd-2: that member would start empty"},
		"the StatefulSet and a volume, with the DataStore alone to say so": {func(p *platform, _ *etcdWorld) {
			p.seed.obj(etcdApp)["spec"].(map[string]any)["source"].(map[string]any)["helm"] = map[string]any{"valuesObject": map[string]any{"replicas": 1.0}}
			p.wl.drop(etcdSts)
			p.wl.drop(etcdPods + etcdPod(2))
			p.wl.drop(etcdClaims + etcdPod(2))
		}, "so is the volume claim data-kamaji-etcd-2: that member would start empty"},
	} {
		t.Run(name, func(t *testing.T) {
			p, w := three(t)
			p.apply(t)
			p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
				in.Status.Etcd = nil
				in.Status.Components = []ComponentStatus{{Cluster: ClusterWorkload, Name: kamajiEtcd, Version: "0.18.1"}}
			})
			nextEtcd(t)
			c.edit(p, w)
			had := jsonOf(p.seed.obj(etcdApp)["spec"])
			end := p.until(5)
			if s := p.stage(stageWorkloadPlatform); end != "fail:"+CodeEtcdStopped || !strings.Contains(s.Message, c.want) || jsonOf(p.seed.obj(etcdApp)["spec"]) != had ||
				slices.ContainsFunc(w.asked, func(a string) bool { return strings.Contains(a, " add ") }) {
				t.Errorf("%s, asked %v: %+v", end, w.asked, s)
			}
		})
	}
}

// A volume claim that somebody deletes after the run has asked etcd, right before it lets the member's pod go: the pod stays,
// because the next one would get a new volume.
func TestEtcdNoMemberGoesWithoutItsVolume(t *testing.T) {
	p, w := three(t)
	p.apply(t)
	nextEtcd(t)
	w.cut = func(what string) {
		if what == "etcdctl endpoint health" {
			w.cut = nil
			w.get(etcdClaims + etcdPod(2))["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-23T10:00:00Z"
		}
	}
	if end := p.until(5); end != "fail:"+CodeEtcdStopped || !slices.Equal(w.parts, []int{3}) || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "is being deleted") {
		t.Fatalf("%s, partitions %v, %+v", end, w.parts, p.stage(stageWorkloadPlatform))
	}
}

// A new platform whose ArgoCD takes a moment: the run looks several times before there is a StatefulSet, and never takes the
// store for one that was lost, which would leave the DataStore out of the render for a while.
func TestEtcdOfANewPlatformIsRenderedOnce(t *testing.T) {
	for _, members := range []int{3, 1} {
		p := newPlatform(t, RunApply)
		p.only(stageWorkloadPlatform)
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Clusters[0].EtcdMembers = members })
		w := p.etcd
		var first map[string]any
		renders := 0
		p.seed.onApply = func(app map[string]any) {
			if str(app, "metadata", "name") == "pc-platform-kamaji-etcd" {
				renders++
				if first == nil {
					first = app
				}
				if dig(app, "spec", "source", "helm", "valuesObject", "datastore", "enabled") == false {
					t.Errorf("%d members: a render without the DataStore", members)
				}
			}
		}
		waited, tick := 0, p.wl.tick
		p.wl.tick = func() {
			if tick(); first != nil {
				waited++
			}
		}
		p.until(1)
		if waited < 10 || p.wl.obj(etcdSts) != nil {
			t.Fatalf("the run did not wait for ArgoCD: %d requests", waited)
		}
		w.applied(p.seed.obj(etcdApp))
		if end := p.until(10); end != "complete" || renders == 0 || len(w.broken) != 0 {
			t.Errorf("%d members: %s, felt %v: %+v", members, end, w.broken, p.stage(stageWorkloadPlatform))
		}
	}
}

// Without a majority the run changes no membership and says whose machine has to come back.
func TestEtcdWithoutAMajorityIsLeftAlone(t *testing.T) {
	p, w := three(t)
	p.apply(t)
	nextEtcd(t)
	w.dead[1], w.dead[2] = true, true
	end := p.until(3)
	if s := p.stage(stageWorkloadPlatform); end != "defer:waiting_workload_platform" || !strings.Contains(s.Message, "Bring back the machine and the volume of kamaji-etcd-1 and kamaji-etcd-2; no member is added") {
		t.Fatalf("%s: %+v", end, s)
	}
	for _, a := range w.asked {
		if strings.Contains(a, " add ") || strings.Contains(a, " promote ") {
			t.Errorf("asked for %s", a)
		}
	}
	if len(w.parts) > 1 {
		t.Errorf("partitions %v", w.parts)
	}
}

// What etcd or its volumes say, and the record does not: the run ends, and nothing is changed.
func TestEtcdStopsAtAConflict(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*platform, *etcdWorld)
		want string
	}{
		"a member nobody knows": {func(_ *platform, w *etcdWorld) {
			w.members = append(w.members, etcdMember{ID: 7, Name: "other", PeerURLs: []string{"https://192.0.2.9:2380"}})
		}, "etcd lists a member this platform does not know: other, https://192.0.2.9:2380"},
		"a volume of an earlier growth": {func(p *platform, _ *etcdWorld) { p.wl.put(etcdClaims+etcdPod(2), meta("data-kamaji-etcd-2", nil)) }, "The volume claim kamaji-system/data-kamaji-etcd-2 exists"},
		"scaled by hand": {func(p *platform, w *etcdWorld) {
			p.wl.obj(etcdSts)["spec"].(map[string]any)["replicas"] = 3
			w.starts[1], w.starts[2] = false, false
		}, "The StatefulSet of etcd has 3 replicas and etcd lists one member"},
		"one Secret gone": {func(p *platform, _ *etcdWorld) { p.wl.drop(etcdSecret + etcdRootSecret) }, "The Secret kamaji-system/kamaji-etcd-root-client-certs of etcd's certificates is missing"},
		"a client certificate of another CA": {func(p *platform, w *etcdWorld) {
			w.secrets(map[string]map[string][]byte{etcdRootSecret: issueEtcdCerts(1, nil)[etcdRootSecret]})
		}, "tls.crt in kamaji-etcd-root-client-certs is not signed by the CA in kamaji-etcd-certs"},
	} {
		p, w := oneMember(t)
		c.edit(p, w)
		end := p.until(5)
		s := p.stage(stageWorkloadPlatform)
		if end != "fail:"+CodeEtcdStopped || !strings.Contains(s.Message, c.want) || str(p.seed.obj(etcdApp), "spec", "source", "targetRevision") != "0.18.1" {
			t.Errorf("%s: %s: %+v", name, end, s)
		}
		if slices.ContainsFunc(w.asked, func(a string) bool { return strings.Contains(a, " add ") }) {
			t.Errorf("%s: a member was added", name)
		}
	}
}

// The certificates of the chart's Job end after a year and name one member. The run issues them again from the same CA,
// to its end, with everything else they said, in each Secret by itself: also after a stop between the two.
func TestEtcdCertificates(t *testing.T) {
	read := func(p *platform, secret, key string) *x509.Certificate {
		raw, _ := base64.StdEncoding.DecodeString(str(p.wl.obj(etcdSecret+secret), "data", key))
		b, _ := pem.Decode(raw)
		return must(x509.ParseCertificate(b.Bytes))
	}
	check := func(p *platform, old map[string]*x509.Certificate) {
		t.Helper()
		ca := read(p, etcdCertsSecret, "ca.crt")
		for key, was := range old {
			secret := etcdCertsSecret
			if key == "tls.crt" {
				secret = etcdRootSecret
			}
			now := read(p, secret, key)
			if now.CheckSignatureFrom(ca) != nil || !now.NotAfter.Equal(ca.NotAfter) || now.Subject.String() != was.Subject.String() || !reflect.DeepEqual(now.ExtKeyUsage, was.ExtKeyUsage) ||
				now.KeyUsage != was.KeyUsage || !reflect.DeepEqual(now.PublicKey, was.PublicKey) || len(now.IPAddresses) != len(was.IPAddresses) {
				t.Errorf("%s: %v until %v, was %v until %v", key, now.Subject, now.NotAfter, was.Subject, was.NotAfter)
			}
			for _, n := range was.DNSNames {
				if !slices.Contains(now.DNSNames, n) {
					t.Errorf("%s lost the name %s", key, n)
				}
			}
			if key == "tls.crt" {
				if len(now.DNSNames) != 0 { // etcd compares a client's names with where it comes from
					t.Errorf("the client certificate has names: %v", now.DNSNames)
				}
				continue
			}
			for i := range 3 {
				for _, host := range []string{etcdPod(i) + ".kamaji-etcd.kamaji-system.svc.cluster.local", etcdNew(etcdNS, i)} {
					if err := now.VerifyHostname(host); err != nil {
						t.Errorf("%s: %v", key, err)
					}
				}
			}
		}
	}
	all := func(p *platform) map[string]*x509.Certificate {
		return map[string]*x509.Certificate{"server.pem": read(p, etcdCertsSecret, "server.pem"), "peer.pem": read(p, etcdCertsSecret, "peer.pem"), "tls.crt": read(p, etcdRootSecret, "tls.crt")}
	}
	p, w := oneMember(t)
	old := all(p)
	key := str(p.wl.obj(etcdSecret+etcdCertsSecret), "data", "server-key.pem")
	// Stopped between the two writes: the second Secret cannot be written.
	refused := etcdSecret + etcdRootSecret
	p.wl.refuse = map[string]denial{"PATCH " + refused: {500, "away"}}
	p.until(1)
	if a, b := read(p, etcdCertsSecret, "server.pem"), read(p, etcdRootSecret, "tls.crt"); a.Equal(old["server.pem"]) || !b.Equal(old["tls.crt"]) || p.record().CertsEnd != nil {
		t.Fatalf("not stopped between the two: %v, %v", a.NotAfter, b.NotAfter)
	}
	first := read(p, etcdCertsSecret, "server.pem")
	p.wl.refuse = nil
	w.grown(t, p.until(40))
	check(p, old)
	if !read(p, etcdCertsSecret, "server.pem").Equal(first) || str(p.wl.obj(etcdSecret+etcdCertsSecret), "data", "server-key.pem") != key {
		t.Error("the Secret that was done is written again, or its key is another one")
	}

	// A new platform: three members from the start, no snapshot, and the certificates of the Job are replaced all the same.
	p = newPlatform(t, RunApply)
	p.only(stageWorkloadPlatform)
	end := p.until(10)
	if e := p.record(); end != "complete" || e.Members != 3 || e.Existing || e.CertsEnd == nil || e.Snapshot != nil || len(p.etcd.members) != 3 || len(p.etcd.broken) != 0 || p.wl.obj(seedNS+"kamaji-system/persistentvolumeclaims/"+etcdSnapshotPVC) != nil {
		t.Fatalf("a new platform: %s, %+v, felt %v: %+v", end, e, p.etcd.broken, p.stage(stageWorkloadPlatform))
	}
	if ca := read(p, etcdCertsSecret, "ca.crt"); !read(p, etcdCertsSecret, "peer.pem").NotAfter.Equal(ca.NotAfter) {
		t.Error("a new platform keeps certificates for a year")
	}
}

// A site that keeps one member gets the image and the certificates and nothing else; one that asks for three later grows.
// The record says one, also on a new platform: the portal offers no cluster with several control planes for it.
func TestEtcdOneMemberSite(t *testing.T) {
	made := newPlatform(t, RunApply)
	made.only(stageWorkloadPlatform)
	made.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Clusters[0].EtcdMembers = 1 })
	if end := made.until(10); end != "complete" || made.record().Members != 1 {
		t.Fatalf("a new platform with one member: %s, %+v", end, made.record())
	}
	p, w := oneMember(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Clusters[0].EtcdMembers = 1 })
	const rule = "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings/" + planesPolicy
	ruled, moved := false, false
	p.seed.onApply = func(app map[string]any) {
		if str(app, "metadata", "name") == "pc-platform-kamaji-etcd" && !moved {
			ruled, moved = p.wl.obj(rule) != nil, true
		}
		w.applied(app)
	}
	end := p.until(10)
	if e := p.record(); end != "complete" || e.Members != 1 || e.Existing || e.CertsEnd == nil || e.Snapshot != nil || len(w.members) != 1 || !w.running(0) || !strings.Contains(jsonOf(p.wl.obj(etcdPods + etcdPod(0))["spec"]), "v3.6.18") {
		t.Fatalf("%s: %+v, %+v", end, e, p.stage(stageWorkloadPlatform))
	}
	w.broken = nil // the one member was away, as the plan said
	// The rule against clusters with several control planes was there before the run looked for them for the last time, and
	// before the restart; it stays until the store has three members.
	at := slices.IndexFunc(p.wl.calls, func(c string) bool { return strings.HasPrefix(c, "PATCH "+rule) })
	if !ruled || !slices.ContainsFunc(p.wl.calls[max(at, 0):], func(c string) bool {
		return strings.HasPrefix(c, "GET /apis/kamaji.clastix.io/v1alpha1/tenantcontrolplanes ")
	}) {
		t.Errorf("there when etcd's Application moved: %v; made at call %d", ruled, at)
	}
	p.apply(t)
	if p.wl.obj(rule) == nil {
		t.Error("the rule does not stay")
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Clusters[0].EtcdMembers = 3 })
	tick, early := p.wl.tick, false
	p.wl.tick = func() {
		early = early || (w.get(rule) != nil && p.record().Machines != 0)
		tick()
	}
	w.grown(t, p.until(40))
	if early {
		t.Error("the record offers several control planes while the rule against them stands")
	}
	if p.wl.obj(rule) != nil || p.wl.obj("/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies/"+planesPolicy) != nil {
		t.Error("with three members the rule stays")
	}
	// And back: refused by the save, by stage 1 and by the step.
	_, in, _ := p.state.snapshot()
	next := *in
	next.Spec.Clusters = slices.Clone(in.Spec.Clusters)
	next.Spec.Clusters[0].EtcdMembers = 1
	if got := FixedChanges(in, &next); !slices.Equal(got, []string{"spec.clusters[0].etcdMembers"}) {
		t.Errorf("a save of one member: %v", got)
	}
	p.apply(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Clusters[0].EtcdMembers = 1 })
	if end := p.until(3); end != "fail:"+CodeEtcdStopped || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "The settings ask for one etcd member and the store has 3") {
		t.Errorf("%s: %+v", end, p.stage(stageWorkloadPlatform))
	}
}

// What stage 1 and the plan refuse before anything moves, with the same words: a site without the disk or the memory for two
// more members, one member with a tenant cluster of several control planes, a volume of an earlier growth, certificates that
// do not belong together. A slow disk is a warning.
func TestEtcdChecksComeFirst(t *testing.T) {
	const slow = `etcd_disk_wal_fsync_duration_seconds_bucket{le="0.008"} 90` + "\n" + `etcd_disk_wal_fsync_duration_seconds_bucket{le="0.016"} 98` + "\n" +
		`etcd_disk_wal_fsync_duration_seconds_bucket{le="0.032"} 100` + "\n" + `etcd_disk_wal_fsync_duration_seconds_bucket{le="+Inf"} 100` + "\n"
	one := func(p *platform) {
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Clusters[0].EtcdMembers = 1 })
	}
	for name, c := range map[string]struct {
		edit func(*platform, *etcdWorld)
		want string // "" = the run may start
		warn string
	}{
		"room":      {func(*platform, *etcdWorld) {}, "", "The group kamaji has 1 of the three machines that three members need to survive the loss of one."},
		"slow disk": {func(_ *platform, w *etcdWorld) { w.wal = slow }, "", "one write in a hundred takes 24 ms or more to sync, and etcd wants under 10 ms"},
		"no disk": {func(p *platform, _ *etcdWorld) { p.pve.avail = 20 << 30 },
			"Store local-lvm on node pve2 has 20 GiB free, and two more members of etcd and a snapshot of it need 32 GiB: make room for 12 GiB. Or keep one member (etcdMembers: 1)", ""},
		"no disk, and a cluster that needs it": {func(p *platform, w *etcdWorld) { p.pve.avail = 0; w.tenant("pc-a", "a-kamaji-cp", 3, 3) },
			"make room for 32 GiB. 1 tenant clusters have several control planes, so etcdMembers cannot stay at 1.", ""},
		"no memory": {func(p *platform, w *etcdWorld) {
			p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(groupKamaji).MemoryMiB = 4096 })
			w.tenant("pc-a", "a-kamaji-cp", 3, 3)
		}, "Three members of etcd do not fit the group kamaji: 6 control planes and 3 etcd members need 5 GiB and the group holds 3.1 GiB. Add machines to the group. Larger machines also help, but an apply replaces the ones that run, and while the only one is replaced every tenant API server is away, for minutes. 1 tenant clusters have several control planes", ""},
		// Stage 7 of the upgrade brings the machines that the settings add (TestUpgradeWaitsForAddedMachines).
		"more machines, saved and not applied": {func(p *platform, w *etcdWorld) {
			p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
				in.group(groupKamaji).MemoryMiB, in.group(groupKamaji).Count = 4096, 2
			})
			w.tenant("pc-a", "a-kamaji-cp", 3, 3)
		}, "", "The group kamaji has 2 of the three machines"},
		"one member, and nothing against it": {func(p *platform, w *etcdWorld) { one(p); w.tenant("pc-a", "a-kamaji-cp", 1, 1); p.pve.avail = 0 }, "", ""},
		"one member, and a cluster of three": {func(p *platform, w *etcdWorld) { one(p); w.tenant("pc-a", "a-kamaji-cp", 3, 3) },
			"etcdMembers is 1, and 1 tenant clusters have several control planes, which a restart of the one etcd member stops all together: pc-a/a-kamaji-cp. Set etcdMembers to 3 and make room for 32 GiB", ""},
		"an old volume": {func(p *platform, _ *etcdWorld) { p.wl.put(etcdClaims+etcdPod(1), meta("data-kamaji-etcd-1", nil)) }, "The volume claim kamaji-system/data-kamaji-etcd-1 exists and etcd has one member", ""},
		"one Secret":    {func(p *platform, _ *etcdWorld) { p.wl.drop(etcdSecret + etcdCertsSecret) }, "The Secret kamaji-system/kamaji-etcd-certs of etcd's certificates is missing", ""},
		"no answer":     {func(p *platform, _ *etcdWorld) { p.wl.sa = "another" }, "-", ""},
		"already larger": {func(p *platform, _ *etcdWorld) {
			p.pve.avail = 0
			p.wl.obj(etcdSts)["spec"].(map[string]any)["replicas"] = 3
		}, "", ""},
	} {
		p, w := oneMember(t)
		w.wal = ""
		c.edit(p, w)
		p.only(StageValidate)
		p.mutate(func(run *Run, in *Installation, _ *Secrets) {
			run.Stages[0].State, run.Began, run.FromPhase, in.Status.Phase = StagePending, true, PhaseReady, PhaseApplying
		})
		applied := len(p.seed.applied)
		end := p.once()
		s := p.stage(StageValidate)
		_, in, sec := p.state.snapshot()
		// A refused start leaves no upgrade behind, so an apply on the installed release can add the machines.
		if refused := strings.HasPrefix(end, "fail:"); refused != (in.Status.TargetBOM == nil) || refused && in.Status.Phase != PhaseReady {
			t.Errorf("%s: %s leaves the target %v and phase %s", name, end, in.Status.TargetBOM, in.Status.Phase)
		}
		cur, _ := Current()
		seed, wl := RollClients(t.Context(), in, sec)
		x := &acq{r: p.r, in: in, sec: sec}
		es, _ := p.r.Provider(t.Context(), "")
		x.capi = must(TokenClient(es, sec.CAPI))
		in.Status.TargetBOM = nil
		plan := must(PlanFor(in, ""))
		plan.NeedEtcd(in, func(b *BOM) EtcdRead {
			return ReadEtcd(t.Context(), in, b, RollSite{CAPI: x.capi, Seed: seed, Workload: wl})
		})
		row := slices.IndexFunc(plan.Upgrade.Changes, func(c PlanChange) bool { return c.Name == "etcd.members" })
		if len(p.seed.applied) != applied {
			t.Errorf("%s: something was applied", name)
		}
		if len(plan.Blocking) != 0 || plan.Upgrade.To != refOf(cur) {
			t.Errorf("%s: an apply of 0.16.1 is refused with %q", name, plan.Blocking)
		}
		switch {
		case c.want == "-":
			if end != "defer:retry_validate" || !plan.Upgrade.Allowed || row < 0 || !strings.Contains(plan.Upgrade.Changes[row].Impact, "could not be read") {
				t.Errorf("%s: %s, %+v", name, end, plan.Upgrade.Blocking)
			}
		case c.want == "":
			if end != "complete" || !plan.Upgrade.Allowed || plan.Upgrade.Confirm == "" {
				t.Errorf("%s: %s: %+v, plan %q", name, end, s, plan.Upgrade.Blocking)
			}
			if c.warn != "" && (item(s, etcdItem) == nil || item(s, etcdItem).State != CheckWarn || !strings.Contains(item(s, etcdItem).Message, c.warn) || row < 0 || !strings.Contains(plan.Upgrade.Changes[row].Impact, c.warn)) {
				t.Errorf("%s: %+v", name, s.Items)
			}
		default:
			if end != "fail:"+CodePreflightFailed || !strings.Contains(s.Message, c.want) || plan.Upgrade.Allowed || plan.Upgrade.Confirm != "" || !strings.Contains(strings.Join(plan.Upgrade.Blocking, " "), c.want) {
				t.Errorf("%s: %s: %s\nplan %q", name, end, s.Message, plan.Upgrade.Blocking)
			}
		}
	}
}

// A run that continues an upgrade keeps its target when stage validate refuses it: runs before it changed the platform.
func TestARefusedRetryKeepsTheUpgrade(t *testing.T) {
	p, _ := oneMember(t)
	p.pve.avail = 20 << 30
	p.only(StageValidate)
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
		run.Stages[0].State, run.Began, run.FromPhase = StagePending, false, PhaseFailed
	})
	end := p.once()
	if _, in, _ := p.state.snapshot(); end != "fail:"+CodePreflightFailed || in.Status.TargetBOM == nil || in.Status.Phase != PhaseFailed {
		t.Errorf("%s: target %v, phase %s", end, in.Status.TargetBOM, in.Status.Phase)
	}
}

// A cancel in stage validate, like a refusal there, leaves no upgrade behind.
func TestACancelInValidateForgetsTheUpgrade(t *testing.T) {
	p, _ := oneMember(t)
	p.only(StageValidate)
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
		run.Stages[0].State, run.Began, run.FromPhase, run.CancelRequested = StagePending, true, PhaseReady, true
	})
	end := p.once()
	if run, in, _ := p.state.snapshot(); run.State != RunCancelled || in.Status.TargetBOM != nil || in.Status.Phase != PhaseReady {
		t.Errorf("%s: run %s, target %v, phase %s", end, run.State, in.Status.TargetBOM, in.Status.Phase)
	}
}

// The move that takes the place of an unfinished upgrade meets the same checks of etcd as any other.
func TestEtcdHoldsAReplacementToo(t *testing.T) {
	p, _ := oneMember(t)
	p.pve.avail = 20 << 30
	_, in, sec := p.state.snapshot()
	from, okF := Lookup(previousSHA256["0.16.0"])
	unfinished, okU := Lookup(previousSHA256["0.16.1"])
	if !okF || !okU {
		t.Fatal("this build does not embed 0.16.0 and 0.16.1")
	}
	installed, target := refOf(from), refOf(unfinished)
	in.Status.BOM, in.Status.TargetBOM = &installed, &target
	seed, wl := RollClients(t.Context(), in, sec)
	es, _ := p.r.Provider(t.Context(), "")
	site := RollSite{CAPI: must(TokenClient(es, sec.CAPI)), Seed: seed, Workload: wl}
	plan := must(PlanFor(in, ""))
	if plan.Replacement == nil || !plan.Replacement.Allowed {
		t.Fatalf("no replacement to hold: %+v", plan.Replacement)
	}
	plan.NeedEtcd(in, func(b *BOM) EtcdRead { return ReadEtcd(t.Context(), in, b, site) })
	if u := plan.Replacement; u.Allowed || u.Confirm != "" || !strings.Contains(strings.Join(u.Blocking, " "), "make room for 12 GiB") ||
		!slices.ContainsFunc(u.Changes, func(c PlanChange) bool { return c.Name == "etcd.members" }) {
		t.Errorf("the replacement: allowed %v, %q", u.Allowed, u.Blocking)
	}
	if len(plan.Blocking) != 0 || !plan.Upgrade.Allowed {
		t.Errorf("the unfinished upgrade grows nothing and may go on: %q, %+v", plan.Blocking, plan.Upgrade)
	}
}

// The record says where the members run, as each run finds them: three on one machine are no high availability.
func TestEtcdRecordsWhereItsMembersRun(t *testing.T) {
	p, _ := three(t)
	if e := p.record(); e.Machines != 1 || e.Nodes != 1 {
		t.Errorf("all on one machine: %+v", e)
	}
	for i, name := range []string{"pc-platform-system-pve1", "pc-platform-kamaji-pve2", "pc-platform-dbaas-pve3"} {
		zone := []string{"pve1", "pve2", "pve2"}[i]
		dig(p.wl.obj("/api/v1/nodes/"+name), "metadata", "labels").(map[string]any)["topology.kubernetes.io/zone"] = zone
		p.wl.objs[etcdPods+etcdPod(i)]["spec"].(map[string]any)["nodeName"] = name
	}
	p.apply(t)
	if end := p.until(5); end != "complete" {
		t.Fatalf("%s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	if e := p.record(); e.Machines != 3 || e.Nodes != 2 {
		t.Errorf("three machines on two Proxmox nodes: %+v", e)
	}
}

// The chart with the values of each step of the growth: the last state flag is "existing", the list names the members, the
// DataStore is there with all of them or not at all, and nothing of the store's volume or selector changes.
func TestEtcdChartFollowsTheSteps(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	cur := plain(t)
	c := comp(t, cur, ClusterWorkload, kamajiEtcd)
	chart := pinnedChart(t, c.Chart)
	render := func(e RenderEtcd) map[string]map[string]any {
		in := renderInput()
		in.Etcd = e
		p, err := componentPart(cur, *c, in)
		if err != nil {
			t.Fatal(err)
		}
		values, err := mergeValues(c.Values, p.values)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "values.yaml")
		if err := os.WriteFile(file, yamlDoc(t, values), 0o600); err != nil {
			t.Fatal(err)
		}
		return thirdPartyRender(t, helm, chart, kamajiEtcd, etcdNS, c.Chart.Version, file, cur.Kubernetes.Version, false)
	}
	const set = "apps/v1 StatefulSet kamaji-system/kamaji-etcd"
	var fixed []any
	for _, e := range []RenderEtcd{{1, false, true, false}, {2, true, false, false}, {3, true, false, false}, {3, true, true, false}, {3, false, true, false}} {
		objs := render(e)
		sts := objs[set]
		var ds map[string]any
		for k, o := range objs {
			if strings.Contains(k, " DataStore ") {
				ds = o
			}
		}
		if sts == nil || number(dig(sts, "spec", "replicas")) != float64(e.Members) {
			t.Fatalf("%+v: %v", e, sts)
		}
		if fixed == nil {
			fixed = immutableFields(sts)
		} else if !reflect.DeepEqual(fixed, immutableFields(sts)) {
			t.Errorf("%+v changes what a StatefulSet cannot change", e)
		}
		state, list := "", ""
		containers := dig(sts, "spec", "template", "spec", "containers").([]any)
		for _, a := range dig(containers[0], "command").([]any) {
			if v, ok := strings.CutPrefix(a.(string), "--initial-cluster-state="); ok {
				state = v
			}
			if v, ok := strings.CutPrefix(a.(string), "--initial-cluster="); ok {
				list = v
			}
		}
		var peers, endpoints []string
		for i := range e.Members {
			peers, endpoints = append(peers, etcdPod(i)+"="+etcdPeer(etcdNS, i)), append(endpoints, etcdClient(etcdNS, i))
		}
		if want := map[bool]string{true: "existing", false: "new"}[e.Existing]; state != want || list != strings.Join(peers, ",") {
			t.Errorf("%+v: state %s, list %s", e, state, list)
		}
		if (ds != nil) != e.Endpoints || (ds != nil && jsonOf(dig(ds, "spec", "endpoints")) != jsonOf(endpoints)) {
			t.Errorf("%+v: DataStore %v", e, ds)
		}
		if spread := dig(sts, "spec", "template", "spec", "topologySpreadConstraints"); (spread != nil) != (e.Members > 1) || (dig(containers[0], "resources", "requests", "memory") == "256Mi") != (e.Members > 1) {
			t.Errorf("%+v: spread %v, resources %v", e, spread, dig(containers[0], "resources"))
		}
	}
	if _, err := etcdValues(RenderEtcd{}); err == nil {
		t.Error("a render without a member count passes")
	}
}

// An apply of a release before the growth renders etcd as it always did, whatever the record says.
func TestEtcdOfAnOlderReleaseRendersAsBefore(t *testing.T) {
	for _, release := range []string{"0.16.0", "0.16.1"} {
		b, ok := Lookup(previousSHA256[release])
		if !ok {
			t.Fatalf("this build does not embed %s", release)
		}
		in := renderInput()
		var want string
		for _, e := range []RenderEtcd{{}, {3, true, false, true}, {3, false, true, false}} {
			in.Etcd = e
			apps, err := Applications(b.BOM.For(Spec{}), in)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(apps, func(a map[string]any) bool { return str(a, "metadata", "name") == "pc-platform-kamaji-etcd" })
			got := jsonOf(dig(apps[i], "spec", "source", "helm", "valuesObject"))
			if want == "" {
				want = got
			}
			if got != want || !strings.Contains(got, `"replicas":1`) || strings.Contains(got, "extraArgs") {
				t.Errorf("%s with %+v: %s", release, e, got)
			}
		}
	}
}

// The setting: 1, 3 or nothing, and a save that leaves it out keeps what is stored.
func TestEtcdMembersSetting(t *testing.T) {
	for n, ok := range map[int]bool{0: true, 1: true, 2: false, 3: true, 5: false, -1: false} {
		in := validInstallation(t)
		in.Spec.Clusters[0].EtcdMembers = n
		if err := in.Validate(); (err == nil) != ok || (!ok && !strings.Contains(err.Error(), "spec.clusters[0].etcdMembers")) {
			t.Errorf("%d: %v", n, err)
		}
		if got := in.Spec.etcdMembers(); ok && got != map[int]int{0: 3, 1: 1, 3: 3}[n] {
			t.Errorf("%d means %d", n, got)
		}
	}
	old, next := validInstallation(t).Spec, validInstallation(t).Spec
	old.Clusters[0].EtcdMembers = 1
	if KeepMachines(&old, &next); next.Clusters[0].EtcdMembers != 1 {
		t.Error("a console that does not know the field turns one member into three")
	}
	next.Clusters[0].EtcdMembers = 3
	if KeepMachines(&old, &next); next.Clusters[0].EtcdMembers != 3 {
		t.Error("three that is said is not taken")
	}
}

// The third member's pod was replaced by one that has nowhere to run, after the record said that the vote begins: the
// second member is not promoted on the word of the pod that is gone.
func TestEtcdLooksAtTheThirdPodAgainBeforeTheVote(t *testing.T) {
	p, w := oneMember(t)
	p.jobs.loseWhen = func() bool { return p.record().Critical }
	p.until(5)
	if !p.record().Critical || w.member(1).votes() {
		t.Fatalf("not cut off right before the vote: %+v", p.record())
	}
	w.starts[2] = false
	p.wl.drop(etcdPods + etcdPod(2))
	p.lease()
	p.until(3)
	if all, _ := w.voters(); all != 1 || p.record().Critical || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "before kamaji-etcd-1 votes") {
		t.Fatalf("%d voters, %+v: %+v", all, p.record(), p.stage(stageWorkloadPlatform))
	}
	w.starts[2] = true
	p.wl.drop(etcdPods + etcdPod(2))
	w.grown(t, p.until(40))
}

// Another store than the record's gets no member: neither at a Retry, nor when it is replaced while the snapshot is
// taken, nor at rest. Somebody who did it on purpose accepts exactly the identity the message names.
func TestEtcdAnotherStoreIsNotAdopted(t *testing.T) {
	added := func(w *etcdWorld) bool {
		return slices.ContainsFunc(w.asked, func(a string) bool { return strings.Contains(a, " add ") })
	}
	const want = "etcd is not the store of the record: cluster and members are 7."
	replace := func(w *etcdWorld) { w.cluster = 7 }
	for name, lost := range map[string]bool{"at a Retry": true, "under the run": false} {
		p, w := oneMember(t)
		w.cut = func(what string) {
			if strings.HasPrefix(what, "etcdutl snapshot status") {
				w.cut = nil
				replace(w)
				if lost {
					p.jobs.loseAt = 1
				}
			}
		}
		end := p.until(3)
		if lost {
			p.lease()
			end = p.until(3)
		}
		if s := p.stage(stageWorkloadPlatform); end != "fail:"+CodeEtcdStopped || !strings.Contains(s.Message, want) || added(w) || len(w.members) != 1 {
			t.Fatalf("%s: %s: %+v", name, end, s)
		}
		p.wl.obj(etcdSts)["metadata"].(map[string]any)["annotations"] = map[string]any{etcdAccepted: "7." + hexID(1<<60)}
		p.start(t, "", "")
		p.upTo(stageWorkloadPlatform)
		w.grown(t, p.until(40))
	}

	p, w := three(t)
	replace(w)
	p.apply(t)
	nextEtcd(t)
	if end := p.until(3); end != "fail:"+CodeEtcdStopped || !strings.Contains(p.stage(stageWorkloadPlatform).Message, want) || len(w.parts) > 1 {
		t.Fatalf("at rest: %s, partitions %v: %+v", end, w.parts, p.stage(stageWorkloadPlatform))
	}
}

// A site that keeps one member: a cluster with three control planes that a customer makes after stage 1 stops the run
// before the member restarts. Once nothing restarts it, such a cluster refuses no apply.
func TestEtcdOneMemberIsNotRestartedUnderAnHACluster(t *testing.T) {
	p, w := oneMember(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Clusters[0].EtcdMembers = 1 })
	w.tenant("pc-a", "a-kamaji-cp", 3, 3)
	uid := str(p.wl.obj(etcdPods+etcdPod(0)), "metadata", "uid")
	end := p.until(5)
	if s := p.stage(stageWorkloadPlatform); end != "fail:"+CodeEtcdStopped || !strings.Contains(s.Message, "1 tenant clusters have several control planes") || !strings.Contains(s.Message, "etcd was not restarted") ||
		str(p.wl.obj(etcdPods+etcdPod(0)), "metadata", "uid") != uid || len(w.broken) != 0 {
		t.Fatalf("%s, felt %v: %+v", end, w.broken, s)
	}

	p, w = oneMember(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Clusters[0].EtcdMembers = 1 })
	if end := p.until(10); end != "complete" {
		t.Fatalf("one member: %s", end)
	}
	w.broken = nil
	w.tenant("pc-a", "a-kamaji-cp", 3, 3)
	p.apply(t)
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.Stages[0].State = StagePending })
	if end := p.until(10); end != "complete" || len(w.broken) != 0 || len(w.asked) != 0 {
		t.Fatalf("an apply that changes nothing of etcd: %s, felt %v, asked %v: %+v", end, w.broken, w.asked, p.stage(StageValidate))
	}
	if i := item(p.stage(StageValidate), etcdItem); i == nil || i.State != CheckWarn || !strings.Contains(i.Message, "pc-a/a-kamaji-cp") {
		t.Errorf("it is not said: %+v", p.stage(StageValidate).Items)
	}
}

// The sync that adds the third member's pod ended Failed before it did: the run starts it again, also at a Retry.
func TestEtcdStartsAFailedSyncOfTheThirdPodAgain(t *testing.T) {
	p, w := oneMember(t)
	const app = "pc-platform-kamaji-etcd"
	p.seed.onApply = func(o map[string]any) {
		if number(dig(o, "spec", "source", "helm", "valuesObject", "replicas")) == 3 && str(o, "metadata", "name") == app && w.members != nil && !w.member(1).votes() {
			source := dig(o, "spec", "source")
			o["status"] = map[string]any{"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "OutOfSync", "comparedTo": map[string]any{"source": source}},
				"operationState": map[string]any{"phase": "Failed", "message": "one or more objects failed to apply", "syncResult": map[string]any{"source": source}}}
			return
		}
		w.applied(o)
	}
	onSync := p.seed.onSync
	p.seed.onSync = func(name string) {
		if name != app {
			onSync(name)
			return
		}
		o := p.seed.objs[appsPath+app]
		source := dig(o, "spec", "source")
		o["status"] = map[string]any{"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "Synced", "comparedTo": map[string]any{"source": source}},
			"operationState": map[string]any{"phase": "Succeeded", "syncResult": map[string]any{"source": source}}}
		w.applied(o)
	}
	w.grown(t, p.until(40))
	if !slices.Contains(p.seed.syncs, app) {
		t.Error("no sync was started")
	}
}

// Without its StatefulSet a store that was installed is not taken for a new platform: with a Secret or a volume missing
// nothing is rendered, because the chart's Job would sign another CA and the member would start empty.
func TestEtcdWithoutItsStatefulSetIsNoNewPlatform(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*platform)
		want string // "" = it comes back
	}{
		"whole":      {func(*platform) {}, ""},
		"one Secret": {func(p *platform) { p.wl.drop(etcdSecret + etcdRootSecret) }, "The Secret kamaji-system/kamaji-etcd-root-client-certs of etcd's certificates is missing"},
		"its volume too": {func(p *platform) {
			p.wl.drop(etcdClaims + etcdPod(0))
			p.mutate(func(_ *Run, in *Installation, _ *Secrets) { // as every finished run records it
				in.Status.Components = []ComponentStatus{{Cluster: ClusterWorkload, Name: kamajiEtcd, Version: "0.18.1"}}
			})
		}, "so is the volume claim data-kamaji-etcd-0: that member would start empty"},
	} {
		p, w := oneMember(t)
		p.wl.drop(etcdSts)
		p.wl.drop(etcdPods + etcdPod(0))
		c.edit(p)
		end := p.until(40)
		if c.want == "" {
			w.grown(t, end)
			continue
		}
		if s := p.stage(stageWorkloadPlatform); end != "fail:"+CodeEtcdStopped || !strings.Contains(s.Message, c.want) || str(p.seed.obj(etcdApp), "spec", "source", "targetRevision") != "0.18.1" {
			t.Errorf("%s: %s: %+v", name, end, s)
		}
	}
}

// Kamaji's DataStore is what names the clusters to replace: when it is gone, or names something else, while tenant API
// servers run, no member is changed and none of them is stopped.
func TestEtcdStopsWithoutKnowingTheAddresses(t *testing.T) {
	for name, change := range map[string]func(*platform){
		"gone": func(p *platform) { delete(p.wl.objs, dataStore) },
		"another": func(p *platform) {
			p.wl.objs[dataStore]["spec"] = map[string]any{"endpoints": []any{"etcd.example:2379"}}
		},
	} {
		for when, last := range map[string]string{"at first": "etcdctl member list", "after the votes": "etcdctl member promote " + hexID(1<<60+2)} {
			p, w := oneMember(t)
			w.tenant("pc-a", "a-kamaji-cp", 3, 3)
			mark := p.wl.obj(planePath("pc-a", "a-kamaji-cp"))["metadata"].(map[string]any)
			w.cut = func(what string) {
				if what == last {
					w.cut = nil
					mark["annotations"] = map[string]any{kamajiPaused: "by hand"} // the API servers stay as they are
					change(p)
				}
			}
			end := p.until(10)
			if s := p.stage(stageWorkloadPlatform); end != "fail:"+CodeEtcdStopped || !strings.Contains(s.Message, "Kamaji's DataStore default should name kamaji-etcd-0.") || len(w.broken) != 0 || len(w.apiPods("pc-a", "a-kamaji-cp")) != 3 {
				t.Errorf("%s %s: %s, felt %v: %+v", name, when, end, w.broken, s)
			}
			if when == "at first" && len(w.members) != 1 {
				t.Errorf("%s %s: the store grew to %d members", name, when, len(w.members))
			}
		}
	}
}

// The snapshot's volume has room for a second one beside the first: a Retry of a run that saved one saves another.
func TestEtcdSnapshotFitsTwice(t *testing.T) {
	p, w := oneMember(t)
	w.db = etcdVolumeGiB
	w.cut = func(what string) {
		if strings.HasPrefix(what, "etcdutl snapshot status") {
			w.cut = nil
			p.cancel()
		}
	}
	if end := p.until(5); end != "complete" || !w.saved || len(w.members) != 1 {
		t.Fatalf("not cancelled after the snapshot: %s, %d members", end, len(w.members))
	}
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
	w.grown(t, p.until(40))
}

// A pod of etcd's tools that a run could not delete goes at the next apply, which asks etcd nothing.
func TestEtcdToolsAreCleanedUpLater(t *testing.T) {
	for _, ours := range []bool{true, false} { // a pod of the same name that no run made stays
		p, w := three(t)
		pod := meta(etcdToolPod, map[string]any{"app.kubernetes.io/name": etcdToolPod, "app.kubernetes.io/managed-by": map[bool]string{true: ManagedBy, false: "somebody"}[ours]})
		pod["metadata"].(map[string]any)["uid"] = "left"
		p.wl.put(etcdPods+etcdToolPod, pod)
		p.apply(t)
		if end := p.until(10); end != "complete" || (p.wl.obj(etcdPods+etcdToolPod) == nil) != ours || len(w.asked) != 0 {
			t.Fatalf("made by a run %v: %s: %v, asked %v", ours, end, p.wl.obj(etcdPods+etcdToolPod), w.asked)
		}
	}
	p, w := oneMember(t)
	p.wl.put(etcdPods+etcdToolPod, meta(etcdToolPod, nil))
	if end := p.until(5); end != "fail:"+CodeEtcdStopped || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "is not the platform's") || len(w.asked) != 0 || p.wl.obj(etcdPods+etcdToolPod) == nil {
		t.Fatalf("beside another pod of that name: %s, asked %v: %+v", end, w.asked, p.stage(stageWorkloadPlatform))
	}
}

// Between the record of the vote and the vote the lease is lost, and one of the two pods it counts on goes. etcd itself
// would still promote the second member, and stop with it: it is not asked to, and a Cancel passes.
func TestEtcdDoesNotVoteWithoutBothPods(t *testing.T) {
	for name, gone := range map[string]func(*platform, *etcdWorld) func(){
		"the second member does not answer": func(_ *platform, w *etcdWorld) func() {
			w.dead[1] = true
			return func() { w.dead[1] = false }
		},
		"the second member is being deleted": func(p *platform, _ *etcdWorld) func() { return p.deleting(etcdPods + etcdPod(1)) },
		"the third pod is being deleted":     func(p *platform, _ *etcdWorld) func() { return p.deleting(etcdPods + etcdPod(2)) },
		"the third pod's machine is away": func(p *platform, _ *etcdWorld) func() {
			return p.with(kamajiNode, "status", map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "Unknown"}}})
		},
		"the third pod's machine takes no pods": func(p *platform, _ *etcdWorld) func() {
			return p.with(kamajiNode, "spec", map[string]any{"unschedulable": true})
		},
		"the third pod's volume is being deleted": func(p *platform, _ *etcdWorld) func() {
			return p.with(etcdClaims+etcdPod(2), "metadata", map[string]any{"name": "data-" + etcdPod(2), "deletionTimestamp": "2026-12-23T10:00:00Z"})
		},
		"the third pod's volume is lost": func(p *platform, _ *etcdWorld) func() {
			return p.with(etcdClaims+etcdPod(2), "status", map[string]any{"phase": "Lost"})
		},
	} {
		for _, cancel := range []bool{false, true} {
			p, w := oneMember(t)
			p.jobs.loseWhen = func() bool { return p.record().Critical }
			p.until(5)
			if !p.record().Critical || w.member(1).votes() {
				t.Fatalf("%s: not cut off right before the vote: %+v", name, p.record())
			}
			back := gone(p, w)
			p.lease()
			p.until(1)
			if all, _ := w.voters(); all != 1 || p.record().Critical {
				t.Fatalf("%s: %d voters, %+v: %+v", name, all, p.record(), p.stage(stageWorkloadPlatform))
			}
			if cancel {
				p.cancel()
				if end := p.until(2); end != "complete" || len(w.members) != 2 {
					t.Fatalf("%s: a Cancel does not pass: %s", name, end)
				}
				continue
			}
			back()
			w.grown(t, p.until(40))
		}
	}
}

// with gives the object at path another field, and answers what puts the old one back.
func (p *platform) with(path, field string, v any) func() {
	p.wl.mu.Lock()
	defer p.wl.mu.Unlock()
	o := p.wl.objs[path]
	was, had := o[field]
	o[field] = v
	return func() {
		p.wl.mu.Lock()
		defer p.wl.mu.Unlock()
		if o[field] = was; !had {
			delete(o, field)
		}
	}
}

// deleting marks the object at path as being deleted, and answers what ends that: the object is gone.
func (p *platform) deleting(path string) func() {
	p.wl.obj(path)["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-23T10:00:00Z"
	return func() { p.wl.drop(path) }
}

// A member of the record that etcd no longer lists was taken out by hand. It is not added again: its pod would start with
// the old member's volume.
func TestEtcdDoesNotAddAMemberThatWasTakenOut(t *testing.T) {
	p, w := three(t)
	p.apply(t)
	nextEtcd(t)
	w.members = w.members[:2]
	end := p.until(5)
	if s := p.stage(stageWorkloadPlatform); end != "fail:"+CodeEtcdStopped || !strings.Contains(s.Message, "etcd does not list kamaji-etcd-2 any more") || p.record().Critical || len(w.parts) > 1 ||
		slices.ContainsFunc(w.asked, func(a string) bool { return strings.Contains(a, " add ") }) {
		t.Fatalf("%s, partitions %v, asked %v, %+v: %+v", end, w.parts, w.asked, p.record(), s)
	}
}

// The API servers of the clusters take minutes to replace, and etcd is asked anew before a member goes after them: the lead
// may have moved to that member, or the store may be another one.
func TestEtcdIsAskedAgainAfterTheSwitch(t *testing.T) {
	for name, change := range map[string]func(*etcdWorld){"the lead": func(w *etcdWorld) { w.lead = 1 }, "the store": func(w *etcdWorld) { w.cluster = 7 }} {
		p, w := oneMember(t)
		w.tenant("pc-a", "a-kamaji-cp", 3, 3)
		w.asTheyLeave(func() { change(w) })
		tick := p.wl.tick
		uid := ""
		p.wl.tick = func() {
			tick()
			if uid == "" && w.member(1).votes() {
				uid = str(w.get(etcdPods+etcdPod(1)), "metadata", "uid")
			}
		}
		end := p.until(40)
		if name == "the lead" {
			w.grown(t, end)
			continue
		}
		if s := p.stage(stageWorkloadPlatform); end != "fail:"+CodeEtcdStopped || !strings.Contains(s.Message, "etcd is not the store of the record") || str(p.wl.obj(etcdPods+etcdPod(1)), "metadata", "uid") != uid {
			t.Fatalf("%s: %s, partitions %v: %+v", name, end, w.parts, s)
		}
	}
}

// The StatefulSet is lost in the middle of the growth, with every volume and both Secrets there. It comes back as the run had
// it, and Kamaji's DataStore stays as it is: the API servers of the tenants are replaced in their turn, and none stops.
func TestEtcdComesBackInTheMiddleOfTheGrowth(t *testing.T) {
	for name, record := range map[string]bool{"with its record": true, "without": false} {
		p, w := oneMember(t)
		w.tenant("pc-a", "a-kamaji-cp", 3, 3)
		p.jobs.loseWhen = func() bool { return p.record().Members == 2 && w.member(1) != nil && w.member(1).Name != "" }
		p.until(5)
		if !p.jobs.lost || len(w.members) != 2 {
			t.Fatalf("%s: not cut off after the second member: %+v", name, p.record())
		}
		p.wl.drop(etcdSts)
		p.wl.drop(etcdPods + etcdPod(0))
		p.wl.drop(etcdPods + etcdPod(1))
		if !record {
			p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.Etcd = nil })
		}
		p.lease()
		p.until(1)
		app := p.seed.obj(etcdApp)
		if dig(app, "spec", "source", "helm", "valuesObject", "datastore", "enabled") != false || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "Waiting for the StatefulSet") {
			t.Fatalf("%s: %v: %+v", name, dig(app, "spec", "source", "helm", "valuesObject"), p.stage(stageWorkloadPlatform))
		}
		w.applied(app) // ArgoCD heals what is missing
		w.grown(t, p.until(40))
	}
}
