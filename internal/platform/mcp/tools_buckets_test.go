package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/mutex-solutions/proxcloud/internal/platform/paging"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// bucketTool returns one client tool by name.
func bucketTool(t *testing.T, name string) toolDef {
	t.Helper()
	for _, d := range clientTools {
		if d.name == name {
			return d
		}
	}
	t.Fatalf("no tool %q", name)
	return toolDef{}
}

func TestClientListBuckets(t *testing.T) {
	const path = "/api/v1/project/p1/resource?"
	runToolCases(t, clientTools, []toolCase{
		{"list_buckets", map[string]any{"id": "p1"}, sent{"POST", path + "limit=50&type=BUCKET", nil}},
		{"list_buckets", map[string]any{"id": "p1", "after": "a+b/c="}, sent{"POST", path + "after=a%2Bb%2Fc%3D&limit=50&type=BUCKET", nil}},
		{"list_buckets", map[string]any{"id": "p1", "type": "SERVER", "limit": 1000}, sent{"POST", path + "limit=50&type=BUCKET", nil}},
	})
	if slices.ContainsFunc(adminAllTools(), func(d toolDef) bool { return d.name == "list_buckets" }) {
		t.Fatal("project tool in operator toolset")
	}
}

func TestBucketPageContract(t *testing.T) {
	idx := slices.IndexFunc(clientTools, func(d toolDef) bool { return d.name == "list_buckets" })
	if idx < 0 {
		t.Fatal("missing list_buckets")
	}
	def := clientTools[idx]
	if !toolAnnotations(def).ReadOnlyHint || !def.strict {
		t.Fatal("want strict read-only tool")
	}
	ctx := context.WithValue(t.Context(), credKey{}, cred{jwt: "fixture"})
	root := chi.NewRouter()
	calls := 0
	root.Post("/api/v1/project/{id}/resource", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if chi.URLParam(r, "id") != "p1" || r.URL.Query().Get("type") != "BUCKET" {
			t.Fatal(r.URL)
		}
		pg, ok := paging.FromRequest(w, r)
		if !ok || !pg.Active || pg.Limit != 50 {
			t.Fatal(pg)
		}
		switch pg.After {
		case "":
			next := "bucket-02"
			httpx.CursorList(w, []string{"bucket-02"}, pg.Limit, &next, nil)
		case "bucket-02":
			httpx.CursorList(w, []string{"bucket-01"}, pg.Limit, nil, nil)
		default:
			t.Fatalf("unexpected marker %q", pg.After)
		}
	})
	h := testHandler()
	h.SetRoot(root)
	for _, args := range []map[string]any{nil, {"id": "p1", "prefix": "unrelated"}} {
		if _, _, err := h.dispatch(ctx, def, args); err == nil {
			t.Fatal("missing project or unsupported filter accepted")
		}
	}
	if calls != 0 {
		t.Fatal("invalid input reached router")
	}
	args := map[string]any{"id": "p1"}
	for i, want := range []string{"bucket-02", "bucket-01"} {
		status, body, err := h.dispatch(ctx, def, args)
		if err != nil || status != http.StatusOK {
			t.Fatal(status, err)
		}
		var page struct {
			Data   []string `json:"data"`
			Paging struct {
				Next *string `json:"nextMarker"`
			} `json:"paging"`
		}
		if err := json.Unmarshal(body, &page); err != nil || !slices.Equal(page.Data, []string{want}) {
			t.Fatalf("bad page: %s", body)
		}
		if i == 0 {
			if page.Paging.Next == nil {
				t.Fatal("missing cursor")
			}
			args["after"] = *page.Paging.Next
		} else if page.Paging.Next != nil {
			t.Fatal("last page has a cursor")
		}
	}
	if calls != 2 {
		t.Fatal(calls)
	}
}

