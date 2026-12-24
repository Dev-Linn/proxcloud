package kamaji

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// values.go is the SINGLE place the kamaji cluster chart values contract lives. Node groups use
// the machine* spelling, and a chart `fail`s the render rather than defaulting when a key is
// missing — so a typo here is a create that never provisions. TestBuildValues pins every key;
// keep it that way.
//
// Fix chart drift HERE only; nothing else in proxcloud knows chart keys.

// BuildValues renders the full chart values for a cluster. Full values (not a delta) by design:
// chart-default changes must never silently mutate a customer cluster (plan §9).
func BuildValues(cfg Config, spec ClusterSpec) map[string]any {
	d := cfg.Defaults

	cp := map[string]any{
		"replicas": 1,
	}
	if spec.HA {
		cp["replicas"] = haReplicas
	}
	if d.DataStoreName != "" {
		cp["dataStoreName"] = d.DataStoreName
	}
	network := map[string]any{
		"serviceType": "LoadBalancer",
	}
	// A cluster's own allowlist wins; the provider default applies when it has none.
	cidrs := spec.AllowedCIDRs
	if len(cidrs) == 0 {
		cidrs = d.AllowedCIDRs
	}
	if len(cidrs) > 0 {
		src := make([]any, 0, len(cidrs))
		for _, c := range cidrs {
			src = append(src, c)
		}
		network["loadBalancerSourceRanges"] = src
	}
	ann := map[string]any{}
	if fqdn := d.ClusterFQDN(spec.ID); fqdn != "" {
		ann["external-dns.alpha.kubernetes.io/hostname"] = fqdn
		network["certSANs"] = []any{fqdn}
	}
	if len(ann) > 0 {
		network["serviceAnnotations"] = ann
	}
	cp["network"] = network
	if d.ControlPlaneRequests && ChartHasAutoscale(cfg.ChartVersion) {
		cp["resources"] = ControlPlaneRequests()
	}

	values := map[string]any{
		"kubernetesVersion":  spec.Version,
		"kamajiControlPlane": cp,
		// The chart wires this secret into the cluster's infrastructure identity. It exists ONLY
		// on the management cluster (plan D7).
		"cloudCredentialsSecretName": CloudSecretName(spec.ID),
	}
	values["proxmox"] = infraValues(d, spec)
	if lb := spec.Infra.LoadBalancer; lb != nil {
		values["loadBalancer"] = LBValues(spec.ID, *lb)
	}
	if oidc := OIDCValues(spec.OIDC); oidc != nil {
		values["oidc"] = oidc
	}

	values["nodeGroups"] = NodeGroupValues(d, spec.Version, spec.NodeGroups)
	EnableAutoscaler(values)
	// A worker that never joins is replaced (kubeadm runs once): only on a chart that reads the block.
	if mhc := d.MachineHealthCheckValues(cfg.ChartVersion); mhc != nil {
		values["machineHealthCheck"] = mhc
	}

	// The addons block: the customer's curated toggles (ClusterAddons, one
	// `addons.<name>.enabled` per pick). No cloud credential ever enters the workload cluster (D7).
	if addons := AddonValues(spec.Addons); len(addons) > 0 {
		values["addons"] = addons
	}
	return values
}

// haReplicas is how many API server pods a hosted control plane with high availability has.
const haReplicas = 3

// ErrHasHA refuses SET_HA on a cluster that has it.
var ErrHasHA = httpx.NewError(http.StatusConflict, http.StatusConflict, "This cluster's control plane has three replicas already")

// SetHA gives the control plane of values three replicas. There is no way back: nothing asks for one, and taking
// replicas away cuts the requests they serve.
func SetHA(values map[string]any) error {
	cp, _ := values["kamajiControlPlane"].(map[string]any)
	if cp == nil {
		return fmt.Errorf("kamaji: the cluster's values carry no control plane")
	}
	if n, _ := intAt(cp, "replicas"); n >= haReplicas {
		return ErrHasHA
	}
	cp["replicas"] = haReplicas
	return nil
}

