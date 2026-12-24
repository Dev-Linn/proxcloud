package pve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
)

var donorName = regexp.MustCompile(`^pc-img-build-rebuild-[0-9]{9,12}-101$`)

// rebuildCluster fakes VM 101 on pve1 (pool tp-p1) with the given snapshots, a donor clone that gets
// vmid 200, and records every config write. moveFails makes the disk move fail.
func rebuildCluster(t *testing.T, snapshots string, moveFails bool, writes *[]url.Values, stopped *[]string) *Service {
	return rebuildClusterQMP(t, "running", snapshots, moveFails, writes, stopped)
}

func rebuildClusterQMP(t *testing.T, qmp, snapshots string, moveFails bool, writes *[]url.Values, stopped *[]string) *Service {
	_, c := fakePVE(t, rebuildRoutes(t, qmp, snapshots, moveFails, writes, stopped))
	return &Service{C: c, PoolPrefix: "tp-"}
}

func rebuildRoutes(t *testing.T, qmp, snapshots string, moveFails bool, writes *[]url.Values, stopped *[]string) map[string]func(http.ResponseWriter, *http.Request) {
	const upid = "UPID:pve1:0:0:0:x:101:u:"
	task := func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, `{"data":%q}`, upid) }
	cfg101 := `{"scsi0":"local-zfs:vm-101-disk-0,discard=on,size=8G","smbios1":"uuid=11111111-1111-4111-8111-111111111111","tags":"fl-a;img-old;pc-c-100;proxcloud"}`
	return map[string]func(http.ResponseWriter, *http.Request){
		"GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"data":[{"type":"qemu","vmid":101,"node":"pve1","pool":"tp-p1","name":"web","status":"running"}]}`)
		},
		"GET /api2/json/nodes/pve1/qemu/101/status/current": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"data":{"status":"running","qmpstatus":%q,"name":"web"}}`, qmp)
		},
		"GET /api2/json/nodes/pve1/qemu/101/snapshot": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"data":[%s]}`, snapshots)
		},
		"GET /api2/json/nodes/pve1/qemu/101/snapshot/s2/config": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"data":{"cores":4,"memory":"8192","scsi0":"local-zfs:vm-101-disk-0,size=8G"}}`)
		},
		"GET /api2/json/nodes/pve1/qemu/101/snapshot/s1/config": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"data":{"cores":4,"memory":"8192","scsi0":"local-zfs:vm-101-disk-0,size=8G"}}`)
		},
		"GET /api2/json/nodes/pve1/qemu/101/config": func(w http.ResponseWriter, r *http.Request) {
			// After the detach the old disk sits in unused0, once the move is done the new one in scsi0.
			moved := false
			for _, f := range *writes {
				moved = moved || f.Get("__moved") != ""
			}
			if moved {
				fmt.Fprint(w, `{"data":{"scsi0":"local-zfs:vm-101-disk-1,size=4G","unused0":"local-zfs:vm-101-disk-0","tags":"fl-a;img-old;proxcloud"}}`)
				return
			}
			fmt.Fprintf(w, `{"data":%s}`, cfg101)
		},
		"GET /api2/json/nodes/pve1/qemu/200/config": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"data":{"scsi0":"local-zfs:vm-200-disk-0,size=4G"}}`)
		},
		"GET /api2/json/cluster/nextid": func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data":"200"}`) },
		"POST /api2/json/nodes/pve1/qemu/9000/clone": func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			// The donor's name says when its rebuild began, so the stale sweep can take one that is left.
			if !donorName.MatchString(r.PostForm.Get("name")) || r.PostForm.Get("storage") != "local-zfs" {
				t.Errorf("clone form %v", r.PostForm)
			}
			task(w, r)
		},
		"POST /api2/json/nodes/pve1/qemu/101/config": func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			*writes = append(*writes, r.PostForm)
			task(w, r)
		},
		"POST /api2/json/nodes/pve1/qemu/200/move_disk": func(w http.ResponseWriter, r *http.Request) {
			if moveFails {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			*writes = append(*writes, url.Values{"__moved": {"1"}})
			task(w, r)
		},
		"PUT /api2/json/nodes/pve1/qemu/101/resize": task,
		"POST /api2/json/nodes/pve1/qemu/101/status/stop": func(w http.ResponseWriter, r *http.Request) {
			*stopped = append(*stopped, "101")
			task(w, r)
		},
		"POST /api2/json/nodes/pve1/qemu/101/status/start": task,
		"POST /api2/json/nodes/pve1/qemu/200/status/stop": func(w http.ResponseWriter, r *http.Request) {
			*stopped = append(*stopped, "200")
			task(w, r)
		},
		"DELETE /api2/json/nodes/pve1/qemu/200": task,
		"GET /api2/json/nodes/pve1/tasks/" + upid + "/status": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
		},
	}
}

