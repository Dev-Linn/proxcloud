//go:build integration

package integration

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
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
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// consolePVE fakes one node with the pool pc-p1: VM 101 "web" on vnet v1 and VM 102 "db" on vnet v10. A route in
// routes ("METHOD /path" below /api2/json) answers first; any other read answers an empty list, any other write a task
// that ended OK. writes records every write, in order.
type consolePVE struct {
	mu     sync.Mutex
	routes map[string]func(w http.ResponseWriter, r *http.Request)
	writes []string
	// site is the router consoleSite built on this fake, for a request whose response headers are read (call answers
	// only the status and the body).
	site http.Handler
	// nasMountHost is the address the project's file server is mounted from; empty: its API host, 192.0.2.100.
	nasMountHost string
	// projectPublicNetworks is the project's allow-list of public networks; nil: every one the provider has.
	projectPublicNetworks []string
	// listName is the name /cluster/resources still shows for VM 101 while it lags the node's (PVE refreshes it with
	// its status broadcast, about every 10 s); empty: web.
	listName string
}

func (f *consolePVE) service(t *testing.T) *pve.Service {
	t.Helper()
	const upid = "UPID:pve1:0:0:0:x:101:u:"
	data := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != http.MethodGet {
			f.writes = append(f.writes, r.Method+" "+path)
		}
		if route, ok := f.routes[r.Method+" "+path]; ok {
			route(w, r)
			return
		}
		switch {
		case path == "/cluster/resources" && r.URL.Query().Get("type") == "storage":
			data(w, []map[string]any{{"type": "storage", "storage": "nas-backup", "node": "pve1", "status": "available", "maxdisk": 1 << 40, "disk": 0}})
		case path == "/cluster/resources":
			data(w, []map[string]any{
				{"id": "qemu/101", "type": "qemu", "vmid": 101, "name": cmp.Or(f.listName, "web"), "node": "pve1", "pool": "pc-p1", "status": "running"},
				{"id": "qemu/102", "type": "qemu", "vmid": 102, "name": "db", "node": "pve1", "pool": "pc-p1", "status": "running"},
			})
		case path == "/cluster/status":
			data(w, []map[string]any{{"type": "node", "name": "pve1", "online": 1, "ip": "192.0.2.11"}})
		case path == "/nodes/pve1/network":
			data(w, []map[string]any{{"iface": "vmbr0", "type": "bridge", "cidr": "192.0.2.11/24", "address": "192.0.2.11", "gateway": "192.0.2.1"}})
		case path == "/storage":
			data(w, []map[string]any{{"storage": "nas-backup", "type": "nfs", "content": "backup", "shared": 1}})
		case path == "/nodes/pve1/qemu/101/status/current", path == "/nodes/pve1/qemu/102/status/current":
			data(w, map[string]any{"status": "running", "qmpstatus": "running", "name": "web", "uptime": 30})
		case path == "/nodes/pve1/qemu/101/config":
			// Running on a serial display, with a vga std an operator set by hand pending: only current=1 answers the
			// display in effect. The portal itself never writes vga on a running VM.
			vga := "std"
			if r.URL.Query().Get("current") == "1" {
				vga = "serial0"
			}
			data(w, map[string]any{"name": "web", "scsi0": "z:vm-101-disk-0,size=8G", "net0": "virtio=AA:BB:CC:00:00:01,bridge=v1,firewall=1", "vga": vga, "serial0": "socket"})
		case path == "/nodes/pve1/qemu/102/config":
			data(w, map[string]any{"name": "db", "scsi0": "z:vm-102-disk-0,size=8G", "net0": "virtio=AA:BB:CC:00:00:02,bridge=v10,firewall=1"})
		case strings.Contains(path, "/tasks/") && strings.HasSuffix(path, "/status"):
			data(w, map[string]any{"status": "stopped", "exitstatus": "OK"})
		case r.Method == http.MethodGet:
			data(w, []any{})
		default:
			data(w, upid)
		}
	}))
	t.Cleanup(srv.Close)
	ps, err := pve.NewService(pve.Config{APIURL: srv.URL, TokenID: "t", Secret: "s"}, "svc", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// consoleSite is a project p1 of one owner on the Proxmox provider svc (config pveConfig) behind the real router, with
// the SERVER rows of VM 101 and 102 and the NETWORK row of vnet v1. call sends a POST as the owner, or the method the
// path starts with ("DELETE /cloud/...").
func consoleSite(t *testing.T, f *consolePVE, pveConfig pgdoc.M) (repo *cloud.Repo, ids map[string]string, call func(path, body string, header ...string) (int, map[string]any)) {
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
	h.SetProxmox(func(*externalservice.ExternalService) (*pve.Service, error) { return ps, nil })
	h.SetSDNLock(lock.New(db))
	router := chi.NewRouter()
	h.Routes(router)
	f.site = router
	pveConfig["provider"] = "proxmox"
	projectDoc := pgdoc.M{"_id": "p1", "name": "p", "status": project.StatusEnabled, "organizationId": "o1",
		"memberships": []pgdoc.M{{"sub": sub, "role": project.RoleOwner}},
		"services": []any{
			pgdoc.M{"serviceId": "svc", "provider": "proxmox", "region": "r", "pool": "pc-p1"},
			pgdoc.M{"serviceId": "nas", "provider": "truenas", "region": "r"},
		}}
	if f.projectPublicNetworks != nil {
		projectDoc["publicNetworkIds"] = f.projectPublicNetworks
	}
	for coll, doc := range map[string]pgdoc.M{
		"users":                {"sub": sub, "email": "o@example.org"},
		"organization":         {"_id": "o1", "name": "o"},
		"organization_members": {"organizationId": "o1", "sub": sub, "roles": []string{"OWNER"}},
		"externalService":      {"_id": "svc", "name": "pve", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": pveConfig},
		"project":              projectDoc,
	} {
		mustInsert(t, db, coll, doc)
	}
	// The file server sits on the nodes' management network (192.0.2.0/24 in the fake).
	nasConfig := pgdoc.M{"provider": "truenas", "apiUrl": "https://192.0.2.100", "parentDataset": "tank/pc"}
	if f.nasMountHost != "" {
		nasConfig["mountHost"] = f.nasMountHost
	}
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "nas", "name": "nas", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": nasConfig})
	ids = map[string]string{}
	for _, row := range []cloud.CloudResource{
		{Type: cloud.TypeServer, ExternalID: "101", Data: map[string]any{"server": map[string]any{"name": "web"}}},
		{Type: cloud.TypeServer, ExternalID: "102", Data: map[string]any{"server": map[string]any{"name": "db"}}},
		{Type: cloud.TypeNetwork, ExternalID: "v1", Data: map[string]any{"network": map[string]any{"name": "net", "zone": "pc"}}},
	} {
		row.ServiceID, row.ProjectID, row.Region = "svc", "p1", "r"
		saved, err := repo.Insert(ctx, &row)
		if err != nil {
			t.Fatal(err)
		}
		ids[saved.ExternalID] = saved.ID
	}
	return repo, ids, func(path, body string, header ...string) (int, map[string]any) {
		t.Helper()
		method := http.MethodPost
		if m, p, ok := strings.Cut(path, " "); ok {
			method, path = m, p
		}
		req := httptest.NewRequest(method, "/project/p1"+path, strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: sub}))
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var env struct {
			Data   map[string]any `json:"data"`
			Errors map[string]any `json:"errors"`
		}
		accepted := w.Code == http.StatusAccepted && w.Body.Len() == 0 // a 202 has no body
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil && !accepted {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if env.Data == nil {
			env.Data = env.Errors
		}
		return w.Code, env.Data
	}
}

// The customer console defects of the production acceptance on v0.8.0 that an API answer decides
// (run-1/host105/acceptance-console.md, table "Product defects"). Each case is the request the console sends.
func TestCustomerConsoleAcceptanceDefects(t *testing.T) {
	ctx := context.Background()

	// D1: the network page's Servers tab asks GET_SERVERS, which a Proxmox provider answered with 400 "not supported".
	// The servers are the rows whose VM has a NIC on the vnet: 101 sits on v1, and 102 on v10, which "bridge=v1" is a
	// prefix of.
	t.Run("D1 GET_SERVERS lists the servers on the network", func(t *testing.T) {
		_, ids, call := consoleSite(t, &consolePVE{}, pgdoc.M{})
		code, data := call("/cloud/"+ids["v1"]+"/action", `{"action":"GET_SERVERS"}`)
		rows, _ := data["result"].([]any)
		if code != http.StatusOK || len(rows) != 1 {
			t.Fatalf("GET_SERVERS: %d %v", code, data)
		}
		if row, _ := rows[0].(map[string]any); row["id"] != ids["101"] {
			t.Fatalf("server on v1: %v, want row %s", rows[0], ids["101"])
		}
	})

	// D2: the Subnets tab reads data.network.subnetDetails, which only the sync wrote: on a site without the scheduled
	// sync a new network showed no subnet, so its SNAT could not be changed and the subnet not removed.
	t.Run("D2 a new network's row has its subnet details", func(t *testing.T) {
		f := &consolePVE{}
		repo, _, call := consoleSite(t, f, pgdoc.M{"network": pgdoc.M{
			"defaultZone": "pc", "cidrPool": "10.100.0.0/16", "zones": pgdoc.M{"pc": pgdoc.M{"kind": "simple"}},
		}})
		code, data := call("/cloud", `{"type":"NETWORK","data":{"name":"demo-net"}}`)
		if code != http.StatusOK {
			t.Fatalf("create network: %d %v (writes %v)", code, data, f.writes)
		}
		row, err := repo.FindByID(ctx, fmt.Sprint(data["id"]))
		if err != nil || row == nil {
			t.Fatalf("the network's row: %v, %v", row, err)
		}
		net, _ := row.Data["network"].(map[string]any)
		details, _ := net["subnetDetails"].([]any)
		if len(details) != 1 {
			t.Fatalf("subnetDetails: %v", net)
		}
		if d, _ := details[0].(map[string]any); d["cidr"] != "10.100.0.0/24" || d["gateway"] != "10.100.0.1" || d["snat"] != true || d["cidr"] != net["cidr"] {
			t.Fatalf("subnet detail %v of network %v", details[0], net)
		}
	})

	// D8: a snapshot delete 4 s after a rollback and its restart were done failed on production with the node task
	// "can't lock file ... got timeout" (PVE waits 10 s for the VM's config lock), which the API answers as 409 busy.
	// The delete asks again, three times in all, and only for that failure: any other one is answered at once.
	t.Run("D8 a snapshot delete waits for the config lock", func(t *testing.T) {
		const lockTimeout = "can't lock file '/var/lock/qemu-server/lock-101.conf' - got timeout"
		// The server has the snapshot: the delete looks it up before it asks Proxmox to delete it.
		const snapshots = "GET /nodes/pve1/qemu/101/snapshot"
		listed := func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"data":[{"name":"t-snap1","snaptime":1},{"name":"current","parent":"t-snap1"}]}`)
		}
		for _, tt := range []struct {
			name   string
			failed int    // how many delete tasks end on exit
			exit   string // the failed tasks' exit status
			code   int
			tries  int
		}{
			{"lock free on the third try", 2, lockTimeout, http.StatusOK, 3},
			{"lock held throughout", 9, lockTimeout, http.StatusConflict, 3},
			{"another failure is not asked again", 9, "VM is locked (snapshot-delete)", http.StatusConflict, 1},
		} {
			t.Run(tt.name, func(t *testing.T) {
				f := &consolePVE{}
				deletes := 0
				f.routes = map[string]func(http.ResponseWriter, *http.Request){
					snapshots: listed,
					"DELETE /nodes/pve1/qemu/101/snapshot/t-snap1": func(w http.ResponseWriter, _ *http.Request) {
						deletes++
						fmt.Fprintf(w, `{"data":"UPID:pve1:0:0:0:qmdelsnapshot:101:u:%d:"}`, deletes)
					},
				}
				for n := 1; n <= tt.failed; n++ {
					f.routes[fmt.Sprintf("GET /nodes/pve1/tasks/UPID:pve1:0:0:0:qmdelsnapshot:101:u:%d:/status", n)] = func(w http.ResponseWriter, _ *http.Request) {
						_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"status": "stopped", "exitstatus": tt.exit}})
					}
				}
				_, ids, call := consoleSite(t, f, pgdoc.M{})
				code, data := call("/cloud/"+ids["101"]+"/action", `{"action":"DELETE_SNAPSHOT","data":{"name":"t-snap1"}}`)
				if code != tt.code || deletes != tt.tries {
					t.Fatalf("delete: %d %v after %d tries, want %d after %d", code, data, deletes, tt.code, tt.tries)
				}
				if msg := fmt.Sprint(data["message"]); tt.code == http.StatusConflict && !strings.Contains(msg, "busy with another operation") {
					t.Fatalf("refusal: %v", data)
				}
			})
		}
		// A snapshot the server does not have is not found, and Proxmox is not asked to delete it: its task failed
		// there, which the API answered as 502 (#663).
		t.Run("a snapshot that is not there", func(t *testing.T) {
			deletes := 0
			f := &consolePVE{routes: map[string]func(http.ResponseWriter, *http.Request){
				snapshots: listed,
				"DELETE /nodes/pve1/qemu/101/snapshot/t-gone": func(w http.ResponseWriter, _ *http.Request) {
					deletes++
					fmt.Fprint(w, `{"data":"UPID:pve1:0:0:0:qmdelsnapshot:101:u:1:"}`)
				},
			}}
			_, ids, call := consoleSite(t, f, pgdoc.M{})
			code, data := call("/cloud/"+ids["101"]+"/action", `{"action":"DELETE_SNAPSHOT","data":{"name":"t-gone"}}`)
			if code != http.StatusNotFound || deletes != 0 {
				t.Fatalf("delete: %d %v after %d tries, want 404 and none", code, data, deletes)
			}
		})
		// Proxmox refuses the delete until the server's replication has run, and while it runs: both are a wait, not a
		// failing backend, and the tenant reads one sentence for both.
		for name, exit := range map[string]string{
			"a snapshot that is not replicated yet":           "snapshot 'before-upgrade' needed by replication job '101-0' - run replication first",
			"a snapshot of a server that is being replicated": "Failed to obtain guest migration lock - replication running?",
		} {
			t.Run(name, func(t *testing.T) {
				deletes := 0
				f := &consolePVE{routes: map[string]func(http.ResponseWriter, *http.Request){
					"GET /nodes/pve1/qemu/101/snapshot": func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprint(w, `{"data":[{"name":"before-upgrade","snaptime":1},{"name":"current","parent":"before-upgrade"}]}`)
					},
					"DELETE /nodes/pve1/qemu/101/snapshot/before-upgrade": func(w http.ResponseWriter, _ *http.Request) {
						deletes++
						fmt.Fprint(w, `{"data":"UPID:pve1:0:0:0:qmdelsnapshot:101:u:1:"}`)
					},
					"GET /nodes/pve1/tasks/UPID:pve1:0:0:0:qmdelsnapshot:101:u:1:/status": func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprintf(w, `{"data":{"status":"stopped","exitstatus":%q}}`, exit)
					},
					"GET /cluster/replication": func(w http.ResponseWriter, _ *http.Request) {
						fmt.Fprint(w, `{"data":[{"id":"101-0","guest":101,"target":"pve2"}]}`)
					},
				}}
				_, ids, call := consoleSite(t, f, pgdoc.M{})
				code, data := call("/cloud/"+ids["101"]+"/action", `{"action":"DELETE_SNAPSHOT","data":{"name":"before-upgrade"}}`)
				if code != http.StatusConflict || deletes != 1 {
					t.Fatalf("delete: %d %v after %d tries, want 409 after 1", code, data, deletes)
				}
				if msg := fmt.Sprint(data["message"]); msg != "Snapshot before-upgrade cannot be deleted until the server's next copy to the second node is done. See Protection for its state" {
					t.Fatalf("refusal: %v", data)
				}
			})
		}
	})

	// D12: CREATE_BACKUP answered {"id":""}. The answer names the archive vzdump just wrote: the newest of this server
	// and this project on the store.
	t.Run("D12 CREATE_BACKUP answers with the new archive's id", func(t *testing.T) {
		f := &consolePVE{}
		archives := `{"volid":"nas-backup:backup/old","ctime":10,"size":5,"notes":"proxcloud project=p1 server=web"}`
		f.routes = map[string]func(http.ResponseWriter, *http.Request){
			"GET /nodes/pve1/storage/nas-backup/content": func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"data":[%s]}`, archives)
			},
			"POST /nodes/pve1/vzdump": func(w http.ResponseWriter, _ *http.Request) {
				archives += `,{"volid":"nas-backup:backup/new","ctime":20,"size":6,"notes":"proxcloud project=p1 server=web"}` +
					`,{"volid":"nas-backup:backup/theirs","ctime":30,"size":7,"notes":"proxcloud project=p11 server=web"}`
				fmt.Fprint(w, `{"data":"UPID:pve1:0:0:0:vzdump:101:u:"}`)
			},
		}
		_, ids, call := consoleSite(t, f, pgdoc.M{"backupStorage": "nas-backup"})
		code, data := call("/cloud/"+ids["101"]+"/action", `{"action":"CREATE_BACKUP"}`)
		result, _ := data["result"].(map[string]any)
		if code != http.StatusOK || result["id"] != "nas-backup:backup/new" {
			t.Fatalf("CREATE_BACKUP: %d %v", code, data)
		}
	})

	// D9: a share made on a file server inside a network the compute provider keeps tenants out of cannot be mounted
	// from the project's networks. The create dialog asks first. The node's management network is 192.0.2.0/24; a file
	// server outside it and outside network.blockedCidrs is reachable, and the dialog says nothing.
	t.Run("D9 the share provider says when tenant networks cannot reach it", func(t *testing.T) {
		for _, tt := range []struct {
			name, mountHost string
			blocked         []string
			warned          string // the host the one warning names; empty: no warning
		}{
			{"on the nodes' management network", "", nil, "192.0.2.100"},
			{"inside network.blockedCidrs", "198.51.100.20", []string{"198.51.100.0/24"}, "198.51.100.20"},
			{"reachable", "198.51.100.20", nil, ""},
		} {
			t.Run(tt.name, func(t *testing.T) {
				_, _, call := consoleSite(t, &consolePVE{nasMountHost: tt.mountHost}, pgdoc.M{"network": pgdoc.M{"blockedCidrs": tt.blocked}})
				code, data := call("/cloud/action", `{"action":"LIST_SHARE_WARNINGS"}`, "x-service-id", "nas")
				warnings, ok := data["result"].([]any)
				if code != http.StatusOK || !ok {
					t.Fatalf("LIST_SHARE_WARNINGS: %d %v", code, data)
				}
				if tt.warned == "" && len(warnings) != 0 || tt.warned != "" && (len(warnings) != 1 || !strings.Contains(fmt.Sprint(warnings[0]), tt.warned)) {
					t.Fatalf("warnings %v, want one naming %q", warnings, tt.warned)
				}
			})
		}
	})

	// UX 3: load balancers were in the menu of a site that cannot make one, and the create refused one thing at a
	// time. The page asks first: no public network for the project, no public address left, no appliance image.
	t.Run("the compute provider says what a load balancer lacks on this site", func(t *testing.T) {
		public := []any{pgdoc.M{"id": "vmbr1", "name": "Internet", "cidr": "203.0.113.0/24", "gateway": "203.0.113.1"}}
		image := pgdoc.M{"debian-13": pgdoc.M{"vmid": 9000, "node": "pve1"}}
		for _, tt := range []struct {
			name   string
			config pgdoc.M
			want   []string // one substring per warning, in order
		}{
			{"nothing set up", pgdoc.M{}, []string{"No public network is available", "debian-13, is not in this site's image catalog"}},
			{"public address quota 0", pgdoc.M{"network": pgdoc.M{"publicNetworks": public}, "templates": image,
				"provisioning": pgdoc.M{"quota": pgdoc.M{"floatingIps": 0}}}, []string{"cannot take another (Quota exceeded for floatingIps"}},
			{"another image named, absent", pgdoc.M{"network": pgdoc.M{"publicNetworks": public}, "templates": image, "lbImage": "debian-12"},
				[]string{"debian-12, is not in this site's image catalog"}},
			{"a public network the project is not allowed", pgdoc.M{"network": pgdoc.M{"publicNetworks": public}, "templates": image},
				[]string{"No public network is available"}},
			{"ready", pgdoc.M{"network": pgdoc.M{"publicNetworks": public}, "templates": image}, nil},
		} {
			t.Run(tt.name, func(t *testing.T) {
				f := &consolePVE{}
				if strings.Contains(tt.name, "not allowed") {
					f.projectPublicNetworks = []string{"vmbr9"}
				}
				_, _, call := consoleSite(t, f, tt.config)
				code, data := call("/cloud/action", `{"action":"LIST_LOAD_BALANCER_WARNINGS"}`, "x-service-id", "svc")
				warnings, ok := data["result"].([]any)
				if code != http.StatusOK || !ok || len(warnings) != len(tt.want) {
					t.Fatalf("LIST_LOAD_BALANCER_WARNINGS: %d %v, want %d warnings", code, data, len(tt.want))
				}
				for i, want := range tt.want {
					if !strings.Contains(fmt.Sprint(warnings[i]), want) {
						t.Errorf("warning %d = %q, want it to hold %q", i, warnings[i], want)
					}
				}
			})
		}
	})

	// D13 and the console's first tab: the page asks what its socket cannot tell it. VM 101 shows its display on the
	// serial port (vga serial0, with vga std pending until its next stop and start), VM 102 does not.
	t.Run("GET_CONSOLE_STATE says where the display is and since when the server runs", func(t *testing.T) {
		_, ids, call := consoleSite(t, &consolePVE{}, pgdoc.M{})
		for vmid, serial := range map[string]bool{"101": true, "102": false} {
			code, data := call("/cloud/"+ids[vmid]+"/action", `{"action":"GET_CONSOLE_STATE"}`)
			result, _ := data["result"].(map[string]any)
			if code != http.StatusOK || result["serialDisplay"] != serial || result["status"] != "running" || result["uptime"] != float64(30) {
				t.Fatalf("GET_CONSOLE_STATE of %s: %d %v", vmid, code, data)
			}
		}
	})
}

