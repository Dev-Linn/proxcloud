package pve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// heldVolumes is a guard over the fake VM's volumes: on the server since before any archive.
func heldVolumes(context.Context, VMConfig, VMConfig) (map[string]RestoreVolume, error) {
	return map[string]RestoreVolume{
		"z:vm-101-disk-0": {Name: "web-scsi0", Since: time.Unix(1, 0)},
		"z:vm-101-disk-1": {Name: "web-scsi1", Since: time.Unix(1, 0)},
	}, nil
}

// backupCluster fakes VM 101 on pve1 (pool tp-p1) with one archive of p1 and one of another project on nas-backup.
type backupCluster struct {
	s         *Service
	vzdump    url.Values
	restored  url.Values
	deleted   []string
	stopped   int
	started   int
	cfg       string
	archive   string
	deny      string // the route answering 403
	taskErr   string // what a task ends with, "" = OK
	active    string // the active qmrestore tasks, as JSON
	leftovers string // the VM's volumes on storage z, as JSON
	order     []string
	qmp       string // qmpstatus the VM reports, running when empty
	storeDown bool   // the backup store answers its listing with an error
	replica   int    // how many more listings still show job 101-0 being removed
	afterCfg  string // the config a restore leaves, when it differs
	// requestHook optionally observes/answers one fake HTTP request; nil preserves every existing route.
	requestHook func(http.ResponseWriter, *http.Request) bool
	// destroyedAfter is how many archives were gone when the VM was destroyed, -1 while it stands.
	destroyedAfter int
}

