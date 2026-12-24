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
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// dbKube is a database cluster that takes creates: it keeps the Applications applied to it and lists them, as an API
// server does.
type dbKube struct {
	dbaas.K8sAPI
	mu   sync.Mutex
	apps map[string]map[string]any
	// onList runs once, when the next list has taken its answer and before it gives it: what happens while a refresh
	// is under way. onApply runs once, right after the next Application is applied: what happens inside a create.
	onList, onApply func()
	ip              string // the address of every load balancer Service; "" = none has one yet
	down            bool   // the cluster cannot be read
	lbDown          string // the database whose load balancer Service cannot be read; "" = none
	asked           int    // lists of the Applications since the last change
	appReads        []string
	createWrites    int // includes setup writes that precede ApplyApplication
}

func (k *dbKube) EnsureNamespace(context.Context, string, map[string]string, map[string]string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.createWrites++
	return nil
}
func (k *dbKube) ApplyNetworkPolicy(context.Context, map[string]any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.createWrites++
	return nil
}
func (k *dbKube) ApplySecret(context.Context, string, string, map[string]string, map[string]string, map[string]string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.createWrites++
	return nil
}
func (k *dbKube) ApplyApplication(_ context.Context, app map[string]any) error {
	k.mu.Lock()
	k.createWrites++
	k.apps[app["metadata"].(map[string]any)["name"].(string)] = app
	then := k.onApply
	k.onApply = nil
	k.mu.Unlock()
	if then != nil {
		then()
	}
	return nil
}
func (k *dbKube) GetApplication(_ context.Context, ns, name string) (map[string]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.appReads = append(k.appReads, ns+"/"+name)
	if k.down {
		return nil, errors.New("private fixture diagnostic")
	}
	app := k.apps[name]
	if app == nil || app["metadata"].(map[string]any)["namespace"] != ns {
		return nil, nil
	}
	raw, err := json.Marshal(app)
	if err != nil {
		return nil, err
	}
	var copy map[string]any
	err = json.Unmarshal(raw, &copy)
	return copy, err
}
func (k *dbKube) ListApplications(_ context.Context, _, selector string) ([]map[string]any, error) {
	k.mu.Lock()
	k.asked++
	if k.down {
		k.mu.Unlock()
		return nil, errors.New("the database cluster does not answer")
	}
	var out []map[string]any
	for _, app := range k.apps {
		labels := app["metadata"].(map[string]any)["labels"].(map[string]any)
		if strings.Contains(selector, dbaas.LabelProject+"="+labels[dbaas.LabelProject].(string)+",") {
			out = append(out, app)
		}
	}
	then := k.onList
	k.onList = nil
	k.mu.Unlock()
	if then != nil {
		then()
	}
	return out, nil
}
func (k *dbKube) GetService(_ context.Context, _, name string) (map[string]any, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.lbDown != "" && strings.Contains(name, k.lbDown) {
		return nil, errors.New("the Service " + name + " cannot be read")
	}
	if k.ip == "" {
		return nil, nil
	}
	return map[string]any{"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": k.ip}}}}}, nil
}
func (k *dbKube) ListPods(context.Context, string, string) ([]map[string]any, error) {
	return nil, nil
}
func (k *dbKube) ListCRs(_ context.Context, _, _, plural, _, _ string) ([]map[string]any, error) {
	if plural != "clusters" {
		return nil, nil
	}
	return nil, errors.New("the Clusters cannot be read") // best effort: no row may be lost for it
}

// change edits the cluster as its operators and ArgoCD would, behind the portal's back, and forgets what was asked.
func (k *dbKube) change(f func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	f()
	k.asked = 0
}

// synced makes one Application look as the API server and ArgoCD leave it: stored, compared and applied.
func (k *dbKube) synced(id string) {
	k.change(func() {
		app := k.apps[id]
		meta := app["metadata"].(map[string]any)
		meta["uid"], meta["resourceVersion"] = "fixture-uid", "opaque"
		spec := app["spec"].(map[string]any)
		app["status"] = map[string]any{"health": map[string]any{"status": "Degraded"}, "sync": map[string]any{
			"status": "Synced", "comparedTo": map[string]any{"source": spec["source"], "destination": spec["destination"]},
		}}
	})
}
func (k *dbKube) askedNow() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.asked
}

// dbResource is a database as the routes answer it.
type dbResource struct {
	ID         string `json:"id"`
	ExternalID string `json:"externalId"`
	Data       struct {
		Database map[string]any `json:"database"`
	} `json:"data"`
}

// dbRig is project p1 with the named database services attached, each on a fake cluster of its own, behind the
// project routes. call makes a request as the project's owner, who owns project p2 on the same services too.
func dbRig(t *testing.T, services ...string) (call func(method, path, body string) (int, string), kubes map[string]*dbKube, rows *cloud.Repo) {
	t.Helper()
	request, kubes, rows := dbRigInRegions(t, nil, services...)
	return func(method, path, body string) (int, string) { return request(method, path, body, "") }, kubes, rows
}

