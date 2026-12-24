//go:build integration

package integration

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/csigw"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
)

// scaleKube is quotaKube with the MachineDeployments mds. before runs once, just before the next Application is written.
type scaleKube struct {
	*quotaKube
	mds    []map[string]any
	before func()
	// hang makes a list of the Applications wait until its caller gives up, asked counts the lists.
	hang  atomic.Bool
	asked atomic.Int32
}

func (k *scaleKube) ListApplications(ctx context.Context, ns, selector string) ([]map[string]any, error) {
	k.asked.Add(1)
	if k.hang.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return k.quotaKube.ListApplications(ctx, ns, selector)
}

func (k *scaleKube) ApplyApplication(ctx context.Context, app map[string]any) error {
	if f := k.before; f != nil {
		k.before = nil
		f()
	}
	return k.quotaKube.ApplyApplication(ctx, app)
}

func (k *scaleKube) DeleteApplication(_ context.Context, _, name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.apps, name)
	return nil
}

func (k *scaleKube) ListMachineDeployments(context.Context, string, string) ([]map[string]any, error) {
	return k.mds, nil
}
func (k *scaleKube) ListCRsAllNamespaces(context.Context, string, string, string, string) ([]map[string]any, error) {
	return k.mds, nil
}

// scaleRig is quotaRig on a provider pinned to chart 0.2.0, over a Proxmox node with room: what a cluster whose node
// groups autoscale needs to be made and edited end to end.
type scaleRig struct {
	*quotaRig
	t    *testing.T
	kube *scaleKube
	// usedGiB is what the Proxmox node reports as used, onVMs runs once, right after a placement has read the VMs: the list
	// that follows one of the nodes.
	usedGiB int64
	onVMs   func()
	proxmox func(*externalservice.ExternalService) (*pve.Service, error)
	nodes   atomic.Bool
	// pve2 adds a second node with room and the node image 9201, pve3 a third with 9202.
	pve2, pve3 bool
	// zone is the type of the zone of the network v1, evpn when empty; "unreadable": Proxmox answers 500 for the zones;
	// "unlisted": it lists none.
	zone string
	// vms are more rows of /cluster/resources, each with a comma before it.
	vms string
}

func newScaleRig(t *testing.T, quota pgdoc.M) *scaleRig {
	t.Helper()
	r := &scaleRig{quotaRig: newQuotaRig(t, quota), t: t}
	r.kube = &scaleKube{quotaKube: r.quotaRig.kube}
	proxmox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := strings.TrimPrefix(req.URL.Path, "/api2/json")
		data := map[string]string{
			"/cluster/sdn/vnets":            `[{"vnet":"v1","zone":"pc"}]`,
			"/cluster/sdn/zones":            fmt.Sprintf(`[{"zone":"pc","type":%q}]`, cmp.Or(r.zone, "evpn")),
			"/cluster/sdn/vnets/v1/subnets": `[{"cidr":"10.100.0.0/24","gateway":"10.100.0.1"}]`,
			"/cluster/replication":          `[]`,
			"/storage":                      `[{"storage":"local","type":"dir","content":"iso,import"},{"storage":"nvme-u2","type":"zfspool","content":"images"}]`,
			"/cluster/resources": `[{"type":"storage","storage":"local","node":"pve1","status":"available","maxdisk":1099511627776},
				{"type":"storage","storage":"nvme-u2","node":"pve1","status":"available","maxdisk":10995116277760},
				{"type":"qemu","template":1,"vmid":9200,"node":"pve1"}]`,
			"/nodes/pve1/qemu/9000/config": `{"template":1,"scsi0":"nvme-u2:base-9000-disk-0,size=10G"}`,
			"/access/acl":                  `[{"path":"/storage/local","type":"user","ugid":"capmox@pve","roleid":"PVEDatastoreAdmin","propagate":0}]`,
			"/access/users/capmox@pve":     `{"groups":["proxcloud-kube"]}`,
			"/access/roles":                `[{"roleid":"PVEDatastoreAdmin","privs":"Datastore.Allocate,Datastore.AllocateSpace,Datastore.AllocateTemplate,Datastore.Audit"}]`,
			"/cluster/status":              `[{"type":"node","name":"pve1","online":1}]`,
			"/nodes":                       fmt.Sprintf(`[{"node":"pve1","status":"online","maxcpu":64,"maxmem":274877906944,"mem":%d}]`, r.usedGiB<<30),
		}
		for i, there := range []bool{r.pve2, r.pve3} {
			node := fmt.Sprintf("pve%d", i+2)
			more := map[string]string{
				"/nodes": fmt.Sprintf(`,{"node":%q,"status":"online","maxcpu":64,"maxmem":274877906944}]`, node),
				"/cluster/resources": fmt.Sprintf(`,{"type":"storage","storage":"local","node":%[1]q,"status":"available","maxdisk":1099511627776},
					{"type":"storage","storage":"nvme-u2","node":%[1]q,"status":"available","maxdisk":10995116277760},{"type":"qemu","template":1,"vmid":%[2]d,"node":%[1]q}]`, node, 9201+i)}
			if s := more[path]; there && s != "" {
				data[path] = strings.TrimSuffix(data[path], "]") + s
			}
		}
		if path == "/cluster/resources" {
			data[path] = strings.TrimSuffix(data[path], "]") + r.vms + "]"
		}
		if vms := path == "/cluster/resources" && req.URL.Query().Get("type") == "vm"; path == "/nodes" {
			r.nodes.Store(true)
		} else if f := r.onVMs; vms && r.nodes.Swap(false) && f != nil {
			r.onVMs = nil
			f()
		}
		if r.zone == "unlisted" {
			data["/cluster/sdn/zones"] = "[]"
		}
		switch body, ok := data[path]; {
		case r.zone == "unreadable" && path == "/cluster/sdn/zones":
			http.Error(w, "the cluster is not ready", http.StatusInternalServerError)
		case req.Method == http.MethodGet && ok:
			fmt.Fprintf(w, `{"data":%s}`, body)
		case req.Method == http.MethodPost && strings.HasPrefix(path, "/access/users/capmox@pve/token/"):
			fmt.Fprintf(w, `{"data":{"full-tokenid":"capmox@pve!%s","value":"secret"}}`, path[strings.LastIndex(path, "/")+1:])
		case req.Method == http.MethodDelete && strings.Contains(path, "/token/"), req.Method == http.MethodPut && path == "/access/acl":
			fmt.Fprint(w, `{"data":null}`)
		default:
			http.Error(w, "no fake for "+req.Method+" "+path, http.StatusNotImplemented)
		}
	}))
	t.Cleanup(proxmox.Close)
	r.proxmox = func(es *externalservice.ExternalService) (*pve.Service, error) {
		return pve.NewService(pve.Config{APIURL: proxmox.URL, TokenID: pve.DefaultPlatformTokenID, Secret: "s", ReservedPlatformMemory: es.PVEConfig().ReservedPlatformMemory}, "pve", "pc-")
	}
	r.h.SetProxmox(r.proxmox)
	r.h.SetKamaji(func(es *externalservice.ExternalService) (*kamaji.Service, error) {
		return kamaji.NewWithAPI(r.kube, es.KamajiConfig(), es.ID), nil
	})
	r.h.SetPVEReservations(project.NewPVEReservationRepo(r.db))
	r.pin(kamaji.AutoscaleChartVersion)
	if err := pveflavor.New(r.db).Save(context.Background(), &pveflavor.Flavor{Slug: "s2-big", VCPUs: 4, RAMMb: 4096, DiskGb: 30, Active: true}); err != nil {
		t.Fatal(err)
	}
	// A project image, which a server create finds by its row.
	mustInsert(t, r.db, "cloudResource", pgdoc.M{"_id": "img1", "serviceId": "pve", "projectId": "p1", "type": cloud.TypeImage, "externalId": "9000",
		"data": pgdoc.M{"image": pgdoc.M{"name": "img", "node": "pve1", "size": 0}}})
	return r
}

func (r *scaleRig) set(coll, id string, fields pgdoc.M) {
	r.t.Helper()
	if _, err := r.db.C(coll).SetByID(context.Background(), id, fields, nil); err != nil {
		r.t.Fatal(err)
	}
}
func (r *scaleRig) pin(chart string) {
	r.t.Helper()
	r.set("externalService", "k8s", pgdoc.M{"config.argocd.chartVersion": chart})
}
func (r *scaleRig) quota(quota pgdoc.M) {
	r.t.Helper()
	r.set("project", "p1", pgdoc.M{"quota": quota})
}
func scaled(flavor string, least, most int) string {
	return fmt.Sprintf(`{"name":"workers","flavorId":%q,"autoscale":true,"min":%d,"max":%d,"rootVolumeGiB":30}`, flavor, least, most)
}

