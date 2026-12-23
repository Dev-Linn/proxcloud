package platformlife

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
)

// fakeJobs is the job store: loseAt counts checkpoints; loseWhen can target a persisted boundary. Once lost,
// Checkpoint and Renew report lease loss without running the checkpoint function.
type fakeJobs struct {
	mu          sync.Mutex
	loseAt      int
	loseWhen    func() bool
	checkpoints int
	lost        bool
	renewErr    error // what Renew answers while the lease is not lost
	onLose      func()
	ends        []string // complete | defer:<code> | fail:<code> | retry:<code>
	defers      int      // calls of Defer, refused ones too
}

func (f *fakeJobs) ClaimKinds(context.Context, time.Duration, []string) (*durablejobs.Job, error) {
	return nil, nil
}
func (f *fakeJobs) Renew(context.Context, *durablejobs.Job, time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost {
		return durablejobs.ErrLeaseLost
	}
	return f.renewErr
}
func (f *fakeJobs) Checkpoint(ctx context.Context, _ *durablejobs.Job, fn func(context.Context) error) error {
	f.mu.Lock()
	f.checkpoints++
	if !f.lost && ((f.loseAt > 0 && f.checkpoints >= f.loseAt) || (f.loseWhen != nil && f.loseWhen())) {
		f.lost = true
		if f.onLose != nil {
			f.onLose()
		}
	}
	lost := f.lost
	f.mu.Unlock()
	if lost {
		return durablejobs.ErrLeaseLost
	}
	return fn(ctx)
}
func (f *fakeJobs) end(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost {
		return durablejobs.ErrLeaseLost
	}
	f.ends = append(f.ends, s)
	return nil
}
func (f *fakeJobs) Complete(context.Context, *durablejobs.Job, func(context.Context) error) error {
	return f.end("complete")
}

// Fail and Defer refuse what the real store refuses (durablejobs.ValidCode): a code the store would not take must
// fail a test here, not a lab drill.
func (f *fakeJobs) Fail(_ context.Context, _ *durablejobs.Job, _ time.Duration, permanent bool, code string) error {
	if !durablejobs.ValidCode(code) {
		return errors.New("invalid failure")
	}
	if !permanent {
		return f.end("retry:" + code)
	}
	return f.end("fail:" + code)
}
func (f *fakeJobs) Defer(_ context.Context, _ *durablejobs.Job, _ time.Duration, code string) error {
	f.mu.Lock()
	f.defers++
	f.mu.Unlock()
	if !durablejobs.ValidCode(code) {
		return errors.New("invalid deferral")
	}
	return f.end("defer:" + code)
}
func (f *fakeJobs) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.ends) == 0 {
		return ""
	}
	return f.ends[len(f.ends)-1]
}

// fakeState keeps the run, the installation and the secrets as JSON, so no write shares memory with the runner.
type fakeState struct {
	mu            sync.Mutex
	run, in, sec  []byte
	notFoundAfter bool
	others        []Installation // of other providers
	tenantZone    string         // the kind of every provider's default zone t0; "" = simple
}

func (f *fakeState) LegBridges(ctx context.Context, c *pve.Client) (map[string]string, error) {
	_, in, _ := f.snapshot()
	return legBridges(ctx, c, append([]Installation{*in}, f.others...), func(context.Context, string) (*externalservice.ExternalService, error) {
		return providerWithZone("t0", cmp.Or(f.tenantZone, "simple")), nil
	})
}

// providerWithZone is a provider whose only and default tenant zone is of this kind.
func providerWithZone(zone, kind string) *externalservice.ExternalService {
	return &externalservice.ExternalService{Config: map[string]any{"network": map[string]any{"zones": map[string]any{zone: map[string]any{"kind": kind}}}}}
}

func (f *fakeState) put(run *Run, in *Installation, sec *Secrets) {
	f.run, _ = json.Marshal(run)
	f.in, _ = json.Marshal(in)
	f.sec, _ = json.Marshal(sec)
}

func (f *fakeState) get() (*Run, *Installation, *Secrets) {
	var run Run
	var in Installation
	var sec Secrets
	_ = json.Unmarshal(f.run, &run)
	_ = json.Unmarshal(f.in, &in)
	_ = json.Unmarshal(f.sec, &sec)
	return &run, &in, &sec
}

func (f *fakeState) Load(context.Context, string) (*Run, *Installation, *Secrets, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, in, sec := f.get()
	return run, in, sec, nil
}

func (f *fakeState) Mutate(_ context.Context, _ string, fn func(*Run, *Installation, *Secrets) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	run, in, sec := f.get()
	if err := fn(run, in, sec); err != nil {
		return err
	}
	f.put(run, in, sec)
	return nil
}

func (f *fakeState) snapshot() (*Run, *Installation, *Secrets) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.get()
}

// fakeImports is Template updates: receipts by node and digest.
type fakeImports struct {
	recs       []templateupdates.Receipt
	dead       map[string]bool
	enqueued   []templateupdates.VMRequest
	enqueueErr error
	markErr    error
	tries      map[string]int
	lastCode   map[string]string
	hang       bool // no answer until the caller gives up
}

