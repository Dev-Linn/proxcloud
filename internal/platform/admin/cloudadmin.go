package admin

// cloudadmin.go — the cloud-admin live reads: answered from the Proxmox provider
// config + live PVE reads (templates, flavor catalog, storage profiles, GPUs,
// public networks, regions).

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const cloudServiceCollection = "externalService"

// routeCloudAdmin registers the cloud-admin live reads.
func (h *Handler) routeCloudAdmin(r chi.Router) {
	r.Post("/service/proxmox/auth", h.proxmoxAuth)
	r.Get("/setup/proxmox-script", h.proxmoxSetupScript)
	r.Get("/service/{id}/seed-cleanup", h.seedCleanupStatus)
	r.Post("/service/{id}/storage/detect", h.proxmoxDetectStorage)
	r.Get("/service/{id}/firewall-size", h.proxmoxFirewallSize)
	r.Post("/service/{id}/server/{vmid}/migrate", h.proxmoxMigrateServer)
	r.Post("/service/{id}/server/{vmid}/sort-gpus", h.proxmoxSortGPUs)
	r.Put("/service/{id}/storage-classes", h.proxmoxStorageClasses)
	r.Get("/service/os-images", h.imagesAll)
	r.Get("/service/regions", h.serviceRegionsList)
	r.Get("/service/{id}/os-images", h.imagesByService)
	r.Get("/service/{id}/os-flavors", h.osFlavorsByService)
	// Kamaji chart-pin surface: list every managed cluster's pin; re-pin one or all onto the
	// provider's current chartVersion (the operator-side "platform update").
	r.Get("/service/{id}/k8s-clusters", h.kamajiClusterPins)
	r.Post("/service/{id}/k8s-clusters/bump-chart", h.kamajiClusterBumpAll)
	r.Post("/service/{id}/k8s-clusters/{clusterId}/bump-chart", h.kamajiClusterBump)
	r.Get("/service/{id}/k8s-clusters/{clusterId}/machines", h.kamajiClusterMachines)
	r.Post("/service/{id}/k8s-clusters/{clusterId}/machines/{machine}/replace", h.kamajiClusterMachineReplace)
	r.Post("/service/{id}/k8s-clusters/{clusterId}/csi-gateway", h.kamajiClusterCSIGateway)
	r.Post("/service/{id}/k8s-clusters/{clusterId}/block-volumes", h.kamajiClusterBlockVolumes)
	r.Get("/service/{id}/block-volumes", h.blockVolumes)
	r.Post("/service/{id}/block-volumes", h.blockVolumesEnsure)
	r.Get("/service/{id}/k8s-clusters/{clusterId}/load-balancer", h.kamajiClusterLoadBalancerView)
	r.Post("/service/{id}/k8s-clusters/{clusterId}/load-balancer", h.kamajiClusterLoadBalancer)
	r.Get("/service/{id}/k8s-clusters/{clusterId}/worker-firewall", h.kamajiClusterWorkerFirewall)
	r.Post("/service/{id}/k8s-clusters/{clusterId}/worker-firewall", h.kamajiClusterWorkerFirewall)
	r.Delete("/service/{id}/k8s-clusters/{clusterId}/worker-firewall", h.kamajiClusterWorkerFirewall)
	// Dbaas chart-pin surface — same shape for managed databases.
	r.Get("/service/{id}/db-clusters", h.dbaasClusterPins)
	r.Post("/service/{id}/db-clusters/bump-chart", h.dbaasClusterBumpAll)
	r.Post("/service/{id}/db-clusters/{clusterId}/bump-chart", h.dbaasClusterBump)
	r.Get("/service/{id}/gpu-info", h.gpuInfo)
	r.Get("/service/{id}/unpriced-flavors", h.unpricedFlavors)
	r.Get("/service/{id}/volume/types", h.volumeTypes)
	r.Get("/cloud-resource/public-networks/{id}", h.publicNetworks)
	// listFlavors — the curated flavor catalog (Proxmox has no live flavors).
	r.Get("/flavor-categories/flavors", h.flavorsAll)
}

