package mcp

import (
	"os"
	"strings"
	"testing"
)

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
		{toolDef{name: "set_project_quota", method: "POST", destructive: true}, false, true, true},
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

// writeToolClass is the expected classification of one MCP write tool, decided by what its handler
// does to stored data (not by its description): destructive when the handler deletes or overwrites
// stored keys so a field omitted from the call is lost (a whole-document replace, a delete, a
// rollback, an unrestorable teardown), or removes data another way; idempotent when calling it
// twice with the same arguments leaves the same state.
type writeToolClass struct {
	destructive, idempotent bool
}

// writeTools classifies EVERY write tool of both toolsets. A new write tool that is not listed
// here fails TestWriteToolsAreClassified: read its REST handler, decide whether an omitted field
// is lost, add it here, and update the destructive list in reference/mcp-server.md if needed.
var writeTools = map[string]writeToolClass{
	// admin directory / billing ops
	"create_user":                         {},
	"delete_user":                         {destructive: true},
	"create_organization":                 {},
	"create_organization_billing_profile": {},
	"delete_organization":                 {destructive: true},
	"create_project":                      {},
	"delete_project":                      {destructive: true, idempotent: true}, // a repeat is the same 202
	"provision_project":                   {},
	"activate_billing_profile":            {},
	"suspend_billing_profile":             {}, // pauses servers; no stored document replaced
	"resume_billing_profile":              {},
	"create_account_credit":               {},
	"delete_account_credit":               {destructive: true},
	"create_price_plan":                   {},
	"update_price_plan":                   {destructive: true, idempotent: true}, // deletes name/serviceProviders first
	"create_price_plan_rule":              {},
	"update_price_plan_rule":              {destructive: true, idempotent: true}, // deletes optional keys first
	"delete_price_plan_rule":              {destructive: true},
	"create_billing_configuration":        {},
	"update_billing_configuration":        {destructive: true, idempotent: true}, // overwrites all 13 fields
	"update_platform_configuration":       {destructive: true, idempotent: true}, // ReplaceDoc with the body
	"set_platform_regions":                {destructive: true, idempotent: true},
	"update_cloud_provider":               {idempotent: true}, // merges config/secret keys; blanks keep secrets
	"set_provider_default_quota":          {destructive: true, idempotent: true},
	"set_provider_features":               {destructive: true, idempotent: true},
	"set_metrics_config":                  {idempotent: true}, // merges config.metrics; blank secrets kept
	"create_flavor_category":              {},
	"update_flavor_category":              {destructive: true, idempotent: true}, // deletes the 7 mutable keys first
	"delete_flavor_category":              {destructive: true},
	"create_menu_item":                    {},
	"update_menu_item":                    {destructive: true, idempotent: true}, // deletes 4 keys first
	"delete_menu_item":                    {destructive: true},
	"update_message_template":             {destructive: true, idempotent: true}, // deletes messageTitle/messageBody first
	"create_tax":                          {},
	"update_tax":                          {destructive: true, idempotent: true}, // removes an omitted country or accessMode
	"delete_tax":                          {destructive: true},
	"create_image_category":               {},
	"update_image_category":               {destructive: true, idempotent: true}, // Upsert of the body doc
	"delete_image_category":               {destructive: true},
	"create_image_group":                  {},
	"update_image_group":                  {destructive: true, idempotent: true}, // Upsert of the body doc
	"delete_image_group":                  {destructive: true},
	"create_instance_metadata_option":     {},
	"update_instance_metadata_option":     {destructive: true, idempotent: true}, // deletes 10 mutable keys first
	"delete_instance_metadata_option":     {destructive: true},
	"reactivate_instance_metadata_option": {},
	"set_project_quota":                   {destructive: true, idempotent: true}, // stores the body as doc.quota
	"set_project_public_networks":         {destructive: true, idempotent: true}, // omitted/null unsets the list
	"sync_project":                        {},
	"update_project":                      {destructive: true, idempotent: true}, // blank name/profile/org is cleared
	"set_project_status":                  {idempotent: true},
	"refund_transaction":                  {}, // refunds a deposit; no stored document replaced
	"approve_bank_transfer":               {},
	"reject_bank_transfer":                {destructive: true},
	"record_bill_payment":                 {},
	"create_savings_plan":                 {},
	"update_savings_plan":                 {destructive: true, idempotent: true}, // overwrites all 7 fields
	"delete_savings_plan":                 {destructive: true},
	"create_promotion_code":               {},
	"update_promotion_code":               {destructive: true, idempotent: true}, // deletes optional keys first
	"delete_promotion_code":               {destructive: true},
	"create_price_adjustment_rule":        {},
	"update_price_adjustment_rule":        {destructive: true, idempotent: true}, // overwrites all 5 fields
	"delete_price_adjustment_rule":        {destructive: true},
	"create_integration":                  {},
	"update_integration":                  {destructive: true, idempotent: true}, // deletes optional keys first
	"delete_integration":                  {destructive: true},
	// client tools
	"invite_user_to_project":         {},
	"delete_project_invite":          {destructive: true},
	"create_server":                  {},
	"server_action":                  {},
	"delete_server":                  {destructive: true},
	"create_volume":                  {},
	"delete_volume":                  {destructive: true},
	"detach_volume":                  {destructive: true},
	"attach_volume":                  {},
	"create_backup":                  {},
	"restore_server_backup":          {destructive: true},
	"delete_server_backup":           {destructive: true},
	"create_server_snapshot":         {},
	"rollback_server_snapshot":       {destructive: true},
	"delete_server_snapshot":         {destructive: true},
	"enable_server_protection":       {},
	"disable_server_protection":      {destructive: true},
	"create_bucket":                  {},
	"delete_bucket":                  {destructive: true},
	"create_s3_key":                  {},
	"delete_s3_key":                  {destructive: true},
	"create_kubernetes_cluster":      {},
	"set_kubernetes_node_groups":     {destructive: true, idempotent: true}, // whole set; left-out group deleted
	"upgrade_kubernetes_cluster":     {destructive: true},
	"delete_kubernetes_cluster":      {destructive: true},
	"create_database":                {},
	"delete_database":                {destructive: true},
	"set_database_access":            {destructive: true, idempotent: true}, // whole set; left-out dropped
	"set_database_parameters":        {destructive: true, idempotent: true}, // whole set; left-out reset
	"create_dns_ownership_challenge": {},
	"verify_dns_ownership":           {},
	"cancel_dns_ownership":           {destructive: true},
	"create_dns_zone":                {},
	"set_dns_record":                 {destructive: true, idempotent: true}, // replaces the records of name/type
	"delete_dns_record":              {destructive: true},
	"delete_dns_zone":                {destructive: true},
	"create_sandbox":                 {},
	"exec_in_sandbox":                {},
	"set_sandbox_timeout":            {idempotent: true},
	"delete_sandbox":                 {destructive: true},
	"create_function":                {},
	"update_function":                {idempotent: true}, // PATCH: omitted fields kept
	"delete_function":                {destructive: true},
	"rollback_function":              {},
	"function_action":                {},

	"enable_kubernetes_block_volumes": {},
	"enable_kubernetes_ha":            {},
}

