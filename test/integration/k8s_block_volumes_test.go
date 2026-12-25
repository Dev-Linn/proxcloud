//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/csigw"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

const (
	bvURL    = "https://192.0.2.7:8444"
	bvPortal = "portal-secret"
)

// bvProxmox is a Proxmox that knows its tokens and their ACL rows: a call with a token it does not know is a 401, and
// a token's rights are its rows', capped by csi@pve's own role (a privilege-separated token holds the intersection).
type bvProxmox struct {
	mu      sync.Mutex
	secrets map[string]string            // token id → secret
	rows    map[string]map[string]string // token id → path → role
	writes  []string                     // the ACL writes: "path role token"
	refuse  string                       // a path whose ACL row Proxmox refuses to write
	n       int
	onGrant func() // runs once, outside the lock, before an ACL write is taken
}

func newBVProxmox() *bvProxmox {
	return &bvProxmox{secrets: map[string]string{pve.DefaultPlatformTokenID: bvPortal}, rows: map[string]map[string]string{}}
}

func (f *bvProxmox) add(token, secret string, rows map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secrets[token], f.rows[token] = secret, rows
}

func (f *bvProxmox) has(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.secrets[token] != ""
}

func (f *bvProxmox) drop(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.secrets, token)
	delete(f.rows, token)
}

// csi are the tokens of csi@pve with their rows, as "token path role" lines.
func (f *bvProxmox) csi() (tokens, rows []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id := range f.secrets {
		if !strings.HasPrefix(id, "csi@pve!") {
			continue
		}
		tokens = append(tokens, id)
		for path, role := range f.rows[id] {
			rows = append(rows, path+" "+role)
		}
	}
	slices.Sort(tokens)
	slices.Sort(rows)
	return tokens, rows
}

func (f *bvProxmox) writesNow() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer func() { f.writes = nil }()
	return f.writes
}

func (f *bvProxmox) privs(token, path string) map[string]int {
	out := map[string]int{}
	if token == pve.DefaultPlatformTokenID {
		return out
	}
	for at := path; at != ""; at = at[:strings.LastIndex(at, "/")] {
		role, ok := f.rows[token][at]
		if !ok {
			continue
		}
		csi := []string{"VM.Audit", "VM.Config.Disk", "Datastore.Allocate", "Datastore.AllocateSpace", "Datastore.Audit"}
		for _, p := range csi {
			if role == "ProxCloudCSI" || role == "ProxCloudCAPI" && p != "Datastore.Allocate" {
				out[p] = 1
			}
		}
		return out
	}
	return out
}

