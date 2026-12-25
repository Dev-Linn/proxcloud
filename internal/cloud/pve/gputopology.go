package pve

// gputopology.go: which GPU cards a provider has, where each one sits, who holds it, and which of them a new server
// gets.
//
// The place of a card is a fact of the host that the API does not tell. gpu-scan.py (installer/playbooks/files), run as
// root on the node, writes it into the description of the card's mapping entry:
//
//	node=pve1,path=0000:16:00.0,...,description=proxcloud socket=0 numa=0 link=16.0x16 at=pci0000:15/0000:15:01.0/0000:16:00.0
//
// Text of the operator before "proxcloud" is not read. What is missing or damaged stays unknown (Socket -1): such cards
// are handed out in the order of their addresses, and never as cards known to share a socket.

import (
	"cmp"
	"context"
	"fmt"
	"math/bits"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GPUSlot is one assignable card: a mapping and the node its entry is on.
type GPUSlot struct {
	MappingID string
	Node      string
	Alias     string // the GPU model
	// Addrs are the card's PCI addresses ("0000:16:00.0"). More than one: the mapping holds several cards of the node,
	// Proxmox picks one of them at start, and the place is unknown.
	Addrs []string
	// Group is the card's IOMMU group ("" = none or unknown): its cards can only go to one VM together.
	Group  string
	groups []string // of every entry
	// takers are the mappings that hold the card for a VM: every one of Proxmox that names it or a device of its IOMMU
	// group. A server keeps a mapping that the provider's gpus no longer have.
	takers []string
	Socket int    // the CPU socket, -1 = unknown
	At     string // the sysfs path, "" = not scanned
	Link   string // the fastest link the card and its slot both take ("16.0 GT/s x16"), "" = unknown
	// Refused is why the scan says the card cannot be handed out (gpuRefusals), "" = it can.
	Refused string
	// Holders are the VMs that have the card, or one of its IOMMU group, and the servers being built with it.
	Holders []GPUHolder
	// NodeDown: the node does not answer, so who holds the card is not known.
	NodeDown bool
	// SameAs is the mapping of the same model listed before this one that holds the same card; this one does not count.
	SameAs string
	// Together are the mappings of the other cards in its IOMMU group; OtherModel: one of them is of another model.
	Together   []string
	OtherModel bool
}

// GPUHolder is a VM that holds a card; VMID 0 is a server that is being built.
// UntilStop is true when the card was removed from the VM's configuration while it runs: Proxmox keeps it with the
// running VM until it stops.
type GPUHolder struct {
	VMID      int
	Name      string
	UntilStop bool
}

// GPUHold is the cards of a server whose VM's config may not show them: one that is being built, or one that a restore
// or a rollback gives them back to.
type GPUHold struct {
	Node       string
	MappingIDs []string
	// VMID is the server of a restore or a rollback, 0 for one being built.
	VMID int
	// AtWork: that restore or rollback may still run, or its process is gone. Later the hold counts for as long as the VM
	// is what a failed restore leaves (restoreCutDown).
	AtWork bool
}

// gpuReadTimeout is how long a VM's config may take before its node counts as one that does not answer. Creates wait for
// each other meanwhile.
var gpuReadTimeout = 10 * time.Second

// Free reports a card that a new server can get.
func (g GPUSlot) Free() bool {
	return len(g.Addrs) > 0 && len(g.Holders) == 0 && g.Refused == "" && !g.NodeDown && g.SameAs == ""
}

// gpuRefusals are the words of the scan's refused= and what they mean.
var gpuRefusals = map[string]string{
	"shared-group": "Its IOMMU group also holds another device of the host, so it cannot be passed through alone. Move the card to another slot, then scan the node again",
	"held-by-vm":   "A VM that ProxCloud did not make uses it. Take it out of that VM, then scan the node again",
}

// Problems says what an operator has to mend on the card.
func (g GPUSlot) Problems() []string {
	out := []string{}
	if g.NodeDown {
		out = append(out, "The node does not answer")
	}
	if g.SameAs != "" {
		out = append(out, "Mapping "+g.SameAs+" names the same card. Keep one of the two in the provider's gpus")
	}
	for _, h := range g.Holders {
		if h.UntilStop {
			who := fmt.Sprintf("VM %d", h.VMID)
			if h.Name != "" {
				who = fmt.Sprintf("server %s (VM %d)", h.Name, h.VMID)
			}
			out = append(out, "Held by "+who+" until it stops: a GPU was removed from it in Proxmox while it runs. To end this, stop the server or revert the pending change in Proxmox")
		}
	}
	if g.Refused != "" {
		out = append(out, cmp.Or(gpuRefusals[g.Refused], "The scan refused it: "+g.Refused))
	}
	if len(g.Together) > 0 {
		if g.OtherModel {
			out = append(out, "Goes to no server: its IOMMU group also holds "+strings.Join(g.Together, ", ")+", and a server gets one GPU model")
		} else {
			out = append(out, "Only goes to a server together with "+strings.Join(g.Together, ", ")+": they are in one IOMMU group")
		}
	}
	switch {
	case len(g.Addrs) == 0:
		out = append(out, "The mapping entry has no PCI address")
	case len(g.Addrs) > 1:
		out = append(out, "The mapping names several devices of this node, of which Proxmox takes one at start, and counts as one card. Make one mapping per card")
	case g.At == "" && g.Refused == "":
		out = append(out, "Not scanned: its place in the machine is unknown. Run gpu-scan.py on the node")
	case g.Socket < 0 && g.At != "":
		out = append(out, "The host does not say which CPU socket it is on (NUMA is off or not reported)")
	}
	return out
}

var (
	pciAddr     = regexp.MustCompile(`^(?:([0-9a-f]{4,8}):)?([0-9a-f]{2}:[0-9a-f]{2})(?:\.([0-9a-f]))?$`)
	gpuPath     = regexp.MustCompile(`^pci[0-9a-f]{4,8}:[0-9a-f]{2}(/pci[0-9a-f]{4,8}:[0-9a-f]{2}|/[0-9a-f]{4,8}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-9a-f])+$`)
	gpuLinkMax  = regexp.MustCompile(`^([0-9]+\.[0-9]+)(x[0-9]+)$`)
	gpuScanWord = regexp.MustCompile(`(?:^| )proxcloud((?: [a-z]+=[^ ]*)+)`)
)

// pciAddrs reads a list of PCI addresses separated by ";". A missing domain is 0000. A whole device ("0000:16:00") is
// its function 0, so that two ways to write one card compare equal.
func pciAddrs(s string) []string {
	var out []string
	for a := range strings.SplitSeq(strings.ToLower(s), ";") {
		if m := pciAddr.FindStringSubmatch(strings.TrimSpace(a)); m != nil {
			out = append(out, cmp.Or(m[1], "0000")+":"+m[2]+"."+cmp.Or(m[3], "0"))
		}
	}
	return out
}

// comparePCI orders addresses as numbers, the domain first: hex of a fixed width, but for domains above ffff.
func comparePCI(a, b string) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
}

