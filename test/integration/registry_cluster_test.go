//go:build integration

package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
)

const pullSecretPath = "/api/v1/namespaces/shop/secrets/proxcloud-registry"

// tenantAPI is the API of a customer's cluster with the namespaces shop and web, as far as a Secret needs it.
type tenantAPI struct {
	mu      sync.Mutex
	secrets map[string]pgdoc.M // by path
	version int
	writes  int
	// before answers a request instead of the cluster when it returns a status.
	before func(r *http.Request) int
	// beforeRead runs once, before a read of the Secret; afterRead once, between the read and its answer.
	beforeRead, afterRead func()
}

// once runs *hook without the lock of a, and never again.
func (a *tenantAPI) once(hook *func()) {
	if then := *hook; then != nil {
		*hook = nil
		a.mu.Unlock()
		then()
		a.mu.Lock()
	}
}

func (a *tenantAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if a.before != nil {
		if status := a.before(r); status != 0 {
			answer(status, pgdoc.M{"kind": "Status", "message": "the test says no"})
			return
		}
	}
	if r.Method == http.MethodGet {
		a.once(&a.beforeRead)
		status, body := http.StatusNotFound, []byte(`{"message":"secrets not found"}`)
		if s := a.secrets[r.URL.Path]; s != nil {
			status = http.StatusOK
			body, _ = json.Marshal(s)
		}
		a.once(&a.afterRead)
		answer(status, json.RawMessage(body))
		return
	}
	var in map[string]any
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		answer(http.StatusBadRequest, pgdoc.M{"message": err.Error()})
		return
	}
	path, md := r.URL.Path, in["metadata"].(map[string]any)
	if r.Method == http.MethodPost {
		path += "/" + md["name"].(string)
	}
	old := a.secrets[path]
	switch {
	case !strings.HasPrefix(path, "/api/v1/namespaces/shop/") && !strings.HasPrefix(path, "/api/v1/namespaces/web/"):
		answer(http.StatusNotFound, pgdoc.M{"message": "namespaces not found"})
		return
	case r.Method == http.MethodPost && old != nil,
		r.Method == http.MethodPut && (old == nil || old["metadata"].(map[string]any)["resourceVersion"] != md["resourceVersion"]):
		answer(http.StatusConflict, pgdoc.M{"message": "conflict"})
		return
	case r.Method != http.MethodPost && r.Method != http.MethodPut:
		answer(http.StatusMethodNotAllowed, pgdoc.M{"message": r.Method})
		return
	}
	data, _ := in["data"].(map[string]any)
	data = maps.Clone(data)
	if data == nil {
		data = map[string]any{}
	}
	for k, v := range in["stringData"].(map[string]any) {
		data[k] = base64.StdEncoding.EncodeToString([]byte(v.(string)))
	}
	delete(in, "stringData")
	in["data"] = data
	a.version++
	a.writes++
	md["resourceVersion"] = fmt.Sprint(a.version)
	a.secrets[path] = in
	answer(http.StatusOK, in)
}

// goneKubeAPI is a management cluster that knows the control planes' kubeconfig and no Application.
type goneKubeAPI struct{ *kubeconfigAPI }

func (goneKubeAPI) GetApplication(context.Context, string, string) (map[string]any, error) {
	return nil, nil
}

type clusterFixture struct {
	*regFixture
	api  *tenantAPI
	kube *kubeconfigAPI
}

// newClusterFixture adds a Kubernetes cluster to each project: c-a in pa and c-b in pb, both behind one API.
func newClusterFixture(t *testing.T) *clusterFixture {
	t.Helper()
	f := &clusterFixture{regFixture: newRegFixture(t), api: &tenantAPI{secrets: map[string]pgdoc.M{}}}
	srv := httptest.NewTLSServer(f.api)
	t.Cleanup(srv.Close)
	kc, err := kamajik8s.BuildKubeconfig("tenant", srv.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), "admin")
	if err != nil {
		t.Fatal(err)
	}
	f.kube = &kubeconfigAPI{tcp: map[string]any{"metadata": map[string]any{"name": "tcp"}}, secret: map[string][]byte{"admin.conf": []byte(kc)}}
	f.h.SetKamaji(func(es *externalservice.ExternalService) (*kamaji.Service, error) {
		return kamaji.NewWithAPI(goneKubeAPI{f.kube}, es.KamajiConfig(), es.ID), nil
	})
	mustInsert(t, f.db, "externalService", pgdoc.M{"_id": "k8s", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "kamaji", "region": "az1"}})
	for id, proj := range map[string]string{"c-a": "pa", "c-b": "pb"} {
		mustInsert(t, f.db, "cloudResource", pgdoc.M{"_id": id, "serviceId": "k8s", "projectId": proj, "type": cloud.TypeKubernetesCluster,
			"externalId": "pc-" + id, "data": pgdoc.M{"cluster": pgdoc.M{"name": "prod"}}})
	}
	return f
}

