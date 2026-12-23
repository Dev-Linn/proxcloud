package updatecheck

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/version"
)

// testKey stands for the key of a release.
func testKey() []byte { return bytes.Repeat([]byte{0xc1}, sha256.Size) }

// The worked examples of the request. The code of the update service is not in this repository; its tests hold the first
// example too, which keeps the two sides together. test_update_check_key.py derives the same keys.
func TestRequest(t *testing.T) {
	raw, err := os.ReadFile("testdata/request.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Master  string
		Vectors []struct {
			Version, Method, Key, Message, Request string
			Headers                                map[string]string
		}
	}
	if err := json.Unmarshal(raw, &file); err != nil || len(file.Vectors) == 0 {
		t.Fatalf("%d vectors, %v", len(file.Vectors), err)
	}
	for _, v := range file.Vectors {
		m := hmac.New(sha256.New, []byte(file.Master))
		m.Write([]byte(v.Version))
		key := m.Sum(nil)
		if hex.EncodeToString(key) != v.Key {
			t.Errorf("%s: key %x", v.Version, key)
		}
		part := strings.Split(v.Message, ":") // the id, the time, the random number
		at, err := strconv.ParseInt(part[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		c := &Checker{Key: func() []byte { return key }, Version: v.Version, Method: v.Method, Endpoint: endpoint}
		if got := "GET " + c.url(); got != v.Request {
			t.Errorf("%s: %s", v.Version, got)
		}
		if got := c.headers(part[0], time.Unix(at, 0), part[2]); !maps.Equal(got, v.Headers) {
			t.Errorf("%s: headers %v, want %v", v.Version, got, v.Headers)
		}
	}
}

func TestTokenAndNonce(t *testing.T) {
	// Without a key there is no token to show.
	c := &Checker{}
	if got := c.headers("x", time.Now(), nonce())["X-Request-Token"]; !strings.HasPrefix(got, "none: ") {
		t.Errorf("a build without a key shows the token %q", got)
	}
	if a, b := nonce(), nonce(); a == b || len(a) != 64 {
		t.Errorf("nonces %s %s", a, b)
	}
}

func TestAnswers(t *testing.T) {
	const good = `{"version":"0.17.0","url":"https://github.com/mutex-solutions/proxcloud/releases/tag/v0.17.0"}`
	pad := func(n int) string { return good + strings.Repeat(" ", n-len(good)) }
	for name, a := range map[string]struct {
		status               int
		body, result, latest string
	}{
		"a release":                  {200, good, "ok", "0.17.0"},
		"4096 bytes":                 {200, pad(4096), "ok", "0.17.0"},
		"4097 bytes":                 {200, pad(4097), "bad_answer", ""},
		"no JSON":                    {200, "<html>", "bad_answer", ""},
		"empty":                      {200, "", "bad_answer", ""},
		"a release candidate":        {200, strings.ReplaceAll(good, "0.17.0", "0.17.0-rc.1"), "bad_answer", ""},
		"markup as a version":        {200, strings.ReplaceAll(good, "0.17.0", "0.17.0<b>"), "bad_answer", ""},
		"a leading zero":             {200, strings.ReplaceAll(good, "0.17.0", "0.017.0"), "bad_answer", ""},
		"another host":               {200, strings.Replace(good, "github.com", "github.example", 1), "bad_answer", ""},
		"the URL of another version": {200, strings.Replace(good, `"0.17.0"`, `"0.18.0"`, 1), "bad_answer", ""},
		"not known yet":              {204, "", "ok", ""},
		"refused":                    {401, "", "http_401", ""},
		"an error with a good body":  {500, good, "http_500", ""},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(a.status)
				_, _ = w.Write([]byte(a.body))
			}))
			defer srv.Close()
			c := &Checker{Key: testKey, Method: "helm", Endpoint: srv.URL + "/v1/proxcloud/check"}
			if result, latest := c.ask(context.Background(), "id"); result != a.result || latest != a.latest {
				t.Errorf("%q %q, want %q %q", result, latest, a.result, a.latest)
			}
		})
	}
	c := &Checker{Key: testKey, Endpoint: "http://127.0.0.1:1/v1/proxcloud/check"}
	if result, _ := c.ask(context.Background(), "id"); result != "unreachable" {
		t.Errorf("nobody listens: %q", result)
	}
}

// A redirect would take the id to another host, with a Referer.
func TestNoRedirectAndTheProxyOfTheProcess(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the redirect was followed") }))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer srv.Close()
	c := &Checker{Key: testKey, Endpoint: srv.URL}
	if result, _ := c.ask(context.Background(), "id"); result != "http_302" {
		t.Errorf("result %q", result)
	}
	if tr := client.Transport.(*http.Transport); tr.Proxy == nil {
		t.Error("the client ignores HTTPS_PROXY")
	}
	if client.Jar != nil || client.Timeout != 10*time.Second {
		t.Errorf("jar %v, timeout %s", client.Jar, client.Timeout)
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct{ latest, current, want string }{
		{"0.17.1", "0.17.0", "0.17.1"},
		{"0.17.0", "0.17.0-rc.2", "0.17.0"},
		{"0.17.0", "0.17.0-dev+60c9891", "0.17.0"},
		{"0.10.0", "0.9.0", "0.10.0"},
		{"0.17.0", "0.17.0", ""},
		{"0.16.4", "0.17.0-rc.1", ""},
		{"0.16.4", "0.17.0", ""},
		{"", "0.17.0", ""},
	} {
		if got := newer(c.latest, c.current); got != c.want {
			t.Errorf("newer(%q, %q) = %q, want %q", c.latest, c.current, got, c.want)
		}
	}
}

// The check of a built image searches the binary for this address. With another one, only the build of a release tag fails.
func TestTheImageCheckSearchesForTheEndpoint(t *testing.T) {
	script, err := os.ReadFile("../../.github/scripts/update_check_key.py")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), `"the binary": b"`+endpoint+`"`) {
		t.Errorf("CONTROLS in update_check_key.py does not hold %s", endpoint)
	}
}

// docker.yml reads these lines (.github/scripts/update_check_key.py).
func TestDescribe(t *testing.T) {
	defer func(k func() []byte) { signingKey = k }(signingKey)
	for _, c := range []struct {
		key  func() []byte
		want string
	}{{nil, "absent"}, {testKey, "present"}} {
		signingKey = c.key
		var out bytes.Buffer
		Describe(&out)
		lines := strings.Split(out.String(), "\n")
		if len(lines) != 11 || lines[0] != "version: "+version.String() || lines[1] != "signing key: "+c.want ||
			lines[2] != "request: GET https://updates.mutex.solutions/v1/proxcloud/check?method=unknown" ||
			!strings.Contains(out.String(), "\nX-Client-Session: 00000000-0000-0000-0000-000000000000\n") {
			t.Errorf("%q", out.String())
		}
		if strings.Contains(out.String(), hex.EncodeToString(testKey())) {
			t.Error("the key is printed")
		}
	}
}
