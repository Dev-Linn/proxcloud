package pve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// card is a scanned card of model m on node n: bus "16" on socket 0 below switch or root port sw.
func card(bus string, socket int, sw string) GPUSlot {
	addr := "0000:" + bus + ":00.0"
	return GPUSlot{MappingID: "gpu-" + bus, Node: "n", Alias: "m", Addrs: []string{addr}, Socket: socket, At: "pci0000:00/0000:" + sw + "/" + addr}
}

// eightCards is a machine with two sockets and four switches: (03 04) (43 44) on socket 0, (85 86) (c6 c7) on socket 1.
func eightCards() GPUCards {
	return GPUCards{card("03", 0, "01:00.0"), card("04", 0, "01:00.0"), card("43", 0, "41:00.0"), card("44", 0, "41:00.0"),
		card("85", 1, "81:00.0"), card("86", 1, "81:00.0"), card("c6", 1, "c1:00.0"), card("c7", 1, "c1:00.0")}
}

// sockets are A0, A1, … on the sockets given, each below a root port of its own.
func onSockets(of ...int) (out GPUCards) {
	for i, s := range of {
		bus := fmt.Sprintf("a%d", i)
		out = append(out, card(bus, s, fmt.Sprintf("0%d:00.0", i)))
	}
	return out
}

func buses(s GPUSet) string {
	var out []string
	for _, id := range s.MappingIDs() {
		out = append(out, strings.TrimPrefix(id, "gpu-"))
	}
	return strings.Join(out, " ")
}

// crossings counts the changes of socket along the closed ring of a set.
func crossings(s GPUSet) (n int) {
	for i, c := range s.Slots {
		if c.Socket != s.Slots[(i+1)%len(s.Slots)].Socket {
			n++
		}
	}
	return n
}

func TestChooseGPUsOnAnEmptyNode(t *testing.T) {
	for _, tt := range []struct {
		name  string
		cards GPUCards
		n     int
		want  string
		cross int
	}{
		{"8 cards", eightCards(), 1, "03", 0},
		{"8 cards", eightCards(), 2, "03 04", 0},
		{"8 cards", eightCards(), 3, "03 04 43", 0},
		{"8 cards", eightCards(), 4, "03 04 43 44", 0},
		{"8 cards", eightCards(), 5, "03 04 43 85 86", 2},
		{"8 cards", eightCards(), 6, "03 04 43 85 86 c6", 2},
		{"8 cards", eightCards(), 8, "03 04 43 44 85 86 c6 c7", 2},
		{"2+2", onSockets(0, 0, 1, 1), 1, "a0", 0},
		{"2+2", onSockets(0, 0, 1, 1), 2, "a0 a1", 0},
		{"2+2", onSockets(0, 0, 1, 1), 3, "a0 a1 a2", 2},
		{"2+2", onSockets(0, 0, 1, 1), 4, "a0 a1 a2 a3", 2},
		{"3+1", onSockets(0, 0, 0, 1), 1, "a3", 0},
		{"3+1", onSockets(0, 0, 0, 1), 2, "a0 a1", 0},
		{"3+1", onSockets(0, 0, 0, 1), 3, "a0 a1 a2", 0},
		{"3+1", onSockets(0, 0, 0, 1), 4, "a0 a1 a2 a3", 2},
		{"unknown places", onSockets(-1, -1, -1, -1), 2, "a0 a1", 0},
	} {
		got, ok := tt.cards.Sets("m", tt.n, false)["n"]
		if !ok || buses(got) != tt.want || crossings(got) != tt.cross {
			t.Errorf("%s, %d: %q with %d crossings, want %q with %d", tt.name, tt.n, buses(got), crossings(got), tt.want, tt.cross)
		}
	}
	for _, n := range []int{0, 9} {
		if got, ok := eightCards().Sets("m", n, false)["n"]; ok {
			t.Errorf("%d of 8 cards: %q", n, buses(got))
		}
	}
}

// Servers one after the other: a broken pair is finished before a whole one is broken, and a node fills up without a
// split when that is possible.
func TestChooseGPUsInTurn(t *testing.T) {
	for _, tt := range []struct {
		sizes []int
		want  string
	}{
		{[]int{1, 2, 1, 4}, "03|43 44|04|85 86 c6 c7"},
		{[]int{2, 3, 3}, "03 04|85 86 c6|43 44 c7"},
	} {
		cards, got := eightCards(), []string{}
		for _, n := range tt.sizes {
			set := cards.Sets("m", n, false)["n"]
			got = append(got, buses(set))
			for _, id := range set.MappingIDs() {
				cards.hold("n", []hostPCIDev{{mapping: id}}, GPUHolder{VMID: 1})
			}
		}
		if strings.Join(got, "|") != tt.want {
			t.Errorf("%v: %v, want %s", tt.sizes, got, tt.want)
		}
	}
}

func TestChooseGPUsSameSocket(t *testing.T) {
	split := onSockets(0, 0, 0, 1)
	if got := buses(split.Sets("m", 3, true)["n"]); got != "a0 a1 a2" {
		t.Errorf("3 on one socket of 3+1: %q", got)
	}
	if got, ok := split.Sets("m", 4, true)["n"]; ok {
		t.Errorf("4 on one socket of 3+1: %q", buses(got))
	}
	// A place that is not known is no promise, but one card is on one socket whichever it is.
	unknown := onSockets(-1, -1)
	if got, ok := unknown.Sets("m", 2, true)["n"]; ok {
		t.Errorf("2 cards of unknown place: %q", buses(got))
	}
	if _, ok := unknown.Sets("m", 1, true)["n"]; !ok {
		t.Error("one card was refused")
	}
	if per, one := split.Room("m"); per != 4 || one != 3 {
		t.Errorf("room of 3+1: %d, %d on one socket", per, one)
	}
	if per, one := unknown.Room("m"); per != 2 || one != 1 {
		t.Errorf("room of two unknown: %d, %d on one socket", per, one)
	}
}