// infraValues renders the chart's proxmox block. Secrets stay out: the two names point at Secrets
// the create path writes next to the Application.
func infraValues(d ClusterDefaults, spec ClusterSpec) map[string]any {
	in := spec.Infra
	dns := d.DNSServers
	if len(dns) == 0 {
		dns = []string{"1.1.1.1", "8.8.8.8"}
	}
	csi := map[string]any{
		"configSecretName": CSISecretName(spec.ID),
		"storageClasses":   classValues(in.StorageClasses),
	}
	if in.CSIGateway {
		csi["gateway"] = map[string]any{
			"secretName":           CSIGatewaySecretName(spec.ID),
			"kubeconfigSecretName": AdminKubeconfigSecretName(spec.ID),
		}
	}
	out := map[string]any{
		"region":  in.Region,
		"pool":    in.Pool,
		"storage": in.Storage,
		"network": map[string]any{
			"bridge":     in.Bridge,
			"gateway":    in.Gateway,
			"prefix":     in.Prefix,
			"addresses":  anySlice(in.Addresses),
			"dnsServers": anySlice(dns),
			"mtu":        d.NodeGroupMTU,
		},
		"csi":     csi,
		"metallb": map[string]any{"addresses": anySlice(in.LBAddresses)},
	}
	if in.RWXServer != "" {
		out["rwx"] = map[string]any{"server": in.RWXServer, "share": in.RWXShare}
	}
	return out
}

// classValues renders the chart's proxmox.csi.storageClasses; the first is the default class.
func classValues(classes []StorageClass) []any {
	out := make([]any, 0, len(classes))
	for _, c := range classes {
		out = append(out, map[string]any{"name": c.Name, "storage": c.Storage})
	}
	return out
}

// LBValues renders the chart's loadBalancer block (from LBControllerChartVersion). The credential stays out: the block
// names the Secret the create path or EnableLBController writes.
func LBValues(clusterID string, lb LBController) map[string]any {
	return map[string]any{
		"secretName":           LBGatewaySecretName(clusterID),
		"kubeconfigSecretName": AdminKubeconfigSecretName(clusterID),
		"image":                lb.Image,
		"gatewayURL":           lb.GatewayURL,
		"default":              lb.Default,
	}
}

// LBMode reads a cluster's load balancer mode back off its values, for the consoles: "default" (a Service of type
// LoadBalancer without a class gets the product balancer), "class-only" (only class proxcloud.io/lb does) or "" (no
// controller: MetalLB alone).
func LBMode(values map[string]any) string {
	lb, _ := values["loadBalancer"].(map[string]any)
	switch {
	case digStr(lb, "secretName") == "":
		return ""
	case lb["default"] == true:
		return "default"
	}
	return "class-only"
}

// LBControllerBehind says whether a cluster's load balancer controller runs another image than the portal pins now
// (Config.LBControllerImage): what SetChartVersion would change on a cluster that is already on the provider's
// chart. It compares what the cluster's Application carries, and asks no cluster. False for a cluster without a
// controller, and while the portal has no controller image: nothing would be written then.
func (c Config) LBControllerBehind(values map[string]any) bool {
	lb, _ := values["loadBalancer"].(map[string]any)
	return c.LBControllerImage != "" && digStr(lb, "secretName") != "" && digStr(lb, "image") != c.LBControllerImage
}

func anySlice(in []string) []any {
	out := make([]any, 0, len(in))
	for _, v := range in {
		out = append(out, v)
	}
	return out
}

// AddonValues renders the addons block: the customer's picks as `addons.<name>.enabled`.
func AddonValues(picks map[string]bool) map[string]any {
	addons := map[string]any{}
	for name, enabled := range picks {
		if _, curated := ClusterAddons[name]; !curated {
			continue
		}
		addons[name] = map[string]any{"enabled": enabled}
	}
	return addons
}

// OIDCValues renders the chart's oidc block from the customer-supplied config — shared by
// BuildValues and the SET_OIDC action. nil (= OIDC disabled) when issuerUrl is empty.
func OIDCValues(oidc map[string]string) map[string]any {
	issuer := oidc["issuerUrl"]
	if issuer == "" {
		return nil
	}
	out := map[string]any{"issuerUrl": issuer}
	for _, k := range []string{"clientId", "usernameClaim", "usernamePrefix", "groupsClaim", "groupsPrefix", "signingAlgs"} {
		if v := oidc[k]; v != "" {
			out[k] = v
		}
	}
	return out
}

// EnableAutoscaler turns the cluster's autoscaler on once a node group of values autoscales. Nothing turns it off
// again: an autoscaler that stopped while it drained a node cleans that node up at its next start, and only then.
func EnableAutoscaler(values map[string]any) {
	if Autoscales(values) {
		autoscalerBlock(values)["enabled"] = true
	}
}