func dbRigInRegions(t *testing.T, regions map[string]string, services ...string) (call func(method, path, body, region string) (int, string), kubes map[string]*dbKube, rows *cloud.Repo) {
	t.Helper()
	db := freshPG(t)
	kubes = map[string]*dbKube{}
	orgRepo, billingRepo, users := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db)
	rows = cloud.NewRepo(db)
	esSvc := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key"))
	ph := project.NewHandler(project.NewService(project.NewRepo(db), orgRepo, billingRepo, users, nil), project.NewPolicy(org.NewPolicy(orgRepo)),
		org.NewService(orgRepo, billingRepo, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), billingRepo, rows, esSvc, nil, nil, "r1")
	ph.SetDbaas(func(es *externalservice.ExternalService) (*dbaas.Service, error) {
		return dbaas.NewWithAPI(kubes[es.ID], es.DbaasConfig(), es.ID), nil
	})
	router := chi.NewRouter()
	ph.Routes(router)

	const owner = "owner-sub"
	var attached []any
	for _, id := range services {
		region := regions[id]
		if region == "" {
			region = "r1"
		}
		kubes[id] = &dbKube{apps: map[string]map[string]any{}}
		attached = append(attached, pgdoc.M{"serviceId": id, "provider": "dbaas", "region": region})
		mustInsert(t, db, "externalService", pgdoc.M{"_id": id, "name": id, "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
			"config": pgdoc.M{"provider": "dbaas", "region": region, "argocd": pgdoc.M{"namespace": "argocd", "chartVersion": "0.1.0"},
				"database": pgdoc.M{"engines": pgdoc.M{"postgresql": pgdoc.M{"versions": []any{"18"}, "replicas": []any{1}}}}}})
	}
	for coll, d := range map[string]pgdoc.M{
		"users":                {"sub": owner, "email": "o@example.org"},
		"organization":         {"_id": "o1", "name": "o", "billingProfileId": "bp1"},
		"organization_members": {"organizationId": "o1", "sub": owner, "roles": []string{"OWNER"}},
	} {
		mustInsert(t, db, coll, d)
	}
	for _, id := range []string{"p1", "p2"} {
		mustInsert(t, db, "project", pgdoc.M{"_id": id, "name": id, "status": project.StatusEnabled, "organizationId": "o1",
			"memberships": []pgdoc.M{{"sub": owner, "role": project.RoleOwner}}, "services": attached})
	}
	call = func(method, path, body, region string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if region != "" {
			req.Header.Set("X-Region-Id", region)
		}
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: owner}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	return call, kubes, rows
}