// make creates a cluster with one node group and returns its row's id, its own id, and the answer.
func (r *scaleRig) make(name, group string) (rowID, id string, code int, body string) {
	r.t.Helper()
	return r.makeWith(context.Background(), name, group)
}

// makeWith is make for a client that leaves when ctx ends.
func (r *scaleRig) makeWith(ctx context.Context, name, group string) (rowID, id string, code int, body string) {
	r.t.Helper()
	code, body = r.callWith(ctx, "k8s", http.MethodPost, "/project/p1/cloud", fmt.Sprintf(
		`{"type":"KUBERNETES_CLUSTER","data":{"name":%q,"version":"1.35.10","ha":false,"nodeGroups":[%s],"networkId":"v1"}}`, name, group))
	var made struct {
		Data struct{ ID, ExternalID string } `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &made)
	return made.Data.ID, made.Data.ExternalID, code, body
}

func (r *scaleRig) edit(rowID, group string) (int, string) {
	r.t.Helper()
	return r.call(http.MethodPost, "/project/p1/cloud/"+rowID+"/action", fmt.Sprintf(`{"action":"SET_NODE_GROUPS","data":{"nodeGroups":[%s]}}`, group))
}

func (r *scaleRig) values(id string) map[string]any {
	r.t.Helper()
	app, _ := r.kube.GetApplication(context.Background(), "", id)
	return app["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)
}

// row is the first node group of the cluster's row as it is stored.
func (r *scaleRig) row(rowID string) map[string]any {
	r.t.Helper()
	cr, err := cloud.NewRepo(r.db).FindByID(context.Background(), rowID)
	if err != nil || cr == nil {
		r.t.Fatalf("row %s: %v %v", rowID, cr, err)
	}
	return cr.Data["cluster"].(map[string]any)["node_groups"].([]any)[0].(map[string]any)
}

// server creates a server and returns the answer, which is never a success: the fake Proxmox can clone nothing.
func (r *scaleRig) server(flavor string) string {
	r.t.Helper()
	_, body := r.callOn("pve", http.MethodPost, "/project/p1/cloud", fmt.Sprintf(`{"type":"SERVER","data":{"name":"web","flavorId":%q,"imageId":"9000","networkIds":["v1"]}}`, flavor))
	return body
}

// overQuota creates a server and reports the quota key that refuses it, "" when the quota lets it through (the create
// then fails on the fake Proxmox, which can clone nothing).
func (r *scaleRig) overQuota() string {
	r.t.Helper()
	body := r.server("s2-medium")
	if _, after, refused := strings.Cut(body, "Quota exceeded for "); refused {
		key, _, _ := strings.Cut(after, ":")
		return key
	}
	if strings.Contains(body, "Unknown image") || strings.Contains(body, "flavor") || strings.Contains(body, "network") {
		r.t.Fatalf("the server create stopped before the quota: %s", body)
	}
	return ""
}

func TestAutoscaledClusterQuota(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, pgdoc.M{"servers": 6})
	mustOK := func(what string, code int, body string) {
		t.Helper()
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", what, code, body)
		}
	}
	refused := func(what string, code int, body string, status int, text string) {
		t.Helper()
		if code != status || !strings.Contains(body, text) {
			t.Errorf("%s: %d %s, want %d %q", what, code, body, status, text)
		}
	}

	// A create counts the maximum, and starts at the minimum.
	_, _, code, body := r.make("seven", scaled("s2-medium", 1, 7))
	refused("create up to 7 at a limit of 6", code, body, http.StatusConflict, "Quota exceeded for servers: 0 in use, 7 requested, limit 6")
	_, _, code, body = r.make("sixteen", scaled("s2-medium", 1, 16))
	refused("create up to 16", code, body, http.StatusBadRequest, "A cluster holds at most 15 workers, with each autoscaled group counted at its maximum")
	_, _, code, body = r.make("zero", scaled("s2-medium", 0, 3))
	refused("create from 0", code, body, http.StatusBadRequest, `node group \"workers\": min must be 1 or more`)
	rowID, id, code, body := r.make("first", scaled("s2-medium", 1, 5))
	mustOK("create 1 to 5", code, body)
	g := kamaji.GroupPlacements(r.values(id))[0]
	if g.Count != 1 || g.Max != 5 || g.Placement["pve1"] != 1 || g.PlacementMax["pve1"] != 5 || r.values(id)["autoscaler"].(map[string]any)["enabled"] != true {
		t.Errorf("values: %+v, autoscaler %v", g, r.values(id)["autoscaler"])
	}
	if row := r.row(rowID); row["autoscale"] != true || row["min"] != 1.0 || row["max"] != 5.0 || row["count"] != 1.0 {
		t.Errorf("row: %v", row)
	}

	// Everything else of the project sees the room it may grow into: a server, and a disk of the CSI gateway.
	if key := r.overQuota(); key != "" {
		t.Errorf("5 + 1 server fit a limit of 6, refused for %s", key)
	}
	r.quota(pgdoc.M{"servers": 5})
	if key := r.overQuota(); key != "servers" {
		t.Errorf("a sixth server at a limit of 5: refused for %q, want servers", key)
	}
	// The usage page shows the same room as reserved: no worker has a server row yet.
	if code, body := r.callOn("pve", http.MethodGet, "/project/p1/quota-usage", ""); code != http.StatusOK || !strings.Contains(body, `"instances":{"used":0,"reserved":5,"limit":5}`) {
		t.Errorf("quota usage: %d %s", code, body)
	}
	none := func() (int, error) { return 0, nil }
	r.quota(pgdoc.M{"diskGb": 170})
	if err := r.h.CSIDiskQuota(ctx, "p1", "pve", 20, none); err != nil {
		t.Errorf("5 x 30 + 20 GiB fit 170: %v", err)
	}
	if err := r.h.CSIDiskQuota(ctx, "p1", "pve", 21, none); err == nil {
		t.Error("5 x 30 + 21 GiB passed a limit of 170")
	}

	// Workers that exist are part of the maximum, not on top of it.
	for i := range 3 {
		vmid, name := fmt.Sprint(100+i), fmt.Sprintf("%s-workers-pve1-%d", id, i)
		mustInsert(t, r.db, "cloudResource", pgdoc.M{"_id": "s" + vmid, "serviceId": "pve", "projectId": "p1", "type": cloud.TypeServer, "externalId": vmid,
			"data": pgdoc.M{"server": pgdoc.M{"name": name, "flavor": pgdoc.M{"vcpus": 2, "ram": 4096}}}})
		mustInsert(t, r.db, "cloudResource", pgdoc.M{"_id": "v" + vmid, "serviceId": "pve", "projectId": "p1", "type": cloud.TypeVolume, "externalId": "nvme-u2:vm-" + vmid,
			"data": pgdoc.M{"volume": pgdoc.M{"name": name, "size": 30, "bootable": true, "vmid": 100 + i}}})
	}
	r.quota(pgdoc.M{"servers": 6})
	if key := r.overQuota(); key != "" {
		t.Errorf("3 workers of 5 and a server fit 6, refused for %s", key)
	}
	r.quota(pgdoc.M{"diskGb": 170})
	if err := r.h.CSIDiskQuota(ctx, "p1", "pve", 20, none); err != nil {
		t.Errorf("3 workers of 5, 20 GiB more fit 170: %v", err)
	}

	// A sibling counts it once: 5 + 1 fit 6, 5 + 2 do not.
	r.quota(pgdoc.M{"servers": 6})
	_, _, code, body = r.make("two", `{"name":"workers","flavorId":"s2-medium","count":2,"rootVolumeGiB":30}`)
	refused("a sibling of 2", code, body, http.StatusConflict, "Quota exceeded for servers: 5 in use, 2 requested, limit 6")
	_, _, code, body = r.make("one", `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`)
	mustOK("a sibling of 1", code, body)

	// An edit that raises nothing passes at a limit below what is held already, also with a new minimum; one that raises
	// a key asks for it.
	r.quota(pgdoc.M{"servers": 2, "vcpus": 4, "ramMb": 1024, "diskGb": 10})
	code, body = r.edit(rowID, scaled("s2-medium", 1, 5))
	mustOK("an edit that changes nothing, over every limit", code, body)
	code, body = r.edit(rowID, scaled("s2-medium", 2, 4))
	mustOK("a lower maximum, over every limit", code, body)
	if row := r.row(rowID); row["min"] != 2.0 || row["max"] != 4.0 {
		t.Errorf("the row after the edit: %v, want 2 to 4 without a sync", row)
	}
	code, body = r.edit(rowID, scaled("s2-medium", 2, 5))
	refused("the maximum back to 5", code, body, http.StatusConflict, "Quota exceeded for servers")
	r.quota(pgdoc.M{"vcpus": 12}) // 4 x 2 and the sibling's 2
	code, body = r.edit(rowID, scaled("s2-big", 2, 4))
	refused("a flavor of 4 vCPU at the same maximum", code, body, http.StatusConflict, "Quota exceeded for vcpus")
	r.quota(pgdoc.M{"vcpus": 18, "servers": 1})
	code, body = r.edit(rowID, scaled("s2-big", 2, 4))
	mustOK("the same with room for its vCPUs, and no more servers asked", code, body)

	// Back to a fixed size: nothing is held beyond it, and the autoscaler stays.
	code, body = r.edit(rowID, `{"name":"workers","flavorId":"s2-medium","count":3,"rootVolumeGiB":30}`)
	mustOK("a fixed size of 3", code, body)
	if row := r.row(rowID); row["autoscale"] != nil || row["count"] != 3.0 || r.values(id)["autoscaler"].(map[string]any)["enabled"] != true {
		t.Errorf("row %v, autoscaler %v", row, r.values(id)["autoscaler"])
	}
	r.quota(pgdoc.M{"servers": 4})
	if key := r.overQuota(); key != "" {
		t.Errorf("3 workers and a server fit 4, refused for %s", key)
	}
}

// runs gives a cluster's node group workers a MachineDeployment on pve1 that asks for n machines.
func (r *scaleRig) runs(id string, n int) {
	r.kube.mds = append(r.kube.mds, map[string]any{
		"metadata": map[string]any{"name": id + "-workers-pve1", "labels": map[string]any{"cluster.x-k8s.io/cluster-name": id, "proxcloud.io/node-group": "workers"}},
		"spec":     map[string]any{"replicas": float64(n)}, "status": map[string]any{"replicas": float64(n), "readyReplicas": float64(n)}})
}

// Sizes whose sum wraps to one that passes every check are refused at once: a maximum is counted down machine by
// machine later (kamaji.LowerMax), under the provider's place lock.
func TestAutoscaleSizesThatWrap(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"servers": 10})
	const quarter = 4611686018427387904 // four of them are 1<<64, which is 0
	var groups, counts []string
	for i, most := range []int{quarter, quarter, quarter, quarter, 5} {
		groups = append(groups, fmt.Sprintf(`{"name":"group-%d","flavorId":"s2-medium","autoscale":true,"min":1,"max":%d,"rootVolumeGiB":30}`, i, most))
		counts = append(counts, fmt.Sprintf(`{"name":"group-%d","flavorId":"s2-medium","count":%d,"rootVolumeGiB":30}`, i, most))
	}
	if _, _, code, body := r.make("wraps", strings.Join(groups, ",")); code != http.StatusBadRequest || !strings.Contains(body, "A cluster holds at most 15 workers, with each autoscaled group counted at its maximum") {
		t.Errorf("create: %d %s", code, body)
	}
	if _, _, code, body := r.make("wraps", strings.Join(counts, ",")); code != http.StatusBadRequest || !strings.Contains(body, "A cluster holds at most 15 workers") {
		t.Errorf("create at a fixed size: %d %s", code, body)
	}
	rowID, _, code, body := r.make("fine", scaled("s2-medium", 1, 5))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 5: %d %s", code, body)
	}
	if code, body := r.edit(rowID, strings.Join(groups, ",")); code != http.StatusBadRequest || !strings.Contains(body, "A cluster holds at most 15 workers") {
		t.Errorf("edit: %d %s", code, body)
	}
}