func newBackupCluster(t *testing.T) *backupCluster {
	const upid = "UPID:pve1:0:0:0:x:101:u:"
	b := &backupCluster{
		destroyedAfter: -1,
		active:         "[]",
		leftovers:      "[]",
		cfg:            `{"scsi0":"z:vm-101-disk-0,size=8G","net0":"virtio=AA:BB,bridge=v1,firewall=1","ide2":"z:vm-101-cloudinit,media=cdrom"}`,
		archive:        "scsi0: z:vm-101-disk-0,size=8G\nnet0: virtio=AA:BB,bridge=v1,firewall=1\n#qmdump#map:scsi0:drive-scsi0:z:raw:\n\n[snap]\nscsi5: z:old\n",
	}
	task := func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, `{"data":%q}`, upid) }
	guard := func(route string, next func(http.ResponseWriter, *http.Request)) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			if b.deny == route {
				http.Error(w, "Permission check failed", http.StatusForbidden)
				return
			}
			next(w, r)
		}
	}
	routes := map[string]func(http.ResponseWriter, *http.Request){
		"GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("type") == "storage" {
				fmt.Fprint(w, `{"data":[{"type":"storage","storage":"z","node":"pve1","status":"available","maxdisk":100,"disk":1}]}`)
				return
			}
			fmt.Fprint(w, `{"data":[{"type":"qemu","vmid":101,"node":"pve1","pool":"tp-p1","name":"web","status":"running"}]}`)
		},
		"GET /api2/json/storage": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"data":[{"storage":"z","type":"zfspool","content":"images"}]}`)
		},
		"GET /api2/json/nodes/pve1/storage/z/content": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"data":%s}`, b.leftovers)
		},
		"POST /api2/json/nodes/pve1/qemu/101/config": func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			b.order = append(b.order, "config "+r.PostForm.Encode())
			task(w, r)
		},
		"GET /api2/json/nodes/pve1/qemu/101/status/current": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"data":{"status":"running","qmpstatus":%q,"name":"web"}}`, b.qmp)
		},
		"GET /api2/json/nodes/pve1/qemu/101/config": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"data":%s}`, b.cfg)
		},
		"GET /api2/json/nodes/pve1/storage/nas-backup/content": func(w http.ResponseWriter, _ *http.Request) {
			if b.storeDown {
				http.Error(w, "storage 'nas-backup' is not online", http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, `{"data":[
				{"volid":"nas-backup:backup/old","ctime":10,"size":5,"notes":"proxcloud project=p1 server=web"},
				{"volid":"nas-backup:backup/new","ctime":20,"size":6,"notes":"proxcloud project=p1 server=web"},
				{"volid":"nas-backup:backup/theirs","ctime":30,"size":7,"notes":"proxcloud project=p11 server=web"},
				{"volid":"nas-backup:backup/manual","ctime":40,"size":8}]}`)
		},
		"POST /api2/json/nodes/pve1/vzdump": guard("vzdump", func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			b.vzdump = r.PostForm
			task(w, r)
		}),
		"GET /api2/json/nodes/pve1/vzdump/extractconfig": guard("extract", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"data":%q}`, b.archive)
		}),
		"POST /api2/json/nodes/pve1/qemu": guard("restore", func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			b.restored = r.PostForm
			b.order = append(b.order, "restore")
			if b.afterCfg != "" {
				b.cfg = b.afterCfg
			}
			task(w, r)
		}),
		"GET /api2/json/cluster/replication": func(w http.ResponseWriter, _ *http.Request) {
			if b.replica == 0 {
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			b.replica--
			fmt.Fprint(w, `{"data":[{"id":"101-0","guest":101,"target":"pve2","remove_job":"full"}]}`)
		},
		"DELETE /api2/json/nodes/pve1/qemu/101": func(w http.ResponseWriter, r *http.Request) {
			b.destroyedAfter = len(b.deleted)
			task(w, r)
		},
		"POST /api2/json/nodes/pve1/qemu/101/status/stop": guard("stop", func(w http.ResponseWriter, r *http.Request) {
			b.stopped++
			b.order = append(b.order, "stop")
			task(w, r)
		}),
		"GET /api2/json/nodes/pve1/tasks": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("source") != "active" || r.URL.Query().Get("vmid") != "101" || r.URL.Query().Get("typefilter") != "qmrestore" {
				t.Errorf("task query %v", r.URL.Query())
			}
			fmt.Fprintf(w, `{"data":%s}`, b.active)
		},
		"POST /api2/json/nodes/pve1/qemu/101/status/start": func(w http.ResponseWriter, r *http.Request) {
			b.started++
			task(w, r)
		},
		"DELETE /api2/json/nodes/pve1/storage/nas-backup/content/nas-backup:backup/old": guard("delete", func(w http.ResponseWriter, r *http.Request) {
			b.deleted = append(b.deleted, "old")
			b.order = append(b.order, "archive")
			task(w, r)
		}),
		"DELETE /api2/json/nodes/pve1/storage/nas-backup/content/nas-backup:backup/new": func(w http.ResponseWriter, r *http.Request) {
			b.deleted = append(b.deleted, "new")
			task(w, r)
		},
		"GET /api2/json/nodes": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"data":[{"node":"pve2","status":"offline"},{"node":"pve1","status":"online"}]}`)
		},
		"GET /api2/json/nodes/pve1/tasks/" + upid + "/status": func(w http.ResponseWriter, _ *http.Request) {
			if b.taskErr != "" {
				fmt.Fprintf(w, `{"data":{"status":"stopped","exitstatus":%q}}`, b.taskErr)
				return
			}
			fmt.Fprint(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
		},
	}
	for path, route := range routes {
		routes[path] = func(w http.ResponseWriter, r *http.Request) {
			if b.requestHook != nil && b.requestHook(w, r) {
				return
			}
			route(w, r)
		}
	}
	_, c := fakePVE(t, routes)
	b.s = &Service{C: c, ServiceID: "svc", PoolPrefix: "tp-"}
	return b
}

func wantConflict(t *testing.T, err error, part string) {
	t.Helper()
	var ce *ConflictError
	if !errors.As(err, &ce) || !strings.Contains(ce.Msg, part) {
		t.Fatalf("want a conflict with %q, got %v", part, err)
	}
}

var goodStore = StorageCapability{Shared: true, Content: []string{"backup"}, Nodes: map[string]StorageNodeState{"pve1": {Active: true, Total: 100 << 30, Avail: 90 << 30}}}