func (f *bvProxmox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	_ = r.ParseForm()
	answer := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	refuse := func(status int, msg string) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Length: 13\r\nConnection: close\r\n\r\n{\"data\":null}", status, msg)
		_ = conn.Close()
	}
	f.mu.Lock()
	id, secret, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "PVEAPIToken="), "=")
	if known, ok := f.secrets[id]; !ok || known != secret {
		f.mu.Unlock()
		refuse(401, "invalid token value!")
		return
	}
	if r.Method == http.MethodPut && path == "/access/acl" && f.onGrant != nil {
		then := f.onGrant
		f.onGrant = nil
		f.mu.Unlock()
		then()
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	fixed := map[string]string{
		"/cluster/sdn/vnets":            `[{"vnet":"v1","zone":"pc"}]`,
		"/cluster/sdn/zones":            `[{"zone":"pc","type":"evpn"}]`,
		"/cluster/sdn/vnets/v1/subnets": `[{"cidr":"10.100.0.0/24","gateway":"10.100.0.1"}]`,
		"/storage":                      `[{"storage":"local","type":"dir","content":"iso,import"},{"storage":"nvme","type":"zfspool","content":"images"},{"storage":"sata","type":"zfspool","content":"images"}]`,
		"/cluster/resources": `[{"type":"storage","storage":"local","node":"pve1","status":"available"},
			{"type":"storage","storage":"nvme","node":"pve1","status":"available"},{"type":"storage","storage":"sata","node":"pve1","status":"available"}]`,
		"/access/users/capmox@pve": `{"groups":["proxcloud-kube"]}`,
		"/access/roles":            `[{"roleid":"PVEDatastoreAdmin","privs":"Datastore.Allocate,Datastore.AllocateSpace,Datastore.AllocateTemplate,Datastore.Audit"}]`,
		"/cluster/status":          `[{"type":"node","name":"pve1","online":1}]`,
		"/nodes":                   `[{"node":"pve1","status":"online"}]`,

		"/nodes/pve1/storage/sata/content": `[]`,
	}
	switch body, ok := fixed[path]; {
	case r.Method == http.MethodGet && ok:
		fmt.Fprintf(w, `{"data":%s}`, body)
	case r.Method == http.MethodGet && path == "/access/permissions" && r.Form.Get("path") == "": // every path with a row
		all := map[string]any{}
		for at := range f.rows[id] {
			all[at] = f.privs(id, at)
		}
		answer(all)
	case r.Method == http.MethodGet && path == "/access/permissions":
		answer(map[string]any{r.Form.Get("path"): f.privs(id, r.Form.Get("path"))})
	case r.Method == http.MethodGet && path == "/access/acl":
		list := []map[string]any{{"path": "/storage/local", "type": "user", "ugid": "capmox@pve", "roleid": "PVEDatastoreAdmin", "propagate": 0}}
		for token, rows := range f.rows {
			for at, role := range rows {
				list = append(list, map[string]any{"path": at, "type": "token", "ugid": token, "roleid": role, "propagate": 1})
			}
		}
		answer(list)
	case r.Method == http.MethodPut && path == "/access/acl":
		at, token, role := r.Form.Get("path"), r.Form.Get("tokens"), r.Form.Get("roles")
		if at == f.refuse {
			refuse(403, "Permission check failed ("+at+", Permissions.Modify)")
			return
		}
		if r.Form.Get("delete") == "1" {
			delete(f.rows[token], at)
		} else {
			if f.rows[token] == nil {
				f.rows[token] = map[string]string{}
			}
			f.rows[token][at] = role
			f.writes = append(f.writes, at+" "+role+" "+token)
		}
		answer(nil)
	case r.Method == http.MethodGet && path == "/access/users/csi@pve/token":
		list := []map[string]any{}
		for token := range f.secrets {
			if name, ok := strings.CutPrefix(token, "csi@pve!"); ok {
				list = append(list, map[string]any{"tokenid": name})
			}
		}
		answer(list)
	case r.Method == http.MethodGet && path == "/access/users/ops@pam/token": // not in the group the portal may read
		refuse(403, "Permission check failed (/access/groups, User.Modify)")
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/token"):
		answer([]any{})
	case strings.Contains(path, "/token/"):
		seg := strings.Split(path, "/")
		token := seg[3] + "!" + seg[5]
		if r.Method == http.MethodDelete {
			delete(f.secrets, token)
			delete(f.rows, token)
			answer(nil)
			return
		}
		f.n++
		f.secrets[token] = fmt.Sprintf("secret-%d", f.n)
		answer(map[string]any{"full-tokenid": token, "value": f.secrets[token]})
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

// bvKube is a management cluster that keeps the Secrets it is given and the admin kubeconfig of every cluster.
type bvKube struct {
	*createKube
	mu         sync.Mutex
	secrets    map[string]map[string]string // namespace/name → data
	computes   map[string]string            // cluster id → the provider its cloud secret records
	kubeconfig string
	down       bool // the management cluster does not answer

	beforeApply func()       // runs once, when an Application apply arrives
	onSecret    func() error // runs once, when a Secret arrives; its error is the answer
}

// ApplyApplication is the API server's: an apply with a uid never creates, and one without it does, giving a uid.
func (k *bvKube) ApplyApplication(ctx context.Context, app map[string]any) error {
	if then := k.beforeApply; then != nil {
		k.beforeApply = nil
		then()
	}
	meta := app["metadata"].(map[string]any)
	name := meta["name"].(string)
	have, _ := k.offerKube.GetApplication(ctx, "", name)
	if meta["uid"] != nil && have == nil {
		return &kamajik8s.APIError{Status: 409, Message: "uid mismatch: no existing object was found"}
	}
	if have != nil {
		if at := have["metadata"].(map[string]any)["deletionTimestamp"]; at != nil { // an apply does not end a delete
			meta["deletionTimestamp"] = at
		}
	}
	meta["uid"] = "uid-" + name
	return k.createKube.ApplyApplication(ctx, app)
}

// remove takes the cluster off the management cluster; released: its release has run too, and took its Secrets.
func (k *bvKube) remove(name string, released bool) {
	k.offerKube.mu.Lock()
	delete(k.apps, name)
	k.offerKube.mu.Unlock()
	if released {
		k.mu.Lock()
		delete(k.computes, name)
		k.mu.Unlock()
	}
}
func (k *bvKube) DeleteSecret(_ context.Context, _, name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	maps.DeleteFunc(k.computes, func(id, _ string) bool { return kamaji.CloudSecretName(id) == name })
	return nil
}
func (k *bvKube) GetNamespace(context.Context, string) (map[string]any, error) { return nil, nil }

func (k *bvKube) GetApplication(ctx context.Context, ns, name string) (map[string]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.down {
		return nil, errors.New("dial tcp 192.0.2.10:6443: i/o timeout")
	}
	return k.offerKube.GetApplication(ctx, ns, name)
}

func (k *bvKube) ApplySecret(_ context.Context, ns, name string, data map[string]string, _, _ map[string]string) error {
	if then := k.onSecret; then != nil {
		k.onSecret = nil
		if err := then(); err != nil {
			return err
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.secrets[ns+"/"+name] = data
	return nil
}
func (k *bvKube) ApplyResourceSetSecret(ctx context.Context, ns, name string, data, labels map[string]string) error {
	return k.ApplySecret(ctx, ns, name, data, labels, nil)
}
func (k *bvKube) secret(name string) map[string]string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.secrets[name]
}
func (k *bvKube) SecretAnnotations(_ context.Context, _, name string) (map[string]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for id, compute := range k.computes {
		if name == kamaji.CloudSecretName(id) {
			return map[string]string{"proxcloud.io/compute-service": compute}, nil
		}
	}
	return nil, nil
}
func (k *bvKube) ListSecrets(context.Context, string, string) ([]map[string]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []map[string]any
	for id, compute := range k.computes {
		out = append(out, map[string]any{"metadata": map[string]any{"name": kamaji.CloudSecretName(id),
			"annotations": map[string]any{"proxcloud.io/compute-service": compute}}})
	}
	return out, nil
}
func (k *bvKube) ListPersistentVolumes(context.Context) ([]map[string]any, error) { return nil, nil }
func (k *bvKube) GetTenantControlPlane(ctx context.Context, _, name string) (map[string]any, error) {
	k.offerKube.mu.Lock()
	defer k.offerKube.mu.Unlock()
	if !slices.ContainsFunc(slices.Collect(maps.Keys(k.apps)), func(id string) bool { return kamaji.ControlPlaneName(id) == name }) {
		return nil, nil // ArgoCD took it with the Application
	}
	return map[string]any{"metadata": map[string]any{"name": name}}, nil
}
func (k *bvKube) GetSecretData(context.Context, string, string) (map[string][]byte, error) {
	return map[string][]byte{"admin.conf": []byte(k.kubeconfig)}, nil
}

// proxmox is a block of a cluster's proxmox chart values as they are now, encoded; csi the block of that name.
func (k *bvKube) csi(t *testing.T, id string) string { t.Helper(); return k.proxmox(t, id, "csi") }

func (k *bvKube) proxmox(t *testing.T, id, block string) string {
	t.Helper()
	app, _ := k.GetApplication(context.Background(), "", id)
	raw, _ := json.Marshal(app["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)["proxmox"].(map[string]any)[block])
	return string(raw)
}

type bvRig struct {
	db      *pgdoc.DB
	es      *externalservice.Service
	admin   *admin.Handler
	reg     *csigw.Store
	tokens  *csigw.Tokens
	kube    *bvKube
	pve     *bvProxmox
	project *project.Handler
	gateway *project.CSIGateway
	tenant  struct { // the storage API of every tenant cluster
		classes []map[string]any
		driver  bool
		secret  bool        // the older controller's config Secret is there
		onCall  func() bool // runs once, when its API is called; false: that call fails
	}
	closeTenant func()
	router      chi.Router
}

// call makes a request as the operator (an /admin path) or as the project's owner.
func (b *bvRig) call(t *testing.T, method, path, body string) (int, string, map[string]any) {
	t.Helper()
	sub := "owner-sub"
	if strings.HasPrefix(path, "/admin/") {
		sub = "admin-sub"
	}
	var in *strings.Reader
	req := httptest.NewRequest(method, path, nil)
	if body != "" {
		in = strings.NewReader(body)
		req = httptest.NewRequest(method, path, in)
	}
	req.Header.Set("x-service-id", "k8s")
	req.Header.Set("x-region-id", "r1")
	req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: sub}))
	w := httptest.NewRecorder()
	b.router.ServeHTTP(w, req)
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	var data map[string]any
	_ = json.Unmarshal(env.Data, &data)
	if env.Errors.Message != "" {
		return w.Code, env.Errors.Message, data
	}
	return w.Code, w.Body.String(), data
}

func newBVRig(t *testing.T, endpoint csigw.Endpoint) *bvRig {
	t.Helper()
	ctx := context.Background()
	b := &bvRig{db: freshPG(t), pve: newBVProxmox()}
	enc := textcrypt.New("test-key")
	proxmox := httptest.NewServer(b.pve)
	t.Cleanup(proxmox.Close)
	tenant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if then := b.tenant.onCall; then != nil {
			b.tenant.onCall = nil
			if !then() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/storageclasses"):
			_ = json.NewEncoder(w).Encode(map[string]any{"items": b.tenant.classes})
		case strings.HasSuffix(r.URL.Path, "/persistentvolumes"):
			fmt.Fprint(w, `{"items":[]}`)
		case strings.HasSuffix(r.URL.Path, "/csidrivers/csi.proxmox.sinextra.dev") && b.tenant.driver:
			fmt.Fprint(w, `{"metadata":{"name":"csi.proxmox.sinextra.dev"}}`)
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/namespaces/csi-proxmox/secrets/proxmox-csi-plugin"):
			b.tenant.secret = false
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"not found"}`)
		}
	}))
	t.Cleanup(tenant.Close)
	b.closeTenant = tenant.Close
	b.kube = &bvKube{createKube: &createKube{offerKube: &offerKube{apps: map[string]map[string]any{}}},
		secrets: map[string]map[string]string{}, computes: map[string]string{},
		kubeconfig: "current-context: c\ncontexts: [{name: c, context: {cluster: c, user: u}}]\nclusters: [{name: c, cluster: {server: \"" + tenant.URL + "\"}}]\nusers: [{name: u, user: {token: t}}]\n"}

	orgRepo, billingRepo, users, rows := org.NewRepo(b.db), billing.NewRepo(b.db), user.NewRepo(b.db), cloud.NewRepo(b.db)
	b.es = externalservice.NewService(externalservice.NewRepo(b.db), enc)
	b.reg = csigw.NewStore(b.db)
	b.tokens = &csigw.Tokens{Reg: b.reg, Endpoint: endpoint, Provider: b.es.Get, Save: b.es.SetPVECSIGatewayToken, Started: time.Now()}
	gw, _ := csigw.ProviderClients(b.es.Get)
	auditSvc := audit.NewService(audit.NewRepo(b.db), slog.Default())
	kamajiFor := func(es *externalservice.ExternalService) (*kamaji.Service, error) {
		return kamaji.NewWithAPI(b.kube, es.KamajiConfig(), es.ID), nil
	}
	pveFor := func(es *externalservice.ExternalService) (*pve.Service, error) {
		return pve.NewService(es.PVEConfig(), es.ID, es.PVEPoolPrefix())
	}
	ph := project.NewHandler(project.NewService(project.NewRepo(b.db), orgRepo, billingRepo, users, nil), project.NewPolicy(org.NewPolicy(orgRepo)),
		org.NewService(orgRepo, billingRepo, nil), users, auditSvc, billingRepo, rows, b.es, nil, nil, "r1")
	ph.SetProxmox(pveFor)
	ph.SetKamaji(kamajiFor)
	b.gateway = &project.CSIGateway{Reg: b.reg, Endpoint: endpoint, GW: gw, Tokens: b.tokens}
	ph.SetCSIGateway(b.gateway)
	ph.SetPublicIPs(project.NewPublicIPRepo(b.db))
	flavors := pveflavor.New(b.db)
	if err := flavors.Save(ctx, &pveflavor.Flavor{Slug: "s2-medium", VCPUs: 2, RAMMb: 4096, DiskGb: 30, Active: true}); err != nil {
		t.Fatal(err)
	}
	ph.SetPVEFlavors(flavors)
	b.project = ph
	b.admin = admin.NewHandler(admin.NewRepo(b.db), nil, nil, nil, nil, nil, nil, nil, auditSvc, b.es, "r1", "", "")
	b.admin.SetKamaji(kamajiFor)
	b.admin.SetProxmox(pveFor)
	b.admin.SetBlockVolumes(b.tokens)
	b.admin.SetCSIMigrator(func(ctx context.Context, es *externalservice.ExternalService, ks *kamaji.Service, id string, dryRun, force bool, detached []string) (any, error) {
		rep, err := ph.MigrateClusterCSI(ctx, es, ks, id, dryRun, force, detached)
		if rep == nil {
			return nil, err
		}
		return rep, err
	})
	b.admin.SetBlockVolumesEnabler(func(ctx context.Context, es *externalservice.ExternalService, ks *kamaji.Service, id string, dryRun, makeDefault, skip bool) (any, error) {
		return ph.EnableClusterBlockVolumes(ctx, es, ks, id, project.BlockVolumesOptions{DryRun: dryRun, MakeDefault: makeDefault, SkipClusterCheck: skip})
	})
	b.admin.SetLBEnabler(ph.EnableClusterLB)
	b.admin.SetWorkerFirewall(func(ctx context.Context, ks *kamaji.Service, id, _ string) (any, error) {
		return ph.ClusterWorkerFirewall(ctx, ks, id)
	})
	router := chi.NewRouter()
	ph.Routes(router)
	b.admin.Routes(router)
	b.router = router

	provider := func(id, store string) pgdoc.M {
		return pgdoc.M{"_id": id, "name": id + "-name", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": pgdoc.M{
			"provider": "proxmox", "apiUrl": proxmox.URL, "tokenId": pve.DefaultPlatformTokenID, "regions": pgdoc.M{"r1": pgdoc.M{}},
			"storageProfiles": pgdoc.M{"std": pgdoc.M{"storages": pgdoc.M{"*": store}}}, "defaultStorageProfile": "std",
			"network": pgdoc.M{"zones": pgdoc.M{"pc": pgdoc.M{}}}}, "secret": pgdoc.M{"tokenSecret": enc.Encrypt(bvPortal)}}
	}
	for coll, docs := range map[string][]pgdoc.M{
		"users":                {{"sub": "owner-sub", "email": "o@example.org"}},
		"organization":         {{"_id": "o1", "name": "o", "billingProfileId": "bp1"}},
		"organization_members": {{"organizationId": "o1", "sub": "owner-sub", "roles": []string{"OWNER"}}},
		"adminPermission":      {{"_id": "admin-sub", "role": "ADMIN"}},
		"externalService": {provider("pve", "nvme"), provider("pve2", "sata"),
			{"_id": "k8s", "name": "k8s", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": pgdoc.M{
				"provider": "kamaji", "region": "r1", "argocd": pgdoc.M{"chartVersion": "0.1.12"},
				"cluster": pgdoc.M{"versions": pgdoc.M{"1.35.10": "pve1=9200"}}}}},
		"project": {{"_id": "p1", "name": "p", "status": project.StatusEnabled, "organizationId": "o1",
			"memberships": []pgdoc.M{{"sub": "owner-sub", "role": project.RoleOwner}},
			"services": []any{
				pgdoc.M{"serviceId": "pve", "provider": "proxmox", "region": "r1", "pool": "pc-p1"},
				pgdoc.M{"serviceId": "pve2", "provider": "proxmox", "region": "r1", "pool": "pc-p1"},
				pgdoc.M{"serviceId": "k8s", "provider": "kamaji", "region": "r1"},
			}}},
		"cloudResource": {{"_id": "net1", "serviceId": "pve", "projectId": "p1", "type": cloud.TypeNetwork, "externalId": "v1",
			"data": pgdoc.M{"network": pgdoc.M{"vnet": "v1", "zone": "pc"}}}},
	} {
		for _, d := range docs {
			mustInsert(t, b.db, coll, d)
		}
	}
	return b
}

// create makes a cluster as the project's owner and answers its id.
func (b *bvRig) create(t *testing.T, name string) (int, string, string) {
	t.Helper()
	code, msg, data := b.call(t, http.MethodPost, "/project/p1/cloud", `{"type":"KUBERNETES_CLUSTER","data":{"name":"`+name+`","version":"1.35.10","ha":false,
		"nodeGroups":[{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}],"networkId":"v1"}}`)
	id, _ := data["externalId"].(string)
	return code, msg, id
}

// existing puts a cluster of the project on the management cluster and in the portal's rows.
func (b *bvRig) existing(t *testing.T, id, chart, compute string, proxmox map[string]any) {
	t.Helper()
	px := map[string]any{"region": "r1", "pool": "pc-p1", "csi": map[string]any{"storageClasses": []any{}}}
	for k, v := range proxmox {
		px[k] = v
	}
	_ = b.kube.offerKube.ApplyApplication(context.Background(), map[string]any{
		"metadata": map[string]any{"name": id, "uid": "uid-" + id, "namespace": "argocd", "labels": map[string]any{
			kamaji.LabelManagedBy: kamaji.ManagedByValue, kamaji.LabelService: "k8s", kamaji.LabelProject: "p1"}},
		"spec": map[string]any{"project": "proxcloud-k8s", "destination": map[string]any{"namespace": "pc-p1"},
			"source": map[string]any{"targetRevision": chart, "helm": map[string]any{"valuesObject": map[string]any{"kubernetesVersion": "1.35.10",
				"nodeGroups": []any{map[string]any{"name": "workers", "machineCount": float64(1), "machineImageId": "pve1=9200"}}, "proxmox": px}}}},
	})
	b.kube.mu.Lock()
	b.kube.computes[id] = compute
	b.kube.mu.Unlock()
	now := time.Now().UTC()
	mustInsert(t, b.db, "cloudResource", pgdoc.M{"_id": "row-" + id, "serviceId": "k8s", "projectId": "p1", "region": "r1", "type": cloud.TypeKubernetesCluster,
		"externalId": id, "data": pgdoc.M{"cluster": pgdoc.M{"id": id}}, "createdAt": now, "updatedAt": now})
}

func (b *bvRig) provider(t *testing.T, id string) *externalservice.ExternalService {
	t.Helper()
	es, err := b.es.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

func (b *bvRig) tokenID(t *testing.T, id string) string {
	t.Helper()
	cfg, _ := b.provider(t, id).PVECSIGatewayConfig()
	return cfg.TokenID
}

// A site that runs (the portal upgraded, nothing pressed): no token, no row, a new cluster as before and every surface
// says why. Turned on: a token of the portal's own with exactly the rows it needs, its secret sealed, and the next
// cluster has a default class. Asked again nothing changes; a token somebody deleted is replaced; New token keeps the
// rows of the live clusters and of disks that are left, and says which foreign token stays.
func TestBlockVolumesTurnedOn(t *testing.T) {
	ctx := context.Background()
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	const route = "/admin/service/pve/block-volumes"

	code, msg, _ := b.call(t, http.MethodGet, route, "")
	if code != 200 || !strings.Contains(msg, `"code":"no_token"`) || !strings.Contains(msg, "The Proxmox provider pve-name has no gateway token yet: press Turn on block volumes") {
		t.Fatalf("before: %d %s", code, msg)
	}
	_, list, _ := b.call(t, http.MethodGet, "/project/p1/service", "")
	if !strings.Contains(list, `"kubernetesBlockVolumes":{"available":false,"existing":false,"message":"Clusters at this location get no block volumes.`) || strings.Contains(list, "gateway token") {
		t.Fatalf("the project's services: %s", list)
	}
	code, msg, before := b.create(t, "before")
	if code != 200 || strings.Contains(b.kube.csi(t, before), "std") {
		t.Fatalf("a create without the token: %d %s, csi %s", code, msg, b.kube.csi(t, before))
	}
	if tokens, _ := b.pve.csi(); len(tokens) != 0 {
		t.Fatalf("nobody asked for a token: %v", tokens)
	}

	code, msg, on := b.call(t, http.MethodPost, route, `{"rotate":false}`)
	first := b.tokenID(t, "pve")
	if code != 200 || on["available"] != true || on["leftToken"] != "" || !strings.HasPrefix(first, "csi@pve!gateway-") || strings.Contains(msg, "secret-") {
		t.Fatalf("turn on: %d %s (token %s)", code, msg, first)
	}
	if !strings.Contains(msg, "one StorageClass per storage profile that holds boot disks (std). Default: std.") {
		t.Errorf("the message: %s", msg)
	}
	if _, rows := b.pve.csi(); !slices.Equal(rows, []string{"/storage/nvme ProxCloudCSI"}) {
		t.Fatalf("rows after turning on: %v", rows)
	}
	var stored pgdoc.M
	if _, err := b.db.C("externalService").Get(ctx, "pve", &stored); err != nil || strings.Contains(fmt.Sprint(stored), "secret-1") {
		t.Fatalf("the secret is stored in the clear: %v", err)
	}
	b.pve.writesNow()
	if code, msg, _ = b.call(t, http.MethodPost, route, ""); code != 200 || b.tokenID(t, "pve") != first || len(b.pve.writesNow()) != 0 {
		t.Fatalf("asked again, something changed: %d %s", code, msg)
	}

	code, msg, id := b.create(t, "after")
	if code != 200 || !strings.Contains(b.kube.csi(t, id), `"storageClasses":[{"name":"std","storage":"nvme"}]`) {
		t.Fatalf("a create with the token: %d %s", code, msg)
	}
	if _, rows := b.pve.csi(); !slices.Equal(rows, []string{"/pool/pc-p1 ProxCloudCAPI", "/storage/nvme ProxCloudCSI"}) {
		t.Fatalf("rows with a cluster: %v", rows)
	}
	if sec := b.kube.secret("pc-p1/" + kamaji.CSIGatewaySecretName(id)); sec["ca.crt"] != "CA" || strings.Contains(sec["config.yaml"], "secret-") {
		t.Fatalf("the controller's Secret: %v", sec)
	}
	if _, list, _ = b.call(t, http.MethodGet, "/project/p1/service", ""); !strings.Contains(list, `"kubernetesBlockVolumes":{"available":true,"existing":true}`) {
		t.Fatalf("the project's services: %s", list)
	}
	// The Kubernetes provider names no Proxmox provider, so it answers for both, and one that is ready is enough.
	if _, _, v := b.call(t, http.MethodGet, "/admin/service/k8s/block-volumes", ""); v["available"] != true || len(v["providers"].([]any)) != 2 || v["url"] != bvURL {
		t.Fatalf("the Kubernetes provider: %v", v)
	}
	if code, _, _ = b.call(t, http.MethodPost, "/admin/service/k8s/block-volumes", ""); code != 400 {
		t.Fatalf("a token on the Kubernetes provider: %d", code)
	}

	// Somebody deletes the token on Proxmox: said, a create is refused with nothing left, and the button repairs it.
	b.pve.drop(first)
	if _, msg, _ = b.call(t, http.MethodGet, route, ""); !strings.Contains(msg, `"code":"token_refused"`) || !strings.Contains(msg, first) {
		t.Fatalf("a deleted token: %s", msg)
	}
	if code, msg, _ = b.create(t, "refused"); code != 409 || !strings.HasPrefix(msg, "Could not mint the cluster's Proxmox tokens") {
		t.Fatalf("a create on a dead token: %d %s", code, msg)
	}
	if code, msg, on = b.call(t, http.MethodPost, route, ""); code != 200 || on["available"] != true || on["leftToken"] != "" {
		t.Fatalf("repair: %d %s", code, msg)
	}
	second := b.tokenID(t, "pve")
	if tokens, rows := b.pve.csi(); second == first || !slices.Equal(tokens, []string{second}) || len(rows) != 2 {
		t.Fatalf("after the repair: %v %v", tokens, rows)
	}

	// New token, with a disk of a cluster that is gone on a store no profile names: its row comes along, the old token
	// of the portal goes.
	v := csiVol("pc-c-gone", "p1", "vm-9999-pvc-left", csigw.StateReady, 1<<30, time.Now().UTC())
	v.ComputeServiceID, v.Storage, v.ID = "pve", "old-store", "pve/old-store/vm-9999-pvc-left"
	if err := b.reg.InsertVolume(ctx, v); err != nil {
		t.Fatal(err)
	}
	if code, msg, on = b.call(t, http.MethodPost, route, `{"rotate":true}`); code != 200 || on["leftToken"] != "" {
		t.Fatalf("rotate: %d %s", code, msg)
	}
	third := b.tokenID(t, "pve")
	want := []string{"/pool/pc-p1 ProxCloudCAPI", "/storage/nvme ProxCloudCSI", "/storage/old-store ProxCloudCSI"}
	if tokens, rows := b.pve.csi(); third == second || !slices.Equal(tokens, []string{third}) || !slices.Equal(rows, want) {
		t.Fatalf("after the rotation: %v %v", tokens, rows)
	}

	// Proxmox refuses a row: 409 with its words, no token left behind, the provider as it was.
	b.pve.refuse = "/storage/nvme"
	code, msg, _ = b.call(t, http.MethodPost, route, `{"rotate":true}`)
	if tokens, _ := b.pve.csi(); code != 409 || !strings.HasPrefix(msg, "Proxmox refused the gateway token: ") || !strings.HasSuffix(msg, "Run the managed-services script again as root on a node, then try again.") ||
		!slices.Equal(tokens, []string{third}) || b.tokenID(t, "pve") != third {
		t.Fatalf("a refused row: %d %s, tokens %v", code, msg, tokens)
	}
	b.pve.refuse = ""

	// The installer's token: wide rows of its own, so it is used as it is and never written; replaced, it is named.
	b.pve.add("csi@pve!gateway", "by-hand", map[string]string{"/pool": "ProxCloudCSI", "/storage": "ProxCloudCSI"})
	if code, msg, _ = b.call(t, http.MethodPut, "/admin/service/pve", `{"config":{"csiGatewayTokenId":"csi@pve!gateway"},"secret":{"csiGatewaySecret":"by-hand"}}`); code != 200 {
		t.Fatalf("a token by hand: %d %s", code, msg)
	}
	b.pve.writesNow()
	if code, msg, _ = b.call(t, http.MethodPost, route, ""); code != 200 || b.tokenID(t, "pve") != "csi@pve!gateway" || len(b.pve.writesNow()) != 0 {
		t.Fatalf("the installer's token was touched: %d %s", code, msg)
	}
	if code, msg, on = b.call(t, http.MethodPost, route, `{"rotate":true}`); code != 200 || on["leftToken"] != "csi@pve!gateway" {
		t.Fatalf("replacing the installer's token: %d %s", code, msg)
	}
	// One of another user, whose tokens the portal may not list: it cannot tell whether it is gone, so it is named. One
	// of csi@pve that only begins like the portal's stays as well.
	for _, foreign := range []string{"ops@pam!gw", "csi@pve!gateway-prod"} {
		b.pve.add(foreign, "by-hand", map[string]string{"/pool": "ProxCloudCSI", "/storage": "ProxCloudCSI"})
		if code, msg, _ = b.call(t, http.MethodPut, "/admin/service/pve", `{"config":{"csiGatewayTokenId":"`+foreign+`"},"secret":{"csiGatewaySecret":"by-hand"}}`); code != 200 {
			t.Fatalf("%s by hand: %d %s", foreign, code, msg)
		}
		if code, msg, on = b.call(t, http.MethodPost, route, `{"rotate":true}`); code != 200 || on["leftToken"] != foreign || !b.pve.has(foreign) {
			t.Fatalf("replacing %s: %d %s", foreign, code, msg)
		}
	}
}

// Without the listener, or with a certificate that is not for its host, nothing is minted and the operator reads what
// to do; the Check's row never fails, and the run's hook reports instead of failing.
func TestBlockVolumesWithoutAListener(t *testing.T) {
	ctx := context.Background()
	b := newBVRig(t, csigw.Endpoint{})
	code, msg, _ := b.call(t, http.MethodPost, "/admin/service/pve/block-volumes", "")
	if code != 409 || !strings.HasPrefix(msg, "The portal's gateway listener is off") || !strings.Contains(msg, "./proxcloud-up.sh install --cluster-gateway <address>") {
		t.Fatalf("listener off: %d %s", code, msg)
	}
	if note, err := b.admin.PlatformBlockVolumes(ctx, "pve", true); note != "" || err == nil || !strings.HasPrefix(err.Error(), "The portal's gateway listener is off") {
		t.Fatalf("the run's hook: %q %v", note, err)
	}
	b.existing(t, "pc-c-1", "0.1.12", "pve", nil)
	if code, msg, _ = b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/pc-c-1/block-volumes", ""); code != 409 || !strings.HasPrefix(msg, "The portal's gateway listener is off") {
		t.Fatalf("enable: %d %s", code, msg)
	}
	if code, msg, _ = b.call(t, http.MethodPost, "/project/p1/cloud/row-pc-c-1/action", `{"action":"ENABLE_BLOCK_VOLUMES"}`); code != 409 || msg != "Block volumes are not available for this cluster. Ask your platform operator." {
		t.Fatalf("the customer: %d %s", code, msg)
	}
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := csigw.EnsureSelfSigned(cert, key, "https://192.0.2.99:8444"); err != nil {
		t.Fatal(err)
	}
	b.tokens.Endpoint = csigw.Endpoint{URL: bvURL, CA: "CA", CertFile: cert}
	if code, msg, _ = b.call(t, http.MethodPost, "/admin/service/pve/block-volumes", ""); code != 409 || !strings.Contains(msg, "certificate is not for 192.0.2.7,") {
		t.Fatalf("a certificate for another host: %d %s", code, msg)
	}
	if tokens, _ := b.pve.csi(); len(tokens) != 0 {
		t.Fatalf("tokens: %v", tokens)
	}
	// The certificate is replaced in place while the API runs. Then the run of a fresh install: the hook mints; the next
	// one finds the token and mints nothing.
	if err := csigw.EnsureSelfSigned(cert, key, bvURL); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if note, err := b.admin.PlatformBlockVolumes(ctx, "pve", true); err != nil || !strings.HasPrefix(note, "Block volumes are on") {
			t.Fatalf("the run's hook: %q %v", note, err)
		}
	}
	if tokens, _ := b.pve.csi(); len(tokens) != 1 {
		t.Fatalf("tokens after two runs: %v", tokens)
	}
	// Its sibling reports alone.
	if _, err := b.admin.PlatformBlockVolumes(ctx, "pve2", false); err == nil || !strings.Contains(err.Error(), "has no gateway token yet") {
		t.Fatalf("without mint: %v", err)
	}
}