func TestChooseGPUsNeverSplitsAnIOMMUGroup(t *testing.T) {
	cards := onSockets(0, 0, 0)
	cards[0].Group, cards[1].Group = "7", "7"
	cards[0].groups, cards[1].groups = []string{"7"}, []string{"7"}
	for n, want := range map[int]string{1: "a2", 2: "a0 a1", 3: "a0 a1 a2"} {
		if got := buses(cards.Sets("m", n, false)["n"]); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
	// The other card of the group is another model: neither can go to a server by itself.
	other := slices.Clone(cards)
	other[1].Alias = "x"
	if got, ok := other.Sets("m", 2, false)["n"]; ok {
		t.Errorf("a card without its group: %q", buses(got))
	}
	// One held: the group is held.
	cards.hold("n", []hostPCIDev{{addrs: cards[0].Addrs}}, GPUHolder{VMID: 1})
	if _, free := cards.Count("m"); free != 1 {
		t.Errorf("%d free beside a held group of two", free)
	}
}

func TestChooseGPUsAboveTheSearch(t *testing.T) {
	sockets := make([]int, 24)
	for i := 12; i < 24; i++ {
		sockets[i] = 1
	}
	var cards GPUCards
	for i, s := range sockets {
		cards = append(cards, card(fmt.Sprintf("%02x", 0x10+i), s, fmt.Sprintf("%02x:01.0", i)))
	}
	cards[0].Group, cards[1].Group = "7", "7"
	set := cards.Sets("m", 8, true)["n"]
	if len(set.Slots) != 8 || crossings(set) != 0 {
		t.Fatalf("8 of 24: %q", buses(set))
	}
	if got := buses(cards.Sets("m", 1, false)["n"]); got != "12" {
		t.Fatalf("one of 24, the first two in one group: %q", got)
	}
	if _, ok := cards.Sets("m", 13, true)["n"]; ok {
		t.Fatal("13 on a socket of 12")
	}
	if _, ok := cards.Sets("m", 17, false)["n"]; ok {
		t.Fatal("17 devices in one VM")
	}
}

func TestSlotOf(t *testing.T) {
	const entry = "id=10de:2204,iommugroup=27,node=pve1,path=0000:16:00.0,subsystem-id=1458:403b"
	const at = "at=pci0000:15/0000:15:01.0/0000:16:00.0"
	for desc, want := range map[string]struct {
		socket  int
		link    string
		scanned bool
	}{
		"proxcloud socket=1 numa=1 link=16.0x8 " + at:   {1, "16.0 GT/s x8", true},
		"slot 3, no: slot 3 proxcloud socket=0 " + at:   {-1, "", false}, // a comma ends the field
		"slot 3 proxcloud socket=0 " + at + " rest":     {0, "", true},
		"proxcloud socket=? numa=-1 " + at:              {-1, "", true},
		"proxcloud socket=-4 link=fast " + at:           {-1, "", true},
		"proxcloud socket=0 at=pci0000:15/0000:17:00.0": {-1, "", false}, // another card's
		"proxcloud socket=0 at=../../0000:16:00.0":      {-1, "", false},
		"proxcloud socket=0":                            {-1, "", false},
		"notproxcloud socket=0 " + at:                   {-1, "", false},
		"proxcloud":                                     {-1, "", false},
		"for proxcloud use proxcloud socket=0 " + at:    {0, "", true}, // the operator's own word
		"for proxcloud-lab proxcloud socket=0 " + at:    {0, "", true},
		"proxcloud socket=1 at=pci0000:15/0000:15:00.5/pci10000:00/10000:00:01.0/0000:16:00.0": {1, "", true}, // below Intel VMD
		"": {-1, "", false},
		"proxcloud socket=99999999999999999999999999 " + at: {-1, "", true},
	} {
		g := slotOf("gpu1", "m", entry+",description="+desc)
		if g.Node != "pve1" || g.Group != "27" || !slices.Equal(g.Addrs, []string{"0000:16:00.0"}) {
			t.Fatalf("%q: %+v", desc, g)
		}
		if g.Socket != want.socket || g.Link != want.link || (g.At != "") != want.scanned {
			t.Errorf("%q: socket %d link %q at %q", desc, g.Socket, g.Link, g.At)
		}
	}
	if g := slotOf("gpu1", "m", entry+",description=proxcloud socket=0 refused=held-by-vm "+at); g.Free() || len(g.Problems()) != 1 {
		t.Errorf("a refused card: %+v %q", g, g.Problems())
	}
}

func TestGPUCreateParams(t *testing.T) {
	for n, first := range map[int]int{1: 0, 4: 0, 5: 4, 8: 4, 12: 4, 13: 4, 16: 4} {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = fmt.Sprintf("gpu%02d", i)
		}
		p := GPUCreateParams(ids)
		if p["machine"] != "q35" || len(p) != n+1 || p[fmt.Sprintf("hostpci%d", first)] != "mapping=gpu00,pcie=1" {
			t.Fatalf("%d cards: %v", n, p)
		}
		cfg := VMConfig{}
		for k, v := range p {
			cfg[k] = v
		}
		// What the guest sees, by the slots Proxmox gives: 0x10 has hostpci4-11, 0x11 12-15, 0x1c 0-3.
		var seen []string
		for _, i := range []int{4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 0, 1, 2, 3} {
			if v := cfg.Str(fmt.Sprintf("hostpci%d", i)); v != "" {
				seen = append(seen, strings.TrimSuffix(strings.TrimPrefix(v, "mapping="), ",pcie=1"))
			}
		}
		if !slices.Equal(seen, ids) {
			t.Errorf("%d cards: the guest sees %v", n, seen)
		}
		var read []string
		for _, d := range hostPCI(cfg) {
			read = append(read, d.mapping)
		}
		if !slices.Equal(read, ids) {
			t.Errorf("%d cards: read back as %v", n, read)
		}
	}
}