func TestBackupOwnership(t *testing.T) {
	b := newBackupCluster(t)
	ctx := context.Background()
	got, err := b.s.ListServerBackups(ctx, "p1", "101", "nas-backup")
	if err != nil || len(got) != 2 || got[0].ID != "nas-backup:backup/new" || got[1].SizeBytes != 5 {
		t.Fatalf("only this project's archives, newest first: %+v %v", got, err)
	}
	for _, id := range []string{"nas-backup:backup/theirs", "nas-backup:backup/manual", "nas-backup:backup/none", ""} {
		var del, res *NotFoundError
		_, err := b.s.RestoreServerBackup(ctx, "p1", "101", "nas-backup", id, heldVolumes)
		if derr := b.s.DeleteServerBackup(ctx, "p1", "101", "nas-backup", id); !errors.As(derr, &del) || !errors.As(err, &res) {
			t.Fatalf("backup %q is not this server's: want not found, got delete %v, restore %v", id, derr, err)
		}
	}
	if b.stopped != 0 || b.restored != nil || len(b.deleted) != 0 {
		t.Fatalf("a foreign archive must touch nothing: %+v", b)
	}
	// A VM in another project's pool does not resolve at all.
	if _, err := b.s.ListServerBackups(ctx, "p2", "101", "nas-backup"); err == nil {
		t.Fatal("another project's server must not resolve")
	}
	if err := b.s.CreateServerBackup(ctx, "p2", "101", "nas-backup", goodStore, 10); err == nil || b.vzdump != nil {
		t.Fatalf("another project's server must not be backed up: %v", err)
	}
	if err := b.s.DeleteServerBackup(ctx, "p2", "101", "nas-backup", "nas-backup:backup/old"); err == nil || len(b.deleted) != 0 {
		t.Fatalf("another project's archive must not go: %v", err)
	}
}

// On a store that two clusters share, both have a server 101 of the same project. Each one's archives name its provider,
// and neither lists, restores or deletes the other's. An archive from before the name is listed as it was.
func TestBackupsOfTheOtherClusterOnASharedStore(t *testing.T) {
	ctx := context.Background()
	shared := func(t *testing.T) *backupCluster {
		b := newBackupCluster(t)
		b.requestHook = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/storage/nas-backup/content") {
				return false
			}
			fmt.Fprint(w, `{"data":[
				{"volid":"nas-backup:backup/old","ctime":10,"size":5,"notes":"proxcloud project=p1 server=web"},
				{"volid":"nas-backup:backup/new","ctime":20,"size":6,"notes":"proxcloud project=p1 service=svc server=web"},
				{"volid":"nas-backup:backup/theirs","ctime":30,"size":7,"notes":"proxcloud project=p1 service=svc2 server=web"}]}`)
			return true
		}
		return b
	}
	b := shared(t)
	got, err := b.s.ListServerBackups(ctx, "p1", "101", "nas-backup")
	if err != nil || len(got) != 2 || got[0].ID != "nas-backup:backup/new" || got[1].ID != "nas-backup:backup/old" {
		t.Fatalf("list: %+v %v, want this cluster's archive and the one that names none", got, err)
	}
	var notFound *NotFoundError
	if _, err := b.s.RestoreServerBackup(ctx, "p1", "101", "nas-backup", "nas-backup:backup/theirs", heldVolumes); !errors.As(err, &notFound) || b.stopped != 0 {
		t.Fatalf("restore of the other cluster's archive: %v, %d stops", err, b.stopped)
	}
	for name, remove := range map[string]func(*Service) error{
		"server":  func(s *Service) error { return s.DeleteServerBackups(ctx, "p1", "101", "nas-backup") },
		"project": func(s *Service) error { return s.DeleteProjectBackups(ctx, "p1", "nas-backup") },
	} {
		b := shared(t) // a delete of theirs finds no route and fails
		if err := remove(b.s); err != nil || len(b.deleted) != 2 {
			t.Fatalf("delete with the %s: %v, gone %v, want this cluster's two", name, err, b.deleted)
		}
	}
}

func TestCreateServerBackup(t *testing.T) {
	b := newBackupCluster(t)
	ctx := context.Background()
	if err := b.s.CreateServerBackup(ctx, "p1", "101", "nas-backup", goodStore, 10); err != nil {
		t.Fatal(err)
	}
	if b.vzdump.Get("notes-template") != "proxcloud project=p1 service=svc server={{guestname}}" || b.vzdump.Get("storage") != "nas-backup" || b.vzdump.Get("vmid") != "101" {
		t.Fatalf("%v", b.vzdump)
	}
	if b.vzdump.Get("remove") != "0" || b.vzdump.Has("prune-backups") {
		t.Fatalf("the store's retention must not touch tenant archives: %v", b.vzdump)
	}
	b.vzdump = nil
	local := goodStore
	local.Shared = false
	wantConflict(t, b.s.CreateServerBackup(ctx, "p1", "101", "nas-backup", local, 10), "shared")
	images := goodStore
	images.Content = []string{"images"}
	wantConflict(t, b.s.CreateServerBackup(ctx, "p1", "101", "nas-backup", images, 10), "backup content")
	full := goodStore
	full.Nodes = map[string]StorageNodeState{"pve1": {Active: true, Total: 100 << 30, Avail: 12 << 30}}
	wantConflict(t, b.s.CreateServerBackup(ctx, "p1", "101", "nas-backup", full, 10), "no room")
	if b.vzdump != nil {
		t.Fatalf("a refused backup must not start: %v", b.vzdump)
	}
	b.deny = "vzdump"
	wantConflict(t, b.s.CreateServerBackup(ctx, "p1", "101", "nas-backup", goodStore, 10), "VM.Backup")
}

