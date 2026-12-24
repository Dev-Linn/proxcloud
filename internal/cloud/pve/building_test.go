package pve

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
)

const buildUPID = "UPID:pve1:0:0:0:qmclone:9000:u:"

// buildCluster fakes a whole create of vm 500 on pve1 and records what was written. Tests replace single routes.
type buildCluster struct {
	mu      sync.Mutex
	clone   url.Values   // the clone call's form
	configs []url.Values // every config write, in order
	deleted int
	stopped int
	started int
	name    string // the VM's name as PVE has it
	disk    string // scsi0 of the clone
	lock    string
	// listName is the name /cluster/resources still shows while it lags the node's (PVE refreshes it with its status
	// broadcast, about every 10 s); empty: name.
	listName string
}

func (b *buildCluster) routes() fakeRoutes {
	// The clone's task is its own: a test fails it without failing the destroy that follows.
	const opUPID = "UPID:pve1:0:0:0:qmop:500:u:"
	cloneTask, task := say(fmt.Sprintf(`{"data":%q}`, buildUPID)), say(fmt.Sprintf(`{"data":%q}`, opUPID))
	const vm = "/api2/json/nodes/pve1/qemu/500"
	return fakeRoutes{
		"GET /api2/json/nodes/pve1/tasks/" + opUPID + "/status": say(`{"data":{"status":"stopped","exitstatus":"OK"}}`),
		"GET /api2/json/cluster/nextid":                         say(`{"data":"500"}`),
		"POST /api2/json/nodes/pve1/qemu/9000/clone": func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			b.mu.Lock()
			b.clone, b.name = r.PostForm, r.PostForm.Get("name")
			b.mu.Unlock()
			cloneTask(w, r)
		},
		"GET /api2/json/nodes/pve1/tasks/" + buildUPID + "/status": say(`{"data":{"status":"stopped","exitstatus":"OK"}}`),
		"GET " + vm + "/config": func(w http.ResponseWriter, _ *http.Request) {
			b.mu.Lock()
			defer b.mu.Unlock()
			fmt.Fprintf(w, `{"data":{"name":%q,"scsi0":%q,"lock":%q}}`, b.name, b.disk, b.lock)
		},
		"POST " + vm + "/config": func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			b.mu.Lock()
			b.configs = append(b.configs, r.PostForm)
			if n := r.PostForm.Get("name"); n != "" {
				b.name = n
			}
			b.mu.Unlock()
			task(w, r)
		},
		"PUT " + vm + "/config":            task,
		"PUT " + vm + "/resize":            task,
		"GET " + vm + "/firewall/rules":    say(`{"data":[]}`),
		"PUT " + vm + "/firewall/options":  say(`{"data":null}`),
		"GET /api2/json/cluster/sdn/vnets": say(`{"data":[]}`),
		"GET /api2/json/cluster/sdn/zones": say(`{"data":[]}`),
		"GET " + vm + "/firewall/ipset":    say(`{"data":[]}`),
		"POST " + vm + "/status/start": func(w http.ResponseWriter, r *http.Request) {
			b.mu.Lock()
			b.started++
			b.mu.Unlock()
			task(w, r)
		},
		"POST " + vm + "/status/stop": func(w http.ResponseWriter, r *http.Request) {
			b.mu.Lock()
			b.stopped++
			b.mu.Unlock()
			task(w, r)
		},
		"GET " + vm + "/status/current": func(w http.ResponseWriter, _ *http.Request) {
			b.mu.Lock()
			defer b.mu.Unlock()
			fmt.Fprintf(w, `{"data":{"status":"running","name":%q}}`, b.name)
		},
		"DELETE " + vm: func(w http.ResponseWriter, r *http.Request) {
			b.mu.Lock()
			b.deleted++
			b.mu.Unlock()
			task(w, r)
		},
		"GET /api2/json/cluster/resources": func(w http.ResponseWriter, _ *http.Request) {
			b.mu.Lock()
			defer b.mu.Unlock()
			fmt.Fprintf(w, `{"data":[{"id":"qemu/500","type":"qemu","vmid":500,"node":"pve1","pool":"tp-p1","name":%q,"lock":%q}]}`, cmp.Or(b.listName, b.name), b.lock)
		},
	}
}

func (b *buildCluster) service(t *testing.T, overrides fakeRoutes) *Service {
	t.Helper()
	routes := b.routes()
	for k, v := range overrides {
		routes[k] = v
	}
	_, c := fakePVE(t, routes)
	return &Service{C: c, PoolPrefix: "tp-"}
}

var buildReq = CreateServerReq{ProjectID: "p1", Name: "web-1", TemplateVMID: 9000, TemplateNode: "pve1",
	Spec: ServerSpec{Slug: "s", VCPUs: 1, RAMMb: 512, DiskGb: 20}}

// The clone is made under a build name and only the last config write, after every other step, gives the server its
// name: a create that stops anywhere before leaves a VM no sync takes for a server.
func TestCreateServerMarksTheBuild(t *testing.T) {
	b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=10G"}
	cr, err := b.service(t, nil).CreateServer(context.Background(), buildReq)
	if err != nil {
		t.Fatal(err)
	}
	if !IsBuildName(b.clone.Get("name")) {
		t.Fatalf("the clone was made as %q, want a build name", b.clone.Get("name"))
	}
	if len(b.configs) < 2 {
		t.Fatalf("config writes = %d, want the configure step and the naming", len(b.configs))
	}
	for i, w := range b.configs[:len(b.configs)-1] {
		if w.Get("name") != "" {
			t.Fatalf("config write %d of %d names the server before its build is whole", i+1, len(b.configs))
		}
	}
	if got := b.configs[len(b.configs)-1].Get("name"); got != "web-1" {
		t.Fatalf("the last config write names it %q, want web-1", got)
	}
	if b.started != 1 || b.deleted != 0 {
		t.Fatalf("started %d, deleted %d", b.started, b.deleted)
	}
	srv := cr.Data["server"].(map[string]any)
	if srv["name"] != "web-1" || cr.Data[DataCreateWarning] != nil {
		t.Fatalf("row = %+v", cr.Data)
	}
}