// TestWriteToolsAreClassified holds the destructive-hint rule by handler behaviour: every write
// tool of both toolsets must have a classification in writeTools (a new one fails the test), its
// annotations must match it, and reference/mcp-server.md's list of tools that replace a stored
// document wholesale must name exactly the destructive PUT/PATCH tools.
func TestWriteToolsAreClassified(t *testing.T) {
	seen := map[string]bool{}
	replaceList := map[string]bool{}
	for _, defs := range [][]toolDef{adminAllTools(), clientTools} {
		for _, d := range defs {
			a := toolAnnotations(d)
			if a.ReadOnlyHint {
				if _, ok := writeTools[d.name]; ok {
					t.Errorf("%s: annotated read-only but classified as a write", d.name)
				}
				continue
			}
			seen[d.name] = true
			want, ok := writeTools[d.name]
			if !ok {
				t.Errorf("%s: write tool has no classification in writeTools", d.name)
				continue
			}
			if a.DestructiveHint == nil || *a.DestructiveHint != want.destructive {
				t.Errorf("%s: destructive=%v, want %v (handler behaviour)", d.name, a.DestructiveHint, want.destructive)
			}
			if a.IdempotentHint != want.idempotent {
				t.Errorf("%s: idempotent=%v, want %v", d.name, a.IdempotentHint, want.idempotent)
			}
			if want.destructive && (d.method == "PUT" || d.method == "PATCH") {
				replaceList[d.name] = true
			}
		}
	}
	for name := range writeTools {
		if !seen[name] {
			t.Errorf("%s: classified as a write tool but no such non-read tool exists", name)
		}
	}

	// The docs must name every destructive PUT/PATCH tool in the whole-document list.
	raw, err := os.ReadFile("../../../web/admin/src/docs/content/reference/mcp-server.md")
	if err != nil {
		t.Fatalf("read docs: %v", err)
	}
	line := ""
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(l, "Update tools that replace a stored document wholesale") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("mcp-server.md: whole-document replace paragraph not found")
	}
	open := strings.Index(line, "(")
	end := strings.Index(line, ")")
	if open < 0 || end < open {
		t.Fatalf("mcp-server.md: no tool list in the replace paragraph: %s", line)
	}
	listed := map[string]bool{}
	for _, part := range strings.Split(line[open+1:end], ",") {
		listed[strings.Trim(strings.TrimSpace(part), "`")] = true
	}
	for name := range replaceList {
		if !listed[name] {
			t.Errorf("%s: destructive whole-document tool missing from the mcp-server.md replace list", name)
		}
	}
	for name := range listed {
		if !replaceList[name] {
			t.Errorf("%s: listed in the mcp-server.md replace list but is not a destructive PUT/PATCH tool", name)
		}
	}
}