func TestCreateServerBackupRefusesUnavailableStorage(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		nodes         map[string]StorageNodeState
	}{
		{name: "inactive on every node", message: "active on at least one node", nodes: map[string]StorageNodeState{"pve1": {}}},
		{name: "active only on another node", message: "not available on this server's node", nodes: map[string]StorageNodeState{"pve2": {Active: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBackupCluster(t)
			store := goodStore
			store.Nodes = tc.nodes
			wantConflict(t, b.s.CreateServerBackup(context.Background(), "p1", "101", "nas-backup", store, 10), tc.message)
			if b.vzdump != nil {
				t.Fatal("a refused backup started")
			}
		})
	}
}

// A restore brings back the archive's tags, and those of a protection since removed would bring back its bill line.
func TestRestoreKeepsProtectionTags(t *testing.T) {
	b := newBackupCluster(t)
	b.cfg = `{"scsi0":"z:vm-101-disk-0,size=8G","net0":"virtio=AA:BB,bridge=v1,firewall=1","tags":"proxcloud"}`
	b.afterCfg = `{"scsi0":"z:vm-101-disk-0,size=8G","net0":"virtio=AA:BB,bridge=v1,firewall=1","tags":"pc-protected;pc-p-9;proxcloud"}`
	if _, err := b.s.RestoreServerBackup(context.Background(), "p1", "101", "nas-backup", "nas-backup:backup/old", heldVolumes); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.order, "config tags=proxcloud") {
		t.Fatalf("order %v", b.order)
	}
}

// pvesr removes a replica from the VM's config as it is then, so the volumes move only once it has.
func TestRetireServerWaitsForTheReplica(t *testing.T) {
	defer func(d time.Duration) { replicaRemovePoll = d }(replicaRemovePoll)
	replicaRemovePoll = time.Millisecond
	b := newBackupCluster(t)
	b.cfg = `{"scsi0":"z:vm-101-disk-0,size=8G","scsi1":"z:vm-101-disk-1,size=4G"}` // moving the disk finds no route
	b.replica = 3
	if _, err := b.s.RetireServer(context.Background(), "p1", "101", "nas-backup", true); err == nil || !strings.Contains(err.Error(), "keep the server's volumes") {
		t.Fatalf("got %v", err)
	}
	if b.replica != 0 {
		t.Fatalf("volumes moved with the replica still there, %d listings early", b.replica)
	}
}

func wantRestoreRefused(t *testing.T, b *backupCluster, part string) {
	t.Helper()
	_, err := b.s.RestoreServerBackup(context.Background(), "p1", "101", "nas-backup", "nas-backup:backup/old", heldVolumes)
	wantConflict(t, err, part)
}

