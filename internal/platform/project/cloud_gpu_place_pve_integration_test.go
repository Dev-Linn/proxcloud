//go:build integration

package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// gpuFake is a Proxmox cluster of one node with GPU mappings, enough to place a server.
type gpuFake struct {
	mu    sync.Mutex
	cards []string       // "<bus> <socket>" of the mapping gpu-<bus>
	vms   map[int]string // vmid → hostpci0
	// listed runs once, right before the VMs are listed; nodes, before the nodes are; task, without the lock, while a task
	// is waited for; posted, without the lock, right before a restore begins.
	listed, nodes, task, posted func()
	back                        string // hostpci0 in the backup and the snapshot of a VM
	fails                       bool   // tasks end with an error
}

// cutDown is the hostpci0 of a VM that a restore works on, or a failed one left: its config says nothing.
const cutDown = "cut down"

func (f *gpuFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	if during := f.task; during != nil && strings.Contains(r.URL.Path, "/tasks/UPID") {
		f.task = nil
		f.mu.Unlock()
		during()
		f.mu.Lock()
	}
	if before := f.posted; before != nil && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/nodes/pve1/qemu") {
		f.posted = nil
		f.mu.Unlock()
		before()
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	say := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	const upid = "UPID:pve1:0:0:0:x:101:u:"
	switch p := strings.TrimPrefix(r.URL.Path, "/api2/json"); {
	case strings.HasPrefix(p, "/nodes/pve1/tasks/UPID"):
		if f.fails {
			say(map[string]any{"status": "stopped", "exitstatus": "no space left"})
			return
		}
		if f.vms[101] == cutDown {
			f.vms[101] = f.back
		}
		say(map[string]any{"status": "stopped", "exitstatus": "OK"})
	case p == "/nodes/pve1/storage/nas/content":
		say([]any{map[string]any{"volid": "nas:backup/a", "ctime": 10, "size": 5, "notes": "proxcloud project=p1 server=g"}})
	case p == "/nodes/pve1/vzdump/extractconfig":
		say("scsi0: local:vm-disk-0,size=10G\nhostpci0: " + f.back + "\n")
	case r.Method == http.MethodPost && p == "/nodes/pve1/qemu":
		f.vms[101] = cutDown
		say(upid)
	case p == "/nodes/pve1/qemu/101/snapshot":
		say([]any{map[string]any{"name": "s1", "snaptime": 1}, map[string]any{"name": "current", "parent": "s1"}})
	case p == "/nodes/pve1/qemu/101/snapshot/s1/config":
		say(map[string]any{"scsi0": "local:vm-disk-0,size=10G", "hostpci0": f.back})
	case p == "/nodes/pve1/qemu/101/snapshot/s1/rollback":
		say(upid)
	case r.Method == http.MethodDelete && p == "/nodes/pve1/qemu/101":
		delete(f.vms, 101)
		say(nil)
	case p == "/nodes":
		if f.nodes != nil {
			f.nodes()
			f.nodes = nil
		}
		say([]any{map[string]any{"node": "pve1", "status": "online", "maxcpu": 64, "maxmem": int64(256) << 30}})
	case p == "/cluster/mapping/pci":
		rows := []any{}
		for _, c := range f.cards {
			bus, socket, _ := strings.Cut(c, " ")
			rows = append(rows, map[string]any{"id": "gpu-" + bus, "map": []string{fmt.Sprintf(
				"node=pve1,path=0000:%[1]s:00.0,id=10de:2204,iommugroup=%[1]s,description=proxcloud socket=%[2]s at=pci0000:%[1]s/0000:%[1]s:00.0", bus, socket)}})
		}
		say(rows)
	case p == "/cluster/resources" && r.URL.Query().Get("type") == "vm":
		if f.listed != nil {
			f.listed()
			f.listed = nil
		}
		rows := []any{map[string]any{"type": "qemu", "vmid": 9000, "node": "pve1", "template": 1, "name": "debian", "status": "stopped"}}
		for id := range f.vms {
			rows = append(rows, map[string]any{"type": "qemu", "vmid": id, "node": "pve1", "pool": "pc-p1", "name": fmt.Sprint("g-", id), "status": "running"})
		}
		say(rows)
	case strings.HasSuffix(p, "/config") && strings.HasPrefix(p, "/nodes/pve1/qemu/"):
		var id int
		_, _ = fmt.Sscanf(p, "/nodes/pve1/qemu/%d/config", &id)
		cfg := map[string]any{"scsi0": "local:vm-disk-0,size=10G"}
		if v := f.vms[id]; v == cutDown {
			cfg = map[string]any{"memory": "128"}
		} else if v != "" {
			cfg["hostpci0"] = v
		}
		say(cfg)
	case strings.HasSuffix(p, "/status/current"):
		say(map[string]any{"status": "running", "qmpstatus": "running"})
	case p == "/cluster/sdn/vnets":
		say([]any{map[string]any{"vnet": "v1", "zone": "z1"}})
	case p == "/cluster/sdn/zones":
		say([]any{map[string]any{"zone": "z1", "type": "simple", "dhcp": "dnsmasq"}})
	case r.Method == http.MethodGet:
		say([]any{})
	default:
		say(nil)
	}
}

