package project

// cloud_kamaji_ha.go: three replicas of a cluster's hosted control plane. The clusters of a managed platform share one
// etcd, and three API servers on an etcd of one member, or of three on one machine, stop with it: there high availability
// is not offered, at create as for an existing cluster. What a platform run recorded when the members were in service
// (status.etcd of the installation) decides, and nothing else says it.

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const (
	haEtcdMembers = 3
	haNotOffered  = "High availability is not offered at this location yet: the store that its Kubernetes clusters share (etcd) does not have three members in service, so the API would still stop with one machine. Ask your platform operator."
	haOneMachine  = "High availability is not offered at this location yet: all members of the store that its Kubernetes clusters share (etcd) are on one machine, so the API would still stop with that machine. Ask your platform operator."
	haFewNodes    = "The members of the store that the Kubernetes clusters of this location share (etcd) are on fewer than three physical nodes. When a node with two of them stops, the API stops too, also with three control plane replicas."
	haEtcdUnknown = "The portal does not know how many members the store has that the Kubernetes clusters of this location share (etcd). With one member, the API still stops with one machine, also with three control plane replicas. Ask your platform operator."
)

// kamajiHA says whether a cluster of provider es may have three control plane replicas (kubernetesHA in the project's
// service list). An unknown number of members and too few physical nodes are no refusal, but the message says so.
func (h *Handler) kamajiHA(ctx context.Context, es *externalservice.ExternalService) map[string]any {
	etcd, err := h.esSvc.SharedEtcd(ctx, es)
	if err != nil {
		slog.WarnContext(ctx, "kamaji: read the members of the shared etcd", "service", es.ID, "err", err)
	}
	switch {
	case etcd.Members == 0:
		return map[string]any{"available": true, "message": haEtcdUnknown}
	case etcd.Members < haEtcdMembers || etcd.Machines == 0:
		return map[string]any{"available": false, "message": haNotOffered}
	case etcd.Machines == 1:
		return map[string]any{"available": false, "message": haOneMachine}
	case etcd.Nodes < haEtcdMembers:
		return map[string]any{"available": true, "message": haFewNodes}
	}
	return map[string]any{"available": true}
}

// haRefusal is why ha (kamajiHA) is not offered, as the answer of a create or a SET_HA; nil when it is.
func haRefusal(ha map[string]any) error {
	if ha["available"] == true {
		return nil
	}
	return httpx.NewError(http.StatusConflict, http.StatusConflict, ha["message"].(string))
}

// kamajiSetHA serves SET_HA. No quota entry counts control planes: they run on the platform's machines, not as servers
// of the project, at create as here. Their price goes by cp_replicas, which the next read of the cluster stores.
func (h *Handler) kamajiSetHA(w http.ResponseWriter, r *http.Request, es *externalservice.ExternalService, ks *kamaji.Service, cr *cloud.CloudResource, data map[string]any) {
	if on, _ := data["ha"].(bool); !on {
		h.fail(w, httpx.BadRequest("ha must be true: high availability cannot be turned off again"))
		return
	}
	ha := h.kamajiHA(r.Context(), es)
	if err := haRefusal(ha); err != nil {
		h.fail(w, err)
		return
	}
	if err := ks.PatchClusterValues(r.Context(), cr.ExternalID, kamaji.SetHA); err != nil {
		h.fail(w, err)
		return
	}
	out := map[string]any{"result": "UPDATING"}
	if msg, ok := ha["message"]; ok {
		out["warning"] = msg
	}
	httpx.OK(w, out)
}
