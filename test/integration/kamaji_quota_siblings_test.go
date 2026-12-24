//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// quotaKube is the management cluster of the two-cluster quota tests: Applications in memory, the calls that change
// one, and the MachineDeployments read for the cluster's own. It models Application apply as the API server does:
// the stored object is a copy, so a reader never sees a map a later patch edits in place.
type quotaKube struct {
	kamaji.K8sAPI
	mu    sync.Mutex
	apps  map[string]map[string]any
	appCh chan string // names applied, unbuffered: a test waits on it
	// onApply runs once, right after the next Application is applied (inside the create or edit it is part of).
	onApply func()
	// listErr makes ListApplications fail, as when the management cluster cannot be read.
	listErr error
	// listDelay makes ListApplications answer from a snapshot taken when it was called but return it delayed: a
	// request without the place lock reads before another one wrote its Application and still answers after it did.
	listDelay time.Duration
	// records are the annotations of the applied Secrets by name, among them the Proxmox provider of each cluster;
	// secretsErr makes the read of one fail.
	records    map[string]map[string]string
	secretsErr error
	// secrets are the data of the applied Secrets by name.
	secrets map[string]map[string]string
}

func newQuotaKube() *quotaKube {
	return &quotaKube{apps: map[string]map[string]any{}, records: map[string]map[string]string{}, secrets: map[string]map[string]string{}}
}

func (k *quotaKube) clone(app map[string]any) (map[string]any, bool) {
	if app == nil {
		return nil, false
	}
	b, _ := json.Marshal(app)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out, true
}

func (k *quotaKube) GetApplication(_ context.Context, _, name string) (map[string]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	out, ok := k.clone(k.apps[name])
	if !ok {
		return nil, nil
	}
	return out, nil
}

// ListApplications honours the label selector the way the API server does: every term k=v must match. With a
// listDelay the snapshot is taken now and returned after the delay, so a request that reads without the place lock
// sees what was there before another request applied its Application, no matter how the two interleave after that.
func (k *quotaKube) ListApplications(_ context.Context, _, selector string) ([]map[string]any, error) {
	k.mu.Lock()
	if k.listErr != nil {
		err := k.listErr
		k.mu.Unlock()
		return nil, err
	}
	var out []map[string]any
	for _, app := range k.apps {
		labels, _ := app["metadata"].(map[string]any)["labels"].(map[string]any)
		match := true
		for _, term := range strings.Split(selector, ",") {
			key, value, ok := strings.Cut(term, "=")
			if !ok || value == "" {
				continue
			}
			if s, _ := labels[key].(string); s != value {
				match = false
				break
			}
		}
		if match {
			if c, ok := k.clone(app); ok {
				out = append(out, c)
			}
		}
	}
	delay := k.listDelay
	k.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	return out, nil
}

func (k *quotaKube) ApplyApplication(_ context.Context, app map[string]any) error {
	k.mu.Lock()
	c, _ := k.clone(app)
	name := c["metadata"].(map[string]any)["name"].(string)
	k.apps[name] = c
	then := k.onApply
	k.onApply = nil
	k.mu.Unlock()
	if then != nil {
		then()
	}
	if k.appCh != nil {
		k.appCh <- name
	}
	return nil
}

func (k *quotaKube) EnsureNamespace(context.Context, string, map[string]string, map[string]string) error {
	return nil
}
func (k *quotaKube) ApplySecret(_ context.Context, _, name string, data, _, annotations map[string]string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.records[name], k.secrets[name] = annotations, data
	return nil
}
func (k *quotaKube) SecretAnnotations(_ context.Context, _, name string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.records[name], k.secretsErr
}
func (k *quotaKube) DeleteSecret(context.Context, string, string) error { return nil }
func (k *quotaKube) GetTenantControlPlane(context.Context, string, string) (map[string]any, error) {
	return nil, nil
}
func (k *quotaKube) ListTenantControlPlanes(context.Context, string, string) ([]map[string]any, error) {
	return nil, nil
}
func (k *quotaKube) ListMachineDeployments(context.Context, string, string) ([]map[string]any, error) {
	return nil, nil
}
func (k *quotaKube) ListCRs(context.Context, string, string, string, string, string) ([]map[string]any, error) {
	return nil, nil
}

