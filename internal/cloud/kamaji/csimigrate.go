package kamaji

// csimigrate.go is the management side of moving a cluster made with the tenant-side proxmox-csi controller (and its
// csi@pve!<id> token in the tenant) onto the CSI gateway: what its Application says about block volumes, its admin
// kubeconfig as Kamaji wrote it, and the switch itself. The project package drives it (MigrateClusterCSI).

import (
	"context"
	"fmt"
	"regexp"
	"slices"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// ErrNoCluster: the management cluster answered, and it has no such cluster of this provider, or one being deleted.
var ErrNoCluster error = httpx.NotFound("Cluster not found")

// ClusterCSI is what a cluster's Application says about its block volumes.
type ClusterCSI struct {
	ProjectID    string
	Region       string
	Pool         string
	ChartVersion string
	Classes      []StorageClass
	// Gateway: the controller already runs on the services cluster against the gateway.
	Gateway bool
	// ComputeServiceID is the Proxmox provider recorded at the cluster's create ("" when its secret names none).
	ComputeServiceID string
	// FirstNode is the first PVE node of the first node group's image that has a worker of the group, else the image's
	// first: the node whose stores the classes name.
	FirstNode string
	// RWX: the cluster has an NFS dataset and its StorageClass.
	RWX bool
}

// ClusterCSI reads the cluster's Application, and the compute provider recorded on its cloud secret. A cluster this
// provider does not manage is an error.
func (s *Service) ClusterCSI(ctx context.Context, clusterID string) (*ClusterCSI, error) {
	out, err := s.clusterCSI(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	secrets, err := s.api.ListSecrets(ctx, NamespaceFor(out.ProjectID), "")
	if err != nil {
		return nil, err
	}
	for _, sec := range secrets {
		if digStr(sec, "metadata", "name") == CloudSecretName(clusterID) {
			out.ComputeServiceID = digStr(sec, "metadata", "annotations", annotationComputeService)
		}
	}
	return out, nil
}

// clusterCSI is ClusterCSI without the compute provider: what the Application alone says.
func (s *Service) clusterCSI(ctx context.Context, clusterID string) (*ClusterCSI, error) {
	app, err := s.liveApp(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	if !managedBy(app) || digStr(app, "metadata", "labels", LabelService) != s.serviceID {
		return nil, fmt.Errorf("kamaji: cluster %s: %w", clusterID, ErrNoCluster)
	}
	values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
	out := &ClusterCSI{
		ProjectID:    digStr(app, "metadata", "labels", LabelProject),
		Region:       digStr(values, "proxmox", "region"),
		Pool:         digStr(values, "proxmox", "pool"),
		ChartVersion: digStr(app, "spec", "source", "targetRevision"),
		Gateway:      digStr(values, "proxmox", "csi", "gateway", "secretName") != "",
	}
	out.Classes, out.RWX = storageOf(values)
	if groups := GroupPlacements(values); len(groups) > 0 {
		if nodes, placed := groups[0].Nodes(), groups[0].Baseline(); len(nodes) > 0 {
			out.FirstNode = nodes[max(0, slices.IndexFunc(nodes, func(n string) bool { return placed[n] > 0 }))]
		}
	}
	if out.ProjectID == "" {
		return nil, fmt.Errorf("kamaji: cluster %s: %w: its application has no project label", clusterID, ErrNoCluster)
	}
	return out, nil
}

// storageOf reads off a cluster's values which StorageClasses it is given: the proxmox-csi ones, the default first,
// and whether it has the NFS one.
func storageOf(values map[string]any) (classes []StorageClass, rwx bool) {
	list, _ := dig(values, "proxmox", "csi", "storageClasses").([]any)
	for _, c := range list {
		m, _ := c.(map[string]any)
		if name, st := digStr(m, "name"), digStr(m, "storage"); name != "" && st != "" {
			classes = append(classes, StorageClass{Name: name, Storage: st})
		}
	}
	return classes, digStr(values, "proxmox", "rwx", "server") != ""
}

// RWXClassName is the StorageClass the cluster chart gives a cluster with a dataset (its proxmox.rwx.storageClassName;
// the portal never sets another).
const RWXClassName = "shared-file"

var className = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// ValidClassName: Kubernetes takes name for a StorageClass (a DNS subdomain). The class of a storage profile has the
// profile's slug, which the operator chose freely.
func ValidClassName(name string) bool { return len(name) <= 253 && className.MatchString(name) }

// TenantKubeconfig is the cluster's Kamaji admin kubeconfig as Kamaji wrote it: the control plane's LoadBalancer
// address, not the public name AdminKubeconfig gives customers. The portal reaches it over the services subnet.
func (s *Service) TenantKubeconfig(ctx context.Context, projectID, clusterID string) ([]byte, error) {
	ns := NamespaceFor(projectID)
	tcp, err := s.findTCP(ctx, ns, clusterID)
	if err != nil {
		return nil, err
	}
	if tcp == nil {
		return nil, fmt.Errorf("kamaji: cluster %s: control plane not found", clusterID)
	}
	data, err := s.api.GetSecretData(ctx, ns, adminKubeconfigSecret(tcp, clusterID))
	if err != nil {
		return nil, err
	}
	if b := data["admin.conf"]; len(b) > 0 {
		return b, nil
	}
	return nil, fmt.Errorf("kamaji: cluster %s: admin kubeconfig not ready", clusterID)
}

// ServicesPersistentVolumes lists the management (services) cluster's own PersistentVolumes: its proxmox-csi disks
// (Kamaji etcd, registry, DBaaS) share names and stores with the tenants'.
func (s *Service) ServicesPersistentVolumes(ctx context.Context) ([]map[string]any, error) {
	return s.api.ListPersistentVolumes(ctx)
}

// SwitchCSIGateway moves the cluster's proxmox-csi controller onto the services cluster in one Application apply: the
// controller's Secret (config with the cluster's gateway credential, and the CA) goes in first, the resource set loses
// the tenant-side config (resourceSet, the csi-proxmox namespace alone), then the chart is pinned to chartVersion with
// the gateway values. ArgoCD renders the services-side controller and CAAPH brings the tenant's to 0 replicas; both
// elect a leader on the same leases in the tenant's csi-proxmox, so they do not run side by side. The tenant's copy of
// the old config Secret stays: the resource set does not delete what it no longer carries.
//
// classes replaces the cluster's StorageClasses, for a cluster that has none yet; nil keeps the ones it has. A cluster
// without an Application, or one being deleted, is ErrNoCluster.
func (s *Service) SwitchCSIGateway(ctx context.Context, projectID, clusterID, chartVersion string, classes []StorageClass, controllerSecret map[string]string, resourceSet string) error {
	if !ChartHasGatewayCSI(chartVersion) {
		return fmt.Errorf("kamaji: chart %s has no services-side csi controller, %s or later is needed", chartVersion, GatewayChartVersion)
	}
	app, err := s.liveApp(ctx, clusterID)
	if err != nil {
		return err
	}
	if !managedBy(app) || digStr(app, "metadata", "labels", LabelProject) != projectID {
		return fmt.Errorf("kamaji: cluster %s not found", clusterID)
	}
	if err := validateAddonChartTransition(app, chartVersion); err != nil {
		return err
	}
	ns := NamespaceFor(projectID)
	labels := map[string]string{LabelProject: projectID, LabelService: s.serviceID, LabelManagedBy: ManagedByValue}
	if err := s.api.ApplySecret(ctx, ns, CSIGatewaySecretName(clusterID), controllerSecret, labels, nil); err != nil {
		return fmt.Errorf("kamaji: apply csi gateway secret: %w", err)
	}
	if err := s.api.ApplyResourceSetSecret(ctx, ns, CSISecretName(clusterID), map[string]string{"csi.yaml": resourceSet}, labels); err != nil {
		return fmt.Errorf("kamaji: apply csi secret: %w", err)
	}
	return s.PatchClusterApp(ctx, clusterID, func(app map[string]any) error {
		src, _ := dig(app, "spec", "source").(map[string]any)
		csi, _ := dig(app, "spec", "source", "helm", "valuesObject", "proxmox", "csi").(map[string]any)
		if src == nil || csi == nil {
			return fmt.Errorf("kamaji: cluster %s: application carries no csi values", clusterID)
		}
		if err := validateAddonChartTransition(app, chartVersion); err != nil {
			return err
		}
		src["targetRevision"] = chartVersion
		if classes != nil {
			csi["storageClasses"] = classValues(classes)
		}
		csi["gateway"] = map[string]any{
			"secretName":           CSIGatewaySecretName(clusterID),
			"kubeconfigSecretName": AdminKubeconfigSecretName(clusterID),
		}
		return nil
	})
}

// ClusterNetwork is what a cluster's Application says about its workers' place on Proxmox.
type ClusterNetwork struct {
	ProjectID     string
	Pool          string
	Bridge        string   // the workers' vnet
	Workers       []string // the worker addresses reserved for the cluster
	LoadBalancers []string // its MetalLB addresses, as the chart takes them ("<address>/32")
}

// ClusterNetwork reads the cluster's Application. A cluster this provider does not manage, or one being deleted, is
// an error.
func (s *Service) ClusterNetwork(ctx context.Context, clusterID string) (*ClusterNetwork, error) {
	csi, err := s.clusterCSI(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, clusterID)
	if err != nil {
		return nil, err
	}
	out := &ClusterNetwork{ProjectID: csi.ProjectID, Pool: csi.Pool}
	strs := func(path ...string) []string {
		var list []string
		raw, _ := dig(app, append([]string{"spec", "source", "helm", "valuesObject", "proxmox"}, path...)...).([]any)
		for _, v := range raw {
			if a, _ := v.(string); a != "" {
				list = append(list, a)
			}
		}
		return list
	}
	out.Workers, out.LoadBalancers = strs("network", "addresses"), strs("metallb", "addresses")
	out.Bridge = digStr(app, "spec", "source", "helm", "valuesObject", "proxmox", "network", "bridge")
	return out, nil
}
