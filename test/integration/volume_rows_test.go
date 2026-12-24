//go:build integration

package integration

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// rowsPVE fakes the pool pc-p1 on one node: each VM is its config's entries (slot → value). A disk reassign
// (move_disk with target-vmid) takes the disk out of its slot and puts it into the target's under name moveTo (the
// target's next free disk name when empty), unless moveFails. It also fakes what a rebuild and a rollback do to a
// config: a clone (VM 200 with one 20G disk), config writes (a deleted disk slot parks its disk as unused0, a deleted
// unusedN destroys it, a slot set to "<storage>:<GiB>" gets a new disk of that size), a VM's delete, and a rollback
// to the config in snap.
type rowsPVE struct {
	mu        sync.Mutex
	vms       map[int]map[string]string
	foreign   int               // a VM of another project's pool (pc-p2) in the cluster's list; 0: none
	snap      map[string]string // the config a rollback of VM 101 brings back
	moveTo    string
	moveFails bool
	taskFails bool   // a task that ran is reported as failed: what a wait that ran out looks like to the caller
	afterMove func() // runs once a reassign is done, before its answer
	keepVMs   bool   // a VM's delete is refused
	// lockedClones is how many clones of 9000 are refused for its lock. With imageGone set, 9000 is no template after them.
	lockedClones int
	imageGone    bool
	// listName is the name /cluster/resources still shows for a VM while it lags the node's (PVE refreshes it with its
	// status broadcast, about every 10 s); unset: srv<vmid>. With lagReads set, that many more reads of the VM list
	// show it, and the list has caught up from the read after them.
	listName  map[int]string
	lagReads  int
	listReads int      // how often the VM list was read
	writes    []string // every request that is not a read, in order
}

func (f *rowsPVE) set(vms map[int]map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vms = vms
}

// resize has the disk in slot of VM id read as value: what a disk another request put there looks like.
func (f *rowsPVE) resize(id int, slot, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vms[id][slot] = value
}

// freeDisk answers the next free disk name of VM id on storage. The caller holds mu.
func (f *rowsPVE) freeDisk(storage string, id int) string {
	for n := 0; ; n++ {
		name := fmt.Sprintf("%s:vm-%d-disk-%d", storage, id, n)
		if !slices.ContainsFunc(slices.Collect(maps.Values(f.vms[id])), func(v string) bool { return v == name || strings.HasPrefix(v, name+",") }) {
			return name
		}
	}
}