func (f *clusterFixture) use(sub, proj, cluster, namespace string) (int, string) {
	return f.do(sub, http.MethodPost, "/project/"+proj+"/registry/cluster-access", fmt.Sprintf(`{"clusterId":%q,"namespace":%q}`, cluster, namespace))
}

// login is what a kubelet reads from the Secret for an image of project pa.
func (f *clusterFixture) login(path string) (user, password string) {
	f.t.Helper()
	f.api.mu.Lock()
	defer f.api.mu.Unlock()
	data, _ := f.api.secrets[path]["data"].(map[string]any)
	raw, _ := data[".dockerconfigjson"].(string)
	file, _ := base64.StdEncoding.DecodeString(raw)
	var cfg struct {
		Auths map[string]struct{ Username, Password, Auth string }
	}
	_ = json.Unmarshal(file, &cfg)
	entry, ok := cfg.Auths[regHost+"/pa"]
	if auth, _ := base64.StdEncoding.DecodeString(entry.Auth); !ok || len(cfg.Auths) != 1 || string(auth) != entry.Username+":"+entry.Password {
		f.t.Fatalf("the Secret holds no login for the project's images: %s", file)
	}
	return entry.Username, entry.Password
}

func (f *clusterFixture) tokens(proj string) []pgdoc.M {
	f.t.Helper()
	var rows []pgdoc.M
	if err := f.db.C("registry_tokens").Find(f.t.Context(), pgdoc.M{"projectId": proj}, &rows); err != nil {
		f.t.Fatal(err)
	}
	return rows
}

// The namespace gets a Secret that pulls and cannot push. Its token is in the project's list under the cluster's name and
// nowhere in an answer. A second call puts a new one there and ends the old one; another namespace keeps its own.
func TestRegistryUseInCluster(t *testing.T) {
	f := newClusterFixture(t)
	code, body := f.use(sbxA, "pa", "c-a", "shop")
	if code != http.StatusOK {
		t.Fatalf("use in cluster: %d %s", code, body)
	}
	secret := f.api.secrets[pullSecretPath]
	if secret["type"] != "kubernetes.io/dockerconfigjson" || secret["metadata"].(map[string]any)["labels"].(map[string]any)["app.kubernetes.io/managed-by"] != "proxcloud" {
		t.Fatalf("Secret %v", secret)
	}
	user, first := f.login(pullSecretPath)
	if strings.Contains(body, first) || !strings.Contains(body, `"secretName":"proxcloud-registry"`) {
		t.Fatalf("answer %s", body)
	}
	if code, _, msg, claims := f.pass(user, first, regHost, scopeOf("pa/app", "pull")); code != http.StatusOK || len(claims.Access) != 1 || claims.Portal.Kind != "cluster" {
		t.Fatalf("pull with the Secret: %d %s %+v", code, msg, claims)
	}
	code, _, msg, _ := f.pass(user, first, regHost, scopeOf("pa/app", "pull,push"))
	f.want("a push", code, http.StatusForbidden, msg, "may only pull")
	code, _, msg, _ = f.pass(user, first, regHost, scopeOf("pb/app", "pull"))
	f.want("another project's image", code, http.StatusForbidden, msg, "no access to the repository")

	_, list := f.do(sbxA, http.MethodGet, "/project/pa/registry/tokens", "")
	if !strings.Contains(list, `"name":"prod / shop"`) || strings.Contains(list, first) {
		t.Fatalf("list %s", list)
	}

	// What the customer added to the Secret stays.
	f.api.secrets[pullSecretPath]["metadata"].(map[string]any)["annotations"] = map[string]any{"example.org/copy": "yes"}
	if code, body := f.use(sbxA, "pa", "c-a", "web"); code != http.StatusOK {
		t.Fatalf("another namespace: %d %s", code, body)
	}
	if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK {
		t.Fatalf("again: %d %s", code, body)
	}
	if f.api.secrets[pullSecretPath]["metadata"].(map[string]any)["annotations"] == nil {
		t.Error("the customer's annotation is gone")
	}
	_, second := f.login(pullSecretPath)
	_, web := f.login("/api/v1/namespaces/web/secrets/proxcloud-registry")
	code, _, msg, _ = f.pass(user, first, regHost)
	f.want("the replaced token", code, http.StatusUnauthorized, msg, "revoked")
	for what, token := range map[string]string{"the new token": second, "the other namespace's": web} {
		if code, _, msg, _ := f.pass(user, token, regHost); code != http.StatusOK {
			t.Errorf("%s: %d %s", what, code, msg)
		}
	}
	if n := len(f.tokens("pa")); n != 2 {
		t.Errorf("%d tokens, want one of each namespace", n)
	}
	events := func(action string) int64 {
		n, err := f.db.C("auditEvent").Count(t.Context(), pgdoc.M{"resourceMetadata.field": "registryToken", "projectId": "pa", "action": action})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for deadline := time.Now().Add(5 * time.Second); events("CREATE") != 3 || events("DELETE") != 1; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("audit: %d made, %d revoked, want 3 and 1", events("CREATE"), events("DELETE"))
		}
	}
	// Revoked in the list, it is out.
	if code, body := f.do(sbxA, http.MethodDelete, "/project/pa/registry/tokens/"+hashOf(second), ""); code != http.StatusOK {
		t.Fatalf("revoke: %d %s", code, body)
	}
	code, _, msg, _ = f.pass(user, second, regHost)
	f.want("a revoked token", code, http.StatusUnauthorized, msg, "revoked")
}

