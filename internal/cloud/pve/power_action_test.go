package pve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
)

// powerCluster is a one-node fake with VM 101 and a task status route per UPID it hands out.
func powerCluster(t *testing.T, vmStatus, vmTags, taskAnswer string, extra fakeRoutes) *Service {
	t.Helper()
	const up = "UPID:pve1:0:0:0:qmstart:101:u:"
	routes := fakeRoutes{
		"GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("type") == "node" {
				fmt.Fprint(w, `{"data":[{"type":"node","node":"pve1","status":"online"}]}`)
				return
			}
			fmt.Fprintf(w, `{"data":[{"type":"qemu","vmid":101,"node":"pve1","pool":"tp-p1","status":%q,"name":"web","tags":%q}]}`, vmStatus, vmTags)
		},
		"GET /api2/json/nodes/pve1/qemu/101/status/current": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"data":{"status":%q,"qmpstatus":%q,"name":"web","tags":%q}}`, vmStatus, vmStatus, vmTags)
		},
		"GET /api2/json/nodes/pve1/tasks/" + up + "/status": say(taskAnswer),
	}
	for _, verb := range []string{"start", "stop", "shutdown", "reboot", "reset"} {
		routes["POST /api2/json/nodes/pve1/qemu/101/status/"+verb] = say(fmt.Sprintf(`{"data":%q}`, up))
	}
	for k, v := range extra {
		routes[k] = v
	}
	_, c := fakePVE(t, routes)
	return &Service{C: c, PoolPrefix: "tp-"}
}

// PowerAction answers as soon as Proxmox accepts the task: the UPID comes back without a task wait, so the API
// answers within a second of acceptance. The task's final state is FollowPowerTask's business.
func TestPowerActionReturnsAtAcceptance(t *testing.T) {
	for _, c := range []struct {
		name, status string
		verb         string
		wantUPID     bool
	}{
		{"soft stop of a running VM", "running", "STOP", true},
		{"soft reboot", "running", "REBOOT", true},
		{"hard reboot", "running", "REBOOT_HARD", true},
		{"start of a stopped VM", "stopped", "START", true},
		{"start of a running VM is a no-op", "running", "START", false},
		{"stop of a stopped VM is a no-op", "stopped", "STOP", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			taskPolls := 0
			s := powerCluster(t, c.status, "proxcloud", `{"data":{"status":"running"}}`, fakeRoutes{
				"GET /api2/json/nodes/pve1/tasks/UPID:pve1:0:0:0:qmstart:101:u:/status": func(w http.ResponseWriter, _ *http.Request) {
					taskPolls++
					fmt.Fprint(w, `{"data":{"status":"running"}}`)
				},
			})
			upid, err := s.PowerAction(context.Background(), "p1", "101", c.verb)
			if err != nil {
				t.Fatalf("PowerAction: %v", err)
			}
			if taskPolls != 0 {
				t.Fatalf("PowerAction polled the task %d times: it must answer at acceptance", taskPolls)
			}
			if (upid != "") != c.wantUPID {
				t.Fatalf("UPID = %q, want non-empty = %v", upid, c.wantUPID)
			}
		})
	}
}

// Synchronous refusals keep their error (and so their API status): a down node, a VM not running, a 403.
func TestPowerActionKeepsSynchronousRefusals(t *testing.T) {
	var ce *ConflictError
	t.Run("not running", func(t *testing.T) {
		s := powerCluster(t, "stopped", "proxcloud", `{"data":{"status":"stopped","exitstatus":"OK"}}`, nil)
		for _, verb := range []string{"REBOOT", "HARDREBOOT"} {
			if _, err := s.PowerAction(context.Background(), "p1", "101", verb); !errors.As(err, &ce) || !strings.Contains(err.Error(), "is not running") {
				t.Fatalf("%s: err = %v, want 409 not running", verb, err)
			}
		}
	})
	t.Run("refused by Proxmox", func(t *testing.T) {
		s := powerCluster(t, "running", "proxcloud", `{"data":{"status":"stopped","exitstatus":"OK"}}`, fakeRoutes{
			"POST /api2/json/nodes/pve1/qemu/101/status/shutdown": func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"errors":{"lock":"can't lock file '/var/lock/qemu-server/lock-101.conf' - got timeout"}}`)
			},
		})
		_, err := s.PowerAction(context.Background(), "p1", "101", "STOP")
		if err == nil || !strings.Contains(err.Error(), "can't lock file") {
			t.Fatalf("err = %v, want Proxmox's refusal", err)
		}
	})
	t.Run("down node", func(t *testing.T) {
		s := nodeDownCluster(t)
		if _, err := s.PowerAction(context.Background(), "p1", "103", "STOP"); !errors.As(err, &ce) {
			t.Fatalf("err = %v, want 409", err)
		}
	})
}