// gpuPortal is an API process on a gpuFake, with flavors g1 to g4 of as many GPUs.
type gpuPortal struct {
	db   *pgdoc.DB
	h    *Handler
	es   *externalservice.ExternalService
	proj *Project
	ps   *pve.Service
}

// create plans a server with n GPUs, up to the point where its cards are held.
func (g *gpuPortal) create(n int, more map[string]any) (*pveServerPlan, func(), error) {
	data := map[string]any{"name": "g", "imageId": "debian", "flavorId": fmt.Sprint("g", n), "networkIds": []any{"net"}}
	for k, v := range more {
		data[k] = v
	}
	plan, _, release, err := g.h.pvePlanServer(context.Background(), nil, g.proj, g.es, data, nil)
	return plan, release, err
}

func errStatus(err error) int {
	var he *httpx.HTTPError
	if errors.As(err, &he) {
		return he.Status
	}
	return 0
}

func newGPUPortal(ctx context.Context, t *testing.T, fake *gpuFake) *gpuPortal {
	t.Helper()
	db, jobs := serverJobDB(ctx, t, map[string]int{"p1": 100})
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	h := serverJobHandler(ctx, t, db, jobs, srv.URL)
	h.SetSDNLock(lock.New(db))
	flavors := pveflavor.New(db)
	h.SetPVEFlavors(flavors)
	for n := 1; n <= 4; n++ {
		if _, err := db.C("flavor").InsertOne(ctx, pgdoc.M{"_id": fmt.Sprint("g", n), "slug": fmt.Sprint("g", n), "name": "g", "vcpus": 1, "ramMb": 512, "diskGb": 10,
			"gpuModel": "NVIDIA_P40", "gpuCount": n, "active": true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.C("cloudResource").InsertOne(ctx, pgdoc.M{"_id": "net", "serviceId": "svc", "projectId": "p1", "type": cloud.TypeNetwork, "externalId": "net",
		"data": pgdoc.M{"network": pgdoc.M{"vnet": "v1"}}}); err != nil {
		t.Fatal(err)
	}
	gpus := map[string]any{}
	for _, c := range fake.cards {
		gpus["gpu-"+c[:2]] = map[string]any{"alias": "Nvidia-P40"} // as an operator typed it
	}
	es := &externalservice.ExternalService{ID: "svc", Config: map[string]any{"provider": "proxmox", "gpus": gpus, "backupStorage": "nas",
		"templates": map[string]any{"debian": map[string]any{"vmid": 9000, "node": "pve1"}}}}
	ps, err := h.pveFor(es)
	if err != nil {
		t.Fatal(err)
	}
	return &gpuPortal{db: db, h: h, es: es, proj: &Project{ID: "p1", Status: StatusEnabled}, ps: ps}
}

// The node and its cards are one decision under one lock: creates sent together never share a card, a build that ends
// between the two reads still counts, and a reservation that is gone fails the create.
func TestServerCreatePlacesGPUs(t *testing.T) {
	ctx := context.Background()
	fake := &gpuFake{cards: []string{"85 1", "03 0", "86 1", "04 0", "87 1"}, vms: map[int]string{}}
	g := newGPUPortal(ctx, t, fake)
	db, h, es, proj, ps, create, status := g.db, g.h, g.es, g.proj, g.ps, g.create, errStatus

	// 3+2: three on one socket, in the order of their addresses; four only on two, which the row says.
	for _, tt := range []struct {
		n      int
		ids    string
		groups string
	}{{3, "gpu-85 gpu-86 gpu-87", "[[0 1 2]]"}, {4, "gpu-03 gpu-04 gpu-85 gpu-86", "[[0 1] [2 3]]"}} {
		plan, release, err := create(tt.n, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(plan.Req.GPUMappingIDs, " "); got != tt.ids || fmt.Sprint(plan.Req.GPU["groups"]) != tt.groups {
			t.Fatalf("%d GPUs: %s, %v", tt.n, got, plan.Req.GPU)
		}
		if gpu, _ := pendingServerData(plan.Req, "BUILD", "")["server"].(map[string]any)["gpu"].(map[string]any); gpu["count"] != tt.n {
			t.Fatalf("the row of a server being built says %v", gpu)
		}
		release()
	}
	if _, _, err := create(4, map[string]any{"gpuSameSocket": true}); status(err) != http.StatusConflict || !strings.Contains(err.Error(), "one CPU socket") {
		t.Fatalf("four on one socket: %v", err)
	}
	if _, _, err := create(3, map[string]any{"gpuSameSocket": "true"}); status(err) != http.StatusBadRequest {
		t.Fatalf("gpuSameSocket that is no boolean: %v", err)
	}

	// Twelve creates at once on five cards.
	var wg sync.WaitGroup
	var mu sync.Mutex
	var got []string
	var releases []func()
	for range 12 {
		wg.Go(func() {
			plan, release, err := create(1, nil)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				got, releases = append(got, plan.Req.GPUMappingIDs...), append(releases, release)
			} else if status(err) != http.StatusConflict {
				t.Errorf("a create that finds no card: %v", err)
			}
		})
	}
	wg.Wait()
	slices.Sort(got)
	if strings.Join(got, " ") != "gpu-03 gpu-04 gpu-85 gpu-86 gpu-87" {
		t.Fatalf("12 creates on 5 cards got %v", got)
	}
	for _, release := range releases[1:] {
		release()
	}

	// The one that still builds ends after the reservations were read and before the VMs are: its card stays its own.
	var held []PVEReservation
	if err := db.C("pveQuotaReservation").Find(ctx, pgdoc.M{}, &held); err != nil || len(held) != 1 || held[0].Node != "pve1" {
		t.Fatalf("%v %v", held, err)
	}
	mine := held[0].GPUMappings[0]
	end := func() {
		fake.vms[501] = "mapping=" + mine + ",pcie=1"
		if _, err := db.C("pveQuotaReservation").DeleteByID(ctx, held[0].ID); err != nil {
			t.Error(err)
		}
	}
	fake.mu.Lock()
	fake.listed = end
	fake.mu.Unlock()
	cards, err := h.gpuCards(ctx, ps, es, "nvidia-p40")
	if err != nil {
		t.Fatal(err)
	}
	if _, free := cards.Count("nvidia-p40"); free != 4 {
		t.Fatalf("%d free beside one that was just built", free)
	}

	// A rollback or restore to a card that another server has by now.
	other := &cloud.CloudResource{ExternalID: "502"}
	fake.mu.Lock()
	fake.vms[502] = ""
	fake.mu.Unlock()
	target := pve.VMConfig{"hostpci0": "mapping=" + mine}
	guard := func(cr *cloud.CloudResource) error {
		_, err := h.pveRestoreGuard(ps, proj, es, cr, "r")(ctx, pve.VMConfig{"name": "g", "memory": "512"}, target)
		return err
	}
	if err := h.holdGPUsBack(ctx, ps, proj, es, other, target, "r"); status(err) != http.StatusConflict {
		t.Fatalf("a card of server 501: %v", err)
	}
	if err := guard(other); status(err) != http.StatusConflict {
		t.Fatalf("a restore to a card of server 501: %v", err)
	}
	if err := h.holdGPUsBack(ctx, ps, proj, es, &cloud.CloudResource{ExternalID: "501"}, target, "r"); err != nil {
		t.Fatalf("its own card: %v", err)
	}

	// The reservation ran out while the create waited: nothing would hold its card.
	fake.mu.Lock()
	fake.nodes = func() {
		if _, err := db.C("pveQuotaReservation").DeleteMany(ctx, pgdoc.M{}); err != nil {
			t.Error(err)
		}
	}
	fake.mu.Unlock()
	if plan, _, err := create(1, nil); status(err) != http.StatusServiceUnavailable {
		t.Fatalf("a create without a reservation got %v (%v)", plan, err)
	}

	caps, err := h.gpuCapacityForService(ctx, es)
	if err != nil || len(caps) != 1 {
		t.Fatalf("%v %v", caps, err)
	}
	if c := caps[0]; c.Model != "nvidia-p40" || c.Total != 5 || c.Available != 4 || c.MaxPerServer != 4 || c.MaxOnOneSocket < 2 {
		t.Fatalf("capacity %+v", c)
	}
}

// A restore leaves a VM without its cards in the config while it runs, and for good when it fails: they stay the
// server's, so that no create gets them and the next restore can bring them back.
func TestRestoreKeepsTheServersGPUs(t *testing.T) {
	ctx := context.Background()
	const mine = "mapping=gpu-03,pcie=1"
	fake := &gpuFake{cards: []string{"03 0"}, vms: map[int]string{101: mine}, back: mine}
	g := newGPUPortal(ctx, t, fake)
	row, err := g.h.cloud.Insert(ctx, &cloud.CloudResource{ServiceID: "svc", ProjectID: "p1", Type: cloud.TypeServer, ExternalID: "101",
		Data: map[string]any{"server": map[string]any{"name": "g", "status": "ACTIVE", "flavor": map[string]any{"vcpus": 1, "ram": 512, "disk": 10}}}})
	if err != nil {
		t.Fatal(err)
	}
	set := func(change func()) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		change()
	}
	refused := func(when string) {
		t.Helper()
		if plan, release, err := g.create(1, nil); errStatus(err) != http.StatusConflict {
			t.Errorf("%s, another server got %v (%v)", when, plan.Req.GPUMappingIDs, err)
			release()
		}
	}
	act := func(action string, want int) {
		t.Helper()
		w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil)
		do := g.h.pveBackupAction
		if action == "ROLLBACK_SNAPSHOT" {
			do = g.h.pveSnapshotAction
		}
		during := false
		set(func() { fake.task = func() { during = true; refused("during " + action) } })
		if !do(w, r, &user.User{ID: "u"}, g.proj, g.es, row, action, map[string]any{"id": "nas:backup/a", "name": "s1"}) || w.Code != want || !during {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body)
		}
	}
	holds := func() (n int64) {
		n, _ = g.db.C("pveQuotaReservation").Count(ctx, pgdoc.M{"vmid": 101})
		return n
	}

	set(func() { fake.fails = true })
	act("RESTORE_BACKUP", http.StatusConflict)
	refused("after a failed restore")
	// However long it waits; and a hold is no second server beside the VM.
	if _, err := g.db.C("pveQuotaReservation").SetFields(ctx, pgdoc.M{"vmid": 101}, pgdoc.M{"createdAt": time.Now().UTC().AddDate(0, -1, 0)}, nil); err != nil {
		t.Fatal(err)
	}
	refused("a month after a failed restore")
	if queued, err := g.h.pveQueuedServers(ctx, g.es); err != nil || len(queued(nil)) != 0 {
		t.Errorf("the server counts twice: %v", err)
	}

	set(func() { fake.fails = false })
	act("RESTORE_BACKUP", http.StatusOK)
	if fake.vms[101] != mine || holds() != 0 {
		t.Fatalf("restored to %q with %d holds", fake.vms[101], holds())
	}
	refused("after the restore")

	// A rollback to a time when it had the card, which nobody has now.
	set(func() { fake.vms[101] = "" })
	act("ROLLBACK_SNAPSHOT", http.StatusOK)
	if holds() != 0 {
		t.Fatal("a rollback that ended still holds")
	}

	// A rollback that comes and goes right before a restore begins leaves the restore its hold.
	set(func() {
		fake.vms[101] = mine
		fake.posted = func() {
			during := fake.task // what the restore's own task asks
			act("ROLLBACK_SNAPSHOT", http.StatusOK)
			if holds() != 1 {
				t.Errorf("%d holds of a restore about to begin", holds())
			}
			set(func() { fake.task = during })
		}
	})
	act("RESTORE_BACKUP", http.StatusOK)
	if holds() != 0 {
		t.Fatalf("%d holds after both", holds())
	}

	// Its delete gives back what a failed restore held.
	set(func() { fake.vms[101], fake.fails = mine, true })
	act("RESTORE_BACKUP", http.StatusConflict)
	set(func() { fake.fails = false })
	if err := g.h.pveDeleteResource(ctx, g.es, g.proj, row, true); err != nil || holds() != 0 {
		t.Fatalf("%v, %d holds", err, holds())
	}
	if _, _, err := g.create(1, nil); err != nil {
		t.Fatalf("the card of a deleted server: %v", err)
	}
}