// The write tools map to the two project cloud endpoints: a create posts {type, data} to the
// collection, a delete targets one cached resource with ?type=BUCKET. Neither offers a way to
// override the type, force a delete or empty a bucket, and the data group keeps the bucket name
// inside the request's data object, as the project API decodes it.
func TestClientBucketWrites(t *testing.T) {
	runToolCases(t, clientTools, []toolCase{
		{"create_bucket", map[string]any{"id": "p1", "serviceId": "s1", "bucketName": "my-bucket"},
			sent{"POST", "/api/v1/project/p1/cloud?serviceId=s1", map[string]any{"type": "BUCKET", "data": map[string]any{"bucketName": "my-bucket"}}}},
		{"delete_bucket", map[string]any{"id": "p1", "resourceId": "r1"},
			sent{"DELETE", "/api/v1/project/p1/cloud/r1?type=BUCKET", nil}},
	})

	create, del := bucketTool(t, "create_bucket"), bucketTool(t, "delete_bucket")
	for _, d := range []toolDef{create, del} {
		if !d.strict {
			t.Errorf("%s: want strict (no undeclared arguments)", d.name)
		}
		if slices.ContainsFunc(adminAllTools(), func(a toolDef) bool { return a.name == d.name }) {
			t.Errorf("%s: project tool in operator toolset", d.name)
		}
		if a := toolAnnotations(d); a.ReadOnlyHint {
			t.Errorf("%s: annotated read-only", d.name)
		}
	}
	if a := toolAnnotations(create); a.DestructiveHint == nil || *a.DestructiveHint {
		t.Error("create_bucket: want an explicit additive (non-destructive) hint")
	}
	if a := toolAnnotations(del); a.DestructiveHint == nil || !*a.DestructiveHint {
		t.Error("delete_bucket: want an explicit destructive hint")
	}

	// The create's name travels inside data, not as a sibling of type.
	var data, body int
	for _, p := range create.params {
		switch p.in {
		case "data":
			data++
			if p.name != "bucketName" || p.typ != "string" || !p.required {
				t.Errorf("create_bucket: data param = %+v", p)
			}
		case "body":
			body++
			if p.name != "type" || p.fixed != "BUCKET" {
				t.Errorf("create_bucket: body param = %+v", p)
			}
		}
	}
	if data != 1 || body != 1 {
		t.Errorf("create_bucket: want one data param and one fixed body type, got data=%d body=%d", data, body)
	}
	for _, p := range del.params {
		if p.in == "data" || p.in == "body" {
			t.Errorf("delete_bucket: unexpected %q param %q", p.in, p.name)
		}
		if p.name == "type" && (p.in != "query" || p.fixed != "BUCKET") {
			t.Errorf("delete_bucket: type param = %+v", p)
		}
	}
}

