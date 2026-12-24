package pve

// gpu.go — GPU passthrough via cluster PCI resource mappings.
//
// Operators map GPUs in Proxmox (Datacenter → Resource Mappings → PCI), one mapping per physical card and node:
//
//	gpu1: [node=a,path=…18:00.0]   gpu2: [node=a,path=…3b:00.0]   …
//
// A mapping may have an entry on several nodes: one card on each. With several cards on ONE node Proxmox picks the card
// when the VM starts, so such a mapping counts as one card whose place is unknown.
//
// The platform maps mapping-id → customer-facing alias in config.gpus:
//
//	"gpus": {"gpu1": {"alias": "nvidia-p40"}, "gpu2": {"alias": "nvidia-p40"}, …}
//
// so several mappings can share one alias. What is free is computed per CARD, by node and PCI address: a card that any
// VM's hostpciN names, through whichever mapping, is taken, and so is every card of its IOMMU group. The token reads only
// the VMs it may audit (its own pools and what the operator granted), so a card held by a VM outside them reads as free:
// gpu-scan.py on the node finds those (gputopology.go).
//
// A created VM still carries a `g-<alias>x<n>` tag: the sync rebuilds
// extra_specs from it, which is what makes GPU billing + the GPU quota gate work
// unchanged (cloud.GPUFromFlavor).

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
)

const tagGPUPref = "g-"

// GPUTag renders the GPU demand tag ("g-nvidia-p40x2").
func GPUTag(alias string, count int) string {
	return tagGPUPref + alias + "x" + strconv.Itoa(count)
}

// gpuFromTags parses the GPU tag back ("" when absent).
func gpuFromTags(tags string) (alias string, count int) {
	v := TagValue(tags, tagGPUPref)
	if v == "" {
		return "", 0
	}
	i := strings.LastIndexByte(v, 'x')
	if i <= 0 {
		return "", 0
	}
	n, err := strconv.Atoi(v[i+1:])
	if err != nil || n <= 0 {
		return "", 0
	}
	return v[:i], n
}

// GPUSpecsFromTags renders the flavor extra_specs shape for a VM's tags —
// what cloud.GPUFromFlavor already parses (billing + quota reuse).
func GPUSpecsFromTags(tags string) map[string]any {
	alias, count := gpuFromTags(tags)
	if alias == "" {
		return nil
	}
	return map[string]any{"pci_passthrough:alias": fmt.Sprintf("%s:%d", alias, count)}
}

// GPUSpecsFromConfig counts a VM's GPUs from its hostpciN entries (gpuDevs), which is what the VM actually holds (the tag
// says what it was created with). nil when there are none.
func GPUSpecsFromConfig(cfg VMConfig, aliasOf func(mappingID string) string) map[string]any {
	if aliasOf == nil {
		return nil
	}
	counts := GPUCounts(cfg, aliasOf)
	if len(counts) == 0 {
		return nil
	}
	parts := make([]string, 0, len(counts))
	for alias, n := range counts {
		parts = append(parts, fmt.Sprintf("%s:%d", alias, n))
	}
	sort.Strings(parts) // the cached payload is compared whole: keep the order stable
	return map[string]any{"pci_passthrough:alias": strings.Join(parts, ",")}
}

// GPUCounts counts a VM's GPUs per model from its hostpciN entries (gpuDevs).
func GPUCounts(cfg VMConfig, aliasOf func(mappingID string) string) map[string]int {
	counts := map[string]int{}
	for _, d := range gpuDevs(cfg, aliasOf) {
		counts[d.alias]++
	}
	return counts
}

// gpuDevs are the GPUs among a VM's hostpciN entries, each with its model, in guest order. Every count of a server's GPUs
// goes through it.
//
// aliasOf names the model of a mapping in the provider's gpus. A device it does not know is a NIC or an HBA, or a card
// whose mapping gpus no longer has (one of several cards that was split into one per card) and the server still holds. The
// VM's tag tells: as many of them are GPUs as the known ones fall short of what the server was made with.
//
// Their model is the tag's. When none of the known ones has it, the model was renamed in gpus since the server was made, and
// they get the name of the first known one: under the old name the server would be billed, and counted in the quota, as
// another model.
//
// ponytail: a server whose GPU was swapped for a NIC by hand counts the NIC until its g- tag is mended. Read what the
// mapping points at if that ever happens.
func gpuDevs(cfg VMConfig, aliasOf func(mappingID string) string) []hostPCIDev {
	devs := hostPCI(cfg)
	var known []string // the models that gpus names
	for i, d := range devs {
		if d.mapping != "" {
			devs[i].alias = aliasOf(d.mapping)
		}
		if devs[i].alias != "" {
			known = append(known, devs[i].alias)
		}
	}
	model, made := gpuFromTags(cfg.Str("tags"))
	model = cloud.NormalizeGPUAlias(model)
	if len(known) > 0 && !slices.Contains(known, model) {
		model = known[0]
	}
	missing := made - len(known)
	for i := range devs {
		if devs[i].alias == "" && missing > 0 {
			devs[i].alias = model
			missing--
		}
	}
	return slices.DeleteFunc(devs, func(d hostPCIDev) bool { return d.alias == "" })
}

// hostPCIDev is one hostpciN of a VM: the mapping it names, or the PCI addresses.
type hostPCIDev struct {
	index   int
	mapping string
	addrs   []string
	alias   string // the GPU model, only from gpuDevs
}

// hostPCI lists a VM's hostpciN entries in the order the guest sees the devices: Proxmox puts hostpci4-15 on lower slots
// (0x10, 0x11) than hostpci0-3 (0x1c).
func hostPCI(cfg VMConfig) []hostPCIDev {
	var out []hostPCIDev
	for key := range cfg {
		n, ok := strings.CutPrefix(key, "hostpci")
		i, err := strconv.Atoi(n)
		if !ok || err != nil {
			continue
		}
		d := hostPCIDev{index: i}
		for part := range strings.SplitSeq(cfg.Str(key), ",") {
			k, v, named := strings.Cut(part, "=")
			switch {
			case k == "mapping":
				d.mapping = v
			case k == "host":
				d.addrs = pciAddrs(v)
			case !named: // the default key: the address by itself
				d.addrs = pciAddrs(k)
			}
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b hostPCIDev) int { return cmp.Compare((a.index+12)%16, (b.index+12)%16) })
	return out
}

// inheritedDevices are the keys of a cloned config that belong to the source server's hardware: its passed-through
// devices, which a new server may not have, and the NUMA nodes they were bound to.
func inheritedDevices(cfg VMConfig) []string {
	var out []string
	for key := range cfg {
		if inheritedDeviceKey.MatchString(key) {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

var inheritedDeviceKey = regexp.MustCompile(`^(hostpci|numa)[0-9]+$`)

// GPUCreateParams renders the create/config params for a GPU VM: q35 machine + one hostpciN per card, so that card i of
// mappingIDs is device i in the guest (hostPCI has the order). Above four cards the first ones go to hostpci4.
func GPUCreateParams(mappingIDs []string) map[string]string {
	params := map[string]string{"machine": "q35"}
	first := 0
	if len(mappingIDs) > 4 {
		first = 4
	}
	for i, id := range mappingIDs {
		params["hostpci"+strconv.Itoa((first+i)%16)] = "mapping=" + id + ",pcie=1"
	}
	return params
}
