//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/syncjob"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// The services sync reads the store a managed-services run registers: its signing region is us-east-1 and its switch sits
// under the site's region key. Nobody opens the bucket in the portal here. A store that is switched off is not read, and a
// Ceph-like row with one key for both is read as before.
func TestServicesSyncReadsManagedObjectStore(t *testing.T) {
	const gib = 1 << 30
	ctx := t.Context()
	var size atomic.Int64
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/rustfs/admin/v3/") {
		case "info-canned-policy":
			// "gone" was deleted past the portal: its name stays in the policy, and the sync does not write it.
			fmt.Fprint(w, `{"policy":{"Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["arn:aws:s3:::gone","arn:aws:s3:::photos","arn:aws:s3:::photos/*"]}]}}`)
		case "datausageinfo":
			fmt.Fprintf(w, `{"buckets_usage":{"photos":{"size":%d,"objects_count":7}}}`, size.Load())
		case "quota/photos":
			fmt.Fprint(w, `{"quota":null}`)
		case "quota/gone":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("the sync only reads: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(store.Close)

	db := freshPG(t)
	enc := textcrypt.New("test-key")
	services := externalservice.NewService(externalservice.NewRepo(db), enc)
	repo := cloud.NewRepo(db)
	const subject = "owner"
	mustInsert(t, db, "users", pgdoc.M{"sub": subject, "email": "owner@example.test"})
	mustInsert(t, db, "organization", pgdoc.M{"_id": "org1", "name": "Fixture"})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": "org1", "sub": subject, "roles": []string{"OWNER"}})
	body := platformlife.ObjectStoreProviderBody(nil, platformlife.RenderInput{ID: "pi-1", Name: "Lab", Region: "sg1"},
		&platformlife.ObjectStoreSpec{Host: "s3.example.test"}, "root", "root-secret")
	cfg := body["config"].(map[string]any)
	cfg["adminApiUrl"] = store.URL
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "s3", "name": body["name"], "type": body["type"], "status": body["status"], "config": cfg,
		"secret": pgdoc.M{"adminAccessKey": enc.Encrypt("root"), "adminSecretKey": enc.Encrypt("root-secret")}})
	mustInsert(t, db, "project", pgdoc.M{"_id": "p1", "status": project.StatusEnabled, "organizationId": "org1",
		"memberships": []pgdoc.M{{"sub": subject, "role": project.RoleOwner}},
		// The binding as the attach writes it: the provider's signing region.
		"services": []pgdoc.M{{"serviceId": "s3", "provider": "rustfs", "region": "us-east-1"}}})
	made, err := repo.Insert(ctx, &cloud.CloudResource{Type: cloud.TypeBucket, ExternalID: "photos", Region: "us-east-1", ProjectID: "p1", ServiceID: "s3",
		Data: map[string]any{"bucketName": "photos", "sizeInBytes": 0, "objectCount": 0}})
	if err != nil {
		t.Fatal(err)
	}
	job := syncjob.New(project.NewRepo(db), services, repo, slog.Default())
	syncTo := func(what string, stored, want int64) {
		t.Helper()
		size.Store(stored)
		if _, err := job.Run(ctx); err != nil {
			t.Fatal(err)
		}
		row, err := repo.FindByID(ctx, made.ID)
		if err != nil || row == nil {
			t.Fatalf("%s: read the bucket's row: %v", what, err)
		}
		if got, _ := row.Data["sizeInBytes"].(float64); got != float64(want) || row.Region != "us-east-1" {
			t.Errorf("%s: %v bytes in region %q, want %d in us-east-1", what, row.Data["sizeInBytes"], row.Region, want)
		}
	}
	configure := func(c pgdoc.M) {
		t.Helper()
		if _, err := db.C("externalService").SetByID(ctx, "s3", c, nil); err != nil {
			t.Fatal(err)
		}
	}
	syncTo("as the run registers it", 5*gib, 5*gib)
	firstPast := func() map[string]any {
		t.Helper()
		row, err := repo.FindByID(ctx, made.ID)
		if err != nil || row == nil {
			t.Fatal(err)
		}
		past, _ := row.Data["pastUsage"].([]any)
		if len(past) == 0 {
			t.Fatal("no pastUsage: the hours before the first sync would be billed at the size it found")
		}
		return past[0].(map[string]any)
	}
	since := firstPast()
	if at, err := time.Parse(time.RFC3339, since["until"].(string)); err != nil || time.Since(at) > time.Minute || since["sizeInBytes"] != 0.0 {
		t.Errorf("pastUsage %v, want size 0 until the sync that first saw data", since)
	}
	syncTo("after an upload with an S3 client", 9*gib, 9*gib)
	if got := firstPast(); !reflect.DeepEqual(got, since) {
		t.Errorf("pastUsage starts with %v, want %v", got, since)
	}

	h := project.NewHandler(project.NewService(project.NewRepo(db), org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db), nil),
		project.NewPolicy(org.NewPolicy(org.NewRepo(db))), org.NewService(org.NewRepo(db), billing.NewRepo(db), nil), user.NewRepo(db),
		audit.NewService(audit.NewRepo(db), slog.Default()), billing.NewRepo(db), repo, services, nil, nil, "")
	router := chi.NewRouter()
	router.Route("/api/v1", h.Routes)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/project/p1/resource-types", nil)
	req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: subject, Issuer: "https://id.example.test/realms/clients"}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	var locations struct {
		Data []struct{ Region, S3Endpoint, S3Region string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &locations); err != nil || w.Code != http.StatusOK || len(locations.Data) != 1 {
		t.Fatalf("resource-types: HTTP %d %s (%v)", w.Code, w.Body, err)
	}
	if l := locations.Data[0]; l.Region != "sg1" || l.S3Endpoint != "https://s3.example.test" || l.S3Region != "us-east-1" {
		t.Errorf("location %+v, want sg1 with the endpoint and the signing region us-east-1", l)
	}

	configure(pgdoc.M{"status": externalservice.StatusDisabled})
	syncTo("the provider disabled, its switch still on", 20*gib, 9*gib)
	configure(pgdoc.M{"status": body["status"]})
	configure(pgdoc.M{"config.services": pgdoc.M{"object-store": pgdoc.M{"sg1": false}}})
	syncTo("switched off", 20*gib, 9*gib)
	configure(pgdoc.M{"config.regions": nil, "config.services": pgdoc.M{"object-store": pgdoc.M{"us-east-1": true}}})
	syncTo("one key for both", 11*gib, 11*gib)
	configure(pgdoc.M{"status": externalservice.StatusDisabled})
	syncTo("one key for both, the provider disabled: read as before", 12*gib, 12*gib)
	configure(pgdoc.M{"status": body["status"]})
	configure(pgdoc.M{"config.services": pgdoc.M{"object-store": pgdoc.M{"us-east-1": false}}})
	syncTo("one key for both, switched off", 20*gib, 12*gib)
}