// gpuSite is a cluster with mappings and VMs: "<node>/<vmid>" → its hostpci values.
type gpuSite struct {
	maps  map[string][]string
	vms   map[string][]string
	reads []string
	off   []string // nodes that Proxmox lists as offline
	hang  bool     // a VM without hostpci values (nil) never answers, in place of a 595
}

func (g *gpuSite) service(t *testing.T) *Service {
	routes := map[string]func(http.ResponseWriter, *http.Request){
		"GET /api2/json/cluster/mapping/pci": func(w http.ResponseWriter, r *http.Request) {
			var rows []string
			for id, entries := range g.maps {
				rand.Shuffle(len(entries), func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
				rows = append(rows, fmt.Sprintf(`{"id":%q,"map":["%s"]}`, id, strings.Join(entries, `","`)))
			}
			rand.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
			fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ","))
		},
		"GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
			var rows []string
			if r.URL.Query().Get("type") == "node" {
				for _, n := range g.off {
					rows = append(rows, fmt.Sprintf(`{"type":"node","node":%q,"status":"offline"}`, n))
				}
			}
			for id := range g.vms {
				node, vmid, _ := strings.Cut(id, "/")
				rows = append(rows, fmt.Sprintf(`{"type":"qemu","vmid":%s,"node":%q,"name":"vm%s","pool":"tp-p1"}`, vmid, node, vmid))
			}
			fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ","))
		},
	}
	for id, devs := range g.vms {
		node, vmid, _ := strings.Cut(id, "/")
		routes["GET /api2/json/nodes/"+node+"/qemu/"+vmid+"/config"] = func(w http.ResponseWriter, r *http.Request) {
			g.reads = append(g.reads, id)
			if devs == nil {
				if g.hang {
					<-r.Context().Done()
					return
				}
				w.WriteHeader(595)
				return
			}
			var kv []string
			for i, d := range devs {
				kv = append(kv, fmt.Sprintf(`"hostpci%d":%q`, i, d))
			}
			fmt.Fprintf(w, `{"data":{%s}}`, strings.Join(kv, ","))
		}
	}
	_, c := fakePVE(t, routes)
	return &Service{C: c, PoolPrefix: "tp-"}
}

func entry(node, path, group string) string {
	return "id=10de:2204,iommugroup=" + group + ",node=" + node + ",path=" + path
}

func p40s(id string) string {
	switch {
	case strings.HasPrefix(id, "gpu"):
		return "p40"
	case strings.HasPrefix(id, "other"):
		return "other"
	}
	return ""
}

func summary(cards GPUCards) (out []string) {
	for _, c := range cards {
		s := c.Node + " " + c.MappingID
		if !c.Free() {
			s += " taken"
		}
		out = append(out, s)
	}
	return out
}

