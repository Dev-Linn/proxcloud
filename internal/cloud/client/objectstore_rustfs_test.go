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

// BackupProjectBucket names one bucket per project from the configured base name: "<base>-<projectId>". With the
// default base that is 37 characters, a valid S3 bucket name; distinct projects never share one.
func TestBackupProjectBucket(t *testing.T) {
	got := BackupProjectBucket("cnpg-backups", "665f0123456789abcdef0123")
	if got != "cnpg-backups-665f0123456789abcdef0123" || len(got) != 37 || !ValidBucketName(got) {
		t.Fatalf("bucket = %q", got)
	}
	if BackupProjectBucket("cnpg-backups", "p1") == BackupProjectBucket("cnpg-backups", "p2") {
		t.Fatal("two projects share a bucket")
	}
	for _, bad := range []string{"", "a", "A", "ab", "-a", "a-", "a..b", "10.0.0.1", "a_b", "x/y"} {
		if ValidBucketName(bad) {
			t.Errorf("ValidBucketName(%q) = true", bad)
		}
	}
	for _, ok := range []string{"cnpg-backups-p1", "abc", "a.b-c", "cnpg-backups-665f0123456789abcdef0123"} {
		if !ValidBucketName(ok) {
			t.Errorf("ValidBucketName(%q) = false", ok)
		}
	}
	if BackupProjectUser("p1") == BackupProjectUser("p2") || !strings.HasPrefix(BackupProjectUser("p1"), "cnpg-backup-") {
		t.Fatalf("project users not distinct: %q %q", BackupProjectUser("p1"), BackupProjectUser("p2"))
	}
}

