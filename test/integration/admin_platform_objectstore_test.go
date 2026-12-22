//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

func platformObjectStoreBody(rev int64, block string) string {
	b := platformBody("10.200.200.1", 2, rev)
	if block == "" {
		return b
	}
	return strings.Replace(b, `"spec":{`, `"spec":{"objectStore":`+block+`,`, 1)
}

// A reader deployed before the provisioning release must not discard a stored
// pair, start a run that ignores it, or accept a new one from an admin client.
func TestPlatformObjectStorePreservation(t *testing.T) {
	ctx := t.Context()
	db := freshPG(t)
	enc := textcrypt.New("test-key")
	// This scenario is a build whose BOM declares no store components: an enabled pair stays refused until a release's
	// BOM declares them. withCurrentBOM answers a copy without them for this test and restores the embedded one after.
	withCurrentBOM(t, func(b *platformlife.BOM) {
		b.Components = slices.DeleteFunc(b.Components, func(c platformlife.Component) bool {
			return c.Cluster == "workload" && (c.Feature == platformlife.FeatureObjectStore || c.Name == "services-gateway")
		})
	})
	// Preflight now runs every check beside the store row: a fake Proxmox that refuses every read makes them fail.
	fakePVE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"errors":{"fake":"nothing here"}}`))
	}))
	t.Cleanup(fakePVE.Close)
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
		"provider": "proxmox", "region": "lab", "apiUrl": fakePVE.URL, "tokenId": "proxcloud@pve!platform", "importStorage": "nas-templates",
		"network": pgdoc.M{"cidrPool": "10.100.0.0/16"}},
		"secret": pgdoc.M{"tokenSecret": enc.Encrypt("00000000-0000-4000-8000-000000000001")}})
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "admin-sub", "role": "ADMIN"})
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "support-sub", "role": "SUPPORT"})
	store := platformlife.NewStore(db, enc)
	jobs := durablejobs.New(db)
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := jobs.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, audit.NewService(audit.NewRepo(db), slog.Default()),
		externalservice.NewService(externalservice.NewRepo(db), enc), "", "", "")
	h.SetPlatform(store)
	h.SetPlatformRuns(jobs)
	h.SetProxmox(func(es *externalservice.ExternalService) (*pve.Service, error) {
		c, err := pve.New(es.PVEConfig())
		return &pve.Service{C: c, ServiceID: es.ID}, err
	})
	router := chi.NewRouter()
	h.Routes(router)
	const base = "/admin/platform/installations"
	const pair = `{"enabled":true,"tenantSizeGiB":100,"internalCapacityGiB":50,"storageProfile":"std","gatewayIP":"10.200.200.205","tlsSecretRef":"store-tls","host":"s3.example.org","pathStyle":true}`
	call := func(sub, method, path, input string, want int, code string) json.RawMessage {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(input))
		r = r.WithContext(httpx.WithRC(ctx, &httpx.RequestContext{Sub: sub}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		var resp struct {
			Data   json.RawMessage `json:"data"`
			Errors struct {
				Details struct {
					Code string `json:"code"`
				} `json:"details"`
			} `json:"errors"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != want || (code != "" && resp.Errors.Details.Code != code) || strings.Contains(w.Body.String(), "must-not-echo") {
			t.Fatalf("%s %s: status=%d code=%s, want %d %s, decode=%v", method, path, w.Code, resp.Errors.Details.Code, want, code, err)
		}
		return resp.Data
	}
	const blocked = platformlife.CodeObjectStorePreserved
	call("support-sub", "POST", base, platformObjectStoreBody(0, pair), 403, "")
	call("admin-sub", "POST", base, platformObjectStoreBody(0, `{"enabled":true,"rootKey":"must-not-echo"}`), 400, "")
	call("admin-sub", "POST", base, platformObjectStoreBody(0, pair), 409, blocked)
	var created platformlife.Installation
	if err := json.Unmarshal(call("admin-sub", "POST", base, platformObjectStoreBody(0, ""), 200, ""), &created); err != nil || created.ID == "" || created.Spec.ObjectStore != nil {
		t.Fatal("failed to create legacy draft", err)
	}
	id := created.ID
	one := base + "/" + id
	get := func() *platformlife.Installation {
		t.Helper()
		in, err := store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	checkBlock := func(expected string) {
		t.Helper()
		var raw struct {
			Spec map[string]any `json:"spec"`
		}
		var want map[string]any
		if err := json.Unmarshal([]byte(expected), &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(call("admin-sub", "GET", one, "", 200, ""), &raw); err != nil || !reflect.DeepEqual(raw.Spec["objectStore"], want) {
			t.Fatal("GET changed the pair", err)
		}
	}
	call("admin-sub", "PUT", one, platformObjectStoreBody(1, pair), 409, blocked)
	call("admin-sub", "PUT", one, platformObjectStoreBody(1, `{"enabled":false,"tlsSecretRef":"must-not-echo"}`), 200, "")
	checkBlock(`{"enabled":false}`)
	set := func(fields pgdoc.M) {
		t.Helper()
		if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, fields, nil); err != nil || !ok {
			t.Fatal("fixture", err)
		}
	}
	seed := func(block string) {
		t.Helper()
		var v pgdoc.M
		if err := json.Unmarshal([]byte(block), &v); err != nil {
			t.Fatal(err)
		}
		set(pgdoc.M{"spec.objectStore": v})
	}
	off := strings.Replace(pair, "true", "false", 1)
	seed(off)
	for _, req := range []string{"", "null", `{"enabled":false}`} {
		call("admin-sub", "PUT", one, platformObjectStoreBody(get().Rev, req), 200, "")
		checkBlock(off)
	}
	seed(pair)
	for _, req := range []string{"", "null", pair} {
		call("admin-sub", "PUT", one, platformObjectStoreBody(get().Rev, req), 200, "")
		checkBlock(pair)
	}
	before := get()
	call("admin-sub", "PUT", one, platformObjectStoreBody(before.Rev-1, ""), 409, "rev_conflict")
	for _, req := range []string{off, strings.Replace(pair, "100,", "99,", 1), strings.Replace(pair, "50,", "51,", 1), strings.Replace(pair, "example.org", "example.net", 1)} {
		call("admin-sub", "PUT", one, platformObjectStoreBody(before.Rev, req), 409, blocked)
	}
	_, _, err := store.Update(ctx, id, before.Rev, false, func(old platformlife.Installation) (*platformlife.Installation, error) {
		old.Spec.ObjectStore.TenantSizeGiB++
		return &old, nil
	})
	if !errors.Is(err, platformlife.ErrObjectStorePreserved) || !reflect.DeepEqual(before, get()) {
		t.Fatal("a rejected edit changed the installation", err)
	}
	if err := store.SaveProbe(ctx, &platformlife.TenantProbe{ID: id, State: platformlife.ProbeFailed, Node: "fixture"}); err != nil {
		t.Fatal(err)
	}
	cur, err := platformlife.Current()
	if err != nil {
		t.Fatal(err)
	}
	testRuns := func() {
		t.Helper()
		was := get()
		if plan := call("admin-sub", "GET", one+"/plan", "", 200, ""); !strings.Contains(string(plan), blocked) {
			t.Fatal("unblocked plan")
		}
		if checks := call("admin-sub", "POST", one+"/preflight", "", 200, ""); !strings.Contains(string(checks), blocked) || !strings.Contains(string(checks), `"ok":false`) {
			t.Fatal("preflight did not stop")
		}
		for _, req := range []string{`{"kind":"apply"}`, `{"kind":"apply","part":"seed","targetBom":"` + cur.SHA256 + `"}`, `{"kind":"remove","confirm":"remove lab"}`} {
			call("admin-sub", "POST", one+"/runs", req, 409, blocked)
		}
		if rows, err := store.Runs(ctx, id, 10); err != nil || len(rows) != 0 || !reflect.DeepEqual(was, get()) {
			t.Fatal("refused run changed installation or created a receipt", err)
		}
		if p, err := store.Probe(ctx, id); err != nil || p == nil || p.Node != "fixture" {
			t.Fatal("refused run discarded probe", err)
		}
	}
	testRuns()
	set(pgdoc.M{"status": pgdoc.M{"phase": "ready", "bom": pgdoc.M{"release": cur.Release, "sha256": cur.SHA256}}})
	call("admin-sub", "PUT", one, platformObjectStoreBody(get().Rev, ""), 200, "")
	checkBlock(pair)
	testRuns()
	seed(off)
	set(pgdoc.M{"status": pgdoc.M{"phase": "failed", "volumes": []any{pgdoc.M{"component": "objectstore-internal", "pvc": "private/retained"}}}})
	testRuns()
	checkBlock(off)

	// No volume or component was ever recorded. A later reader may see
	// only an uncertain POST, even with the setting disabled. A legacy PUT
	// must preserve it, not turn it back into a new installation.
	set(pgdoc.M{"status": pgdoc.M{"phase": "failed", "storeClaims": pgdoc.M{
		"operation": "44444444-4444-4444-8444-444444444444", "installationId": id,
		"tenant": pgdoc.M{"sent": true, "namespace": "store-green", "sizeGiB": 100},
	}}})
	prior := get()
	if j := prior.Status.StoreClaims; j == nil || !j.Tenant.Sent || j.Tenant.UID != "" {
		t.Fatal("expected a recorded send with no reply")
	}
	call("admin-sub", "PUT", one, platformObjectStoreBody(prior.Rev, ""), 200, "")
	if next := get(); next.Rev != prior.Rev+1 || !reflect.DeepEqual(next.Status.StoreClaims, prior.Status.StoreClaims) {
		t.Fatal("a legacy PUT discarded the uncertain claim")
	}
	testRuns()
	checkBlock(off)
}

