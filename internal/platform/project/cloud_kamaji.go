package project

// cloud_kamaji.go — the client write surface for kamaji Managed-Kubernetes clusters. A kamaji
// provider has no compute tenant of its own, so KUBERNETES_CLUSTER writes bypass the generic
// WriteService entirely (ceph precedent) and go through kamaji.Service: Application CR on the
// management cluster in, status via the sync. Worker VMs land in the project's own compute
// service (plan D4) — the create leg (cloud_kamaji_create.go) prepares the mgmt-side cloud
// credentials secret.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// newClusterID mints the platform identifier every k8s-side object is named by (Application,
// helm release, CAPI Cluster, TCP, DNS). Customer names are display-only (plan §9) — this id is
// what keeps duplicate names, unicode input and the RFC1123/63-char limit out of the system. The prefix is for a person
// reading a listing: clusters made earlier keep another one, so nothing may read a cluster from its id's shape.
func newClusterID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "pc-c-" + hex.EncodeToString(b)
}

// kamajiCreate handles the KUBERNETES_CLUSTER leg of cloudCreate for a kamaji provider.
func (h *Handler) kamajiCreate(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, req providers.CreateRequest) {
	if req.Type != cloud.TypeKubernetesCluster {
		h.fail(w, httpx.BadRequest("A Managed Kubernetes service only provisions KUBERNETES_CLUSTER resources"))
		return
	}
	if h.kamajiFor == nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "managed kubernetes is not configured")
		return
	}
	ks, err := h.kamajiFor(es)
	if err != nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "managed kubernetes is not available")
		return
	}
	spec, err := kamajiSpecFromData(proj.ID, req.Data)
	if err != nil {
		h.fail(w, httpx.BadRequest(err.Error()))
		return
	}
	if spec.HA {
		if err := haRefusal(h.kamajiHA(r.Context(), es)); err != nil {
			h.fail(w, err)
			return
		}
	}
	if err := kamajiCreateAllowed(ks, &spec); err != nil {
		h.fail(w, err)
		return
	}
	// GPU worker quota rides the same platform gate as servers (Phase K re-checks
	// against PVE mapping capacity too).
	if err := h.enforceGPUQuotaForNodeGroups(r.Context(), proj, es.ID, spec.NodeGroups, nil); err != nil {
		h.fail(w, err)
		return
	}
	// Detached like the other PVE write paths: a browser leaving mid-create must not strand tokens.
	ctx := context.WithoutCancel(r.Context())
	// One placement and quota check at a time per compute provider, held until the Application records this one
	// (kamajiPlaceLock): the quota counts the workers the sibling clusters' values ask for and no row holds yet.
	compute, release, err := h.kamajiHoldCompute(ctx, func() (*externalservice.ExternalService, error) {
		// The Kubernetes provider as it is now, the second time with the lock held. A platform run that turns on the memory
		// requests of control planes writes them on the provider, takes this lock once and then looks for clusters without
		// them: a cluster made from the settings read before the lock could come after that look, without them.
		now, err := h.esSvc.Get(ctx, es.ID)
		if err != nil {
			return nil, err
		}
		if ks, err = h.kamajiFor(now); err != nil {
			return nil, err
		}
		es = now
		if err := kamajiCreateAllowed(ks, &spec); err != nil {
			return nil, err
		}
		return h.kamajiCompute(ctx, proj, ks.Config().Defaults)
	})
	if err != nil {
		h.fail(w, err)
		return
	}
	defer release()
	ctx = kamajiReadOnce(ctx)
	unhold, err := h.kamajiAdmitCluster(ctx, proj, compute, ks, &spec)
	defer unhold() // once the row is there: the quota finds the cluster by it
	if err != nil {
		h.fail(w, err)
		return
	}
	sec, err := h.kamajiProvisionCluster(ctx, proj, compute, ks, &spec)
	if err != nil {
		h.fail(w, err)
		return
	}
	var data map[string]any
	if err = h.kamajiMarkScaled(ctx, es.ID, spec.NodeGroups); err == nil {
		data, err = ks.CreateCluster(ctx, spec, sec)
	}
	if err != nil {
		if rerr := ks.AbandonCluster(ctx, proj.ID, spec.ID, sec.ComputeServiceID); rerr != nil {
			slog.Warn("kamaji: release after a failed create, the sweep retries", "cluster", spec.ID, "err", rerr)
		}
		h.fail(w, err)
		return
	}
	now := time.Now().UTC()
	region := proj.ServiceRegion(es.ID)
	if region == "" {
		region = es.KamajiRegion()
	}
	cr := &cloud.CloudResource{
		ServiceID: es.ID, Region: region, ProjectID: proj.ID,
		Type: cloud.TypeKubernetesCluster, ExternalID: spec.ID,
		Data: data, CreatedAt: &now, UpdatedAt: &now,
	}
	saved, err := h.cloud.Insert(ctx, cr)
	if err != nil {
		// The quota and the placement of others find a cluster by its row. Without one nobody would see the room it holds,
		// and the answer says that nothing was made: it goes again.
		if derr := ks.DeleteCluster(ctx, proj.ID, spec.ID); derr != nil {
			slog.Error("kamaji: a cluster without its row was not deleted, the next sync lists it", "cluster", spec.ID, "err", derr)
		} else {
			h.kamajiQueueRelease(ctx, es.ID, proj.ID, spec.ID)
		}
		h.fail(w, err)
		return
	}
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_CREATE", "", saved)
	httpx.OK(w, *saved)
}

