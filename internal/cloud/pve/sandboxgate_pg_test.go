//go:build integration

package pve_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/cloud/syncjob"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// gateSite is a site whose two sandbox machines run fenced and open: its provider in PostgreSQL, the sandbox cluster's
// Nodes and Proxmox on fakes, and the gates and the fence pass of the sync over them.
type gateSite struct {
	t       *testing.T
	db      *pgdoc.DB
	id      string
	pve     *pve.SandboxFake
	job     *syncjob.Job
	sandbox *externalservice.ExternalService
	// onNodes runs once ahead of the next list of the Nodes, onPVE ahead of every call to Proxmox.
	onNodes atomic.Pointer[func()]
	onPVE   atomic.Pointer[func(method, path string)]
}

func newGateSite(t *testing.T, db *pgdoc.DB, id string) *gateSite {
	t.Helper()
	s := &gateSite{t: t, db: db, id: id, pve: pve.NewSandboxFake(t)}
	s.pve.Before(func(method, path string) {
		if fn := s.onPVE.Load(); fn != nil {
			(*fn)(method, path)
		}
	})
	s.pve.AddWorker(121, "w1", "BC:24:11:00:00:01")
	s.pve.AddWorker(122, "w2", "BC:24:11:00:00:02")
	var mu sync.Mutex
	taints := map[string][]any{}
	for _, name := range []string{"w1", "w2"} {
		taints[name] = []any{map[string]any{"key": pve.SandboxUnsecuredTaint, "value": "true", "effect": "NoSchedule"}}
	}
	kube := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/nodes" && r.Method == http.MethodGet {
			if fn := s.onNodes.Swap(nil); fn != nil {
				(*fn)()
			}
		}
		mu.Lock()
		defer mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/")
		switch {
		case r.URL.Path == "/api/v1/nodes" && r.Method == http.MethodGet:
			var items []any
			for name, ip := range map[string]string{"w1": "192.168.140.66", "w2": "192.168.140.67"} {
				items = append(items, map[string]any{"metadata": map[string]any{"name": name, "resourceVersion": "1", "creationTimestamp": "2026-01-01T00:00:00Z"},
					"spec": map[string]any{"taints": taints[name]}, "status": map[string]any{"addresses": []any{map[string]any{"type": "InternalIP", "address": ip}}}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodPatch && taints[name] != nil:
			var body struct {
				Spec struct {
					Taints []any `json:"taints"`
				} `json:"spec"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			taints[name] = append([]any{}, body.Spec.Taints...)
			_, _ = w.Write([]byte("{}"))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	}))
	t.Cleanup(kube.Close)
	kc, err := kamajik8s.BuildKubeconfig("sbx", kube.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: kube.Certificate().Raw}), "token")
	if err != nil {
		t.Fatal(err)
	}
	enc := textcrypt.New("test-key-0123456789abcdef0123456789")
	if err := db.C("externalService").Upsert(t.Context(), id, pgdoc.M{"_id": id, "name": id, "type": "CLOUD", "status": "PUBLIC", "secret": pgdoc.M{"sandboxKubeconfig": enc.Encrypt(kc)}, "config": pgdoc.M{
		"provider": "proxmox", "network": pgdoc.M{"cidrPool": "10.100.0.0/16", "sandboxCidrs": []string{"192.168.140.64/28"}},
		"sandbox": pgdoc.M{"pool": pve.SandboxPool, "nodes": []string{"192.168.140.64/28"}, "dns": []string{"192.168.140.1"}, "deny": []string{"192.168.140.0/24"},
			"mode": "separate", "bridge": "vmbr0", "vlan": 140, "platformInstallationId": "pi-1"}}}); err != nil {
		t.Fatal(err)
	}
	s.job = syncjob.New(nil, externalservice.NewService(externalservice.NewRepo(db), enc), nil, nil).
		WithProxmoxFactory(func(*externalservice.ExternalService) (*pve.Service, error) { return s.pve.Service, nil })
	s.sandbox = &externalservice.ExternalService{ID: "sbx", Config: map[string]any{"provider": "sandbox", "sandbox": map[string]any{"proxmoxServiceId": id}}, Secret: map[string]any{"kubeconfig": kc}}
	if err := s.job.FenceSandbox(t.Context(), id); err != nil {
		t.Fatalf("the two machines are not fenced: %v", err)
	}
	s.gate("two fenced machines", true)
	return s
}

func (s *gateSite) gate(what string, want bool) {
	s.t.Helper()
	for _, g := range s.job.SandboxReleaseGates(s.t.Context(), s.sandbox) {
		if g.Name == sandbox.GateFence {
			if g.OK != want {
				s.t.Errorf("%s: the fence gate says %v: %s", what, g.OK, g.Detail)
			}
			return
		}
	}
	s.t.Errorf("%s: no fence gate", what)
}

// openRegistry is what a platform run writes on the provider before its fence pass.
func (s *gateSite) openRegistry() {
	if _, err := s.db.C("externalService").SetByID(context.Background(), s.id, pgdoc.M{"config.sandbox.registry": pgdoc.M{"address": "192.168.140.250", "port": 443}}, nil); err != nil {
		s.t.Error(err)
	}
}

// The gate reads the settings, the machines and their groups one after the other, on one replica, while a run on another
// one opens the registry to the machines. A refusal is kept for a minute, in which nothing starts: so a mix of before and
// after is read once more, and only what does not fit then is refused.
func TestFenceGateReadsAMixAgain(t *testing.T) {
	db := pve.NewPG(t)

	t.Run("the settings of before, a machine of after", func(t *testing.T) {
		s := newGateSite(t, db, "svc-1")
		old := s.pve.Groups(121)[0]
		moved, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		var mu sync.Mutex
		first, once := "", sync.Once{}
		hold := func(method, path string) { // the pass stops ahead of its first write to the second machine
			parts := strings.Split(path, "/")
			if method == http.MethodGet || len(parts) < 5 || parts[3] != "qemu" {
				return
			}
			mu.Lock()
			if first == "" {
				first = parts[4]
			}
			second := first != parts[4]
			mu.Unlock()
			if second {
				once.Do(func() { close(moved) })
				<-release
			}
		}
		reached := false
		change := func() { // the gate has the provider of before in its hand
			reached = true
			s.onPVE.Store(&hold)
			s.openRegistry()
			go func() { done <- s.job.FenceSandbox(context.Background(), s.id) }()
			<-moved
		}
		s.onNodes.Store(&change)
		s.gate("one machine moved after the settings were read", true)
		if a, b := s.pve.Groups(121), s.pve.Groups(122); !reached || (len(a) == 1 && a[0] == old) == (len(b) == 1 && b[0] == old) {
			t.Fatalf("not one machine of two had moved (%v, %v, before %s): the test proves nothing", a, b, old)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		s.gate("both moved", true)
	})

	t.Run("a group swept after the machines were read", func(t *testing.T) {
		s := newGateSite(t, db, "svc-2")
		old := s.pve.Groups(121)[0]
		s.openRegistry()
		var once sync.Once
		reached := false
		sweep := func(method, path string) { // the groups' contents are read last
			if method == http.MethodGet && path == "/cluster/firewall/ipset" {
				once.Do(func() {
					reached = true
					s.onPVE.Store(nil)
					if err := s.job.FenceSandbox(context.Background(), s.id); err != nil {
						t.Error(err)
					}
					s.pve.Sweep(old)
				})
			}
		}
		arm := func() { s.onPVE.Store(&sweep) }
		s.onNodes.Store(&arm)
		s.gate("the group before went while the gate looked", true)
		if !reached {
			t.Fatal("the gate never read the groups: the test proves nothing")
		}
		// Settings that stay and a group that is not as they say: refused, however often it is read.
		s.pve.Sweep(s.pve.Groups(121)[0])
		s.gate("the current group is gone", false)
	})
}
