package main

import (
	"os"
	"strings"
	"testing"
)

func TestTheConfigurationOfTheReadmeLoads(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, block, _ := strings.Cut(string(readme), "```yaml\napps:\n")
	block, _, _ = strings.Cut(block, "```")
	set, err := load([]byte("apps:\n"+block), env)
	if err != nil {
		t.Fatal(err)
	}
	a := set.apps["proxcloud"]
	// ProxCloud takes exactly this address (internal/updatecheck/updatecheck.go).
	equal(t, "answer", string(a.answer(release{version: "0.17.0"})),
		`{"version":"0.17.0","url":"https://github.com/mutex-solutions/proxcloud/releases/tag/v0.17.0"}`)
	equal(t, "methods", a.Count.Dimensions["method"], []string{"compose", "helm", "unknown"})
}

func TestAWrongConfigurationStopsTheStartAndShowsNoValue(t *testing.T) {
	const good = `apps:
  one:
    url: https://dl.example.org/{version}
    channels: [stable]
    publish: {repository_id: "42", workflow_ref: w}
    count:
      dimensions: {method: [helm]}
      blocked_versions: []
      jumps: []
      posthog: false
`
	if _, err := load([]byte(good), func(string) string { return "x" }); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ old, new, says string }{
		{"  one:", "  One_SECRET:", "app id"},
		{"  one:", "  o:", "app id"},
		{"posthog: false", "posthog: SECRET", "line 10"},
		{"posthog: false", "SECRET: false", "field SECRET not found"}, // the name of a field, no value
		{"https://dl", "http://dl", "apps.one.url"},
		{"https://dl.example.org/", "https://user:SECRET@dl.example.org/", "apps.one.url"},
		{"{version}", "SECRET", "apps.one.url"},
		{"{version}", "{version}/{version}", "apps.one.url"},
		{"/{version}", "/?v={version}", "apps.one.url"},
		{"/{version}", "/#{version}", "apps.one.url"},
		{"dl.example.org/{version}", "{version}.example.org/", "apps.one.url"},
		{"[stable]", "[beta]", "apps.one.channels"},
		{"[stable]", "[stable, stable]", "apps.one.channels"},
		{"[stable]", "[stable, SECRET]", "apps.one.channels"},
		{"[stable]", "[stable, aa, bb, cc, dd, ee]", "apps.one.channels"},
		{`"42"`, `"SECRET"`, "apps.one.publish.repository_id"},
		{"workflow_ref: w", "workflow_ref: ''", "apps.one.publish.workflow_ref"},
		{"method: [helm]", "version: [helm]", "apps.one.count.dimensions"},
		{"method: [helm]", "Method: [helm]", "apps.one.count.dimensions"},
		{"method: [helm]", "method: []", "apps.one.count.dimensions.method"},
		{"method: [helm]", "method: [helm, helm]", "apps.one.count.dimensions.method"},
		{"method: [helm]", "method: [SECRET]", "apps.one.count.dimensions.method"},
		{"method: [helm]", "aa: [x], bb: [x], cc: [x], dd: [x], ee: [x]", "apps.one.count.dimensions"},
		{"blocked_versions: []", "blocked_versions: [vSECRET]", "apps.one.count.blocked_versions"},
		{"jumps: []", "jumps: [{day: SECRET, version: 1.0.0, count: true}]", "apps.one.count.jumps"},
		{"jumps: []", "jumps: [{day: 2027-01-05, version: 1.0.0}]", "apps.one.count.jumps"},
		{good, "", "configuration"},
		{good, "apps: {}", "apps"},
		{good, "apps: {one: null}", "apps.one"},
	} {
		if !strings.Contains(good, c.old) {
			t.Fatalf("%q is gone", c.old)
		}
		_, err := load([]byte(strings.Replace(good, c.old, c.new, 1)), func(string) string { return "x" })
		if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "\n") ||
			strings.Contains(strings.Replace(err.Error(), "field SECRET", "", 1), "SECRET") {
			t.Errorf("%q: %v", c.new, err)
		}
	}
}

func TestAMissingOrRepeatedSecretStopsTheStart(t *testing.T) {
	for _, c := range []struct{ name, value, says string }{
		{"MASTER_OTHER", "", "MASTER_OTHER"}, {"MASTER_OTHER", " \n", "MASTER_OTHER"}, {"MASTER_OTHER", master + "\n", "MASTER_OTHER and MASTER_PROXCLOUD are equal"},
		{"ID_SECRET", "", "ID_SECRET"}, {"POSTHOG_KEY", "", "POSTHOG_KEY"},
	} {
		_, err := load([]byte(twoApps), func(name string) string {
			if name == c.name {
				return c.value
			}
			return env(name)
		})
		if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), master) {
			t.Errorf("%s=%q: %v", c.name, c.value, err)
		}
	}
	// An app that is not counted needs none.
	if _, err := load([]byte("apps: {one: {url: 'https://a.example/{version}', publish: {repository_id: 1, workflow_ref: w}}}"), func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
}

func TestWhatIsAVersion(t *testing.T) {
	for v, want := range map[string]bool{"0.17.0": true, "0.17.0-rc.1": true, "0.17.0-dev": true, "1.2.3-beta.10": true, "9999.0.0": true,
		"": false, "v0.17.0": false, "0.17": false, "0.17.0+b1": false, "0.17.0-dev+8b26e08": false, "0.017.0": false, "0.17.0-rc.01": false,
		"0.17.10000": false, "0.17.0-": false, "0.17.0 portal.example.org": false, "0.17.0\n": false, "0.17.0-" + strings.Repeat("a", 57): true,
		"0.17.0-" + strings.Repeat("a", 58): false} {
		equal(t, v, isVersion(v), want)
	}
	for _, pair := range [][2]string{{"1.9.0", "1.10.0"}, {"1.0.0-beta.2", "1.0.0-beta.10"}, {"1.0.0-rc.1", "1.0.0"}} {
		equal(t, pair[0], []bool{below(pair[0], pair[1]), below(pair[1], pair[0])}, []bool{true, false})
	}
}