// slotOf reads one map entry of a mapping.
func slotOf(mappingID, alias, entry string) GPUSlot {
	f := map[string]string{}
	for _, kv := range splitCommaKV(entry) {
		f[kv[0]] = kv[1]
	}
	g := GPUSlot{MappingID: mappingID, Alias: alias, Node: f["node"], Addrs: pciAddrs(f["path"]), Socket: -1}
	if v := f["iommugroup"]; v != "" && v != "-1" {
		g.Group, g.groups = v, []string{v}
	}
	m := gpuScanWord.FindStringSubmatch(f["description"])
	if m == nil || len(g.Addrs) != 1 {
		return g
	}
	d := map[string]string{}
	for kv := range strings.FieldsSeq(m[1]) {
		k, v, _ := strings.Cut(kv, "=")
		d[k] = v
	}
	g.Refused = d["refused"]
	// A path that ends in another card's address was copied, or the card has moved: no place in it is believed. A refusal
	// is, until the next scan.
	if !gpuPath.MatchString(d["at"]) || !strings.HasSuffix(d["at"], "/"+g.Addrs[0]) {
		return g
	}
	g.At = d["at"]
	if n, err := strconv.Atoi(d["socket"]); err == nil && n >= 0 {
		g.Socket = n
	}
	if l := gpuLinkMax.FindStringSubmatch(d["link"]); l != nil {
		g.Link = l[1] + " GT/s " + l[2]
	}
	return g
}

