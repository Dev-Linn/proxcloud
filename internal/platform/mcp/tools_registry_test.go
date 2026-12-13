package mcp

import "testing"

// TestToolRegistryIntegrity guards the declarative tool rows: unique names, unique params,
// complete method/path, resolvable path params, and the body contract. "body" params are
// siblings of the request document's fields; "data" params are nested inside its data object;
// "rawbody" is the whole document, so a single rawbody param never mixes with either group.
func TestToolRegistryIntegrity(t *testing.T) {
	for _, set := range []struct {
		name string
		defs []toolDef
	}{{"admin", adminAllTools()}, {"client", clientTools}} {
		seen := map[string]bool{}
		for _, d := range set.defs {
			if d.name == "" || d.method == "" || d.path == "" {
				t.Fatalf("%s: incomplete tool def %+v", set.name, d)
			}
			if seen[d.name] {
				t.Fatalf("%s: duplicate tool name %q", set.name, d.name)
			}
			seen[d.name] = true
			raw, body, data := 0, 0, 0
			declared := map[string]string{}
			for _, p := range d.params {
				if p.fixed == nil && (p.typ == "" || p.desc == "") {
					t.Fatalf("%s/%s: param %q needs a type and a description", set.name, d.name, p.name)
				}
				if where, dup := declared[p.name]; dup {
					t.Fatalf("%s/%s: param %q declared twice (in %q and %q)", set.name, d.name, p.name, where, p.in)
				}
				declared[p.name] = p.in
				switch p.in {
				case "path", "query":
				case "body":
					body++
				case "data":
					data++
				case "rawbody":
					raw++
				default:
					t.Fatalf("%s/%s: param %q has invalid in=%q", set.name, d.name, p.name, p.in)
				}
			}
			if raw > 1 || (raw == 1 && body+data > 0) {
				t.Fatalf("%s/%s: rawbody must be single and unmixed (raw=%d body=%d data=%d)", set.name, d.name, raw, body, data)
			}
			if data > 0 && declared["data"] == "body" {
				t.Fatalf("%s/%s: nested fields cannot share the body with a data parameter", set.name, d.name)
			}
		}
	}
}

// A "data" param is a nested body field, so its name must not collide with a sibling body
// field's, and the bucket write tools use the group for the one field the API reads there.
func TestToolRegistryDataGroup(t *testing.T) {
	var create, del *toolDef
	for i := range clientTools {
		switch clientTools[i].name {
		case "create_bucket":
			create = &clientTools[i]
		case "delete_bucket":
			del = &clientTools[i]
		}
	}
	if create == nil || del == nil {
		t.Fatal("missing bucket write tools")
	}
	found := false
	for _, p := range create.params {
		if p.name == "bucketName" {
			found = true
			if p.in != "data" {
				t.Fatalf("create_bucket: bucketName in %q, want the data group", p.in)
			}
		}
	}
	if !found {
		t.Fatal("create_bucket takes no bucketName")
	}
	for _, p := range del.params {
		if p.in == "data" {
			t.Fatalf("delete_bucket takes data field %q", p.name)
		}
	}
}

// TestToolAnnotations checks the read/write hint classification and its safety invariant: a tool
// annotated readOnly must never map to a mutating HTTP method (a "read" that secretly deletes would
// mislead an agent into auto-running it), and every write must carry an explicit destructiveHint.
func TestToolAnnotations(t *testing.T) {
	cases := []struct {
		d                                 toolDef
		readOnly, destructive, idempotent bool
	}{
		{toolDef{name: "list_servers", method: "POST"}, true, false, false}, // a POST that only lists is still a read
		{toolDef{name: "get_project", method: "GET"}, true, false, false},
		{toolDef{name: "search_audit_log", method: "POST"}, true, false, false},
		{toolDef{name: "delete_user", method: "DELETE"}, false, true, false},
		{toolDef{name: "reject_bank_transfer", method: "POST"}, false, true, false},
		{toolDef{name: "create_project", method: "POST"}, false, false, false}, // additive
		{toolDef{name: "update_project", method: "PUT"}, false, false, true},   // idempotent
		{toolDef{name: "set_project_quota", method: "POST"}, false, false, true},
		{toolDef{name: "test_object_store", method: "POST"}, true, false, false},
		{toolDef{name: "restore_server_backup", method: "POST", destructive: true}, false, true, false},
		{toolDef{name: "set_dns_record", method: "POST", destructive: true}, false, true, true},
	}
	for _, c := range cases {
		a := toolAnnotations(c.d)
		if a.ReadOnlyHint != c.readOnly {
			t.Errorf("%s: readOnly=%v want %v", c.d.name, a.ReadOnlyHint, c.readOnly)
		}
		if c.readOnly {
			continue
		}
		if a.DestructiveHint == nil || *a.DestructiveHint != c.destructive {
			t.Errorf("%s: destructive=%v want %v", c.d.name, a.DestructiveHint, c.destructive)
		}
		if a.IdempotentHint != c.idempotent {
			t.Errorf("%s: idempotent=%v want %v", c.d.name, a.IdempotentHint, c.idempotent)
		}
	}

	for _, defs := range [][]toolDef{adminAllTools(), clientTools} {
		for _, d := range defs {
			a := toolAnnotations(d)
			if a.ReadOnlyHint {
				if d.method == "DELETE" || d.method == "PUT" {
					t.Errorf("%s: annotated readOnly but method=%s (a read must not mutate)", d.name, d.method)
				}
			} else if a.DestructiveHint == nil {
				t.Errorf("%s: write tool missing explicit destructiveHint", d.name)
			}
		}
	}
}
