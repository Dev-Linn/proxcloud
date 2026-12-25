package project

// cloud_kamaji_blockvolumes.go gives an existing cluster that has no block volumes its StorageClasses through the CSI
// gateway: what a create on a portal with the gateway does, in one Application apply and with no worker replaced. The
// operator's action (admin.BlockVolumesEnabler) and the customer's (ENABLE_BLOCK_VOLUMES) are the same change; the
// customer reads less about why not. docs/managed-k8s.md, "Block volumes for a cluster that has none".

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/csigw"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// BlockVolumesOptions are the operator's choices of EnableClusterBlockVolumes.
type BlockVolumesOptions struct {
	DryRun bool
	// MakeDefault accepts that a class the cluster has now stops being its default.
	MakeDefault bool
	// SkipClusterCheck goes on without reading the cluster's own StorageClasses.
	SkipClusterCheck bool
}

// BlockVolumesReport is what EnableClusterBlockVolumes did, or with DryRun would do.
type BlockVolumesReport struct {
	ClusterID       string   `json:"clusterId"`
	DryRun          bool     `json:"dryRun"`
	ChartVersion    string   `json:"chartVersion"`
	StorageClasses  []string `json:"storageClasses"`
	DefaultClass    string   `json:"defaultClass"`
	PreviousDefault string   `json:"previousDefault"`
	ClusterChecked  bool     `json:"clusterChecked"`
}

// blockRefusal is a reason the change is refused. operator is the 409's text for an operator; customer is the text
// for the cluster's owner, "" where the reason is not theirs to read.
type blockRefusal struct {
	operator, customer string
	cause              error
}

func (e *blockRefusal) Error() string { return e.operator }
func (e *blockRefusal) Unwrap() error { return e.cause }

func refuseBlock(both string) error { return &blockRefusal{operator: both, customer: both} }

const (
	// tenantReadWait bounds the read of the cluster's own StorageClasses: an API allowlist that leaves the portal out
	// drops its packets, and the caller waits.
	tenantReadWait = 10 * time.Second

	blockVolumesCustomerOff    = "Block volumes are not available for this cluster. Ask your platform operator."
	blockVolumesCustomerUnread = "The portal cannot read this cluster: its API allowlist may leave the portal out. Ask your platform operator."
	// blockVolumesNone is what a project reads about a Kubernetes location without block volumes. %s: " with Kubernetes
	// <versions>" where only those have none, else "".
	blockVolumesNone = "Clusters%s at this location get no block volumes. A PersistentVolumeClaim stays Pending unless the cluster has another StorageClass. Ask your platform operator."
)

// EnableClusterBlockVolumes is the operator's action: every refusal is a 409 that says why.
func (h *Handler) EnableClusterBlockVolumes(ctx context.Context, es *externalservice.ExternalService, ks *kamaji.Service, clusterID string, opt BlockVolumesOptions) (*BlockVolumesReport, error) {
	rep, err := h.enableBlockVolumes(ctx, es, ks, clusterID, opt)
	var no *blockRefusal
	if errors.As(err, &no) {
		return nil, httpx.NewError(http.StatusConflict, http.StatusConflict, no.operator).WithCause(no.cause)
	}
	return rep, err
}

// enableOwnBlockVolumes is the customer's action. What only the operator can change, or should read, is one sentence,
// with the reason in the log.
func (h *Handler) enableOwnBlockVolumes(ctx context.Context, es *externalservice.ExternalService, ks *kamaji.Service, clusterID string, makeDefault bool) (*BlockVolumesReport, error) {
	rep, err := h.enableBlockVolumes(ctx, es, ks, clusterID, BlockVolumesOptions{MakeDefault: makeDefault})
	if err == nil {
		return rep, nil
	}
	var no *blockRefusal
	var he *httpx.HTTPError
	msg := blockVolumesCustomerOff
	if errors.As(err, &no) {
		if no.customer != "" {
			msg = no.customer
		}
	} else if errors.As(err, &he) {
		return nil, he // the cluster is gone or busy, or a backend does not answer
	}
	return nil, httpx.NewError(http.StatusConflict, http.StatusConflict, msg).WithCause(fmt.Errorf("block volumes of cluster %s: %w", clusterID, err))
}