// Proxmox refreshes the name in /cluster/resources only with its status broadcast, so for seconds after a create has
// answered the list still shows the server's build name while the node has the tenant's. The create has answered: an
// operation on the server works.
func TestServerUsableWhileTheListShowsItsBuildName(t *testing.T) {
	lagging := func() *consolePVE { return &consolePVE{listName: "pc-build-1764554400-0123456789ab"} }

	t.Run("a snapshot list", func(t *testing.T) {
		_, ids, call := consoleSite(t, lagging(), pgdoc.M{})
		code, data := call("/cloud/"+ids["101"]+"/action", `{"action":"LIST_SNAPSHOTS"}`)
		if _, listed := data["result"].([]any); code != http.StatusOK || !listed {
			t.Fatalf("LIST_SNAPSHOTS: %d %v, want 200 and the list", code, data)
		}
	})

	t.Run("a snapshot create", func(t *testing.T) {
		f := lagging()
		// The server's disk is on storage z: one that has snapshots.
		f.routes = map[string]func(http.ResponseWriter, *http.Request){
			"GET /storage": func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"data":[{"storage":"z","type":"zfspool","content":"images"}]}`)
			},
		}
		_, ids, call := consoleSite(t, f, pgdoc.M{})
		code, data := call("/cloud/"+ids["101"]+"/action", `{"action":"CREATE_SNAPSHOT","data":{"name":"t-snap1"}}`)
		result, _ := data["result"].(map[string]any)
		if code != http.StatusOK || result["name"] != "t-snap1" {
			t.Fatalf("CREATE_SNAPSHOT: %d %v, want 200 and the snapshot's name (writes %v)", code, data, f.writes)
		}
	})

	// HolderOperations is unset here; production's retire is pve's TestFencedRetirementWhileTheListShowsTheBuildName.
	t.Run("a delete, which archives the server's row", func(t *testing.T) {
		ctx := context.Background()
		f := lagging()
		repo, ids, call := consoleSite(t, f, pgdoc.M{})
		code, data := call("DELETE /cloud/"+ids["101"]+"?deleteVolumes=true", "")
		if code != http.StatusAccepted || !slices.Contains(f.writes, "DELETE /nodes/pve1/qemu/101") {
			t.Fatalf("delete: %d %v, want 202 and the VM destroyed (writes %v)", code, data, f.writes)
		}
		if row, err := repo.FindByID(ctx, ids["101"]); err != nil || row != nil {
			t.Fatalf("the server's row after the delete: %v, %v", row, err)
		}
		archived, err := repo.FindArchivedSince(ctx, "p1", "svc", time.Time{})
		if err != nil || len(archived) != 1 || archived[0].CloudResourceID != ids["101"] {
			t.Fatalf("archived rows: %+v, %v; want the server's", archived, err)
		}
	})
}

// A create of a type the Proxmox provider does not offer, sent with no serviceId, lands on that provider: the 400 has
// to say how to reach the service that offers the type (#661). An empty serviceId is refused before any provider.
func TestPVECreateUnsupportedTypeNamesServiceID(t *testing.T) {
	_, _, call := consoleSite(t, &consolePVE{}, pgdoc.M{})
	for path, want := range map[string]string{
		"/cloud":            "name the service that offers it with serviceId",
		"/cloud?serviceId=": "serviceId must not be empty",
	} {
		code, data := call(path, `{"type":"DATABASE_CLUSTER","data":{"name":"d"}}`)
		if msg := fmt.Sprint(data["message"]); code != http.StatusBadRequest || !strings.HasSuffix(msg, want) {
			t.Errorf("%s: %d %q, want 400 ending %q", path, code, msg, want)
		}
	}
}

// buildingRoutes answers VM 101 as a create leaves it before its rename: the cluster's list, which has it in pool, and
// the node (status and config) all report a build name.
func buildingRoutes(pool string) map[string]func(http.ResponseWriter, *http.Request) {
	const name = "pc-build-1764554400-0123456789ab"
	data := func(v any) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	}
	return map[string]func(http.ResponseWriter, *http.Request){
		"GET /cluster/resources": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("type") == "storage" {
				data([]map[string]any{{"type": "storage", "storage": "nas-backup", "node": "pve1", "status": "available", "maxdisk": 1 << 40, "disk": 0}})(w, r)
				return
			}
			data([]map[string]any{
				{"id": "qemu/101", "type": "qemu", "vmid": 101, "name": name, "node": "pve1", "pool": pool, "status": "stopped"},
				{"id": "qemu/102", "type": "qemu", "vmid": 102, "name": "db", "node": "pve1", "pool": "pc-p1", "status": "running"},
			})(w, r)
		},
		"GET /nodes/pve1/qemu/101/status/current": data(map[string]any{"status": "stopped", "qmpstatus": "stopped", "name": name}),
		"GET /nodes/pve1/qemu/101/config":         data(map[string]any{"name": name, "scsi0": "z:vm-101-disk-0,size=8G", "net0": "virtio=AA:BB:CC:00:00:01,bridge=v1,firewall=1"}),
	}
}

// A server that is still being built is not a missing one (#689): an operation that looks it up answers 409 "still
// being created" with a Retry-After header and changes nothing, where it used to answer 404 "Server not found".
func TestServerStillBeingBuiltAnswersRetry(t *testing.T) {
	ctx := context.Background()
	const stillBuilding = "The server is still being created. Try again in a moment"
	// do sends one request as the owner and answers the status, the error's message and the Retry-After header.
	do := func(t *testing.T, f *consolePVE, method, path, body string) (int, string, string) {
		t.Helper()
		req := httptest.NewRequest(method, "/project/p1"+path, strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "owner-sub"}))
		w := httptest.NewRecorder()
		f.site.ServeHTTP(w, req)
		var env struct {
			Errors struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		return w.Code, env.Errors.Message, w.Header().Get("Retry-After")
	}

	t.Run("an operation on it answers 409 with Retry-After and changes nothing", func(t *testing.T) {
		f := &consolePVE{routes: buildingRoutes("pc-p1")}
		// The project's security group web-sg, which the attach resolves before it looks the server up.
		f.routes["GET /cluster/firewall/groups"] = func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"data":[{"group":"sg1","comment":"st:p1:web-sg"}]}`)
		}
		// The image a rebuild names and the volume type a new volume takes: both are checked before the server is looked up.
		repo, ids, _ := consoleSite(t, f, pgdoc.M{
			"templates":       pgdoc.M{"debian-13": pgdoc.M{"vmid": 9000, "node": "pve1"}},
			"storageProfiles": pgdoc.M{"std": pgdoc.M{"storages": pgdoc.M{"*": "z"}}}, "defaultStorageProfile": "std",
		})
		server := "/cloud/" + ids["101"]
		volume, err := repo.Insert(ctx, &cloud.CloudResource{ServiceID: "svc", ProjectID: "p1", Region: "r", Type: cloud.TypeVolume,
			ExternalID: "z:vm-101-disk-1", Data: map[string]any{"volume": map[string]any{"vmid": 101, "size": 1}}})
		if err != nil {
			t.Fatal(err)
		}
		for _, tt := range []struct{ name, method, path, body string }{
			{"snapshot list", http.MethodPost, server + "/action", `{"action":"LIST_SNAPSHOTS"}`},
			{"snapshot create", http.MethodPost, server + "/action", `{"action":"CREATE_SNAPSHOT","data":{"name":"t-snap1"}}`},
			{"server delete", http.MethodDelete, server + "?deleteVolumes=true", ""},
			// Handlers that look the server up themselves and answered 404 for any failure of the lookup.
			{"protection read", http.MethodPost, server + "/action", `{"action":"GET_PROTECTION"}`},
			{"egress policy", http.MethodPost, server + "/action", `{"action":"SET_EGRESS_POLICY","data":{"egressPolicy":"allow"}}`},
			{"rebuild", http.MethodPost, server + "/action", `{"action":"REBUILD","data":{"imageId":"debian-13"}}`},
			{"image from the server", http.MethodPost, "/cloud", `{"type":"IMAGE","data":{"name":"img1","serverId":"` + ids["101"] + `"}}`},
			{"volume on the server", http.MethodPost, "/cloud", `{"type":"VOLUME","data":{"sizeGiB":1,"serverId":"` + ids["101"] + `"}}`},
			{"retype of a volume on the server", http.MethodPost, "/cloud/" + volume.ID + "/action", `{"action":"RETYPE","data":{"newType":"std"}}`},
			{"console state", http.MethodPost, server + "/action", `{"action":"GET_CONSOLE_STATE"}`},
			{"security group attach", http.MethodPost, server + "/action", `{"action":"ADD_SECURITY_GROUP","data":{"securityGroup":"sg1"}}`},
		} {
			t.Run(tt.name, func(t *testing.T) {
				if code, msg, retry := do(t, f, tt.method, tt.path, tt.body); code != http.StatusConflict || msg != stillBuilding || retry != "10" {
					t.Fatalf("%d %q, Retry-After %q; want 409 %q and Retry-After 10", code, msg, retry, stillBuilding)
				}
			})
		}
		if row, err := repo.FindByID(ctx, ids["101"]); err != nil || row == nil {
			t.Fatalf("the server's row after the refusals: %v, %v; want it kept", row, err)
		}
		if len(f.writes) != 0 {
			t.Fatalf("writes to Proxmox: %v, want none", f.writes)
		}
	})

	// The console's own refusal is for a server that cannot be read, and stays: here the node does not answer for it.
	t.Run("a server that cannot be read keeps the console state's answer", func(t *testing.T) {
		f := &consolePVE{routes: map[string]func(http.ResponseWriter, *http.Request){
			"GET /nodes/pve1/qemu/101/status/current": func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "no answer", http.StatusInternalServerError)
			},
		}}
		_, ids, _ := consoleSite(t, f, pgdoc.M{})
		code, msg, retry := do(t, f, http.MethodPost, "/cloud/"+ids["101"]+"/action", `{"action":"GET_CONSOLE_STATE"}`)
		if code != http.StatusConflict || msg != "The server cannot be read right now" || retry != "" {
			t.Fatalf("%d %q, Retry-After %q; want 409 %q and no Retry-After", code, msg, retry, "The server cannot be read right now")
		}
	})

	// The pool is checked first: of a VM in another project's pool a tenant learns nothing, not even that it is being
	// built. And a resource id that names no row never reaches the lookup.
	t.Run("a server of another project and an unknown resource stay 404", func(t *testing.T) {
		f := &consolePVE{routes: buildingRoutes("pc-p2")}
		repo, ids, _ := consoleSite(t, f, pgdoc.M{})
		server := "/cloud/" + ids["101"]
		for _, tt := range []struct{ name, method, path, body, want string }{
			{"snapshot list", http.MethodPost, server + "/action", `{"action":"LIST_SNAPSHOTS"}`, "Server not found"},
			{"server delete", http.MethodDelete, server + "?deleteVolumes=true", "", "Server not found"},
			{"protection read", http.MethodPost, server + "/action", `{"action":"GET_PROTECTION"}`, "Server not found"},
			{"egress policy", http.MethodPost, server + "/action", `{"action":"SET_EGRESS_POLICY","data":{"egressPolicy":"allow"}}`, "Server not found"},
			{"unknown id, snapshot list", http.MethodPost, "/cloud/no-such-resource/action", `{"action":"LIST_SNAPSHOTS"}`, "Resource not found"},
			{"unknown id, delete", http.MethodDelete, "/cloud/no-such-resource", "", "Resource not found"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				if code, msg, retry := do(t, f, tt.method, tt.path, tt.body); code != http.StatusNotFound || msg != tt.want || retry != "" {
					t.Fatalf("%d %q, Retry-After %q; want 404 %q and no Retry-After", code, msg, retry, tt.want)
				}
			})
		}
		if row, err := repo.FindByID(ctx, ids["101"]); err != nil || row == nil {
			t.Fatalf("the server's row after the refusals: %v, %v; want it kept", row, err)
		}
		if len(f.writes) != 0 {
			t.Fatalf("writes to Proxmox: %v, want none", f.writes)
		}
	})
}
