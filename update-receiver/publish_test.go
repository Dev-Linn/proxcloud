package main

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const workflow = "mutex-solutions/pushed/.github/workflows/publish-update.yml@refs/heads/main"

// Publishing: the token GitHub signs for a job, made here with a key of the test.
var github, stranger = newKey(), newKey()

func newKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

type m = map[string]any

func part(v any) string {
	raw, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func rs256(key *rsa.PrivateKey) func(string) []byte {
	return func(data string) []byte {
		sum := sha256.Sum256([]byte(data))
		out, _ := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
		return out
	}
}

// job is a token with these claims and header fields changed; nil removes one.
func job(claims, header m, sign func(string) []byte) string {
	head := m{"alg": "RS256", "typ": "JWT", "kid": "k1"}
	body := m{"iss": issuer, "aud": audience, "nbf": T, "exp": T + 1, "repository_id": "42", "workflow_ref": workflow}
	maps.Copy(head, header)
	maps.Copy(body, claims)
	gone := func(_ string, v any) bool { return v == nil }
	maps.DeleteFunc(head, gone)
	maps.DeleteFunc(body, gone)
	data := part(head) + "." + part(body)
	return data + "." + base64.RawURLEncoding.EncodeToString(sign(data))
}

func good() string { return job(nil, nil, rs256(github)) }

func keyList(kid string) string {
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(github.E)).Bytes())
	return fmt.Sprintf(`{"keys":[{"kid":"k0","kty":"EC"},{"kid":%q,"kty":"RSA","alg":"RS256","use":"sig","n":%q,"e":%q}]}`,
		kid, base64.RawURLEncoding.EncodeToString(github.N.Bytes()), e)
}

// keys is GitHub's key address: the test sets what it does.
func (b *box) serveKeys(do http.HandlerFunc) *int {
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		do(w, r)
	}))
	b.t.Cleanup(server.Close)
	b.keysURL = server.URL
	return &asked
}

func publishing(t *testing.T) *box {
	b := setup(t)
	b.serveKeys(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, keyList("k1")) })
	return b
}

func (b *box) put(bearer, body string, app ...string) int {
	r := httptest.NewRequest("PUT", "/v1/"+append(app, "pushed")[0]+"/release", strings.NewReader(body))
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := b.send(r)
	if w.Body.Len() > 0 {
		b.t.Fatal("a refusal has a body")
	}
	return w.Code
}

const stored = "SELECT app, channel, version, notes, set_at FROM published"

func TestOnlyTheTokenOfTheAppsOwnWorkflowPublishes(t *testing.T) {
	b := publishing(t)
	pub, _ := x509.MarshalPKIXPublicKey(&github.PublicKey)
	hs := func(data string) []byte {
		h := hmac.New(sha256.New, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub}))
		h.Write([]byte(data))
		return h.Sum(nil)
	}
	claim := func(name string, value any) string { return job(m{name: value}, nil, rs256(github)) }
	head := func(name string, value any) string { return job(nil, m{name: value}, rs256(github)) }
	unsigned := good()[:strings.LastIndex(good(), ".")+1]
	for name, bearer := range map[string]string{
		"no token": "", "no token of this kind": "a.b.c", "no signature": unsigned, "a broken signature": unsigned + "AAAAA", "a part more": good() + ".x",
		"another audience": claim("aud", "https://github.com/mutex-solutions"), "a list of audiences": claim("aud", []string{audience}),
		"another issuer": claim("iss", "https://token.actions.example.org"),
		"expired":        claim("exp", T), "no expiry": claim("exp", nil), "not valid yet": claim("nbf", T+1), "no start": claim("nbf", nil),
		"another repository": claim("repository_id", "43"), "a repository id that is a number": claim("repository_id", 42),
		"another workflow": claim("workflow_ref", strings.Replace(workflow, "publish-update", "test", 1)),
		"another branch":   claim("workflow_ref", strings.Replace(workflow, "main", "dev", 1)), "a tag": claim("workflow_ref", strings.Replace(workflow, "heads", "tags", 1)),
		"a key GitHub does not have": head("kid", "k2"), "no key named": head("kid", nil), "a key of another type": head("kid", "k0"),
		"signed by a stranger": job(nil, nil, rs256(stranger)),
		"alg none":             head("alg", "none"), "alg none, not signed": job(nil, m{"alg": "none"}, func(string) []byte { return nil }),
		"alg HS256 with the public key": job(nil, m{"alg": "HS256"}, hs), "alg RS256 signed as HS256": job(nil, nil, hs),
		"the claims of another token": strings.Split(good(), ".")[0] + "." + strings.Split(claim("exp", T+9), ".")[1] + "." + strings.Split(good(), ".")[2],
	} {
		equal(t, name, b.put(bearer, `{"version":"1.4.0"}`), 401)
	}
	equal(t, "a good token of one app is worth nothing for another", b.put(good(), `{"version":"1.4.0"}`, "other"), 401)
	equal(t, "nothing stored", b.rows(stored), []string{})
	equal(t, "good", b.put(good(), `{"version":"1.4.0"}`), 204)
	equal(t, "stored", b.rows(stored), []string{fmt.Sprintf("pushed stable 1.4.0  %d", T)})
	equal(t, "an app that is counted publishes in the same way", b.put(good(), `{"version":"0.17.0"}`, "proxcloud"), 204)
}