// A lowered maximum removes no machine, so what runs above it stays counted until it is gone: for a sibling, for a
// server and for a larger flavor, all before any worker has a server row.
func TestAutoscaleLoweredMaximumHoldsWhatRuns(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"servers": 10})
	rowID, id, code, body := r.make("a", scaled("s2-medium", 1, 10))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 10: %d %s", code, body)
	}
	r.runs(id, 10)
	sibling := func(when string) {
		t.Helper()
		if _, _, code, body := r.make("b", scaled("s2-medium", 1, 9)); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for servers: 10 in use, 9 requested, limit 10") {
			t.Errorf("a sibling of 1 to 9 %s: %d %s", when, code, body)
		}
	}
	sibling("beside 1 to 10")
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 1)); code != http.StatusOK {
		t.Fatalf("the maximum lowered to 1: %d %s", code, body)
	}
	sibling("while 10 still run")
	if key := r.overQuota(); key != "servers" {
		t.Errorf("a server while 10 still run: refused for %q, want servers", key)
	}
	if row := r.row(rowID); row["max"] != 1.0 || row["most"] != 10.0 {
		t.Errorf("row: %v, want a maximum of 1 and 10 held", row)
	}
	// Every machine that runs is replaced by one of the larger flavor.
	r.quota(pgdoc.M{"vcpus": 39})
	if code, body := r.edit(rowID, scaled("s2-big", 1, 1)); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for vcpus") {
		t.Errorf("10 workers of 2 vCPU to 4 at a limit of 39: %d %s", code, body)
	}
	// Once they are gone, the next look at the cluster gives the room back.
	r.quota(pgdoc.M{"servers": 10})
	r.kube.mds = nil
	r.runs(id, 1)
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 1)); code != http.StatusOK {
		t.Fatalf("an edit that changes nothing: %d %s", code, body)
	}
	if row := r.row(rowID); row["most"] != nil {
		t.Errorf("row: %v, want nothing held above the maximum", row)
	}
	if _, _, code, body := r.make("b", scaled("s2-medium", 1, 9)); code != http.StatusOK {
		t.Errorf("a sibling of 1 to 9 beside 1: %d %s", code, body)
	}
}

// What an edit may raise its maximum to is judged by what the cluster holds now and not by its row, which an overlapping
// request has read before the last edit, and which a sync that began before that edit may write back.
func TestAutoscaleRaiseReadsTheLiveBounds(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"servers": 10})
	rowID, _, code, body := r.make("a", scaled("s2-medium", 1, 10))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 10: %d %s", code, body)
	}
	rows := cloud.NewRepo(r.db)
	old, err := rows.FindByID(context.Background(), rowID)
	if err != nil || old == nil {
		t.Fatal(old, err)
	}
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 1)); code != http.StatusOK {
		t.Fatalf("the maximum lowered to 1: %d %s", code, body)
	}
	if _, _, code, body := r.make("b", scaled("s2-medium", 1, 9)); code != http.StatusOK {
		t.Fatalf("a sibling of 1 to 9: %d %s", code, body)
	}
	r.set("cloudResource", rowID, pgdoc.M{"data": old.Data})
	if row := r.row(rowID); row["max"] != 10.0 {
		t.Fatalf("row: %v, want the old maximum", row)
	}
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 10)); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for servers: 9 in use") {
		t.Errorf("the maximum back to 10 beside 1 to 9: %d %s", code, body)
	}
}

// A fixed size of 1 that ArgoCD has not applied yet still has 9 machines, and a maximum set meanwhile keeps them: the
// quota is asked for all 9, whatever a sibling took in between, and whether the group autoscaled before or not.
func TestAutoscaleAfterAFixedSizeNotAppliedYet(t *testing.T) {
	fixed := func(n int) string {
		return fmt.Sprintf(`{"name":"workers","flavorId":"s2-medium","count":%d,"rootVolumeGiB":30}`, n)
	}
	for name, first := range map[string]string{"autoscaled": scaled("s2-medium", 1, 9), "fixed": fixed(9)} {
		t.Run(name, func(t *testing.T) {
			r := newScaleRig(t, pgdoc.M{"servers": 10})
			ok := func(what string, code int, body string) {
				t.Helper()
				if code != http.StatusOK {
					t.Fatalf("%s: %d %s", what, code, body)
				}
			}
			rowA, a, code, body := r.make("a", first)
			ok("create "+first, code, body)
			rowB, _, code, body := r.make("b", fixed(1))
			ok("a sibling of 1", code, body)
			r.runs(a, 9)
			if code, body := r.edit(rowB, fixed(9)); code != http.StatusConflict {
				t.Fatalf("the sibling to 9 beside 9: %d %s", code, body)
			}
			code, body = r.edit(rowA, fixed(1))
			ok("a fixed size of 1", code, body)
			code, body = r.call(http.MethodGet, "/project/p1/cloud/"+rowA, "")
			ok("a look at the cluster", code, body)
			code, body = r.edit(rowB, fixed(9))
			if name == "autoscaled" { // its autoscaler still goes by 9
				if code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for servers") {
					t.Errorf("the sibling to 9 beside a maximum of 9 that is still deployed: %d %s", code, body)
				}
				r.kube.mds = []map[string]any{r.deployed(a, "workers", 1, 1)}
				code, body = r.edit(rowB, fixed(9))
				ok("the sibling to 9 once it is applied", code, body)
				return
			}
			ok("the sibling to 9", code, body)
			if code, body := r.edit(rowA, scaled("s2-medium", 1, 1)); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for servers: 9 in use, 9 requested, limit 10") {
				t.Errorf("1 to 1 while 9 still run: %d %s", code, body)
			}
			if g := kamaji.GroupPlacements(r.values(a))[0]; g.Autoscale || g.Most() != 1 {
				t.Errorf("a refused edit changed the values: %+v", g)
			}
			// Once ArgoCD has applied the fixed size there is one, and one is asked for.
			r.kube.mds = nil
			r.runs(a, 1)
			code, body = r.edit(rowA, scaled("s2-medium", 1, 1))
			ok("1 to 1 while 1 runs", code, body)
		})
	}
}

