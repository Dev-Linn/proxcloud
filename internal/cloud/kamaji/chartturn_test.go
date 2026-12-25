package kamaji

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	turnA, turnB = "pc-c-a", "pc-c-b"
	turnTCPA     = "pc-p1/pc-c-a-kamaji-cp"
	lookBefore   = "2026-12-01T08:00:00Z" // Kamaji's look at the Deployment before the turn
	lookAfter    = "2026-12-01T09:00:00Z"
)

// turnApp is the Application of a cluster on chart version.
func turnApp(id, version string) map[string]any {
	app := crossApp("pve1=1")
	app["metadata"].(map[string]any)["name"] = id
	app["metadata"].(map[string]any)["annotations"] = map[string]any{AnnotationDisplayName: "shop"}
	app["spec"].(map[string]any)["source"].(map[string]any)["targetRevision"] = version
	return app
}

// turnTCP is a control plane rendered by chart (from 0.3.1 it says so), of which Kamaji went through generation observed
// of 2, last looked at the Deployment at look and says status.
func turnTCP(chart, cpu string, observed float64, look, status string) map[string]any {
	deployment := map[string]any{"resources": map[string]any{"apiServer": map[string]any{"requests": map[string]any{"cpu": cpu}}}}
	if chart != "" {
		deployment["additionalMetadata"] = map[string]any{"annotations": map[string]any{AnnotationChart: chart}}
	}
	return map[string]any{
		"metadata": map[string]any{"generation": 2.0},
		"spec":     map[string]any{"controlPlane": map[string]any{"deployment": deployment}},
		"status": map[string]any{"observedGeneration": observed, "kubernetesResources": map[string]any{
			"version": map[string]any{"status": status}, "deployment": map[string]any{"lastUpdate": look}}},
	}
}

// turnRig has the clusters a and b on the charts given, and says which chart one is pinned to.
func turnRig(a, b string) (*fakeAPI, *Service, func(id string) string) {
	f := newFakeAPI()
	f.apps["argocd/"+turnA], f.apps["argocd/"+turnB] = turnApp(turnA, a), turnApp(turnB, b)
	s := NewWithAPI(f, testCfg(), "svc-1")
	s.AppLock = memLock()
	return f, s, func(id string) string { return digStr(f.apps["argocd/"+id], "spec", "source", "targetRevision") }
}

// A move to another chart whose control plane requests CPU goes to one cluster at a time: the next one is refused, with nothing
// written, until every API server of the one before is one of its new chart, or its time is over.
func TestChartTurn(t *testing.T) {
	ctx := context.Background()
	old := turnTCP("", "", 2, lookBefore, "Ready")
	for name, c := range map[string]struct {
		from, to string
		tcp      map[string]any
		age      time.Duration
		want     error
	}{
		"not synced yet":                          {"0.2.1", "0.3.1", old, 0, ErrChartTurn},
		"no control plane yet":                    {"0.2.1", "0.3.1", nil, 0, ErrChartTurn},
		"the spec is new, Ready is of before":     {"0.2.1", "0.3.1", turnTCP("0.3.1", "30m", 1, lookBefore, "Ready"), 0, ErrChartTurn},
		"Kamaji ended a pass it began before":     {"0.2.1", "0.3.1", turnTCP("0.3.1", "30m", 2, lookBefore, "Ready"), 0, ErrChartTurn},
		"new pods start":                          {"0.2.1", "0.3.1", turnTCP("0.3.1", "30m", 2, lookAfter, "Unknown"), 0, ErrChartTurn},
		"all new pods are Ready":                  {"0.2.1", "0.3.1", turnTCP("0.3.1", "30m", 2, lookAfter, "Ready"), 0, nil},
		"it never gets there":                     {"0.2.1", "0.3.1", turnTCP("0.3.1", "30m", 2, lookAfter, "Unknown"), chartTurnLimit + time.Minute, nil},
		"it had a request, not synced yet":        {"0.3.0", "0.3.1", turnTCP("", "30m", 2, lookAfter, "Ready"), 0, ErrChartTurn},
		"it had a request, new pods are Ready":    {"0.3.0", "0.3.1", turnTCP("0.3.1", "30m", 2, lookAfter, "Ready"), 0, nil},
		"a chart without the note, not synced":    {"0.2.1", "0.3.0", old, 0, ErrChartTurn},
		"a chart without the note, spec is new":   {"0.2.1", "0.3.0", turnTCP("", "30m", 1, lookBefore, "Ready"), 0, ErrChartTurn},
		"a chart without the note, all are Ready": {"0.2.1", "0.3.0", turnTCP("", "30m", 2, lookAfter, "Ready"), 0, nil},
	} {
		f, s, pin := turnRig(c.from, "0.2.1")
		f.tcps[turnTCPA] = turnTCP("", "", 2, lookBefore, "Ready")
		if err := s.SetChartVersion(ctx, turnA, c.to); err != nil || pin(turnA) != c.to {
			t.Fatalf("%s: the first: %v, on %s", name, err, pin(turnA))
		}
		notes := dig(f.apps["argocd/"+turnA], "metadata", "annotations").(map[string]any)
		at, seen, _ := strings.Cut(notes[AnnotationTurn].(string), "/")
		if _, err := time.Parse(time.RFC3339, at); err != nil || seen != lookBefore || notes[AnnotationDisplayName] != "shop" {
			t.Fatalf("%s: annotations %v", name, notes)
		}
		notes[AnnotationTurn] = time.Now().Add(-c.age).UTC().Format(time.RFC3339) + "/" + seen
		if f.tcps[turnTCPA] = c.tcp; c.tcp == nil {
			delete(f.tcps, turnTCPA)
		}
		err := s.SetChartVersion(ctx, turnB, "0.3.1")
		if want := map[bool]string{true: "0.3.1", false: "0.2.1"}[c.want == nil]; !errors.Is(err, c.want) || pin(turnB) != want {
			t.Errorf("%s: %v, the second on %s, want %v and %s", name, err, pin(turnB), c.want, want)
		}
		// Refused or not, no lock is left: a change that needs no turn goes through at once.
		if err := s.SetChartVersion(ctx, turnA, c.to); err != nil {
			t.Errorf("%s: the first again: %v", name, err)
		}
	}
}