func (f *fakeImports) ByKey(ctx context.Context, svc, node, digest string) ([]templateupdates.Receipt, error) {
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	var out []templateupdates.Receipt
	for _, r := range f.recs {
		if r.Payload.ServiceID == svc && r.Payload.Node == node && r.Payload.Digest == digest {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeImports) JobState(_ context.Context, id string) (string, error) {
	if f.dead[id] {
		return "dead", nil
	}
	return "pending", nil
}
func (f *fakeImports) JobTries(_ context.Context, id string) (int, string) {
	return f.tries[id], f.lastCode[id]
}
func (f *fakeImports) EnqueueVM(_ context.Context, req templateupdates.VMRequest, actor string) (*templateupdates.Receipt, error) {
	if f.enqueueErr != nil {
		return nil, f.enqueueErr
	}
	f.enqueued = append(f.enqueued, req)
	rec := templateupdates.Receipt{ID: fmt.Sprintf("tu-%d", len(f.recs)+1), RequestedBy: actor, Step: templateupdates.StepQueued, CreatedAt: time.Now(),
		Payload: templateupdates.VMPayload{ServiceID: req.ServiceID, Node: req.Node, Digest: req.Digest, Package: req.Package}}
	f.recs = append(f.recs, rec)
	return &rec, nil
}
func (f *fakeImports) MarkTemplateGone(_ context.Context, _ templateupdates.PVEResolver, id string) error {
	if f.markErr != nil {
		return f.markErr
	}
	for i := range f.recs {
		if f.recs[i].ID == id {
			f.recs[i].TemplateGone = true
		}
	}
	return nil
}

// fakeVM is one VM of fakePVE.
type fakeVM struct {
	cfg     map[string]any
	pending map[string]any // config values Proxmox took but has not applied (fakePVE.pendCD)
	running bool
	pooled  bool
	system  bool           // a member of proxcloud-system
	fw      map[string]any // the VM firewall's options as last written
}

// fakePVE is one node (pve1) with the seed pool, an ISO store "local" and the template 9100. It records every
// request that is not a GET, with the token it came with.
type fakePVE struct {
	mu           sync.Mutex
	t            *testing.T
	next         int
	vms          map[int]*fakeVM
	iso          []string // file names on local
	tasks        map[string]string
	rules        []pve.FirewallRule
	clusterRules []pve.FirewallRule // /cluster/firewall/rules, top first
	writes       []string
	failOnce     map[string]string // "METHOD path" → an error body answered once with 500
	keepISO      int               // deletes of an ISO that answer OK but leave the file
	agent        bool
	noMAC        bool           // a NIC set without a MAC address stays without one
	pendCD       bool           // a config write to a running VM ends OK but stays pending
	macs         int            // MAC addresses given so far
	cloneBusy    bool           // a qmclone task is listed as running
	poolLag      int            // pool reads that answer without members: a clone that joins its pool after them
	onWrite      func(w string) // called with every recorded request
	cloneTags    string
	uploads      [][]byte
	disks        []string               // volumes on local-lvm (the names after "local-lvm:")
	writers      []string               // the token id of each recorded request, parallel to writes
	templates    []pve.ClusterResource  // /cluster/resources?type=vm
	noVMList     bool                   // /cluster/resources?type=vm answers 500
	tmplCfg      map[int]map[string]any // the config of node templates, on any node (none: Proxmox knows no such VM)
	tmplDeny     map[int]bool           // node templates whose config the token may not read
	// SDN: zones, vnets and each vnet's subnets. A created object is "new" until PUT /cluster/sdn applies it; as
	// Proxmox is understood to do, a list names that state only when asked with pending=1, and the node lists a vnet
	// among its bridges only once it is applied.
	zones   []pve.SDNZone
	vnets   []pve.SDNVnet
	subnets map[string][]pve.SDNSubnet
	probe   *probeEnv // the tenant path test's routes (tenantprobe_test.go)
	keepVM  bool      // a VM delete is refused
	// Pools made, ACL writes ("<path> <role> <token> delete=<0|1>") and tokens ("<user>!<name>") that exist, as the
	// sandbox code writes them; refuseACL answers the next ACL write with 403. tokenComments holds each token's
	// comment (my comment is the mark the root command of step 2 puts on the platform tokens), and refuseTokenList /
	// refuseTokenDelete answer the token list / delete of a user with 403 (a portal token without User.Modify).
	pools             []string
	acl               []string
	tokens            []string
	tokenComments     map[string]string
	refuseTokenList   map[string]bool
	refuseTokenDelete map[string]bool
	deny              map[string]int // "METHOD path" → a permanent status answered every time (a refused or failed delete)
	refuseACL         bool
	failed            []string // the requests of the above that Proxmox answered with a 500
	avail             int64    // the free bytes of local-lvm on every node
	maxMem            int64    // every node's memory in bytes (0: the nodes report none)
	// The sandbox fence's generations in the cluster firewall (security groups and IP sets by name, each with the
	// sandbox comment), and the datacenter firewall's switch.
	fwGroups, fwSets []string
	dcOff            bool
	// What the apply guard reads (pve.Service.BeforeApply): the node with a network edit nobody applied, and the vnet
	// a leg was added to by hand on every node.
	editedNode, legOn string
}

// sdn answers the /cluster/sdn routes and the node's network lists; false when path is not one.
func (f *fakePVE) sdn(r *http.Request, path string, data func(any)) bool {
	p := strings.Split(strings.TrimPrefix(path, "/cluster/sdn"), "/")[1:]
	pending := r.Form.Get("pending") == "1"
	switch {
	case path == "/cluster/status":
		data([]map[string]any{{"type": "node", "name": "pve1", "ip": "192.0.2.11"}})
		return true
	case path == "/nodes/pve1/network":
		ifaces := []map[string]any{{"iface": "vmbr0", "type": "bridge", "address": "192.0.2.11", "gateway": "192.0.2.1", "cidr": "192.0.2.11/24"}, {"iface": "vmbr1", "type": "bridge"}}
		if r.Form.Get("type") == "any_bridge" {
			for _, v := range f.vnets {
				if v.State == "" {
					ifaces = append(ifaces, map[string]any{"iface": v.Vnet, "type": "vnet"})
				}
			}
		} else {
			ifaces = append(ifaces, map[string]any{"iface": "eno1", "type": "eth"})
		}
		data(ifaces)
		return true
	case strings.HasPrefix(path, "/nodes/") && strings.HasSuffix(path, "/network"): // the other nodes
		data([]any{})
		return true
	case strings.HasPrefix(path, "/nodes/") && strings.HasSuffix(path, "/content") && strings.Contains(path, "/sdn/zones/"):
		out := []map[string]any{}
		for _, v := range f.vnets {
			row := map[string]any{"vnet": v.Vnet, "status": "available"}
			if v.Vnet == f.legOn {
				row["status"], row["statusmsg"] = "error", "error "+v.Vnet
			}
			out = append(out, row)
		}
		data(out)
		return true
	case !strings.HasPrefix(path, "/cluster/sdn"):
		return false
	case len(p) == 0 && r.Method == http.MethodPut:
		for i := range f.zones {
			f.zones[i].State = ""
		}
		for i := range f.vnets {
			f.vnets[i].State = ""
		}
		data(f.upid("srvreload", 0))
	case len(p) == 1 && p[0] == "zones" && r.Method == http.MethodGet:
		zones := append([]pve.SDNZone{}, f.zones...)
		for i := range zones {
			if !pending {
				zones[i].State = ""
			}
		}
		data(zones)
	case len(p) == 1 && p[0] == "zones":
		f.zones = append(f.zones, pve.SDNZone{Zone: r.Form.Get("zone"), Type: r.Form.Get("type"), Nodes: r.Form.Get("nodes"), State: "new"})
		data(nil)
	case len(p) == 2 && p[0] == "zones":
		f.zones = slices.DeleteFunc(f.zones, func(z pve.SDNZone) bool { return z.Zone == p[1] })
		data(nil)
	case len(p) == 1 && p[0] == "vnets" && r.Method == http.MethodGet:
		vnets := append([]pve.SDNVnet{}, f.vnets...)
		for i := range vnets {
			if !pending {
				vnets[i].State = ""
			}
		}
		data(vnets)
	case len(p) == 1 && p[0] == "vnets":
		f.vnets = append(f.vnets, pve.SDNVnet{Vnet: r.Form.Get("vnet"), Zone: r.Form.Get("zone"), Alias: r.Form.Get("alias"), State: "new"})
		data(nil)
	case len(p) == 2 && p[0] == "vnets":
		f.vnets = slices.DeleteFunc(f.vnets, func(v pve.SDNVnet) bool { return v.Vnet == p[1] })
		data(nil)
	case len(p) == 3 && p[2] == "subnets" && r.Method == http.MethodGet:
		data(append([]pve.SDNSubnet{}, f.subnets[p[1]]...))
	case len(p) == 3 && p[2] == "subnets":
		snat, _ := strconv.Atoi(r.Form.Get("snat"))
		if f.subnets == nil {
			f.subnets = map[string][]pve.SDNSubnet{}
		}
		f.subnets[p[1]] = append(f.subnets[p[1]], pve.SDNSubnet{Subnet: "z-" + strings.ReplaceAll(r.Form.Get("subnet"), "/", "-"),
			CIDR: r.Form.Get("subnet"), Gateway: r.Form.Get("gateway"), SNAT: snat})
		data(nil)
	case len(p) == 4 && p[2] == "subnets":
		f.subnets[p[1]] = slices.DeleteFunc(f.subnets[p[1]], func(s pve.SDNSubnet) bool { return s.Subnet == p[3] })
		data(nil)
	default:
		return false
	}
	return true
}

func newFakePVE(t *testing.T) *fakePVE {
	return &fakePVE{t: t, next: 120, avail: 500 << 30, vms: map[int]*fakeVM{}, tasks: map[string]string{}, failOnce: map[string]string{}, cloneTags: "pc-template;ubuntu-2604"}
}

func (f *fakePVE) upid(typ string, id int) string {
	u := fmt.Sprintf("UPID:pve1:%08X:00000001:%08X:%s:%d:capmox@pve!capi:", len(f.tasks)+1, len(f.tasks)+1, typ, id)
	f.tasks[u] = "OK"
	return u
}

func (f *fakePVE) writeCount(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, w := range f.writes {
		if strings.HasPrefix(w, prefix) {
			n++
		}
	}
	return n
}

// pveDies answers a 500 as Proxmox does when a handler dies: the message is in the status line, where the client
// reads it, and the body holds no data.
func pveDies(w http.ResponseWriter, msg string) {
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer conn.Close()
	body := `{"data":null}`
	fmt.Fprintf(buf, "HTTP/1.1 500 %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", msg, len(body), body)
	_ = buf.Flush()
}

// aclRows are the rows the ACL writes so far leave, each "<path> <role> <token>", in the order they were first
// written. Called with the lock.
func (f *fakePVE) aclRows() []string {
	var rows []string
	for _, w := range f.acl {
		row, del, _ := strings.Cut(w, " delete=")
		rows = slices.DeleteFunc(rows, func(r string) bool { return r == row })
		if del == "0" {
			rows = append(rows, row)
		}
	}
	return rows
}

func (f *fakePVE) pooled() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int
	for id, vm := range f.vms {
		if vm.pooled {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func (f *fakePVE) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+path)
		id, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "PVEAPIToken="), "=")
		f.writers = append(f.writers, id)
		if f.onWrite != nil {
			f.onWrite(r.Method + " " + path)
		}
	}
	if body, ok := f.failOnce[r.Method+" "+path]; ok {
		delete(f.failOnce, r.Method+" "+path)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, body)
		return
	}
	if st, ok := f.deny[r.Method+" "+path]; ok {
		w.WriteHeader(st)
		fmt.Fprint(w, `{"data":null,"message":"fake: denied"}`)
		return
	}
	_ = r.ParseForm()
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		_ = r.ParseMultipartForm(1 << 20)
	}
	data := func(v any) {
		whole := map[string]any{"data": v}
		if f.editedNode != "" && path == "/nodes/"+f.editedNode+"/network" {
			whole["changes"] = "--- /etc/network/interfaces\n+++ /etc/network/interfaces.new\n"
		}
		b, _ := json.Marshal(whole)
		_, _ = w.Write(b)
	}
	vmid := func() (int, *fakeVM) {
		parts := strings.Split(path, "/")
		id, _ := strconv.Atoi(parts[4])
		return id, f.vms[id]
	}
	if p := strings.Split(path, "/"); len(p) == 6 && p[3] == "qemu" && p[5] == "config" && r.Method == http.MethodGet {
		if id, _ := strconv.Atoi(p[4]); f.vms[id] == nil { // a template: stage 7 reads it on the node it is on
			if f.tmplDeny[id] {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"data":null}`)
				return
			}
			if cfg := f.tmplCfg[id]; cfg != nil {
				data(cfg)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `{"errors":{"vmid":"Configuration file 'nodes/%s/qemu-server/%d.conf' does not exist"}}`, p[2], id)
			return
		}
	}
	if f.probeRoutes(w, r, path, data) || f.sdn(r, path, data) {
		return
	}
	switch {
	case path == "/pools/proxcloud-seed":
		var members []map[string]any
		f.poolLag--
		for id, vm := range f.vms {
			if vm.pooled && f.poolLag < 0 {
				members = append(members, map[string]any{"id": fmt.Sprintf("qemu/%d", id), "vmid": id, "node": "pve1", "type": "qemu"})
			}
		}
		data(map[string]any{"poolid": "proxcloud-seed", "members": members})
	case path == "/pools/"+pve.SystemPool:
		var members []map[string]any
		for id, vm := range f.vms {
			if vm.system {
				members = append(members, map[string]any{"id": fmt.Sprintf("qemu/%d", id), "vmid": id, "node": "pve1", "type": "qemu"})
			}
		}
		data(map[string]any{"poolid": pve.SystemPool, "members": members})
	case path == "/nodes/pve1/storage/local-lvm/content":
		var out []map[string]any
		for _, d := range f.disks {
			out = append(out, map[string]any{"volid": "local-lvm:" + d, "content": "images"})
		}
		data(out)
	case strings.HasPrefix(path, "/nodes/pve1/storage/local-lvm/content/"):
		name := strings.TrimPrefix(path, "/nodes/pve1/storage/local-lvm/content/")
		f.disks = slices.DeleteFunc(f.disks, func(n string) bool { return n == name })
		data(f.upid("imgdel", 0))
	case path == "/cluster/firewall/options":
		if f.dcOff {
			data(map[string]any{"enable": 0})
		} else {
			data(map[string]any{"enable": 1})
		}
	case path == "/cluster/firewall/groups" || path == "/cluster/firewall/ipset":
		names, key := f.fwGroups, "group"
		if path == "/cluster/firewall/ipset" {
			names, key = f.fwSets, "name"
		}
		out := []map[string]any{}
		for _, n := range names {
			out = append(out, map[string]any{key: n, "comment": "proxcloud:sandbox"})
		}
		data(out)
	case strings.HasPrefix(path, "/cluster/firewall/groups/") && r.Method == http.MethodGet:
		data([]any{})
	case strings.HasPrefix(path, "/cluster/firewall/groups/") && r.Method == http.MethodDelete:
		f.fwGroups = slices.DeleteFunc(f.fwGroups, func(n string) bool { return n == strings.TrimPrefix(path, "/cluster/firewall/groups/") })
		data(nil)
	case strings.HasPrefix(path, "/cluster/firewall/ipset/") && r.Method == http.MethodDelete:
		f.fwSets = slices.DeleteFunc(f.fwSets, func(n string) bool { return n == strings.TrimPrefix(path, "/cluster/firewall/ipset/") })
		data(nil)
	case path == "/cluster/firewall/rules" && r.Method == http.MethodGet:
		for i := range f.clusterRules {
			f.clusterRules[i].Pos, f.clusterRules[i].Digest = i, "d"
		}
		data(f.clusterRules)
	case path == "/cluster/firewall/rules": // Proxmox puts a new rule on top
		f.clusterRules = append([]pve.FirewallRule{{Type: r.PostForm.Get("type"), Action: r.PostForm.Get("action"), Proto: r.PostForm.Get("proto"),
			Source: r.PostForm.Get("source"), Dest: r.PostForm.Get("dest"), DPort: r.PostForm.Get("dport"), Comment: r.PostForm.Get("comment"), Enable: 1}}, f.clusterRules...)
		data(nil)
	case strings.HasPrefix(path, "/cluster/firewall/rules/") && r.Method == http.MethodDelete:
		pos, _ := strconv.Atoi(strings.TrimPrefix(path, "/cluster/firewall/rules/"))
		f.clusterRules = slices.Delete(f.clusterRules, pos, pos+1)
		data(nil)
	case path == "/cluster/nextid":
		if v := r.Form.Get("vmid"); v != "" {
			id, _ := strconv.Atoi(v)
			if _, held := f.vms[id]; held {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"errors":{"vmid":"VM %d already exists"}}`, id)
				return
			}
			data(v)
			return
		}
		for f.vms[f.next] != nil {
			f.next++
		}
		data(strconv.Itoa(f.next))
		f.next++
	case path == "/storage":
		data([]map[string]any{{"storage": "local", "type": "dir", "content": "iso,import"}, {"storage": "local-lvm", "type": "lvmthin", "content": "images"},
			{"storage": "nas-templates", "type": "nfs", "content": "import", "shared": 1}})
	case path == "/cluster/resources" && r.Form.Get("type") == "storage":
		var rows []map[string]any
		for _, n := range []string{"pve1", "pve2", "pve3"} {
			for _, st := range []string{"local", "local-lvm", "nas-templates"} {
				rows = append(rows, map[string]any{"type": "storage", "storage": st, "node": n, "status": "available", "id": "storage/" + n + "/" + st})
			}
		}
		data(rows)
	case path == "/cluster/resources" && f.noVMList:
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"errors":{"type":"cluster not ready"}}`)
	case path == "/cluster/resources":
		data(f.templates)
	case strings.HasPrefix(path, "/nodes/pve") && strings.HasSuffix(path, "/storage"):
		data([]map[string]any{{"storage": "local-lvm", "content": "images", "avail": f.avail}})
	case path == "/nodes":
		data([]map[string]any{{"node": "pve1", "status": "online", "maxmem": f.maxMem}, {"node": "pve2", "status": "online", "maxmem": f.maxMem}, {"node": "pve3", "status": "online", "maxmem": f.maxMem}})
	case path == "/nodes/pve1/tasks":
		if f.cloneBusy {
			data([]map[string]any{{"upid": "UPID:pve1:1:1:1:qmclone:9100:x:", "type": "qmclone"}})
			return
		}
		data([]any{})
	case strings.HasPrefix(path, "/nodes/pve1/tasks/") && strings.HasSuffix(path, "/status"):
		up := strings.TrimSuffix(strings.TrimPrefix(path, "/nodes/pve1/tasks/"), "/status")
		data(map[string]any{"status": "stopped", "exitstatus": f.tasks[up]})
	case strings.HasPrefix(path, "/nodes/pve1/tasks/") && strings.HasSuffix(path, "/log"):
		data([]map[string]any{{"t": "starting"}, {"t": "clone failed: no space left"}})
	case path == "/nodes/pve1/qemu/9100/clone":
		id, _ := strconv.Atoi(r.Form.Get("newid"))
		if _, held := f.vms[id]; held {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `{"errors":{"newid":"VM %d already exists"}}`, id)
			return
		}
		// What a clone of a template made by Template updates has (vmjob.go): no NIC, a cloud-init drive on the boot store.
		f.vms[id] = &fakeVM{pooled: r.Form.Get("pool") == pve.SeedPool, cfg: map[string]any{
			"name": r.Form.Get("name"), "tags": f.cloneTags, "agent": "1", "boot": "order=scsi0", "scsihw": "virtio-scsi-single",
			"scsi0": fmt.Sprintf("local-lvm:vm-%d-disk-0,discard=on,size=6G", id), "ide2": fmt.Sprintf("local-lvm:vm-%d-cloudinit,media=cdrom", id)}}
		data(f.upid("qmclone", 9100))
	case strings.HasPrefix(path, "/nodes/pve1/qemu/"):
		id, vm := vmid()
		if vm == nil {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `{"errors":{"vmid":"Configuration file 'nodes/pve1/qemu-server/%d.conf' does not exist"}}`, id)
			return
		}
		rest := strings.Join(strings.Split(path, "/")[5:], "/")
		switch r.Method + " " + rest {
		case "GET config":
			cfg := maps.Clone(vm.cfg)
			if r.Form.Get("current") != "1" { // as Proxmox: the default answer has the pending values
				maps.Copy(cfg, vm.pending)
			}
			data(cfg)
		case "POST config":
			// As Proxmox: deletes are checked against the stored config (a protected VM keeps its drives), then the
			// values are set, and a NIC sent without a MAC address gets one.
			for _, d := range strings.Split(r.PostForm.Get("delete"), ",") {
				if _, has := vm.cfg[d]; has && vm.cfg["protection"] == "1" && d != "protection" {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprintf(w, `{"message":"can't remove drive '%s' - protection mode enabled"}`, d)
					return
				}
				delete(vm.cfg, d)
			}
			for k := range r.PostForm {
				v := r.PostForm.Get(k)
				if model, rest, _ := strings.Cut(v, ","); k == "net0" && !strings.Contains(model, "=") && !f.noMAC {
					f.macs++ // a new address each time, as Proxmox
					v = fmt.Sprintf("%s=BC:24:11:00:00:%02X,%s", model, f.macs, rest)
				}
				if k == "delete" {
					continue
				}
				if f.pendCD && vm.running {
					if vm.pending == nil {
						vm.pending = map[string]any{}
					}
					vm.pending[k] = v
					continue
				}
				vm.cfg[k] = v
			}
			data(f.upid("qmconfig", id))
		case "PUT resize":
			vm.cfg["scsi0"] = fmt.Sprintf("local-lvm:vm-%d-disk-0,discard=on,size=%s", id, r.PostForm.Get("size"))
			data(f.upid("qmresize", id))
		case "GET status/current":
			st := "stopped"
			if vm.running {
				st = "running"
			}
			data(map[string]any{"status": st})
		case "POST status/start":
			vm.running = true
			data(f.upid("qmstart", id))
		case "POST status/stop":
			vm.running = false
			data(f.upid("qmstop", id))
		case "DELETE ":
			if vm.cfg["protection"] == "1" {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"errors":{"protection":"VM is protected"}}`)
				return
			}
			delete(f.vms, id)
			data(f.upid("qmdestroy", id))
		case "PUT firewall/options":
			vm.fw = map[string]any{"enable": 1, "policy_in": r.PostForm.Get("policy_in")}
			data(nil)
		case "GET firewall/options":
			data(vm.fw)
		case "GET firewall/rules":
			for i := range f.rules {
				f.rules[i].Pos, f.rules[i].Digest = i, "d"
			}
			data(f.rules)
		case "POST firewall/rules":
			f.rules = append(f.rules, pve.FirewallRule{Type: r.PostForm.Get("type"), Action: r.PostForm.Get("action"), Proto: r.PostForm.Get("proto"),
				Source: r.PostForm.Get("source"), DPort: r.PostForm.Get("dport"), Comment: r.PostForm.Get("comment")})
			data(nil)
		case "POST agent/ping":
			if !f.agent {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"errors":{"agent":"QEMU guest agent is not running"}}`)
				return
			}
			data(nil)
		default:
			if r.Method == http.MethodDelete && strings.HasPrefix(rest, "firewall/rules/") {
				pos, _ := strconv.Atoi(strings.TrimPrefix(rest, "firewall/rules/"))
				f.rules = slices.Delete(f.rules, pos, pos+1)
				data(nil)
				return
			}
			f.t.Errorf("fake PVE: no route %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotImplemented)
		}
	case path == "/nodes/pve1/storage/local/upload":
		_, hdr, err := r.FormFile("filename")
		if err != nil {
			f.t.Errorf("upload without a file: %v", err)
			return
		}
		file, _ := hdr.Open()
		var b bytes.Buffer
		_, _ = b.ReadFrom(file)
		f.uploads = append(f.uploads, b.Bytes())
		f.iso = append(f.iso, hdr.Filename)
		u := fmt.Sprintf("UPID:pve1:%08X:00000001:%08X:imgcopy::capmox@pve!capi:", len(f.tasks)+1, len(f.tasks)+1)
		f.tasks[u] = "OK"
		data(u)
	case path == "/nodes/pve1/storage/local/content":
		var out []map[string]any
		for _, n := range f.iso {
			out = append(out, map[string]any{"volid": "local:iso/" + n, "content": "iso"})
		}
		data(out)
	case path == "/nodes/pve1/storage/nas-iso/content": // a second ISO store, empty
		data([]any{})
	case strings.HasPrefix(path, "/nodes/pve1/storage/local/content/iso/"):
		name := strings.TrimPrefix(path, "/nodes/pve1/storage/local/content/iso/")
		if f.keepISO > 0 {
			f.keepISO--
		} else {
			f.iso = slices.DeleteFunc(f.iso, func(n string) bool { return n == name })
		}
		data(f.upid("imgdel", 0))
	// The pool, the ACL and the tokens as Proxmox answers them: a create of a pool that exists and a delete of a token
	// that does not are a 500 (and a line in the node's log, counted in failed), and the lists show what is there.
	case path == "/pools" && r.Method == http.MethodPost:
		if slices.Contains(f.pools, r.Form.Get("poolid")) {
			f.failed = append(f.failed, "POST /pools")
			pveDies(w, fmt.Sprintf("pool '%s' already exists", r.Form.Get("poolid")))
			return
		}
		f.pools = append(f.pools, r.Form.Get("poolid"))
		data(nil)
	case path == "/pools":
		list := []any{}
		for _, p := range f.pools {
			list = append(list, map[string]any{"poolid": p})
		}
		data(list)
	case path == "/pools/"+pve.SandboxPool && r.Method == http.MethodDelete:
		f.pools = slices.DeleteFunc(f.pools, func(p string) bool { return p == pve.SandboxPool })
		data(nil)
	case path == "/pools/"+pve.SandboxPool:
		data(map[string]any{"poolid": pve.SandboxPool, "members": []any{}})
	case path == "/access/acl" && r.Method == http.MethodPut:
		if f.refuseACL {
			f.refuseACL = false
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"data":null,"message":"Permission check failed (/pool/proxcloud-sbx, Permissions.Modify|Pool.Allocate)"}`)
			return
		}
		del := "0"
		if r.Form.Get("delete") == "1" {
			del = "1"
		}
		f.acl = append(f.acl, r.Form.Get("path")+" "+r.Form.Get("roles")+" "+r.Form.Get("tokens")+" delete="+del)
		data(nil)
	case path == "/access/acl":
		rows := []any{}
		for _, row := range f.aclRows() {
			p := strings.Fields(row)
			rows = append(rows, map[string]any{"path": p[0], "roleid": p[1], "type": "token", "ugid": p[2], "propagate": 1})
		}
		data(rows)
	case strings.HasPrefix(path, "/access/users/") && strings.Contains(path, "/token"):
		parts := strings.Split(strings.TrimPrefix(path, "/access/users/"), "/token")
		id := parts[0] + "!" + strings.TrimPrefix(parts[1], "/")
		switch r.Method {
		case http.MethodPost:
			f.tokens = append(f.tokens, id)
			data(map[string]any{"full-tokenid": id, "value": "minted-" + strings.TrimPrefix(parts[1], "/") + "-secret-0001"})
		case http.MethodDelete:
			if f.refuseTokenDelete[parts[0]] {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"data":null,"message":"Permission check failed (/access/groups/proxcloud-kube, User.Modify)"}`)
				return
			}
			if !slices.Contains(f.tokens, id) {
				f.failed = append(f.failed, "DELETE "+path)
				pveDies(w, fmt.Sprintf("no such token '%s' for user '%s'", strings.TrimPrefix(parts[1], "/"), parts[0]))
				return
			}
			f.tokens = slices.DeleteFunc(f.tokens, func(t string) bool { return t == id })
			delete(f.tokenComments, id)
			data(nil)
		default:
			if f.refuseTokenList[parts[0]] {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"data":null,"message":"Permission check failed (/access/groups/proxcloud-kube, User.Modify)"}`)
				return
			}
			list := []any{}
			for _, t := range f.tokens {
				if user, name, _ := strings.Cut(t, "!"); user == parts[0] {
					item := map[string]any{"tokenid": name}
					if c, ok := f.tokenComments[t]; ok {
						item["comment"] = c
					}
					list = append(list, item)
				}
			}
			data(list)
		}
	default:
		f.t.Errorf("fake PVE: no route %s %s", r.Method, path)
		w.WriteHeader(http.StatusNotImplemented)
	}
}