func (f *rowsPVE) service(t *testing.T) *pve.Service {
	t.Helper()
	const upid = "UPID:pve1:0:0:0:qmmove:101:u:"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		ids := make([]int, 0, len(f.vms))
		for id := range f.vms {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != http.MethodGet {
			f.writes = append(f.writes, r.Method+" "+path)
		}
		parts := strings.Split(strings.Trim(path, "/"), "/")
		data := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
		switch {
		case path == "/cluster/resources" && r.URL.Query().Get("type") == "storage":
			data([]map[string]any{{"type": "storage", "storage": "local-zfs", "node": "pve1", "status": "available", "maxdisk": 1 << 40, "disk": 0},
				{"type": "storage", "storage": "nas", "node": "pve1", "status": "available", "maxdisk": 1 << 40, "disk": 0}})
		case path == "/cluster/resources":
			out := []map[string]any{}
			if f.foreign != 0 {
				out = append(out, map[string]any{"id": "qemu/" + strconv.Itoa(f.foreign), "type": "qemu", "vmid": f.foreign, "node": "pve1", "pool": "pc-p2", "status": "stopped"})
			}
			for _, id := range ids {
				out = append(out, map[string]any{"id": "qemu/" + strconv.Itoa(id), "type": "qemu", "vmid": id, "name": cmp.Or(f.listName[id], "srv"+strconv.Itoa(id)), "node": "pve1",
					"pool": "pc-p1", "status": "stopped", "maxcpu": 1, "maxmem": 1 << 30, "maxdisk": 10 << 30, "tags": f.vms[id]["tags"]})
			}
			if r.URL.Query().Get("type") == "vm" {
				f.listReads++
				if f.lagReads > 0 {
					if f.lagReads--; f.lagReads == 0 {
						f.listName = nil
					}
				}
			}
			data(out)
		case path == "/cluster/status":
			data([]map[string]any{{"type": "node", "name": "pve1", "online": 1, "ip": "192.0.2.11"}})
		case path == "/nodes":
			data([]map[string]any{{"node": "pve1", "status": "online"}})
		case path == "/pools/pc-p1":
			members := []map[string]any{}
			for _, id := range ids {
				members = append(members, map[string]any{"id": "qemu/" + strconv.Itoa(id), "type": "qemu", "vmid": id, "node": "pve1"})
			}
			data(map[string]any{"poolid": "pc-p1", "members": members})
		case len(parts) == 2 && parts[0] == "pools": // the pool of another project: no VM
			data(map[string]any{"poolid": parts[1], "members": []any{}})
		case path == "/access/permissions":
			data(map[string]any{r.URL.Query().Get("path"): map[string]int{"VM.Audit": 1, "Sys.Audit": 1}})
		case path == "/storage":
			data([]map[string]any{{"storage": "local-zfs", "type": "zfspool", "content": "images"}, {"storage": "nas", "type": "zfspool", "content": "images"}})
		case r.Method == http.MethodGet && len(parts) == 6 && parts[2] == "qemu" && parts[4] == "status":
			data(map[string]any{"status": "stopped", "name": "srv" + parts[3], "maxdisk": 10239 << 20})
		case r.Method == http.MethodPost && len(parts) == 6 && parts[2] == "qemu" && parts[4] == "status":
			data(upid)
		case path == "/cluster/replication":
			data([]any{})
		case path == "/cluster/nextid":
			data("200")
		case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "template":
			data(upid)
		case r.Method == http.MethodGet && path == "/nodes/pve1/qemu/9000/config":
			template := 1
			if f.imageGone && f.lockedClones == 0 {
				template = 0
			}
			data(map[string]any{"name": "debian-12", "template": template})
		case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "clone" && f.lockedClones > 0:
			f.lockedClones--
			http.Error(w, `{"errors":{"lock":"can't lock file '/var/lock/qemu-server/lock-9000.conf' - got timeout"}}`, http.StatusInternalServerError)
		case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "clone":
			f.vms[200] = map[string]string{"scsi0": "local-zfs:vm-200-disk-0,size=20G"}
			data(upid)
		case r.Method == http.MethodDelete && len(parts) == 4 && parts[2] == "qemu":
			if f.keepVMs {
				http.Error(w, "VM is locked (backup)", http.StatusInternalServerError)
				return
			}
			id, _ := strconv.Atoi(parts[3])
			delete(f.vms, id)
			data(upid)
		case r.Method == http.MethodPut && len(parts) == 5 && parts[4] == "resize":
			data(upid)
		case r.Method == http.MethodPost && len(parts) == 5 && parts[2] == "qemu" && parts[4] == "config":
			_ = r.ParseForm()
			id, _ := strconv.Atoi(parts[3])
			for _, slot := range strings.Split(r.PostForm.Get("delete"), ",") {
				if v := f.vms[id][slot]; v != "" && !strings.HasPrefix(slot, "unused") && strings.Contains(v, ":vm-") {
					f.vms[id]["unused0"] = v
				}
				delete(f.vms[id], slot)
			}
			for k, v := range r.PostForm {
				if k == "delete" {
					continue
				}
				f.vms[id][k] = v[0]
				// "<storage>:<GiB>" asks for a new disk: PVE allocates it under the VM's next free disk name.
				if storage, gib, _ := strings.Cut(v[0], ":"); gib != "" && strings.Trim(gib, "0123456789") == "" {
					f.vms[id][k] = f.freeDisk(storage, id) + ",size=" + gib + "G"
				}
			}
			data(upid)
		case len(parts) == 7 && parts[4] == "snapshot" && parts[6] == "config":
			data(f.snap)
		case r.Method == http.MethodPost && len(parts) == 7 && parts[4] == "snapshot" && parts[6] == "rollback":
			f.vms[101] = f.snap
			data(upid)
		case len(parts) == 5 && parts[2] == "qemu" && parts[4] == "pending":
			data([]any{})
		case len(parts) == 5 && parts[2] == "qemu" && parts[4] == "snapshot":
			out := []map[string]any{{"name": "current", "description": "You are here!"}}
			if f.snap != nil && parts[3] == "101" {
				out = []map[string]any{{"name": "s1", "snaptime": 1}, {"name": "current", "parent": "s1", "description": "You are here!"}}
			}
			data(out)
		case path == "/nodes/pve1/qemu/9000/config": // the template a rebuild names, as large as the servers made from it
			data(map[string]any{"name": "debian-12", "template": 1, "scsi0": "local-zfs:base-9000-disk-0,size=10239M"})
		case len(parts) == 5 && parts[2] == "qemu" && parts[4] == "config":
			id, _ := strconv.Atoi(parts[3])
			vm, ok := f.vms[id]
			if !ok {
				http.Error(w, "no such VM", http.StatusInternalServerError)
				return
			}
			cfg := map[string]any{"name": "srv" + parts[3], "smbios1": fmt.Sprintf("uuid=11111111-1111-4111-8111-%012d", id), "boot": "order=scsi0"}
			for slot, v := range vm {
				cfg[slot] = v
			}
			data(cfg)
		case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "move_disk":
			if f.moveFails {
				http.Error(w, "storage migration failed", http.StatusInternalServerError)
				return
			}
			_ = r.ParseForm()
			id, _ := strconv.Atoi(parts[3])
			target, _ := strconv.Atoi(r.Form.Get("target-vmid"))
			_, size, _ := strings.Cut(f.vms[id][r.Form.Get("disk")], ",")
			delete(f.vms[id], r.Form.Get("disk"))
			to := cmp.Or(f.moveTo, f.freeDisk("local-zfs", target))
			f.vms[target][r.Form.Get("target-disk")] = to + "," + size
			if f.afterMove != nil {
				f.mu.Unlock()
				f.afterMove()
				f.mu.Lock()
			}
			data(upid)
		case strings.HasSuffix(path, "/status") && strings.Contains(path, "/tasks/"):
			if f.taskFails {
				data(map[string]any{"status": "stopped", "exitstatus": "interrupted by signal"})
				return
			}
			data(map[string]any{"status": "stopped", "exitstatus": "OK"})
		default:
			t.Logf("rowsPVE: no fake for %s %s", r.Method, r.URL)
			http.Error(w, "no fake", http.StatusNotImplemented)
		}
	}))
	t.Cleanup(srv.Close)
	ps, err := pve.NewService(pve.Config{APIURL: srv.URL, TokenID: "t", Secret: "s"}, "svc", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// rowsSite is project p1 of one owner on the Proxmox provider svc, which f fakes with the VMs vms, behind the real
// router: the VOLUME rows as a sync leaves them, and a SERVER row for each VM. ids answers a row's id by its VM
// number or its volid. post sends a POST below /project/p1 as the owner and answers the status and the body.
func rowsSite(t *testing.T, f *rowsPVE, vms map[int]map[string]string) (repo *cloud.Repo, ids map[string]string, post func(path, body string) (int, string)) {
	t.Helper()
	ctx := context.Background()
	const sub = "owner-sub"
	db := freshPG(t)
	orgRepo, billingRepo, users := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db)
	repo = cloud.NewRepo(db)
	esSvc := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key"))
	h := project.NewHandler(project.NewService(project.NewRepo(db), orgRepo, billingRepo, users, nil), project.NewPolicy(org.NewPolicy(orgRepo)),
		org.NewService(orgRepo, billingRepo, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), billingRepo, repo, esSvc, nil, nil, "r")
	ps := f.service(t)
	f.set(vms)
	h.SetProxmox(func(*externalservice.ExternalService) (*pve.Service, error) { return ps, nil })
	router := chi.NewRouter()
	h.Routes(router)
	for coll, doc := range map[string]pgdoc.M{
		"users":                {"sub": sub, "email": "o@example.org"},
		"organization":         {"_id": "o1", "name": "o"},
		"organization_members": {"organizationId": "o1", "sub": sub, "roles": []string{"OWNER"}},
		"externalService": {"_id": "svc", "name": "pve", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
			"config": pgdoc.M{"provider": "proxmox", "defaultStorageProfile": "standard", "storageProfiles": pgdoc.M{
				"standard": pgdoc.M{"storages": pgdoc.M{"pve1": "local-zfs"}}, "bulk": pgdoc.M{"storages": pgdoc.M{"pve1": "nas"}}}}},
		"project": {"_id": "p1", "name": "p", "status": project.StatusEnabled, "organizationId": "o1",
			"memberships": []pgdoc.M{{"sub": sub, "role": project.RoleOwner}},
			"services":    []any{pgdoc.M{"serviceId": "svc", "provider": "proxmox", "region": "r", "pool": "pc-p1"}}},
	} {
		mustInsert(t, db, coll, doc)
	}
	h.ReconcileVolumeRows(ctx, ps, &externalservice.ExternalService{ID: "svc"}, &project.Project{ID: "p1"})
	ids = map[string]string{}
	for id := range vms {
		row, err := repo.Insert(ctx, &cloud.CloudResource{ServiceID: "svc", ProjectID: "p1", Region: "r", Type: cloud.TypeServer,
			ExternalID: strconv.Itoa(id), Data: map[string]any{"server": map[string]any{"name": "srv" + strconv.Itoa(id)}}})
		if err != nil {
			t.Fatal(err)
		}
		ids[row.ExternalID] = row.ID
	}
	rows, err := repo.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeVolume)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		ids[r.ExternalID] = r.ID
	}
	return repo, ids, func(path, body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/project/p1"+path, strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: sub}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
}

