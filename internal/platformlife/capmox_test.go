package platformlife

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	capmoxPath     = "/apis/apps/v1/namespaces/capmox-system/deployments/capmox-controller-manager"
	capmoxUpstream = "ghcr.io/ionos-cloud/cluster-api-provider-proxmox:v0.9.2"
)

// capmoxDeployment is the provider's Deployment at image with its one pod available: the fields the run reads, and
// some it must leave alone.
func capmoxDeployment(image string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": capmoxDeploy, "namespace": capmoxNamespace, "generation": float64(1)},
		"spec": map[string]any{"replicas": float64(1), "template": map[string]any{"spec": map[string]any{"containers": []any{
			map[string]any{"name": capmoxContainer, "image": image, "args": []any{"--leader-elect"}},
			map[string]any{"name": "sidecar", "image": "example.org/sidecar:v1"}}}}},
		"status": map[string]any{"observedGeneration": float64(1), "replicas": float64(1), "updatedReplicas": float64(1), "availableReplicas": float64(1)},
	}
}

// capmoxAt is the image and the arguments of the provider's container, and the image of the other one.
func capmoxAt(f *fakeSeed) (image string, args []any, other string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cs := dig(f.objs[capmoxPath], "spec", "template", "spec", "containers").([]any)
	args, _ = cs[0].(map[string]any)["args"].([]any)
	return str(cs[0].(map[string]any), "image"), args, str(cs[1].(map[string]any), "image")
}

// capmoxRolls is the Deployment controller: the pod of the current generation is available.
func capmoxRolls(f *fakeSeed) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.objs[capmoxPath]
	d["status"].(map[string]any)["observedGeneration"] = dig(d, "metadata", "generation")
}

func capmoxPatches(f *fakeSeed) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, w := range f.writes {
		if w == "PATCH "+capmoxPath {
			n++
		}
	}
	return n
}

// pinnedCAPMOX is a platform whose BOM names the provider image at a digest (a release), with both clusters running
// image.
func pinnedCAPMOX(t *testing.T, image string) *platform {
	t.Helper()
	withCurrentBOM(t, func(b *BOM) { b.Images.CAPMOX = capmoxPin })
	p := newPlatform(t, RunApply)
	p.seed.put(capmoxPath, capmoxDeployment(image))
	p.wl.put(capmoxPath, capmoxDeployment(image))
	return p
}

// The names the run and the plan's way back use are those of the provider's manifest (the clusterctl image rewrites
// the image of exactly this container, deploy/tests/test_clusterctl_image.py), and the image name is the BOM's.
func TestCAPMOXNames(t *testing.T) {
	if capmoxPath != "/apis/apps/v1/namespaces/"+capmoxNamespace+"/deployments/"+capmoxDeploy || capmoxContainer != "manager" ||
		!strings.Contains(capmoxLog, "-n "+capmoxNamespace+" logs deploy/"+capmoxDeploy) {
		t.Fatalf("%s/%s, container %s", capmoxNamespace, capmoxDeploy, capmoxContainer)
	}
	b := embedded(t)
	if !strings.HasPrefix(b.Images.CAPMOX, strings.Split(capmoxPin, "@")[0]+"@") {
		t.Fatalf("images.capmox %s is not the image these tests pin (%s)", b.Images.CAPMOX, capmoxPin)
	}
}