func TestRestoreServerBackup(t *testing.T) {
	b := newBackupCluster(t)
	ctx := context.Background()
	at, err := b.s.RestoreServerBackup(ctx, "p1", "101", "nas-backup", "nas-backup:backup/old", heldVolumes)
	if err != nil || at.Unix() != 10 {
		t.Fatal(at, err)
	}
	if b.restored.Get("archive") != "nas-backup:backup/old" || b.restored.Get("force") != "1" || b.restored.Get("vmid") != "101" {
		t.Fatalf("%v", b.restored)
	}
	if b.stopped != 1 || b.started != 1 {
		t.Fatalf("a running server comes back running: stop %d start %d", b.stopped, b.started)
	}

	// A paused server has to stop as well, or PVE refuses to restore over it, and it does not come back running.
	b = newBackupCluster(t)
	b.qmp = "paused"
	if _, err := b.s.RestoreServerBackup(ctx, "p1", "101", "nas-backup", "nas-backup:backup/old", heldVolumes); err != nil {
		t.Fatal(err)
	}
	if b.stopped != 1 || b.started != 0 {
		t.Fatalf("paused: stop %d start %d", b.stopped, b.started)
	}

	// Without the privilege: refused at the config read, and the server was not even stopped.
	b = newBackupCluster(t)
	b.deny = "extract"
	wantRestoreRefused(t, b, "VM.Backup")
	if b.stopped != 0 || b.restored != nil {
		t.Fatalf("nothing may change: %+v", b)
	}

	// Refused by the restore itself: the server goes back up.
	b = newBackupCluster(t)
	b.deny = "restore"
	wantRestoreRefused(t, b, "VM.Backup")
	if b.stopped != 1 || b.started != 1 {
		t.Fatalf("stop %d start %d", b.stopped, b.started)
	}

	// A disk the archive lacks would be destroyed.
	b = newBackupCluster(t)
	b.cfg = `{"scsi0":"z:vm-101-disk-0,size=8G","scsi1":"z:vm-101-disk-1,size=4G","net0":"virtio=AA:BB,bridge=v1"}`
	wantRestoreRefused(t, b, "web-scsi1")
	b.cfg = `{"scsi0":"z:vm-101-disk-0,size=8G","unused0":"z:vm-101-disk-1","net0":"virtio=AA:BB,bridge=v1"}`
	wantRestoreRefused(t, b, "web-scsi1")
	b.cfg = `{"scsi0":"z:vm-101-disk-0,size=8G","net0":"virtio=CC:DD,bridge=v1"}`
	wantRestoreRefused(t, b, "network interfaces")
	if b.stopped != 0 || b.restored != nil {
		t.Fatalf("a refused restore changes nothing: %+v", b)
	}

	b = newBackupCluster(t)
	if cfg := parseVMConf(b.archive); cfg["scsi5"] != nil || cfg["scsi0"] == nil {
		t.Fatalf("a snapshot's section is not the current config: %+v", cfg)
	}
}

