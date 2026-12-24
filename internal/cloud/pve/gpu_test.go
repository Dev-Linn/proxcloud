package pve

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func TestGPUTagRoundTrip(t *testing.T) {
	if a, n := gpuFromTags(JoinTags(TagManaged, GPUTag("nvidia-p40", 2))); a != "nvidia-p40" || n != 2 {
		t.Fatalf("got %q %d", a, n)
	}
	if a, _ := gpuFromTags("proxcloud;fl-x"); a != "" {
		t.Fatal("no gpu tag must parse empty")
	}
	specs := GPUSpecsFromTags(JoinTags(GPUTag("nvidia-p40", 3)))
	if specs["pci_passthrough:alias"] != "nvidia-p40:3" {
		t.Fatalf("extra_specs = %v", specs)
	}
}

// One mapping PER CARD (the homelab shape) sharing one alias: availability must
// count each mapping once, and a card held by ANY vm (including one created
// outside proxcloud) must not be offered.
func TestGPUInventoryPerCardMappings(t *testing.T) {
	_, c := fakePVE(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /api2/json/cluster/mapping/pci": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"data":[
				{"id":"gpu1","map":["id=10de:1b38,iommugroup=11,node=pve,path=0000:18:00.0"]},
				{"id":"gpu2","map":["id=10de:1b38,iommugroup=9,node=pve,path=0000:3b:00.0"]},
				{"id":"gpu3","map":["id=10de:1b38,iommugroup=21,node=pve,path=0000:86:00.0"]},
				{"id":"other","map":["id=8086:0001,node=pve,path=0000:01:00.0"]}
			]}`)
		},
		"GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"data":[
				{"id":"qemu/200","type":"qemu","vmid":200,"node":"pve","status":"running"},
				{"id":"qemu/9999","type":"qemu","vmid":9999,"node":"pve","status":"stopped","template":1}
			]}`)
		},
		// an OPS vm (no proxcloud tag) already holds gpu2
		"GET /api2/json/nodes/pve/qemu/200/config": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"data":{"hostpci0":"mapping=gpu2,pcie=1","cores":8}}`)
		},
	})
	s := &Service{C: c, ServiceID: "svc", PoolPrefix: "tp-"}
	aliasOf := aliases(map[string]string{"gpu1": "nvidia-p40", "gpu2": "nvidia-p40", "gpu3": "nvidia-p40"})
	cards, err := s.GPUCards(context.Background(), "nvidia-p40", aliasOf, nil)
	if err != nil {
		t.Fatal(err)
	}
	if total, free := cards.Count("nvidia-p40"); total != 3 || free != 2 {
		t.Fatalf("%d of %d free, want 2 of 3 (gpu2 held by an ops VM)", free, total)
	}
	if got := cards.Sets("nvidia-p40", 2, false)["pve"].MappingIDs(); !slices.Equal(got, []string{"gpu1", "gpu3"}) {
		t.Fatalf("picked %v", got)
	}
	// More than is free, or a node without cards, has no set.
	if sets := cards.Sets("nvidia-p40", 3, false); len(sets) != 0 {
		t.Fatalf("3 of 2 free cards: %v", sets)
	}
}

func aliases(m map[string]string) GPUAliasFunc { return func(id string) string { return m[id] } }