func TestRebuildServer(t *testing.T) {
	req := RebuildReq{ProjectID: "p1", ServerID: "101", TemplateVMID: 9000, TemplateNode: "pve1", ImageSlug: "new"}
	current := `{"name":"current"}`

	t.Run("swaps the disk, retags, drops the old disk", func(t *testing.T) {
		var writes []url.Values
		var stopped []string
		s := rebuildCluster(t, current, false, &writes, &stopped)
		if gone, err := s.RebuildServer(context.Background(), req); err != nil || gone != "local-zfs:vm-101-disk-0" {
			t.Fatalf("destroyed %q, err %v: want the old boot disk", gone, err)
		}
		last := writes[len(writes)-1]
		if !strings.Contains(last.Get("tags"), "img-new") || strings.Contains(last.Get("tags"), "img-old") {
			t.Fatalf("tags %q", last.Get("tags"))
		}
		if last.Get("delete") != "unused0" {
			t.Fatalf("the old disk must go once the new one is in: %v", last)
		}
	})

	t.Run("a paused server stops before its disk is detached", func(t *testing.T) {
		var writes []url.Values
		var stopped []string
		s := rebuildClusterQMP(t, "paused", current, false, &writes, &stopped)
		if _, err := s.RebuildServer(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if len(stopped) == 0 || stopped[0] != "101" {
			t.Fatalf("stops %v", stopped)
		}
	})

	t.Run("a failed move puts the old disk back", func(t *testing.T) {
		var writes []url.Values
		var stopped []string
		s := rebuildCluster(t, current, true, &writes, &stopped)
		if gone, err := s.RebuildServer(context.Background(), req); err == nil || gone != "" {
			t.Fatalf("destroyed %q, err %v: want the move's error and no disk destroyed", gone, err)
		}
		last := writes[len(writes)-1]
		if last.Get("scsi0") != "local-zfs:vm-101-disk-0,discard=on,size=8G" {
			t.Fatalf("old disk not restored: %v", last)
		}
		if stopped[len(stopped)-1] != "200" {
			t.Fatalf("the donor must be destroyed: %v", stopped)
		}
	})

	t.Run("snapshots refuse it before anything happens", func(t *testing.T) {
		var writes []url.Values
		var stopped []string
		s := rebuildCluster(t, current+`,{"name":"s1"}`, false, &writes, &stopped)
		var ce *ConflictError
		if _, err := s.RebuildServer(context.Background(), req); !errors.As(err, &ce) {
			t.Fatalf("want a conflict, got %v", err)
		}
		if len(writes) != 0 || len(stopped) != 0 {
			t.Fatalf("nothing may happen: %v %v", writes, stopped)
		}
	})
}

var rebuildReq = RebuildReq{ProjectID: "p1", ServerID: "101", TemplateVMID: 9000, TemplateNode: "pve1", ImageSlug: "new"}

// The donor clone of a rebuild queues on the template's clone lock as a create does: five refusals, then the rebuild
// goes on.
func TestRebuildWaitsForTheCloneLock(t *testing.T) {
	shortCloneBackoff(t)
	var writes []url.Values
	var stopped []string
	routes := rebuildRoutes(t, "running", `{"name":"current"}`, false, &writes, &stopped)
	const path = "POST /api2/json/nodes/pve1/qemu/9000/clone"
	clone := routes[path]
	var calls atomic.Int32
	routes[path] = func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 5 {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"errors":{"lock":"can't lock file '/var/lock/qemu-server/lock-9000.conf' - got timeout"}}`)
			return
		}
		clone(w, r)
	}
	_, c := fakePVE(t, routes)
	s := &Service{C: c, PoolPrefix: "tp-"}
	gone, err := s.RebuildServer(context.Background(), rebuildReq)
	if err != nil || gone != "local-zfs:vm-101-disk-0" || calls.Load() != 6 {
		t.Fatalf("destroyed %q, err %v after %d clone calls: want the rebuild done once the lock frees", gone, err, calls.Load())
	}
}

// A rebuild's donor is cloned as a server is: a vmid another create took costs it a second clone, not the rebuild. Any
// other failure of the clone ends the rebuild before the server is touched.
func TestRebuildTakesAFreshVMIDWhenItsCloneTaskLostIt(t *testing.T) {
	shortCloneBackoff(t)
	run := func(t *testing.T, exit string) (gone string, err error, asked, stopped []string, writes []url.Values) {
		var clones askedVMIDs
		routes := loseClones(rebuildRoutes(t, "running", `{"name":"current"}`, false, &writes, &stopped), 1, 199, exit, &clones)
		_, c := fakePVE(t, routes)
		gone, err = (&Service{C: c, PoolPrefix: "tp-"}).RebuildServer(context.Background(), rebuildReq)
		return gone, err, clones.list(), stopped, writes
	}
	for name, exit := range takenVMID(199) {
		t.Run(name, func(t *testing.T) {
			gone, err, asked, stopped, _ := run(t, exit)
			if err != nil || gone != "local-zfs:vm-101-disk-0" || !slices.Equal(asked, []string{"199", "200"}) {
				t.Fatalf("destroyed %q, err %v after clones under %v; want the rebuild done with a donor under 200", gone, err, asked)
			}
			if slices.Contains(stopped, "199") {
				t.Fatalf("stops %v: 199 is another create's", stopped)
			}
		})
	}
	t.Run("the image went away meanwhile", func(t *testing.T) {
		gone := errors.New("the image is no longer available")
		var clones askedVMIDs
		var writes []url.Values
		var stopped []string
		_, c := fakePVE(t, loseClones(rebuildRoutes(t, "running", `{"name":"current"}`, false, &writes, &stopped), 1, 199, takenVMID(199)["its clone runs"], &clones))
		req := rebuildReq
		checks := 0
		req.SourceOK = func(context.Context) error {
			if checks++; checks == 2 {
				return gone
			}
			return nil
		}
		_, err := (&Service{C: c, PoolPrefix: "tp-"}).RebuildServer(context.Background(), req)
		if !errors.Is(err, gone) || len(clones.list()) != 1 || len(stopped) != 0 || len(writes) != 0 {
			t.Fatalf("err %v, clones under %v, stops %v, writes %v; want one clone and the server untouched", err, clones.list(), stopped, writes)
		}
	})
	t.Run("clone failed", func(t *testing.T) {
		_, err, asked, stopped, writes := run(t, "clone failed: storage full")
		if err == nil || len(asked) != 1 || len(stopped) != 0 || len(writes) != 0 {
			t.Fatalf("err %v, clones under %v, stops %v, writes %v; want one clone and the server untouched", err, asked, stopped, writes)
		}
	})
}

// A delete of the server, then a create that PVE gives the freed vmid, land while the donor is cloned (minutes for a
// large image). The new VM may be another project's: the rebuild must not stop it, write its config or move a disk in.
// Either mark alone tells the VMs apart: a VM made before the created stamp has only its uuid.
func TestRebuildLeavesAVMThatTookTheVMIDAlone(t *testing.T) {
	for name, other := range map[string]string{
		"both":       `"smbios1":"uuid=22222222-2222-4222-8222-222222222222","tags":"fl-b;img-other;pc-c-200;proxcloud"`,
		"uuid only":  `"smbios1":"uuid=22222222-2222-4222-8222-222222222222","tags":"fl-b;img-other;pc-c-100;proxcloud"`,
		"stamp only": `"smbios1":"uuid=11111111-1111-4111-8111-111111111111","tags":"fl-b;img-other;pc-c-200;proxcloud"`,
	} {
		t.Run(name, func(t *testing.T) { rebuildAfterTheVMIDChangedHands(t, other) })
	}
}

func rebuildAfterTheVMIDChangedHands(t *testing.T, other string) {
	var writes []url.Values
	var stopped []string
	routes := rebuildRoutes(t, "running", `{"name":"current"}`, false, &writes, &stopped)
	var replaced atomic.Bool
	clone := routes["POST /api2/json/nodes/pve1/qemu/9000/clone"]
	routes["POST /api2/json/nodes/pve1/qemu/9000/clone"] = func(w http.ResponseWriter, r *http.Request) {
		replaced.Store(true)
		clone(w, r)
	}
	cfg := routes["GET /api2/json/nodes/pve1/qemu/101/config"]
	routes["GET /api2/json/nodes/pve1/qemu/101/config"] = func(w http.ResponseWriter, r *http.Request) {
		if replaced.Load() {
			fmt.Fprint(w, `{"data":{"scsi0":"local-zfs:vm-101-disk-0,size=32G",`+other+`}}`)
			return
		}
		cfg(w, r)
	}
	var touched []string
	for k, h := range routes {
		if k == "POST /api2/json/nodes/pve1/qemu/200/move_disk" || !strings.HasPrefix(k, "GET ") && strings.Contains(k, "/qemu/101/") {
			routes[k] = func(w http.ResponseWriter, r *http.Request) {
				touched = append(touched, k)
				h(w, r)
			}
		}
	}
	_, c := fakePVE(t, routes)
	s := &Service{C: c, PoolPrefix: "tp-"}

	gone, err := s.RebuildServer(context.Background(), rebuildReq)
	if len(touched) != 0 {
		t.Fatalf("the VM that took vmid 101 was changed: %v", touched)
	}
	var ce *ConflictError
	if !errors.As(err, &ce) || gone != "" {
		t.Fatalf("destroyed %q, err %v: want a conflict and no disk destroyed", gone, err)
	}
	if !slices.Equal(stopped, []string{"200"}) {
		t.Fatalf("only the donor may be stopped and destroyed: %v", stopped)
	}
}

// The project's lease does not hold off an edit in Proxmox. When the VM no longer boots from the disk the rebuild chose,
// the rebuild must leave that disk alone: it is data now. The edit can land while the donor is cloned or while the
// server stops, and the detach carries the digest of the config it was decided on, for one still later.
func TestRebuildStopsWhenTheBootDiskChanged(t *testing.T) {
	const before = `"sata0":"local-zfs:vm-101-disk-0,size=8G","scsi0":"local-zfs:vm-101-disk-1,size=8G","digest":"d1","smbios1":"uuid=x","tags":"proxcloud"`
	const clonePath, stopPath, cfgPath = "POST /api2/json/nodes/pve1/qemu/9000/clone", "POST /api2/json/nodes/pve1/qemu/101/status/stop", "/api2/json/nodes/pve1/qemu/101/config"
	for _, tt := range []struct {
		name, at, after string
		refuseDetach    bool
		stops, starts   int
	}{
		{"the boot order, during the clone", clonePath, `"boot":"order=scsi0;sata0",` + before, false, 0, 0},
		{"the disk, during the clone", clonePath, `"boot":"order=sata0;scsi0",` + strings.Replace(before, "disk-0", "disk-7", 1), false, 0, 0},
		{"the boot order, during the stop", stopPath, `"boot":"order=scsi0;sata0",` + before, false, 1, 1},
		{"after the last look: Proxmox refuses the detach by its digest", "", "", true, 1, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var writes []url.Values
			var stopped []string
			var starts int
			routes := rebuildRoutes(t, "running", `{"name":"current"}`, false, &writes, &stopped)
			cfg := `"boot":"order=sata0;scsi0",` + before
			routes["GET "+cfgPath] = func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"data":{`+cfg+`}}`) }
			if edit := routes[tt.at]; edit != nil {
				routes[tt.at] = func(w http.ResponseWriter, r *http.Request) {
					cfg = tt.after
					edit(w, r)
				}
			}
			if tt.refuseDetach {
				routes["POST "+cfgPath] = func(w http.ResponseWriter, r *http.Request) {
					if _ = r.ParseForm(); r.PostForm.Get("delete") != "sata0" || r.PostForm.Get("digest") != "d1" {
						t.Errorf("write %v, want the detach of sata0 with the digest d1", r.PostForm)
					}
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"message":"detected modified configuration - file changed by other user? Try again."}`)
				}
			}
			start := routes["POST /api2/json/nodes/pve1/qemu/101/status/start"]
			routes["POST /api2/json/nodes/pve1/qemu/101/status/start"] = func(w http.ResponseWriter, r *http.Request) {
				starts++
				start(w, r)
			}
			_, c := fakePVE(t, routes)
			gone, err := (&Service{C: c, PoolPrefix: "tp-"}).RebuildServer(context.Background(), rebuildReq)
			if err == nil || gone != "" || len(writes) != 0 {
				t.Fatalf("destroyed %q, err %v, writes %v: want an error and the server's config untouched", gone, err, writes)
			}
			var ce *ConflictError
			if !tt.refuseDetach && !errors.As(err, &ce) {
				t.Errorf("err %v, want ConflictError", err)
			}
			stops := 0
			for _, id := range stopped {
				if id == "101" {
					stops++
				}
			}
			if stops != tt.stops || starts != tt.starts {
				t.Errorf("stopped %d and started %d times, want %d and %d", stops, starts, tt.stops, tt.starts)
			}
		})
	}
}

// Proxmox takes a detached disk out of the boot order and does not put it back with the disk. Without the order a server
// whose rebuild failed would not boot, and its boot disk would count as data.
func TestRebuildPutsTheBootOrderBack(t *testing.T) {
	var writes []url.Values
	var stopped []string
	routes := rebuildRoutes(t, "running", `{"name":"current"}`, true, &writes, &stopped)
	routes["GET /api2/json/nodes/pve1/qemu/101/config"] = func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":{"boot":"order=scsi0;ide2","scsi0":"local-zfs:vm-101-disk-0,size=8G","ide2":"nas:iso/x.iso,media=cdrom"}}`)
	}
	_, c := fakePVE(t, routes)
	if _, err := (&Service{C: c, PoolPrefix: "tp-"}).RebuildServer(context.Background(), rebuildReq); err == nil {
		t.Fatal("want the move's error")
	}
	if n := len(writes); n != 3 || writes[1].Get("scsi0") != "local-zfs:vm-101-disk-0,size=8G" || writes[2].Get("boot") != "order=scsi0;ide2" {
		t.Fatalf("writes %v, want the detach, the disk and then the order", writes)
	}
}