// The addresses of a cluster are counted with what a lowered maximum keeps running.
func TestAutoscaleLoweredMaximumHoldsItsAddresses(t *testing.T) {
	r := newScaleRig(t, nil)
	rowID, id, code, body := r.make("a", scaled("s2-medium", 1, 15))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 15: %d %s", code, body)
	}
	r.runs(id, 15)
	extra := func(n int, autoscale string) string {
		return scaled("s2-medium", 1, 1) + fmt.Sprintf(`,{"name":"extra","flavorId":"s2-medium","count":%d,"rootVolumeGiB":30%s}`, n, autoscale)
	}
	refused := func(what, group, workers string) {
		t.Helper()
		if code, body := r.edit(rowID, group); code != http.StatusBadRequest || !strings.Contains(body, "A cluster holds at most 15 workers, and this change would make it up to "+workers+":") {
			t.Errorf("%s: %d %s", what, code, body)
		}
	}
	refused("14 more that autoscale", extra(14, `,"autoscale":true,"min":14,"max":14`), "29")
	refused("14 more", extra(14, ""), "29")
	if g := kamaji.GroupPlacements(r.values(id)); len(g) != 1 || g[0].Max != 15 {
		t.Errorf("a refused edit changed the values: %+v", g)
	}
	for range 2 { // the second adds nothing either
		if code, body := r.edit(rowID, scaled("s2-medium", 1, 1)); code != http.StatusOK {
			t.Fatalf("the maximum lowered alone: %d %s", code, body)
		}
	}
	refused("one more afterwards", extra(1, ""), "16")
	r.kube.mds = nil
	r.runs(id, 4)
	if code, body := r.edit(rowID, extra(11, "")); code != http.StatusOK {
		t.Errorf("11 more beside the 4 that are left: %d %s", code, body)
	}
}

// Who can turn autoscaling on: the cluster's own chart decides for an edit, the provider's pin for a create.
func TestAutoscaleNeedsItsChart(t *testing.T) {
	r := newScaleRig(t, nil)
	r.pin("0.1.21")
	const operator = "Autoscaling needs a newer platform version than this provider offers. Contact the operator."
	if _, _, code, body := r.make("new", scaled("s2-medium", 1, 3)); code != http.StatusConflict || !strings.Contains(body, operator) {
		t.Errorf("create under 0.1.21: %d %s", code, body)
	}
	rowID, id, code, body := r.make("old", `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`)
	if code != http.StatusOK {
		t.Fatalf("a fixed cluster under 0.1.21: %d %s", code, body)
	}
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 3)); code != http.StatusConflict || !strings.Contains(body, operator) {
		t.Errorf("edit under a provider on 0.1.21: %d %s", code, body)
	}
	r.pin(kamaji.AutoscaleChartVersion)
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 3)); code != http.StatusConflict || !strings.Contains(body, "Apply the platform update on the cluster page, then turn it on.") {
		t.Errorf("edit of a cluster on 0.1.21: %d %s", code, body)
	}
	if v := r.values(id); v["autoscaler"] != nil || kamaji.GroupPlacements(v)[0].Autoscale {
		t.Errorf("a refused edit changed the values: %v", v["nodeGroups"])
	}
	if code, body := r.call(http.MethodPost, "/project/p1/cloud/"+rowID+"/action", `{"action":"APPLY_PLATFORM_UPDATE","data":{}}`); code != http.StatusOK {
		t.Fatalf("platform update: %d %s", code, body)
	}
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 3)); code != http.StatusOK {
		t.Errorf("edit after the platform update: %d %s", code, body)
	}
}

// The room up to a raised maximum is the cluster's from the check of the edit on: a server created before the values are
// written, or read off a row that an older sync wrote back, or while the group's flavor is gone from the catalog, does
// not get it. While the management cluster does not answer, no server is made and the row stands in for a volume.
func TestAutoscaleRaiseIsHeldAgainstServers(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, pgdoc.M{"servers": 10})
	rowID, _, code, body := r.make("a", scaled("s2-big", 1, 1))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 1: %d %s", code, body)
	}
	old, err := cloud.NewRepo(r.db).FindByID(ctx, rowID)
	if err != nil || old == nil {
		t.Fatal(old, err)
	}
	between := make(chan string, 1) // it waits for the edit, which holds the place lock
	r.kube.before = func() { go func() { between <- r.overQuota() }(); time.Sleep(200 * time.Millisecond) }
	if code, body := r.edit(rowID, scaled("s2-big", 1, 10)); code != http.StatusOK {
		t.Fatalf("raise to 10: %d %s", code, body)
	}
	if key := <-between; key != "servers" {
		t.Errorf("a server between the check of the edit and its write: refused for %q, want servers", key)
	}
	// An edit that is refused holds nothing either.
	r.quota(pgdoc.M{"servers": 12})
	if code, body := r.edit(rowID, scaled("s2-big", 1, 13)); code != http.StatusConflict {
		t.Errorf("raise over the limit: %d %s", code, body)
	}
	if key := r.overQuota(); key != "" {
		t.Errorf("after a refused edit: refused for %s", key)
	}
	// The edit gives its hold back: the values have it now, and it is not counted twice.
	r.quota(pgdoc.M{"servers": 11})
	if key := r.overQuota(); key != "" {
		t.Errorf("10 held and a server fit 11, refused for %s", key)
	}
	r.quota(pgdoc.M{"servers": 10})
	r.set("cloudResource", rowID, pgdoc.M{"data": old.Data})
	if row := r.row(rowID); row["max"] != 1.0 {
		t.Fatalf("row: %v, want the old maximum", row)
	}
	if key := r.overQuota(); key != "servers" {
		t.Errorf("a server beside a row older than the edit: refused for %q, want servers", key)
	}
	if n, err := r.db.C("flavor").DeleteMany(ctx, pgdoc.M{"slug": "s2-big"}); err != nil || n != 1 {
		t.Fatalf("delete the flavor: %d, %v", n, err)
	}
	if key := r.overQuota(); key != "servers" {
		t.Errorf("a server beside a group whose flavor is gone: refused for %q, want servers", key)
	}
	if err := pveflavor.New(r.db).Save(ctx, &pveflavor.Flavor{Slug: "s2-big", VCPUs: 4, RAMMb: 4096, DiskGb: 30, Active: true}); err != nil {
		t.Fatal(err)
	}
	r.kube.mu.Lock()
	r.kube.listErr = fmt.Errorf("the management cluster is away")
	r.kube.mu.Unlock()
	if body := r.server("s2-big"); !strings.Contains(body, "Free capacity cannot be checked right now") {
		t.Errorf("a server while nothing can be read: %s", body)
	}
	r.quota(pgdoc.M{"diskGb": 30})
	if err := r.h.CSIDiskQuota(ctx, "p1", "pve", 1, func() (int, error) { return 0, nil }); err == nil || !strings.Contains(err.Error(), "30 in use") {
		t.Errorf("a volume beside the row's maximum of 1 while nothing can be read: %v", err)
	}
}