// Autoscales reports whether a node group of values autoscales.
func Autoscales(values map[string]any) bool {
	return slices.ContainsFunc(GroupPlacements(values), func(g GroupPlacement) bool { return g.Autoscale })
}

// autoscalerBlock is the chart's autoscaler block of values, made when there is none.
func autoscalerBlock(values map[string]any) map[string]any {
	b, _ := values["autoscaler"].(map[string]any)
	if b == nil {
		b = map[string]any{}
		values["autoscaler"] = b
	}
	return b
}

// FixedNodesAnnounce reports the choice that only nodes of fixed node groups announce the addresses of the cluster's own
// MetalLB, so that a node the autoscaler adds does not disturb them (#1206). Off unless the customer turned it on: a
// Service with externalTrafficPolicy Local whose pods run on autoscaled nodes alone is answered by no node with it. The chart
// does not read the key; it reads nodeSelectors, which Announcers decides.
func FixedNodesAnnounce(values map[string]any) bool {
	return dig(values, "proxmox", "metallb", "fixedNodesAnnounce") == true
}

// Announcing are the node groups that values' proxmox.metallb.nodeSelectors names; none when every node announces.
func Announcing(values map[string]any) (groups []string) {
	selectors, _ := dig(values, "proxmox", "metallb", "nodeSelectors").([]any)
	for _, raw := range selectors {
		if sel, ok := raw.(map[string]any); ok {
			groups = append(groups, digStr(sel, "matchLabels", labelNodeGroup))
		}
	}
	return groups
}

// Announcers are the node groups that should announce under FixedNodesAnnounce, none for every node: the fixed ones, while
// another group autoscales and they have two machines or more. With one, no address would answer while it is away.
//
// ready is how many nodes of each group are Ready. A group is named once it has one, the first ones once they have two
// together, and when no node of those named is Ready every node announces again. Without ready (nil, an edit of the node
// groups) no group is added, so that the addresses never wait for nodes that are still being made.
//
// ponytail: from the last named node's end to the next settleAutoscale (the services sync, a read of the cluster) no
// address answers. A shorter gap needs a watch on the nodes.
func Announcers(values map[string]any, ready map[string]int) (groups []string) {
	if !FixedNodesAnnounce(values) || !Autoscales(values) {
		return nil
	}
	named, machines, up := Announcing(values), 0, 0
	raw, _ := values["nodeGroups"].([]any)
	for _, item := range raw {
		ng, _ := item.(map[string]any)
		g := groupPlacement(ng)
		if g.Autoscale || !maySpeak(ng) || (!slices.Contains(named, g.Name) && ready[g.Name] == 0) {
			continue
		}
		groups, machines, up = append(groups, g.Name), machines+g.Count, up+ready[g.Name]
	}
	if machines < 2 || (ready != nil && (up == 0 || len(named) == 0 && up < 2)) {
		return nil
	}
	return groups
}

// maySpeak reports whether the nodes of a rendered group can announce and be named by the group's label: no taint keeps
// MetalLB's speaker off, and none of the group's own labels takes them from it or replaces that label.
func maySpeak(ng map[string]any) bool {
	taints, _ := ng["taints"].([]any)
	return dig(ng, "nodeLabels", labelNodeGroup) == nil && dig(ng, "nodeLabels", "node.kubernetes.io/exclude-from-external-load-balancers") == nil &&
		!slices.ContainsFunc(taints, func(t any) bool {
			taint, _ := t.(map[string]any)
			return digStr(taint, "effect") != "PreferNoSchedule"
		})
}

// SettleAnnouncers writes Announcers into values and reports whether that changed them.
func SettleAnnouncers(values map[string]any, ready map[string]int) bool {
	groups := Announcers(values, ready)
	if slices.Equal(groups, Announcing(values)) {
		return false
	}
	metallb, _ := dig(values, "proxmox", "metallb").(map[string]any)
	if len(groups) == 0 {
		delete(metallb, "nodeSelectors")
		return true
	}
	selectors := make([]any, 0, len(groups))
	for _, g := range groups {
		selectors = append(selectors, map[string]any{"matchLabels": map[string]any{labelNodeGroup: g}})
	}
	metallb["nodeSelectors"] = selectors
	return true
}