// A clone whose wait fails is rolled back: only once its task is known to have stopped, and only the VM that carries
// this create's own build name.
func TestCreateServerCloneWaitFails(t *testing.T) {
	lostTaskWait = 50 * time.Millisecond
	t.Cleanup(func() { lostTaskWait = time.Minute })
	const status = "GET /api2/json/nodes/pve1/tasks/" + buildUPID + "/status"
	failed := say(`{"data":{"status":"stopped","exitstatus":"clone failed: storage full"}}`)
	running := say(`{"data":{"status":"running"}}`)
	foreign := say(`{"data":[{"id":"qemu/500","type":"qemu","vmid":500,"node":"pve1","pool":"tp-p2","name":"someone-elses"}]}`)
	for _, c := range []struct {
		name      string
		overrides fakeRoutes
		timeout   time.Duration
		deleted   int
		left      bool
	}{
		{"the task failed and left the clone: destroyed", fakeRoutes{status: failed}, 0, 1, false},
		{"the task failed, the number is another create's VM: left alone", fakeRoutes{status: failed, "GET /api2/json/cluster/resources": foreign}, 0, 0, false},
		{"the task failed and removed the clone", fakeRoutes{status: failed, "GET /api2/json/cluster/resources": say(`{"data":[]}`)}, 0, 0, false},
		{"the wait ran out, the clone still runs and does not stop: left for the sweep",
			fakeRoutes{status: running, "DELETE /api2/json/nodes/pve1/tasks/" + buildUPID: say(`{"data":null}`)}, 300 * time.Millisecond, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=10G"}
			ctx := context.Background()
			if c.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, c.timeout)
				defer cancel()
			}
			_, err := b.service(t, c.overrides).CreateServer(ctx, buildReq)
			var left *VMLeftError
			if err == nil || !strings.Contains(err.Error(), "clone") || errors.As(err, &left) != c.left {
				t.Fatalf("err = %v, want a failed clone with left = %v", err, c.left)
			}
			if b.deleted != c.deleted {
				t.Fatalf("destroys = %d, want %d", b.deleted, c.deleted)
			}
			if len(b.configs) != 0 {
				t.Fatalf("a failed clone was configured: %v", b.configs)
			}
		})
	}
}