// The maximum of a cluster is held on the hosts too: a server, which no quota stops here, does not get the memory its
// autoscaler was promised, and gets none that nobody can account for.
func TestAutoscaledMaximumIsHeldOnTheHosts(t *testing.T) {
	r := newScaleRig(t, nil) // one host of 256 GiB
	if err := pveflavor.New(r.db).Save(context.Background(), &pveflavor.Flavor{Slug: "s2-huge", VCPUs: 4, RAMMb: 80 << 10, DiskGb: 30, Active: true}); err != nil {
		t.Fatal(err)
	}
	const full = "No capacity available for this flavor"
	if body := r.server("s2-huge"); strings.Contains(body, full) {
		t.Fatalf("a server on the empty host: %s", body)
	}
	rowID, _, code, body := r.make("a", scaled("s2-huge", 1, 3))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 3: %d %s", code, body)
	}
	if body := r.server("s2-huge"); !strings.Contains(body, full) {
		t.Errorf("a server of 80 GiB beside 3 x 80 held of 256: %s", body)
	}
	if body := r.server("s2-medium"); strings.Contains(body, full) {
		t.Errorf("a server of 4 GiB in the 16 left: %s", body)
	}
	if _, _, code, body := r.make("b", scaled("s2-huge", 1, 2)); code != http.StatusConflict || !strings.Contains(body, "only 0 of 1 new workers fit") {
		t.Errorf("a second cluster: %d %s", code, body)
	}
	if code, body := r.edit(rowID, scaled("s2-huge", 1, 4)); code != http.StatusConflict || !strings.Contains(body, "only 0 of 1 new workers fit for its maximum of 4") {
		t.Errorf("a maximum the host cannot hold: %d %s", code, body)
	}
	r.kube.mu.Lock()
	r.kube.listErr = fmt.Errorf("the management cluster is away")
	r.kube.mu.Unlock()
	if body := r.server("s2-medium"); !strings.Contains(body, "Free capacity cannot be checked right now") {
		t.Errorf("a server while what is held cannot be read: %s", body)
	}
	r.kube.mu.Lock()
	r.kube.listErr = nil
	r.kube.mu.Unlock()
	if code, body := r.edit(rowID, scaled("s2-huge", 1, 1)); code != http.StatusOK {
		t.Fatalf("the maximum lowered to 1: %d %s", code, body)
	}
	if body := r.server("s2-huge"); strings.Contains(body, full) {
		t.Errorf("a server in the room given back: %s", body)
	}
}

// secondProvider gives the project another Kubernetes provider, k8s2, whose workers run on the same Proxmox.
func (r *scaleRig) secondProvider() {
	r.t.Helper()
	mustInsert(r.t, r.db, "externalService", pgdoc.M{"_id": "k8s2", "name": "k8s2", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": pgdoc.M{
		"provider": "kamaji", "region": "r1", "argocd": pgdoc.M{"chartVersion": kamaji.AutoscaleChartVersion}, "cluster": pgdoc.M{"versions": pgdoc.M{"1.35.10": "pve1=9200"}}}})
	r.set("project", "p1", pgdoc.M{"services": []any{
		pgdoc.M{"serviceId": "pve", "provider": "proxmox", "region": "r1", "pool": "pc-p1"},
		pgdoc.M{"serviceId": "k8s", "provider": "kamaji", "region": "r1"}, pgdoc.M{"serviceId": "k8s2", "provider": "kamaji", "region": "r1"}}})
}

// makeOn is make on another Kubernetes provider.
func (r *scaleRig) makeOn(service, name, group string) (int, string) {
	r.t.Helper()
	return r.callOn(service, http.MethodPost, "/project/p1/cloud", fmt.Sprintf(
		`{"type":"KUBERNETES_CLUSTER","data":{"name":%q,"version":"1.35.10","ha":false,"nodeGroups":[%s],"networkId":"v1"}}`, name, group))
}

// The maximum of a cluster counts for a cluster on another Kubernetes provider over the same Proxmox: in the project's
// quota, and on the hosts for every project.
func TestAutoscaledClusterOnAnotherProviderCounts(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"servers": 5})
	r.secondProvider()
	if _, _, code, body := r.make("a", scaled("s2-medium", 1, 5)); code != http.StatusOK {
		t.Fatalf("create 1 to 5: %d %s", code, body)
	}
	if code, body := r.makeOn("k8s2", "b", scaled("s2-medium", 1, 4)); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for servers: 5 in use, 4 requested, limit 5") {
		t.Errorf("1 to 4 on the other provider: %d %s", code, body)
	}
	r.quota(pgdoc.M{"servers": 100})
	if err := pveflavor.New(r.db).Save(context.Background(), &pveflavor.Flavor{Slug: "s2-host", VCPUs: 2, RAMMb: 60 << 10, DiskGb: 30, Active: true}); err != nil {
		t.Fatal(err)
	}
	// 256 GiB: the 20 GiB of the first cluster and three of 60 leave no room for a fourth.
	if _, _, code, body := r.make("c", scaled("s2-host", 1, 3)); code != http.StatusOK {
		t.Fatalf("create 1 to 3 of 60 GiB: %d %s", code, body)
	}
	if code, body := r.makeOn("k8s2", "d", scaled("s2-host", 1, 1)); code != http.StatusConflict || !strings.Contains(body, "only 0 of 1 new workers fit") {
		t.Errorf("one more on the other provider: %d %s", code, body)
	}
}

// An operator makes a flavor larger under the same name: the next edit writes the new size, and asks for the difference.
func TestAutoscaleQuotaOfAFlavorThatGrew(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"ramMb": 8192})
	rowID, _, code, body := r.make("a", scaled("s2-medium", 1, 2))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 2 of 4 GiB: %d %s", code, body)
	}
	if err := pveflavor.New(r.db).Save(context.Background(), &pveflavor.Flavor{Slug: "s2-medium", VCPUs: 2, RAMMb: 8192, DiskGb: 30, Active: true}); err != nil {
		t.Fatal(err)
	}
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 2)); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for ramMb") {
		t.Errorf("the same group at 8 GiB a node: %d %s", code, body)
	}
	r.quota(pgdoc.M{"ramMb": 16384})
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 2)); code != http.StatusOK {
		t.Errorf("with room for it: %d %s", code, body)
	}
}

// The disk an edit asks for is held against the volumes of the project's clusters until its values are written, and a
// volume counts for an edit from its row in the gateway's registry on, before any sync.
func TestAutoscaleRaiseIsHeldAgainstVolumes(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, pgdoc.M{"diskGb": 90})
	reg := csigw.NewStore(r.db)
	r.h.SetCSIGateway(&project.CSIGateway{Reg: reg})
	rowID, id, code, body := r.make("a", scaled("s2-medium", 1, 1))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 1: %d %s", code, body)
	}
	volume := func(gib int) error { // as the gateway makes one: check and row in one transaction
		return reg.Locked(ctx, "csigw-quota:pve/p1", func(ctx context.Context) error {
			if err := r.h.CSIDiskQuota(ctx, "p1", "pve", gib, func() (int, error) {
				n, err := reg.ProjectBytes(ctx, "p1", "pve")
				return int(n >> 30), err
			}); err != nil {
				return err
			}
			return reg.InsertVolume(ctx, &csigw.Volume{ID: fmt.Sprintf("v%d", gib), ClusterID: id, ProjectID: "p1", ComputeServiceID: "pve", Storage: "nvme-u2", SizeBytes: int64(gib) << 30, State: csigw.StateReady})
		})
	}
	between := fmt.Errorf("not run")
	r.kube.before = func() { between = volume(30) }
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 3)); code != http.StatusOK {
		t.Fatalf("raise to 3: %d %s", code, body)
	}
	if between == nil || !strings.Contains(between.Error(), "Quota exceeded for diskGb") {
		t.Errorf("30 GiB between the check of the edit and its write, with 90 of 90 taken: %v", between)
	}
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 1)); code != http.StatusOK {
		t.Fatalf("back to 1: %d %s", code, body)
	}
	if err := volume(31); err != nil {
		t.Fatalf("31 GiB beside 30: %v", err)
	}
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 2)); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for diskGb: 31 in use") {
		t.Errorf("30 more beside a volume that no sync has seen: %d %s", code, body)
	}
}

// A create whose client leaves still writes its row, which everybody else finds the cluster by.
func TestAutoscaledClusterCreateWhoseClientLeaves(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, pgdoc.M{"servers": 5})
	gone, leave := context.WithCancel(ctx)
	between := "not run"
	r.kube.before = func() { leave(); between = r.overQuota() }
	if _, _, code, body := r.makeWith(gone, "a", scaled("s2-medium", 1, 5)); code != http.StatusOK {
		t.Fatalf("a create whose client leaves: %d %s", code, body)
	}
	if between != "servers" {
		t.Errorf("a server between the check of the create and its Application: refused for %q, want servers", between)
	}
	if key := r.overQuota(); key != "servers" {
		t.Errorf("a server beside its maximum of 5 of 5: refused for %q, want servers", key)
	}
}

// One whose row cannot be written leaves no cluster behind: nobody would count it.
func TestAutoscaledClusterCreateWithoutARow(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, nil)
	if _, err := r.db.Pool.Exec(ctx, `ALTER TABLE "cloudResource" ADD CONSTRAINT no_cluster CHECK (doc->>'type' <> 'KUBERNETES_CLUSTER')`); err != nil {
		t.Fatal(err)
	}
	if _, _, code, body := r.make("a", scaled("s2-medium", 1, 5)); code == http.StatusOK || len(r.kube.apps) != 0 {
		t.Errorf("a cluster without a row: %d %s, %d left", code, body, len(r.kube.apps))
	}
}

