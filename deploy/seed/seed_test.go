package seed

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/mutex-solutions/proxcloud/pkg/auth"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Every embedded file is the file on disk and parses; the build fails first when one is missing.
func TestEmbeddedFilesParse(t *testing.T) {
	for name, raw := range map[string][]byte{
		"flavors.json": Flavors, "price-plan-seed.json": PricePlan,
		"platform-configuration.json": PlatformConfiguration, "billing-configuration.json": BillingConfiguration,
	} {
		disk, err := os.ReadFile(name)
		if err != nil || string(disk) != string(raw) {
			t.Errorf("%s: embedded bytes differ from the file (%v)", name, err)
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// seed-operator.py and the API write the same default quota.
func TestDefaultQuotaMatchesSeedOperator(t *testing.T) {
	src, err := os.ReadFile("seed-operator.py")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^DEFAULT_QUOTA = (\{.*\})$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("DEFAULT_QUOTA not found in seed-operator.py")
	}
	var py map[string]int
	if err := json.Unmarshal(m[1], &py); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(py, DefaultQuota) {
		t.Fatalf("seed-operator.py %v, seed.go %v", py, DefaultQuota)
	}
}

// seed-operator.py writes the rules of the per-minute types into a seeded site's plan: the sandbox and the function
// rules carry the price decided on 2026-11-28, and a type missing here is a type the site bills nothing for.
func TestSeedOperatorRuleTypes(t *testing.T) {
	src, err := os.ReadFile("seed-operator.py")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)\nRULE_TYPES = \{(.*?)\}`).FindSubmatch(src)
	if m == nil {
		t.Fatal("RULE_TYPES not found in seed-operator.py")
	}
	types := map[string]bool{}
	for _, q := range regexp.MustCompile(`"([a-z_]+)"`).FindAllSubmatch(m[1], -1) {
		types[string(q[1])] = true
	}
	for _, want := range []string{"sandbox", "sandbox_snapshot", "function", "registry"} {
		if !types[want] {
			t.Errorf("RULE_TYPES %v has no %q", types, want)
		}
	}
}

// seed-operator.py signs its calls with an Admin API key that the API's own SigV4 gate accepts, and a wrong secret is
// refused: the seed needs the password grant on no client (#593).
func TestSeedOperatorSignsWithAnAdminAPIKey(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("python3 is required in CI, or this test proves nothing")
		}
		t.Skip("python3 not installed")
	}
	a := auth.New(slog.New(slog.DiscardHandler))
	a.SetHmacLookup(func(_ context.Context, id string) (string, bool) { return "sksecret", id == "pkseed" })
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(a.Enforce(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+httpx.RC(r.Context()).SigV4KeyID+" "+string(body))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"data":{"id":"small"}}`)
	})))
	defer srv.Close()
	call := func(key string) (string, error) {
		cmd := exec.Command(py, "-I", "-c", `import importlib.util
spec = importlib.util.spec_from_file_location("seed", "seed-operator.py")
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
m.Admin(m.admin_key())("PUT", "/flavors/small", {"vcpus": 1})`)
		cmd.Env = append(os.Environ(), "PROXCLOUD_API="+srv.URL+"/api/v1", "PROXCLOUD_ADMIN_KEY="+key)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := call(`{"id": "pkseed", "secretKey": "sksecret"}`); err != nil {
		t.Fatalf("signed call refused: %v\n%s", err, out)
	}
	if out, err := call(`{"id": "pkseed", "secretKey": "skwrong"}`); err == nil || !strings.Contains(out, ": 401") {
		t.Fatalf("a wrong secret was not refused: %v\n%s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := `PUT /api/v1/admin/flavors/small pkseed {"vcpus": 1}`; len(seen) != 1 || seen[0] != want {
		t.Fatalf("the API saw %q, want only %q", seen, want)
	}
}
