package client

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestProjectPolicyRoundTrip(t *testing.T) {
	raw, _ := json.Marshal(projectPolicyDoc([]string{"a", "b"}))
	var doc struct{ Statement []rustfsPolicyStmt }
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if got := policyBuckets(doc.Statement); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("buckets = %v", got)
	}
	// The Deny on bucket create/delete never reads as ownership, and an empty project owns nothing.
	raw, _ = json.Marshal(projectPolicyDoc(nil))
	doc.Statement = nil
	_ = json.Unmarshal(raw, &doc)
	if got := policyBuckets(doc.Statement); len(got) != 0 {
		t.Fatalf("empty project owns %v", got)
	}
	if doc.Statement[0].Effect != "Deny" {
		t.Fatalf("first statement = %+v", doc.Statement[0])
	}
}

func TestKeepLastUsage(t *testing.T) {
	old := map[string]any{"sizeInBytes": 42.0, "objectCount": 3.0, "sizeInGb": "0.01"}
	fresh := map[string]any{"sizeInBytes": int64(0), "objectCount": int64(0), "usageUnknown": true, "quotaBytes": int64(9)}
	KeepLastUsage(old, fresh)
	if fresh["sizeInBytes"] != 42.0 || fresh["objectCount"] != 3.0 || fresh["usageUnknown"] != nil || fresh["quotaBytes"] != int64(9) {
		t.Fatalf("merged = %v", fresh)
	}
	known := map[string]any{"sizeInBytes": int64(7)}
	KeepLastUsage(old, known)
	if known["sizeInBytes"] != int64(7) {
		t.Fatalf("known usage overwritten: %v", known)
	}
}

// fakeAdmin proves EnsureInternalBucket's calls: an admin endpoint (path prefix /rustfs/admin/v3/) plus the S3
// bucket calls HeadBucket/CreateBucket/PutBucketVersioning on the same server.
type fakeAdmin struct {
	mu          sync.Mutex
	auth        []string
	calls       []string
	createCode  int // status override for PUT /<bucket> create
	userKnown   bool
	bucketKnown bool
	addUsers    int
}

