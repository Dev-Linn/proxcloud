//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// failedStartCluster is a sandbox cluster on which no sandbox turns Ready while its create waits. The wait reads the
// Sandbox with at most the startup budget (1 s here) left; a read with more left after it is the cleanup's.
// goneInWait deletes the Sandbox at the wait's first read, readyAfterWait turns its pod Ready at the first read after
// the wait, deleteFails fails that many deletes as an unreachable cluster.
type failedStartCluster struct {
	*sbxCluster
	goneInWait, readyAfterWait bool
	deleteFails                int

	muF            sync.Mutex
	id             string
	waited, turned bool
	deletes        int
}

func (c *failedStartCluster) GetCR(ctx context.Context, g, v, p, ns, name string) (map[string]any, error) {
	if p == sandbox.CRPlural {
		dl, ok := ctx.Deadline()
		inWait := ok && time.Until(dl) < 5*time.Second
		c.muF.Lock()
		c.id = name
		switch {
		case inWait && !c.waited:
			c.waited = true
			if c.goneInWait {
				_ = c.sbxCluster.DeleteCR(ctx, g, v, p, ns, name)
			}
		case !inWait && c.waited && c.readyAfterWait && !c.turned:
			c.turned = true
			c.sbxCluster.ready(ns, name, time.Now())
		}
		c.muF.Unlock()
	}
	return c.sbxCluster.GetCR(ctx, g, v, p, ns, name)
}

func (c *failedStartCluster) DeleteCR(ctx context.Context, g, v, p, ns, name string) error {
	if p == sandbox.CRPlural {
		c.muF.Lock()
		c.deletes++
		fail := c.deletes <= c.deleteFails
		c.muF.Unlock()
		if fail {
			return fmt.Errorf("%w: dial tcp 192.0.2.1:6443: i/o timeout", kamajik8s.ErrUnreachable)
		}
	}
	return c.sbxCluster.DeleteCR(ctx, g, v, p, ns, name)
}

func (c *failedStartCluster) state() (id string, turned bool, deletes int) {
	c.muF.Lock()
	defer c.muF.Unlock()
	return c.id, c.turned, c.deletes
}

const failedStartNativeCreate = `{"type":"SANDBOX","data":{"template":"base","timeoutSeconds":600}}`

// newFailedStartFixture is the E2B fixture (both creates on PostgreSQL) on c, with a startup budget of 1 s.
func newFailedStartFixture(t *testing.T, c *failedStartCluster) (*sbxFixture, string) {
	t.Helper()
	f, key, _ := newE2BFixture(t, gatesHold)
	f.cluster.autoReady = false
	c.sbxCluster = f.cluster
	if _, err := f.db.C("externalService").SetByID(context.Background(), "sbx", pgdoc.M{"config.sandbox.startup": pgdoc.M{"totalSeconds": 1, "schedulingSeconds": 1, "pullSeconds": 1, "runtimeSeconds": 1}}, nil); err != nil {
		t.Fatal(err)
	}
	f.h.SetSandbox(func(es *externalservice.ExternalService) (*sandbox.Service, error) {
		return sandbox.NewWithAPI(c, es.SandboxConfig(), es.ID), nil
	})
	return f, key
}

// The delete after a failed start is tried again (#721): one try that cannot reach the cluster no longer leaves the
// sandbox and its PENDING row behind.
func TestFailedStartDeleteIsTriedAgain(t *testing.T) {
	c := &failedStartCluster{deleteFails: 1}
	f, _ := newFailedStartFixture(t, c)
	code, body := f.do(sbxA, http.MethodPost, "/project/pa/cloud", failedStartNativeCreate)
	id, _, deletes := c.state()
	row, err := f.rows.FindByServiceIDAndExternalID(context.Background(), "sbx", id)
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusServiceUnavailable || deletes != 2 || c.count() != 0 || row != nil {
		t.Fatalf("answered %d %s; deletes tried %d, %d sandbox(es) left, row %v", code, body, deletes, c.count(), row)
	}
}

// Both creates give one answer for a sandbox that goes while it starts (#721): the native create answered 404
// "sandbox not found", the SDK-compatible one 503 with the phase.
func TestBothCreatesAnswerOneWayWhenTheSandboxGoesWhileItStarts(t *testing.T) {
	const want = "sandbox startup control-plane: sandbox disappeared during startup"
	for _, route := range []string{"native", "sdk"} {
		t.Run(route, func(t *testing.T) {
			c := &failedStartCluster{goneInWait: true}
			f, key := newFailedStartFixture(t, c)
			var code int
			var body string
			if route == "native" {
				code, body = f.do(sbxA, http.MethodPost, "/project/pa/cloud", failedStartNativeCreate)
			} else {
				code, body = f.e2b(key, http.MethodPost, "/sandboxes", `{"templateID":"base","timeout":300}`)
			}
			if code != http.StatusServiceUnavailable || !strings.Contains(body, want) {
				t.Fatalf("%s create answered %d %s", route, code, body)
			}
		})
	}
}

