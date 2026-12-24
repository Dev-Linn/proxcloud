package platformlife

// databaseimages.go — the images of the databases on a machine are pulled on the machine that takes them before the old
// one is drained. Cluster API drains as soon as the new machine's Node is Ready, so a database with one instance was away
// for as long as the pulls took, not for a restart.
//
// Cluster API's own way to wait is a pre-drain hook: an annotation on a Machine keeps the Machine from being drained until
// it is taken off. Stage 7 puts it on every machine of the database nodes that ran before the stage. Once Cluster API
// deletes one, each look of the stage asks for the images on the machine that takes its pods (pullImages) and takes the
// hook off when they are there, or after imagesLimit whatever is there: the pull shortens a gap, it does not hold a
// change. The stage's end takes every hook off, and so does the end of a run that failed or was cancelled
// (dropImageHooks): with nobody to take it off, a machine would never go.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const (
	imagesHook  = "pre-drain.delete.hook.machine.cluster.x-k8s.io/proxcloud-database-images"
	imagesLimit = 10 * time.Minute // from the deletion of the machine
	imagesItem  = "images/"        // the stage's item of a machine
	// The pull pods run in kube-system, where no Pod Security level and no quota of a tenant applies.
	imagesNamespace = "kube-system"
	imagesLabel     = "proxcloud.io/database-images"
)

func imageHeld(m map[string]any) bool {
	return dig(m, "metadata", "annotations", imagesHook) != nil
}

func databaseMachines(ctx context.Context, seed *kamajik8s.Client) ([]map[string]any, error) {
	all, err := seed.ListCRs(ctx, capiGroup, capiVersion, "machines", ClusterName, clusterSelector+","+nodeGroupLabel+"="+GroupDBaaS)
	if kamajik8s.NotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, classify(CodeSeedAPIUnreachable, err)
	}
	return slices.DeleteFunc(all, func(m map[string]any) bool { return str(m, "metadata", "labels", nodeGroupLabel) != GroupDBaaS }), nil
}

func setImageHook(ctx context.Context, seed *kamajik8s.Client, m map[string]any, value any) error {
	_, err := seed.MergePatchCR(ctx, capiGroup, capiVersion, "machines", ClusterName, str(m, "metadata", "name"),
		map[string]any{"metadata": map[string]any{"annotations": map[string]any{imagesHook: value}}})
	if kamajik8s.NotFound(err) {
		return nil
	}
	return classify(CodeSeedAPIUnreachable, err)
}

// databaseImages is one look of stage 7: it holds the machines that may be replaced, and serves the ones that Cluster API
// is deleting. It never makes the stage wait or fail for an image.
func (x *acq) databaseImages(ctx context.Context, seed *kamajik8s.Client) error {
	machines, err := databaseMachines(ctx, seed)
	if err != nil {
		return err
	}
	for _, m := range machines {
		name := str(m, "metadata", "name")
		deleted, derr := time.Parse(time.RFC3339, str(m, "metadata", "deletionTimestamp"))
		if derr != nil { // not being deleted
			made, err := time.Parse(time.RFC3339, str(m, "metadata", "creationTimestamp"))
			if err != nil || !made.Before(*x.run.Stages[x.si].StartedAt) || str(m, "status", "phase") != "Running" || imageHeld(m) {
				continue
			}
			if err := x.check(ctx); err != nil {
				return err
			}
			if err := setImageHook(ctx, seed, m, "hold"); err != nil {
				return err
			}
			continue
		}
		if !imageHeld(m) {
			continue
		}
		state, text := x.pullImages(ctx, seed, machines, m)
		if state == "pulling" && time.Since(deleted) > imagesLimit {
			state, text = "not pulled", fmt.Sprintf("after %d minutes %s", int(imagesLimit.Minutes()), text)
		}
		if state == "not pulled" {
			text = "Not every database image was on the new machine: " + text + " The machine is drained all the same. " +
				"A database with one instance is away until its images are there."
			x.r.Log.Warn("platform run: a machine of the databases is drained before the images were pulled", "run", x.runID, "machine", name)
		}
		if state != "" {
			item := StageItem{ID: imagesItem + name, State: state, Message: clip(text)}
			if !slices.Contains(x.run.Stages[x.si].Items, item) {
				if err := x.saveStage(ctx, func(s *Stage) {
					s.Items = append(slices.DeleteFunc(slices.Clone(s.Items), func(i StageItem) bool { return i.ID == item.ID }), item)
				}); err != nil {
					return err
				}
			}
		}
		if state == "pulling" {
			continue
		}
		if err := x.check(ctx); err != nil {
			return err
		}
		if err := setImageHook(ctx, seed, m, nil); err != nil {
			return err
		}
	}
	return nil
}