// Proxmox lists mappings in a random order; the cards come by node, socket and address, compared as numbers.
func TestGPUCardsAreInOneOrder(t *testing.T) {
	site := gpuSite{maps: map[string][]string{
		"gpu-a": {entry("n1", "0000:c6:00.0", "1"), entry("n2", "0000:03:00.0", "1")},
		"gpu-b": {entry("n1", "0000:16:00.0", "2")},
		"gpu-c": {entry("n1", "10000:01:00.0", "3")},
		"gpu-d": {entry("n1", "0001:01:00", "4")},
		"nic":   {entry("n1", "0000:02:00.0", "5")},
	}}
	s := site.service(t)
	for range 20 {
		cards, err := s.GPUCards(context.Background(), "p40", p40s, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := summary(cards); !slices.Equal(got, []string{"n1 gpu-b", "n1 gpu-a", "n1 gpu-d", "n1 gpu-c", "n2 gpu-a"}) {
			t.Fatal(got)
		}
		if got := cards.Sets("p40", 3, false)["n1"].MappingIDs(); !slices.Equal(got, []string{"gpu-b", "gpu-a", "gpu-d"}) {
			t.Fatal(got)
		}
	}
}

// Who holds a card goes by node and address: through any mapping, by address, and only on the VM's own node.
func TestGPUCardsHeldByAddressAndNode(t *testing.T) {
	site := gpuSite{
		maps: map[string][]string{
			"gpu1":   {entry("n1", "0000:16:00.0", "1"), entry("n2", "0000:16:00.0", "1")}, // one id on two nodes
			"gpu2":   {entry("n1", "0000:17:00.0", "2")},
			"other2": {entry("n1", "0000:17:00", "2")}, // gpu2's card under another model
			"gpu3":   {entry("n1", "0000:18:00.0", "3")},
			"gpu4":   {entry("n1", "0000:19:00.0", "4")},
			"gpu5":   {entry("n1", "0000:1a:00.0", "4")}, // one IOMMU group with gpu4
			"gpu6":   {entry("n1", "0000:1b:00.0", "6")},
			"gpu6b":  {entry("n1", "0000:1b:00.0", "6")}, // gpu6 again
			"gpu7":   {entry("n1", "0000:1c:00.0", "7"), entry("n1", "0000:1d:00.0", "8")},
			"other9": {entry("n3", "0000:20:00.0", "9")},
		},
		vms: map[string][]string{
			"n1/101": {"mapping=gpu1,pcie=1", "mapping=other2"},
			"n1/102": {"0000:18:00,pcie=1", "host=19:00.0,pcie=1"},
			"n3/103": {"mapping=other9"},
		},
	}
	s := site.service(t)
	hold := func(context.Context) ([]GPUHold, error) {
		if len(site.reads) != 0 {
			t.Error("the servers being built were read after the VMs")
		}
		return []GPUHold{{Node: "n2", MappingIDs: []string{"gpu1"}}, {Node: "n1", MappingIDs: []string{"gpu9"}}}, nil
	}
	cards, err := s.GPUCards(context.Background(), "p40", p40s, hold)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"n1 gpu1 taken", "n1 gpu2 taken", "n1 other2 taken", "n1 gpu3 taken", "n1 gpu4 taken", "n1 gpu5 taken", "n1 gpu6",
		"n1 gpu6b taken", "n1 gpu7", "n2 gpu1 taken"}
	if got := summary(cards); !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	if slices.Contains(site.reads, "n3/103") {
		t.Error("the VMs of a node without a card of the model were read")
	}
	if total, free := cards.Count("p40"); total != 8 || free != 2 {
		t.Errorf("%d of %d free: a card with two mappings, and a mapping with two cards, count once", free, total)
	}
	for _, theirs := range []string{"mapping=gpu3", "0000:18:00"} {
		if named := cards.NamedBy("n1", VMConfig{"hostpci0": theirs}); len(named) != 1 || named[0].MappingID != "gpu3" || !named[0].HeldByOther(101) {
			t.Errorf("%s is VM 102's: %v", theirs, named)
		}
	}
	for _, mine := range []string{"mapping=gpu3", "mapping=gpu6", "mapping=nic"} {
		for _, card := range cards.NamedBy("n1", VMConfig{"hostpci0": mine}) {
			if card.HeldByOther(102) {
				t.Errorf("%s is VM 102's or nobody's: %v", mine, card)
			}
		}
	}
	for _, c := range cards {
		if got := strings.Join(c.Problems(), "|"); (c.MappingID == "gpu4") != strings.Contains(got, "together with gpu5") {
			t.Errorf("%s: %s", c.MappingID, got)
		}
	}
	// Without the hold the card on n2 is free: gpu1 is held on n1 only.
	site.reads = nil
	if cards, err = s.GPUCards(context.Background(), "p40", p40s, nil); err != nil || !cards[len(cards)-1].Free() {
		t.Fatalf("%v %v", summary(cards), err)
	}
}

// A node that does not answer keeps its cards back and does not stop a create on another one.
func TestGPUCardsOfADeadNode(t *testing.T) {
	site := gpuSite{maps: map[string][]string{"gpu1": {entry("n1", "0000:16:00.0", "1")}, "gpu2": {entry("n2", "0000:16:00.0", "1")}},
		vms: map[string][]string{"n1/101": nil}}
	for i := range 20 {
		site.vms[fmt.Sprintf("n1/%d", 102+i)] = nil
	}
	defer func(d time.Duration) { gpuReadTimeout = d }(gpuReadTimeout)
	gpuReadTimeout = 50 * time.Millisecond
	for _, tt := range []struct {
		name  string
		off   []string
		hang  bool
		reads int
	}{{"answers 595", nil, false, 1}, {"never answers", nil, true, 1}, {"is listed as offline", []string{"n1"}, true, 0}} {
		site.reads, site.off, site.hang = nil, tt.off, tt.hang
		cards, err := site.service(t).GPUCards(context.Background(), "p40", p40s, nil)
		if err != nil || !slices.Equal(summary(cards), []string{"n1 gpu1 taken", "n2 gpu2"}) || !cards[0].NodeDown {
			t.Errorf("a node that %s: %v %v", tt.name, summary(cards), err)
		}
		if len(site.reads) != tt.reads {
			t.Errorf("a node that %s: %d of its VMs were read, want %d", tt.name, len(site.reads), tt.reads)
		}
	}
}