// The Check's row block-volumes is always there and never a failure: the addresses to open while the listener is off,
// what the install will do before it, and the button after it.
func TestBlockVolumesCheckRow(t *testing.T) {
	ctx := context.Background()
	b := newBVRig(t, csigw.Endpoint{})
	store := platformlife.NewStore(b.db, textcrypt.New("test-key"))
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	b.admin.SetPlatform(store)
	in := &platformlife.Installation{ID: "pi-1", ServiceID: "pve"}
	in.Spec.Network.Prefix, in.Spec.Seed.Address = "192.0.2.0/24", "192.0.2.5"
	in.Spec.Clusters = []platformlife.ClusterSpec{{Name: "platform", NodeRange: "192.0.2.16-192.0.2.31"}}
	row := func(want, text string) {
		t.Helper()
		checks, err := b.admin.PlatformPreflight(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if c := checks[len(checks)-1]; c.ID != "block-volumes" || c.Status != want || !strings.Contains(c.Message, text) {
			t.Fatalf("the row: %+v, want %s with %q", c, want, text)
		}
	}
	row("warn", "api.csiGateway.service.loadBalancerIP to a free address of your load balancer and api.csiGateway.allowedCIDRs to the addresses of those nodes (needs cert-manager).")
	row("warn", " The platform's nodes call it from 192.0.2.16/28. On a routed platform network the calls arrive from the Proxmox node's address.")
	row("warn", " A new cluster also gets a load balancer controller when the Kubernetes provider has a load balancer network and flavor saved.")
	b.tokens.Endpoint = csigw.Endpoint{URL: bvURL, CA: "CA"}
	row("ok", "The gateway listener is on at "+bvURL+". The install makes its Proxmox token. The platform's nodes call it from 192.0.2.16/28.")
	in.Status.BOM = &platformlife.BOMRef{}
	row("warn", "press Turn on block volumes on that provider's page.")
	if _, err := b.admin.PlatformBlockVolumes(ctx, "pve", true); err != nil {
		t.Fatal(err)
	}
	row("ok", "Default: std.")
	// A controller that never called, on an API that has been up long enough to know.
	if _, err := b.tokens.ControllerSecret(ctx, csigw.Credential{ID: "pc-c-1", ProjectID: "p1", ComputeServiceID: "pve", Pool: "pc-p1", Storages: []string{"nvme"}}); err != nil {
		t.Fatal(err)
	}
	row("ok", "Default: std.")
	old := time.Now().Add(-time.Hour).UTC()
	if _, err := b.db.C("csiGatewayCredential").SetByID(ctx, "pc-c-1", pgdoc.M{"createdAt": old}, nil); err != nil {
		t.Fatal(err)
	}
	row("ok", "Default: std.") // the API started a moment ago
	b.tokens.Started = old
	row("warn", "The controller of cluster pc-c-1 has not called the gateway for 15 minutes or more")
	row("warn", " The platform's nodes call it from 192.0.2.16/28.")
	if err := b.reg.Seen(ctx, "pc-c-1", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	row("ok", "Default: std.")
}

// Block volumes for existing clusters, by the operator and by the customer: each refusal says why and writes nothing,
// and the change is the classes, the gateway block and nothing else, on the cluster's own chart when it can.
func TestBlockVolumesForExistingClusters(t *testing.T) {
	ctx := context.Background()
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	enable := func(id, query string) (int, string, map[string]any) {
		return b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/"+id+"/block-volumes"+query, "")
	}
	own := func(id, data string) (int, string, map[string]any) {
		return b.call(t, http.MethodPost, "/project/p1/cloud/row-"+id+"/action", `{"action":"ENABLE_BLOCK_VOLUMES","data":`+data+`}`)
	}
	refused := func(what string, code int, msg, want string) {
		t.Helper()
		if code != 409 || !strings.Contains(msg, want) {
			t.Errorf("%s: %d %s, want 409 with %q", what, code, msg, want)
		}
	}
	rwx := map[string]any{"rwx": map[string]any{"server": "192.0.2.50", "share": "/mnt/x"}}
	gateway := map[string]any{"csi": map[string]any{"storageClasses": []any{map[string]any{"name": "std", "storage": "nvme"}}, "gateway": map[string]any{"secretName": "s"}}}
	older := map[string]any{"csi": map[string]any{"storageClasses": []any{map[string]any{"name": "std", "storage": "nvme"}}}}
	b.existing(t, "pc-c-none", "0.1.9", "pve", nil)
	b.existing(t, "pc-c-own", "0.1.9", "pve", nil)
	b.existing(t, "pc-c-old", "0.1.5", "pve", nil)
	b.existing(t, "pc-c-nfs", "0.1.9", "pve", rwx)
	b.existing(t, "pc-c-second", "0.1.9", "pve2", nil)
	b.existing(t, "pc-c-has", "0.1.9", "pve", gateway)
	b.existing(t, "pc-c-older", "0.1.9", "pve", older)
	b.existing(t, "pc-c-pool", "0.1.9", "pve", map[string]any{"pool": "elsewhere"})

	_, msg, _ := b.call(t, http.MethodGet, "/admin/service/k8s/k8s-clusters", "")
	for _, want := range []string{`"blockVolumes":"gateway","storageClasses":["std"],"rwx":false`, `"blockVolumes":"tenant","storageClasses":["std"],"rwx":false`, `"blockVolumes":"","storageClasses":[],"rwx":true`} {
		if !strings.Contains(msg, want) {
			t.Errorf("the list lacks %s: %s", want, msg)
		}
	}
	code, msg, _ := enable("pc-c-none", "")
	refused("no token", code, msg, "has no gateway token yet")
	for _, id := range []string{"pve", "pve2"} {
		if code, msg, _ = b.call(t, http.MethodPost, "/admin/service/"+id+"/block-volumes", ""); code != 200 {
			t.Fatalf("turn on %s: %d %s", id, code, msg)
		}
	}
	b.kube.appliedNow()

	code, msg, _ = enable("pc-c-has", "")
	refused("already", code, msg, "The cluster has block volumes already (StorageClass std).")
	code, msg, _ = enable("pc-c-older", "")
	refused("older controller", code, msg, "The cluster runs the older tenant-side controller")
	code, msg, _ = own("pc-c-older", `{}`)
	refused("older controller, customer", code, msg, "Block volumes are not available for this cluster.")
	code, msg, _ = enable("pc-c-pool", "")
	refused("pool", code, msg, "Cluster pc-c-pool has its workers in elsewhere, not the project's pool.")
	if code, _, _ = enable("pc-c-nothere", ""); code != 404 {
		t.Errorf("an unknown cluster: %d", code)
	}
	b.tenant.classes = []map[string]any{{"metadata": map[string]any{"name": "std"}}}
	code, msg, _ = enable("pc-c-none", "")
	refused("own class", code, msg, "The cluster already has a StorageClass or CSI driver named std: remove or rename it first.")
	b.tenant.classes, b.tenant.driver = nil, true
	code, msg, _ = own("pc-c-none", `{}`)
	refused("own driver", code, msg, "named csi.proxmox.sinextra.dev: remove or rename it first.")
	b.tenant.driver = false

	// The older annotation counts as well, and so does the NFS class a cluster is given and does not have yet. One it has
	// that is no default, by its owner's choice, does not.
	b.tenant.classes = []map[string]any{{"metadata": map[string]any{"name": "own", "annotations": map[string]any{"storageclass.beta.kubernetes.io/is-default-class": "true"}}}}
	code, msg, _ = enable("pc-c-none", "?dryRun=true")
	refused("beta annotation", code, msg, "The cluster's default StorageClass is own.")
	b.tenant.classes = nil
	code, msg, _ = enable("pc-c-nfs", "?dryRun=true")
	refused("NFS on its way", code, msg, "The cluster's default StorageClass is shared-file.")
	b.tenant.classes = []map[string]any{{"metadata": map[string]any{"name": "shared-file"}}}
	if code, msg, rep := enable("pc-c-nfs", "?dryRun=true"); code != 200 || rep["previousDefault"] != "" {
		t.Errorf("NFS that is no default: %d %s", code, msg)
	}

	// NFS is the default now: named, refused until somebody accepts the change, in a dry run too.
	b.tenant.classes = []map[string]any{{"metadata": map[string]any{"name": "shared-file", "creationTimestamp": "2026-12-01T00:00:00Z",
		"annotations": map[string]any{"storageclass.kubernetes.io/is-default-class": "true"}}}}
	code, msg, _ = enable("pc-c-nfs", "?dryRun=true")
	refused("NFS default", code, msg, "The cluster's default StorageClass is shared-file. With block volumes the default becomes std.")
	refused("NFS default", code, msg, "Send makeDefault=true to go on.")
	code, msg, _ = own("pc-c-nfs", `{"makeDefault":false}`)
	refused("NFS default, customer", code, msg, "Send makeDefault: true to go on.")
	if got := b.kube.appliedNow(); got != "" {
		t.Fatalf("a refusal applied %s", got)
	}
	if c, _ := b.reg.Credential(ctx, "pc-c-nfs"); c != nil {
		t.Fatal("a refusal minted a credential")
	}
	code, msg, rep := enable("pc-c-nfs", "?dryRun=true&makeDefault=true")
	if code != 200 || rep["previousDefault"] != "shared-file" || rep["defaultClass"] != "std" || rep["clusterChecked"] != true || rep["dryRun"] != true || b.kube.appliedNow() != "" {
		t.Fatalf("dry run: %d %s", code, msg)
	}
	code, msg, rep = own("pc-c-nfs", `{"makeDefault":true}`)
	if code != 200 || fmt.Sprint(rep["result"]) != "map[defaultClass:std storageClasses:[std]]" || b.kube.appliedNow() != "pc-c-nfs" {
		t.Fatalf("the customer turns it on: %d %s", code, msg)
	}
	if got := b.kube.csi(t, "pc-c-nfs"); !strings.Contains(got, `"storageClasses":[{"name":"std","storage":"nvme"}]`) || !strings.Contains(got, `"secretName":"pc-c-nfs-csi-gateway"`) {
		t.Fatalf("values: %s", got)
	}
	code, msg, _ = own("pc-c-nfs", `{"makeDefault":true}`)
	refused("twice", code, msg, "The cluster has block volumes already")
	b.tenant.classes = nil

	// The cluster's own chart stays. One without the services-side controller asks for the platform update first.
	if code, msg, rep = enable("pc-c-none", ""); code != 200 || rep["chartVersion"] != "0.1.9" || b.kube.chart("pc-c-none") != "0.1.9" || rep["previousDefault"] != "" {
		t.Fatalf("a cluster with nothing: %d %s", code, msg)
	}
	for who, ask := range map[string]func() (int, string, map[string]any){
		"operator": func() (int, string, map[string]any) { return enable("pc-c-old", "") },
		"customer": func() (int, string, map[string]any) { return own("pc-c-old", `{}`) },
	} {
		code, msg, _ = ask()
		refused("an older chart, "+who, code, msg, "The cluster runs platform chart 0.1.5; block volumes need 0.1.7 or later. Apply the platform update to 0.1.12 first")
	}
	if c, _ := b.reg.Credential(ctx, "pc-c-old"); c != nil || b.kube.chart("pc-c-old") != "0.1.5" {
		t.Fatalf("the refusal changed the cluster: chart %s, credential %+v", b.kube.chart("pc-c-old"), c)
	}
	// The token the cluster's controller holds is the registry's.
	if sec := b.kube.secret("pc-p1/pc-c-none-csi-gateway"); !strings.Contains(sec["config.yaml"], bvURL+"/api2/json") || !strings.Contains(sec["config.yaml"], "csi@proxcloud!pc-c-none") {
		t.Fatalf("controller Secret: %v", sec)
	}
	// Two Proxmox providers with one pool name: the one recorded at the create gets the classes and the rows.
	if code, msg, _ = enable("pc-c-second", ""); code != 200 || !strings.Contains(b.kube.csi(t, "pc-c-second"), `"storage":"sata"`) {
		t.Fatalf("a cluster on the second provider: %d %s %s", code, msg, b.kube.csi(t, "pc-c-second"))
	}
	if c, _ := b.reg.Credential(ctx, "pc-c-second"); c == nil || c.ComputeServiceID != "pve2" {
		t.Fatalf("its credential: %+v", c)
	}

	// A cluster on the older controller moves on the provider it was made on, and a dry run already gives the token its
	// rows there: without them Proxmox would hide the cluster's disks from the report. One without classes is sent here.
	b.existing(t, "pc-c-move", "0.1.9", "pve2", map[string]any{"csi": map[string]any{"storageClasses": []any{map[string]any{"name": "old", "storage": "sata"}}}})
	b.pve.mu.Lock()
	delete(b.pve.rows[b.tokenID(t, "pve2")], "/storage/sata")
	b.pve.mu.Unlock()
	b.pve.writesNow()
	code, msg, _ = b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/pc-c-move/csi-gateway?dryRun=true", "")
	if want := "/storage/sata ProxCloudCSI " + b.tokenID(t, "pve2"); code != 200 || !slices.Equal(b.pve.writesNow(), []string{want}) {
		t.Fatalf("dry run of the move: %d %s", code, msg)
	}
	b.existing(t, "pc-c-empty", "0.1.9", "pve", nil)
	code, msg, _ = b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/pc-c-empty/csi-gateway?dryRun=true", "")
	refused("nothing to move", code, msg, "nothing to migrate. To give it block volumes: POST /api/v1/admin/service/k8s/k8s-clusters/pc-c-empty/block-volumes")

	// A management cluster that does not answer is no missing cluster, for either, and in the other actions too.
	b.kube.mu.Lock()
	b.kube.down = true
	b.kube.mu.Unlock()
	for _, path := range []string{"block-volumes", "csi-gateway", "worker-firewall", "load-balancer"} {
		if code, msg, _ = b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/pc-c-own/"+path, ""); code != 502 {
			t.Errorf("%s on a dead management cluster: %d %s", path, code, msg)
		}
	}
	if code, msg, _ = own("pc-c-own", `{}`); code != 502 || strings.Contains(msg, "192.0.2.10") {
		t.Errorf("the customer on a dead management cluster: %d %s", code, msg)
	}
	b.kube.mu.Lock()
	b.kube.down = false
	b.kube.mu.Unlock()

	// The cluster's API does not answer: said, and only the operator may go on.
	b.closeTenant()
	code, msg, _ = enable("pc-c-own", "")
	refused("unread", code, msg, "Send skipClusterCheck=true to go on without this check")
	code, msg, _ = own("pc-c-own", `{"skipClusterCheck":true}`)
	refused("unread, customer", code, msg, "The portal cannot read this cluster: its API allowlist may leave the portal out.")
	if code, msg, rep = enable("pc-c-own", "?skipClusterCheck=true"); code != 200 || rep["clusterChecked"] != false {
		t.Fatalf("without the check: %d %s", code, msg)
	}

	// A project being deleted.
	b.existing(t, "pc-c-late", "0.1.9", "pve", nil)
	if _, err := b.db.C("project").SetByID(ctx, "p1", pgdoc.M{"status": project.StatusDeleteInProgress}, nil); err != nil {
		t.Fatal(err)
	}
	code, msg, _ = enable("pc-c-late", "?skipClusterCheck=true")
	refused("project deleting", code, msg, "The cluster's project is being deleted.")
}

// A new token while other things write: a cluster made meanwhile waits and has its pool on the new token, and a save
// of the provider that read the row before the rotation, or a form opened before it, does not bring the old one back.
func TestBlockVolumesRotationRaces(t *testing.T) {
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	const route = "/admin/service/pve/block-volumes"
	if code, msg, _ := b.call(t, http.MethodPost, route, ""); code != 200 {
		t.Fatalf("turn on: %d %s", code, msg)
	}
	first := b.tokenID(t, "pve")
	b.existing(t, "pc-c-1", "0.1.9", "pve", nil)
	done := make(chan string, 1)
	b.pve.onGrant = func() { // the rotation has read which clusters there are, and has not saved the new token yet
		go func() {
			code, msg, _ := b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/pc-c-1/block-volumes", "")
			done <- fmt.Sprint(code, " ", msg)
		}()
		time.Sleep(300 * time.Millisecond)
	}
	if code, msg, _ := b.call(t, http.MethodPost, route, `{"rotate":true}`); code != 200 {
		t.Fatalf("rotate: %d %s", code, msg)
	}
	if got := <-done; !strings.HasPrefix(got, "200 ") {
		t.Fatalf("the cluster's change: %s", got)
	}
	second := b.tokenID(t, "pve")
	if tokens, rows := b.pve.csi(); second == first || !slices.Equal(tokens, []string{second}) || !slices.Equal(rows, []string{"/pool/pc-p1 ProxCloudCAPI", "/storage/nvme ProxCloudCSI"}) {
		t.Fatalf("the new token lacks the cluster's pool: %v %v", tokens, rows)
	}

	// A form opened before the rotation sends the old id back; one for another field sends none.
	secret := func() string {
		cfg, _ := b.provider(t, "pve").PVECSIGatewayConfig()
		return cfg.TokenID + "=" + cfg.Secret
	}
	was := secret()
	for _, body := range []string{`{"config":{"csiGatewayTokenId":"` + first + `","defaultStorageProfile":"std"},"secret":{"csiGatewaySecret":""}}`, `{"config":{"poolPrefix":"pc-"}}`} {
		if code, msg, _ := b.call(t, http.MethodPut, "/admin/service/pve", body); code != 200 || secret() != was {
			t.Fatalf("a save of %s: %d %s, pair %s", body, code, msg, secret())
		}
	}
	// The save reads the row, then checks the storage profiles live; the token is rotated in between.
	es := b.provider(t, "pve")
	rotated := make(chan struct{})
	b.admin.SetProxmox(func(*externalservice.ExternalService) (*pve.Service, error) {
		if code, msg, _ := b.call(t, http.MethodPost, route, `{"rotate":true}`); code != 200 {
			t.Errorf("rotate during a save: %d %s", code, msg)
		}
		close(rotated)
		return pve.NewService(es.PVEConfig(), es.ID, es.PVEPoolPrefix())
	})
	code, msg, _ := b.call(t, http.MethodPut, "/admin/service/pve", `{"config":{"storageProfiles":{"std":{"storages":{"*":"nvme"}}}}}`)
	select {
	case <-rotated:
	default:
		t.Fatalf("the save did not go through a live check, so the test shows nothing: %d %s", code, msg)
	}
	if tokens, _ := b.pve.csi(); code != 200 || b.tokenID(t, "pve") == second || !slices.Equal(tokens, []string{b.tokenID(t, "pve")}) {
		t.Fatalf("the save brought the old token back: %d %s, %v, provider %s", code, msg, tokens, b.tokenID(t, "pve"))
	}
	if _, _, v := b.call(t, http.MethodGet, route, ""); v["available"] != true {
		t.Fatalf("after the race: %v", v)
	}
	// Taken away on purpose: id and secret both go.
	if code, msg, _ := b.call(t, http.MethodPut, "/admin/service/pve", `{"config":{"csiGatewayTokenId":""}}`); code != 200 || secret() != "=" {
		t.Fatalf("clearing: %d %s, pair %s", code, msg, secret())
	}
}

// The database may take the new pair and lose its answer: the provider then names the new token, which must not be
// deleted. When the outcome is not known neither token goes, and the operator reads which one is new.
func TestBlockVolumesTokenSaveLost(t *testing.T) {
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	const route = "/admin/service/pve/block-volumes"
	if code, msg, _ := b.call(t, http.MethodPost, route, ""); code != 200 {
		t.Fatalf("turn on: %d %s", code, msg)
	}
	first := b.tokenID(t, "pve")
	b.tokens.Save = func(ctx context.Context, id, token, secret string) error {
		return errors.Join(b.es.SetPVECSIGatewayToken(ctx, id, token, secret), errors.New("unexpected EOF"))
	}
	if code, msg, on := b.call(t, http.MethodPost, route, `{"rotate":true}`); code != 200 || on["available"] != true {
		t.Fatalf("a save whose answer was lost: %d %s", code, msg)
	}
	second := b.tokenID(t, "pve")
	if tokens, _ := b.pve.csi(); second == first || !slices.Equal(tokens, []string{second}) {
		t.Fatalf("tokens %v, the provider names %s", tokens, second)
	}

	b.tokens.Save = func(context.Context, string, string, string) error { return errors.New("unexpected EOF") }
	code, msg, _ := b.call(t, http.MethodPost, route, `{"rotate":true}`)
	tokens, _ := b.pve.csi()
	if code != 502 || len(tokens) != 2 || !slices.Contains(tokens, second) || b.tokenID(t, "pve") != second {
		t.Fatalf("a save that failed: %d %s, tokens %v, the provider names %s", code, msg, tokens, b.tokenID(t, "pve"))
	}
	if minted := tokens[1-slices.Index(tokens, second)]; !strings.Contains(msg, minted) {
		t.Fatalf("the error does not name %s: %s", minted, msg)
	}

	// The provider was deleted meanwhile: nothing can come to use the token, so it goes.
	b.tokens.Save = func(context.Context, string, string, string) error { return externalservice.ErrNotFound }
	if code, msg, _ = b.call(t, http.MethodPost, route, `{"rotate":true}`); code == 200 {
		t.Fatalf("a provider that is gone: %d %s", code, msg)
	}
	if after, _ := b.pve.csi(); !slices.Equal(after, tokens) {
		t.Fatalf("a token was left behind: %v, before %v", after, tokens)
	}
}

// The token's lock is not a transaction on the portal's connections: a pass that waits on Proxmox holds none of them.
func TestBlockVolumesLockLeavesThePool(t *testing.T) {
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	const route = "/admin/service/pve/block-volumes"
	if code, msg, _ := b.call(t, http.MethodPost, route, ""); code != 200 {
		t.Fatalf("turn on: %d %s", code, msg)
	}
	held := int32(-1)
	b.pve.onGrant = func() {
		// The audit row of the call before is written in the background: a connection it has comes back, one of the pass
		// would not.
		for end := time.Now().Add(2 * time.Second); held != 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			held = b.db.Pool.Stat().AcquiredConns()
		}
	}
	if code, msg, _ := b.call(t, http.MethodPost, route, `{"rotate":true}`); code != 200 {
		t.Fatalf("rotate: %d %s", code, msg)
	}
	if b.pve.onGrant != nil || held != 0 {
		t.Fatalf("%d connections of the portal's pool are held while Proxmox is asked", held)
	}
}