// Whatever is refused leaves no token behind, and nothing changed in the cluster.
func TestRegistryUseInClusterRefusals(t *testing.T) {
	f := newClusterFixture(t)
	mustInsert(t, f.db, "cloudResource", pgdoc.M{"_id": "vm", "serviceId": "sbx", "projectId": "pa", "type": cloud.TypeServer, "externalId": "1"})
	mustInsert(t, f.db, "users", pgdoc.M{"sub": "reader", "email": "reader@example.org"})
	mustInsert(t, f.db, "roleDefinition", pgdoc.M{"_id": "ro", "organizationId": "oa", "name": "READER", "permissions": []string{"project:read", "project:cloud_resource:read"}})
	mustInsert(t, f.db, "organization_members", pgdoc.M{"organizationId": "oa", "sub": "reader", "roles": []string{"READER"}})
	if _, err := f.db.C("project").PushToArray(t.Context(), pgdoc.M{"_id": "pa"}, "memberships", pgdoc.M{"sub": "reader", "role": project.RoleMember}); err != nil {
		t.Fatal(err)
	}
	refuse := func(what, sub, proj, cluster, namespace string, want int, wantMsg string) {
		t.Helper()
		writes := f.api.writes
		code, body := f.use(sub, proj, cluster, namespace)
		f.want(what, code, want, body, wantMsg)
		if n := len(f.tokens(proj)); n != 0 || f.api.writes != writes {
			t.Errorf("%s: %d tokens, %d writes left behind", what, n, f.api.writes-writes)
		}
	}
	refuse("another project's cluster", sbxA, "pa", "c-b", "shop", http.StatusNotFound, "Kubernetes cluster not found")
	refuse("another tenant's project", sbxB, "pa", "c-a", "shop", http.StatusNotFound, "")
	refuse("a member who may only read", "reader", "pa", "c-a", "shop", http.StatusForbidden, "")
	refuse("a server", sbxA, "pa", "vm", "shop", http.StatusNotFound, "Kubernetes cluster not found")
	refuse("an unknown cluster", sbxA, "pa", "x", "shop", http.StatusNotFound, "Kubernetes cluster not found")
	for _, ns := range []string{"", "Shop", "-shop", "shop/secrets/x", "../kube-system", "shop?x=1", strings.Repeat("a", 64)} {
		refuse("the namespace "+ns, sbxA, "pa", "c-a", ns, http.StatusBadRequest, "lowercase letters")
	}
	refuse("a namespace that is not there", sbxA, "pa", "c-a", "shopp", http.StatusConflict, "no namespace shopp")

	foreign := func(typ string, labels map[string]any) pgdoc.M {
		return pgdoc.M{"type": typ, "metadata": map[string]any{"name": "proxcloud-registry", "namespace": "shop", "resourceVersion": "7", "labels": labels},
			"data": map[string]any{"k": "dg=="}}
	}
	for what, s := range map[string]pgdoc.M{
		"a Secret somebody else made":    foreign("kubernetes.io/dockerconfigjson", map[string]any{"app.kubernetes.io/managed-by": "Helm"}),
		"a Secret without labels":        foreign("kubernetes.io/dockerconfigjson", nil),
		"a Secret of another type of us": foreign("Opaque", map[string]any{"app.kubernetes.io/managed-by": "proxcloud"}),
	} {
		f.api.secrets[pullSecretPath] = s
		refuse(what, sbxA, "pa", "c-a", "shop", http.StatusConflict, "that the portal did not make")
	}
	delete(f.api.secrets, pullSecretPath)

	on := func(method string, status int) func(*http.Request) int {
		return func(r *http.Request) int {
			if r.Method == method {
				return status
			}
			return 0
		}
	}
	f.api.before = on(http.MethodPost, http.StatusForbidden)
	refuse("the cluster refuses the Secret", sbxA, "pa", "c-a", "shop", http.StatusConflict, "The cluster refused the Secret: the test says no")
	f.api.before = on(http.MethodPost, http.StatusConflict)
	refuse("a Secret that came in between", sbxA, "pa", "c-a", "shop", http.StatusConflict, "changed at the same moment")
	f.api.before = on(http.MethodGet, http.StatusServiceUnavailable)
	refuse("a cluster that does not answer", sbxA, "pa", "c-a", "shop", http.StatusConflict, "The portal cannot reach this cluster")
	f.api.before = nil
	kc := f.kube.secret
	f.kube.secret = nil
	refuse("a cluster still being made", sbxA, "pa", "c-a", "shop", http.StatusConflict, "The portal cannot reach this cluster")
	f.kube.secret = kc

	set := func(table, id string, v pgdoc.M) {
		t.Helper()
		if _, err := f.db.C(table).SetByID(t.Context(), id, v, nil); err != nil {
			t.Fatal(err)
		}
	}
	set("project", "pa", pgdoc.M{"status": project.StatusDisabled})
	refuse("a suspended project", sbxA, "pa", "c-a", "shop", http.StatusConflict, "")
	set("project", "pa", pgdoc.M{"status": project.StatusEnabled})
	set("externalService", "reg", pgdoc.M{"status": externalservice.StatusDisabled})
	refuse("a disabled registry", sbxA, "pa", "c-a", "shop", http.StatusConflict, "disabled by the platform operator")
	set("externalService", "reg", pgdoc.M{"status": externalservice.StatusPublic})
	if _, err := f.db.C("project").PullFromArray(t.Context(), pgdoc.M{"_id": "pa"}, "services", pgdoc.M{"serviceId": "reg"}); err != nil {
		t.Fatal(err)
	}
	refuse("a project without a registry", sbxA, "pa", "c-a", "shop", http.StatusNotFound, "no container registry")
}

