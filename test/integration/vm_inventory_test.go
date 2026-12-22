//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/syncjob"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

type vmInventoryWire struct {
	mode            string
	full            bool
	reads           int
	mutate          func()
	mutations       int
	aclReads        int
	protectionReads int
	// documented gives the token exactly the grants of docs/proxmox-permissions.md:
	// Sys.Audit on / (not propagated) and /nodes, the platform role on /pool, nothing
	// on /access or /vms, NoAccess on the fenced pools.
	documented bool
	nextids    int
	// What the drill of v0.11.0-rc.1 saw and this fake did not model (N2-1). power "stopped" or "paused": Proxmox says
	// so, and the guest agent of such a VM answers nobody. A paused VM is listed as "paused" in /cluster/resources, as
	// the lab's Proxmox lists it (v0.11.0-rc.2 drill, N3-5: this fake listed it "running", and the inventory refused
	// the status it had never seen); power "paused-unlisted" is a Proxmox that lists it "running", where only
	// status/current tells. lb: the VM is a load balancer's appliance (its tag), with
	// the address the product configured on net0. agentIPs: what a running guest reports on its second NIC, as the
	// master of a pair reports the balancer's address. agentAsked counts the agent reads.
	power      string
	lb         bool
	agentIPs   []string
	agentAsked int
	// snaps are VM 101's snapshots next to PVE's "current" entry. protectedSince (unix) makes it a replicated,
	// HA-managed VM whose first sync landed then.
	snaps          []any
	protectedSince int64
	// protectedUnstamped: the protection is up and its tags hold no start (a rollback to before the enable).
	// protectedNoJob: the replication job was removed by hand; the tags and HA are as they were.
	// protectedNoHA: the HA resource was removed by hand, which reads as syncing.
	// protectedNeverSynced: the job's status has no sync yet.
	protectedUnstamped, protectedNoJob, protectedNoHA, protectedNeverSynced bool
	// heals lets the portal write what it repairs of a protection: the HA resource, its rule and the VM's tags.
	heals bool
	// refuseTag and refuseHA make the VM's tags or its HA resource refuse that repair.
	refuseTag, refuseHA bool
	snapsRead           func() // runs once the snapshot list has been answered
	listing             func() // runs before a VM list is answered
}

func (f *vmInventoryWire) tags() string {
	if f.lb {
		return "proxcloud;pc-c-1;pc-lb-abc"
	}
	if f.protectedUnstamped {
		return "proxcloud;pc-c-1;pc-protected"
	}
	if f.protectedSince != 0 {
		return fmt.Sprintf("proxcloud;pc-c-1;pc-protected;pc-p-%d", f.protectedSince)
	}
	return "proxcloud;pc-c-1"
}

// held reports whether a guest holds the VMID anywhere in the cluster, seen or not.
func (f *vmInventoryWire) held(id int) bool {
	switch id {
	case 101:
		return f.mode != "empty" && f.mode != "partial-nodes" && f.mode != "foreign-ip"
	case 102:
		return f.mode == "partial" || f.mode == "partial-protected" || f.mode == "foreign-ip"
	}
	return false
}

