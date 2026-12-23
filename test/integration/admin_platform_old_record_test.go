//go:build integration

package integration

import (
	"context"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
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

// GET …/plan reads what runs on the seed: with a record older than the platform (a restored portal database) it blocks
// the apply with record_outdated and still has the upgrade.
func TestPlatformPlanSeesAnOldRecord(t *testing.T) {
	db, ctx := freshPG(t), context.Background()
	pemOf := func(s *httptest.Server) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}))
	}
	seed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications":
			_, _ = io.WriteString(w, `{"items":[{"metadata":{"name":"pc-platform-kamaji-etcd"},"spec":{"source":{"targetRevision":"0.19.0"}}}]}`)
		case "/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-platform/machines":
			_, _ = io.WriteString(w, `{"items":[{"metadata":{"name":"cp-1","labels":{"cluster.x-k8s.io/control-plane":""}},"spec":{"infrastructureRef":{"name":"cp-1"}}}]}`)
		case "/apis/infrastructure.cluster.x-k8s.io/v1alpha2/namespaces/pc-platform/proxmoxmachines":
			_, _ = io.WriteString(w, `{"items":[{"metadata":{"name":"cp-1"},"spec":{"memoryMiB":4096}}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(seed.Close)
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "admin-sub", "role": "ADMIN"})
	jobs := durablejobs.New(db)
	if err := jobs.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	store := platformlife.NewStore(db, textcrypt.New("test-key"))
	if err := store.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	in := &platformlife.Installation{Name: "lab", ServiceID: "svc-pve"}
	if err := store.Create(ctx, in); err != nil {
		t.Fatal(err)
	}
	run, err := store.StartRun(ctx, jobs, in.ID, platformlife.RunApply, "admin-sub", "", "", "", platformlife.SeedBackup{}, platformlife.RollRead{}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	prev, err := platformlife.Previous()
	if err != nil {
		t.Fatal(err)
	}
	old := prev[slices.IndexFunc(prev, func(b platformlife.Embedded) bool { return b.Release == "0.16.1" })]
	if err := store.Mutate(ctx, run.ID, func(r *platformlife.Run, in *platformlife.Installation, sec *platformlife.Secrets) error {
		r.State = platformlife.RunFailed
		in.Status.BOM = &platformlife.BOMRef{Release: old.Release, SHA256: old.SHA256}
		in.Status.Seed = &platformlife.SeedStatus{VMID: 120, APIServer: seed.URL, CACert: pemOf(seed)}
		sec.SeedKubeconfig = &platformlife.SeedKubeconfig{Server: seed.URL, CA: pemOf(seed), Token: "seed-token-0123456789"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, audit.NewService(audit.NewRepo(db), slog.Default()),
		externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key")), "", "", "")
	h.SetPlatform(store)
	h.SetPlatformRuns(jobs)
	router := chi.NewRouter()
	h.Routes(router)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/admin/platform/installations/"+in.ID+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub"})))
		return w
	}
	w := call(http.MethodGet, "/plan", "")
	want := fmt.Sprintf(`"blocking":["%s: The platform runs newer charts than release 0.16.1 has`, platformlife.CodeRecordOutdated)
	if a := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(a, want) || !strings.Contains(a, `"upgrade":{"from":{"release":"0.16.1"`) {
		t.Fatalf("the plan of an old record: %d %s", w.Code, a)
	}

	// The start of an upgrade reads the control plane machine that runs: 6 GiB in the settings are not enough.
	cur, err := platformlife.Current()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.C(platformlife.InstallationCollection).SetByID(ctx, in.ID, pgdoc.M{"spec": pgdoc.M{"clusters": []pgdoc.M{{"controlPlane": pgdoc.M{"node": "pve1", "cores": 2, "memoryMiB": 6144, "diskGiB": 30}}}}}, nil); err != nil {
		t.Fatal(err)
	}
	w = call(http.MethodPost, "/runs", fmt.Sprintf(`{"kind":"apply","targetBom":%q}`, cur.SHA256))
	if a := w.Body.String(); w.Code != http.StatusConflict || !strings.Contains(a, "has 4 GiB of memory") || !strings.Contains(a, "The settings say 6 GiB, and no apply has given it to the machines yet") {
		t.Fatalf("an upgrade on a control plane machine of 4 GiB: %d %s", w.Code, a)
	}
}