// GPUCards are the cards of a provider, ordered by node, socket and address: the order a VM gets them in.
type GPUCards []GPUSlot

// gpuCards reads the mappings that aliasOf names as GPUs. Nobody holds anything in it.
func (s *Service) gpuCards(ctx context.Context, aliasOf GPUAliasFunc) (GPUCards, error) {
	maps, err := s.C.ListPCIMappings(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(maps, func(a, b PCIMapping) int { return cmp.Compare(a.ID, b.ID) })
	var cards GPUCards
	var entries []GPUSlot // of every mapping, those that are no GPU of the provider too
	for _, m := range maps {
		alias, own := aliasOf(m.ID), len(cards)
		for _, entry := range m.Map {
			g := slotOf(m.ID, alias, entry)
			if g.Node == "" {
				continue
			}
			if entries = append(entries, g); alias == "" {
				continue
			}
			i := slices.IndexFunc(cards[own:], func(c GPUSlot) bool { return c.Node == g.Node })
			if i < 0 {
				cards = append(cards, g)
				continue
			}
			c := &cards[own+i] // several cards of one node in one mapping
			c.Addrs, c.groups = append(c.Addrs, g.Addrs...), append(c.groups, g.groups...)
			c.Group, c.Socket, c.At, c.Link, c.Refused = "", -1, "", "", ""
		}
	}
	for i := range cards {
		slices.SortFunc(cards[i].Addrs, comparePCI)
		for _, before := range cards[:i] {
			if before.SameAs == "" && before.Node == cards[i].Node && before.Alias == cards[i].Alias && anyOf(before.Addrs, cards[i].Addrs) {
				cards[i].SameAs = before.MappingID
				break
			}
		}
	}
	for i := range cards {
		c := &cards[i]
		for _, e := range entries {
			if e.Node == c.Node && (anyOf(e.Addrs, c.Addrs) || anyOf(e.groups, c.groups)) {
				c.takers = append(c.takers, e.MappingID)
			}
		}
		for _, o := range cards {
			if o.Node == c.Node && o.SameAs == "" && anyOf(o.groups, c.groups) && !anyOf(o.Addrs, c.Addrs) {
				c.Together, c.OtherModel = append(c.Together, o.MappingID), c.OtherModel || o.Alias != c.Alias
			}
		}
	}
	slices.SortStableFunc(cards, func(a, b GPUSlot) int {
		return cmp.Or(cmp.Compare(a.Node, b.Node), cmp.Compare(a.Socket, b.Socket), slices.CompareFunc(a.Addrs, b.Addrs, comparePCI))
	})
	return cards, nil
}

func anyOf(a, b []string) bool {
	return slices.ContainsFunc(a, func(x string) bool { return slices.Contains(b, x) })
}

// GPUCards reads the provider's cards and who holds each. alias limits it to the nodes that have a card of that model
// (their other cards included, which may share a switch or an IOMMU group with it); "" = every node.
//
// holds answers the cards that a VM's config may not show (nil = none are known). It is asked before the VMs are read: a
// build or a restore that ends in between shows in its VM's config, and read the other way round it would be in neither,
// and its card given away twice.
//
// ponytail: two config reads per VM on the nodes with cards. Cache it per request if a GPU node ever has hundreds.
func (s *Service) GPUCards(ctx context.Context, alias string, aliasOf GPUAliasFunc, holds func(context.Context) ([]GPUHold, error)) (GPUCards, error) {
	cards, err := s.gpuCards(ctx, aliasOf)
	if err != nil {
		return nil, err
	}
	nodes := map[string]bool{}
	for _, c := range cards {
		nodes[c.Node] = nodes[c.Node] || alias == "" || c.Alias == alias
	}
	cards = slices.DeleteFunc(cards, func(c GPUSlot) bool { return !nodes[c.Node] })
	if len(cards) == 0 {
		return nil, nil
	}
	cutDown := map[int][]hostPCIDev{} // what a VM holds if a failed restore left it cut down
	if holds != nil {
		held, err := holds(ctx)
		if err != nil {
			return nil, err
		}
		for _, b := range held {
			var devs []hostPCIDev
			for _, id := range b.MappingIDs {
				devs = append(devs, hostPCIDev{mapping: id})
			}
			switch {
			case b.VMID == 0:
				cards.hold(b.Node, devs, GPUHolder{Name: "a server being built"})
			case b.AtWork:
				cards.hold(b.Node, devs, GPUHolder{VMID: b.VMID, Name: beingRestored})
			default:
				cutDown[b.VMID] = append(cutDown[b.VMID], devs...)
			}
		}
	}
	rows, err := s.C.ClusterResources(ctx, "vm")
	if err != nil {
		return nil, err
	}
	// A node that does not answer is asked once, and not at all when Proxmox knows: each read of it waits.
	silent := map[string]bool{}
	for _, r := range rows {
		if r.Type != "qemu" || r.Template == 1 || !nodes[r.Node] || silent[r.Node] {
			continue
		}
		if r.NodeDown {
			silent[r.Node] = true
			continue
		}
		read, cancel := context.WithTimeout(ctx, gpuReadTimeout)
		cfg, err := s.C.GetVMConfig(read, r.Node, r.VMID)
		var cur VMConfig
		if err == nil {
			cur, err = s.C.GetVMConfigCurrent(read, r.Node, r.VMID)
		}
		if err == nil && (cfg == nil || cur == nil) { // null: it says nothing of the cards
			err = fmt.Errorf("pve: node %s answered no configuration for VM %d", r.Node, r.VMID)
		}
		// Only a VM that runs keeps a card its config no longer has. One that went down by itself (a power-off in the
		// guest, a crash) still has the change pending, and its next start applies it before it takes a card. The list's
		// status lags by seconds, so the node is asked, after the config: no start since then takes the card back.
		if err == nil && !reflect.DeepEqual(hostPCI(cur), hostPCI(cfg)) {
			var st *VMStatus
			if st, err = s.C.GetVMStatus(read, r.Node, r.VMID); err == nil && st.Status == "stopped" {
				cur = nil
			}
		}
		late := read.Err() != nil && ctx.Err() == nil
		cancel()
		switch {
		case IsNotFound(err): // gone since the list, or since the first read: what that one named stays held in this answer
			cards.hold(r.Node, hostPCI(cfg), GPUHolder{VMID: r.VMID, Name: r.Name})
		case IsNodeUnreachable(err), err != nil && late:
			silent[r.Node] = true
		case err != nil: // counting its card as free would give it away
			return nil, err
		default:
			if restoreCutDown(cfg) {
				cards.hold(r.Node, cutDown[r.VMID], GPUHolder{VMID: r.VMID, Name: beingRestored})
			}
			// Hold what the running VM currently has first (UntilStop: true), then what its pending-applied config
			// keeps (UntilStop: false): a card in both stays normal, a card removed while running stays UntilStop,
			// and a card added in pending is held too.
			cards.hold(r.Node, hostPCI(cur), GPUHolder{VMID: r.VMID, Name: r.Name, UntilStop: true})
			cards.hold(r.Node, hostPCI(cfg), GPUHolder{VMID: r.VMID, Name: r.Name})
		}
	}
	for i := range cards {
		cards[i].NodeDown = silent[cards[i].Node]
	}
	return cards, nil
}

// beingRestored stands for the name of a server whose config is not back.
const beingRestored = "a server being restored"

// GPUsSettled reports that a server's config names the cards it has: no restore or rollback of it runs, and none left it
// cut down. Then nothing else has to hold them.
func (s *Service) GPUsSettled(ctx context.Context, projectID, externalID string) (bool, error) {
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil || vm == nil {
		return err == nil, err
	}
	// The task before the config: one that ends in between has written it.
	running, err := s.C.RestoreRunning(ctx, vm.Node, vm.VMID)
	if err != nil || running {
		return false, err
	}
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	return err == nil && !restoreCutDown(cfg) && cfg.Str("lock") == "", err
}

// hold notes that by has devs on node, on every card they name and every card of their IOMMU groups.
func (cards GPUCards) hold(node string, devs []hostPCIDev, by GPUHolder) {
	var addrs, groups []string
	for _, d := range devs {
		addrs = append(addrs, d.addrs...)
		for _, c := range cards {
			if c.Node == node && (d.mapping != "" && c.MappingID == d.mapping || anyOf(c.Addrs, d.addrs)) {
				addrs, groups = append(addrs, c.Addrs...), append(groups, c.groups...)
			}
		}
	}
	for i := range cards {
		if c := &cards[i]; c.Node == node && (anyOf(c.Addrs, addrs) || anyOf(c.groups, groups) || slices.ContainsFunc(devs, c.takenBy)) {
			if j := slices.IndexFunc(c.Holders, func(h GPUHolder) bool { return h.VMID != 0 && h.VMID == by.VMID }); j >= 0 {
				c.Holders[j] = by // a restore that ended, or a rollback: held and in the config
				continue
			}
			c.Holders = append(c.Holders, by)
		}
	}
}

// takenBy reports that d is a mapping that names the card, or a device of its IOMMU group.
func (g GPUSlot) takenBy(d hostPCIDev) bool { return slices.Contains(g.takers, d.mapping) }

// NamedBy are the cards that cfg names on node, by mapping or by address. A mapping that is no card of the provider names
// all those it takes: Proxmox picks among its devices at start.
func (cards GPUCards) NamedBy(node string, cfg VMConfig) []GPUSlot {
	var out []GPUSlot
	for _, d := range hostPCI(cfg) {
		named := func(c GPUSlot) bool { return d.mapping != "" && c.MappingID == d.mapping || anyOf(c.Addrs, d.addrs) }
		if !slices.ContainsFunc(cards, func(c GPUSlot) bool { return c.Node == node && named(c) }) {
			named = func(c GPUSlot) bool { return c.takenBy(d) }
		}
		for _, c := range cards {
			if c.Node == node && named(c) {
				out = append(out, c)
			}
		}
	}
	return out
}

// HeldByOther reports a card that something else than the VM vmid holds.
func (g GPUSlot) HeldByOther(vmid int) bool {
	return slices.ContainsFunc(g.Holders, func(h GPUHolder) bool { return h.VMID != vmid })
}

// HasPassthrough reports a config with a passed-through device.
func HasPassthrough(cfg VMConfig) bool { return len(hostPCI(cfg)) > 0 }

// Count answers how many cards of a model there are, and how many a new server could still get.
func (cards GPUCards) Count(alias string) (total, free int) {
	for _, c := range cards {
		if c.Alias == alias && c.SameAs == "" {
			total++
			if c.Free() {
				free++
			}
		}
	}
	return total, free
}

// usable are the free cards of a model on a node that a server can have: not those whose IOMMU group also holds a card
// it cannot have.
func (cards GPUCards) usable(node, alias string) []GPUSlot {
	var free []GPUSlot
	for _, c := range cards {
		if c.Node == node && c.Alias == alias && c.Free() {
			free = append(free, c)
		}
	}
	taken := map[string]bool{}
	for _, c := range cards {
		if c.Node == node && c.Group != "" && !slices.ContainsFunc(free, func(f GPUSlot) bool { return anyOf(f.Addrs, c.Addrs) }) {
			taken[c.Group] = true
		}
	}
	return slices.DeleteFunc(free, func(c GPUSlot) bool { return taken[c.Group] })
}

// Room answers the largest number of cards of a model one new server can have, and the largest whose cards all share a
// socket.
func (cards GPUCards) Room(alias string) (perServer, oneSocket int) {
	for node := range cards.nodes() {
		free := cards.usable(node, alias)
		perServer = max(perServer, min(len(free), maxHostPCI))
		if len(free) > 0 {
			oneSocket = max(oneSocket, 1) // one card is on one socket, whichever that is
		}
		on := map[int]int{}
		for _, c := range free {
			if on[c.Socket]++; c.Socket >= 0 {
				oneSocket = max(oneSocket, min(on[c.Socket], maxHostPCI))
			}
		}
	}
	return perServer, oneSocket
}

func (cards GPUCards) nodes() map[string]bool {
	out := map[string]bool{}
	for _, c := range cards {
		out[c.Node] = true
	}
	return out
}

// maxHostPCI is how many devices Proxmox passes through to one VM.
const maxHostPCI = 16

// GPUSet is the best choice of cards on one node, in the order the guest gets them, with what it costs (chooseGPUs).
type GPUSet struct {
	Slots []GPUSlot
	Cost  [4]int
}

// MappingIDs are the mappings of the set, in guest order.
func (s GPUSet) MappingIDs() []string {
	var out []string
	for _, c := range s.Slots {
		out = append(out, c.MappingID)
	}
	return out
}

// Sets answers the best set of n cards of a model on each node that has one. sameSocket takes only cards known to share
// a socket.
func (cards GPUCards) Sets(alias string, n int, sameSocket bool) map[string]GPUSet {
	out := map[string]GPUSet{}
	for node := range cards.nodes() {
		if set, ok := chooseGPUs(cards.usable(node, alias), cards.switches(node), n, sameSocket); ok {
			out[node] = set
		}
	}
	return out
}

// switches answers the PCI switch of each scanned card of a node, by address: the nearest bridge below the host bridge
// that it shares with another GPU. A card that shares none is not in it. A path can have a host bridge below a device
// (Intel VMD): only what is below the last one is a switch.
func (cards GPUCards) switches(node string) map[string]string {
	paths := map[string][]string{} // address → bridges, from the host bridge down
	for _, c := range cards {
		if c.Node == node && c.At != "" {
			p := strings.Split(c.At[strings.LastIndex(c.At, "pci"):], "/")
			paths[c.Addrs[0]] = p[1 : len(p)-1]
		}
	}
	out := map[string]string{}
	for a, bridges := range paths {
		for _, b := range slices.Backward(bridges) {
			shared := false
			for other, theirs := range paths {
				shared = shared || other != a && slices.Contains(theirs, b)
			}
			if shared {
				out[a] = b
				break
			}
		}
	}
	return out
}

// SwitchOf names the PCI switch a card shares with another GPU of its node, "" = none is known.
func (cards GPUCards) SwitchOf(c GPUSlot) string {
	if c.At == "" {
		return ""
	}
	return cards.switches(c.Node)[c.Addrs[0]]
}

// chooseGPUs picks n of the free cards of one model on one node. free is in guest order. The cheapest set wins, its
// costs compared left to right:
//
//  1. the sockets it is on (cards of unknown place count as two: they may be apart);
//  2. the difference between its largest and smallest share of a socket: 2+2 before 3+1;
//  3. the switches it shares with free cards it leaves: pairs stay whole, a broken pair goes first;
//  4. the free cards it leaves on its sockets: the other socket stays whole;
//  5. the first in guest order, so the same question has the same answer.
//
// A set never takes a part of an IOMMU group.
//
// ponytail: it tries every set of up to 20 free cards (a million). With more it takes the first n in order, per socket
// for sameSocket; add a search per socket when a node with that many exists.
func chooseGPUs(free []GPUSlot, switchOf map[string]string, n int, sameSocket bool) (GPUSet, bool) {
	free = free[:min(len(free), 64)] // a set is a mask of 64 bits
	if n <= 0 || n > len(free) || n > maxHostPCI {
		return GPUSet{}, false
	}
	sockets, switches, groups := map[int]uint64{}, map[string]uint64{}, map[string]uint64{}
	for i, c := range free {
		sockets[c.Socket] |= 1 << i
		if c.Group != "" {
			groups[c.Group] |= 1 << i
		}
		if sw := switchOf[c.Addrs[0]]; sw != "" {
			switches[sw] |= 1 << i
		}
	}
	var best uint64
	var bestCost [4]int
	try := func(set uint64) {
		for _, g := range groups {
			if set&g != 0 && set&g != g {
				return
			}
		}
		used, least, most, broken, left := 0, n, 0, 0, 0
		for socket, cards := range sockets {
			share := bits.OnesCount64(set & cards)
			if share == 0 {
				continue
			}
			used++
			if socket < 0 && share > 1 {
				used++
			}
			least, most = min(least, share), max(most, share)
			left += bits.OnesCount64(cards &^ set)
		}
		if sameSocket && used > 1 {
			return
		}
		for _, cards := range switches {
			if set&cards != 0 && cards&^set != 0 {
				broken++
			}
		}
		cost := [4]int{used, most - least, broken, left}
		c := slices.Compare(cost[:], bestCost[:])
		// Equal costs: the set with the first card that only one of the two has.
		if best == 0 || c < 0 || c == 0 && set&(1<<bits.TrailingZeros64(set^best)) != 0 {
			best, bestCost = set, cost
		}
	}
	if len(free) <= 20 {
		for set := uint64(1)<<n - 1; set < 1<<len(free); set++ {
			if bits.OnesCount64(set) == n {
				try(set)
			}
		}
	} else {
		first := func(of uint64) {
			var set uint64
			for i, c := range free {
				unit := uint64(1) << i
				if c.Group != "" {
					unit = groups[c.Group]
				}
				if of&unit != 0 && set&unit == 0 && bits.OnesCount64(set|unit) <= n {
					set |= unit
				}
			}
			if bits.OnesCount64(set) == n {
				try(set)
			}
		}
		first(^uint64(0))
		for _, cards := range sockets {
			first(cards)
		}
	}
	if best == 0 {
		return GPUSet{}, false
	}
	out := GPUSet{Cost: bestCost}
	for i, c := range free {
		if best&(1<<i) != 0 {
			out.Slots = append(out.Slots, c)
		}
	}
	return out, true
}

// GPURow is data.server.gpu of a server's row: the model, the count, and which cards share a socket. groups has one list
// per socket with the numbers the cards have in the guest ([[0,1,2],[3]]), so that it says nothing about the host. It is
// a list of lists because the sync compares lists without their order. groups and sockets are null when the place of a
// card is unknown.
func GPURow(slots []GPUSlot) map[string]any {
	if len(slots) == 0 {
		return nil
	}
	var models []string
	var sockets []int
	groups, known := []any{}, true
	for i, c := range slots {
		if !slices.Contains(models, c.Alias) {
			models = append(models, c.Alias)
		}
		at := slices.Index(sockets, c.Socket)
		if at < 0 {
			at = len(sockets)
			sockets, groups = append(sockets, c.Socket), append(groups, []any{})
		}
		groups[at] = append(groups[at].([]any), i)
		known = known && c.Socket >= 0
	}
	row := map[string]any{"model": strings.Join(models, ", "), "count": len(slots), "sockets": nil, "groups": nil}
	if known || len(slots) == 1 {
		row["sockets"], row["groups"] = len(sockets), groups
	}
	return row
}

// OfVM are the cards that a VM on node holds, in guest order. One whose mapping has no entry on the node, or is not in the
// provider's gpus, has no place.
func (cards GPUCards) OfVM(node string, cfg VMConfig, aliasOf GPUAliasFunc) []GPUSlot {
	var out []GPUSlot
	for _, d := range gpuDevs(cfg, aliasOf) {
		c := GPUSlot{MappingID: d.mapping, Node: node, Alias: d.alias, Socket: -1}
		if i := slices.IndexFunc(cards, func(c GPUSlot) bool { return c.Node == node && c.MappingID == d.mapping }); i >= 0 {
			c = cards[i]
		}
		out = append(out, c)
	}
	return out
}

// SortGPUs gives a stopped server its cards in the order a new one gets them (GPUCards), and changes nothing else: a
// server made before its node was scanned, or by hand, can have them in any order. sorted is false when they were in
// order already.
func (s *Service) SortGPUs(ctx context.Context, vmid int, aliasOf GPUAliasFunc) (sorted bool, err error) {
	rows, err := s.C.ClusterResources(ctx, "vm")
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(rows, func(r ClusterResource) bool {
		return r.Type == "qemu" && r.VMID == vmid && r.Template != 1 && strings.HasPrefix(r.Pool, s.PoolPrefix)
	})
	if i < 0 {
		return false, notFoundf("No server of a project has the VM id %d", vmid)
	}
	vm := rows[i]
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, vmid)
	if err != nil {
		return false, err
	}
	st, err := s.C.GetVMStatus(ctx, vm.Node, vmid)
	if err != nil {
		return false, err
	}
	if st.Status != "stopped" {
		return false, conflictf("Stop server %s first: its GPUs can only change places while it is off", vm.Name)
	}
	cards, err := s.gpuCards(ctx, aliasOf)
	if err != nil {
		return false, err
	}
	devs := hostPCI(cfg)
	for _, d := range devs {
		if d.mapping == "" || aliasOf(d.mapping) == "" {
			return false, conflictf("Server %s has another passed-through device than the GPUs of this provider. Order its devices in Proxmox", vm.Name)
		}
	}
	place := func(d hostPCIDev) int {
		return slices.IndexFunc(cards, func(c GPUSlot) bool { return c.Node == vm.Node && c.MappingID == d.mapping })
	}
	want := slices.Clone(devs)
	slices.SortStableFunc(want, func(a, b hostPCIDev) int { return cmp.Compare(place(a), place(b)) })
	ids := make([]string, len(want))
	for i, d := range want {
		ids[i] = d.mapping
	}
	params := map[string]string{}
	for key, v := range GPUCreateParams(ids) {
		if j := slices.IndexFunc(want, func(d hostPCIDev) bool { return strings.HasPrefix(v, "mapping="+d.mapping+",") }); j >= 0 {
			params[key] = cfg.Str("hostpci" + strconv.Itoa(want[j].index)) // the entry as it is, its other options too
		}
	}
	var drop []string
	same := true
	for _, d := range devs {
		key := "hostpci" + strconv.Itoa(d.index)
		if params[key] == "" {
			drop = append(drop, key)
		}
		same = same && params[key] == cfg.Str(key)
	}
	if same {
		return false, nil
	}
	up, err := s.C.SetVMConfig(ctx, vm.Node, vmid, params, drop...)
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	return err == nil, err
}