// A server keeps its mapping when the operator puts one per card into gpus in its place: the cards stay the server's.
func TestGPUCardsHeldThroughAMappingOutsideGPUs(t *testing.T) {
	site := gpuSite{
		maps: map[string][]string{
			"old":  {entry("n1", "0000:16:00.0", "1"), entry("n1", "0000:17:00.0", "2"), entry("n2", "0000:18:00.0", "3")},
			"old2": {entry("n1", "0000:19:00.0", "4")}, // only its IOMMU group is that of a card
			"gpu1": {entry("n1", "0000:16:00.0", "1")},
			"gpu2": {entry("n1", "0000:17:00.0", "2")},
			"gpu3": {entry("n1", "0000:18:00.0", "3")},
			"gpu4": {entry("n1", "0000:1a:00.0", "4")},
		},
		vms: map[string][]string{"n1/101": {"mapping=old,pcie=1"}, "n1/102": {"mapping=old2"}},
	}
	cards, err := site.service(t).GPUCards(context.Background(), "p40", p40s, nil)
	if err != nil || !slices.Equal(summary(cards), []string{"n1 gpu1 taken", "n1 gpu2 taken", "n1 gpu3", "n1 gpu4 taken"}) {
		t.Fatalf("%v %v", summary(cards), err)
	}
	for mapping, want := range map[string]string{"old": "gpu1 gpu2", "old2": "gpu4", "gpu1": "gpu1", "nic": ""} {
		var got []string
		for _, c := range cards.NamedBy("n1", VMConfig{"hostpci0": "mapping=" + mapping}) {
			got = append(got, c.MappingID)
			if mapping == "old" && (c.HeldByOther(101) || !c.HeldByOther(103)) {
				t.Errorf("%s is server 101's: %v", c.MappingID, c.Holders)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s names %v, want %s", mapping, got, want)
		}
	}
	// Both in gpus: a restore of a server on gpu1 does not mind who has the other card of old.
	both := func(id string) string { return cmp.Or(p40s(id), map[string]string{"old": "p40"}[id]) }
	site.vms = map[string][]string{"n1/103": {"mapping=gpu2"}}
	if cards, err = site.service(t).GPUCards(context.Background(), "p40", both, nil); err != nil {
		t.Fatal(err)
	}
	if named := cards.NamedBy("n1", VMConfig{"hostpci0": "mapping=gpu1"}); len(named) != 1 || named[0].HeldByOther(101) {
		t.Errorf("gpu1 beside old: %v", named)
	}
}

func TestGPURow(t *testing.T) {
	c := eightCards()
	for _, tt := range []struct {
		slots []GPUSlot
		want  string
	}{
		{nil, "map[]"},
		{c[1:5], "map[count:4 groups:[[0 1 2] [3]] model:m sockets:2]"},
		{[]GPUSlot{c[4], c[0], c[5]}, "map[count:3 groups:[[0 2] [1]] model:m sockets:2]"},
		{onSockets(-1), "map[count:1 groups:[[0]] model:m sockets:1]"},
		{onSockets(0, -1), "map[count:2 groups:<nil> model:m sockets:<nil>]"},
	} {
		if got := fmt.Sprint(GPURow(tt.slots)); got != tt.want {
			t.Errorf("%s, want %s", got, tt.want)
		}
	}
}

func TestPickNodeRanksGPUSets(t *testing.T) {
	nodes := []Node{{Node: "a", Status: "online", MaxCPU: 16, MaxMem: 64 << 30}, {Node: "b", Status: "online", MaxCPU: 16, MaxMem: 32 << 30},
		{Node: "c", Status: "online", MaxCPU: 16, MaxMem: 128 << 30}}
	sets := map[string]GPUSet{"a": {Cost: [4]int{2, 0, 0, 0}}, "b": {Cost: [4]int{1, 0, 1, 2}}}
	req := SchedReq{VCPUs: 1, RAMMb: 1024, GPUSets: sets}
	if got, err := PickNode(nodes, nil, req); err != nil || got != "b" {
		t.Errorf("%q %v: one socket goes before free memory, and c has no cards", got, err)
	}
	req.Members = map[string]int{"b": 1}
	if got, _ := PickNode(nodes, nil, req); got != "a" {
		t.Errorf("%q: the spread group goes before the cards", got)
	}
	req.GPUSets = map[string]GPUSet{}
	if got, err := PickNode(nodes, nil, req); err == nil {
		t.Errorf("%q has no set of cards", got)
	}
}

func gpuVM(status, cfg string, form *url.Values) fakeRoutes {
	return fakeRoutes{
		"GET " + safetyVM + "/config":         say(`{"data":{` + cfg + `}}`),
		"GET " + safetyVM + "/pending":        say(`{"data":[]}`),
		"GET " + safetyVM + "/status/current": say(`{"data":{"status":"` + status + `"}}`),
		"GET /api2/json/cluster/resources":    say(`{"data":[{"type":"qemu","vmid":101,"node":"pve1","pool":"tp-p1","name":"g"}]}`),
		"GET /api2/json/cluster/mapping/pci": say(`{"data":[{"id":"gpu1","map":["` + entry("pve1", "0000:16:00.0", "1") + `"]},` +
			`{"id":"gpu2","map":["` + entry("pve1", "0000:17:00.0", "2") + `"]},{"id":"gpu3","map":["` + entry("pve1", "0000:18:00.0", "3") + `"]}]}`),
		"POST " + safetyVM + "/config": func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			*form = r.PostForm
			fmt.Fprint(w, `{"data":null}`)
		},
	}
}

