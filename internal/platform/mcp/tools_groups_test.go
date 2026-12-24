package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

type sent struct {
	method, uri string
	body        map[string]any
}

// dispatchTo runs one tool through dispatch against a router that records the request.
func dispatchTo(t *testing.T, defs []toolDef, name string, args map[string]any) sent {
	t.Helper()
	var d *toolDef
	for i := range defs {
		if defs[i].name == name {
			d = &defs[i]
		}
	}
	if d == nil {
		t.Fatalf("no tool %q", name)
	}
	var got sent
	root := chi.NewRouter()
	root.HandleFunc("/*", func(w http.ResponseWriter, r *http.Request) {
		got = sent{method: r.Method, uri: r.URL.RequestURI()}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			if err := json.Unmarshal(b, &got.body); err != nil {
				t.Fatalf("%s: body %q: %v", name, b, err)
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	h := testHandler()
	h.SetRoot(root)
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "x.y.z"})
	if _, _, err := h.dispatch(ctx, *d, args); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return got
}

type toolCase struct {
	tool string
	args map[string]any
	want sent
}

func runToolCases(t *testing.T, defs []toolDef, cases []toolCase) {
	t.Helper()
	for _, c := range cases {
		got := dispatchTo(t, defs, c.tool, c.args)
		if got.method != c.want.method || got.uri != c.want.uri || !reflect.DeepEqual(got.body, c.want.body) {
			t.Errorf("%s:\n got  %s %s %v\n want %s %s %v", c.tool, got.method, got.uri, got.body, c.want.method, c.want.uri, c.want.body)
		}
	}
}

const (
	resourceURI = "/api/v1/project/p1/cloud/r1"
	actionURI   = resourceURI + "/action"
)

var pr = map[string]any{"id": "p1", "resourceId": "r1"}

func with(m map[string]any, kv ...any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

func TestClientComputeTools(t *testing.T) {
	spec := map[string]any{"name": "web", "flavorId": "f1", "imageId": "ubuntu-24", "networkIds": []any{"n1"}}
	runToolCases(t, clientTools, []toolCase{
		{"list_project_services", map[string]any{"id": "p1"}, sent{"GET", "/api/v1/project/p1/service", nil}},
		{"list_public_images", map[string]any{"id": "p1"}, sent{"POST", "/api/v1/project/p1/cloud/action", map[string]any{"action": "PUBLIC_IMAGES"}}},
		{"create_server", map[string]any{"id": "p1", "data": spec}, sent{"POST", "/api/v1/project/p1/cloud", map[string]any{"type": "SERVER", "data": spec}}},
		{"list_backups", pr, sent{"POST", actionURI, map[string]any{"action": "LIST_BACKUPS"}}},
		// A fixed action cannot be overridden by an argument of the same name.
		{"create_backup", with(pr, "action", "DELETE_BACKUP"), sent{"POST", actionURI, map[string]any{"action": "CREATE_BACKUP"}}},
		{"restore_server_backup", with(pr, "data", map[string]any{"id": "b1"}), sent{"POST", actionURI, map[string]any{"action": "RESTORE_BACKUP", "data": map[string]any{"id": "b1"}}}},
		{"delete_server_backup", with(pr, "data", map[string]any{"id": "b1"}), sent{"POST", actionURI, map[string]any{"action": "DELETE_BACKUP", "data": map[string]any{"id": "b1"}}}},
		{"create_server_snapshot", with(pr, "data", map[string]any{"name": "s1"}), sent{"POST", actionURI, map[string]any{"action": "CREATE_SNAPSHOT", "data": map[string]any{"name": "s1"}}}},
		{"rollback_server_snapshot", with(pr, "data", map[string]any{"name": "s1"}), sent{"POST", actionURI, map[string]any{"action": "ROLLBACK_SNAPSHOT", "data": map[string]any{"name": "s1"}}}},
		{"enable_server_protection", pr, sent{"POST", actionURI, map[string]any{"action": "ENABLE_PROTECTION"}}},
		{"disable_server_protection", pr, sent{"POST", actionURI, map[string]any{"action": "DISABLE_PROTECTION"}}},
		{"get_server_protection", pr, sent{"POST", actionURI, map[string]any{"action": "GET_PROTECTION"}}},
		{"delete_server", pr, sent{"DELETE", resourceURI + "?type=SERVER", nil}},
		{"delete_server", with(pr, "deleteVolumes", true), sent{"DELETE", resourceURI + "?deleteVolumes=true&type=SERVER", nil}},
		{"detach_volume", pr, sent{"POST", actionURI, map[string]any{"action": "DETACH"}}},
		// Without a server the disk goes back to the server it was detached from.
		{"attach_volume", pr, sent{"POST", actionURI, map[string]any{"action": "ATTACH"}}},
		{"attach_volume", with(pr, "data", map[string]any{"serverId": "s1"}), sent{"POST", actionURI, map[string]any{"action": "ATTACH", "data": map[string]any{"serverId": "s1"}}}},
		// data goes on as the caller wrote it: a serverId that is not a string reaches the API, which refuses it (#778).
		{"attach_volume", with(pr, "data", map[string]any{"serverId": float64(113)}), sent{"POST", actionURI, map[string]any{"action": "ATTACH", "data": map[string]any{"serverId": float64(113)}}}},
		{"create_volume", map[string]any{"id": "p1", "data": map[string]any{"sizeGiB": float64(1), "serverId": nil}}, sent{"POST", "/api/v1/project/p1/cloud", map[string]any{"type": "VOLUME", "data": map[string]any{"sizeGiB": float64(1), "serverId": nil}}}},
	})
	for _, d := range clientTools {
		// Its name does not say it: the server loses the disk at once.
		if d.name == "detach_volume" && !*toolAnnotations(d).DestructiveHint {
			t.Error("detach_volume must be annotated destructive")
		}
	}
}

// The type a typed delete names to the route is the tool's, whatever the arguments say: delete_server given a
// type argument still asks for a server, and the route refuses the id of anything else.
func TestTypedDeleteTools(t *testing.T) {
	for tool, typ := range map[string]string{"delete_server": "SERVER", "delete_volume": "VOLUME", "delete_kubernetes_cluster": "KUBERNETES_CLUSTER",
		"delete_database": "DATABASE_CLUSTER", "delete_dns_zone": "DNS_ZONE", "delete_sandbox": "SANDBOX"} {
		runToolCases(t, clientTools, []toolCase{{tool, with(pr, "type", "NETWORK"), sent{"DELETE", resourceURI + "?type=" + typ, nil}}})
	}
}

func TestClientManagedTools(t *testing.T) {
	groups := map[string]any{"nodeGroups": []any{map[string]any{"name": "workers", "flavorId": "f1", "count": float64(2)}}}
	record := map[string]any{"name": "www", "type": "A", "records": []any{"192.0.2.10"}}
	access := map[string]any{"databases": []any{map[string]any{"name": "app", "owner": "app"}}, "users": []any{map[string]any{"name": "app"}}}
	params := map[string]any{"parameters": map[string]any{"max_connections": "200"}}
	runToolCases(t, clientTools, []toolCase{
		{"list_kubernetes_clusters", map[string]any{"id": "p1"}, sent{"POST", "/api/v1/project/p1/resource?type=KUBERNETES_CLUSTER", nil}},
		// The create names its provider, or the API would pick the project's Proxmox service.
		{"create_kubernetes_cluster", map[string]any{"id": "p1", "serviceId": "k8s1", "data": groups}, sent{"POST", "/api/v1/project/p1/cloud?serviceId=k8s1", map[string]any{"type": "KUBERNETES_CLUSTER", "data": groups}}},
		{"get_kubeconfig", pr, sent{"POST", actionURI, map[string]any{"action": "GET_KUBECONFIG"}}},
		{"set_kubernetes_node_groups", with(pr, "data", groups), sent{"POST", actionURI, map[string]any{"action": "SET_NODE_GROUPS", "data": groups}}},
		{"upgrade_kubernetes_cluster", with(pr, "data", map[string]any{"version": "1.31"}), sent{"POST", actionURI, map[string]any{"action": "UPGRADE", "data": map[string]any{"version": "1.31"}}}},
		{"enable_kubernetes_block_volumes", with(pr, "data", map[string]any{"makeDefault": true}), sent{"POST", actionURI, map[string]any{"action": "ENABLE_BLOCK_VOLUMES", "data": map[string]any{"makeDefault": true}}}},
		{"enable_kubernetes_ha", with(pr, "ha", false), sent{"POST", actionURI, map[string]any{"action": "SET_HA", "data": map[string]any{"ha": true}}}},
		{"delete_kubernetes_cluster", pr, sent{"DELETE", resourceURI + "?type=KUBERNETES_CLUSTER", nil}},
		{"list_databases", map[string]any{"id": "p1"}, sent{"POST", "/api/v1/project/p1/resource?type=DATABASE_CLUSTER", nil}},
		{"create_database", map[string]any{"id": "p1", "serviceId": "db1", "data": map[string]any{"name": "d", "engine": "postgres"}}, sent{"POST", "/api/v1/project/p1/cloud?serviceId=db1", map[string]any{"type": "DATABASE_CLUSTER", "data": map[string]any{"name": "d", "engine": "postgres"}}}},
		// An empty serviceId is sent as it is, not left out: the API refuses `?serviceId=` (400), it does not default.
		{"create_database", map[string]any{"id": "p1", "serviceId": "", "data": map[string]any{"name": "d", "engine": "postgres"}}, sent{"POST", "/api/v1/project/p1/cloud?serviceId=", map[string]any{"type": "DATABASE_CLUSTER", "data": map[string]any{"name": "d", "engine": "postgres"}}}},
		{"delete_database", pr, sent{"DELETE", resourceURI + "?type=DATABASE_CLUSTER", nil}},
		{"get_database_connection", pr, sent{"POST", actionURI, map[string]any{"action": "GET_CONNECTION_INFO"}}},
		{"set_database_access", with(pr, "data", access), sent{"POST", actionURI, map[string]any{"action": "MANAGE_ACCESS", "data": access}}},
		{"set_database_parameters", with(pr, "data", params), sent{"POST", actionURI, map[string]any{"action": "SET_PARAMETERS", "data": params}}},
		{"list_dns_zones", map[string]any{"id": "p1"}, sent{"POST", "/api/v1/project/p1/resource?type=DNS_ZONE", nil}},
		{"create_dns_ownership_challenge", map[string]any{"id": "p1", "serviceId": "dns", "name": "example.org"}, sent{"POST", "/api/v1/project/p1/dns-ownership", map[string]any{"serviceId": "dns", "name": "example.org"}}},
		{"get_dns_ownership", map[string]any{"id": "p1", "serviceId": "dns", "ownershipId": "d1"}, sent{"GET", "/api/v1/project/p1/dns-ownership/d1?serviceId=dns", nil}},
		{"verify_dns_ownership", map[string]any{"id": "p1", "serviceId": "dns", "ownershipId": "d1"}, sent{"POST", "/api/v1/project/p1/dns-ownership/d1/verify", map[string]any{"serviceId": "dns"}}},
		{"cancel_dns_ownership", map[string]any{"id": "p1", "serviceId": "dns", "ownershipId": "d1"}, sent{"DELETE", "/api/v1/project/p1/dns-ownership/d1?serviceId=dns", nil}},
		{"create_dns_zone", map[string]any{"id": "p1", "serviceId": "dns", "data": map[string]any{"name": "example.org", "ownershipId": "d1"}}, sent{"POST", "/api/v1/project/p1/cloud?serviceId=dns", map[string]any{"type": "DNS_ZONE", "data": map[string]any{"name": "example.org", "ownershipId": "d1"}}}},
		{"list_dns_records", pr, sent{"POST", actionURI, map[string]any{"action": "LIST_RECORDS"}}},
		{"set_dns_record", with(pr, "data", record), sent{"POST", actionURI, map[string]any{"action": "SET_RECORD", "data": record}}},
		{"delete_dns_record", with(pr, "data", map[string]any{"name": "www", "type": "A"}), sent{"POST", actionURI, map[string]any{"action": "DELETE_RECORD", "data": map[string]any{"name": "www", "type": "A"}}}},
		{"delete_dns_zone", pr, sent{"DELETE", resourceURI + "?type=DNS_ZONE", nil}},
	})
	for _, d := range clientTools {
		if (d.name == "create_kubernetes_cluster" || d.name == "create_database") && !d.params[1].required {
			t.Errorf("%s: serviceId must be required", d.name)
		}
		// Its name does not say it: a database or user left out of the list is dropped.
		if d.name == "set_database_access" && !*toolAnnotations(d).DestructiveHint {
			t.Error("set_database_access must be annotated destructive")
		}
		if d.name == "get_database_connection" {
			for _, phrase := range []string{"PostgreSQL", "TLS", "by default", "Node.js pg", "ssl: { rejectUnauthorized: false }", "without verifying the server", "the password lands in this conversation"} {
				if !strings.Contains(d.desc, phrase) {
					t.Errorf("get_database_connection description is missing %q", phrase)
				}
			}
		}
	}
}

func TestClientSandboxTools(t *testing.T) {
	runToolCases(t, clientTools, []toolCase{
		{"list_sandbox_templates", map[string]any{"id": "p1"}, sent{"GET", "/api/v1/project/p1/sandbox-templates", nil}},
		{"get_sandbox_access", pr, sent{"POST", actionURI, map[string]any{"action": "GET_ACCESS"}}},
		{"exec_in_sandbox", with(pr, "data", map[string]any{"cmd": "id"}), sent{"POST", actionURI, map[string]any{"action": "EXEC", "data": map[string]any{"cmd": "id"}}}},
		{"create_sandbox", map[string]any{"id": "p1", "data": map[string]any{"template": "base"}}, sent{"POST", "/api/v1/project/p1/cloud", map[string]any{"type": "SANDBOX", "data": map[string]any{"template": "base"}}}},
	})
}

func TestAdminOperatorCheckTools(t *testing.T) {
	runToolCases(t, adminAllTools(), []toolCase{
		// The handler decodes a JSON body, so the tool sends {} and the stored token is used.
		{"test_proxmox_connection", map[string]any{"externalServiceId": "pve1"}, sent{"POST", "/api/v1/admin/service/proxmox/auth?externalServiceId=pve1", map[string]any{}}},
		{"test_object_store", map[string]any{"id": "s3"}, sent{"POST", "/api/v1/admin/service/s3/object-store/test", nil}},
		{"get_sandbox_release_gates", map[string]any{"id": "sb"}, sent{"POST", "/api/v1/admin/service/sb/sandbox/release-check", nil}},
		{"list_billing_profile_suspensions", map[string]any{"billingProfileId": "bp1"}, sent{"GET", "/api/v1/admin/suspensions/bp1", nil}},
	})
	for _, name := range []string{"test_proxmox_connection", "test_object_store", "get_sandbox_release_gates"} {
		for _, d := range adminAllTools() {
			if d.name == name && !toolAnnotations(d).ReadOnlyHint {
				t.Errorf("%s: a check that stores nothing must be annotated read-only", name)
			}
		}
	}
}

// Both tools reach the delete of the MachineDeployments a cluster's values no longer render, so both delete workers:
// a node group edit those of a group it leaves out, an upgrade those on a node the new image is not on and those an
// earlier removal left. An agent must not run either as a harmless write.
func TestKubernetesToolsThatDeleteWorkersAreDestructive(t *testing.T) {
	for _, name := range []string{"set_kubernetes_node_groups", "upgrade_kubernetes_cluster"} {
		i := slices.IndexFunc(clientTools, func(d toolDef) bool { return d.name == name })
		if i < 0 {
			t.Fatalf("%s: no such tool", name)
		}
		if h := toolAnnotations(clientTools[i]).DestructiveHint; h == nil || !*h {
			t.Errorf("%s is annotated non-destructive, and it deletes workers", name)
		}
	}
}

// server_action is annotated non-destructive, so it takes only the power actions: DELETE_BACKUP, ROLLBACK_SNAPSHOT
// and the like go through their own destructive tools and are refused here before any request is made.
func TestServerActionEnum(t *testing.T) {
	runToolCases(t, clientTools, []toolCase{
		{"server_action", with(pr, "action", "REBOOT"), sent{"POST", actionURI, map[string]any{"action": "REBOOT"}}},
	})
	var d toolDef
	for _, x := range clientTools {
		if x.name == "server_action" {
			d = x
		}
	}
	if *toolAnnotations(d).DestructiveHint {
		t.Fatal("server_action is expected to be annotated non-destructive")
	}
	called := false
	root := chi.NewRouter()
	root.HandleFunc("/*", func(w http.ResponseWriter, r *http.Request) { called = true })
	h := testHandler()
	h.SetRoot(root)
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "x.y.z"})
	for _, a := range []string{"DELETE_BACKUP", "ROLLBACK_SNAPSHOT", "RESTORE_BACKUP", "DISABLE_PROTECTION", "reboot", ""} {
		if _, _, err := h.dispatch(ctx, d, with(pr, "action", a)); err == nil {
			t.Errorf("server_action %q: dispatched, want refused", a)
		}
	}
	if called {
		t.Error("a refused action reached the router")
	}
	// Every action-route tool whose action the agent picks lists the allowed values, so none can be sent another
	// tool's action. (search_audit_log's action is a query filter, not a route action.)
	for _, x := range append(append([]toolDef{}, clientTools...), adminAllTools()...) {
		for _, p := range x.params {
			if p.name == "action" && p.in == "body" && p.fixed == nil && len(p.enum) == 0 {
				t.Errorf("%s: free-text action param; fix it or give it an enum", x.name)
			}
		}
	}
}