// A cluster deleted while its block volumes are turned on: it is never made again, and the credential goes with it. When
// its release has run before the mint, or nothing is left of it, that is here; while it is being deleted its release is
// still to come and nothing is released before.
func TestBlockVolumesClusterDeletedMeanwhile(t *testing.T) {
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	if code, msg, _ := b.call(t, http.MethodPost, "/admin/service/pve/block-volumes", ""); code != 200 {
		t.Fatalf("turn on: %d %s", code, msg)
	}
	deleting := func(id string) {
		b.kube.offerKube.mu.Lock()
		defer b.kube.offerKube.mu.Unlock()
		app := maps.Clone(b.kube.apps[id])
		app["metadata"] = maps.Clone(app["metadata"].(map[string]any))
		app["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-01T00:00:00Z"
		b.kube.apps[id] = app
	}
	for _, tc := range []struct {
		id      string
		onGrant func(id string) // the cluster was read, and its credential is not minted yet
		onApply func(id string) // the switch has read it for the last time before its apply
		revoked bool
		owner   bool // the customer's action, else the operator's
	}{
		{"pc-c-released", func(id string) { b.kube.remove(id, true) }, nil, true, false},
		{"pc-c-gone", nil, func(id string) { b.kube.remove(id, false) }, true, false},
		{"pc-c-gone-own", nil, func(id string) { b.kube.remove(id, false) }, true, true},
		{"pc-c-deleting", deleting, nil, false, false},
		{"pc-c-deleting-own", deleting, nil, false, true},
		{"pc-c-deleting-late", nil, deleting, false, false},
		{"pc-c-deleting-late-own", nil, deleting, false, true},
	} {
		b.existing(t, tc.id, "0.1.9", "pve", nil)
		b.kube.appliedNow()
		if tc.onGrant != nil {
			b.pve.mu.Lock()
			b.pve.rows[b.tokenID(t, "pve")] = map[string]string{} // so that every case writes a row
			b.pve.onGrant = func() { tc.onGrant(tc.id) }
			b.pve.mu.Unlock()
		}
		if tc.onApply != nil {
			b.kube.beforeApply = func() { tc.onApply(tc.id) }
		}
		path, body := "/admin/service/k8s/k8s-clusters/"+tc.id+"/block-volumes", ""
		if tc.owner { // the portal's row is still there
			path, body = "/project/p1/cloud/row-"+tc.id+"/action", `{"action":"ENABLE_BLOCK_VOLUMES"}`
		}
		if code, msg, _ := b.call(t, http.MethodPost, path, body); code != 404 || msg != "Cluster not found" {
			t.Fatalf("%s: %d %s", tc.id, code, msg)
		}
		if app, _ := b.kube.GetApplication(context.Background(), "", tc.id); b.pve.onGrant != nil || b.kube.beforeApply != nil ||
			app != nil && app["metadata"].(map[string]any)["deletionTimestamp"] == nil {
			t.Fatalf("%s: made again, or the delete did not run: %v", tc.id, app)
		}
		if c, err := b.reg.Credential(context.Background(), tc.id); err != nil || c == nil || (c.RevokedAt != nil) != tc.revoked {
			t.Fatalf("%s: its credential %+v %v, want revoked %v", tc.id, c, err, tc.revoked)
		}
	}
	// Gone or being deleted while the cluster's own API is read: no allowlist is to blame when the read fails for it, and
	// what a read that still works says (another default class here) is not for the caller to act on.
	b.tenant.classes = []map[string]any{{"metadata": map[string]any{"name": "nfs", "annotations": map[string]any{"storageclass.kubernetes.io/is-default-class": "true"}}}}
	for id, during := range map[string]func(id string){
		"pc-c-read-gone":     func(id string) { b.kube.remove(id, true) },
		"pc-c-read-deleting": deleting,
	} {
		operator := "/admin/service/k8s/k8s-clusters/" + id + "/block-volumes"
		for _, path := range []string{operator, operator + "?dryRun=true&makeDefault=true", "/project/p1/cloud/row-" + id + "/action"} {
			for _, answers := range []bool{false, true} {
				b.existing(t, id, "0.1.9", "pve", nil)
				b.tenant.onCall = func() bool { during(id); return answers }
				body := ""
				if strings.HasPrefix(path, "/project/") {
					body = `{"action":"ENABLE_BLOCK_VOLUMES"}`
				}
				code, msg, _ := b.call(t, http.MethodPost, path, body)
				if c, _ := b.reg.Credential(context.Background(), id); code != 404 || msg != "Cluster not found" || c != nil || b.tenant.onCall != nil {
					t.Errorf("%s, the read answers %v: %d %s, credential %+v", path, answers, code, msg, c)
				}
				if _, err := b.db.C("cloudResource").DeleteByID(context.Background(), "row-"+id); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	b.tenant.classes = nil
	// Gone while a write before the apply fails: Proxmox refuses the credential's row, or its Secret finds no namespace.
	for _, step := range []string{"grant", "secret"} {
		for _, owner := range []bool{false, true} {
			id := fmt.Sprintf("pc-c-%s-%v", step, owner)
			b.existing(t, id, "0.1.9", "pve", nil)
			if step == "grant" {
				b.pve.mu.Lock()
				b.pve.rows[b.tokenID(t, "pve")] = map[string]string{}
				b.pve.refuse, b.pve.onGrant = "/storage/nvme", func() { b.kube.remove(id, true) }
				b.pve.mu.Unlock()
			} else {
				b.kube.onSecret = func() error {
					b.kube.remove(id, true)
					return &kamajik8s.APIError{Status: 404, Message: "namespaces not found"}
				}
			}
			path, body := "/admin/service/k8s/k8s-clusters/"+id+"/block-volumes", ""
			if owner {
				path, body = "/project/p1/cloud/row-"+id+"/action", `{"action":"ENABLE_BLOCK_VOLUMES"}`
			}
			code, msg, _ := b.call(t, http.MethodPost, path, body)
			c, err := b.reg.Credential(context.Background(), id)
			if code != 404 || msg != "Cluster not found" || err != nil || c != nil && c.RevokedAt == nil || b.pve.onGrant != nil || b.kube.onSecret != nil {
				t.Errorf("%s: %d %s, credential %+v %v", id, code, msg, c, err)
			}
			b.pve.mu.Lock()
			b.pve.refuse = ""
			b.pve.mu.Unlock()
		}
	}
	// The delete starts before the apply, which is taken, and the management cluster does not answer after it: no success.
	b.existing(t, "pc-c-unread", "0.1.9", "pve", nil)
	down := func(v bool) { b.kube.mu.Lock(); b.kube.down = v; b.kube.mu.Unlock() }
	b.kube.beforeApply = func() { deleting("pc-c-unread") }
	b.kube.onApply = func() { down(true) }
	if code, msg, _ := b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/pc-c-unread/block-volumes", ""); code != 502 || msg != "The Kubernetes backend is unavailable. Try again later." {
		t.Fatalf("a change that cannot be read back: %d %s", code, msg)
	}
	down(false)
	// The move from the older controller answers the same, a dry run too. A cluster that is there and does not answer stays
	// a 502.
	for id, during := range map[string]func(id string){
		"pc-c-move-gone":     func(id string) { b.kube.remove(id, true) },
		"pc-c-move-deleting": deleting,
		"pc-c-move-live":     func(string) {},
	} {
		for _, query := range []string{"", "?dryRun=true"} {
			for _, answers := range []bool{false, true} {
				if id == "pc-c-move-live" && answers {
					continue // TestBlockVolumesMoveWaitsForTheController
				}
				b.existing(t, id, "0.1.9", "pve", map[string]any{"csi": map[string]any{"storageClasses": []any{map[string]any{"name": "old", "storage": "nvme"}}}})
				b.tenant.onCall = func() bool { during(id); return answers }
				want, text := 404, "Cluster not found"
				if id == "pc-c-move-live" {
					want, text = 502, "The tenant cluster is unavailable. Try again later."
				}
				if code, msg, _ := b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/"+id+"/csi-gateway"+query, ""); code != want || msg != text || b.tenant.onCall != nil {
					t.Errorf("the move of %s%s, the read answers %v: %d %s", id, query, answers, code, msg)
				}
				if _, err := b.db.C("cloudResource").DeleteByID(context.Background(), "row-"+id); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	// Gone before the customer asks, with the portal's row still there: the same answer, and no credential.
	b.existing(t, "pc-c-before", "0.1.9", "pve", nil)
	b.kube.remove("pc-c-before", true)
	code, msg, _ := b.call(t, http.MethodPost, "/project/p1/cloud/row-pc-c-before/action", `{"action":"ENABLE_BLOCK_VOLUMES"}`)
	if c, _ := b.reg.Credential(context.Background(), "pc-c-before"); code != 404 || msg != "Cluster not found" || c != nil {
		t.Fatalf("a cluster gone before: %d %s, credential %+v", code, msg, c)
	}
}

// The project's offer picks the classes as a create does: from the stores of the node a version's image names first. A
// version without a class there is named, and the create of it makes a cluster without block volumes.
func TestBlockVolumesOfferFollowsTheImageNode(t *testing.T) {
	ctx := context.Background()
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	if code, msg, _ := b.call(t, http.MethodPost, "/admin/service/pve/block-volumes", ""); code != 200 {
		t.Fatalf("turn on: %d %s", code, msg)
	}
	set := func(id string, m pgdoc.M) {
		t.Helper()
		if _, err := b.db.C("externalService").SetByID(ctx, id, m, nil); err != nil {
			t.Fatal(err)
		}
	}
	offers := func(want string) {
		t.Helper()
		if _, list, _ := b.call(t, http.MethodGet, "/project/p1/service", ""); !strings.Contains(list, `"kubernetesBlockVolumes":{`+want) {
			t.Errorf("the project's services, want %s: %s", want, list)
		}
	}
	// The image is on pve1, where the only profile with a store has an id that is no name. std is on pve2 alone.
	set("pve", pgdoc.M{"config.storageProfiles": pgdoc.M{"Fast_NVMe": pgdoc.M{"storages": pgdoc.M{"pve1": "nvme"}},
		"std": pgdoc.M{"storages": pgdoc.M{"pve2": "sata"}}}})
	offers(`"available":false,"existing":true,"message":"Clusters at this location get no block volumes.`)
	code, msg, id := b.create(t, "far")
	if c, _ := b.reg.Credential(ctx, id); code != 200 || c != nil || !strings.Contains(b.kube.csi(t, id), `"storageClasses":[]`) {
		t.Fatalf("a create: %d %s, credential %+v", code, msg, c)
	}
	// Another version is on pve2: its clusters have the class, and the customer reads which have none.
	set("k8s", pgdoc.M{"config.cluster.versions": pgdoc.M{"1.35.10": "pve1=9200", "1.36.2": "pve2=9300,pve1=9301"}})
	offers(`"available":false,"existing":true,"message":"Clusters with Kubernetes 1.35.10 at this location get no block volumes.`)
	set("k8s", pgdoc.M{"config.cluster.versions": pgdoc.M{"1.35.10": "pve2=9200,pve1=9201", "1.36.2": "pve2=9300"}})
	offers(`"available":true,"existing":true}`)
	code, msg, id = b.create(t, "near")
	if c, _ := b.reg.Credential(ctx, id); code != 200 || c == nil || !strings.Contains(b.kube.csi(t, id), `"storageClasses":[{"name":"std","storage":"sata"}]`) {
		t.Fatalf("a create where the store is: %d %s, credential %+v", code, msg, c)
	}
	// No version is offered: a create is refused, so there is nothing to promise.
	set("k8s", pgdoc.M{"config.cluster.versions": pgdoc.M{}})
	set("pve", pgdoc.M{"config.storageProfiles": pgdoc.M{"std": pgdoc.M{"storages": pgdoc.M{"*": "sata"}}}})
	offers(`"available":false,"existing":true,"message":"Clusters at this location get no block volumes.`)
	set("k8s", pgdoc.M{"config.cluster.versions": pgdoc.M{"1.35.10": "pve2=9200"}})
	// The only profile holds no boot disks: no cluster gets a class, new or existing.
	set("pve", pgdoc.M{"config.storageProfiles": pgdoc.M{"std": pgdoc.M{"bootDisk": false, "storages": pgdoc.M{"*": "sata"}}}})
	offers(`"available":false,"existing":false,"message":"Clusters at this location get no block volumes.`)
	if _, msg, _ := b.call(t, http.MethodGet, "/admin/service/pve/block-volumes", ""); !strings.Contains(msg, `"available":false,"code":"class_names","message":"No storage profile of pve-name can be a StorageClass: none holds boot disks.`) {
		t.Errorf("the operator's state without a profile for boot disks: %s", msg)
	}
	set("pve", pgdoc.M{"config.storageProfiles": pgdoc.M{"std": pgdoc.M{"storages": pgdoc.M{"pve2": "sata"}}}})
	// Shared workers: new clusters use the operator's token, and one without block volumes cannot be given them.
	set("k8s", pgdoc.M{"config.cluster.sharedWorkers": pgdoc.M{"pool": "shared", "bridge": "vmbr1", "gateway": "192.0.2.1", "prefix": 24, "first": "192.0.2.10", "last": "192.0.2.50"}})
	offers(`"available":true,"existing":false}`)
	b.existing(t, "pc-c-shared", "0.1.9", "pve", nil)
	if code, msg, _ := b.call(t, http.MethodPost, "/project/p1/cloud/row-pc-c-shared/action", `{"action":"ENABLE_BLOCK_VOLUMES"}`); code != 409 {
		t.Errorf("enable with shared workers: %d %s", code, msg)
	}
}

// A platform update onto a chart without the gateway's controller is a conflict that names the chart it needs, for the
// customer and the operator, and changes nothing.
func TestBlockVolumesKeepTheChartThatServesThem(t *testing.T) {
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	b.existing(t, "pc-c-has", "0.1.9", "pve", map[string]any{"csi": map[string]any{
		"storageClasses": []any{map[string]any{"name": "std", "storage": "nvme"}}, "gateway": map[string]any{"secretName": "s"}}})
	b.kube.appliedNow()
	if _, err := b.db.C("externalService").SetByID(context.Background(), "k8s", pgdoc.M{"config.argocd.chartVersion": "0.1.5"}, nil); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		"/project/p1/cloud/row-pc-c-has/action":               `{"action":"APPLY_PLATFORM_UPDATE"}`,
		"/admin/service/k8s/k8s-clusters/pc-c-has/bump-chart": "",
	} {
		code, msg, _ := b.call(t, http.MethodPost, path, body)
		if code != 409 || msg != "The cluster cannot move to platform chart 0.1.5: its block volumes need chart 0.1.7 or later." || b.kube.appliedNow() != "" {
			t.Errorf("%s: %d %s", path, code, msg)
		}
	}
}

// A storage profile's id becomes the StorageClass's name. One that Kubernetes does not take, or that the cluster's NFS
// class has, is left out before anything is minted, without reading the cluster too; with no other profile the change is
// refused, and every surface says that new clusters get none.
func TestBlockVolumesClassNames(t *testing.T) {
	ctx := context.Background()
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	if code, msg, _ := b.call(t, http.MethodPost, "/admin/service/pve/block-volumes", ""); code != 200 {
		t.Fatalf("turn on: %d %s", code, msg)
	}
	profiles := func(def string, slugs ...string) {
		t.Helper()
		m := pgdoc.M{}
		for _, slug := range slugs {
			m[slug] = pgdoc.M{"storages": pgdoc.M{"*": "nvme"}}
		}
		if _, err := b.db.C("externalService").SetByID(ctx, "pve", pgdoc.M{"config.storageProfiles": m, "config.defaultStorageProfile": def}, nil); err != nil {
			t.Fatal(err)
		}
	}
	rwx := map[string]any{"rwx": map[string]any{"server": "192.0.2.50", "share": "/mnt/x"}}
	b.existing(t, "pc-c-nfs", "0.1.9", "pve", rwx)
	b.existing(t, "pc-c-none", "0.1.9", "pve", nil)
	enable := func(id string) (int, string, map[string]any) {
		return b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/"+id+"/block-volumes?makeDefault=true&skipClusterCheck=true", "")
	}
	b.kube.appliedNow()
	state := func(want string) {
		t.Helper()
		if _, msg, _ := b.call(t, http.MethodGet, "/admin/service/pve/block-volumes", ""); !strings.Contains(msg, want) {
			t.Errorf("the state: %s, want %q", msg, want)
		}
	}

	profiles("shared-file", "shared-file")
	if code, msg, _ := enable("pc-c-nfs"); code != 409 || !strings.Contains(msg, "other than the NFS class's (shared-file)") {
		t.Errorf("only the NFS class's name: %d %s", code, msg)
	}
	profiles("Fast_NVMe", "Fast_NVMe")
	state(`"code":"class_names","message":"No storage profile of pve-name can be a StorageClass. Left out: Fast_NVMe.`)
	if code, msg, _ := enable("pc-c-none"); code != 409 || !strings.Contains(msg, "Left out: Fast_NVMe.") {
		t.Errorf("only a name Kubernetes refuses: %d %s", code, msg)
	}
	if _, list, _ := b.call(t, http.MethodGet, "/project/p1/service", ""); !strings.Contains(list, `"kubernetesBlockVolumes":{"available":false`) {
		t.Errorf("the project's services: %s", list)
	}
	for _, id := range []string{"pc-c-nfs", "pc-c-none"} {
		if c, _ := b.reg.Credential(ctx, id); c != nil || b.kube.appliedNow() != "" {
			t.Fatalf("a refusal changed %s: credential %+v", id, c)
		}
	}
	code, msg, id := b.create(t, "without") // as on a portal without the gateway
	if code != 200 || !strings.Contains(b.kube.csi(t, id), `"storageClasses":[]`) || b.kube.secret("pc-p1/"+kamaji.CSIGatewaySecretName(id)) != nil {
		t.Fatalf("a create: %d %s", code, msg)
	}

	profiles("shared-file", "shared-file")
	// The provider gives new clusters a dataset. Only a project with a NAS gets one, and with it the NFS class.
	if _, err := b.db.C("externalService").SetByID(ctx, "k8s", pgdoc.M{"config.cluster.rwxGiB": 10}, nil); err != nil {
		t.Fatal(err)
	}
	offers := func(want string) {
		t.Helper()
		if _, list, _ := b.call(t, http.MethodGet, "/project/p1/service", ""); !strings.Contains(list, `"kubernetesBlockVolumes":{"available":`+want+`,"existing":true`) {
			t.Errorf("the project's services, want available %s: %s", want, list)
		}
	}
	offers("true")
	code, msg, id = b.create(t, "no-nas")
	if c, _ := b.reg.Credential(ctx, id); code != 200 || c == nil || !strings.Contains(b.kube.csi(t, id), `"storageClasses":[{"name":"shared-file","storage":"nvme"}]`) {
		t.Fatalf("a create without a NAS: %d %s, credential %+v", code, msg, c)
	}
	mustInsert(t, b.db, "externalService", pgdoc.M{"_id": "nas", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "truenas", "apiUrl": (&exportNAS{}).serve(t, "p1"), "username": "u", "insecureTls": true, "parentDataset": "tank/shares"},
		"secret": pgdoc.M{"apiKey": textcrypt.New("test-key").Encrypt("k")}})
	if _, err := b.db.C("project").SetByID(ctx, "p1", pgdoc.M{"services": []any{
		pgdoc.M{"serviceId": "pve", "provider": "proxmox", "region": "r1", "pool": "pc-p1"}, pgdoc.M{"serviceId": "k8s", "provider": "kamaji", "region": "r1"},
		pgdoc.M{"serviceId": "nas", "provider": "truenas", "region": "r1"}}}, nil); err != nil {
		t.Fatal(err)
	}
	offers("false")
	code, msg, id = b.create(t, "nas")
	if c, _ := b.reg.Credential(ctx, id); code != 200 || c != nil || !strings.Contains(b.kube.csi(t, id), `"storageClasses":[]`) || !strings.Contains(b.kube.proxmox(t, id, "rwx"), "-k8s-"+id) {
		t.Fatalf("a create with a NAS: %d %s, credential %+v", code, msg, c)
	}

	profiles("Fast_NVMe", "Fast_NVMe", "shared-file", "std")
	state("holds boot disks (shared-file, std). Default: shared-file. Left out: Fast_NVMe.")
	for id, want := range map[string]string{"pc-c-nfs": "[std]", "pc-c-none": "[shared-file std]"} {
		if code, msg, rep := enable(id); code != 200 || fmt.Sprint(rep["storageClasses"]) != want {
			t.Errorf("%s: %d %s, want %s", id, code, msg, want)
		}
	}
}

// The project's list says apart what a new cluster gets, which goes on the first Proxmox provider, and whether an
// existing one may be given block volumes, which stays on its own provider and chart.
func TestBlockVolumesOnTheSecondProviderAlone(t *testing.T) {
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	b.existing(t, "pc-c-second", "0.1.9", "pve2", nil)
	says := func(want string) {
		t.Helper()
		if _, list, _ := b.call(t, http.MethodGet, "/project/p1/service", ""); !strings.Contains(list, `"kubernetesBlockVolumes":{"available":false,"existing":`+want+`,`) {
			t.Fatalf("the project's services, want existing %s: %s", want, list)
		}
	}
	says("false")
	if code, msg, _ := b.call(t, http.MethodPost, "/admin/service/pve2/block-volumes", ""); code != 200 {
		t.Fatalf("turn on: %d %s", code, msg)
	}
	says("true")
	// The chart new clusters get is no matter for one that runs a later chart.
	if _, err := b.db.C("externalService").SetByID(context.Background(), "k8s", pgdoc.M{"config.argocd.chartVersion": "0.1.5"}, nil); err != nil {
		t.Fatal(err)
	}
	says("true")
	if code, msg, _ := b.call(t, http.MethodPost, "/project/p1/cloud/row-pc-c-second/action", `{"action":"ENABLE_BLOCK_VOLUMES"}`); code != 200 {
		t.Fatalf("the customer: %d %s", code, msg)
	}
}

// The move from the older controller: refused while no controller could trust the gateway, and the old Secret and token
// stay until the new controller has called.
func TestBlockVolumesMoveWaitsForTheController(t *testing.T) {
	ctx := context.Background()
	b := newBVRig(t, csigw.Endpoint{URL: bvURL, CA: "CA"})
	move := func(id string) (int, string, map[string]any) {
		return b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/"+id+"/csi-gateway", "")
	}
	for _, id := range []string{"pc-c-1", "pc-c-2"} {
		b.existing(t, id, "0.1.9", "pve2", map[string]any{"csi": map[string]any{"storageClasses": []any{map[string]any{"name": "old", "storage": "sata"}}}})
		b.pve.add("csi@pve!"+id, "tenant-secret", nil)
	}
	b.tenant.secret = true
	untouched := func(what, id string) {
		t.Helper()
		if c, _ := b.reg.Credential(ctx, id); c != nil || b.kube.appliedNow() != "" || !b.tenant.secret || !b.pve.has("csi@pve!"+id) {
			t.Fatalf("%s: the cluster was changed (credential %+v)", what, c)
		}
	}
	b.kube.appliedNow()
	if code, msg, _ := move("pc-c-1"); code != 409 || !strings.Contains(msg, "press Turn on block volumes on that provider's page") {
		t.Fatalf("no token: %d %s", code, msg)
	}
	untouched("no token", "pc-c-1")
	if code, msg, _ := b.call(t, http.MethodPost, "/admin/service/pve2/block-volumes", ""); code != 200 {
		t.Fatalf("turn on: %d %s", code, msg)
	}
	dir := t.TempDir()
	cert := filepath.Join(dir, "tls.crt")
	if err := csigw.EnsureSelfSigned(cert, filepath.Join(dir, "tls.key"), "https://192.0.2.99:8444"); err != nil {
		t.Fatal(err)
	}
	b.gateway.Endpoint.CertFile = cert
	if code, msg, _ := move("pc-c-1"); code != 409 || !strings.Contains(msg, "certificate is not for 192.0.2.7,") {
		t.Fatalf("a certificate for another host: %d %s", code, msg)
	}
	untouched("a certificate for another host", "pc-c-1")
	b.gateway.Endpoint.CertFile = ""

	b.gateway.CallWait = time.Millisecond
	code, msg, rep := move("pc-c-1")
	if note, _ := rep["note"].(string); code != 200 || rep["switched"] != true || rep["tenantSecretDeleted"] != false || rep["tokenRevoked"] != false || !strings.Contains(note, "pc-c-1-csi-controller") {
		t.Fatalf("a controller that never called: %d %s", code, msg)
	}
	if !b.tenant.secret || !b.pve.has("csi@pve!pc-c-1") {
		t.Fatal("the old controller lost its Secret or token before the new one works")
	}
	if err := b.reg.Seen(ctx, "pc-c-1", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// Meanwhile the only profile got an id that names no class, and the provider pins an older chart: both are for new
	// clusters. This one keeps its class and its chart.
	set := func(id string, m pgdoc.M) {
		t.Helper()
		if _, err := b.db.C("externalService").SetByID(ctx, id, m, nil); err != nil {
			t.Fatal(err)
		}
	}
	set("pve2", pgdoc.M{"config.storageProfiles": pgdoc.M{"Fast_NVMe": pgdoc.M{"storages": pgdoc.M{"*": "sata"}}}, "config.defaultStorageProfile": "Fast_NVMe"})
	// And another cluster has its turn to replace its API servers: a first move would pin the provider's chart and has to wait, before
	// it writes anything. The clean-up pins nothing.
	set("k8s", pgdoc.M{"config.argocd.chartVersion": "0.3.1"})
	b.existing(t, "pc-c-3", "0.2.1", "pve2", nil)
	if code, msg, _ := b.call(t, http.MethodPost, "/admin/service/k8s/k8s-clusters/pc-c-3/bump-chart", ""); code != 200 {
		t.Fatalf("the other cluster's bump: %d %s", code, msg)
	}
	b.kube.appliedNow()
	if code, msg, _ := move("pc-c-2"); code != 409 || !strings.Contains(msg, "one cluster at a time") {
		t.Fatalf("a first move out of turn: %d %s", code, msg)
	}
	untouched("out of turn", "pc-c-2")
	if code, msg, rep = move("pc-c-1"); code != 200 || rep["tenantSecretDeleted"] != true || rep["tokenRevoked"] != true || rep["note"] != nil {
		t.Fatalf("again after its call: %d %s", code, msg)
	}
	if b.tenant.secret || b.pve.has("csi@pve!pc-c-1") {
		t.Fatal("the old controller's Secret or token is still there")
	}
	set("k8s", pgdoc.M{"config.argocd.chartVersion": "0.1.5"})
	if code, msg, _ = move("pc-c-1"); code != 200 {
		t.Fatalf("again with an older chart pinned: %d %s", code, msg)
	}

	b.tenant.secret = true
	b.kube.appliedNow()
	if code, msg, _ = move("pc-c-2"); code != 409 || !strings.Contains(msg, "pins cluster chart 0.1.5") {
		t.Fatalf("a first move would take the older chart: %d %s", code, msg)
	}
	untouched("an older chart", "pc-c-2")

	// A controller that calls while the move waits: done in one call.
	set("k8s", pgdoc.M{"config.argocd.chartVersion": "0.1.12"})
	b.gateway.CallWait = 30 * time.Second
	b.kube.onApply = func() {
		time.AfterFunc(500*time.Millisecond, func() { _ = b.reg.Seen(ctx, "pc-c-2", time.Now().UTC()) })
	}
	if code, msg, rep = move("pc-c-2"); code != 200 || rep["tokenRevoked"] != true || b.tenant.secret || b.pve.has("csi@pve!pc-c-2") || !strings.Contains(b.kube.csi(t, "pc-c-2"), `{"name":"old","storage":"sata"}`) {
		t.Fatalf("a controller that calls in time: %d %s", code, msg)
	}
}
