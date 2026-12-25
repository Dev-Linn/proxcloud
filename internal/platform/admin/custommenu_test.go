package admin

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"testing"
)

func TestCustomMenuItemReqDoc(t *testing.T) {
	// Optional blank fields are omitted (null fields dropped); order is always present.
	d := customMenuItemReq{Order: 2}.doc()
	if d["order"] != 2 {
		t.Errorf("order must be set, got %#v", d["order"])
	}
	for _, k := range []string{"displayName", "url", "icon", "renderMode"} {
		if _, ok := d[k]; ok {
			t.Errorf("blank %q must be omitted", k)
		}
	}
	d = customMenuItemReq{DisplayName: "Docs", URL: "/docs", Icon: "book", RenderMode: "IFRAME", Order: 1}.doc()
	for k, want := range map[string]any{"displayName": "Docs", "url": "/docs", "icon": "book", "renderMode": "IFRAME", "order": 1} {
		if d[k] != want {
			t.Errorf("doc[%q]=%#v want %#v", k, d[k], want)
		}
	}
}

func TestMenuURLPlaceholders(t *testing.T) {
	m := menuURLPlaceholders()
	want := map[string][]string{
		"project":        {"id", "name"},
		"user":           {"id", "email", "firstName", "lastName"},
		"billingProfile": {"id", "name", "email"},
	}
	b1, _ := json.Marshal(m)
	b2, _ := json.Marshal(want)
	if string(b1) != string(b2) {
		t.Errorf("placeholders=%s want %s", b1, b2)
	}
	// The client portal's list (web/client/src/lib/menu-url.ts reads it, and its build fails when a name of
	// the file has no value there): the same names as the API's answer.
	raw, err := os.ReadFile("../../../web/client/src/lib/menu-url-placeholders.json")
	if err != nil {
		t.Fatal(err)
	}
	var portal map[string]bool
	if err := json.Unmarshal(raw, &portal); err != nil {
		t.Fatal(err)
	}
	var offered []string
	for group, fields := range m {
		for _, f := range fields {
			offered = append(offered, group+"."+f)
		}
	}
	slices.Sort(offered)
	if fills := slices.Sorted(maps.Keys(portal)); !slices.Equal(offered, fills) {
		t.Errorf("the API offers %v, the client portal fills %v", offered, fills)
	}
}

func TestCustomMenuItemReqDecode(t *testing.T) {
	var req customMenuItemReq
	if err := json.Unmarshal([]byte(`{"displayName":"X","url":"/x","icon":"i","renderMode":"OPEN_NEW_WINDOW","order":7}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.DisplayName != "X" || req.URL != "/x" || req.Icon != "i" || req.RenderMode != "OPEN_NEW_WINDOW" || req.Order != 7 {
		t.Errorf("decoded req mismatch: %+v", req)
	}
}