func (h *Handler) enableBlockVolumes(ctx context.Context, es *externalservice.ExternalService, ks *kamaji.Service, clusterID string, opt BlockVolumesOptions) (rep *BlockVolumesReport, err error) {
	ctx = context.WithoutCancel(ctx)
	if !opt.DryRun {
		// Under the cluster's lock from the start: a busy cluster refuses the change before a credential is minted.
		var release func()
		if ctx, release, err = ks.HoldApp(ctx, clusterID); err != nil {
			return nil, err
		}
		defer release()
	}
	info, err := ks.ClusterCSI(ctx, clusterID)
	if err != nil {
		return nil, clusterErr(err)
	}
	// Any later step can fail, or be taken, for a cluster deleted meanwhile: then that is the answer. A success needs a
	// cluster that can be read.
	defer func() {
		if _, gone := ks.ClusterCSI(ctx, clusterID); errors.Is(gone, kamaji.ErrNoCluster) || err == nil && gone != nil {
			rep, err = nil, clusterErr(gone)
		}
	}()
	cfg := ks.Config()
	switch {
	case len(info.Classes) > 0 && (info.Gateway || cfg.Defaults.Shared != nil):
		return nil, refuseBlock("The cluster has block volumes already (StorageClass " + info.Classes[0].Name + ").")
	case len(info.Classes) > 0:
		return nil, &blockRefusal{operator: "The cluster runs the older tenant-side controller: move it with POST /api/v1/admin/service/" + es.ID + "/k8s-clusters/" + clusterID + "/csi-gateway."}
	}
	proj, err := h.svc.GetProjectByID(ctx, info.ProjectID)
	if err != nil {
		return nil, err
	}
	if proj.Deleting() {
		return nil, refuseBlock("The cluster's project is being deleted.")
	}
	compute, err := h.kamajiComputeOf(ctx, proj, info.ComputeServiceID, cfg.Defaults)
	if err != nil {
		return nil, &blockRefusal{operator: "The cluster's Proxmox provider cannot be used: " + err.Error(), cause: err}
	}
	rep = &BlockVolumesReport{ClusterID: clusterID, DryRun: opt.DryRun, ChartVersion: info.ChartVersion}
	chart := info.ChartVersion
	if !kamaji.ChartHasGatewayCSI(chart) {
		chart = cfg.ChartVersion // what the platform update asked for below brings
	}
	if off := h.blockVolumesOff(chart, cfg.Defaults.Shared != nil, compute); off.Code != csigw.CodeOK {
		return nil, &blockRefusal{operator: off.Message}
	}
	if chart != info.ChartVersion {
		return nil, refuseBlock("The cluster runs platform chart " + info.ChartVersion + "; block volumes need " + kamaji.GatewayChartVersion +
			" or later. Apply the platform update to " + chart + " first: it can replace the cluster's nodes one after another.")
	}
	if info.Pool != compute.PoolFor(proj.ID) {
		return nil, &blockRefusal{operator: "Cluster " + clusterID + " has its workers in " + info.Pool + ", not the project's pool."}
	}
	classes := kamajiClasses(compute, info.FirstNode, info.RWX)
	if len(classes) == 0 {
		return nil, &blockRefusal{operator: "No storage profile of " + compute.Name + " can be a StorageClass of this cluster: it needs a store for boot disks on " +
			info.FirstNode + " and an id of lowercase letters, digits, - and ., other than the NFS class's (" + kamaji.RWXClassName + ") where the cluster has one."}
	}
	for _, c := range classes {
		rep.StorageClasses = append(rep.StorageClasses, c.Name)
	}
	rep.DefaultClass = classes[0].Name
	if opt.SkipClusterCheck {
		if info.RWX {
			rep.PreviousDefault = kamaji.RWXClassName
		}
	} else {
		taken, def, err := tenantStorage(ctx, ks, info, clusterID, rep.StorageClasses)
		// Whatever the read said, it says nothing of a cluster deleted meanwhile: then that is the answer.
		if _, gone := ks.ClusterCSI(ctx, clusterID); gone != nil {
			return nil, clusterErr(gone)
		}
		if err != nil {
			return nil, &blockRefusal{customer: blockVolumesCustomerUnread, cause: err,
				operator: "The cluster's API did not answer the portal, so its StorageClasses could not be read. Its API allowlist may leave the portal out. " +
					"Send skipClusterCheck=true to go on without this check; a StorageClass or CSI driver of the same name in the cluster then stops the add-on."}
		}
		if taken != "" {
			return nil, refuseBlock("The cluster already has a StorageClass or CSI driver named " + taken + ": remove or rename it first.")
		}
		rep.PreviousDefault, rep.ClusterChecked = def, true
	}
	if rep.PreviousDefault != "" && !opt.MakeDefault {
		change := fmt.Sprintf("The cluster's default StorageClass is %s. With block volumes the default becomes %s. Existing volumes stay as they are, "+
			"but a later claim that names no class lands on %s, and one that asks for ReadWriteMany then stays Pending. ", rep.PreviousDefault, rep.DefaultClass, rep.DefaultClass)
		return nil, &blockRefusal{operator: change + "Send makeDefault=true to go on.", customer: change + "Send makeDefault: true to go on."}
	}
	if opt.DryRun {
		return rep, nil
	}
	secret, err := h.csiGW.Tokens.ControllerSecret(ctx, csigw.Credential{ID: clusterID, ProjectID: proj.ID, ComputeServiceID: compute.ID,
		Region: info.Region, Pool: info.Pool, Storages: classStoragesOf(classes)})
	if csigw.Refused(err) {
		return nil, &blockRefusal{operator: "Proxmox refused the gateway token: " + err.Error() + ". Press Check and repair on the page of " + compute.Name + ".", cause: err}
	} else if err != nil {
		return nil, upstreamErr(computeBackend, err)
	}
	if err := h.switchCSIGateway(ctx, ks, proj.ID, clusterID, rep.ChartVersion, classes, secret); err != nil {
		return nil, err
	}
	return rep, nil
}

