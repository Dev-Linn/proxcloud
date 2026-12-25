//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
)

// slowKube is a management cluster whose list of Applications one API replica gets late; an apply under a context that has
// ended is not sent, as the client does.
type slowKube struct {
	*offerKube
	listed, answer chan struct{}
}

func (k *slowKube) ListApplications(ctx context.Context, ns, sel string) ([]map[string]any, error) {
	apps, err := k.offerKube.ListApplications(ctx, ns, sel)
	if k.listed != nil {
		close(k.listed)
		<-k.answer
	}
	return apps, err
}

func (k *slowKube) ApplyApplication(ctx context.Context, app map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return k.offerKube.ApplyApplication(ctx, app)
}

// Two API replicas on one database. The first reads who has its turn, then can no longer extend the provider's lock and hangs. The
// second takes the lock over and moves its cluster. When the first wakes up it must not move its own beside it.
func TestChartTurnEndsWithItsLock(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	app := func(name string) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": name, "labels": map[string]any{
			kamaji.LabelManagedBy: kamaji.ManagedByValue, kamaji.LabelService: "k8s", kamaji.LabelProject: "p1"}},
			"spec": map[string]any{"source": map[string]any{"targetRevision": "0.2.1", "helm": map[string]any{"valuesObject": map[string]any{}}}}}
	}
	kube := &offerKube{apps: map[string]map[string]any{"pc-c-a": app("pc-c-a"), "pc-c-b": app("pc-c-b")}}
	replica := func(k kamaji.K8sAPI) *kamaji.Service {
		s, l := kamaji.NewWithAPI(k, kamaji.Config{ChartVersion: "0.3.1"}, "k8s"), lock.New(db)
		s.AppLock = func(ctx context.Context, name string, _, wait time.Duration) (context.Context, func(), bool, error) {
			return l.HoldWork(ctx, name, 600*time.Millisecond, wait)
		}
		return s
	}
	// An extend keeps the time of the acquisition, a take-over does not.
	if ok, err := lock.New(db).Lock(ctx, "makes-the-table", time.Second, time.Now().UTC()); err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	for _, sql := range []string{
		`CREATE FUNCTION no_extend() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		   IF NEW.id = 'k8s-chart-turn-k8s' AND NEW.doc->>'lockedAt' = OLD.doc->>'lockedAt' THEN RAISE EXCEPTION 'away'; END IF; RETURN NEW; END $$`,
		`CREATE TRIGGER no_extend BEFORE UPDATE ON "shedLock" FOR EACH ROW EXECUTE FUNCTION no_extend()`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}

	slow := &slowKube{offerKube: kube, listed: make(chan struct{}), answer: make(chan struct{})}
	first := make(chan error, 1)
	go func() { first <- replica(slow).SetChartVersion(ctx, "pc-c-a", "0.3.1") }()
	<-slow.listed
	if err := replica(&slowKube{offerKube: kube}).SetChartVersion(ctx, "pc-c-b", "0.3.1"); err != nil {
		t.Fatalf("the second replica: %v", err)
	}
	close(slow.answer)
	if err, applied := <-first, kube.appliedNow(); !errors.Is(err, context.Canceled) || applied != "pc-c-b" {
		t.Errorf("the first replica, whose lock is gone: %v; applied %s, want pc-c-b alone", err, applied)
	}
}