// fakeSeed is the seed's API over TLS with a server certificate its CA signed (cert reads the CA when a client
// connects): readyz, the token Secret (bootstrap token only), the access review and the deletes (service account token
// only). calls records "METHOD path token-kind".
type fakeSeed struct {
	mu        sync.Mutex
	url       string
	ca        func() (certPEM, keyPEM string)
	boot      func() string
	sa        string
	ready     bool
	saAllowed bool
	forbid    int      // reads of the token Secret answered 403: the Role and RoleBinding are not applied yet
	deny      []denial // answered to the service account's next requests, one each, instead of serving them
	calls     []string
	// A small Kubernetes for the service account: objects by URL path, lists by collection path and label selector.
	objs          map[string]map[string]any
	listEnvelopes map[string]map[string]any // optional list envelopes by collection path; items come from the named objects
	extra         map[string]bool           // more tokens that are the service account's (rotated ones)
	unsynced      map[string]bool           // Applications ArgoCD does not sync
	// resources is what ArgoCD's comparison lists per Application (status.resources). pruneOnly are Applications that
	// stay OutOfSync after a sync that succeeded (they never prune): "current" = the last sync was of the source the
	// Application has, anything else = it was of an earlier one. applied is every Application apply, <name>@<revision>.
	resources map[string][]any
	pruneOnly map[string]string
	applied   []string
	syncs     []string       // Applications a sync operation was started on
	patched   []string       // the merge patches of a spec, "<name> <spec>"
	lastOp    map[string]any // the operation of the last one
	onSync    func(name string)
	onRefresh func(name string, app map[string]any) // a refresh was asked for on an Application, under mu
	onRead    func(path string)                     // observes object GETs under mu
	writes    []string                              // every request of the service account that is not a GET or an access review
	tokens    []string                              // TokenRequest tokens, with ttls the seconds each was asked for
	ttls      []float64
	grant     time.Duration // when set, the life every TokenRequest token gets instead of the one asked for
	uids      int
	// argo, when set, is ArgoCD's render of an applied Application: the objects of this cluster the chart makes of its
	// values, by path. The fake then syncs them as ArgoCD does without prune (argoSync) and compares as ArgoCD does
	// (argoCompare); without it an applied Application reads Synced whatever is on the cluster.
	argo     func(app map[string]any) map[string]map[string]any
	tracked  map[string]map[string]bool // per Application: every path a sync of it wrote
	rendered map[string]map[string]bool // per Application: the paths of its last render
	// refuse denies matching DELETE and PVC POST requests for as long as they are listed.
	// A denied PVC POST is recorded in writes; a denied DELETE returns before recording.
	refuse map[string]denial
	// The controllers of etcdWorld (etcd_fakes_test.go), all under mu: tick runs before every request, onApply sees an
	// Application as ArgoCD took it, onDelete an object right before it goes.
	tick     func()
	onApply  func(app map[string]any)
	metrics  func() string         // of the first etcd member
	agents   func(path string) int // the status the konnectivity server at that path of the pod proxy answers with
	onDelete func(path string, obj map[string]any)
}