// A bucket mutation is refused before any request is made when it names an undeclared argument
// (force, empty, deleteVolumes, a type override — even as null), a malformed bucket name, or a
// project/resource id that is not one identifier. None of these reach the router.
func TestBucketWriteRefusals(t *testing.T) {
	const (
		create = "create_bucket"
		del    = "delete_bucket"
	)
	validCreate := map[string]any{"id": "p1", "serviceId": "s1", "bucketName": "my-bucket"}
	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"create missing bucket name", create, map[string]any{"id": "p1", "serviceId": "s1"}},
		{"create empty bucket name", create, with(validCreate, "bucketName", "")},
		{"create blank bucket name", create, with(validCreate, "bucketName", "   ")},
		{"create padded bucket name", create, with(validCreate, "bucketName", " my-bucket")},
		{"create uppercase bucket name", create, with(validCreate, "bucketName", "My-Bucket")},
		{"create short bucket name", create, with(validCreate, "bucketName", "ab")},
		{"create leading hyphen", create, with(validCreate, "bucketName", "-bucket")},
		{"create trailing dot", create, with(validCreate, "bucketName", "bucket.")},
		{"create adjacent dots", create, with(validCreate, "bucketName", "bucket..name")},
		{"create ip address", create, with(validCreate, "bucketName", "10.0.0.1")},
		{"create underscore", create, with(validCreate, "bucketName", "my_bucket")},
		{"create long bucket name", create, with(validCreate, "bucketName", strings.Repeat("a", 64))},
		{"create non-string bucket name", create, with(validCreate, "bucketName", 7)},
		{"create null bucket name", create, with(validCreate, "bucketName", nil)},
		{"create missing service", create, map[string]any{"id": "p1", "bucketName": "my-bucket"}},
		{"create empty service", create, with(validCreate, "serviceId", "")},
		{"create padded project", create, with(validCreate, "id", " p1")},
		{"create path project", create, with(validCreate, "id", "p1/x")},
		{"create type override", create, with(validCreate, "type", "SERVER")},
		{"create null type", create, with(validCreate, "type", nil)},
		{"create force", create, with(validCreate, "force", true)},
		{"create null force", create, with(validCreate, "force", nil)},
		{"create empty option", create, with(validCreate, "empty", true)},
		{"create delete volumes", create, with(validCreate, "deleteVolumes", true)},
		{"create raw data object", create, with(validCreate, "data", map[string]any{"bucketName": "my-bucket"})},
		{"delete missing resource", del, map[string]any{"id": "p1"}},
		{"delete force", del, with(pr, "force", true)},
		{"delete empty option", del, with(pr, "empty", true)},
		{"delete type override", del, with(pr, "type", "SERVER")},
		{"delete null type", del, with(pr, "type", nil)},
		{"delete dot resource", del, with(pr, "resourceId", "..")},
		{"delete slash resource", del, with(pr, "resourceId", "a/b")},
		{"delete backslash resource", del, with(pr, "resourceId", `a\b`)},
		{"delete escaped slash resource", del, with(pr, "resourceId", "a%2Fb")},
	}
	h := testHandler()
	root := chi.NewRouter()
	calls := 0
	root.HandleFunc("/*", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	})
	h.SetRoot(root)
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "x.y.z"})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, _, err := h.dispatch(ctx, bucketTool(t, c.tool), c.args); err == nil {
				t.Fatal("refused input was accepted")
			}
		})
	}
	if calls != 0 {
		t.Fatalf("%d refused calls reached the router", calls)
	}
}

// The names the project API accepts must not be over-refused here.
func TestBucketNameAccepted(t *testing.T) {
	h := testHandler()
	root := chi.NewRouter()
	calls := 0
	root.Post("/api/v1/project/{id}/cloud", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	})
	h.SetRoot(root)
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "x.y.z"})
	def := bucketTool(t, "create_bucket")
	for _, name := range []string{"abc", "my-bucket", "a.b.c", "0-9.a", strings.Repeat("a", 63), "bucket-2026.12"} {
		if status, _, err := h.dispatch(ctx, def, map[string]any{"id": "p1", "serviceId": "s1", "bucketName": name}); err != nil || status != http.StatusOK {
			t.Errorf("%q refused: status=%d err=%v", name, status, err)
		}
	}
	if calls != 6 {
		t.Fatalf("calls = %d", calls)
	}
}

// A create answers the created bucket resource, and the tool's result is that answer untouched.
func TestBucketCreateResultData(t *testing.T) {
	h := testHandler()
	root := chi.NewRouter()
	auth := ""
	root.Post("/api/v1/project/{id}/cloud", func(w http.ResponseWriter, r *http.Request) {
		if chi.URLParam(r, "id") != "p1" || r.URL.Query().Get("serviceId") != "s1" {
			t.Errorf("project=%q service=%q", chi.URLParam(r, "id"), r.URL.Query().Get("serviceId"))
		}
		auth = r.Header.Get("Authorization")
		var req struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("body: %v", err)
		}
		if req.Type != "BUCKET" || req.Data["bucketName"] != "my-bucket" {
			t.Errorf("body type=%q data=%v", req.Type, req.Data)
		}
		httpx.OK(w, map[string]any{"id": "r1", "type": "BUCKET", "externalId": "my-bucket",
			"data": map[string]any{"bucketName": "my-bucket", "objectCount": 0, "sizeInBytes": 0, "storageBackend": "ceph-s3"}})
	})
	h.SetRoot(root)
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "caller.jwt"})
	status, body, err := h.dispatch(ctx, bucketTool(t, "create_bucket"),
		map[string]any{"id": "p1", "serviceId": "s1", "bucketName": "my-bucket"})
	if err != nil || status != http.StatusOK {
		t.Fatalf("status=%d err=%v body=%s", status, err, body)
	}
	if auth != "Bearer caller.jwt" {
		t.Errorf("Authorization = %q, want the caller's credential", auth)
	}
	var res httpx.Response[struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			BucketName  string `json:"bucketName"`
			ObjectCount int    `json:"objectCount"`
		} `json:"data"`
	}]
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("result: %v (%s)", err, body)
	}
	if res.Data == nil || res.Data.ID != "r1" || res.Data.Type != "BUCKET" || res.Data.Data.BucketName != "my-bucket" || res.Data.Data.ObjectCount != 0 {
		t.Fatalf("result lost data: %s", body)
	}
	for _, field := range []string{"ephemeralData", "accessKey", "secretKey"} {
		if strings.Contains(string(body), field) {
			t.Errorf("unexpected %s in bucket response", field)
		}
	}
}