// FollowPowerTask waits for the task of an accepted power action and returns the tenant-facing fault of a task
// Proxmox ended failed. A "got timeout" keeps the words the request answered 409 with before.
func TestFollowPowerTask(t *testing.T) {
	const up = UPID("UPID:pve1:0:0:0:qmstart:101:u:")
	t.Run("ok", func(t *testing.T) {
		s := powerCluster(t, "running", "proxcloud", `{"data":{"status":"stopped","exitstatus":"OK"}}`, nil)
		fault, err := s.FollowPowerTask(context.Background(), "p1", "101", up, "REBOOT")
		if err != nil || fault != "" {
			t.Fatalf("fault=%q err=%v", fault, err)
		}
	})
	t.Run("task failed: timeout maps to the old 409 words", func(t *testing.T) {
		s := powerCluster(t, "running", "proxcloud", `{"data":{"status":"stopped","exitstatus":"got timeout"}}`, nil)
		fault, err := s.FollowPowerTask(context.Background(), "p1", "101", up, "REBOOT")
		if err != nil || !strings.Contains(fault, "did not respond in time") || !strings.Contains(fault, "web") {
			t.Fatalf("fault=%q err=%v", fault, err)
		}
	})
	t.Run("task failed: a lock maps to busy", func(t *testing.T) {
		s := powerCluster(t, "running", "proxcloud", `{"data":{"status":"stopped","exitstatus":"can't lock file '/var/lock/x' - got timeout"}}`, nil)
		fault, err := s.FollowPowerTask(context.Background(), "p1", "101", up, "STOP")
		if err != nil || !strings.Contains(fault, "busy with another operation") {
			t.Fatalf("fault=%q err=%v", fault, err)
		}
	})
	t.Run("task failed: provider words are not shown", func(t *testing.T) {
		s := powerCluster(t, "running", "proxcloud", `{"data":{"status":"stopped","exitstatus":"qmstart: failed: /var/run/secret/path locked by root@pam"}}`, nil)
		fault, err := s.FollowPowerTask(context.Background(), "p1", "101", up, "START")
		if err != nil || fault == "" || strings.Contains(fault, "secret") || strings.Contains(fault, "root@pam") {
			t.Fatalf("fault=%q err=%v: provider words must not reach the tenant", fault, err)
		}
	})
	t.Run("the task is still running when the caller gives up: not an outcome yet", func(t *testing.T) {
		s := powerCluster(t, "running", "proxcloud", `{"data":{"status":"running"}}`, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer cancel()
		fault, err := s.FollowPowerTask(ctx, "p1", "101", up, "REBOOT")
		if err == nil || fault != "" {
			t.Fatalf("fault=%q err=%v, want an unknown outcome", fault, err)
		}
	})
	t.Run("no task is no fault", func(t *testing.T) {
		if fault, err := (&Service{}).FollowPowerTask(context.Background(), "p1", "101", "", "START"); fault != "" || err != nil {
			t.Fatalf("fault=%q err=%v", fault, err)
		}
	})
}

// An HA-managed VM's task only asks the HA stack and ends at once; FollowPowerTask then waits for the VM to reach
// the state its verb asked for, as the request did before. Best effort: the outcome stays "done" when it gives up.
func TestFollowPowerTaskWaitsForHA(t *testing.T) {
	const up = UPID("UPID:pve1:0:0:0:qmstart:101:u:")
	var waited int
	reads := func(status string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) {
			waited++
			if waited < 2 { // the first read is before the HA stack moved the VM
				fmt.Fprintf(w, `{"data":{"status":%q,"qmpstatus":%q,"name":"web","tags":"proxcloud;%s"}}`, status, status, tagProtected)
				return
			}
			fmt.Fprint(w, `{"data":{"status":"stopped","qmpstatus":"stopped","name":"web","tags":"proxcloud;`+tagProtected+`"}}`)
		}
	}
	s := powerCluster(t, "running", "proxcloud;"+tagProtected, `{"data":{"status":"stopped","exitstatus":"OK"}}`, fakeRoutes{
		"GET /api2/json/nodes/pve1/qemu/101/status/current": reads("running"),
	})
	oldPoll := powerHAPowerPoll
	powerHAPowerPoll = 5 * time.Millisecond
	t.Cleanup(func() { powerHAPowerPoll = oldPoll })
	fault, err := s.FollowPowerTask(context.Background(), "p1", "101", up, "STOP")
	if err != nil || fault != "" {
		t.Fatalf("fault=%q err=%v", fault, err)
	}
	if waited < 2 {
		t.Fatalf("status read %d times: the HA wait did not run for the managed VM", waited)
	}
}