// Which cluster still serves without a request is not told by the charts: a cluster pinned to 0.3.0 may never have been synced, and
// one that requests CPU restarts its API servers beside others that do not. Both orders wait for each other.
func TestChartTurnOnAMixedProvider(t *testing.T) {
	ctx := context.Background()
	for _, from := range [][2]string{{"0.2.1", "0.3.0"}, {"0.3.0", "0.2.1"}, {"0.3.0", "0.3.0"}} {
		_, s, pin := turnRig(from[0], from[1])
		if err := s.SetChartVersion(ctx, turnA, "0.3.1"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetChartVersion(ctx, turnB, "0.3.1"); !errors.Is(err, ErrChartTurn) || pin(turnB) != from[1] {
			t.Errorf("%v: the second: %v, on %s", from, err, pin(turnB))
		}
	}
	// A chart without requests waits for nobody, nor does an update that keeps the chart.
	_, s, pin := turnRig("0.2.1", "0.1.21")
	if err := errors.Join(s.SetChartVersion(ctx, turnA, "0.3.1"), s.SetChartVersion(ctx, turnB, "0.2.1"), s.SetChartVersion(ctx, turnB, "0.2.1")); err != nil || pin(turnB) != "0.2.1" {
		t.Errorf("to a chart without requests: %v, on %s", err, pin(turnB))
	}
}

// Who has its turn holds up neither itself nor the others once it is deleted or back on a chart without requests.
func TestChartTurnEnds(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]func(f *fakeAPI, s *Service) error{
		"deleted": func(f *fakeAPI, _ *Service) error {
			f.apps["argocd/"+turnA]["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-01T09:00:00Z"
			return nil
		},
		"moved back": func(_ *fakeAPI, s *Service) error { return s.SetChartVersion(ctx, turnA, "0.2.1") },
	} {
		f, s, pin := turnRig("0.2.1", "0.2.1")
		if err := s.SetChartVersion(ctx, turnA, "0.3.1"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetChartVersion(ctx, turnA, "0.3.2"); err != nil || pin(turnA) != "0.3.2" {
			t.Errorf("%s: a correction of the one that has its turn: %v, on %s", name, err, pin(turnA))
		}
		if err := s.SetChartVersion(ctx, turnB, "0.3.1"); !errors.Is(err, ErrChartTurn) {
			t.Fatalf("%s: before that: %v", name, err)
		}
		if err := errors.Join(end(f, s), s.SetChartVersion(ctx, turnB, "0.3.1")); err != nil || pin(turnB) != "0.3.1" {
			t.Errorf("%s: %v, the other on %s", name, err, pin(turnB))
		}
	}
}

func TestChartTurnTwoAtOnce(t *testing.T) {
	for range 20 {
		f, _, pin := turnRig("0.2.1", "0.2.1")
		s := NewWithAPI(&crossAPI{fakeAPI: f}, testCfg(), "svc-1")
		s.AppLock = memLock()
		var errs [2]error
		together(func() { errs[0] = s.SetChartVersion(context.Background(), turnA, "0.3.1") }, func() { errs[1] = s.SetChartVersion(context.Background(), turnB, "0.3.1") })
		if (errs[0] == nil) == (errs[1] == nil) || (pin(turnA) == "0.3.1") == (pin(turnB) == "0.3.1") {
			t.Fatalf("two at once: %v, on %s and %s", errs, pin(turnA), pin(turnB))
		}
	}
}
