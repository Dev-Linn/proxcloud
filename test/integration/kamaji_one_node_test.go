//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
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

	r.pve2, r.pve3, r.zone = false, false, "vlan"
	three, threeID, code, body := r.make("three", workers(1))
	want("create, a site of one node", threeID, code, body, "pve1:1")
	r.zone = "unreadable"
	code, body = r.edit(three, workers(2))
	want("more workers on a site of one node, which reads no zone", threeID, code, body, "pve1:2")
}