// A burst of creates queues on the template's clone lock for as long as the clones ahead of it run: a create keeps
// retrying until its own clock ends, not for a fixed three tries.
func TestCreateServerWaitsForTheCloneLock(t *testing.T) {
	shortCloneBackoff(t)
	locked := func(n int) (fakeRoutes, *int) {
		b := &buildCluster{}
		clone := b.routes()["POST /api2/json/nodes/pve1/qemu/9000/clone"]
		calls := 0
		return fakeRoutes{"POST /api2/json/nodes/pve1/qemu/9000/clone": func(w http.ResponseWriter, r *http.Request) {
			if calls++; calls <= n {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"errors":{"lock":"can't lock file '/var/lock/qemu-server/lock-9000.conf' - got timeout"}}`)
				return
			}
			clone(w, r)
		}}, &calls
	}
	t.Run("free after five refusals", func(t *testing.T) {
		b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=20G"}
		routes, calls := locked(5)
		cr, err := b.service(t, routes).CreateServer(context.Background(), buildReq)
		if err != nil || cr == nil {
			t.Fatalf("create = %v after %d clone calls, want it made once the lock frees", err, *calls)
		}
		if *calls != 6 || b.started != 1 {
			t.Fatalf("clone calls %d, started %d", *calls, b.started)
		}
	})
	t.Run("never free: ends with the create's clock", func(t *testing.T) {
		b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=20G"}
		routes, calls := locked(1 << 30)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := b.service(t, routes).CreateServer(ctx, buildReq)
		if err == nil || ctx.Err() == nil || *calls < 10 {
			t.Fatalf("err = %v after %d clone calls, want retries until the clock ran out", err, *calls)
		}
		if b.deleted != 0 || len(b.configs) != 0 {
			t.Fatalf("no clone was made, yet deleted %d, configs %d", b.deleted, len(b.configs))
		}
	})
	for attempt := range 30 {
		d := min(cloneBackoffBase<<min(attempt, 20), cloneBackoffMax)
		if got := cloneBackoff(attempt); got < d/2 || got > d {
			t.Fatalf("wait %d = %v, want between %v and %v", attempt, got, d/2, d)
		}
	}
}

// shortCloneBackoff makes the clone retries wait milliseconds for the test, and puts the real waits back after it.
func shortCloneBackoff(t *testing.T) {
	base, most := cloneBackoffBase, cloneBackoffMax
	cloneBackoffBase, cloneBackoffMax = time.Millisecond, 4*time.Millisecond
	t.Cleanup(func() { cloneBackoffBase, cloneBackoffMax = base, most })
}

// takenVMID is every way a clone's task ends because another create has the vmid.
func takenVMID(vmid int) map[string]string {
	return map[string]string{
		"its clone runs":                           fmt.Sprintf("can't lock file '/var/lock/qemu-server/lock-%d.conf' - got timeout", vmid),
		"its VM is there":                          fmt.Sprintf("VM %d already exists", vmid),
		"its VM is on another node":                fmt.Sprintf("VM %d already exists on node 'pve2'", vmid),
		"a container has it":                       fmt.Sprintf("CT %d already exists on node 'pve1'", vmid),
		"its VM is on another node, before 9.2.16": fmt.Sprintf("close (rename) atomic file '/etc/pve/nodes/pve1/qemu-server/%d.conf' failed: File exists", vmid),
		"its config was just written":              fmt.Sprintf("unable to create VM %d: config file already exists", vmid),
	}
}

// askedVMIDs is the vmid of every clone asked for. A clone cut by its create's clock may still be served meanwhile.
type askedVMIDs struct {
	mu  sync.Mutex
	ids []string
}

func (a *askedVMIDs) list() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.ids)
}

func (a *askedVMIDs) add(id string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ids = append(a.ids, id)
	return len(a.ids)
}

// loseClones makes the tasks of the first n clones of template 9000 end with exit; those clones are asked for under
// vmid taken. asked records the vmid of every clone.
func loseClones(routes fakeRoutes, n, taken int, exit string, asked *askedVMIDs) fakeRoutes {
	const lostUPID = "UPID:pve1:0:0:1:qmclone:9000:u:"
	const next, path = "GET /api2/json/cluster/nextid", "POST /api2/json/nodes/pve1/qemu/9000/clone"
	free, clone := routes[next], routes[path]
	routes[next] = func(w http.ResponseWriter, r *http.Request) {
		if len(asked.list()) < n {
			fmt.Fprintf(w, `{"data":"%d"}`, taken)
			return
		}
		free(w, r)
	}
	routes[path] = func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if asked.add(r.PostForm.Get("newid")) <= n {
			fmt.Fprintf(w, `{"data":%q}`, lostUPID)
			return
		}
		clone(w, r)
	}
	routes["GET /api2/json/nodes/pve1/tasks/"+lostUPID+"/status"] = say(fmt.Sprintf(`{"data":{"status":"stopped","exitstatus":%q}}`, exit))
	return routes
}

// PVE accepts a clone under a vmid another create has just been given too, and only its task finds out. The create is
// made again under a fresh vmid and destroys nothing.
func TestCreateServerTakesAFreshVMIDWhenItsCloneTaskLostIt(t *testing.T) {
	shortCloneBackoff(t)
	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(prev)
	for name, exit := range takenVMID(499) {
		t.Run(name, func(t *testing.T) {
			logged.Reset()
			b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=20G"}
			var asked askedVMIDs
			cr, err := b.service(t, loseClones(b.routes(), 1, 499, exit, &asked)).CreateServer(context.Background(), buildReq)
			if err != nil || cr == nil || cr.ExternalID != "500" {
				t.Fatalf("create = %+v, %v after clones under %v; want the server under 500", cr, err, asked.list())
			}
			if !slices.Equal(asked.list(), []string{"499", "500"}) || b.started != 1 || b.deleted != 0 {
				t.Fatalf("clones under %v, started %d, deleted %d; want 499 then 500, one start, no destroy", asked.list(), b.started, b.deleted)
			}
			// The operator can tell from the log why the server stays in BUILD.
			if n := strings.Count(logged.String(), "it is made again under the next free vmid"); n != 1 || !strings.Contains(logged.String(), "vmid=499") {
				t.Fatalf("%d lines for one lost vmid, want one that names 499:\n%s", n, logged.String())
			}
		})
	}
}

// A clone task that ends for any other reason ends the create, one that names a lock or something that exists too.
func TestCreateServerCloneTaskFailuresThatStayFinal(t *testing.T) {
	shortCloneBackoff(t)
	for name, exit := range map[string]string{
		"a disk image that exists":             "clone failed: unable to create image: '/mnt/pve/nfs/images/499/vm-499-disk-0.qcow2' already exists",
		"a disk image file that exists":        "clone failed: close (rename) atomic file '/mnt/pve/nfs/images/499/vm-499-disk-0.raw' failed: File exists",
		"a cloud-init volume that exists":      `clone failed: lvcreate 'pve/vm-499-cloudinit' error: Logical Volume "vm-499-cloudinit" already exists in volume group "pve"`,
		"a seed ISO that exists":               "clone failed: '/var/lib/vz/template/iso/user-data-499.iso' failed: File exists",
		"a storage lock, while it copied":      "clone failed: can't lock file '/var/lock/pve-manager/pve-storage-local-lvm' - got timeout",
		"the vmid's own lock, while it copied": "clone failed: can't lock file '/var/lock/qemu-server/lock-499.conf' - got timeout",
		"the vmid's own config, at its end":    "clone failed: close (rename) atomic file '/etc/pve/nodes/pve1/qemu-server/499.conf' failed: File exists",
		"the template's lock":                  "can't lock file '/var/lock/qemu-server/lock-9000.conf' - got timeout",
		"a backup of the template":             "VM is locked (backup)",
		"the vmid's lock, not a timeout":       "can't lock file '/var/lock/qemu-server/lock-499.conf' - Permission denied",
		"the vmid's firewall file":             "close (rename) atomic file '/etc/pve/firewall/499.fw' failed: File exists",
		"its config, no quorum":                "close (rename) atomic file '/etc/pve/nodes/pve1/qemu-server/499.conf' failed: Permission denied",
		"a file of that name elsewhere":        "close (rename) atomic file '/mnt/pve/nfs/qemu-server/499.conf' failed: File exists",
		"more than the vmid's answer":          "VM 499 already exists in backup group 'vm/499'",
		"another VM's config":                  "close (rename) atomic file '/etc/pve/nodes/pve1/qemu-server/4990.conf' failed: File exists",
		"another VM exists":                    "VM 4990 already exists",
	} {
		t.Run(name, func(t *testing.T) {
			b := &buildCluster{name: "someone-elses"}
			var asked askedVMIDs
			_, err := b.service(t, loseClones(b.routes(), 1, 499, exit, &asked)).CreateServer(context.Background(), buildReq)
			if err == nil || !strings.Contains(err.Error(), exit) || len(asked.list()) != 1 {
				t.Fatalf("err = %v after clones under %v; want the task's error after one clone", err, asked.list())
			}
		})
	}
	// The wait failed, so nobody knows whether the task still runs: no second clone, whatever the answer says.
	t.Run("a wait that failed", func(t *testing.T) {
		lostTaskWait = 50 * time.Millisecond
		t.Cleanup(func() { lostTaskWait = time.Minute })
		b := &buildCluster{name: "someone-elses"}
		var asked askedVMIDs
		routes := loseClones(b.routes(), 1, 499, "", &asked)
		for k := range routes {
			if strings.Contains(k, "/tasks/UPID:pve1:0:0:1:qmclone") {
				routes[k] = func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"message":"can't lock file '/var/lock/qemu-server/lock-499.conf' - got timeout"}`)
				}
			}
		}
		_, err := b.service(t, routes).CreateServer(context.Background(), buildReq)
		var left *VMLeftError
		if !errors.As(err, &left) || left.VMID != 499 || len(asked.list()) != 1 {
			t.Fatalf("err = %v after clones under %v; want 499 left to the sweep after one clone", err, asked.list())
		}
	})
}