type volRow struct {
	volID, name string
	size        int
	vmid        int
}

// The actions that replace or drop a server's disk (REBUILD, RESTORE_BACKUP, ROLLBACK_SNAPSHOT) end with
// ReconcileVolumeRows. The inline sync they ran before only added and updated rows, so on a site without the
// scheduled sync the row of the destroyed disk stayed: the production acceptance showed two boot volume rows after a
// rebuild and the quota counting 20 GB twice (D3). Each case is the cluster as that action leaves it; the actions
// themselves are driven in TestVolumeActionsKeepRowsEqualDisks.
func TestVolumeRowsEqualDisksAfterADiskIsReplaced(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	repo := cloud.NewRepo(db)
	h := project.NewHandler(project.NewService(project.NewRepo(db), nil, nil, nil, nil), nil, nil, nil, nil, nil, repo, nil, nil, nil, "r")
	es := &externalservice.ExternalService{ID: "svc"}
	proj := &project.Project{ID: "p1"}
	const boot, data = "local-zfs:vm-101-disk-0", "local-zfs:vm-101-disk-1"
	before := map[string]string{"scsi0": boot + ",size=20G", "scsi1": data + ",size=30G"}

	for _, tt := range []struct {
		name  string
		after map[string]string
		want  map[string]int // volid → GB
		gone  []string
	}{
		// The boot disk is a new one under the next free name; the old one is destroyed.
		{"rebuild", map[string]string{"scsi0": "local-zfs:vm-101-disk-2,size=20G", "scsi1": data + ",size=30G"},
			map[string]int{"local-zfs:vm-101-disk-2": 20, data: 30}, []string{boot}},
		// An archive taken before the data disk was added: the restore destroyed it.
		{"restore", map[string]string{"scsi0": boot + ",size=20G"}, map[string]int{boot: 20}, []string{data}},
		// A snapshot taken before the data disk was added: the rollback's config no longer names it.
		{"rollback", map[string]string{"scsi0": boot + ",size=20G"}, map[string]int{boot: 20}, []string{data}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, c := range []string{"cloudResource", "cloudResourceHistory"} {
				if _, err := db.C(c).DeleteMany(ctx, pgdoc.M{}); err != nil {
					t.Fatal(err)
				}
			}
			f := &rowsPVE{}
			ps := f.service(t)
			f.set(map[int]map[string]string{101: before})
			h.ReconcileVolumeRows(ctx, ps, es, proj)
			rows, err := repo.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeVolume)
			if err != nil || len(rows) != 2 {
				t.Fatalf("rows before: %+v, err %v", rows, err)
			}
			ids := map[string]string{}
			for _, r := range rows {
				ids[r.ExternalID] = r.ID
			}

			f.set(map[int]map[string]string{101: tt.after})
			h.ReconcileVolumeRows(ctx, ps, es, proj)

			rows, err = repo.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeVolume)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]int{}
			for _, r := range rows {
				vol, _ := r.Data["volume"].(map[string]any)
				got[r.ExternalID] = int(asFloat(vol["size"]))
				if id, was := ids[r.ExternalID]; was && id != r.ID {
					t.Errorf("the row of %s, a disk that stayed, changed its id", r.ExternalID)
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Fatalf("rows = %v, want the disks %v", got, tt.want)
			}
			for _, volID := range tt.gone {
				if n, err := db.C("cloudResourceHistory").Count(ctx, pgdoc.M{"cloudResourceId": ids[volID]}); err != nil || n != 1 {
					t.Errorf("the row of %s must be archived once: %d, %v", volID, n, err)
				}
			}
		})
	}
}

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return -1
}