// kamajiCreateAllowed is why the provider, as ks has it, does not make this cluster, or nil.
func kamajiCreateAllowed(ks *kamaji.Service, spec *kamaji.ClusterSpec) error {
	for _, err := range []error{spec.ValidateCreate(ks.Config().Defaults), kamaji.ValidateCreateAddons(ks.Config().ChartVersion, spec.Addons),
		kamaji.ValidateGatewayFabricKubernetes(spec.Version, spec.Addons)} {
		if err != nil {
			return httpx.BadRequest(err.Error())
		}
	}
	if slices.ContainsFunc(spec.NodeGroups, autoscales) && !kamaji.ChartHasAutoscale(ks.Config().ChartVersion) {
		return errAutoscaleProviderChart
	}
	return nil
}

// kamajiDelete handles the KUBERNETES_CLUSTER leg of cloudDelete: Application delete (ArgoCD's
// resources-finalizer cascades the rendered chart) + cache archive.
func (h *Handler) kamajiDelete(ctx context.Context, es *externalservice.ExternalService, proj *Project, cr *cloud.CloudResource) error {
	if h.kamajiFor == nil {
		return fmt.Errorf("managed kubernetes is not configured")
	}
	ks, err := h.kamajiFor(es)
	if err != nil {
		return err
	}
	if err := ks.DeleteCluster(ctx, proj.ID, cr.ExternalID); err != nil {
		return err
	}
	h.kamajiQueueRelease(context.WithoutCancel(ctx), es.ID, proj.ID, cr.ExternalID)
	if err := h.cloud.DeleteAndArchive(ctx, cr, time.Now().UTC()); err != nil {
		return err
	}
	h.dropClusterRegistryTokens(ctx, cr)
	return nil
}

// kamajiPruneMachineDeployments runs after the values patch of SET_NODE_GROUPS and of UPGRADE: the MachineDeployments
// the new values no longer render are deleted here, because nothing else deletes them (kamaji.PruneMachineDeployments).
// It never fails the action: the values are changed already, and the next node group change or upgrade of the cluster
// deletes what this one could not. A management cluster whose ClusterRole is older than this delete answers 403.
// The object of a group the values still hold is left until the group's workers on its other nodes are ready; the
// services sync and a read of the project's clusters delete it then (kamaji.ClusterSyncProvider.List).
func kamajiPruneMachineDeployments(ctx context.Context, ks *kamaji.Service, projectID, clusterID string) {
	gone, err := ks.PruneMachineDeployments(context.WithoutCancel(ctx), projectID, clusterID)
	if err != nil {
		slog.Warn("kamaji: a MachineDeployment the cluster's values no longer render was not deleted, its workers stay until the next node group change or upgrade of the cluster; on a 403 apply deploy/mgmt-cluster/rbac.yaml again or move the managed-services platform to proxcloud-platform chart 0.1.4 or later",
			"cluster", clusterID, "deleted", gone, "err", err)
		return
	}
	if len(gone) > 0 {
		slog.Info("kamaji: deleted the MachineDeployments the cluster's values no longer render", "cluster", clusterID, "deleted", gone)
	}
}