// A create says which VM is its own only once its clone is done: a number PVE accepted a clone under can be another
// create's. One that cannot be recorded undoes the clone.
func TestCreateServerRecordsTheVMOnceItIsItsOwn(t *testing.T) {
	shortCloneBackoff(t)
	const config = "GET /api2/json/nodes/pve1/qemu/500/config"
	run := func(fail string) (b *buildCluster, records []string, err error) {
		b = &buildCluster{}
		var asked askedVMIDs
		routes := loseClones(b.routes(), 1, 499, takenVMID(499)["its clone runs"], &asked)
		routes[config] = func(w http.ResponseWriter, _ *http.Request) {
			b.mu.Lock()
			defer b.mu.Unlock()
			fmt.Fprintf(w, `{"data":{"name":%q,"scsi0":"local-zfs:vm-500-disk-0,size=20G","smbios1":"uuid=ours"}}`, b.name)
		}
		req := buildReq
		req.Cloned = func(_ context.Context, vmid int, uuid string) error {
			records = append(records, fmt.Sprintf("%d %s", vmid, uuid))
			if uuid == fail {
				return errors.New("lease lost")
			}
			return nil
		}
		_, err = b.service(t, routes).CreateServer(context.Background(), req)
		return b, records, err
	}
	if _, records, err := run("none"); err != nil || !slices.Equal(records, []string{"499 ", "500 ", "500 ours"}) {
		t.Fatalf("records %q, err %v", records, err)
	}
	b, records, err := run("ours")
	if err == nil || len(records) != 3 || b.deleted != 1 || b.started != 0 || len(b.configs) != 0 {
		t.Fatalf("err %v, records %q, deleted %d, started %d: want the clone undone, not configured", err, records, b.deleted, b.started)
	}
}

// A create whose job lost its lease leaves its VM, and what it holds, to the job's next run. Any other create that fails
// destroys only the VM it cloned: the vmid can hold another create's by then, known by its uuid, or by its name while
// the create does not know its own VM's uuid.
func TestCreateServerUndoesOnlyItsOwnVM(t *testing.T) {
	const config = "/api2/json/nodes/pve1/qemu/500/config"
	leaseLost := fmt.Errorf("checkpoint: %w", durablejobs.ErrLeaseLost)
	for _, c := range []struct {
		name    string
		answer  error  // to the record of the clone
		ended   bool   // the lease ended the create's context too, and the error is only that of the context
		theirs  string // the uuid of the VM that has the number when the create fails ("" = still its own)
		noRead  string // the VM's config cannot be read then, and why
		gone    bool   // the cluster does not list the VM then
		deleted int
		left    bool
	}{
		{name: "its own VM", answer: errors.New("no database"), deleted: 1},
		{name: "its job's lease is lost", answer: leaseLost, left: true},
		{name: "the lost lease ended it", answer: errors.New("canceled"), ended: true, left: true},
		{name: "another create's VM has the number", answer: errors.New("no database"), theirs: "theirs"},
		{name: "whose VM it is cannot be read", answer: errors.New("no database"), noRead: "no answer", left: true},
		{name: "its VM is on another node", answer: errors.New("no database"), noRead: "Configuration file 'nodes/pve1/qemu-server/500.conf' does not exist", left: true},
		{name: "its VM is gone", answer: errors.New("no database"), noRead: "Configuration file 'nodes/pve1/qemu-server/500.conf' does not exist", gone: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, lost, done := durablejobs.LeaseContext(context.Background())
			defer done()
			b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=20G"}
			failed := false
			req := buildReq
			req.Cloned = func(_ context.Context, _ int, uuid string) error {
				if uuid == "" {
					return nil
				}
				failed = true
				if c.ended {
					lost()
				}
				return c.answer
			}
			_, err := b.service(t, fakeRoutes{"GET " + config: func(w http.ResponseWriter, _ *http.Request) {
				uuid := "ours"
				if failed {
					uuid = cmp.Or(c.theirs, uuid)
				}
				if failed && c.noRead != "" {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprintf(w, `{"message":%q}`, c.noRead)
					return
				}
				fmt.Fprintf(w, `{"data":{"name":"x","smbios1":"uuid=%s"}}`, uuid)
			}, "GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
				if failed && c.gone {
					fmt.Fprint(w, `{"data":[]}`)
					return
				}
				b.routes()["GET /api2/json/cluster/resources"](w, r)
			}}).CreateServer(ctx, req)
			var left *VMLeftError
			if !errors.Is(err, c.answer) || errors.As(err, &left) != c.left || b.deleted != c.deleted || b.stopped != c.deleted {
				t.Fatalf("err %v, stopped %d, deleted %d; want %d destroyed, left %v", err, b.stopped, b.deleted, c.deleted, c.left)
			}
		})
	}
	// A clone without a uuid could not be told from another VM later: its job's create ends here.
	b := &buildCluster{}
	req := buildReq
	req.Cloned = func(context.Context, int, string) error { return nil }
	if _, err := b.service(t, nil).CreateServer(context.Background(), req); err == nil || b.deleted != 1 || len(b.configs) != 0 {
		t.Fatalf("a clone without a uuid: err %v, deleted %d, writes %v; want it undone, not configured", err, b.deleted, b.configs)
	}
	// The first read of the config fails: the build name is all there is to know the VM by.
	for name, deleted := range map[string]int{"": 1, "web-2": 0} {
		b := &buildCluster{}
		reads := 0
		_, err := b.service(t, fakeRoutes{"GET " + config: func(w http.ResponseWriter, _ *http.Request) {
			if reads++; reads == 1 {
				http.Error(w, "no answer", http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, `{"data":{"name":%q,"smbios1":"uuid=x"}}`, cmp.Or(name, b.clone.Get("name")))
		}}).CreateServer(context.Background(), buildReq)
		if err == nil || b.deleted != deleted {
			t.Fatalf("the VM under the number is %q: err %v, deleted %d, want %d", cmp.Or(name, "the create's"), err, b.deleted, deleted)
		}
	}
}

// The template can go while a create waits for a vmid or to clone again, and its vmid become another VM's: a create asks
// before each clone, and makes none of a source that is not its image any more.
func TestCreateServerAsksForItsSourceAgain(t *testing.T) {
	shortCloneBackoff(t)
	gone := errors.New("the image is no longer available")
	for lost, exit := range takenVMID(499) {
		for goneAt := range 3 { // the check that finds the image gone (2 = none does)
			b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=20G"}
			var asked askedVMIDs
			checks := 0
			req := buildReq
			req.SourceOK = func(context.Context) error {
				if checks++; checks == goneAt+1 {
					return gone
				}
				return nil
			}
			_, err := b.service(t, loseClones(b.routes(), 1, 499, exit, &asked)).CreateServer(context.Background(), req)
			if errors.Is(err, gone) != (goneAt < 2) || (goneAt == 2 && err != nil) || len(asked.list()) != goneAt || b.deleted != 0 {
				t.Fatalf("%s, gone at check %d: err %v after %d checks, clones under %v", lost, goneAt, err, checks, asked.list())
			}
		}
	}
}