// A tenant's volume attached to another server gets a new volid from Proxmox. Its row was archived and the sync
// inserted one for the new volid: the volume lost its name ("t-vol1" became "t-srv2-scsi1", then "t-srv2-unused0"),
// its id and its creation date, and its charge was split over two bill items (production acceptance, D4). The row
// follows the disk, as a retype's does.
func TestAttachKeepsTheVolumeRow(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	repo := cloud.NewRepo(db)
	h := project.NewHandler(project.NewService(project.NewRepo(db), nil, nil, nil, nil), nil, nil, nil, nil, nil, repo, nil, nil, nil, "r")
	es := &externalservice.ExternalService{ID: "svc"}
	proj := &project.Project{ID: "p1"}
	const oldVol, newVol = "local-zfs:vm-101-disk-1", "local-zfs:vm-102-disk-1"

	seed := func(t *testing.T, f *rowsPVE) (*pve.Service, *cloud.CloudResource) {
		t.Helper()
		for _, c := range []string{"cloudResource", "cloudResourceHistory"} {
			if _, err := db.C(c).DeleteMany(ctx, pgdoc.M{}); err != nil {
				t.Fatal(err)
			}
		}
		ps := f.service(t)
		f.set(map[int]map[string]string{
			101: {"scsi0": "local-zfs:vm-101-disk-0,size=10G", "unused0": oldVol + ",size=5G"},
			102: {"scsi0": "local-zfs:vm-102-disk-0,size=10G"},
		})
		h.ReconcileVolumeRows(ctx, ps, es, proj)
		row, err := repo.FindByServiceIDAndExternalID(ctx, "svc", oldVol)
		if err != nil || row == nil {
			t.Fatalf("the volume's row: %+v, %v", row, err)
		}
		// The name the tenant gave it, and an age: what the row must keep.
		past := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Millisecond)
		vol, _ := row.Data["volume"].(map[string]any)
		vol[pve.VolumeLabel], vol["name"] = "t-vol1", "t-vol1"
		row.CreatedAt = &past
		if row, err = repo.Insert(ctx, row); err != nil {
			t.Fatal(err)
		}
		return ps, row
	}
	volume := func(t *testing.T, row *cloud.CloudResource) map[string]any {
		t.Helper()
		got, err := repo.FindByID(ctx, row.ID)
		if err != nil || got == nil {
			t.Fatalf("the row is gone: %v", err)
		}
		if got.ExternalID != row.ExternalID || got.MovingSince != nil || got.CreatedAt == nil || !got.CreatedAt.Equal(*row.CreatedAt) {
			t.Fatalf("row = %+v, want it on %s, unmarked, created %s", got, row.ExternalID, row.CreatedAt)
		}
		vol, _ := got.Data["volume"].(map[string]any)
		return vol
	}

	t.Run("attached to another server", func(t *testing.T) {
		f := &rowsPVE{moveTo: newVol}
		ps, row := seed(t, f)
		if err := h.AttachVolumeRow(ctx, ps, es, proj, row, 101, "102"); err != nil {
			t.Fatal(err)
		}
		h.ReconcileVolumeRows(ctx, ps, es, proj) // as the ATTACH action does next
		if row.ExternalID != newVol {
			t.Fatalf("the row is on %s, want %s", row.ExternalID, newVol)
		}
		if vol := volume(t, row); vol["name"] != "t-vol1" || vol["status"] != "in-use" || asFloat(vol["vmid"]) != 102 || vol["slot"] != "scsi1" {
			t.Fatalf("volume after the attach: %+v", vol)
		}
		rows, err := repo.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeVolume)
		if err != nil || len(rows) != 3 {
			t.Fatalf("want the two boot disks and the volume, one row each: %+v, %v", rows, err)
		}
		if n, err := db.C("cloudResourceHistory").Count(ctx, pgdoc.M{}); err != nil || n != 0 {
			t.Fatalf("no row may be archived by an attach: %d, %v", n, err)
		}
		// Detached again: the volid stays, and so does the name.
		f.set(map[int]map[string]string{
			101: {"scsi0": "local-zfs:vm-101-disk-0,size=10G"},
			102: {"scsi0": "local-zfs:vm-102-disk-0,size=10G", "unused0": newVol + ",size=5G"},
		})
		h.ReconcileVolumeRows(ctx, ps, es, proj)
		if vol := volume(t, row); vol["name"] != "t-vol1" || vol["status"] != "available" {
			t.Fatalf("volume after the detach: %+v", vol)
		}
	})

	// A sync between the reassign and the follow sees the old volid gone. The move mark keeps the row; without it the
	// row was archived there and the follow found nothing to keep.
	t.Run("a sync during the move", func(t *testing.T) {
		f := &rowsPVE{moveTo: newVol}
		ps, row := seed(t, f)
		f.afterMove = func() { h.ReconcileVolumeRows(ctx, ps, es, proj) }
		if err := h.AttachVolumeRow(ctx, ps, es, proj, row, 101, "102"); err != nil {
			t.Fatal(err)
		}
		h.ReconcileVolumeRows(ctx, ps, es, proj)
		if vol := volume(t, row); row.ExternalID != newVol || vol["name"] != "t-vol1" {
			t.Fatalf("row %s after a sync during the move: %+v", row.ExternalID, vol)
		}
		if rows, err := repo.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeVolume); err != nil || len(rows) != 3 {
			t.Fatalf("want one row a disk: %+v, %v", rows, err)
		}
	})

	// The reassign ran but its task answered an error (a wait that ran out while PVE finished): the disk is on the
	// other server all the same, the row follows and the attach is a success.
	t.Run("the disk moved despite an error", func(t *testing.T) {
		f := &rowsPVE{moveTo: newVol, taskFails: true}
		ps, row := seed(t, f)
		if err := h.AttachVolumeRow(ctx, ps, es, proj, row, 101, "102"); err != nil {
			t.Fatalf("the disk is on its new server: %v", err)
		}
		h.ReconcileVolumeRows(ctx, ps, es, proj)
		if vol := volume(t, row); row.ExternalID != newVol || vol["name"] != "t-vol1" {
			t.Fatalf("row %s: %+v", row.ExternalID, vol)
		}
		if n, err := db.C("cloudResourceHistory").Count(ctx, pgdoc.M{}); err != nil || n != 0 {
			t.Fatalf("no row may be archived: %d, %v", n, err)
		}
	})

	// The follow waits only for the cluster's list to catch up with a VM's name. Anything else that keeps the
	// project's disks from being listed can last (here a backup that locks a server once the disk has moved), so the
	// follow reads the list once and gives up, as it always did.
	t.Run("the disks cannot be listed for another reason than the list's lag", func(t *testing.T) {
		f := &rowsPVE{moveTo: newVol}
		ps, row := seed(t, f)
		f.afterMove = func() {
			f.mu.Lock()
			f.vms[102]["lock"], f.listReads = "backup", 0
			f.mu.Unlock()
		}
		if err := h.AttachVolumeRow(ctx, ps, es, proj, row, 101, "102"); err != nil || f.listReads != 1 {
			t.Fatalf("attach: %v after %d reads of the VM list since the move, want it done after one", err, f.listReads)
		}
	})

	// A refused attach leaves the disk where it was: the row stays on its volid, and the mark is off.
	t.Run("attach failed", func(t *testing.T) {
		f := &rowsPVE{moveTo: newVol, moveFails: true}
		ps, row := seed(t, f)
		if err := h.AttachVolumeRow(ctx, ps, es, proj, row, 101, "102"); err == nil {
			t.Fatal("a failed move answered success")
		}
		h.ReconcileVolumeRows(ctx, ps, es, proj)
		if vol := volume(t, row); row.ExternalID != oldVol || vol["name"] != "t-vol1" {
			t.Fatalf("row %s after a failed attach: %+v", row.ExternalID, vol)
		}
	})
}