// The project API stays the authority on permission and project membership: its 403 reaches the
// caller unchanged and nothing is created. The same tool succeeds for a member with cloud-manage.
func TestBucketPermissionAndProjectRefused(t *testing.T) {
	h := testHandler()
	root := chi.NewRouter()
	writes := 0
	root.Post("/api/v1/project/{id}/cloud", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer creator.jwt" {
			httpx.Err(w, http.StatusForbidden, 403, "project cloud-manage permission required")
			return
		}
		if chi.URLParam(r, "id") != "p1" {
			httpx.Err(w, http.StatusForbidden, 403, "not a member of this project")
			return
		}
		writes++
		httpx.OK(w, map[string]any{"id": "r1", "type": "BUCKET", "data": map[string]string{"bucketName": "my-bucket"}})
	})
	h.SetRoot(root)
	args := map[string]any{"id": "p1", "serviceId": "s1", "bucketName": "my-bucket"}
	def := bucketTool(t, "create_bucket")
	for _, c := range []struct {
		name string
		jwt  string
		id   string
		want string
	}{
		{"no cloud-manage", "viewer.jwt", "p1", "cloud-manage permission required"},
		{"other project", "creator.jwt", "p2", "not a member of this project"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: c.jwt})
			status, body, err := h.dispatch(ctx, def, with(args, "id", c.id))
			if err != nil || status != http.StatusForbidden {
				t.Fatalf("status=%d err=%v body=%s", status, err, body)
			}
			if !strings.Contains(string(body), c.want) {
				t.Fatalf("answer = %s", body)
			}
		})
	}
	if writes != 0 {
		t.Fatalf("refused creates reached the backend: %d", writes)
	}
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "creator.jwt"})
	if status, body, err := h.dispatch(ctx, def, args); err != nil || status != http.StatusOK {
		t.Fatalf("member: status=%d err=%v body=%s", status, err, body)
	}
	if writes != 1 {
		t.Fatalf("writes = %d", writes)
	}
}

// Delete never empties: a non-empty bucket's 409 is the API's answer, and no force/empty/recursive
// parameter is sent with it.
func TestBucketDeleteNonEmptyRefused(t *testing.T) {
	h := testHandler()
	root := chi.NewRouter()
	calls := 0
	root.Delete("/api/v1/project/{id}/cloud/{resourceId}", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if chi.URLParam(r, "id") != "p1" || chi.URLParam(r, "resourceId") != "r1" {
			t.Errorf("path id=%q resource=%q", chi.URLParam(r, "id"), chi.URLParam(r, "resourceId"))
		}
		if got := r.URL.Query().Get("type"); got != "BUCKET" {
			t.Errorf("type = %q", got)
		}
		for _, forbidden := range []string{"force", "empty", "recursive", "deleteObjects"} {
			if r.URL.Query().Has(forbidden) {
				t.Errorf("delete sent %q", forbidden)
			}
		}
		httpx.Err(w, http.StatusConflict, 409, "This bucket is not empty; delete its objects first")
	})
	h.SetRoot(root)
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "x.y.z"})
	status, body, err := h.dispatch(ctx, bucketTool(t, "delete_bucket"), map[string]any{"id": "p1", "resourceId": "r1"})
	if err != nil || status != http.StatusConflict {
		t.Fatalf("status=%d err=%v body=%s", status, err, body)
	}
	if !strings.Contains(string(body), "not empty") {
		t.Fatalf("answer = %s", body)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}

