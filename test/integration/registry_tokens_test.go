//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/registry"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/sandboxproxy"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

const regHost = "registry.example.org"

type regFixture struct {
	*sbxFixture
	pub     ed25519.PublicKey
	key     ed25519.PrivateKey
	pullKey []byte
}

// newRegFixture is newSbxFixture (tenant A with project pa, tenant B with project pb) with a container registry, to
// which the operator has attached both projects.
func newRegFixture(t *testing.T) *regFixture {
	t.Helper()
	f := &regFixture{sbxFixture: newSbxFixture(t, nil), pullKey: bytes.Repeat([]byte{7}, 32)}
	var err error
	if f.pub, f.key, err = ed25519.GenerateKey(nil); err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(f.key)
	if err != nil {
		t.Fatal(err)
	}
	f.h.SetRegistryTokens(f.db.C("registry_tokens"))
	f.h.SetFunctions(nil, f.db.C("functions"), f.db.C("function_deployments"), f.db.C("function_hosts"), nil)
	mustInsert(t, f.db, "externalService", pgdoc.M{"_id": "reg", "name": "reg", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "registry", "region": "az1", "services": pgdoc.M{"registry": pgdoc.M{"az1": true}},
			"registry": pgdoc.M{"host": regHost, "defaultQuotaGiB": 3}},
		"secret": textcrypt.New("test-key").EncryptObject(map[string]any{
			"signingKey": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
			"pullKey":    base64.StdEncoding.EncodeToString(f.pullKey)})})
	es, err := f.es.Get(t.Context(), "reg")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.CanAttach(es); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"pa", "pb"} {
		if out, err := f.h.AttachByOperator(t.Context(), id, es); err != nil || out != project.AttachAttached {
			t.Fatalf("attach %s: %s %v", id, out, err)
		}
	}
	return f
}

// mint makes a token through the project's route and answers its id and the token.
func (f *regFixture) mint(sub, proj, body string) (id, token string) {
	f.t.Helper()
	code, answer := f.do(sub, http.MethodPost, "/project/"+proj+"/registry/tokens", body)
	var env struct{ Data struct{ ID, Token string } }
	if code != http.StatusOK || json.Unmarshal([]byte(answer), &env) != nil || !strings.HasPrefix(env.Data.Token, "pcr_") {
		f.t.Fatalf("make a token: %d %s", code, answer)
	}
	return env.Data.ID, env.Data.Token
}

