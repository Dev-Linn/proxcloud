package admin

// blockvolumes.go is the operator's side of the block volumes of managed Kubernetes clusters (csigw.Tokens):
//
//	GET  /admin/service/{id}/block-volumes   whether clusters get them and why not, for a Proxmox provider or for the
//	                                         ones a Kubernetes provider builds on                 (service:read)
//	POST /admin/service/{id}/block-volumes   make the gateway's Proxmox token work, or replace it (service:manage)
//	POST /admin/service/{id}/k8s-clusters/{clusterId}/block-volumes   StorageClasses for an existing cluster that has
//	                                         none                                                 (service:manage)
//
// and the Check's row and the run's item of a managed platform. No answer carries a secret.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud/csigw"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// SetBlockVolumes wires the CSI gateway's setup (nil: the listener reads as off).
func (h *Handler) SetBlockVolumes(t *csigw.Tokens) { h.gatewayTokens = t }

// BlockVolumesEnabler gives one existing cluster of a kamaji provider its StorageClasses
// (project.Handler.EnableClusterBlockVolumes).
type BlockVolumesEnabler func(ctx context.Context, es *externalservice.ExternalService, ks *kamaji.Service, clusterID string, dryRun, makeDefault, skipClusterCheck bool) (any, error)

// SetBlockVolumesEnabler wires kamajiClusterBlockVolumes (nil = 501).
func (h *Handler) SetBlockVolumesEnabler(f BlockVolumesEnabler) { h.blockVolumesEnable = f }

// blockVolumesWait bounds what one provider is asked for a state: a Proxmox that does not answer holds a page.
const blockVolumesWait = 10 * time.Second