// A resize moves no cards, so a flavor with other GPUs is refused before the disk grows or the server stops.
func TestResizeServerRefusesOtherGPUs(t *testing.T) {
	const two = `"scsi0":"local-zfs:root,size=32G","hostpci0":"mapping=gpu1,pcie=1","hostpci1":"mapping=gpu2","tags":"g-p40x2"`
	split := strings.Replace(two, "mapping=gpu2", "mapping=old", 1) // gpus no longer has the mapping of one card
	renamed := strings.Replace(split, "g-p40x2", "g-a40x2", 1)      // and the model had another name there
	for name, tt := range map[string]struct {
		cfg   string
		model string
		count int
	}{
		"fewer":                  {two, "p40", 1},
		"fewer, one outside":     {split, "p40", 1},
		"fewer, renamed":         {renamed, "p40", 1},
		"none":                   {two, "", 0},
		"another model":          {two, "a60", 2},
		"some for a CPU server":  {`"scsi0":"local-zfs:root,size=32G"`, "p40", 1},
		"what only the tag says": {`"scsi0":"local-zfs:root,size=32G","tags":"g-p40x1"`, "", 0},
	} {
		var form url.Values
		routes := gpuVM("running", tt.cfg, &form)
		for _, w := range []string{"PUT " + safetyVM + "/resize", "POST " + safetyVM + "/status/shutdown"} {
			routes[w] = func(http.ResponseWriter, *http.Request) { t.Errorf("%s: %s", name, w) }
		}
		s := volCluster(t, cfgAttached, map[string][]url.Values{}, routes)
		err := s.ResizeServer(context.Background(), "p1", "101", ServerSpec{Slug: "x", VCPUs: 2, RAMMb: 1024, DiskGb: 40, GPUModel: tt.model, GPUCount: tt.count}, 10, p40s)
		var ce *ConflictError
		if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "GPU") || form != nil {
			t.Errorf("%s: %v, config %v", name, err, form)
		}
	}
	// The same cards under another size, the alias spelled otherwise.
	for _, cfg := range []string{two, split, renamed} {
		var form url.Values
		s := volCluster(t, cfgAttached, map[string][]url.Values{}, gpuVM("stopped", cfg, &form))
		if err := s.ResizeServer(context.Background(), "p1", "101", ServerSpec{Slug: "x", VCPUs: 2, RAMMb: 1024, GPUModel: "P40", GPUCount: 2}, 10, p40s); err != nil || form.Get("cores") != "2" {
			t.Errorf("same GPUs %s: %v, config %v", cfg, err, form)
		}
	}
}

func TestSortGPUs(t *testing.T) {
	const mixed = `"hostpci0":"mapping=gpu3,pcie=1,rombar=0","hostpci2":"mapping=gpu1,pcie=1","hostpci5":"mapping=gpu2,pcie=1"`
	for name, tt := range map[string]struct {
		status, cfg, refused string
		sorted               bool
		want                 url.Values
	}{
		"mixed": {"stopped", mixed, "", true, url.Values{"hostpci0": {"mapping=gpu1,pcie=1"}, "hostpci1": {"mapping=gpu2,pcie=1"},
			"hostpci2": {"mapping=gpu3,pcie=1,rombar=0"}, "delete": {"hostpci5"}}},
		"in order":       {"stopped", `"hostpci0":"mapping=gpu1,pcie=1","hostpci1":"mapping=gpu3,pcie=1"`, "", false, nil},
		"running":        {"running", mixed, "Stop server", false, nil},
		"another device": {"stopped", mixed + `,"hostpci6":"mapping=nic"`, "another passed-through device", false, nil},
	} {
		var form url.Values
		s := volCluster(t, cfgAttached, map[string][]url.Values{}, gpuVM(tt.status, tt.cfg, &form))
		sorted, err := s.SortGPUs(context.Background(), 101, p40s)
		if sorted != tt.sorted || (err != nil) != (tt.refused != "") || err != nil && !strings.Contains(err.Error(), tt.refused) || fmt.Sprint(form) != fmt.Sprint(tt.want) {
			t.Errorf("%s: %v %v %v", name, sorted, err, form)
		}
	}
	var nf *NotFoundError
	if _, err := volCluster(t, cfgAttached, map[string][]url.Values{}, gpuVM("stopped", mixed, new(url.Values))).SortGPUs(context.Background(), 102, p40s); !errors.As(err, &nf) {
		t.Errorf("a VM that is not there: %v", err)
	}
}