// argoSync is a sync of Application name without prune: every rendered object is written (the status a controller set
// stays, an object in deletion is left alone), and nothing the render no longer names is deleted. Called with the lock.
func (f *fakeSeed) argoSync(name string, objs map[string]map[string]any) {
	if f.tracked == nil {
		f.tracked, f.rendered = map[string]map[string]bool{}, map[string]map[string]bool{}
	}
	if f.tracked[name] == nil {
		f.tracked[name] = map[string]bool{}
	}
	f.rendered[name] = map[string]bool{}
	for path, o := range objs {
		f.tracked[name][path], f.rendered[name][path] = true, true
		cur := f.objs[path]
		if cur != nil && str(cur, "metadata", "deletionTimestamp") != "" {
			continue
		}
		if cur != nil && o["status"] == nil {
			o["status"] = cur["status"]
		}
		f.objs[path] = o
	}
}

// argoCompare is ArgoCD's comparison of Application name: OutOfSync while an object a sync of it wrote is on the
// cluster and no longer in its render, as the lab showed for the address pool of a node group that left the settings
// (v0120lab/y0/off1b/k8s-seed-app-resources.txt). An object with helm.sh/resource-policy keep does not count: the same
// take lists no machine template of an earlier size, and the Application read Synced with five of them on the seed.
// "" for an Application the fake renders nothing of. Called with the lock.
func (f *fakeSeed) argoCompare(name string) string {
	if f.tracked[name] == nil {
		return ""
	}
	for path := range f.tracked[name] {
		if o := f.objs[path]; o != nil && !f.rendered[name][path] && str(o, "metadata", "annotations", "helm.sh/resource-policy") != "keep" {
			return "OutOfSync"
		}
	}
	return "Synced"
}