func vmWireRow(id int, template bool) map[string]any {
	t := 0
	if template {
		t = 1
	}
	return map[string]any{"id": fmt.Sprintf("qemu/%d", id), "type": "qemu", "vmid": id, "node": "n1", "pool": "pc-p", "name": fmt.Sprintf("vm-%d", id), "status": "running", "template": t, "tags": "proxcloud;pc-c-1", "maxcpu": 2, "maxmem": int64(2 << 30), "maxdisk": int64(8 << 30)}
}
func (f *vmInventoryWire) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		f.mutations++
	}
	if f.heals && r.Method != "GET" {
		_ = r.ParseForm()
		if f.refuseTag && strings.HasSuffix(r.URL.Path, "/config") || f.refuseHA && strings.HasSuffix(r.URL.Path, "/ha/resources") {
			w.WriteHeader(500)
			return
		}
		switch path := strings.TrimPrefix(r.URL.Path, "/api2/json"); {
		case path == "/cluster/ha/resources":
			f.protectedNoHA = false
		case strings.HasSuffix(path, "/config"):
			if _, since, ok := strings.Cut(r.Form.Get("tags"), "pc-p-"); ok {
				since, _, _ = strings.Cut(since, ";")
				f.protectedSince, _ = strconv.ParseInt(since, 10, 64)
				f.protectedUnstamped = false
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil})
		return
	}
	if r.Method != "GET" || r.Header.Get("Authorization") != "PVEAPIToken=portal@pve!inventory=key" || r.URL.Query().Get("userid") != "" {
		w.WriteHeader(403)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	write := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	gone := f.mode == "empty" || f.mode == "denied" || f.mode == "masked" || f.mode == "hidden" || f.mode == "partial-nodes" || f.mode == "pool-unaudited" || f.mode == "taken-during-proof" || f.mode == "nextid-null"
	template := f.mode == "template"
	// The VMID is held by a VM of another project's pool: the same VM moved there, or another one.
	elsewhere := f.mode == "moved-elsewhere" || f.mode == "reused-elsewhere" || f.mode == "moved-no-smbios"
	switch {
	case strings.HasSuffix(path, "/agent/network-get-interfaces"):
		f.agentAsked++
		if f.power != "" { // PVE: "VM 101 is not running" for a stopped VM, a timeout turned into 500 for a paused one
			w.WriteHeader(500)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": "QEMU guest agent is not running\n"})
			return
		}
		switch f.mode {
		case "agent-null":
			write(nil)
		case "agent-missing":
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case "agent-object":
			write(map[string]any{})
		case "agent-result-null":
			write(map[string]any{"result": nil})
		case "agent-empty-interface":
			write(map[string]any{"result": []any{map[string]any{}}})
		case "agent-null-addresses":
			write(map[string]any{"result": []any{map[string]any{"name": "eth0", "hardware-address": "AA:BB:CC:DD:EE:01", "ip-addresses": nil}}})
		case "agent-403":
			w.WriteHeader(403)
		default:
			if len(f.agentIPs) == 0 {
				write(map[string]any{"result": []any{}})
				return
			}
			var ips []any
			for _, ip := range f.agentIPs {
				ips = append(ips, map[string]any{"ip-address": ip, "ip-address-type": "ipv4", "prefix": 24})
			}
			write(map[string]any{"result": []any{
				map[string]any{"name": "eth0", "hardware-address": "AA:BB:CC:DD:EE:01", "ip-addresses": []any{map[string]any{"ip-address": "10.0.0.31", "ip-address-type": "ipv4", "prefix": 24}}},
				map[string]any{"name": "eth1", "hardware-address": "AA:BB:CC:DD:EE:02", "ip-addresses": ips},
			}})
		}
		return
	case strings.Contains(path, "/replication/") && strings.HasSuffix(path, "/status"):
		f.protectionReads++
		if f.mode == "status-403" {
			w.WriteHeader(403)
			return
		}
		if f.mode == "status-empty" {
			write(map[string]any{})
			return
		}
		lastSync := 1
		if f.protectedNeverSynced {
			lastSync = 0
		}
		write(map[string]any{"last_sync": lastSync, "fail_count": 0})
		return
	case path == "/cluster/replication":
		if f.mode == "partial-protected" {
			write([]any{map[string]any{"id": "102-0", "guest": 102, "target": "n2", "schedule": "*/15"}})
			return
		}
		if f.mode == "protection-null" {
			write(nil)
		} else if f.protectedSince != 0 && !f.protectedNoJob {
			job := map[string]any{"id": "101-0", "guest": 101, "target": "n2", "schedule": "*/15"}
			if f.mode == "job-no-guest" {
				delete(job, "guest")
			}
			write([]any{job})
		} else {
			write([]any{})
		}
		return
	case path == "/cluster/ha/resources" && f.protectedSince != 0 && !f.protectedNoHA:
		write([]any{map[string]any{"sid": "vm:101", "state": "started"}})
		return
	case strings.HasSuffix(path, "/snapshot"):
		if f.mode == "snapshot-null" {
			write(nil)
		} else if f.mode == "snapshot-403" {
			w.WriteHeader(403)
		} else if f.mode == "snapshot-no-time" {
			write([]any{map[string]any{"name": "current"}, map[string]any{"name": "before-upgrade"}})
		} else {
			write(append([]any{map[string]any{"name": "current"}}, f.snaps...))
			if f.snapsRead != nil {
				f.snapsRead()
			}
		}
		return
	case strings.Contains(path, "/storage/"):
		if f.mode == "storage-403" {
			w.WriteHeader(403)
		} else if f.mode == "storage-null" {
			write(nil)
		} else {
			write([]any{})
		}
		return
	case path == "/cluster/nextid":
		// PVE reads the whole guest list here, whatever the token may audit.
		id, _ := strconv.Atoi(r.URL.Query().Get("vmid"))
		f.nextids++
		if f.mode == "nextid-null" { // a 2xx that does not echo the id proves nothing
			write(nil)
			return
		}
		// taken-during-proof: free at the first question, taken by an unseen guest before the second.
		if f.held(id) && !(f.mode == "taken-during-proof" && f.nextids == 1) {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": map[string]string{"vmid": fmt.Sprintf("VM %d already exists", id)}})
			return
		}
		write(strconv.Itoa(id))
	case path == "/cluster/resources":
		if r.URL.Query().Get("type") == "node" {
			write([]any{map[string]any{"type": "node", "node": "n1", "status": "online"}})
			return
		}
		if f.listing != nil {
			f.listing()
		}
		if f.mode == "null-page" {
			write(nil)
			return
		}
		if f.mode == "partial" || f.mode == "partial-protected" {
			write([]any{vmWireRow(102, false)})
			return
		}
		if f.mode == "foreign-ip" {
			row := vmWireRow(102, false)
			row["pool"] = "pc-foreign"
			write([]any{row})
			return
		}
		if gone {
			write([]any{})
			return
		}
		row := vmWireRow(101, template)
		if elsewhere {
			row["pool"] = "pc-other"
		}
		if f.mode == "page-template-null" {
			row["template"] = nil
		}
		if f.mode == "page-template-two" {
			row["template"] = 2
		}
		if f.mode == "page-template-string" {
			row["template"] = "1"
		}
		if f.mode == "page-null-cpu" {
			row["maxcpu"] = nil
		}
		if f.mode == "page-no-status" {
			delete(row, "status")
		}
		if f.mode == "holder" {
			row["tags"] = "proxcloud;pc-holder"
		}
		if f.mode == "migration" {
			row["lock"] = "migrate"
		}
		if f.lb || f.protectedSince != 0 {
			row["tags"] = f.tags()
		}
		if f.power == "stopped" || f.power == "paused" {
			row["status"] = f.power
		}
		write([]any{row})
	case path == "/nodes":
		status := "online"
		if f.mode == "offline" {
			status = "offline"
		}
		write([]any{map[string]any{"node": "n1", "status": status}})
	case path == "/cluster/status":
		out := []any{map[string]any{"type": "cluster", "quorate": 1}, map[string]any{"type": "node", "name": "n1", "online": 1}}
		if f.mode == "partial-nodes" {
			out = append(out, map[string]any{"type": "node", "name": "n2", "online": 1})
		}
		write(out)
	case path == "/pools/pc-p":
		if f.mode == "bad-pool" {
			write(map[string]any{"poolid": "pc-p"})
			return
		}
		members := []any{}
		if !gone && f.mode != "foreign-ip" && !elsewhere {
			id := 101
			if f.mode == "partial" || f.mode == "partial-protected" {
				id = 102
			}
			members = append(members, map[string]any{"type": "qemu", "id": fmt.Sprintf("qemu/%d", id), "vmid": id, "node": "n1"})
		}
		write(map[string]any{"poolid": "pc-p", "members": members})
	case path == "/access/permissions":
		p := r.URL.Query().Get("path")
		privs := map[string]int{}
		if p == "/access" || p == "/" {
			if f.full {
				privs["Sys.Audit"] = 1
			}
		} else if strings.HasPrefix(p, "/nodes") {
			privs["Sys.Audit"] = 1
		} else {
			privs["VM.Audit"] = 1
			privs["Pool.Audit"] = 1
		}
		if f.mode == "hidden" && p == "/vms/101" {
			privs = map[string]int{}
		}
		if f.documented {
			privs = map[string]int{}
			switch {
			case p == "/":
				privs["Sys.Audit"] = 0
			case strings.HasPrefix(p, "/nodes"):
				privs["Sys.Audit"] = 1
			case p == "/pool" || p == "/pool/pc-p":
				privs["Pool.Audit"] = 1
				if f.mode != "pool-unaudited" {
					privs["VM.Audit"] = 1
				}
			case p == "/vms/101" && !gone:
				privs["VM.Audit"] = 0 // through the pool: PVE does not propagate it
			}
		}
		write(map[string]any{p: privs})
	case path == "/access/acl":
		f.aclReads++
		rows := []any{}
		if f.mode == "hidden" {
			rows = append(rows, map[string]any{"path": "/vms/101", "type": "token", "ugid": "portal@pve!inventory", "roleid": "NoAccess", "propagate": 1})
		}
		if f.documented {
			for _, pool := range []string{"proxcloud-seed", "proxcloud-system"} {
				rows = append(rows, map[string]any{"path": "/pool/" + pool, "type": "token", "ugid": "portal@pve!inventory", "roleid": "NoAccess", "propagate": 1})
			}
		}
		write(rows)
	case strings.HasSuffix(path, "/config"):
		parts := strings.Split(path, "/")
		id, _ := strconv.Atoi(parts[4])
		if gone || f.mode == "foreign-ip" && id == 101 {
			if f.mode == "denied" || f.documented { // no right on a VMID outside the token's pools, held or free

				w.WriteHeader(403)
				return
			}
			if f.mode == "masked" {
				w.WriteHeader(400)
				_ = json.NewEncoder(w).Encode(map[string]any{"errors": map[string]string{"vmid": fmt.Sprintf("could not find vmid '%d'", id)}})
				return
			}
			w.WriteHeader(500)
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": map[string]string{"vmid": fmt.Sprintf("Configuration file 'nodes/n1/qemu-server/%d.conf' does not exist", id)}})
			return
		}
		if f.mode == "config-null" {
			write(nil)
			return
		}
		f.reads++
		if f.mutate != nil && f.reads == 3 {
			f.mutate()
		}
		uuid := "11111111-1111-4111-8111-111111111111"
		if f.mode == "reuse" || f.mode == "reused-elsewhere" {
			uuid = "22222222-2222-4222-8222-222222222222"
		}
		t := 0
		if template {
			t = 1
		}
		cfg := map[string]any{"name": fmt.Sprintf("vm-%d", id), "smbios1": "uuid=" + uuid, "tags": f.tags(), "template": t, "scsi0": fmt.Sprintf("z:vm-%d-disk-0,size=8G", id), "net0": "virtio=AA:BB:CC:DD:EE:01,bridge=v1"}
		if f.lb || len(f.agentIPs) > 0 { // the address the product gave net0; a pair's public NIC has none of its own
			cfg["ipconfig0"] = "ip=10.0.0.31/24,gw=10.0.0.1"
			cfg["net1"] = "virtio=AA:BB:CC:DD:EE:02,bridge=vmbr1"
		}
		if f.mode == "cfg-template-null" {
			cfg["template"] = nil
		}
		if f.mode == "cfg-template-two" {
			cfg["template"] = 2
		}
		if f.mode == "cfg-template-string" {
			cfg["template"] = "1"
		}
		if f.mode == "holder" {
			cfg["tags"] = "proxcloud;pc-holder"
		}
		if f.mode == "storage-403" || f.mode == "storage-null" || f.mode == "storage-empty" {
			cfg["unused0"] = "z:vm-101-disk-1"
		}
		if f.mode == "foreign-ip" {
			cfg["ipconfig1"] = "ip=198.51.100.3/24"
			cfg["net1"] = "virtio=AA:BB:CC:DD:EE:02,bridge=vmbr1"
		}
		if f.mode == "net-null" {
			cfg["net0"] = nil
		}
		if f.mode == "ip-object" {
			cfg["ipconfig0"] = map[string]any{"ip": "192.0.2.1"}
		}
		if f.mode == "moved-no-smbios" {
			delete(cfg, "smbios1")
		}
		if f.mode == "restore-cut-down" {
			delete(cfg, "scsi0")
			delete(cfg, "net0")
			delete(cfg, "smbios1")
			cfg["memory"] = "128"
		}
		if f.mode == "disk-null" {
			cfg["scsi0"] = nil
		}
		if f.mode == "disk-number" {
			cfg["scsi0"] = 7
		}
		if f.mode == "disk-object" {
			cfg["scsi0"] = map[string]any{"file": "z:x"}
		}
		write(cfg)
	case strings.HasSuffix(path, "/pending"):
		if f.mode == "pending-empty-object" {
			write([]any{map[string]any{}})
		} else if f.mode == "pending-null-key" {
			write([]any{map[string]any{"key": nil}})
		} else {
			write([]any{})
		}
	case strings.HasSuffix(path, "/status/current"):
		switch f.power {
		case "stopped":
			write(map[string]any{"status": "stopped", "qmpstatus": "stopped"})
		case "paused", "paused-unlisted":
			write(map[string]any{"status": "running", "qmpstatus": "paused"})
		default:
			write(map[string]any{"status": "running", "qmpstatus": "running"})
		}
	default:
		write([]any{}) // optional agent/protection/snapshot reads carry no proof
	}
}
func vmTestService(t *testing.T, f *vmInventoryWire) *pve.Service {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := pve.New(pve.Config{APIURL: srv.URL, TokenID: "portal@pve!inventory", Secret: "key"})
	if err != nil {
		t.Fatal(err)
	}
	return &pve.Service{C: c, ServiceID: "s", PoolPrefix: "pc-"}
}
func vmProvider(s *pve.Service, typ string) providers.Provider {
	switch typ {
	case cloud.TypeServer:
		return s.ServerSyncProvider("r", "p", nil)
	case cloud.TypeVolume:
		return s.VolumeSyncProvider("r", "p", nil)
	default:
		return s.ImageSyncProvider("r", "p")
	}
}
func vmCached(t *testing.T, db *pgdoc.DB, typ string) *cloud.CloudResource {
	t.Helper()
	past := time.Now().UTC().Add(-time.Hour)
	cr := &cloud.CloudResource{ProjectID: "p", ServiceID: "s", ExternalID: "101", Region: "r", Type: typ, CreatedAt: &past, UpdatedAt: &past, Data: map[string]any{"identity": "c-1", "pveUUID": "11111111-1111-4111-8111-111111111111", "server": map[string]any{"status": "ACTIVE", "host": "n1", "addresses": map[string]any{"private": []any{"keep"}}}}}
	if typ == cloud.TypeVolume {
		cr.ExternalID = "z:vm-101-disk-0"
		cr.Data = map[string]any{"volume": map[string]any{"vmid": 101, "pveUUID": "11111111-1111-4111-8111-111111111111", "identity": "c-1", "size": 8, "name": "keep"}}
	}
	if typ == cloud.TypeImage {
		cr.Data = map[string]any{"pveUUID": "11111111-1111-4111-8111-111111111111", "image": map[string]any{"name": "keep"}}
	}
	out, err := cloud.NewRepo(db).Insert(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func exactVMRow(t *testing.T, repo *cloud.Repo, old *cloud.CloudResource) {
	t.Helper()
	got, err := repo.FindByID(context.Background(), old.ID)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := json.Marshal(old)
	y, _ := json.Marshal(got)
	if !bytes.Equal(x, y) {
		t.Fatalf("row changed\nold%s\nnew%s", x, y)
	}
	h, err := repo.FindArchivedSince(context.Background(), "p", "s", old.CreatedAt.Add(-time.Minute))
	if err != nil || len(h) != 0 {
		t.Fatalf("history changed: %d %v", len(h), err)
	}
}

func TestVMInventoryUnknownTwoRoundsAtomicScope(t *testing.T) {
	for _, mode := range []string{"empty", "partial", "denied", "masked", "hidden", "null-page", "bad-pool", "offline", "migration", "reuse", "template", "holder", "disk-null", "disk-number", "disk-object", "page-null-cpu", "page-no-status", "partial-nodes", "pending-empty-object", "pending-null-key", "net-null", "ip-object", "page-template-null", "page-template-two", "page-template-string", "cfg-template-null", "cfg-template-two", "cfg-template-string"} {
		for _, typ := range []string{cloud.TypeServer, cloud.TypeVolume, cloud.TypeImage} {
			t.Run(mode+"/"+typ, func(t *testing.T) {
				if mode == "template" && typ == cloud.TypeImage || mode == "holder" && typ == cloud.TypeVolume {
					t.Skip("positive same-identity classification is not an unknown")
				}
				ctx := context.Background()
				db := freshPG(t)
				repo := cloud.NewRepo(db)
				old := vmCached(t, db, typ)
				f := &vmInventoryWire{mode: mode, full: mode == "hidden" || mode == "partial-nodes"}
				s := vmTestService(t, f)
				// An image source is a template normally; test IMAGE against the same opaque
				// omission/reuse paths without pretending a server is an authoritative image.
				for round := 0; round < 2; round++ {
					st, err := providers.Reconcile(ctx, vmProvider(s, typ), repo, "s", time.Now().UTC())
					var unknown *cloud.InventoryUntrustedError
					if !errors.As(err, &unknown) || st != (providers.ReconcileStats{}) {
						t.Fatalf("round%d: stats%+v err%v", round, st, err)
					}
					exactVMRow(t, repo, old)
				}
			})
		}
	}
}
func TestVMInventoryKnownRefreshWithoutGlobalReaderAndAuthorityDeletion(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	repo := cloud.NewRepo(db)
	old := vmCached(t, db, cloud.TypeServer)
	f := &vmInventoryWire{}
	s := vmTestService(t, f)
	st, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC())
	if err != nil || st.Deleted != 0 || st.Created != 0 {
		t.Fatalf("normal pool-only pass: %+v %v", st, err)
	}
	got, _ := repo.FindByID(ctx, old.ID)
	if got == nil {
		t.Fatal("normal refresh replaced row")
	}
	if _, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeImage), repo, "s", time.Now().UTC()); err != nil || f.aclReads != 0 {
		t.Fatalf("empty image forced global ACL: calls%d err%v", f.aclReads, err)
	}
	f.mode = "empty"
	f.full = true
	st, err = providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC())
	if err != nil || st.Deleted != 1 {
		t.Fatalf("authoritative deletion: %+v %v", st, err)
	}
}