// A vmid that never comes free ends the create with its own clock, and the VM that has the number is left alone. It is
// not called this create's either while its own clone still runs and nothing tells whose it is (no name, no uuid): a
// load balancer's build destroys the VM it is told it left. The clock can end in the wait between two clones, or while
// the create waits for the task of a clone that lost its number: the answer names that loss in both.
func TestCreateServerStopsAskingForAVMIDWithItsClock(t *testing.T) {
	const lostTask = "GET /api2/json/nodes/pve1/tasks/UPID:pve1:0:0:1:qmclone:9000:u:/status"
	for _, c := range []struct {
		name   string
		inWait bool // it ends as the task of the first clone is asked for
		clones int  // at least
	}{{"anywhere", false, 5}, {"in the wait for the task", true, 1}} {
		t.Run(c.name, func(t *testing.T) {
			shortCloneBackoff(t)
			b := &buildCluster{}
			var asked askedVMIDs
			routes := loseClones(b.routes(), 1<<30, 499, takenVMID(499)["its clone runs"], &asked)
			routes["GET /api2/json/cluster/resources"] = say(`{"data":[{"id":"qemu/499","type":"qemu","vmid":499,"node":"pve1"}]}`)
			routes["GET /api2/json/nodes/pve1/qemu/499/config"] = say(`{"data":{"lock":"clone"}}`)
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			if ended := routes[lostTask]; c.inWait {
				routes[lostTask] = func(w http.ResponseWriter, r *http.Request) {
					cancel()
					if r.Context().Err() == nil {
						time.Sleep(10 * time.Millisecond) // the create hears its own end before this answer
					}
					ended(w, r)
				}
			}
			_, err := b.service(t, routes).CreateServer(ctx, buildReq)
			var left *VMLeftError
			if err == nil || errors.As(err, &left) || ctx.Err() == nil || len(asked.list()) < c.clones {
				t.Fatalf("err = %v after %d clones, want tries until the clock ran out and nothing left behind", err, len(asked.list()))
			}
			if c.inWait && (!errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "lock-499.conf")) {
				t.Fatalf("err = %v, want the end of the clock and the lost number", err)
			}
			if b.deleted != 0 || b.stopped != 0 {
				t.Fatalf("stopped %d, deleted %d: the VM is another create's", b.stopped, b.deleted)
			}
		})
	}
}

// The stop of a failed build can take minutes. The undo looks again before it destroys: the lease can be lost by then,
// and the number another create's. The create may have ended before that for another reason, which hides no lost lease: its
// process stops, or its own clock runs out.
func TestUndoLooksAgainAfterItsStop(t *testing.T) {
	const buildName = "pc-build-1700000000-0123456789ab"
	refused := errors.New("refused")
	undos := map[string]func(context.Context, *Service) error{
		"a create": func(ctx context.Context, s *Service) error {
			req := buildReq
			req.BuildName, req.StillWanted = buildName, func(context.Context) error { return refused }
			_, err := s.CreateServer(ctx, req)
			if !errors.Is(err, refused) {
				return fmt.Errorf("the create ended with %w", err)
			}
			return err
		},
		"the next run": func(ctx context.Context, s *Service) error {
			_, err := s.RemoveBuild(ctx, "p1", buildName, 500)
			return err
		},
		"the sweep": func(ctx context.Context, s *Service) error {
			return s.RemoveStaleBuilds(ctx, "p1", func(int, time.Time) {})
		},
	}
	for _, c := range []struct {
		name    string
		theirs  bool // another create's VM has the number after the stop
		stops   bool // the process stops during it
		clock   bool // the undone call's own clock ends during it
		lost    bool // the lease is lost after it, and after such an end
		deleted int
		left    bool
	}{
		{name: "still its own", deleted: 1},
		{name: "another create has the number", theirs: true},
		{name: "the lease is lost", lost: true, left: true},
		{name: "both", theirs: true, lost: true, left: true},
		{name: "the process stops", stops: true, deleted: 1},
		{name: "the process stops, then the lease is lost", stops: true, lost: true, left: true},
		{name: "the clock ends, then the lease is lost", clock: true, lost: true, left: true},
	} {
		for who, undo := range undos {
			t.Run(who+", "+c.name, func(t *testing.T) {
				process, stopProcess := context.WithCancel(context.Background())
				defer stopProcess()
				job, lost, done := durablejobs.LeaseContext(process)
				defer done()
				ctx, endClock := context.WithCancel(job)
				defer endClock()
				b := &buildCluster{name: buildName, disk: "local-zfs:vm-500-disk-0,size=20G"}
				routes := b.routes()
				stop := routes["POST /api2/json/nodes/pve1/qemu/500/status/stop"]
				err := undo(ctx, b.service(t, fakeRoutes{
					"POST /api2/json/nodes/pve1/qemu/500/status/stop": func(w http.ResponseWriter, r *http.Request) {
						stop(w, r)
						if c.stops {
							stopProcess()
						}
						if c.clock {
							endClock()
						}
						if c.lost {
							lost()
						}
					},
					"GET /api2/json/nodes/pve1/qemu/500/config": func(w http.ResponseWriter, _ *http.Request) {
						b.mu.Lock()
						defer b.mu.Unlock()
						name, uuid := b.name, "ours"
						if c.theirs && b.stopped > 0 {
							name, uuid = "web-2", "theirs"
						}
						fmt.Fprintf(w, `{"data":{"name":%q,"scsi0":%q,"smbios1":"uuid=%s"}}`, name, b.disk, uuid)
					},
				}))
				var left *VMLeftError
				// The sweep reports a VM it could not confirm gone as a plain error.
				if errors.As(err, &left); (left != nil || (who == "the sweep" && err != nil)) != c.left {
					t.Fatalf("err = %v, want the VM left: %v", err, c.left)
				}
				if who != "a create" && !c.left && err != nil {
					t.Fatal(err)
				}
				if b.stopped != 1 || b.deleted != c.deleted {
					t.Fatalf("stopped %d, deleted %d, want %d destroyed", b.stopped, b.deleted, c.deleted)
				}
			})
		}
	}
}