// NodeGroupValues renders the chart's nodeGroups value — shared by BuildValues and the
// SET_NODE_GROUPS action (which swaps ONLY this key on the live Application values). Field
// spellings follow the verified chart contract (wrapper shape): machineCount is always set, to the
// minimum for a group that autoscales, which also carries its bounds.
func NodeGroupValues(d ClusterDefaults, version string, groups []NodeGroup) []any {
	out := make([]any, 0, len(groups))
	for _, ng := range groups {
		img := ng.ImageID
		if img == "" {
			img = d.ImageFor(version, ng.ImageVariant)
		}
		disk := ng.RootVolumeGiB
		if disk == 0 {
			disk = d.RootVolumeGiB
		}
		g := map[string]any{
			"name":           ng.Name,
			"machineFlavor":  ng.FlavorID,
			"machineImageId": img,
			// Explicitly sized root disk, always: the node images are bigger than most flavors'
			// disk.
			"machineRootVolume": map[string]any{"diskSize": disk},
		}
		// The variant rides in the values so it survives round-trips: the sync reads it back for
		// the UI, and UPGRADE re-resolves each group onto the target version's image of the same
		// variant. The chart reads only the keys it knows — an extra key is inert there.
		if ng.ImageVariant != "" {
			g["imageVariant"] = ng.ImageVariant
		}
		g["machineCount"] = ng.Count
		if ng.Autoscale {
			g["autoscale"] = true
			g["machineCount"], g["machineCountMin"], g["machineCountMax"] = ng.Min, ng.Min, ng.Max
			if len(ng.PlacementMax) > 0 {
				g["machinePlacementMax"] = placementValue(ng.PlacementMax)
			}
		}
		g["machineCores"] = ng.Cores
		g["machineMemoryMiB"] = ng.MemoryMiB
		g["machineTags"] = anySlice(ng.Tags)
		if len(ng.Placement) > 0 {
			g["machinePlacement"] = placementValue(ng.Placement)
		}
		if len(ng.Labels) > 0 {
			labels := map[string]any{}
			for k, v := range ng.Labels {
				labels[k] = v
			}
			g["nodeLabels"] = labels
		}
		if len(ng.Taints) > 0 {
			taints := make([]any, 0, len(ng.Taints))
			for _, t := range ng.Taints {
				if obj := taintToObject(t); obj != nil {
					taints = append(taints, obj)
				}
			}
			if len(taints) > 0 {
				g["taints"] = taints
			}
		}
		out = append(out, g)
	}
	return out
}

// NodeGroupsFromValues reads node groups back out of the live Application values — the inverse of
// NodeGroupValues, used by the sync and by any action that has to preserve groups it is not
// changing. Chart keys stay contained in this file on the way in AND on the way out.
func NodeGroupsFromValues(values map[string]any) []map[string]any {
	raw, _ := values["nodeGroups"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		ng, ok := item.(map[string]any)
		if !ok {
			continue
		}
		g := map[string]any{
			"name":      ng["name"],
			"flavor_id": ng["machineFlavor"],
			"image_id":  ng["machineImageId"],
		}
		if rv, ok := ng["machineRootVolume"].(map[string]any); ok {
			g["root_volume_gib"] = rv["diskSize"]
		}
		if v, _ := ng["imageVariant"].(string); v != "" {
			g["image_variant"] = v
		}
		if v, ok := ng["machineCount"]; ok {
			g["count"] = v
		}
		if ng["autoscale"] == true {
			g["autoscale"], g["min"], g["max"] = true, ng["machineCountMin"], ng["machineCountMax"]
			if p := groupPlacement(ng); p.Most() > p.Max {
				g["most"] = p.Most()
			}
		}
		if p, ok := ng["machinePlacement"].(map[string]any); ok && len(p) > 0 {
			g["placement"] = p
		}
		if labels, ok := ng["nodeLabels"].(map[string]any); ok && len(labels) > 0 {
			g["labels"] = labels
		}
		// Back to the "key=value:Effect" string form the API and the UI speak.
		if taints, ok := ng["taints"].([]any); ok && len(taints) > 0 {
			list := []any{}
			for _, item := range taints {
				t, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if s := taintToString(t); s != "" {
					list = append(list, s)
				}
			}
			if len(list) > 0 {
				g["taints"] = list
			}
		}
		out = append(out, g)
	}
	return out
}

// taintToObject converts the kubeadm-style "key=value:Effect" (or "key:Effect") string the API
// accepts into the chart's taint object {key, value, effect}. nil for an unparseable string —
// ClusterSpec.Validate rejects those at the API boundary, so nil here is belt-and-braces.
func taintToObject(s string) map[string]any {
	kv, effect, ok := strings.Cut(s, ":")
	if !ok || effect == "" || kv == "" {
		return nil
	}
	key, value, _ := strings.Cut(kv, "=")
	if key == "" {
		return nil
	}
	obj := map[string]any{"key": key, "effect": effect}
	if value != "" {
		obj["value"] = value
	}
	return obj
}

