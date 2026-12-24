//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dnsnames"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

const (
	cfGood = "good0123456789good0123456789good01234567" // sees two pages of domains, writes to example.org alone
	cfNext = "next0123456789next0123456789next01234567" // sees and writes example.org
	cfNone = "none0123456789none0123456789none01234567" // sees nothing
	cfBad  = "wrong123456789wrong123456789wrong1234567" // refused
)

// fakeCloudflare is as much of Cloudflare's API as the portal uses: domains, and TXT records one by one.
type fakeCloudflare struct {
	*httptest.Server
	mu      sync.Mutex
	records map[string][2]string // record id → name, content as sent
	revoked bool                 // every token is refused
	down    string               // the method that answers 503
	onWrite func()               // runs before a record is written
	lost    bool                 // a write is done, its answer never comes, and the list does not show the record yet
	hidden  map[string][2]string // what lost wrote
	next    int
	calls   int
}

func newFakeCloudflare(t *testing.T) *fakeCloudflare {
	cf := &fakeCloudflare{records: map[string][2]string{"theirs": {"_acme-challenge.shop.example.org", `"somebody else's"`}}}
	r := chi.NewRouter()
	fail := func(w http.ResponseWriter, status, code int) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"success":false,"errors":[{"code":%d,"message":"raw text of the provider"}],"result":null}`, code)
	}
	ok := func(w http.ResponseWriter, result any, pages int) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": result, "result_info": map[string]any{"total_pages": pages}})
	}
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cf.mu.Lock()
			hook := cf.onWrite
			cf.mu.Unlock()
			if r.Method == http.MethodPost && hook != nil {
				hook()
			}
			cf.mu.Lock()
			defer cf.mu.Unlock()
			cf.calls++
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			switch {
			case cf.down == r.Method:
				w.WriteHeader(http.StatusServiceUnavailable)
			case cf.revoked || !slices.Contains([]string{cfGood, cfNext, cfNone}, token):
				fail(w, 403, 9109)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	r.Get("/zones", func(w http.ResponseWriter, r *http.Request) {
		zone := func(id, name string) map[string]string {
			return map[string]string{"id": id, "name": name, "status": "active"}
		}
		var zones []map[string]string
		switch strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") {
		case cfNext:
			ok(w, []map[string]string{zone("z1", "example.org")}, 1)
			return
		case cfNone:
			ok(w, []any{}, 0)
			return
		}
		if r.URL.Query().Get("page") == "1" {
			for i := range 50 {
				zones = append(zones, zone(fmt.Sprintf("other%d", i), fmt.Sprintf("other%d.example.net", i)))
			}
		} else {
			zones = append(zones, zone("z1", "example.org"))
		}
		ok(w, zones, 2)
	})
	r.Post("/zones/{zone}/dns_records", func(w http.ResponseWriter, r *http.Request) {
		if chi.URLParam(r, "zone") != "z1" {
			fail(w, 403, 10000)
			return
		}
		var rec struct {
			Type, Name, Content string
		}
		if err := json.NewDecoder(r.Body).Decode(&rec); err != nil || rec.Type != "TXT" {
			fail(w, 400, 1004)
			return
		}
		if strings.Contains(rec.Name, "cname") {
			fail(w, 400, 81054)
			return
		}
		cf.next++
		id := fmt.Sprintf("r%d", cf.next)
		if cf.lost {
			cf.hidden = map[string][2]string{id: {rec.Name, rec.Content}}
			panic(http.ErrAbortHandler) // the connection ends without an answer
		}
		cf.records[id] = [2]string{rec.Name, rec.Content}
		ok(w, map[string]string{"id": id}, 0)
	})
	r.Get("/zones/{zone}/dns_records", func(w http.ResponseWriter, r *http.Request) {
		recs := []map[string]string{}
		for id, rec := range cf.records {
			if rec[0] == r.URL.Query().Get("name") {
				recs = append(recs, map[string]string{"id": id, "type": "TXT", "name": rec[0], "content": rec[1]})
			}
		}
		ok(w, recs, 1)
	})
	r.Delete("/zones/{zone}/dns_records/{id}", func(w http.ResponseWriter, r *http.Request) {
		if _, found := cf.records[chi.URLParam(r, "id")]; !found {
			fail(w, 404, 81044)
			return
		}
		delete(cf.records, chi.URLParam(r, "id"))
		ok(w, map[string]string{"id": chi.URLParam(r, "id")}, 0)
	})
	cf.Server = httptest.NewServer(r)
	t.Cleanup(cf.Close)
	return cf
}

func (cf *fakeCloudflare) set(f func()) {
	cf.mu.Lock()
	defer cf.mu.Unlock()
	f()
}

// ours counts the records the portal wrote; the one that is somebody else's must always be there.
func (cf *fakeCloudflare) ours(t *testing.T) int {
	t.Helper()
	cf.mu.Lock()
	defer cf.mu.Unlock()
	if _, ok := cf.records["theirs"]; !ok {
		t.Fatal("a record that is not the portal's is gone")
	}
	return len(cf.records) - 1
}

type dnsCredView struct {
	ID, Name, Provider, Problem string
	Zones                       []dnsnames.Zone
	Pending, Leftover           []dnsnames.Record
	Check                       *dnsnames.CheckResult
}

func (v dnsCredView) zone(name string) dnsnames.Zone {
	for _, z := range v.Zones {
		if z.Name == name {
			return z
		}
	}
	return dnsnames.Zone{}
}

type dnsCredFixture struct {
	*sbxFixture
	cf    *fakeCloudflare
	creds *dnsnames.Credentials
	logs  *lbCertLog
	said  []string // every answer
}

func newDNSCredFixture(t *testing.T) *dnsCredFixture {
	logs := &lbCertLog{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(before) })
	f := &dnsCredFixture{sbxFixture: newSbxFixture(t, nil), cf: newFakeCloudflare(t), logs: logs}
	keys, err := textcrypt.NewBlobKeys("default-v1", map[string]string{"default-v1": strings.Repeat("k", 32)})
	if err != nil {
		t.Fatal(err)
	}
	f.creds = dnsnames.NewCredentials(f.db.C("dnsCredential"), keys)
	f.creds.Endpoint = f.cf.URL
	if err := f.creds.Store.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.h.SetDNSCredentials(f.creds)
	return f
}

func (f *dnsCredFixture) call(sub, method, path string, body any) (int, string, dnsCredView) {
	f.t.Helper()
	raw, _ := json.Marshal(body)
	code, out := f.do(sub, method, path, string(raw))
	f.said = append(f.said, out)
	var env struct{ Data dnsCredView }
	_ = json.Unmarshal([]byte(out), &env)
	return code, out, env.Data
}

func (f *dnsCredFixture) add(sub, proj, name, token string) dnsCredView {
	f.t.Helper()
	code, out, v := f.call(sub, http.MethodPost, "/project/"+proj+"/dns-credentials", map[string]string{"name": name, "provider": "cloudflare", "token": token})
	if code != http.StatusOK {
		f.t.Fatalf("add %s: %d %s", name, code, out)
	}
	return v
}

// A project's DNS tokens: checked before they are kept, listed with what they see on every page, proved by a record
// that is written and removed again, and in no answer, log line, audit event or row in clear.
func TestDNSCredentialRoutes(t *testing.T) {
	f := newDNSCredFixture(t)
	const base = "/project/pa/dns-credentials"
	made := f.add(sbxA, "pa", "main", cfGood)
	if len(made.Zones) != 51 || made.zone("example.org").ZoneID != "z1" || !made.zone("example.org").Active || made.zone("example.org").Editable {
		t.Fatalf("a new token: %d domains, %+v", len(made.Zones), made.zone("example.org"))
	}

	for name, c := range map[string]struct {
		code int
		body map[string]string
		want string
	}{
		"a name taken":          {409, map[string]string{"name": "main", "provider": "cloudflare", "token": cfNext}, "already a DNS token named main"},
		"a name off the rule":   {400, map[string]string{"name": "My Token", "provider": "cloudflare", "token": cfNext}, "lowercase"},
		"another provider":      {400, map[string]string{"name": "x", "provider": "route53", "token": cfNext}, "Unknown DNS provider"},
		"the global key":        {400, map[string]string{"name": "x", "provider": "cloudflare", "token": strings.Repeat("0a", 18) + "1"}, "Global API Key"},
		"the new global key":    {400, map[string]string{"name": "x", "provider": "cloudflare", "token": "cfk_" + strings.Repeat("Ab1", 15)}, "Global API Key"},
		"no token":              {400, map[string]string{"name": "x", "provider": "cloudflare"}, "not a Cloudflare API token"},
		"a line break":          {400, map[string]string{"name": "x", "provider": "cloudflare", "token": cfNext[:20] + "\r\nX: y" + cfNext[20:]}, "not a Cloudflare API token"},
		"a refused token":       {400, map[string]string{"name": "x", "provider": "cloudflare", "token": cfBad}, "does not accept this token"},
		"a token that is blind": {400, map[string]string{"name": "x", "provider": "cloudflare", "token": cfNone}, "sees no domain"},
	} {
		if code, out, _ := f.call(sbxA, http.MethodPost, base, c.body); code != c.code || !strings.Contains(out, c.want) {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	code, out := f.do(sbxA, http.MethodPost, base, cfNext+" is not JSON")
	if f.said = append(f.said, out); code != http.StatusBadRequest {
		t.Errorf("a body that is not JSON: %d %s", code, out)
	}

	// Seen is not proved: a check proves one domain, and says what is in the way of another.
	check := func(name string) dnsCredView {
		t.Helper()
		code, out, v := f.call(sbxA, http.MethodPost, base+"/"+made.ID+"/check", map[string]string{"name": name})
		if code != http.StatusOK || v.Check == nil {
			t.Fatalf("check of %q: %d %s", name, code, out)
		}
		return v
	}
	if v := check("other3.example.net"); v.Check.OK || !strings.Contains(v.Check.Message, "may not change records of other3.example.net") || v.zone("other3.example.net").Editable || v.zone("other3.example.net").CheckedAt == nil {
		t.Errorf("a domain it may only see: %+v", v.Check)
	}
	if v := check("*.shop.example.org"); !v.Check.OK || v.Check.Record != "_acme-challenge.shop.example.org" || !v.zone("example.org").Editable || v.zone("other3.example.net").Editable {
		t.Errorf("a domain it may change: %+v", v.Check)
	}
	if n := f.cf.ours(t); n != 0 {
		t.Errorf("%d test records left", n)
	}
	if v := check("cname.example.org"); v.Check.OK || !strings.Contains(v.Check.Message, "CNAME") || v.Problem != "" {
		t.Errorf("a name with a CNAME: %+v", v.Check)
	}
	if v := check("example.com"); v.Check.OK || !strings.Contains(v.Check.Message, "does not see a domain that holds example.com") {
		t.Errorf("a foreign name: %+v", v.Check)
	}
	check("shop.example.org")
	if v := check(""); !v.Check.OK || !v.zone("example.org").Editable { // the list is read again, the proof stays
		t.Errorf("a check without a name: %+v", v.Check)
	}

	// A new token has proved nothing. One that is refused leaves the old one in place.
	if code, out, _ := f.call(sbxA, http.MethodPut, base+"/"+made.ID, map[string]string{"token": cfBad}); code != http.StatusBadRequest {
		t.Errorf("a refused new token: %d %s", code, out)
	}
	check("shop.example.org")
	if code, out, v := f.call(sbxA, http.MethodPut, base+"/"+made.ID, map[string]string{"token": cfNext, "name": "renamed"}); code != http.StatusOK || v.Name != "renamed" || len(v.Zones) != 1 || v.Zones[0].Editable {
		t.Errorf("a new token: %d %s", code, out)
	}
	if v := check("shop.example.org"); !v.Check.OK {
		t.Errorf("a check with the new token: %+v", v.Check)
	}

	// Withdrawn at Cloudflare: the row says so, and nothing counts as proved.
	f.cf.set(func() { f.cf.revoked = true })
	if v := check("shop.example.org"); v.Check.OK || v.Problem == "" || v.Zones[0].Editable {
		t.Errorf("a withdrawn token: %+v", v)
	}
	f.cf.set(func() { f.cf.revoked = false; f.cf.down = http.MethodGet })
	if code, out, _ := f.call(sbxA, http.MethodPost, base+"/"+made.ID+"/check", nil); code != http.StatusBadGateway || strings.Contains(out, "raw text") {
		t.Errorf("Cloudflare down: %d %s", code, out)
	}
	f.cf.set(func() { f.cf.down = "" })

	// The other tenant's project does not reach it.
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		if code, out, _ := f.call(sbxB, m, "/project/pb/dns-credentials/"+made.ID, map[string]string{"name": "mine"}); code != http.StatusNotFound {
			t.Errorf("%s of project pa's token through project pb: %d %s", m, code, out)
		}
	}

	if code, out, _ := f.call(sbxA, http.MethodGet, "/project/pa/certificate-options", nil); code != http.StatusOK || !strings.Contains(out, `"id":"cloudflare"`) || strings.Contains(out, "url") {
		t.Errorf("options: %d %s", code, out)
	}

	// At rest, and everywhere else.
	var stored []json.RawMessage
	if err := f.creds.Store.Find(t.Context(), pgdoc.M{}, &stored); err != nil || len(stored) != 1 || !strings.Contains(string(stored[0]), `"sealed"`) {
		t.Fatalf("stored: %d %v", len(stored), err)
	}
	var events []json.RawMessage
	waitFor(t, "the audit events", func() bool {
		events = nil
		_ = f.db.C("auditEvent").Find(t.Context(), pgdoc.M{"resourceType": "DNS_CREDENTIAL"}, &events)
		return len(events) >= 10
	})
	f.logs.mu.Lock()
	defer f.logs.mu.Unlock()
	places := map[string]string{"an answer": strings.Join(f.said, "\n"), "the log": f.logs.buf.String(), "the row": string(stored[0]), "the audit log": fmt.Sprintf("%s", events)}
	for where, text := range places {
		for _, token := range []string{cfGood, cfNext, cfBad, cfNone} {
			if strings.Contains(text, token) {
				t.Errorf("%s holds a token", where)
			}
		}
		if strings.Contains(text, "raw text of the provider") {
			t.Errorf("%s holds the provider's raw text", where)
		}
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 100 {
		if done() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("waited in vain for %s", what)
}

// Reading needs read, everything else api_access: a role with manage alone neither pastes, changes, checks nor removes
// a token. A suspended project takes and uses none, and may delete one.
func TestDNSCredentialRights(t *testing.T) {
	f := newDNSCredFixture(t)
	made := f.add(sbxA, "pa", "main", cfNext)
	const sub = "dns-manager"
	id := pgdoc.NewID()
	for table, doc := range map[string]pgdoc.M{
		"users":                {"sub": sub, "email": sub + "@example.org"},
		"roleDefinition":       {"_id": id, "organizationId": "oa", "name": "dnsm", "permissions": []string{rbac.ProjectCloudResourceRead, rbac.ProjectCloudResourceManage}},
		"organization_members": {"_id": "om-" + sub, "organizationId": "oa", "sub": sub, "roles": []string{"dnsm"}},
	} {
		if _, err := f.db.C(table).InsertOne(t.Context(), doc); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.db.C("project").PushToArray(t.Context(), pgdoc.M{"_id": "pa"}, "memberships", pgdoc.M{"sub": sub, "role": project.RoleMember}); err != nil {
		t.Fatal(err)
	}
	one := "/project/pa/dns-credentials/" + made.ID
	writes := []struct{ method, path string }{{"POST", "/project/pa/dns-credentials"}, {"PUT", one}, {"POST", one + "/check"}, {"DELETE", one}}
	body := map[string]string{"name": "second", "provider": "cloudflare", "token": cfNext}
	if code, out, _ := f.call(sub, http.MethodGet, "/project/pa/dns-credentials", nil); code != http.StatusOK || !strings.Contains(out, made.ID) {
		t.Fatalf("list with read access: %d %s", code, out)
	}
	for _, w := range writes {
		if code, out, _ := f.call(sub, w.method, w.path, body); code != http.StatusForbidden {
			t.Errorf("%s %s with manage alone: %d %s", w.method, w.path, code, out)
		}
	}
	if _, err := f.db.C("project").SetByID(t.Context(), "pa", pgdoc.M{"status": project.StatusDisabled}, nil); err != nil {
		t.Fatal(err)
	}
	calls := f.cf.calls
	for _, w := range writes {
		want := http.StatusConflict
		if w.method == http.MethodDelete {
			want = http.StatusOK
		}
		if code, out, _ := f.call(sbxA, w.method, w.path, body); code != want {
			t.Errorf("%s %s of a suspended project: %d %s", w.method, w.path, code, out)
		}
	}
	if f.cf.calls != calls {
		t.Errorf("Cloudflare was asked %d times for a suspended project", f.cf.calls-calls)
	}
}

// A project that is suspended while Cloudflare is asked gets no token.
func TestDNSCredentialAsksAgainBeforeItStores(t *testing.T) {
	f := newDNSCredFixture(t)
	refused := httpx.NewError(http.StatusConflict, http.StatusConflict, "suspended meanwhile")
	no := func(context.Context) error { return refused }
	if _, err := f.creds.Create(t.Context(), "pa", sbxA, "late", "cloudflare", cfNext, no); err == nil {
		t.Error("a token was stored for a project that may not")
	}
	if n, err := f.creds.Store.Count(t.Context(), pgdoc.M{}); err != nil || n != 0 {
		t.Errorf("%d rows, %v", n, err)
	}
	made := f.add(sbxA, "pa", "main", cfGood)
	if _, err := f.creds.Update(t.Context(), "pa", made.ID, "", cfNext, no); err == nil {
		t.Error("a token was replaced for a project that may not")
	}
	if code, out, _ := f.call(sbxA, http.MethodPut, "/project/pa/dns-credentials/"+made.ID, map[string]string{"name": "again"}); code != http.StatusOK {
		t.Errorf("the row stays busy after a refused change: %d %s", code, out)
	}
}

// Ten at once: the limit and the name hold also when requests come together.
func TestDNSCredentialLimit(t *testing.T) {
	f := newDNSCredFixture(t)
	yes := func(context.Context) error { return nil }
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			_, _ = f.creds.Create(context.Background(), "pa", sbxA, fmt.Sprintf("t%d", i/2), "cloudflare", cfNext, yes)
		})
	}
	wg.Wait()
	rows, err := f.creds.List(t.Context(), "pa")
	names := map[string]bool{}
	for _, r := range rows {
		names[r.Name] = true
	}
	if err != nil || len(rows) != 10 || len(names) != 10 {
		t.Errorf("%d rows with %d names, %v", len(rows), len(names), err)
	}
	if v := f.add(sbxB, "pb", "t0", cfNext); v.ID == "" {
		t.Error("the limit of one project holds back another")
	}
}

// list is the one token of project pa, as the API lists it.
func (f *dnsCredFixture) list() dnsCredView {
	f.t.Helper()
	_, out := f.do(sbxA, http.MethodGet, "/project/pa/dns-credentials", "")
	var env struct{ Data []dnsCredView }
	if err := json.Unmarshal([]byte(out), &env); err != nil || len(env.Data) != 1 {
		f.t.Fatalf("list: %s", out)
	}
	return env.Data[0]
}

// set writes one field of a stored token, by its path.
func (f *dnsCredFixture) set(id, path string, value any) {
	f.t.Helper()
	raw, err := json.Marshal(value)
	if err == nil {
		_, err = f.db.Pool.Exec(f.t.Context(), `UPDATE "dnsCredential" SET doc = jsonb_set(doc, $2::text[], $3::jsonb) WHERE id = $1`, id, path, string(raw))
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

// leave runs a check that writes its record and cannot remove it: that is no success, the record is pending, and what
// was proved about the domain before stays as it was.
func (f *dnsCredFixture) leave(id string) {
	f.t.Helper()
	before := f.list().zone("example.org").Editable
	f.cf.set(func() { f.cf.down = http.MethodDelete })
	code, out, v := f.call(sbxA, http.MethodPost, "/project/pa/dns-credentials/"+id+"/check", map[string]string{"name": "shop.example.org"})
	if code != http.StatusOK || v.Check.OK || !strings.Contains(v.Check.Message, "not removed yet") || len(v.Pending) != 1 || v.zone("example.org").Editable != before {
		f.t.Fatalf("check while nothing can be deleted: %d %s", code, out)
	}
	if n := f.cf.ours(f.t); n != 1 {
		f.t.Fatalf("%d test records", n)
	}
}

// A check that was stopped for longer than its claim lasts comes back after somebody replaced the token: it does not
// bring the old token back, does not end the claim of another, and its record is still known.
func TestDNSCredentialStaleCheckWritesNothing(t *testing.T) {
	f := newDNSCredFixture(t)
	made := f.add(sbxA, "pa", "main", cfNext)
	one := "/project/pa/dns-credentials/" + made.ID
	f.cf.set(func() {
		f.cf.onWrite = func() {
			f.set(made.ID, "{busyUntil}", time.Now().Add(-time.Second))
			if code, out, _ := f.call(sbxA, http.MethodPut, one, map[string]string{"token": cfGood, "name": "replaced"}); code != http.StatusOK {
				t.Errorf("the new token: %d %s", code, out)
			}
		}
	})
	if code, out, _ := f.call(sbxA, http.MethodPost, one+"/check", map[string]string{"name": "shop.example.org"}); code != http.StatusConflict {
		t.Errorf("the check that lost its claim: %d %s", code, out)
	}
	f.cf.set(func() { f.cf.onWrite = nil })
	if v := f.list(); v.Name != "replaced" || len(v.Zones) != 51 || len(v.Pending) != 1 {
		t.Fatalf("the new token is undone: %s, %d domains, pending %v", v.Name, len(v.Zones), v.Pending)
	}
	// The stored token is the new one: only that one sees 51 domains.
	if code, out, v := f.call(sbxA, http.MethodPost, one+"/check", nil); code != http.StatusOK || len(v.Zones) != 51 {
		t.Errorf("a check with the new token: %d %s", code, out)
	}

	// The next one is still at work when the stale one ends: its claim stays.
	f.cf.set(func() {
		f.cf.onWrite = func() {
			f.set(made.ID, "{claim}", "somebody else's")
		}
	})
	if code, out, _ := f.call(sbxA, http.MethodPost, one+"/check", map[string]string{"name": "shop.example.org"}); code != http.StatusConflict {
		t.Errorf("the second check that lost its claim: %d %s", code, out)
	}
	f.cf.set(func() { f.cf.onWrite = nil })
	if code, out, _ := f.call(sbxA, http.MethodPut, one, map[string]string{"name": "third"}); code != http.StatusConflict {
		t.Errorf("the claim of another was ended: %d %s", code, out)
	}
}

// Whether a claim is over is asked of the database: the clocks of two replicas may differ by more than a claim lasts.
func TestDNSCredentialClaimUsesDatabaseTime(t *testing.T) {
	f := newDNSCredFixture(t)
	made := f.add(sbxA, "pa", "main", cfNext)
	// This database's clock is an hour ahead of the test's.
	if _, err := f.db.Pool.Exec(t.Context(), `CREATE FUNCTION public.clock_timestamp() RETURNS timestamptz LANGUAGE sql AS $f$ SELECT pg_catalog.clock_timestamp() + interval '1 hour' $f$;
		DO $$ BEGIN EXECUTE format('ALTER DATABASE %I SET search_path = public, pg_catalog', current_database()); END $$`); err != nil {
		t.Fatal(err)
	}
	f.db.Pool.Reset() // new connections take the search path
	for _, c := range []struct {
		until time.Duration // from the test's now
		want  int
	}{{90 * time.Minute, http.StatusConflict}, {30 * time.Minute, http.StatusOK}} {
		f.set(made.ID, "{busyUntil}", time.Now().Add(c.until))
		if code, out, _ := f.call(sbxA, http.MethodPost, "/project/pa/dns-credentials/"+made.ID+"/check", nil); code != c.want {
			t.Errorf("a claim until %s from now: %d %s", c.until, code, out)
		}
	}
}

// The answer to a write is lost and the list does not show the record yet: it is not known to be gone, so the portal
// looks again, and removes it when it shows up. One that never shows up is dropped after a while.
func TestDNSCredentialLostWrite(t *testing.T) {
	f := newDNSCredFixture(t)
	made := f.add(sbxA, "pa", "main", cfNext)
	check := func() {
		t.Helper()
		f.cf.set(func() { f.cf.lost = true })
		code, out, _ := f.call(sbxA, http.MethodPost, "/project/pa/dns-credentials/"+made.ID+"/check", map[string]string{"name": "shop.example.org"})
		if code != http.StatusBadGateway || !strings.Contains(out, "did not say whether it wrote") || strings.Contains(out, "Nothing was changed") {
			t.Errorf("a write without an answer: %d %s", code, out)
		}
		f.cf.set(func() { f.cf.lost = false })
		f.creds.Sweep(t.Context())
		if v := f.list(); len(v.Pending) != 1 {
			t.Fatalf("an empty list was taken for a record that was never written: %+v", v)
		}
	}
	check()
	f.cf.set(func() {
		for id, rec := range f.cf.hidden {
			f.cf.records[id] = rec
		}
	})
	f.creds.Sweep(t.Context())
	if n, v := f.cf.ours(t), f.list(); n != 0 || len(v.Pending) != 0 {
		t.Fatalf("a record that showed up late: %d left, pending %v", n, v.Pending)
	}
	check()
	f.set(made.ID, "{probes,0,at}", time.Now().Add(-6*time.Minute))
	f.creds.Sweep(t.Context())
	if v := f.list(); len(v.Pending) != 0 {
		t.Errorf("a record that was never written is looked for forever: %v", v.Pending)
	}
}

// Five refusals count for one record, not for its token, and a portal without its key has asked nobody.
func TestDNSCredentialCleanupCountsRefusalsPerRecord(t *testing.T) {
	f := newDNSCredFixture(t)
	made := f.add(sbxA, "pa", "main", cfNext)
	now := time.Now()
	probe := func(name string, tries int) map[string]any {
		return map[string]any{"zoneId": "z1", "name": name + ".example.org", "value": "proxcloud-check-" + name, "tries": tries, "at": now}
	}
	f.set(made.ID, "{probes}", []any{probe("old", 5), probe("new", 1)})
	f.cf.set(func() {
		f.cf.records["old"] = [2]string{"old.example.org", `"proxcloud-check-old"`}
		f.cf.records["new"] = [2]string{"new.example.org", `"proxcloud-check-new"`}
	})
	keys := f.creds.Keys
	f.creds.Keys = nil
	calls := f.cf.calls
	for range 7 {
		f.creds.Sweep(t.Context())
	}
	if v := f.list(); f.cf.calls != calls || len(v.Pending) != 1 || len(v.Leftover) != 1 {
		t.Fatalf("without the key: %d calls, pending %v, leftover %v", f.cf.calls-calls, v.Pending, v.Leftover)
	}
	f.creds.Keys = keys
	f.creds.Sweep(t.Context())
	f.cf.mu.Lock()
	_, old := f.cf.records["old"]
	_, fresh := f.cf.records["new"]
	f.cf.mu.Unlock()
	if v := f.list(); !old || fresh || len(v.Pending) != 0 || len(v.Leftover) != 1 {
		t.Errorf("given up is there: %v, the other is there: %v, pending %v, leftover %v", old, fresh, v.Pending, v.Leftover)
	}
}

// A new token may be another account's: what the old one wrote is removed with the old one.
func TestDNSCredentialNewTokenCleansWithTheOld(t *testing.T) {
	f := newDNSCredFixture(t)
	made := f.add(sbxA, "pa", "main", cfNext)
	f.leave(made.ID)
	f.cf.set(func() { f.cf.down = "" })
	if code, out, v := f.call(sbxA, http.MethodPut, "/project/pa/dns-credentials/"+made.ID, map[string]string{"token": cfGood}); code != http.StatusOK || len(v.Pending) != 0 {
		t.Errorf("a new token: %d %s", code, out)
	}
	if n := f.cf.ours(t); n != 0 {
		t.Errorf("%d test records left", n)
	}
}

// A record that the old token could not remove is tried again with the new one.
func TestDNSCredentialNewTokenTriesAgain(t *testing.T) {
	f := newDNSCredFixture(t)
	made := f.add(sbxA, "pa", "main", cfNext)
	f.leave(made.ID)
	f.set(made.ID, "{probes,0,tries}", 5)
	if v := f.list(); len(v.Leftover) != 1 {
		t.Fatalf("not given up: pending %v, leftover %v", v.Pending, v.Leftover)
	}
	if code, out, v := f.call(sbxA, http.MethodPut, "/project/pa/dns-credentials/"+made.ID, map[string]string{"token": cfGood}); code != http.StatusOK || len(v.Pending) != 1 {
		t.Fatalf("a new token: %d %s", code, out)
	}
	f.cf.set(func() { f.cf.down = "" })
	f.creds.Sweep(t.Context())
	if n := f.cf.ours(t); n != 0 {
		t.Errorf("%d test records left", n)
	}
}

// A project is not DELETED while a token of it still names a test record at the provider, or its row is still there.
func TestDNSCredentialTeardownRetries(t *testing.T) {
	f := newDNSCredFixture(t)
	status := func() string {
		t.Helper()
		var p struct{ Status string }
		if _, err := f.db.C("project").Get(t.Context(), "pa", &p); err != nil {
			t.Fatal(err)
		}
		return p.Status
	}
	rows := func() int {
		t.Helper()
		all, err := f.creds.List(t.Context(), "pa")
		if err != nil {
			t.Fatal(err)
		}
		return len(all)
	}
	stays := func(what string) {
		t.Helper()
		if err := f.h.TeardownProject(t.Context(), "pa"); err == nil || status() != project.StatusDeleteInProgress || rows() != 1 {
			t.Fatalf("%s: %v, the project is %s with %d tokens", what, err, status(), rows())
		}
	}
	made := f.add(sbxA, "pa", "main", cfNext)
	f.leave(made.ID)
	if _, err := f.db.C("project").SetByID(t.Context(), "pa", pgdoc.M{"status": project.StatusDeleteInProgress}, nil); err != nil {
		t.Fatal(err)
	}
	stays("the provider is away")
	f.cf.set(func() { f.cf.down = "" })
	f.set(made.ID, "{busyUntil}", time.Now().Add(time.Minute))
	stays("a check still runs")
	f.set(made.ID, "{busyUntil}", time.Now().Add(-time.Second))

	if _, err := f.db.Pool.Exec(t.Context(), `CREATE FUNCTION no_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'down'; END $$;
		CREATE TRIGGER no_delete BEFORE DELETE ON "dnsCredential" FOR EACH ROW EXECUTE FUNCTION no_delete()`); err != nil {
		t.Fatal(err)
	}
	stays("the row cannot be deleted")
	if n := f.cf.ours(t); n != 0 {
		t.Errorf("%d test records left", n)
	}
	if _, err := f.db.Pool.Exec(t.Context(), `DROP TRIGGER no_delete ON "dnsCredential"`); err != nil {
		t.Fatal(err)
	}
	if err := f.h.TeardownProject(t.Context(), "pa"); err != nil || status() != project.StatusDeleted || rows() != 0 {
		t.Fatalf("the last pass: %v, the project is %s with %d tokens", err, status(), rows())
	}
}

// A record that nobody can remove holds up the deletion of its project for five refusals, or a day of silence, and is
// then named in the log.
func TestDNSCredentialTeardownGivesUp(t *testing.T) {
	f := newDNSCredFixture(t)
	made := f.add(sbxA, "pa", "main", cfNext)
	f.leave(made.ID)
	value := f.list().Pending[0].Value
	f.cf.set(func() { f.cf.down = ""; f.cf.revoked = true })
	for i := range 4 {
		if err := f.creds.DeleteOwner(t.Context(), "pa"); err == nil {
			t.Fatalf("given up after %d refusals", i+1)
		}
	}
	if err := f.creds.DeleteOwner(t.Context(), "pa"); err != nil {
		t.Fatalf("after five refusals: %v", err)
	}
	f.logs.mu.Lock()
	named := strings.Contains(f.logs.buf.String(), value) && strings.Contains(f.logs.buf.String(), "deleted with its project")
	f.logs.mu.Unlock()
	if !named {
		t.Error("the log does not name the record that is left")
	}

	f.cf.set(func() { f.cf.revoked = false; clear(f.cf.records); f.cf.records["theirs"] = [2]string{} })
	made = f.add(sbxA, "pa", "main", cfNext)
	f.leave(made.ID)
	if err := f.creds.DeleteOwner(t.Context(), "pa"); err == nil {
		t.Fatal("an outage did not hold up the deletion")
	}
	f.set(made.ID, "{probes,0,at}", time.Now().Add(-25*time.Hour))
	if err := f.creds.DeleteOwner(t.Context(), "pa"); err != nil {
		t.Errorf("after a day: %v", err)
	}
}

// What a check leaves behind is removed by the maintenance job, by its exact value; the record beside it stays.
func TestDNSCredentialCleanup(t *testing.T) {
	f := newDNSCredFixture(t)
	made := f.add(sbxA, "pa", "main", cfNext)
	path := "/project/pa/dns-credentials/" + made.ID
	body := map[string]string{"name": "shop.example.org"}
	list, leave := f.list, func() { t.Helper(); f.leave(made.ID) }

	// The value is stored before it is written, and one check runs at a time.
	var before []json.RawMessage
	var second int
	f.cf.set(func() {
		f.cf.onWrite = func() {
			before = nil
			_ = f.creds.Store.Find(context.Background(), pgdoc.M{"probes": pgdoc.M{"$exists": true}}, &before)
			second, _ = f.do(sbxA, http.MethodPost, path+"/check", `{"name":"shop.example.org"}`)
			f.creds.Sweep(context.Background()) // leaves a check that runs alone
		}
	})
	if code, out, v := f.call(sbxA, http.MethodPost, path+"/check", body); code != http.StatusOK || !v.Check.OK {
		t.Fatalf("check: %d %s", code, out)
	}
	f.cf.set(func() { f.cf.onWrite = nil })
	if len(before) != 1 || !strings.Contains(string(before[0]), "proxcloud-check-") {
		t.Errorf("the value was not stored before it was written: %s", before)
	}
	if second != http.StatusConflict {
		t.Errorf("a second check beside the first: %d", second)
	}

	// An outage never counts as a try; when it is over the record goes.
	leave()
	for range 7 {
		f.creds.Sweep(t.Context())
	}
	if n := f.cf.ours(t); n != 1 || len(list().Leftover) != 0 || len(list().Pending) != 1 {
		t.Fatalf("during the outage: %d records, %v given up", n, list().Leftover)
	}
	f.cf.set(func() { f.cf.down = "" })
	f.creds.Sweep(t.Context())
	if n := f.cf.ours(t); n != 0 || len(list().Pending) != 0 {
		t.Fatalf("%d test records left after the outage", n)
	}
	if _, out, v := f.call(sbxA, http.MethodPost, path+"/check", body); !v.Check.OK {
		t.Fatalf("a check after the outage: %s", out)
	}

	// The process ends between the write and the removal: the row is still claimed, and is taken up once the claim is over.
	leave()
	f.cf.set(func() { f.cf.down = "" })
	busy := func(at time.Time) {
		t.Helper()
		if _, err := f.creds.Store.SetByID(t.Context(), made.ID, pgdoc.M{"busyUntil": at}, nil); err != nil {
			t.Fatal(err)
		}
	}
	busy(time.Now().Add(time.Minute))
	f.creds.Sweep(t.Context())
	if n := f.cf.ours(t); n != 1 {
		t.Fatalf("a claimed row was cleaned: %d", n)
	}
	busy(time.Now().Add(-time.Second))
	f.creds.Sweep(t.Context())
	if n := f.cf.ours(t); n != 0 {
		t.Fatalf("%d test records left after a crash", n)
	}

	// The token is withdrawn: five tries, then the owner is told which record is left, and nobody asks any more.
	leave()
	f.cf.set(func() { f.cf.down = ""; f.cf.revoked = true })
	for range 5 {
		if len(list().Leftover) != 0 {
			t.Fatal("given up too early")
		}
		f.creds.Sweep(t.Context())
	}
	if v := list(); len(v.Leftover) != 1 || v.Leftover[0].Name != "_acme-challenge.shop.example.org" || !strings.HasPrefix(v.Leftover[0].Value, "proxcloud-check-") {
		t.Fatalf("the record left behind is not named: %+v", v.Leftover)
	}
	calls := f.cf.calls
	f.creds.Sweep(t.Context())
	if f.cf.calls != calls {
		t.Error("a record that was given up is still asked for")
	}
	// Delete works with a dead token and names what stays.
	if code, out, v := f.call(sbxA, http.MethodDelete, path, nil); code != http.StatusOK || len(v.Leftover) != 1 {
		t.Errorf("delete with a withdrawn token: %d %s", code, out)
	}
}

// The site's own tokens: the same routes for operators, rows no project sees, and a project's end leaves them.
func TestDNSCredentialSiteAndTeardown(t *testing.T) {
	f := newDNSCredFixture(t)
	h := admin.NewHandler(admin.NewRepo(f.db), nil, nil, nil, nil, nil, nil, nil, audit.NewService(audit.NewRepo(f.db), slog.Default()), nil, "", "https://id.example.org", "admin")
	h.SetDNSCredentials(f.creds)
	r := chi.NewRouter()
	h.Routes(r)
	do := func(rc httpx.RequestContext, method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &rc)))
		return w.Code, w.Body.String()
	}
	operator := httpx.RequestContext{SigV4KeyID: "op"}
	in := `{"name":"main","provider":"cloudflare","token":"` + cfNext + `"}`
	if code, out := do(httpx.RequestContext{Sub: sbxA, Issuer: "https://id.example.org/customers"}, http.MethodPost, "/admin/dns-credentials", in); code != http.StatusForbidden {
		t.Errorf("a customer adds a token of the site: %d %s", code, out)
	}
	code, out := do(operator, http.MethodPost, "/admin/dns-credentials", in)
	var env struct{ Data dnsCredView }
	if err := json.Unmarshal([]byte(out), &env); err != nil || code != http.StatusOK || strings.Contains(out, cfNext) {
		t.Fatalf("a token of the site: %d %s", code, out)
	}
	if code, out := do(operator, http.MethodPost, "/admin/dns-credentials/"+env.Data.ID+"/check", `{"name":"apps.example.org"}`); code != http.StatusOK || !strings.Contains(out, `"ok":true`) {
		t.Errorf("check of the site's token: %d %s", code, out)
	}

	// The check is in the operators' audit log as a check, with its outcome, and not as a token that was created.
	do(operator, http.MethodPost, "/admin/dns-credentials/"+env.Data.ID+"/check", `{"name":"apps.example.net"}`)
	var events []struct{ Action, Outcome string }
	waitFor(t, "the audit events", func() bool {
		events = nil
		_ = f.db.C("auditEvent").Find(t.Context(), pgdoc.M{"resourceId": env.Data.ID}, &events)
		return len(events) >= 3
	})
	got := map[string]int{}
	for _, e := range events {
		got[e.Action+" "+e.Outcome]++
	}
	if len(events) != 3 || got["CREATE "+audit.OutcomeSuccess] != 1 || got["CHECK "+audit.OutcomeSuccess] != 1 || got["CHECK "+audit.OutcomeFailure] != 1 {
		t.Errorf("audit events of the site's token: %v", got)
	}

	mine := f.add(sbxA, "pa", "main", cfNext)
	f.add(sbxB, "pb", "main", cfNext)
	if code, out, _ := f.call(sbxA, http.MethodGet, "/project/pa/dns-credentials", nil); code != http.StatusOK || strings.Contains(out, env.Data.ID) || !strings.Contains(out, mine.ID) {
		t.Errorf("a project's list: %d %s", code, out)
	}
	if code, out, _ := f.call(sbxA, http.MethodDelete, "/project/pa/dns-credentials/"+env.Data.ID, nil); code != http.StatusNotFound {
		t.Errorf("a project deletes the site's token: %d %s", code, out)
	}
	// A blob in another owner's row does not open.
	if _, err := f.creds.Store.SetByID(t.Context(), mine.ID, pgdoc.M{"projectId": "pb"}, nil); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := f.call(sbxB, http.MethodPost, "/project/pb/dns-credentials/"+mine.ID+"/check", nil); code != http.StatusServiceUnavailable {
		t.Errorf("a token moved to another project opened: %d %s", code, out)
	}
	if _, err := f.creds.Store.SetByID(t.Context(), mine.ID, pgdoc.M{"projectId": "pa"}, nil); err != nil {
		t.Fatal(err)
	}

	if err := f.h.TeardownProject(t.Context(), "pa"); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	for owner, want := range map[string]int{"pa": 0, "pb": 1, dnsnames.Site: 1} {
		if rows, err := f.creds.List(t.Context(), owner); err != nil || len(rows) != want {
			t.Errorf("tokens of %s after pa is deleted: %d, want %d (%v)", owner, len(rows), want, err)
		}
	}
}

// Without the portal's key no token is taken, and none travels to the provider.
func TestDNSCredentialWithoutAKey(t *testing.T) {
	f := newDNSCredFixture(t)
	f.creds.Keys = nil
	if code, out, _ := f.call(sbxA, http.MethodPost, "/project/pa/dns-credentials", map[string]string{"name": "x", "provider": "cloudflare", "token": cfNext}); code != http.StatusServiceUnavailable || f.cf.calls != 0 {
		t.Errorf("%d %s, %d calls", code, out, f.cf.calls)
	}
}
