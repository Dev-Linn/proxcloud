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