// taintToString is the inverse mapping (chart taint object → "key=value:Effect"), used by the
// sync to keep the cache/UI representation in the string form the API accepts.
func taintToString(obj map[string]any) string {
	key, _ := obj["key"].(string)
	effect, _ := obj["effect"].(string)
	if key == "" || effect == "" {
		return ""
	}
	if value, _ := obj["value"].(string); value != "" {
		return key + "=" + value + ":" + effect
	}
	return key + ":" + effect
}

// ValidTaintEffects are the effects the kubelet accepts.
var ValidTaintEffects = map[string]bool{"NoSchedule": true, "PreferNoSchedule": true, "NoExecute": true}

// GroupPlacement is what placing a node group needs to know of it, read off rendered values.
type GroupPlacement struct {
	Name      string
	Flavor    string
	Count     int            // with Autoscale the minimum
	Image     string         // "<node>=<vmid>,..."
	Placement map[string]int // stored machinePlacement; nil when the group has none
	// Autoscale: the cluster autoscaler sizes the group between Count and Max. Placement then holds each node's share of
	// the minimum and PlacementMax its share of Max; how many machines run on a node is Service.LiveReplicas' to say.
	Autoscale    bool
	Max          int
	PlacementMax map[string]int
	Cores        int
	MemoryMiB    int
	DiskGiB      int
}

// Most is the most machines the group has or may make: its count, or with Autoscale its maximum, or its shares of the
// maximum where they sum to more. They do while more run than a lowered maximum allows (LowerMax): those machines leave
// only when they are no longer needed, and hold their part of the project's quota until then.
func (g GroupPlacement) Most() int {
	if !g.Autoscale {
		return g.Count
	}
	sum := 0
	for _, n := range g.PlacementMax {
		sum += n
	}
	return max(g.Max, sum)
}

// GroupPlacements reads the node groups of chart values (live Application values, or NodeGroupValues' output under
// "nodeGroups").
func GroupPlacements(values map[string]any) []GroupPlacement {
	raw, _ := values["nodeGroups"].([]any)
	out := make([]GroupPlacement, 0, len(raw))
	for _, item := range raw {
		if ng, ok := item.(map[string]any); ok {
			out = append(out, groupPlacement(ng))
		}
	}
	return out
}

func groupPlacement(ng map[string]any) GroupPlacement {
	g := GroupPlacement{Name: digStr(ng, "name"), Flavor: digStr(ng, "machineFlavor"), Image: digStr(ng, "machineImageId")}
	g.Count, _ = intAt(ng, "machineCount")
	g.Cores, _ = intAt(ng, "machineCores")
	g.MemoryMiB, _ = intAt(ng, "machineMemoryMiB")
	g.DiskGiB, _ = intAt(ng, "machineRootVolume", "diskSize")
	g.Placement = placementOf(ng, "machinePlacement")
	if ng["autoscale"] == true {
		g.Autoscale = true
		g.Max, _ = intAt(ng, "machineCountMax")
		g.PlacementMax = placementOf(ng, "machinePlacementMax")
	}
	return g
}

// placementOf reads one placement map of a rendered group, nil when there is none.
func placementOf(group map[string]any, key string) map[string]int {
	p, _ := group[key].(map[string]any)
	if len(p) == 0 {
		return nil
	}
	out := map[string]int{}
	for node := range p {
		out[node], _ = intAt(p, node)
	}
	return out
}

// Nodes are the PVE nodes that hold the group's image, in the image string's order.
func (g GroupPlacement) Nodes() []string { return ImageNodes(g.Image) }

// Baseline is where the group's machines are now: the stored placement, else the chart's even split.
func (g GroupPlacement) Baseline() map[string]int {
	if len(g.Placement) > 0 {
		return g.Placement
	}
	return EvenSplit(g.Count, g.Nodes())
}

// ImageNodes lists the nodes of an image string "<node>=<vmid>,<node>=<vmid>".
func ImageNodes(image string) []string {
	var out []string
	for _, pin := range strings.Split(image, ",") {
		if node, _, ok := strings.Cut(strings.TrimSpace(pin), "="); ok && node != "" {
			out = append(out, node)
		}
	}
	return out
}