func (h *Handler) failKubeconfig(w http.ResponseWriter, cr *cloud.CloudResource, err error) {
	if errors.Is(err, kamaji.ErrKubeconfigNotReady) {
		if kamaji.KubeconfigPending(cr.Data, cr.CreatedAt) {
			w.Header().Set("Retry-After", "10")
			err = httpx.NewError(http.StatusConflict, http.StatusConflict, "The control plane is still being created. Try again in a moment.")
		} else {
			err = httpx.NewError(http.StatusConflict, http.StatusConflict, "The kubeconfig is unavailable. Contact the operator.").WithCause(err)
		}
	}
	h.fail(w, err)
}

// kamajiAction serves the per-cluster actions; reports whether it handled the request
// (bucketSettingsAction precedent). Actions:
//   - GET_KUBECONFIG          → {result:{kubeconfig}} — fetched on demand, never stored (plan D5)
//   - UPGRADE {version}       → bumps kubernetesVersion + re-resolves node-group images; the CP
//     rolls first (Kamaji blue/green), node groups rotate off the same values change; guarded to
//     one minor at a time, never backwards
//   - SET_NODE_GROUPS {nodeGroups} → replaces the nodeGroups value (add/remove/resize/labels/taints)
//   - SET_HA {ha: true}       → three control plane replicas instead of one, never back (cloud_kamaji_ha.go)
//   - SET_FIXED_NODES_ANNOUNCE {enabled} → only nodes of fixed node groups announce the addresses of the cluster's own
//     MetalLB (kamaji.Announcers), or all nodes again
//   - SET_OIDC {oidc}         → replaces the customer OIDC block; empty issuerUrl disables
//   - REPLACE_MACHINE {machine, confirm} → deletes one worker Machine; Cluster API makes a new one. confirm is
//     needed for the last Ready node of a group
//   - GET_LOAD_BALANCER → the cluster's load balancer (LBClusterView); null when the cluster has no controller
//   - ENABLE_BLOCK_VOLUMES {makeDefault} → block StorageClasses for a cluster that has none (enableOwnBlockVolumes);
//     makeDefault is needed when that takes the default from a class the cluster has
//   - RELEASE_LOAD_BALANCER_ADDRESS {address} → gives back one address the cluster keeps (lbClusterReleaseKept)
func (h *Handler) kamajiAction(w http.ResponseWriter, r *http.Request, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource, action string, data map[string]any) bool {
	if !es.IsKamaji() || cr.Type != cloud.TypeKubernetesCluster {
		return false
	}
	if h.kamajiFor == nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "managed kubernetes is not configured")
		return true
	}
	ks, err := h.kamajiFor(es)
	if err != nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "managed kubernetes is not available")
		return true
	}
	switch action {
	case "GET_KUBECONFIG":
		kc, err := ks.AdminKubeconfig(r.Context(), proj.ID, cr.ExternalID)
		if err != nil {
			h.failKubeconfig(w, cr, err)
			return true
		}
		httpx.OK(w, map[string]any{"result": map[string]any{"kubeconfig": string(kc)}})
		return true

	case "UPGRADE":
		version, _ := data["version"].(string)
		d := ks.Config().Defaults
		if version == "" {
			h.fail(w, httpx.BadRequest("version is required"))
			return true
		}
		recorded, err := kamajiRecorded(r.Context(), ks, cr.ExternalID)
		if err != nil {
			h.fail(w, err)
			return true
		}
		// Also on a chart that places nothing: a cluster whose Proxmox is not known is not changed.
		compute, release, err := h.kamajiHoldCompute(r.Context(), func() (*externalservice.ExternalService, error) {
			return h.kamajiComputeOf(r.Context(), proj, recorded, d)
		})
		if err != nil {
			h.fail(w, err)
			return true
		}
		defer release()
		placer := h.kamajiPlacer(r.Context(), ks, compute, proj, cr)
		err = ks.PatchClusterChartValues(r.Context(), cr.ExternalID, func(values map[string]any, chartVersion string) error {
			return kamajiUpgradeValues(values, chartVersion, version, d, placer)
		})
		if err != nil {
			h.fail(w, err)
			return true
		}
		kamajiPruneMachineDeployments(r.Context(), ks, proj.ID, cr.ExternalID)
		httpx.OK(w, map[string]any{"result": "UPGRADING"})
		return true

	case "SET_NODE_GROUPS":
		groups, err := kamajiNodeGroups(data["nodeGroups"])
		if err != nil || len(groups) == 0 {
			h.fail(w, httpx.BadRequest("nodeGroups: at least one valid node group is required"))
			return true
		}
		d := ks.Config().Defaults
		if err := validateNodeGroupShapes(groups, d); err != nil {
			h.fail(w, httpx.BadRequest(err.Error()))
			return true
		}
		recorded, err := kamajiRecorded(r.Context(), ks, cr.ExternalID)
		if err != nil {
			h.fail(w, err)
			return true
		}
		// The check reads the siblings' live values for the quota and this cluster's MachineDeployments, so it runs
		// under the place lock and the values patch that records the edit comes after it (cloud_kamaji_create.go).
		compute, release, err := h.kamajiHoldCompute(r.Context(), func() (*externalservice.ExternalService, error) {
			return h.kamajiComputeOf(r.Context(), proj, recorded, d)
		})
		if err != nil {
			h.fail(w, err)
			return true
		}
		defer release()
		r = r.WithContext(kamajiReadOnce(r.Context()))
		// What the edit adds is held until the values are written, or the edit is refused.
		unhold, err := h.KamajiCheckNodeGroups(r.Context(), proj, compute, d, ks, cr, groups)
		defer func() { unhold() }()
		if err != nil {
			h.fail(w, err)
			return true
		}
		// GPU gate on the DELTA vs the cluster's current groups. It asks for nothing today: KamajiCheckNodeGroups has
		// just refused every GPU flavor (kamajiHydrateGroups).
		// ponytail: the baseline is the row's replicas, which kamajiEnforceQuota no longer trusts alone. Take it from the
		// worker rows as there when a node group can hold a GPU flavor.
		if err := h.enforceGPUQuotaForNodeGroups(r.Context(), proj, es.ID, groups, nodeGroupsFromCache(cr)); err != nil {
			h.fail(w, err)
			return true
		}
		placer := h.kamajiPlacer(r.Context(), ks, compute, proj, cr)
		placer.chartPin = ks.Config().ChartVersion
		placer.quota = func(groups []kamaji.NodeGroup) (err error) {
			unhold() // the check would count this edit's own hold as used
			unhold, err = h.kamajiHoldQuota(r.Context(), proj, compute, d, ks, cr, groups)
			return err
		}
		err = ks.PatchClusterChartValues(r.Context(), cr.ExternalID, func(values map[string]any, chartVersion string) error {
			if err := kamajiSetGroupsValues(values, chartVersion, groups, d, placer); err != nil {
				return err
			}
			return h.kamajiMarkScaled(r.Context(), es.ID, groups)
		})
		if err != nil {
			h.fail(w, err)
			return true
		}
		kamajiPruneMachineDeployments(r.Context(), ks, proj.ID, cr.ExternalID)
		// The quota falls back to the cluster's row when the management cluster does not answer (kamajiReserve), so the new
		// bounds go there now and not with the next sync.
		if slices.ContainsFunc(groups, autoscales) || slices.ContainsFunc(nodeGroupsWanted(cr), autoscales) {
			h.refreshKamajiClusters(context.WithoutCancel(r.Context()), proj)
		}
		httpx.OK(w, map[string]any{"result": "UPDATING"})
		return true

	case "SET_HA":
		h.kamajiSetHA(w, r, es, ks, cr, data)
		return true

	case "SET_FIXED_NODES_ANNOUNCE":
		on, sent := data["enabled"].(bool)
		if !sent {
			h.fail(w, httpx.BadRequest("enabled must be true or false"))
			return true
		}
		if err := ks.SetFixedNodesAnnounce(r.Context(), proj.ID, cr.ExternalID, on); err != nil {
			h.fail(w, err)
			return true
		}
		h.refreshKamajiClusters(context.WithoutCancel(r.Context()), proj) // the page says which node groups answer now
		httpx.OK(w, map[string]any{"result": "UPDATING"})
		return true

	case "SET_OIDC":
		// Post-create OIDC (re)configuration — same chart block the create wizard sets; an empty
		// issuerUrl disables OIDC on the apiserver.
		oidc := map[string]string{}
		if m, ok := data["oidc"].(map[string]any); ok {
			for k, v := range m {
				if s := strAny(v); s != "" {
					oidc[k] = s
				}
			}
		}
		err := ks.PatchClusterValues(r.Context(), cr.ExternalID, func(values map[string]any) error {
			// signingAlgs is operator/advanced config the UI form doesn't carry — preserve the
			// existing value unless the request explicitly sets it.
			if _, sent := oidc["signingAlgs"]; !sent {
				if prev := digAnyStr(values, "oidc", "signingAlgs"); prev != "" {
					oidc["signingAlgs"] = prev
				}
			}
			if block := kamaji.OIDCValues(oidc); block != nil {
				values["oidc"] = block
			} else {
				delete(values, "oidc")
			}
			return nil
		})
		if err != nil {
			h.fail(w, err)
			return true
		}
		httpx.OK(w, map[string]any{"result": "UPDATING"})
		return true

	case "ROTATE_KUBECONFIG":
		if err := ks.RotateKubeconfig(r.Context(), proj.ID, cr.ExternalID); err != nil {
			h.failKubeconfig(w, cr, err)
			return true
		}
		httpx.OK(w, map[string]any{"result": "ROTATING"})
		return true

	case "SET_ADDONS":
		// Post-create curated picks merge with current values, preserving choices omitted by older
		// clients and the separately retained legacy ingress release.
		addons, err := kamajiAddons(data["addons"])
		if err != nil {
			h.fail(w, httpx.BadRequest(err.Error()))
			return true
		}
		// Merge against the live pin and values: older clients must not erase a newer controller,
		// and legacy ingress traffic cannot be removed by an unrelated metrics/certificate edit.
		err = ks.PatchAddons(r.Context(), cr.ExternalID, addons)
		if err != nil {
			h.fail(w, err)
			return true
		}
		httpx.OK(w, map[string]any{"result": "UPDATING"})
		return true

	case "REPLACE_MACHINE":
		// One worker is deleted and Cluster API makes a new one in its place: the way out for a machine that failed its
		// one join. The count, the placement and so the quota stay as they are.
		machine := strAny(data["machine"])
		if machine == "" {
			h.fail(w, httpx.BadRequest("machine: the name of the node to replace is required"))
			return true
		}
		confirm, _ := data["confirm"].(bool)
		if err := ks.ReplaceMachine(r.Context(), cr.ExternalID, machine, confirm); err != nil {
			h.fail(w, kamaji.ReplaceMachineError(err))
			return true
		}
		httpx.OK(w, map[string]any{"result": "REPLACING"})
		return true

	case "GET_LOAD_BALANCER":
		// The mode is in the row's data (load_balancer); this adds what only the portal knows: the controller's last
		// call and the balancer its first Service built.
		v, err := h.lbClusterView(r.Context(), cr.ExternalID)
		if err != nil {
			h.fail(w, err)
			return true
		}
		if v != nil && v.projectID != proj.ID {
			v = nil
		}
		httpx.OK(w, map[string]any{"result": v})
		return true

	case "RELEASE_LOAD_BALANCER_ADDRESS":
		// An address a Service left behind with proxcloud.io/lb-keep-address: it is billed and in the quota until
		// it is released here, taken by a Service that names it, or the cluster goes.
		if err := h.lbClusterReleaseKept(r.Context(), proj, cr.ExternalID, strAny(data["address"])); err != nil {
			h.fail(w, err)
			return true
		}
		httpx.OK(w, map[string]any{"result": "RELEASING"})
		return true

	case "ENABLE_BLOCK_VOLUMES":
		makeDefault, _ := data["makeDefault"].(bool)
		rep, err := h.enableOwnBlockVolumes(r.Context(), es, ks, cr.ExternalID, makeDefault)
		if err != nil {
			h.fail(w, err)
			return true
		}
		httpx.OK(w, map[string]any{"result": map[string]any{"storageClasses": rep.StorageClasses, "defaultClass": rep.DefaultClass}})
		return true

	case "APPLY_PLATFORM_UPDATE":
		// Re-pins the cluster onto the provider's CURRENT chart version — the customer's opt-in
		// "platform update". The target is server-side authority (never client-supplied): the
		// only version on offer is the one the operator pinned on the provider.
		pin := ks.Config().ChartVersion
		if pin == "" {
			h.fail(w, httpx.BadRequest("no platform version is pinned on this provider"))
			return true
		}
		if err := ks.SetChartVersion(r.Context(), cr.ExternalID, pin); err != nil {
			h.fail(w, err)
			return true
		}
		httpx.OK(w, map[string]any{"result": "UPDATING"})
		return true
	}
	return false
}