// appSync is what a GET of the Application answers as status.sync.status.
func (f *fakeSeed) appSync(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.argoCompare(name); s != "" {
		return s
	}
	return str(f.objs[appsPath+name], "status", "sync", "status")
}

// paths are the paths of the objects under prefix, sorted.
func (f *fakeSeed) paths(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.objs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// drop takes an object away as its controller does once nothing holds it (a finalizer taken off an object in deletion).
func (f *fakeSeed) drop(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objs, path)
}

// denial is an error answer of the API server.
type denial struct {
	status  int
	message string
}

func newFakeSeed(t *testing.T, ca func() (string, string), boot func() string) *fakeSeed {
	f := &fakeSeed{ca: ca, boot: boot, sa: runSA, ready: true, saAllowed: true, objs: map[string]map[string]any{}, extra: map[string]bool{}, unsynced: map[string]bool{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(f.serve), ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = srv.Serve(tls.NewListener(ln, &tls.Config{GetCertificate: f.cert})) }()
	t.Cleanup(func() { _ = srv.Close() })
	f.url = "https://" + ln.Addr().String()
	return f
}

// staticCA is a seed CA made the way stage 3 makes one.
func staticCA(t *testing.T) func() (string, string) {
	s, err := NewSeedSecrets("pi-0a1b2c3d", 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return func() (string, string) { return s.CACert, s.CAKey }
}

func (f *fakeSeed) caPEM() string { c, _ := f.ca(); return c }

func (f *fakeSeed) cert(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	certPEM, keyPEM := f.ca()
	cb, _ := pem.Decode([]byte(certPEM))
	kb, _ := pem.Decode([]byte(keyPEM))
	if cb == nil || kb == nil {
		return nil, fmt.Errorf("fake seed: no CA yet")
	}
	ca, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	caKey, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, err
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

func (f *fakeSeed) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	kind := ""
	switch {
	case tok == f.sa || f.extra[tok]:
		kind = "sa"
	case tok != "" && tok == f.boot():
		kind = "boot"
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+kind)
	if f.tick != nil {
		f.tick()
	}
	switch {
	case kind == "":
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"message":"Unauthorized"}`)
	case kind == "sa" && len(f.deny) > 0:
		d := f.deny[0]
		f.deny = f.deny[1:]
		w.WriteHeader(d.status)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": d.message})
	case r.URL.Path == "/readyz":
		if !f.ready {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, "ok")
	case r.URL.Path == "/api/v1/namespaces/proxcloud-system/secrets/proxcloud-portal-token-g1" && kind == "boot" && f.forbid > 0:
		f.forbid--
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"forbidden"}`)
	case r.URL.Path == "/api/v1/namespaces/proxcloud-system/secrets/proxcloud-portal-token-g1" && kind == "boot":
		fmt.Fprintf(w, `{"data":{"token":%q}}`, base64.StdEncoding.EncodeToString([]byte(f.sa)))
	case r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" && kind == "sa":
		fmt.Fprintf(w, `{"status":{"allowed":%t}}`, f.saAllowed)
	case r.Method == http.MethodDelete && kind == "sa":
		var opts map[string]any
		_ = json.NewDecoder(r.Body).Decode(&opts)
		if uid := str(opts, "preconditions", "uid"); uid != "" && uid != str(f.objs[r.URL.Path], "metadata", "uid") { // as the API server
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"message":"the UID in the precondition does not match the UID in record"}`)
			return
		}
		if d, ok := f.refuse["DELETE "+r.URL.Path]; ok {
			w.WriteHeader(d.status)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": d.message})
			return
		}
		f.writes = append(f.writes, "DELETE "+r.URL.Path)
		// As the API server: an object with finalizers gets a deletion timestamp and stays until they are taken off.
		// Not an Application: ArgoCD here deletes one at once (sandboxPlatform).
		if obj := f.objs[r.URL.Path]; obj != nil && !strings.HasPrefix(r.URL.Path, appsPath) {
			if fins, _ := dig(obj, "metadata", "finalizers").([]any); len(fins) > 0 {
				obj["metadata"].(map[string]any)["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339)
				_ = json.NewEncoder(w).Encode(obj)
				return
			}
		}
		if f.onDelete != nil {
			f.onDelete(r.URL.Path, f.objs[r.URL.Path])
		}
		delete(f.objs, r.URL.Path)
		fmt.Fprint(w, `{}`)
	case kind == "sa":
		f.object(w, r)
	default:
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"forbidden"}`)
	}
}