// F60: the documented grants have no ACL on /vms, no Sys.Audit on /access and
// NoAccess on the fenced pools. A row whose VMID is free in the whole cluster
// retires on them; a VMID that a guest the token cannot see still holds does not.
func TestVMInventoryRetiresOnDocumentedGrants(t *testing.T) {
	for _, mode := range []string{"empty", "reuse", "reused-elsewhere", "template"} {
		for _, typ := range []string{cloud.TypeServer, cloud.TypeVolume} {
			t.Run(mode+"/"+typ, func(t *testing.T) {
				ctx := context.Background()
				db := freshPG(t)
				repo := cloud.NewRepo(db)
				if mode == "template" && typ == cloud.TypeVolume {
					t.Skip("a template keeps its disk")
				}
				old := vmCached(t, db, typ)
				f := &vmInventoryWire{mode: mode, documented: true}
				s := vmTestService(t, f)
				st, err := providers.Reconcile(ctx, vmProvider(s, typ), repo, "s", time.Now().UTC())
				if err != nil || st.Deleted != 1 || f.aclReads != 0 || f.mutations != 0 {
					t.Fatalf("stats%+v err%v ACL reads%d writes%d", st, err, f.aclReads, f.mutations)
				}
				if got, _ := repo.FindByID(ctx, old.ID); got != nil {
					t.Fatal("the row of a VM that is gone stayed")
				}
			})
		}
	}
	// The VM exists outside what the token sees of its pool: the pool lost VM.Audit,
	// the VM is hidden, or it was moved to another pool. The row stays and the
	// warning names the path or the VM. So does a row that cannot be told from the
	// holder (no stored UUID, or a holder without one), a VMID an unseen guest takes
	// between the two questions, and a /cluster/nextid answer that is not the id.
	const outside = "(101): VM exists outside the expected pool"
	for _, tc := range []struct{ name, mode, want string }{
		{"pool-unaudited", "pool-unaudited", "VM.Audit on /pool/pc-p"},
		{"hidden", "hidden", "VM.Audit on /vms/101"},
		{"moved-elsewhere", "moved-elsewhere", outside},
		{"moved-elsewhere/row-without-uuid", "moved-elsewhere", outside},
		{"reused-elsewhere/row-without-uuid", "reused-elsewhere", outside},
		{"moved-elsewhere/holder-without-uuid", "moved-no-smbios", outside},
		{"taken-during-proof", "taken-during-proof", "VM.Audit on /vms/101"},
		{"nextid-null", "nextid-null", "cannot read whether the VMID is free"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := freshPG(t)
			repo := cloud.NewRepo(db)
			old := vmCached(t, db, cloud.TypeServer)
			if strings.HasSuffix(tc.name, "row-without-uuid") {
				delete(old.Data, "pveUUID")
				if _, err := db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"data": old.Data}, nil); err != nil {
					t.Fatal(err)
				}
			}
			f := &vmInventoryWire{mode: tc.mode, documented: true}
			s := vmTestService(t, f)
			st, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC())
			var unknown *cloud.InventoryUntrustedError
			if !errors.As(err, &unknown) || st != (providers.ReconcileStats{}) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("stats%+v err%v, want %q", st, err, tc.want)
			}
			if tc.mode == "taken-during-proof" && f.nextids != 2 {
				t.Fatalf("the VMID was asked for %d times, want before and after the re-reads", f.nextids)
			}
			exactVMRow(t, repo, old)
		})
	}
}
func TestVMInventoryWholeRowCASAndProtectedVolumes(t *testing.T) {
	for _, mode := range []string{"same-timestamp", "moving", "csi-collision", "carrier"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			db := freshPG(t)
			repo := cloud.NewRepo(db)
			old := vmCached(t, db, cloud.TypeVolume)
			switch mode {
			case "moving":
				old.MovingSince = old.CreatedAt
				_, _ = db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"movingSince": old.CreatedAt}, nil)
			case "csi-collision":
				old.Data["volume"].(map[string]any)["k8sCluster"] = "cluster"
				_, _ = db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"data": old.Data}, nil)
			case "carrier":
				old.Data["volume"].(map[string]any)["holderCarrier"] = "pending"
				_, _ = db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"data": old.Data}, nil)
			}
			f := &vmInventoryWire{}
			s := vmTestService(t, f)
			if mode == "same-timestamp" {
				f.mutate = func() {
					old.Data["volume"].(map[string]any)["name"] = "concurrent"
					_, err := db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"data": old.Data}, nil)
					if err != nil {
						t.Error(err)
					}
				}
			}
			st, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeVolume), repo, "s", time.Now().UTC())
			if mode != "same-timestamp" {
				var unknown *cloud.InventoryUntrustedError
				if !errors.As(err, &unknown) {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if st != (providers.ReconcileStats{}) {
				t.Fatalf("protected write: %+v", st)
			}
			exactVMRow(t, repo, old)
		})
	}
}
func TestVMInventorySamplerRetainsIPsBeforeRowAndReleasesOnlyAuthority(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	repo := cloud.NewRepo(db)
	old := vmCached(t, db, cloud.TypeServer)
	f := &vmInventoryWire{mode: "partial"}
	s := vmTestService(t, f)
	mustInsert(t, db, "project", pgdoc.M{"_id": "p", "name": "fixture", "status": "ENABLED", "services": []any{pgdoc.M{"serviceId": "s"}}})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "s", "name": "fixture", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{"provider": "proxmox", "region": "r"}})
	ips := project.NewPublicIPRepo(db)
	past := old.CreatedAt
	for _, a := range []project.PublicIP{{ID: "s/v1/192.0.2.3", ServiceID: "s", ProjectID: "p", ServerID: "101", NetworkID: "v1", IP: "192.0.2.3", NIC: "net0", CreatedAt: past}, {ID: "s/pub/198.51.100.3", ServiceID: "s", ProjectID: "p", ServerID: "101", NetworkID: "pub", IP: "198.51.100.3", NIC: "net1", CreatedAt: past}, {ID: "s/pub/198.51.100.4", ServiceID: "s", ProjectID: "p", ServerID: "101", NetworkID: "pub", IP: "198.51.100.4", NIC: "net1", BeforeRow: true, CreatedAt: past}} {
		_, err := db.C("pvePublicIp").InsertOne(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
	}
	es := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k"))
	bulk := 0
	j := syncjob.New(project.NewRepo(db), es, repo, nil).WithProxmoxFactory(func(*externalservice.ExternalService) (*pve.Service, error) { return s, nil }).WithPublicIPs(ips.ForProject, func(context.Context, string, string, string) error { bulk++; return nil }).WithPublicIPInventory(ips)
	for round := 0; round < 2; round++ {
		_, err := j.RunPVEState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held, _ := ips.ForProject(ctx, "s", "p")
		if len(held) != 3 || bulk != 0 {
			t.Fatalf("unknown released allocations: %v bulk%d", held, bulk)
		}
		exactVMRow(t, repo, old)
	}
	f.mode = "empty"
	f.full = true
	_, err := j.RunPVEState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held, _ := ips.ForProject(ctx, "s", "p")
	if len(held) != 1 || !held[0].BeforeRow || bulk != 0 {
		t.Fatalf("authority release: %+v bulk%d", held, bulk)
	}
}

