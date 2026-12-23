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
		if r.URL.Path != "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"items":[{"metadata":{"name":"pc-platform-kamaji-etcd"},"spec":{"source":{"targetRevision":"0.19.0"}}}]}`)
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
	if err := store.Mutate(ctx, run.ID, func(_ *platformlife.Run, in *platformlife.Installation, sec *platformlife.Secrets) error {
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
	router := chi.NewRouter()
	h.Routes(router)
	req := httptest.NewRequest(http.MethodGet, "/admin/platform/installations/"+in.ID+"/plan", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub"})))
	want := fmt.Sprintf(`"blocking":["%s: The platform runs newer charts than release 0.16.1 has`, platformlife.CodeRecordOutdated)
	if a := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(a, want) || !strings.Contains(a, `"upgrade":{"from":{"release":"0.16.1"`) {
		t.Fatalf("the plan of an old record: %d %s", w.Code, a)
	}
}
