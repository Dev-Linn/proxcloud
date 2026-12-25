package project

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// A simple zone does not connect Proxmox nodes: a cluster on it gets its workers on one node, and one that is on several
// gets no more (#1215). Three nodes hold the image, a worker asks for 8 GiB.
func TestKamajiOneNode(t *testing.T) {
	const three = "pve1=9201,pve2=9202,pve3=9203"
	type at = map[string]int
	type groups = []kamaji.GroupPlacement
	fixed := func(name string, n int, on at) kamaji.GroupPlacement { return placeGroup(name, n, three, on) }
	auto := func(least, most int, on, shares at) kamaji.GroupPlacement {
		g := placeGroup("workers", least, three, on)
		g.Autoscale, g.Max, g.PlacementMax = true, most, shares
		return g
	}
	with := func(g kamaji.GroupPlacement, memoryMiB int, image string) kamaji.GroupPlacement {
		g.MemoryMiB, g.Image = memoryMiB, image
		return g
	}
	simple := func() (bool, error) { return true, nil }
	connects := func() (bool, error) { return false, nil }
	unreadable := func() (bool, error) { return false, errors.New("500") }
	big, full, even := []int64{128, 128, 128}, []int64{4, 128, 128}, []int64{20, 20, 20}
	home, spread := fixed("workers", 2, at{"pve1": 2}), fixed("workers", 3, at{"pve1": 1, "pve2": 1, "pve3": 1})
	spreadMax := auto(1, 3, at{"pve1": 1}, at{"pve1": 1, "pve2": 1, "pve3": 1})

	for _, c := range []struct {
		name       string
		prev, next groups
		zone       func() (bool, error)
		mem        []int64
		running    at     // of the group "workers", which autoscales
		want       string // the shares of each group, and those of its maximum
		refuse     string
	}{
		{name: "create: the node with room for both groups", next: groups{fixed("workers", 3, nil), fixed("batch", 2, nil)}, zone: simple, mem: []int64{20, 64, 30}, want: "map[pve2:3] map[] map[pve2:2] map[]"},
		{name: "create: of two the one with the most room", next: groups{fixed("workers", 2, nil)}, zone: simple, mem: []int64{64, 64, 96}, want: "map[pve3:2] map[]"},
		{name: "create: the maximum counts", next: groups{auto(1, 6, nil, nil), fixed("batch", 1, nil)}, zone: simple, mem: []int64{40, 60, 40}, want: "map[pve2:1] map[pve2:6] map[pve2:1] map[]"},
		{name: "create: room on the site, not on one node", next: groups{fixed("workers", 3, nil)}, zone: simple, mem: even, refuse: "no node has this version's image and room for all of them"},
		{name: "create: another zone", next: groups{fixed("workers", 3, nil)}, zone: connects, mem: even, want: "map[pve1:1 pve2:1 pve3:1] map[]"},
		{name: "create: unreadable", next: groups{fixed("workers", 3, nil)}, zone: unreadable, mem: big, refuse: errPVEUnavailable.Msg},

		{name: "more workers", prev: groups{home}, next: groups{fixed("workers", 5, nil)}, zone: simple, mem: big, want: "map[pve1:5] map[]"},
		{name: "more workers, no room", prev: groups{home}, next: groups{fixed("workers", 5, nil)}, zone: simple, mem: full, refuse: "only 0 of 3 new workers fit"},
		{name: "more workers, the image is elsewhere", prev: groups{home}, next: groups{with(fixed("workers", 3, nil), 8192, "pve2=9202")}, zone: simple, mem: big, refuse: "does not have the group's image"},
		{name: "more workers, another zone", prev: groups{home}, next: groups{fixed("workers", 4, nil)}, zone: connects, mem: big, want: "map[pve1:2 pve2:1 pve3:1] map[]"},
		{name: "more workers, unreadable", prev: groups{home}, next: groups{fixed("workers", 3, nil)}, zone: unreadable, mem: big, refuse: errPVEUnavailable.Msg},
		{name: "a new group", prev: groups{home}, next: groups{home, fixed("batch", 2, nil)}, zone: simple, mem: big, want: "map[pve1:2] map[] map[pve1:2] map[]"},
		{name: "a higher maximum", prev: groups{auto(1, 2, at{"pve1": 1}, at{"pve1": 2})}, next: groups{auto(1, 5, nil, nil)}, zone: simple, mem: big, running: at{"pve1": 1}, want: "map[pve1:1] map[pve1:5]"},
		{name: "a higher maximum, no room", prev: groups{auto(1, 2, at{"pve1": 1}, at{"pve1": 2})}, next: groups{auto(1, 5, nil, nil)}, zone: simple, mem: full, running: at{"pve1": 1}, refuse: "for its maximum of 5"},
		{name: "a higher minimum in the room it holds, unreadable", prev: groups{spreadMax}, next: groups{auto(2, 3, nil, nil)}, zone: unreadable, mem: big, running: at{"pve1": 1}, refuse: errPVEUnavailable.Msg},
		{name: "a larger flavor alone, another zone", prev: groups{auto(1, 3, at{"pve1": 1}, at{"pve1": 3})}, next: groups{with(auto(1, 3, nil, nil), 16384, three)}, zone: connects, mem: []int64{4, 64, 64}, running: at{"pve1": 1}, want: "map[pve1:1] map[pve1:1 pve2:1 pve3:1]"},
		{name: "a larger flavor alone", prev: groups{auto(1, 3, at{"pve1": 1}, at{"pve1": 3})}, next: groups{with(auto(1, 3, nil, nil), 16384, three)}, zone: simple, mem: big, running: at{"pve1": 1}, want: "map[pve1:1] map[pve1:3]"},
		{name: "a larger flavor alone, no room", prev: groups{auto(1, 3, at{"pve1": 1}, at{"pve1": 3})}, next: groups{with(auto(1, 3, nil, nil), 16384, three)}, zone: simple, mem: []int64{4, 64, 64}, running: at{"pve1": 1}, refuse: "only 0 of 2 new workers fit for its maximum of 3"},
		{name: "spread, a larger flavor", prev: groups{spreadMax}, next: groups{with(auto(1, 3, nil, nil), 16384, three)}, zone: simple, mem: []int64{4, 64, 64}, running: at{"pve1": 1}, want: "map[pve1:1] map[pve1:1 pve2:1 pve3:1]"},
		{name: "a larger flavor alone, unreadable", prev: groups{auto(1, 3, at{"pve1": 1}, at{"pve1": 3})}, next: groups{with(auto(1, 3, nil, nil), 16384, three)}, zone: unreadable, mem: []int64{4, 64, 64}, running: at{"pve1": 1}, refuse: errPVEUnavailable.Msg},
		{name: "a larger flavor and a higher maximum", prev: groups{auto(1, 3, at{"pve1": 1}, at{"pve1": 3})}, next: groups{with(auto(1, 4, nil, nil), 16384, three)}, zone: simple, mem: big, running: at{"pve1": 1}, want: "map[pve1:1] map[pve1:4]"},
		{name: "another name", prev: groups{home}, next: groups{fixed("batch", 2, nil)}, zone: simple, mem: big, want: "map[pve1:2] map[]"},
		{name: "another name, unreadable", prev: groups{home}, next: groups{fixed("batch", 2, nil)}, zone: unreadable, mem: big, refuse: errPVEUnavailable.Msg},
		{name: "a version whose image is elsewhere", prev: groups{home}, next: groups{with(home, 8192, "pve2=9202,pve3=9203")}, zone: simple, mem: big, refuse: "does not have the group's image"},
		{name: "fewer workers of another variant, whose image is elsewhere", prev: groups{home}, next: groups{with(fixed("workers", 1, nil), 8192, "pve2=9202,pve3=9203")}, zone: simple, mem: big, refuse: "does not have the group's image"},
		{name: "a version whose image is elsewhere, another zone", prev: groups{home}, next: groups{with(home, 8192, "pve2=9202,pve3=9203")}, zone: connects, mem: big, want: "map[pve2:1 pve3:1] map[]"},
		{name: "a version whose image is elsewhere, unreadable", prev: groups{home}, next: groups{with(home, 8192, "pve2=9202,pve3=9203")}, zone: unreadable, mem: big, refuse: errPVEUnavailable.Msg},
		{name: "a version whose image is on the node, unreadable", prev: groups{home}, next: groups{with(home, 8192, "pve1=9201,pve2=9202")}, zone: unreadable, mem: full, want: "map[pve1:2] map[]"},

		{name: "spread, more workers", prev: groups{spread}, next: groups{fixed("workers", 4, nil)}, zone: simple, mem: big, refuse: errKamajiSpread.Msg},
		{name: "spread, a new group", prev: groups{spread}, next: groups{spread, fixed("batch", 1, nil)}, zone: simple, mem: big, refuse: errKamajiSpread.Msg},
		{name: "spread, a higher maximum", prev: groups{spreadMax}, next: groups{auto(1, 4, nil, nil)}, zone: simple, mem: big, running: at{"pve1": 1}, refuse: errKamajiSpread.Msg},
		{name: "spread, a higher minimum in the room it holds", prev: groups{spreadMax}, next: groups{auto(2, 3, nil, nil)}, zone: simple, mem: big, running: at{"pve1": 1}, refuse: errKamajiSpread.Msg},
		{name: "spread, another name", prev: groups{spread}, next: groups{fixed("batch", 3, nil)}, zone: simple, mem: big, want: "map[pve1:1 pve2:1 pve3:1] map[]"},
		{name: "spread, another name for the last group, sent first", prev: groups{spread, fixed("one", 1, at{"pve1": 1})}, next: groups{fixed("batch", 1, nil), spread}, zone: simple, mem: []int64{64, 64, 128}, want: "map[pve3:1] map[] map[pve1:1 pve2:1 pve3:1] map[]"},
		{name: "spread, two other names, the smaller group first", prev: groups{spread, fixed("web", 1, at{"pve1": 1})}, next: groups{fixed("frontend", 1, nil), fixed("services", 3, nil)}, zone: simple, mem: []int64{64, 64, 128}, want: "map[pve3:1] map[] map[pve1:1 pve2:1 pve3:1] map[]"},
		{name: "spread, a maximum above the configured one, inside the shares of busy workers", prev: groups{auto(1, 1, at{"pve1": 1}, at{"pve1": 1, "pve2": 1, "pve3": 1})}, next: groups{auto(1, 2, nil, nil)}, zone: simple, mem: big, running: at{"pve1": 1, "pve2": 1, "pve3": 1}, refuse: errKamajiSpread.Msg},
		{name: "spread, another name, unreadable", prev: groups{spread}, next: groups{fixed("batch", 3, nil)}, zone: unreadable, mem: big, want: "map[pve1:1 pve2:1 pve3:1] map[]"},
		{name: "spread, another name and more workers", prev: groups{spread}, next: groups{fixed("batch", 4, nil)}, zone: simple, mem: big, refuse: errKamajiSpread.Msg},
		{name: "spread, another name and a new group", prev: groups{spread}, next: groups{fixed("batch", 3, nil), fixed("extra", 1, nil)}, zone: simple, mem: big, refuse: errKamajiSpread.Msg},
		{name: "spread, more workers, another zone", prev: groups{spread}, next: groups{fixed("workers", 4, nil)}, zone: connects, mem: big, want: "map[pve1:2 pve2:1 pve3:1] map[]"},
		{name: "spread, fewer workers", prev: groups{spread}, next: groups{fixed("workers", 1, nil)}, zone: simple, mem: full, want: "map[pve3:1] map[]"},
		{name: "spread, the size that runs", prev: groups{spreadMax}, next: groups{fixed("workers", 2, nil)}, zone: simple, mem: full, running: at{"pve1": 1, "pve2": 1}, want: "map[pve1:1 pve2:1] map[]"},
		{name: "spread, a new version", prev: groups{spread}, next: groups{with(spread, 8192, "pve1=9301,pve2=9302")}, zone: simple, mem: big, want: "map[pve1:2 pve2:1] map[]"},
		{name: "spread, fewer workers, unreadable", prev: groups{spread}, next: groups{fixed("workers", 2, nil)}, zone: unreadable, mem: big, want: "map[pve2:1 pve3:1] map[]"},
	} {
		var rendered []any
		for _, g := range c.next {
			m := map[string]any{"name": g.Name, "machineFlavor": g.Flavor, "machineCount": g.Count, "machineCores": g.Cores, "machineMemoryMiB": g.MemoryMiB,
				"machineImageId": g.Image, "machineRootVolume": map[string]any{"diskSize": g.DiskGiB}}
			if g.Autoscale {
				m["autoscale"], m["machineCountMax"] = true, g.Max
			}
			rendered = append(rendered, m)
		}
		live := func() (now, most, unready map[string]map[string]int, err error) {
			now = map[string]map[string]int{"workers": c.running}
			return now, now, nil, nil
		}
		err := kamajiApplyPlacement(c.prev, rendered, func() (*kamajiCapacity, *httpx.HTTPError) { return placeSite(c.mem...), nil }, nil, nil, live, c.zone)
		if c.refuse != "" {
			if err == nil || !strings.Contains(err.Error(), c.refuse) || strings.Contains(err.Error(), "pve") {
				t.Errorf("%s: %v, want a refusal with %q that names no node", c.name, err, c.refuse)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		var got []string
		for _, g := range kamaji.GroupPlacements(map[string]any{"nodeGroups": rendered}) {
			for _, m := range []at{maps.Clone(g.Placement), maps.Clone(g.PlacementMax)} {
				maps.DeleteFunc(m, func(_ string, n int) bool { return n == 0 })
				got = append(got, fmt.Sprint(m))
			}
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%s: %s, want %s", c.name, s, c.want)
		}
	}
}

// Where the workers of a cluster are, for the operator's list of clusters that are spread over nodes.
func TestKamajiWorkerNodes(t *testing.T) {
	vm := func(tag, node string) pve.ClusterResource {
		return pve.ClusterResource{Type: "qemu", Node: node, Tags: "proxcloud;pc-k8s-" + tag}
	}
	vms := []pve.ClusterResource{vm("c1", "pve2"), vm("c1", "pve2"), vm("c2", "pve1"), vm("c2", "pve3"), {Type: "qemu", Node: "pve9"}}
	auto := map[string]any{"nodeGroups": []any{map[string]any{"name": "burst", "autoscale": true, "machinePlacementMax": map[string]any{"pve1": 2, "pve3": 0}}}}
	for _, c := range []struct {
		id     string
		values map[string]any
		want   string
	}{
		{"c1", nil, "[pve2]"},
		{"c1", auto, "[pve1 pve2]"}, // where the autoscaler may make one
		{"c2", nil, "[pve1 pve3]"},
		{"c3", auto, "[]"}, // its workers are on another provider
	} {
		if got := fmt.Sprint(kamajiWorkerNodes(kamaji.ClusterValues{ID: c.id, Values: c.values}, vms)); got != c.want {
			t.Errorf("%s: %s, want %s", c.id, got, c.want)
		}
	}
}
