//go:build integration

package dbaascred

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

func pgDB(t *testing.T) *pgdoc.DB {
	t.Helper()
	ctx := context.Background()
	p, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("cred"), tcpostgres.WithUsername("cred"), tcpostgres.WithPassword("cred"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(p) })
	dsn, err := p.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgdoc.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	return db
}

// fakeStore is a RustFS admin/S3 endpoint that remembers which users exist and their secrets: a fresh one
// models a store that lost its state (object storage off then on, or a re-apply).
type fakeStore struct {
	mu      sync.Mutex
	users   map[string]string // accessKey -> secretKey
	policed map[string]bool
	bucket  bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{users: map[string]string{}, policed: map[string]bool{}}
}

func (f *fakeStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if strings.HasPrefix(r.URL.Path, "/rustfs/admin/v3/") {
		switch r.URL.Path {
		case "/rustfs/admin/v3/user-info":
			ak := r.URL.Query().Get("accessKey")
			if _, ok := f.users[ak]; !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("no such user"))
				return
			}
			_, _ = w.Write([]byte(`{"accessKey":"` + ak + `","status":"enabled"}`))
		case "/rustfs/admin/v3/add-user":
			var b struct {
				SecretKey string `json:"secretKey"`
			}
			if err := json.Unmarshal(body, &b); err != nil || b.SecretKey == "" {
				http.Error(w, "bad add-user body", http.StatusBadRequest)
				return
			}
			f.users[r.URL.Query().Get("accessKey")] = b.SecretKey
		case "/rustfs/admin/v3/add-canned-policy":
			f.policed[r.URL.Query().Get("name")] = true
		case "/rustfs/admin/v3/set-user-or-group-policy":
			if !f.policed[r.URL.Query().Get("policyName")] {
				http.Error(w, "policy missing", http.StatusBadRequest)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	switch {
	case r.Method == http.MethodHead:
		if f.bucket {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPut:
		f.bucket = true
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func fakeAdminCfg(t *testing.T) (client.ObjectStoreConfig, *fakeStore) {
	t.Helper()
	fs := newFakeStore()
	srv := httptest.NewServer(fs)
	t.Cleanup(srv.Close)
	return client.ObjectStoreConfig{AdminURL: srv.URL, Region: "us-east-1", AdminAccessKey: "AK", AdminSecretKey: "SK"}, fs
}

// A stored credential whose store lost the user is re-asserted on use: the user and its policy come back with the
// stored secret, not a new one.
func TestEnsureReassertsStoredCredentialOnAnEmptyStore(t *testing.T) {
	ctx := context.Background()
	repo := New(pgDB(t), textcrypt.New("test-key"))
	admin, store := fakeAdminCfg(t)
	ak, sk, err := repo.Ensure(ctx, admin, "cnpg-backups", "p1", "svc-dbaas")
	if err != nil {
		t.Fatal(err)
	}
	if ak != client.BackupProjectUser("p1") || store.users[ak] != sk {
		t.Fatalf("first Ensure: ak=%q sk=%q stored=%v", ak, sk, store.users)
	}
	// The store lost all state (object storage off then on, or Remove then apply).
	empty, emptyStore := fakeAdminCfg(t)
	ak2, sk2, err := repo.Ensure(ctx, empty, "cnpg-backups", "p1", "svc-dbaas")
	if err != nil {
		t.Fatal(err)
	}
	if ak2 != ak || sk2 != sk {
		t.Fatalf("Ensure after the store lost state: got (%q,%q), want stored (%q,%q)", ak2, sk2, ak, sk)
	}
	if emptyStore.users[ak] != sk || !emptyStore.policed[ak] {
		t.Fatalf("stored user not re-asserted on the fresh store: users=%v policed=%v", emptyStore.users, emptyStore.policed)
	}
}

// Concurrent first Ensures in one project mint one secret and every caller gets it.
func TestEnsureConcurrentFirstCreatesShareOneSecret(t *testing.T) {
	ctx := context.Background()
	repo := New(pgDB(t), textcrypt.New("test-key"))
	admin, store := fakeAdminCfg(t)
	const n = 8
	type res struct {
		ak, sk string
		err    error
	}
	out := make(chan res, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ak, sk, err := repo.Ensure(ctx, admin, "cnpg-backups", "p2", "svc-dbaas")
			out <- res{ak, sk, err}
		}()
	}
	wg.Wait()
	close(out)
	var first res
	for r := range out {
		if r.err != nil {
			t.Fatal(r.err)
		}
		if first.ak == "" {
			first = r
			continue
		}
		if r.ak != first.ak || r.sk != first.sk {
			t.Fatalf("concurrent Ensure disagreed: got (%q,%q), want (%q,%q)", r.ak, r.sk, first.ak, first.sk)
		}
	}
	if store.users[first.ak] != first.sk {
		t.Fatalf("store user secret = %q, want %q (%v)", store.users[first.ak], first.sk, fmt.Sprint(store.users))
	}
	const docID = "p2_svc-dbaas"
	if c, err := repo.Get(ctx, "p2", "svc-dbaas"); err != nil || c == nil || c.SecretKey != first.sk {
		t.Fatalf("stored %s = %+v %v, want secret %q", docID, c, err, first.sk)
	}
}