// busyStore reports an acquire that found the project's lease taken.
type busyStore struct {
	*memHolderStore
	busy chan struct{}
}

func (b busyStore) Acquire(ctx context.Context, n string, ttl time.Duration) (*lock.Lease, error) {
	x, err := b.memHolderStore.Acquire(ctx, n, ttl)
	if x == nil && err == nil {
		select {
		case b.busy <- struct{}{}:
		default:
		}
	}
	return x, err
}

// A delete of the server started while the rebuild clones the donor waits for the project's lease: it runs once the
// rebuild is done, as it does after a resize.
func TestRebuildHoldsTheProjectLease(t *testing.T) {
	var writes []url.Values
	var stopped []string
	routes := rebuildRoutes(t, "running", `{"name":"current"}`, false, &writes, &stopped)
	cloning, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var inClone atomic.Bool
	clone := routes["POST /api2/json/nodes/pve1/qemu/9000/clone"]
	routes["POST /api2/json/nodes/pve1/qemu/9000/clone"] = func(w http.ResponseWriter, r *http.Request) {
		inClone.Store(true)
		close(cloning)
		<-release
		inClone.Store(false)
		clone(w, r)
	}
	var lookups atomic.Int32
	var early atomic.Bool
	list := routes["GET /api2/json/cluster/resources"]
	routes["GET /api2/json/cluster/resources"] = func(w http.ResponseWriter, r *http.Request) {
		if lookups.Add(1) == 1 { // the rebuild's own
			list(w, r)
			return
		}
		if inClone.Load() {
			early.Store(true)
		}
		fmt.Fprint(w, `{"data":[]}`) // the delete finds the server gone and stops there
	}
	_, c := fakePVE(t, routes)
	t.Cleanup(unblock) // before the fake closes, which waits for the clone's answer
	store := busyStore{newMemHolder(), make(chan struct{}, 1)}
	s := &Service{C: c, PoolPrefix: "tp-", ServiceID: "s", HolderOperations: store,
		HolderBudgets: HolderBudgets{Acquire: 10 * time.Second, DB: time.Second, Renew: time.Hour}}

	rebuilt := make(chan error, 1)
	go func() {
		_, err := s.RebuildServer(context.Background(), rebuildReq)
		rebuilt <- err
	}()
	<-cloning
	deleted := make(chan error, 1)
	go func() { deleted <- s.DeleteServer(context.Background(), "p1", "101") }()
	select {
	case <-store.busy:
	case err := <-deleted:
		t.Fatalf("the delete ran while the rebuild cloned the donor (early lookup %v, err %v)", early.Load(), err)
	}
	unblock()
	if err := <-rebuilt; err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if err := <-deleted; err != nil {
		t.Fatalf("delete after the rebuild: %v", err)
	}
	if early.Load() {
		t.Fatal("the delete looked the server up while the rebuild cloned the donor")
	}
}