func TestVMInventoryIPReleaseWholeSnapshotAndAllocationCAS(t *testing.T) {
	for _, mode := range []string{"same", "info-only", "updated-only", "new-allocation", "new-cache-generation", "legacy-archive"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			db := freshPG(t)
			repo := cloud.NewRepo(db)
			old := vmCached(t, db, cloud.TypeServer)
			ips := project.NewPublicIPRepo(db)
			alloc := project.PublicIP{ID: "s/pub/198.51.100.3", ServiceID: "s", ProjectID: "p", ServerID: "101", NetworkID: "pub", IP: "198.51.100.3", NIC: "net1", CreatedAt: old.CreatedAt}
			if _, err := db.C("pvePublicIp").InsertOne(ctx, alloc); err != nil {
				t.Fatal(err)
			}
			expected := old
			if mode == "info-only" || mode == "updated-only" {
				if mode == "info-only" {
					_, _ = db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"info": pgdoc.M{"operation": "concurrent"}}, nil)
				} else {
					now := time.Now().UTC()
					_, _ = db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"updatedAt": now}, nil)
				}
				var err error
				expected, err = repo.FindByID(ctx, old.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "legacy-archive" {
				if err := repo.DeleteAndArchive(ctx, expected, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			} else {
				deleted, err := repo.DeleteAndArchiveIfUnchanged(ctx, expected, time.Now().UTC())
				if err != nil || !deleted {
					t.Fatalf("archive: %v %v", deleted, err)
				}
			}
			if mode == "new-allocation" {
				now := time.Now().UTC()
				_, _ = db.C("pvePublicIp").SetByID(ctx, alloc.ID, pgdoc.M{"createdAt": now}, nil)
			}
			if mode == "new-cache-generation" {
				_, err := repo.Insert(ctx, &cloud.CloudResource{ServiceID: "s", ProjectID: "p", ExternalID: "101", Type: cloud.TypeServer, Data: map[string]any{"pveUUID": "replacement"}})
				if err != nil {
					t.Fatal(err)
				}
			}
			released, err := ips.ReleaseIfUnchanged(ctx, alloc, old)
			if err != nil {
				t.Fatal(err)
			}
			if released != (mode == "same") {
				t.Fatalf("release mode%s=%v", mode, released)
			}
			held, _ := ips.ForProject(ctx, "s", "p")
			if mode != "same" && len(held) != 1 {
				t.Fatalf("allocation lost: %+v", held)
			}
		})
	}
}