func (f *fakeSeed) callsOf(kind string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasSuffix(c, " "+kind) {
			out = append(out, strings.TrimSuffix(c, " "+kind))
		}
	}
	return out
}

const (
	runCAPI = "5e1f4c7a-0d2b-4c3e-9a8b-c0ffee00c4p1"
	runCSI  = "5e1f4c7a-0d2b-4c3e-9a8b-c0ffee00c5i1"
	runBoot = "abcdef.0123456789abcdef"
	runSA   = "eyJhbGciOiJSUzI1NiJ9.planted-service-account-token"
	runK3s  = "PLANTEDK3STOKEN0123456789"
)

// env is one installation with a run, on fakes.
type env struct {
	t       *testing.T
	pve     *fakePVE
	jobs    *fakeJobs
	state   *fakeState
	imports *fakeImports
	r       *Runner
	logs    *bytes.Buffer
	job     *durablejobs.Job
}

func newEnv(t *testing.T, kind string) *env {
	t.Helper()
	e := &env{t: t, pve: newFakePVE(t), jobs: &fakeJobs{}, state: &fakeState{}, imports: &fakeImports{dead: map[string]bool{}}, logs: &bytes.Buffer{}}
	ts := httptest.NewServer(http.HandlerFunc(e.pve.serve))
	t.Cleanup(ts.Close)
	es := &externalservice.ExternalService{ID: "svc-pve", Type: externalservice.TypeCloud,
		Config: map[string]any{"provider": "proxmox", "apiUrl": ts.URL, "tokenId": "proxcloud@pve!platform"},
		Secret: map[string]any{"tokenSecret": "portal-secret-0000"}}
	e.r = &Runner{Jobs: e.jobs, State: e.state, Imports: e.imports, Log: slog.New(slog.NewTextHandler(e.logs, nil)), Lease: time.Minute,
		Provider: func(context.Context, string) (*externalservice.ExternalService, error) { return es, nil },
		Preflight: func(context.Context, *Installation) ([]Check, error) {
			return []Check{{ID: "flags", Status: CheckOK}}, nil
		}}
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	in := validInstallation(t)
	in.ID, in.Status.Phase = "pi-0a1b2c3d", PhaseApplying
	in.Spec.Clusters[0].ControlPlane.MemoryMiB = upgradeControlPlaneMiB // the start of an upgrade is refused with less
	run := &Run{ID: "pr-1", InstallationID: in.ID, Kind: kind, State: RunQueued, BOM: BOMRef{Release: cur.Release, SHA256: cur.SHA256}}
	for _, id := range stageIDs(kind, "") {
		run.Stages = append(run.Stages, Stage{ID: id, State: StagePending})
	}
	sec := &Secrets{ID: in.ID, CAPI: &TokenCredential{TokenID: pve.CAPITokenID, Secret: runCAPI}, CSI: &TokenCredential{TokenID: pve.CSITokenID, Secret: runCSI}}
	e.state.put(run, in, sec)
	raw, _ := json.Marshal(Payload{Version: 1, RunID: run.ID, InstallationID: in.ID})
	e.job = &durablejobs.Job{ID: "job-1", Kind: durablejobs.PlatformRun, Payload: raw, Attempts: 1}
	return e
}