func TestSnapshotGuards(t *testing.T) {
	var writes []url.Values
	var stopped []string
	s := rebuildCluster(t, `{"name":"current","parent":"s2"},{"name":"s2","snaptime":2},{"name":"s1","snaptime":1},{"name":"__replicate_x","snaptime":3}`, false, &writes, &stopped)
	ctx := context.Background()

	got, err := s.ListServerSnapshots(ctx, "p1", "101")
	if err != nil || len(got) != 2 || got[0].Name != "s2" || !got[0].Latest || got[1].Latest {
		t.Fatalf("list %v %v", got, err)
	}
	var ce *ConflictError
	if err := s.RollbackServerSnapshot(ctx, "p1", "101", "s1", func(st string) bool { return st == "local-zfs" }, func(context.Context, VMConfig, VMConfig) error { return nil }); !errors.As(err, &ce) {
		t.Fatalf("older snapshot on ZFS must be refused, got %v", err)
	}
	// The guard sees what the rollback would produce, and its refusal stops it (no rollback route in this fake).
	refused := errors.New("quota")
	err = s.RollbackServerSnapshot(ctx, "p1", "101", "s2", func(string) bool { return false }, func(_ context.Context, cur, target VMConfig) error {
		if v, r, _ := RestoreDemand(cur, target); v != 3 || r != 7680 {
			t.Errorf("demand %d %d", v, r)
		}
		return refused
	})
	if !errors.Is(err, refused) {
		t.Fatalf("the guard's refusal must come back: %v", err)
	}
	if err := s.CreateServerSnapshot(ctx, "p1", "101", "s3", "", func(string) bool { return false }); !errors.As(err, &ce) || !strings.Contains(ce.Msg, "no snapshots") {
		t.Fatalf("a storage without snapshots must refuse, got %v", err)
	}
	if err := s.DeleteServerSnapshot(ctx, "p1", "101", "__replicate_x"); !errors.As(err, &ce) {
		t.Fatalf("a replication snapshot must be refused, got %v", err)
	}
	// A snapshot the server does not have is not found after one read, before PVE is asked to delete it: that
	// task would fail, and it reads as a failing backend (no delete or rollback route in this fake).
	var nf *NotFoundError
	if err := s.DeleteServerSnapshot(ctx, "p1", "101", "gone"); !errors.As(err, &nf) {
		t.Fatalf("deleting a missing snapshot: want not found, got %v", err)
	}
	if err := s.RollbackServerSnapshot(ctx, "p1", "101", "gone", func(string) bool { return false }, func(context.Context, VMConfig, VMConfig) error { return nil }); !errors.As(err, &nf) {
		t.Fatalf("rolling back to a missing snapshot: want not found, got %v", err)
	}
	for _, bad := range []string{"", "1a", "a", "current", "__x", "vzdump", "has space"} {
		if ValidSnapshotName(bad) {
			t.Fatalf("%q must be invalid", bad)
		}
	}
	if !ValidSnapshotName("before-upgrade_1") {
		t.Fatal("a plain name must be valid")
	}
}