// A write whose answer is lost may have been taken: the token in the Secret works then, and so does the old one, until
// the next call clears up.
func TestRegistryUseInClusterLostAnswer(t *testing.T) {
	f := newClusterFixture(t)
	if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK {
		t.Fatalf("first: %d %s", code, body)
	}
	_, first := f.login(pullSecretPath)
	f.api.before = func(r *http.Request) int {
		if r.Method == http.MethodPut {
			return http.StatusGatewayTimeout
		}
		return 0
	}
	code, body := f.use(sbxA, "pa", "c-a", "shop")
	f.want("a lost answer", code, http.StatusConflict, body, "cannot reach this cluster")
	if code, _, msg, _ := f.pass("token", first, regHost); code != http.StatusOK || len(f.tokens("pa")) != 2 {
		t.Fatalf("the Secret's token after a lost answer: %d %s, %d tokens", code, msg, len(f.tokens("pa")))
	}
	f.api.before = nil
	if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK || len(f.tokens("pa")) != 1 {
		t.Fatalf("next call: %d %s, %d tokens", code, body, len(f.tokens("pa")))
	}
}

// Somebody in the cluster changes the Secret between the portal's read and its write, for a namespace with and without a
// Secret: the call is refused, ends its own token, and leaves the Secret and the token before.
func TestRegistryUseInClusterOvertaken(t *testing.T) {
	f := newClusterFixture(t)
	for i, has := range []string{"no Secret", "a Secret"} {
		f.api.afterRead = func() {
			f.api.mu.Lock()
			defer f.api.mu.Unlock()
			f.api.version++
			s := f.api.secrets[pullSecretPath]
			if s == nil {
				s = pgdoc.M{"type": "kubernetes.io/dockerconfigjson", "metadata": map[string]any{"name": "proxcloud-registry", "namespace": "shop",
					"labels": map[string]any{"app.kubernetes.io/managed-by": "proxcloud"}}}
				f.api.secrets[pullSecretPath] = s
			}
			s["metadata"].(map[string]any)["resourceVersion"] = fmt.Sprint(f.api.version)
		}
		code, body := f.use(sbxA, "pa", "c-a", "shop")
		f.want(has, code, http.StatusConflict, body, "changed at the same moment")
		if n := len(f.tokens("pa")); n != i {
			t.Fatalf("%s: %d tokens, want %d", has, n, i)
		}
		if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK || len(f.tokens("pa")) != 1 {
			t.Fatalf("%s, again: %d %s, %d tokens", has, code, body, len(f.tokens("pa")))
		}
	}
}