// create_s3_key posts {name} to the project S3-key route, which checks
// project:cloud_resource:api_access, suspension, name rules and ownership. The tool fixes nothing else: no
// service, region or credentials are arguments. The route answers the new key once, secret included, and the
// tool returns that answer untouched. list_s3_keys lists the keys without their secrets, delete_s3_key deletes one.
func TestClientCreateS3Key(t *testing.T) {
	runToolCases(t, clientTools, []toolCase{
		{"create_s3_key", map[string]any{"id": "p1", "name": "backup-app"},
			sent{"POST", "/api/v1/project/p1/s3-keys", map[string]any{"name": "backup-app"}}},
		{"create_s3_key", map[string]any{"id": "p1", "name": "backup-app", "serviceId": "s3"},
			sent{"POST", "/api/v1/project/p1/s3-keys?serviceId=s3", map[string]any{"name": "backup-app"}}},
	})
	def := bucketTool(t, "create_s3_key")
	if !def.strict {
		t.Error("create_s3_key: want strict (no undeclared arguments)")
	}
	if slices.ContainsFunc(adminAllTools(), func(a toolDef) bool { return a.name == "create_s3_key" }) {
		t.Error("create_s3_key: project tool in operator toolset")
	}
	if a := toolAnnotations(def); a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint {
		t.Errorf("create_s3_key: want an explicit additive (non-destructive) write, got %+v", a)
	}
	if !strings.Contains(def.desc, "secretKey") || !strings.Contains(def.desc, "once") {
		t.Error("create_s3_key: description must say the secret key is returned once")
	}
	// The list and the delete go to the key routes too, and no tool can be talked into reading an existing secret.
	runToolCases(t, clientTools, []toolCase{
		{"list_s3_keys", map[string]any{"id": "p1"}, sent{"GET", "/api/v1/project/p1/s3-keys?secrets=false", nil}},
		{"list_s3_keys", map[string]any{"id": "p1", "serviceId": "s3", "secrets": true},
			sent{"GET", "/api/v1/project/p1/s3-keys?secrets=false&serviceId=s3", nil}},
		{"delete_s3_key", map[string]any{"id": "p1", "keyId": "p1_s3_backup-app"},
			sent{"DELETE", "/api/v1/project/p1/s3-keys/p1_s3_backup-app", nil}},
		{"delete_s3_key", map[string]any{"id": "p1", "keyId": "p1_s3_backup-app", "serviceId": "s3"},
			sent{"DELETE", "/api/v1/project/p1/s3-keys/p1_s3_backup-app?serviceId=s3", nil}},
	})
	for _, d := range clientTools {
		if strings.Contains(d.path, "s3-credentials") || (strings.Contains(d.path, "s3-keys") &&
			!slices.Contains([]string{"create_s3_key", "list_s3_keys", "delete_s3_key"}, d.name)) {
			t.Errorf("%s: a tool that may return the secret of an S3 key that exists", d.name)
		}
	}

	// The route's answers reach the caller unchanged, secret included, with the caller's own credential.
	h := testHandler()
	root := chi.NewRouter()
	calls := 0
	root.Post("/api/v1/project/{id}/s3-keys", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if chi.URLParam(r, "id") != "p1" {
			t.Errorf("project = %q", chi.URLParam(r, "id"))
		}
		if got := r.URL.Query().Get("serviceId"); got != "" && got != "s3" {
			t.Errorf("serviceId = %q", got)
		}
		if r.Header.Get("Authorization") != "Bearer caller.jwt" {
			t.Error("request did not use the caller's credential")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("body: %v", err)
		}
		if len(body) != 1 || body["name"] != "backup-app" {
			t.Errorf("body = %v, want only name", body)
		}
		switch r.URL.Query().Get("serviceId") {
		case "s3":
			httpx.Err(w, http.StatusForbidden, 403, "You do not have permission to perform this action on this project: Full cloud resource access including API credential management")
		default:
			httpx.OK(w, map[string]any{"id": "p1_s3_backup-app", "name": "backup-app", "rgwUid": "pc-p1-backup-app",
				"accessKey": "AKIAEXAMPLE", "secretKey": "SECRETSHOWNONCE"})
		}
	})
	h.SetRoot(root)
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "caller.jwt"})
	status, body, err := h.dispatch(ctx, def, map[string]any{"id": "p1", "name": "backup-app"})
	if err != nil || status != http.StatusOK {
		t.Fatalf("unexpected key tool response status=%d", status)
	}
	var res httpx.Response[struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		RGWUID    string `json:"rgwUid"`
		AccessKey string `json:"accessKey"`
		SecretKey string `json:"secretKey"`
	}]
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal("invalid key creation response")
	}
	if res.Data == nil || res.Data.ID != "p1_s3_backup-app" || res.Data.RGWUID != "pc-p1-backup-app" ||
		res.Data.AccessKey != "AKIAEXAMPLE" || res.Data.SecretKey != "SECRETSHOWNONCE" {
		t.Fatal("key creation did not return the complete fixture key")
	}
	// A caller without API access (a 403 from the route) gets that refusal unchanged.
	status, body, err = h.dispatch(ctx, def, map[string]any{"id": "p1", "name": "backup-app", "serviceId": "s3"})
	if err != nil || status != http.StatusForbidden || !strings.Contains(string(body), "API credential management") {
		t.Fatalf("unexpected key tool response status=%d", status)
	}
	if calls != 2 {
		t.Fatalf("calls = %d", calls)
	}
}

