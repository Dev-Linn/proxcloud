package registry

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// What a login gets of the scopes a client asks for, one line each: "name:actions" of the pass, or the refusal.
func TestGrant(t *testing.T) {
	const a = "aaaaaaaaaaaaaaaaaaaaaaaa"
	const b = "bbbbbbbbbbbbbbbbbbbbbbbb"
	push := Login{Project: a}
	pull := Login{Project: a, NoPush: RefusedPush}
	build := Login{Project: a, Repository: a + "/functions/fn-1"}
	for _, c := range []struct {
		name    string
		login   Login
		scopes  []string
		want    string
		refused string
	}{
		{"docker login", pull, nil, "", ""},
		{"push", push, []string{"repository:" + a + "/app:push,pull"}, a + "/app:pull,push", ""},
		{"a name of several parts", push, []string{"repository:" + a + "/team/app:pull"}, a + "/team/app:pull", ""},
		{"pull token pulls", pull, []string{"repository:" + a + "/app:pull"}, a + "/app:pull", ""},
		{"pull token pushes", pull, []string{"repository:" + a + "/app:pull,push"}, "", RefusedPush},
		{"another project", push, []string{"repository:" + b + "/app:pull"}, "", refusedRepository},
		{"push to another project", push, []string{"repository:" + b + "/app:pull,push"}, "", refusedRepository},
		{"a project id that only begins the same", push, []string{"repository:" + a + "a/app:pull"}, "", refusedRepository},
		{"the project itself", push, []string{"repository:" + a + ":pull"}, "", refusedRepository},
		{"no project", push, []string{"repository:app:pull"}, "", refusedRepository},
		{"wildcard", push, []string{"repository:**:pull"}, "", refusedRepository},
		{"wildcard in the project", push, []string{"repository:" + a + "/**:pull"}, "", refusedRepository},
		{"out of the project", push, []string{"repository:" + a + "/../" + b + "/app:pull"}, "", refusedRepository},
		{"every name", push, []string{"repository::pull"}, "", refusedRepository},
		{"the catalog", push, []string{"registry:catalog:*"}, "", refusedRepository},
		{"not a scope", push, []string{"x"}, "", refusedRepository},
		{"delete", push, []string{"repository:" + a + "/app:delete"}, "", refusedAction},
		{"delete beside a push", push, []string{"repository:" + a + "/app:pull,push,delete"}, a + "/app:pull,push", ""},
		{"every action", push, []string{"repository:" + a + "/app:*"}, "", refusedAction},
		{"mount from another project", push, []string{"repository:" + a + "/app:pull,push", "repository:" + b + "/app:pull"}, a + "/app:pull,push", ""},
		{"the same, the other way round", push, []string{"repository:" + b + "/app:pull", "repository:" + a + "/app:pull,push"}, a + "/app:pull,push", ""},
		{"a granted pull does not hide a refused push", push, []string{"repository:" + a + "/app:pull", "repository:" + b + "/app:push"}, "", refusedRepository},
		{"two of its own", pull, []string{"repository:" + a + "/x:pull", "repository:" + a + "/y:pull"}, a + "/x:pull " + a + "/y:pull", ""},
		{"functions, pull", push, []string{"repository:" + a + "/functions/fn-1:pull"}, a + "/functions/fn-1:pull", ""},
		{"functions, push", push, []string{"repository:" + a + "/functions/fn-1:pull,push"}, "", refusedFunctions},
		{"functions itself, push", push, []string{"repository:" + a + "/functions:pull,push"}, "", refusedFunctions},
		{"a name that only begins the same", push, []string{"repository:" + a + "/functions-x:push"}, a + "/functions-x:push", ""},
		{"a build", build, []string{"repository:" + a + "/functions/fn-1:pull,push"}, a + "/functions/fn-1:pull,push", ""},
		{"a build elsewhere", build, []string{"repository:" + a + "/functions/fn-2:pull,push"}, "", refusedRepository},
		{"a build reads elsewhere", build, []string{"repository:" + a + "/app:pull"}, "", refusedRepository},
		{"a login without a project", Login{}, []string{"repository:/app:pull"}, "", refusedRepository},
		{"a name too long", push, []string{"repository:" + a + "/" + strings.Repeat("x", 231) + ":pull"}, "", refusedRepository},
	} {
		access, refused := c.login.Grant(c.scopes)
		got := ""
		for _, x := range access {
			if x.Type != "repository" {
				t.Errorf("%s: type %q", c.name, x.Type)
			}
			got += " " + x.Name + ":" + strings.Join(x.Actions, ",")
		}
		if got = strings.TrimSpace(got); got != c.want || refused != c.refused {
			t.Errorf("%s: %q refused %q, want %q refused %q", c.name, got, refused, c.want, c.refused)
		}
	}
}

// A pass verifies with the public key, says what was granted, ends in 5 minutes or with its login, and is dated back
// so that a registry whose clock is behind takes it.
func TestSign(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	soon, late := now.Add(90*time.Second), now.Add(time.Hour)
	fraction := soon.Add(900 * time.Millisecond)
	for _, c := range []struct {
		notAfter *time.Time
		ends     time.Time
	}{{nil, now.Add(5 * time.Minute)}, {&late, now.Add(5 * time.Minute)}, {&soon, soon}, {&fraction, soon}} {
		pass, ends, err := Sign(key, Claims{Issuer: "x", Audience: "registry.example.org", Portal: PortalClaim{Project: "p", QuotaBytes: 5}}, now, c.notAfter)
		if err != nil || !ends.Equal(c.ends) {
			t.Fatalf("ends %s, want %s (%v)", ends, c.ends, err)
		}
		part := strings.Split(pass, ".")
		sig, _ := base64.RawURLEncoding.DecodeString(part[2])
		if len(part) != 3 || !ed25519.Verify(pub, []byte(part[0]+"."+part[1]), sig) {
			t.Fatal("the signature does not verify")
		}
		body, _ := base64.RawURLEncoding.DecodeString(part[1])
		want := fmt.Sprintf(`{"iss":"proxcloud","sub":"","aud":"registry.example.org","iat":%d,"exp":%d,"access":[],"proxcloud":{"project":"p","kind":"","quotaBytes":5}}`,
			now.Add(-time.Minute).Unix(), c.ends.Unix())
		if string(body) != want || !json.Valid(body) {
			t.Fatalf("claims\n%s\nwant\n%s", body, want)
		}
	}
}