// The archive has scsi1=V1. V1 left, and V2 took its slot: all the forms of that must refuse by name.
func TestRestoreConflictVolumeIdentity(t *testing.T) {
	const archivedAt = 1000
	before, after := time.Unix(archivedAt-5, 0), time.Unix(archivedAt+5, 0)
	archive := parseVMConf("scsi0: z:vm-101-disk-0,size=8G\nscsi1: z:vm-101-disk-1,size=4G\nscsi2: z:vm-101-disk-2,backup=0,size=4G\n")
	boot := map[string]any{"scsi0": "z:vm-101-disk-0,size=8G"}
	with := func(kv ...string) VMConfig {
		cfg := VMConfig{}
		for k, v := range boot {
			cfg[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			cfg[kv[i]] = kv[i+1]
		}
		return cfg
	}
	for _, tt := range []struct {
		name string
		cur  VMConfig
		vols map[string]RestoreVolume
		want string // part of the refusal, "" = allowed
	}{
		{"same volume, row older than the backup", with("scsi1", "z:vm-101-disk-1,size=4G"),
			map[string]RestoreVolume{"z:vm-101-disk-1": {Name: "web-data", Since: before}}, ""},
		{"same volume in another slot", with("scsi7", "z:vm-101-disk-1,size=4G"),
			map[string]RestoreVolume{"z:vm-101-disk-1": {Name: "web-data", Since: before}}, ""},
		{"other volid on the archive's slot", with("scsi1", "z:vm-101-disk-3,size=4G"),
			map[string]RestoreVolume{"z:vm-101-disk-3": {Name: "new-data", Since: before}}, "new-data"},
		{"PVE reused the name for a disk made after the backup", with("scsi1", "z:vm-101-disk-1,size=4G"),
			map[string]RestoreVolume{"z:vm-101-disk-1": {Name: "new-data", Since: after}}, "new-data"},
		{"a disk the portal has no row for", with("scsi1", "z:vm-101-disk-1,size=4G"), nil, "scsi1"},
		{"a disk with backup=0 is not in the archive", with("scsi2", "z:vm-101-disk-2,size=4G"),
			map[string]RestoreVolume{"z:vm-101-disk-2": {Name: "scratch", Since: before}}, "scratch"},
		{"a detached disk stays refused", with("unused0", "z:vm-101-disk-1"),
			map[string]RestoreVolume{"z:vm-101-disk-1": {Name: "web-data", Since: before}}, "web-data"},
		{"the boot disk rolls back, even rebuilt", VMConfig{"scsi0": "z:vm-101-disk-9,size=8G"}, nil, ""},
		{"a boot disk the archive lacks", with("virtio0", "z:vm-101-disk-8,size=8G"), nil, "virtio0"},
		// V1 left after the backup, and a disk retyped onto this storage took its name: the row follows the disk and is old,
		// so only the time it took the name tells them apart (pveRestoreVolumes dates it from the retype).
		{"a disk retyped into a name the archive holds", with("scsi1", "z:vm-101-disk-1,size=4G"),
			map[string]RestoreVolume{"z:vm-101-disk-1": {Name: "moved-in", Since: after}}, "moved-in"},
		{"what a failed restore left: no NICs to compare, nothing to lose", VMConfig{"memory": "128"}, nil, ""},
		{"and with its leftovers listed", VMConfig{"memory": "128", "unused0": "z:vm-101-disk-0"}, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := restoreConflict(tt.cur, archive, archivedAt, tt.vols)
			if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// A boot disk is let through only when the archive brings a boot disk back on its slot: a slot that is only named in the
// archive's config (backup=0), or that held a data disk then, is no copy of it.
func TestRestoreConflictBootDisk(t *testing.T) {
	cur := parseVMConf("boot: order=sata0\nsata0: z:vm-101-disk-9,size=8G\n")
	for _, tt := range []struct{ name, archive, want string }{
		{"rebuilt since", "boot: order=sata0\nsata0: z:vm-101-disk-0,size=8G\n", ""},
		{"left out of the backup", "boot: order=sata0\nsata0: z:vm-101-disk-9,backup=0,size=8G\nscsi1: z:vm-101-disk-1,size=4G\n", "sata0"},
		{"the slot held a data disk", "boot: order=scsi0\nscsi0: z:vm-101-disk-0,size=8G\nsata0: z:vm-101-disk-1,size=4G\n", "sata0"},
	} {
		got := restoreConflict(cur, parseVMConf(tt.archive), 1000, nil)
		if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestRestoreGuard(t *testing.T) {
	ctx := context.Background()
	// A quota refusal arrives as is, with nothing stopped.
	b := newBackupCluster(t)
	refused := errors.New("quota")
	_, err := b.s.RestoreServerBackup(ctx, "p1", "101", "nas-backup", "nas-backup:backup/old", func(context.Context, VMConfig, VMConfig) (map[string]RestoreVolume, error) {
		return nil, refused
	})
	if !errors.Is(err, refused) || b.stopped != 0 || b.restored != nil {
		t.Fatalf("%v stopped=%d restored=%v", err, b.stopped, b.restored)
	}
	// What changed while the server stopped refuses too, and the server comes back.
	b = newBackupCluster(t)
	calls := 0
	_, err = b.s.RestoreServerBackup(ctx, "p1", "101", "nas-backup", "nas-backup:backup/old", func(ctx context.Context, cur, a VMConfig) (map[string]RestoreVolume, error) {
		if calls++; calls == 2 {
			return nil, refused
		}
		return heldVolumes(ctx, cur, a)
	})
	if !errors.Is(err, refused) || b.restored != nil || b.stopped != 1 || b.started != 1 {
		t.Fatalf("%v restored=%v stop %d start %d", err, b.restored, b.stopped, b.started)
	}
}

func TestRestoreDemand(t *testing.T) {
	cur := VMConfig{"cores": float64(2), "memory": "2048", "scsi0": "z:a,size=8G", "scsi1": "z:b,size=4G"}
	archive := parseVMConf("cores: 4\nsockets: 2\nmemory: current=8192\nscsi0: z:a,size=8G\nscsi1: z:c,size=20G\nscsi2: z:d,backup=0,size=100G\nunused0: z:e\n")
	if v, r, d := RestoreDemand(cur, archive); v != 6 || r != 6144 || d != 16 {
		t.Fatalf("vcpus %d ram %d disk %d", v, r, d)
	}
	if v, r, d := RestoreDemand(archive, cur); v != -6 || r != -6144 || d != -116 {
		t.Fatalf("a smaller archive frees: vcpus %d ram %d disk %d", v, r, d)
	}
}

// A retry first frees what a killed restore left on the storage, or the restore fails on those volumes. The token can only
// do that by listing the volume as a detached disk and dropping the entry.
func TestRestoreRetryPurgesLeftovers(t *testing.T) {
	retry := func(b *backupCluster) error {
		_, err := b.s.RestoreServerBackup(context.Background(), "p1", "101", "nas-backup", "nas-backup:backup/old", func(context.Context, VMConfig, VMConfig) (map[string]RestoreVolume, error) {
			return nil, nil
		})
		return err
	}
	b := newBackupCluster(t)
	b.cfg = `{"memory":"128","unused0":"z:vm-101-disk-0"}`
	b.leftovers = `[{"volid":"z:vm-101-cloudinit"}]`
	if err := retry(b); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop", "config delete=unused0", "config unused0=z%3Avm-101-cloudinit", "config delete=unused0", "restore"}
	if strings.Join(b.order, "|") != strings.Join(want, "|") {
		t.Fatalf("%v", b.order)
	}
	// Never under a restore still running: those volumes are its own.
	b = newBackupCluster(t)
	b.cfg = `{"memory":"128"}`
	b.leftovers = `[{"volid":"z:vm-101-disk-0"}]`
	b.active = `[{"upid":"u","type":"qmrestore","id":"101","status":"running"}]`
	wantConflict(t, retry(b), "being restored")
	if b.restored != nil || strings.Contains(strings.Join(b.order, "|"), "config") {
		t.Fatalf("%v", b.order)
	}
	// A VM that is not cut down has no leftovers to look for.
	b = newBackupCluster(t)
	b.leftovers = `[{"volid":"z:vm-101-other"}]`
	if _, err := b.s.RestoreServerBackup(context.Background(), "p1", "101", "nas-backup", "nas-backup:backup/old", heldVolumes); err != nil {
		t.Fatal(err)
	}
	if strings.Join(b.order, "|") != "stop|restore" {
		t.Fatalf("%v", b.order)
	}
}

func TestRestoreDemandOver(t *testing.T) {
	archive := parseVMConf("cores: 2\nmemory: 2048\nscsi0: z:a,size=8G\nscsi1: z:b,size=4G\n")
	if v, r, d := RestoreDemandOver(2, 2048, 12, archive); v != 0 || r != 0 || d != 0 {
		t.Fatalf("rows still counting the server: %d %d %d", v, r, d)
	}
	if v, r, d := RestoreDemandOver(1, 128, 0, archive); v != 1 || r != 1920 || d != 12 {
		t.Fatalf("rows gone: %d %d %d", v, r, d)
	}
}

// A task that fails after PVE destroyed the disks tells the tenant what is left and what to do.
func TestRestoreTaskFails(t *testing.T) {
	b := newBackupCluster(t)
	calls := 0
	_, err := b.s.RestoreServerBackup(context.Background(), "p1", "101", "nas-backup", "nas-backup:backup/old", func(ctx context.Context, cur, a VMConfig) (map[string]RestoreVolume, error) {
		if calls++; calls == 2 { // past the stop, right before the POST
			b.taskErr = "command failed"
		}
		return heldVolumes(ctx, cur, a)
	})
	wantConflict(t, err, "Restore a backup again")
	if b.started != 0 {
		t.Fatalf("no disks to start on: %d", b.started)
	}
}

// Whatever refuses leaves the archives in place, and the destroy comes after the last of them.
func TestRetireServer(t *testing.T) {
	ctx := context.Background()
	b := newBackupCluster(t)
	if _, err := b.s.RetireServer(ctx, "p1", "101", "nas-backup", true); err != nil {
		t.Fatal(err)
	}
	if b.destroyedAfter != 2 {
		t.Fatalf("archives gone at the destroy: %d", b.destroyedAfter)
	}
	const (
		noMoveOff = `{"scsi0":"z:vm-101-disk-0,size=8G","scsi1":"z:vm-101-disk-1,size=4G"}` // moving the disk finds no route
		protected = `{"scsi0":"z:vm-101-disk-0,size=8G","tags":"pc-protected"}`             // removing HA finds no route
		locked    = `{"scsi0":"z:vm-101-disk-0,size=8G","lock":"backup"}`
	)
	// The stop comes before the first archive goes, and a failed one keeps them.
	b = newBackupCluster(t)
	if _, err := b.s.RetireServer(ctx, "p1", "101", "nas-backup", false); err != nil || b.order[0] != "stop" {
		t.Fatalf("%v order %v", err, b.order)
	}
	b = newBackupCluster(t)
	b.deny = "stop"
	if _, err := b.s.RetireServer(ctx, "p1", "101", "nas-backup", false); err == nil || !strings.Contains(err.Error(), "stop the server") {
		t.Fatalf("a failed stop must refuse: %v", err)
	}
	if len(b.deleted) != 0 || b.destroyedAfter != -1 {
		t.Fatalf("archives %v destroyed %d", b.deleted, b.destroyedAfter)
	}
	// A restore running holds no lock on the cut-down config, and the archives have to stay.
	b = newBackupCluster(t)
	b.cfg = `{"memory":"128"}`
	b.active = `[{"upid":"u","type":"qmrestore","id":"101","status":"running"}]`
	_, err := b.s.RetireServer(ctx, "p1", "101", "nas-backup", true)
	wantConflict(t, err, "being restored")
	if len(b.deleted) != 0 || b.destroyedAfter != -1 {
		t.Fatalf("archives %v destroyed %d", b.deleted, b.destroyedAfter)
	}
	// A store that cannot answer refuses before the first change: the server keeps running, with its volumes on it.
	b = newBackupCluster(t)
	b.cfg = noMoveOff
	b.storeDown = true
	if _, err := b.s.RetireServer(ctx, "p1", "101", "nas-backup", true); err == nil || !strings.Contains(err.Error(), "list the server's backups") {
		t.Fatalf("a store down must refuse first: %v", err)
	}
	if b.stopped != 0 || len(b.order) != 0 || b.destroyedAfter != -1 {
		t.Fatalf("stopped %d, changes %v, destroyed %d", b.stopped, b.order, b.destroyedAfter)
	}
	// No VM left: a retried delete has nothing to list and must not fail on it.
	b = newBackupCluster(t)
	b.storeDown = true
	if _, err := b.s.RetireServer(ctx, "p1", "999", "nas-backup", true); err != nil {
		t.Fatalf("a VM already gone: %v", err)
	}
	for name, cfg := range map[string]string{"volume move": noMoveOff, "protection": protected, "lock": locked} {
		t.Run(name, func(t *testing.T) {
			b := newBackupCluster(t)
			b.cfg = cfg
			if _, err := b.s.RetireServer(ctx, "p1", "101", "nas-backup", true); err == nil {
				t.Fatal("must refuse")
			}
			if len(b.deleted) != 0 || b.destroyedAfter != -1 {
				t.Fatalf("archives %v destroyed %d", b.deleted, b.destroyedAfter)
			}
		})
	}
}

// While a restore runs the VM has no disks in its config. Their rows must wait, or the bill stops and the row's age is lost.
// Once it has failed the disks are gone: the rows must go, with their bill.
func TestVolumeRowsAcrossARestore(t *testing.T) {
	for _, cfg := range []string{`{"lock":"create","name":"web"}`, `{"memory":"128"}`} {
		b := newBackupCluster(t)
		b.cfg = cfg
		if _, err := b.s.VolumeSyncProvider("r", "p1", nil).List(context.Background()); err == nil {
			t.Fatal("cut-down restore cannot prove inventory, even after a task timeout")
		}
	}
}

func TestDeleteBackups(t *testing.T) {
	b := newBackupCluster(t)
	ctx := context.Background()
	if err := b.s.DeleteServerBackups(ctx, "p1", "101", "nas-backup"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(b.deleted, ",") != "new,old" {
		t.Fatalf("every archive of this project and no other: %v", b.deleted)
	}
	b = newBackupCluster(t)
	if err := b.s.DeleteProjectBackups(ctx, "p1", "nas-backup"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(b.deleted, ",") != "new,old" {
		t.Fatalf("teardown: %v", b.deleted)
	}
	// A failure stops it: the server delete and the teardown must not go on past an archive left behind.
	b = newBackupCluster(t)
	b.deny = "delete"
	wantConflict(t, b.s.DeleteServerBackups(ctx, "p1", "101", "nas-backup"), "VM.Backup")
	if err := b.s.DeleteProjectBackups(ctx, "p1", "nas-backup"); err == nil {
		t.Fatal("teardown must report what it could not remove")
	}
}