// validateNodeGroupShapes re-runs the create-time node-group SHAPE rules for SET_NODE_GROUPS
// (name/flavor required, count/min/max sanity) — allowlist enforcement happens inside the
// values patch where the cluster's current groups are known. Of the provider's defaults only the
// root disk size and the shared workers are passed: a group without rootVolumeGiB is valid when the
// provider has one, as at create, and shared workers do not autoscale. The versions stay out, so the
// image variant is resolved by the values patch.
func validateNodeGroupShapes(groups []kamaji.NodeGroup, d kamaji.ClusterDefaults) error {
	spec := kamaji.ClusterSpec{ID: "x", ProjectID: "x", Version: "x", NodeGroups: groups}
	return spec.Validate(kamaji.ClusterDefaults{RootVolumeGiB: d.RootVolumeGiB, Shared: d.Shared})
}

// prevGroupIndex indexes the live values' nodeGroups by name → flavor / imageId / imageVariant.
func prevGroupIndex(values map[string]any) (flavor, image, variant map[string]string) {
	flavor, image, variant = map[string]string{}, map[string]string{}, map[string]string{}
	raw, _ := values["nodeGroups"].([]any)
	for _, r := range raw {
		g, ok := r.(map[string]any)
		if !ok {
			continue
		}
		name, _ := g["name"].(string)
		if name == "" {
			continue
		}
		flavor[name], _ = g["machineFlavor"].(string)
		image[name], _ = g["machineImageId"].(string)
		variant[name], _ = g["imageVariant"].(string)
	}
	return flavor, image, variant
}

