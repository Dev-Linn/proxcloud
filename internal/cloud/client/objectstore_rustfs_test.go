package client

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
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

// Every change of a billed number leaves what the row had until then, the first one in a minute only. A failed scan is no
// change, and the entries stay on the row, pastUsageKept of them at most.
func TestKeepLastUsagePastUsage(t *testing.T) {
	entry := func(until time.Time, size float64) any {
		return map[string]any{"until": until.UTC().Format(time.RFC3339), "sizeInBytes": size}
	}
	now := time.Date(2026, 11, 10, 10, 45, 1, 0, time.UTC)
	early := entry(now.Add(-3*time.Hour), 0)
	var many []any
	for h := pastUsageKept; h > 0; h-- {
		many = append(many, entry(now.Add(-time.Duration(h)*time.Hour), float64(h)))
	}
	busy := []any{early}
	for m := pastUsageKept - 1; m > 0; m-- {
		busy = append(busy, entry(now.Truncate(time.Hour).Add(-time.Duration(m)*30*time.Second), float64(m)))
	}
	for _, c := range []struct {
		name       string
		old, fresh map[string]any
		kept       []any // the entries before
		added      bool
	}{
		{"filled", map[string]any{"sizeInBytes": 0.0}, map[string]any{"sizeInBytes": int64(5)}, nil, true},
		{"a stale size", map[string]any{"sizeInBytes": 3.0, "pastUsage": []any{early}}, map[string]any{"sizeInBytes": int64(5)}, []any{early}, true},
		{"emptied", map[string]any{"sizeInBytes": 5.0}, map[string]any{"sizeInBytes": int64(0)}, nil, true},
		{"a new quota", map[string]any{"sizeInBytes": 5.0}, map[string]any{"sizeInBytes": int64(5), "quotaBytes": int64(9)}, nil, true},
		{"the same", map[string]any{"sizeInBytes": 5.0, "objectCount": 2.0, "pastUsage": []any{early}}, map[string]any{"sizeInBytes": int64(5), "objectCount": int64(2)}, []any{early}, false},
		{"scan failed", map[string]any{"sizeInBytes": 5.0, "pastUsage": []any{early}}, map[string]any{"sizeInBytes": int64(0), "usageUnknown": true}, []any{early}, false},
		{"a second change in the minute", map[string]any{"sizeInBytes": 5.0, "pastUsage": []any{early, entry(now, 0)}}, map[string]any{"sizeInBytes": int64(9)}, []any{early, entry(now, 0)}, false},
		{"a second change in the hour", map[string]any{"sizeInBytes": 5.0, "pastUsage": []any{early, entry(now.Add(-2*time.Second), 0)}}, map[string]any{"sizeInBytes": int64(9)}, []any{early, entry(now.Add(-2*time.Second), 0)}, true},
		{"full", map[string]any{"sizeInBytes": 5.0, "pastUsage": many}, map[string]any{"sizeInBytes": int64(9)}, many[1:], true},
		// Many changes in one hour do not push out the first of an earlier hour.
		{"full, with several in an hour", map[string]any{"sizeInBytes": 5.0, "pastUsage": busy}, map[string]any{"sizeInBytes": int64(9)}, slices.Delete(slices.Clone(busy), 2, 3), true},
	} {
		size := c.old["sizeInBytes"]
		keepLastUsage(c.old, c.fresh, now)
		got, _ := c.fresh["pastUsage"].([]any)
		if c.added {
			if len(got) == 0 {
				t.Errorf("%s: no entry", c.name)
				continue
			}
			last := got[len(got)-1].(map[string]any)
			got = got[:len(got)-1]
			if last["until"] != now.Format(time.RFC3339) || last["sizeInBytes"] != size {
				t.Errorf("%s: entry %v, want the old size %v until now", c.name, last, size)
			}
		}
		if len(got) != len(c.kept) || (len(got) > 0 && !reflect.DeepEqual(got, c.kept)) {
			t.Errorf("%s: kept %v, want %v", c.name, got, c.kept)
		}
	}
}