// A platform installed with the upstream image: stage 7 sets the BOM's image on the seed's provider before it deletes
// anything, waits for the new pod without writing again, and stage 9 does the same on the platform cluster. Only the
// image of the provider's container changes.
func TestCAPMOXImageIsSetBeforeAMachineIsDeleted(t *testing.T) {
	p := pinnedCAPMOX(t, capmoxUpstream)
	p.upTo(stageCluster)
	gone := capiNS + "machinedeployments/pc-platform-kamaji-pve9"
	p.seed.put(gone, meta("pc-platform-kamaji-pve9", map[string]any{"cluster.x-k8s.io/cluster-name": ClusterName, "proxcloud.io/node-group": "kamaji"}))
	for look := range 3 {
		if end := p.once(); end != "defer:waiting_cluster" {
			t.Fatalf("look %d: end %s: %+v", look, end, p.stage(stageCluster))
		}
		want := "restarts with this release's image (" + capmoxPin + ", was " + capmoxUpstream + ")"
		if look > 0 {
			want = "has not finished its restart (image " + capmoxPin + "): 1 of 1 pods are new"
		}
		if msg := p.stage(stageCluster).Message; !strings.Contains(msg, "on the seed") || !strings.Contains(msg, want) {
			t.Fatalf("look %d: %q", look, msg)
		}
		if n := capmoxPatches(p.seed); n != 1 || p.seed.obj(gone) == nil || capmoxPatches(p.wl) != 0 {
			t.Fatalf("look %d: %d writes of the provider on the seed, the removed MachineDeployment is %v", look, n, p.seed.obj(gone))
		}
	}
	if image, args, other := capmoxAt(p.seed); image != capmoxPin || !slices.Equal(args, []any{"--leader-elect"}) || other != "example.org/sidecar:v1" {
		t.Fatalf("the seed's provider: %s %v, the other container %s", image, args, other)
	}
	// The pod that never becomes available ends the stage with the swap's code, and nothing was deleted.
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
		for i := range run.Stages {
			if past := time.Now().Add(-time.Second); run.Stages[i].ID == stageCluster {
				run.Stages[i].Deadline = &past
			}
		}
	})
	if end := p.once(); end != "fail:"+CodeCAPMOXSwapFailed || p.seed.obj(gone) == nil {
		t.Fatalf("after the deadline: %s, the removed MachineDeployment is %v", end, p.seed.obj(gone))
	}
	p.leaks(t)
}

func TestCAPMOXImageOnBothClusters(t *testing.T) {
	p := pinnedCAPMOX(t, capmoxUpstream)
	p.upTo(stageCluster)
	end := ""
	for range 40 {
		if end = p.once(); !strings.HasPrefix(end, "defer:") {
			break
		}
		capmoxRolls(p.seed)
		capmoxRolls(p.wl)
	}
	if end != "complete" {
		t.Fatalf("end %s: %+v\n%s", end, p.stage(stageWorkloadPlatform), p.logs)
	}
	for name, f := range map[string]*fakeSeed{"seed": p.seed, "platform cluster": p.wl} {
		if image, _, other := capmoxAt(f); image != capmoxPin || other != "example.org/sidecar:v1" || capmoxPatches(f) != 1 {
			t.Errorf("%s: provider at %s, the other container at %s, %d writes", name, image, other, capmoxPatches(f))
		}
	}
	if !strings.Contains(p.logs.String(), "provider image set") {
		t.Errorf("the log does not say that the image was set: %s", p.logs)
	}
}

// Nothing is written where there is nothing to do: the provider already runs the BOM's image (a platform this
// release installed, and every run after the swap), or the BOM names no image at a digest (the release before the
// pin, and a development BOM before its build is published) whatever the cluster runs, even no provider at all.
func TestCAPMOXImageLeftAlone(t *testing.T) {
	for name, c := range map[string]struct{ bom, runs string }{
		"already at the pin":       {capmoxPin, capmoxPin},
		"a BOM without the image":  {"", capmoxUpstream},
		"a pending pin":            {strings.Split(capmoxPin, "@")[0] + "@pending", capmoxUpstream},
		"no image and no provider": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			p := pinnedCAPMOX(t, c.runs)
			withCurrentBOM(t, func(b *BOM) { b.Images.CAPMOX = c.bom })
			if c.runs == "" {
				p.seed.drop(capmoxPath)
				p.wl.drop(capmoxPath)
			}
			p.upTo(stageCluster)
			if end := p.until(30); end != "complete" {
				t.Fatalf("end %s: %+v", end, p.stage(stageCluster))
			}
			if capmoxPatches(p.seed)+capmoxPatches(p.wl) != 0 {
				t.Fatalf("the provider was written: %v %v", p.seed.writes, p.wl.writes)
			}
		})
	}
}