// A project whose deletion starts while its create runs: the create is undone before the build gets its name, and
// answers no row.
func TestCreateServerUndoneWhenNoLongerWanted(t *testing.T) {
	b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=20G"}
	deleting := errors.New("This project is being deleted")
	req := buildReq
	req.StillWanted = func(context.Context) error { return deleting }
	cr, err := b.service(t, nil).CreateServer(context.Background(), req)
	if !errors.Is(err, deleting) || cr != nil {
		t.Fatalf("create = %v, %v; want no row and the refusal", cr, err)
	}
	var left *VMLeftError
	if errors.As(err, &left) || b.deleted != 1 || b.started != 0 || !IsBuildName(b.name) {
		t.Fatalf("deleted %d, started %d, name %q, left %v: want the build destroyed, never named or started", b.deleted, b.started, b.name, left)
	}
}

// A root disk that cannot be grown fails the create and takes the VM with it; a disk that is already as large is not
// touched; a server that does not start stays and the answer says so.
func TestCreateServerGrowAndStart(t *testing.T) {
	const vm = "/api2/json/nodes/pve1/qemu/500"
	t.Run("grow refused", func(t *testing.T) {
		b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=10G"}
		_, err := b.service(t, fakeRoutes{"PUT " + vm + "/resize": refuse}).CreateServer(context.Background(), buildReq)
		if err == nil || !strings.Contains(err.Error(), "grow root disk") {
			t.Fatalf("err = %v, want the failed grow", err)
		}
		if b.deleted != 1 || b.started != 0 || IsBuildName(b.name) == false {
			t.Fatalf("deleted %d, started %d, name %q: want the unfinished VM destroyed, never started or named", b.deleted, b.started, b.name)
		}
	})
	t.Run("already as large", func(t *testing.T) {
		b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=40G"}
		if _, err := b.service(t, fakeRoutes{"PUT " + vm + "/resize": refuse}).CreateServer(context.Background(), buildReq); err != nil {
			t.Fatalf("a disk larger than the flavor's was resized: %v", err)
		}
	})
	// The template's disk counts as 4 GiB when rounded up, and is 3.5 GiB: it is grown to the 4 GiB asked for.
	t.Run("a part of a GiB short", func(t *testing.T) {
		b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=3584M"}
		var resized []url.Values
		grow := func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			b.mu.Lock()
			resized = append(resized, r.PostForm)
			b.mu.Unlock()
			fmt.Fprint(w, `{"data":"UPID:pve1:0:0:0:qmop:500:u:"}`)
		}
		req := buildReq
		req.Spec.DiskGb = 4
		if _, err := b.service(t, fakeRoutes{"PUT " + vm + "/resize": grow}).CreateServer(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if len(resized) != 1 || resized[0].Get("disk") != "scsi0" || resized[0].Get("size") != "4G" {
			t.Fatalf("resizes = %v, want scsi0 grown to 4G", resized)
		}
	})
	t.Run("as large to the byte", func(t *testing.T) {
		b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=20480M"}
		if _, err := b.service(t, fakeRoutes{"PUT " + vm + "/resize": refuse}).CreateServer(context.Background(), buildReq); err != nil {
			t.Fatalf("a disk of exactly the flavor's size was resized: %v", err)
		}
	})
	// A size whose bytes overflow int64 must not wrap below the disk and skip the grow.
	t.Run("too large to count in bytes", func(t *testing.T) {
		b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=10G"}
		req := buildReq
		req.Spec.DiskGb = 1<<33 + 4
		_, err := b.service(t, fakeRoutes{"PUT " + vm + "/resize": refuse}).CreateServer(context.Background(), req)
		if err == nil || !strings.Contains(err.Error(), "grow root disk") || b.deleted != 1 {
			t.Fatalf("err = %v, deleted %d: want the create failed and the VM destroyed", err, b.deleted)
		}
	})
	t.Run("start refused", func(t *testing.T) {
		b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=20G"}
		cr, err := b.service(t, fakeRoutes{"POST " + vm + "/status/start": refuse}).CreateServer(context.Background(), buildReq)
		if err != nil {
			t.Fatalf("a server that did not start is still created: %v", err)
		}
		if w, _ := cr.Data[DataCreateWarning].(string); !strings.Contains(w, "could not be started") {
			t.Fatalf("no warning on the row: %+v", cr.Data)
		}
		if b.deleted != 0 || b.name != "web-1" {
			t.Fatalf("deleted %d, name %q", b.deleted, b.name)
		}
	})
}

func TestBuildNames(t *testing.T) {
	now := time.Unix(1764554400, 0)
	name := newBuildName(now)
	if !IsBuildName(name) || !ValidVMName(name) || name == newBuildName(now) {
		t.Fatalf("build name %q", name)
	}
	if since, ok := buildingSince(name); !ok || !since.Equal(now) {
		t.Fatalf("since = %v %v", since, ok)
	}
	donor := newRebuildDonorName(now, "101")
	if since, ok := donorSince(donor); !ok || !since.Equal(now) || !ValidVMName(donor) || IsBuildName(donor) {
		t.Fatalf("donor name %q: since = %v %v", donor, since, ok)
	}
	for _, n := range []string{"web-1", "pc-build", "pc-build-1", "pc-build-server", "pc-build-1764554400-xyz", "pc-img-build-x", "a-" + name, name + "-b"} {
		if IsBuildName(n) {
			t.Errorf("%q is a tenant's name, not a build name", n)
		}
	}
}