// rotateNodeGroupImages re-points every rendered group at the target version's image of its OWN
// variant — the UPGRADE leg. Refused when the provider does not offer the target version (an empty
// version set offers none, as at create: kamaji.ClusterSpec.ValidateCreate) or a variant carries no
// image for it.
func rotateNodeGroupImages(values map[string]any, d kamaji.ClusterDefaults, version string) error {
	if _, ok := d.Versions[version]; !ok {
		return httpx.BadRequest("version is not offered by this provider")
	}
	groups, _ := values["nodeGroups"].([]any)
	for _, raw := range groups {
		g, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		variant, _ := g["imageVariant"].(string)
		img := d.ImageFor(version, variant)
		if img == "" {
			if variant != "" {
				name, _ := g["name"].(string)
				return httpx.BadRequest(fmt.Sprintf("node group %q: image variant %q is not offered for version %s — update the provider's image variants first", name, variant, version))
			}
			continue
		}
		g["machineImageId"] = img
	}
	return nil
}

// applyNodeGroupImages settles each rendered group's machineImageId — the SET_NODE_GROUPS leg. rendered carries the
// provider's image of today, or none. A group whose variant is UNCHANGED keeps its image, whatever the operator has made
// of the version since: the chart names the machine template by its image, so another one replaces the group's workers,
// and only an upgrade is asked for that. It takes today's image only when that costs no machine that ever came up
// (kamajiImageCostsNothing). A changed-variant or new group must resolve, else the request is refused — falling back
// would stamp a variant the pool doesn't actually run, and the values must never lie about what a pool boots.
func applyNodeGroupImages(rendered []any, prevImage, prevVariant map[string]string, version string, byNode bool, built func() map[string]bool) error {
	for _, raw := range rendered {
		g, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		img, _ := g["machineImageId"].(string)
		name, _ := g["name"].(string)
		variant, _ := g["imageVariant"].(string)
		if prev := prevImage[name]; prev != "" && variant == prevVariant[name] {
			if !kamajiImageCostsNothing(prev, img, byNode, built) {
				g["machineImageId"] = prev
			}
			continue
		}
		if img != "" {
			continue
		}
		if variant != "" {
			return httpx.BadRequest(fmt.Sprintf("node group %q: image variant %q is not offered for Kubernetes %s by this provider", name, variant, version))
		}
		return httpx.BadRequest(fmt.Sprintf("node group %q: the provider has no image for Kubernetes %s — ask the operator to add it to the version matrix", name, version))
	}
	return nil
}

