//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// A reader deployed before the provisioning release must not discard a stored
// pair, start a run that ignores it, or accept a new one from an admin client.
func TestPlatformObjectStorePreservation(t *testing.T) {
	ctx := t.Context()
	db := freshPG(t)
	enc := textcrypt.New("test-key")
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
		"provider": "proxmox", "region": "lab", "apiUrl": "https://127.0.0.1:1", "importStorage": "nas-templates",
		"network": pgdoc.M{"cidrPool": "10.100.0.0/16"}}})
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
	router := chi.NewRouter()
	h.Routes(router)
	const base = "/admin/platform/installations"
	const pair = `{"enabled":true,"tenantSizeGiB":100,"internalCapacityGiB":50,"storageProfile":"std","gatewayIP":"10.200.200.205","tlsSecretRef":"store-tls","host":"s3.example.org","pathStyle":true}`
	body := func(rev int64, settings string) string {
		b := platformBody("10.200.200.1", 2, rev)
		if settings == "" {
			return b
		}
		return strings.Replace(b, `"spec":{`, `"spec":{"objectStore":`+settings+`,`, 1)
	}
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
	call("support-sub", "POST", base, body(0, pair), 403, "")
	call("admin-sub", "POST", base, body(0, `{"enabled":true,"rootKey":"must-not-echo"}`), 400, "")
	call("admin-sub", "POST", base, body(0, pair), 409, blocked)
	var created platformlife.Installation
	if err := json.Unmarshal(call("admin-sub", "POST", base, body(0, ""), 200, ""), &created); err != nil || created.ID == "" || created.Spec.ObjectStore != nil {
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
	call("admin-sub", "PUT", one, body(1, pair), 409, blocked)
	call("admin-sub", "PUT", one, body(1, `{"enabled":false,"tlsSecretRef":"must-not-echo"}`), 200, "")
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
		call("admin-sub", "PUT", one, body(get().Rev, req), 200, "")
		checkBlock(off)
	}
	seed(pair)
	for _, req := range []string{"", "null", pair} {
		call("admin-sub", "PUT", one, body(get().Rev, req), 200, "")
		checkBlock(pair)
	}
	before := get()
	call("admin-sub", "PUT", one, body(before.Rev-1, ""), 409, "rev_conflict")
	for _, req := range []string{off, strings.Replace(pair, "100,", "99,", 1), strings.Replace(pair, "50,", "51,", 1), strings.Replace(pair, "example.org", "example.net", 1)} {
		call("admin-sub", "PUT", one, body(before.Rev, req), 409, blocked)
	}
	_, _, err := store.Update(ctx, id, before.Rev, func(old platformlife.Installation) (*platformlife.Installation, error) {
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
	call("admin-sub", "PUT", one, body(get().Rev, ""), 200, "")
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
	call("admin-sub", "PUT", one, body(prior.Rev, ""), 200, "")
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
	_, _, err = store.Update(ctx, in.ID, in.Rev, func(next platformlife.Installation) (*platformlife.Installation, error) {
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
		_, _, err := store.Update(ctx, in.ID, base.Rev, func(next platformlife.Installation) (*platformlife.Installation, error) {
			edit(&next)
			return &next, nil
		})
		if !errors.Is(err, platformlife.ErrObjectStorePreserved) || !reflect.DeepEqual(get(), base) {
			t.Fatalf("Update did not refuse %s unchanged: %v", name, err)
		}
	}
	before, after, err := store.Update(ctx, in.ID, base.Rev, func(next platformlife.Installation) (*platformlife.Installation, error) {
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