func TestPlatformObjectStoreCallbackRollback(t *testing.T) {
	ctx := t.Context()
	db := freshPG(t)
	store := platformlife.NewStore(db, textcrypt.New("test-key"))
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	in := &platformlife.Installation{Name: "lab", ServiceID: "fixture"}
	if err := store.Create(ctx, in); err != nil {
		t.Fatal(err)
	}
	in.Spec.ObjectStore = &platformlife.ObjectStoreSpec{Enabled: false, TenantSizeGiB: 100}
	in.Status.Volumes = []platformlife.Volume{{Component: "objectstore", Handle: "a"}, {Component: "objectstore-internal", Handle: "b"}}
	in.Status.Components = []platformlife.ComponentStatus{{Name: "objectstore-internal"}}
	if err := db.C(platformlife.InstallationCollection).Upsert(ctx, in.ID, in); err != nil {
		t.Fatal(err)
	}
	old, err := store.Get(ctx, in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveProbe(ctx, &platformlife.TenantProbe{ID: in.ID, Node: "fixture", State: platformlife.ProbeFailed}); err != nil {
		t.Fatal(err)
	}
	assertPreserved := func() {
		t.Helper()
		if got, err := store.Get(ctx, in.ID); err != nil || !reflect.DeepEqual(got, old) {
			t.Fatal("changed inventory or revision", err)
		}
		if probe, err := store.Probe(ctx, in.ID); err != nil || probe == nil || probe.Node != "fixture" {
			t.Fatal("lost tenant path test", err)
		}
	}
	_, _, err = store.Update(ctx, in.ID, in.Rev, false, func(next platformlife.Installation) (*platformlife.Installation, error) {
		next.Status.Volumes[0].Component = "other"
		return &next, nil
	})
	if !errors.Is(err, platformlife.ErrObjectStorePreserved) {
		t.Fatalf("Update dropped tenant marker: %v", err)
	}
	assertPreserved()
	run := &platformlife.Run{ID: "queued", InstallationID: in.ID, State: platformlife.RunQueued, Kind: platformlife.RunRemove, Confirmed: true}
	if err := store.SaveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*platformlife.Installation){
		"activation":       func(i *platformlife.Installation) { i.Spec.ObjectStore.Enabled = true },
		"drop settings":    func(i *platformlife.Installation) { i.Spec.ObjectStore = nil },
		"reset status":     func(i *platformlife.Installation) { i.Status = platformlife.Status{} },
		"single claim":     func(i *platformlife.Installation) { i.Status.Volumes[0].Handle = "replaced" },
		"single component": func(i *platformlife.Installation) { i.Status.Components[0].Name = "other" },
	} {
		err := store.Mutate(ctx, run.ID, func(r *platformlife.Run, i *platformlife.Installation, _ *platformlife.Secrets) error {
			r.State = platformlife.RunSucceeded
			mutate(i)
			return nil
		})
		if !errors.Is(err, platformlife.ErrObjectStorePreserved) {
			t.Fatalf("Mutate accepted %s: %v", name, err)
		}
		if got, err := store.Run(ctx, run.ID); err != nil || got.State != platformlife.RunQueued {
			t.Fatal("run changed on rollback", err)
		}
		assertPreserved()
	}
	if err := store.Mutate(ctx, run.ID, func(r *platformlife.Run, i *platformlife.Installation, _ *platformlife.Secrets) error {
		r.State = platformlife.RunFailed
		r.Code = platformlife.CodeObjectStorePreserved
		i.Status.Phase = platformlife.PhaseFailed
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p, err := store.Probe(ctx, in.ID); err != nil || p == nil {
		t.Fatal("failed Remove erased the probe", err)
	}
}

func TestPlatformStoreClaimJournalPreserved(t *testing.T) {
	ctx := t.Context()
	db := freshPG(t)
	store := platformlife.NewStore(db, textcrypt.New("test-key"))
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	in := &platformlife.Installation{Name: "lab", ServiceID: "fixture"}
	if err := store.Create(ctx, in); err != nil {
		t.Fatal(err)
	}
	const runID = "pr-0123456789abcdef"
	// The old serialised form: an incomplete journal — the internal send went
	// out and its reply was never recorded. No spec, no volumes, no components.
	seed := pgdoc.M{
		"operation":      "44444444-4444-4444-8444-444444444444",
		"classUid":       "33333333-3333-4333-8333-333333333333",
		"installationId": in.ID,
		"runId":          runID,
		"storage":        "std-boot",
		"tenant": pgdoc.M{
			"namespace": "store-green", "sizeGiB": 100, "sent": true,
			"uid": "11111111-1111-4111-8111-000000000001", "resourceVersion": "41",
		},
		"internal": pgdoc.M{
			"namespace": "store-blue", "sizeGiB": 50, "sent": true,
		},
	}
	if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, in.ID, pgdoc.M{"status.storeClaims": seed, "lastRunId": runID, "spec.storage.boot": "std-boot"}, nil); err != nil || !ok {
		t.Fatal("seed journal", err)
	}
	get := func() *platformlife.Installation {
		t.Helper()
		got, err := store.Get(ctx, in.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := get()
	j := base.Status.StoreClaims
	if j == nil || !j.Tenant.Sent || j.Tenant.UID != seed["tenant"].(pgdoc.M)["uid"] || !j.Internal.Sent || j.Internal.UID != "" || !base.ObjectStoreBlocked() {
		t.Fatal("expected only the first receipt and an uncertain second send")
	}
	edits := map[string]func(*platformlife.Installation){
		"change installation":   func(i *platformlife.Installation) { i.ID = "pi-deadbeef" },
		"change provider":       func(i *platformlife.Installation) { i.ServiceID = "other" },
		"change run":            func(i *platformlife.Installation) { i.LastRunID = "pr-fedcba9876543210" },
		"change storage":        func(i *platformlife.Installation) { i.Spec.Storage.Boot = "other" },
		"drop journal":          func(i *platformlife.Installation) { i.Status.StoreClaims = nil },
		"drop operation":        func(i *platformlife.Installation) { i.Status.StoreClaims.Operation = "" },
		"change tenant UID":     func(i *platformlife.Installation) { i.Status.StoreClaims.Tenant.UID = "other" },
		"change tenant version": func(i *platformlife.Installation) { i.Status.StoreClaims.Tenant.ResourceVersion = "42" },
		"undo send":             func(i *platformlife.Installation) { i.Status.StoreClaims.Internal.Sent = false },
		"supply reply":          func(i *platformlife.Installation) { i.Status.StoreClaims.Internal.UID = "new" },
	}
	for name, edit := range edits {
		_, _, err := store.Update(ctx, in.ID, base.Rev, false, func(next platformlife.Installation) (*platformlife.Installation, error) {
			edit(&next)
			return &next, nil
		})
		if !errors.Is(err, platformlife.ErrObjectStorePreserved) || !reflect.DeepEqual(get(), base) {
			t.Fatalf("Update did not refuse %s unchanged: %v", name, err)
		}
	}
	before, after, err := store.Update(ctx, in.ID, base.Rev, false, func(next platformlife.Installation) (*platformlife.Installation, error) {
		next.Name = "lab-renamed"
		return &next, nil
	})
	if err != nil || !reflect.DeepEqual(before, base) || !reflect.DeepEqual(after.Status.StoreClaims, j) ||
		before.Status.StoreClaims == after.Status.StoreClaims || after.Rev != base.Rev+1 || after.Name != "lab-renamed" {
		t.Fatal("unrelated edit lost the journal or aliased its audit baseline", err)
	}
	stored := get()
	if !reflect.DeepEqual(stored, after) {
		t.Fatal("unrelated edit did not persist")
	}
	if err := store.SaveProbe(ctx, &platformlife.TenantProbe{ID: in.ID, State: platformlife.ProbeFailed, Node: "fixture"}); err != nil {
		t.Fatal(err)
	}
	run := &platformlife.Run{ID: runID, InstallationID: in.ID, State: platformlife.RunQueued, Kind: platformlife.RunRemove, Confirmed: true}
	if err := store.SaveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*platformlife.Run){
		"run id":          func(r *platformlife.Run) { r.ID = "pr-fedcba9876543210" },
		"installation id": func(r *platformlife.Run) { r.InstallationID = "pi-deadbeef" },
	} {
		err := store.Mutate(ctx, runID, func(r *platformlife.Run, _ *platformlife.Installation, _ *platformlife.Secrets) error {
			edit(r)
			return nil
		})
		if !errors.Is(err, platformlife.ErrObjectStorePreserved) || !reflect.DeepEqual(get(), stored) {
			t.Fatalf("Mutate did not preserve the run's %s: %v", name, err)
		}
		if got, err := store.Run(ctx, runID); err != nil || got == nil || got.InstallationID != in.ID || got.State != platformlife.RunQueued {
			t.Fatal("run identity changed on rollback", err)
		}
	}
	for name, edit := range edits {
		err := store.Mutate(ctx, runID, func(r *platformlife.Run, i *platformlife.Installation, _ *platformlife.Secrets) error {
			r.State = platformlife.RunSucceeded
			edit(i)
			return nil
		})
		if !errors.Is(err, platformlife.ErrObjectStorePreserved) {
			t.Fatalf("Mutate accepted %s: %v", name, err)
		}
		if got, err := store.Run(ctx, runID); err != nil || got.State != platformlife.RunQueued {
			t.Fatal("run changed on rollback", err)
		}
		if !reflect.DeepEqual(get(), stored) {
			t.Fatal("installation changed on rollback", name)
		}
	}
	// A failed run still records its own outcome, and keeps the journal and the probe.
	if err := store.Mutate(ctx, runID, func(r *platformlife.Run, i *platformlife.Installation, _ *platformlife.Secrets) error {
		r.State = platformlife.RunFailed
		r.Code = platformlife.CodeObjectStorePreserved
		i.Status.Phase = platformlife.PhaseFailed
		return nil
	}); err != nil {
		t.Fatal("the failed run could not record its outcome", err)
	}
	if got, err := store.Run(ctx, runID); err != nil || got.State != platformlife.RunFailed {
		t.Fatal("the run did not record the failure", err)
	}
	got := get()
	if got.Status.Phase != platformlife.PhaseFailed || !reflect.DeepEqual(got.Status.StoreClaims, j) {
		t.Fatal("failure did not preserve the incomplete journal")
	}
	if probe, err := store.Probe(ctx, in.ID); err != nil || probe == nil || probe.Node != "fixture" {
		t.Fatal("failed remove erased the probe", err)
	}
}

// The delete-data approval over the API: any value but the exact phrase is a 400; the phrase lets a save turn an
// enabled pair off to a bare disabled block and lets a Remove or an apply with the pair off pass the store refusal;
// it never enables or edits an enabled pair and never accepts a run whose settings keep the pair enabled.
func TestPlatformDeleteDataApproval(t *testing.T) {
	// As in TestPlatformObjectStorePreservation: a build whose BOM declares no store components keeps the pair refused.
	withCurrentBOM(t, func(b *platformlife.BOM) {
		b.Components = slices.DeleteFunc(b.Components, func(c platformlife.Component) bool {
			return c.Cluster == "workload" && (c.Feature == platformlife.FeatureObjectStore || c.Name == "services-gateway")
		})
	})
	ctx := t.Context()
	db := freshPG(t)
	enc := textcrypt.New("test-key")
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
		"provider": "proxmox", "region": "lab", "apiUrl": "https://127.0.0.1:1", "importStorage": "nas-templates",
		"network": pgdoc.M{"cidrPool": "10.100.0.0/16"}}})
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "admin-sub", "role": "ADMIN"})
	store := platformlife.NewStore(db, enc)
	jobs := durablejobs.New(db)
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := jobs.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, audit.NewService(audit.NewRepo(db), slog.Default()),
		externalservice.NewService(externalservice.NewRepo(db), enc), "", "", "")
	h.SetPlatform(store)
	h.SetPlatformRuns(jobs)
	router := chi.NewRouter()
	h.Routes(router)
	const base = "/admin/platform/installations"
	const pair = `{"enabled":true,"tenantSizeGiB":100,"internalCapacityGiB":50,"storageProfile":"std","gatewayIP":"10.200.200.205","tlsSecretRef":"store-tls","host":"s3.example.org","pathStyle":true}`
	withDelete := func(rev int64, settings, deleteData string) string {
		b := platformObjectStoreBody(rev, settings)
		return strings.Replace(b, `"name":"lab"`, `"name":"lab","deleteData":"`+deleteData+`"`, 1)
	}
	call := func(method, path, input string, want int, code string) json.RawMessage {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(input))
		r = r.WithContext(httpx.WithRC(ctx, &httpx.RequestContext{Sub: "admin-sub"}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		var resp struct {
			Data   json.RawMessage `json:"data"`
			Errors struct {
				Details struct {
					Code string `json:"code"`
				} `json:"details"`
			} `json:"errors"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != want || (code != "" && resp.Errors.Details.Code != code) {
			t.Fatalf("%s %s: status=%d code=%s, want %d %s, decode=%v", method, path, w.Code, resp.Errors.Details.Code, want, code, err)
		}
		return resp.Data
	}
	const blocked = platformlife.CodeObjectStorePreserved
	for _, bad := range []string{"delete", "Delete the data", "delete the data "} {
		call("POST", base, withDelete(0, pair, bad), 400, "invalid_delete_data")
		call("POST", base, withDelete(0, `{"enabled":false}`, bad), 400, "invalid_delete_data")
	}
	// The approval never enables a pair.
	call("POST", base, withDelete(0, pair, platformlife.DeleteDataApproval), 409, blocked)
	var created platformlife.Installation
	if err := json.Unmarshal(call("POST", base, platformBody("10.200.200.1", 2, 0), 200, ""), &created); err != nil || created.ID == "" {
		t.Fatal("create", err)
	}
	id := created.ID
	one := base + "/" + id
	get := func() *platformlife.Installation {
		t.Helper()
		in, err := store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	cur, err := platformlife.Current()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, pgdoc.M{"spec.objectStore": func() pgdoc.M {
		var v pgdoc.M
		_ = json.Unmarshal([]byte(pair), &v)
		return v
	}(), "status.components": []any{pgdoc.M{"name": "objectstore", "cluster": "workload"}}}, nil); err != nil || !ok {
		t.Fatal("seed", err)
	}
	// Without the approval the edit is refused; from the approval only the bare disabled block is accepted (the
	// unchanged pair is passed through: PreserveObjectStore deliberately accepts identical pairs).
	rev := get().Rev
	call("PUT", one, withDelete(rev, `{"enabled":false}`, ""), 409, blocked)
	call("PUT", one, withDelete(rev, `{"enabled":false,"tenantSizeGiB":100}`, platformlife.DeleteDataApproval), 409, blocked)
	call("PUT", one, withDelete(rev, strings.Replace(pair, "100,", "99,", 1), platformlife.DeleteDataApproval), 409, blocked)
	call("PUT", one, withDelete(rev, pair, "nope"), 400, "invalid_delete_data")
	if after := get(); after.Spec.ObjectStore == nil || !after.Spec.ObjectStore.Enabled {
		t.Fatal("a refused save changed the pair")
	}
	// With the approval a real change (the bare disabled block) is accepted, and the next save uses the fresh rev.
	call("PUT", one, withDelete(get().Rev, `{"enabled":false}`, platformlife.DeleteDataApproval), 200, "")
	if got := get(); got.Spec.ObjectStore == nil || got.Spec.ObjectStore.Enabled {
		t.Fatalf("the approved save did not disable the pair: %+v", got.Spec.ObjectStore)
	}
	if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, pgdoc.M{"spec.objectStore": func() pgdoc.M {
		var v pgdoc.M
		_ = json.Unmarshal([]byte(pair), &v)
		return v
	}()}, nil); err != nil || !ok {
		t.Fatal("seed on again", err)
	}
	// A run start without the approval is refused (components recorded); with the approval it is accepted and recorded.
	call("POST", one+"/runs", `{"kind":"remove","confirm":"remove lab"}`, 409, blocked)
	call("POST", one+"/runs", `{"kind":"remove","deleteData":"yes"}`, 400, "invalid_delete_data")
	call("POST", one+"/runs", `{"kind":"remove","deleteData":"`+platformlife.DeleteDataApproval+`"}`, 202, "")
	runs, err := store.Runs(ctx, id, 10)
	if err != nil || len(runs) != 1 || !runs[0].DeleteData || runs[0].Kind != platformlife.RunRemove {
		t.Fatalf("runs %+v, %v", runs, err)
	}
	if fin, err := store.CancelRun(ctx, jobs, id, runs[0].ID); err != nil || fin == nil {
		t.Fatal("cancel", err)
	}
	if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, pgdoc.M{"spec.objectStore": func() pgdoc.M {
		var v pgdoc.M
		_ = json.Unmarshal([]byte(`{"enabled":false}`), &v)
		return v
	}()}, nil); err != nil || !ok {
		t.Fatal("seed off", err)
	}
	// The approval does not accept a run that keeps the pair enabled, and part seed refuses it too.
	if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, id, pgdoc.M{"spec.objectStore": func() pgdoc.M {
		var v pgdoc.M
		_ = json.Unmarshal([]byte(pair), &v)
		return v
	}()}, nil); err != nil || !ok {
		t.Fatal("seed on", err)
	}
	call("POST", one+"/runs", `{"kind":"apply","deleteData":"`+platformlife.DeleteDataApproval+`"}`, 409, blocked)
	call("POST", one+"/runs", `{"kind":"apply","part":"seed","targetBom":"`+cur.SHA256+`","deleteData":"`+platformlife.DeleteDataApproval+`"}`, 409, blocked)
}

func TestPlatformObjectStoreClaimSettingsBoundaries(t *testing.T) {
	ctx := t.Context()
	db := freshPG(t)
	enc := textcrypt.New("test-key")
	fakePVE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected site write: %s", r.Method)
		}
		http.Error(w, `{"errors":{"fixture":"unavailable"}}`, http.StatusInternalServerError)
	}))
	t.Cleanup(fakePVE.Close)
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
		"provider": "proxmox", "region": "lab", "apiUrl": fakePVE.URL, "tokenId": "proxcloud@pve!platform", "importStorage": "nas-templates",
		"network": pgdoc.M{"cidrPool": "10.100.0.0/16"}}, "secret": pgdoc.M{"tokenSecret": enc.Encrypt(portalToken)}})
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "admin-sub", "role": "ADMIN"})
	store := platformlife.NewStore(db, enc)
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, nil,
		externalservice.NewService(externalservice.NewRepo(db), enc), "", "", "")
	h.SetPlatform(store)
	h.SetProxmox(func(es *externalservice.ExternalService) (*pve.Service, error) {
		c, err := pve.New(es.PVEConfig())
		return &pve.Service{C: c, ServiceID: es.ID}, err
	})
	router := chi.NewRouter()
	h.Routes(router)

	const base = "/admin/platform/installations"
	const pair = `{"enabled":true,"tenantSizeGiB":1,"internalCapacityGiB":65536,"storageProfile":"std","gatewayIP":"10.200.200.205","host":"s3.example.org","pathStyle":true}`
	const blocked = platformlife.CodeObjectStorePreserved
	const invalid = "invalid_installation"
	call := func(t *testing.T, method, path, input string, want int, code string) json.RawMessage {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(input))
		r = r.WithContext(httpx.WithRC(ctx, &httpx.RequestContext{Sub: "admin-sub"}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		var resp struct {
			Data   json.RawMessage `json:"data"`
			Errors struct {
				Details struct{ Code string } `json:"details"`
			} `json:"errors"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != want || (code != "" && resp.Errors.Details.Code != code) {
			t.Fatalf("%s: status %d code %q, want %d %q (decode %v)", method, w.Code, resp.Errors.Details.Code, want, code, err)
		}
		return resp.Data
	}

	legacy := strings.Replace(pair, `"internalCapacityGiB":65536,`, "", 1)
	invalidBlocks := []struct{ name, block string }{
		{"missing internal capacity", legacy},
		{"oversized tenant claim", strings.Replace(pair, `"tenantSizeGiB":1`, `"tenantSizeGiB":65537`, 1)},
		{"wrong profile", strings.Replace(pair, `"std"`, `"other"`, 1)},
	}
	for _, tc := range invalidBlocks {
		t.Run("new/"+tc.name, func(t *testing.T) {
			call(t, http.MethodPost, base, platformObjectStoreBody(0, tc.block), http.StatusBadRequest, invalid)
		})
	}
	var created platformlife.Installation
	if err := json.Unmarshal(call(t, http.MethodPost, base, platformObjectStoreBody(0, pair), http.StatusOK, ""), &created); err != nil || created.ID == "" ||
		created.Spec.ObjectStore == nil || created.Spec.ObjectStore.TenantSizeGiB != 1 || created.Spec.ObjectStore.InternalCapacityGiB != 65536 {
		t.Fatal("failed to save the valid size boundaries", err)
	}
	one := base + "/" + created.ID
	get := func(t *testing.T) *platformlife.Installation {
		t.Helper()
		in, err := store.Get(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	var legacyBlock pgdoc.M
	if err := json.Unmarshal([]byte(legacy), &legacyBlock); err != nil {
		t.Fatal(err)
	}
	// seed stores the block as an older build saved it, or none when block is nil, so no subtest depends on another.
	seed := func(t *testing.T, block pgdoc.M) *platformlife.Installation {
		t.Helper()
		set := pgdoc.M{"name": "lab"}
		var unset []string
		if block == nil {
			unset = []string{"spec.objectStore"}
		} else {
			set["spec.objectStore"] = block
		}
		if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, created.ID, set, unset); err != nil || !ok {
			t.Fatal("seed the saved store block", err)
		}
		return get(t)
	}
	for _, tc := range invalidBlocks {
		t.Run("absent/"+tc.name, func(t *testing.T) {
			before := seed(t, nil)
			call(t, http.MethodPut, one, platformObjectStoreBody(before.Rev, tc.block), http.StatusBadRequest, invalid)
			if before.Spec.ObjectStore != nil || !reflect.DeepEqual(before, get(t)) {
				t.Fatal("a refused save of newly enabled settings changed the record")
			}
		})
	}
	withTLS := func(mode string) string { return strings.TrimSuffix(legacy, "}") + `,"tls":{"mode":"` + mode + `"}}` }
	for _, tc := range []struct {
		name, block string
		wantTLS     *platformlife.StoreTLS
	}{
		{name: "omitted", block: ""},
		{name: "null", block: "null"},
		{name: "unchanged", block: legacy},
		{name: "TLS only", block: withTLS("internal"), wantTLS: &platformlife.StoreTLS{Mode: platformlife.StoreTLSInternal}},
	} {
		t.Run("legacy/"+tc.name, func(t *testing.T) {
			before := seed(t, legacyBlock)
			input := strings.Replace(platformObjectStoreBody(before.Rev, tc.block), `"name":"lab"`, `"name":"renamed"`, 1)
			call(t, http.MethodPut, one, input, http.StatusOK, "")
			after := get(t)
			want := *before.Spec.ObjectStore
			want.TLS = tc.wantTLS
			if before.Name != "lab" || after.Name != "renamed" || after.Rev != before.Rev+1 ||
				!reflect.DeepEqual(after.Spec.ObjectStore, &want) || want.InternalCapacityGiB != 0 {
				t.Fatal("the save did not keep the historical claim settings and apply the other edit")
			}
		})
	}
	t.Run("preflight names stored invalid claim settings", func(t *testing.T) {
		before := seed(t, legacyBlock)
		var reply struct {
			OK     bool                 `json:"ok"`
			Checks []platformlife.Check `json:"checks"`
		}
		err := json.Unmarshal(call(t, http.MethodPost, one+"/preflight", "", http.StatusOK, ""), &reply)
		if err != nil || reply.OK || !slices.ContainsFunc(reply.Checks, func(c platformlife.Check) bool {
			return c.ID == "spec" && c.Status == platformlife.CheckFail && strings.Contains(c.Message, "spec.objectStore.internalCapacityGiB 0")
		}) || !reflect.DeepEqual(before, get(t)) {
			t.Fatal("preflight did not name the invalid claim setting or changed the saved record", err)
		}
	})
	t.Run("forbidden changes leave the record intact", func(t *testing.T) {
		before := seed(t, legacyBlock)
		call(t, http.MethodPut, one, platformObjectStoreBody(before.Rev, withTLS("acme-http")), http.StatusBadRequest, invalid)
		call(t, http.MethodPut, one, platformObjectStoreBody(before.Rev, pair), http.StatusConflict, blocked)
		call(t, http.MethodPut, one, platformObjectStoreBody(before.Rev, `{"enabled":false}`), http.StatusConflict, blocked)
		if !reflect.DeepEqual(before, get(t)) {
			t.Fatal("a refused edit changed the saved record")
		}
	})
	t.Run("approved switch-off and disabled save", func(t *testing.T) {
		input := strings.Replace(platformObjectStoreBody(seed(t, legacyBlock).Rev, `{"enabled":false}`), `"spec":`, `"deleteData":"delete the data","spec":`, 1)
		call(t, http.MethodPut, one, input, http.StatusOK, "")
		call(t, http.MethodPut, one, platformObjectStoreBody(get(t).Rev, ""), http.StatusOK, "")
		if !reflect.DeepEqual(get(t).Spec.ObjectStore, &platformlife.ObjectStoreSpec{}) {
			t.Fatal("the approved switch-off did not leave a disabled block")
		}
		call(t, http.MethodPut, one, platformObjectStoreBody(get(t).Rev, pair), http.StatusConflict, blocked)
	})
}

// The enabled pair of the shipped BOM, once a run completed it: a Remove is refused under the run lock for each record
// alone, whatever else the body says, and starts with the approval; an ordinary apply starts without one. A save that
// gives the store gateway ArgoCD's address is refused, on a create and on an update, in either direction.
func TestPlatformRemoveKeepsACompletedStore(t *testing.T) {
	ctx := t.Context()
	db := freshPG(t)
	enc := textcrypt.New("test-key")
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
		"provider": "proxmox", "region": "lab", "apiUrl": "https://127.0.0.1:1", "importStorage": "nas-templates",
		"network": pgdoc.M{"cidrPool": "10.100.0.0/16"}}})
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "admin-sub", "role": "ADMIN"})
	store, jobs := platformlife.NewStore(db, enc), durablejobs.New(db)
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := jobs.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, nil,
		externalservice.NewService(externalservice.NewRepo(db), enc), "", "", "")
	h.SetPlatform(store)
	h.SetPlatformRuns(jobs)
	router := chi.NewRouter()
	h.Routes(router)
	call := func(method, path, input string, want int, says string) json.RawMessage {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(input))
		r = r.WithContext(httpx.WithRC(ctx, &httpx.RequestContext{Sub: "admin-sub"}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		var resp struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != want || !strings.Contains(w.Body.String(), says) {
			t.Fatalf("%s %s: %d, want %d with %q: %s", method, path, w.Code, want, says, w.Body)
		}
		return resp.Data
	}
	const base = "/admin/platform/installations"
	const pair = `{"enabled":true,"tenantSizeGiB":100,"internalCapacityGiB":50,"storageProfile":"std","gatewayIP":"10.200.200.205","host":"s3.example.org","pathStyle":true}`
	withArgo := func(body, address string) string {
		return strings.Replace(body, `"spec":{`, `"spec":{"access":{"argocd":{"address":"`+address+`","sources":["192.0.2.0/24"]}},`, 1)
	}
	const taken = "spec.objectStore.gatewayIP 10.200.200.205 is already spec.access.argocd.address"
	call("POST", base, withArgo(platformObjectStoreBody(0, pair), "10.200.200.205"), 400, taken)
	var in platformlife.Installation
	if err := json.Unmarshal(call("POST", base, withArgo(platformObjectStoreBody(0, pair), "10.200.200.206"), 200, ""), &in); err != nil || in.ID == "" {
		t.Fatal("create", err)
	}
	one := base + "/" + in.ID
	call("PUT", one, withArgo(platformObjectStoreBody(in.Rev, ""), "10.200.200.205"), 400, taken)

	receipt := pgdoc.M{"namespace": "ns", "sizeGiB": 1, "sent": true, "uid": "u", "resourceVersion": "1"}
	records := map[string]any{
		"storeClaims":        pgdoc.M{"installationId": in.ID, "runId": "pr-0123456789abcdef", "tenant": receipt, "internal": receipt},
		"components":         []any{pgdoc.M{"name": "objectstore", "cluster": "workload"}},
		"volumes":            []any{pgdoc.M{"component": "objectstore-internal", "handle": "lab/pve1/local-lvm/vm-9999-pvc-store"}},
		"storeBootstrapDone": true,
		"objectStore":        pgdoc.M{"tlsMode": "internal"},
	}
	set := func(status pgdoc.M) {
		t.Helper()
		if ok, err := db.C(platformlife.InstallationCollection).SetByID(ctx, in.ID, pgdoc.M{"status": status}, nil); err != nil || !ok {
			t.Fatal("seed", err)
		}
	}
	const refused = platformlife.CodeObjectStorePreserved
	all := pgdoc.M{"phase": "ready"}
	for key, record := range records {
		set(pgdoc.M{"phase": "ready", key: record})
		call("POST", one+"/runs", `{"kind":"remove","confirm":"remove lab"}`, 409, refused)
		all[key] = record
	}
	set(all)
	call("POST", one+"/runs", `{"kind":"remove"}`, 409, refused)
	if runs, err := store.Runs(ctx, in.ID, 10); err != nil || len(runs) != 0 {
		t.Fatalf("a refused Remove left a run: %+v %v", runs, err)
	}
	start := func(body string) string {
		t.Helper()
		var out struct{ RunID string }
		if err := json.Unmarshal(call("POST", one+"/runs", body, 202, ""), &out); err != nil || out.RunID == "" {
			t.Fatal("run", err)
		}
		return out.RunID
	}
	finish := func(id string) {
		t.Helper()
		if ok, err := db.C(platformlife.RunCollection).SetByID(ctx, id, pgdoc.M{"state": platformlife.RunFailed}, nil); err != nil || !ok {
			t.Fatal("finish", err)
		}
	}
	finish(start(`{"kind":"apply"}`))
	// A Remove an earlier portal started has no approval: none of its writes may touch the records.
	id := start(`{"kind":"remove","deleteData":"` + platformlife.DeleteDataApproval + `"}`)
	wipe := func(_ *platformlife.Run, in *platformlife.Installation, _ *platformlife.Secrets) error {
		in.Status.Volumes = nil
		return nil
	}
	if ok, err := db.C(platformlife.RunCollection).SetByID(ctx, id, pgdoc.M{"deleteData": false}, nil); err != nil || !ok {
		t.Fatal(err)
	}
	if err := store.Mutate(ctx, id, wipe); !errors.Is(err, platformlife.ErrObjectStorePreserved) {
		t.Fatalf("an unapproved Remove dropped a store volume: %v", err)
	}
	if ok, err := db.C(platformlife.RunCollection).SetByID(ctx, id, pgdoc.M{"deleteData": true}, nil); err != nil || !ok {
		t.Fatal(err)
	}
	if err := store.Mutate(ctx, id, wipe); err != nil {
		t.Fatalf("an approved Remove: %v", err)
	}
}