// dbCreate creates a PostgreSQL database of p1 through the create route and answers it as the create did.
func dbCreate(t *testing.T, call func(method, path, body string) (int, string), service, name string) dbResource {
	t.Helper()
	code, body := call(http.MethodPost, "/project/p1/cloud?serviceId="+service, fmt.Sprintf(
		`{"type":"DATABASE_CLUSTER","data":{"name":%q,"engine":"postgresql","version":"18","replicas":1,"cpu":1,"memoryGiB":2,"storageGiB":10}}`, name))
	var made struct {
		Data dbResource `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &made); err != nil || code != http.StatusOK || made.Data.ID == "" {
		t.Fatalf("create %s: %d %s (%v)", name, code, body, err)
	}
	return made.Data
}

// dbList is the list of p1's databases, which refreshes the rows from the clusters first.
func dbList(t *testing.T, call func(method, path, body string) (int, string)) []dbResource {
	t.Helper()
	code, body := call(http.MethodPost, "/project/p1/resource?type="+cloud.TypeDatabaseCluster, "")
	var list struct {
		Data []dbResource `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil || code != http.StatusOK {
		t.Fatalf("the list of databases: %d %s (%v)", code, body, err)
	}
	return list.Data
}

// dbIDs names the databases of a list for a failure message: the id on the cluster and the resource id of each.
func dbIDs(list []dbResource) string {
	ids := make([]string, 0, len(list))
	for _, r := range list {
		ids = append(ids, r.ExternalID+" under "+r.ID)
	}
	return "[" + strings.Join(ids, ", ") + "]"
}

// longAgo is when a row was created whose create answered long ago: older than any grace the refresh gives a new row.
var longAgo = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// dbSeed is the row of a database created at the given time, written as its create would have written it.
func dbSeed(t *testing.T, rows *cloud.Repo, service, projectID, externalID string, created time.Time, data map[string]any) *cloud.CloudResource {
	t.Helper()
	data["id"] = externalID
	row, err := rows.Insert(context.Background(), &cloud.CloudResource{ServiceID: service, Region: "r1", ProjectID: projectID,
		Type: cloud.TypeDatabaseCluster, ExternalID: externalID, CreatedAt: &created, UpdatedAt: &created, Data: map[string]any{"database": data}})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// The refresh behind a list reads the database cluster first and the project's rows afterwards. A database whose
// create falls between the two has a row and is not in what the cluster answered, and the refresh archived that row
// as a database that is gone: the id the create answered then answered 404, and the next list showed the database
// under a new id. Such a row is kept now. A row that is old and not on the cluster is archived as before, and a row
// of another project is not touched.
func TestDatabaseCreatedDuringARefreshKeepsItsRow(t *testing.T) {
	call, kubes, rows := dbRig(t, "db")
	gone := dbSeed(t, rows, "db", "p1", "pc-d-0000000a", longAgo, map[string]any{"name": "gone", "status": "READY"})
	other := dbSeed(t, rows, "db", "p2", "pc-d-0000000b", longAgo, map[string]any{"name": "other", "status": "READY"})

	var made dbResource
	kubes["db"].mu.Lock()
	kubes["db"].onList = func() { made = dbCreate(t, call, "db", "new") }
	kubes["db"].mu.Unlock()
	dbList(t, call) // the cluster answers this refresh, then the create runs, then the refresh reads the rows

	if code, body := call(http.MethodGet, "/project/p1/cloud/"+made.ID, ""); code != http.StatusOK {
		t.Errorf("the read of the database created during a refresh: %d %s, want 200", code, body)
	}
	if list := dbList(t, call); len(list) != 1 || list[0].ID != made.ID || list[0].ExternalID != made.ExternalID {
		t.Errorf("the list afterwards: %s, want the one database %s under the id its create answered, %s", dbIDs(list), made.ExternalID, made.ID)
	}
	if code, body := call(http.MethodGet, "/project/p1/cloud/"+gone.ID, ""); code != http.StatusNotFound {
		t.Errorf("the read of an old database that is not on the cluster: %d %s, want 404", code, body)
	}
	if row, err := rows.FindByID(context.Background(), other.ID); err != nil || row == nil {
		t.Errorf("the row of another project's database after p1's refreshes: %v (%v), want it kept", row, err)
	}
}

// The other order: a create applies the database to the cluster and inserts its row afterwards, and a whole refresh
// runs in between. The refresh finds a database with no row and inserts one; the create's insert then lands on that
// row (it is an upsert on the service and the database's id), so the database has one row, under the id the create
// answers.
func TestDatabaseRefreshedInsideItsCreateKeepsOneRow(t *testing.T) {
	call, kubes, _ := dbRig(t, "db")
	var during []dbResource
	kubes["db"].mu.Lock()
	kubes["db"].onApply = func() { during = dbList(t, call) }
	kubes["db"].mu.Unlock()
	made := dbCreate(t, call, "db", "new")

	if len(during) != 1 || during[0].ExternalID != made.ExternalID || during[0].ID != made.ID {
		t.Errorf("the list made inside the create: %s, want the database %s under the id the create answered, %s", dbIDs(during), made.ExternalID, made.ID)
	}
	if list := dbList(t, call); len(list) != 1 || list[0].ID != made.ID {
		t.Errorf("the list afterwards: %s, want the one database %s under %s", dbIDs(list), made.ExternalID, made.ID)
	}
	if code, body := call(http.MethodGet, "/project/p1/cloud/"+made.ID, ""); code != http.StatusOK {
		t.Errorf("the read of the database: %d %s, want 200", code, body)
	}
}

// The grace of a new row is two minutes, the figure the API reference and the guides give. Neither database is on the
// cluster: the row one minute old is kept and listed, the row three minutes old is archived and its read answers 404.
// The refresh reads the wall clock, so the rows are dated from it, a minute away from the figure on either side.
func TestDatabaseRowGraceIsTwoMinutes(t *testing.T) {
	call, _, rows := dbRig(t, "db")
	now := time.Now().UTC()
	young := dbSeed(t, rows, "db", "p1", "pc-d-000000a1", now.Add(-time.Minute), map[string]any{"name": "young", "status": "PENDING"})
	old := dbSeed(t, rows, "db", "p1", "pc-d-000000a3", now.Add(-3*time.Minute), map[string]any{"name": "old", "status": "PENDING"})

	if list := dbList(t, call); len(list) != 1 || list[0].ID != young.ID {
		t.Errorf("the list: %s, want the one database whose row is one minute old, %s", dbIDs(list), young.ID)
	}
	if code, body := call(http.MethodGet, "/project/p1/cloud/"+young.ID, ""); code != http.StatusOK {
		t.Errorf("the read of a database whose row is one minute old: %d %s, want 200", code, body)
	}
	if code, body := call(http.MethodGet, "/project/p1/cloud/"+old.ID, ""); code != http.StatusNotFound {
		t.Errorf("the read of a database whose row is three minutes old: %d %s, want 404", code, body)
	}
}
