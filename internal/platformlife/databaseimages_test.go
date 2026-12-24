package platformlife

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	dbMachines = capiNS + "machines/"
	pullPods   = "/api/v1/namespaces/" + imagesNamespace + "/pods/"
)

// resizing is a platform whose one machine of the databases is about to be replaced by a larger one: a single PostgreSQL
// instance runs on it, and the first look of stage 7 has been made.
func resizing(t *testing.T) *platform {
	t.Helper()
	p := newPlatform(t, RunApply)
	p.only(stageCluster)
	p.asks("pc-platform-dbaas-pve3", "new")
	p.databaseMachine("pc-platform-dbaas-pve3-x", "pc-platform-dbaas-pve3", "old", time.Hour)
	image := func(name, image string) any { return map[string]any{"name": name, "image": image} }
	for path, pod := range map[string]map[string]any{
		"pc-db-p1/pods/orders-1": {"spec": map[string]any{"nodeName": "pc-platform-dbaas-pve3", "initContainers": []any{image("bootstrap-controller", "registry.test/operator:1")},
			"containers": []any{image("postgres", "registry.test/postgresql:17")}}, "status": map[string]any{"phase": "Running"}},
		"pc-db-p1/pods/backup-1": {"spec": map[string]any{"nodeName": "pc-platform-dbaas-pve3", "containers": []any{image("job", "registry.test/finished:1")}}, "status": map[string]any{"phase": "Succeeded"}},
		"pc-db-p1/pods/broken-1": {"spec": map[string]any{"nodeName": "pc-platform-dbaas-pve3", "containers": []any{image("postgres", "registry.test/broken:1")}}, "status": map[string]any{"phase": "Pending"}},
		"pc-db-p2/pods/other-1":  {"spec": map[string]any{"nodeName": "pc-platform-kamaji-pve2", "containers": []any{image("postgres", "registry.test/elsewhere:1")}}, "status": map[string]any{"phase": "Running"}},
		"kube-system/pods/agent": {"spec": map[string]any{"nodeName": "pc-platform-dbaas-pve3", "containers": []any{image("agent", "registry.test/agent:1")}}, "status": map[string]any{"phase": "Running"}},
	} {
		ns, name, _ := strings.Cut(path, "/pods/")
		pod["metadata"] = map[string]any{"name": name, "namespace": ns}
		p.wl.put("/api/v1/namespaces/"+path, pod)
	}
	if end := p.once(); end != "defer:waiting_cluster" || !p.imageHeld("pc-platform-dbaas-pve3-x") {
		t.Fatalf("before the replacement: %s, held %t: %+v", end, p.imageHeld("pc-platform-dbaas-pve3-x"), p.stage(stageCluster))
	}
	return p
}

