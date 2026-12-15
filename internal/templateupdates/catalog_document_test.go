package templateupdates

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
)

// Synthetic, unsigned schema fixture encoded and checked with images/vm_catalog.py.
func catalogFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/catalog-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCatalogProducerDocument(t *testing.T) {
	doc, err := parseCatalogDocument(catalogFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if doc.Serial != "20261211093000" || doc.Commit != strings.Repeat("d", 40) || len(doc.Entries) != 3 || len(doc.Withdrawn) != 1 {
		t.Fatal("wrong document")
	}
	// vm_catalog.trust_hash over these entries, including explicit JSON nulls.
	want := []string{
		"a86bcebfea3c66147d276494600b875ed05560bdaffce6372de7fff223589df4",
		"80769ed22d0a9a90798b17d169da4d1090558803c01e9aeadefb524767d70c01",
		"7c77abdc31a79a8805f4cb22941a27491db997f51d1a35970915fcb0f3f62c48",
	}
	for i, e := range doc.Entries {
		if e.TrustHash != want[i] || e.unsupportedReason(PortalVersion) != "" || e.unsupportedReason("0.15.1") != "needs_portal" {
			t.Errorf("entry %s: hash %s, reason %q", e.Package, e.TrustHash, e.unsupportedReason(PortalVersion))
		}
	}
	if !doc.Entries[0].Rolling || doc.Entries[0].Release.BuildID != "rolling" || doc.Entries[1].Deprecated == nil || doc.Entries[1].Deprecated.Since != "2026-11-16" || doc.Entries[2].Images[0].KubernetesVersion != "1.36.6" {
		t.Fatal("missing entry details")
	}
}

func TestCatalogPortalMinimum(t *testing.T) {
	for _, c := range []struct {
		portal, minimum string
		want            bool
	}{
		{"0.15.2", "0.15.2", true},
		{"0.15.2-rc.1", "0.15.2", true},
		{"v0.15.2-rc.2+lab", "0.15.2", true},
		{"0.15.2-dev", "0.15.2", true},
		{"0.15.1", "0.15.2", false},
		{"0.15.1-rc.9", "0.15.2", false},
		{"0.15.10", "0.15.9", true},
		{"0.16.0-dev", "0.15.2", true},
		{"1.0.0", "0.99.0", true},
		{"0.15.2-", "0.15.2", false},
		{"00.15.2", "0.15.2", false},
		{"0.15.2", "0.15.2-rc.1", false},
		{"0.15.2", "v0.15.2", false},
		{"0.15.2", "0.15", false},
	} {
		if got := portalMeetsMinimum(c.portal, c.minimum); got != c.want {
			t.Errorf("%s >= %s: %t", c.portal, c.minimum, got)
		}
	}
}

func TestCatalogClosedSchema(t *testing.T) {
	raw := catalogFixture(t)
	for name, change := range map[string][2]string{
		"schema":               {`"schema": 1`, `"schema": 2`},
		"float schema":         {`"schema": 1`, `"schema": 1.0`},
		"unknown root":         {`"schema": 1`, `"schema": 1,"other":1`},
		"unknown nested":       {`"id": "debian"`, `"id": "debian", "alias": "d"`},
		"duplicate":            {`"vcpu": 2`, `"vcpu": 2,"vcpu":2`},
		"missing nullable":     {`"deprecated": null,`, ``},
		"wrong date":           {`20261211093000`, `20260230093000`},
		"timestamp mismatch":   {`09:30:00Z`, `09:30:01Z`},
		"repository":           {`"repository": "mutex-solutions/proxcloud"`, `"repository": "other"`},
		"bad run":              {`runs/456`, `runs/0`},
		"bad commit":           {strings.Repeat("d", 40), "short"},
		"markup":               {`"CachyOS"`, `"<b>CachyOS</b>"`},
		"long name":            {`"CachyOS"`, `"` + strings.Repeat("x", 49) + `"`},
		"slug":                 {`"slug": "cachyos"`, `"slug": "debian-14"`},
		"desktop":              {`"variant": "desktop"`, `"variant": "server"`},
		"release id":           {`"id": "debian"`, `"id": "Debian"`},
		"version type":         {`"version_id": null`, `"version_id": 0`},
		"rolling type":         {`"rolling": true`, `"rolling": 1`},
		"minimum leading zero": {`0.15.2`, `00.15.2`},
		"minimum suffix":       {`0.15.2`, `0.15.2-rc.1`},
		"minimum short":        {`0.15.2`, `0.15`},
		"vcpu cap":             {`"vcpu": 2`, `"vcpu": 9`},
		"boolean cpu":          {`"vcpu": 2`, `"vcpu": true`},
		"float memory":         {`"memory_mib": 2048`, `"memory_mib": 2048.0`},
		"memory cap":           {`2048`, `16385`},
		"disk minimum":         {`"disk_gib": 5`, `"disk_gib": 6`},
		"stability":            {`"preview"`, `"beta"`},
		"bad deprecation":      {`"since": "2026-11-16"`, `"since": "2026-02-30"`},
		"reason":               {`Example only`, `<example>`},
		"replacement":          {`"replacement": null`, `"replacement": "debian-13"`},
		"missing images":       {`"images": []`, `"images": null`},
		"wrong tag":            {`cachyos-os-`, `debian-14-os-`},
		"bad digest":           {`sha256:111`, `sha256:ZZZ`},
		"disk hash":            {strings.Repeat("5", 64), "x"},
		"invalid size":         {`"disk_bytes": 1024`, `"disk_bytes": 8589934592`},
		"float size":           {`1024`, `1.024e3`},
		"kubernetes version":   {`"kubernetes_version": "1.36.6",`, ``},
		"native version":       {`"disk_bytes": 1024`, `"disk_bytes": 1024,"kubernetes_version":"1.36.6"`},
		"advisory host":        {`https://github.com/mutex-solutions/proxcloud/blob`, `https://example.org/blob`},
		"advisory path":        {`/blob/main/`, `/../other/`},
	} {
		t.Run(name, func(t *testing.T) {
			b := bytes.Replace(raw, []byte(change[0]), []byte(change[1]), 1)
			if bytes.Equal(raw, b) {
				t.Fatal("test fixture did not change")
			}
			if _, err := parseCatalogDocument(b); err == nil {
				t.Fatal("unexpected acceptance")
			}
		})
	}
	for _, b := range [][]byte{nil, append(bytes.Clone(raw), '1'), bytes.Repeat([]byte(" "), maxCatalogBytes+1), []byte(`[]`)} {
		if _, err := parseCatalogDocument(b); err == nil {
			t.Fatal("expected invalid document")
		}
	}
}

func TestCatalogEntrySupportAndTrust(t *testing.T) {
	raw := catalogFixture(t)
	initial, err := parseCatalogDocument(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		key     string
		value   any
		reason  string
		changed bool
	}{
		{"family", "other", "unknown_family", true},
		{"family", "debian", "slug_not_in_family", true},
		{"default_user", "other", "default_user_mismatch", true},
		{"rolling", false, "rolling_mismatch", true},
		{"os_release", map[string]any{"id": "other", "version_id": nil, "build_id": "rolling"}, "os_release_mismatch", true},
		{"min_resources", map[string]any{"vcpu": 4, "memory_mib": 4096, "disk_gib": 5}, "", true},
		{"display_name", "New display name", "", false},
		{"stability", "stable", "", false},
		{"min_portal", "1.0.0", "needs_portal", false},
		{"images", []any{}, "", false},
		{"deprecated", map[string]any{"since": "2026-12-01", "reason": "Example only", "replacement": nil}, "", false},
	} {
		t.Run(c.key, func(t *testing.T) {
			b := mutate(t, raw, func(m map[string]any) { m["entries"].([]any)[0].(map[string]any)[c.key] = c.value })
			doc, err := parseCatalogDocument(b)
			if err != nil {
				t.Fatal(err)
			}
			e := doc.Entries[0]
			if got := e.unsupportedReason("0.15.2-dev"); got != c.reason {
				t.Fatalf("reason %q, want %q", got, c.reason)
			}
			if (e.TrustHash != initial.Entries[0].TrustHash) != c.changed {
				t.Fatal("unexpected trust hash change")
			}
			if doc.Entries[1].unsupportedReason("0.15.2-dev") != "" {
				t.Fatal("affected other entry")
			}
		})
	}
}

func TestCatalogListRules(t *testing.T) {
	raw := catalogFixture(t)
	for name, fn := range map[string]func(map[string]any){
		"empty":                func(m map[string]any) { m["entries"] = []any{} },
		"unsorted":             func(m map[string]any) { v := m["entries"].([]any); v[0], v[1] = v[1], v[0] },
		"repeated package":     func(m map[string]any) { v := m["entries"].([]any); v[1] = v[0] },
		"too many entries":     func(m map[string]any) { m["entries"] = make([]any, 65) },
		"too many withdrawals": func(m map[string]any) { m["withdrawn"] = make([]any, 513) },
		"repeated withdrawal":  func(m map[string]any) { v := m["withdrawn"].([]any); m["withdrawn"] = append(v, v[0]) },
		"null withdrawals":     func(m map[string]any) { m["withdrawn"] = nil },
		"repeated image": func(m map[string]any) {
			e := m["entries"].([]any)[0].(map[string]any)
			v := e["images"].([]any)
			e["images"] = append(v, v[0])
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseCatalogDocument(mutate(t, raw, fn)); err == nil {
				t.Fatal("unexpected acceptance")
			}
		})
	}
	for _, c := range []struct {
		n                      int
		split, reverse, accept bool
	}{{5, false, false, true}, {6, false, false, false}, {6, true, false, true}, {2, false, true, false}} {
		b := mutate(t, raw, func(m map[string]any) {
			e := m["entries"].([]any)[2].(map[string]any)
			src := e["images"].([]any)[0].(map[string]any)
			images := []any{}
			for j := 0; j < c.n; j++ {
				v := maps.Clone(src)
				sec := 59 - j
				if c.reverse {
					sec = j
				}
				build := fmt.Sprintf("202612101200%02d", sec)
				k := "1.36.6"
				if c.split && j == 5 {
					k = "1.35.10"
				}
				v["kubernetes_version"] = k
				v["build_version"] = build
				v["tag"] = ImageTagFor("ubuntu-2604", "kubernetes", k, build, v["source_commit"].(string))
				v["digest"] = fmt.Sprintf("sha256:%064x", j)
				images = append(images, v)
			}
			e["images"] = images
		})
		if _, err := parseCatalogDocument(b); (err == nil) != c.accept {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