// upTo marks the stages before id done (stage 2 with the seed template 9100 on pve1).
func (e *env) upTo(id string) {
	e.mutate(func(run *Run, _ *Installation, _ *Secrets) {
		for i := range run.Stages {
			if run.Stages[i].ID == id {
				return
			}
			run.Stages[i].State = StageDone
			if run.Stages[i].ID == StageImages {
				run.Stages[i].Receipt = &StageReceipt{Templates: map[string]int{"seed:pve1": 9100, "node:pve1": 9101, "node:pve2": 9102, "node:pve3": 9103}}
			}
		}
	})
}

func (e *env) mutate(fn func(*Run, *Installation, *Secrets)) {
	_ = e.state.Mutate(context.Background(), "", func(r *Run, i *Installation, s *Secrets) error { fn(r, i, s); return nil })
}

// once runs one acquisition and answers how it gave the job back.
func (e *env) once() string {
	e.t.Helper()
	e.r.defaults()
	e.r.perform(context.Background(), e.job)
	return e.jobs.last()
}

// until runs acquisitions until the job is given back other than by a Defer (at most n).
func (e *env) until(n int) string {
	e.t.Helper()
	for range n {
		if end := e.once(); !strings.HasPrefix(end, "defer:") {
			return end
		}
	}
	return e.jobs.last()
}

// item is the stage's item of that id (nil when it has none).
func item(s Stage, id string) *StageItem {
	if i := slices.IndexFunc(s.Items, func(it StageItem) bool { return it.ID == id }); i >= 0 {
		return &s.Items[i]
	}
	return nil
}

func (e *env) stage(id string) Stage {
	run, _, _ := e.state.snapshot()
	for _, s := range run.Stages {
		if s.ID == id {
			return s
		}
	}
	e.t.Fatalf("no stage %s", id)
	return Stage{}
}

// readySeedAt puts a seed generation that stage 3 built at vmid on fake PVE and in the state, with the seed API at seed.
func (e *env) seedAt(vmid, gen int, seed *fakeSeed, running bool) {
	e.pve.vms[vmid] = &fakeVM{pooled: true, running: running, cfg: map[string]any{"name": SeedVMName("pi-0a1b2c3d", gen),
		"tags": "proxcloud;pc-platform;pc-platform-pi-0a1b2c3d", "protection": "1", "net0": "virtio=BC:24:11:00:00:01,bridge=vmbr1,firewall=1",
		"ide2": "local:iso/" + SeedCDName("pi-0a1b2c3d", gen) + ",media=cdrom"}}
	e.pve.iso = append(e.pve.iso, SeedCDName("pi-0a1b2c3d", gen))
	server := ""
	ca := ""
	if seed != nil {
		server, ca = seed.url, seed.caPEM()
		cur, _ := Current()
		seed.node(cur.Seed.K3s.Version, true)
	}
	e.mutate(func(_ *Run, in *Installation, sec *Secrets) {
		in.Status.Seed = &SeedStatus{VMID: vmid, Node: "pve1", Generation: gen, APIServer: server, CACert: ca,
			CDVolume: "local:iso/" + SeedCDName("pi-0a1b2c3d", gen)}
		sec.BootstrapToken, sec.K3sToken = runBoot, runK3s
	})
}

// node is the seed's one node as its kubelet reports it.
func (f *fakeSeed) node(k3s string, ready bool) {
	status := "False"
	if ready {
		status = "True"
	}
	f.put("/api/v1/nodes/pc-seed", map[string]any{"metadata": map[string]any{"name": "pc-seed"}, "status": map[string]any{
		"nodeInfo": map[string]any{"kubeletVersion": k3s}, "conditions": []any{map[string]any{"type": "Ready", "status": status}}}})
}

// put stores obj at its URL path (tests seed what a controller would have made).
func (f *fakeSeed) put(path string, obj map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objs[path] = obj
}

func (f *fakeSeed) obj(path string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.objs[path]
}

func (f *fakeSeed) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