// The handlers themselves, over POST /project/{id}/cloud/{resourceId}/action: each must end with the call that keeps
// the rows equal to the disks. Without the ATTACH handler's AttachVolumeRow the volume's row is archived (D4); without
// the reconcile after REBUILD and ROLLBACK_SNAPSHOT the row of the disk that is gone stays (D3).
func TestVolumeActionsKeepRowsEqualDisks(t *testing.T) {
	ctx := context.Background()
	const sub = "owner-sub"
	const boot, vol = "local-zfs:vm-101-disk-0", "local-zfs:vm-101-disk-1"

	// setup answers the rows' repo, row ids by external id, the request to an action (no body: the delete) and the
	// reconcile a sync runs.
	setup := func(t *testing.T, f *rowsPVE, vms map[int]map[string]string) (*cloud.Repo, map[string]string, func(rowID, body string) *httptest.ResponseRecorder, func()) {
		t.Helper()
		db := freshPG(t)
		orgRepo, billingRepo, users, repo := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db), cloud.NewRepo(db)
		esSvc := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key"))
		h := project.NewHandler(project.NewService(project.NewRepo(db), orgRepo, billingRepo, users, nil), project.NewPolicy(org.NewPolicy(orgRepo)),
			org.NewService(orgRepo, billingRepo, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), billingRepo, repo, esSvc, nil, nil, "r")
		ps := f.service(t)
		f.set(vms)
		h.SetProxmox(func(*externalservice.ExternalService) (*pve.Service, error) { return ps, nil })
		router := chi.NewRouter()
		h.Routes(router)
		for coll, doc := range map[string]pgdoc.M{
			"users":                {"sub": sub, "email": "o@example.org"},
			"organization":         {"_id": "o1", "name": "o"},
			"organization_members": {"organizationId": "o1", "sub": sub, "roles": []string{"OWNER"}},
			"externalService": {"_id": "svc", "name": "pve", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
				"config": pgdoc.M{"provider": "proxmox", "templates": pgdoc.M{"debian-12": pgdoc.M{"vmid": float64(9000), "node": "pve1"}}}},
			"project": {"_id": "p1", "name": "p", "status": project.StatusEnabled, "organizationId": "o1",
				"memberships": []pgdoc.M{{"sub": sub, "role": project.RoleOwner}},
				"services":    []any{pgdoc.M{"serviceId": "svc", "provider": "proxmox", "region": "r", "pool": "pc-p1"}}},
		} {
			mustInsert(t, db, coll, doc)
		}
		// The rows as a sync left them, plus the SERVER rows the actions run on.
		reconcile := func() {
			h.ReconcileVolumeRows(ctx, ps, &externalservice.ExternalService{ID: "svc"}, &project.Project{ID: "p1"})
		}
		reconcile()
		ids := map[string]string{}
		for id := range vms {
			row, err := repo.Insert(ctx, &cloud.CloudResource{ServiceID: "svc", ProjectID: "p1", Region: "r", Type: cloud.TypeServer,
				ExternalID: strconv.Itoa(id), Data: map[string]any{"server": map[string]any{"name": "srv" + strconv.Itoa(id)}}})
			if err != nil {
				t.Fatal(err)
			}
			ids[row.ExternalID] = row.ID
		}
		rows, err := repo.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeVolume)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			ids[r.ExternalID] = r.ID
		}
		return repo, ids, func(rowID, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "/project/p1/cloud/"+rowID+"/action", strings.NewReader(body))
			if body == "" { // no action: the resource's delete
				req = httptest.NewRequest(http.MethodDelete, "/project/p1/cloud/"+rowID, nil)
			}
			req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: sub}))
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w
		}, reconcile
	}
	// volumes answers volid → row id.
	volumes := func(t *testing.T, repo *cloud.Repo) map[string]string {
		t.Helper()
		rows, err := repo.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeVolume)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range rows {
			out[r.ExternalID] = r.ID
		}
		return out
	}

	t.Run("ATTACH to another server keeps the row", func(t *testing.T) {
		f := &rowsPVE{}
		repo, ids, act, _ := setup(t, f, map[int]map[string]string{
			101: {"scsi0": boot + ",size=10G", "unused0": vol + ",size=5G"},
			102: {"scsi0": "local-zfs:vm-102-disk-0,size=10G"},
		})
		if w := act(ids[vol], `{"action":"ATTACH","data":{"serverId":"`+ids["102"]+`"}}`); w.Code != http.StatusOK {
			t.Fatalf("attach: %d %s", w.Code, w.Body.String())
		}
		got := volumes(t, repo)
		if len(got) != 3 || got["local-zfs:vm-102-disk-1"] != ids[vol] {
			t.Fatalf("rows %v: want the volume's row %s on the disk's new volid", got, ids[vol])
		}
	})

	// For seconds after a server's create the cluster's list still shows its build name, and while the list and a
	// VM's config disagree on the name the project's disks cannot be listed. The attach moved the disk all the same.
	// Its follow gave up at the first list it could not read, so the row did not get the disk's new volid, and the
	// next reconcile that could list the disks took the volume for gone: the row archived, a new one for the new
	// volid, as in D4. The follow asks again. Here the list catches up after one more read once the disk has moved:
	// without the retry that read is the follow's, and the action's own reconcile, which reads next, replaces the row.
	t.Run("ATTACH to a server the list still shows under its build name keeps the row", func(t *testing.T) {
		f := &rowsPVE{}
		repo, ids, act, _ := setup(t, f, map[int]map[string]string{
			101: {"scsi0": boot + ",size=10G", "unused0": vol + ",size=5G"},
			102: {"scsi0": "local-zfs:vm-102-disk-0,size=10G"},
		})
		f.mu.Lock()
		f.listName = map[int]string{102: "pc-build-1764554400-0123456789ab"}
		f.mu.Unlock()
		f.afterMove = func() {
			f.mu.Lock()
			f.lagReads = 1
			f.mu.Unlock()
		}
		if w := act(ids[vol], `{"action":"ATTACH","data":{"serverId":"`+ids["102"]+`"}}`); w.Code != http.StatusOK {
			t.Fatalf("attach: %d %s", w.Code, w.Body.String())
		}
		const moved = "local-zfs:vm-102-disk-1"
		if got := volumes(t, repo); len(got) != 3 || got[moved] != ids[vol] {
			t.Fatalf("rows %v: the disk is %s now, and the volume's row %s did not follow it there (another id on it: the row was replaced)", got, moved, ids[vol])
		}
	})

	// A server's delete keeps its data volumes unless told otherwise: each moves to the project's holder and gets a
	// new volid there. Its row was archived and the sync inserted one for the new volid, so the tenant found a new,
	// unnamed volume under a new id after the delete (#663). The row follows the disk, as after an attach: the delete
	// marks it as moving first, and no mark is left when the delete is over, however it ended.
	const held = "local-zfs:vm-200-disk-0" // the volume's volid on the holder
	// deleting is server 101 with the data volume, named by the tenant, and the project's holder. It answers the
	// volume's row and the server's delete.
	deleting := func(t *testing.T, f *rowsPVE, more map[string]string) (*cloud.Repo, map[string]string, *cloud.CloudResource, func() int, func()) {
		t.Helper()
		disks := map[string]string{"scsi0": boot + ",size=10G", "scsi1": vol + ",size=5G"}
		maps.Copy(disks, more)
		repo, ids, act, reconcile := setup(t, f, map[int]map[string]string{101: disks, 200: {"tags": "pc-holder;proxcloud"}})
		row, err := repo.FindByID(ctx, ids[vol])
		if err != nil || row == nil {
			t.Fatalf("the volume's row: %+v, %v", row, err)
		}
		v, _ := row.Data["volume"].(map[string]any)
		v[pve.VolumeLabel], v["name"] = "t-vol1", "t-vol1"
		if row, err = repo.Insert(ctx, row); err != nil {
			t.Fatal(err)
		}
		return repo, ids, row, func() int { return act(ids["101"], "").Code }, reconcile
	}
	// mark answers the row's move mark, nil for none.
	mark := func(t *testing.T, repo *cloud.Repo, id string) *time.Time {
		t.Helper()
		row, err := repo.FindByID(ctx, id)
		if err != nil || row == nil {
			t.Fatalf("row %s: %+v, %v", id, row, err)
		}
		return row.MovingSince
	}
	// followed: the volume's row is the project's only volume row, on the disk's new volid, with its id and its name.
	followed := func(t *testing.T, repo *cloud.Repo, id string) {
		t.Helper()
		if got := volumes(t, repo); len(got) != 1 || got[held] != id {
			t.Fatalf("rows %v: want only the data volume's row %s, on the disk's new volid", got, id)
		}
		row, err := repo.FindByID(ctx, id)
		if err != nil || row == nil || row.MovingSince != nil {
			t.Fatalf("the kept volume's row must be unmarked: %+v, %v", row, err)
		}
		if v, _ := row.Data["volume"].(map[string]any); v["name"] != "t-vol1" || v["status"] != "available" {
			t.Fatalf("the kept volume must keep its name: %+v", v)
		}
	}
	t.Run("DELETE of a server keeps its data volume's row", func(t *testing.T) {
		repo, ids, _, del, _ := deleting(t, &rowsPVE{}, nil)
		if code := del(); code != http.StatusAccepted {
			t.Fatalf("delete: %d", code)
		}
		followed(t, repo, ids[vol])
	})
	// The rows say which disk is the boot disk as of the last sync, which can be from before the VM's boot order was
	// changed, or from a release that went by the slot's name. The delete asks Proxmox, so the data volume's row follows
	// its disk all the same, and the boot disk's is not marked.
	t.Run("DELETE of a server keeps the row of a data volume that an old sync called bootable", func(t *testing.T) {
		f := &rowsPVE{}
		repo, ids, row, del, _ := deleting(t, f, nil)
		v, _ := row.Data["volume"].(map[string]any)
		v["bootable"] = true
		if _, err := repo.Insert(ctx, row); err != nil {
			t.Fatal(err)
		}
		f.afterMove = func() {
			if r, err := repo.FindByID(ctx, ids[boot]); err != nil || r == nil || r.MovingSince != nil {
				t.Errorf("the boot disk's row: %+v, %v, want it unmarked", r, err)
			}
		}
		if code := del(); code != http.StatusAccepted {
			t.Fatalf("delete: %d", code)
		}
		followed(t, repo, ids[vol])
	})
	// The task poller syncs the project after the tasks the delete itself makes. A sync between the disk's move and
	// the follow sees the old volid gone: without the mark it archived the row there, and the volume got a new id.
	t.Run("DELETE of a server keeps the row through a sync during the delete", func(t *testing.T) {
		f := &rowsPVE{}
		repo, ids, _, del, reconcile := deleting(t, f, nil)
		f.afterMove = reconcile
		if code := del(); code != http.StatusAccepted {
			t.Fatalf("delete: %d", code)
		}
		followed(t, repo, ids[vol])
	})
	// A delete that died between its mark and its clear left the mark. Past MoveKeepFor it is a dead move's, as it is
	// for a retype and an attach: the retried delete takes it over, and the row follows.
	t.Run("DELETE of a server takes over the mark a dead move left", func(t *testing.T) {
		repo, ids, row, del, _ := deleting(t, &rowsPVE{}, nil)
		dead := time.Now().UTC().Add(-cloud.MoveKeepFor - time.Minute)
		if err := repo.MarkMoving(ctx, row, &dead); err != nil {
			t.Fatal(err)
		}
		if code := del(); code != http.StatusAccepted {
			t.Fatalf("delete: %d", code)
		}
		followed(t, repo, ids[vol])
	})
	// What the follow cannot be sure of it leaves alone: the volume then gets a new row, as before the row followed.
	for name, spoil := range map[string]func(t *testing.T, f *rowsPVE, repo *cloud.Repo, row *cloud.CloudResource){
		"another move's mark is on the row": func(t *testing.T, _ *rowsPVE, repo *cloud.Repo, row *cloud.CloudResource) {
			now := time.Now().UTC()
			if err := repo.MarkMoving(ctx, row, &now); err != nil {
				t.Fatal(err)
			}
		},
		"the disk in the holder's slot has another size": func(_ *testing.T, f *rowsPVE, _ *cloud.Repo, _ *cloud.CloudResource) {
			f.afterMove = func() { f.resize(200, "unused0", held+",size=6G") }
		},
		"the row went during the delete": func(t *testing.T, f *rowsPVE, repo *cloud.Repo, row *cloud.CloudResource) {
			f.afterMove = func() {
				if err := repo.DeleteAndArchive(ctx, row, time.Now().UTC()); err != nil {
					t.Error(err)
				}
			}
		},
	} {
		t.Run("DELETE of a server leaves a volume a new row when "+name, func(t *testing.T) {
			f := &rowsPVE{}
			repo, ids, row, del, _ := deleting(t, f, nil)
			spoil(t, f, repo, row)
			if code := del(); code != http.StatusAccepted {
				t.Fatalf("delete: %d", code)
			}
			got := volumes(t, repo)
			if len(got) != 1 || got[held] == "" || got[held] == ids[vol] {
				t.Fatalf("rows %v: want one new row on the disk's new volid", got)
			}
			if since := mark(t, repo, got[held]); since != nil {
				t.Fatalf("the new row is marked: %s", since)
			}
		})
	}
	// The rename removes a row under the new volid, with no history entry. Only the row a sync made of this disk
	// while the delete ran may go. Any other is somebody's volume row: it keeps its id and its project, and the kept
	// volume's row does not follow.
	for name, squat := range map[string]func(f *rowsPVE, insert func(project string, created time.Time)){
		"another project's": func(f *rowsPVE, insert func(string, time.Time)) {
			f.afterMove = func() { insert("p2", time.Now().UTC()) } // as new as a sync's: only its project tells
		},
		"an older one of the project": func(_ *rowsPVE, insert func(string, time.Time)) {
			insert("p1", time.Now().UTC().Add(-time.Hour))
		},
	} {
		t.Run("DELETE of a server leaves a row under the new volid that is "+name, func(t *testing.T) {
			f := &rowsPVE{}
			repo, ids, _, del, _ := deleting(t, f, nil)
			var there *cloud.CloudResource
			squat(f, func(project string, created time.Time) {
				var err error
				if there, err = repo.Insert(ctx, &cloud.CloudResource{ServiceID: "svc", ProjectID: project, Region: "r", Type: cloud.TypeVolume,
					ExternalID: held, CreatedAt: &created, Data: map[string]any{"volume": map[string]any{"name": "theirs"}}}); err != nil {
					t.Error(err)
				}
			})
			if code := del(); code != http.StatusAccepted {
				t.Fatalf("delete: %d", code)
			}
			got, err := repo.FindByServiceIDAndExternalID(ctx, "svc", held)
			if err != nil || there == nil || got == nil || got.ID != there.ID || got.ProjectID != there.ProjectID {
				t.Fatalf("the row under %s: %+v, %v, want the one that was there: %+v", held, got, err, there)
			}
			if old, err := repo.FindByID(ctx, ids[vol]); err != nil || old != nil {
				t.Fatalf("the kept volume's row must go with the server's, as before: %+v, %v", old, err)
			}
		})
	}
	// The server could not be destroyed after its volume had moved: the volume is on the holder all the same, and
	// its row follows.
	t.Run("DELETE that fails after the move still has the row follow", func(t *testing.T) {
		repo, ids, _, del, _ := deleting(t, &rowsPVE{keepVMs: true}, nil)
		if code := del(); code == http.StatusAccepted {
			t.Fatal("a failed delete answered 202")
		}
		got := volumes(t, repo)
		if len(got) != 2 || got[held] != ids[vol] || got[boot] != ids[boot] || mark(t, repo, ids[vol]) != nil {
			t.Fatalf("rows %v: want the volume's row %s on the holder, unmarked, and the boot disk's", got, ids[vol])
		}
	})
	// A delete ends the marks it set and no other. A retype or an attach of the same volume takes no lock the delete
	// holds, so a mark can be another request's: set before the delete, or over the delete's own while it runs.
	t.Run("DELETE that fails clears its own marks only", func(t *testing.T) {
		const vol2 = "local-zfs:vm-101-disk-2"
		theirs := time.Now().UTC().Truncate(time.Millisecond)
		repo, ids, _, del, _ := deleting(t, &rowsPVE{moveFails: true}, map[string]string{"scsi2": vol2 + ",size=6G"})
		if err := repo.MarkMoving(ctx, &cloud.CloudResource{ID: ids[vol2]}, &theirs); err != nil {
			t.Fatal(err)
		}
		if code := del(); code == http.StatusAccepted {
			t.Fatal("a failed delete answered 202")
		}
		if since := mark(t, repo, ids[vol]); since != nil {
			t.Fatalf("the delete left its mark: %s", since)
		}
		if since := mark(t, repo, ids[vol2]); since == nil || !since.Equal(theirs) {
			t.Fatalf("the delete touched a mark set before it: %v, want %s", since, theirs)
		}
	})
	t.Run("DELETE that fails leaves a mark set over its own", func(t *testing.T) {
		theirs := time.Now().UTC().Add(time.Second).Truncate(time.Millisecond)
		f := &rowsPVE{keepVMs: true}
		repo, ids, row, del, _ := deleting(t, f, nil)
		f.afterMove = func() {
			f.resize(200, "unused0", held+",size=6G") // so the row is not followed, and its mark is the deferred clear's
			if err := repo.MarkMoving(ctx, row, &theirs); err != nil {
				t.Error(err)
			}
		}
		if code := del(); code == http.StatusAccepted {
			t.Fatal("a failed delete answered 202")
		}
		if since := mark(t, repo, ids[vol]); since == nil || !since.Equal(theirs) {
			t.Fatalf("the delete cleared a mark it did not set: %v, want %s", since, theirs)
		}
	})

	rebuild := func(t *testing.T, f *rowsPVE) (*cloud.Repo, map[string]string) {
		t.Helper()
		repo, ids, act, _ := setup(t, f, map[int]map[string]string{
			101: {"scsi0": boot + ",size=20G", "scsi1": vol + ",size=30G"},
			102: {"scsi0": "local-zfs:vm-102-disk-0,size=10G"},
		})
		if w := act(ids["101"], `{"action":"REBUILD","data":{"imageId":"debian-12"}}`); w.Code != http.StatusOK {
			t.Fatalf("rebuild: %d %s", w.Code, w.Body.String())
		}
		return repo, ids
	}
	t.Run("REBUILD archives the old boot disk's row", func(t *testing.T) {
		repo, ids := rebuild(t, &rowsPVE{})
		got := volumes(t, repo)
		if _, stays := got[boot]; stays || len(got) != 3 || got[vol] != ids[vol] || got["local-zfs:vm-101-disk-2"] == "" {
			t.Fatalf("rows %v: want the new boot disk, the data disk and server 102's, and no row for %s", got, boot)
		}
	})
	// The clone waits for the template's lock and is asked for again: only while 9000 is still the image's template.
	t.Run("REBUILD whose clone is asked for again", func(t *testing.T) {
		rebuild(t, &rowsPVE{lockedClones: 1})
	})
	t.Run("REBUILD whose clone is asked for again, the image gone", func(t *testing.T) {
		f := &rowsPVE{lockedClones: 1, imageGone: true}
		repo, ids, act, _ := setup(t, f, map[int]map[string]string{101: {"scsi0": boot + ",size=20G"}})
		w := act(ids["101"], `{"action":"REBUILD","data":{"imageId":"debian-12"}}`)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "is no longer available") {
			t.Fatalf("rebuild from a VM that is no template: %d %s", w.Code, w.Body.String())
		}
		if got := volumes(t, repo); len(got) != 1 || got[boot] != ids[boot] || len(f.vms) != 1 {
			t.Fatalf("rows %v, VMs %v: want the server as it was", got, f.vms)
		}
	})
	// Another server of the project is under a backup: the project's disks cannot be listed, so the reconcile does
	// not run. The rebuild destroyed the old boot disk itself, and its row goes all the same. The new disk's row
	// waits for the next sync.
	t.Run("REBUILD while another server is locked", func(t *testing.T) {
		f := &rowsPVE{}
		f.afterMove = func() { // from the swap on, so the fixture's own first sync still runs
			f.mu.Lock()
			f.vms[102]["lock"] = "backup"
			f.mu.Unlock()
		}
		repo, ids := rebuild(t, f)
		got := volumes(t, repo)
		if _, stays := got[boot]; stays || len(got) != 2 || got[vol] != ids[vol] {
			t.Fatalf("rows %v: want the old boot disk's row gone and the others untouched", got)
		}
	})

	t.Run("ROLLBACK_SNAPSHOT archives the row of a disk the snapshot does not have", func(t *testing.T) {
		f := &rowsPVE{snap: map[string]string{"scsi0": boot + ",size=20G"}}
		repo, ids, act, _ := setup(t, f, map[int]map[string]string{101: {"scsi0": boot + ",size=20G", "scsi1": vol + ",size=30G"}})
		if w := act(ids["101"], `{"action":"ROLLBACK_SNAPSHOT","data":{"name":"s1"}}`); w.Code != http.StatusOK {
			t.Fatalf("rollback: %d %s", w.Code, w.Body.String())
		}
		if got := volumes(t, repo); len(got) != 1 || got[boot] != ids[boot] {
			t.Fatalf("rows %v: want only the boot disk's row", got)
		}
	})
}