// quotaRig is project p1 on a Kubernetes provider with a real place lock (`lock.New(db)`) and a fake Proxmox whose
// every read succeeds and whose token mints are accepted: enough for a cluster create and a SET_NODE_GROUPS to run
// end to end, so the quota gate, the lock and the Application apply are the production ones.
type quotaRig struct {
	call func(method, path, body string) (int, string)
	kube *quotaKube
	db   *pgdoc.DB
	h    *project.Handler
	// callOn is call for another service of the project than the Kubernetes provider.
	callOn func(service, method, path, body string) (int, string)
	// callWith is callOn for a client that leaves when ctx ends.
	callWith func(ctx context.Context, service, method, path, body string) (int, string)
}

func newQuotaRig(t *testing.T, quota pgdoc.M) *quotaRig {
	t.Helper()
	db := freshPG(t)
	var mu sync.Mutex
	proxmox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		data := map[string]string{
			"/cluster/sdn/vnets":            `[{"vnet":"v1","zone":"pc"}]`,
			"/cluster/sdn/zones":            `[{"zone":"pc","type":"evpn"}]`,
			"/cluster/sdn/vnets/v1/subnets": `[{"cidr":"10.100.0.0/24","gateway":"10.100.0.1"}]`,
			"/storage":                      `[{"storage":"local","type":"dir","content":"iso,import"},{"storage":"nvme-u2","type":"zfspool","content":"images"}]`,
			"/cluster/resources": `[{"type":"storage","storage":"local","node":"pve1","status":"available"},
				{"type":"storage","storage":"nvme-u2","node":"pve1","status":"available"}]`,
			"/access/acl":              `[{"path":"/storage/local","type":"user","ugid":"capmox@pve","roleid":"PVEDatastoreAdmin","propagate":0}]`,
			"/access/users/capmox@pve": `{"groups":["proxcloud-kube"]}`,
			"/access/roles":            `[{"roleid":"PVEDatastoreAdmin","privs":"Datastore.Allocate,Datastore.AllocateSpace,Datastore.AllocateTemplate,Datastore.Audit"}]`,
			"/cluster/status":          `[{"type":"node","name":"pve1","online":1}]`,
			"/nodes":                   `[{"node":"pve1","status":"online"}]`,
		}
		switch body, ok := data[path]; {
		case r.Method == http.MethodGet && ok:
			fmt.Fprintf(w, `{"data":%s}`, body)
		case r.Method == http.MethodPost && strings.HasPrefix(path, "/access/users/capmox@pve/token/"):
			fmt.Fprintf(w, `{"data":{"full-tokenid":"capmox@pve!%s","value":"secret"}}`, path[strings.LastIndex(path, "/")+1:])
		case r.Method == http.MethodDelete && strings.Contains(path, "/token/"), r.Method == http.MethodPut && path == "/access/acl":
			fmt.Fprint(w, `{"data":null}`)
		default:
			t.Logf("the fake Proxmox has no answer for %s %s", r.Method, path)
			http.Error(w, "no fake for "+r.Method+" "+path, http.StatusNotImplemented)
		}
	}))
	t.Cleanup(proxmox.Close)

	kube := newQuotaKube()
	orgRepo, billingRepo, users, rows := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db), cloud.NewRepo(db)
	esSvc := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key"))
	h := project.NewHandler(project.NewService(project.NewRepo(db), orgRepo, billingRepo, users, nil), project.NewPolicy(org.NewPolicy(orgRepo)),
		org.NewService(orgRepo, billingRepo, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), billingRepo, rows, esSvc, pricing.NewRepo(db), nil, "r1")
	h.SetProxmox(func(*externalservice.ExternalService) (*pve.Service, error) {
		return pve.NewService(pve.Config{APIURL: proxmox.URL, TokenID: pve.DefaultPlatformTokenID, Secret: "s"}, "pve", "pc-")
	})
	h.SetKamaji(func(es *externalservice.ExternalService) (*kamaji.Service, error) {
		return kamaji.NewWithAPI(kube, es.KamajiConfig(), es.ID), nil
	})
	flavors := pveflavor.New(db)
	if err := flavors.Save(context.Background(), &pveflavor.Flavor{Slug: "s2-medium", VCPUs: 2, RAMMb: 4096, DiskGb: 30, Active: true}); err != nil {
		t.Fatal(err)
	}
	h.SetPVEFlavors(flavors)
	h.SetPublicIPs(project.NewPublicIPRepo(db))
	h.SetSDNLock(lock.New(db))
	router := chi.NewRouter()
	h.Routes(router)

	const owner = "owner-sub"
	for coll, docs := range map[string][]pgdoc.M{
		"users":                {{"sub": owner, "email": "o@example.org"}},
		"organization":         {{"_id": "o1", "name": "o", "billingProfileId": "bp1"}},
		"organization_members": {{"organizationId": "o1", "sub": owner, "roles": []string{"OWNER"}}},
		"externalService": {
			{"_id": "pve", "name": "pve", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": pgdoc.M{
				"provider": "proxmox", "regions": pgdoc.M{"r1": pgdoc.M{}},
				"storageProfiles": pgdoc.M{"fast": pgdoc.M{"storages": pgdoc.M{"*": "nvme-u2"}}}, "defaultStorageProfile": "fast",
				"network": pgdoc.M{"zones": pgdoc.M{"pc": pgdoc.M{}}}}},
			// A chart from before placement: the create goes straight to the grants.
			{"_id": "k8s", "name": "k8s", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": pgdoc.M{
				"provider": "kamaji", "region": "r1", "argocd": pgdoc.M{"chartVersion": "0.1.0"},
				"cluster": pgdoc.M{"versions": pgdoc.M{"1.35.10": "pve1=9200"}}}},
		},
		"project": {{"_id": "p1", "name": "p", "status": project.StatusEnabled, "organizationId": "o1",
			"memberships": []pgdoc.M{{"sub": owner, "role": project.RoleOwner}},
			"services": []any{
				pgdoc.M{"serviceId": "pve", "provider": "proxmox", "region": "r1", "pool": "pc-p1"},
				pgdoc.M{"serviceId": "k8s", "provider": "kamaji", "region": "r1"},
			}, "quota": quota}},
		"cloudResource": {{"_id": "net1", "serviceId": "pve", "projectId": "p1", "type": cloud.TypeNetwork, "externalId": "v1",
			"data": pgdoc.M{"network": pgdoc.M{"vnet": "v1", "zone": "pc"}}}},
	} {
		for _, d := range docs {
			mustInsert(t, db, coll, d)
		}
	}
	callWith := func(ctx context.Context, service, method, path, body string) (int, string) {
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("x-service-id", service)
		req.Header.Set("x-region-id", "r1")
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: owner}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	callOn := func(service, method, path, body string) (int, string) {
		return callWith(context.Background(), service, method, path, body)
	}
	call := func(method, path, body string) (int, string) { return callOn("k8s", method, path, body) }
	return &quotaRig{call: call, callOn: callOn, callWith: callWith, kube: kube, db: db, h: h}
}