// object serves the generic part (called with the lock held): apply and merge patches, gets, lists, token requests.
func (f *fakeSeed) object(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+path)
	} else if f.onRead != nil {
		f.onRead(path)
	}
	switch {
	case strings.HasPrefix(path, "/apis/cilium.io/") && f.objs["/apis/apiextensions.k8s.io/v1/customresourcedefinitions/ciliumnetworkpolicies.cilium.io"] == nil &&
		r.Method != http.MethodGet:
		// As the API server: a write to a CiliumNetworkPolicy whose CRD is not installed (the Cilium chart installs
		// it) is refused with 404. A DELETE already answers not-found there and stays as it is.
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"the server could not find the requested resource"}`)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/persistentvolumeclaims"):
		if d, ok := f.refuse[r.Method+" "+path]; ok {
			w.WriteHeader(d.status)
			answer(map[string]any{"message": d.message})
			return
		}
		// CreateStoreClaim: a strict 201 with the pending claim the request asked for.
		ns := strings.Split(strings.TrimPrefix(path, "/api/v1/namespaces/"), "/")[0]
		name := str(body, "metadata", "name")
		if f.objs[path+"/"+name] != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.uids++
		uid := fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", f.uids, f.uids, f.uids&0xfff, f.uids&0xfff, f.uids)
		ann := dig(body, "metadata", "annotations")
		obj := map[string]any{
			"apiVersion": "v1", "kind": "PersistentVolumeClaim",
			"metadata": map[string]any{"name": name, "namespace": ns, "uid": uid, "resourceVersion": "rv-claim-" + uid, "annotations": ann},
			"spec":     dig(body, "spec"), "status": map[string]any{"phase": "Pending"},
		}
		w.Header().Set("Content-Type", "application/json")
		f.objs[path+"/"+name] = obj
		w.WriteHeader(http.StatusCreated)
		answer(obj)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/token"):
		token := fmt.Sprintf("requested-token-%d-0123456789", len(f.tokens)+1)
		secs, _ := dig(body, "spec", "expirationSeconds").(float64)
		f.tokens, f.ttls = append(f.tokens, token), append(f.ttls, secs)
		life := time.Duration(secs) * time.Second
		if f.grant > 0 {
			life = f.grant
		}
		answer(map[string]any{"status": map[string]any{"token": token, "expirationTimestamp": time.Now().Add(life).UTC().Format(time.RFC3339)}})
	case r.Method == http.MethodPatch && r.Header.Get("Content-Type") == "application/merge-patch+json":
		cur := f.objs[path]
		if cur == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if d, ok := f.refuse["PATCH "+path]; ok {
			w.WriteHeader(d.status)
			answer(map[string]any{"message": d.message})
			return
		}
		for _, field := range []string{"annotations", "labels"} { // merged, and a null deletes, as the API server does
			if add, ok := dig(body, "metadata", field).(map[string]any); ok {
				m := cur["metadata"].(map[string]any)
				m[field] = mergePatch(m[field], add)
			}
		}
		if sd, ok := body["stringData"].(map[string]any); ok {
			data := map[string]any{}
			for k, v := range sd {
				data[k] = base64.StdEncoding.EncodeToString([]byte(v.(string)))
			}
			cur["data"] = mergePatch(cur["data"], data)
		}
		if name := path[strings.LastIndex(path, "/")+1:]; f.onRefresh != nil && str(body, "metadata", "annotations", refreshAnnotation) != "" {
			f.onRefresh(name, cur)
		}
		if spec, ok := body["spec"].(map[string]any); ok { // an Application's values: ArgoCD then syncs the new source
			cur["spec"] = mergePatch(cur["spec"], spec)
			if name := str(cur, "metadata", "name"); strings.HasPrefix(path, appsPath) && !f.unsynced[name] {
				source := dig(cur, "spec", "source")
				cur["status"] = map[string]any{"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "Synced", "comparedTo": map[string]any{"source": source}},
					"operationState": map[string]any{"phase": "Succeeded", "syncResult": map[string]any{"source": source}}, "resources": dig(cur, "status", "resources")}
			}
			f.patched = append(f.patched, path[strings.LastIndex(path, "/")+1:]+" "+jsonOf(spec))
		}
		if body["operation"] != nil { // ArgoCD takes the operation off the Application as it starts it
			name := path[strings.LastIndex(path, "/")+1:]
			f.syncs = append(f.syncs, name)
			f.lastOp, _ = body["operation"].(map[string]any)
			if f.onSync != nil {
				f.onSync(name)
			}
		}
		answer(cur)
	case r.Method == http.MethodPatch && r.Header.Get("Content-Type") == "application/strategic-merge-patch+json":
		// `kubectl set image`: the containers merge by name, every other field stays, and the object gets a
		// generation its controller has not observed yet.
		cur := f.objs[path]
		if cur == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		have, _ := dig(cur, "spec", "template", "spec", "containers").([]any)
		patch, _ := dig(body, "spec", "template", "spec", "containers").([]any)
		for _, p := range patch {
			for _, h := range have {
				if h.(map[string]any)["name"] == p.(map[string]any)["name"] {
					maps.Copy(h.(map[string]any), p.(map[string]any))
				}
			}
		}
		m := cur["metadata"].(map[string]any)
		m["generation"] = m["generation"].(float64) + 1
		answer(cur)
	case r.Method == http.MethodPatch:
		cur := f.objs[path]
		if cur == nil {
			f.uids++
			cur = map[string]any{}
			body["metadata"].(map[string]any)["uid"] = fmt.Sprintf("uid-%d", f.uids)
		} else {
			body["metadata"].(map[string]any)["uid"] = dig(cur, "metadata", "uid")
			if made := dig(cur, "metadata", "creationTimestamp"); made != nil {
				body["metadata"].(map[string]any)["creationTimestamp"] = made
			}
		}
		for _, keep := range []string{"status", "data"} {
			if body[keep] == nil && cur[keep] != nil {
				body[keep] = cur[keep]
			}
		}
		name := str(body, "metadata", "name")
		if sd, ok := body["stringData"].(map[string]any); ok {
			data := map[string]any{}
			for k, v := range sd {
				data[k] = base64.StdEncoding.EncodeToString([]byte(v.(string)))
			}
			body["data"] = data
			delete(body, "stringData")
		}
		if body["type"] == "kubernetes.io/service-account-token" && body["data"] == nil { // the token controller
			token := "rotated-token-of-" + name
			f.extra[token] = true
			body["data"] = map[string]any{"token": base64.StdEncoding.EncodeToString([]byte(token))}
		}
		if body["kind"] == "Application" {
			f.applied = append(f.applied, name+"@"+str(body, "spec", "source", "targetRevision"))
		}
		if body["kind"] == "Application" && !f.unsynced[name] {
			source := dig(body, "spec", "source")
			status := map[string]any{"health": map[string]any{"status": "Healthy"}, "operationState": map[string]any{"phase": "Succeeded", "syncResult": map[string]any{"source": source}},
				"sync": map[string]any{"status": "Synced", "comparedTo": map[string]any{"source": source}}}
			if res, ok := f.resources[name]; ok {
				status["resources"] = res
			}
			if last, ok := f.pruneOnly[name]; ok && dig(body, "spec", "syncPolicy", "automated") != nil {
				status["sync"].(map[string]any)["status"] = "OutOfSync"
				if last != "current" {
					source = map[string]any{"targetRevision": last}
				}
				status["operationState"] = map[string]any{"phase": "Succeeded", "syncResult": map[string]any{"source": source}}
			}
			body["status"] = status
		}
		f.objs[path] = body
		if body["kind"] == "Application" && f.onApply != nil && !f.unsynced[name] {
			f.onApply(body)
		}
		if body["kind"] == "Application" && f.argo != nil && !f.unsynced[name] {
			if objs := f.argo(body); objs != nil {
				f.argoSync(name, objs)
			}
		}
		answer(body)
	case r.Method != http.MethodGet:
		w.WriteHeader(http.StatusMethodNotAllowed)
	case strings.HasSuffix(path, "/pods/http:kamaji-etcd-0:2381/proxy/metrics") && f.metrics != nil:
		fmt.Fprint(w, f.metrics())
	case strings.HasSuffix(path, ":8134/proxy/readyz") && f.agents != nil:
		status := f.agents(path)
		if w.WriteHeader(status); status == http.StatusInternalServerError {
			fmt.Fprint(w, noAgent)
		}
	case f.objs[path] != nil:
		if sync := f.argoCompare(path[strings.LastIndex(path, "/")+1:]); sync != "" && strings.HasPrefix(path, appsPath) {
			f.objs[path]["status"].(map[string]any)["sync"].(map[string]any)["status"] = sync
		}
		answer(f.objs[path])
	case isCollection(path):
		var keys []string
		all := path[:strings.LastIndex(path, "/")] + "/namespaces/" // a list over every namespace: /apis/g/v/<plural>
		for k := range f.objs {
			inAll := false
			if rest := strings.Split(strings.TrimPrefix(k, all), "/"); strings.HasPrefix(k, all) && len(rest) == 3 {
				inAll = rest[1] == path[strings.LastIndex(path, "/")+1:]
			}
			if (inAll || strings.HasPrefix(k, path+"/") && !strings.Contains(k[len(path)+1:], "/")) && matches(f.objs[k], r.URL.Query().Get("labelSelector")) {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		items := []any{}
		for _, k := range keys {
			items = append(items, f.objs[k])
		}
		page := map[string]any{}
		maps.Copy(page, f.listEnvelopes[path])
		page["items"] = items
		answer(page)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"not found"}`)
	}
}

// mergePatch is RFC 7396: maps merge, null deletes, anything else replaces. A new value: the fakes share maps.
func mergePatch(to any, patch map[string]any) map[string]any {
	old, _ := to.(map[string]any)
	out := maps.Clone(old)
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range patch {
		if m, ok := v.(map[string]any); ok {
			out[k] = mergePatch(out[k], m)
		} else if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

// isCollection tells /api/v1/nodes and /apis/g/v/namespaces/ns/plural from the path of one object.
func isCollection(path string) bool {
	p := strings.Split(strings.Trim(path, "/"), "/")
	rest := p[min(len(p), 3):]
	if p[0] == "api" {
		rest = p[min(len(p), 2):]
	}
	return len(rest) == 1 || (len(rest) == 3 && rest[0] == "namespaces")
}

// matches is a label selector of "k=v" and "k" terms.
func matches(obj map[string]any, selector string) bool {
	labels, _ := dig(obj, "metadata", "labels").(map[string]any)
	for _, term := range strings.FieldsFunc(selector, func(r rune) bool { return r == ',' }) {
		k, v, eq := strings.Cut(term, "=")
		got, has := labels[k]
		if !has || (eq && got != v) {
			return false
		}
	}
	return true
}