// A create reads its provider under the place lock: what a platform run wrote on it before the lock was free is in the
// cluster.
func TestClusterCreateReadsItsProviderUnderThePlaceLock(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, nil)
	release, ok, err := r.h.PlaceLock(ctx, "pve")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	type answer struct {
		id, body string
		code     int
	}
	made := make(chan answer)
	go func() {
		_, id, code, body := r.make("a", scaled("s2-medium", 1, 5))
		made <- answer{id, body, code}
	}()
	select {
	case a := <-made:
		t.Fatalf("a create went past the lock: %d %s", a.code, a.body)
	case <-time.After(time.Second):
	}
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.controlPlaneRequests": true})
	release()
	a := <-made
	if a.code != http.StatusOK {
		t.Fatalf("create: %d %s", a.code, a.body)
	}
	if cp, _ := r.values(a.id)["kamajiControlPlane"].(map[string]any); cp["resources"] == nil {
		t.Errorf("a create that waited for the lock came without the control plane's requests: %v", cp)
	}
}

// One placement at a time on a Proxmox provider: a server create waits for the lock, reads what a platform run holds
// after it has it, and a server that is placed and not built yet counts for the next cluster.
func TestServerPlacementIsSerialized(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, nil)
	release, ok, err := r.h.PlaceLock(ctx, "pve")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	mustInsert(t, r.db, "cloudResource", pgdoc.M{"_id": "s500", "serviceId": "pve", "projectId": "p1", "type": cloud.TypeServer, "externalId": "500", "data": pgdoc.M{"server": pgdoc.M{"name": "db"}}})
	done, protected := make(chan string, 1), make(chan string, 1)
	go func() { done <- r.server("s2-medium") }()
	go func() {
		_, body := r.callOn("pve", http.MethodPost, "/project/p1/cloud/s500/action", `{"action":"ENABLE_PROTECTION","data":{}}`)
		protected <- body
	}()
	select {
	case body := <-done:
		t.Fatalf("a server was placed while another placement ran: %s", body)
	case body := <-protected:
		t.Fatalf("a protected server got its second node while another placement ran: %s", body)
	case <-time.After(time.Second):
	}
	r.set("externalService", "pve", pgdoc.M{"config.reservedPlatformMemory": pgdoc.M{"pve1": 255 << 10}})
	release()
	if body := <-done; !strings.Contains(body, "No capacity available for this flavor") {
		t.Errorf("a server beside the memory a run held meanwhile: %s", body)
	}
	<-protected
	r.set("externalService", "pve", pgdoc.M{"config.reservedPlatformMemory": pgdoc.M{}})
	// Placed for another project, its build has not begun.
	mustInsert(t, r.db, "pveQuotaReservation", pgdoc.M{"_id": "r1", "serviceId": "pve", "projectId": "p2", "servers": 1, "vcpus": 2, "ramMb": 250 << 10,
		"node": "pve1", "createdAt": time.Now().UTC(), "expiresAt": time.Now().UTC().Add(time.Hour)})
	if _, _, code, body := r.make("a", scaled("s2-medium", 1, 3)); code != http.StatusConflict || !strings.Contains(body, "only 0 of 2 new workers fit for its maximum of 3") {
		t.Errorf("a cluster up to 12 GiB beside a server of 250 of 256: %d %s", code, body)
	}
	pending, err := r.h.PendingVMs(ctx, &externalservice.ExternalService{ID: "pve"})
	if err != nil {
		t.Fatal(err)
	}
	if held := pending(nil); len(held) != 1 || held[0].Node != "pve1" || held[0].MaxMem != 250<<30 {
		t.Errorf("what the platform's capacity check and a protected server's second node read: %v", held)
	}
}

// placed is the reservation of a server of gib that is placed on pve1 and not built.
func (r *scaleRig) placed(gib int) {
	r.t.Helper()
	mustInsert(r.t, r.db, "pveQuotaReservation", pgdoc.M{"_id": "r1", "serviceId": "pve", "projectId": "p2", "servers": 1, "vcpus": 2, "ramMb": gib << 10,
		"node": "pve1", "createdAt": time.Now().UTC(), "expiresAt": time.Now().UTC().Add(time.Hour)})
}

// A server that is placed and not built takes nothing of what the host reports as used: it counts on top of that, also
// where the host's memory is used by VMs the portal does not see. 256 GiB, 240 used by those, 14 placed: 2 are left.
func TestPlacedServerCountsBesideWhatTheHostUses(t *testing.T) {
	r := newScaleRig(t, nil)
	r.usedGiB = 240
	if body := r.server("s2-medium"); strings.Contains(body, "No capacity available") {
		t.Fatalf("a server of 4 GiB in 16: %s", body)
	}
	r.placed(14)
	if body := r.server("s2-medium"); !strings.Contains(body, "No capacity available for this flavor") {
		t.Errorf("a server of 4 GiB in the 2 that are left: %s", body)
	}
	if _, _, code, body := r.make("a", scaled("s2-medium", 1, 1)); code != http.StatusConflict || !strings.Contains(body, "only 0 of 1 new workers fit") {
		t.Errorf("a cluster in the 2 GiB that are left: %d %s", code, body)
	}
}

// A build that ends while a placement reads: its VM came after the list of VMs, and its reservation goes before anything
// else is read. The placement must have seen one of the two.
func TestPlacementSeesABuildThatEnds(t *testing.T) {
	r := newScaleRig(t, nil)
	ends := func() {
		if _, err := r.db.C("pveQuotaReservation").DeleteByID(context.Background(), "r1"); err != nil {
			t.Error(err)
		}
	}
	r.placed(254)
	r.onVMs = ends
	if body := r.server("s2-medium"); !strings.Contains(body, "No capacity available for this flavor") {
		t.Errorf("a server beside 254 of 256 GiB: %s", body)
	}
	r.placed(254)
	r.onVMs = ends
	if _, _, code, body := r.make("a", scaled("s2-medium", 1, 1)); code != http.StatusConflict || !strings.Contains(body, "only 0 of 1 new workers fit") {
		t.Errorf("a cluster beside 254 of 256 GiB: %d %s", code, body)
	}
}

// Where no node group was ever set to autoscale, a server create asks no management cluster: one that hangs would hold the
// place lock for each create in turn, and refuse the servers of customers who have no cluster.
func TestServerCreatesDoNotWaitForAManagementCluster(t *testing.T) {
	r := newScaleRig(t, pgdoc.M{"servers": 100})
	rowID, _, code, body := r.make("a", `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`)
	if code != http.StatusOK {
		t.Fatalf("a fixed cluster: %d %s", code, body)
	}
	old, err := cloud.NewRepo(r.db).FindByID(context.Background(), rowID)
	if err != nil {
		t.Fatal(err)
	}
	r.kube.hang.Store(true)
	asked, start := r.kube.asked.Load(), time.Now()
	var creates sync.WaitGroup
	for range 8 {
		creates.Go(func() {
			if body := r.server("s2-medium"); strings.Contains(body, "Another change is being placed") || strings.Contains(body, "cannot be checked") {
				t.Errorf("refused: %s", body)
			}
		})
	}
	creates.Wait()
	if n := r.kube.asked.Load() - asked; n != 0 || time.Since(start) > 8*time.Second {
		t.Errorf("8 creates took %v and asked the management cluster %d times", time.Since(start), n)
	}
	r.kube.hang.Store(false)
	reads := func(what string, want bool) {
		t.Helper()
		asked := r.kube.asked.Load()
		if r.server("s2-medium"); (r.kube.asked.Load() > asked) != want {
			t.Errorf("%s: the management cluster is asked: %v, want %v", what, !want, want)
		}
	}
	// A refused edit changes nothing of that, and the first group that autoscales does, also where a sync that began before
	// the edit writes the old row back.
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 16)); code != http.StatusBadRequest {
		t.Fatalf("up to 16: %d %s", code, body)
	}
	reads("after a refused edit", false)
	if code, body := r.edit(rowID, scaled("s2-medium", 1, 3)); code != http.StatusOK {
		t.Fatalf("1 to 3: %d %s", code, body)
	}
	r.set("cloudResource", rowID, pgdoc.M{"data": old.Data})
	reads("beside an older row", true)
	r.set("cloudResource", rowID, pgdoc.M{"projectId": "p2"})
	if _, err := r.db.C("kamajiAutoscale").DeleteMany(context.Background(), pgdoc.M{}); err != nil {
		t.Fatal(err)
	}
	reads("without a record", false)
	if _, _, code, body := r.make("b", scaled("s2-medium", 1, 3)); code != http.StatusOK {
		t.Fatalf("a cluster that autoscales: %d %s", code, body)
	}
	if n, err := r.db.C("kamajiAutoscale").Count(context.Background(), pgdoc.M{"_id": "k8s"}); n != 1 {
		t.Errorf("a create left %d records, %v", n, err)
	}
}

