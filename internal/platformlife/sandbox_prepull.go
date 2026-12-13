package platformlife

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const prepullSet = "template-prepull"

var prepullPod = regexp.MustCompile(`^template-prepull-[a-z0-9]{5}$`)

// A Synced Application can still be Progressing while the shared sandbox
// nodes initialize the built-in templates. This is context for the operator,
// never a health signal, evidence of download progress or a new deadline.
func sandboxPrepullHint(ctx context.Context, target *kamajik8s.Client, a appOf, live map[string]any) string {
	if ctx.Err() != nil || target == nil || a.c.Feature != FeatureSandbox || a.c.Cluster != ClusterWorkload || a.c.Namespace != sandboxNamespace ||
		str(live, "status", "sync", "status") != "Synced" || str(live, "status", "health", "status") != "Progressing" ||
		dig(live, "metadata", "deletionTimestamp") != nil || len(syncFailures(live)) != 0 {
		return ""
	}
	// Do not displace a comparison error or other ArgoCD condition with an
	// incidental pending pod in the stage's bounded diagnostic.
	if raw := dig(live, "status", "conditions"); raw != nil {
		if conditions, ok := raw.([]any); !ok || len(conditions) != 0 {
			return ""
		}
	}
	switch str(live, "status", "operationState", "phase") {
	case "", "Running", "Succeeded":
	default:
		return ""
	}
	source := dig(live, "spec", "source")
	destination := dig(live, "spec", "destination")
	values, _ := dig(source, "helm", "valuesObject").(map[string]any)
	if str(values, "mode") != SandboxShared || !reflect.DeepEqual(source, dig(live, "status", "sync", "comparedTo", "source")) ||
		destination == nil || !reflect.DeepEqual(destination, dig(live, "status", "sync", "comparedTo", "destination")) ||
		!reflect.DeepEqual(destination, dig(a.obj, "spec", "destination")) ||
		!reflect.DeepEqual(source, dig(a.obj, "spec", "source")) {
		return ""
	}
	refs := sandboxPrepullRefs()
	if len(refs) != len(sandboxPrepull) || !reflect.DeepEqual(values["prepull"], refs) {
		return ""
	}

	// Optional reads only. A missing object, an API refusal or a timeout
	// leaves the original Application diagnostic and retry policy intact.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ds, err := target.GetDaemonSet(ctx, sandboxNamespace, prepullSet)
	uid := str(ds, "metadata", "uid")
	if err != nil || uid == "" || str(ds, "metadata", "name") != prepullSet || str(ds, "metadata", "namespace") != sandboxNamespace ||
		dig(ds, "metadata", "deletionTimestamp") != nil || !prepullImages(dig(ds, "spec", "template", "spec", "initContainers"), refs) {
		return ""
	}
	pods, err := target.ListPods(ctx, sandboxNamespace, "app="+prepullSet)
	if err != nil || ctx.Err() != nil {
		return ""
	}
	return prepullWait(pods, uid, refs)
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
// comes from a live Pod in the text returned to the operator.
func prepullWait(pods []map[string]any, uid string, refs []any) string {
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
		isError, haveError := why != "PodInitializing", reason != "PodInitializing"
		if chosen == "" || isError && !haveError || isError == haveError && name < chosen {
			chosen, reason, image = name, why, sandboxPrepull[i]
		}
	}
	if chosen == "" {
		return ""
	}
	return fmt.Sprintf("Pod %s/%s: sandbox-%s init container waiting (%s). Check the pod events. If this run times out, Retry after template-prepull is ready.", sandboxNamespace, chosen, image, reason)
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