// switchCSIGateway is kamaji.Service.SwitchCSIGateway for a credential just minted. A cluster deleted meanwhile may have
// been released before the mint, and the credential would outlive it. So the cluster is finalized here, with the sweep's
// own checks: while its Application or a worker is still there nothing is released, and the sweep does it later. Once
// nothing is left of it, the gateway's part runs again. After any other error the credential stays, since the apply may
// have been taken and the cluster then runs on it; running the action again writes a new one and the same values.
func (h *Handler) switchCSIGateway(ctx context.Context, ks *kamaji.Service, projectID, clusterID, chart string, classes []kamaji.StorageClass, secret map[string]string) error {
	err := ks.SwitchCSIGateway(ctx, projectID, clusterID, chart, classes, secret, kamajiCSINamespace)
	if err == nil {
		return nil
	}
	ctx = context.WithoutCancel(ctx) // it can have ended with a lost lock (kamaji.TakeChartTurn)
	if _, gone := ks.ClusterCSI(ctx, clusterID); errors.Is(gone, kamaji.ErrNoCluster) {
		err = gone // also when the Secret could not be written: the credential is there
	}
	if errors.Is(err, kamaji.ErrNoCluster) {
		done, rerr := ks.FinalizeCluster(ctx, projectID, clusterID)
		if done && rerr == nil {
			rerr = h.csiGW.Reg.ReleaseCluster(ctx, clusterID, h.csiGW.GW)
		}
		if rerr != nil {
			slog.Warn("csi gateway: release of a cluster deleted meanwhile", "cluster", clusterID, "err", rerr)
		}
	}
	return clusterErr(err)
}

// clusterErr answers a failed read or change of a cluster's Application: what the kamaji package answers itself (no such
// cluster, a chart that cannot serve it) stays, else the management cluster did not answer.
func clusterErr(err error) error {
	var he *httpx.HTTPError
	if errors.As(err, &he) {
		return err
	}
	return upstreamErr("Kubernetes backend", err)
}

