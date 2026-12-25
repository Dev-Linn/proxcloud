package kamaji

// chartturn.go: one cluster of a provider at a time moves to another chart whose control plane requests CPU. The kernel
// gives pods that request CPU many times the share of those that request none. So while an API server that requests some
// starts, those beside it that request none answer late, and with several starting at once not at all. Which control
// planes still run without a request cannot be told from the charts they are pinned to (a sync can have failed), so every
// such move takes its turn, also that of a cluster whose pods request CPU already.

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const (
	// AnnotationTurn, on a cluster's Application, says when it took its turn and, after a "/", the time of Kamaji's
	// last look at the Deployment of its control plane before that.
	AnnotationTurn = "proxcloud.io/chart-turn"
	// AnnotationChart is on the Deployment of a hosted control plane from ChartStampVersion on, and in the spec that Kamaji makes it from:
	// the chart version it was rendered by.
	AnnotationChart = "proxcloud.io/cluster-chart"
	// chartTurnLimit is how long the others wait for one that does not get there (a sync that fails, a full machine).
	// An API server has 250 seconds to start, and only then does the old one stop.
	chartTurnLimit = 15 * time.Minute
)

// ErrChartTurn refuses a move whose turn has not come. It names no other cluster: the customer reads it.
var ErrChartTurn = httpx.NewError(http.StatusConflict, http.StatusConflict,
	"Another cluster at this location is replacing its API servers for the same update. That goes one cluster at a time, so that the APIs of the others keep answering. Nothing was changed. Try again in a few minutes.")

// chartTurn is the context key of the turn TakeChartTurn gave: its cluster, and the AnnotationTurn that PatchClusterApp writes.
type chartTurn struct{}

type turnOf struct{ cluster, note string }

// HoldChart is HoldApp and TakeChartTurn, for an action that pins the cluster to chart version. Like HoldApp it is
// taken before the first write.
func (s *Service) HoldChart(ctx context.Context, clusterID, version string) (context.Context, func(), error) {
	held, release, err := s.HoldApp(ctx, clusterID)
	if err != nil {
		return ctx, nil, err
	}
	work, free, err := s.TakeChartTurn(held, clusterID, version)
	if err != nil {
		release()
		return ctx, nil, err
	}
	return work, func() { free(); release() }, nil
}

// TakeChartTurn gives the cluster, whose lock the caller holds (HoldApp), its turn to move to chart version, or
// ErrChartTurn while another one has it. A move that needs none gets ctx back. The change goes on under the context it
// returns, which ends when the provider's lock is lost (another cluster may have its turn then) and with free. PatchClusterApp writes
// the turn on the Application together with the chart, so an action that fails before leaves nobody waiting.
func (s *Service) TakeChartTurn(ctx context.Context, clusterID, version string) (context.Context, func(), error) {
	none := func() {}
	if !ChartHasControlPlaneCPU(version) {
		return ctx, none, nil
	}
	app, err := s.liveApp(ctx, clusterID)
	if err != nil {
		return ctx, nil, err
	}
	if digStr(app, "spec", "source", "targetRevision") == version {
		return ctx, none, nil
	}
	work, free := ctx, none
	if s.AppLock != nil {
		var acquired bool
		if work, free, acquired, err = s.AppLock(ctx, "k8s-chart-turn-"+s.serviceID, appLockLease, appLockWait); err != nil {
			return ctx, nil, err
		} else if !acquired {
			return ctx, nil, ErrChartTurn
		}
	}
	taken, err := s.chartTurnTaken(work, clusterID)
	if err == nil && taken {
		err = ErrChartTurn
	}
	var tcp map[string]any
	if err == nil {
		tcp, err = s.findTCP(work, NamespaceFor(digStr(app, "metadata", "labels", LabelProject)), clusterID)
	}
	if err != nil {
		free()
		return ctx, nil, err
	}
	note := time.Now().UTC().Format(time.RFC3339) + "/" + deploymentSeen(tcp)
	return context.WithValue(work, chartTurn{}, turnOf{clusterID, note}), sync.OnceFunc(free), nil
}

// chartTurnTaken reports whether another cluster of the provider has its turn: its new API servers are not all there yet.
func (s *Service) chartTurnTaken(ctx context.Context, clusterID string) (bool, error) {
	apps, err := s.api.ListApplications(ctx, s.cfg.ArgoNamespace, LabelService+"="+s.serviceID+","+LabelManagedBy+"="+ManagedByValue)
	if err != nil {
		return false, err
	}
	for _, app := range apps {
		id, version := digStr(app, "metadata", "name"), digStr(app, "spec", "source", "targetRevision")
		at, seen, _ := strings.Cut(digStr(app, "metadata", "annotations", AnnotationTurn), "/")
		since, err := time.Parse(time.RFC3339, at)
		if err != nil || id == clusterID || time.Since(since) > chartTurnLimit || dig(app, "metadata", "deletionTimestamp") != nil ||
			!ChartHasControlPlaneCPU(version) { // moved back meanwhile
			continue
		}
		tcp, err := s.findTCP(ctx, NamespaceFor(digStr(app, "metadata", "labels", LabelProject)), id)
		if err != nil {
			return false, err
		}
		if !replacedFor(tcp, version, seen) {
			return true, nil
		}
	}
	return false, nil
}

// replacedFor reports whether every API server of the control plane is one that chart version made. The spec of the
// TenantControlPlane arrives after ArgoCD's sync, and Kamaji's status of it later still: until Kamaji has gone through
// this generation of the spec, Ready is said of the pods before. It says Ready once every replica is a new one and no old
// one is left. A chart that stamps its version always changes the Deployment, so there Kamaji has looked at it again since the turn began (seen).
func replacedFor(tcp map[string]any, version, seen string) bool {
	deployment, _ := dig(tcp, "spec", "controlPlane", "deployment").(map[string]any)
	generation, _ := intAt(tcp, "metadata", "generation")
	if observed, ok := intAt(tcp, "status", "observedGeneration"); !ok || observed != generation ||
		digStr(tcp, "status", "kubernetesResources", "version", "status") != "Ready" ||
		digStr(deployment, "resources", "apiServer", "requests", "cpu") == "" {
		return false
	}
	return !chartAtLeast(version, ChartStampVersion) ||
		digStr(deployment, "additionalMetadata", "annotations", AnnotationChart) == version && deploymentSeen(tcp) != seen
}

// deploymentSeen is when Kamaji last wrote down the state of the control plane's Deployment, "" before the first time.
func deploymentSeen(tcp map[string]any) string {
	return digStr(tcp, "status", "kubernetesResources", "deployment", "lastUpdate")
}