// A failed create whose pod turns Ready before the cleanup's read is not billed (#721): it was left DELETED with
// runningSince, one billed minute.
func TestFailedCreateIsNotBilledWhenItsPodTurnsReadyAtTheCleanup(t *testing.T) {
	c := &failedStartCluster{readyAfterWait: true}
	f, _ := newFailedStartFixture(t, c)
	code, body := f.do(sbxA, http.MethodPost, "/project/pa/cloud", failedStartNativeCreate)
	id, turned, _ := c.state()
	row, err := f.rows.FindByServiceIDAndExternalID(context.Background(), "sbx", id)
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusServiceUnavailable || !turned || c.count() != 0 {
		t.Fatalf("answered %d %s; pod turned Ready %v, %d sandbox(es) left", code, body, turned, c.count())
	}
	if row != nil {
		t.Fatalf("the failed create's row stays, the charge bills it: %v", row.Data)
	}
	if brs := f.archivedBill(); len(brs) != 0 {
		t.Fatalf("the failed create is billed: %d item(s)", len(brs))
	}
}

// growingCluster answers a sandbox's pod as the controller makes it, on no node.
type growingCluster struct{ *failedStartCluster }

func (c growingCluster) GetCore(ctx context.Context, plural, ns, name string) (map[string]any, error) {
	if plural != "pods" {
		return c.sbxCluster.GetCore(ctx, plural, ns, name)
	}
	cr, err := c.sbxCluster.GetCR(ctx, sandbox.CRGroup, sandbox.CRVersion, sandbox.CRPlural, ns, name)
	if cr == nil || err != nil {
		return nil, err
	}
	tpl, _ := cr["spec"].(map[string]any)["podTemplate"].(map[string]any)
	return map[string]any{"metadata": tpl["metadata"], "spec": map[string]any{}, "status": map[string]any{"phase": "Pending"}}, nil
}

// On machines that autoscale, a create with no room waits as a pod, which is what the autoscaler adds a machine for,
// and says so when its time is up; nothing of it stays. At the group's maximum it is refused at once, as without.
func TestCreateOnAutoscalingMachinesWaitsForOne(t *testing.T) {
	c := &failedStartCluster{}
	f, key := newFailedStartFixture(t, c)
	f.h.SetSandbox(func(es *externalservice.ExternalService) (*sandbox.Service, error) {
		return sandbox.NewWithAPI(growingCluster{c}, es.SandboxConfig(), es.ID), nil
	})
	f.cluster.mu.Lock()
	f.cluster.nodes = []map[string]any{{"metadata": map[string]any{"name": "one"}, "spec": map[string]any{"unschedulable": true}, "status": map[string]any{
		"allocatable": map[string]any{"cpu": "2", "memory": "2Gi"}, "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}}}
	f.cluster.mu.Unlock()
	mustInsert(t, f.db, "externalService", pgdoc.M{"_id": "pve-sbx", "name": "pve-sbx", "type": externalservice.TypeCloud, "status": externalservice.StatusPrivate,
		"config": pgdoc.M{"provider": "proxmox", "sandbox": pgdoc.M{"pool": "proxcloud-sbx", "maxMachines": 2}}})
	set := func(id, path string, v any) {
		t.Helper()
		if _, err := f.db.C("externalService").SetByID(context.Background(), id, pgdoc.M{path: v}, nil); err != nil {
			t.Fatal(err)
		}
	}
	set("sbx", "config.sandbox.proxmoxServiceId", "pve-sbx")
	const want = "sandbox startup scheduling: no sandbox machine has room yet; one more was asked for and can take up to 45 minutes to open. Try again later"
	creates := map[string]func() (int, string){
		"native": func() (int, string) { return f.do(sbxA, http.MethodPost, "/project/pa/cloud", failedStartNativeCreate) },
		"sdk": func() (int, string) {
			return f.e2b(key, http.MethodPost, "/sandboxes", `{"templateID":"base","timeout":300}`)
		},
	}
	for route, create := range creates {
		if code, body := create(); code != http.StatusServiceUnavailable || !strings.Contains(body, want) || c.count() != 0 || len(f.archivedBill()) != 0 {
			t.Errorf("%s below the maximum: %d %s, %d sandbox(es) left", route, code, body, c.count())
		}
	}
	set("pve-sbx", "config.sandbox.maxMachines", 1)
	for route, create := range creates {
		if code, body := create(); code != http.StatusConflict || !strings.Contains(body, "not enough free capacity") {
			t.Errorf("%s at the maximum: %d %s", route, code, body)
		}
	}
}