// A second call for the cluster while one runs, wherever that one is: it is refused, and the first ends every token but
// the one in the Secret.
func TestRegistryUseInClusterOneAtATime(t *testing.T) {
	f := newClusterFixture(t)
	if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK {
		t.Fatalf("first: %d %s", code, body)
	}
	other := func() {
		code, body := f.use(sbxA, "pa", "c-a", "shop")
		f.want("a second call", code, http.StatusConflict, body, "Another request for this cluster is running")
	}
	for when, hook := range map[string]*func(){"before the read": &f.api.beforeRead, "after the read": &f.api.afterRead} {
		*hook = other
		if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK || *hook != nil {
			t.Fatalf("%s: %d %s", when, code, body)
		}
		f.onlyToken(when)
	}
	for round := range 5 {
		var done atomic.Int32
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				if code, _ := f.use(sbxA, "pa", "c-a", "shop"); code == http.StatusOK {
					done.Add(1)
				}
			})
		}
		wg.Wait()
		if done.Load() == 0 {
			t.Fatalf("round %d: nobody got through", round)
		}
		f.onlyToken(fmt.Sprintf("round %d", round))
	}
}

// onlyToken: the Secret's token works, and the project has no other.
func (f *clusterFixture) onlyToken(what string) {
	f.t.Helper()
	_, token := f.login(pullSecretPath)
	if code, _, msg, _ := f.pass("token", token, regHost); code != http.StatusOK || len(f.tokens("pa")) != 1 {
		f.t.Fatalf("%s: the Secret's token: %d %s, %d tokens", what, code, msg, len(f.tokens("pa")))
	}
}

// The database refuses to delete a token. Twice, and nobody notices. For good, and the answer says what was done and what
// was not, after a write the cluster took and after one it refused; the Secret's token works, and the next call clears up.
func TestRegistryUseInClusterTokenNotEnded(t *testing.T) {
	f := newClusterFixture(t)
	ctx := t.Context()
	failures := func(n int) {
		t.Helper()
		// A sequence counts on when the statement that asked it is rolled back.
		if _, err := f.db.Pool.Exec(ctx, fmt.Sprintf(`CREATE SEQUENCE IF NOT EXISTS del_tries; ALTER SEQUENCE del_tries RESTART;
CREATE OR REPLACE FUNCTION del_fails() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
  IF nextval('del_tries') <= %d THEN RAISE EXCEPTION 'the test says no'; END IF; RETURN NULL; END $$;
CREATE OR REPLACE TRIGGER del_fails BEFORE DELETE ON registry_tokens FOR EACH STATEMENT EXECUTE FUNCTION del_fails()`, n)); err != nil {
			t.Fatal(err)
		}
	}
	if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK {
		t.Fatalf("first: %d %s", code, body)
	}
	failures(2)
	if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK {
		t.Fatalf("a database that is away for a moment: %d %s", code, body)
	}
	f.onlyToken("a database that is away for a moment")

	_, old := f.login(pullSecretPath)
	failures(1000)
	code, body := f.use(sbxA, "pa", "c-a", "shop")
	f.want("the write taken", code, http.StatusServiceUnavailable, body, "has its new login, but the one before could not be ended")
	_, token := f.login(pullSecretPath)
	if code, _, msg, _ := f.pass("token", token, regHost); code != http.StatusOK || token == old || len(f.tokens("pa")) != 2 {
		t.Fatalf("the Secret's token: %d %s, %d tokens", code, msg, len(f.tokens("pa")))
	}
	f.api.before = func(r *http.Request) int {
		if r.Method == http.MethodPut {
			return http.StatusForbidden
		}
		return 0
	}
	code, body = f.use(sbxA, "pa", "c-a", "shop")
	f.want("the write refused", code, http.StatusServiceUnavailable, body, "the test says no. The login made for it could not be deleted")
	if n := len(f.tokens("pa")); n != 3 {
		t.Fatalf("%d tokens, want 3", n)
	}
	f.api.before = nil
	failures(0)
	if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK {
		t.Fatalf("next call: %d %s", code, body)
	}
	f.onlyToken("next call")
}