func TestVMInventoryProjectionFailuresDoNotEraseRowsOrHeal(t *testing.T) {
	for _, mode := range []string{"snapshot-null", "snapshot-403", "protection-null", "storage-403", "storage-null", "storage-empty"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			db := freshPG(t)
			repo := cloud.NewRepo(db)
			typ := cloud.TypeServer
			if strings.HasPrefix(mode, "storage") {
				typ = cloud.TypeVolume
			}
			old := vmCached(t, db, typ)
			if typ == cloud.TypeServer {
				srv := old.Data["server"].(map[string]any)
				srv["protection"] = map[string]any{"state": "active", "diskGb": 8}
				srv["snapshots"] = map[string]any{"diskGb": 8, "items": []any{map[string]any{"name": "keep"}}}
				_, _ = db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"data": old.Data}, nil)
			}
			f := &vmInventoryWire{mode: mode, full: true}
			s := vmTestService(t, f)
			st, err := providers.Reconcile(ctx, vmProvider(s, typ), repo, "s", time.Now().UTC())
			var unknown *cloud.InventoryUntrustedError
			if !errors.As(err, &unknown) || st != (providers.ReconcileStats{}) || f.mutations != 0 {
				t.Fatalf("projection failure: %+v %v writes%d", st, err, f.mutations)
			}
			exactVMRow(t, repo, old)
		})
	}
	t.Run("visible-protected-with-omitted-cached", func(t *testing.T) {
		ctx := context.Background()
		db := freshPG(t)
		repo := cloud.NewRepo(db)
		old := vmCached(t, db, cloud.TypeServer)
		f := &vmInventoryWire{mode: "partial-protected"}
		s := vmTestService(t, f)
		list, err := vmProvider(s, cloud.TypeServer).List(ctx)
		if err != nil || len(list) != 1 || f.protectionReads == 0 {
			t.Fatalf("fixture did not reach protected VM mapping: %v %+v reads%d", err, list, f.protectionReads)
		}
		protection, _ := list[0].Data["server"].(map[string]any)["protection"].(map[string]any)
		if protection["ha"] != false || protection["state"] != "syncing" {
			t.Fatalf("fixture does not require protection heal: %+v", protection)
		}
		_, err = providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC())
		if err == nil || f.mutations != 0 {
			t.Fatalf("unknown scope healed: %v %d", err, f.mutations)
		}
		exactVMRow(t, repo, old)
	})
}

