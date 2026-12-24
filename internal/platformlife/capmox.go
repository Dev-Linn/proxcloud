package platformlife

// capmox.go — the image of the Cluster API provider for Proxmox (CAPMOX). The BOM names the provider's version
// (capi.*.infrastructure) and, since images.capmox, the image that version runs: our build of it with a go-proxmox
// that deletes machines on pve-manager 9.2.30 and later (deploy/capmox). A new platform gets the image from the
// clusterctl image's manifest. A platform installed before it runs the upstream image of the same version, and
// clusterctl changes nothing for an equal version, so the run sets the image on the provider's Deployment itself:
// the one change `kubectl set image` makes, and nothing else of the provider.
//
// The same holds for the memory limits upstream's manifests give two of the providers (providerRoom).

import (
	"context"
	"strconv"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
)

// The provider's Deployment and its container, as the infrastructure-components.yaml of v0.9.2 names them.
const (
	capmoxNamespace = "capmox-system"
	capmoxDeploy    = "capmox-controller-manager"
	capmoxContainer = "manager"
)

// capmoxChecksIdentity is the first build of the provider that looks, before it deletes a VM, whether the VM of that
// number is the machine's.
const capmoxChecksIdentity = 2

// capmoxBuild is N of images.capmox, <repository>:<provider version>-pc.N@<digest> (0: none).
func capmoxBuild(b *BOM) int {
	_, build, _ := strings.Cut(strings.Split(b.Images.CAPMOX, "@")[0], "-pc.")
	n, _ := strconv.Atoi(build)
	return n
}

// providerMemory is the memory limit of the Cluster API providers that keep every Secret of their cluster in memory: the
// one for Proxmox reads its credentials and the machines' bootstrap data through a cache, and the one for Kamaji
// watches the Secrets of its control planes. Upstream's manifests give both 128Mi, and both are killed at it when there
// are many Secrets (docs/managed-services.md, "What each controller may use").
const providerMemory = "512Mi"

// providerDeploys are their Deployments and containers; the seed has only the first.
var providerDeploys = [][3]string{
	{capmoxNamespace, capmoxDeploy, capmoxContainer},
	{"kamaji-system", "capi-kamaji-controller-manager", "controller"},
}

// providerRoom raises the memory limit of the providers on cluster c to providerMemory. One that is not there is left to
// the clusterctl hook, and a limit that is larger, or that somebody removed, stays. It does not wait: the old pod
// goes on until the new one is ready.
func (x *acq) providerRoom(ctx context.Context, c *kamajik8s.Client, where, unreachable string) error {
	want, _ := sandbox.ParseMemBytes(providerMemory)
	for _, p := range providerDeploys {
		d, err := c.GetCR(ctx, "apps", "v1", "deployments", p[0], p[1])
		if err != nil {
			return classify(unreachable, err)
		}
		containers, _ := dig(d, "spec", "template", "spec", "containers").([]any)
		for _, raw := range containers {
			m, _ := raw.(map[string]any)
			limit := dig(m, "resources", "limits", "memory")
			if have, ok := sandbox.ParseMemBytes(limit); m["name"] != p[2] || !ok || have >= want {
				continue
			}
			if err := c.SetMemoryLimit(ctx, p[0], p[1], p[2], providerMemory); err != nil {
				return classify(unreachable, err)
			}
			x.r.Log.Info("platform run: provider memory limit set", "run", x.run.ID, "cluster", where, "deployment", p[0]+"/"+p[1], "from", limit, "to", providerMemory)
		}
	}
	return nil
}

// ensureCAPMOXImage gives the providers on cluster c (where names it in a message) their memory (providerRoom), then
// makes the one for Proxmox run the BOM's image and waits for its new pod. It changes no image when the BOM holds none
// at a digest (a release before the pin, or a development BOM whose build is not published yet) and when the Deployment
// already runs it. unreachable is the stage's code for a cluster that does not answer the read. installed: the
// clusterctl hook has run on c, so a missing Deployment waits; without it a missing one is left to the hook. Called on
// every look of its stage: the stage's deadline ends the wait with capmox_swap_failed.
// ponytail: a pull that cannot succeed is seen only at that deadline; read the pod's waiting reason if that is too late.
func (x *acq) ensureCAPMOXImage(ctx context.Context, c *kamajik8s.Client, where, unreachable string, installed bool) error {
	if err := x.providerRoom(ctx, c, where, unreachable); err != nil {
		return err
	}
	want := x.bom.Images.CAPMOX
	if !strings.Contains(want, "@sha256:") {
		return nil
	}
	d, err := c.GetCR(ctx, "apps", "v1", "deployments", capmoxNamespace, capmoxDeploy)
	if err != nil {
		return classify(unreachable, err)
	}
	if d == nil {
		if !installed {
			return nil
		}
		return waiting(CodeCAPMOXSwapFailed, "The Deployment %s/%s is not on %s: the clusterctl hook of the chart proxcloud-platform installs it.", capmoxNamespace, capmoxDeploy, where)
	}
	have, found := "", false
	containers, _ := dig(d, "spec", "template", "spec", "containers").([]any)
	for _, raw := range containers {
		if m, _ := raw.(map[string]any); m["name"] == capmoxContainer {
			have, found = str(m, "image"), true
		}
	}
	if !found {
		return permanent(CodeCAPMOXSwapFailed, "The Deployment %s/%s on %s has no container %s: it is not the provider this release knows.", capmoxNamespace, capmoxDeploy, where, capmoxContainer)
	}
	if have != want {
		if err := c.SetContainerImage(ctx, capmoxNamespace, capmoxDeploy, capmoxContainer, want); err != nil {
			return classify(CodeCAPMOXSwapFailed, err)
		}
		x.r.Log.Info("platform run: provider image set", "run", x.run.ID, "cluster", where, "from", have, "to", want)
		return waiting(CodeCAPMOXSwapFailed, "The Cluster API provider for Proxmox on %s restarts with this release's image (%s, was %s).", where, want, have)
	}
	n := func(path ...string) float64 { v, _ := dig(d, path...).(float64); return v }
	replicas := float64(1) // the API server's default
	if v, ok := dig(d, "spec", "replicas").(float64); ok {
		replicas = v
	}
	if n("status", "observedGeneration") != n("metadata", "generation") || n("status", "updatedReplicas") != replicas ||
		n("status", "availableReplicas") != replicas || n("status", "replicas") != replicas {
		return waiting(CodeCAPMOXSwapFailed, "The Cluster API provider for Proxmox on %s has not finished its restart (image %s): %v of %v pods are new, %v are available. "+
			"If it stays: kubectl -n %s describe deploy/%s, and %s.", where, want, n("status", "updatedReplicas"), replicas, n("status", "availableReplicas"),
			capmoxNamespace, capmoxDeploy, capmoxLog)
	}
	return nil
}