// ImageTemplates reads an image string as node → template VMID. A pin whose VMID is not a number is left out.
func ImageTemplates(image string) map[string]int {
	out := map[string]int{}
	for _, pin := range strings.Split(image, ",") {
		node, id, _ := strings.Cut(strings.TrimSpace(pin), "=")
		if vmid, err := strconv.Atoi(strings.TrimSpace(id)); err == nil && node != "" {
			out[node] = vmid
		}
	}
	return out
}

// EvenSplit is the chart's split of count machines over nodes when a group has no machinePlacement: count/n each, the
// first count%n nodes one more (templates/node-groups.yaml; TestEvenSplitMatchesChart renders both).
func EvenSplit(count int, nodes []string) map[string]int {
	out := map[string]int{}
	for i, node := range nodes {
		out[node] = count / len(nodes)
		if i < count%len(nodes) {
			out[node]++
		}
	}
	return out
}

// SetPlacement writes a group's machinePlacement into its rendered values. It refuses what the chart would: an empty
// map, a node the image string does not name, a sum that is not the count. The shares of a group that autoscales may
// sum to more than its minimum (the temporary count of a group that moves to other nodes), not to less. A bad map must
// never reach ArgoCD, which prunes: it would delete workers.
func SetPlacement(group map[string]any, placement map[string]int) error {
	sum, err := placementSum(group, placement)
	if err != nil {
		return err
	}
	count, _ := intAt(group, "machineCount")
	if len(placement) == 0 || sum < count || (sum > count && group["autoscale"] != true) {
		return fmt.Errorf("kamaji: node group %q: placement %v places %d machines, the group has %d", digStr(group, "name"), placement, sum, count)
	}
	group["machinePlacement"] = placementValue(placement)
	return nil
}

// SetPlacementMax writes the machinePlacementMax of a group that autoscales, after SetPlacement. It refuses what the
// chart would: shares that sum to less than the maximum, and one below the node's share of the minimum.
func SetPlacementMax(group map[string]any, placement map[string]int) error {
	sum, err := placementSum(group, placement)
	if err != nil {
		return err
	}
	if top, _ := intAt(group, "machineCountMax"); sum < top {
		return fmt.Errorf("kamaji: node group %q: maximum placement %v places %d machines, the maximum is %d", digStr(group, "name"), placement, sum, top)
	}
	for node, n := range placementOf(group, "machinePlacement") {
		if placement[node] < n {
			return fmt.Errorf("kamaji: node group %q: maximum placement %v is below the minimum's %d on %q", digStr(group, "name"), placement, n, node)
		}
	}
	group["machinePlacementMax"] = placementValue(placement)
	return nil
}

func placementSum(group map[string]any, placement map[string]int) (int, error) {
	nodes := ImageNodes(digStr(group, "machineImageId"))
	sum := 0
	for node, n := range placement {
		if !slices.Contains(nodes, node) || n < 0 {
			return 0, fmt.Errorf("kamaji: node group %q: placement on %q (%d) does not fit image nodes %v", digStr(group, "name"), node, n, nodes)
		}
		sum += n
	}
	return sum, nil
}

// LowerMax is where each node's share of the maximum top of a group that autoscales starts: at the share it holds, taken
// back until the shares sum to top, never one below what its node runs or its share of the minimum. A share that is
// below that is put up first, so the shares may sum to more than top: one that is less than what runs makes the
// autoscaler drain a machine it may then not remove, again and again. settleAutoscale lowers them as machines leave.
// They sum to less than top when more is asked for than was held; the rest is the caller's to place.
func LowerMax(share, live, minShare map[string]int, top int, nodes []string) map[string]int {
	out, sum := map[string]int{}, 0
	spare := func(node string) int { return out[node] - max(live[node], minShare[node]) }
	for _, node := range nodes {
		out[node] = max(share[node], live[node], minShare[node])
		sum += out[node]
	}
	for ; sum > top; sum-- {
		pick := nodes[0]
		for _, node := range nodes {
			if spare(node) > spare(pick) {
				pick = node
			}
		}
		if spare(pick) == 0 {
			break
		}
		out[pick]--
	}
	return out
}

// placementValue is a placement as chart values. Nodes with no replica are left out: the chart reads an absent node
// as 0.
func placementValue(placement map[string]int) map[string]any {
	out := map[string]any{}
	for node, n := range placement {
		if n > 0 {
			out[node] = n
		}
	}
	return out
}