// A delete that names no snapshot of the server is not found, and no DELETE reaches PVE: the task PVE starts for it
// fails, which the API answered as a failing backend (502). The empty name and ".." are not validated on this action
// and went into the request's path.
func TestDeleteServerSnapshotMissingIsNotFound(t *testing.T) {
	var writes []url.Values
	var stopped []string
	routes := rebuildRoutes(t, "running", `{"name":"current","parent":"s1"},{"name":"s1","snaptime":1}`, false, &writes, &stopped)
	deletes := 0
	for _, name := range []string{"gone", "", ".."} {
		routes["DELETE /api2/json/nodes/pve1/qemu/101/snapshot/"+name] = func(w http.ResponseWriter, _ *http.Request) {
			deletes++
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"errors":{"snapname":"snapshot does not exist"}}`)
		}
	}
	_, c := fakePVE(t, routes)
	s := &Service{C: c, PoolPrefix: "tp-"}
	for _, name := range []string{"gone", "", ".."} {
		var nf *NotFoundError
		deletes = 0
		if err := s.DeleteServerSnapshot(context.Background(), "p1", "101", name); !errors.As(err, &nf) || deletes != 0 {
			t.Errorf("deleting the missing snapshot %q: want not found and no DELETE at PVE, got %v after %d", name, err, deletes)
		}
	}
}

// PVE refuses to delete a snapshot until the VM's replication job has run, and while it runs, before it changed anything:
// a conflict that names the wait. Without a job that will run (being removed, or a move holds the lock) the server is
// busy. Any other failed task stays PVE's failure. None is asked again.
func TestDeleteServerSnapshotNeededByReplication(t *testing.T) {
	const (
		upid = "UPID:pve1:0:0:0:qmdelsnapshot:101:u:"
		// PVE 9's own sentences, the first with this fixture's names.
		needed  = "snapshot 'before-upgrade' needed by replication job '101-0' - run replication first"
		running = "Failed to obtain guest migration lock - replication running?"
		live    = `{"data":[{"id":"101-0","guest":101,"target":"pve2"}]}`
		removed = `{"data":[{"id":"101-0","guest":101,"target":"pve2","remove_job":"full"}]}`
		others  = `{"data":[{"id":"200-0","guest":200,"target":"pve2"}]}`

		wait = "Snapshot before-upgrade cannot be deleted until the server's next copy to the second node is done. See Protection for its state"
		busy = "The server is busy with another operation. Try again in a moment"
	)
	for _, tt := range []struct {
		name, exit, jobs, conflict string
	}{
		{"not replicated yet", needed, live, wait},
		{"the copy is running", running, live, wait},
		{"the job is being removed", needed, removed, busy},
		{"the replica is being removed", running, removed, busy},
		{"a move holds the lock", running, others, busy},
		{"the jobs cannot be read", running, "", busy},
		// Made up: the refusals' words in another failure.
		{"another failure", "zfs error: dataset is busy, guest migration, replication job or lock left it so", live, ""},
		{"a locked config", "VM is locked (snapshot-delete)", live, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var writes []url.Values
			var stopped []string
			deletes := 0
			routes := rebuildRoutes(t, "running", `{"name":"current","parent":"before-upgrade"},{"name":"before-upgrade","snaptime":1}`, false, &writes, &stopped)
			routes["DELETE /api2/json/nodes/pve1/qemu/101/snapshot/before-upgrade"] = func(w http.ResponseWriter, _ *http.Request) {
				deletes++
				fmt.Fprintf(w, `{"data":%q}`, upid)
			}
			routes["GET /api2/json/nodes/pve1/tasks/"+upid+"/status"] = func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"data":{"status":"stopped","exitstatus":%q}}`, tt.exit)
			}
			if tt.jobs != "" {
				routes["GET /api2/json/cluster/replication"] = func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, tt.jobs) }
			}
			_, c := fakePVE(t, routes)
			err := (&Service{C: c, PoolPrefix: "tp-"}).DeleteServerSnapshot(context.Background(), "p1", "101", "before-upgrade")
			var ce *ConflictError
			var tf *TaskFailedError
			if tt.conflict != "" && (!errors.As(err, &ce) || ce.Msg != tt.conflict) {
				t.Errorf("want the conflict %q, got %v", tt.conflict, err)
			}
			if tt.conflict == "" && (!errors.As(err, &tf) || tf.ExitStatus != tt.exit) {
				t.Errorf("want the failed task, got %v", err)
			}
			if deletes != 1 {
				t.Errorf("%d deletes at PVE, want 1", deletes)
			}
		})
	}
}