// kamajiImageCostsNothing reports whether a group can go from image prev to today's without losing a machine that ever
// came up. Either today's names every template of prev and more nodes besides. Or a template of prev has made machines and
// none came up (a wrong line at the upgrade or the create, corrected since), and today's names every template of prev
// that did work. byNode: the cluster's chart places by node; an older one splits the count over the image's nodes, so
// other nodes move workers. built is kamajiPlacer.built.
func kamajiImageCostsNothing(prev, today string, byNode bool, built func() map[string]bool) bool {
	keep, offered := kamaji.ImageTemplates(prev), kamaji.ImageTemplates(today)
	if len(keep) == 0 || len(offered) == 0 {
		return false
	}
	named := func() bool {
		for node, vmid := range keep {
			if offered[node] != vmid {
				return false
			}
		}
		return true
	}
	if named() {
		return byNode
	}
	if built == nil {
		return false
	}
	cameUp, failed := built(), false
	for node, vmid := range keep {
		up, made := cameUp[fmt.Sprintf("%s=%d", node, vmid)]
		failed = failed || made && !up
		if !up {
			delete(keep, node)
		}
	}
	return failed && named() && (byNode || len(keep) == 0)
}

// digAnyStr reads a nested string out of a free-form map (nil-safe).
func digAnyStr(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[k]
	}
	s, _ := cur.(string)
	return s
}

