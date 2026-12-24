//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/syncjob"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveincident"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// silentPVE takes connections and never answers; asked are the paths it was asked for.
type silentPVE struct {
	url   string
	mu    sync.Mutex
	asked []string
}

func newSilentPVE(t *testing.T) *silentPVE {
	s, stop := &silentPVE{}, make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked = append(s.asked, strings.TrimPrefix(r.URL.Path, "/api2/json"))
		s.mu.Unlock()
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(stop); srv.Close() })
	s.url = srv.URL
	return s
}

func (s *silentPVE) take() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	asked := s.asked
	s.asked = nil
	return strings.Join(asked, " ")
}

// deadBeside is meterSite's healthy cluster svc-x with projects on it, and svc-dead, a cluster that never answers, which
// each project is attached to first.
func deadBeside(t *testing.T, projects int, healthy func(url string) []string) (*meterSite, *silentPVE, *syncjob.Job) {
	t.Helper()
	at := time.Now().UTC().Add(-time.Hour)
	var vms []*meterVM
	for i := range projects {
		vms = append(vms, &meterVM{id: 101 + i, node: "n1", status: "running"})
	}
	s := newMeterSite(t, at, vms...)
	dead := newSilentPVE(t)
	mustInsert(t, s.db, "externalService", pgdoc.M{"_id": "svc-dead", "name": "a dead cluster", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, // first by name
		"config": pgdoc.M{"provider": "proxmox", "region": "d"}})
	for _, vm := range vms {
		s.set("project", vm.project, pgdoc.M{"services": []any{pgdoc.M{"serviceId": "svc-dead"}, pgdoc.M{"serviceId": "svc-x"}}})
	}
	if _, err := s.cloud.Insert(t.Context(), &cloud.CloudResource{ExternalID: "101", ServiceID: "svc-dead", ProjectID: vms[0].project, Region: "d", Type: cloud.TypeServer,
		CreatedAt: &at, UpdatedAt: &at, Data: map[string]any{"server": map[string]any{"name": "kept"}}}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch { // what the full sync reads on top of the sampler
		case strings.HasSuffix(r.URL.Path, "/status/current"):
			_, _ = w.Write([]byte(`{"data":{"status":"running","qmpstatus":"running"}}`))
		case strings.Contains(r.URL.Path, "/cluster/ha/") || strings.HasSuffix(r.URL.Path, "/replication"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		case strings.HasSuffix(r.URL.Path, "/snapshot"):
			_, _ = w.Write([]byte(`{"data":[{"name":"current"}]}`))
		default:
			s.pve(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	urls := map[string][]string{"svc-dead": {dead.url}, "svc-x": healthy(srv.URL)}
	job := syncjob.New(project.NewRepo(s.db), externalservice.NewService(externalservice.NewRepo(s.db), textcrypt.New("dev-key")), s.cloud, nil).
		WithProxmoxFactory(func(es *externalservice.ExternalService) (*pve.Service, error) {
			c, err := pve.New(pve.Config{APIURL: urls[es.ID][0], APIURLs: urls[es.ID][1:], TokenID: "t@pve!t", Secret: "s", TimeoutSeconds: 2})
			return &pve.Service{C: c, ServiceID: es.ID, PoolPrefix: "pc-"}, err
		})
	return s, dead, job
}

// serverName is the name on a provider's row of a server; the rows start without one.
func (s *meterSite) serverName(provider string, vmid int) string {
	s.t.Helper()
	r, err := s.cloud.FindByServiceIDAndExternalID(context.Background(), provider, fmt.Sprint(vmid))
	if err != nil || r == nil {
		s.t.Fatalf("row %s/%d: %v %v", provider, vmid, r, err)
	}
	server, _ := r.Data["server"].(map[string]any)
	name, _ := server["name"].(string)
	return name
}

// Fifty projects are on a cluster that never answers and on a healthy one. The run waits for the dead one once and not
// once for each project, so it gets to every project of the healthy one; the rows of the dead one stay.
func TestADeadClusterDoesNotHoldUpTheSync(t *testing.T) {
	const projects = 50
	s, dead, job := deadBeside(t, projects, func(url string) []string { return []string{url} })
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	if _, err := job.Run(ctx); err != nil {
		t.Errorf("the run: %v", err)
	}
	fresh := 0
	for i := range projects {
		if s.serverName("svc-x", 101+i) != "" {
			fresh++
		}
	}
	if fresh != projects {
		t.Errorf("%d of %d servers of the healthy cluster are fresh", fresh, projects)
	}
	if got := dead.take(); got != "/version" {
		t.Errorf("the dead cluster was asked for %q, want /version once", got)
	}
	if got := s.serverName("svc-dead", 101); got != "kept" {
		t.Errorf("the row of the dead cluster: %q", got)
	}
	// It is asked again at the next run: nothing is remembered.
	if err := job.SyncOne(t.Context(), s.vms[0].project, "svc-dead"); err != nil || dead.take() != "/version" {
		t.Errorf("the next run did not ask it again (%v)", err)
	}
}

// The one project is on the dead cluster first, and its time limit is shorter than the wait for that cluster. The wait is
// the run's: the healthy cluster is synced at every run.
func TestTheWaitForADeadClusterIsNotTheProjects(t *testing.T) {
	s, dead, job := deadBeside(t, 1, func(url string) []string { return []string{url} })
	job.WithProjectTimeout(1500 * time.Millisecond)
	for run := range 3 {
		if _, err := job.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := s.serverName("svc-x", 101); got == "" || got == "stale" {
			t.Errorf("run %d: the server of the healthy cluster is %q, not fresh", run, got)
		}
		if got := dead.take(); got != "/version" {
			t.Errorf("run %d: the dead cluster was asked for %q, want /version once", run, got)
		}
		row, err := s.cloud.FindByServiceIDAndExternalID(t.Context(), "svc-x", "101")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.C("cloudResource").SetByID(t.Context(), row.ID, pgdoc.M{"data.server.name": "stale"}, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// A cluster whose first address is dead and whose second works is no dead cluster.
func TestAClusterWithOneDeadAddressIsSynced(t *testing.T) {
	gone := newSilentPVE(t)
	s, _, job := deadBeside(t, 2, func(url string) []string { return []string{gone.url, url} })
	if _, err := job.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.serverName("svc-x", 101) == "" || s.serverName("svc-x", 102) == "" {
		t.Error("the cluster was skipped")
	}
}

// The sampler asks a dead cluster one thing, records the failure and goes on to the next provider. A cluster that answers
// /version with a refusal, as the healthy one here does (404), is not dead.
func TestTheSamplerWaitsOnceForADeadCluster(t *testing.T) {
	s, dead, job := deadBeside(t, 2, func(url string) []string { return []string{url} })
	seen := &wireRecorder{}
	job.WithPVEIncidents(seen)
	if _, err := job.RunPVEState(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The operator is told that the provider is unreachable, not that the token lost its rights.
	found := false
	for _, x := range seen.snapshots {
		if x.Capture.ProviderID == "svc-dead" {
			found = x.Trust == pveincident.SourceTrust{Provider: pveincident.Unreachable, Nodes: pveincident.Unreachable, VMs: pveincident.Untrusted, Protection: pveincident.Untrusted}
		} else if x.Trust.Provider == pveincident.Unreachable {
			t.Errorf("%s is recorded as unreachable", x.Capture.ProviderID)
		}
	}
	if !found {
		t.Errorf("the dead cluster is not recorded as unreachable: %+v", seen.snapshots)
	}
	if got := dead.take(); got != "/version" {
		t.Errorf("the dead cluster was asked for %q, want /version once", got)
	}
	for service, want := range map[string]bool{"svc-x": true, "svc-dead": true} { // the clock of a provider starts at its first sample, good or not
		if m, err := s.cloud.MeterState(t.Context(), service); err != nil || (m != nil && m.LastOKAt != nil) != want {
			t.Errorf("%s: %+v %v", service, m, err)
		}
	}
	if s.serverName("svc-x", 102) == "" {
		t.Error("the healthy cluster was not sampled")
	}
}