// What the sync lists: no SERVER and no VOLUME row for a VM under a build name, whatever its tags; and with the
// portal's rows at hand, no row for a VM without the proxcloud tag unless it already has one.
func TestSyncAdoptionRules(t *testing.T) {
	building := newBuildName(time.Now())
	page := func() []ClusterResource {
		return []ClusterResource{
			{Type: "qemu", VMID: 101, Name: "server", Node: "n1", Pool: "pc-p1", Tags: "proxcloud;fl-s", MaxDisk: 10 << 30},
			{Type: "qemu", VMID: 102, Name: building, Node: "n1", Pool: "pc-p1", Tags: "proxcloud;fl-s", MaxDisk: 10 << 30},
			{Type: "qemu", VMID: 103, Name: "legacy-untagged", Node: "n1", Pool: "pc-p1", MaxDisk: 10 << 30},
			{Type: "qemu", VMID: 104, Name: "put-there-by-hand", Node: "n1", Pool: "pc-p1", MaxDisk: 10 << 30},
		}
	}
	configs := func() map[int]VMConfig {
		out := map[int]VMConfig{}
		for id := 101; id <= 104; id++ {
			out[id] = VMConfig{"scsi0": fmt.Sprintf("local-zfs:vm-%d-disk-0,size=10G", id)}
		}
		return out
	}
	ids := func(t *testing.T, s *Service) (servers, volumeVMs string, skipped []SkippedVM) {
		t.Helper()
		sp := s.ServerSyncProvider("r", "p1", nil)
		rows, err := sp.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var a, b []string
		for _, r := range rows {
			a = append(a, r.ExternalID)
		}
		vols, err := s.VolumeSyncProvider("r", "p1", nil).List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range vols {
			b = append(b, strconv.Itoa(v.Data["volume"].(map[string]any)["vmid"].(int)))
		}
		return strings.Join(a, ","), strings.Join(b, ","), sp.Skipped()
	}
	t.Run("without the portal's rows only the build name decides", func(t *testing.T) {
		s, _ := fakeVMInventoryService(t, page(), configs())
		servers, vols, skipped := ids(t, s)
		if servers != "101,103,104" || vols != "101,103,104" {
			t.Fatalf("servers %s, volumes of %s", servers, vols)
		}
		if len(skipped) != 1 || skipped[0].VMID != 102 || skipped[0].Reason != SkipBuilding {
			t.Fatalf("skipped = %+v", skipped)
		}
	})
	t.Run("an untagged VM keeps the row it has and gets none it does not have", func(t *testing.T) {
		s, _ := fakeVMInventoryService(t, page(), configs())
		s.KnownServers = func(context.Context, string) (map[string]bool, error) {
			return map[string]bool{"101": true, "103": true}, nil
		}
		servers, vols, skipped := ids(t, s)
		if servers != "101,103" || vols != "101,103" {
			t.Fatalf("servers %s, volumes of %s", servers, vols)
		}
		if len(skipped) != 2 || skipped[0].Reason != SkipBuilding || skipped[1].VMID != 104 || skipped[1].Reason != SkipUnmanaged {
			t.Fatalf("skipped = %+v", skipped)
		}
	})
	t.Run("the sampled sync follows the rows it was given", func(t *testing.T) {
		s, p := fakeVMInventoryService(t, page(), configs())
		rows, err := s.SampledServerProvider("r", "p1", p, map[string]*cloud.CloudResource{"103": {}}).List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0].ExternalID != "101" || rows[1].ExternalID != "103" {
			t.Fatalf("rows = %+v", rows)
		}
	})
	t.Run("rows that cannot be read fail the list, they do not drop servers", func(t *testing.T) {
		s, _ := fakeVMInventoryService(t, page(), configs())
		s.KnownServers = func(context.Context, string) (map[string]bool, error) { return nil, errors.New("db down") }
		if _, err := s.ServerSyncProvider("r", "p1", nil).List(context.Background()); err == nil {
			t.Fatal("the list went on without knowing the portal's rows")
		}
	})
}

// ResolveVM is every tenant operation's way to a VM: it refuses one whose create has not finished.
func TestResolveVMRefusesABuild(t *testing.T) {
	b := &buildCluster{name: newBuildName(time.Now())}
	s := b.service(t, nil)
	_, err := s.ResolveVM(context.Background(), "p1", "500")
	if !errors.Is(err, ErrBuilding) || !errors.Is(err, ErrNotInProject) {
		t.Fatalf("err = %v, want ErrBuilding (a missing server to the tenant)", err)
	}
	if _, err := s.PowerAction(context.Background(), "p1", "500", "START"); !errors.Is(err, ErrBuilding) || b.started != 0 {
		t.Fatalf("PowerAction: err = %v, starts = %d", err, b.started)
	}
	b.name = "web-1"
	if vm, err := s.ResolveVM(context.Background(), "p1", "500"); err != nil || vm == nil {
		t.Fatalf("a finished server: %v %v", vm, err)
	}
}

// A create that has answered left a server: the cluster's list still shows the build name until PVE's next status
// broadcast, and the node, which has the tenant's name, decides.
func TestResolveVMAfterACreateWhileTheListLags(t *testing.T) {
	b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=20G"}
	s := b.service(t, nil)
	if _, err := s.CreateServer(context.Background(), buildReq); err != nil {
		t.Fatal(err)
	}
	b.listName = b.clone.Get("name")
	vm, err := s.ResolveVM(context.Background(), "p1", "500")
	if err != nil || vm == nil || vm.Name != "web-1" {
		t.Fatalf("the created server while the list says %q: %+v, %v; want it resolved as web-1", b.listName, vm, err)
	}
}

// A node that cannot be asked, or that answers without a name, leaves the name in the cluster's list as all there is:
// a build is still refused on it, after the pool, so a VM of another project is never said to be building. The fake's
// node has the tenant's name throughout, so only the list's name can refuse.
func TestResolveVMGoesByTheListWhenTheNodeCannotBeAsked(t *testing.T) {
	for _, c := range []struct {
		name      string
		overrides func(list func(http.ResponseWriter, *http.Request)) fakeRoutes
	}{
		{"the node is down", func(list func(http.ResponseWriter, *http.Request)) fakeRoutes {
			return fakeRoutes{"GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("type") == "node" {
					fmt.Fprint(w, `{"data":[{"type":"node","node":"pve1","status":"offline"}]}`)
					return
				}
				list(w, r)
			}}
		}},
		{"its status read fails", func(func(http.ResponseWriter, *http.Request)) fakeRoutes {
			return fakeRoutes{"GET /api2/json/nodes/pve1/qemu/500/status/current": refuse}
		}},
		{"its status answer has no name", func(func(http.ResponseWriter, *http.Request)) fakeRoutes {
			return fakeRoutes{"GET /api2/json/nodes/pve1/qemu/500/status/current": say(`{"data":{"status":"running"}}`)}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &buildCluster{name: "web-1", listName: newBuildName(time.Now())}
			s := b.service(t, c.overrides(b.routes()["GET /api2/json/cluster/resources"]))
			if _, err := s.ResolveVM(context.Background(), "p1", "500"); !errors.Is(err, ErrBuilding) {
				t.Fatalf("a build: err = %v, want ErrBuilding", err)
			}
			if _, err := s.ResolveVM(context.Background(), "p2", "500"); !errors.Is(err, ErrNotInProject) || errors.Is(err, ErrBuilding) {
				t.Fatalf("another project's build: err = %v, want ErrNotInProject and nothing about a build", err)
			}
			b.listName = ""
			if vm, err := s.ResolveVM(context.Background(), "p1", "500"); err != nil || vm == nil || vm.Name != "web-1" {
				t.Fatalf("a finished server: %+v %v", vm, err)
			}
		})
	}
}

