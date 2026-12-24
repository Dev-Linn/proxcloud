package pve

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Proxmox hands out a VM id until the task of the first create has written the config, and the task of a second create under
// that id fails. Creates that start together must not meet there.
func TestCreatesTogetherGetTheirOwnVMID(t *testing.T) {
	const creates = 6
	var mu sync.Mutex
	held, tasks := map[int]bool{}, map[string]string{} // tasks: how each ended
	routes := map[string]func(http.ResponseWriter, *http.Request){
		"GET /api2/json/cluster/nextid": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if q := r.URL.Query().Get("vmid"); q != "" {
				var id int
				fmt.Sscan(q, &id)
				if held[id] {
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprintf(w, `{"errors":{"vmid":"VM %d already exists"}}`, id)
					return
				}
				fmt.Fprintf(w, `{"data":%q}`, q)
				return
			}
			id := 100
			for held[id] {
				id++
			}
			fmt.Fprintf(w, `{"data":"%d"}`, id)
		},
	}
	n := 0
	routes["POST /api2/json/nodes/pve1/qemu/9000/clone"] = func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		var id int
		fmt.Sscan(r.PostForm.Get("newid"), &id)
		mu.Lock()
		n++
		up := fmt.Sprintf("UPID:pve1:0:0:%d:qmclone:9000:u:", n)
		tasks[up] = ""
		mu.Unlock()
		time.AfterFunc(150*time.Millisecond, func() { // the worker starts a moment after the answer
			mu.Lock()
			defer mu.Unlock()
			tasks[up] = "OK"
			if held[id] {
				tasks[up] = fmt.Sprintf("can't lock file '/var/lock/qemu-server/lock-%d.conf' - got timeout", id)
			}
			held[id] = true
		})
		fmt.Fprintf(w, `{"data":%q}`, up)
	}
	for i := 1; i <= creates; i++ {
		up := fmt.Sprintf("UPID:pve1:0:0:%d:qmclone:9000:u:", i)
		routes["GET /api2/json/nodes/pve1/tasks/"+up+"/status"] = func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if tasks[up] == "" {
				fmt.Fprint(w, `{"data":{"status":"running"}}`)
				return
			}
			fmt.Fprintf(w, `{"data":{"status":"stopped","exitstatus":%q}}`, tasks[up])
		}
	}
	_, c := fakePVE(t, routes)
	slot := make(chan struct{}, 1)
	s := &Service{C: c, PoolPrefix: "tp-", ServiceID: "s1", FirewallLock: func(_ context.Context, name string, _, _ time.Duration) (func(), bool, error) {
		if !strings.HasPrefix(name, "pve-vmid-") {
			t.Errorf("lock %q", name)
		}
		slot <- struct{}{}
		return func() { <-slot }, true, nil
	}}
	var wg sync.WaitGroup
	ids := make([]int, creates)
	for i := range creates {
		wg.Go(func() {
			var err error
			if ids[i], _, err = s.cloneRetry(t.Context(), "pve1", 9000, CloneOpts{Name: fmt.Sprint("b", i), Full: true}, nil, nil); err != nil {
				t.Errorf("create %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	seen := map[int]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Errorf("two creates got VM %d: %v", id, ids)
		}
		seen[id] = true
	}
}

// Without the lock (busy, or the database away) a create goes on as before.
func TestACreateGoesOnWithoutTheVMIDLock(t *testing.T) {
	const up = "UPID:pve1:0:0:0:x:9000:u:"
	_, c := fakePVE(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api2/json/cluster/nextid":                     say(`{"data":"200"}`),
		"POST /api2/json/nodes/pve1/qemu/9000/clone":        say(`{"data":"` + up + `"}`),
		"GET /api2/json/nodes/pve1/tasks/" + up + "/status": say(`{"data":{"status":"stopped","exitstatus":"OK"}}`),
	})
	for name, lock := range map[string]func(context.Context, string, time.Duration, time.Duration) (func(), bool, error){
		"busy": func(context.Context, string, time.Duration, time.Duration) (func(), bool, error) {
			return nil, false, nil
		},
		"error": func(context.Context, string, time.Duration, time.Duration) (func(), bool, error) {
			return nil, false, context.DeadlineExceeded
		},
		"none": nil,
	} {
		s := &Service{C: c, FirewallLock: lock}
		if id, _, err := s.cloneRetry(t.Context(), "pve1", 9000, CloneOpts{Name: "b", Full: true}, nil, nil); err != nil || id != 200 {
			t.Errorf("%s: %d %v", name, id, err)
		}
	}
}
