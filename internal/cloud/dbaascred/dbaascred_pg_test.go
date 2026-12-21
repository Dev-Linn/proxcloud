//go:build integration

package dbaascred

import (
	"context"
	"encoding/json"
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
	mu               sync.Mutex
	users            map[string]string // accessKey -> secretKey
	policed          map[string]bool
	attached         map[string]bool
	bucket           bool
	versioned        bool
	rejectAttachOnce bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{users: map[string]string{}, policed: map[string]bool{}, attached: map[string]bool{}}
}

type storeSnapshot struct {
	secret              string
	versioned           bool
	attached            bool
	rejectAttachPending bool
}

func (f *fakeStore) snapshot(user string) storeSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return storeSnapshot{secret: f.users[user], versioned: f.versioned, attached: f.attached[user], rejectAttachPending: f.rejectAttachOnce}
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
			policy, user := r.URL.Query().Get("policyName"), r.URL.Query().Get("userOrGroup")
			if policy != user || !f.policed[policy] || f.users[user] == "" {
				http.Error(w, "expected an existing policy named for the existing user", http.StatusBadRequest)
				return
			}
			if f.rejectAttachOnce {
				f.rejectAttachOnce = false
				http.Error(w, "attachment unavailable", http.StatusServiceUnavailable)
				return
			}
			f.attached[user] = true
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
	case r.Method == http.MethodPut && r.URL.Query().Has("versioning"):
		if !f.bucket || !strings.Contains(string(body), "<Status>Enabled</Status>") {
			http.Error(w, "expected versioning enabled on an existing bucket", http.StatusBadRequest)
			return
		}
		f.versioned = true
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPut:
		f.bucket = true
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

const fixtureBucket = "fixture-backups"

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
	admin, initialStore := fakeAdminCfg(t)
	ak, sk, err := repo.Ensure(ctx, admin, fixtureBucket, "p1", "svc-dbaas")
	if err != nil {
		t.Fatal(err)
	}
	initial := initialStore.snapshot(ak)
	correctUser := ak == client.BackupProjectUser("p1")
	if !correctUser || initial.secret != sk || !initial.versioned || !initial.attached {
		t.Fatalf("first Ensure: expected user=%t, secret matches=%t, versioned=%t, policy attached=%t; want all true",
			correctUser, initial.secret == sk, initial.versioned, initial.attached)
	}
	assertRepair := func(t *testing.T, target client.ObjectStoreConfig, store *fakeStore) {
		t.Helper()
		ak2, sk2, err := repo.Ensure(ctx, target, fixtureBucket, "p1", "svc-dbaas")
		if err != nil {
			t.Fatalf("repair failed: %v", err)
		}
		if ak2 != ak || sk2 != sk {
			t.Fatal("Ensure after the store lost state did not return the stored credential")
		}
		if state := store.snapshot(ak); state.secret != sk || !state.versioned || !state.attached {
			t.Fatalf("repair: secret matches=%t, versioned=%t, policy attached=%t; want all true",
				state.secret == sk, state.versioned, state.attached)
		}
	}
	t.Run("healthy", func(t *testing.T) {
		empty, store := fakeAdminCfg(t)
		assertRepair(t, empty, store)
	})
	t.Run("interrupted", func(t *testing.T) {
		empty, store := fakeAdminCfg(t)
		store.mu.Lock()
		store.rejectAttachOnce = true
		store.mu.Unlock()
		if _, _, err := repo.Ensure(ctx, empty, fixtureBucket, "p1", "svc-dbaas"); err == nil {
			t.Fatal("a rejected policy attachment was reported as successful")
		}
		state := store.snapshot(ak)
		if state.rejectAttachPending {
			t.Fatal("repair failed before consuming the injected attachment failure")
		}
		stored, err := repo.Get(ctx, "p1", "svc-dbaas")
		if err != nil {
			t.Fatalf("read credential after interrupted repair: %v", err)
		}
		storedMatches := stored != nil && stored.AccessKey == ak && stored.SecretKey == sk
		if !storedMatches || state.secret != sk || !state.versioned || state.attached {
			t.Fatalf("interrupted repair: stored credential matches=%t, store secret matches=%t, versioned=%t, policy attached=%t; want true, true, true, false",
				storedMatches, state.secret == sk, state.versioned, state.attached)
		}
		assertRepair(t, empty, store)
	})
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
			ak, sk, err := repo.Ensure(ctx, admin, fixtureBucket, "p2", "svc-dbaas")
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
			t.Fatal("concurrent Ensure returned different credentials")
		}
	}
	if store.snapshot(first.ak).secret != first.sk {
		t.Fatal("store user secret does not match the returned secret")
	}
	const docID = "p2_svc-dbaas"
	if c, err := repo.Get(ctx, "p2", "svc-dbaas"); err != nil || c == nil || c.SecretKey != first.sk {
		t.Fatalf("stored %s does not match the returned secret: %v", docID, err)
	}
}