// A bucket created empty at 10:05, a quota at 10:15, 100 GB at 10:45 and 75 GB at 10:48: what the sync keeps on the row,
// through the provider and the engine at 1 per GB and unit. Every minute is billed at the size it had.
func TestPastUsageBillsEachUnit(t *testing.T) {
	at := func(h, m, s int) time.Time { return time.Date(2026, 11, 10, h, m, s, 0, time.UTC) }
	everyMinuteTo := func(last time.Time) (out []time.Time) {
		for m := at(10, 6, 0); !m.After(last); m = m.Add(time.Minute) {
			out = append(out, m)
		}
		return out
	}
	created, one := at(10, 5, 0), decimal.NewFromInt(1)
	for _, c := range []struct {
		name, unit string
		charges    []time.Time
		want       int64
	}{
		{"the first minute with data", pricing.TimeUnitMinute, everyMinuteTo(at(10, 46, 0)), 100},
		{"three minutes at 100 and two at 75", pricing.TimeUnitMinute, everyMinuteTo(at(10, 50, 0)), 450},
		{"the same in one late charge", pricing.TimeUnitMinute, []time.Time{at(10, 50, 0)}, 450},
		{"an hour price takes the size at the end of the hour", pricing.TimeUnitHour, []time.Time{at(11, 0, 0)}, 75},
	} {
		row := map[string]any{"bucketName": "photos", "sizeInBytes": int64(0)}
		changes := []struct {
			at        time.Time
			gb, quota int64
		}{{at: at(10, 15, 0), quota: 500}, {at: at(10, 45, 1), gb: 100, quota: 500}, {at: at(10, 48, 1), gb: 75, quota: 500}}
		rules := []pricing.PricePlanRule{{ID: "r", TimeUnit: c.unit, ResourceType: "bucket", ApplyMethod: pricing.ApplyAddToTotal,
			Prices: []pricing.PricePlanRulePrice{{AttributeName: "size_gb", Tiers: []pricing.PriceTier{{Value: &one}}}}}}
		bill := &pricing.Bill{InvoiceCurrency: "USD", BillingCycle: &pricing.BillBillingCycle{StartDate: &created}}
		for _, now := range c.charges {
			for ; len(changes) > 0 && !changes[0].at.After(now); changes = changes[1:] {
				fresh := map[string]any{"bucketName": "photos", "sizeInBytes": changes[0].gb << 30, "quotaBytes": changes[0].quota << 30}
				keepLastUsage(row, fresh, changes[0].at)
				row = fresh
			}
			rs, err := billingresource.NewBucketProvider().GetBillingInformation(t.Context(), billingapi.BillingContext{},
				&cloud.CloudResource{ID: "r1", ProjectID: "p1", Type: cloud.TypeBucket, ExternalID: "photos", Data: row})
			if err != nil {
				t.Fatal(err)
			}
			res := pricing.FromAPIResource(rs[0])
			res.CreatedAt = &created
			rc := pricing.RatingContext{TimeUnit: c.unit, CycleTimestamp: now}
			if err := pricing.ChargeResource(pricing.NewEngine(nil), rc, pricing.BillingContext{}, bill, rules, res); err != nil {
				t.Fatal(err)
			}
		}
		if got := bill.Items[0].NetAmount; !got.Equal(decimal.NewFromInt(c.want)) {
			t.Errorf("%s: %s, want %d", c.name, got, c.want)
		}
	}
}

