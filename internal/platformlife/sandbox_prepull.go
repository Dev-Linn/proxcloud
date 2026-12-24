package platformlife

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const prepullSet = "template-prepull"

var prepullPod = regexp.MustCompile(`^template-prepull-[a-z0-9]{5}$`)

// A Synced Application can still be Progressing while the shared sandbox
// nodes initialize the built-in templates. hint names a pod that waits for
// an image, for the operator. only reports that the Application waits for
// nothing else: every other object of the chart is ready, so the run goes on.
// That holds for a pull error too: a pull that was cut and runs again still
// reads ErrImagePull, so the two cannot be told apart, and the platform keeps
// showing Needs attention (degraded) until the images are there.
func sandboxPrepullHint(ctx context.Context, target *kamajik8s.Client, a appOf, live map[string]any) (hint string, only bool) {
	if ctx.Err() != nil || target == nil || a.c.Feature != FeatureSandbox || a.c.Cluster != ClusterWorkload || a.c.Namespace != sandboxNamespace ||
		str(live, "status", "sync", "status") != "Synced" || str(live, "status", "health", "status") != "Progressing" ||
		dig(live, "metadata", "deletionTimestamp") != nil || len(syncFailures(live)) != 0 {
		return "", false
	}
	// Do not displace a comparison error or other ArgoCD condition with an
	// incidental pending pod in the stage's bounded diagnostic.
	if raw := dig(live, "status", "conditions"); raw != nil {
		if conditions, ok := raw.([]any); !ok || len(conditions) != 0 {
			return "", false
		}
	}
	switch str(live, "status", "operationState", "phase") {
	case "", "Running", "Succeeded":
	default:
		return "", false
	}
	source := dig(live, "spec", "source")
	destination := dig(live, "spec", "destination")
	values, _ := dig(source, "helm", "valuesObject").(map[string]any)
	if str(values, "mode") != SandboxShared || !reflect.DeepEqual(source, dig(live, "status", "sync", "comparedTo", "source")) ||
		destination == nil || !reflect.DeepEqual(destination, dig(live, "status", "sync", "comparedTo", "destination")) ||
		!reflect.DeepEqual(destination, dig(a.obj, "spec", "destination")) ||
		!reflect.DeepEqual(source, dig(a.obj, "spec", "source")) {
		return "", false
	}
	refs := sandboxPrepullRefs()
	if len(refs) != len(sandboxPrepull) || !reflect.DeepEqual(values["prepull"], refs) {
		return "", false
	}

	// Optional reads only. A missing object, an API refusal or a timeout
	// leaves the original Application diagnostic and retry policy intact.
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ds, err := target.GetDaemonSet(short, sandboxNamespace, prepullSet)
	uid := str(ds, "metadata", "uid")
	if err != nil || uid == "" || str(ds, "metadata", "name") != prepullSet || str(ds, "metadata", "namespace") != sandboxNamespace ||
		dig(ds, "metadata", "deletionTimestamp") != nil || !prepullImages(dig(ds, "spec", "template", "spec", "initContainers"), refs) {
		return "", false
	}
	pods, err := target.ListPods(short, sandboxNamespace, "app="+prepullSet)
	if err != nil || short.Err() != nil {
		return "", false
	}
	hint, waiting := prepullWait(pods, uid, refs)
	if hint == "" {
		return "", false
	}
	desired := intAt(ds, "status", "desiredNumberScheduled")
	if live["operation"] == nil && str(live, "status", "operationState", "phase") != "Running" &&
		intAt(ds, "status", "observedGeneration") >= intAt(ds, "metadata", "generation") &&
		intAt(ds, "status", "updatedNumberScheduled") == desired && desired-intAt(ds, "status", "numberAvailable") == waiting &&
		sandboxReady(ctx, target, live) {
		return hint + " The rest of the sandbox chart is ready, so the run does not wait for it. The platform shows Needs attention until the image is there. If that stays, check the pod events.", true
	}
	return hint + " Check the pod events. If this run times out, Retry after template-prepull is ready.", false
}

func intAt(o any, path ...string) int {
	n, _ := dig(o, path...).(float64)
	return int(n)
}

func daemonSetReady(d map[string]any) bool {
	desired := intAt(d, "status", "desiredNumberScheduled")
	return intAt(d, "status", "observedGeneration") >= intAt(d, "metadata", "generation") &&
		intAt(d, "status", "updatedNumberScheduled") >= desired && intAt(d, "status", "numberAvailable") >= desired
}

// sandboxNodesWait reports that a pod the sandbox chart needs on every sandbox machine is not ready on one of them. Its
// images may wait there behind the templates. A DaemonSet that is not there or cannot be read says nothing: the next
// look asks again.
func sandboxNodesWait(ctx context.Context, target *kamajik8s.Client) bool {
	return slices.ContainsFunc([]string{"node-setup", "sandbox-telemetry"}, func(name string) bool {
		d, err := target.GetDaemonSet(ctx, sandboxNamespace, name)
		return err == nil && d != nil && !daemonSetReady(d)
	})
}

