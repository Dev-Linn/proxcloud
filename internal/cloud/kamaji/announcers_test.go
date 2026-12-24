package kamaji

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Which node groups announce the addresses of a cluster's own MetalLB when only fixed ones shall (#1206).
func TestAnnouncers(t *testing.T) {
	type at = map[string]int
	fixed := func(name string, n int, more ...string) map[string]any {
		g := map[string]any{"name": name, "machineCount": n}
		if len(more) > 0 {
			g["taints"] = []any{map[string]any{"key": "dedicated", "effect": more[0]}}
		}
		return g
	}
	auto := map[string]any{"name": "burst", "machineCount": 1, "autoscale": true, "machineCountMax": 5}
	labelled := fixed("web", 2)
	labelled["nodeLabels"] = map[string]any{labelNodeGroup: "mine"}
	for _, c := range []struct {
		name   string
		groups []any
		named  []string
		ready  at // nil: an edit
		want   []string
	}{
		{"two fixed nodes are ready", []any{fixed("web", 2), auto}, nil, at{"web": 2, "burst": 1}, []string{"web"}},
		{"two groups of one", []any{fixed("web", 1), auto, fixed("db", 1)}, nil, at{"web": 1, "db": 1}, []string{"web", "db"}},
		{"one fixed node", []any{fixed("web", 1), auto}, nil, at{"web": 1}, nil},
		{"a second one is still being made", []any{fixed("web", 2), auto}, nil, at{"web": 1}, nil},
		{"nothing autoscales", []any{fixed("web", 3)}, []string{"web"}, at{"web": 3}, nil},
		{"only autoscaled groups", []any{auto}, nil, at{"burst": 5}, nil},
		{"one of two is away", []any{fixed("web", 2), auto}, []string{"web"}, at{"web": 1}, []string{"web"}},
		{"all named are away", []any{fixed("web", 2), auto}, []string{"web"}, at{"web": 0, "burst": 1}, nil},
		{"a new group is ready", []any{fixed("web", 2), auto, fixed("db", 1)}, []string{"web"}, at{"web": 2, "db": 1}, []string{"web", "db"}},
		{"a taint keeps the speaker off", []any{fixed("web", 2, "NoSchedule"), auto}, nil, at{"web": 2}, nil},
		{"a soft taint does not", []any{fixed("web", 2, "PreferNoSchedule"), auto}, nil, at{"web": 2}, []string{"web"}},
		{"nodes under another group label", []any{labelled, auto}, nil, at{"web": 2}, nil},

		{"edit: as it was", []any{fixed("web", 2), auto}, []string{"web"}, nil, []string{"web"}},
		{"edit: a new group waits until it is ready", []any{fixed("web", 2), auto, fixed("db", 2)}, []string{"web"}, nil, []string{"web"}},
		{"edit: another name, whose nodes are not made yet", []any{fixed("front", 2), auto}, []string{"web"}, nil, nil},
		{"edit: down to one", []any{fixed("web", 1), auto}, []string{"web"}, nil, nil},
		{"edit: the group autoscales now", []any{map[string]any{"name": "web", "machineCount": 2, "autoscale": true, "machineCountMax": 4}, fixed("db", 2)}, []string{"web"}, nil, nil},
	} {
		metallb := map[string]any{"fixedNodesAnnounce": true}
		values := map[string]any{"nodeGroups": c.groups, "proxmox": map[string]any{"metallb": metallb}}
		if len(c.named) > 0 {
			var selectors []any
			for _, g := range c.named {
				selectors = append(selectors, map[string]any{"matchLabels": map[string]any{labelNodeGroup: g}})
			}
			metallb["nodeSelectors"] = selectors
		}
		changed := SettleAnnouncers(values, c.ready)
		if got := Announcing(values); !slices.Equal(got, c.want) || changed == slices.Equal(c.named, c.want) {
			t.Errorf("%s: %v (changed %v), want %v", c.name, got, changed, c.want)
		}
		metallb["fixedNodesAnnounce"] = false
		if SettleAnnouncers(values, c.ready); Announcing(values) != nil {
			t.Errorf("%s: switched off: %v", c.name, metallb)
		}
	}
}

// The pass that knows which nodes are Ready names the groups, in one write, and only for a cluster that chose it.
func TestSettleNamesTheAnnouncers(t *testing.T) {
	group := asGroup("pve1=9200", 1, 3, map[string]int{"pve1": 1}, map[string]int{"pve1": 3})
	web := map[string]any{"name": "web", "machineImageId": "pve1=9200", "machineCount": float64(2)}
	webMD := asMD("pve1", 2, 2)
	webMD["metadata"] = map[string]any{"name": asID + "-web-pve1", "labels": map[string]any{labelClusterName: asID, labelNodeGroup: "web"}}
	for _, on := range []bool{true, false} {
		app := asApp(nil, time.Now(), group, web)
		dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)["proxmox"] = map[string]any{"metallb": map[string]any{"fixedNodesAnnounce": on}}
		api, svc := asService(app, asMD("pve1", 1, 1), webMD)
		for range 2 {
			if _, err := svc.SyncProvider("r", asProject).List(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		want, writes := []string{"web"}, 1
		if !on {
			want, writes = nil, 0
		}
		if got := Announcing(api.values()); !slices.Equal(got, want) || api.writes != writes {
			t.Errorf("on %v: %v after %d writes, want %v after %d", on, got, api.writes, want, writes)
		}
	}
}

// The chart writes the nodes that announce into the cluster's L2Advertisement, and nothing else changes with them.
func TestChartAnnouncers(t *testing.T) {
	selectors := `[{"matchLabels":{"proxcloud.io/node-group":"web"}}]`
	split := func(values string) (config string, rest []map[string]any) {
		objs := mustRenderCluster(t, values)
		config = digStr(find(objs, "Secret", asID+"-metallb-config"), "stringData", "metallb.yaml")
		return strings.TrimSpace(config), slices.DeleteFunc(objs, func(o map[string]any) bool { return digStr(o, "metadata", "name") == asID+"-metallb-config" })
	}
	every, before := split(placementValues(autoscaledGroup))
	named, after := split(placementValues(autoscaledGroup) + "proxmox: {metallb: {nodeSelectors: " + selectors + "}}\n")
	if strings.Contains(every, "nodeSelectors") || named != every+"\n  nodeSelectors: "+selectors {
		t.Errorf("without nodes named:\n%s\nwith them:\n%s", every, named)
	}
	if len(before) == 0 || !reflect.DeepEqual(before, after) {
		t.Error("another object changes with the nodes that announce")
	}
}