// pass asks the token service, without any session. On a refusal claims is nil and msg the sentence.
func (f *regFixture) pass(user, password, service string, scopes ...string) (code int, pass, msg string, claims *registry.Claims) {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/internal/registry/token?"+url.Values{"service": {service}, "scope": scopes}.Encode(), nil)
	req.SetBasicAuth(user, password)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		var body struct {
			Errors []struct{ Code, Message string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Errors) != 1 || body.Errors[0].Code == "" {
			f.t.Fatalf("refusal without a reason: %d %s", w.Code, w.Body)
		}
		return w.Code, "", body.Errors[0].Message, nil
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Token == "" || body.AccessToken != body.Token || w.Header().Get("Cache-Control") != "no-store" {
		f.t.Fatalf("answer: %s", w.Body)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(strings.Split(body.Token, ".")[1])
	claims = &registry.Claims{}
	if err := json.Unmarshal(raw, claims); err != nil {
		f.t.Fatal(err)
	}
	if left := time.Until(time.Unix(claims.Expires, 0)); body.ExpiresIn > 300 || left > 5*time.Minute || body.ExpiresIn < 1 {
		f.t.Fatalf("the pass holds for %s, expires_in %d", left, body.ExpiresIn)
	}
	return w.Code, body.Token, "", claims
}

func scopeOf(repo, actions string) string { return "repository:" + repo + ":" + actions }

func (f *regFixture) want(what string, code, wantCode int, msg, wantMsg string) {
	f.t.Helper()
	if code != wantCode || !strings.Contains(msg, wantMsg) {
		f.t.Errorf("%s: %d %q, want %d %q", what, code, msg, wantCode, wantMsg)
	}
}

// A token is shown once, stored as its hash, listed without it, bound to its project, and dead for the next pass once
// it is deleted.
func TestRegistryTokenRoutes(t *testing.T) {
	f := newRegFixture(t)
	const path = "/project/pa/registry/tokens"
	id, token := f.mint(sbxA, "pa", `{"name":"ci","push":true}`)
	if sum := sha256.Sum256([]byte(token)); id != hex.EncodeToString(sum[:]) {
		t.Fatalf("id %s is not the token's hash", id)
	}
	var row pgdoc.M
	if found, err := f.db.C("registry_tokens").Get(t.Context(), id, &row); err != nil || !found || strings.Contains(fmt.Sprint(row), token) {
		t.Fatalf("stored: %v %v %v", found, err, row)
	}
	f.mint(sbxB, "pb", `{"name":"other","push":false}`)
	build, err := f.h.IssueRegistryToken(t.Context(), "pa", "pa/functions/fn-1", "proxcloud-b-1", time.Now().Add(time.Hour), "att-1")
	if err != nil {
		t.Fatal(err)
	}
	code, body := f.do(sbxA, http.MethodGet, path, "")
	var list struct{ Data []pgdoc.M }
	if json.Unmarshal([]byte(body), &list) != nil || code != http.StatusOK || len(list.Data) != 1 || list.Data[0]["id"] != id || list.Data[0]["push"] != true ||
		strings.Contains(body, token) {
		t.Fatalf("the list holds the project's own tokens without builds and secrets: %d %s", code, body)
	}
	for _, c := range []struct {
		what, sub, method, path, body string
		want                          int
	}{
		{"another tenant lists", sbxB, http.MethodGet, path, "", http.StatusNotFound},
		{"another tenant makes one", sbxB, http.MethodPost, path, `{"name":"x"}`, http.StatusNotFound},
		{"another tenant's id", sbxB, http.MethodDelete, "/project/pb/registry/tokens/" + id, "", http.StatusNotFound},
		{"no name", sbxA, http.MethodPost, path, `{"push":true}`, http.StatusBadRequest},
		{"no body", sbxA, http.MethodPost, path, ``, http.StatusBadRequest},
		{"an end that is over", sbxA, http.MethodPost, path, `{"name":"x","expiresAt":"2020-01-01T00:00:00Z"}`, http.StatusBadRequest},
		{"a misspelt end", sbxA, http.MethodPost, path, `{"name":"x","expires_at":"2020-01-01T00:00:00Z"}`, http.StatusBadRequest},
		{"a name of 100 characters, 200 bytes", sbxB, http.MethodPost, "/project/pb/registry/tokens", `{"name":"` + strings.Repeat("é", 100) + `"}`, http.StatusOK},
		{"a name of 101 characters", sbxB, http.MethodPost, "/project/pb/registry/tokens", `{"name":"` + strings.Repeat("é", 101) + `"}`, http.StatusBadRequest},
		{"a build's login", sbxA, http.MethodDelete, path + "/" + hashOf(build), "", http.StatusNotFound},
		{"unknown id", sbxA, http.MethodDelete, path + "/" + strings.Repeat("0", 64), "", http.StatusNotFound},
	} {
		if code, body := f.do(c.sub, c.method, c.path, c.body); code != c.want {
			t.Errorf("%s: %d %s, want %d", c.what, code, body, c.want)
		}
	}
	if code, _, msg, _ := f.pass("ci", token, regHost, scopeOf("pa/app", "pull,push")); code != http.StatusOK {
		t.Fatalf("a new token: %d %s", code, msg)
	}
	if code, _, msg, _ := f.pass("x", build, regHost); code != http.StatusOK {
		t.Fatalf("the build's login after a member tried to revoke it: %d %s", code, msg)
	}
	if code, body := f.do(sbxA, http.MethodDelete, path+"/"+id, ""); code != http.StatusOK {
		t.Fatalf("delete: %d %s", code, body)
	}
	code, _, msg, _ := f.pass("ci", token, regHost)
	f.want("a deleted token", code, http.StatusUnauthorized, msg, "revoked")

	// Without a registry there is nothing to make a token for. The site that has none is this case.
	if _, err := f.db.C("project").PullFromArray(t.Context(), pgdoc.M{"_id": "pa"}, "services", pgdoc.M{"serviceId": "reg"}); err != nil {
		t.Fatal(err)
	}
	if code, body := f.do(sbxA, http.MethodPost, path, `{"name":"x"}`); code != http.StatusNotFound || !strings.Contains(body, "no container registry") {
		t.Fatalf("a token without a registry: %d %s", code, body)
	}
	if n, err := f.db.C("auditEvent").Count(t.Context(), pgdoc.M{"resourceMetadata.field": "registryToken", "projectId": "pa"}); err != nil || n != 2 {
		// The events are written in the background.
		time.Sleep(2 * time.Second)
		if n, err = f.db.C("auditEvent").Count(t.Context(), pgdoc.M{"resourceMetadata.field": "registryToken", "projectId": "pa"}); err != nil || n != 2 {
			t.Fatalf("%d audit events, want the token made and the token deleted (%v)", n, err)
		}
	}
}

// The token service: the login alone decides, for its own project, and a right that is gone is gone for the next pass.
func TestRegistryTokenService(t *testing.T) {
	f := newRegFixture(t)
	ctx := t.Context()
	set := func(table, id string, v pgdoc.M) {
		t.Helper()
		if ok, err := f.db.C(table).SetByID(ctx, id, v, nil); err != nil || !ok {
			t.Fatalf("%s %s: %v %v", table, id, ok, err)
		}
	}
	pushID, push := f.mint(sbxA, "pa", `{"name":"ci","push":true}`)
	_, pull := f.mint(sbxA, "pa", `{"name":"ro","push":false}`)
	app := scopeOf("pa/app", "pull,push")

	code, _, msg, c := f.pass("any-name", push, regHost, app+" "+scopeOf("pb/app", "pull"))
	if code != http.StatusOK || len(c.Access) != 1 || c.Access[0].Name != "pa/app" || len(c.Access[0].Actions) != 2 || c.Audience != regHost ||
		c.Portal != (registry.PortalClaim{Project: "pa", Kind: registry.KindUser, QuotaBytes: 3 << 30}) {
		t.Fatalf("two scopes in one: %d %s %+v", code, msg, c)
	}
	if code, _, msg, c = f.pass("x", push, regHost); code != http.StatusOK || len(c.Access) != 0 {
		t.Fatalf("docker login: %d %s %+v", code, msg, c)
	}
	refuse := func(what, user, password, service, scope string, want int, sentence string) {
		t.Helper()
		var scopes []string
		if scope != "" {
			scopes = []string{scope}
		}
		code, _, msg, _ := f.pass(user, password, service, scopes...)
		f.want(what, code, want, msg, sentence)
	}
	refuse("a pull token pushes", "x", pull, regHost, app, http.StatusForbidden, "may only pull")
	refuse("another project", "x", push, regHost, scopeOf("pb/app", "pull"), http.StatusForbidden, "no access to the repository")
	refuse("another registry", "x", push, "other.example.org", app, http.StatusBadRequest, "no registry")
	refuse("no registry named", "x", push, "", app, http.StatusBadRequest, "no registry")
	refuse("an unknown token", "x", "pcr_"+strings.Repeat("0", 40), regHost, app, http.StatusUnauthorized, "unknown")
	refuse("a token of another shape", "x", push+"0", regHost, app, http.StatusUnauthorized, "unknown")
	refuse("no login", "", "", regHost, app, http.StatusUnauthorized, "unknown")

	// An end that has come; and a pass never outlives its login.
	soonID, soon := f.mint(sbxA, "pa", `{"name":"soon","expiresAt":"`+time.Now().Add(2*time.Minute).UTC().Format(time.RFC3339)+`"}`)
	if code, _, msg, c = f.pass("x", soon, regHost); code != http.StatusOK || time.Until(time.Unix(c.Expires, 0)) > 2*time.Minute {
		t.Fatalf("a token near its end: %d %s %+v", code, msg, c)
	}
	set("registry_tokens", soonID, pgdoc.M{"expiresAt": time.Now().Add(-time.Second)})
	refuse("an expired token", "x", soon, regHost, "", http.StatusUnauthorized, "expired")

	// A build: one repository, one tag, gone with its attempt.
	for _, bad := range [][3]string{{"", "t", "a"}, {"pb/functions/x", "t", "a"}, {"pa/functions/x", "", "a"}, {"pa/functions/x", "t", ""}} {
		if _, err := f.h.IssueRegistryToken(ctx, "pa", bad[0], bad[1], time.Now().Add(time.Hour), bad[2]); err == nil {
			t.Errorf("a build login for repository %q, tag %q, attempt %q", bad[0], bad[1], bad[2])
		}
	}
	const fn = "fn-0123456789abcdef"
	repo := "pa/functions/" + fn
	refuse("a customer pushes below functions/", "x", push, regHost, scopeOf(repo, "pull,push"), http.StatusForbidden, "platform's builds")
	build, err := f.h.IssueRegistryToken(ctx, "pa", repo, "proxcloud-b-1", time.Now().Add(time.Hour), "att-1")
	if err != nil {
		t.Fatal(err)
	}
	code, _, msg, c = f.pass("x", build, regHost, scopeOf(repo, "pull,push"))
	if code != http.StatusOK || c.Portal.Kind != registry.KindBuild || c.Portal.Tag != "proxcloud-b-1" {
		t.Fatalf("a build: %d %s %+v", code, msg, c)
	}
	refuse("a build elsewhere", "x", build, regHost, app, http.StatusForbidden, "no access")

	// A function's instances: the password is derived, the record decides.
	mustInsert(t, f.db, "functions", pgdoc.M{"_id": fn, "projectId": "pa"})
	user := "fn." + fn
	secret := sandboxproxy.RegistryPassword(f.pullKey, user)
	if code, _, msg, c = f.pass(user, secret, regHost, scopeOf("pa/app", "pull")); code != http.StatusOK || c.Subject != user || c.Portal.Kind != registry.KindFunction {
		t.Fatalf("a function: %d %s %+v", code, msg, c)
	}
	refuse("a function pushes", user, secret, regHost, app, http.StatusForbidden, "may only pull")
	refuse("a function of another project", user, secret, regHost, scopeOf("pb/app", "pull"), http.StatusForbidden, "no access")
	refuse("a wrong password", user, sandboxproxy.RegistryPassword([]byte("another key"), user), regHost, "", http.StatusUnauthorized, "unknown")
	if _, err := f.db.C("functions").DeleteByID(ctx, fn); err != nil {
		t.Fatal(err)
	}
	refuse("a deleted function", user, secret, regHost, "", http.StatusUnauthorized, "unknown")

	// Provider and project states: pushes stop, pulls go on until the deletion begins.
	pullScope := scopeOf("pa/app", "pull")
	pulls := func(what string) {
		t.Helper()
		if code, _, msg, _ := f.pass("x", push, regHost, pullScope); code != http.StatusOK {
			t.Errorf("%s: a pull is refused: %d %s", what, code, msg)
		}
	}
	set("externalService", "reg", pgdoc.M{"status": externalservice.StatusDisabled})
	refuse("a disabled registry", "x", push, regHost, app, http.StatusForbidden, "disabled")
	pulls("a disabled registry")
	if code, body := f.do(sbxA, http.MethodPost, "/project/pa/registry/tokens", `{"name":"x"}`); code != http.StatusConflict || !strings.Contains(body, "disabled by the platform operator") {
		t.Errorf("a new token on a disabled registry: %d %s", code, body)
	}
	set("externalService", "reg", pgdoc.M{"status": externalservice.StatusPublic})
	for _, status := range []string{project.StatusDisabled, project.StatusScheduledForDeletion} {
		set("project", "pa", pgdoc.M{"status": status})
		refuse(status, "x", push, regHost, app, http.StatusForbidden, "suspended or being deleted")
		pulls(status)
		if code, body := f.do(sbxA, http.MethodPost, "/project/pa/registry/tokens", `{"name":"x"}`); code != http.StatusConflict {
			t.Errorf("%s: a new token: %d %s", status, code, body)
		}
	}
	set("project", "pa", pgdoc.M{"status": project.StatusDeleteInProgress})
	refuse("a project being torn down", "x", push, regHost, pullScope, http.StatusForbidden, "being deleted")
	refuse("a build in it", "x", build, regHost, "", http.StatusForbidden, "being deleted")
	set("project", "pa", pgdoc.M{"status": project.StatusEnabled})
	pulls("enabled again")

	// Two providers with one host: no guess which key the registry knows.
	mustInsert(t, f.db, "externalService", pgdoc.M{"_id": "reg2", "name": "reg2", "type": externalservice.TypeCloud, "status": externalservice.StatusDisabled,
		"config": pgdoc.M{"provider": "registry", "registry": pgdoc.M{"host": regHost}}})
	refuse("two providers with one host", "x", push, regHost, pullScope, http.StatusServiceUnavailable, "not available")
	if _, err := f.db.C("externalService").DeleteByID(ctx, "reg2"); err != nil {
		t.Fatal(err)
	}

	// The member who made it leaves the organization: the token stops, the build's does not hang on a member.
	if _, err := f.db.C("organization_members").DeleteMany(ctx, pgdoc.M{"organizationId": "oa", "sub": sbxA}); err != nil {
		t.Fatal(err)
	}
	refuse("the member left", "x", push, regHost, pullScope, http.StatusForbidden, "member who made this token")
	if code, _, msg, _ := f.pass("x", build, regHost, scopeOf(repo, "pull")); code != http.StatusOK {
		t.Errorf("a build after a member left: %d %s", code, msg)
	}
	if err := f.h.RevokeRegistryTokens(ctx, "pa", "att-1"); err != nil {
		t.Fatal(err)
	}
	refuse("a closed attempt", "x", build, regHost, "", http.StatusUnauthorized, "revoked")

	var row struct{ LastUsedAt *time.Time }
	for range 50 {
		if _, err := f.db.C("registry_tokens").Get(ctx, pushID, &row); err != nil {
			t.Fatal(err)
		}
		if row.LastUsedAt != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if row.LastUsedAt == nil {
		t.Error("the use of a token is not recorded")
	}

	// A project the registry was never attached to.
	mustInsert(t, f.db, "project", pgdoc.M{"_id": "pc", "name": "pc", "status": project.StatusEnabled, "memberships": []pgdoc.M{{"sub": sbxB, "role": project.RoleOwner}}})
	mustInsert(t, f.db, "registry_tokens", pgdoc.M{"_id": hashOf("pcr_" + strings.Repeat("c", 40)), "projectId": "pc", "kind": registry.KindCluster, "serviceId": "k8s", "refId": "pc-c-pc"})
	mustInsert(t, f.db, "cloudResource", pgdoc.M{"_id": "c-pc", "serviceId": "k8s", "projectId": "pc", "type": cloud.TypeKubernetesCluster, "externalId": "pc-c-pc"})
	refuse("a project without the registry", "x", "pcr_"+strings.Repeat("c", 40), regHost, "", http.StatusForbidden, "no container registry")
}

// Tokens need the right to API credentials, to make one and for every pass: a role without it and a member taken out of
// the project are each refused, and only the project's members get that far.
func TestRegistryTokenRights(t *testing.T) {
	f := newRegFixture(t)
	const d, path = "sub-d", "/project/pa/registry/tokens"
	mustInsert(t, f.db, "users", pgdoc.M{"sub": d, "email": "d@example.org"})
	mustInsert(t, f.db, "organization_members", pgdoc.M{"_id": "md", "organizationId": "oa", "sub": d, "roles": []string{"MEMBER"}})
	mustInsert(t, f.db, "roleDefinition", pgdoc.M{"organizationId": "oa", "name": "VIEWER", "permissions": []string{"project:cloud_resource:read"}})
	set := func(table, id string, v pgdoc.M) {
		t.Helper()
		if ok, err := f.db.C(table).SetByID(t.Context(), id, v, nil); err != nil || !ok {
			t.Fatalf("%s %s: %v %v", table, id, ok, err)
		}
	}
	owner := pgdoc.M{"sub": sbxA, "role": project.RoleOwner}
	set("project", "pa", pgdoc.M{"memberships": []pgdoc.M{owner, {"sub": d, "role": "MEMBER"}}})
	id, token := f.mint(d, "pa", `{"name":"d"}`)
	check := func(what string, routes, service int) {
		t.Helper()
		for _, c := range [][3]string{{http.MethodGet, path}, {http.MethodPost, path, `{"name":"x"}`}, {http.MethodDelete, path + "/" + id}} {
			if c[0] == http.MethodDelete && routes == http.StatusOK {
				continue // the token is still needed
			}
			if code, body := f.do(d, c[0], c[1], c[2]); code != routes {
				t.Errorf("%s: %s %d %s, want %d", what, c[0], code, body, routes)
			}
		}
		if code, _, msg, _ := f.pass("x", token, regHost, scopeOf("pa/app", "pull")); code != service {
			t.Errorf("%s: the pass is %d %q, want %d", what, code, msg, service)
		}
	}
	check("a member", http.StatusOK, http.StatusOK)
	set("organization_members", "md", pgdoc.M{"roles": []string{"VIEWER"}})
	check("a role that only reads", http.StatusForbidden, http.StatusForbidden)
	set("organization_members", "md", pgdoc.M{"roles": []string{"MEMBER"}})
	check("the role is back", http.StatusOK, http.StatusOK)
	set("project", "pa", pgdoc.M{"memberships": []pgdoc.M{owner}})
	check("out of the project, still in the organization", http.StatusNotFound, http.StatusForbidden)
}

// A project suspended or deleted after the request has read it gets no token: the insert reads it again under its lock.
func TestRegistryTokenOfAProjectThatChanges(t *testing.T) {
	f := newRegFixture(t)
	ctx := t.Context()
	for _, how := range []string{"route", "build"} {
		for _, c := range []struct {
			sql, sentence string
			want          int
		}{
			{`UPDATE project SET doc = doc || '{"status":"DISABLED"}' WHERE id='pa'`, "suspended", http.StatusConflict},
			{`UPDATE project SET doc = doc || '{"status":"DELETE_IN_PROGRESS"}' WHERE id='pa'`, "being deleted", http.StatusConflict},
			{`DELETE FROM project WHERE id='pa'`, "The project with id pa was not found", http.StatusNotFound},
		} {
			var saved pgdoc.M
			if found, err := f.db.C("project").Get(ctx, "pa", &saved); err != nil || !found {
				t.Fatal(found, err)
			}
			type answer struct {
				code int
				msg  string
			}
			got := make(chan answer, 1)
			if err := f.db.WithTx(ctx, func(tc context.Context) error {
				var p pgdoc.M
				if _, err := f.db.C("project").GetForUpdate(tc, "pa", &p); err != nil {
					return err
				}
				go func() {
					if how == "route" {
						code, body := f.do(sbxA, http.MethodPost, "/project/pa/registry/tokens", `{"name":"late"}`)
						got <- answer{code, body}
						return
					}
					_, err := f.h.IssueRegistryToken(ctx, "pa", "pa/functions/fn-1", "t", time.Now().Add(time.Hour), "att")
					var he *httpx.HTTPError
					if errors.As(err, &he) {
						got <- answer{he.Status, he.Msg}
						return
					}
					got <- answer{0, fmt.Sprint(err)}
				}()
				waitBlocked(t, f.db, "transactionid") // past its first read of the project, which was ENABLED
				tx, err := f.db.Tx(tc)
				if err != nil {
					return err
				}
				_, err = tx.Exec(tc, c.sql)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			a := <-got
			f.want(how+", "+c.sql, a.code, c.want, a.msg, c.sentence)
			if n, err := f.db.C("registry_tokens").Count(ctx, pgdoc.M{"projectId": "pa"}); err != nil || n != 0 {
				t.Fatalf("%s, %s: %d tokens (%v)", how, c.sql, n, err)
			}
			if err := f.db.C("project").Upsert(ctx, "pa", saved); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.mint(sbxA, "pa", `{"name":"the control"}`)
}

// The five minutes of a pass count from the read of the login, and a login that ends while the rest is read gets none.
func TestRegistryPassWhenReadsAreSlow(t *testing.T) {
	f := newRegFixture(t)
	slow := func(token string, hold time.Duration) (code int, msg string, c *registry.Claims, loginRead time.Time) {
		t.Helper()
		done := make(chan struct{})
		if err := f.db.WithTx(t.Context(), func(tc context.Context) error {
			tx, err := f.db.Tx(tc)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(tc, `LOCK TABLE project IN ACCESS EXCLUSIVE MODE`); err != nil {
				return err
			}
			go func() {
				defer close(done)
				code, _, msg, c = f.pass("x", token, regHost)
			}()
			waitBlocked(t, f.db, "relation") // the login is read, its project is not
			loginRead = time.Now()
			time.Sleep(hold)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		<-done
		return code, msg, c, loginRead
	}
	_, token := f.mint(sbxA, "pa", `{"name":"no end"}`)
	code, msg, c, read := slow(token, 2*time.Second)
	if code != http.StatusOK || c.Expires > read.Add(registry.PassLifetime).Unix() {
		t.Fatalf("the pass ends more than %s after the login was read at %s: %d %s %+v", registry.PassLifetime, read, code, msg, c)
	}
	_, token = f.mint(sbxA, "pa", `{"name":"ends","expiresAt":"`+time.Now().Add(3*time.Second).UTC().Format(time.RFC3339Nano)+`"}`)
	code, msg, _, _ = slow(token, 4*time.Second)
	f.want("a login that ended meanwhile", code, http.StatusUnauthorized, msg, "expired")
}

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// A project opened for the first time is attached to the registry with the other providers.
func TestNewProjectGetsTheRegistry(t *testing.T) {
	f := newRegFixture(t)
	mustInsert(t, f.db, "project", pgdoc.M{"_id": "pn", "name": "pn", "organizationId": "oa", "status": project.StatusEnabled,
		"memberships": []pgdoc.M{{"sub": sbxA, "role": project.RoleOwner}}})
	p, err := f.projs.FindByID(t.Context(), "pn")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.EnableAndBootstrap(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if p, err = f.projs.FindByID(t.Context(), "pn"); err != nil || p.ServiceProvider("reg") != "registry" || p.ServiceIDs()[0] != "sbx" {
		t.Fatalf("services %v (%v)", p.Services, err)
	}
	// The console shows the registry's entry by the menu of /init.
	if code, body := f.do(sbxA, http.MethodGet, "/init/pn", ""); code != http.StatusOK || !strings.Contains(body, `"registry":{`) {
		t.Fatalf("the menu has no registry: %d %s", code, body)
	}

	// The same on a site whose only provider is the registry.
	if _, err := f.db.C("externalService").DeleteByID(t.Context(), "sbx"); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, f.db, "project", pgdoc.M{"_id": "po", "name": "po", "organizationId": "oa", "status": project.StatusEnabled,
		"memberships": []pgdoc.M{{"sub": sbxA, "role": project.RoleOwner}}})
	if p, err = f.projs.FindByID(t.Context(), "po"); err != nil {
		t.Fatal(err)
	}
	if err := f.h.EnableAndBootstrap(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if p, err = f.projs.FindByID(t.Context(), "po"); err != nil || p.ServiceProvider("reg") != "registry" {
		t.Fatalf("the registry alone: services %v (%v)", p.Services, err)
	}
}

// zotImage is the registry the passes are made for.
const zotImage = "ghcr.io/project-zot/zot-minimal-linux-amd64:v2.1.24@sha256:d471b023e81a1654d0c8bc85034d6424a50186af06aeb4f3ea75b69cb75d6568"

// startZot runs the real registry, which takes the passes of the fixture's registry provider, and answers its address.
func (f *regFixture) startZot(ctx context.Context) (base string) {
	t := f.t
	t.Helper()
	// The pull by itself, with more than one try: testcontainers waits two minutes for it and then finds no image.
	for try := 1; ; try++ {
		pullCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		out, err := exec.CommandContext(pullCtx, "docker", "pull", "-q", zotImage).CombinedOutput()
		cancel()
		if err == nil {
			break
		}
		if try == 3 {
			t.Fatalf("docker pull %s: %v\n%s", zotImage, err, out)
		}
	}
	der, err := x509.MarshalPKIXPublicKey(f.pub)
	if err != nil {
		t.Fatal(err)
	}
	config := `{"distSpecVersion":"1.1.1","storage":{"rootDirectory":"/tmp/registry","dedupe":false},"log":{"level":"info"},
		"http":{"address":"0.0.0.0","port":"5000","compat":["docker2s2"],"auth":{"bearer":{"realm":"https://` + regHost + `/token","service":"` + regHost + `",
		"cert":"/etc/zot/pass.pub","issuer":"` + registry.Issuer + `"}}}}`
	zot, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true, ContainerRequest: testcontainers.ContainerRequest{
		Image: zotImage, ExposedPorts: []string{"5000/tcp"},
		Files: []testcontainers.ContainerFile{
			{Reader: strings.NewReader(config), ContainerFilePath: "/etc/zot/config.json", FileMode: 0o644},
			{Reader: bytes.NewReader(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), ContainerFilePath: "/etc/zot/pass.pub", FileMode: 0o644},
		},
		WaitingFor: wait.ForHTTP("/livez").WithPort("5000/tcp").WithStartupTimeout(90 * time.Second),
	}})
	if zot != nil {
		t.Cleanup(func() { _ = zot.Terminate(context.Background()) })
	}
	if err != nil {
		t.Fatal(err)
	}
	if base, err = zot.PortEndpoint(ctx, "5000/tcp", "http"); err != nil {
		t.Fatal(err)
	}
	return base
}

// The real registry, with nothing in front of it, takes the portal's passes for what they grant and refuses the rest.
func TestRegistryPassesOnZot(t *testing.T) {
	f := newRegFixture(t)
	base := f.startZot(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	send := func(pass, method, path, contentType string, body []byte) (int, http.Header, string) {
		t.Helper()
		target := path
		if !strings.HasPrefix(path, "http") {
			target = base + path
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if pass != "" {
			req.Header.Set("Authorization", "Bearer "+pass)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header, string(out)
	}
	pass := func(token string, scopes ...string) string {
		t.Helper()
		code, pass, msg, _ := f.pass("x", token, regHost, scopes...)
		if code != http.StatusOK {
			t.Fatalf("pass for %v: %d %s", scopes, code, msg)
		}
		return pass
	}
	want := func(what string, got, want int, body string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %d %s, want %d", what, got, body, want)
		}
	}

	_, tokenA := f.mint(sbxA, "pa", `{"name":"a","push":true}`)
	_, readA := f.mint(sbxA, "pa", `{"name":"a-ro"}`)
	_, tokenB := f.mint(sbxB, "pb", `{"name":"b","push":true}`)

	code, header, body := send("", http.MethodGet, "/v2/", "", nil)
	want("no pass", code, http.StatusUnauthorized, body)
	if ch := header.Get("WWW-Authenticate"); !strings.Contains(ch, `service="`+regHost+`"`) {
		t.Errorf("challenge %q", ch)
	}
	code, _, body = send(pass(tokenA), http.MethodGet, "/v2/", "", nil)
	want("docker login", code, http.StatusOK, body)

	blob := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`)
	digest := "sha256:" + hashOf(string(blob))
	manifest := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",`+
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},"layers":[]}`, digest, len(blob)))
	const manifestType = "application/vnd.oci.image.manifest.v1+json"
	upload := func(pass, repo string) (int, string) {
		t.Helper()
		code, header, body := send(pass, http.MethodPost, "/v2/"+repo+"/blobs/uploads/", "", nil)
		if code != http.StatusAccepted {
			return code, body
		}
		code, _, body = send(pass, http.MethodPut, header.Get("Location")+"?digest="+url.QueryEscape(digest), "application/octet-stream", blob)
		return code, body
	}
	writeA := pass(tokenA, scopeOf("pa/app", "pull,push"))
	code, body = upload(writeA, "pa/app")
	want("push a layer", code, http.StatusCreated, body)
	code, _, body = send(writeA, http.MethodPut, "/v2/pa/app/manifests/v1", manifestType, manifest)
	want("push the manifest", code, http.StatusCreated, body)

	pullA := pass(readA, scopeOf("pa/app", "pull"))
	code, _, body = send(pullA, http.MethodGet, "/v2/pa/app/manifests/v1", "", nil)
	want("pull", code, http.StatusOK, body)
	code, body = upload(pullA, "pa/app")
	want("push with a pull pass", code, http.StatusUnauthorized, body)
	code, _, body = send(writeA, http.MethodDelete, "/v2/pa/app/manifests/v1", "", nil)
	want("delete", code, http.StatusUnauthorized, body)
	writeB := pass(tokenB, scopeOf("pb/app", "pull,push"))
	code, _, body = send(writeB, http.MethodGet, "/v2/pa/app/manifests/v1", "", nil)
	want("B reads A", code, http.StatusUnauthorized, body)
	code, body = upload(writeB, "pb/app")
	want("the control: B in its own project", code, http.StatusCreated, body)

	// The same key and rights: only the times and the registry's name differ.
	signed := func(host string, now time.Time) string {
		t.Helper()
		pass, _, err := registry.Sign(f.key, registry.Claims{Audience: host, Access: []registry.Access{{Type: "repository", Name: "pa/app", Actions: []string{"pull"}}}}, now, nil)
		if err != nil {
			t.Fatal(err)
		}
		return pass
	}
	for _, c := range []struct {
		what, host string
		now        time.Time
		want       int
	}{
		{"now", regHost, time.Now(), http.StatusOK},
		{"the portal's clock is 30 s ahead", regHost, time.Now().Add(30 * time.Second), http.StatusOK},
		{"a pass that is over", regHost, time.Now().Add(-registry.PassLifetime - time.Second), http.StatusUnauthorized},
		{"a pass for another registry", "other.example.org", time.Now(), http.StatusUnauthorized},
	} {
		code, _, body := send(signed(c.host, c.now), http.MethodGet, "/v2/pa/app/manifests/v1", "", nil)
		want(c.what, code, c.want, body)
	}
}