// The sweep destroys what a create left unfinished once no create can still be at work on it, and nothing else.
func TestRemoveStaleBuilds(t *testing.T) {
	old := newBuildName(time.Now().Add(-buildingGrace - time.Minute))
	sweep := func(s *Service, projectID string) ([]int, error) {
		var removed []int
		err := s.RemoveStaleBuilds(context.Background(), projectID, func(vmid int, _ time.Time) { removed = append(removed, vmid) })
		return removed, err
	}
	for _, c := range []struct {
		name    string
		vmName  string
		lock    string
		removed bool
	}{
		{"older than any create", old, "", true},
		{"a create may still be at work", newBuildName(time.Now().Add(-buildingGrace + time.Minute)), "", false},
		{"locked: a task is at work on it", old, "clone", false},
		{"a finished server", "web-1", "", false},
		{"a tenant's name that only looks alike", "pc-build-server", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &buildCluster{name: c.vmName, lock: c.lock}
			removed, err := sweep(b.service(t, nil), "p1")
			if err != nil {
				t.Fatal(err)
			}
			if c.removed != (len(removed) == 1 && removed[0] == 500) || c.removed != (b.deleted == 1) {
				t.Fatalf("removed = %v, destroys = %d, want removed = %v", removed, b.deleted, c.removed)
			}
		})
	}
	t.Run("renamed while the sweep looked: the create finished", func(t *testing.T) {
		b := &buildCluster{name: old}
		s := b.service(t, fakeRoutes{"GET /api2/json/nodes/pve1/qemu/500/config": say(`{"data":{"name":"web-1"}}`)})
		if removed, _ := sweep(s, "p1"); len(removed) != 0 || b.deleted != 0 {
			t.Fatalf("removed = %v, destroys = %d", removed, b.deleted)
		}
	})
	t.Run("another project's pool", func(t *testing.T) {
		b := &buildCluster{name: old}
		if removed, _ := sweep(b.service(t, nil), "p2"); len(removed) != 0 || b.deleted != 0 {
			t.Fatalf("removed = %v, destroys = %d", removed, b.deleted)
		}
	})
	t.Run("a destroy that is not confirmed is reported and tried again", func(t *testing.T) {
		b := &buildCluster{name: old}
		removed, err := sweep(b.service(t, fakeRoutes{"DELETE /api2/json/nodes/pve1/qemu/500": refuse}), "p1")
		if err == nil || len(removed) != 0 {
			t.Fatalf("removed = %v, err = %v", removed, err)
		}
	})
	t.Run("the caller hears of each destroy at once, with a time from before it", func(t *testing.T) {
		b := &buildCluster{name: old}
		var destroyedAt time.Time
		routes := b.routes()
		destroy := routes["DELETE /api2/json/nodes/pve1/qemu/500"]
		s := b.service(t, fakeRoutes{"DELETE /api2/json/nodes/pve1/qemu/500": func(w http.ResponseWriter, r *http.Request) {
			destroyedAt = time.Now()
			destroy(w, r)
		}})
		calls := 0
		err := s.RemoveStaleBuilds(context.Background(), "p1", func(vmid int, began time.Time) {
			calls++
			if vmid != 500 || b.deleted != 1 || !began.Before(destroyedAt) {
				t.Errorf("vmid %d after %d destroys, began %v, destroy at %v", vmid, b.deleted, began, destroyedAt)
			}
		})
		if err != nil || calls != 1 {
			t.Fatalf("calls = %d, err = %v", calls, err)
		}
	})
}

// A rebuild's donor that the rebuild could not destroy goes once no rebuild can still use it, from its own pool only.
// It held no address, so removed is not called for it.
func TestRemoveStaleBuildsTakesOldDonors(t *testing.T) {
	old := fmt.Sprintf("pc-img-build-rebuild-%d-101", time.Now().Add(-buildingGrace-time.Minute).Unix())
	for _, c := range []struct {
		name, vmName, lock, project string
		destroyed                   bool
	}{
		{"an old donor of the pool", old, "", "p1", true},
		{"an old donor of another pool", old, "", "p2", false},
		{"locked: a task is at work on it", old, "clone", "p1", false},
		{"a rebuild may still use it", fmt.Sprintf("pc-img-build-rebuild-%d-101", time.Now().Unix()), "", "p1", false},
		{"no time in its name", "pc-img-build-rebuild-101", "", "p1", false},
		{"an image build", "pc-img-build-golden", "", "p1", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &buildCluster{name: c.vmName, lock: c.lock}
			var removed []int
			err := b.service(t, nil).RemoveStaleBuilds(context.Background(), c.project, func(vmid int, _ time.Time) { removed = append(removed, vmid) })
			if err != nil || len(removed) != 0 || (b.deleted == 1) != c.destroyed {
				t.Fatalf("removed = %v, err = %v, destroys = %d, want destroyed = %v", removed, err, b.deleted, c.destroyed)
			}
		})
	}
}

// A build past its grace that stays locked is left and said once per sweep: a task that died can leave the lock, and
// only an operator can clear it. A locked build a create may still be at work on is not worth a line.
func TestRemoveStaleBuildsLogsALockedLeftover(t *testing.T) {
	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(prev)
	for _, c := range []struct {
		name  string
		since time.Time
		lines int
	}{
		{"past the grace", time.Now().Add(-buildingGrace - time.Minute), 1},
		{"a create may still hold it", time.Now(), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			logged.Reset()
			b := &buildCluster{name: newBuildName(c.since), lock: "clone"}
			if err := b.service(t, nil).RemoveStaleBuilds(context.Background(), "p1", nil); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(logged.String(), "still locked past its grace"); n != c.lines || b.deleted != 0 {
				t.Fatalf("lines = %d, destroys = %d, want %d lines and none; log:\n%s", n, b.deleted, c.lines, logged.String())
			}
		})
	}
}