// sandboxReady reports that every object of the sandbox chart whose health
// ArgoCD measures is ready, template-prepull left out. ArgoCD 3 stores no
// health per object in the Application, so the objects are read, and judged
// as ArgoCD does. A workload of a kind the chart does not have today is
// never ready here: the run then waits for the whole Application, as before.
func sandboxReady(ctx context.Context, target *kamajik8s.Client, live map[string]any) bool {
	resources, _ := dig(live, "status", "resources").([]any)
	for _, v := range resources {
		r, _ := v.(map[string]any)
		kind, ns, name := str(r, "kind"), str(r, "namespace"), str(r, "name")
		var ready bool
		switch {
		case kind == "DaemonSet" && name == prepullSet:
			ready = true
		case kind == "DaemonSet":
			d, err := target.GetDaemonSet(ctx, ns, name)
			ready = err == nil && d != nil && daemonSetReady(d)
		case kind == "Deployment":
			d, err := target.GetCR(ctx, "apps", "v1", "deployments", ns, name)
			updated := intAt(d, "status", "updatedReplicas") // the old pods may serve while the new ones do not start
			ready = err == nil && unavailable(d) == "" && updated >= intAt(d, "spec", "replicas") && intAt(d, "status", "replicas") <= updated
		case kind == "Service":
			s, err := target.GetService(ctx, ns, name)
			ingress, _ := dig(s, "status", "loadBalancer", "ingress").([]any)
			ready = err == nil && s != nil && (str(s, "spec", "type") != "LoadBalancer" || len(ingress) > 0)
		default:
			ready = !slices.Contains([]string{"StatefulSet", "ReplicaSet", "Pod", "Job", "PersistentVolumeClaim", "Ingress", "APIService"}, kind)
		}
		if !ready {
			return false
		}
	}
	return len(resources) > 0
}

func prepullImages(raw any, refs []any) bool {
	containers, _ := raw.([]any)
	if len(containers) != len(refs) {
		return false
	}
	for i, c := range containers {
		if dig(c, "name") != fmt.Sprintf("p%d", i) || dig(c, "image") != refs[i] {
			return false
		}
	}
	return true
}

// Show a single reproducible example, preferring a pull error to a general
// initialization wait. Neither the image reference nor the waiting message
// comes from a live Pod in the text returned to the operator. waiting counts
// the pods that wait for an image.
func prepullWait(pods []map[string]any, uid string, refs []any) (hint string, waiting int) {
	var chosen, reason, image string
	for _, pod := range pods {
		name := str(pod, "metadata", "name")
		if !prepullPod.MatchString(name) || str(pod, "metadata", "namespace") != sandboxNamespace ||
			str(pod, "metadata", "labels", "app") != prepullSet || dig(pod, "metadata", "deletionTimestamp") != nil ||
			str(pod, "status", "phase") != "Pending" || str(pod, "spec", "nodeName") == "" || !prepullImages(dig(pod, "spec", "initContainers"), refs) {
			continue
		}
		owners, _ := dig(pod, "metadata", "ownerReferences").([]any)
		if len(owners) != 1 || dig(owners[0], "controller") != true || dig(owners[0], "kind") != "DaemonSet" ||
			dig(owners[0], "apiVersion") != "apps/v1" || dig(owners[0], "name") != prepullSet || dig(owners[0], "uid") != uid {
			continue
		}
		i, why := prepullInit(pod)
		if why == "" {
			continue
		}
		waiting++
		isError, haveError := why != "PodInitializing", reason != "PodInitializing"
		if chosen == "" || isError && !haveError || isError == haveError && name < chosen {
			chosen, reason, image = name, why, sandboxPrepull[i]
		}
	}
	if chosen == "" {
		return "", 0
	}
	return fmt.Sprintf("Pod %s/%s: sandbox-%s init container waiting (%s).", sandboxNamespace, chosen, image, reason), waiting
}

// Init containers run in order. A later PodInitializing entry says nothing
// about that image until all earlier entries have completed successfully.
func prepullInit(pod map[string]any) (int, string) {
	states, _ := dig(pod, "status", "initContainerStatuses").([]any)
	if len(states) != len(sandboxPrepull) {
		return 0, ""
	}
	for i, s := range states {
		if dig(s, "name") != fmt.Sprintf("p%d", i) || dig(s, "state", "running") != nil {
			break
		}
		if terminated := dig(s, "state", "terminated"); terminated != nil {
			if dig(terminated, "exitCode") != float64(0) || dig(s, "state", "waiting") != nil {
				break
			}
			continue
		}
		why, _ := dig(s, "state", "waiting", "reason").(string)
		switch why {
		case "ErrImagePull", "ImagePullBackOff", "PodInitializing":
			return i, why
		}
		break
	}
	return 0, ""
}