// deployed is the MachineDeployment of the cluster's group workers on pve1 as ArgoCD has it: runs machines, and most at
// most by its autoscaler's limits.
func (r *scaleRig) deployed(id, group string, runs, most int) map[string]any {
	return map[string]any{"spec": map[string]any{"replicas": float64(runs)}, "metadata": map[string]any{"name": id + "-" + group + "-pve1",
		"labels":      map[string]any{"cluster.x-k8s.io/cluster-name": id, "proxcloud.io/node-group": group},
		"annotations": map[string]any{"cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size": fmt.Sprint(most)}}}
}

// A lower maximum, a fixed size and a removed group give the project's quota back when ArgoCD has applied them: until then
// the autoscaler goes by the limits on its objects.
func TestAutoscaleQuotaWaitsForTheDeployedLimits(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, pgdoc.M{"servers": 3, "diskGb": 90})
	rowID, id, code, body := r.make("a", scaled("s2-medium", 1, 3))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 3: %d %s", code, body)
	}
	volume := func() error { return r.h.CSIDiskQuota(ctx, "p1", "pve", 30, func() (int, error) { return 0, nil }) }
	for name, to := range map[string]string{"a lower maximum": scaled("s2-medium", 1, 1), "a fixed size": `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`} {
		r.kube.mds = []map[string]any{r.deployed(id, "workers", 1, 3)}
		if code, body := r.edit(rowID, to); code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, code, body)
		}
		if key := r.overQuota(); key != "servers" {
			t.Errorf("%s that is not applied: a server is refused for %q, want servers", name, key)
		}
		if err := volume(); err == nil || !strings.Contains(err.Error(), "Quota exceeded for diskGb") {
			t.Errorf("%s that is not applied: a volume: %v", name, err)
		}
		if _, _, code, body := r.make("b", scaled("s2-medium", 1, 1)); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for servers") {
			t.Errorf("%s that is not applied: another cluster: %d %s", name, code, body)
		}
		// Nor does the cluster itself get it for another group, but back for the same one.
		two := to + `,{"name":"more","flavorId":"s2-medium","count":2,"rootVolumeGiB":30}`
		if code, body := r.edit(rowID, two); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for servers") {
			t.Errorf("%s that is not applied: another group: %d %s", name, code, body)
		}
		if code, body := r.edit(rowID, scaled("s2-medium", 1, 3)); code != http.StatusOK {
			t.Errorf("%s taken back: %d %s", name, code, body)
		}
		if code, body := r.edit(rowID, to); code != http.StatusOK {
			t.Fatalf("%s again: %d %s", name, code, body)
		}
		r.kube.mds = []map[string]any{r.deployed(id, "workers", 1, 1)}
		if key := r.overQuota(); key != "" {
			t.Errorf("%s, applied: a server is refused for %s", name, key)
		}
		if err := volume(); err != nil {
			t.Errorf("%s, applied: a volume: %v", name, err)
		}
	}
	// A group that left the values while its object is still there.
	r.kube.mds = []map[string]any{r.deployed(id, "workers", 1, 1), r.deployed(id, "burst", 0, 2)}
	if key := r.overQuota(); key != "servers" {
		t.Errorf("a removed group whose object is still there: a server is refused for %q, want servers", key)
	}
}

// A new cluster gives its hold back once its row is there. A check that reads while that happens finds one of the two.
func TestQuotaSeesAClusterThatIsJustMade(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, pgdoc.M{"diskGb": 150})
	volume := func() string {
		if err := r.h.CSIDiskQuota(ctx, "p1", "pve", 30, func() (int, error) { return 0, nil }); err != nil {
			return err.Error()
		}
		return "nothing"
	}
	const want = "Quota exceeded for diskGb: 150 in use"
	rowID, _, code, body := r.make("a", scaled("s2-medium", 1, 5))
	if code != http.StatusOK {
		t.Fatalf("create 1 to 5: %d %s", code, body)
	}
	if got := volume(); !strings.Contains(got, want) {
		t.Fatalf("a volume beside 150 of 150: refused for %s", got)
	}
	// Back to the moment before the row: the Application is there, and the create still holds what it asks for.
	var doc string
	if err := r.db.Pool.QueryRow(ctx, `DELETE FROM "cloudResource" WHERE id=$1 RETURNING doc::text`, rowID).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, r.db, "pveQuotaReservation", pgdoc.M{"_id": "hold", "serviceId": "pve", "projectId": "p1", "diskGb": 150, "createdAt": time.Now().UTC(), "expiresAt": time.Now().UTC().Add(time.Hour)})
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `LOCK TABLE "pveQuotaReservation" IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	refused := make(chan string, 1)
	go func() { refused <- volume() }()
	for waits := 0; waits == 0; time.Sleep(20 * time.Millisecond) {
		if err := r.db.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE '%pveQuotaReservation%'`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
	}
	for _, sql := range []string{`INSERT INTO "cloudResource" (id, doc) VALUES ('` + rowID + `', $1::jsonb)`, `DELETE FROM "pveQuotaReservation" WHERE id='hold' AND $1::text IS NOT NULL`} {
		if _, err := tx.Exec(ctx, sql, doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-refused; !strings.Contains(got, want) {
		t.Errorf("a volume while the cluster gets its row: refused for %s, want %s", got, want)
	}
}

// An edit and an upgrade read what a platform run holds on the provider once they have the place lock.
func TestClusterEditsReadTheProviderUnderThePlaceLock(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, nil)
	r.pve2 = true
	r.set("externalService", "k8s", pgdoc.M{"config.cluster.versions": pgdoc.M{"1.35.10": "pve1=9200", "1.36.8": "pve2=9201"}})
	rowID, _, code, body := r.make("a", scaled("s2-medium", 1, 1))
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	for name, call := range map[string]func() (int, string){
		"an edit": func() (int, string) { return r.edit(rowID, scaled("s2-medium", 1, 3)) },
		// The new version's image is on the other node, so its machine is placed there.
		"an upgrade": func() (int, string) {
			return r.call(http.MethodPost, "/project/p1/cloud/"+rowID+"/action", `{"action":"UPGRADE","data":{"version":"1.36.8"}}`)
		},
	} {
		release, ok, err := r.h.PlaceLock(ctx, "pve")
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		type answer struct {
			code int
			body string
		}
		done := make(chan answer, 1)
		go func() { code, body := call(); done <- answer{code, body} }()
		time.Sleep(500 * time.Millisecond)
		r.set("externalService", "pve", pgdoc.M{"config.reservedPlatformMemory": pgdoc.M{"pve1": 255 << 10, "pve2": 255 << 10}})
		release()
		if a := <-done; a.code != http.StatusConflict || !strings.Contains(a.body, "only 0 of ") {
			t.Errorf("%s beside the memory a run held meanwhile: %d %s", name, a.code, a.body)
		}
		r.set("externalService", "pve", pgdoc.M{"config.reservedPlatformMemory": pgdoc.M{}})
	}
}

// worker is the synced row of one worker of the cluster's group workers.
func (r *scaleRig) worker(id string, vcpus int) {
	r.t.Helper()
	mustInsert(r.t, r.db, "cloudResource", pgdoc.M{"serviceId": "pve", "projectId": "p1", "type": cloud.TypeServer, "externalId": "100",
		"data": pgdoc.M{"server": pgdoc.M{"name": id + "-workers-pve1-x-y", "flavor": pgdoc.M{"vcpus": vcpus, "ram": 4096}}}})
}

