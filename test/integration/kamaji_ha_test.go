//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// SET_HA through the route: three control plane replicas where the platform's shared etcd has three members or an
// unknown number of them (then with a warning), refused where it is known to have fewer, and never back. Create with
// ha follows the same rule, and the project's service list says it before anybody asks.
func TestKubernetesHighAvailability(t *testing.T) {
	r := newQuotaRig(t, pgdoc.M{"servers": 5})
	ctx := context.Background()
	set := func(coll, id string, fields pgdoc.M) {
		t.Helper()
		if _, err := r.db.C(coll).SetByID(ctx, id, fields, nil); err != nil {
			t.Fatal(err)
		}
	}
	cluster := func(name string) (row, id string) {
		t.Helper()
		code, body := r.create(t, name, 1)
		var made struct {
			Data struct{ ID, ExternalID string } `json:"data"`
		}
		if _ = json.Unmarshal([]byte(body), &made); code != http.StatusOK || made.Data.ID == "" {
			t.Fatalf("create: %d %s", code, body)
		}
		return made.Data.ID, made.Data.ExternalID
	}
	setHA := func(row, data string) (int, string) {
		return r.call(http.MethodPost, "/project/p1/cloud/"+row+"/action", `{"action":"SET_HA","data":`+data+`}`)
	}
	replicas := func(id string) any {
		app, _ := r.kube.GetApplication(ctx, "", id)
		return app["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)["kamajiControlPlane"].(map[string]any)["replicas"]
	}
	createHA := func() (int, string) {
		return r.call(http.MethodPost, "/project/p1/cloud", `{"type":"KUBERNETES_CLUSTER","data":{"name":"ha","version":"1.35.10","ha":true,
			"nodeGroups":[{"name":"workers","flavorId":"s2-medium","count":1,"rootVolumeGiB":30}],"networkId":"v1"}}`)
	}
	services := func() string {
		_, body := r.call(http.MethodGet, "/project/p1/service", "")
		return body
	}
	const unknown, refused, nodes = "The portal does not know how many members", "High availability is not offered at this location yet", "The members of the store"

	row, id := cluster("one")
	if code, body := setHA(row, `{"ha":false}`); code != http.StatusBadRequest || !strings.Contains(body, "cannot be turned off") {
		t.Errorf("ha false: %d %s", code, body)
	}
	if code, body := setHA(row, `{}`); code != http.StatusBadRequest {
		t.Errorf("no ha: %d %s", code, body)
	}

	// The provider belongs to an installation whose etcd is known.
	set("externalService", "k8s", pgdoc.M{"config.platformInstallationId": "pi-1"})
	mustInsert(t, r.db, "platformInstallation", pgdoc.M{"_id": "pi-1", "serviceId": "pve", "status": pgdoc.M{"phase": "ready"}})
	for _, members := range []pgdoc.M{{"members": 1}, {"members": 2}, // a member is being added
		{"members": 3}, // a run asked for the third one and has not ended the step
		{"members": 3, "machines": 1, "nodes": 1}} { // all three stop with one machine
		set("platformInstallation", "pi-1", pgdoc.M{"status.etcd": members})
		if code, body := setHA(row, `{"ha":true}`); code != http.StatusConflict || !strings.Contains(body, refused) || replicas(id) != float64(1) {
			t.Errorf("%v: %d %s, replicas %v", members, code, body, replicas(id))
		}
		if code, body := createHA(); code != http.StatusConflict || !strings.Contains(body, refused) {
			t.Errorf("create on %v: %d %s", members, code, body)
		}
		if body := services(); !strings.Contains(body, `"kubernetesHA":{"available":false,"message":"`+refused) {
			t.Errorf("services on %v: %s", members, body)
		}
	}
	set("platformInstallation", "pi-1", pgdoc.M{"status.etcd": pgdoc.M{"members": 3, "machines": 3, "nodes": 2}})
	if body := services(); !strings.Contains(body, `"kubernetesHA":{"available":true,"message":"`+nodes) {
		t.Errorf("services on two physical nodes: %s", body)
	}
	set("platformInstallation", "pi-1", pgdoc.M{"status.etcd": pgdoc.M{"members": 3, "machines": 3, "nodes": 3}})
	if body := services(); !strings.Contains(body, `"kubernetesHA":{"available":true}`) {
		t.Errorf("services on three members: %s", body)
	}
	if code, body := setHA(row, `{"ha":true}`); code != http.StatusOK || strings.Contains(body, "warning") || replicas(id) != float64(3) {
		t.Errorf("three members: %d %s, replicas %v", code, body, replicas(id))
	}
	if code, body := setHA(row, `{"ha":true}`); code != http.StatusConflict || !strings.Contains(body, "three replicas already") {
		t.Errorf("again: %d %s", code, body)
	}

	// The change is in the audit trail, once: the refusals are not.
	deadline := time.Now().Add(5 * time.Second)
	for {
		n, err := r.db.C("auditEvent").Count(ctx, pgdoc.M{"action": "CLOUD_RESOURCE_ACTION", "resourceMetadata.verb": "SET_HA"})
		if err == nil && n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit events of SET_HA: %d (%v), want 1", n, err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// An installation whose runs recorded nothing, and a provider no installation registered: taken, and said.
	for name, owner := range map[string]string{"nothing recorded": "pi-1", "no installation": ""} {
		set("externalService", "k8s", pgdoc.M{"config.platformInstallationId": owner})
		if _, err := r.db.C("platformInstallation").SetByID(ctx, "pi-1", nil, []string{"status.etcd"}); err != nil {
			t.Fatal(err)
		}
		if body := services(); !strings.Contains(body, `"kubernetesHA":{"available":true,"message":"`+unknown) {
			t.Errorf("%s: services %s", name, body)
		}
		row, id := cluster("other")
		if code, body := setHA(row, `{"ha":true}`); code != http.StatusOK || !strings.Contains(body, `"warning":"`+unknown) || replicas(id) != float64(3) {
			t.Errorf("%s: %d %s, replicas %v", name, code, body, replicas(id))
		}
	}
	if code, body := createHA(); code != http.StatusOK {
		t.Errorf("create without a known etcd: %d %s", code, body)
	}
}