// The two providers that cache every Secret get a larger memory limit than upstream's manifests give them (#1094), on
// both clusters and whatever image the BOM names. A larger limit, and one that somebody took away, stay.
func TestProviderMemory(t *testing.T) {
	for file, providers := range map[string]int{"files/services-platform.sh": 2, "50-services-cluster.yml": 1} {
		raw, err := os.ReadFile("../../installer/playbooks/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "--limits=memory="+providerMemory) {
			t.Errorf("the installer's %s does not give the providers %s", file, providerMemory)
		}
		for _, p := range providerDeploys[:providers] {
			if !strings.Contains(string(raw), p[1]) {
				t.Errorf("the installer's %s does not name %s", file, p[1])
			}
		}
	}
	const kamajiPath = "/apis/apps/v1/namespaces/kamaji-system/deployments/capi-kamaji-controller-manager"
	provider := func(container, limit string) map[string]any {
		d := capmoxDeployment(capmoxPin)
		c := dig(d, "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
		c["name"] = container
		if limit != "" {
			c["resources"] = map[string]any{"limits": map[string]any{"cpu": "500m", "memory": limit}}
		}
		return d
	}
	for _, tc := range []struct{ limit, want, bom string }{
		{"128Mi", "512Mi", capmoxPin}, {"128Mi", "512Mi", ""}, {"1Gi", "1Gi", capmoxPin}, {"", "", capmoxPin},
	} {
		t.Run(tc.limit+" "+tc.bom, func(t *testing.T) {
			p := pinnedCAPMOX(t, capmoxPin)
			withCurrentBOM(t, func(b *BOM) { b.Images.CAPMOX = tc.bom })
			p.seed.put(capmoxPath, provider(capmoxContainer, tc.limit))
			p.wl.put(capmoxPath, provider(capmoxContainer, tc.limit))
			p.wl.put(kamajiPath, provider("controller", tc.limit))
			p.upTo(stageCluster)
			end := ""
			for range 40 {
				if end = p.once(); !strings.HasPrefix(end, "defer:") {
					break
				}
				capmoxRolls(p.seed)
				capmoxRolls(p.wl)
			}
			if end != "complete" {
				t.Fatalf("end %s: %+v", end, p.stage(stageWorkloadPlatform))
			}
			for name, d := range map[string]map[string]any{"seed": p.seed.obj(capmoxPath), "platform cluster": p.wl.obj(capmoxPath), "Kamaji's": p.wl.obj(kamajiPath)} {
				c := dig(d, "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
				if got := str(c, "resources", "limits", "memory"); got != tc.want {
					t.Errorf("%s: memory limit %q, want %q", name, got, tc.want)
				}
			}
			want := 0
			if tc.limit != tc.want {
				want = 1
			}
			if s, w := capmoxPatches(p.seed), capmoxPatches(p.wl); s != want || w != want {
				t.Errorf("%d writes on the seed and %d on the platform cluster, want %d", s, w, want)
			}
		})
	}
}

// A seed without the provider's Deployment, or with one that is not the provider's, does not go on to the machines.
func TestCAPMOXImageNeedsTheProvider(t *testing.T) {
	p := pinnedCAPMOX(t, capmoxUpstream)
	p.upTo(stageCluster)
	p.seed.drop(capmoxPath)
	if end := p.once(); end != "defer:waiting_cluster" || !strings.Contains(p.stage(stageCluster).Message, "capmox-system/capmox-controller-manager is not on the seed") {
		t.Fatalf("no Deployment: %s: %+v", end, p.stage(stageCluster))
	}
	d := capmoxDeployment(capmoxUpstream)
	d["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["name"] = "controller"
	p.seed.put(capmoxPath, d)
	if end := p.once(); end != "fail:"+CodeCAPMOXSwapFailed || !strings.Contains(p.stage(stageCluster).Message, "has no container manager") || capmoxPatches(p.seed) != 0 {
		t.Fatalf("another container: %s: %+v", end, p.stage(stageCluster))
	}
}