func TestSubnetHolds(t *testing.T) {
	for _, c := range []struct {
		cidr, within string
		want         bool
	}{
		{"10.0.1.0/24", "10.0.1.0/24", true},
		{"10.0.1.0/24", "10.0.1.9", true},
		{"10.0.1.0/24", "10.0.2.9", false},
		{"10.0.1.0/24", "10.0.2.0/24", false},
	} {
		if got := SubnetHolds(c.cidr, c.within); got != c.want {
			t.Fatalf("SubnetHolds(%s, %s) = %v", c.cidr, c.within, got)
		}
	}
}

// proxmox-csi names every volume vm-9999-pvc-<uuid>: to Proxmox they are unreferenced disks of VM 9999. A product VM
// that ever got that id must be destroyed without the flag that removes them.
func TestDeleteVMKeepsCSIVolumes(t *testing.T) {
	for vmid, want := range map[int]string{101: "1", CSIControllerVMID: ""} {
		_, c := fakePVE(t, map[string]func(http.ResponseWriter, *http.Request){
			fmt.Sprintf("DELETE /api2/json/nodes/pve1/qemu/%d", vmid): func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				if got := r.Form.Get("destroy-unreferenced-disks"); got != want || r.Form.Get("purge") != "1" {
					t.Errorf("vm %d: destroy-unreferenced-disks=%q purge=%q, want %q and 1", vmid, got, r.Form.Get("purge"), want)
				}
				fmt.Fprint(w, `{"data":"UPID:pve1:0:0:0:qmdestroy:1:u:"}`)
			},
		})
		if _, err := c.DeleteVM(context.Background(), "pve1", vmid); err != nil {
			t.Fatal(err)
		}
	}
}