// nodeGroupsFromCache rebuilds the cluster's current node groups off the sync cache — the
// baseline the GPU-quota delta subtracts. It deliberately reports each group at the replica
// count the sync last saw when it has one (falling back to the declared count / autoscale min).
// That count is the Machines that existed then, up to 15 minutes ago, not the workers the usage
// counts now, so kamajiEnforceQuota does not trust it alone.
// Never the max of an autoscale group: gpuUsage counts actual worker VMs, so subtracting it at max would credit
// headroom the project never held and let an edit slip past the limit.
func nodeGroupsFromCache(cr *cloud.CloudResource) []kamaji.NodeGroup {
	return nodeGroupsOnRow(cr, true)
}

// nodeGroupsWanted is nodeGroupsFromCache with each group at the count its values hold, where the row has one: the
// workers the group keeps. A group that autoscales is at the most it may have (kamaji.GroupPlacement.Most), and is
// marked Autoscale. Its replicas are more than that for a time: the one more of a rolling replacement, the old workers
// next to the new ones of a group that moves to another Proxmox node, the workers of a scale-down that are not gone
// yet. kamajiEnforceQuota gives those no room.
func nodeGroupsWanted(cr *cloud.CloudResource) []kamaji.NodeGroup {
	return nodeGroupsOnRow(cr, false)
}

func nodeGroupsOnRow(cr *cloud.CloudResource, live bool) []kamaji.NodeGroup {
	cl, _ := cr.Data["cluster"].(map[string]any)
	raw, _ := cl["node_groups"].([]any)
	groups := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		if g, ok := r.(map[string]any); ok {
			groups = append(groups, g)
		}
	}
	return nodeGroupsOf(groups, live)
}

// nodeGroupsOf reads groups in the row's shape, which is also what kamaji.NodeGroupsFromValues gives.
func nodeGroupsOf(groups []map[string]any, live bool) []kamaji.NodeGroup {
	out := make([]kamaji.NodeGroup, 0, len(groups))
	for _, g := range groups {
		ng := kamaji.NodeGroup{Name: strAny(g["name"]), FlavorID: strAny(g["flavor_id"]), RootVolumeGiB: intAny(g["root_volume_gib"])}
		autoscale, _ := g["autoscale"].(bool)
		switch {
		case autoscale && !live:
			ng.Autoscale, ng.Min, ng.Max = true, intAny(g["min"]), max(intAny(g["max"]), intAny(g["most"]))
			ng.Count = ng.Max
		case g["replicas"] != nil && (live || g["count"] == nil):
			ng.Count = intAny(g["replicas"])
		default:
			ng.Count = intAny(g["count"])
		}
		out = append(out, ng)
	}
	return out
}