func TestVMInventoryForeignNICPreventsIPReuseAndLegacySampleLearnsUUID(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	old := vmCached(t, db, cloud.TypeServer)
	f := &vmInventoryWire{mode: "foreign-ip", full: true}
	s := vmTestService(t, f)
	if err := s.ProveVMAndAddressUnused(ctx, "p", old, "198.51.100.3"); err == nil {
		t.Fatal("foreign guest NIC/address cannot be considered unused")
	}
	f.mode = ""
	f.full = false
	f.aclReads = 0
	repo := cloud.NewRepo(db)
	delete(old.Data, "pveUUID")
	_, _ = db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"data": old.Data}, nil)
	page, err := s.C.ClusterResources(ctx, "vm")
	if err != nil {
		t.Fatal(err)
	}
	p := s.SampledServerProvider("r", "p", page, map[string]*cloud.CloudResource{"101": old})
	st, err := providers.Reconcile(ctx, p, repo, "s", time.Now().UTC())
	if err != nil || st.Deleted != 0 || st.Created != 0 || f.aclReads != 0 {
		t.Fatalf("legacy learn: %+v %v ACL%d", st, err, f.aclReads)
	}
	row, _ := repo.FindByID(ctx, old.ID)
	if row == nil || row.Data["pveUUID"] == "" {
		t.Fatal("legacy row failed to learn UUID from full mapping")
	}
}