// Two providers can have a cluster of the same id. A login, its replacement, its end and the check of its cluster are
// about one of them; a cluster that a sync lost and found again keeps its login.
func TestRegistryUseInClusterSameIDTwice(t *testing.T) {
	f := newClusterFixture(t)
	mustInsert(t, f.db, "externalService", pgdoc.M{"_id": "k8s2", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "kamaji", "region": "az2"}})
	twin := pgdoc.M{"_id": "twin", "serviceId": "k8s2", "projectId": "pa", "type": cloud.TypeKubernetesCluster, "externalId": "pc-c-a"}
	mustInsert(t, f.db, "cloudResource", twin)
	give := func(cluster string) string {
		t.Helper()
		if code, body := f.use(sbxA, "pa", cluster, "shop"); code != http.StatusOK {
			t.Fatalf("%s: %d %s", cluster, code, body)
		}
		_, token := f.login(pullSecretPath)
		return token
	}
	tokens := map[string]string{"the first": give("c-a"), "the twin": give("twin")}
	check := func(when string, want map[string]int) {
		t.Helper()
		for who, status := range want {
			if code, _, msg, _ := f.pass("token", tokens[who], regHost); code != status {
				t.Errorf("%s: the login of %s: %d %s, want %d", when, who, code, msg, status)
			}
		}
	}
	check("both have one", map[string]int{"the first": http.StatusOK, "the twin": http.StatusOK})
	row, err := f.rows.FindByID(t.Context(), "twin")
	if err != nil || row == nil {
		t.Fatal(row, err)
	}
	if err := f.rows.DeleteAndArchive(t.Context(), row, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	check("a sync lost the twin", map[string]int{"the first": http.StatusOK, "the twin": http.StatusUnauthorized})
	twin["_id"] = "twin-again"
	mustInsert(t, f.db, "cloudResource", twin)
	check("a sync found it again", map[string]int{"the first": http.StatusOK, "the twin": http.StatusOK})
	if code, body := f.do(sbxA, http.MethodDelete, "/project/pa/cloud/twin-again", ""); code != http.StatusAccepted {
		t.Fatalf("delete: %d %s", code, body)
	}
	check("the twin deleted", map[string]int{"the first": http.StatusOK, "the twin": http.StatusUnauthorized})
	if n := len(f.tokens("pa")); n != 1 {
		t.Errorf("%d tokens, want the first cluster's", n)
	}
}