// The nine function tools reach the nine function routes, and nothing reaches a route this portal does not have (a
// hostname of its own, a build, the GitHub set). removeRegistryAuth sends registryAuth as null, which is how the
// route removes the stored credentials; with registryAuth itself it is refused before anything is sent.
func TestClientFunctionTools(t *testing.T) {
	const fnURI = "/api/v1/project/p1/functions/fn-0123456789abcdef"
	fn := map[string]any{"id": "p1", "fn": "fn-0123456789abcdef"}
	auth := map[string]any{"username": "u", "password": "p"}
	runToolCases(t, clientTools, []toolCase{
		{"list_functions", map[string]any{"id": "p1"}, sent{"GET", "/api/v1/project/p1/functions", nil}},
		{"get_function", fn, sent{"GET", fnURI, nil}},
		{"create_function", map[string]any{"id": "p1", "name": "api", "image": "nginx:1", "maxInstances": float64(2), "secrets": map[string]any{"TOKEN": "t"}},
			sent{"POST", "/api/v1/project/p1/functions", map[string]any{"name": "api", "image": "nginx:1", "maxInstances": float64(2), "secrets": map[string]any{"TOKEN": "t"}}}},
		{"update_function", with(fn, "image", "nginx:2", "secrets", map[string]any{"OLD": nil}), sent{"PATCH", fnURI, map[string]any{"image": "nginx:2", "secrets": map[string]any{"OLD": nil}}}},
		{"update_function", with(fn, "registryAuth", auth), sent{"PATCH", fnURI, map[string]any{"registryAuth": auth}}},
		{"update_function", with(fn, "removeRegistryAuth", true), sent{"PATCH", fnURI, map[string]any{"registryAuth": nil}}},
		{"update_function", with(fn, "removeRegistryAuth", false, "port", float64(9000)), sent{"PATCH", fnURI, map[string]any{"port": float64(9000)}}},
		// The outbound rules: {} is how a tool removes them. A null argument is left out like any that is not set, so
		// the rules stay, which is what the parameter's description says.
		{"update_function", with(fn, "network", map[string]any{}), sent{"PATCH", fnURI, map[string]any{"network": map[string]any{}}}},
		{"update_function", with(fn, "network", nil, "port", float64(9000)), sent{"PATCH", fnURI, map[string]any{"port": float64(9000)}}},
		{"update_function", with(fn, "imageFollow", map[string]any{"tag": "main"}), sent{"PATCH", fnURI, map[string]any{"imageFollow": map[string]any{"tag": "main"}}}},
		{"delete_function", fn, sent{"DELETE", fnURI, nil}},
		{"list_function_deployments", fn, sent{"GET", fnURI + "/deployments", nil}},
		{"rollback_function", with(fn, "deploymentId", "d1"), sent{"POST", fnURI + "/rollback", map[string]any{"deploymentId": "d1"}}},
		{"rollback_function", with(fn, "deploymentId", "d1", "removeRegistryAuth", true), sent{"POST", fnURI + "/rollback", map[string]any{"deploymentId": "d1", "registryAuth": nil}}},
		{"function_action", with(fn, "action", "suspend"), sent{"POST", fnURI + "/action", map[string]any{"action": "suspend"}}},
		{"get_function_logs", with(fn, "tail", float64(50)), sent{"GET", fnURI + "/logs?tail=50", nil}},
	})

	byName := map[string]toolDef{}
	for _, d := range clientTools {
		byName[d.name] = d
	}
	if got := len(clientFunctionTools); got != 9 {
		t.Errorf("%d function tools, want 9", got)
	}
	for _, later := range []string{"add_function_domain", "remove_function_domain", "build_function", "get_function_build_log",
		"list_github_installations", "refresh_github_installation", "disconnect_github_installation"} {
		if _, has := byName[later]; has {
			t.Errorf("tool %s names a route this portal does not have", later)
		}
	}
	for _, d := range clientFunctionTools {
		for _, p := range d.params {
			if p.name == "gpu" || p.name == "source" || p.name == "domains" {
				t.Errorf("%s offers %s, which the API refuses", d.name, p.name)
			}
		}
		// The caller token of a public endpoint is shown once, by the route that mints it: no tool calls it, so no
		// MCP result can carry a token.
		if strings.HasSuffix(d.path, "/token") {
			t.Errorf("%s mints a function's caller token", d.name)
		}
	}
	for _, name := range []string{"create_function", "update_function"} {
		has := map[string]bool{}
		for _, p := range byName[name].params {
			has[p.name] = true
		}
		if !has["exposure"] || !has["auth"] || !has["publicRateLimit"] {
			t.Errorf("%s does not take the public endpoint: %v", name, has)
		}
		if desc := networkParam.desc; strings.Contains(desc, "null removes") || !strings.Contains(desc, "{} removes them") {
			t.Errorf("the description of network says what no tool can send: %s", desc)
		}
		if !has["network"] {
			t.Errorf("%s does not take the outbound rules: %v", name, has)
		}
	}
	for _, d := range clientTools {
		if strings.Contains(d.path, "/functions/{fn}/token") {
			t.Errorf("tool %s calls the token route", d.name)
		}
	}

	h := testHandler()
	h.SetRoot(chi.NewRouter())
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "x.y.z"})
	if _, _, err := h.dispatch(ctx, byName["update_function"], with(fn, "registryAuth", auth, "removeRegistryAuth", true)); err == nil {
		t.Error("registryAuth together with removeRegistryAuth was sent")
	}
	if _, _, err := h.dispatch(ctx, byName["function_action"], with(fn, "action", "delete")); err == nil {
		t.Error("function_action took an action that is neither suspend nor resume")
	}

	// The three tools with a body refuse an argument they do not declare, by name and before anything is sent: the
	// API refuses a GPU or a hostname, and an argument that is dropped never reaches it. A null is no argument, and
	// a tool that is not strict drops what it does not declare, as every other tool does.
	for _, c := range []struct {
		tool, stray string
		args        map[string]any
	}{
		{"create_function", "gpu", map[string]any{"id": "p1", "name": "api", "image": "nginx:1", "gpu": float64(1)}},
		{"create_function", "domains", map[string]any{"id": "p1", "name": "api", "image": "nginx:1", "domains": []any{"shop.example.com"}}},
		{"update_function", "hostname", with(fn, "hostname", "shop.example.com")},
		{"rollback_function", "image", with(fn, "deploymentId", "d1", "image", "nginx:2")},
	} {
		if _, _, err := h.dispatch(ctx, byName[c.tool], c.args); err == nil || !strings.Contains(err.Error(), `unknown argument "`+c.stray+`"`) {
			t.Errorf("%s with %s: %v, want the argument refused by name", c.tool, c.stray, err)
		}
	}
	runToolCases(t, clientTools, []toolCase{
		{"update_function", with(fn, "port", float64(9000), "hostname", nil), sent{"PATCH", fnURI, map[string]any{"port": float64(9000)}}},
		{"get_function", with(fn, "gpu", float64(1)), sent{"GET", fnURI, nil}},
	})
}