// ProjectBackupPolicy is the exact canned policy of one project's backup user: the project's own bucket gets what
// barman-cloud needs with NO prefix condition on ListBucket (RustFS 1.0.7 authorizes HeadBucket as ListBucket and a
// HeadBucket carries no prefix), every other bucket is unreachable, and bucket create/delete plus bucket-config
// writes are denied everywhere. No action outside RustFS 1.0.7's action list is named (the admin API refuses
// unknown ones).
func TestProjectBackupPolicyExact(t *testing.T) {
	raw, err := json.Marshal(ProjectBackupPolicy("cnpg-backups", "p1"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version   string `json:"Version"`
		Statement []struct {
			Effect    string   `json:"Effect"`
			Action    []string `json:"Action"`
			Resource  []string `json:"Resource"`
			Condition any      `json:"Condition"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != "2012-10-17" || len(doc.Statement) != 3 {
		t.Fatalf("policy = %s", raw)
	}
	deny, bucket, object := doc.Statement[0], doc.Statement[1], doc.Statement[2]
	if deny.Effect != "Deny" || strings.Join(deny.Resource, ",") != "arn:aws:s3:::*" {
		t.Fatalf("deny = %+v", deny)
	}
	for _, a := range []string{"s3:CreateBucket", "s3:DeleteBucket", "s3:PutBucketPolicy", "s3:DeleteBucketPolicy", "s3:PutBucketVersioning", "s3:PutBucketObjectLockConfiguration", "s3:PutBucketLifecycle", "s3:PutBucketAcl"} {
		if !slices.Contains(deny.Action, a) {
			t.Errorf("deny lacks %s", a)
		}
	}
	if bucket.Effect != "Allow" || strings.Join(bucket.Resource, ",") != "arn:aws:s3:::cnpg-backups-p1" || bucket.Condition != nil {
		t.Fatalf("bucket statement = %+v", bucket)
	}
	for _, a := range []string{"s3:ListBucket", "s3:GetBucketLocation", "s3:ListBucketMultipartUploads", "s3:ListBucketVersions"} {
		if !slices.Contains(bucket.Action, a) {
			t.Errorf("bucket statement lacks %s", a)
		}
	}
	if object.Effect != "Allow" || strings.Join(object.Resource, ",") != "arn:aws:s3:::cnpg-backups-p1/*" {
		t.Fatalf("object statement = %+v", object)
	}
	for _, a := range []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"} {
		if !slices.Contains(object.Action, a) {
			t.Errorf("object statement lacks %s", a)
		}
	}
	// No wildcard action and no access to another project's bucket or the old prefix shape.
	blob := string(raw)
	for _, bad := range []string{`"s3:*"`, `"projects/`, `projects/p1`, "cnpg-backups-p2", "cnpg-backups/*", "p12"} {
		if strings.Contains(blob, bad) {
			t.Errorf("policy grants %s: %s", bad, blob)
		}
	}
	// Every action named is one RustFS 1.0.7's policy parser accepts (crates/policy/src/policy/action.rs):
	// s3:PutLifecycleConfiguration, the AWS name, is not one of them.
	rustfsActions := map[string]bool{}
	for _, a := range []string{"s3:CreateBucket", "s3:DeleteBucket", "s3:ForceDeleteBucket", "s3:PutBucketPolicy", "s3:DeleteBucketPolicy", "s3:PutBucketVersioning", "s3:PutBucketObjectLockConfiguration", "s3:PutBucketAcl", "s3:PutBucketLifecycle", "s3:DeleteBucketCors", "s3:PutBucketCors", "s3:PutBucketEncryption", "s3:PutBucketTagging", "s3:PutBucketLogging", "s3:PutBucketNotification", "s3:PutBucketPublicAccessBlock", "s3:DeleteBucketPublicAccessBlock", "s3:PutReplicationConfiguration", "s3:ListBucket", "s3:GetBucketLocation", "s3:ListBucketMultipartUploads", "s3:ListBucketVersions", "s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts", "s3:GetObjectAttributes", "s3:GetObjectVersion", "s3:DeleteObjectVersion", "s3:GetObjectVersionAttributes"} {
		rustfsActions[a] = true
	}
	for _, st := range doc.Statement {
		for _, a := range st.Action {
			if !rustfsActions[a] {
				t.Errorf("action %q not in the RustFS 1.0.7 set", a)
			}
		}
	}
}

// EnsureProjectBackupUser creates the PROJECT's bucket when missing, sets the user's secret, and attaches a policy
// named after that project's user only.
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
		"HEAD /cnpg-backups-p1", "PUT /cnpg-backups-p1?versioning",
		"add-user?accessKey=cnpg-backup-p1&format=json",
		"add-canned-policy?format=json&name=cnpg-backup-p1",
		"set-user-or-group-policy?", "userOrGroup=cnpg-backup-p1",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if strings.Contains(joined, "HEAD /cnpg-backups?") || strings.Contains(joined, "HEAD /cnpg-backups\n") {
		t.Fatalf("the shared base bucket was touched: %s", joined)
	}
	if err := EnsureProjectBackupUser(context.Background(), cfg, "cnpg-backups", "p2", "S2"); err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(fa.calls, "\n")
	if !strings.Contains(joined, "userOrGroup=cnpg-backup-p2") || !strings.Contains(joined, "HEAD /cnpg-backups-p2") {
		t.Fatal("second project did not get its own user and bucket")
	}
	// Invalid project ids and derived bucket names are refused before any request.
	for _, bad := range []string{"../p1", "", "p1/../x"} {
		if err := EnsureProjectBackupUser(context.Background(), cfg, "cnpg-backups", bad, "S"); err == nil {
			t.Errorf("unsafe project id %q accepted", bad)
		}
	}
	if err := EnsureProjectBackupUser(context.Background(), cfg, "CNPG", "p1", "S"); err == nil {
		t.Fatal("invalid base bucket accepted")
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

// ListProjectBackupFiles follows the pages, and passes on a bucket that is not there and a store that refuses: the
// caller must not take either for "no backups".
func TestListProjectBackupFiles(t *testing.T) {
	const project = "665f0123456789abcdef0001"
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/cnpg-backups-"+project && r.URL.Path != "/cnpg-backups-"+project+"/" || q.Get("prefix") != "proxcloud/pc-d-1/" {
			t.Errorf("listed %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(status)
		switch {
		case status == http.StatusNotFound:
			_, _ = w.Write([]byte("<Error><Code>NoSuchBucket</Code></Error>"))
		case status != http.StatusOK:
			_, _ = w.Write([]byte("<Error><Code>AccessDenied</Code></Error>"))
		case q.Get("continuation-token") == "":
			_, _ = w.Write([]byte("<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>n</NextContinuationToken><Contents><Key>a</Key></Contents></ListBucketResult>"))
		default:
			_, _ = w.Write([]byte("<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>b</Key></Contents></ListBucketResult>"))
		}
	}))
	defer srv.Close()
	cfg := ObjectStoreConfig{S3Endpoint: srv.URL, AdminURL: srv.URL, Region: "us-east-1", AdminAccessKey: "root", AdminSecretKey: "fixture"}
	list := func() ([]string, error) {
		return ListProjectBackupFiles(t.Context(), cfg, "cnpg-backups", project, "proxcloud/pc-d-1/")
	}
	if got, err := list(); err != nil || strings.Join(got, " ") != "a b" {
		t.Errorf("two pages: %v, %v", got, err)
	}
	status = http.StatusNotFound
	if got, err := list(); err == nil {
		t.Errorf("a missing bucket read as %v", got)
	}
	status = http.StatusForbidden
	if got, err := list(); err == nil {
		t.Errorf("a refusal read as %v", got)
	}
	if _, err := ListProjectBackupFiles(t.Context(), cfg, "cnpg-backups", project, ""); err == nil {
		t.Error("the whole bucket was listed")
	}
}