type blockVolumesProvider struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	TokenID   string `json:"tokenId"`
	Available bool   `json:"available"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

type blockVolumesView struct {
	Available bool                   `json:"available"`
	Code      string                 `json:"code"`
	Message   string                 `json:"message"`
	URL       string                 `json:"url"`
	Providers []blockVolumesProvider `json:"providers"`
}

func (h *Handler) blockVolumesState(ctx context.Context, es *externalservice.ExternalService, chart string, shared bool) csigw.State {
	if h.gatewayTokens == nil {
		return csigw.Endpoint{}.Off(chart, shared, es)
	}
	ctx, cancel := context.WithTimeout(ctx, blockVolumesWait)
	defer cancel()
	return h.gatewayTokens.State(ctx, es, chart, shared)
}

// blockVolumesOf is the answer for es: a Proxmox provider answers for itself, a Kubernetes provider for the Proxmox
// provider it names and those that list its Proxmox address, or for every enabled one, and is available when one of them is.
func (h *Handler) blockVolumesOf(ctx context.Context, es *externalservice.ExternalService) (*blockVolumesView, error) {
	v := &blockVolumesView{Providers: []blockVolumesProvider{}}
	if h.gatewayTokens != nil {
		v.URL = h.gatewayTokens.Endpoint.URL
	}
	chart, shared, computes := "", false, []externalservice.ExternalService{*es}
	if es.IsKamaji() {
		cfg := es.KamajiConfig()
		chart, shared, computes = cfg.ChartVersion, cfg.Defaults.Shared != nil, nil
		all, err := h.esSvc.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range all {
			if p.MayHoldWorkers(cfg.Defaults) && (p.ID == cfg.Defaults.ProxmoxServiceID || p.IsNotDisabled()) {
				computes = append(computes, p)
			}
		}
	}
	for i := range computes {
		p := &computes[i]
		s := h.blockVolumesState(ctx, p, chart, shared)
		cfg, _ := p.PVECSIGatewayConfig()
		row := blockVolumesProvider{ID: p.ID, Name: p.Name, TokenID: cfg.TokenID, Available: s.Available(), Code: s.Code, Message: s.Message}
		if i == 0 || row.Available && !v.Available {
			v.Available, v.Code, v.Message = row.Available, row.Code, row.Message
		}
		v.Providers = append(v.Providers, row)
	}
	if len(computes) == 0 {
		v.Code, v.Message = csigw.CodeUnknown, "No enabled Proxmox provider hosts the clusters of this Kubernetes provider, so there is nothing to give them block volumes from."
	}
	return v, nil
}

func (h *Handler) blockVolumes(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, "admin:service:read") {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if !es.IsProxmox() && !es.IsKamaji() {
		httpx.WriteError(w, httpx.BadRequest("block volumes belong to a Proxmox or a Managed Kubernetes provider"))
		return
	}
	v, err := h.blockVolumesOf(r.Context(), es)
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, v)
}

// blockVolumesEnsure is "Turn on block volumes", "Check and repair" and, with rotate, "New token".
func (h *Handler) blockVolumesEnsure(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	var req struct {
		Rotate bool `json:"rotate"`
	}
	if r.ContentLength != 0 && !decodeStrictLimited(w, r, &req, 1<<10) {
		return
	}
	es, ok := h.loadServiceOr(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if !es.IsProxmox() {
		httpx.WriteError(w, httpx.BadRequest("the gateway token belongs to a Proxmox provider"))
		return
	}
	left, err := h.ensureGatewayToken(r.Context(), es, req.Rotate)
	if httpx.WriteError(w, err) {
		return
	}
	// The row as the mint left it.
	if es, ok = h.loadServiceOr(w, r, es.ID); !ok {
		return
	}
	v, err := h.blockVolumesOf(r.Context(), es)
	if httpx.WriteError(w, err) {
		return
	}
	httpx.OK(w, struct {
		*blockVolumesView
		LeftToken string `json:"leftToken"`
	}{v, left})
}

// ensureGatewayToken is csigw.Tokens.Ensure with its errors in the operator's words.
func (h *Handler) ensureGatewayToken(ctx context.Context, es *externalservice.ExternalService, rotate bool) (left string, err error) {
	conflict := func(msg string) *httpx.HTTPError {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, msg)
	}
	if h.gatewayTokens == nil {
		return "", conflict(csigw.Endpoint{}.Off("", false, es).Message)
	}
	left, err = h.gatewayTokens.Ensure(ctx, es.ID, rotate)
	var off *csigw.ErrEndpoint
	switch {
	case err == nil:
		return left, nil
	case errors.As(err, &off):
		return "", conflict(off.State.Message)
	case csigw.Refused(err):
		return "", conflict("Proxmox refused the gateway token: " + strings.TrimSuffix(err.Error(), ".") +
			". Run the managed-services script again as root on a node, then try again.").WithCause(err)
	}
	return "", httpx.NewError(http.StatusBadGateway, http.StatusBadGateway, "The gateway token could not be set up: "+err.Error()).WithCause(err)
}

// kamajiClusterBlockVolumes gives ONE existing cluster without block volumes its StorageClasses, on its own chart
// version when that is new enough. ?dryRun=true only reports; ?makeDefault=true accepts that the cluster's default
// class changes; ?skipClusterCheck=true goes on when the cluster's API does not answer the portal.
func (h *Handler) kamajiClusterBlockVolumes(w http.ResponseWriter, r *http.Request) {
	if !h.require(w, r, externalServiceManagePerm) {
		return
	}
	es, ks, ok := h.kamajiService(w, r)
	if !ok {
		return
	}
	if h.blockVolumesEnable == nil {
		httpx.WriteError(w, httpx.NewError(http.StatusNotImplemented, http.StatusNotImplemented, "the CSI gateway is not configured"))
		return
	}
	q := r.URL.Query()
	rep, err := h.blockVolumesEnable(r.Context(), es, ks, chi.URLParam(r, "clusterId"), q.Get("dryRun") == "true", q.Get("makeDefault") == "true", q.Get("skipClusterCheck") == "true")
	if writeClusterErr(w, err) {
		return
	}
	httpx.OK(w, rep)
}

// platformBlockVolumesCheck is the row block-volumes of an installation's Check: never a failure, since the install
// and the databases do not need block volumes for tenants.
func (h *Handler) platformBlockVolumesCheck(ctx context.Context, in *platformlife.Installation, es *externalservice.ExternalService) platformlife.Check {
	s := h.blockVolumesState(ctx, es, "", false)
	c := platformlife.Check{ID: "block-volumes", Status: platformlife.CheckWarn, Message: s.Message}
	from, _, _ := in.APIAccess()
	// The clusters' controllers run on the platform cluster: the seed calls Proxmox, never the gateway.
	from = slices.DeleteFunc(from, func(c string) bool { return c == in.Spec.Seed.Address+"/32" })
	calls := " The platform's nodes call it from " + strings.Join(from, ", ") + ". On a routed platform network the calls arrive from the Proxmox node's address."
	switch {
	case s.Code == csigw.CodeOK:
		c.Status = platformlife.CheckOK
	case s.Code == csigw.CodeNoToken && !in.Installed():
		c.Status, c.Message = platformlife.CheckOK, "The gateway listener is on at "+h.gatewayTokens.Endpoint.URL+". The install makes its Proxmox token."+calls
	case s.Code == csigw.CodeGatewayOff:
		c.Message += calls + " The install and databases do not need it. A new cluster also gets a load balancer controller when the Kubernetes provider has a load balancer network and flavor saved."
	case s.Code == csigw.CodeNotCalled:
		c.Message += calls
	}
	return c
}

// PlatformBlockVolumes is the run's hook (platformlife.Runner.BlockVolumes): with mint it makes the gateway's token of
// a Proxmox provider work, then it says what clusters get. An error is a text for the run's item: nothing of the
// install depends on it.
func (h *Handler) PlatformBlockVolumes(ctx context.Context, serviceID string, mint bool) (string, error) {
	es, err := h.esSvc.Get(ctx, serviceID)
	if err != nil {
		return "", err
	}
	// Without a listener there is nothing to mint for, and the state below says so.
	if mint && h.gatewayTokens != nil && h.gatewayTokens.Endpoint.URL != "" {
		if _, err := h.ensureGatewayToken(ctx, es, false); err != nil {
			return "", err
		}
		if es, err = h.esSvc.Get(ctx, serviceID); err != nil {
			return "", err
		}
	}
	s := h.blockVolumesState(ctx, es, "", false)
	if s.Code != csigw.CodeOK {
		return "", errors.New(s.Message)
	}
	return s.Message, nil
}
