//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// #1215: a simple zone does not connect Proxmox nodes. On such a network a cluster is made on one node and stays there, one
// that is on several gets no more workers, and in a vlan zone the workers are spread as before.
func TestClusterInASimpleZoneStaysOnOneNode(t *testing.T) {
	r := newScaleRig(t, nil)
	r.pve2, r.pve3 = true, true
	r.usedGiB = 100 // on pve1: pve2 is the first of the two with the most room
	r.set("externalService", "k8s", pgdoc.M{"config.cluster": pgdoc.M{"versions": pgdoc.M{
		"1.35.10": "pve1=9200,pve2=9201,pve3=9202", "1.36.1": "pve1=9200,pve2=9201,pve3=9202"}}})
	workers := func(n int) string {
		return fmt.Sprintf(`{"name":"workers","flavorId":"s2-medium","count":%d,"rootVolumeGiB":30}`, n)
	}
	want := func(what, id string, code int, body, shares string) {
		t.Helper()
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", what, code, body)
		}
		if got := fmt.Sprint(kamaji.GroupPlacements(r.values(id))[0].Placement); got != "map["+shares+"]" {
			t.Errorf("%s: %s, want %s", what, got, shares)
		}
	}
	refused := func(what string, code int, body string, status int, text string) {
		t.Helper()
		if code != status || !strings.Contains(body, text) {
			t.Errorf("%s: %d %s, want %d %q", what, code, body, status, text)
		}
	}

	r.zone = "simple"
	one, oneID, code, body := r.make("one", workers(3))
	want("create, simple", oneID, code, body, "pve2:3")
	code, body = r.edit(one, workers(4))
	want("more workers, simple", oneID, code, body, "pve2:4")

	r.zone = "vlan"
	two, twoID, code, body := r.make("two", workers(3))
	want("create, vlan", twoID, code, body, "pve1:1 pve2:1 pve3:1")
	code, body = r.edit(two, workers(4))
	want("more workers, vlan", twoID, code, body, "pve1:1 pve2:1 pve3:2")

	r.zone = "simple"
	code, body = r.edit(two, workers(5))
	refused("more workers on a spread cluster", code, body, http.StatusConflict, "Create a new cluster")
	code, body = r.edit(two, strings.Replace(workers(4), "workers", "batch", 1))
	want("another name on a spread cluster", twoID, code, body, "pve1:1 pve2:1 pve3:2")
	code, body = r.edit(two, workers(4))
	want("the old name again", twoID, code, body, "pve1:1 pve2:1 pve3:2")
	code, body = r.call(http.MethodPost, "/project/p1/cloud/"+two+"/action", `{"action":"UPGRADE","data":{"version":"1.36.1"}}`)
	want("a new version of a spread cluster", twoID, code, body, "pve1:1 pve2:1 pve3:2")

	r.zone = "unreadable"
	code, body = r.edit(one, workers(5))
	refused("more workers, unreadable", code, body, http.StatusServiceUnavailable, "proxmox cluster unavailable")
	r.zone = "simple"
	auto, autoID, code, body := r.make("auto", scaled("s2-medium", 1, 3))
	want("create a group that autoscales, simple", autoID, code, body, "pve3:1")
	r.zone = "unreadable"
	code, body = r.edit(auto, scaled("s2-medium", 2, 3))
	refused("a higher minimum in the room the maximum holds, unreadable", code, body, http.StatusServiceUnavailable, "proxmox cluster unavailable")
	code, body = r.edit(two, workers(3))
	want("fewer workers, unreadable", twoID, code, body, "pve1:1 pve2:1 pve3:1")

	// A larger flavor and a version whose image is on other nodes do not take the cluster to them.
	r.zone = "simple"
	code, body = r.edit(auto, scaled("s2-big", 1, 4))
	want("a larger flavor and maximum", autoID, code, body, "pve3:1")
	if got := fmt.Sprint(kamaji.GroupPlacements(r.values(autoID))[0].PlacementMax); got != "map[pve3:4]" {
		t.Errorf("the maximum after a larger flavor: %s, want all of it on pve3", got)
	}
	r.set("externalService", "k8s", pgdoc.M{"config.cluster": pgdoc.M{"versions": pgdoc.M{
		"1.35.10": "pve1=9200,pve2=9201,pve3=9202", "1.36.1": "pve1=9200,pve3=9202"}}})
	code, body = r.call(http.MethodPost, "/project/p1/cloud/"+one+"/action", `{"action":"UPGRADE","data":{"version":"1.36.1"}}`)
	refused("a version whose image is not on the cluster's node", code, body, http.StatusConflict, "does not have the group's image")
	want("after the refusal", oneID, http.StatusOK, "", "pve2:4")

	// Once the node has left the versions, a group there goes on with the image it runs, and a new one is refused.
	r.set("externalService", "k8s", pgdoc.M{"config.cluster": pgdoc.M{"versions": pgdoc.M{
		"1.35.10": "pve1=9200,pve3=9202", "1.36.1": "pve1=9200,pve3=9202"}}})
	code, body = r.edit(one, workers(3))
	want("fewer workers, the node left the versions", oneID, code, body, "pve2:3")
	code, body = r.edit(one, workers(4))
	want("more workers, the node left the versions", oneID, code, body, "pve2:4")
	code, body = r.edit(one, workers(4)+","+strings.Replace(workers(1), "workers", "batch", 1))
	refused("a new group, the node left the versions", code, body, http.StatusConflict, "does not have the group's image")

	// The operator's list names the spread cluster alone, and nothing in a zone that connects the nodes.
	vm := func(id, node string) string {
		return fmt.Sprintf(`,{"type":"qemu","vmid":%d,"node":%q,"tags":"proxcloud;pc-k8s-%s"}`, 100+len(r.vms), node, id)
	}
	for _, at := range [][2]string{{oneID, "pve2"}, {oneID, "pve2"}, {twoID, "pve1"}, {twoID, "pve3"}} {
		r.vms += vm(at[0], at[1])
	}
	spread := func() (string, error) {
		es, err := externalservice.NewService(externalservice.NewRepo(r.db), nil).Get(context.Background(), "k8s")
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.h.SpreadClusters(context.Background(), es, kamaji.NewWithAPI(r.kube, es.KamajiConfig(), es.ID))
		return fmt.Sprint(got), err
	}
	if got, err := spread(); err != nil || got != fmt.Sprintf("map[%s:[pve1 pve3]]", twoID) {
		t.Errorf("spread clusters: %s %v", got, err)
	}
	r.zone = "vlan"
	if got, err := spread(); err != nil || got != "map[]" {
		t.Errorf("spread clusters, vlan: %s %v", got, err)
	}
	for _, r.zone = range []string{"unreadable", "unlisted"} {
		if got, err := spread(); err == nil || got != "map[]" {
			t.Errorf("spread clusters, %s: %s %v, want an error", r.zone, got, err)
		}
	}

	r.pve2, r.pve3, r.zone = false, false, "vlan"
	three, threeID, code, body := r.make("three", workers(1))
	want("create, a site of one node", threeID, code, body, "pve1:1")
	r.zone = "unreadable"
	code, body = r.edit(three, workers(2))
	want("more workers on a site of one node, which reads no zone", threeID, code, body, "pve1:2")
}