func TestAPublishedVersionHasTheFourFieldsAndNoOther(t *testing.T) {
	b := publishing(t)
	for _, body := range []string{"", "null", "[]", "{", "1", `"1.4.0"`, "{}", `{"notes":"x"}`, `{"version":"v1.4.0"}`, `{"version":"1.4"}`, `{"version":"1.04.0"}`,
		`{"version":"1.4.0-rc.1"}`, `{"version":"1.4.0+b1"}`, `{"version":1}`, `{"version":null}`, `{"Version":"1.4.0"}`, `{"version":"1.4.0","notes":1}`,
		`{"version":"1.4.0","notes":null}`, `{"version":"1.4.0","rollback":"true"}`, `{"version":"1.4.0","min_version":"1.0.0"}`,
		`{"version":"1.4.0","url":"https://dl.example.org/pushed/1.4.0"}`, `{"version":"1.4.0"}{}`, "{\"version\":\"1.4.0\",\"notes\":\"\xff\"}",
		`{"version":"1.4.0","channel":"nightly"}`, `{"version":"1.4.0","channel":""}`, `{"version":"1.4.0-x y","channel":"beta"}`} {
		equal(t, body, b.put(good(), body), 400)
	}
	// 4096 bytes, not letters, of the request and of the answer that is made of it.
	answer := len(`{"version":"1.4.0","url":"https://dl.example.org/pushed/1.4.0","notes":""}`)
	notes := func(n int) string { return `{"version":"1.4.0","notes":"` + strings.Repeat("n", n) + `"}` }
	equal(t, "answer too long", b.put(good(), notes(4097-answer)), 400)
	equal(t, "letters of two bytes", b.put(good(), `{"version":"1.4.0","notes":"`+strings.Repeat("é", 2030)+`"}`), 400)
	equal(t, "request too long", b.put(good(), `{"version":"1.4.0"}`+strings.Repeat(" ", 4096)), 400)
	equal(t, "nothing stored", b.rows(stored), []string{})
	equal(t, "just right", b.put(good(), notes(4096-answer)), 204)
	equal(t, "size", b.get("/v1/pushed/latest").Body.Len(), 4096)
	equal(t, "signs stay as they are", b.put(good(), `{"version":"1.4.0","notes":"a < b & c"}`), 204)
	equal(t, "answer", b.get("/v1/pushed/latest").Body.String(), `{"version":"1.4.0","url":"https://dl.example.org/pushed/1.4.0","notes":"a < b & c"}`)
}

func TestALowerVersionNeedsRollbackAndEachChannelStandsAlone(t *testing.T) {
	b := publishing(t)
	put := func(body string) string {
		return fmt.Sprint(b.put(good(), body), " ", b.one("SELECT channel, version, notes FROM published ORDER BY channel DESC"))
	}
	for _, c := range [][2]string{
		{`{"version":"1.4.0"}`, "204 stable 1.4.0 "}, {`{"version":"1.3.9"}`, "409 stable 1.4.0 "}, {`{"version":"1.3.9","rollback":false}`, "409 stable 1.4.0 "},
		{`{"version":"1.4.0","notes":"again"}`, "204 stable 1.4.0 again"}, {`{"version":"1.10.0"}`, "204 stable 1.10.0 "},
		{`{"version":"1.4.0","rollback":true}`, "204 stable 1.4.0 "},
		{`{"version":"2.0.0-beta.2","channel":"beta"}`, "204 stable 1.4.0 |beta 2.0.0-beta.2 "}, {`{"version":"2.0.0-beta.1","channel":"beta"}`, "409 stable 1.4.0 |beta 2.0.0-beta.2 "},
		{`{"version":"2.0.0-beta.10","channel":"beta"}`, "204 stable 1.4.0 |beta 2.0.0-beta.10 "}, {`{"version":"2.0.0","channel":"beta"}`, "204 stable 1.4.0 |beta 2.0.0 "},
		{`{"version":"1.4.1","channel":"stable"}`, "204 stable 1.4.1 |beta 2.0.0 "},
	} {
		equal(t, c[0], put(c[0]), c[1])
	}
	equal(t, "beta", b.get("/v1/pushed/latest?channel=beta").Body.String(), `{"version":"2.0.0","url":"https://dl.example.org/pushed/2.0.0"}`)
	equal(t, "no such channel", b.get("/v1/pushed/latest?channel=nightly").Code, 400)
	// Many at once: the highest one stays, in the file and in memory.
	var wait sync.WaitGroup
	for n := range 20 {
		wait.Go(func() { b.put(good(), fmt.Sprintf(`{"version":"3.0.%d"}`, (n*7)%20)) })
	}
	wait.Wait()
	equal(t, "highest", []any{b.one("SELECT version FROM published WHERE channel = 'stable'"), strings.Contains(b.get("/v1/pushed/latest").Body.String(), `"3.0.19"`)}, []any{"3.0.19", true})
}