// An invalid key name or an extra argument is refused before any request is made, with the same name rule the
// project API checks: 3-32 lowercase letters, digits and hyphens, starting and ending with a letter or digit.
func TestCreateS3KeyRefusals(t *testing.T) {
	valid := map[string]any{"id": "p1", "name": "backup-app"}
	cases := []struct {
		name string
		args map[string]any
	}{
		{"missing name", map[string]any{"id": "p1"}},
		{"missing project", map[string]any{"name": "backup-app"}},
		{"empty name", with(valid, "name", "")},
		{"blank name", with(valid, "name", "   ")},
		{"padded name", with(valid, "name", " backup-app")},
		{"uppercase name", with(valid, "name", "Backup-App")},
		{"short name", with(valid, "name", "ab")},
		{"long name", with(valid, "name", strings.Repeat("a", 33))},
		{"leading hyphen", with(valid, "name", "-backup")},
		{"trailing hyphen", with(valid, "name", "backup-")},
		{"underscore name", with(valid, "name", "backup_app")},
		{"dot name", with(valid, "name", "backup.app")},
		{"slash name", with(valid, "name", "a/b")},
		{"space name", with(valid, "name", "backup app")},
		{"non-string name", with(valid, "name", 7)},
		{"null name", with(valid, "name", nil)},
		{"empty service", with(valid, "serviceId", "")},
		{"padded project", with(valid, "id", " p1")},
		{"path project", with(valid, "id", "p1/x")},
		{"force", with(valid, "force", true)},
		{"null force", with(valid, "force", nil)},
		{"type override", with(valid, "type", "BUCKET")},
		{"raw data", with(valid, "data", map[string]any{"name": "backup-app"})},
		{"resource id", with(valid, "resourceId", "k1")},
	}
	h := testHandler()
	root := chi.NewRouter()
	calls := 0
	root.HandleFunc("/*", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	})
	h.SetRoot(root)
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "x.y.z"})
	def := bucketTool(t, "create_s3_key")
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, _, err := h.dispatch(ctx, def, c.args); err == nil {
				t.Fatal("refused input was accepted")
			}
		})
	}
	if calls != 0 {
		t.Fatalf("%d refused calls reached the router", calls)
	}
}