func TestVMInventoryUnknownAgentPreservesDynamicAddressesAndLegacy(t *testing.T) {
	for _, mode := range []string{"agent-null", "agent-missing", "agent-object", "agent-result-null", "agent-empty-interface", "agent-null-addresses", "agent-403"} {
		for _, legacy := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/legacy=%v", mode, legacy), func(t *testing.T) {
				ctx := context.Background()
				db := freshPG(t)
				repo := cloud.NewRepo(db)
				old := vmCached(t, db, cloud.TypeServer)
				old.Data["server"].(map[string]any)["addresses"] = map[string]any{"private": []any{map[string]any{"addr": "192.0.2.42", "version": 4}}}
				if legacy {
					delete(old.Data, "pveUUID")
				}
				_, err := db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"data": old.Data}, nil)
				if err != nil {
					t.Fatal(err)
				}
				f := &vmInventoryWire{mode: mode}
				s := vmTestService(t, f)
				for round := 0; round < 2; round++ {
					st, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC())
					var unknown *cloud.InventoryUntrustedError
					if !errors.As(err, &unknown) || st != (providers.ReconcileStats{}) {
						t.Fatalf("round%d: %+v %v", round, st, err)
					}
					exactVMRow(t, repo, old)
				}
				f.mode = "" // explicit result[] is positive readable agent evidence
				st, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC())
				if err != nil || st.Created != 0 || st.Deleted != 0 {
					t.Fatalf("recovery: %+v %v", st, err)
				}
			})
		}
	}
}

func TestVMInventoryDurableUnknownAndRestoreVetoes(t *testing.T) {
	for _, mode := range []string{"seed", "holder", "restore-cut-down"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			db := freshPG(t)
			repo := cloud.NewRepo(db)
			old := vmCached(t, db, cloud.TypeVolume)
			f := &vmInventoryWire{}
			s := vmTestService(t, f)
			switch mode {
			case "seed":
				mustInsert(t, db, "pveSeedArtifact", pgdoc.M{"_id": "fixture-seed", "serviceId": "s", "serverId": "101", "mutationPending": true, "state": "prepared"})
				s.SeedArtifacts = pve.NewSeedArtifactRepo(db)
			case "holder":
				ops := pve.NewHolderOperationRepo(db)
				if err := ops.Ensure(ctx); err != nil {
					t.Fatal(err)
				}
				_, err := db.Pool.Exec(ctx, `INSERT INTO "pveHolderOperation" (id,scope,owner,epoch,state,proof) VALUES ('11111111-1111-4111-8111-111111111111','pve-holders/s/pc-p','22222222-2222-4222-8222-222222222222',1,'DISPATCHING','{}')`)
				if err != nil {
					t.Fatal(err)
				}
				s.HolderOperations = ops
			default:
				f.mode = mode
			}
			for round := 0; round < 2; round++ {
				st, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeVolume), repo, "s", time.Now().UTC())
				var unknown *cloud.InventoryUntrustedError
				if !errors.As(err, &unknown) || st != (providers.ReconcileStats{}) || f.mutations != 0 {
					t.Fatalf("round%d: %+v %v writes%d", round, st, err, f.mutations)
				}
				exactVMRow(t, repo, old)
			}
		})
	}
}