// An image made from a GPU server has its devices in the config: a server made from it gets the cards placed for it, or
// none. PVE refuses a request that both sets and deletes a key.
func TestCreateServerDropsTheImagesGPUs(t *testing.T) {
	for name, tt := range map[string]struct {
		cards   []string
		want    map[string]string
		deleted string
	}{
		"a CPU server": {nil, map[string]string{"hostpci0": ""}, "hostpci0,hostpci1,numa0"},
		"one card":     {[]string{"gpu9"}, map[string]string{"hostpci0": "mapping=gpu9,pcie=1"}, "hostpci1,numa0"},
	} {
		b := &buildCluster{disk: "local-zfs:vm-500-disk-0,size=10G"}
		s := b.service(t, fakeRoutes{"GET /api2/json/nodes/pve1/qemu/500/config": func(w http.ResponseWriter, _ *http.Request) {
			b.mu.Lock()
			defer b.mu.Unlock()
			fmt.Fprintf(w, `{"data":{"name":%q,"scsi0":%q,"machine":"q35","numa":1,"numa0":"cpus=0-3,hostnodes=1","hostpci0":"mapping=gpu1,pcie=1","hostpci1":"mapping=gpu2"}}`, b.name, b.disk)
		}})
		req := buildReq
		req.GPUMappingIDs = tt.cards
		req.GPU = GPURow(onSockets(0)[:len(tt.cards)])
		cr, err := s.CreateServer(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if got := b.configs[0]; got.Get("delete") != tt.deleted || got.Get("hostpci0") != tt.want["hostpci0"] {
			t.Errorf("%s: %v", name, got)
		}
		if gpu, has := cr.Data["server"].(map[string]any)["gpu"]; has != (tt.cards != nil) {
			t.Errorf("%s: the row says %v", name, gpu)
		}
	}
}

// A full pass writes which cards of a server share a socket, a sample keeps it.
func TestServerRowKeepsItsGPUs(t *testing.T) {
	site := gpuSite{maps: map[string][]string{
		"gpu1": {entry("n1", "0000:16:00.0", "1") + ",description=proxcloud socket=0 at=pci0000:16/0000:16:00.0"},
		"gpu2": {entry("n1", "0000:86:00.0", "2") + ",description=proxcloud socket=1 at=pci0000:86/0000:86:00.0"}}}
	p := site.service(t).ServerSyncProvider("r", "p1", p40s)
	data := ServerData(ClusterResource{Node: "n1"}, nil, nil)
	p.stampGPU(context.Background(), ClusterResource{Node: "n1"}, VMConfig{"hostpci0": "mapping=gpu2", "hostpci1": "mapping=gpu1", "hostpci2": "mapping=nic"}, data)
	gpu := data["server"].(map[string]any)["gpu"]
	if got := fmt.Sprint(gpu); got != "map[count:2 groups:[[0] [1]] model:p40 sockets:2]" {
		t.Fatal(got)
	}
	assertShapeStable(t, "server with GPUs", data)
	fresh := ServerData(ClusterResource{Node: "n1"}, nil, nil)
	KeepRowIdentity(data, fresh)
	if fmt.Sprint(fresh["server"].(map[string]any)["gpu"]) != fmt.Sprint(gpu) {
		t.Error("a refresh after an action lost the GPUs")
	}
	data = ServerData(ClusterResource{Node: "n1"}, nil, nil)
	p.stampGPU(context.Background(), ClusterResource{Node: "n1"}, VMConfig{"hostpci0": "mapping=nic"}, data)
	if gpu, has := data["server"].(map[string]any)["gpu"]; has {
		t.Errorf("a server without GPUs: %v", gpu)
	}
	// One card through a mapping that gpus no longer has: both count, and the place of one is not known.
	cfg := VMConfig{"hostpci0": "mapping=gpu2", "hostpci1": "mapping=old", "tags": "g-p40x2"}
	data = ServerData(ClusterResource{Node: "n1"}, nil, GPUSpecsFromConfig(cfg, p40s))
	p.stampGPU(context.Background(), ClusterResource{Node: "n1"}, cfg, data)
	srv := data["server"].(map[string]any)
	if got := fmt.Sprint(srv["gpu"], srv["flavor"].(map[string]any)["extra_specs"]); got != "map[count:2 groups:<nil> model:p40 sockets:<nil>] map[pci_passthrough:alias:p40:2]" {
		t.Error(got)
	}
}

// Two root ports of one Intel VMD domain are no common switch; a bridge below one of them is.
func TestSwitchBelowVMD(t *testing.T) {
	at := func(bus, below string) GPUSlot {
		c := card(bus, 0, "")
		c.At = "pci0000:64/0000:64:00.5/pci10000:00/" + below + "/" + c.Addrs[0]
		return c
	}
	cards := GPUCards{at("01", "10000:00:01.0"), at("02", "10000:00:02.0"), at("03", "10000:00:02.0")}
	if a, b := cards.SwitchOf(cards[0]), cards.SwitchOf(cards[1]); a != "" || b != "10000:00:02.0" {
		t.Errorf("%q %q", a, b)
	}
}

// A card removed from a running server by hand (qm set ID --delete hostpci0) disappears from the pending-applied
// config while the running server still holds it in current=1: it must still count as taken, and a card added only
// in the pending config must count as taken too.
func TestGPUCardsPendingRemovalStaysTaken(t *testing.T) {
	_, c := fakePVE(t, fakeRoutes{
		"GET /api2/json/cluster/mapping/pci": say(`{"data":[` +
			`{"id":"gpu1","map":["` + entry("n1", "0000:16:00.0", "1") + `"]},` +
			`{"id":"gpu2","map":["` + entry("n1", "0000:17:00.0", "2") + `"]},` +
			`{"id":"gpu3","map":["` + entry("n1", "0000:18:00.0", "3") + `"]},` +
			`{"id":"gpu4","map":["` + entry("n1", "0000:19:00.0", "4") + `"]}]}`),
		"GET /api2/json/cluster/resources": say(`{"data":[{"type":"qemu","vmid":110,"node":"n1","name":"train-1","pool":"tp-p1","status":"running"}]}`),
		"GET /api2/json/nodes/n1/qemu/110/config": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("current") == "1" {
				// Running VM still holds gpu1 and gpu2; gpu1 is pending deletion.
				fmt.Fprint(w, `{"data":{"hostpci0":"mapping=gpu1,pcie=1","hostpci1":"mapping=gpu2,pcie=1"}}`)
				return
			}
			// Pending-applied config omits gpu1, keeps gpu2, and adds gpu3.
			fmt.Fprint(w, `{"data":{"hostpci1":"mapping=gpu2,pcie=1","hostpci2":"mapping=gpu3,pcie=1"}}`)
		},
		"GET /api2/json/nodes/n1/qemu/110/status/current": say(`{"data":{"status":"running"}}`),
	})
	s := &Service{C: c, PoolPrefix: "tp-"}
	cards, err := s.GPUCards(context.Background(), "p40", p40s, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"n1 gpu1 taken", "n1 gpu2 taken", "n1 gpu3 taken", "n1 gpu4"}
	if got := summary(cards); !slices.Equal(got, want) {
		t.Fatalf("summary = %q, want %q", got, want)
	}
	if total, free := cards.Count("p40"); total != 4 || free != 1 {
		t.Fatalf("Count = %d/%d, want 4 total, 1 free", free, total)
	}
	if got := cards.Sets("p40", 1, false)["n1"].MappingIDs(); !slices.Equal(got, []string{"gpu4"}) {
		t.Fatalf("placed %v, want [gpu4]", got)
	}
	// gpu1 is only in current=1: marked UntilStop, and its Problems name the server and the way out.
	if len(cards[0].Holders) != 1 || cards[0].Holders[0] != (GPUHolder{VMID: 110, Name: "train-1", UntilStop: true}) {
		t.Fatalf("gpu1 holders = %+v, want UntilStop for train-1 (110)", cards[0].Holders)
	}
	if probs := strings.Join(cards[0].Problems(), "|"); !strings.Contains(probs, "train-1") || !strings.Contains(probs, "110") || !strings.Contains(probs, "stop the server") {
		t.Fatalf("gpu1 problems = %q, want server name and way out", probs)
	}
	// gpu2 (in both) and gpu3 (added in pending) are held normally, without UntilStop.
	for _, idx := range []int{1, 2} {
		if len(cards[idx].Holders) != 1 || cards[idx].Holders[0] != (GPUHolder{VMID: 110, Name: "train-1", UntilStop: false}) {
			t.Fatalf("card %s holders = %+v, want normal holder", cards[idx].MappingID, cards[idx].Holders)
		}
	}
}