// The second edit of a cluster cannot spend what its first one took back before ArgoCD has applied it: not in number while
// more run than have a row, and not in the size of the machines.
func TestAutoscaleSecondEditWaitsForTheFirst(t *testing.T) {
	const more = `,{"name":"more","flavorId":"s2-medium","count":2,"rootVolumeGiB":30}`
	for _, c := range []struct {
		name, key, flavor, to string
		quota, vcpus, runs    int
		applied               func(r *scaleRig, id string) map[string]any
	}{
		{"back to one", "servers", "s2-medium", `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`, 3, 2, 3,
			func(r *scaleRig, id string) map[string]any { return r.deployed(id, "workers", 1, 1) }},
		{"half the vCPUs", "vcpus", "s2-big", scaled("s2-medium", 1, 3), 12, 4, 1,
			func(r *scaleRig, id string) map[string]any { return r.cores(r.deployed(id, "workers", 1, 3), 2) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newScaleRig(t, pgdoc.M{c.key: c.quota})
			rowID, id, code, body := r.make("a", scaled(c.flavor, 1, 3))
			if code != http.StatusOK {
				t.Fatalf("create 1 to 3: %d %s", code, body)
			}
			r.worker(id, c.vcpus)
			r.kube.mds = []map[string]any{r.cores(r.deployed(id, "workers", c.runs, 3), c.vcpus)}
			if code, body := r.edit(rowID, c.to); code != http.StatusOK {
				t.Fatalf("the first edit: %d %s", code, body)
			}
			if code, body := r.edit(rowID, c.to+more); code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for "+c.key) {
				t.Errorf("two more before it is applied: %d %s", code, body)
			}
			r.quota(pgdoc.M{c.key: 1})
			if code, body := r.edit(rowID, c.to); code != http.StatusOK {
				t.Errorf("an edit that changes nothing, over the limit: %d %s", code, body)
			}
			r.quota(pgdoc.M{c.key: c.quota})
			r.kube.mds = []map[string]any{c.applied(r, id)}
			if code, body := r.edit(rowID, c.to+more); code != http.StatusOK {
				t.Errorf("two more once it is applied: %d %s", code, body)
			}
		})
	}
}

// cores makes the machines of a MachineDeployment n vCPUs large.
func (r *scaleRig) cores(md map[string]any, n int) map[string]any {
	md["metadata"].(map[string]any)["annotations"].(map[string]any)["capacity.cluster-autoscaler.kubernetes.io/cpu"] = fmt.Sprint(n)
	return md
}

// A management cluster that does not answer gives nobody the room of an autoscaler, also where no row says that one runs:
// after a switch back to a fixed size that ArgoCD has not applied, and beside a row from before autoscaling was turned on.
func TestAutoscaledMaximumIsHeldWhileItsRowIsFixed(t *testing.T) {
	r := newScaleRig(t, nil)
	if err := pveflavor.New(r.db).Save(context.Background(), &pveflavor.Flavor{Slug: "s2-huge", VCPUs: 4, RAMMb: 80 << 10, DiskGb: 30, Active: true}); err != nil {
		t.Fatal(err)
	}
	const fixed = `{"name":"workers","flavorId":"s2-huge","count":1,"rootVolumeGiB":30}`
	rowID, id, code, body := r.make("a", fixed)
	if code != http.StatusOK {
		t.Fatalf("a fixed cluster: %d %s", code, body)
	}
	old, err := cloud.NewRepo(r.db).FindByID(context.Background(), rowID)
	if err != nil {
		t.Fatal(err)
	}
	away := func(err error) {
		r.kube.mu.Lock()
		defer r.kube.mu.Unlock()
		r.kube.listErr = err
	}
	held := func(when string) {
		t.Helper()
		if body := r.server("s2-huge"); !strings.Contains(body, "No capacity available for this flavor") {
			t.Errorf("%s: a server of 80 GiB beside 3 x 80 of 256: %s", when, body)
		}
		away(fmt.Errorf("the management cluster is away"))
		defer away(nil)
		if body := r.server("s2-huge"); !strings.Contains(body, "Free capacity cannot be checked right now") {
			t.Errorf("%s, while the management cluster is away: %s", when, body)
		}
	}
	if code, body := r.edit(rowID, scaled("s2-huge", 1, 3)); code != http.StatusOK {
		t.Fatalf("1 to 3: %d %s", code, body)
	}
	r.kube.mds = []map[string]any{r.deployed(id, "workers", 1, 3)}
	r.set("cloudResource", rowID, pgdoc.M{"data": old.Data})
	held("beside an older row")
	if code, body := r.edit(rowID, fixed); code != http.StatusOK {
		t.Fatalf("back to a fixed size: %d %s", code, body)
	}
	if row := r.row(rowID); row["autoscale"] != nil {
		t.Fatalf("row: %v", row)
	}
	held("a fixed size that is not applied")
}

// The first check of a process on a site that never autoscaled runs in a transaction, where a read of a table that is not
// there fails for good: the table is made before.
func TestQuotaChecksMakeTheAutoscaleTable(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, pgdoc.M{"servers": 5, "diskGb": 500})
	mustInsert(t, r.db, "cloudResource", pgdoc.M{"_id": "c1", "serviceId": "k8s", "projectId": "p1", "type": cloud.TypeKubernetesCluster, "externalId": "pc-c-1",
		"data": pgdoc.M{"cluster": pgdoc.M{"node_groups": []any{pgdoc.M{"name": "workers", "flavorId": "s2-medium", "count": 1}}}}})
	drop := func() {
		t.Helper()
		if _, err := r.db.Pool.Exec(ctx, `DROP TABLE IF EXISTS "kamajiAutoscale"`); err != nil {
			t.Fatal(err)
		}
		r.db.Pool.Reset() // a new process has no statement prepared on it
	}
	drop()
	if err := r.db.WithTx(ctx, func(ctx context.Context) error {
		return r.h.CSIDiskQuota(ctx, "p1", "pve", 1, func() (int, error) { return 0, nil })
	}); err != nil {
		t.Errorf("a volume: %v", err)
	}
	drop()
	r.secondProvider() // the first cluster there looks at the one on k8s
	if code, body := r.makeOn("k8s2", "b", `{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}`); code != http.StatusOK {
		t.Errorf("a cluster: %d %s", code, body)
	}
	drop()
	if body := r.server("s2-medium"); strings.Contains(body, "Quota usage is temporarily unavailable") {
		t.Errorf("a server: %s", body)
	}
}

// A request asks each management cluster that it needs for the quota and for the placement once, and one that does not
// answer is waited for once, without the lock that every quota check of the project takes.
func TestQuotaAndPlacementReadAManagementClusterOnce(t *testing.T) {
	ctx := context.Background()
	r := newScaleRig(t, pgdoc.M{"servers": 100})
	const fixed = `{"name":"workers","flavorId":"s2-medium","count":%d,"rootVolumeGiB":30}`
	lists := func(what string, want int32, do func() string) {
		t.Helper()
		asked := r.kube.asked.Load()
		body := do()
		if n := r.kube.asked.Load() - asked; n != want {
			t.Errorf("%s listed the clusters %d times, want %d: %s", what, n, want, body)
		}
	}
	server := func() string { return r.server("s2-medium") }
	// A fixed cluster on a site that never used autoscaling: an edit reads its own provider, for the quota and for the hosts.
	rowID, _, code, body := r.make("a", fmt.Sprintf(fixed, 1))
	if code != http.StatusOK {
		t.Fatalf("a fixed cluster: %d %s", code, body)
	}
	edit := func(group string) func() string {
		return func() string {
			code, body := r.edit(rowID, group)
			if code != http.StatusOK {
				t.Errorf("edit: %d %s", code, body)
			}
			return body
		}
	}
	lists("an edit that changes nothing", 1, edit(fmt.Sprintf(fixed, 1)))
	lists("an edit from 1 to 3", 2, edit(fmt.Sprintf(fixed, 3)))
	lists("a server", 0, server)

	// A cluster that autoscales on another provider over the same Proxmox: one list more.
	r.secondProvider()
	if code, body := r.makeOn("k8s2", "b", scaled("s2-medium", 1, 3)); code != http.StatusOK {
		t.Fatalf("a cluster that autoscales: %d %s", code, body)
	}
	lists("an edit from 3 to 5", 3, edit(fmt.Sprintf(fixed, 5)))
	lists("a cluster", 3, func() string { _, _, _, body := r.make("c", fmt.Sprintf(fixed, 1)); return body })
	lists("a server beside a cluster that autoscales", 1, server)

	r.kube.hang.Store(true)
	asked, start, done := r.kube.asked.Load(), time.Now(), make(chan string, 1)
	go func() { done <- server() }()
	for r.kube.asked.Load() == asked {
		time.Sleep(10 * time.Millisecond)
	}
	var free bool
	if err := r.db.WithTx(ctx, func(ctx context.Context) error {
		tx, err := r.db.Tx(ctx)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('pve-quota:pve:p1'))`).Scan(&free)
	}); err != nil || !free {
		t.Errorf("the project's quota is locked while the management cluster does not answer: %v", err)
	}
	if body := <-done; !strings.Contains(body, "Free capacity cannot be checked right now") {
		t.Errorf("a server while it does not answer: %s", body)
	}
	if n, took := r.kube.asked.Load()-asked, time.Since(start); n != 1 || took > 15*time.Second {
		t.Errorf("a server waited %v and asked %d times, want 10 s and once", took, n)
	}

	// One whose workers are on another Proxmox has no part in it.
	r.set("externalService", "k8s2", pgdoc.M{"config.cluster.proxmoxServiceId": "pve-other"})
	lists("a server beside a cluster on another Proxmox", 0, server)
}