func TestGitHubsKeysAreAskedForOnceInTenMinutesAndNeverForAStranger(t *testing.T) {
	b := setup(t)
	kid := "k1"
	asked := b.serveKeys(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, keyList(kid)) })
	for _, bearer := range []string{"", job(m{"repository_id": "43"}, nil, rs256(github)), job(m{"exp": T}, nil, rs256(github)), job(nil, m{"alg": "none"}, rs256(github))} {
		equal(t, "stranger", b.put(bearer, `{"version":"1.4.0"}`), 401)
	}
	equal(t, "asked", *asked, 0)
	for range 3 {
		equal(t, "unknown key", b.put(job(nil, m{"kid": "k9"}, rs256(github)), `{"version":"1.4.0"}`), 401)
	}
	long := func(kid string) string { return job(m{"exp": T + 700}, m{"kid": kid}, rs256(github)) }
	b.clock(T + 599)
	equal(t, "kept", []int{b.put(long("k1"), `{"version":"1.4.0"}`), *asked}, []int{204, 1})
	// GitHub changed its keys: the old one is refused, the new one works.
	kid = "k2"
	b.clock(T + 600)
	equal(t, "old key", b.put(long("k1"), `{"version":"1.4.0"}`), 401)
	equal(t, "new key", []int{b.put(long("k2"), `{"version":"1.4.0"}`), *asked}, []int{204, 2})
}

func TestWithoutAGoodKeyListNothingIsPublished(t *testing.T) {
	b := setup(t)
	var do http.HandlerFunc
	asked := b.serveKeys(func(w http.ResponseWriter, r *http.Request) { do(w, r) })
	at := T
	next := func() string { at += 10; b.clock(at); return job(m{"exp": T + 9999}, nil, rs256(github)) }
	say := func(status int, text string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status); fmt.Fprint(w, text) }
	}
	for name, failure := range map[string]http.HandlerFunc{
		"500 with a list": say(500, keyList("k1")), "no JSON": say(200, "<html>"), "no list": say(200, "{}"), "an empty list": say(200, `{"keys":[]}`),
		"no RSA key": say(200, `{"keys":[{"kid":"k1","kty":"EC"}]}`), "another address": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/x", 302) },
	} {
		do = failure
		equal(t, name, b.put(next(), `{"version":"1.4.0"}`), 503)
	}
	// After a failure the next request waits ten seconds before it asks again.
	before := *asked
	do = say(200, keyList("k1"))
	equal(t, "too early", []int{b.put(job(m{"exp": T + 9999}, nil, rs256(github)), `{"version":"1.4.0"}`), *asked}, []int{503, before})
	equal(t, "nothing stored", b.rows(stored), []string{})
	equal(t, "then it works", b.put(next(), `{"version":"1.4.0"}`), 204)
	// The list is ten minutes old, and GitHub does not answer: the old list is not good for longer.
	at += 600
	hold := make(chan struct{})
	do = func(http.ResponseWriter, *http.Request) { <-hold }
	start := time.Now()
	equal(t, "too slow", b.put(next(), `{"version":"1.5.0"}`), 503)
	if took := time.Since(start); took < 4*time.Second || took > 8*time.Second {
		t.Fatalf("waited %s", took)
	}
	close(hold)
	equal(t, "kept", b.one("SELECT version FROM published"), "1.4.0")
}

func TestAPublishedVersionIsWhatLatestAndCheckAnswerAlsoAfterARestart(t *testing.T) {
	b := publishing(t)
	equal(t, "before", b.get("/v1/proxcloud/latest").Code, 204)
	equal(t, "put", b.put(good(), `{"version":"0.17.1"}`, "proxcloud"), 204)
	b.db.Close()
	b = setupWith(t, twoApps, b.path, T)
	before := b.one("SELECT total_changes()")
	want := `{"version":"0.17.1","url":"https://github.com/mutex-solutions/proxcloud/releases/tag/v0.17.1"}`
	for _, path := range []string{"/v1/proxcloud/latest", "/v1/proxcloud/latest?run=1"} {
		w := b.get(path)
		equal(t, path, []any{w.Code, w.Header().Get("Cache-Control"), w.Header().Get("Content-Type"), w.Body.String()}, []any{200, "public, max-age=300", "application/json", want})
	}
	equal(t, "latest writes nothing", b.one("SELECT total_changes()"), before)
	w := b.send(ask{}.request())
	equal(t, "check", []any{w.Code, w.Header().Get("Cache-Control"), w.Body.String()}, []any{200, "no-store", want})
	equal(t, "metric", b.metric(`published_info{app="proxcloud",channel="stable",version="0.17.1"}`), "1")
	b.db.Close()
	equal(t, "no database: latest answers, release does not", []int{b.get("/v1/proxcloud/latest").Code, publishClosed(b)}, []int{200, 503})
}

func publishClosed(b *box) int {
	b.serveKeys(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, keyList("k1")) })
	return b.put(good(), `{"version":"0.17.2"}`, "proxcloud")
}

func status(b *box, path string) int {
	w := httptest.NewRecorder()
	b.internal().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w.Code
}