// refreshKamajiClusters live-reconciles the project's KUBERNETES_CLUSTER cache off the
// management cluster — the client list's read-through, so a provisioning cluster's
// status/replica counts are current instead of up to 15 minutes stale (the services-sync
// cadence). Same Reconcile the sync job runs (project-label leak-guard included); best-effort,
// every failure just leaves the cache as the answer.
func (h *Handler) refreshKamajiClusters(ctx context.Context, p *Project) {
	if h.kamajiFor == nil {
		return
	}
	for _, svcID := range p.ServiceIDs() {
		es, err := h.esSvc.Get(ctx, svcID)
		if err != nil || es == nil || !es.IsKamaji() {
			continue
		}
		ks, err := h.kamajiFor(es)
		if err != nil {
			continue
		}
		if _, err := providers.Reconcile(ctx, ks.SyncProvider(es.KamajiRegion(), p.ID), h.cloud, es.ID, time.Now().UTC()); err != nil {
			slog.Warn("kamaji: live cluster list refresh", "project", p.ID, "service", svcID, "err", err)
		}
	}
}

// kamajiSpecFromData maps the client create body → ClusterSpec. Body shape:
//
//	{name, version, ha, oidc:{issuerUrl,clientId,...}, allowedCidrs:[...],
//	 nodeGroups:[{name, flavorId, count|min/max+autoscale, labels, taints}]}
func kamajiSpecFromData(projectID string, d map[string]any) (kamaji.ClusterSpec, error) {
	name, nerr := displayName(d["name"], "cluster")
	spec := kamaji.ClusterSpec{
		ID:          newClusterID(),
		ProjectID:   projectID,
		DisplayName: name,
		Version:     strAny(d["version"]),
	}
	if nerr != nil {
		return spec, nerr
	}
	if spec.DisplayName == "" {
		return spec, fmt.Errorf("name is required")
	}
	if ha, ok := d["ha"].(bool); ok {
		spec.HA = ha
	}
	// The create path verifies the network belongs to this project before anything is built.
	spec.NetworkID = strAny(d["networkId"])
	if oidc, ok := d["oidc"].(map[string]any); ok {
		spec.OIDC = map[string]string{}
		for k, v := range oidc {
			if s := strAny(v); s != "" {
				spec.OIDC[k] = s
			}
		}
	}
	if cidrs, ok := d["allowedCidrs"].([]any); ok {
		for _, c := range cidrs {
			if s := strAny(c); s != "" {
				spec.AllowedCIDRs = append(spec.AllowedCIDRs, s)
			}
		}
	}
	// Curated add-on toggles ({name: bool}); Validate rejects names off the menu.
	if raw, has := d["addons"]; has && raw != nil {
		addons, err := kamajiAddons(raw)
		if err != nil {
			return spec, err
		}
		spec.Addons = addons
	}
	groups, err := kamajiNodeGroups(d["nodeGroups"])
	if err != nil {
		return spec, err
	}
	spec.NodeGroups = groups
	return spec, nil
}

// kamajiAddons decodes the addons toggle map STRICTLY: a non-bool value is a 400, not a silent
// drop — {"metricsServer": "false"} silently ignored would install metrics-server (the chart
// default), the exact opposite of the request.
func kamajiAddons(v any) (map[string]bool, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("addons must be an object of {name: true|false}")
	}
	out := make(map[string]bool, len(m))
	for name, raw := range m {
		b, ok := raw.(bool)
		if !ok {
			return nil, fmt.Errorf("addons: %q must be true or false", name)
		}
		out[name] = b
	}
	return out, nil
}

// kamajiNodeGroups decodes a free-form nodeGroups array via a JSON round-trip into the typed
// slice (kamaji.NodeGroup carries the json tags).
func kamajiNodeGroups(v any) ([]kamaji.NodeGroup, error) {
	if v == nil {
		return nil, fmt.Errorf("nodeGroups is required")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("nodeGroups: %w", err)
	}
	var groups []kamaji.NodeGroup
	if err := json.Unmarshal(raw, &groups); err != nil {
		return nil, fmt.Errorf("nodeGroups: %w", err)
	}
	// The node image is the operator's choice (the provider's version matrix), never the request's: an image string
	// names the PVE nodes and template VMIDs a group is built from, so a tenant could pin its workers to a node of
	// its choice or boot a template nobody published.
	for i := range groups {
		g := &groups[i]
		g.ImageID = ""
		// The bounds are read with autoscale and the count without it; the other is ignored.
		if g.Autoscale {
			g.Count = g.Min
		} else {
			g.Min, g.Max = 0, 0
		}
	}
	return groups, nil
}