// tenantStorage reads the cluster's own StorageClasses and CSI drivers: taken is a name the add-on would install that
// is there already ("" for none), def the default class ("" for none). The NFS class of a cluster that is given one but
// does not have it yet counts as the default: it comes as that.
func tenantStorage(ctx context.Context, ks *kamaji.Service, info *kamaji.ClusterCSI, clusterID string, names []string) (taken, def string, err error) {
	ctx, cancel := context.WithTimeout(ctx, tenantReadWait)
	defer cancel()
	kc, err := ks.TenantKubeconfig(ctx, info.ProjectID, clusterID)
	if err != nil {
		return "", "", err
	}
	tenant, err := kamajik8s.New(string(kc))
	if err != nil {
		return "", "", err
	}
	have, err := tenant.ListCRsAllNamespaces(ctx, "storage.k8s.io", "v1", "storageclasses", "")
	if err != nil {
		return "", "", err
	}
	driver, err := tenant.GetClusterScoped(ctx, "storage.k8s.io", "v1", "csidrivers", csiDriver)
	if err != nil {
		return "", "", err
	}
	if driver != nil {
		return csiDriver, "", nil
	}
	newest, nfs := "", false
	for _, sc := range have {
		md, _ := sc["metadata"].(map[string]any)
		name, _ := md["name"].(string)
		if slices.Contains(names, name) {
			return name, "", nil
		}
		nfs = nfs || name == kamaji.RWXClassName
		// Of several defaults Kubernetes takes the newest; RFC 3339 in UTC sorts as text. It reads both annotations.
		ann, _ := md["annotations"].(map[string]any)
		isDefault := ann["storageclass.kubernetes.io/is-default-class"] == "true" || ann["storageclass.beta.kubernetes.io/is-default-class"] == "true"
		if at, _ := md["creationTimestamp"].(string); isDefault && (def == "" || at > newest) {
			def, newest = name, at
		}
	}
	if info.RWX && def == "" && !nfs {
		def = kamaji.RWXClassName
	}
	return "", def, nil
}

// projectBlockVolumes says whether a cluster this project makes on the Kubernetes provider k8s gets block volumes, as
// far as the settings tell (no call to Proxmox), and what follows when not. Why not is the operator's to read. The
// classes are the create's (kamajiStorage), so they depend on the node of the version's image: available is that every
// offered version has one, and the message names the versions that have none when others do. existing: a Proxmox provider
// of the project has them, so a cluster without them may get them; never with shared workers, where ENABLE_BLOCK_VOLUMES
// is refused. A new cluster goes on the provider k8s names (kamajiCompute) with the chart k8s pins; an existing one stays on its own provider
// and chart, which ENABLE_BLOCK_VOLUMES reads and this list does not.
func (h *Handler) projectBlockVolumes(ctx context.Context, p *Project, k8s *externalservice.ExternalService) map[string]any {
	cfg := k8s.KamajiConfig()
	on := func(chart string, compute *externalservice.ExternalService) bool {
		return compute.IsProxmox() && h.blockVolumesOff(chart, cfg.Defaults.Shared != nil, compute).Available()
	}
	out := map[string]any{"available": false, "message": fmt.Sprintf(blockVolumesNone, ""), "existing": cfg.Defaults.Shared == nil && slices.ContainsFunc(p.ServiceIDs(), func(id string) bool {
		es, err := h.esSvc.Get(ctx, id)
		return err == nil && es != nil && on("", es)
	})}
	compute, err := h.kamajiCompute(ctx, p, cfg.Defaults)
	if err != nil || !on(cfg.ChartVersion, compute) {
		return out
	}
	nas, _ := h.kamajiNAS(ctx, p, cfg.Defaults) // an error refuses the create itself
	versions := slices.Sorted(maps.Keys(cfg.Defaults.Versions))
	var without []string
	for _, v := range versions {
		if _, classes := kamajiStorage(compute, cfg.Defaults, &kamaji.ClusterSpec{Version: v}, nas != nil); len(classes) == 0 {
			without = append(without, v)
		}
	}
	switch len(without) {
	case len(versions): // also when none is offered: a create is refused then
	case 0:
		out["available"] = true
		delete(out, "message")
	default:
		out["message"] = fmt.Sprintf(blockVolumesNone, " with Kubernetes "+strings.Join(without, ", "))
	}
	return out
}
