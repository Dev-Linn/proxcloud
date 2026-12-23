package csigw

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The recipe of docs/managed-k8s.md that puts the gateway's new address in a cluster's Secret holds the only copy of the
// controller's config while it runs: a read that fails, or anything that is not that config, changes nothing, and the
// file with the credential is gone after every end.
func TestNewAddressRecipe(t *testing.T) {
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			if os.Getenv("CI") != "" {
				t.Fatal(err)
			}
			t.Skip(err)
		}
	}
	doc, err := os.ReadFile("../../../docs/managed-k8s.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(doc), "**When the gateway's address changes.**")
	_, rest, _ = strings.Cut(rest, "```sh\n")
	recipe, _, ok := strings.Cut(rest, "```\n")
	if !ok {
		t.Fatal("docs/managed-k8s.md has no recipe for a new address")
	}
	recipe = strings.NewReplacer("<projectId>", "p1", "<clusterId>", "pc-c-1", "<new address>", "192.0.2.9").Replace(recipe)

	secret := func(config string) string {
		b, _ := json.Marshal(map[string]any{"data": map[string]string{"config.yaml": base64.StdEncoding.EncodeToString([]byte(config))}})
		return string(b)
	}
	const config = `{"clusters":[{"region":"r1","token_id":"csi@proxcloud!pc-c-1","token_secret":"s3","url":"https://192.0.2.7:8444/api2/json"}],"features":{"provider":"capmox"}}`
	for name, tc := range map[string]struct {
		get, patchExit, calls string
	}{
		"good":             {secret(config), "0", "patch restart "},
		"read fails":       {"", "0", ""},
		"no config key":    {`{"data":{}}`, "0", ""},
		"empty config":     {secret(""), "0", ""},
		"cut short":        {secret(config)[:60], "0", ""},
		"no credential":    {secret(strings.Replace(config, `"s3"`, `""`, 1)), "0", ""},
		"another config":   {secret(`{"clusters":[{"url":"https://x","token_secret":"s"}]}`), "0", ""},
		"the patch failed": {secret(config), "1", "patch "},
	} {
		dir := t.TempDir()
		tmp := filepath.Join(dir, "tmp")
		if err := os.Mkdir(tmp, 0o700); err != nil {
			t.Fatal(err)
		}
		kubectl := `#!/bin/sh
case "$3" in
get) [ -n "$GET" ] || exit 1; printf %s "$GET" ;;
patch) printf 'patch ' >> "$DIR/calls"; for a; do case "$a" in "$TMPDIR"/*) cp "$a" "$DIR/patch" ;; esac; done; exit "$PATCH_EXIT" ;;
rollout) printf 'restart ' >> "$DIR/calls" ;;
esac
`
		if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(kubectl), 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", recipe)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "DIR="+dir, "TMPDIR="+tmp, "GET="+tc.get, "PATCH_EXIT="+tc.patchExit)
		out, err := cmd.CombinedOutput()
		calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
		if string(calls) != tc.calls || (err == nil) != (name == "good") {
			t.Errorf("%s: calls %q, %v: %s", name, calls, err, out)
		}
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Errorf("%s: the file with the credential is left", name)
		}
		if name != "good" {
			continue
		}
		var patch struct {
			StringData map[string]string `json:"stringData"`
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "patch"))
		if err := json.Unmarshal(raw, &patch); err != nil || patch.StringData["config.yaml"] != strings.Replace(config, "192.0.2.7", "192.0.2.9", 1) {
			t.Errorf("the patch: %s %v", raw, err)
		}
	}
}