// create posts a cluster create of p1 with count workers of s2-medium (2 vCPU, 4096 MiB, 30 GiB root).
func (r *quotaRig) create(t *testing.T, name string, count int) (int, string) {
	t.Helper()
	body := fmt.Sprintf(`{"type":"KUBERNETES_CLUSTER","data":{"name":%q,"version":"1.35.10","ha":false,
		"nodeGroups":[{"name":"workers","flavorId":"s2-medium","count":%d,"rootVolumeGiB":30}],"networkId":"v1"}}`, name, count)
	return r.call(http.MethodPost, "/project/p1/cloud", body)
}

// setGroups posts SET_NODE_GROUPS on the cluster row ownedID with count workers.
func (r *quotaRig) setGroups(t *testing.T, rowID string, count int) (int, string) {
	t.Helper()
	body := fmt.Sprintf(`{"action":"SET_NODE_GROUPS","data":{"nodeGroups":[{"name":"workers","flavorId":"s2-medium","count":%d,"rootVolumeGiB":30}]}}`, count)
	return r.call(http.MethodPost, "/project/p1/cloud/"+rowID+"/action", body)
}

// resetClusters brings the rig back to a project with no clusters: the cloud rows, the reserved addresses and the
// Applications of every cluster are dropped. Used by the loop that races creates against one quota.
func (r *quotaRig) resetClusters(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.db.C("cloudResource").DeleteMany(ctx, pgdoc.M{"projectId": "p1", "type": cloud.TypeKubernetesCluster}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.C("pvePublicIp").DeleteMany(ctx, pgdoc.M{"projectId": "p1"}); err != nil {
		t.Fatal(err)
	}
	r.kube.mu.Lock()
	r.kube.apps = map[string]map[string]any{}
	r.kube.mu.Unlock()
}

// A cluster create counts the workers a sibling cluster of the project asked for and no row holds yet (#1043).
// Two creates in a row against a quota of 3: the first makes a cluster of 2 workers whose Application lands, the
// second asks for 2 more and is refused, so the project never ends over its limit once the workers are cloned.
func TestKubernetesCreateQuotaCountsASiblingsRequestedWorkers(t *testing.T) {
	r := newQuotaRig(t, pgdoc.M{"servers": 3})
	code, body := r.create(t, "first", 2)
	if code != http.StatusOK {
		t.Fatalf("create of 2: %d %s", code, body)
	}
	code, body = r.create(t, "second", 2)
	if code != http.StatusConflict || !strings.Contains(body, "Quota exceeded for servers") {
		t.Fatalf("create of 2 after a sibling's 2: %d %s, want 409 over the quota", code, body)
	}
	// One more fits: 2 asked + 1.
	if code, body := r.create(t, "third", 1); code != http.StatusOK {
		t.Fatalf("create of 1 next to a sibling's 2: %d %s", code, body)
	}
}

// The same for a node group edit made through the route: the sibling's 2 asked workers count, and the edit's own
// values are written under the place lock the check ran under, so the next edit reads them.
func TestNodeGroupEditQuotaCountsASiblingsRequestedWorkers(t *testing.T) {
	r := newQuotaRig(t, pgdoc.M{"servers": 3})
	code, body := r.create(t, "first", 2)
	if code != http.StatusOK {
		t.Fatalf("create of 2: %d %s", code, body)
	}
	// The first cluster holds no worker rows yet (no sync ran); its row exists and its Application asks for 2.
	var made struct {
		Data struct {
			ID         string `json:"id"`
			ExternalID string `json:"externalId"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &made); err != nil || made.Data.ID == "" {
		t.Fatalf("create body %s (%v)", body, err)
	}
	// The first cluster edits itself from 2 to 2: it is no sibling of itself, its own rows (none) and prev (2) say 0
	// asked, and the sibling gap is 0 because the only cluster is itself.
	if code, body := r.setGroups(t, made.Data.ID, 2); code != http.StatusOK {
		t.Fatalf("same-count edit: %d %s", code, body)
	}
	// The second cluster is created with 1 worker: it fits 3 (2 asked + 1). Create a third? Its 1 + the first's 2 is 3.
	code, body = r.create(t, "second", 1)
	if code != http.StatusOK {
		t.Fatalf("create of 1 next to a sibling's 2: %d %s", code, body)
	}
	// Now edit the first from 2 to 3: 2 asked + 1 asked, its own rows none, 3 in use is 3, but the second cluster's
	// 1 worker asked (no row) presses the gap to 1: 3 + 1 = 4 over 3. Expect 409.
	if code, body := r.setGroups(t, made.Data.ID, 3); code != http.StatusConflict {
		t.Fatalf("edit to 3 with a sibling's 1 asked and 2 own asked: %d %s, want 409", code, body)
	}
}

// Two clusters of one project edit their node groups at the same time against one quota, in a loop. The place lock
// makes the second edit read the first's Application, so the project never ends over the limit. The control is
// that the edits which fit always pass and the first fit is never refused twice: once the check runs under the lock
// a valid scale is not refused because a concurrent edit held the lock and lost.
//
// Each round: reset both clusters to 1 worker each (already at 1 or made so), then two goroutines each ask for +1
// worker at once against a quota that fits exactly one of them (2 in use or asked, limit 3). Exactly one answers OK
// and one 409; the Applications' values then say 2 and 1. Looped so a race passes no round by luck.
func TestConcurrentNodeGroupEditsRespectQuotaWithSiblings(t *testing.T) {
	r := newQuotaRig(t, pgdoc.M{"servers": 3})
	_, bodyA := r.create(t, "alpha", 1)
	_, bodyB := r.create(t, "beta", 1)
	var a, b struct {
		Data struct {
			ID         string `json:"id"`
			ExternalID string `json:"externalId"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(bodyA), &a); err != nil || a.Data.ID == "" {
		t.Fatalf("create alpha: %s (%v)", bodyA, err)
	}
	if err := json.Unmarshal([]byte(bodyB), &b); err != nil || b.Data.ID == "" {
		t.Fatalf("create beta: %s (%v)", bodyB, err)
	}
	rowA, rowB := a.Data.ID, b.Data.ID
	ctx := context.Background()
	// Both are at 1 worker asked with no rows: 2 of the quota of 3 used. Each round scales each cluster to a target
	// count that fits the current headroom of 1 only once: one ups one, the other is refused. Then a scale-down of
	// whichever went to 2 brings the project back to 2, so the next round starts the same.
	total := 0
	for round := range 12 {
		var wg sync.WaitGroup
		results := make([]int, 2)
		// Both try to go from {1,1} to 2 on their own cluster simultaneously.
		wg.Add(2)
		go func() { defer wg.Done(); results[0], _ = r.setGroups(t, rowA, 2) }()
		go func() { defer wg.Done(); results[1], _ = r.setGroups(t, rowB, 2) }()
		wg.Wait()
		ok, conflict := 0, 0
		for _, code := range results {
			switch code {
			case http.StatusOK:
				ok++
			case http.StatusConflict:
				conflict++
			default:
				t.Fatalf("round %d: answered %v, want 200 or 409", round, results)
			}
		}
		if ok != 1 || conflict != 1 {
			t.Fatalf("round %d: %v (%d ok, %d conflict), want exactly one 200 and one 409: the lock or the sibling count failed", round, results, ok, conflict)
		}
		total += ok
		// Find which one went to 2, and bring it back to 1 with a scale-down (always allowed).
		scaled := rowA
		if results[1] == http.StatusOK {
			scaled = rowB
		}
		if code, body := r.setGroups(t, scaled, 1); code != http.StatusOK {
			t.Fatalf("round %d: scale back to 1: %d %s", round, code, body)
		}
		// The values now hold 1 and 1 again: read both back from the management cluster.
		apps, err := r.kube.ListApplications(ctx, "", "")
		if err != nil {
			t.Fatal(err)
		}
		totalWorkers := 0
		for _, app := range apps {
			values, _ := app["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)
			for _, g := range values["nodeGroups"].([]any) {
				totalWorkers += int(g.(map[string]any)["machineCount"].(float64))
			}
		}
		if totalWorkers != 2 {
			t.Fatalf("round %d: the two clusters ask for %d workers, want 2 (one of the pair was lost)", round, totalWorkers)
		}
	}
	if total != 12 {
		t.Fatalf("only %d of 12 rounds accepted a scale", total)
	}
}

// A valid scale that fits the quota is never refused on its own: with the place lock held by another request, the
// edit waits for it and then passes (a refusal here would be the lock's 30 s timeout, or a stale sibling read).
func TestConcurrentValidScalesAreNotDoubleRefused(t *testing.T) {
	r := newQuotaRig(t, pgdoc.M{"servers": 10})
	_, bodyA := r.create(t, "alpha", 1)
	_, bodyB := r.create(t, "beta", 1)
	var a, b struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(bodyA), &a)
	_ = json.Unmarshal([]byte(bodyB), &b)
	// Both scale 1 -> 2 at once; the quota of 10 fits both, so both must pass, every time.
	for round := range 8 {
		var wg sync.WaitGroup
		results := make([]int, 2)
		wg.Add(2)
		go func() { defer wg.Done(); results[0], _ = r.setGroups(t, a.Data.ID, 2) }()
		go func() { defer wg.Done(); results[1], _ = r.setGroups(t, b.Data.ID, 2) }()
		wg.Wait()
		if results[0] != http.StatusOK || results[1] != http.StatusOK {
			t.Fatalf("round %d: two scales that fit answered %v, want both 200", round, results)
		}
		if code, body := r.setGroups(t, a.Data.ID, 1); code != http.StatusOK {
			t.Fatalf("round %d: alpha back to 1: %d %s", round, code, body)
		}
		if code, body := r.setGroups(t, b.Data.ID, 1); code != http.StatusOK {
			t.Fatalf("round %d: beta back to 1: %d %s", round, code, body)
		}
	}
}

// Two cluster creates of one project sent at the same time against one quota, in a loop. The place lock makes the
// second create read the first's Application, so the project never ends over the limit. Without the lock on a chart
// older than placement (0.1.0 here) both reads see no Application and both pass: the loop then answers [200 200].
// listDelay makes an unlocked read take its snapshot before the other create applies, so the race is deterministic
// and not a matter of goroutine timing.
func TestConcurrentKubernetesCreatesRespectQuota(t *testing.T) {
	r := newQuotaRig(t, pgdoc.M{"servers": 2})
	r.kube.mu.Lock()
	r.kube.listDelay = 150 * time.Millisecond
	r.kube.mu.Unlock()
	for round := range 8 {
		r.resetClusters(t)
		var wg sync.WaitGroup
		results := make([]int, 2)
		bodies := make([]string, 2)
		wg.Add(2)
		go func() { defer wg.Done(); results[0], bodies[0] = r.create(t, "alpha", 2) }()
		go func() { defer wg.Done(); results[1], bodies[1] = r.create(t, "beta", 2) }()
		wg.Wait()
		ok, conflict := 0, 0
		for i, code := range results {
			switch code {
			case http.StatusOK:
				ok++
			case http.StatusConflict:
				// The refusal must be the quota's: two creates of one project also collide on the address
				// reservation, and a 409 from there would hide a missing place lock.
				if !strings.Contains(bodies[i], "Quota exceeded for servers") {
					t.Fatalf("round %d: create %d refused with %s, want the quota's 409", round, i, bodies[i])
				}
				conflict++
			default:
				t.Fatalf("round %d: answered %v, want 200 or 409", round, results)
			}
		}
		if ok != 1 || conflict != 1 {
			t.Fatalf("round %d: %v (%d ok, %d conflict), want exactly one 200 and one 409: the place lock or the sibling count failed:\n%s\n%s", round, results, ok, conflict, bodies[0], bodies[1])
		}
		apps, err := r.kube.ListApplications(context.Background(), "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(apps) != 1 {
			t.Fatalf("round %d: %d Applications stand, want 1", round, len(apps))
		}
	}
}

// A create whose sibling values cannot be read fails closed: 503 Quota usage is temporarily unavailable, nothing
// applied and nothing reserved. Without the sibling count the create would not read the values and would pass.
func TestKubernetesCreateFailsClosedWithoutTheSiblingsValues(t *testing.T) {
	r := newQuotaRig(t, pgdoc.M{"servers": 3})
	r.kube.mu.Lock()
	r.kube.listErr = errors.New("connection refused")
	r.kube.mu.Unlock()
	code, body := r.create(t, "first", 1)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "Quota usage is temporarily unavailable") {
		t.Fatalf("create with the sibling values unread: %d %s, want 503 Quota usage is temporarily unavailable", code, body)
	}
	// Nothing was applied and no address is held.
	r.kube.mu.Lock()
	apps := len(r.kube.apps)
	r.kube.mu.Unlock()
	if apps != 0 {
		t.Fatalf("%d Applications stand after a failed create, want 0", apps)
	}
	if n, err := r.db.C("pvePublicIp").Count(context.Background(), pgdoc.M{"projectId": "p1"}); err != nil || n != 0 {
		t.Fatalf("held addresses after a failed create: %d (%v), want 0", n, err)
	}
}
