//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/syncjob"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// meterVM is one project's only VM on the fake cluster.
type meterVM struct {
	id                 int
	node, status, lock string
	project, profile   string
	uuid               string // "" = the one its row has
}

// meterSite is a Proxmox provider with one project, profile and one-vCPU server for each VM, metered by the sampler
// and charged by the hourly pass (1.00 per vCPU hour), both on the test's clock.
type meterSite struct {
	*unratedFixture
	vms  []*meterVM
	down string // the node that is offline
	mute bool   // the VM list does not answer
	read func() // called at each read of the VM list
	job  *syncjob.Job
}

func meterUUID(id int) string { return fmt.Sprintf("00000000-0000-4000-8000-000000000%d", id) }

func newMeterSite(t *testing.T, created time.Time, vms ...*meterVM) *meterSite {
	s := &meterSite{unratedFixture: newUnratedFixture(t, nil), vms: vms}
	srv := httptest.NewServer(http.HandlerFunc(s.pve))
	t.Cleanup(srv.Close)
	for resource, attribute := range map[string]string{"volume": "size", "server_snapshot": "size_gb"} { // 1.00 per GiB hour
		mustInsert(t, s.db, "pricePlanRule", pricing.PricePlanRule{ID: resource + "-hour", PricePlanID: "pp", TimeUnit: pricing.TimeUnitHour, ResourceType: resource,
			Prices: []pricing.PricePlanRulePrice{{AttributeName: attribute, Tiers: []pricing.PriceTier{{Value: dptr("1")}}}}})
	}
	s.set("externalService", "svc-x", pgdoc.M{"status": "PUBLIC", "config": pgdoc.M{"provider": "proxmox", "apiUrl": srv.URL, "region": "r"}})
	for _, vm := range vms {
		vm.profile = s.profile(billing.StatusActive)
		vm.project = fmt.Sprintf("p%d", vm.id)
		mustInsert(t, s.db, "project", pgdoc.M{"_id": vm.project, "name": fmt.Sprintf("project %d", vm.id), "status": project.StatusEnabled,
			"billingProfileId": vm.profile, "memberships": []any{}, "services": []any{pgdoc.M{"serviceId": "svc-x"}}})
		if _, err := s.cloud.Insert(context.Background(), &cloud.CloudResource{
			ExternalID: fmt.Sprint(vm.id), ServiceID: "svc-x", ProjectID: vm.project, Region: "r", Type: cloud.TypeServer, CreatedAt: &created, UpdatedAt: &created,
			Data: map[string]any{"pveUUID": meterUUID(vm.id), "server": map[string]any{"status": pve.MapVMStatus(vm.status, ""), "flavor": map[string]any{"vcpus": 1}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	c, err := pve.New(pve.Config{APIURL: srv.URL, TokenID: "fixture@pve!portal", Secret: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	s.job = syncjob.New(project.NewRepo(s.db), externalservice.NewService(externalservice.NewRepo(s.db), textcrypt.New("dev-key")), s.cloud, nil).
		WithProxmoxFactory(func(es *externalservice.ExternalService) (*pve.Service, error) {
			return &pve.Service{C: c, ServiceID: es.ID, PoolPrefix: "pc-"}, nil
		}).WithAudit(audit.NewService(audit.NewRepo(s.db), nil)).WithNow(func() time.Time { return s.now })
	return s
}

func (s *meterSite) pve(w http.ResponseWriter, r *http.Request) {
	write := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	if path == "/nodes" || path == "/cluster/resources" && r.URL.Query().Get("type") == "node" {
		var nodes []any
		for _, n := range []string{"n1", "n2"} {
			status := "online"
			if n == s.down {
				status = "offline"
			}
			nodes = append(nodes, map[string]any{"type": "node", "node": n, "status": status})
		}
		write(nodes)
		return
	}
	if path == "/access/permissions" {
		write(map[string]any{r.URL.Query().Get("path"): map[string]int{"VM.Audit": 1, "Sys.Audit": 1}})
		return
	}
	if path == "/cluster/status" {
		write([]any{map[string]any{"type": "cluster", "quorate": 1}, map[string]any{"type": "node", "name": "n1", "online": 1}, map[string]any{"type": "node", "name": "n2", "online": 1}})
		return
	}
	if s.read != nil && path == "/cluster/resources" {
		s.read()
	}
	page := []any{}
	for _, vm := range s.vms {
		row := map[string]any{"id": fmt.Sprintf("qemu/%d", vm.id), "type": "qemu", "vmid": vm.id, "node": vm.node, "pool": "pc-" + vm.project,
			"name": fmt.Sprintf("vm-%d", vm.id), "status": vm.status, "maxcpu": 1, "maxmem": 1 << 30, "maxdisk": 8 << 30}
		cfg := map[string]any{"name": row["name"], "smbios1": "uuid=" + meterUUID(vm.id), "scsi0": fmt.Sprintf("z:vm-%d-disk-0,size=8G", vm.id)}
		if vm.uuid != "" {
			cfg["smbios1"], cfg["meta"] = "uuid="+vm.uuid, "creation-qemu=9.0.2,ctime=9"
		}
		if vm.lock != "" {
			row["lock"], cfg["lock"] = vm.lock, vm.lock
		}
		page = append(page, row)
		switch at := fmt.Sprintf("/nodes/%s/qemu/%d/", vm.node, vm.id); path {
		case "/pools/pc-" + vm.project:
			write(map[string]any{"poolid": row["pool"], "members": []any{row}})
			return
		case at + "config":
			write(cfg)
			return
		case at + "pending":
			write([]any{})
			return
		}
	}
	if path != "/cluster/resources" || s.mute {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	write(page)
}

func (s *meterSite) sample(at time.Time) {
	s.t.Helper()
	s.now = at
	if _, err := s.job.RunPVEState(context.Background()); err != nil {
		s.t.Fatal(err)
	}
}

// run samples every 10 minutes from `from` to `to`, both included, and charges on each full hour after its sample.
func (s *meterSite) run(from, to time.Time) {
	s.t.Helper()
	for at := from; !at.After(to); at = at.Add(10 * time.Minute) {
		s.sample(at)
		if at.Minute() == 0 {
			s.hourly(at)
		}
	}
}

// audits waits for the asynchronous audit rows of the provider, "ACTION project lastOkAt", sorted.
func (s *meterSite) audits(want ...string) {
	s.t.Helper()
	var got []string
	for range 100 {
		var evs []audit.AuditEvent
		if err := s.db.C("auditEvent").Find(context.Background(), pgdoc.M{"resourceId": "svc-x"}, &evs); err != nil {
			s.t.Fatal(err)
		}
		got = nil
		for _, ev := range evs {
			got = append(got, fmt.Sprintf("%s %v %v", ev.Action, ev.ResourceMetadata["projectId"], ev.ResourceMetadata["lastOkAt"]))
		}
		slices.Sort(got)
		if len(got) >= len(want) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		s.t.Fatalf("audit:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// One VM that cannot be proved (locked by a migration) and one offline node, for hours: only their projects wait. Each
// is billed at its last known state for 30 minutes, then its hours are written off, and when it is proved again it is
// billed from there and not for the gap. The other projects are billed throughout, one of them with its stopped VM
// under a backup. Before, either of the two stopped the billing of all four.
func TestUnprovedProjectWaitsAlone(t *testing.T) {
	locked, fine, offline, backup := &meterVM{id: 101, node: "n1", status: "running"}, &meterVM{id: 102, node: "n1", status: "running"},
		&meterVM{id: 103, node: "n2", status: "running"}, &meterVM{id: 104, node: "n1", status: "stopped"}
	s := newMeterSite(t, oct(10, 10, 0), locked, fine, offline, backup)
	s.run(oct(10, 10, 0), oct(10, 10, 40))

	locked.lock, s.down = "migrate", "n2"
	backup.lock, backup.status = "backup", "prelaunch"
	s.run(oct(10, 10, 50), oct(10, 11, 0))
	for _, vm := range s.vms { // unproved for 20 minutes: the last known state is billed
		s.wantBilled("11:00 "+vm.project, vm.profile, s.now, "1")
	}
	s.audits()

	s.run(oct(10, 11, 10), oct(10, 13, 20))
	for vm, want := range map[*meterVM]string{locked: "1", offline: "1", fine: "3", backup: "3"} {
		s.wantBilled("13:20 "+vm.project, vm.profile, s.now, want)
	}
	s.audits("METERING_STALE p101 2026-10-10T10:40:00Z", "METERING_STALE p103 2026-10-10T10:40:00Z")
	rows, err := s.cloud.FindByServiceProjectAndType(context.Background(), "svc-x", backup.project, cloud.TypeServer)
	if err != nil || len(rows) != 1 || rows[0].Data["server"].(map[string]any)["status"] != "SHUTOFF" {
		t.Fatalf("a stopped server under a backup: %v %+v", err, rows)
	}

	// The operator's page of the provider names both, with the cause.
	mustInsert(t, s.db, "adminPermission", pgdoc.M{"_id": "admin-sub", "role": "ADMIN"})
	h := admin.NewHandler(admin.NewRepo(s.db), nil, nil, nil, nil, nil, s.cloud, nil, nil, nil, "", "", "")
	router := chi.NewRouter()
	h.Routes(router)
	provider := func() (waits []map[string]any) {
		req := httptest.NewRequest("GET", "/admin/service/svc-x", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub"})))
		var out struct {
			Data struct {
				MeteringWaits []map[string]any `json:"meteringWaits"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
			t.Fatalf("%d %v %s", w.Code, err, w.Body)
		}
		return out.Data.MeteringWaits
	}
	waits := provider()
	if len(waits) != 2 || waits[0]["projectId"] != "p101" || waits[0]["project"] != "project 101" || waits[0]["lastOkAt"] != "2026-10-10T10:40:00Z" ||
		waits[0]["billingStopped"] != true || waits[0]["reason"] != "VM 101 is locked (migrate)" ||
		waits[1]["projectId"] != "p103" || waits[1]["reason"] != "node n2 of VM 103 is not online" {
		t.Fatalf("waiting projects: %v", waits)
	}

	locked.lock, s.down, backup.lock, backup.status = "", "", "", "stopped"
	s.run(oct(10, 13, 30), oct(10, 15, 0))
	s.hourly(oct(10, 15, 0)) // the same pass again
	for vm, want := range map[*meterVM]string{locked: "3", offline: "3", fine: "5", backup: "5"} {
		s.wantBilled("15:00 "+vm.project, vm.profile, s.now, want)
	}
	s.audits("METERING_RECOVERED p101 2026-10-10T10:40:00Z", "METERING_RECOVERED p103 2026-10-10T10:40:00Z",
		"METERING_STALE p101 2026-10-10T10:40:00Z", "METERING_STALE p103 2026-10-10T10:40:00Z")
	if waits = provider(); len(waits) != 0 {
		t.Fatalf("still waiting: %v", waits)
	}
}

// A pass that proves no project at all is a failed sample of the provider: one alert for it, none for each project.
// When one project is back, the other goes on waiting with the time it was last proved, and is not billed from the
// provider's fresh heartbeat. A project disabled while it waits keeps that too: its last hour was not observed.
func TestNoProjectProvedIsTheProvidersOutage(t *testing.T) {
	a, b := &meterVM{id: 101, node: "n2", status: "running"}, &meterVM{id: 102, node: "n2", status: "running"}
	s := newMeterSite(t, oct(10, 10, 0), a, b)
	s.run(oct(10, 10, 0), oct(10, 10, 0))
	s.down = "n2"
	s.run(oct(10, 10, 10), oct(10, 12, 0))
	s.audits("METERING_STALE <nil> <nil>")

	s.down, a.lock = "", "restore"
	s.run(oct(10, 12, 10), oct(10, 12, 40))
	s.audits("METERING_RECOVERED <nil> <nil>", "METERING_STALE <nil> <nil>", "METERING_STALE p101 2026-10-10T10:00:00Z")

	s.set("project", a.project, pgdoc.M{"status": project.StatusDisabled, "billingStoppedAt": oct(10, 12, 45)})
	s.run(oct(10, 12, 50), oct(10, 14, 0))
	s.wantBilled("the project that was never proved again", a.profile, s.now, "0")
	s.wantBilled("the other", b.profile, s.now, "2") // 12-13 and 13-14
	st, err := s.cloud.MeterState(context.Background(), "svc-x")
	if err != nil || !st.LastOKAt.Equal(s.now) || !st.Unproved[a.project].LastOKAt.Equal(oct(10, 10, 0)) {
		t.Fatalf("state: %v %+v", err, st)
	}
}

// A project that already waited when the provider was last sampled well goes stale before the provider does: its lost
// hour is announced for it, also when the failed passes after that prove no project or get no VM list, or when it was
// disabled meanwhile. The provider is back before its own 30 minutes are over, and the other project loses nothing.
func TestWaitBeforeTheProvidersOutageIsAnnounced(t *testing.T) {
	for _, outage := range []string{"no project proved", "no VM list", "disabled"} {
		t.Run(outage, func(t *testing.T) {
			a, b := &meterVM{id: 101, node: "n1", status: "running"}, &meterVM{id: 102, node: "n1", status: "running"}
			s := newMeterSite(t, oct(10, 10, 0), a, b)
			s.run(oct(10, 10, 0), oct(10, 10, 10))
			a.lock = "migrate"
			s.run(oct(10, 10, 20), oct(10, 10, 40))
			s.audits()

			want := []string{"METERING_RECOVERED p101 2026-10-10T10:10:00Z", "METERING_STALE p101 2026-10-10T10:10:00Z"}
			switch outage {
			case "no project proved":
				b.lock = "migrate"
			case "no VM list":
				s.mute = true
			case "disabled": // it is not sampled any more, so nothing says that it recovered
				s.set("project", a.project, pgdoc.M{"status": project.StatusDisabled, "billingStoppedAt": oct(10, 10, 45)})
				want = want[1:]
			}
			s.run(oct(10, 10, 50), oct(10, 11, 0))
			s.audits("METERING_STALE p101 2026-10-10T10:10:00Z")
			a.lock, b.lock, s.mute = "", "", false
			s.run(oct(10, 11, 10), oct(10, 11, 20))
			s.wantBilled("the project that waited", a.profile, s.now, "0")
			s.wantBilled("the other", b.profile, s.now, "1")
			s.audits(want...)
		})
	}
}

// Another VM took the number of a customer's server: under a backup's lock as without one, the old server's last hour and
// its 8 GiB disk's are billed and nothing of them after, though the other VM has a disk of the same name and the full sync
// reads no locked VM.
func TestDiskOfAReplacedServerIsNotBilled(t *testing.T) {
	for _, lock := range []string{"", "backup"} {
		t.Run(fmt.Sprintf("lock %q", lock), func(t *testing.T) {
			ctx := context.Background()
			created := oct(10, 10, 0)
			vm := &meterVM{id: 101, node: "n1", status: "running"}
			s := newMeterSite(t, created, vm)
			if _, err := s.cloud.Insert(ctx, &cloud.CloudResource{
				ExternalID: "z:vm-101-disk-0", ServiceID: "svc-x", ProjectID: vm.project, Region: "r", Type: cloud.TypeVolume, CreatedAt: &created, UpdatedAt: &created,
				Data: map[string]any{"volume": map[string]any{"size": 8, "vmid": 101, "pveUUID": meterUUID(101)}},
			}); err != nil {
				t.Fatal(err)
			}
			s.run(created, oct(10, 10, 50))
			vm.uuid, vm.lock = meterUUID(999), lock
			s.run(oct(10, 11, 0), oct(10, 13, 0))
			s.wantBilled("the old server and its disk until 11:00, the new server from then", vm.profile, s.now, "11")
			if rows, err := s.cloud.FindByServiceProjectAndType(ctx, "svc-x", vm.project, cloud.TypeVolume); err != nil || len(rows) != 0 {
				t.Fatalf("%v %+v", err, rows)
			}
		})
	}
}

// A project that stops is judged at its stop, whenever the pass that closes its last hour runs and whatever the provider
// says by then: it is not sampled any more, so nothing proves it later.
func TestProjectThatStopsIsJudgedAtItsStop(t *testing.T) {
	stop := func(s *meterSite, vm *meterVM, at time.Time) {
		s.set("project", vm.project, pgdoc.M{"status": project.StatusDisabled, "billingStoppedAt": at})
	}
	for _, tt := range []struct {
		name string
		run  func(s *meterSite, a *meterVM)
		a, b string // billed at 12:00
	}{
		{"within 30 minutes of its last proof, never proved again", func(s *meterSite, a *meterVM) {
			a.lock = "migrate"
			s.run(oct(10, 10, 20), oct(10, 10, 20))
			stop(s, a, oct(10, 10, 25))
			s.run(oct(10, 10, 30), oct(10, 12, 0))
		}, "1", "2"},
		{"later than that, never proved again", func(s *meterSite, a *meterVM) {
			a.lock = "migrate"
			s.run(oct(10, 10, 20), oct(10, 10, 40))
			stop(s, a, oct(10, 10, 45))
			s.run(oct(10, 10, 50), oct(10, 12, 0))
		}, "0", "2"},
		{"in the provider's outage, which is over when the hour is charged", func(s *meterSite, a *meterVM) {
			s.mute = true
			s.run(oct(10, 10, 20), oct(10, 11, 10))
			stop(s, a, oct(10, 11, 20))
			s.run(oct(10, 11, 30), oct(10, 11, 40))
			s.mute = false
			s.run(oct(10, 11, 50), oct(10, 12, 0))
		}, "0", "1"},
		{"before the provider's outage, its last hour charged after it", func(s *meterSite, a *meterVM) {
			s.sample(oct(10, 10, 20))
			stop(s, a, oct(10, 10, 25))
			s.mute = true
			s.sample(oct(10, 10, 30))
			s.sample(oct(10, 11, 0))
			s.mute = false
			s.sample(oct(10, 11, 50))
			s.hourly(oct(10, 11, 0), oct(10, 12, 0))
		}, "1", "1"},
		{"while the pass that proves it again runs", func(s *meterSite, a *meterVM) {
			a.lock = "migrate"
			s.run(oct(10, 10, 20), oct(10, 10, 50))
			a.lock = ""
			s.read = func() {
				s.read = nil
				stop(s, a, oct(10, 10, 55).Add(10*time.Second))
				s.now = oct(10, 10, 55).Add(20 * time.Second)
			}
			s.sample(oct(10, 10, 55))
			s.run(oct(10, 11, 0), oct(10, 12, 0))
		}, "1", "2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, b := &meterVM{id: 101, node: "n1", status: "running"}, &meterVM{id: 102, node: "n1", status: "running"}
			s := newMeterSite(t, oct(10, 10, 0), a, b)
			s.run(oct(10, 10, 0), oct(10, 10, 10))
			tt.run(s, a)
			s.wantBilled("the project that stopped", a.profile, s.now, tt.a)
			s.wantBilled("the other", b.profile, s.now, tt.b)
		})
	}
}

// A charge that runs late, after the project was proved again, charges what it would have charged on time.
func TestLateChargeGoesByItsOwnTime(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late %v", late), func(t *testing.T) {
			a, b := &meterVM{id: 101, node: "n1", status: "running"}, &meterVM{id: 102, node: "n1", status: "running"}
			s := newMeterSite(t, oct(10, 9, 0), a, b)
			s.run(oct(10, 10, 0), oct(10, 10, 10))
			a.lock = "migrate"
			s.sample(oct(10, 10, 20))
			s.sample(oct(10, 11, 0))
			if !late {
				s.hourly(oct(10, 11, 0))
			}
			a.lock = ""
			s.sample(oct(10, 11, 10))
			s.hourly(oct(10, 11, 0))
			s.wantBilled("the project that waited", a.profile, s.now, "1")
			s.wantBilled("the other", b.profile, s.now, "2")
			s.sample(oct(10, 11, 50))
			s.hourly(oct(10, 12, 0))
			s.wantBilled("an hour later", a.profile, s.now, "2")
		})
	}
}

// No charge ran in the stale time, or it ran out of order: a server that was billed before is not billed for the hours
// that closed in that time either, as the audit log says, and it is for those before and after.
func TestServerIsNotBilledForUnobservedHoursNoChargeClosed(t *testing.T) {
	provider := []string{"METERING_RECOVERED <nil> <nil>", "METERING_STALE <nil> <nil>"}
	waited := []string{"METERING_RECOVERED p101 2026-10-10T10:10:00Z", "METERING_STALE p101 2026-10-10T10:10:00Z"}
	for _, tt := range []struct {
		name   string
		run    func(s *meterSite, a *meterVM)
		a, b   string
		audits []string
	}{
		{"the API was down", func(s *meterSite, a *meterVM) {
			s.sample(oct(10, 13, 20))
			s.sample(oct(10, 13, 50))
			s.hourly(oct(10, 14, 0))
		}, "2", "2", provider}, // the hours that closed at 10:00 and 14:00
		{"a project waited, then the API was down", func(s *meterSite, a *meterVM) {
			a.lock = "migrate"
			s.sample(oct(10, 10, 20))
			s.sample(oct(10, 10, 50))
			a.lock = ""
			s.sample(oct(10, 13, 20))
			s.sample(oct(10, 13, 50))
			s.hourly(oct(10, 14, 0))
		}, "2", "3", []string{provider[0], waited[0], provider[1], waited[1]}}, // the other was seen until 10:50, so at 11:00 too
		{"the charge of the stale hour ran after the next one", func(s *meterSite, a *meterVM) {
			a.lock = "migrate"
			for _, m := range []int{20, 40, 60} {
				s.sample(oct(10, 10, m))
			}
			a.lock = ""
			for _, m := range []int{10, 40, 60} {
				s.sample(oct(10, 11, m))
			}
			s.hourly(oct(10, 12, 0), oct(10, 11, 0))
		}, "2", "3", waited},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, b := &meterVM{id: 101, node: "n1", status: "running"}, &meterVM{id: 102, node: "n1", status: "running"}
			s := newMeterSite(t, oct(10, 9, 0), a, b)
			s.run(oct(10, 10, 0), oct(10, 10, 10))
			tt.run(s, a)
			s.wantBilled("the project that waited", a.profile, s.now, tt.a)
			s.wantBilled("the other", b.profile, s.now, tt.b)
			s.audits(tt.audits...)
		})
	}
}

// A disabled provider is billed at its last known state, so none of that time is announced or kept as written off: not
// while it is disabled, nor when it is enabled again, nor after the API was down meanwhile. A project that waited when
// it was disabled waits no longer.
func TestDisabledProviderIsNotAnnouncedAsWrittenOff(t *testing.T) {
	a, b := &meterVM{id: 101, node: "n1", status: "running"}, &meterVM{id: 102, node: "n1", status: "running"}
	s := newMeterSite(t, oct(10, 10, 0), a, b)
	s.run(oct(10, 10, 0), oct(10, 10, 10))
	a.lock = "migrate"
	s.run(oct(10, 10, 20), oct(10, 11, 0))
	s.wantBilled("the project that waits", a.profile, s.now, "0")

	s.set("externalService", "svc-x", pgdoc.M{"status": externalservice.StatusDisabled})
	s.run(oct(10, 11, 10), oct(10, 15, 0))
	want := []string{"METERING_RECOVERED p101 2026-10-10T10:10:00Z", "METERING_STALE p101 2026-10-10T10:10:00Z"}
	s.audits(want...)
	s.sample(oct(10, 16, 20)) // nothing ran for 80 minutes

	a.lock = ""
	s.set("externalService", "svc-x", pgdoc.M{"status": "PUBLIC"})
	s.sample(oct(10, 16, 30))
	s.hourly(oct(10, 17, 0))
	s.wantBilled("the project that waited", a.profile, s.now, "6")
	s.wantBilled("the other", b.profile, s.now, "7")
	s.audits(want...)
	st, err := s.cloud.MeterState(context.Background(), "svc-x")
	if err != nil || len(st.Unproved) != 0 || len(st.Unobserved) != 1 || !st.Unobserved[0].To.Equal(oct(10, 11, 10)) {
		t.Fatalf("state: %v %+v", err, st)
	}
}

// An 8 GiB snapshot that is first seen after the project was proved again says when it was taken, before or in the time
// nobody saw. The hours that closed in that time were written off for what was known, and are for it too; an hour that
// closed before it is billed. The same when the whole provider did not answer, and when a minute pass opens the
// snapshot's bill item before the hourly one.
func TestLateFoundSnapshotIsNotBilledForUnobservedHours(t *testing.T) {
	for _, outage := range []string{"project", "provider"} {
		for _, tt := range []struct {
			name         string
			taken, fails time.Time
			known        bool
			want         string // at 13:00, of 1.00 an hour for the VM and 8.00 for the snapshot
		}{
			{"seen before the outage", oct(10, 10, 5), oct(10, 10, 10), true, "9"},
			{"taken before the outage", oct(10, 10, 5), oct(10, 10, 10), false, "9"},
			{"taken in an hour that was billed", oct(10, 10, 5), oct(10, 11, 10), false, "18"},
			{"taken in the outage", oct(10, 11, 30), oct(10, 11, 10), false, "10"},
		} {
			t.Run(outage+", "+tt.name, func(t *testing.T) {
				ctx := context.Background()
				vm, other := &meterVM{id: 101, node: "n1", status: "running"}, &meterVM{id: 102, node: "n1", status: "running"}
				s := newMeterSite(t, oct(10, 10, 0), vm, other)
				// What the full sync writes on the server's row when it reads the VM.
				found := func() {
					rows, err := s.cloud.FindByServiceProjectAndType(ctx, "svc-x", vm.project, cloud.TypeServer)
					if err != nil || len(rows) != 1 {
						t.Fatal(rows, err)
					}
					rows[0].Data["server"].(map[string]any)["snapshots"] = map[string]any{"diskGb": 8, "items": []any{map[string]any{"name": "s", "createdAt": tt.taken.Format(time.RFC3339)}}}
					if _, err := s.cloud.Insert(ctx, &rows[0]); err != nil {
						t.Fatal(err)
					}
				}
				if tt.known {
					found()
				}
				s.run(oct(10, 10, 0), tt.fails.Add(-10*time.Minute))
				if vm.lock = "migrate"; outage == "provider" {
					s.mute = true
				}
				s.run(tt.fails, oct(10, 12, 0))
				vm.lock, s.mute = "", false
				s.sample(oct(10, 12, 10))
				found()
				if err := s.driver.Charge(ctx, pricing.TimeUnitMinute, oct(10, 12, 16)); err != nil {
					t.Fatal(err)
				}
				s.run(oct(10, 12, 20), oct(10, 13, 0))
				s.wantBilled("at 13:00", vm.profile, s.now, tt.want)
				s.run(oct(10, 13, 10), oct(10, 14, 0))
				s.wantBilled("an hour later", vm.profile, s.now, decimal.RequireFromString(tt.want).Add(decimal.NewFromInt(9)).String())
			})
		}
	}
}

// The provider's last good sample turns 30 minutes old between the last failed sample and a good one, and the hourly
// charge falls there: it writes the hour off, so the good sample announces it before it replaces the heartbeat. The same
// with another project that waited already, which is announced by itself.
func TestWriteOffBeforeAGoodSampleIsAnnounced(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		t.Run(fmt.Sprintf("another project waiting %v", waiting), func(t *testing.T) {
			at := func(h, m int) time.Time { return oct(10, h, m).Add(15 * time.Second) }
			a, b := &meterVM{id: 101, node: "n1", status: "running"}, &meterVM{id: 102, node: "n1", status: "running"}
			s := newMeterSite(t, oct(10, 10, 0), a, b)
			s.sample(at(10, 20))
			want := []string{"METERING_RECOVERED <nil> <nil>", "METERING_STALE <nil> <nil>"}
			if waiting {
				b.lock = "migrate"
				want = []string{"METERING_RECOVERED <nil> <nil>", "METERING_RECOVERED p102 2026-10-10T10:20:15Z", "METERING_STALE <nil> <nil>", "METERING_STALE p102 2026-10-10T10:20:15Z"}
			}
			s.sample(at(10, 29))
			s.mute = true
			s.sample(at(10, 59))
			s.hourly(oct(10, 11, 0))
			s.mute, b.lock = false, ""
			s.sample(at(11, 0))
			s.wantBilled("the hour that closed unobserved", a.profile, s.now, "0")
			s.audits(want...)
		})
	}
}