// CarryServerFault keeps a power task's fault on the row through a sync or a refresh; ClearServerFault drops it for
// the next accepted action.
func TestCarryServerFault(t *testing.T) {
	stored := map[string]any{"server": map[string]any{"name": "web", "status": "ACTIVE", "fault": map[string]any{"message": "did not respond in time"}}}
	fresh := map[string]any{"server": map[string]any{"name": "web", "status": "ACTIVE"}}
	CarryServerFault(stored, fresh)
	if got := fresh["server"].(map[string]any)["fault"].(map[string]any)["message"]; got != "did not respond in time" {
		t.Fatalf("fault = %v, want the stored fault carried over", got)
	}
	// A fresh read that already holds a fault keeps its own.
	fresh["server"].(map[string]any)["fault"] = map[string]any{"message": "fresh"}
	CarryServerFault(stored, fresh)
	if got := fresh["server"].(map[string]any)["fault"].(map[string]any)["message"]; got != "fresh" {
		t.Fatalf("fault = %v, want the fresh fault kept", got)
	}
	// KeepRowIdentity (the refresh after an action) carries the fault too.
	data := ServerData(ClusterResource{Status: "running", Name: "web"}, nil, nil)
	KeepRowIdentity(stored, data)
	if got := data["server"].(map[string]any)["fault"].(map[string]any)["message"]; got != "did not respond in time" {
		t.Fatalf("KeepRowIdentity dropped the fault: %v", data)
	}
	// A clear leaves the fresh data without it.
	freshClear := ServerData(ClusterResource{Status: "stopped", Name: "web"}, nil, nil)
	ClearServerFault(stored)
	KeepRowIdentity(stored, freshClear)
	if _, has := freshClear["server"].(map[string]any)["fault"]; has {
		t.Fatalf("the cleared fault came back: %v", freshClear)
	}
	// No fault on the stored row: nothing to carry.
	plain := ServerData(ClusterResource{Status: "running", Name: "web"}, nil, nil)
	KeepRowIdentity(map[string]any{"server": map[string]any{"name": "web"}}, plain)
	if _, has := plain["server"].(map[string]any)["fault"]; has {
		t.Fatalf("a fault appeared from nowhere: %v", plain)
	}
}

// The server sync carries a power fault over a full pass (MergeCached) and a sample keeps it where it were.
func TestServerSyncCarriesPowerFault(t *testing.T) {
	page := []ClusterResource{{Type: "qemu", VMID: 101, Node: "n1", Pool: "pc-p1", Name: "web", Status: "running", Tags: CreatedTag(7)}}
	s, page := fakeVMInventoryService(t, page, map[int]VMConfig{})
	cached := &cloud.CloudResource{Data: map[string]any{vmUUIDKey: "00000000-0000-4000-8000-000000000101",
		"server": map[string]any{"fault": map[string]any{"message": "Server web did not respond in time"}}}}
	p := s.SampledServerProvider("r", "p1", page, map[string]*cloud.CloudResource{"101": cached})
	rows, err := p.List(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("list = %v, %v", rows, err)
	}
	srv := rows[0].Data["server"].(map[string]any)
	if got, _ := srv["fault"].(map[string]any)["message"].(string); got != "Server web did not respond in time" {
		t.Fatalf("a sampled sync dropped the power fault: %v", srv)
	}
	// The full pass merges through MergeCached.
	fresh := ServerData(page[0], nil, nil)
	p.MergeCached(cached.Data, fresh)
	if got, _ := fresh["server"].(map[string]any)["fault"].(map[string]any)["message"].(string); got != "Server web did not respond in time" {
		t.Fatalf("the full sync's merge dropped the power fault: %v", fresh)
	}
}

// An UPID names the node and the PVE user; its Digest is what the tenant-facing row carries: opaque, and stable
// for one task.
func TestUPIDDigest(t *testing.T) {
	const up = UPID("UPID:pve1:00000001:00000000:00000000:qmreboot:101:root@pam!proxcloud:")
	d := up.Digest()
	if len(d) != 64 || strings.Contains(d, "UPID") || strings.Contains(d, "root@pam") {
		t.Fatalf("digest = %q, want a 64-char sha256 hex with nothing of the UPID", d)
	}
	if d != up.Digest() || d == UPID("UPID:pve1:00000002:00000000:00000000:qmreboot:101:root@pam!proxcloud:").Digest() {
		t.Fatalf("digest %q must be stable and distinct per task", d)
	}
	if got := UPID("").Digest(); got != "" {
		t.Fatalf("digest of the no-op task = %q, want empty", got)
	}
}

// A failed task's own exit status (the only diagnostic of why Proxmox ended it) goes to the log, while the returned
// fault stays the sanitized text for the row.
func TestFollowPowerTaskLogsTheExitStatus(t *testing.T) {
	const up = UPID("UPID:pve1:0:0:0:qmstart:101:u:")
	const exit = "qmstart: failed: /var/run/secret/path locked by root@pam"
	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	s := powerCluster(t, "running", "proxcloud", `{"data":{"status":"stopped","exitstatus":"`+exit+`"}}`, nil)
	fault, err := s.FollowPowerTask(context.Background(), "p1", "101", up, "START")
	if err != nil || fault == "" || strings.Contains(fault, "secret") {
		t.Fatalf("fault=%q err=%v", fault, err)
	}
	if !strings.Contains(logged.String(), "/var/run/secret/path locked by root@pam") {
		t.Fatalf("the provider's exit status was not logged: %q", logged.String())
	}
}