func (f *fakeAdmin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	body, _ := io.ReadAll(r.Body)
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	if strings.HasPrefix(r.URL.Path, "/rustfs/admin/v3/") {
		switch r.URL.Path {
		case "/rustfs/admin/v3/user-info":
			if !f.userKnown {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("no such user"))
				return
			}
			_, _ = w.Write([]byte(`{"accessKey":"u","status":"enabled"}`))
		case "/rustfs/admin/v3/add-user":
			f.addUsers++
			f.userKnown = true
			if !strings.Contains(string(body), `"secretKey"`) || !strings.Contains(string(body), `"enabled"`) {
				t := "bad add-user body: " + string(body)
				http.Error(w, t, http.StatusBadRequest)
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
		return
	}
	switch {
	case r.Method == http.MethodHead:
		if f.bucketKnown {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPut && strings.Contains(r.URL.RawQuery, "versioning"):
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPut:
		if f.createCode != 0 {
			http.Error(w, "fail", f.createCode)
			return
		}
		f.bucketKnown = true
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestEnsureInternalBucket(t *testing.T) {
	fa := &fakeAdmin{}
	srv := httptest.NewServer(fa)
	defer srv.Close()
	cfg := ObjectStoreConfig{AdminURL: srv.URL, Region: "us-east-1", AdminAccessKey: "AK", AdminSecretKey: "SK"}
	policy := map[string]any{"Version": "2012-10-17", "Statement": []any{}}
	if err := EnsureInternalBucket(context.Background(), cfg, "cnpg-backups", "cnpg-backup", "SK1", policy); err != nil {
		t.Fatal(err)
	}
	if len(fa.auth) == 0 {
		t.Fatal("no requests")
	}
	for _, a := range fa.auth {
		if !strings.HasPrefix(a, "AWS4-HMAC-SHA256 ") {
			t.Errorf("unsigned request: %q", a)
		}
	}
	for _, want := range []string{"HEAD /cnpg-backups", "PUT /cnpg-backups", "versioning", "add-user", "add-canned-policy", "set-user-or-group-policy"} {
		found := false
		for _, c := range fa.calls {
			if strings.Contains(c, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("missing %q in %v", want, fa.calls)
		}
	}
	if fa.addUsers != 1 {
		t.Fatalf("add-user calls = %d", fa.addUsers)
	}
	// Second call: user exists, add-user is skipped; bucket exists, create is skipped; versioning re-enabled.
	before := len(fa.calls)
	if err := EnsureInternalBucket(context.Background(), cfg, "cnpg-backups", "cnpg-backup", "SK2", policy); err != nil {
		t.Fatal(err)
	}
	if fa.addUsers != 1 {
		t.Fatalf("second run rotated the user secret: add-user calls = %d", fa.addUsers)
	}
	if len(fa.calls)-before == 0 {
		t.Fatal("second run made no calls")
	}
	for _, c := range fa.calls[before:] {
		if strings.Contains(c, "PUT /cnpg-backups") && !strings.Contains(c, "versioning") {
			t.Errorf("second run recreated the bucket: %v", fa.calls[before:])
		}
	}
	// A failed CreateBucket returns an error, never swallowed.
	fail := &fakeAdmin{createCode: http.StatusInternalServerError}
	srv2 := httptest.NewServer(fail)
	defer srv2.Close()
	if err := EnsureInternalBucket(context.Background(), ObjectStoreConfig{AdminURL: srv2.URL, AdminAccessKey: "AK", AdminSecretKey: "SK"},
		"cnpg-backups", "cnpg-backup", "SK", policy); err == nil {
		t.Fatal("a 500 on CreateBucket was swallowed")
	}
	// A 500 on the user read is returned, not treated as an absent user.
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/user-info"):
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv3.Close()
	if err := EnsureInternalBucket(context.Background(), ObjectStoreConfig{AdminURL: srv3.URL, AdminAccessKey: "AK", AdminSecretKey: "SK"},
		"cnpg-backups", "cnpg-backup", "SK", policy); err == nil {
		t.Fatal("a 500 on the user read was swallowed")
	}
	// Invalid input is refused before any request.
	if err := EnsureInternalBucket(context.Background(), cfg, "bad bucket", "u", "s", policy); err == nil {
		t.Fatal("bad bucket name accepted")
	}
}

// The CA bundle replaces the system roots: a server certificate signed by a private CA is trusted only when its
// CA is in CABundle, and a malformed bundle is refused before any request.
func TestCABundleVerifiesGatewayCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/list-canned-policies") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`<ListAllMyBucketsResult><Buckets/></ListAllMyBucketsResult>`))
	}))
	defer srv.Close()
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	bad := ObjectStoreConfig{S3Endpoint: srv.URL, AdminURL: srv.URL, AdminAccessKey: "AK", AdminSecretKey: "SK"}
	if err := CheckRustFS(context.Background(), bad); err == nil {
		t.Fatal("an untrusted private CA was accepted without a bundle")
	}
	good := bad
	good.CABundle = caPEM
	if err := CheckRustFS(context.Background(), good); err != nil {
		t.Fatalf("CA bundle not trusted: %v", err)
	}
	broken := bad
	broken.CABundle = "not a pem"
	if err := CheckRustFS(context.Background(), broken); err == nil {
		t.Fatal("a malformed CA bundle was accepted")
	}
	if err := EnsureInternalBucket(context.Background(), broken, "b", "u", "s", map[string]any{}); err == nil {
		t.Fatal("malformed CA bundle reached the admin calls")
	}
}

// ProjectBackupPolicy is scoped to one project's prefix in the internal bucket: objects only under
// projects/<projectID>/*, ListBucket only with that prefix, and no bucket create/delete anywhere.
func TestProjectBackupPolicyScopedToProjectPrefix(t *testing.T) {
	raw, _ := json.Marshal(ProjectBackupPolicy("cnpg-backups", "p1"))
	blob := string(raw)
	for _, want := range []string{
		`"arn:aws:s3:::cnpg-backups/projects/p1/*"`,
		`"StringLike"`, `"s3:prefix"`, `"projects/p1/"`, `"projects/p1/*"`,
	} {
		if !strings.Contains(blob, want) {
			t.Errorf("policy lacks %s: %s", want, blob)
		}
	}
	for _, bad := range []string{`"arn:aws:s3:::cnpg-backups/*"`, "projects/p2/", "p12"} {
		if strings.Contains(blob, bad) {
			t.Errorf("policy grants %s: %s", bad, blob)
		}
	}
	if BackupProjectUser("p1") == BackupProjectUser("p2") || !strings.HasPrefix(BackupProjectUser("p1"), "cnpg-backup-") {
		t.Fatalf("project users not distinct: %q %q", BackupProjectUser("p1"), BackupProjectUser("p2"))
	}
}

// EnsureProjectBackupUser creates the bucket when missing, sets the user's secret, and attaches a policy named
// after that project's user only.
func TestEnsureProjectBackupUser(t *testing.T) {
	fa := &fakeAdmin{}
	srv := httptest.NewServer(fa)
	defer srv.Close()
	cfg := ObjectStoreConfig{AdminURL: srv.URL, Region: "us-east-1", AdminAccessKey: "AK", AdminSecretKey: "SK"}
	if err := EnsureProjectBackupUser(context.Background(), cfg, "cnpg-backups", "p1", "S1"); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(fa.calls, "\n")
	for _, want := range []string{
		"add-user?accessKey=cnpg-backup-p1&format=json",
		"add-canned-policy?format=json&name=cnpg-backup-p1",
		"set-user-or-group-policy?", "userOrGroup=cnpg-backup-p1",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if err := EnsureProjectBackupUser(context.Background(), cfg, "cnpg-backups", "p2", "S2"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(fa.calls, "\n"), "userOrGroup=cnpg-backup-p2") {
		t.Fatal("second project did not get its own user")
	}
	// Invalid project ids are refused before any request.
	if err := EnsureProjectBackupUser(context.Background(), cfg, "cnpg-backups", "../p1", "S"); err == nil {
		t.Fatal("unsafe project id accepted")
	}
}

// Removing a project's backup user deletes its user and its canned policy; a missing one is not an error.
func TestRemoveProjectBackupUser(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	cfg := ObjectStoreConfig{AdminURL: srv.URL, Region: "us-east-1", AdminAccessKey: "AK", AdminSecretKey: "SK"}
	if err := RemoveProjectBackupUser(context.Background(), cfg, "p1"); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(calls, "\n")
	for _, want := range []string{
		"DELETE /rustfs/admin/v3/remove-user?accessKey=cnpg-backup-p1",
		"DELETE /rustfs/admin/v3/remove-canned-policy?",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if !strings.Contains(joined, "name=cnpg-backup-p1") {
		t.Errorf("policy name missing: %s", joined)
	}
	if err := RemoveProjectBackupUser(context.Background(), cfg, "../p1"); err == nil {
		t.Fatal("unsafe project id accepted")
	}
}
