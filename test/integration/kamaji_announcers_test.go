//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
)

// #1206: the choice that only nodes of fixed node groups announce the cluster's own MetalLB addresses. Off for a new cluster,
// refused on a chart that does not read it, in effect as soon as two fixed nodes are Ready, and kept off nodes that an edit
// has only asked for.
func TestFixedNodesAnnounce(t *testing.T) {
	r := newScaleRig(t, nil)
	r.pin(kamaji.AnnouncersChartVersion)
	group := func(name string, n int) string {
		return fmt.Sprintf(`{"name":%q,"flavorId":"s2-medium","count":%d,"rootVolumeGiB":30}`, name, n)
	}
	burst := strings.Replace(scaled("s2-medium", 1, 3), "workers", "burst", 1)
	rowID, id, code, body := r.make("one", group("base", 2)+","+burst)
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	set := func(rowID, data string) (int, string) {
		return r.call(http.MethodPost, "/project/p1/cloud/"+rowID+"/action", `{"action":"SET_FIXED_NODES_ANNOUNCE","data":`+data+`}`)
	}
	want := func(what string, code int, body string, chosen bool, groups ...string) {
		t.Helper()
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", what, code, body)
		}
		if v := r.values(id); kamaji.FixedNodesAnnounce(v) != chosen || !slices.Equal(kamaji.Announcing(v), groups) {
			t.Errorf("%s: chosen %v, %v, want %v, %v", what, kamaji.FixedNodesAnnounce(v), kamaji.Announcing(v), chosen, groups)
		}
	}
	want("a new cluster", code, body, false)
	code, body = set(rowID, `{"enabled":true}`)
	want("on, before a node is ready", code, body, true)
	r.kube.mds = []map[string]any{{
		"metadata": map[string]any{"name": id + "-base-pve1", "labels": map[string]any{"cluster.x-k8s.io/cluster-name": id, "proxcloud.io/node-group": "base"}},
		"spec":     map[string]any{"replicas": 2.0}, "status": map[string]any{"replicas": 2.0, "readyReplicas": 2.0},
	}}
	code, body = set(rowID, `{"enabled":true}`)
	want("on, two ready", code, body, true, "base")
	cr, err := cloud.NewRepo(r.db).FindByID(context.Background(), rowID)
	if c, _ := cr.Data["cluster"].(map[string]any); err != nil || c["fixed_nodes_announce"] != true || fmt.Sprint(c["announcing_groups"]) != "[base]" {
		t.Errorf("the row: %v %v", c, err)
	}
	code, body = r.edit(rowID, group("base", 2)+","+burst+","+group("more", 2))
	want("a new group whose nodes are not made yet", code, body, true, "base")
	r.kube.mds = nil // the fake deletes no object of the old group
	code, body = r.edit(rowID, group("other", 2)+","+burst)
	want("the group is gone", code, body, true)
	code, body = set(rowID, `{"enabled":false}`)
	want("off", code, body, false)
	if cr, err = cloud.NewRepo(r.db).FindByID(context.Background(), rowID); err != nil {
		t.Fatal(err)
	}
	if c, _ := cr.Data["cluster"].(map[string]any); c["id"] != id || c["fixed_nodes_announce"] != nil || c["announcing_groups"] != nil {
		t.Errorf("the row after off: %v", c)
	}

	if code, body = set(rowID, `{}`); code != http.StatusBadRequest {
		t.Errorf("no value: %d %s", code, body)
	}
	r.pin(kamaji.AutoscaleChartVersion)
	old, _, _, _ := r.make("old", group("base", 1))
	if code, body = set(old, `{"enabled":true}`); code != http.StatusConflict || !strings.Contains(body, "newer platform version") {
		t.Errorf("an older chart: %d %s", code, body)
	}
}