// pullImages asks for the images of the database pods on machine m on the machines that take them: the Ready ones of its
// own MachineDeployment, which is the same Proxmox node, where the volumes stay. state "" = there is nothing to pull or
// nowhere to pull it, as when the old machine is deleted first: its databases wait for the new one, whatever the machines
// on other nodes have.
func (x *acq) pullImages(ctx context.Context, seed *kamajik8s.Client, machines []map[string]any, m map[string]any) (state, text string) {
	failed := func(err error) (string, string) {
		return "pulling", "the platform cluster could not be asked (" + clip(x.redact(err.Error())) + ")."
	}
	wl, err := x.workload(ctx, seed)
	if err == nil && wl == nil {
		err = errors.New("the seed holds no kubeconfig of it")
	}
	if err != nil {
		return failed(err)
	}
	pods, err := wl.ListPodsAllNamespaces(ctx, "")
	if err != nil {
		return failed(err)
	}
	nodes, err := wl.ListNodes(ctx)
	if err != nil {
		return failed(err)
	}
	images := databaseImagesOn(pods, str(m, "status", "nodeRef", "name"))
	if len(images) == 0 {
		return "", ""
	}
	var on []string
	for _, other := range machines {
		node := str(other, "status", "nodeRef", "name")
		if dig(other, "metadata", "deletionTimestamp") != nil || ownerOf(other) != ownerOf(m) {
			continue
		}
		if slices.ContainsFunc(nodes, func(n map[string]any) bool {
			return node != "" && str(n, "metadata", "name") == node && condition(n, "Ready") == "True" && dig(n, "spec", "unschedulable") != true
		}) {
			on = append(on, node)
		}
	}
	if len(on) == 0 {
		return "", ""
	}
	slices.Sort(on)
	var missing, refused []string
	for _, node := range on {
		pod := imagePullPod(node, images)
		live, err := wl.GetCore(ctx, "pods", imagesNamespace, str(pod, "metadata", "name"))
		if err == nil && live == nil {
			err = wl.ApplyCore(ctx, "pods", pod)
		}
		if err != nil {
			return failed(err)
		}
		// The kubelet took the pod off (no room, an eviction): it does not go on, and its containers say nothing about the
		// images. A pod that ran to its end has no reason of its own.
		if why := str(live, "status", "reason"); why != "" && str(live, "status", "phase") == "Failed" {
			refused = append(refused, node+" refused the pull ("+why+")")
			continue
		}
		missing = append(missing, imagesMissing(live, node, images)...)
	}
	if len(missing) > 0 {
		return "pulling", strings.Join(append(refused, missing...), ", ") + "."
	}
	if len(refused) > 0 {
		return "not pulled", strings.Join(refused, ", ") + "."
	}
	return "pulled", fmt.Sprintf("The %d images of the databases on this machine were on %s before it was drained.", len(images), strings.Join(on, ", "))
}