// The list the sync archives rows by: an answer that is not whole is an error and never "no buckets", a policy without a
// grant is none, and a bucket that is gone is left out without a write to the policy.
func TestRustFSListBuckets(t *testing.T) {
	const deny = `{"Effect":"Deny","Action":["s3:CreateBucket","s3:DeleteBucket"],"Resource":["arn:aws:s3:::*"]}`
	for _, c := range []struct {
		name, policy string
		truncated    bool
		noQuota      bool // the answer to the quota read is empty
		want         []string
		wantErr      bool
	}{
		{name: "one lives, one is gone", policy: `{"policy":{"Statement":[` + deny + `,{"Effect":"Allow","Action":["s3:*"],"Resource":["arn:aws:s3:::gone","arn:aws:s3:::photos"]}]}}`, want: []string{"photos"}},
		{name: "the quota answer is empty", policy: `{"policy":{"Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["arn:aws:s3:::photos"]}]}}`, noQuota: true, want: []string{"photos"}},
		{name: "no grant", policy: `{"policy":{"Statement":[` + deny + `]}}`, want: []string{}},
		{name: "cut off before the body", truncated: true, wantErr: true},
		{name: "empty", wantErr: true},
		{name: "no policy in it", policy: `{}`, wantErr: true},
		{name: "null", policy: `null`, wantErr: true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("%s: the list wrote: %s %s", c.name, r.Method, r.URL)
			}
			switch strings.TrimPrefix(r.URL.Path, "/rustfs/admin/v3/") {
			case "info-canned-policy":
				if c.truncated {
					w.Header().Set("Content-Length", "200")
					return
				}
				_, _ = io.WriteString(w, c.policy)
			case "datausageinfo":
				_, _ = io.WriteString(w, `{"buckets_usage":{"photos":{"size":5,"objects_count":1}}}`)
			case "quota/photos":
				if c.noQuota {
					return
				}
				_, _ = io.WriteString(w, `{"quota":null}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		cc, err := NewRustFS(context.Background(), ObjectStoreConfig{S3Endpoint: srv.URL, Region: "us-east-1", AdminAccessKey: "AK", AdminSecretKey: "SK", RGWUID: "pc-p1"})
		if err != nil {
			t.Fatal(err)
		}
		list, err := cc.ListBuckets(context.Background())
		srv.Close()
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err %v, want an error: %v", c.name, err, c.wantErr)
			continue
		}
		names := []string{}
		for _, b := range list {
			names = append(names, b["bucketName"].(string))
			if unknown, _ := b["usageUnknown"].(bool); unknown != c.noQuota {
				t.Errorf("%s: usageUnknown %v, want %v: the old quota must stay when it was not read", c.name, unknown, c.noQuota)
			}
		}
		if !c.wantErr && !reflect.DeepEqual(names, c.want) {
			t.Errorf("%s: %v, want %v", c.name, names, c.want)
		}
	}
}

// A bucket deleted past the portal leaves its name in the project's policy. Created again it is in there once.
func TestRustFSCreateBucketWithItsNameStillInThePolicy(t *testing.T) {
	policy := `{"Statement":[{"Effect":"Deny","Action":["s3:CreateBucket"],"Resource":["arn:aws:s3:::*"]},{"Effect":"Allow","Action":["s3:*"],"Resource":["arn:aws:s3:::photos","arn:aws:s3:::other"]}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case strings.HasSuffix(r.URL.Path, "/info-canned-policy"):
			_, _ = io.WriteString(w, `{"policy":`+policy+`}`)
		case strings.HasSuffix(r.URL.Path, "/list-canned-policies"):
			_, _ = io.WriteString(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/add-canned-policy"):
			body, _ := io.ReadAll(r.Body)
			policy = string(body)
		}
	}))
	defer srv.Close()
	cc, err := NewRustFS(context.Background(), ObjectStoreConfig{S3Endpoint: srv.URL, Region: "us-east-1", AdminAccessKey: "AK", AdminSecretKey: "SK", RGWUID: "pc-p1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cc.CreateBucket(context.Background(), CreateBucketOpts{Name: "photos"}); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(policy, `"arn:aws:s3:::photos"`); n != 1 || !strings.Contains(policy, `"arn:aws:s3:::other"`) {
		t.Errorf("photos is %d times in the policy, want once and other kept: %s", n, policy)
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

// A store behind a private CA gets a transport of its own for each listing, which must not leave its connection open.
func TestListFolderClosesItsConnection(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<ListBucketResult></ListBucketResult>"))
	}))
	var opened, closed atomic.Int32
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			opened.Add(1)
		case http.StateClosed:
			closed.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	cfg := ObjectStoreConfig{S3Endpoint: srv.URL, ProjectAccessKey: "a", ProjectSecretKey: "s", CABundle: ca}
	for range 3 {
		if _, err := ListFolder(t.Context(), cfg, true, "b", "p/"); err != nil {
			t.Fatal(err)
		}
	}
	for end := time.Now().Add(5 * time.Second); closed.Load() < 3 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if opened.Load() != 3 || closed.Load() != 3 {
		t.Errorf("%d connections opened, %d closed", opened.Load(), closed.Load())
	}
}