// ── helpers ────────────────────────────────────────────────────────────────

func (h *Handler) serviceRegions(es *externalservice.ExternalService) []string {
	rs := es.RegionNames()
	if len(rs) == 0 {
		if h.defaultRegion != "" {
			return []string{h.defaultRegion}
		}
		return []string{""}
	}
	return rs
}

// regionMeta reads config.regions[region] → (displayName, country); blanks when absent.
func regionMeta(es *externalservice.ExternalService, region string) (displayName, country string) {
	regions, ok := es.Config["regions"].(map[string]any)
	if !ok {
		return "", ""
	}
	m, ok := regions[region].(map[string]any)
	if !ok {
		return "", ""
	}
	return str(m["displayName"]), str(m["country"])
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// loadServiceOr writes the not-found (HTTP 500 "Service not found: %s") and returns false when
// the externalService is absent.
func (h *Handler) loadServiceOr(w http.ResponseWriter, r *http.Request, id string) (*externalservice.ExternalService, bool) {
	if h.esSvc == nil {
		httpx.WriteError(w, serviceNotFoundErr(id))
		return nil, false
	}
	es, err := h.esSvc.Get(r.Context(), id)
	if err != nil || es == nil {
		httpx.WriteError(w, serviceNotFoundErr(id))
		return nil, false
	}
	return es, true
}

// ── DTOs ───────────────────────────────────────────────────────────────────

// ImagesByLocationDto is the admin FE's images-by-location shape;
// images are the provider's OS templates rendered image-like.
type ImagesByLocationDto struct {
	ServiceID         string           `json:"serviceId"`
	ServiceName       string           `json:"serviceName"`
	Region            string           `json:"region"`
	RegionDisplayName string           `json:"regionDisplayName"`
	Images            []map[string]any `json:"images"`
}

// VolumeTypes is the volume-types response (storage-profile slugs on this fork).
type VolumeTypes struct {
	Region      string   `json:"region"`
	VolumeTypes []string `json:"volumeTypes"`
}

// Location is one region location entry.
type Location struct {
	Name        string `json:"name"`
	ServiceID   string `json:"serviceId"`
	ServiceName string `json:"serviceName"`
	Region      string `json:"region"`
	Country     string `json:"country,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
}

// GPUModelCapacity is one GPU model's device counts.
type GPUModelCapacity struct {
	Name  string `json:"name"`
	Total int    `json:"total"`
	InUse int    `json:"inUse"`
}

// GPURegionCapacity is the gpu-info response entry.
type GPURegionCapacity struct {
	Region string             `json:"region"`
	Gpus   []GPUModelCapacity `json:"gpus"`
	// Cards is every card, by node, socket and address: the order in which a server gets them.
	Cards []GPUCardView `json:"cards"`
	// Problems are those that belong to no card.
	Problems []string `json:"problems"`
}

// GPUCardView is one card for the operator: where it is, who has it, what is wrong with it.
type GPUCardView struct {
	Node    string `json:"node"`
	Address string `json:"address"` // several, separated by a space, when one mapping holds several cards
	Mapping string `json:"mapping"`
	Model   string `json:"model"`
	Socket  *int   `json:"socket"` // null = unknown
	Switch  string `json:"switch,omitempty"`
	Group   string `json:"group,omitempty"` // the IOMMU group
	Link    string `json:"link,omitempty"`
	Free    bool   `json:"free"`
	// Holders are the VMs that have it; vmid 0 is a server being built.
	Holders  []GPUCardHolder `json:"holders"`
	Problems []string        `json:"problems"`
}

// GPUCardHolder is a VM that has a card.
type GPUCardHolder struct {
	VMID      int    `json:"vmid"`
	Name      string `json:"name"`
	UntilStop bool   `json:"untilStop,omitempty"`
}

// ── handlers ───────────────────────────────────────────────────────────────

// pveTemplateImages renders a proxmox provider's template catalog image-like.
func (h *Handler) pveTemplateImages(ctx context.Context, es *externalservice.ExternalService) []map[string]any {
	out := []map[string]any{}
	var rows []pve.ClusterResource
	if h.pveFor != nil {
		if ps, err := h.pveFor(es); err == nil {
			rows, _ = ps.C.ClusterResources(ctx, "vm") // an unreachable cluster leaves the configured pins
		}
	}
	for _, t := range es.PVEImages(rows) {
		out = append(out, map[string]any{
			"id": t.Slug, "name": t.Name, "status": "active", "visibility": "public",
			"os_distro": t.OSDistro, "min_disk": t.MinDiskGb,
		})
	}
	return out
}

// imagesByService: the provider's OS templates per region. ADMIN_SERVICE_READ.
func (h *Handler) imagesByService(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	out := []ImagesByLocationDto{}
	if es.IsProxmox() {
		for _, region := range h.serviceRegions(es) {
			display, _ := regionMeta(es, region)
			out = append(out, ImagesByLocationDto{
				ServiceID: es.ID, ServiceName: es.Name, Region: region,
				RegionDisplayName: display, Images: h.pveTemplateImages(r.Context(), es),
			})
		}
	}
	httpx.List(w, r, out)
}

// imagesAll: templates across every provider. ADMIN_SERVICE_READ.
func (h *Handler) imagesAll(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	out := []ImagesByLocationDto{}
	if h.esSvc != nil {
		services, _ := h.esSvc.ListByType(r.Context(), externalservice.TypeCloud)
		for i := range services {
			es := &services[i]
			if es.IsDisabled() || !es.IsProxmox() {
				continue
			}
			for _, region := range h.serviceRegions(es) {
				display, _ := regionMeta(es, region)
				out = append(out, ImagesByLocationDto{
					ServiceID: es.ID, ServiceName: es.Name, Region: region,
					RegionDisplayName: display, Images: h.pveTemplateImages(r.Context(), es),
				})
			}
		}
	}
	httpx.List(w, r, out)
}

// osFlavorsByService: the curated flavor catalog in live-flavor shape. ADMIN_SERVICE_READ.
func (h *Handler) osFlavorsByService(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	out := []map[string]any{}
	if h.pveFlavors != nil && es.IsProxmox() {
		region := es.PVERegion()
		if fls, err := h.pveFlavors.List(r.Context(), false); err == nil {
			for i := range fls {
				out = append(out, fls[i].LiveShape(es.ID, region))
			}
		}
	}
	httpx.List(w, r, out)
}

// flavorsAll: the curated flavor catalog flattened (feeds the flavor-category form).
// ADMIN_FLAVOR_CATEGORY_MANAGE.
func (h *Handler) flavorsAll(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:flavor_category:manage") {
		return
	}
	out := []map[string]any{}
	if h.pveFlavors != nil {
		if fls, err := h.pveFlavors.List(r.Context(), false); err == nil {
			for i := range fls {
				name := fls[i].Name
				if name == "" {
					name = fls[i].Slug
				}
				out = append(out, map[string]any{
					"id": fls[i].Slug, "name": name, "vcpus": fls[i].VCPUs,
					"ram": fls[i].RAMMb, "disk": fls[i].DiskGb,
					"extraSpecs": fls[i].ExtraSpecs(),
				})
			}
		}
	}
	httpx.List(w, r, out)
}

// gpuInfo: the provider's GPU capacity per model, and its cards. ADMIN_SERVICE_READ.
func (h *Handler) gpuInfo(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	out := []GPURegionCapacity{}
	if es.IsProxmox() && h.pveFor != nil {
		if ps, err := h.pveFor(es); err == nil {
			out = append(out, h.gpuRegion(r.Context(), ps, es))
		}
	}
	httpx.List(w, r, out)
}

func (h *Handler) gpuRegion(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) GPURegionCapacity {
	out := GPURegionCapacity{Region: es.PVERegion(), Gpus: []GPUModelCapacity{}, Cards: []GPUCardView{}, Problems: []string{}}
	aliases := es.PVEGPUAliases()
	if len(aliases) == 0 {
		return out
	}
	var holds func(context.Context) ([]pve.GPUHold, error)
	if h.gpuHolds != nil {
		holds = func(ctx context.Context) ([]pve.GPUHold, error) { return h.gpuHolds(ctx, es) }
	}
	cards, err := ps.GPUCards(ctx, "", es.PVEGPUAliasOf, holds)
	if err != nil {
		slog.Warn("gpu info: read the cards", "serviceId", es.ID, "err", err)
		out.Problems = append(out.Problems, "The GPU cards could not be read from Proxmox: "+err.Error())
		return out
	}
	mapped, found, unchecked := map[string]bool{}, map[string]map[string][]string{}, map[string]bool{}
	for _, c := range cards {
		mapped[c.MappingID] = true
		if c.NodeDown {
			unchecked[c.Node] = true
		} else if _, asked := found[c.Node]; !asked {
			problems, err := ps.C.PCIMappingProblems(ctx, c.Node)
			if err != nil {
				unchecked[c.Node] = true
			}
			found[c.Node] = problems
		}
		v := GPUCardView{Node: c.Node, Address: strings.Join(c.Addrs, " "), Mapping: c.MappingID, Model: c.Alias, Switch: cards.SwitchOf(c),
			Group: c.Group, Link: c.Link, Free: c.Free(), Holders: []GPUCardHolder{}, Problems: append(c.Problems(), found[c.Node][c.MappingID]...)}
		if c.Socket >= 0 {
			v.Socket = &c.Socket
		}
		for _, by := range c.Holders {
			v.Holders = append(v.Holders, GPUCardHolder(by))
		}
		out.Cards = append(out.Cards, v)
	}
	for _, node := range slices.Sorted(maps.Keys(unchecked)) {
		out.Problems = append(out.Problems, "Node "+node+" did not check its mappings against its hardware: it does not answer, or the token may not ask it")
	}
	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		total, free := cards.Count(alias)
		out.Gpus = append(out.Gpus, GPUModelCapacity{Name: alias, Total: total, InUse: total - free})
		for _, id := range aliases[alias] {
			if !mapped[id] {
				out.Problems = append(out.Problems, "The provider's gpus name the mapping "+id+", which Proxmox does not have or does not show to the token")
			}
		}
	}
	return out
}

// volumeTypes: the provider's storage-profile slugs per region. ADMIN_SERVICE_READ.
func (h *Handler) volumeTypes(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	out := []VolumeTypes{}
	if es.IsProxmox() {
		names := []string{}
		for slug := range es.PVEStorageProfiles() {
			names = append(names, slug)
		}
		out = append(out, VolumeTypes{Region: es.PVERegion(), VolumeTypes: names})
	}
	httpx.List(w, r, out)
}

// serviceRegionsList: every provider's configured regions. ADMIN_SERVICE_READ.
func (h *Handler) serviceRegionsList(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	out := []Location{}
	if h.esSvc != nil {
		services, _ := h.esSvc.List(r.Context())
		for i := range services {
			es := &services[i]
			for _, region := range es.RegionNames() {
				display, country := regionMeta(es, region)
				out = append(out, Location{
					Name: region, ServiceID: es.ID, ServiceName: es.Name,
					Region: region, Country: country, DisplayName: display,
				})
			}
		}
	}
	httpx.List(w, r, out)
}

// publicNetworks: the provider's admin-designated public networks (the per-project
// allow-list picker source). ADMIN_CLOUD_RESOURCE_READ.
func (h *Handler) publicNetworks(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:cloud_resource:read") {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	out := []map[string]any{}
	if es.IsProxmox() {
		for _, pn := range es.PVENetworkConfig().PublicNetworks {
			out = append(out, map[string]any{"id": pn.ID, "name": pn.Name})
		}
	}
	httpx.List(w, r, out)
}