// The cluster is deleted while the call runs, or the new token is revoked: no success is reported and no token is left.
func TestRegistryUseInClusterDeletedMeanwhile(t *testing.T) {
	f := newClusterFixture(t)
	ctx := t.Context()
	cluster := func(id string) {
		t.Helper()
		mustInsert(t, f.db, "cloudResource", pgdoc.M{"_id": id, "serviceId": "k8s", "projectId": "pa", "type": cloud.TypeKubernetesCluster, "externalId": "pc-" + id})
	}
	refused := func(what, id string, status int, msg string, writes int) {
		t.Helper()
		before := f.api.writes
		code, body := f.use(sbxA, "pa", id, "shop")
		f.want(what, code, status, body, msg)
		if n := len(f.tokens("pa")); n != 0 || f.api.writes-before != writes {
			t.Errorf("%s: %d tokens left, %d writes, want 0 and %d", what, n, f.api.writes-before, writes)
		}
		f.api.before = nil
	}
	remove := func(id string) {
		if code, body := f.do(sbxA, http.MethodDelete, "/project/pa/cloud/"+id, ""); code != http.StatusAccepted {
			t.Errorf("delete %s: %d %s", id, code, body)
		}
	}
	// onWrite runs then while the cluster takes the Secret.
	onWrite := func(then func()) {
		f.api.before = func(r *http.Request) int {
			if r.Method != http.MethodGet {
				then()
			}
			return 0
		}
	}

	cluster("c-1")
	f.api.afterRead = func() { remove("c-1") }
	refused("deleted before the token is made", "c-1", http.StatusNotFound, "Kubernetes cluster not found", 0)

	cluster("c-2")
	onWrite(func() { remove("c-2") })
	refused("deleted during the write", "c-2", http.StatusConflict, "deleted in the meantime", 1)

	// A sync that finds the cluster gone deletes its row and no token.
	cluster("c-3")
	onWrite(func() {
		if _, err := f.db.C("cloudResource").DeleteByID(ctx, "c-3"); err != nil {
			t.Error(err)
		}
	})
	refused("gone for a sync during the write", "c-3", http.StatusConflict, "deleted in the meantime", 1)

	onWrite(func() {
		if _, err := f.db.C("registry_tokens").DeleteMany(ctx, pgdoc.M{"projectId": "pa"}); err != nil {
			t.Error(err)
		}
	})
	refused("the token revoked during the write", "c-a", http.StatusConflict, "revoked in the meantime", 1)

	// A delete that has begun and is not committed: the token waits for it.
	delete(f.api.secrets, pullSecretPath)
	cluster("c-4")
	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `DELETE FROM "cloudResource" WHERE id = 'c-4'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		refused("deleted at the same moment", "c-4", http.StatusNotFound, "Kubernetes cluster not found", 0)
	}()
	for waits, deadline := 0, time.Now().Add(10*time.Second); waits == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		select {
		case <-done:
			t.Fatal("the call did not wait for the delete")
		default:
		}
		if err := f.db.Pool.QueryRow(ctx, "SELECT count(*) FROM pg_locks WHERE NOT granted").Scan(&waits); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
}

// The cluster gone, its tokens are out, whether the customer deleted it or a sync found it gone; other clusters and the
// members keep theirs.
func TestRegistryTokenOfADeletedCluster(t *testing.T) {
	f := newClusterFixture(t)
	mustInsert(t, f.db, "cloudResource", pgdoc.M{"_id": "c-2", "serviceId": "k8s", "projectId": "pa", "type": cloud.TypeKubernetesCluster, "externalId": "pc-c-2"})
	_, member := f.mint(sbxA, "pa", `{"name":"ci"}`)
	if code, body := f.use(sbxA, "pa", "c-2", "web"); code != http.StatusOK {
		t.Fatalf("second cluster: %d %s", code, body)
	}
	if code, body := f.use(sbxA, "pa", "c-a", "shop"); code != http.StatusOK {
		t.Fatalf("use in cluster: %d %s", code, body)
	}
	_, token := f.login(pullSecretPath)
	row, err := f.rows.FindByID(t.Context(), "c-a")
	if err != nil || row == nil {
		t.Fatal(row, err)
	}
	if err := f.rows.DeleteAndArchive(t.Context(), row, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	code, _, msg, _ := f.pass("token", token, regHost)
	f.want("a cluster a sync found gone", code, http.StatusUnauthorized, msg, "revoked")

	// The delete of the customer takes the tokens off the list too.
	if code, body := f.do(sbxA, http.MethodDelete, "/project/pa/cloud/c-2", ""); code != http.StatusAccepted {
		t.Fatalf("delete: %d %s", code, body)
	}
	for _, row := range f.tokens("pa") {
		if row["refId"] == "pc-c-2" {
			t.Errorf("token %v of a deleted cluster is still listed", row["name"])
		}
	}
	if code, _, msg, _ := f.pass("x", member, regHost); code != http.StatusOK {
		t.Fatalf("a member's token: %d %s", code, msg)
	}
}