// Two reads of one VM: a stopped VM keeps no card that only its current config has, whatever the list still says, and an
// answer without a config frees no card.
func TestGPUCardsTwoReadsOfAVM(t *testing.T) {
	const with, without, null = `{"data":{"hostpci0":"mapping=gpu1"}}`, `{"data":{}}`, `{"data":null}`
	for name, tt := range map[string]struct {
		list, live, current, merged string // current "" = the VM is gone by then
		holders                     []GPUHolder
		fails                       bool
	}{
		"runs":                           {"running", "running", with, without, []GPUHolder{{VMID: 110, Name: "train-1", UntilStop: true}}, false},
		"runs, the list says stopped":    {"stopped", "running", with, without, []GPUHolder{{VMID: 110, Name: "train-1", UntilStop: true}}, false},
		"off, the removal still pending": {"running", "stopped", with, without, nil, false},
		"no current config":              {"running", "running", null, without, nil, true},
		"no pending-applied config":      {"running", "running", without, null, nil, true},
		"gone at the second read":        {"running", "running", "", with, []GPUHolder{{VMID: 110, Name: "train-1"}}, false},
	} {
		_, c := fakePVE(t, fakeRoutes{
			"GET /api2/json/cluster/mapping/pci": say(`{"data":[{"id":"gpu1","map":["` + entry("n1", "0000:16:00.0", "1") + `"]}]}`),
			"GET /api2/json/cluster/resources":   say(`{"data":[{"type":"qemu","vmid":110,"node":"n1","name":"train-1","status":"` + tt.list + `"}]}`),
			"GET /api2/json/nodes/n1/qemu/110/config": func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Query().Get("current") != "1":
					fmt.Fprint(w, tt.merged)
				case tt.current == "":
					w.WriteHeader(http.StatusNotFound)
				default:
					fmt.Fprint(w, tt.current)
				}
			},
			"GET /api2/json/nodes/n1/qemu/110/status/current": say(`{"data":{"status":"` + tt.live + `"}}`),
		})
		cards, err := (&Service{C: c}).GPUCards(context.Background(), "p40", p40s, nil)
		if (err != nil) != tt.fails || !tt.fails && !slices.Equal(cards[0].Holders, tt.holders) {
			t.Errorf("%s: %+v %v", name, cards, err)
		}
	}
}

// A card taken off a running server by hand goes at its next stop, which a resize brings: refused before anything changes.
func TestResizeServerRefusesAPendingGPUChange(t *testing.T) {
	for name, tt := range map[string]struct{ current, merged, gone string }{
		"the last card": {`"hostpci0":"mapping=gpu1","tags":"g-p40x1"`, `"tags":"g-p40x1"`, "hostpci0"},
		"one of two":    {`"hostpci0":"mapping=gpu1","hostpci1":"mapping=gpu2"`, `"hostpci0":"mapping=gpu1"`, "hostpci1"},
	} {
		for _, disk := range []int{0, 32} { // 32: no growth, but the disk's config is read
			var form url.Values
			routes := gpuVM("running", "", &form)
			routes["GET "+safetyVM+"/config"] = func(w http.ResponseWriter, r *http.Request) {
				devs := tt.merged
				if r.URL.Query().Get("current") == "1" {
					devs = tt.current
				}
				fmt.Fprintf(w, `{"data":{"scsi0":"local-zfs:root,size=32G",%s}}`, devs)
			}
			routes["GET "+safetyVM+"/pending"] = say(`{"data":[{"key":"` + tt.gone + `","delete":1}]}`)
			routes["POST "+safetyVM+"/status/shutdown"] = func(http.ResponseWriter, *http.Request) { t.Errorf("%s, disk %d: stopped", name, disk) }
			s := volCluster(t, cfgAttached, map[string][]url.Values{}, routes)
			err := s.ResizeServer(context.Background(), "p1", "101", ServerSpec{Slug: "x", VCPUs: 2, RAMMb: 1024, DiskGb: disk, GPUModel: "p40", GPUCount: 1}, 10, p40s)
			var ce *ConflictError
			if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "pending change") || form != nil {
				t.Errorf("%s, disk %d: %v, config %v", name, disk, err, form)
			}
		}
	}
}
