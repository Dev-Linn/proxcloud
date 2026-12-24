package pve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

// A create job's next run takes the server a stopped run named only if the vmid holds it: the server's name and the
// portal's tag, in the project's pool, on the VM whose uuid the run recorded. With none recorded such a server may be
// another create's, and it is left as it is. A node that is down cannot tell, so the run waits; and a project that takes
// no new usage any more keeps the server stopped.
func TestResumedServer(t *testing.T) {
	const vm = "/api2/json/nodes/pve1/qemu/500"
	for _, c := range []struct {
		name, tags, status string
		nodeDown, refused  bool
		want               string // "server", "none", "busy" or "unproven"
		started            int
		uuid               string // the VM's ("ours" when empty)
		unrecorded         bool   // the run recorded no uuid, else "ours"
	}{
		{name: "web-1", tags: TagManaged, status: "running", want: "server"},
		{name: "web-1", tags: TagManaged, status: "stopped", want: "server", started: 1},
		{name: "web-1", tags: TagManaged, status: "stopped", refused: true, want: "server"},
		{name: "web-2", tags: TagManaged, status: "running", want: "none"},
		{name: "web-1", tags: "", status: "running", want: "none"},
		{name: "web-1", tags: TagManaged, status: "running", nodeDown: true, want: "busy"},
		{name: "web-1", tags: TagManaged, status: "stopped", unrecorded: true, want: "unproven"},
		{name: "web-2", tags: TagManaged, status: "running", unrecorded: true, want: "none"},
		{name: "web-1", tags: TagManaged, status: "running", unrecorded: true, nodeDown: true, want: "busy"},
		{name: "web-1", tags: TagManaged, status: "stopped", uuid: "theirs", want: "none"},
	} {
		t.Run(fmt.Sprintf("%s %q %s down=%v refused=%v uuid=%s unrecorded=%v", c.name, c.tags, c.status, c.nodeDown, c.refused, c.uuid, c.unrecorded), func(t *testing.T) {
			b := &buildCluster{name: c.name}
			ps := b.service(t, fakeRoutes{
				"GET " + vm + "/config":         say(fmt.Sprintf(`{"data":{"name":%q,"tags":%q,"smbios1":"uuid=%s"}}`, c.name, c.tags, cmp.Or(c.uuid, "ours"))),
				"GET " + vm + "/status/current": say(fmt.Sprintf(`{"data":{"status":%q,"name":%q}}`, c.status, c.name)),
				"GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("type") == "node" {
						st := "online"
						if c.nodeDown {
							st = "offline"
						}
						fmt.Fprintf(w, `{"data":[{"type":"node","node":"pve1","status":%q}]}`, st)
						return
					}
					fmt.Fprintf(w, `{"data":[{"id":"qemu/500","type":"qemu","vmid":500,"node":"pve1","pool":"tp-p1","name":%q}]}`, c.name)
				},
			})
			req := buildReq
			if c.refused {
				req.StillWanted = func(context.Context) error { return errors.New("the project is suspended") }
			}
			recorded := "ours"
			if c.unrecorded {
				recorded = ""
			}
			cr, err := ps.ResumedServer(context.Background(), req, 500, recorded)
			got := "none"
			switch {
			case errors.Is(err, ErrBuildBusy):
				got = "busy"
			case errors.Is(err, ErrBuildUnproven):
				got = "unproven"
			case err != nil:
				t.Fatal(err)
			case cr != nil:
				got = "server"
			}
			if got != c.want || b.started != c.started {
				t.Fatalf("%s with %d starts, want %s with %d", got, b.started, c.want, c.started)
			}
			if cr != nil && (cr.ExternalID != "500" || cr.Data[DataCreateWarning] != nil) {
				t.Fatalf("row %s %+v", cr.ExternalID, cr.Data)
			}
		})
	}
}

// RemoveBuild destroys only the clone that has the stopped run's build name, and waits for one that is locked.
func TestRemoveBuild(t *testing.T) {
	const buildName = "pc-build-1700000000-0123456789ab"
	for _, c := range []struct {
		listName, name, lock string
		want                 int
		busy                 bool
	}{
		{listName: buildName, name: buildName, want: 500},
		{listName: "", name: buildName, want: 500},    // the list lags the clone: the recorded vmid and its config tell
		{listName: "", name: "web-1", want: 0},        // the vmid holds a VM that is not this build's
		{listName: buildName, name: "web-1", want: 0}, // renamed: a server now, not a build
		{listName: "pc-build-1700000000-ffffffffffff", name: "pc-build-1700000000-ffffffffffff", want: 0},
		{listName: buildName, name: buildName, lock: "clone", want: 500, busy: true},
	} {
		b := &buildCluster{name: c.name, lock: c.lock}
		ps := b.service(t, fakeRoutes{
			"GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("type") == "node" {
					fmt.Fprint(w, `{"data":[{"type":"node","node":"pve1","status":"online"}]}`)
					return
				}
				fmt.Fprintf(w, `{"data":[{"id":"qemu/500","type":"qemu","vmid":500,"node":"pve1","pool":"tp-p1","name":%q,"lock":%q}]}`, c.listName, c.lock)
			},
		})
		vmid, err := ps.RemoveBuild(context.Background(), "p1", buildName, 500)
		if vmid != c.want || errors.Is(err, ErrBuildBusy) != c.busy || (!c.busy && err != nil) {
			t.Fatalf("%+v: vmid %d, err %v", c, vmid, err)
		}
		if wantDeleted := c.want != 0 && !c.busy; (b.deleted == 1) != wantDeleted {
			t.Fatalf("%+v: %d destroys", c, b.deleted)
		}
	}
}