// databaseMachine is a machine of the databases, age old, whose Node (named as in newPlatform for the first) is there.
func (p *platform) databaseMachine(name, node, template string, age time.Duration) {
	p.madeFrom(name, "pc-platform-dbaas-pve3", template, "Running")
	m := p.seed.obj(dbMachines + name)
	m["metadata"].(map[string]any)["creationTimestamp"] = time.Now().Add(-age).UTC().Format(time.RFC3339)
	m["status"].(map[string]any)["nodeRef"] = map[string]any{"name": node}
	n := meta(node, map[string]any{GroupLabel: GroupDBaaS})
	n["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	p.wl.put("/api/v1/nodes/"+node, n)
}

func (p *platform) imageHeld(name string) bool { return imageHeld(p.seed.obj(dbMachines + name)) }

// deleted has Cluster API delete the machine since age ago.
func (p *platform) deleted(name string, age time.Duration) {
	p.seed.obj(dbMachines + name)["metadata"].(map[string]any)["deletionTimestamp"] = time.Now().Add(-age).UTC().Format(time.RFC3339)
}

func (p *platform) pullPods() []map[string]any {
	p.wl.mu.Lock()
	defer p.wl.mu.Unlock()
	var out []map[string]any
	for path, obj := range p.wl.objs {
		if strings.HasPrefix(path, pullPods+"database-images-") {
			out = append(out, obj)
		}
	}
	return out
}

// The old machine is drained once the images of its databases are on the new one, and only then; nothing of the pulls
// is left at the end.
func TestDatabaseImagesBeforeTheDrain(t *testing.T) {
	p := resizing(t)
	p.databaseMachine("new", "node-new", "new", -time.Minute)
	p.deleted("pc-platform-dbaas-pve3-x", time.Minute)
	for range 2 { // the second look finds the pod of the first
		p.once()
	}
	pods := p.pullPods()
	if len(pods) != 1 || str(pods[0], "spec", "nodeName") != "node-new" || !p.imageHeld("pc-platform-dbaas-pve3-x") || p.imageHeld("new") {
		t.Fatalf("while the images are pulled: held %t, the new one %t, pods %v", p.imageHeld("pc-platform-dbaas-pve3-x"), p.imageHeld("new"), pods)
	}
	var images []string
	for _, c := range dig(pods[0], "spec", "containers").([]any) {
		images = append(images, dig(c, "image").(string))
	}
	if !slices.Equal(images, []string{"registry.test/operator:1", "registry.test/postgresql:17"}) {
		t.Fatalf("images %v", images)
	}
	ended := map[string]any{"terminated": map[string]any{"exitCode": 128, "reason": "StartError"}}
	status := func(second map[string]any) {
		pods[0]["status"] = map[string]any{"containerStatuses": []any{map[string]any{"name": "p0", "state": ended}, map[string]any{"name": "p1", "state": second}}}
	}
	status(map[string]any{"waiting": map[string]any{"reason": "ErrImagePull"}})
	p.once()
	if it := item(p.stage(stageCluster), "images/pc-platform-dbaas-pve3-x"); it == nil || it.State != "pulling" || !p.imageHeld("pc-platform-dbaas-pve3-x") ||
		it.Message != "registry.test/postgresql:17 on node-new (ErrImagePull)." {
		t.Fatalf("one image is missing: %+v", it)
	}
	status(ended)
	p.once()
	if it := item(p.stage(stageCluster), "images/pc-platform-dbaas-pve3-x"); it == nil || it.State != "pulled" || p.imageHeld("pc-platform-dbaas-pve3-x") {
		t.Fatalf("all images are there: %+v, held %t", it, p.imageHeld("pc-platform-dbaas-pve3-x"))
	}
	p.unmachine("pc-platform-dbaas-pve3-x")
	p.wl.drop("/api/v1/nodes/pc-platform-dbaas-pve3")
	if end := p.once(); end != "complete" || len(p.pullPods()) != 0 || item(p.stage(stageCluster), "images/pc-platform-dbaas-pve3-x") == nil {
		t.Fatalf("the end: %s, %d pull pods, %+v", end, len(p.pullPods()), p.stage(stageCluster))
	}
}

// Nothing keeps a machine for good: not a pull that does not finish, which the stage reports, nor a cluster that does not
// answer, nor a machine without another one to take its databases, nor a run that ends.
func TestDatabaseImagesNeverKeepAMachine(t *testing.T) {
	const old = "pc-platform-dbaas-pve3-x"
	t.Run("a pull that does not finish", func(t *testing.T) {
		p := resizing(t)
		p.databaseMachine("new", "node-new", "new", -time.Minute)
		p.deleted(old, imagesLimit+time.Minute)
		p.once()
		it := item(p.stage(stageCluster), "images/"+old)
		if it == nil || it.State != "not pulled" || !strings.Contains(it.Message, "registry.test/postgresql:17 on node-new") || p.imageHeld(old) {
			t.Fatalf("%+v, held %t", it, p.imageHeld(old))
		}
	})
	t.Run("a machine that refuses the pull", func(t *testing.T) {
		p := resizing(t)
		p.databaseMachine("new", "node-new", "new", -time.Minute)
		p.deleted(old, time.Minute)
		p.once()
		// An eviction ends the containers that were still pulling, so they look like ones that have their image.
		gone := map[string]any{"terminated": map[string]any{"exitCode": 137, "reason": "ContainerStatusUnknown"}}
		p.pullPods()[0]["status"] = map[string]any{"phase": "Failed", "reason": "Evicted",
			"containerStatuses": []any{map[string]any{"name": "p0", "state": gone}, map[string]any{"name": "p1", "state": gone}}}
		p.once()
		if it := item(p.stage(stageCluster), "images/"+old); it == nil || it.State != "not pulled" || !strings.Contains(it.Message, "node-new refused the pull (Evicted).") || p.imageHeld(old) {
			t.Fatalf("%+v, held %t", it, p.imageHeld(old))
		}
	})
	t.Run("a cluster that refuses", func(t *testing.T) {
		p := resizing(t)
		p.databaseMachine("new", "node-new", "new", -time.Minute)
		p.seed.drop(seedNS + "pc-platform/secrets/pc-platform-kubeconfig")
		p.deleted(old, time.Minute)
		p.once()
		if !p.imageHeld(old) {
			t.Fatal("let go before the limit")
		}
		p.deleted(old, imagesLimit+time.Minute)
		p.once()
		if it := item(p.stage(stageCluster), "images/"+old); it == nil || it.State != "not pulled" || p.imageHeld(old) {
			t.Fatalf("%+v, held %t", it, p.imageHeld(old))
		}
	})
	t.Run("the old machine goes first", func(t *testing.T) {
		p := resizing(t)
		// A machine on another Proxmox node, where the volumes cannot go.
		p.databaseMachine("other", "node-other", "new", -time.Minute)
		p.seed.obj(dbMachines + "other")["metadata"].(map[string]any)["labels"].(map[string]any)["proxcloud.io/machine-deployment"] = "pc-platform-dbaas-pve1"
		p.deleted(old, 0)
		p.once()
		if p.imageHeld(old) || len(p.pullPods()) != 0 || item(p.stage(stageCluster), "images/"+old) != nil {
			t.Fatalf("held %t, pods %v", p.imageHeld(old), p.pullPods())
		}
	})
	t.Run("a cancelled run", func(t *testing.T) {
		p := resizing(t)
		p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.CancelRequested = true })
		p.once()
		if run, _, _ := p.state.snapshot(); run.State != RunCancelled || p.imageHeld(old) {
			t.Fatalf("%s, held %t", run.State, p.imageHeld(old))
		}
	})
}

// A roll holds the machine of the databases from its first step and lets it go when the images are there.
func TestDatabaseImagesInARoll(t *testing.T) {
	p, _ := rolling(t)
	const old = "pc-platform-dbaas-pve3-x"
	p.databaseMachine(old, "pc-platform-dbaas-pve3", "", time.Hour)
	p.machine("pc-platform-dbaas-pve3", "1.35.10")
	p.once()
	if !p.imageHeld(old) {
		t.Fatalf("not held: %+v", p.stage(stageCluster))
	}
	for _, owner := range []string{"pc-platform-cp", "pc-platform-system-pve1", "pc-platform-kamaji-pve2"} {
		p.machine(owner, "1.35.11")
		p.once()
	}
	if p.rollStep() != 4 || !p.imageHeld(old) {
		t.Fatalf("step %d, held %t: %+v", p.rollStep(), p.imageHeld(old), p.stage(stageCluster))
	}
	p.machine("pc-platform-dbaas-pve3", "1.35.11")
	if end := p.until(30); end != "complete" || p.imageHeld(old) {
		t.Fatalf("%s, held %t: %+v", end, p.imageHeld(old), p.stage(stageCluster))
	}
}