// databaseImagesOn are the images of the customers' database pods that run on node: the ones of the init containers too,
// which carry CloudNativePG's instance manager and the backup sidecar. A pod that does not run, as for an image that
// cannot be pulled, has nothing a drain interrupts.
func databaseImagesOn(pods []map[string]any, node string) []string {
	var out []string
	for _, p := range pods {
		if node == "" || str(p, "spec", "nodeName") != node || str(p, "status", "phase") != "Running" || !strings.HasPrefix(str(p, "metadata", "namespace"), dbaas.NamespaceFor("")) {
			continue
		}
		for _, kind := range []string{"initContainers", "containers"} {
			list, _ := dig(p, "spec", kind).([]any)
			for _, c := range list {
				if image, _ := dig(c, "image").(string); image != "" {
					out = append(out, image)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// imagePullPod makes the kubelet of node pull images: one container each, with a command no image has. Nothing of an
// image runs, so it does not matter which user or shell an image has; the container ends with StartError once the image is
// there. The name carries the node and the images, so the next look finds the same pod.
func imagePullPod(node string, images []string) map[string]any {
	sum := sha256.Sum256([]byte(node + "\n" + strings.Join(images, "\n")))
	var containers []any
	for i, image := range images {
		containers = append(containers, map[string]any{
			"name": fmt.Sprintf("p%d", i), "image": image, "imagePullPolicy": "IfNotPresent", "command": []any{"/proxcloud-pull-only"},
			"securityContext": map[string]any{"runAsUser": 65534, "allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}}},
		})
	}
	return map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": "database-images-" + hex.EncodeToString(sum[:5]), "namespace": imagesNamespace, "labels": map[string]any{imagesLabel: "true"}},
		"spec": map[string]any{
			"nodeName": node, "restartPolicy": "Never", "automountServiceAccountToken": false, "enableServiceLinks": false,
			"tolerations": []any{map[string]any{"operator": "Exists"}}, "containers": containers,
		},
	}
}

// imagesMissing names each image the pull pod live has not brought to node, with the kubelet's reason when it gives one.
// A container that ended, or that could not be made or started, has its image.
func imagesMissing(live map[string]any, node string, images []string) []string {
	var out []string
	statuses, _ := dig(live, "status", "containerStatuses").([]any)
	for i, image := range images {
		why := "waiting"
		for _, s := range statuses {
			if dig(s, "name") != fmt.Sprintf("p%d", i) {
				continue
			}
			reason, _ := dig(s, "state", "waiting", "reason").(string)
			switch {
			case dig(s, "state", "terminated") != nil, dig(s, "state", "running") != nil, reason == "CreateContainerError", reason == "RunContainerError":
				why = ""
			case reason != "" && reason != "ContainerCreating":
				why = reason
			}
		}
		if why != "" {
			out = append(out, image+" on "+node+" ("+why+")")
		}
	}
	return out
}

// dropImageHooks lets every machine of the database nodes go, and removes the pull pods.
func (x *acq) dropImageHooks(ctx context.Context, seed *kamajik8s.Client) error {
	machines, err := databaseMachines(ctx, seed)
	if err != nil {
		return err
	}
	held := false
	for _, m := range machines {
		if imageHeld(m) {
			held = true
			if err := setImageHook(ctx, seed, m, nil); err != nil {
				return err
			}
		}
	}
	if !held && !slices.ContainsFunc(x.run.Stages[x.si].Items, func(i StageItem) bool { return strings.HasPrefix(i.ID, imagesItem) }) {
		return nil
	}
	// Best effort: the pods have ended, or end with their node.
	if wl, err := x.workload(ctx, seed); err == nil && wl != nil {
		pods, _ := wl.ListPods(ctx, imagesNamespace, imagesLabel)
		for _, p := range pods {
			if str(p, "metadata", "labels", imagesLabel) != "" {
				_ = wl.DeleteCore(ctx, "pods", imagesNamespace, str(p, "metadata", "name"))
			}
		}
	}
	return nil
}

// imageHooksAfter is dropImageHooks at the end of a run that did not succeed, best effort: "" or what its message says.
func (x *acq) imageHooksAfter(ctx context.Context) string {
	if x.lost() || x.run.Kind != RunApply || x.si >= len(x.run.Stages) || x.run.Stages[x.si].ID != stageCluster || x.run.Stages[x.si].StartedAt == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	seed, err := x.seed()
	if err == nil {
		err = x.dropImageHooks(ctx, seed)
	}
	if err == nil {
		return ""
	}
	x.r.Log.Warn("platform run: a machine of the databases may still wait for this run before it is drained", "run", x.runID, "err", x.redact(err.Error()))
	return "A machine of the database nodes can still wait for this run before it goes. The next run lets it go when it reaches this stage."
}