// C1 (v0.11.0 plan): a load balancer pair's VIP is owned by the balancer ("lb:<id>"), not by a VM. The orphan sweep
// must neither release it nor stop at it: on main it read the owner as a vmid, found no VM, reported the inventory
// untrusted and skipped the project's FLOATING_IP reconcile, so the VIP was never billed and every other address
// change of the project stopped reaching its rows.
func TestVMInventoryLBAddressIsNoOrphanAndIsBilled(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	repo := cloud.NewRepo(db)
	old := vmCached(t, db, cloud.TypeServer)
	f := &vmInventoryWire{mode: "empty", full: true}
	s := vmTestService(t, f)
	mustInsert(t, db, "project", pgdoc.M{"_id": "p", "name": "fixture", "status": "ENABLED", "services": []any{pgdoc.M{"serviceId": "s"}}})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "s", "name": "fixture", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{"provider": "proxmox", "region": "r"}})
	ips := project.NewPublicIPRepo(db)
	past := old.CreatedAt
	vip := project.PublicIP{ID: "s/pub/198.51.100.9", ServiceID: "s", ProjectID: "p", ServerID: project.LBAddressOwner("abc"), NetworkID: "pub", IP: "198.51.100.9", Prefix: 24, NIC: "net1", CreatedAt: past}
	orphan := project.PublicIP{ID: "s/pub/198.51.100.3", ServiceID: "s", ProjectID: "p", ServerID: "101", NetworkID: "pub", IP: "198.51.100.3", NIC: "net1", CreatedAt: past}
	for _, a := range []project.PublicIP{vip, orphan} {
		if _, err := db.C("pvePublicIp").InsertOne(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	es := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k"))
	j := syncjob.New(project.NewRepo(db), es, repo, nil).WithProxmoxFactory(func(*externalservice.ExternalService) (*pve.Service, error) { return s, nil }).WithPublicIPs(ips.ForProject, func(context.Context, string, string, string) error { return nil }).WithPublicIPInventory(ips)
	for round := 0; round < 2; round++ {
		if _, err := j.RunPVEState(ctx); err != nil {
			t.Fatal(err)
		}
	}
	held, err := ips.ForProject(ctx, "s", "p")
	if err != nil || len(held) != 1 || held[0].ID != vip.ID {
		t.Fatalf("held after two syncs = %+v (%v), want only the VIP: the orphan released, the VIP kept", held, err)
	}
	fips, err := repo.FindByServiceProjectAndType(ctx, "s", "p", cloud.TypeFloatingIP)
	if err != nil || len(fips) != 1 {
		t.Fatalf("FLOATING_IP rows = %d (%v), want the VIP's", len(fips), err)
	}
	if fip, _ := fips[0].Data["floatingIp"].(map[string]any); fip["server_id"] != "lb:abc" || fip["floating_ip_address"] != "198.51.100.9" {
		t.Fatalf("FLOATING_IP row = %+v", fips[0].Data)
	}
}

// serverAddrs is the addresses of the fixture's SERVER row, sorted.
func serverAddrs(t *testing.T, repo *cloud.Repo, id string) []string {
	t.Helper()
	row, err := repo.FindByID(context.Background(), id)
	if err != nil || row == nil {
		t.Fatalf("row: %v", err)
	}
	srv, _ := row.Data["server"].(map[string]any)
	groups, _ := srv["addresses"].(map[string]any)
	var out []string
	for _, g := range groups {
		list, _ := g.([]any)
		for _, e := range list {
			a, _ := e.(map[string]any)["addr"].(string)
			out = append(out, a)
		}
	}
	slices.Sort(out)
	return out
}

// N2-1 (v0.11.0-rc.1 drill, D3): the master appliance of a pair held the balancer's address when a sync read its guest
// agent, and its SERVER row cached it. The appliance was then stopped. A stopped VM has no agent, the cached address
// was "missing", and the project's inventory was declared untrusted at every sync, for as long as the VM stayed down:
// the sync that would have started it again never ran its load balancer pass. Here the row is poisoned the same way,
// and in every state of the VM the read is trusted and leaves the row with the appliance's own address only. A running
// appliance is not asked either, so its row cannot cache the address again.
func TestVMInventoryApplianceRowNeverHoldsTheBalancersAddress(t *testing.T) {
	const own, vip = "10.0.0.31", "198.51.100.9"
	for _, tc := range []struct{ name, power, mode string }{
		{"master stopped", "stopped", ""},
		{"master paused", "paused", ""},
		{"master paused, listed as running", "paused-unlisted", ""},
		{"running, agent refuses", "", "agent-403"},
		{"running, holds the address", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := freshPG(t)
			repo := cloud.NewRepo(db)
			old := vmCached(t, db, cloud.TypeServer)
			old.Data["server"].(map[string]any)["addresses"] = map[string]any{
				"private": []any{map[string]any{"addr": own, "version": 4}, map[string]any{"addr": vip, "version": 4}}}
			if _, err := db.C("cloudResource").SetByID(ctx, old.ID, pgdoc.M{"data": old.Data}, nil); err != nil {
				t.Fatal(err)
			}
			f := &vmInventoryWire{mode: tc.mode, power: tc.power, lb: true, agentIPs: []string{vip}}
			s := vmTestService(t, f)
			for round := 0; round < 2; round++ {
				if _, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC()); err != nil {
					t.Fatalf("round %d: the appliance made the inventory untrusted: %v", round, err)
				}
				if got := serverAddrs(t, repo, old.ID); !slices.Equal(got, []string{own}) {
					t.Fatalf("round %d: row addresses %v, want only the appliance's own %s", round, got, own)
				}
			}
			if f.agentAsked != 0 {
				t.Fatalf("the appliance's agent was asked for addresses %d times", f.agentAsked)
			}
			// What a look at the server or an action writes back (pveRefreshServerRow) is built the same way.
			page, err := s.C.ClusterResources(ctx, "vm")
			if err != nil || len(page) != 1 {
				t.Fatalf("page: %v %v", page, err)
			}
			if got := fmt.Sprint(s.ServerAddresses(ctx, page[0])); strings.Contains(got, vip) || !strings.Contains(got, own) {
				t.Fatalf("refresh addresses %s", got)
			}
		})
	}
}

// The same veto, off an appliance: a tenant's VM whose agent reported an address its config does not carry (a
// container bridge, a second address) and which is then stopped or paused has no agent to ask. That is known, not
// unknown: the row goes back to the configured addresses, as it does after a stop through the portal, and the
// project's sync goes on. While the VM runs and its agent does not answer, the cached address still stays
// (TestVMInventoryUnknownAgentPreservesDynamicAddressesAndLegacy).
func TestVMInventoryStoppedVMIsKnownToHaveNoAgent(t *testing.T) {
	const own, dynamic = "10.0.0.31", "172.17.0.1"
	for _, power := range []string{"stopped", "paused", "paused-unlisted"} {
		t.Run(power, func(t *testing.T) {
			ctx := context.Background()
			db := freshPG(t)
			repo := cloud.NewRepo(db)
			old := vmCached(t, db, cloud.TypeServer)
			f := &vmInventoryWire{agentIPs: []string{dynamic}}
			s := vmTestService(t, f)
			// A sync of the running VM learns the address from its agent.
			if _, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if got := serverAddrs(t, repo, old.ID); !slices.Equal(got, []string{own, dynamic}) {
				t.Fatalf("running: %v", got)
			}
			f.power = power
			for round := 0; round < 2; round++ {
				if _, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC()); err != nil {
					t.Fatalf("round %d: a %s VM made the inventory untrusted: %v", round, power, err)
				}
			}
			if got := serverAddrs(t, repo, old.ID); !slices.Equal(got, []string{own}) {
				t.Fatalf("%s: row addresses %v, want the configured %s", power, got, own)
			}
			wantStatus := map[string]string{"stopped": "SHUTOFF", "paused": "PAUSED", "paused-unlisted": "PAUSED"}[power]
			if row, _ := repo.FindByID(ctx, old.ID); row.Data["server"].(map[string]any)["status"] != wantStatus {
				t.Fatalf("%s: the row reads %v, want %s", power, row.Data["server"].(map[string]any)["status"], wantStatus)
			}
			// Running again with an agent that does not answer yet: unknown, and nothing is lost meanwhile.
			f.power, f.agentIPs = "", []string{dynamic}
			if _, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			f.mode = "agent-403"
			_, err := providers.Reconcile(ctx, vmProvider(s, cloud.TypeServer), repo, "s", time.Now().UTC())
			var unknown *cloud.InventoryUntrustedError
			if !errors.As(err, &unknown) {
				t.Fatalf("a running VM whose agent refuses lost its cached address: %v", err)
			}
		})
	}
}
